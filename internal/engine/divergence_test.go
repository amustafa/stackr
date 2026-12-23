package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/git"
	"github.com/amustafa/stackr/internal/store"
)

// divEnv is a local clone wired to a bare remote, plus a second clone standing
// in for a collaborator. Everything here runs against real git.
type divEnv struct {
	t      *testing.T
	ctx    *context.Context
	collab *git.Runner
}

func newDivEnv(t *testing.T) *divEnv {
	t.Helper()
	ctx, remoteDir := setupGetTestEnv(t)

	collabDir := t.TempDir()
	collab := &git.Runner{Dir: collabDir}
	if _, err := collab.RunGitCapture("clone", remoteDir, "."); err != nil {
		t.Fatalf("collaborator clone: %v", err)
	}
	collab.RunGitCapture("config", "user.email", "collab@test.com")
	collab.RunGitCapture("config", "user.name", "Collab")

	return &divEnv{t: t, ctx: ctx, collab: collab}
}

func (e *divEnv) write(r *git.Runner, name, content string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(r.Dir, name), []byte(content), 0o644); err != nil {
		e.t.Fatalf("write %s: %v", name, err)
	}
}

func (e *divEnv) commit(r *git.Runner, name, content, msg string) string {
	e.t.Helper()
	e.write(r, name, content)
	if _, err := r.RunGitCapture("add", name); err != nil {
		e.t.Fatalf("add %s: %v", name, err)
	}
	if err := r.RunGit("commit", "-m", msg); err != nil {
		e.t.Fatalf("commit %q: %v", msg, err)
	}
	sha, _ := r.RevParse("HEAD")
	return sha
}

func (e *divEnv) git(r *git.Runner, args ...string) {
	e.t.Helper()
	if err := r.RunGit(args...); err != nil {
		e.t.Fatalf("git %v: %v", args, err)
	}
}

// pushAndRecord publishes a branch the way Submit would, including the Push
// Record. Tests that omit the record are simulating a fresh clone.
func (e *divEnv) pushAndRecord(branch string) {
	e.t.Helper()
	e.git(e.ctx.Git, "push", "-u", "origin", branch)
	e.git(e.ctx.Git, "fetch", "origin")
	sha, _ := e.ctx.Git.RevParse("refs/remotes/origin/" + branch)
	if err := e.ctx.Store.SetPushRecord("origin", branch, sha); err != nil {
		e.t.Fatalf("SetPushRecord: %v", err)
	}
}

// pushAsFreshClone publishes a branch and then forgets having done so: no Push
// Record, and no push in the remote-tracking reflog. It leaves this clone with
// no claim on the remote, which is what sends ClassifyBranch to the content
// tiers.
func (e *divEnv) pushAsFreshClone(branch string) {
	e.t.Helper()
	e.git(e.ctx.Git, "push", "-u", "origin", branch)
	e.forgetOwnPushes(branch)
}

func (e *divEnv) forgetOwnPushes(branch string) {
	e.t.Helper()
	e.git(e.ctx.Git, "reflog", "expire", "--expire=all", "refs/remotes/origin/"+branch)
}

// backdatePushRecord rewrites when a Push Record was written. Records and
// reflog entries carry one-second timestamps, so a test that pushes again
// straight after recording needs the record moved into the past ("" removes
// the timestamp altogether).
func (e *divEnv) backdatePushRecord(branch, at string) {
	e.t.Helper()
	path := filepath.Join(e.ctx.Store.Root(), "push_records.json")
	data, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatalf("read push records: %v", err)
	}
	var recs store.PushRecords
	if err := json.Unmarshal(data, &recs); err != nil {
		e.t.Fatalf("parse push records: %v", err)
	}
	entry := recs.Remotes["origin"][branch]
	entry.UpdatedAt = at
	recs.Remotes["origin"][branch] = entry
	out, _ := json.MarshalIndent(&recs, "", "  ")
	if err := os.WriteFile(path, out, 0o644); err != nil {
		e.t.Fatalf("write push records: %v", err)
	}
}

