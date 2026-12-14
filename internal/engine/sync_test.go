package engine

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/git"
)

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	fn()

	w.Close()
	var buf bytes.Buffer
	io.Copy(&buf, r)
	return buf.String()
}

// A branch created and worked on in its own worktree (as `git worktree add -b`
// or `sr create --worktree` would leave it) must not survive sync as an
// orphaned checkout once its branch is merged and cleaned up: git refuses to
// force-delete a branch checked out elsewhere, and even where it doesn't, a
// worktree pointing at a branch the graph no longer knows about is stray
// debris. cleanMergedBranches must remove the worktree, not just the branch.
func TestCleanMergedBranches_RemovesWorktreeOfMergedBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	trunkRev, err := c.Git.RevParse(trunk)
	if err != nil {
		t.Fatalf("rev-parse trunk: %v", err)
	}

	wtDir := t.TempDir()
	if _, err := c.Git.RunGitCapture("worktree", "add", wtDir, "-b", "feature"); err != nil {
		t.Fatalf("worktree add: %v", err)
	}

	wtCtx := &context.Context{Git: &git.Runner{Dir: wtDir}, Quiet: true}
	commitFile(t, wtCtx, "feature.txt", "the feature", "feat: add feature")

	featureRev, err := wtCtx.Git.RevParse("feature")
	if err != nil {
		t.Fatalf("rev-parse feature: %v", err)
	}

	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	if err := g.AddBranch("feature", trunk, trunkRev, featureRev); err != nil {
		t.Fatalf("add branch: %v", err)
	}
	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatalf("write graph: %v", err)
	}

	// Simulate GitHub's "Squash and merge" on trunk, in the primary checkout —
	// same content, a brand-new commit with a different SHA.
	commitFile(t, c, "feature.txt", "the feature", "feat: add feature (#7)")

	cleaned, _ := cleanMergedBranches(c, g, trunk, false)

	if len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned, got %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); exists {
		t.Error("merged branch still exists after cleanup")
	}
	if wtPath, _ := c.Git.WorktreeForBranch("feature"); wtPath != "" {
		t.Errorf("worktree %s for merged branch was not removed", wtPath)
	}
	entries, err := c.Git.WorktreeList()
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	for _, e := range entries {
		if sameWorktree(e.Path, wtDir) {
			t.Errorf("worktree %s still registered after merged-branch cleanup", wtDir)
		}
	}
}

// setupSquashMergedFeatureWorktree builds the shape the worktree-sync tests
// need: a "feature" branch living in its own worktree, tracked in the
// graph, whose work has already been squash-merged onto remote main and whose
// remote branch is gone — exactly what a merged-and-deleted GitHub PR leaves
// behind. The primary checkout is left on main; callers move it if the case
// under test needs trunk free.
func setupSquashMergedFeatureWorktree(t *testing.T) (c *context.Context, featureCtx *context.Context, wtDir, remoteDir string) {
	t.Helper()

	c, remoteDir = setupGetTestEnv(t)

	wtDir = t.TempDir()
	if _, err := c.Git.RunGitCapture("worktree", "add", wtDir, "-b", "feature", "main"); err != nil {
		t.Fatalf("worktree add: %v", err)
	}

	featureCtx = &context.Context{Git: &git.Runner{Dir: wtDir}, Store: c.Store, Quiet: false}
	commitFile(t, featureCtx, "feature.txt", "the feature", "feat: add feature")
	if err := featureCtx.Git.RunGit("push", "-u", "origin", "feature"); err != nil {
		t.Fatalf("push feature: %v", err)
	}

	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	mainRev, _ := c.Git.RevParse("main")
	featureRev, _ := featureCtx.Git.RevParse("feature")
	if err := g.AddBranch("feature", "main", mainRev, featureRev); err != nil {
		t.Fatalf("add branch: %v", err)
	}
	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatalf("write graph: %v", err)
	}

	// Simulate GitHub's "Squash and merge": push the equivalent content to
	// remote main directly, from a throwaway clone, and delete remote feature
	// — exactly what happens when a PR is squash-merged and its branch
	// deleted on GitHub.
	mergeDir := t.TempDir()
	mergeRunner := &git.Runner{Dir: mergeDir}
	mergeRunner.RunGitCapture("clone", remoteDir, ".")
	mergeRunner.RunGitCapture("config", "user.email", "test@test.com")
	mergeRunner.RunGitCapture("config", "user.name", "Test")
	if err := mergeRunner.RunGit("checkout", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	if err := mergeRunner.RunGit("merge", "--squash", "origin/feature"); err != nil {
		t.Fatalf("squash merge: %v", err)
	}
	if err := mergeRunner.RunGit("commit", "-m", "feat: add feature (#7)"); err != nil {
		t.Fatalf("commit squash: %v", err)
	}
	if err := mergeRunner.RunGit("push", "origin", "main"); err != nil {
		t.Fatalf("push main: %v", err)
	}
	if err := mergeRunner.RunGit("push", "origin", "--delete", "feature"); err != nil {
		t.Fatalf("delete remote feature: %v", err)
	}
	return c, featureCtx, wtDir, remoteDir
}

