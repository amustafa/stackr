package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/sandbox"
)

// DeleteOpts holds options for deleting a branch.
type DeleteOpts struct {
	Name      string
	Force     bool
	Upstack   bool // Delete all upstack branches too
	Downstack bool // Delete all downstack branches too

	// ClosePR closes a deleted branch's open pull request without asking.
	ClosePR bool
	// ConfirmClosePR is asked, when ClosePR is unset, whether to close a
	// deleted branch's open pull request. Nil leaves the pull request open.
	ConfirmClosePR func(branch string, number int, title string) (bool, error)
}

// Delete removes a branch from the stack, reparenting children to its parent.
//
// If the target is checked out in the current checkout, Delete first steps down
// the stack (like `sr down`) — the returned NavigateResult tells the shell hook
// where to cd if that lands in another worktree. If the target is checked out
// in a linked worktree, the worktree is removed first, since git cannot delete a
// checked-out branch; a worktree with uncommitted changes is refused unless
// opts.Force is set, which discards them. If the
// target is checked out in the main checkout, that checkout is moved onto
// trunk instead — it cannot be removed, and uncommitted work there rides along
// with the checkout, or git refuses and so does Delete.
//
// Force only discards changes in a worktree that is removed. A checkout that
// survives the delete — the main checkout, or a linked worktree that steps
// down onto a parent checked out nowhere else — keeps its uncommitted work.
//
// A deleted branch's open pull request is closed when opts.ClosePR is set or
// opts.ConfirmClosePR agrees. The question is asked before anything is
// deleted and the pull request is closed after. The remote branch is never
// deleted: it can still be the base of the children's pull requests.
func Delete(c *context.Context, opts DeleteOpts) (NavigateResult, error) {
	var nav NavigateResult

	g, err := c.Store.ReadGraph()
	if err != nil {
		return nav, err
	}

	name := opts.Name
	if name == "" {
		name, err = c.Git.CurrentBranch()
		if err != nil {
			return nav, err
		}
	}

	if g.IsTrunk(name) {
		return nav, fmt.Errorf("cannot delete trunk branch")
	}
	if !g.Has(name) {
		return nav, fmt.Errorf("branch %q not tracked", name)
	}

	targets := []string{name}
	if opts.Upstack {
		targets = nil
		for _, b := range g.Upstack(name) {
			if !g.IsTrunk(b) {
				targets = append(targets, b)
			}
		}
	}

	closing, err := openPRsToClose(c, targets, opts)
	if err != nil {
		return nav, err
	}
	var children []string
	if !opts.Upstack {
		children = g.ChildrenOf(name)
	}

	SaveUndoPoint(c, "delete", name)

	// If the current checkout holds a branch we're about to delete, step off it
	// by going down the stack first.
	current, _ := c.Git.CurrentBranch()
	deleting := make(map[string]bool, len(targets))
	for _, b := range targets {
		deleting[b] = true
	}
	if deleting[current] {
		parent := g.Parent(name)
		if parent == "" {
			parent = g.TrunkName()
		}
		mainRoot, err := deleteMainRoot(c)
		if err != nil {
			return nav, err
		}
		parentWt, err := c.Git.WorktreeForBranch(parent)
		if err != nil {
			return nav, err
		}
		if canonicalPath(c.Git.Dir) != mainRoot && parentWt != "" {
			// We're inside a linked worktree that is about to be removed, and
			// the parent is checked out elsewhere so it can't be checked out
			// here. Hand the shell the parent's location to cd to, and
			// re-anchor this process on the main checkout so the removal and
			// everything after it run from a directory that still exists.
			if !opts.Force {
				dirty, err := c.Git.IsDirty()
				if err != nil {
					return nav, err
				}
				if dirty {
					return nav, withForceHint(dirtyWorktreeError(current, c.Git.Dir))
				}
			}
			nav = NavigateResult{Branch: parent, WorktreePath: parentWt}
			c.Git.Dir = mainRoot
		} else {
			nav, err = NavigateToBranch(c, parent)
			if err != nil {
				return nav, err
			}
			// When the parent lives in another worktree, NavigateToBranch only
			// reports where to cd — this checkout is still on the doomed
			// branch, which git would refuse to delete. Park it on trunk.
			if stillOn, _ := c.Git.CurrentBranch(); deleting[stillOn] {
				if err := c.Git.Checkout(g.TrunkName()); err != nil {
					return nav, fmt.Errorf("moving this checkout off %q before deleting: %w", stillOn, err)
				}
			}
		}
	}

	// Remove worktrees holding target branches before deleting: git refuses to
	// delete a branch that is checked out. Do this for every target up front so
	// a dirty worktree aborts the whole delete before any branch is removed.
	for _, b := range targets {
		if err := removeWorktreeHolding(c, b, g.TrunkName(), opts.Force); err != nil {
			return nav, withForceHint(err)
		}
	}

	// A pull request is closed only once its branch is gone, and then whatever
	// else goes wrong: a failure part-way must not leave the pull request of a
	// branch that was deleted open, nor close that of one that was not.
	gone := map[string]bool{}
	closeForDeleted := func() error {
		var prs []openPR
		for _, pr := range closing {
			if gone[pr.Branch] {
				prs = append(prs, pr)
			}
		}
		return closePRs(c, prs)
	}

	// Delete leaves first so children are gone before their parents.
	for i := len(targets) - 1; i >= 0; i-- {
		b := targets[i]
		// Git first, then the graph: the graph must only ever lose a branch
		// that is really gone. When a later branch cannot be deleted, the
		// graph is saved as far as it got, so trying again starts from what
		// is left instead of stopping on a branch that no longer exists.
		orphans := orphansOf(c, g, b)
		if err := c.Git.DeleteBranch(b, opts.Force); err != nil {
			return nav, errors.Join(fmt.Errorf("git branch delete failed: %w", err),
				c.Store.WriteGraph(g), closeForDeleted())
		}
		gone[b] = true
		if err := g.RemoveBranch(b); err != nil {
			return nav, errors.Join(err, c.Store.WriteGraph(g), closeForDeleted())
		}
		orphans.reparent(c, g, b)
		// Drop the Push Record too: a branch name that is later recreated must
		// not inherit a claim on a remote it never wrote (ADR-0014).
		_ = c.Store.DeletePushRecordsForBranch(b)
		c.Git.ForgetOwnPushes(b)
		if !c.Quiet {
			if opts.Upstack {
				fmt.Printf("Deleted %s\n", b)
			} else {
				fmt.Printf("Deleted %s (children reparented)\n", b)
			}
		}
	}

	if err := c.Store.WriteGraph(g); err != nil {
		return nav, errors.Join(err, closeForDeleted())
	}
	reportOrphanedPRBases(c, name, children)
	return nav, closeForDeleted()
}

