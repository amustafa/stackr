package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
)

// setupFoldStack builds main -> a -> b -> c -> d, two commits per branch,
// each correctly stacked and recorded in the graph, and leaves c checked out.
func setupFoldStack(t *testing.T) *context.Context {
	t.Helper()
	c, _ := setupGetTestEnv(t)

	for _, name := range []string{"a", "b", "c", "d"} {
		if err := Create(c, CreateOpts{Name: name}); err != nil {
			t.Fatalf("Create %s: %v", name, err)
		}
		squashCommit(t, c.Git, name+"1.txt", name+"1")
		squashCommit(t, c.Git, name+"2.txt", name+"2")
		syncTip(t, c, name)
	}
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}
	return c
}

// subjects returns the commit subjects in parent..branch, oldest first.
func subjects(t *testing.T, c *context.Context, parent, branch string) []string {
	t.Helper()
	out, err := c.Git.RunGitCapture("log", "--reverse", "--format=%s", parent+".."+branch)
	if err != nil {
		t.Fatalf("log %s..%s: %v", parent, branch, err)
	}
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func wantSubjects(t *testing.T, c *context.Context, parent, branch string, want ...string) {
	t.Helper()
	got := subjects(t, c, parent, branch)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s..%s commits = %v, want %v", parent, branch, got, want)
	}
}

func readGraph(t *testing.T, c *context.Context) *graph.Graph {
	t.Helper()
	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	if errs := g.Validate(); len(errs) > 0 {
		t.Fatalf("graph invalid after fold: %v", errs)
	}
	return g
}

func rev(t *testing.T, c *context.Context, ref string) string {
	t.Helper()
	sha, err := c.Git.RevParse(ref)
	if err != nil {
		t.Fatalf("rev-parse %s: %v", ref, err)
	}
	return sha
}

// A -> B (b1, b2) -> C (c1, c2) -> D folded on C becomes
// A -> B (b1, b2, c1, c2) -> D: B keeps its name, gains C's commits as they
// are, and D now hangs off B.
func TestFold_DefaultParentSurvivesWithCommitsAppended(t *testing.T) {
	c := setupFoldStack(t)
	aTip := rev(t, c, "a")
	cTip := rev(t, c, "c")

	if err := Fold(c, FoldOpts{}); err != nil {
		t.Fatalf("Fold: %v", err)
	}

	wantSubjects(t, c, "a", "b", "b1", "b2", "c1", "c2")
	if got := rev(t, c, "b"); got != cTip {
		t.Fatalf("b tip = %s, want c's old tip %s (commits must not be rewritten)", abbrev(got), abbrev(cTip))
	}
	if branchExists(t, c, "c") {
		t.Fatal("c still exists in git")
	}
	if cur, _ := c.Git.CurrentBranch(); cur != "b" {
		t.Fatalf("current branch = %s, want b", cur)
	}

	g := readGraph(t, c)
	if g.Has("c") {
		t.Fatal("c still tracked")
	}
	b := g.Branches["b"]
	if b.ParentBranchName != "a" || b.ParentBranchRevision != aTip {
		t.Fatalf("b parent = %s@%s, want a@%s", b.ParentBranchName, abbrev(b.ParentBranchRevision), abbrev(aTip))
	}
	if b.BranchRevision != cTip {
		t.Fatalf("b recorded tip = %s, want %s", abbrev(b.BranchRevision), abbrev(cTip))
	}
	if got := strings.Join(b.Children, ","); got != "d" {
		t.Fatalf("b children = %q, want d", got)
	}
	d := g.Branches["d"]
	if d.ParentBranchName != "b" || d.ParentBranchRevision != cTip {
		t.Fatalf("d parent = %s@%s, want b@%s", d.ParentBranchName, abbrev(d.ParentBranchRevision), abbrev(cTip))
	}
	if NeedsRestack(c, g, "d") {
		t.Fatal("d should still sit on the survivor's tip")
	}
	wantSubjects(t, c, "b", "d", "d1", "d2")
}