// When sync runs from inside the very worktree holding the branch that just
// got merged, cleanMergedBranches can't remove that worktree: a running process
// can't delete the directory it's executing in. It vacates the branch instead,
// and sync must say so rather than silently leaving a stale checkout with no
// explanation.
//
// Here trunk is free, so vacating lands the worktree on trunk itself.
func TestSync_NotesStaleWorktreeWhenOwnBranchMerges(t *testing.T) {
	c, featureCtx, _, _ := setupSquashMergedFeatureWorktree(t)

	// Free up "main" in the primary checkout so the feature worktree's own
	// sync can check it out — mirroring a primary checkout that's on some
	// other branch when the feature worktree runs its own sync.
	if err := c.Git.RunGit("checkout", "-b", "other-work"); err != nil {
		t.Fatalf("checkout other-work: %v", err)
	}

	// Now sync from inside the feature worktree itself — the exact scenario
	// that left a stale worktree behind in practice.
	out := captureStdout(t, func() {
		if err := Sync(featureCtx, SyncOpts{}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	})

	if branch, _ := featureCtx.Git.CurrentBranch(); branch != "main" {
		t.Errorf("expected feature worktree to end up on main, got %q", branch)
	}
	if !bytes.Contains([]byte(out), []byte("feature")) || !bytes.Contains([]byte(out), []byte("sr worktree remove")) {
		t.Errorf("expected sync to note the stale worktree, got output:\n%s", out)
	}
}

// Trunk can only be fast-forwarded inside the worktree that holds it, so that
// worktree's state can block the update. Everything downstream measures against
// trunk — which branches have landed, what the stack rebases onto — so sync
// stops and says which worktree is in the way rather than quietly doing less
// than asked and reporting success.
func TestSync_FailsWhenTrunkWorktreeBlocksFastForward(t *testing.T) {
	c, featureCtx, _, _ := setupSquashMergedFeatureWorktree(t)

	// The primary checkout holds main and has an untracked feature.txt, which
	// the incoming squash commit adds — git refuses to fast-forward over it.
	root := c.Git.Dir
	if err := os.WriteFile(filepath.Join(root, "feature.txt"), []byte("local scratch"), 0o644); err != nil {
		t.Fatalf("write blocking file: %v", err)
	}

	err := Sync(featureCtx, SyncOpts{})
	if err == nil {
		t.Fatal("expected sync to fail when trunk's worktree blocks the fast-forward")
	}
	// git reports its own canonical path for a worktree, which differs from
	// t.TempDir() whenever TMPDIR is a symlink — as /tmp effectively is on
	// macOS. Compare resolved paths, the way sameWorktree does.
	blocking := root
	if resolved, rerr := filepath.EvalSymlinks(root); rerr == nil {
		blocking = resolved
	}
	if !strings.Contains(err.Error(), blocking) {
		t.Errorf("error should name the blocking worktree %s, got: %v", blocking, err)
	}
	if exists, _ := featureCtx.Git.BranchExists("feature"); !exists {
		t.Error("sync deleted the merged branch despite failing to update trunk")
	}
}

// The ordinary shape of a stackr repo: the primary checkout sits on trunk while
// feature branches live in worktrees. Sync used to open by checking out trunk
// unconditionally, so running it from a worktree died on git's "'main' is
// already used by worktree" before it fetched, restacked, or cleaned anything —
// and the merged branch survived. Sync must complete without ever claiming
// trunk here, vacating this worktree by detaching instead.
func TestSync_FromWorktreeWhileTrunkCheckedOutElsewhere(t *testing.T) {
	_, featureCtx, _, _ := setupSquashMergedFeatureWorktree(t)

	// Primary checkout stays on main — no freeing trunk this time.
	out := captureStdout(t, func() {
		if err := Sync(featureCtx, SyncOpts{}); err != nil {
			t.Fatalf("Sync from worktree while trunk is checked out elsewhere: %v", err)
		}
	})

	if exists, _ := featureCtx.Git.BranchExists("feature"); exists {
		t.Error("merged branch survived sync run from its own worktree")
	}
	// Trunk belongs to the primary checkout, so this worktree can only detach.
	if branch, err := featureCtx.Git.CurrentBranch(); err == nil {
		t.Errorf("expected detached HEAD, got branch %q", branch)
	}
	head, _ := featureCtx.Git.RevParse("HEAD")
	trunkRev, _ := featureCtx.Git.RevParse("main")
	if head != trunkRev {
		t.Errorf("expected worktree detached at trunk %s, got %s", trunkRev, head)
	}
	if !bytes.Contains([]byte(out), []byte("sr worktree remove")) {
		t.Errorf("expected sync to note the stale worktree, got output:\n%s", out)
	}
}

// A merged branch may refuse to let go: if vacating the current worktree fails,
// git still holds the branch. Sync must leave it tracked rather than report it
// cleaned — dropping it from the graph while it lives on in git strands it,
// invisible to `sr log` and restacked by nothing.
func TestSync_KeepsBranchTrackedWhenVacateIsBlocked(t *testing.T) {
	c, featureCtx, wtDir, remoteDir := setupSquashMergedFeatureWorktree(t)

	// Put a file on trunk that the feature worktree holds as *untracked*
	// content. Vacating that worktree onto trunk would overwrite it, so git
	// refuses the checkout — the branch stays checked out and undeletable.
	blockerDir := t.TempDir()
	blocker := &git.Runner{Dir: blockerDir}
	blocker.RunGitCapture("clone", remoteDir, ".")
	blocker.RunGitCapture("config", "user.email", "test@test.com")
	blocker.RunGitCapture("config", "user.name", "Test")
	if err := blocker.RunGit("checkout", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}
	if err := os.WriteFile(filepath.Join(blockerDir, "blocker.txt"), []byte("from trunk"), 0o644); err != nil {
		t.Fatalf("write blocker on trunk: %v", err)
	}
	blocker.RunGitCapture("add", "blocker.txt")
	if err := blocker.RunGit("commit", "-m", "add blocker"); err != nil {
		t.Fatalf("commit blocker: %v", err)
	}
	if err := blocker.RunGit("push", "origin", "main"); err != nil {
		t.Fatalf("push blocker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, "blocker.txt"), []byte("local scratch"), 0o644); err != nil {
		t.Fatalf("write untracked blocker in worktree: %v", err)
	}

	out := captureStdout(t, func() {
		if err := Sync(featureCtx, SyncOpts{}); err != nil {
			t.Fatalf("Sync should not fail over one unvacatable branch: %v", err)
		}
	})

	if !bytes.Contains([]byte(out), []byte("could not be vacated")) {
		t.Errorf("expected sync to report the blocked vacate, got output:\n%s", out)
	}
	if bytes.Contains([]byte(out), []byte("Deleted feature")) {
		t.Errorf("sync reported a branch cleaned that git still holds, output:\n%s", out)
	}
	if exists, _ := featureCtx.Git.BranchExists("feature"); !exists {
		t.Error("branch was deleted despite the vacate failing")
	}
	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	if !g.Has("feature") {
		t.Error("branch was dropped from the graph while it still exists in git — stranded")
	}
}

// squashMergeFeatureLocally builds the smallest landed-branch shape: a
// tracked "feature" branch whose single commit re-lands on trunk as a
// squash-style rewrite, leaving the repo checked out on trunk.
func squashMergeFeatureLocally(t *testing.T, c *context.Context, trunk string) {
	t.Helper()
	if err := Create(c, CreateOpts{Name: "feature"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	commitFile(t, c, "feature.txt", "the feature", "feat: add feature")
	syncTip(t, c, "feature")
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
	commitFile(t, c, "feature.txt", "the feature", "feat: add feature (#7)")
}

// stubForge answers sync's GitHub questions for one test: which head names
// have a merged PR, and which have an open one. Each merged PR ends on the
// branch's tip as it is when sync asks.
//
// The batched lookup is made to fail, so these answers arrive the way they do
// when sync falls back to the capped recent list; stubLookup answers the
// batched lookup itself.
func stubForge(t *testing.T, merged, open map[string]int) {
	t.Helper()
	origLookup, origRecent, origOpen := lookupPRs, recentPRs, openPRForHead
	lookupPRs = func(string, []prAsk) (map[string]prAnswer, error) {
		return nil, errors.New("batched lookup unavailable in this test")
	}
	recentPRs = func(dir, state string) ([]forgePR, bool) {
		if state != "merged" {
			return nil, true
		}
		var rows []forgePR
		for name, n := range merged {
			tip, _ := (&git.Runner{Dir: dir}).RevParse(name)
			rows = append(rows, forgePR{Number: n, State: "MERGED", HeadRefName: name, HeadOID: tip})
		}
		return rows, true
	}
	openPRForHead = func(_, head string) (int, bool) { return open[head], true }
	t.Cleanup(func() { lookupPRs, recentPRs, openPRForHead = origLookup, origRecent, origOpen })
}

// stubClosedPRs adds closed-without-merging PRs to the recent list a test
// has stubbed with stubForge.
func stubClosedPRs(t *testing.T, closed map[string]int) {
	t.Helper()
	inner := recentPRs
	recentPRs = func(dir, state string) ([]forgePR, bool) {
		if state != "closed" {
			return inner(dir, state)
		}
		var rows []forgePR
		for name, n := range closed {
			tip, _ := (&git.Runner{Dir: dir}).RevParse(name)
			rows = append(rows, forgePR{Number: n, State: "CLOSED", HeadRefName: name, HeadOID: tip})
		}
		return rows, true
	}
	t.Cleanup(func() { recentPRs = inner })
}

// stubLookup answers sync's batched PR lookup for one test, recording what
// was asked. The fallback sources fail the test if they are consulted.
func stubLookup(t *testing.T, answers map[string]prAnswer) *[]prAsk {
	t.Helper()
	var asked []prAsk
	origLookup, origRecent, origOpen := lookupPRs, recentPRs, openPRForHead
	lookupPRs = func(_ string, asks []prAsk) (map[string]prAnswer, error) {
		asked = append(asked, asks...)
		out := map[string]prAnswer{}
		for _, ask := range asks {
			out[ask.Branch] = answers[ask.Branch]
		}
		return out, nil
	}
	recentPRs = func(string, string) ([]forgePR, bool) {
		t.Error("the capped recent list was consulted although the batched lookup answered")
		return nil, false
	}
	openPRForHead = func(string, string) (int, bool) {
		t.Error("a per-branch open-PR query ran although the batched lookup answered")
		return 0, false
	}
	t.Cleanup(func() { lookupPRs, recentPRs, openPRForHead = origLookup, origRecent, origOpen })
	return &asked
}

// tipOf returns a branch's current tip.
func tipOf(t *testing.T, c *context.Context, name string) string {
	t.Helper()
	rev, err := c.Git.RevParse(name)
	if err != nil {
		t.Fatalf("rev-parse %s: %v", name, err)
	}
	return rev
}

// unlandedFeature builds a tracked "feature" branch holding one commit that
// is on no other ref, leaving the repo checked out on trunk.
func unlandedFeature(t *testing.T, c *context.Context, trunk string) {
	t.Helper()
	if err := Create(c, CreateOpts{Name: "feature"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	commitFile(t, c, "feature.txt", "unmerged work", "feat: never landed")
	syncTip(t, c, "feature")
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
}

func TestCleanMergedBranches_MergedPR_Deletes(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubForge(t, map[string]int{"feature": 7}, nil)

	g, _ := c.Store.ReadGraph()
	cleaned, _ := cleanMergedBranches(c, g, trunk, false)

	if len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned, got %v", cleaned)
	}
}

// Reordering a GitHub stack closes a branch's PR as merged while the branch
// lives on under a new PR. The old PR's verdict must not delete the branch:
// its commits are on no other local ref, and its children would be silently
// rebuilt without them.
func TestCleanMergedBranches_MergedPRSupersededByOpenPR_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubForge(t, map[string]int{"feature": 7}, map[string]int{"feature": 9})
	c.Quiet = false

	g, _ := c.Store.ReadGraph()
	var cleaned []cleanedBranch
	out := captureStdout(t, func() { cleaned, _ = cleanMergedBranches(c, g, trunk, false) })

	if len(cleaned) != 0 {
		t.Fatalf("branch with an open PR reported cleaned: %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("branch with an open PR was deleted")
	}
	if !g.Has("feature") {
		t.Error("branch with an open PR was dropped from the graph")
	}
	if !strings.Contains(out, "#7") || !strings.Contains(out, "#9") {
		t.Errorf("expected the report to name both PRs, got %q", out)
	}
}

func TestCleanMergedBranches_OpenPRLookupFails_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubForge(t, map[string]int{"feature": 7}, nil)
	openPRForHead = func(string, string) (int, bool) { return 0, false }

	g, _ := c.Store.ReadGraph()
	if cleaned, _ := cleanMergedBranches(c, g, trunk, false); len(cleaned) != 0 {
		t.Fatalf("branch deleted without knowing whether it has an open PR: %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("branch was deleted")
	}
}

func TestCleanMergedBranches_ClosedPRSupersededByOpenPR_NotOffered(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubForge(t, nil, map[string]int{"feature": 9})
	stubClosedPRs(t, map[string]int{"feature": 7})
	prompts := stubConfirm(t, true)

	g, _ := c.Store.ReadGraph()
	if cleaned, _ := cleanMergedBranches(c, g, trunk, true); len(cleaned) != 0 {
		t.Fatalf("branch with an open PR reported cleaned: %v", cleaned)
	}
	if len(*prompts) != 0 {
		t.Errorf("branch with an open PR was offered for deletion: %q", *prompts)
	}
}

// stubConfirm replaces the deletion prompt for one test, recording every
// prompt it was shown and answering uniformly.
func stubConfirm(t *testing.T, answer bool) *[]string {
	t.Helper()
	var prompts []string
	orig := confirmDelete
	confirmDelete = func(prompt string) (bool, error) {
		prompts = append(prompts, prompt)
		return answer, nil
	}
	t.Cleanup(func() { confirmDelete = orig })
	return &prompts
}

// When a parent squash-merges and the forge has already rebuilt the child
// onto the squash commit, reparenting the child onto trunk must not hand it
// the deleted parent's tip as a base: nothing reaches that commit any more,
// it is not in the child's history, and the next restack would stop on it.
// The base is the merge-base with trunk, and the recovery is said out loud.
func TestCleanMergedBranches_ChildAlreadyOnTrunk_KeepsBaseValid(t *testing.T) {
	s := squashMergedParentWithRebuiltChild(t)
	c := s.c

	g, _ := c.Store.ReadGraph()
	c.Quiet = false
	var cleaned []cleanedBranch
	out := captureStdout(t, func() {
		cleaned, _ = cleanMergedBranches(c, g, s.trunk, false)
	})
	c.Quiet = true

	if len(cleaned) != 1 || cleaned[0].Name != "parent" {
		t.Fatalf("expected [parent] cleaned, got %v", cleaned)
	}
	cb := g.Branches["child"]
	if cb.ParentBranchName != s.trunk {
		t.Fatalf("child reparented onto %q, want trunk", cb.ParentBranchName)
	}
	if cb.ParentBranchRevision != s.t1 {
		t.Errorf("child's recorded base = %s, want the squash commit %s (deleted tip was %s)",
			abbrev(cb.ParentBranchRevision), abbrev(s.t1), abbrev(s.p1))
	}
	if ok, _ := c.Git.IsAncestor(cb.ParentBranchRevision, "child"); !ok {
		t.Error("child's recorded base is not an ancestor of the child: the invariant is broken")
	}
	if !strings.Contains(out, "child") || !strings.Contains(out, "merge-base") {
		t.Errorf("recovery should be reported, got:\n%s", out)
	}

	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatalf("write graph: %v", err)
	}
	if err := Restack(c, RestackOpts{Branch: "child"}); err != nil {
		t.Fatalf("restack after cleanup: %v", err)
	}
	if count, _ := c.Git.RunGitCapture("rev-list", "--count", s.trunk+"..child"); count != "1" {
		t.Errorf("child should own one commit on trunk, got %s", count)
	}
	if after := patchID(t, c, s.trunk, "child"); after != s.before {
		t.Errorf("child's work changed: patch-id %s → %s", s.before, after)
	}
}

// The ordinary case must be untouched: a child still built on the deleted
// parent's tip keeps that tip as its base, silently, and its restack replays
// only its own commit — the parent's landed work is excluded by the base.
func TestCleanMergedBranches_ChildStillOnDeletedTip_KeepsDeletedTipAsBase(t *testing.T) {
	c, trunk := newBaseRepo(t)

	if err := Create(c, CreateOpts{Name: "parent"}); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	commitFile(t, c, "p.txt", "parent work", "parent: P1")
	syncTip(t, c, "parent")
	p1, _ := c.Git.RevParse("parent")

	if err := Create(c, CreateOpts{Name: "child"}); err != nil {
		t.Fatalf("create child: %v", err)
	}
	commitFile(t, c, "c.txt", "child work", "child: C1")
	syncTip(t, c, "child")

	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
	commitFile(t, c, "p.txt", "parent work", "parent: P1 (#1)")

	g, _ := c.Store.ReadGraph()
	c.Quiet = false
	out := captureStdout(t, func() {
		cleanMergedBranches(c, g, trunk, false)
	})
	c.Quiet = true

	cb := g.Branches["child"]
	if cb.ParentBranchName != trunk || cb.ParentBranchRevision != p1 {
		t.Fatalf("child record parent=%s base=%s, want parent=%s base=%s",
			cb.ParentBranchName, abbrev(cb.ParentBranchRevision), trunk, abbrev(p1))
	}
	if strings.Contains(out, "Note:") {
		t.Errorf("nothing was recovered, so nothing should be reported, got:\n%s", out)
	}

	c.Store.WriteGraph(g)
	if err := Restack(c, RestackOpts{Branch: "child"}); err != nil {
		t.Fatalf("restack: %v", err)
	}
	if count, _ := c.Git.RunGitCapture("rev-list", "--count", trunk+"..child"); count != "1" {
		t.Errorf("child should own one commit on trunk, got %s (P1 replayed?)", count)
	}
}

// Deleting a branch is the most destructive thing sync does, so with an
// operator present it must be their call: a declined prompt leaves the branch
// in git, in the graph, and out of the cleaned list.
func TestCleanMergedBranches_DeclinedPrompt_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	prompts := stubConfirm(t, false)

	g, _ := c.Store.ReadGraph()
	cleaned, _ := cleanMergedBranches(c, g, trunk, true)

	if len(cleaned) != 0 {
		t.Fatalf("declined deletion still reported cleaned: %v", cleaned)
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "feature") {
		t.Errorf("expected one prompt naming the branch, got %q", *prompts)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("branch was deleted despite the operator declining")
	}
	if !g.Has("feature") {
		t.Error("declined branch was dropped from the graph")
	}
}

func TestCleanMergedBranches_AcceptedPrompt_Deletes(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	prompts := stubConfirm(t, true)

	g, _ := c.Store.ReadGraph()
	cleaned, _ := cleanMergedBranches(c, g, trunk, true)

	if len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned, got %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); exists {
		t.Error("accepted branch still exists after cleanup")
	}
	// The prompt must carry the evidence that nominated the branch, or the
	// operator is being asked to rubber-stamp a blind deletion.
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], trunk) {
		t.Errorf("expected the prompt to say why the branch is deletable, got %q", *prompts)
	}
}