func (e *divEnv) classify(branch string) Classification {
	e.t.Helper()
	e.git(e.ctx.Git, "fetch", "origin")
	res, err := ClassifyBranch(e.ctx, "origin", branch)
	if err != nil {
		e.t.Fatalf("ClassifyBranch(%s): %v", branch, err)
	}
	return res
}

func (e *divEnv) wantDisposition(got Classification, want Disposition) {
	e.t.Helper()
	if got.Disposition != want {
		e.t.Fatalf("disposition = %v (%s), want %v", got.Disposition, got.Reason, want)
	}
}

// --- Cases that MUST classify as lossless: stackr's own local rewrites -------

func TestClassify_FirstPushHasNoRemote(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f.txt", "work\n", "work")

	got := e.classify("feat")
	e.wantDisposition(got, DispPushPlain)
	if got.RemoteSHA != "" {
		t.Errorf("RemoteSHA = %q, want empty so the lease asserts absence", got.RemoteSHA)
	}
}

func TestClassify_UpToDate(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f.txt", "work\n", "work")
	e.pushAndRecord("feat")

	e.wantDisposition(e.classify("feat"), DispNoPush)
}

func TestClassify_RebaseOntoNewTrunkIsLossless(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.pushAndRecord("feat")

	// Trunk moves; the branch is restacked onto it and gains a commit.
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "moved\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")
	e.commit(e.ctx.Git, "f3.txt", "three\n", "c3")

	got := e.classify("feat")
	e.wantDisposition(got, DispPushForce)
	if got.RemoteSHA == "" {
		t.Error("a force push needs a lease pin")
	}
}