// With --keep the current branch survives instead:
// A -> B (b1, b2) -> C (c1, c2) -> D becomes A -> C (b1, b2, c1, c2) -> D.
func TestFold_KeepCurrentSurvivesParentRemoved(t *testing.T) {
	c := setupFoldStack(t)
	aTip := rev(t, c, "a")
	cTip := rev(t, c, "c")

	if err := Fold(c, FoldOpts{KeepName: true}); err != nil {
		t.Fatalf("Fold --keep: %v", err)
	}

	wantSubjects(t, c, "a", "c", "b1", "b2", "c1", "c2")
	if got := rev(t, c, "c"); got != cTip {
		t.Fatalf("c tip moved from %s to %s", abbrev(cTip), abbrev(got))
	}
	if branchExists(t, c, "b") {
		t.Fatal("b still exists in git")
	}
	if cur, _ := c.Git.CurrentBranch(); cur != "c" {
		t.Fatalf("current branch = %s, want c", cur)
	}

	g := readGraph(t, c)
	if g.Has("b") {
		t.Fatal("b still tracked")
	}
	cb := g.Branches["c"]
	if cb.ParentBranchName != "a" || cb.ParentBranchRevision != aTip {
		t.Fatalf("c parent = %s@%s, want a@%s", cb.ParentBranchName, abbrev(cb.ParentBranchRevision), abbrev(aTip))
	}
	if got := strings.Join(g.Branches["a"].Children, ","); got != "c" {
		t.Fatalf("a children = %q, want c", got)
	}
	if got := strings.Join(cb.Children, ","); got != "d" {
		t.Fatalf("c children = %q, want d", got)
	}
	if d := g.Branches["d"]; d.ParentBranchName != "c" || d.ParentBranchRevision != cTip {
		t.Fatalf("d parent = %s@%s, want c@%s", d.ParentBranchName, abbrev(d.ParentBranchRevision), abbrev(cTip))
	}
}

// A current branch that has fallen behind its parent is restacked before the
// fold, so the parent's newer work is kept and ordered before the fold's.
func TestFold_RestacksCurrentOntoParentFirst(t *testing.T) {
	c := setupFoldStack(t)
	cOldTip := rev(t, c, "c")

	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	squashCommit(t, c.Git, "b3.txt", "b3")
	syncTip(t, c, "b")
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}

	if err := Fold(c, FoldOpts{}); err != nil {
		t.Fatalf("Fold: %v", err)
	}

	wantSubjects(t, c, "a", "b", "b1", "b2", "b3", "c1", "c2")
	g := readGraph(t, c)
	if g.Branches["b"].BranchRevision != rev(t, c, "b") {
		t.Fatal("recorded tip of b is stale")
	}
	// d was built on c's pre-restack commits, so it legitimately needs a
	// restack. Its recorded base must stay where its own commits begin — c's
	// old tip, an ancestor of d — so that the restack replays exactly d1, d2.
	d := g.Branches["d"]
	if d.ParentBranchName != "b" || d.ParentBranchRevision != cOldTip {
		t.Fatalf("d parent = %s@%s, want b@%s (c's pre-restack tip)", d.ParentBranchName, abbrev(d.ParentBranchRevision), abbrev(cOldTip))
	}
	if !NeedsRestack(c, g, "d") {
		t.Fatal("d should need a restack onto the fold")
	}
	if err := Restack(c, RestackOpts{Branch: "d", Only: true}); err != nil {
		t.Fatalf("Restack d: %v", err)
	}
	wantSubjects(t, c, "b", "d", "d1", "d2")
}

func TestFold_IntoTrunkRefused(t *testing.T) {
	c := setupFoldStack(t)
	if err := c.Git.Checkout("a"); err != nil {
		t.Fatal(err)
	}
	err := Fold(c, FoldOpts{})
	if err == nil || !strings.Contains(err.Error(), "trunk") {
		t.Fatalf("Fold into trunk: err = %v, want refusal mentioning trunk", err)
	}
	wantSubjects(t, c, "main", "a", "a1", "a2")
}

func TestFold_IntoFrozenParentRefused(t *testing.T) {
	c := setupFoldStack(t)
	g := readGraph(t, c)
	g.Branches["b"].Frozen = true
	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatal(err)
	}
	err := Fold(c, FoldOpts{})
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("Fold into frozen parent: err = %v, want refusal mentioning frozen", err)
	}
	if !branchExists(t, c, "c") {
		t.Fatal("c was removed despite the refusal")
	}
}