// A branch whose PR was closed WITHOUT merging holds commits that exist on no
// other ref. It may be offered for deletion when an operator can consent, and
// must never be touched on the unprompted path.
func TestCleanMergedBranches_ClosedPR_NeedsExplicitConsent(t *testing.T) {
	c, trunk := newBaseRepo(t)
	if err := Create(c, CreateOpts{Name: "feature"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	commitFile(t, c, "feature.txt", "unmerged work", "feat: never landed")
	syncTip(t, c, "feature")
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}

	stubForge(t, nil, nil)
	stubClosedPRs(t, map[string]int{"feature": 12})

	// Unprompted path: the closed PR must not be acted on at all.
	g, _ := c.Store.ReadGraph()
	if cleaned, _ := cleanMergedBranches(c, g, trunk, false); len(cleaned) != 0 {
		t.Fatalf("closed-PR branch deleted without consent: %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Fatal("closed-PR branch deleted on the unprompted path")
	}

	// Prompted and accepted: the branch goes, and the prompt said what the
	// operator was agreeing to lose.
	prompts := stubConfirm(t, true)
	if cleaned, _ := cleanMergedBranches(c, g, trunk, true); len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned after consent, got %v", cleaned)
	}
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "closed without merging") {
		t.Errorf("expected the prompt to warn the PR closed unmerged, got %q", *prompts)
	}
	if exists, _ := c.Git.BranchExists("feature"); exists {
		t.Error("consented closed-PR branch still exists")
	}
}

