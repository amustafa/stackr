package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// collabAddsTo has the collaborator push one commit on top of a branch.
func (e *divEnv) collabAddsTo(branch, file string) string {
	e.t.Helper()
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", branch, "origin/"+branch)
	sha := e.commit(e.collab, file, "their work\n", "collaborator commit on "+branch)
	e.git(e.collab, "push", "origin", branch)
	return sha
}

func (e *divEnv) runUpdate(only map[string]bool, update bool) string {
	e.t.Helper()
	e.git(e.ctx.Git, "fetch", "origin")
	g, err := e.ctx.Store.ReadGraph()
	if err != nil {
		e.t.Fatal(err)
	}
	e.ctx.Quiet = false
	defer func() { e.ctx.Quiet = true }()
	return captureStdout(e.t, func() {
		if err := updateFromRemote(e.ctx, g, cfgFor(e.t, e), only, update); err != nil {
			e.t.Fatalf("updateFromRemote: %v", err)
		}
	})
}

func (e *divEnv) tip(ref string) string {
	e.t.Helper()
	sha, err := e.ctx.Git.RevParse(ref)
	if err != nil {
		e.t.Fatalf("rev-parse %s: %v", ref, err)
	}
	return sha
}

func (e *divEnv) hasFile(branch, file string) bool {
	_, err := e.ctx.Git.RunGitCapture("cat-file", "-e", branch+":"+file)
	return err == nil
}

// answerUpdate stubs the update prompt and reports what it was asked.
func answerUpdate(t *testing.T, answer bool) *[]string {
	t.Helper()
	var asked []string
	orig := confirmUpdate
	confirmUpdate = func(prompt string) (bool, error) {
		asked = append(asked, prompt)
		return answer, nil
	}
	t.Cleanup(func() { confirmUpdate = orig })
	return &asked
}

func TestSyncUpdate_FastForwardsABranchThatIsOnlyBehind(t *testing.T) {
	e := setupPreflightStack(t)
	theirs := e.collabAddsTo("a", "theirs.txt")

	out := e.runUpdate(nil, true)

	if got := e.tip("a"); got != theirs {
		t.Fatalf("a = %s, want the remote tip %s\n%s", got, theirs, out)
	}
	if rec := e.ctx.Store.PushRecordFor("origin", "a"); rec != theirs {
		t.Errorf("push record = %s, want %s: local now holds the remote, accepted as ours", rec, theirs)
	}
	if cur, _ := e.ctx.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %s, want c untouched", cur)
	}
	g, _ := e.ctx.Store.ReadGraph()
	if g.Branches["a"].BranchRevision != theirs {
		t.Errorf("graph tip for a = %s, want %s", g.Branches["a"].BranchRevision, theirs)
	}
}

// Local a was rewritten after it was pushed, so the collaborator's commit
// cannot be fast-forwarded to: it is replayed on top.
func TestSyncUpdate_ReplaysNewCommitsOntoARewrittenBranch(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabAddsTo("a", "theirs.txt")

	e.git(e.ctx.Git, "checkout", "a")
	e.git(e.ctx.Git, "commit", "--amend", "-m", "work on a, reworded")
	e.git(e.ctx.Git, "checkout", "c")
	before := e.tip("a")

	out := e.runUpdate(nil, true)

	if !e.hasFile("a", "theirs.txt") {
		t.Fatalf("a does not hold the collaborator's file\n%s", out)
	}
	if parent := e.tip("a~1"); parent != before {
		t.Errorf("a~1 = %s, want the commit replayed on top of %s", parent, before)
	}
	if cur, _ := e.ctx.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %s, want to be put back on c", cur)
	}
	// The branch now carries everything the remote does, so the next submit
	// may force it without asking.
	e.wantDisposition(e.classify("a"), DispPushForce)
}

func TestSyncUpdate_UnattendedWithoutUpdateOnlyReports(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabAddsTo("a", "theirs.txt")
	before := e.tip("a")

	out := e.runUpdate(nil, false)

	if got := e.tip("a"); got != before {
		t.Fatalf("a moved to %s with nobody asked", got)
	}
	for _, want := range []string{"origin/a has 1 new commit", "--update"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in:\n%s", want, out)
		}
	}
}

