package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newRefsRepo(t *testing.T) (r *Runner, trunk string) {
	t.Helper()
	dir := t.TempDir()
	r = &Runner{Dir: dir}
	r.RunGitCapture("init")
	r.RunGitCapture("config", "user.email", "test@test.com")
	r.RunGitCapture("config", "user.name", "Test")
	r.RunGitCapture("commit", "--allow-empty", "-m", "initial")
	trunk, err := r.CurrentBranch()
	if err != nil {
		t.Fatalf("current branch: %v", err)
	}
	return r, trunk
}

func writeFile(t *testing.T, r *Runner, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.Dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestSquashMergedUpstream_MultiCommitSquash(t *testing.T) {
	r, trunk := newRefsRepo(t)
	base, err := r.RevParse("HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}

	r.RunGitCapture("checkout", "-b", "feature")
	for i, line := range []string{"a1", "a2", "a3"} {
		writeFile(t, r, "x", line+"\n")
		r.RunGitCapture("add", "x")
		r.RunGitCapture("commit", "-m", "commit "+string(rune('1'+i)))
	}
	branch, err := r.RevParse("feature")
	if err != nil {
		t.Fatalf("rev-parse feature: %v", err)
	}

	// Simulate a GitHub squash merge: apply the branch's combined diff as one
	// commit on trunk, never touching the branch itself.
	r.RunGitCapture("checkout", trunk)
	diff, _, err := r.RunGitCaptureAll("diff", base, branch)
	if err != nil {
		t.Fatalf("diff: %v", err)
	}
	applyCmd := r.command("apply")
	// RunGitCaptureAll trims the trailing newline git apply requires at EOF.
	applyCmd.Stdin = strings.NewReader(diff + "\n")
	if out, err := applyCmd.CombinedOutput(); err != nil {
		t.Fatalf("apply: %v: %s", err, out)
	}
	r.RunGitCapture("add", "x")
	r.RunGitCapture("commit", "-m", "squash of feature")

	// AllCommitsUpstream compares patch IDs one commit at a time, so it must
	// fail to see through the squash merge — this pins the gap the new check
	// covers, not just the fix itself.
	if landed, err := r.AllCommitsUpstream(trunk, "feature", base); err != nil {
		t.Fatalf("AllCommitsUpstream: %v", err)
	} else if landed {
		t.Fatal("AllCommitsUpstream unexpectedly detected the squash merge; test no longer exercises the gap it's meant to")
	}

	landed, err := r.SquashMergedUpstream(trunk, "feature", base)
	if err != nil {
		t.Fatalf("SquashMergedUpstream: %v", err)
	}
	if !landed {
		t.Fatal("SquashMergedUpstream did not detect a squash merge of an equivalent multi-commit branch")
	}
}

func TestSquashMergedUpstream_NotLanded(t *testing.T) {
	r, trunk := newRefsRepo(t)
	base, err := r.RevParse("HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}

	r.RunGitCapture("checkout", "-b", "feature")
	writeFile(t, r, "x", "unmerged\n")
	r.RunGitCapture("add", "x")
	r.RunGitCapture("commit", "-m", "still open")

	// trunk moves on its own, unrelated work — nothing matches the branch.
	r.RunGitCapture("checkout", trunk)
	writeFile(t, r, "y", "trunk work\n")
	r.RunGitCapture("add", "y")
	r.RunGitCapture("commit", "-m", "unrelated trunk commit")

	landed, err := r.SquashMergedUpstream(trunk, "feature", base)
	if err != nil {
		t.Fatalf("SquashMergedUpstream: %v", err)
	}
	if landed {
		t.Fatal("SquashMergedUpstream reported landed for a branch that never merged")
	}
}

// git answers --git-common-dir relative to its own working directory, so the
// raw result is usually just ".git". Returning that would root the local store
// relative to the *process* working directory, scattering undo snapshots,
// rebase state and Push Records into stray directories whenever sr is run from
// a subdirectory — and a Push Record that cannot be found silently downgrades
// the only sound tier of the divergence ladder (ADR-0014).
func TestGitDirsAreAbsolute(t *testing.T) {
	r := tempRunner(t)
	writeFile(t, r, "seed.txt", "seed")
	r.RunGitCapture("add", "seed.txt")
	if err := r.RunGit("commit", "-m", "seed"); err != nil {
		t.Fatalf("commit: %v", err)
	}

	sub := filepath.Join(r.Dir, "nested", "deeper")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for _, dir := range []string{r.Dir, sub} {
		runner := &Runner{Dir: dir}

		common, err := runner.GitCommonDir()
		if err != nil {
			t.Fatalf("GitCommonDir from %s: %v", dir, err)
		}
		if !filepath.IsAbs(common) {
			t.Errorf("GitCommonDir from %s = %q, want an absolute path", dir, common)
		}

		gitDir, err := runner.GitDir()
		if err != nil {
			t.Fatalf("GitDir from %s: %v", dir, err)
		}
		if !filepath.IsAbs(gitDir) {
			t.Errorf("GitDir from %s = %q, want an absolute path", dir, gitDir)
		}
	}

	// The same repo must resolve to the same store location from anywhere in it.
	fromRoot, _ := (&Runner{Dir: r.Dir}).GitCommonDir()
	fromSub, _ := (&Runner{Dir: sub}).GitCommonDir()
	rootReal, _ := filepath.EvalSymlinks(fromRoot)
	subReal, _ := filepath.EvalSymlinks(fromSub)
	if rootReal != subReal {
		t.Errorf("GitCommonDir differs by cwd: %q vs %q", rootReal, subReal)
	}
}

func mustGit(t *testing.T, r *Runner, args ...string) string {
	t.Helper()
	out, err := r.RunGitCapture(args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func commitNew(t *testing.T, r *Runner, name string) {
	t.Helper()
	writeFile(t, r, name, name)
	mustGit(t, r, "add", name)
	mustGit(t, r, "commit", "-m", "add "+name)
}

// git cherry skips merge commits, so a merge that carries a change of its own
// would pass a per-commit comparison unseen. AllCommitsUpstream must not
// vouch for a range holding a merge the upstream side lacks.
func TestAllCommitsUpstream_MergeCommitWithItsOwnChange_IsNotCovered(t *testing.T) {
	r, trunk := newRefsRepo(t)

	// feature: two side-by-side commits joined by a merge that also adds a
	// file found on neither side.
	mustGit(t, r, "checkout", "-b", "left")
	commitNew(t, r, "left.txt")
	mustGit(t, r, "checkout", "-b", "right", trunk)
	commitNew(t, r, "right.txt")
	mustGit(t, r, "checkout", "-b", "feature", "left")
	mustGit(t, r, "merge", "--no-ff", "--no-commit", "right")
	writeFile(t, r, "only-local.txt", "added while merging")
	mustGit(t, r, "add", "only-local.txt")
	mustGit(t, r, "commit", "-m", "merge right, plus a file of its own")

	// pr: the same two ordinary patches, linear, without that file.
	mustGit(t, r, "checkout", "-b", "pr", trunk)
	mustGit(t, r, "cherry-pick", "left", "right")

	covered, err := r.AllCommitsUpstream("pr", "feature", trunk)
	if err != nil {
		t.Fatalf("AllCommitsUpstream: %v", err)
	}
	if covered {
		t.Error("a branch whose merge commit adds a file was reported as fully covered")
	}

	// The linear case still passes: same patches, different SHAs.
	mustGit(t, r, "checkout", "-b", "linear", trunk)
	mustGit(t, r, "cherry-pick", "right", "left")
	if covered, err := r.AllCommitsUpstream("pr", "linear", trunk); err != nil || !covered {
		t.Errorf("linear re-application of the same patches: covered=%v err=%v, want covered", covered, err)
	}
}

func TestDeleteBranchAt(t *testing.T) {
	r, trunk := newRefsRepo(t)
	mustGit(t, r, "checkout", "-b", "feature")
	commitNew(t, r, "one.txt")
	judged := mustGit(t, r, "rev-parse", "feature")

	// Checked out: refused, as `git branch -D` would.
	if deleted, err := r.DeleteBranchAt("feature", judged); err == nil || deleted {
		t.Fatalf("deleted a checked-out branch: deleted=%v err=%v", deleted, err)
	}

	// Moved since it was judged: left alone, and not an error.
	commitNew(t, r, "two.txt")
	mustGit(t, r, "checkout", trunk)
	if deleted, err := r.DeleteBranchAt("feature", judged); err != nil || deleted {
		t.Fatalf("branch that moved: deleted=%v err=%v, want it left alone", deleted, err)
	}
	if exists, _ := r.BranchExists("feature"); !exists {
		t.Fatal("branch that moved was deleted")
	}

	// Still where it was judged: deleted.
	now := mustGit(t, r, "rev-parse", "feature")
	if deleted, err := r.DeleteBranchAt("feature", now); err != nil || !deleted {
		t.Fatalf("DeleteBranchAt at the current tip: deleted=%v err=%v", deleted, err)
	}
	if exists, _ := r.BranchExists("feature"); exists {
		t.Error("branch still exists")
	}
}

// A worktree part-way through rebasing or bisecting a branch has detached
// HEAD, so it does not show as having the branch checked out — but git writes
// the branch's ref when the operation ends. `git branch -D` refuses such a
// branch, and so must the compare-and-delete that replaced it.
func TestDeleteBranchAt_RefusesBranchBeingRebasedInAnotherWorktree(t *testing.T) {
	r, trunk := newRefsRepo(t)
	mustGit(t, r, "checkout", "-b", "feature")
	writeFile(t, r, "f.txt", "feature side")
	mustGit(t, r, "add", "f.txt")
	mustGit(t, r, "commit", "-m", "feature")
	mustGit(t, r, "checkout", trunk)
	writeFile(t, r, "f.txt", "trunk side")
	mustGit(t, r, "add", "f.txt")
	mustGit(t, r, "commit", "-m", "trunk")

	wtDir := filepath.Join(t.TempDir(), "wt")
	mustGit(t, r, "worktree", "add", wtDir, "feature")
	wt := &Runner{Dir: wtDir}
	if _, err := wt.RunGitCapture("rebase", trunk); err == nil {
		t.Fatal("setup: the rebase was meant to stop on a conflict")
	}
	if wtPath, _ := r.WorktreeForBranch("feature"); wtPath != "" {
		t.Fatalf("setup: feature still shows as checked out in %s; the rebase should have detached HEAD", wtPath)
	}

	tip := mustGit(t, r, "rev-parse", "feature")
	deleted, err := r.DeleteBranchAt("feature", tip)
	if err == nil || deleted {
		t.Fatalf("deleted a branch that is mid-rebase: deleted=%v err=%v", deleted, err)
	}
	if !strings.Contains(err.Error(), "being rebased") {
		t.Errorf("error %q does not say the branch is being rebased", err)
	}
	if exists, _ := r.BranchExists("feature"); !exists {
		t.Fatal("branch that is mid-rebase was deleted")
	}

	// Once the rebase is over the branch is free again.
	mustGit(t, wt, "rebase", "--abort")
	mustGit(t, wt, "checkout", "--detach")
	if deleted, err := r.DeleteBranchAt("feature", tip); err != nil || !deleted {
		t.Fatalf("after the rebase ended: deleted=%v err=%v, want it deleted", deleted, err)
	}
}

func TestDeleteBranchAt_RefusesBranchBeingBisectedInAnotherWorktree(t *testing.T) {
	r, trunk := newRefsRepo(t)
	mustGit(t, r, "checkout", "-b", "feature")
	commitNew(t, r, "one.txt")
	commitNew(t, r, "two.txt")
	commitNew(t, r, "three.txt")
	mustGit(t, r, "checkout", trunk)

	wtDir := filepath.Join(t.TempDir(), "wt")
	mustGit(t, r, "worktree", "add", wtDir, "feature")
	wt := &Runner{Dir: wtDir}
	mustGit(t, wt, "bisect", "start", "HEAD", "HEAD~3")
	if wtPath, _ := r.WorktreeForBranch("feature"); wtPath != "" {
		t.Fatalf("setup: feature still shows as checked out in %s; bisect should have detached HEAD", wtPath)
	}

	tip := mustGit(t, r, "rev-parse", "feature")
	deleted, err := r.DeleteBranchAt("feature", tip)
	if err == nil || deleted {
		t.Fatalf("deleted a branch that is mid-bisect: deleted=%v err=%v", deleted, err)
	}
	if !strings.Contains(err.Error(), "being bisected") {
		t.Errorf("error %q does not say the branch is being bisected", err)
	}
	if exists, _ := r.BranchExists("feature"); !exists {
		t.Fatal("branch that is mid-bisect was deleted")
	}
}

// `rebase --update-refs` on a branch above also rewrites the branches inside
// the range when it finishes, without naming them as the branch being rebased.
func TestDeleteBranchAt_RefusesBranchARebaseAboveWillUpdate(t *testing.T) {
	r, trunk := newRefsRepo(t)
	mustGit(t, r, "checkout", "-b", "mid")
	writeFile(t, r, "f.txt", "mid side")
	mustGit(t, r, "add", "f.txt")
	mustGit(t, r, "commit", "-m", "mid")
	mustGit(t, r, "checkout", "-b", "top")
	commitNew(t, r, "top.txt")
	mustGit(t, r, "checkout", trunk)
	writeFile(t, r, "f.txt", "trunk side")
	mustGit(t, r, "add", "f.txt")
	mustGit(t, r, "commit", "-m", "trunk")

	wtDir := filepath.Join(t.TempDir(), "wt")
	mustGit(t, r, "worktree", "add", wtDir, "top")
	wt := &Runner{Dir: wtDir}
	if _, err := wt.RunGitCapture("rebase", "--update-refs", trunk); err == nil {
		t.Fatal("setup: the rebase was meant to stop on a conflict")
	}

	tip := mustGit(t, r, "rev-parse", "mid")
	deleted, err := r.DeleteBranchAt("mid", tip)
	if err == nil || deleted {
		t.Fatalf("deleted a branch a paused rebase will update: deleted=%v err=%v", deleted, err)
	}
	if !strings.Contains(err.Error(), "updated by a rebase") {
		t.Errorf("error %q does not say a rebase will update the branch", err)
	}
	if exists, _ := r.BranchExists("mid"); !exists {
		t.Fatal("branch a paused rebase will update was deleted")
	}

	mustGit(t, wt, "rebase", "--abort")
	if deleted, err := r.DeleteBranchAt("mid", tip); err != nil || !deleted {
		t.Fatalf("after the rebase ended: deleted=%v err=%v, want it deleted", deleted, err)
	}
}

func TestCheckoutKnows(t *testing.T) {
	r, trunk := newRefsRepo(t)
	commitNew(t, r, "one.txt")
	mustGit(t, r, "tag", "v1")
	mustGit(t, r, "checkout", "-b", "feature")
	commitNew(t, r, "two.txt")
	sha := mustGit(t, r, "rev-parse", "HEAD")

	// A remote with a branch that has no local counterpart, and a tag that
	// shares its name with a remote-tracking branch.
	mustGit(t, r, "remote", "add", "origin", t.TempDir())
	mustGit(t, r, "update-ref", "refs/remotes/origin/topic", sha)
	mustGit(t, r, "update-ref", "refs/remotes/origin/release", sha)
	mustGit(t, r, "tag", "origin/release", trunk)
	// Whatever the developer's own git config says.
	mustGit(t, r, "config", "checkout.guess", "true")
	mustGit(t, r, "config", "checkout.defaultRemote", "")

	for name, want := range map[string]bool{
		trunk:            true,
		"feature":        true,
		"v1":             true,
		"HEAD":           true,
		"@{-1}":          true,
		"origin/topic":   true,
		"origin/release": true, // ambiguous between the tag and the remote branch
		"topic":          true, // checkout would create it from origin/topic
		// Not something checkout knows by name: a filter word, a commit, an
		// expression on a commit.
		"feat":   false,
		"top":    false,
		"":       false,
		sha:      false,
		sha[:7]:  false,
		"HEAD~1": false,
	} {
		if got := r.CheckoutKnows(name); got != want {
			t.Errorf("CheckoutKnows(%q) = %v, want %v", name, got, want)
		}
	}

	// The same branch on a second remote: git refuses to guess between them
	// unless checkout.defaultRemote names one.
	mustGit(t, r, "remote", "add", "fork", t.TempDir())
	mustGit(t, r, "update-ref", "refs/remotes/fork/topic", sha)
	if r.CheckoutKnows("topic") {
		t.Error("CheckoutKnows(topic) with the branch on two remotes: git cannot pick one")
	}
	mustGit(t, r, "config", "checkout.defaultRemote", "fork")
	if !r.CheckoutKnows("topic") {
		t.Error("CheckoutKnows(topic) with checkout.defaultRemote=fork: git picks fork's")
	}

	mustGit(t, r, "config", "checkout.guess", "false")
	if r.CheckoutKnows("topic") {
		t.Error("CheckoutKnows(topic) with checkout.guess=false: git will not guess the remote branch")
	}
	if !r.CheckoutKnows("origin/topic") {
		t.Error("CheckoutKnows(origin/topic) with checkout.guess=false: the remote branch is still a ref")
	}
}