// orphans is what a branch about to be deleted leaves behind: its children,
// the base each had recorded, and its own tip.
type orphans struct {
	tip      string
	children []string
	oldBases map[string]string
}

// orphansOf reads, before branch is deleted, what reparent needs afterwards.
func orphansOf(c *context.Context, g *graph.Graph, branch string) orphans {
	o := orphans{oldBases: map[string]string{}}
	if b := g.Branches[branch]; b != nil {
		o.tip = b.BranchRevision
	}
	if tip, err := c.Git.RevParse(branch); err == nil {
		o.tip = tip
	}
	for _, child := range g.ChildrenOf(branch) {
		if cb := g.Branches[child]; cb != nil {
			o.children = append(o.children, child)
			o.oldBases[child] = cb.ParentBranchRevision
		}
	}
	return o
}

// reparent settles the children of the branch that was just deleted on their
// new parent. Each still holds the deleted branch's commits, and the new
// parent's tip is in its history through them, so a restack would judge it
// stacked and leave them there. Marking it Repointed, with its base where its
// own commits begin, makes the next restack replay only those.
//
// A deleted branch that added nothing over the new parent leaves nothing to
// drop, and its children are stacked as they are.
func (o orphans) reparent(c *context.Context, g *graph.Graph, deleted string) {
	for _, child := range o.children {
		cb := g.Branches[child]
		if cb == nil {
			continue
		}
		// The base the child had recorded comes first: it is where the
		// child's own commits begin. The deleted tip is not, whenever the
		// deleted branch was moved forward over the child's commits, or the
		// child is still waiting to shed a branch deleted before this one.
		note := reconcileBase(c, g, child, "after "+deleted+" was deleted", o.oldBases[child], o.tip)
		if note != "" && !c.Quiet {
			fmt.Println(note)
		}
		if parentTip, err := c.Git.RevParse(cb.ParentBranchName); err == nil && o.tip != "" {
			if merged, _ := c.Git.IsAncestor(o.tip, parentTip); merged {
				continue
			}
		}
		cb.Repointed = true
		if !c.Quiet {
			fmt.Printf("%s still holds %s's commits; run `sr restack` to drop them\n", child, deleted)
		}
	}
}