func TestSyncUpdate_AsksPerBranchAndHonoursTheAnswer(t *testing.T) {
	for _, answer := range []bool{false, true} {
		e := setupPreflightStack(t)
		theirs := e.collabAddsTo("b", "theirs.txt")
		before := e.tip("b")
		asked := answerUpdate(t, answer)
		e.ctx.Interactive = true

		e.runUpdate(nil, false)

		if len(*asked) != 1 || !strings.Contains((*asked)[0], "Update b?") ||
			!strings.Contains((*asked)[0], "collaborator commit on b") {
			t.Fatalf("answer=%v: prompts = %q, want one naming b and the commit", answer, *asked)
		}
		want := before
		if answer {
			want = theirs
		}
		if got := e.tip("b"); got != want {
			t.Errorf("answer=%v: b = %s, want %s", answer, got, want)
		}
	}
}

// A remote somebody rewrote is a decision, not news. Sync says so and leaves
// both sides alone.
func TestSyncUpdate_LeavesARewrittenRemoteAlone(t *testing.T) {
	e := setupPreflightStack(t)
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", "a", "origin/a")
	e.git(e.collab, "commit", "--amend", "-m", "their rewrite")
	e.git(e.collab, "push", "--force", "origin", "a")
	before := e.tip("a")

	out := e.runUpdate(nil, true)

	if got := e.tip("a"); got != before {
		t.Fatalf("a moved to %s over a rewritten remote", got)
	}
	if !strings.Contains(out, "somebody else pushed") {
		t.Errorf("expected the rewrite to be reported, got:\n%s", out)
	}
}

func TestSyncUpdate_SkipsABranchWhoseWorktreeIsDirty(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabAddsTo("c", "theirs.txt")
	before := e.tip("c")
	if err := os.WriteFile(filepath.Join(e.ctx.Git.Dir, "c.txt"), []byte("uncommitted\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := e.runUpdate(nil, true)

	if got := e.tip("c"); got != before {
		t.Fatalf("c moved to %s under uncommitted changes", got)
	}
	if !strings.Contains(out, "uncommitted changes") {
		t.Errorf("expected the reason, got:\n%s", out)
	}
}

func TestSyncUpdate_ScopeLimitsWhichBranchesAreTouched(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabAddsTo("a", "theirs-a.txt")
	theirsB := e.collabAddsTo("b", "theirs-b.txt")
	beforeA := e.tip("a")

	e.runUpdate(map[string]bool{"b": true}, true)

	if got := e.tip("a"); got != beforeA {
		t.Errorf("a = %s, want it untouched outside the scope", got)
	}
	if got := e.tip("b"); got != theirsB {
		t.Errorf("b = %s, want %s", got, theirsB)
	}
}

func TestSync_StackLeavesOtherStacksAlone(t *testing.T) {
	e := setupPreflightStack(t)

	// A second stack off trunk, with news of its own on the remote.
	e.git(e.ctx.Git, "checkout", "main")
	if err := Create(e.ctx, CreateOpts{Name: "other"}); err != nil {
		t.Fatalf("Create other: %v", err)
	}
	e.commit(e.ctx.Git, "other.txt", "other\n", "work on other")
	g, _ := e.ctx.Store.ReadGraph()
	g.Branches["other"].BranchRevision = e.tip("other")
	e.ctx.Store.WriteGraph(g)
	e.pushAndRecord("other")
	e.collabAddsTo("other", "theirs-other.txt")
	beforeOther := e.tip("other")

	theirsA := e.collabAddsTo("a", "theirs-a.txt")
	e.git(e.ctx.Git, "checkout", "b")

	if err := Sync(e.ctx, SyncOpts{Restack: true, Stack: true, Update: true}); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if got := e.tip("a"); got != theirsA {
		t.Errorf("a = %s, want %s: it is in b's stack", got, theirsA)
	}
	if got := e.tip("other"); got != beforeOther {
		t.Errorf("other = %s, want it untouched: it is not in b's stack", got)
	}
	// The update is carried up the stack by the restack that follows it.
	for _, branch := range []string{"b", "c"} {
		if !e.hasFile(branch, "theirs-a.txt") {
			t.Errorf("%s was not restacked onto the updated a", branch)
		}
	}
}

func TestSync_StackNeedsATrackedBranch(t *testing.T) {
	e := setupPreflightStack(t)
	e.git(e.ctx.Git, "checkout", "main")

	err := Sync(e.ctx, SyncOpts{Restack: true, Stack: true})
	if err == nil || !strings.Contains(err.Error(), "--stack") {
		t.Fatalf("err = %v, want a refusal that names --stack", err)
	}
}
