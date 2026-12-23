package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// worktreeFor checks branch out in a second worktree and returns its path.
func (e *divEnv) worktreeFor(branch string) string {
	e.t.Helper()
	path := filepath.Join(e.t.TempDir(), "wt-"+branch)
	e.git(e.ctx.Git, "worktree", "add", "-q", path, branch)
	return path
}

func contains(options []string, want string) bool {
	for _, o := range options {
		if o == want {
			return true
		}
	}
	return false
}

// Git will not check a branch out twice, so a branch that lives in another
// worktree is remediated there, and this worktree is left where it was.
func TestApplyRemediation_OverwriteLocalWorksInTheBranchsOwnWorktree(t *testing.T) {
	e := setupPreflightStack(t)
	e.worktreeFor("a")
	e.collabRecommitsA()
	theirs := e.collabForcePushesA()
	class := e.classify("a")

	if err := applyRemediation(e.ctx, cfgFor(t, e), "a", class, optOverwriteLocal); err != nil {
		t.Fatalf("applyRemediation: %v", err)
	}

	if got := e.tip("a"); got != theirs {
		t.Errorf("a = %s, want the remote tip %s", got, theirs)
	}
	if cur, _ := e.ctx.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %s, want c untouched", cur)
	}
}

func TestApplyRemediation_CherryPickWorksInTheBranchsOwnWorktree(t *testing.T) {
	e := setupPreflightStack(t)
	wt := e.worktreeFor("a")
	e.collabRecommitsA()
	e.commit(e.collab, "theirs.txt", "theirs\n", "their new commit")
	e.collabForcePushesA()
	before := e.tip("a")
	class := e.classify("a")
	gap, ok := measureGap(e.ctx, "main", "origin", class)
	if !ok || len(gap.remoteOnly) != 1 {
		t.Fatalf("setup: gap = %+v, want one commit only on the remote", gap)
	}
	class.RemoteOnly = gap.remoteOnly

	if err := applyRemediation(e.ctx, cfgFor(t, e), "a", class, optMergeCherryPick); err != nil {
		t.Fatalf("applyRemediation: %v", err)
	}

	if parent := e.tip("a~1"); parent != before {
		t.Errorf("a~1 = %s, want their commit alone on top of %s", parent, before)
	}
	if _, err := os.Stat(filepath.Join(wt, "theirs.txt")); err != nil {
		t.Errorf("the worktree that has a checked out does not show their file: %v", err)
	}
	if cur, _ := e.ctx.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %s, want c untouched", cur)
	}
}

// Every option rewrites the branch under that worktree, so uncommitted work
// there stops it before anything moves.
func TestApplyRemediation_RefusesADirtyWorktreeElsewhere(t *testing.T) {
	e := setupPreflightStack(t)
	wt := e.worktreeFor("a")
	e.collabRecommitsA()
	e.collabForcePushesA()
	before := e.tip("a")
	class := e.classify("a")
	if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("unsaved work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := applyRemediation(e.ctx, cfgFor(t, e), "a", class, optOverwriteLocal)

	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("err = %v, want a refusal naming the uncommitted changes", err)
	}
	if got := e.tip("a"); got != before {
		t.Errorf("a moved to %s", got)
	}
}

// The same commits on another base leave nothing to merge in; new commits on
// the remote can be replayed one by one.
func TestRemediationOptions_FollowWhatTheRemoteHolds(t *testing.T) {
	same := remediationOptions(Classification{}, &remoteGap{})
	if contains(same, optMergeSquash) || contains(same, optMergeCherryPick) {
		t.Errorf("same commits: a merge was offered: %q", same)
	}
	if !contains(same, optOverwriteLocal) || !contains(same, optOverwriteRemote) || !contains(same, optStop) {
		t.Errorf("same commits: options = %q", same)
	}

	added := remediationOptions(Classification{RemoteOnly: []string{"abc"}}, &remoteGap{remoteOnly: []string{"abc"}})
	if !contains(added, optMergeCherryPick) || !contains(added, optMergeSquash) {
		t.Errorf("new commits on the remote: options = %q, want both merges", added)
	}
}

// answerRemediation stubs submit's question and records what was asked.
func answerRemediation(t *testing.T, answer string) *[]remoteAsk {
	t.Helper()
	var asked []remoteAsk
	orig := selectRemediation
	selectRemediation = func(title string, options []string) (string, error) {
		asked = append(asked, remoteAsk{title, options})
		return answer, nil
	}
	t.Cleanup(func() { selectRemediation = orig })
	return &asked
}

// Where only the base differs, submit asks about the base, and each answer
// maps onto the action that carries it out.
func TestDecideRemediation_SameCommitsAsksAboutTheBase(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.collabForcePushesA()
	class := e.classify("a")
	gap, ok := measureGap(e.ctx, "main", "origin", class)
	if !ok || !gap.sameCommits() {
		t.Fatalf("setup: gap = %+v, want the same commits on both sides", gap)
	}
	e.ctx.Interactive = true

	for answer, want := range map[string]string{
		optKeepLocalBase:  optOverwriteRemote,
		optTakeRemoteBase: optOverwriteLocal,
		optStop:           optStop,
	} {
		asked := answerRemediation(t, answer)
		got, err := decideRemediation(e.ctx, SubmitOpts{}, "a", class, false, &gap)
		if err != nil || got != want {
			t.Errorf("answer %q: action = %q, %v; want %q", answer, got, err, want)
		}
		ask := (*asked)[0]
		if !strings.Contains(ask.title, "same commits on a different base") {
			t.Errorf("title does not say what differs:\n%s", ask.title)
		}
		if contains(ask.options, optOverwriteLocal) || contains(ask.options, optOverwriteRemote) || contains(ask.options, optMergeSquash) {
			t.Errorf("options = %q, want only the choices about the base", ask.options)
		}
	}
}
