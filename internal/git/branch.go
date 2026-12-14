package git

import (
	"fmt"
	"os"
	"path/filepath"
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
// refuses a branch that any worktree is using: checked out there, or being
// rebased or bisected there.
func (r *Runner) DeleteBranchAt(name, oid string) (bool, error) {
	if use, err := r.BranchInUse(name); err != nil {
		return false, err
	} else if use != "" {
		return false, fmt.Errorf("branch %s is %s", name, use)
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

// BranchInUse reports how a worktree is using the branch, in words that follow
// "branch x is ", or "" if none is.
//
// A branch is in use when it is checked out, and also when a worktree has
// detached HEAD part-way through rebasing or bisecting it, or through a
// `rebase --update-refs` of a branch stacked above it: git writes the
// branch's ref when that operation finishes, so deleting it in the meantime
// breaks the operation. `git worktree list` shows such a worktree as merely
// detached, so the operation's own state files are read — the same ones
// `git branch -D` consults before it refuses.
func (r *Runner) BranchInUse(name string) (string, error) {
	entries, err := r.WorktreeList()
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.Branch == name {
			return "checked out in " + e.Path, nil
		}
	}
	ref := "refs/heads/" + name
	for _, e := range entries {
		wt := *r
		wt.Dir = e.Path
		gitDir, err := wt.RunGitCapture("rev-parse", "--absolute-git-dir")
		if err != nil {
			continue // a worktree whose directory is gone is running nothing
		}
		for _, f := range []string{"rebase-merge/head-name", "rebase-apply/head-name"} {
			if stateFileIs(filepath.Join(gitDir, f), ref) {
				return "being rebased in " + e.Path, nil
			}
		}
		// `rebase --update-refs` also moves the branches that sit inside the
		// range it is replaying. It lists them here — ref, old tip, new tip,
		// a line each — and rewrites every one when the rebase finishes.
		if stateFileHasLine(filepath.Join(gitDir, "rebase-merge/update-refs"), ref) {
			return "being updated by a rebase in " + e.Path, nil
		}
		// BISECT_START holds what bisect will return to: a branch's short
		// name, or a commit when it began on a detached HEAD.
		if stateFileIs(filepath.Join(gitDir, "BISECT_START"), name) {
			return "being bisected in " + e.Path, nil
		}
	}
	return "", nil
}

// stateFileIs reports whether the file at path holds exactly want, ignoring
// surrounding whitespace. A missing file holds nothing.
func stateFileIs(path, want string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(data)) == want
}

// stateFileHasLine reports whether any line of the file at path is exactly want.
func stateFileHasLine(path, want string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == want {
			return true
		}
	}
	return false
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
