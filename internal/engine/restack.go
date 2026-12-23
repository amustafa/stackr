package engine

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
)

// RestackOpts controls restacking behavior.
type RestackOpts struct {
	Branch    string // Specific branch to restack (empty = current)
	Downstack bool   // Restack downstack only
	Upstack   bool   // Restack upstack only
	Only      bool   // Restack only this branch (not descendants)

	// SkipBlocked, when true, keeps restacking independent branches when one
	// branch cannot be cleanly restacked (its worktree is dirty, or the rebase
	// conflicts). The blocked branch and everything stacked on top of it are
	// left as-is instead of halting the whole operation. Used by `sr sync`.
	SkipBlocked bool

	// Within, when non-nil, limits the restack to these branches whatever
	// the scope above would otherwise reach. `sr sync --stack` uses it to
	// stay inside the stack it was asked about.
	Within map[string]bool

	// Sweep says Branch was chosen by the command to set the reach, not named
	// by the operator, so it gets no exemption from the frozen wall.
	Sweep bool

	// Base explicitly re-points the target branch's base commit before
	// restacking. This is the escape hatch for a branch whose base was lost or
	// corrupted beyond automatic recovery — see BaseUnresolvedError.
	Base string
}

// Restack rebases branches so they're correctly stacked on their parents.
func Restack(c *context.Context, opts RestackOpts) error {
	g, err := c.Store.ReadGraph()
	if err != nil {
		return err
	}

	branch := opts.Branch
	if branch == "" {
		branch, err = c.Git.CurrentBranch()
		if err != nil {
			return err
		}
	}

	if !g.Has(branch) {
		return fmt.Errorf("branch %q not tracked", branch)
	}

	// An explicit --base repairs the recorded pointer before anything reads it.
	if opts.Base != "" {
		if err := setBase(c, g, branch, opts.Base); err != nil {
			return err
		}
		if err := c.Store.WriteGraph(g); err != nil {
			return err
		}
	}

	// Determine which branches to restack.
	// Each mode must yield branches in an order where a branch's parent is
	// restacked before the branch itself (parents-first / trunk-first), and
	// must never include trunk.
	var toRestack []string
	switch {
	case opts.Only:
		// Just this branch, nothing else.
		if !g.IsTrunk(branch) {
			toRestack = []string{branch}
		}

	case opts.Downstack:
		// This branch plus its ancestors toward trunk — nothing upstack.
		// g.Downstack gives [branch, parent, ..., trunk] (child-first); reverse
		// it so parents restack before their children, and drop trunk.
		ds := g.Downstack(branch)
		for i := len(ds) - 1; i >= 0; i-- {
			if !g.IsTrunk(ds[i]) {
				toRestack = append(toRestack, ds[i])
			}
		}

	case opts.Upstack:
		// This branch plus everything upstack (its descendants).
		toRestack = g.UpstackTopo(branch)
		if !g.IsTrunk(branch) {
			toRestack = append([]string{branch}, toRestack...)
		}

	default:
		// No scope flag: the branch's straight lineage down to trunk, the
		// branch itself, and everything upstack — the union of --downstack and
		// --upstack. Siblings hanging off an ancestor are NOT restacked (only
		// `sr sync` sweeps every stack), which can leave them needing a
		// restack of their own.
		ds := g.Downstack(branch)
		for i := len(ds) - 1; i >= 0; i-- {
			if !g.IsTrunk(ds[i]) {
				toRestack = append(toRestack, ds[i])
			}
		}
		toRestack = append(toRestack, g.UpstackTopo(branch)...)
	}

	if opts.Within != nil {
		kept := toRestack[:0]
		for _, name := range toRestack {
			if opts.Within[name] {
				kept = append(kept, name)
			}
		}
		toRestack = kept
	}

	if len(toRestack) == 0 {
		if !c.Quiet {
			fmt.Println("Nothing to restack")
		}
		return nil
	}

	// A branch below the scope that was repointed and never replayed still
	// holds its old parents' commits. Replaying anything onto it in that
	// state makes git drop the commits it already contains as duplicates —
	// and they are then gone from both branches once it is finally replayed.
	// Such ancestors are prerequisites, whatever scope was asked for.
	if pending := pendingRepointedAncestors(g, toRestack); len(pending) > 0 {
		if !c.Quiet {
			fmt.Printf("Also restacking %s: repointed and not yet replayed, and everything above depends on it\n", strings.Join(pending, ", "))
		}
		toRestack = append(pending, toRestack...)
	}

	// Remember where we are.
	origBranch, _ := c.Git.CurrentBranch()

	// Freezing withdraws a branch from operations that sweep over it, not from
	// the user's direct instruction. Naming a branch as the subject of the
	// command is an explicit instruction, so it is exempt from the frozen wall
	// (ADR-0015).
	exempt := map[string]bool{}
	if !opts.Sweep && (opts.Branch != "" || opts.Only) {
		exempt[branch] = true
	}

	return restackBranches(c, toRestack, origBranch, opts.SkipBlocked, exempt)
}

