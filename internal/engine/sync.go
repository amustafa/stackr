package engine

import (
	"fmt"
	"sort"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/ui"
)

// SyncOpts controls sync behavior.
type SyncOpts struct {
	Restack bool
	Clean   bool
	All     bool
}

// Sync fetches trunk from remote, rebases onto it, restacks, and cleans merged branches.
func Sync(c *context.Context, opts SyncOpts) error {
	g, err := c.Store.ReadGraph()
	if err != nil {
		return err
	}
	cfg, err := c.Store.ReadConfig()
	if err != nil {
		return err
	}

	trunk := g.TrunkName()
	origBranch, _ := c.Git.CurrentBranch()

	// Fetch from remote.
	if !c.Quiet {
		fmt.Printf("Fetching from %s...\n", cfg.Remote)
	}
	if err := c.Git.FetchPrune(cfg.Remote); err != nil {
		return fmt.Errorf("fetch failed: %w", err)
	}

	// Pull shared metadata (best-effort).
	TryPullMeta(c)

	// Bring trunk up to date, without claiming it in this worktree.
	oldTrunkRev, _ := c.Git.RevParse(trunk)
	if err := fastForwardTrunk(c, cfg.Remote, trunk); err != nil {
		return err
	}

	// Update trunk revision in graph.
	trunkRev, err := c.Git.RevParse(trunk)
	if err != nil {
		return err
	}
	g.Branches[trunk].BranchRevision = trunkRev

	// Say what the fetch changed in the user's terms — how far trunk moved —
	// rather than letting git narrate ref updates and a fast-forward diffstat.
	if !c.Quiet {
		fmt.Println(trunkDeltaLine(c, trunk, oldTrunkRev, trunkRev))
	}

	// Clean up merged branches, asking the operator first when there is one
	// to ask; --clean deletes without prompting. Each deletion is reported
	// with the evidence that justified it, so a branch that disappears on the
	// unprompted path never does so unexplained.
	cleaned := cleanMergedBranches(c, g, trunk, c.Interactive && !opts.Clean)
	for _, cb := range cleaned {
		if !c.Quiet {
			fmt.Printf("Deleted %s (%s)\n", cb.Name, cb.Reason)
		}
	}

	if err := c.Store.WriteGraph(g); err != nil {
		return err
	}

	// Restack all stacks. Restack narrates each move and closes with a
	// summary of its own, so no header is needed here.
	if opts.Restack || opts.All {
		if err := Restack(c, RestackOpts{Branch: trunk, SkipBlocked: true}); err != nil {
			return err
		}
	}

	// Return to original branch if it still exists.
	if origBranch != "" && origBranch != trunk {
		if g.Has(origBranch) {
			// Sync no longer parks this worktree on trunk, so usually we never
			// left. Only check out when something downstream (restack) moved us.
			if cur, cerr := c.Git.CurrentBranch(); cerr != nil || cur != origBranch {
				_ = c.Git.CheckoutQuiet(origBranch)
			}
		} else if !c.Quiet {
			// origBranch was cleaned up as merged, so cleanMergedBranches
			// vacated this worktree off it — a process can't safely delete the
			// directory it's executing in. Surface that so a worktree that
			// existed only for this branch doesn't sit forgotten as a stray
			// checkout.
			if gitDir, derr := c.Git.GitDir(); derr == nil {
				if commonDir, cerr := c.Git.GitCommonDir(); cerr == nil && gitDir != commonDir {
					fmt.Printf("Note: %s was cleaned up as merged; this worktree no longer holds a tracked branch. Remove it with `sr worktree remove` if you no longer need it.\n", origBranch)
				}
			}
		}
	}

	if !c.Quiet {
		fmt.Println("Sync complete")
	}
	return nil
}

// trunkDeltaLine reports how far trunk advanced during this sync.
func trunkDeltaLine(c *context.Context, trunk, oldRev, newRev string) string {
	if oldRev == "" || oldRev == newRev {
		return fmt.Sprintf("%s is up to date", trunk)
	}
	n, err := c.Git.CountCommits(oldRev, newRev)
	if err != nil {
		return fmt.Sprintf("%s updated", trunk)
	}
	return fmt.Sprintf("%s: %s", trunk, plural(n, "new commit", "new commits"))
}

