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
	if _, created, ok := local.BranchReflogStart(branch); !ok || !created {
		t.Fatalf("BranchReflogStart: ok=%v created=%v for a branch whose whole reflog is there", ok, created)
	}
	if _, _, ok := local.BranchReflogStart("no-such-branch"); ok {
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
	if merge, err := r.IsMergeCommit("HEAD"); err != nil || !merge {
		t.Errorf("IsMergeCommit(HEAD) = %v, %v for a merge", merge, err)
	}
	if merge, err := r.IsMergeCommit("side"); err != nil || merge {
		t.Errorf("IsMergeCommit(side) = %v, %v for an ordinary commit", merge, err)
	}
	if _, err := r.IsMergeCommit("no-such-commit"); err == nil {
		t.Error("IsMergeCommit of an unknown commit reported no error")
	}
}

// Once the entry that created a branch has expired, the oldest one left is no
// longer when the branch began, and must not be reported as that.
func TestBranchReflogStart_KnowsWhenTheCreationEntryIsGone(t *testing.T) {
	r := tempRunner(t)
	commitFile(t, r, "a.txt", "one\n", "c1")
	commitFile(t, r, "b.txt", "two\n", "c2")
	branch, _ := r.CurrentBranch()

	if _, created, ok := r.BranchReflogStart(branch); !ok || !created {
		t.Fatalf("setup: ok=%v created=%v with the whole reflog present", ok, created)
	}
	// Drop the oldest entry, the way expiry does.
	if err := r.RunGit("reflog", "delete", "refs/heads/"+branch+"@{1}"); err != nil {
		t.Fatal(err)
	}
	if _, created, ok := r.BranchReflogStart(branch); !ok || created {
		t.Errorf("ok=%v created=%v, want a start that is not the creation", ok, created)
	}
}

func TestOperationInProgress_SeesAPausedSequence(t *testing.T) {
	r := tempRunner(t)
	commitFile(t, r, "a.txt", "one\n", "c1")
	trunk, _ := r.CurrentBranch()
	if got := r.OperationInProgress(); got != "" {
		t.Fatalf("OperationInProgress = %q in a quiet repository", got)
	}

	if err := r.RunGit("checkout", "-q", "-b", "side"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r, "a.txt", "theirs\n", "conflicting")
	commitFile(t, r, "b.txt", "two\n", "second")
	if err := r.RunGit("checkout", "-q", trunk); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r, "a.txt", "ours\n", "ours")
	if err := r.CherryPick("side~1", "side"); err == nil {
		t.Fatal("setup: the cherry-pick did not stop")
	}
	if got := r.OperationInProgress(); got == "" {
		t.Error("OperationInProgress = \"\" with a cherry-pick stopped part-way")
	}
}
