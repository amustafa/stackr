package git

import (
	"fmt"
	"strings"
)

// CurrentBranch returns the name of the current branch (HEAD).
func (r *Runner) CurrentBranch() (string, error) {
	return r.RunGitCapture("symbolic-ref", "--short", "HEAD")
}

// BranchExists checks if a branch exists locally.
func (r *Runner) BranchExists(name string) (bool, error) {
	_, err := r.RunGitCapture("rev-parse", "--verify", "refs/heads/"+name)
	if err != nil {
		return false, nil
	}
	return true, nil
}

// CreateBranch creates a new branch at the given start point.
// If startPoint is empty, branches from HEAD.
func (r *Runner) CreateBranch(name, startPoint string) error {
	args := []string{"branch", name}
	if startPoint != "" {
		args = append(args, startPoint)
	}
	return r.RunGit(args...)
}

// DeleteBranch deletes a local branch. If force is true, uses -D instead of -d.
func (r *Runner) DeleteBranch(name string, force bool) error {
	flag := "-d"
	if force {
		flag = "-D"
	}
	return r.RunGit("branch", flag, name)
}

// DeleteBranchQuiet force-deletes a local branch without git's
// "Deleted branch x (was sha)" line, for callers that report the deletion in
// their own words.
func (r *Runner) DeleteBranchQuiet(name string) error {
	return r.RunGit("branch", "--quiet", "-D", name)
}

// DeleteBranchAt deletes a local branch only if it still points at oid, as
// one atomic step, and reports whether it did. A false return with a nil
// error means the branch has moved (or is gone) and was left alone.
//
// It is for callers that decided to delete on the strength of what the branch
// held at a known commit: anything committed to it since — from another
// worktree, say — was not part of that decision. Like `git branch -D`, it
// refuses a branch that is checked out in any worktree.
func (r *Runner) DeleteBranchAt(name, oid string) (bool, error) {
	if wt, err := r.WorktreeForBranch(name); err != nil {
		return false, err
	} else if wt != "" {
		return false, fmt.Errorf("branch %s is checked out in %s", name, wt)
	}
	if _, err := r.RunGitCapture("update-ref", "-d", "refs/heads/"+name, oid); err != nil {
		if now, rerr := r.RevParse("refs/heads/" + name); rerr != nil || now != oid {
			return false, nil
		}
		return false, err
	}
	// update-ref leaves the branch's config section behind; `branch -D` does not.
	_, _ = r.RunGitCapture("config", "--remove-section", "branch."+name)
	return true, nil
}

// RenameBranch renames a branch.
func (r *Runner) RenameBranch(oldName, newName string) error {
	return r.RunGit("branch", "-m", oldName, newName)
}

// ListBranches returns all local branch names.
func (r *Runner) ListBranches() ([]string, error) {
	out, err := r.RunGitCapture("branch", "--format=%(refname:short)")
	if err != nil {
		return nil, err
	}
	if out == "" {
		return nil, nil
	}
	return strings.Split(out, "\n"), nil
}