// fastForwardTrunk brings the local trunk ref up to date with the remote.
//
// Where trunk is checked out decides how. Checking it out unconditionally — what
// sync used to do — fails outright whenever another worktree already holds it,
// and that is the ordinary shape of a stackr repo: the main checkout sits on
// trunk while feature branches live in worktrees. Running `sr sync` from one of
// those worktrees died on git's "already used by worktree" before it fetched,
// restacked, or cleaned anything up.
func fastForwardTrunk(c *context.Context, remote, trunk string) error {
	remoteTrunk := remote + "/" + trunk

	// Trunk is checked out right here: an ff-only merge moves the ref and this
	// working tree together.
	if cur, err := c.Git.CurrentBranch(); err == nil && cur == trunk {
		if err := c.Git.RunGit("merge", "--quiet", "--ff-only", remoteTrunk); err != nil {
			return fmt.Errorf("could not fast-forward %s: %w", trunk, err)
		}
		return nil
	}

	// Another worktree holds trunk. Git refuses to update a ref checked out
	// elsewhere, so the merge has to run over there — the same way restack
	// rebases a branch inside the worktree that owns it.
	//
	// A failure here stops the sync rather than continuing on a stale trunk.
	// Everything downstream measures against trunk — which branches have landed,
	// what the stack rebases onto — so proceeding would quietly do less than the
	// user asked for and report success. Better to say why and let them clear
	// the blocking worktree.
	if wtPath, werr := c.Git.WorktreeForBranch(trunk); werr == nil && wtPath != "" && !sameWorktree(wtPath, c.Git.Dir) {
		runner := *c.Git
		runner.Dir = wtPath
		if err := runner.RunGit("merge", "--quiet", "--ff-only", remoteTrunk); err != nil {
			return fmt.Errorf("could not fast-forward %s in worktree %s: %w", trunk, wtPath, err)
		}
		return nil
	}

	// Trunk is checked out nowhere: fast-forward the ref in place, no checkout
	// at all. Fetching from "." reuses the remote-tracking ref updated by the
	// fetch above and keeps fast-forward-only semantics — a diverged trunk still
	// errors rather than being silently reset.
	if err := c.Git.RunGit("fetch", "--quiet", ".", remoteTrunk+":"+trunk); err != nil {
		return fmt.Errorf("could not fast-forward %s: %w", trunk, err)
	}
	return nil
}