// pendingRepointedAncestors returns the branches below scope's first branch,
// from the lowest one still marked Repointed upward (parents first), that are
// not already in scope. Empty when nothing below is waiting to be replayed.
func pendingRepointedAncestors(g *graph.Graph, scope []string) []string {
	inScope := make(map[string]bool, len(scope))
	for _, name := range scope {
		inScope[name] = true
	}
	lineage := g.Downstack(scope[0]) // scope[0], its parent, ..., trunk
	lowest := 0
	for i := 1; i < len(lineage); i++ {
		if b := g.Branches[lineage[i]]; b != nil && !b.IsTrunk && b.Repointed {
			lowest = i
		}
	}
	var out []string
	for i := lowest; i >= 1; i-- {
		if !inScope[lineage[i]] {
			out = append(out, lineage[i])
		}
	}
	return out
}

// skippedBranch records a branch that could not be cleanly restacked.
type skippedBranch struct {
	name   string
	reason string
}

// restackBranches performs the actual rebase of each branch onto its parent,
// in topological order (parents before children).
//
// When skipBlocked is true, a branch that cannot be cleanly restacked — because
// its worktree has uncommitted changes, or the rebase conflicts — is skipped
// along with every branch stacked on top of it, and the remaining independent
// branches are still restacked. When skipBlocked is false, the first conflict
// halts the operation: a merge conflict in the current worktree is saved so
// `sr continue` can resume it, and any other failure is returned as-is.
//
// A frozen branch is a wall for this operation regardless of skipBlocked
// (ADR-0015): it is not rebased, and neither is anything stacked on it, because
// replaying dependents onto a parent tip that was deliberately left in place is
// meaningless. Freezing is an intention rather than a failure, so it is always
// reported and never returns an error. Branches in exempt were named explicitly
// by the user and are restacked even when frozen.
func restackBranches(c *context.Context, branches []string, origBranch string, skipBlocked bool, exempt map[string]bool) error {
	g, err := c.Store.ReadGraph()
	if err != nil {
		return err
	}

	// Worktree root of the current process — branches checked out here are
	// rebased in place; branches checked out elsewhere are rebased in their
	// own worktree to avoid git's "already used by worktree" lock.
	curRoot := c.Git.Dir

	blocked := map[string]bool{} // branch -> its lineage cannot be restacked
	// Whether the current worktree can host a rebase at all, found out the
	// first time one is needed here and remembered: a rebase that runs leaves
	// the tree as clean as it found it, and one that is refused runs nothing.
	var curBlocked *string // nil = not yet checked; "" = clean; else the reason
	var restacked []string
	var skipped []skippedBranch
	current := 0 // already stacked on their parent's tip; nothing to do

	for i, name := range branches {
		b := g.Branches[name]
		if b == nil || b.IsTrunk {
			continue
		}

		// If an ancestor was blocked, this branch can't move either.
		if blocked[b.ParentBranchName] {
			blocked[name] = true
			skipped = append(skipped, skippedBranch{name, "stacked on a branch that was left unrestacked"})
			continue
		}

		// The frozen wall. Marking it blocked is what propagates the exclusion
		// up its lineage, reusing the same mechanism as a conflict.
		if b.Frozen && !exempt[name] {
			blocked[name] = true
			skipped = append(skipped, skippedBranch{name, "frozen"})
			continue
		}

		parentRev, err := c.Git.RevParse(b.ParentBranchName)
		if err != nil {
			return fmt.Errorf("cannot resolve parent %s: %w", b.ParentBranchName, err)
		}

		// Is the branch already built on the parent's current tip? Ask git
		// rather than comparing recorded revisions — the graph can be stale or
		// wrong, git's ancestry cannot. This also self-heals the recorded base:
		// if parentRev is an ancestor of the branch then, by definition, the
		// branch's own commits are exactly (parentRev, name].
		//
		// That inference holds only while the branch's parent *name* is
		// unchanged. Repointing it breaks the "by definition": a branch moved
		// down onto one of its own ancestors still has the new parent's tip in
		// its history, reached through the old parent, so ancestry proves
		// nothing about whether the intervening commits still need replaying.
		// Move and Reorder mark the branches they repoint, in the graph so
		// that the mark outlives a restack that was skipped, refused or
		// aborted, and such a branch opts out of the shortcut until replayed.
		if !b.Repointed && isStackedOn(c, name, parentRev) {
			b.ParentBranchRevision = parentRev
			if newRev, rerr := c.Git.RevParse(name); rerr == nil {
				b.BranchRevision = newRev
			}
			current++
			continue
		}

		// Determine which commits actually belong to this branch before moving
		// anything. Getting this wrong is what replays a parent's superseded
		// commits on top of its rewritten ones.
		base, err := resolveBase(c, name, b, g.IsTrunk(b.ParentBranchName))
		if err != nil {
			if skipBlocked {
				blocked[name] = true
				skipped = append(skipped, skippedBranch{name, "base commit could not be determined"})
				continue
			}
			return err
		}
		if base.Recovered() && !c.Quiet {
			fmt.Println(base.recoveryNote(name, b.ParentBranchName))
		}

		if !c.Quiet {
			fmt.Printf("Restacking %s onto %s\n", name, b.ParentBranchName)
		}

		if tip, terr := c.Git.RevParse(name); terr == nil {
			pinChildBases(c, g, name, tip)
		}

		wtPath, _ := c.Git.WorktreeForBranch(name)
		inOtherWorktree := wtPath != "" && !sameWorktree(wtPath, curRoot)

		if inOtherWorktree {
			// Rebase inside the worktree that holds the branch. We refuse to
			// touch a worktree with uncommitted changes.
			runner := *c.Git
			runner.Dir = wtPath

			if dirty, derr := runner.IsDirty(); derr != nil || dirty {
				reason := fmt.Sprintf("uncommitted changes in worktree %s", wtPath)
				if derr != nil {
					reason = fmt.Sprintf("could not inspect worktree %s: %v", wtPath, derr)
				}
				if skipBlocked {
					blocked[name] = true
					skipped = append(skipped, skippedBranch{name, reason})
					continue
				}
				_ = c.Store.WriteGraph(g)
				return fmt.Errorf("cannot restack %s: %s", name, reason)
			}

			if _, err := runner.RebaseOntoCaptured(b.ParentBranchName, base.SHA, name); err != nil {
				// A conflict in another worktree can't be resumed via
				// `sr continue` (rebase state lives in the shared git dir but
				// the rebase is in that worktree), so abort to leave it clean.
				files := runner.ConflictedFiles()
				_ = runner.RebaseAbort()
				reason := fmt.Sprintf("%s — restack manually in worktree %s", conflictReason(files), wtPath)
				if skipBlocked {
					blocked[name] = true
					skipped = append(skipped, skippedBranch{name, reason})
					continue
				}
				_ = c.Store.WriteGraph(g)
				return fmt.Errorf("cannot restack %s: %s", name, reason)
			}
		} else {
			// Git refuses to start a rebase over uncommitted changes to
			// tracked files, and that refusal is a precondition fatal, not a
			// resumable conflict — left to surface below it would abort the
			// whole run on the first branch that needed moving. Check first
			// and treat it like a dirty worktree elsewhere: skip under sync,
			// fail cleanly otherwise. Untracked files don't count; git rebases
			// over them, and so does this.
			if curBlocked == nil {
				reason := ""
				if dirty, derr := c.Git.HasUncommittedChanges(); derr != nil {
					reason = fmt.Sprintf("could not inspect worktree %s: %v", curRoot, derr)
				} else if dirty {
					reason = fmt.Sprintf("uncommitted changes in worktree %s", curRoot)
				}
				curBlocked = &reason
			}
			if *curBlocked != "" {
				if skipBlocked {
					blocked[name] = true
					skipped = append(skipped, skippedBranch{name, *curBlocked})
					continue
				}
				_ = c.Store.WriteGraph(g)
				return fmt.Errorf("cannot restack %s: %s", name, *curBlocked)
			}

			// Rebase: --onto <new parent tip> <old parent rev> <branch>
			if out, err := c.Git.RebaseOntoCaptured(b.ParentBranchName, base.SHA, name); err != nil {
				// A rebase can fail two ways: it PAUSED on a merge conflict (a
				// rebase is now in progress and `sr continue` can resume it), or
				// it never started at all (a precondition fatal). Only the
				// former is a genuine, resumable conflict.
				if !c.Git.IsRebaseInProgress() {
					if skipBlocked {
						// Nothing started, so the branch is exactly where it
						// was: leave it and its lineage, keep sweeping. The
						// up-front check can be out of date by now — a rebase
						// earlier in this run can leave tracked files modified
						// (filters, case-colliding paths) — so look again and
						// let the remaining branches here skip without each
						// provoking the same refusal.
						reason := "git refused to start the rebase: " + firstLine(out, err.Error())
						if dirty, derr := c.Git.HasUncommittedChanges(); derr == nil && dirty {
							reason = fmt.Sprintf("uncommitted changes in worktree %s", curRoot)
							curBlocked = &reason
						}
						blocked[name] = true
						skipped = append(skipped, skippedBranch{name, reason})
						continue
					}
					_ = c.Store.WriteGraph(g)
					return fmt.Errorf("cannot restack %s onto %s: %w", name, b.ParentBranchName, err)
				}
				// Genuine merge conflict in the current worktree.
				if skipBlocked {
					// The rebase is about to be aborted, so git's resolution
					// hints would mislead; the conflicted paths in the summary
					// are what the user can act on.
					files := c.Git.ConflictedFiles()
					_ = c.Git.RebaseAbort()
					blocked[name] = true
					skipped = append(skipped, skippedBranch{name, conflictReason(files)})
					continue
				}
				// The rebase stays paused for `sr continue`. Show which files
				// conflict, but not git's hints — they prescribe `git rebase
				// --continue`, which would finish the rebase behind stackr's
				// back and desync the graph.
				if !c.Quiet {
					for _, line := range conflictLines(out) {
						fmt.Println(line)
					}
				}
				// Persist what already succeeded before bailing out. Branches
				// earlier in the loop have genuinely moved, and dropping their
				// new revisions leaves the graph claiming a base that the branch
				// no longer sits on — so the NEXT restack replays commits the
				// branch already contains and conflicts for no reason.
				if werr := c.Store.WriteGraph(g); werr != nil {
					return werr
				}

				// Conflict — save state for `sr continue`.
				rs := &store.RebaseState{
					Operation:     "restack",
					OrigBranch:    origBranch,
					Pending:       branches[i+1:],
					Completed:     branches[:i],
					CurrentBranch: name,
				}
				_ = c.Store.WriteRebaseState(rs)
				return fmt.Errorf("conflict while restacking %s — resolve and run `sr continue`", name)
			}
		}

		// Update the graph with new revisions.
		newRev, err := c.Git.RevParse(name)
		if err != nil {
			return err
		}
		b.ParentBranchRevision = parentRev
		b.BranchRevision = newRev
		b.Repointed = false
		restacked = append(restacked, name)
	}

	// Write updated graph.
	if err := c.Store.WriteGraph(g); err != nil {
		return err
	}

	// Return to original branch. This can fail when a rebase in this run left
	// tracked files modified: git will not switch away over them. The summary
	// still stands — those branches did move — but ending on a different
	// branch than the run started on must not pass for success.
	var restoreErr error
	if origBranch != "" {
		if err := c.Git.CheckoutQuiet(origBranch); err != nil {
			if cur, _ := c.Git.CurrentBranch(); cur != origBranch {
				restoreErr = fmt.Errorf("restack finished, but could not return to %s (now on %s): %w", origBranch, cur, err)
			}
		}
	}

	if !c.Quiet {
		printRestackSummary(restacked, current, skipped, skipBlocked)
	}
	return restoreErr
}