// The Push Record makes this free; the point of the test is that the content
// tiers agree, so a fresh clone reaches the same answer.
func TestClassify_SquashIsLosslessWithoutPushRecord(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.commit(e.ctx.Git, "f3.txt", "three\n", "c3")
	e.pushAsFreshClone("feat")

	// Collapse the three commits into one.
	e.git(e.ctx.Git, "reset", "--soft", "main")
	e.git(e.ctx.Git, "commit", "-m", "squashed")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

func TestClassify_AbsorbIsLosslessWithoutPushRecord(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.pushAsFreshClone("feat")

	// Absorb a change into an earlier commit, touching a region that commit did
	// not itself create. Patch-id equivalence breaks here; content containment
	// does not.
	e.write(e.ctx.Git, "f3.txt", "absorbed\n")
	e.git(e.ctx.Git, "add", "f3.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// A known and unavoidable false positive: amending the very hunk the remote
// commit introduced looks identical to a collaborator amending it. Both sides
// hold the same file at different content with no common version in the base,
// so the three-way merge is an add/add conflict.
//
// No content-only predicate can separate these two — which is precisely why the
// Push Record is primary rather than a shortcut. The second half of this test
// shows tier 0 clearing it.
func TestClassify_SameRegionAmendIsAKnownFalsePositiveCuredByTier0(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.pushAsFreshClone("feat")

	e.write(e.ctx.Git, "f2.txt", "two\nabsorbed\n")
	e.git(e.ctx.Git, "add", "f2.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")

	withoutRecord := e.classify("feat")
	e.wantDisposition(withoutRecord, DispNeedsDecision)

	// Now record what we actually left on the remote, as a real submit would.
	remoteSHA, _ := e.ctx.Git.RevParse("refs/remotes/origin/feat")
	if err := e.ctx.Store.SetPushRecord("origin", "feat", remoteSHA); err != nil {
		t.Fatal(err)
	}
	e.wantDisposition(e.classify("feat"), DispPushForce)
}

func TestClassify_SplitIsLosslessWithoutPushRecord(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.write(e.ctx.Git, "a.txt", "a\n")
	e.write(e.ctx.Git, "b.txt", "b\n")
	e.git(e.ctx.Git, "add", "a.txt", "b.txt")
	e.git(e.ctx.Git, "commit", "-m", "both at once")
	e.pushAsFreshClone("feat")

	// Split that one commit into two, same end state.
	e.git(e.ctx.Git, "reset", "--hard", "main")
	e.commit(e.ctx.Git, "a.txt", "a\n", "just a")
	e.commit(e.ctx.Git, "b.txt", "b\n", "just b")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// The case that defeats patch-id outright: trunk edits a line *adjacent* to a
// branch hunk, so the rebased commit's patch-id changes even though nothing
// about the branch's own work did.
func TestClassify_RestackOverAdjacentTrunkEditIsLossless(t *testing.T) {
	e := newDivEnv(t)
	e.commit(e.ctx.Git, "shared.txt", "line1\nline2\nline3\nline4\nline5\n", "seed")
	e.git(e.ctx.Git, "push", "origin", "main")

	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "shared.txt", "line1\nline2\nline3\nline4\nBRANCH\n", "branch edits the tail")
	e.pushAsFreshClone("feat")

	// Trunk edits line1 — different hunk, but it lands in the branch commit's
	// diff context.
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "shared.txt", "TRUNK\nline2\nline3\nline4\nline5\n", "trunk edits the head")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// --- Cases that MUST stop -----------------------------------------------------

func TestClassify_CollaboratorCommitStops(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	// Collaborator adds work we have never seen.
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-b", "feat", "origin/feat")
	e.commit(e.collab, "theirs.txt", "their work\n", "collaborator commit")
	e.git(e.collab, "push", "origin", "feat")

	// Meanwhile we restack locally.
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if len(got.RemoteOnly) == 0 {
		t.Error("RemoteOnly should name the collaborator's commit so remediation can replay it")
	}
}

// A revert cancels against the commit it undoes, so whole-branch containment
// (tier 1) reports "safe". Tier 2 replays commits individually and catches it.
func TestClassify_CollaboratorRevertStops(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "danger.txt", "risky\n", "c2 risky")
	e.pushAsFreshClone("feat")

	// Collaborator reverts the risky commit.
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-b", "feat", "origin/feat")
	e.git(e.collab, "revert", "--no-edit", "HEAD")
	e.git(e.collab, "push", "origin", "feat")

	// We restack, still holding the reverted work.
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "moved\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
}

// The sharpest case, and the reason the Push Record is primary. The
// collaborator drops a commit and force-pushes, so the remote becomes a strict
// ANCESTOR of local: every content test says "safe" and git would not even
// require a force. Only "the remote moved off what we left there" catches it.
func TestClassify_CollaboratorDroppedCommitStops(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.pushAndRecord("feat")

	// Collaborator drops c2 and force-pushes.
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-b", "feat", "origin/feat")
	e.git(e.collab, "reset", "--hard", "HEAD~1")
	e.git(e.collab, "push", "--force", "origin", "feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)

	// Prove the trap is real: without the record, this looks like an ordinary
	// fast-forward and c2 would be silently resurrected.
	if err := e.ctx.Store.DeletePushRecordsForBranch("feat"); err != nil {
		t.Fatal(err)
	}
	e.forgetOwnPushes("feat")
	withoutRecord := e.classify("feat")
	if withoutRecord.Disposition != DispPushPlain {
		t.Fatalf("expected the content tiers to be fooled (DispPushPlain), got %v — "+
			"if this now stops, the ladder changed and tier 0's primacy should be re-argued",
			withoutRecord.Disposition)
	}
}

func TestClassify_LocalBehindRemoteStops(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-b", "feat", "origin/feat")
	e.commit(e.collab, "theirs.txt", "ahead\n", "they moved ahead")
	e.git(e.collab, "push", "origin", "feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
}

func TestClassify_UnrelatedHistoriesStops(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAsFreshClone("feat")

	// Replace the branch with a history that shares no ancestry at all.
	e.git(e.ctx.Git, "checkout", "--orphan", "orphan-tmp")
	if _, err := e.ctx.Git.RunGitCapture("rm", "-rf", "."); err != nil {
		t.Fatalf("rm: %v", err)
	}
	e.commit(e.ctx.Git, "z.txt", "alone\n", "orphan root")
	e.git(e.ctx.Git, "branch", "-M", "feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
}

// Tier 0 must win even when the content tiers would have to work hard: a
// restacked branch whose remote we ourselves last wrote is force-pushable with
// no content analysis at all.
func TestClassify_PushRecordShortCircuitsContentTiers(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	remoteSHA, _ := e.ctx.Git.RevParse("refs/remotes/origin/feat")

	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "moved\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")

	got := e.classify("feat")
	e.wantDisposition(got, DispPushForce)
	if got.RemoteSHA != remoteSHA {
		t.Errorf("lease pin = %s, want the SHA we inspected %s", got.RemoteSHA, remoteSHA)
	}
}

// A Push Record mismatch says somebody else wrote to this branch, and the
// content tiers must NOT be able to clear it.
//
// The trap: a collaborator force-pushes a branch with a commit REMOVED, and we
// have independently restacked. Their deletion now sits outside the merge base
// entirely, so merging them in is a no-op and every content test reports
// "nothing to lose" — while force-pushing would resurrect the commit they
// deliberately dropped.
func TestClassify_PushRecordMismatchIsNotClearableByContentTiers(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.commit(e.ctx.Git, "risky.txt", "risky\n", "c2 risky")
	e.pushAndRecord("feat")

	// Collaborator drops the risky commit and force-pushes.
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-b", "feat", "origin/feat")
	e.git(e.collab, "reset", "--hard", "HEAD~1")
	e.git(e.collab, "push", "--force", "origin", "feat")

	// We restack over a moved trunk, so the refs genuinely diverge and their
	// deletion falls outside the merge base.
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "moved\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if !strings.Contains(got.Reason, "somebody else pushed") {
		t.Errorf("reason = %q, want it to name the push-record mismatch", got.Reason)
	}
}

// --- Pushes made outside stackr, and commits others add on top ----------------

const longAgo = "2000-01-01T00:00:00Z"

// rebaseOntoMovedTrunk rewrites feat's history the way a restack does, so the
// refs genuinely diverge.
func (e *divEnv) rebaseOntoMovedTrunk() {
	e.t.Helper()
	e.git(e.ctx.Git, "checkout", "main")
	e.commit(e.ctx.Git, "trunk.txt", "moved\n", "trunk moves")
	e.git(e.ctx.Git, "checkout", "feat")
	e.git(e.ctx.Git, "rebase", "main")
}

// A raw `git push` never reaches the Push Record, but git logs it in the
// remote-tracking reflog. What it left on the remote is ours all the same.
func TestClassify_RawPushFromThisCloneIsOurs(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")
	e.backdatePushRecord("feat", longAgo)

	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.git(e.ctx.Git, "push", "origin", "feat") // outside stackr: the record goes stale
	e.rebaseOntoMovedTrunk()

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

func TestClassify_RawPushWithNoRecordAtAllIsOurs(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.git(e.ctx.Git, "push", "-u", "origin", "feat")

	// A same-region amend defeats the content tiers (see the known false
	// positive above), so only the reflog can clear this.
	e.write(e.ctx.Git, "f1.txt", "one\namended\n")
	e.git(e.ctx.Git, "add", "f1.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// An older push must not overrule a record with no timestamp: the remote
// descending from something we pushed once says nothing about a later write.
func TestClassify_UndatedRecordIsNotOverruledByThePushReflog(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")
	e.backdatePushRecord("feat", "")

	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")
	e.git(e.ctx.Git, "push", "origin", "feat")
	e.rebaseOntoMovedTrunk()

	// The remote descends from the record, so this is read as commits added
	// on top of it — never as wholly ours.
	got := e.classify("feat")
	if !got.RemoteAdded {
		t.Fatalf("RemoteAdded = false (%v, %s), want the record to stay the reference point",
			got.Disposition, got.Reason)
	}
}

// collaboratorAdds has the collaborator push one commit on top of feat.
func (e *divEnv) collaboratorAdds(file, msg string) string {
	e.t.Helper()
	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", "feat", "origin/feat")
	sha := e.commit(e.collab, file, "their work\n", msg)
	e.git(e.collab, "push", "origin", "feat")
	return sha
}

// Somebody added a commit on top of what we left, and our branch already
// carries it. Nothing was removed and nothing is missing, so forcing is
// lossless even though the remote is no longer what we pushed.
func TestClassify_RemoteAdditionAlreadyInLocalIsLossless(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	theirs := e.collaboratorAdds("theirs.txt", "collaborator commit")
	e.git(e.ctx.Git, "fetch", "origin")
	e.git(e.ctx.Git, "cherry-pick", theirs)
	e.rebaseOntoMovedTrunk()

	got := e.classify("feat")
	e.wantDisposition(got, DispPushForce)
	if got.RemoteSHA != theirs {
		t.Errorf("lease pin = %s, want the remote tip we inspected %s", got.RemoteSHA, theirs)
	}
}

func TestClassify_RemoteAdditionMissingLocallyNamesExactlyThoseCommits(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	have := e.collaboratorAdds("have.txt", "we will pick this one")
	e.git(e.ctx.Git, "fetch", "origin")
	e.git(e.ctx.Git, "cherry-pick", have)
	missing := e.collaboratorAdds("missing.txt", "we never saw this one")
	e.rebaseOntoMovedTrunk()

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if !got.RemoteAdded {
		t.Error("RemoteAdded = false, want the remote read as ours plus additions")
	}
	if len(got.RemoteOnly) != 1 || got.RemoteOnly[0] != missing {
		t.Errorf("RemoteOnly = %v, want only %s", got.RemoteOnly, missing)
	}
}

// A revert of a commit we lack replays as a no-op on its own. It still has to
// come down with the commit it undoes, or we would keep what they took back.
func TestClassify_RemoteAdditionsComeDownFromTheFirstMissingOne(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	added := e.collaboratorAdds("theirs.txt", "collaborator commit")
	e.git(e.collab, "revert", "--no-edit", "HEAD")
	e.git(e.collab, "push", "origin", "feat")
	reverted, _ := e.collab.RevParse("HEAD")
	e.rebaseOntoMovedTrunk()

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if len(got.RemoteOnly) != 2 || got.RemoteOnly[0] != added || got.RemoteOnly[1] != reverted {
		t.Errorf("RemoteOnly = %v, want [%s %s]", got.RemoteOnly, added, reverted)
	}
}

// Pulling a collaborator's commit and building on it leaves the remote an
// ancestor of local. The remote only grew since we left it, so this is a plain
// push, not a rewind.
func TestClassify_RemoteGrewAndLocalBuiltOnItIsAPlainPush(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "f1.txt", "one\n", "c1")
	e.pushAndRecord("feat")

	e.collaboratorAdds("theirs.txt", "collaborator commit")
	e.git(e.ctx.Git, "fetch", "origin")
	e.git(e.ctx.Git, "merge", "--ff-only", "origin/feat")
	e.commit(e.ctx.Git, "f2.txt", "two\n", "c2")

	e.wantDisposition(e.classify("feat"), DispPushPlain)
}

// The push reflog belongs to the remote-tracking ref and outlives the local
// branch. A name that is deleted and reused must not inherit the earlier
// branch's pushes: the remote still holds that branch's work, which the new
// branch has never seen.
func TestClassify_ReusedBranchNameDoesNotInheritEarlierPushes(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "old.txt", "old\n", "the first feat")
	e.git(e.ctx.Git, "push", "-u", "origin", "feat")

	// Deleted with raw git, so nothing but the reflog's own dates can tell the
	// two lifetimes apart. They are whole seconds.
	e.git(e.ctx.Git, "checkout", "main")
	e.git(e.ctx.Git, "branch", "-D", "feat")
	time.Sleep(1100 * time.Millisecond)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "new.txt", "new\n", "the second feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)

	// A push from the new branch is its own, and counts again.
	e.git(e.ctx.Git, "push", "--force", "origin", "feat")
	e.write(e.ctx.Git, "new.txt", "new\namended\n")
	e.git(e.ctx.Git, "add", "new.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")
	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// Deleting a branch through stackr drops the reflog evidence along with the
// Push Record, so the name is clean at once, whatever the clock says.
func TestDelete_ForgetsOwnPushesToTheBranch(t *testing.T) {
	e := setupPreflightStack(t)
	if _, ok := e.ctx.Git.LastOwnPush("origin", "c"); !ok {
		t.Fatal("setup: c's push is not in the reflog")
	}
	if _, err := Delete(e.ctx, DeleteOpts{Name: "c", Force: true}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if push, ok := e.ctx.Git.LastOwnPush("origin", "c"); ok {
		t.Errorf("c's push %s is still in the reflog after the branch was deleted", push.SHA)
	}
}

// A Push Record and a raw push written in the same second cannot be put in
// order, and here the order decides everything: read as "we last left A", the
// collaborator's replacement looks like commits added on top of ours and
// clears a force push that would bring back the x.txt they removed.
func TestClassify_TiedEvidenceThatChangesTheVerdictNeedsADecision(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	base := e.commit(e.ctx.Git, "feat.txt", "feat\n", "work on feat")
	e.pushAndRecord("feat")

	e.commit(e.ctx.Git, "x.txt", "x\n", "add x")
	e.git(e.ctx.Git, "push", "origin", "feat")
	push, ok := e.ctx.Git.LastOwnPush("origin", "feat")
	if !ok {
		t.Fatal("setup: the raw push is not in the reflog")
	}
	e.backdatePushRecord("feat", push.At.UTC().Format(time.RFC3339))

	e.write(e.ctx.Git, "y.txt", "y\n")
	e.git(e.ctx.Git, "add", "y.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")

	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", "feat", base)
	e.commit(e.collab, "y.txt", "y\n", "their y, without x")
	e.git(e.collab, "push", "--force", "origin", "feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if !got.EvidenceUnclear {
		t.Errorf("EvidenceUnclear = false (%s), want the tie reported as such", got.Reason)
	}
}

// The same tie, but both readings of it reach the same verdict: nothing to ask.
func TestClassify_TiedEvidenceThatAgreesIsNotAsked(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "feat.txt", "feat\n", "work on feat")
	e.pushAndRecord("feat")

	e.commit(e.ctx.Git, "x.txt", "x\n", "add x")
	e.git(e.ctx.Git, "push", "origin", "feat")
	push, _ := e.ctx.Git.LastOwnPush("origin", "feat")
	e.backdatePushRecord("feat", push.At.UTC().Format(time.RFC3339))

	e.git(e.ctx.Git, "commit", "--amend", "-m", "add x, reworded")

	e.wantDisposition(e.classify("feat"), DispPushForce)
}

// Once the entry that created the branch has expired, a push older than what
// is left of the reflog cannot be placed: it may be this branch's own, or that
// of an earlier branch of the same name. It must neither be trusted outright
// nor thrown away — here it is the only thing that shows the remote was
// rewritten, which the content tiers alone would wave through.
func TestClassify_PushOlderThanTheSurvivingReflogIsNotDiscarded(t *testing.T) {
	e := newDivEnv(t)
	e.git(e.ctx.Git, "checkout", "-b", "feat")
	e.commit(e.ctx.Git, "x.txt", "x\n", "add x")
	e.git(e.ctx.Git, "push", "-u", "origin", "feat")

	time.Sleep(1100 * time.Millisecond) // reflog times are whole seconds
	e.write(e.ctx.Git, "y.txt", "y\n")
	e.git(e.ctx.Git, "add", "y.txt")
	e.git(e.ctx.Git, "commit", "--amend", "--no-edit")
	// Expire everything but the amend, creation entry included.
	e.git(e.ctx.Git, "reflog", "delete", "refs/heads/feat@{1}")
	e.git(e.ctx.Git, "reflog", "delete", "refs/heads/feat@{1}")
	if _, created, ok := e.ctx.Git.BranchReflogStart("feat"); !ok || created {
		t.Fatalf("setup: ok=%v created=%v, want a reflog that no longer reaches the creation", ok, created)
	}

	e.git(e.collab, "fetch", "origin")
	e.git(e.collab, "checkout", "-B", "feat", "origin/main")
	e.commit(e.collab, "y.txt", "y\n", "their y, without x")
	e.git(e.collab, "push", "--force", "origin", "feat")

	got := e.classify("feat")
	e.wantDisposition(got, DispNeedsDecision)
	if !got.EvidenceUnclear {
		t.Errorf("EvidenceUnclear = false (%s)", got.Reason)
	}

	// With no push on record at all, the content tiers are all there is, and
	// they see nothing wrong: this is the verdict the push stands against.
	e.forgetOwnPushes("feat")
	e.wantDisposition(e.classify("feat"), DispPushForce)
}
