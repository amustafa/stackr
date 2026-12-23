package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/ui"
)

// remoteAsk is one question put to the operator about an unsettled remote.
type remoteAsk struct {
	title   string
	options []string
}

// answerRemoteAction stubs the prompt with a fixed answer and records what was
// asked. An answer that is not among the options fails the test.
func answerRemoteAction(t *testing.T, e *divEnv, answer string) *[]remoteAsk {
	t.Helper()
	var asked []remoteAsk
	orig := chooseRemoteAction
	chooseRemoteAction = func(title string, options []string) (string, error) {
		asked = append(asked, remoteAsk{title, options})
		for _, o := range options {
			if o == answer {
				return answer, nil
			}
		}
		t.Errorf("%q was not offered; options were %q", answer, options)
		return syncOptSkip, nil
	}
	t.Cleanup(func() { chooseRemoteAction = orig })
	e.ctx.Interactive = true
	return &asked
}

// collabRecommitsA gives the remote's a a new commit id for the same change,
// the way a rebase onto another base does, and force-pushes it.
func (e *divEnv) collabRecommitsA() {
	e.t.Helper()
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", "a", "origin/a")
	e.git(e.collab, "commit", "--amend", "--no-edit", "--reset-author")
}

func (e *divEnv) collabForcePushesA() string {
	e.t.Helper()
	e.git(e.collab, "push", "--force", "origin", "a")
	sha, _ := e.collab.RevParse("HEAD")
	return sha
}

// Unattended, the remote is still left alone, but the line says what the
// difference amounts to.
func TestSyncDecide_UnattendedNamesTheDifference(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.collabForcePushesA()
	before := e.tip("a")

	out := e.runUpdate(nil, false)

	if !strings.Contains(out, "same commits, different base") {
		t.Errorf("expected the difference to be named, got:\n%s", out)
	}
	if got := e.tip("a"); got != before {
		t.Errorf("a moved to %s", got)
	}
}

// With nothing on the remote that local lacks, there is nothing to pull down:
// the choice is between taking the remote whole and leaving both alone.
func TestSyncDecide_SameCommitsOffersNoPull(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.collabForcePushesA()
	before := e.tip("a")
	asked := answerRemoteAction(t, e, syncOptSkip)

	e.runUpdate(nil, false)

	if len(*asked) != 1 {
		t.Fatalf("asked %d times, want once", len(*asked))
	}
	ask := (*asked)[0]
	if !strings.Contains(ask.title, "same commits on a different base") {
		t.Errorf("the question does not name the difference:\n%s", ask.title)
	}
	for _, o := range ask.options {
		if o == syncOptPull {
			t.Error("pull was offered with nothing to pull")
		}
	}
	if got := e.tip("a"); got != before {
		t.Errorf("a moved to %s after skip", got)
	}
}

func TestSyncDecide_OverwriteLocalTakesTheRemoteWhole(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	// A commit of ours the remote lacks, so this is not merely another base.
	e.git(e.ctx.Git, "checkout", "a")
	e.commit(e.ctx.Git, "mine.txt", "mine\n", "local work the remote lacks")
	e.git(e.ctx.Git, "checkout", "c")
	theirs := e.collabForcePushesA()
	answerRemoteAction(t, e, syncOptOverwrite)

	out := e.runUpdate(nil, false)

	if got := e.tip("a"); got != theirs {
		t.Fatalf("a = %s, want the remote tip %s\n%s", got, theirs, out)
	}
	if rec := e.ctx.Store.PushRecordFor("origin", "a"); rec != theirs {
		t.Errorf("push record = %s, want %s", rec, theirs)
	}
	if cur, _ := e.ctx.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %s, want c untouched", cur)
	}
	g, _ := e.ctx.Store.ReadGraph()
	if g.Branches["a"].BranchRevision != theirs {
		t.Errorf("graph tip for a = %s, want %s", g.Branches["a"].BranchRevision, theirs)
	}
}