// cleanMergedBranches removes branches whose work has landed on trunk.
//
// Ancestry alone is not enough. GitHub's "Squash and merge" and "Rebase and
// merge" rewrite the commits as they land, so the branch never becomes an
// ancestor of trunk and an ancestry test reports "not merged" forever. Those
// branches then survive into the restack below, which replays commits trunk
// already contains — producing a conflict on every commit, or a silent
// duplicate. That is the single most common way a stack gets mangled by sync.
//
// So a ladder of tests, cheapest and most authoritative first.
//
// Deleting a branch is the most destructive thing sync does, so when confirm
// is set every deletion is offered to the operator first, with the evidence
// that nominated it; declining leaves the branch tracked. Confirmation also
// unlocks a second candidate class: branches whose PR was closed WITHOUT
// merging. Those hold commits that exist on no other ref, so they are only
// ever deleted with explicit consent — never on the unprompted path.
func cleanMergedBranches(c *context.Context, g *graph.Graph, trunk string, confirm bool) []cleanedBranch {
	// One batched query instead of one `gh pr view` per branch. Best-effort:
	// offline, or without gh, we fall through to the local patch-id test.
	mergedPRs, forgeAnswered := mergedHeads(c.Git.Dir)

	closedPRs := map[string]int{}
	if confirm {
		closedPRs = closedUnmergedHeads(c.Git.Dir)
	}

	// A merged or closed PR is a claim about a head NAME, and a name outlives
	// the PR: reordering a GitHub stack closes a branch's PR as merged and the
	// branch carries on under a new one. While any PR for the name is open the
	// branch is live, whatever its earlier PRs say. Unknown counts as open —
	// refusing to delete is the safe direction to be wrong in.
	//
	// Such a branch is withdrawn from cleanup altogether, not merely struck
	// from the forge's maps: the local tests below (ancestry, patch
	// equivalence) know nothing of PRs and would still nominate it.
	keep := map[string]bool{}
	for name := range g.Branches {
		old := mergedPRs[name]
		if old == 0 {
			old = closedPRs[name]
		}
		if old == 0 {
			continue
		}
		open, answered := openPRForHead(c.Git.Dir, name)
		if answered && open == 0 {
			continue
		}
		keep[name] = true
		if c.Quiet {
			continue
		}
		if answered {
			fmt.Printf("Keeping %s: PR #%d is finished, but PR #%d for the same branch is still open\n", name, old, open)
		} else {
			fmt.Printf("Keeping %s: PR #%d is finished, but GitHub did not say whether the branch has another open PR\n", name, old)
		}
	}

	// Sort for deterministic output and stable parent-before-child removal.
	names := make([]string, 0, len(g.Branches))
	for name, b := range g.Branches {
		if !b.IsTrunk {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	var cleaned []cleanedBranch
	for _, name := range names {
		b := g.Branches[name]
		if b == nil {
			continue // already removed as part of an earlier reparent
		}
		if keep[name] {
			continue
		}

		reason, landed := branchHasLanded(c, name, b, trunk, mergedPRs, forgeAnswered)
		if !landed {
			// Not landed — possibly still a candidate, if its PR was closed
			// without merging. A head name can carry both an old closed PR
			// and a newer merged one; the merged claim wins and was already
			// handled above.
			if closedPRs[name] == 0 || mergedPRs[name] != 0 {
				continue
			}
			reason = fmt.Sprintf("PR #%d was closed without merging; its commits are NOT on %s", closedPRs[name], trunk)
		}

		if confirm {
			ok, err := confirmDelete(fmt.Sprintf("Delete %s? — %s", name, reason))
			if err != nil || !ok {
				continue
			}
		}

		// Children are about to be reparented onto this branch's tip, which
		// becomes their base. Take the tip from git, not from the graph: a
		// stale BranchRevision here would hand every child a wrong base.
		if tip, err := c.Git.RevParse(name); err == nil {
			b.BranchRevision = tip
		}

		// A branch checked out anywhere can't be force-deleted — git refuses —
		// and even where it could, the worktree would be left behind as a
		// checkout of a branch that no longer exists in the graph. Which
		// worktree holds it decides what to do about that.
		//
		// Every failure below leaves the branch tracked and bails out. Git has
		// to let go of the branch before the graph does: reporting it cleaned
		// while git still holds it strands it — dropped from the graph, alive on
		// disk, restacked by nothing, and invisible to `sr log`.
		if wtPath, werr := c.Git.WorktreeForBranch(name); werr == nil && wtPath != "" {
			mainRoot, _ := deleteMainRoot(c)
			switch {
			case sameWorktree(wtPath, c.Git.Dir):
				// The worktree we're running from. A process can't delete the
				// directory it is executing in, so vacate the branch instead of
				// removing the worktree.
				if _, err := vacateOntoTrunk(c, c.Git.Dir, trunk); err != nil {
					if !c.Quiet {
						fmt.Printf("Note: %s is merged but checked out here and could not be vacated (%v); leaving the branch in place\n", name, err)
					}
					continue
				}
			case mainRoot != "" && sameWorktree(wtPath, mainRoot):
				// The main checkout. It can't be removed, only moved: park it on
				// trunk so git releases the branch. Uncommitted work there rides
				// along with the checkout, or git refuses and the branch stays.
				detached, err := vacateOntoTrunk(c, wtPath, trunk)
				if err != nil {
					if !c.Quiet {
						fmt.Printf("Note: %s is merged but checked out in the main checkout at %s and could not be vacated (%v); leaving the branch in place\n", name, wtPath, err)
					}
					continue
				}
				if !c.Quiet {
					fmt.Println(vacatedMessage("main checkout", wtPath, name, trunk, detached))
				}
			default:
				if rmErr := c.Git.WorktreeRemove(wtPath); rmErr != nil {
					if !c.Quiet {
						fmt.Printf("Note: could not remove worktree %s for merged branch %s (%v); leaving it in place\n", wtPath, name, rmErr)
					}
					continue
				}
				if !c.Quiet {
					fmt.Printf("Removed worktree for merged branch %s: %s\n", name, wtPath)
				}
			}
		}

		if err := c.Git.DeleteBranchQuiet(name); err != nil {
			if !c.Quiet {
				fmt.Printf("Note: %s is merged but could not be deleted (%v); leaving it tracked\n", name, err)
			}
			continue
		}

		// Only now that git has released the branch may it leave the graph.
		// RemoveBranch reparents children onto the BranchRevision set above, and
		// can only fail for a branch that is missing or trunk — neither reachable
		// here, since trunk is filtered out of names.
		//
		// That tip is the right base only for a child still built on it. A
		// forge that rebuilds the child onto the squash commit as the parent
		// lands (GitHub's stacked-PR behaviour) leaves the child containing
		// neither the deleted tip nor its old recorded base, so hand each
		// child's base through reconcileBase rather than trusting RemoveBranch's
		// pure-graph guess — otherwise the record points at a commit no live
		// ref reaches and the next restack stops on it.
		children := append([]string(nil), b.Children...)
		oldBases := make(map[string]string, len(children))
		for _, child := range children {
			if cb := g.Branches[child]; cb != nil {
				oldBases[child] = cb.ParentBranchRevision
			}
		}
		if err := g.RemoveBranch(name); err != nil {
			continue
		}
		for _, child := range children {
			note := reconcileBase(c, g, child, "after "+name+" was deleted", b.BranchRevision, oldBases[child])
			if note != "" && !c.Quiet {
				fmt.Println(note)
			}
		}

		// A recreated branch of the same name must start with no claim on the
		// remote (ADR-0014).
		_ = c.Store.DeletePushRecordsForBranch(name)
		cleaned = append(cleaned, cleanedBranch{Name: name, Reason: reason})
	}
	return cleaned
}

// cleanedBranch is a branch sync deleted, with the evidence that justified it.
type cleanedBranch struct {
	Name   string
	Reason string
}

// branchHasLanded reports whether a branch's work is already present on trunk,
// by whichever merge strategy was used. The reason names the evidence, in
// words fit for a deletion prompt; it is empty when the branch has not landed.
func branchHasLanded(c *context.Context, name string, b *graph.BranchState, trunk string, mergedPRs map[string]int, forgeAnswered bool) (string, bool) {
	base, baseErr := resolveBase(c, name, b, b.ParentBranchName == trunk)

	// A branch with no commits of its own has not landed — it is simply empty.
	// Ancestry alone would call it merged, because its tip IS its parent's tip,
	// and sync would delete the branch the user created five seconds ago.
	if baseErr == nil {
		if has, err := c.Git.HasCommitsSince(base.SHA, name); err == nil && !has {
			return "", false
		}
	}

	ancestor, _ := c.Git.IsMergedInto(name, trunk)

	// A parked branch — tracked but never seen to hold a commit of its own,
	// which the graph records as a tip still equal to its base — can drift
	// along trunk when the user fast-forwards or resets it outside sr. Git
	// then shows a tip that is an ancestor of trunk, and the emptiness check
	// above is blind to it: against the stale recorded base, the "commits
	// since base" are trunk's own history, not the branch's. Every test below
	// would ratify that as a merge; the graph is the only witness that there
	// was never anything to land.
	if ancestor && b.BranchRevision == b.ParentBranchRevision {
		return "", false
	}

	// 1. Plain ancestry — a merge commit or fast-forward merge.
	if ancestor {
		return "already contained in " + trunk, true
	}

	// 2. The forge says the PR merged. Authoritative for squash and rebase
	//    merges, which rewrite commits and defeat every local test.
	if n := mergedPRs[name]; n != 0 {
		return fmt.Sprintf("PR #%d merged", n), true
	}

	// When the forge answered, its "not merged" is as authoritative as its
	// "merged", and the patch-equivalence fallbacks below are pure waste: they
	// scan every trunk commit since the branch's base, for every tracked
	// branch, on every sync — which balloons to minutes once branches sit
	// unrestacked behind an active trunk. Stop here instead. The cost is a
	// branch whose PR fell out of the query's 200-most-recently-updated
	// window: it stays tracked until gh is unavailable or the branch is
	// deleted by hand, but ancestry (test 1) still catches non-rewriting
	// merges of any age.
	if forgeAnswered {
		return "", false
	}

	// 3. Local fallback: every commit the branch owns already has a
	//    patch-equivalent commit on trunk. This needs a trustworthy base to
	//    know which commits the branch owns, so an unresolvable base means
	//    "not merged" — refusing to delete is the safe direction to be wrong in.
	if baseErr != nil {
		return "", false
	}
	if landed, err := c.Git.AllCommitsUpstream(trunk, name, base.SHA); err == nil && landed {
		return "every commit already has an equivalent on " + trunk, true
	}

	// 4. Local fallback for a squash merge: git cherry (used above) compares
	//    patch IDs one commit at a time, so it can't see a squash merge that
	//    collapsed this branch's several commits into trunk's one. Compare the
	//    branch's combined diff against each trunk commit's diff instead.
	if landed, err := c.Git.SquashMergedUpstream(trunk, name, base.SHA); err == nil && landed {
		return "its combined diff matches a commit on " + trunk, true
	}
	return "", false
}

// confirmDelete asks the operator to approve one branch deletion. A variable
// so tests can answer without a terminal.
var confirmDelete = ui.Confirm

// closedUnmergedHeads finds branches whose PR closed without merging. A
// variable so tests can supply candidates without a GitHub remote.
var closedUnmergedHeads = ghClosedUnmergedHeadBranches

// mergedHeads finds branches with a merged PR, and openPRForHead the open PR
// for one branch. Variables so tests can answer without a GitHub remote.
var (
	mergedHeads   = ghMergedHeadBranches
	openPRForHead = ghOpenPRForHead
)