// The parent's other children keep pointing at the commit they were built
// on, which is now inside the survivor: they are reparented, not rewritten.
func TestFold_ParentSiblingsReparentedToSurvivor(t *testing.T) {
	c := setupFoldStack(t)
	bTip := rev(t, c, "b")

	// e is a second child of b.
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	if err := Create(c, CreateOpts{Name: "e"}); err != nil {
		t.Fatalf("Create e: %v", err)
	}
	squashCommit(t, c.Git, "e1.txt", "e1")
	syncTip(t, c, "e")
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}

	if err := Fold(c, FoldOpts{KeepName: true}); err != nil {
		t.Fatalf("Fold --keep: %v", err)
	}

	g := readGraph(t, c)
	e := g.Branches["e"]
	if e.ParentBranchName != "c" || e.ParentBranchRevision != bTip {
		t.Fatalf("e parent = %s@%s, want c@%s", e.ParentBranchName, abbrev(e.ParentBranchRevision), abbrev(bTip))
	}
	if !NeedsRestack(c, g, "e") {
		t.Fatal("e sits inside c, so it should be reported as needing a restack")
	}
	children := strings.Join(g.Branches["c"].Children, ",")
	if !strings.Contains(children, "d") || !strings.Contains(children, "e") {
		t.Fatalf("c children = %q, want d and e", children)
	}
	wantSubjects(t, c, "a", "c", "b1", "b2", "c1", "c2")
}

// The survivor keeps its own details and takes on the other branch's context,
// so design notes recorded on the folded work are not lost.
func TestFold_MergesContextIntoSurvivor(t *testing.T) {
	c := setupFoldStack(t)
	cTip := rev(t, c, "c")

	g := readGraph(t, c)
	g.Branches["b"].Description = "b desc"
	_ = g.SetContext("b", graph.BranchContext{Key: "shared", Text: "from b"})
	g.Branches["c"].Description = "c desc"
	_ = g.SetContext("c", graph.BranchContext{Key: "shared", Text: "from c"})
	_ = g.SetContext("c", graph.BranchContext{Key: "only-c", Text: "c only"})
	_ = g.SetCommitContext("c", cTip, graph.BranchContext{Key: "k", Text: "on c2"})
	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatal(err)
	}

	if err := Fold(c, FoldOpts{}); err != nil {
		t.Fatalf("Fold: %v", err)
	}

	g = readGraph(t, c)
	b := g.Branches["b"]
	if b.Description != "b desc" {
		t.Fatalf("description = %q, want the survivor's own", b.Description)
	}
	var shared, onlyC string
	for _, e := range b.Context {
		switch e.Key {
		case "shared":
			shared = e.Text
		case "only-c":
			onlyC = e.Text
		}
	}
	if shared != "from b" {
		t.Fatalf("shared context = %q, want the survivor's entry to win", shared)
	}
	if onlyC != "c only" {
		t.Fatalf("only-c context = %q, want it carried over from c", onlyC)
	}
	if got := g.GetCommitContexts("b", cTip); len(got) != 1 || got[0].Text != "on c2" {
		t.Fatalf("commit context on %s = %v, want c's entry carried over", abbrev(cTip), got)
	}
}

func TestFold_CurrentChildrenStayStackedAfterKeep(t *testing.T) {
	c := setupFoldStack(t)
	if err := Fold(c, FoldOpts{KeepName: true}); err != nil {
		t.Fatalf("Fold --keep: %v", err)
	}
	g := readGraph(t, c)
	if NeedsRestack(c, g, "d") {
		t.Fatal("d should still sit on c's tip after --keep")
	}
	wantSubjects(t, c, "c", "d", "d1", "d2")
}

// --keep repoints the current branch at its grandparent. Freezing pins a
// branch's parent pointer even against an explicit request (ADR-0015).
func TestFold_KeepOnFrozenCurrentRefused(t *testing.T) {
	c := setupFoldStack(t)
	g := readGraph(t, c)
	g.Branches["c"].Frozen = true
	if err := c.Store.WriteGraph(g); err != nil {
		t.Fatal(err)
	}
	bTip := rev(t, c, "b")

	err := Fold(c, FoldOpts{KeepName: true})
	if err == nil || !strings.Contains(err.Error(), "frozen") {
		t.Fatalf("Fold --keep on a frozen branch: err = %v, want refusal mentioning frozen", err)
	}
	if !branchExists(t, c, "b") || rev(t, c, "b") != bTip {
		t.Fatal("b was changed despite the refusal")
	}
	if got := readGraph(t, c).Branches["c"].ParentBranchName; got != "b" {
		t.Fatalf("c's parent = %s, want b", got)
	}
}

