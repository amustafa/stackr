package engine

import (
	"fmt"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
)

// FoldOpts holds options for folding.
type FoldOpts struct {
	// KeepName keeps the current branch — its name, description, and context —
	// as the survivor, and removes the parent. Without it the parent survives
	// and the current branch is removed.
	KeepName bool
}

// Fold combines the current branch with its parent into one branch holding
// both sets of commits, parent's first, then the current branch's.
//
// Given A -> B (b1, b2) -> C (c1, c2) -> D, folding C yields
// A -> B (b1, b2, c1, c2) -> D; with KeepName it yields
// A -> C (b1, b2, c1, c2) -> D. Either way the commits are carried over
// as they are, not squashed: the survivor's tip is C's tip. If C is not
// built on B's current tip it is restacked first, so a conflict surfaces
// here and never inside a half-done fold.
//
// Children of the removed branch are reparented to the survivor. The
// current branch's children already sit on the survivor's tip; the parent's
// other children sit on a commit inside the survivor and are reported as
// needing a restack.
func Fold(c *context.Context, opts FoldOpts) error {
	g, err := c.Store.ReadGraph()
	if err != nil {
		return err
	}

	current, err := c.Git.CurrentBranch()
	if err != nil {
		return err
	}

	if g.IsTrunk(current) {
		return fmt.Errorf("cannot fold trunk")
	}

	b := g.Branches[current]
	if b == nil {
		return fmt.Errorf("branch %q not tracked", current)
	}

	parent := b.ParentBranchName
	pb := g.Branches[parent]
	if pb == nil {
		return fmt.Errorf("parent %q of %s not tracked", parent, current)
	}
	if pb.IsTrunk {
		return fmt.Errorf("cannot fold %s into trunk — submit and merge it instead", current)
	}
	// Folding rewrites the parent's tip, which is exactly what freezing asks
	// not to happen (ADR-0015). The parent was not named by the user, so the
	// wall holds.
	if pb.Frozen {
		return fmt.Errorf("cannot fold into %s: it is frozen — `sr unfreeze %s` first", parent, parent)
	}

	// --keep leaves the current branch standing but hands it the parent's
	// parent. Freezing pins exactly that pointer, and naming the branch does
	// not lift the pin (ADR-0015).
	if opts.KeepName && b.Frozen {
		return fmt.Errorf("cannot fold --keep: %s is frozen and would be repointed — `sr unfreeze %s` first", current, current)
	}

	// The fold is a fast-forward of the survivor to the current tip, which is
	// only meaningful when the current branch is built on the parent's tip.
	// Restack it first if it isn't; a conflict then pauses as an ordinary
	// restack would, and the fold is rerun once it is resolved.
	parentRev, err := c.Git.RevParse(parent)
	if err != nil {
		return fmt.Errorf("cannot resolve parent %s: %w", parent, err)
	}
	// A repointed branch is not stacked however its history looks: it still
	// carries its old parents' commits, and folding would hand them to the
	// survivor. That holds for either half of the fold — the survivor takes
	// its base from the parent and its tip from the current branch, and only
	// one of the two marks would outlive them.
	if b.Repointed || pb.Repointed || !isStackedOn(c, current, parentRev) {
		if err := Restack(c, RestackOpts{Branch: current, Only: true}); err != nil {
			// Only a paused restack has anything to continue; one that was
			// refused outright (uncommitted changes, say) is fixed and the
			// fold simply rerun.
			if c.Store.HasRebaseState() {
				return fmt.Errorf("%w\nAfter `sr continue`, rerun `sr fold` to finish.", err)
			}
			return err
		}
		// The restack rewrote revisions.
		g, err = c.Store.ReadGraph()
		if err != nil {
			return err
		}
		b = g.Branches[current]
		pb = g.Branches[parent]
		if b == nil || pb == nil {
			return fmt.Errorf("%s or its parent %s is no longer tracked after the restack; nothing was folded", current, parent)
		}
		// The restack may have replayed the parent as well. The revision the
		// deletion below is checked against is the one the restack put the
		// current branch on — not the parent's tip read afresh, which would
		// wave through anything that landed on the parent in the meantime.
		parentRev = b.ParentBranchRevision
		// A restack that returns without error has not necessarily replayed
		// anything: a frozen branch below is a wall it reports and stops at.
		// Folding across that would merge two branches that are still waiting
		// on it, and lose track of which commits are whose.
		if b.Repointed || pb.Repointed || !isStackedOn(c, current, parentRev) {
			return fmt.Errorf("cannot fold %s into %s yet: the restack that has to come first left them in place (see above) — nothing was folded.\nClear what stopped it, run `sr restack`, then rerun `sr fold`.", current, parent)
		}
	}

	// The survivor's base is the parent's base: the fold's first commit is b1.
	base, err := resolveBase(c, parent, pb, g.IsTrunk(pb.ParentBranchName))
	if err != nil {
		return err
	}
	if base.Recovered() && !c.Quiet {
		fmt.Println(base.recoveryNote(parent, pb.ParentBranchName))
	}

	tip, err := c.Git.RevParse(current)
	if err != nil {
		return err
	}

	SaveUndoPoint(c, "fold", current)
	ownChildren := len(b.Children)

	// The parent's git branch goes either way: the survivor either is the
	// current branch or takes the parent's name over by rename. git refuses to
	// delete a checked-out branch, so a worktree holding the parent is removed
	// first (refusing if dirty), or moved onto trunk if it is the main checkout.
	parentTracking := readBranchTracking(c, parent)
	if err := removeWorktreeHolding(c, parent, g.TrunkName(), false); err != nil {
		return err
	}
	// Delete the parent only if it still sits where the fold measured it:
	// anything that landed on it since (a hook, another terminal) is not in
	// the current branch and would be orphaned with the name. update-ref
	// makes the comparison and the deletion one atomic step.
	if _, err := c.Git.RunGitCapture("update-ref", "-d", "refs/heads/"+parent, parentRev); err != nil {
		if now, rerr := c.Git.RevParse(parent); rerr == nil && now != parentRev {
			return fmt.Errorf("%s moved during the fold (%.7s → %.7s); nothing was folded — rerun `sr fold`", parent, parentRev, now)
		}
		return fmt.Errorf("removing branch %s: %w", parent, err)
	}
	// update-ref leaves the branch's config section behind; `branch -D` did not.
	_, _ = c.Git.RunGitCapture("config", "--remove-section", "branch."+parent)

	survivor := current
	removed := parent
	if !opts.KeepName {
		if err := c.Git.RenameBranch(current, parent); err != nil {
			// The parent's branch is already gone and the graph still names
			// it. Put it back where it was so the fold can simply be rerun
			// once whatever blocked the rename is cleared.
			if _, rerr := c.Git.RunGitCapture("branch", parent, parentRev); rerr == nil {
				writeBranchTracking(c, parent, parentTracking)
			}
			return fmt.Errorf("renaming %s to %s: %w", current, parent, err)
		}
		// The rename carried the current branch's tracking config along with
		// it; the survivor is the parent and must go on tracking what the
		// parent tracked.
		writeBranchTracking(c, parent, parentTracking)
		survivor, removed = parent, current
	}

	foldGraph(g, current, parent, survivor, opts.KeepName, tip, base.SHA)

	// The name that disappeared must not keep a claim on a remote it may
	// have written (ADR-0014); the survivor's record still describes what
	// this clone last pushed under that name.
	_ = c.Store.DeletePushRecordsForBranch(removed)
	c.Git.ForgetOwnPushes(removed)

	if err := c.Store.WriteGraph(g); err != nil {
		return err
	}

	if !c.Quiet {
		fmt.Printf("Folded %s into %s\n", removed, survivor)
		if n := len(g.ChildrenOf(survivor)) - ownChildren; n > 0 {
			fmt.Printf("Note: %d branch(es) that were stacked on %s now build on a commit inside %s — run `sr restack` to bring them up to its tip.\n", n, parent, survivor)
		}
	}
	return nil
}