// The remote was rewritten and also gained a commit. Pulling brings down that
// commit alone, on top of local as it stands.
func TestSyncDecide_PullReplaysOnlyWhatTheRemoteAdded(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.commit(e.collab, "theirs.txt", "theirs\n", "their new commit")
	remote := e.collabForcePushesA()
	before := e.tip("a")
	asked := answerRemoteAction(t, e, syncOptPull)

	out := e.runUpdate(nil, false)

	if len(*asked) != 1 || !strings.Contains((*asked)[0].title, "1 new commit on the remote") {
		t.Errorf("asked = %+v, want one question naming the new commit", *asked)
	}
	if !e.hasFile("a", "theirs.txt") {
		t.Fatalf("a does not hold the remote's new file\n%s", out)
	}
	if parent := e.tip("a~1"); parent != before {
		t.Errorf("a~1 = %s, want the new commit alone on top of %s", parent, before)
	}
	if rec := e.ctx.Store.PushRecordFor("origin", "a"); rec != remote {
		t.Errorf("push record = %s, want the remote tip %s", rec, remote)
	}
	e.wantNoReplayLeftBehind()
}

// --update means "without asking", so a rewritten remote is reported, not
// asked about, even at a terminal.
func TestSyncDecide_UpdateFlagDoesNotAsk(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.collabForcePushesA()
	before := e.tip("a")
	asked := answerRemoteAction(t, e, syncOptOverwrite)

	e.runUpdate(nil, true)

	if len(*asked) != 0 {
		t.Errorf("asked %d times under --update", len(*asked))
	}
	if got := e.tip("a"); got != before {
		t.Errorf("a moved to %s", got)
	}
}

func TestSyncDecide_CancellingStopsTheSync(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	e.collabForcePushesA()
	orig := chooseRemoteAction
	chooseRemoteAction = func(string, []string) (string, error) { return "", ui.ErrCancelled }
	t.Cleanup(func() { chooseRemoteAction = orig })
	e.ctx.Interactive = true

	e.git(e.ctx.Git, "fetch", "origin")
	g, _ := e.ctx.Store.ReadGraph()
	err := updateFromRemote(e.ctx, g, cfgFor(t, e), nil, false)

	if !errors.Is(err, ErrSyncUpdateCancelled) {
		t.Fatalf("err = %v, want ErrSyncUpdateCancelled", err)
	}
}

// A branch rebased onto a newer trunk has not gained trunk's commits as its
// own: they are in neither count.
func TestMeasureGap_LeavesTrunkCommitsOut(t *testing.T) {
	e := setupPreflightStack(t)
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "trunk\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "a")
	e.git(e.ctx.Git, "rebase", "main")
	e.git(e.ctx.Git, "checkout", "c")

	class := e.classify("a")
	gap, ok := measureGap(e.ctx, "main", "origin", class)
	if !ok {
		t.Fatal("measureGap could not compare")
	}
	if got := gap.String(); got != "same commits, different base" {
		t.Errorf("gap = %q (local only %v, remote only %v)", got, gap.localOnly, gap.remoteOnly)
	}
}

// Same commits on another base: the choices are about the base, and keeping
// the local one settles the remote so that submit pushes without asking.
func TestSyncDecide_SameCommits_KeepLocalBaseSettlesTheRemote(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	theirs := e.collabForcePushesA()
	before := e.tip("a")
	asked := answerRemoteAction(t, e, syncOptKeepLocalBase)

	out := e.runUpdate(nil, false)

	if len(*asked) != 1 || !strings.Contains((*asked)[0].title, "same commits on a different base") {
		t.Fatalf("asked = %+v, want one question about the base", *asked)
	}
	for _, o := range (*asked)[0].options {
		if o == syncOptOverwrite || o == syncOptPull {
			t.Errorf("%q was offered where only the base differs", o)
		}
	}
	if got := e.tip("a"); got != before {
		t.Errorf("a moved to %s\n%s", got, out)
	}
	if rec := e.ctx.Store.PushRecordFor("origin", "a"); rec != theirs {
		t.Errorf("push record = %s, want the remote tip %s", rec, theirs)
	}
	e.wantDisposition(e.classify("a"), DispPushForce)
}

func TestSyncDecide_SameCommits_TakeRemoteBaseMovesTheBranch(t *testing.T) {
	e := setupPreflightStack(t)
	e.collabRecommitsA()
	theirs := e.collabForcePushesA()
	answerRemoteAction(t, e, syncOptTakeRemoteBase)

	out := e.runUpdate(nil, false)

	if got := e.tip("a"); got != theirs {
		t.Fatalf("a = %s, want the remote tip %s\n%s", got, theirs, out)
	}
}
