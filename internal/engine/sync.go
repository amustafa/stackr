package engine

import (
	"errors"
	"fmt"
	"sort"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
	"github.com/amustafa/stackr/internal/ui"
)

// SyncOpts controls sync behavior.
type SyncOpts struct {
	Restack bool
	Clean   bool
	All     bool

	// Stack limits the sync to the current branch's stack — its lineage down
	// to trunk and everything stacked on it. Trunk is still fetched and
	// fast-forwarded, since the stack is rebased onto it.
	Stack bool

	// Update brings new remote commits down into local branches without
	// asking, the way Clean deletes without asking.
	Update bool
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

	if opts.Stack && opts.All {
		return fmt.Errorf("--stack and --all are mutually exclusive")
	}
	var scope map[string]bool
	if opts.Stack {
		if !g.Has(origBranch) || g.IsTrunk(origBranch) {
			return fmt.Errorf("--stack needs a tracked branch checked out; %q is not one", origBranch)
		}
		scope = map[string]bool{}
		for _, name := range stackOf(g, origBranch) {
			scope[name] = true
		}
	}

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
	cleaned, err := cleanMergedBranchesIn(c, g, trunk, c.Interactive && !opts.Clean, scope)
	if err != nil {
		return err
	}
	for _, cb := range cleaned {
		if !c.Quiet {
			fmt.Printf("Deleted %s (%s)\n", cb.Name, cb.Reason)
		}
	}

	if err := c.Store.WriteGraph(g); err != nil {
		return err
	}

	// Bring down what others pushed onto our branches before restacking, so
	// the restack carries it up the stack in the same pass.
	if err := updateFromRemote(c, g, cfg, scope, opts.Update); err != nil {
		return err
	}

	// Restack all stacks, or with --stack only the current one. Restack
	// narrates each move and closes with a summary of its own, so no header is
	// needed here.
	if opts.Restack || opts.All {
		// From a stack branch, restack's default reach — the lineage down to
		// trunk plus everything upstack — is exactly the stack. If cleanup
		// deleted the branch we started on, the tops of what is left of the
		// stack reach the same branches between them.
		//
		// Within holds every one of those restacks to the stack as it was
		// when sync started: a surviving ancestor may have other children,
		// and they were never part of what was asked for.
		//
		// Sweep keeps the frozen wall standing: the target only sets the
		// reach, and nobody named it as a branch to move.
		targets := []string{trunk}
		if opts.Stack {
			targets = []string{origBranch}
			if !g.Has(origBranch) {
				targets = stackTops(g, scope)
			}
		}
		for _, target := range targets {
			if err := Restack(c, RestackOpts{Branch: target, SkipBlocked: true, Within: scope, Sweep: true}); err != nil {
				return err
			}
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
//
// Every question is asked before anything is deleted. Ctrl-C at any prompt
// therefore cancels the whole cleanup with nothing changed, including the
// branches already answered "yes" to; it returns ErrSyncCancelled. Answering
// "no" declines that one branch and moves on.
func cleanMergedBranches(c *context.Context, g *graph.Graph, trunk string, confirm bool) ([]cleanedBranch, error) {
	return cleanMergedBranchesIn(c, g, trunk, confirm, nil)
}

// cleanMergedBranchesIn is cleanMergedBranches limited to the branches in
// only; nil means every tracked branch.
func cleanMergedBranchesIn(c *context.Context, g *graph.Graph, trunk string, confirm bool, only map[string]bool) ([]cleanedBranch, error) {
	// One batched lookup of exactly the tracked branches, instead of one
	// `gh pr view` per branch. Best-effort: offline, or without gh, the view
	// is empty and everything falls through to the local tests.
	prInfo, _ := c.Store.ReadPRInfo()
	forge := surveyForge(c, g, prInfo, confirm)

	// The same answer keeps the cached PR state honest, so `sr log` stops
	// showing a PR as open long after it merged. Applied to the file as it is
	// now, not to the copy read before the survey: a submit in another
	// worktree may have added to it while GitHub was being asked.
	_ = c.Store.UpdatePRInfo(func(latest *store.PRInfo) bool {
		return refreshPRStates(latest, forge)
	})

	// Closed-without-merging PRs are acted on only with the operator there
	// to consent, whichever source reported them.
	closedPR := func(name string) *forgePR {
		if !confirm {
			return nil
		}
		return forge.closed[name]
	}

	// A merged or closed PR is a claim about a head NAME, and a name outlives
	// the PR: reordering a GitHub stack closes a branch's PR as merged and the
	// branch carries on under a new one. While any PR for the name is open the
	// branch is live, whatever its earlier PRs say. Unknown counts as open —
	// refusing to delete is the safe direction to be wrong in.
	//
	// Such a branch is withdrawn from cleanup altogether, not merely struck
	// from the forge's verdicts: the local tests below (ancestry, patch
	// equivalence) know nothing of PRs and would still nominate it.
	keep := map[string]bool{}
	for name, b := range g.Branches {
		if b.IsTrunk || (only != nil && !only[name]) {
			continue
		}
		open, unknown := forge.open[name], forge.openUnknown[name]
		if open == nil && !unknown {
			continue
		}
		keep[name] = true

		// Worth a line only when a finished PR would otherwise have put the
		// branch up for deletion; a branch that is simply under review is not
		// news.
		finished := forge.merged[name]
		if finished == nil {
			finished = closedPR(name)
		}
		if finished == nil || c.Quiet {
			continue
		}
		if open != nil {
			fmt.Printf("Keeping %s: PR #%d is finished, but PR #%d for the same branch is still open\n", name, finished.Number, open.Number)
		} else {
			fmt.Printf("Keeping %s: PR #%d is finished, but GitHub did not say whether the branch has another open PR\n", name, finished.Number)
		}
	}

	// Sort for deterministic output and stable parent-before-child removal.
	names := make([]string, 0, len(g.Branches))
	for name, b := range g.Branches {
		if !b.IsTrunk && (only == nil || only[name]) {
			names = append(names, name)
		}
	}
	sort.Strings(names)

	// First decide, and ask: nothing is touched until every answer is in.
	type approval struct {
		name, reason, judgedTip string
		// parent is what the branch was stacked on when it was judged.
		parent string
	}
	var approved []approval
	for _, name := range names {
		b := g.Branches[name]
		if keep[name] {
			continue
		}

		// The verdict below is about the branch as it stands at this commit,
		// and so is the operator's consent. The deletion is tied to it: a
		// commit landing on the branch afterwards, from another worktree,
		// was never judged.
		judgedTip, err := c.Git.RevParse(name)
		if err != nil {
			continue
		}

		// A merged PR proves its own commits landed, not the branch's: the
		// claim only stands if the PR accounts for everything on the local
		// branch. When it does not, the PR's word is set aside — for the
		// merge and for "not merged" alike — and the local tests decide.
		mergedPRs := map[string]int{}
		forgeKnows := forge.knowsNotMerged(name)
		beyond := ""
		if pr := forge.merged[name]; pr != nil {
			if beyond = workBeyondPR(c, name, b, trunk, pr, "merged"); beyond == "" {
				mergedPRs[name] = pr.Number
			} else {
				forgeKnows = false
			}
		}

		reason, landed := branchHasLanded(c, name, b, trunk, mergedPRs, forgeKnows)
		if !landed {
			if beyond != "" {
				if !c.Quiet {
					fmt.Printf("Keeping %s: %s\n", name, beyond)
				}
				continue
			}
			// Not landed — possibly still a candidate, if its PR was closed
			// without merging. A head name can carry both an old closed PR
			// and a newer merged one; the merged claim wins and was already
			// handled above.
			closed := closedPR(name)
			if closed == nil || forge.merged[name] != nil {
				continue
			}
			// The offer cites the PR, so the PR must be about this work: a
			// branch recreated under an old name, or grown since the PR
			// closed, is not what that PR held.
			if workBeyondPR(c, name, b, trunk, closed, "was closed") != "" {
				continue
			}
			reason = fmt.Sprintf("PR #%d was closed without merging; its commits are NOT on %s", closed.Number, trunk)
		}

		// The fallback asked about open PRs only for branches with a finished
		// one. This branch is about to be put up for deletion on other
		// evidence, so ask now; unknown still counts as open.
		forge.askOpen(name)
		if open, unknown := forge.open[name], forge.openUnknown[name]; open != nil || unknown {
			if !c.Quiet {
				if open != nil {
					fmt.Printf("Keeping %s: %s, but PR #%d for the branch is still open\n", name, reason, open.Number)
				} else {
					fmt.Printf("Keeping %s: %s, but GitHub did not say whether the branch has an open PR\n", name, reason)
				}
			}
			continue
		}

		if confirm {
			ok, err := confirmDelete(fmt.Sprintf("Delete %s? — %s", name, reason))
			if errors.Is(err, ui.ErrInterrupted) {
				return nil, ErrSyncCancelled
			}
			if err != nil || !ok {
				continue
			}
		}
		approved = append(approved, approval{name, reason, judgedTip, b.ParentBranchName})
	}

	// Then delete.
	var cleaned []cleanedBranch
	for _, pick := range approved {
		name, reason, judgedTip := pick.name, pick.reason, pick.judgedTip
		b := g.Branches[name]
		if b == nil {
			continue
		}

		// The verdict was reached with the branch's parent still in place.
		// If a deletion above has since moved it onto another base, it may
		// now hold no commits of its own — and an empty branch has not
		// landed, it is merely empty (see branchHasLanded). Ask that again
		// against the base it has now.
		if b.ParentBranchName != pick.parent {
			if base, err := resolveBase(c, name, b, b.ParentBranchName == trunk); err == nil {
				if has, err := c.Git.HasCommitsSince(base.SHA, name); err == nil && !has {
					if !c.Quiet {
						fmt.Printf("Keeping %s: with %s deleted it has no commits of its own\n", name, pick.parent)
					}
					continue
				}
			}
		}

		// Children are about to be reparented onto this branch's tip, which
		// becomes their base. Take the tip from git, not from the graph: a
		// stale BranchRevision here would hand every child a wrong base.
		b.BranchRevision = judgedTip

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

		deleted, err := c.Git.DeleteBranchAt(name, judgedTip)
		if err != nil {
			if !c.Quiet {
				fmt.Printf("Note: %s is merged but could not be deleted (%v); leaving it tracked\n", name, err)
			}
			continue
		}
		if !deleted {
			if !c.Quiet {
				fmt.Printf("Note: %s changed while sync was deciding (it was at %.7s); leaving it tracked — run `sr sync` again\n", name, judgedTip)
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
		c.Git.ForgetOwnPushes(name)
		done := cleanedBranch{Name: name, Reason: reason}
		if prInfo != nil {
			if pr := prInfo.Branches[name]; pr != nil {
				done.recordedPR = pr.Number
			}
		}
		cleaned = append(cleaned, done)
	}

	// Nor may it inherit the deleted branch's PR: that record would have the
	// next sync ask GitHub about a PR the new branch never had.
	if len(cleaned) > 0 {
		_ = c.Store.UpdatePRInfo(func(latest *store.PRInfo) bool {
			return dropPRRecords(latest, cleaned)
		})
	}
	return cleaned, nil
}

// ErrSyncCancelled is returned when the operator interrupts sync's deletion
// prompts.
var ErrSyncCancelled = errors.New("sync cancelled — no branches were deleted and nothing was restacked")

// ErrSyncUpdateCancelled is returned when the operator interrupts a prompt
// about bringing remote commits down. Cleanup has already run by then, so it
// promises nothing about deletions: only that sync went no further.
var ErrSyncUpdateCancelled = errors.New("sync cancelled — branches already deleted or updated stay that way; nothing was restacked")

// cleanedBranch is a branch sync deleted, with the evidence that justified it.
type cleanedBranch struct {
	Name   string
	Reason string
	// recordedPR is the PR number pr_info.json held for the branch when sync
	// read it, or 0 if it held none.
	recordedPR int
}

// dropPRRecords removes the PR records of the branches sync deleted from
// latest, and reports whether it removed any. A record goes only if it is
// still the one the deleted branch had. The name may have been reused while
// sync sat at a prompt — recreated in another worktree and submitted — and a
// record for a different PR, or one that appeared where there was none,
// belongs to that new branch.
func dropPRRecords(latest *store.PRInfo, cleaned []cleanedBranch) bool {
	changed := false
	for _, cb := range cleaned {
		if cb.recordedPR == 0 {
			continue
		}
		if pr := latest.Branches[cb.Name]; pr != nil && pr.Number == cb.recordedPR {
			delete(latest.Branches, cb.Name)
			changed = true
		}
	}
	return changed
}

// branchHasLanded reports whether a branch's work is already present on trunk,
// by whichever merge strategy was used. The reason names the evidence, in
// words fit for a deletion prompt; it is empty when the branch has not landed.
//
// mergedPRs holds the merged PRs the caller vouches for, by branch name.
// forgeKnows says the forge's silence about this branch is itself an answer:
// it was asked about the branch and no PR for it merged.
func branchHasLanded(c *context.Context, name string, b *graph.BranchState, trunk string, mergedPRs map[string]int, forgeKnows bool) (string, bool) {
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

	// When the forge answered for this branch, its "not merged" is as
	// authoritative as its "merged", and the patch-equivalence fallbacks below
	// are pure waste: they scan every trunk commit since the branch's base,
	// for every tracked branch, on every sync — which balloons to minutes
	// once branches sit unrestacked behind an active trunk. Stop here instead.
	//
	// That holds only for an answer that covers the branch. The normal lookup
	// asks about every tracked branch by name, so it does. The capped recent
	// list it falls back to does not once it is cut off: a PR that merged
	// before its last row is absent, not unmerged, and the fallbacks run —
	// slow, but the alternative is a squash-merged branch that stays tracked
	// forever.
	if forgeKnows {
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