// branchTrackingKeys are the per-branch git config keys that say where a
// branch pulls from and pushes to.
var branchTrackingKeys = []string{"remote", "merge", "pushRemote"}

// readBranchTracking returns branch's tracking config, omitting unset keys.
func readBranchTracking(c *context.Context, branch string) map[string]string {
	out := map[string]string{}
	for _, key := range branchTrackingKeys {
		if v, err := c.Git.RunGitCapture("config", "--get", "branch."+branch+"."+key); err == nil && v != "" {
			out[key] = v
		}
	}
	return out
}

// writeBranchTracking makes branch's tracking config exactly tracking,
// clearing any key it does not hold. Best effort: tracking config is a
// convenience for raw git, and stackr pushes with explicit refspecs.
func writeBranchTracking(c *context.Context, branch string, tracking map[string]string) {
	for _, key := range branchTrackingKeys {
		name := "branch." + branch + "." + key
		if v, ok := tracking[key]; ok {
			_, _ = c.Git.RunGitCapture("config", name, v)
		} else {
			_, _ = c.Git.RunGitCapture("config", "--unset", name)
		}
	}
}

// foldGraph rewires the graph for a fold of current into parent, where
// survivor is whichever of the two remains. It keeps the survivor's own
// details — description, context, frozen — and folds in the other branch's
// context so nothing recorded on the work is lost. tip is the survivor's new
// tip and base its new base: the parent's old base.
func foldGraph(g *graph.Graph, current, parent, survivor string, keepCurrent bool, tip, base string) {
	cb := g.Branches[current]
	pb := g.Branches[parent]
	grandparent := pb.ParentBranchName

	var sb, other *graph.BranchState
	if keepCurrent {
		sb, other = cb, pb
	} else {
		sb, other = pb, cb
	}

	sb.ParentBranchName = grandparent
	sb.ParentBranchRevision = base
	sb.BranchRevision = tip

	// Children: the current branch's own, plus the parent's other children,
	// which now hang off the survivor.
	children := make([]string, 0, len(cb.Children)+len(pb.Children))
	children = append(children, cb.Children...)
	for _, child := range pb.Children {
		if child != current {
			children = append(children, child)
		}
	}
	sb.Children = children
	for _, child := range children {
		g.Branches[child].ParentBranchName = survivor
	}

	// Carry the other branch's context over. Branch context merges by key;
	// commit contexts are keyed by SHA, and every commit survives the fold.
	for _, ctx := range other.Context {
		if !hasContextKey(sb.Context, ctx.Key) {
			sb.Context = append(sb.Context, ctx)
		}
	}
	if len(other.CommitContexts) > 0 {
		if sb.CommitContexts == nil {
			sb.CommitContexts = make(map[string][]graph.BranchContext, len(other.CommitContexts))
		}
		for sha, entries := range other.CommitContexts {
			sb.CommitContexts[sha] = append(sb.CommitContexts[sha], entries...)
		}
	}
	if sb.Description == "" {
		sb.Description = other.Description
	}

	// Register the survivor under its name in the grandparent's place for
	// the parent, and drop the two old entries.
	delete(g.Branches, current)
	delete(g.Branches, parent)
	g.Branches[survivor] = sb

	gp := g.Branches[grandparent]
	replaced := false
	for i, name := range gp.Children {
		if name == parent {
			gp.Children[i] = survivor
			replaced = true
			break
		}
	}
	if !replaced {
		gp.Children = append(gp.Children, survivor)
	}
}

func hasContextKey(entries []graph.BranchContext, key string) bool {
	for _, e := range entries {
		if e.Key == key {
			return true
		}
	}
	return false
}