// A restack that is refused before it starts leaves nothing to continue, so
// the error must not send the user to `sr continue`.
func TestFold_RestackRefusedOutright_NoContinueAdvice(t *testing.T) {
	c := setupFoldStack(t)
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	squashCommit(t, c.Git, "b3.txt", "b3")
	syncTip(t, c, "b")
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Git.Dir, "c1.txt"), []byte("in progress"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Fold(c, FoldOpts{})
	if err == nil {
		t.Fatal("Fold over uncommitted changes succeeded; want error")
	}
	if strings.Contains(err.Error(), "sr continue") {
		t.Fatalf("error advises `sr continue` with nothing paused: %v", err)
	}
	if !branchExists(t, c, "c") {
		t.Fatal("c was removed despite the refusal")
	}
}

// The default fold renames the current branch over the parent's name, and a
// rename carries tracking config with it. The survivor is the parent, so it
// must keep tracking what the parent tracked.
func TestFold_DefaultSurvivorKeepsParentsTracking(t *testing.T) {
	c := setupFoldStack(t)
	for _, kv := range [][2]string{
		{"branch.b.remote", "origin"}, {"branch.b.merge", "refs/heads/b"},
		{"branch.c.remote", "origin"}, {"branch.c.merge", "refs/heads/c"},
		{"branch.c.pushRemote", "fork"},
	} {
		if _, err := c.Git.RunGitCapture("config", kv[0], kv[1]); err != nil {
			t.Fatalf("config %s: %v", kv[0], err)
		}
	}

	if err := Fold(c, FoldOpts{}); err != nil {
		t.Fatalf("Fold: %v", err)
	}

	if got, _ := c.Git.RunGitCapture("config", "--get", "branch.b.merge"); got != "refs/heads/b" {
		t.Errorf("branch.b.merge = %q, want refs/heads/b", got)
	}
	if got, _ := c.Git.RunGitCapture("config", "--get", "branch.b.pushRemote"); got != "" {
		t.Errorf("branch.b.pushRemote = %q, want unset (it was c's)", got)
	}
}

// The default fold deletes the parent's branch and then renames the current
// one over it. If the rename fails the parent must be put back, or the graph
// names a branch that no longer exists and the fold cannot be retried.
func TestFold_RenameFails_ParentRestoredAndRetryable(t *testing.T) {
	c := setupFoldStack(t)
	bTip := rev(t, c, "b")
	if _, err := c.Git.RunGitCapture("config", "branch.b.merge", "refs/heads/b"); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(c.Git.Dir, ".git", "refs", "heads", "c.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := Fold(c, FoldOpts{}); err == nil {
		t.Fatal("Fold succeeded with the current branch's ref locked; want error")
	}
	if !branchExists(t, c, "b") || rev(t, c, "b") != bTip {
		t.Fatal("parent b was not restored at its old tip after the failed rename")
	}
	if got, _ := c.Git.RunGitCapture("config", "--get", "branch.b.merge"); got != "refs/heads/b" {
		t.Errorf("branch.b.merge = %q after the failed fold, want refs/heads/b", got)
	}

	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := Fold(c, FoldOpts{}); err != nil {
		t.Fatalf("retried Fold: %v", err)
	}
	wantSubjects(t, c, "a", "b", "b1", "b2", "c1", "c2")
}

// The parent's tip is read before a restack that can run hooks and take a
// while. If the parent gains a commit in that window, deleting it by name
// would orphan the commit: the fold must refuse and leave it in place.
func TestFold_ParentMovesDuringFold_RefusedAndKept(t *testing.T) {
	c := setupFoldStack(t)

	// Advance b so that c needs a restack before it can be folded.
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	squashCommit(t, c.Git, "b3.txt", "b3")
	syncTip(t, c, "b")
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}

	hook := filepath.Join(c.Git.Dir, ".git", "hooks", "pre-rebase")
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"new=$(git commit-tree -p refs/heads/b -m 'landed mid-fold' 'refs/heads/b^{tree}') || exit 0\n" +
		"git update-ref refs/heads/b \"$new\"\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	err := Fold(c, FoldOpts{})
	if err == nil {
		t.Fatal("Fold succeeded although the parent moved underneath it; want error")
	}
	if !strings.Contains(err.Error(), "moved during the fold") {
		t.Errorf("error = %q, want it to say the parent moved", err)
	}
	if !branchExists(t, c, "b") {
		t.Fatal("parent b was deleted")
	}
	if got, _ := c.Git.RunGitCapture("log", "-1", "--format=%s", "b"); got != "landed mid-fold" {
		t.Errorf("b tip subject = %q, want the commit that landed mid-fold", got)
	}
	if !branchExists(t, c, "c") {
		t.Error("current branch c is gone after a refused fold")
	}
}