// printRestackSummary closes the restack with an accounting of every branch
// the operation covered but did not print a "Restacking" line for. Only the
// rebased branches announce themselves in the loop above; a branch found
// already sitting on its parent's tip is skipped in silence, and in a long
// stack that silence is indistinguishable from the restack having stopped
// short — five branches vanish from the output and the user reads it as a
// partial restack. So the count of already-current branches is always stated
// whenever there were any.
//
// Frozen branches are reported whether or not skipBlocked is set: an
// operation that quietly treats one branch differently from its neighbours
// is indistinguishable from a bug (ADR-0015). Other skips are only reported
// under skipBlocked, because without it the first one halted the operation
// with an error that already said so.
func printRestackSummary(restacked []string, current int, skipped []skippedBranch, skipBlocked bool) {
	reportSkipped := len(skipped) > 0 && (skipBlocked || anyFrozen(skipped))
	if current == 0 && !reportSkipped {
		return
	}

	var line string
	switch {
	case len(restacked) == 0 && !reportSkipped:
		line = fmt.Sprintf("Nothing to restack: %s already up to date", plural(current, "branch", "branches"))
	case len(restacked) == 0:
		line = fmt.Sprintf("Nothing restacked; %s already up to date", plural(current, "branch", "branches"))
	default:
		line = fmt.Sprintf("Restacked %s", plural(len(restacked), "branch", "branches"))
		if current > 0 {
			line += fmt.Sprintf("; %d already up to date", current)
		}
	}
	if reportSkipped {
		line += fmt.Sprintf("; left %d unrestacked:", len(skipped))
	}
	fmt.Println(line)
	if reportSkipped {
		for _, s := range skipped {
			fmt.Printf("  - %s (%s)\n", s.name, s.reason)
		}
	}
}

