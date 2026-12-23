package git

import (
	"testing"
	"time"
)

func TestReflogSelectorTime(t *testing.T) {
	got, ok := reflogSelectorTime("refs/remotes/origin/feat/x@{1766400000}")
	if !ok || !got.Equal(time.Unix(1766400000, 0)) {
		t.Fatalf("got %v, %v", got, ok)
	}
	for _, bad := range []string{"", "refs/remotes/origin/feat@{0", "origin/feat@{yesterday}", "origin/feat"} {
		if _, ok := reflogSelectorTime(bad); ok {
			t.Errorf("reflogSelectorTime(%q) ok, want not", bad)
		}
	}
}

func TestLastOwnPush_ForgottenWithTheBranch(t *testing.T) {
	local, _, _ := newRepoWithRemote(t)
	branch, _ := local.CurrentBranch()

	if _, ok := local.LastOwnPush("origin", branch); !ok {
		t.Fatal("setup: the seed push is not in the reflog")
	}
	if _, ok := local.BranchReflogStart(branch); !ok {
		t.Fatal("BranchReflogStart: no start for a branch with a reflog")
	}
	if _, ok := local.BranchReflogStart("no-such-branch"); ok {
		t.Error("BranchReflogStart: a start for a branch that does not exist")
	}

	local.ForgetOwnPushes(branch)
	if push, ok := local.LastOwnPush("origin", branch); ok {
		t.Fatalf("LastOwnPush still reports %s after ForgetOwnPushes", push.SHA)
	}
	if exists, _ := local.RemoteBranchExists("origin", branch); !exists {
		t.Error("ForgetOwnPushes removed the remote-tracking ref itself")
	}
}

func TestIsMergeCommit(t *testing.T) {
	r := tempRunner(t)
	commitFile(t, r, "a.txt", "one\n", "c1")
	trunk, _ := r.CurrentBranch()
	if err := r.RunGit("checkout", "-q", "-b", "side"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r, "b.txt", "two\n", "c2")
	if err := r.RunGit("checkout", "-q", trunk); err != nil {
		t.Fatal(err)
	}
	if err := r.RunGit("merge", "-q", "--no-ff", "-m", "merge side", "side"); err != nil {
		t.Fatal(err)
	}
	if !r.IsMergeCommit("HEAD") {
		t.Error("IsMergeCommit(HEAD) = false for a merge")
	}
	if r.IsMergeCommit("side") {
		t.Error("IsMergeCommit(side) = true for an ordinary commit")
	}
}