// removeWorktreeHolding removes the linked worktree that has branch checked
// out, if any. It refuses to touch the worktree the command is running from,
// and a dirty worktree unless force is set, which discards its uncommitted
// changes and untracked files. The main checkout cannot be removed, so it is moved onto
// trunk instead, carrying any uncommitted work along.
func removeWorktreeHolding(c *context.Context, branch, trunk string, force bool) error {
	wtPath, err := c.Git.WorktreeForBranch(branch)
	if err != nil {
		return err
	}
	if wtPath == "" {
		return nil
	}

	absPath := wtPath
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(c.Git.Dir, absPath)
	}
	absPath = canonicalPath(absPath)

	mainRoot, err := deleteMainRoot(c)
	if err != nil {
		return err
	}
	if absPath == mainRoot {
		// No dirty check here: git's own checkout is the safety check. Clean
		// or carried-along changes let the branch go; a change the checkout
		// would overwrite makes git refuse, and the delete stops with it.
		detached, err := vacateOntoTrunk(c, absPath, trunk)
		if err != nil {
			return fmt.Errorf("branch %q is checked out in the main checkout at %s and could not be moved off it: %w", branch, absPath, err)
		}
		if !c.Quiet {
			fmt.Println(vacatedMessage("main checkout", absPath, branch, trunk, detached))
		}
		return nil
	}
	if absPath == canonicalPath(c.Git.Dir) {
		return fmt.Errorf("branch %q is checked out in the worktree you are running from; run `sr delete %s` from the main checkout", branch, branch)
	}

	remove := c.Git.WorktreeRemove
	if force {
		remove = c.Git.WorktreeRemoveForce
	} else {
		wtRunner := *c.Git
		wtRunner.Dir = absPath
		dirty, err := wtRunner.IsDirty()
		if err != nil {
			return fmt.Errorf("checking worktree at %s: %w", absPath, err)
		}
		if dirty {
			return dirtyWorktreeError(branch, absPath)
		}
	}

	if err := remove(absPath); err != nil {
		return fmt.Errorf("removing worktree at %s: %w", absPath, err)
	}
	if !c.Quiet {
		fmt.Printf("Removed worktree at %s\n", absPath)
	}
	return nil
}

var errDirtyWorktree = errors.New("commit or stash them first")

func dirtyWorktreeError(branch, path string) error {
	return fmt.Errorf("worktree for %q at %s has uncommitted changes; %w", branch, path, errDirtyWorktree)
}

func withForceHint(err error) error {
	if errors.Is(err, errDirtyWorktree) {
		return fmt.Errorf("%w, or pass --force to discard them", err)
	}
	return err
}

// vacateOntoTrunk moves the checkout at dir off the branch it holds and onto
// trunk, so git will let that branch be deleted. Uncommitted changes ride
// along: git refuses the checkout when one of them would be overwritten, and
// that refusal is the returned error, so callers need no separate dirty check.
// When another worktree already owns the trunk ref the checkout detaches at
// trunk instead — attempting the branch checkout would only fail with git's
// "already used by worktree" — and detached reports that.
func vacateOntoTrunk(c *context.Context, dir, trunk string) (detached bool, err error) {
	args := []string{"checkout", "--quiet", trunk}
	if trunkWt, werr := c.Git.WorktreeForBranch(trunk); werr == nil && trunkWt != "" && !sameWorktree(trunkWt, dir) {
		args = []string{"checkout", "--quiet", "--detach", trunk}
		detached = true
	}
	r := *c.Git
	r.Dir = dir
	if _, stderr, err := r.RunGitCaptureAll(args...); err != nil {
		if stderr != "" {
			return detached, fmt.Errorf("%s", strings.ReplaceAll(stderr, "\n", " "))
		}
		return detached, err
	}
	return detached, nil
}

// vacatedMessage reports a vacateOntoTrunk that succeeded, naming where the
// checkout landed.
func vacatedMessage(what, dir, branch, trunk string, detached bool) string {
	if detached {
		return fmt.Sprintf("Detached %s at %s from %s at %s (%s is checked out in another worktree)", what, dir, branch, trunk, trunk)
	}
	return fmt.Sprintf("Moved %s at %s from %s onto %s", what, dir, branch, trunk)
}

// deleteMainRoot returns the canonical path of the main checkout.
func deleteMainRoot(c *context.Context) (string, error) {
	gitCommon, err := absGitCommonDir(c)
	if err != nil {
		return "", err
	}
	return canonicalPath(sandbox.MainRoot(gitCommon)), nil
}

// canonicalPath resolves symlinks best-effort so worktree paths reported by
// git compare equal to locally-derived paths (e.g. /tmp vs /private/tmp).
func canonicalPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return filepath.Clean(p)
}