// Sync's output is a short report in the user's terms — how far trunk moved,
// which branches were deleted and why, what was restacked — not a transcript
// of the git commands it ran. The transcript is what made `sr sync` unreadable:
// fetch ref updates, a fast-forward diffstat, "Successfully rebased" per
// branch, "Deleted branch", and a final "Switched to branch" buried the three
// facts the user actually needed.
func TestSync_OutputIsAReportNotAGitTranscript(t *testing.T) {
	c, _, _, _ := setupSquashMergedFeatureWorktree(t)
	c.Quiet = false

	// A second, unmerged branch on trunk so there is something to restack.
	if err := Create(c, CreateOpts{Name: "other"}); err != nil {
		t.Fatalf("create other: %v", err)
	}
	commitFile(t, c, "other.txt", "other work", "feat: other")
	syncTip(t, c, "other")
	if err := c.Git.Checkout("main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}

	out := captureStdout(t, func() {
		if err := Sync(c, SyncOpts{Restack: true}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	})

	for _, want := range []string{
		"main: 1 new commit",
		"Deleted feature (",
		"Restacking other onto main",
		"Sync complete",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in sync output, got:\n%s", want, out)
		}
	}
	for _, noise := range []string{
		"Successfully rebased",
		"Rebasing (",
		"Deleted branch",
		"Fast-forward",
		"Switched to branch",
		"Already on",
		"Restacking...",
		"Cleaned up branch",
	} {
		if strings.Contains(out, noise) {
			t.Errorf("git chatter %q leaked into sync output:\n%s", noise, out)
		}
	}
}

// With trunk unchanged and every branch current, sync says exactly that.
func TestSync_NothingToDo_SaysSo(t *testing.T) {
	c, _ := setupGetTestEnv(t)
	c.Quiet = false
	if err := Create(c, CreateOpts{Name: "feature"}); err != nil {
		t.Fatalf("create feature: %v", err)
	}
	commitFile(t, c, "feature.txt", "work", "feat: work")
	syncTip(t, c, "feature")

	out := captureStdout(t, func() {
		if err := Sync(c, SyncOpts{Restack: true}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
	})
	for _, want := range []string{"main is up to date", "Nothing to restack: 1 branch already up to date"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q, got:\n%s", want, out)
		}
	}
}

// setupMergedBranchInMainCheckout squash-merges "feature" onto trunk, leaves
// the main checkout sitting on the now-merged feature branch, and returns a
// context anchored in a worktree holding an unrelated branch — sync running
// from somewhere other than the checkout that holds the merged branch.
func setupMergedBranchInMainCheckout(t *testing.T, c *context.Context, trunk string) *context.Context {
	t.Helper()
	squashMergeFeatureLocally(t, c, trunk)
	if err := Create(c, CreateOpts{Name: "other"}); err != nil {
		t.Fatalf("create other: %v", err)
	}
	if err := c.Git.Checkout("feature"); err != nil {
		t.Fatalf("checkout feature: %v", err)
	}
	wtOther := addWorktree(t, c, "other")
	return contextAt(t, canonicalPath(wtOther))
}

// A merged branch held by the main checkout can't be removed like a linked
// worktree; sync must move the main checkout onto trunk, carrying uncommitted
// work along, and then delete the branch.
func TestCleanMergedBranches_MovesMainCheckoutOffMergedBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	cOther := setupMergedBranchInMainCheckout(t, c, trunk)
	wip := filepath.Join(c.Git.Dir, "wip.txt")
	if err := os.WriteFile(wip, []byte("wip"), 0o644); err != nil {
		t.Fatalf("write wip file: %v", err)
	}

	g, err := cOther.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	cleaned, _ := cleanMergedBranches(cOther, g, trunk, false)

	if len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned, got %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); exists {
		t.Error("merged branch still exists after cleanup")
	}
	if current, _ := c.Git.CurrentBranch(); current != trunk {
		t.Errorf("main checkout is on %q, want trunk %q", current, trunk)
	}
	if data, err := os.ReadFile(wip); err != nil || string(data) != "wip" {
		t.Errorf("uncommitted file in main checkout lost across the move: %v", err)
	}
	if exists, _ := c.Git.BranchExists("other"); !exists {
		t.Error("bystander branch other was deleted")
	}
}