// plural renders a count with the right noun form: "1 branch", "3 branches".
func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// firstLine returns the first non-blank line of s, or fallback when there is
// none.
func firstLine(s, fallback string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return fallback
}

// conflictReason words a merge conflict for the restack summary, naming the
// files when git reported them.
func conflictReason(files []string) string {
	if len(files) == 0 {
		return "merge conflict"
	}
	return "merge conflict in " + strings.Join(files, ", ")
}

// conflictLines keeps the lines of a failed rebase's output that tell the user
// what conflicted — git's "CONFLICT (...)" reports and the commit it could not
// apply — and drops the auto-merge chatter and the `git rebase --continue`
// hints, which stackr's own guidance supersedes.
func conflictLines(out string) []string {
	var keep []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "CONFLICT") || strings.HasPrefix(line, "error: could not apply") {
			keep = append(keep, line)
		}
	}
	return keep
}

func anyFrozen(skipped []skippedBranch) bool {
	for _, s := range skipped {
		if s.reason == "frozen" {
			return true
		}
	}
	return false
}

// sameWorktree reports whether two worktree paths refer to the same directory,
// tolerating trailing slashes and symlinked paths.
func sameWorktree(a, b string) bool {
	if a == b {
		return true
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, aerr := filepath.EvalSymlinks(ca)
	rb, berr := filepath.EvalSymlinks(cb)
	return aerr == nil && berr == nil && ra == rb
}