// If moving the main checkout onto trunk would overwrite local changes, git
// refuses; sync must leave the branch tracked rather than strand it.
func TestCleanMergedBranches_KeepsBranchWhenMainCheckoutMoveIsBlocked(t *testing.T) {
	c, trunk := newBaseRepo(t)
	cOther := setupMergedBranchInMainCheckout(t, c, trunk)
	// Trunk moves on past the squash, changing feature.txt; the main checkout
	// has an uncommitted edit to the same file, so checkout would clobber it.
	cTrunk := contextAt(t, c.Git.Dir)
	if _, err := cTrunk.Git.RunGitCapture("worktree", "add", t.TempDir(), trunk); err != nil {
		t.Fatalf("worktree add trunk: %v", err)
	}
	trunkWt, _ := c.Git.WorktreeForBranch(trunk)
	commitFile(t, contextAt(t, canonicalPath(trunkWt)), "feature.txt", "the feature v2", "feat: evolve feature")
	if _, err := cTrunk.Git.RunGitCapture("worktree", "remove", trunkWt); err != nil {
		t.Fatalf("worktree remove trunk: %v", err)
	}
	edited := filepath.Join(c.Git.Dir, "feature.txt")
	if err := os.WriteFile(edited, []byte("local edit"), 0o644); err != nil {
		t.Fatalf("write local edit: %v", err)
	}

	g, err := cOther.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	cOther.Quiet = false
	var cleaned []cleanedBranch
	out := captureStdout(t, func() {
		cleaned, _ = cleanMergedBranches(cOther, g, trunk, false)
	})

	if len(cleaned) != 0 {
		t.Errorf("expected nothing cleaned, got %v", cleaned)
	}
	if !strings.Contains(out, "could not be vacated") {
		t.Errorf("expected a note about the blocked move, got output:\n%s", out)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("branch was deleted despite the blocked move")
	}
	if current, _ := c.Git.CurrentBranch(); current != "feature" {
		t.Errorf("main checkout is on %q, want to stay on feature", current)
	}
	if data, _ := os.ReadFile(edited); string(data) != "local edit" {
		t.Errorf("local edit was overwritten: %q", data)
	}
	if !g.Has("feature") {
		t.Error("graph dropped feature while git still holds it — stranded")
	}
}

// The open PR protects the branch from every deletion test, not only the
// forge's verdict: a branch whose tip is already contained in trunk passes the
// plain ancestry test with no PR consulted at all, and must still be kept.
func TestCleanMergedBranches_OpenPRKeepsBranchAlreadyContainedInTrunk(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	if _, err := c.Git.RunGitCapture("merge", "--ff-only", "feature"); err != nil {
		t.Fatalf("fast-forward trunk to feature: %v", err)
	}
	stubForge(t, map[string]int{"feature": 7}, map[string]int{"feature": 9})

	g, _ := c.Store.ReadGraph()
	if cleaned, _ := cleanMergedBranches(c, g, trunk, false); len(cleaned) != 0 {
		t.Fatalf("branch with an open PR reported cleaned: %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("branch with an open PR was deleted")
	}
	if !g.Has("feature") {
		t.Error("branch with an open PR was dropped from the graph")
	}
}
