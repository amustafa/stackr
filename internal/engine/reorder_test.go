package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/context"
)

// wantFiles asserts the files a branch holds on top of base.
func wantFiles(t *testing.T, c *context.Context, branch, base string, want ...string) {
	t.Helper()
	got := filesOnBranch(t, c, branch, base)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("%s contains %v, want %v", branch, got, want)
	}
}

// wantChain asserts the parent chain from top down to trunk.
func wantChain(t *testing.T, c *context.Context, top string, want ...string) {
	t.Helper()
	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatal(err)
	}
	got := g.Downstack(top)
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("downstack of %s = %v, want %v", top, got, want)
	}
	for _, name := range got {
		b := g.Branches[name]
		if b.IsTrunk {
			continue
		}
		if !childrenContain(g, b.ParentBranchName, name) {
			t.Errorf("%s is not listed as a child of its parent %s", name, b.ParentBranchName)
		}
	}
}

func wantNoRepointed(t *testing.T, c *context.Context) {
	t.Helper()
	g, _ := c.Store.ReadGraph()
	for name, b := range g.Branches {
		if b.Repointed {
			t.Errorf("%s is still marked repointed after a completed restack", name)
		}
	}
}

// Reversing the whole stack: every branch ends up holding exactly its own
// file plus those of whatever is now below it.
func TestReorder_Args_ReversesStack(t *testing.T) {
	c, trunk := newMoveStack(t) // trunk <- a <- b <- c, on c

	if err := Reorder(c, ReorderOpts{Order: []string{"a", "b", "c"}}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}

	wantChain(t, c, "a", "a", "b", "c", trunk)
	wantFiles(t, c, "c", trunk, "c.txt")
	wantFiles(t, c, "b", trunk, "b.txt", "c.txt")
	wantFiles(t, c, "a", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
	if cur, _ := c.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %q, want c — a reorder leaves you where you were", cur)
	}
}

// Swapping the top two leaves the bottom branch untouched. The branch moved
// down (c onto a) already has a's tip in its history, so a restack that only
// asked "is the parent's tip an ancestor?" would leave b's commit inside it.
func TestReorder_Args_SwapAboveUnchangedBottom(t *testing.T) {
	c, trunk := newMoveStack(t)
	aBefore, _ := c.Git.RevParse("a")

	if err := Reorder(c, ReorderOpts{Order: []string{"b", "c", "a"}}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}

	wantChain(t, c, "b", "b", "c", "a", trunk)
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt")
	if aAfter, _ := c.Git.RevParse("a"); aAfter != aBefore {
		t.Error("a was rewritten although its position did not change")
	}
	wantNoRepointed(t, c)
}

// Branches outside the list keep their parent by name and are restacked onto
// wherever that parent went: d stays on c, the side branch s stays on b.
func TestReorder_UnlistedBranchesFollowTheirParent(t *testing.T) {
	c, trunk := newMoveStack(t)

	if err := Create(c, CreateOpts{Name: "d"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "d.txt", "from d", "d: work")
	syncTip(t, c, "d")
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	if err := Create(c, CreateOpts{Name: "s"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "s.txt", "from s", "s: work")
	syncTip(t, c, "s")
	if err := c.Git.Checkout("c"); err != nil {
		t.Fatal(err)
	}

	if err := Reorder(c, ReorderOpts{Order: []string{"a", "b", "c"}}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}

	wantChain(t, c, "d", "d", "c", trunk)
	wantChain(t, c, "s", "s", "b", "c", trunk)
	wantFiles(t, c, "d", trunk, "c.txt", "d.txt")
	wantFiles(t, c, "s", trunk, "b.txt", "c.txt", "s.txt")
	wantFiles(t, c, "a", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// Only the current branch and what is below it are listed: from b, c is not
// reorderable, but it follows b.
func TestReorder_ListsCurrentBranchAndBelowOnly(t *testing.T) {
	c, trunk := newMoveStack(t)
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}

	if err := Reorder(c, ReorderOpts{Order: []string{"c", "b", "a"}}); err == nil {
		t.Fatal("Reorder accepted c, which is above the current branch")
	}
	if err := Reorder(c, ReorderOpts{Order: []string{"a", "b"}}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}
	wantChain(t, c, "c", "c", "b", trunk)
	wantChain(t, c, "a", "a", "b", trunk)
	wantFiles(t, c, "b", trunk, "b.txt")
	wantFiles(t, c, "c", trunk, "b.txt", "c.txt")
	wantFiles(t, c, "a", trunk, "a.txt", "b.txt")
}

// Anything that is not a permutation of the listed branches is an error, and
// an error changes nothing.
func TestReorder_InvalidOrder_ChangesNothing(t *testing.T) {
	c, trunk := newMoveStack(t)
	tips := map[string]string{}
	for _, n := range []string{"a", "b", "c"} {
		tips[n], _ = c.Git.RevParse(n)
	}

	cases := []struct {
		name  string
		order []string
		want  string
	}{
		{"missing", []string{"a", "c"}, `"b" is missing`},
		{"duplicate", []string{"a", "a", "b", "c"}, `"a" is listed more than once`},
		{"unknown", []string{"a", "b", "c", "nope"}, `"nope" is not one of the branches being reordered`},
		{"trunk", []string{"a", "b", "c", trunk}, "is trunk and cannot be reordered"},
		{"two names on a line", []string{"a b", "c"}, `"a b" is not one of the branches being reordered`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Reorder(c, ReorderOpts{Order: tc.order})
			if err == nil {
				t.Fatal("Reorder succeeded; want error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to contain %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "nothing was changed") {
				t.Errorf("error = %q, want it to say nothing was changed", err)
			}
			wantChain(t, c, "c", "c", "b", "a", trunk)
			for n, tip := range tips {
				if now, _ := c.Git.RevParse(n); now != tip {
					t.Errorf("%s moved after a rejected reorder", n)
				}
			}
		})
	}
}

func TestReorder_SameOrderIsNoop(t *testing.T) {
	c, trunk := newMoveStack(t)
	cTip, _ := c.Git.RevParse("c")

	if err := Reorder(c, ReorderOpts{Order: []string{"c", "b", "a"}}); err != nil {
		t.Fatalf("Reorder with the existing order: %v", err)
	}
	wantChain(t, c, "c", "c", "b", "a", trunk)
	if now, _ := c.Git.RevParse("c"); now != cTip {
		t.Error("c was rewritten by a no-op reorder")
	}
}

// The editor is handed the list in `sr log` orientation and its answer goes
// through the same validation as arguments.
func TestReorder_Editor(t *testing.T) {
	t.Run("reorders from the saved file", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		var shown string
		edit := func(initial string) (string, error) {
			shown = initial
			return "# a comment\n\n  b  \nc\na\n# " + trunk + "  (trunk)\n", nil
		}
		if err := Reorder(c, ReorderOpts{Edit: edit}); err != nil {
			t.Fatalf("Reorder: %v", err)
		}
		if !strings.HasPrefix(shown, "c\nb\na\n") {
			t.Errorf("file does not start with the stack top-first:\n%s", shown)
		}
		if !strings.Contains(shown, "# "+trunk+"  (trunk)") {
			t.Errorf("file does not show trunk as a comment:\n%s", shown)
		}
		wantChain(t, c, "b", "b", "c", "a", trunk)
		wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	})

	t.Run("an emptied file cancels", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		edit := func(string) (string, error) { return "# only comments left\n\n", nil }
		if err := Reorder(c, ReorderOpts{Edit: edit}); err != nil {
			t.Fatalf("Reorder: %v", err)
		}
		wantChain(t, c, "c", "c", "b", "a", trunk)
	})

	t.Run("saving unchanged is a no-op", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		edit := func(initial string) (string, error) { return initial, nil }
		if err := Reorder(c, ReorderOpts{Edit: edit}); err != nil {
			t.Fatalf("Reorder: %v", err)
		}
		wantChain(t, c, "c", "c", "b", "a", trunk)
	})

	t.Run("a deleted line is an error", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		edit := func(string) (string, error) { return "a\nc\n", nil }
		err := Reorder(c, ReorderOpts{Edit: edit})
		if err == nil || !strings.Contains(err.Error(), `"b" is missing`) {
			t.Fatalf("error = %v, want one naming the missing branch", err)
		}
		wantChain(t, c, "c", "c", "b", "a", trunk)
	})

	t.Run("no editor and no arguments shows the argument form", func(t *testing.T) {
		c, _ := newMoveStack(t)
		err := Reorder(c, ReorderOpts{})
		if err == nil || !strings.Contains(err.Error(), "sr reorder c b a") {
			t.Fatalf("error = %v, want one showing `sr reorder c b a`", err)
		}
	})
}

// A frozen branch fixes itself and everything below it: only the branches
// above it are listed, and it is shown as a comment.
func TestReorder_FrozenBranchIsFixed(t *testing.T) {
	t.Run("branches above it reorder", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		freeze(t, c, "a")

		var shown string
		edit := func(initial string) (string, error) {
			shown = initial
			return "b\nc\n", nil
		}
		if err := Reorder(c, ReorderOpts{Edit: edit}); err != nil {
			t.Fatalf("Reorder: %v", err)
		}
		if !strings.HasPrefix(shown, "c\nb\n\n# a  (fixed: frozen)\n") {
			t.Errorf("file does not show a as fixed:\n%s", shown)
		}
		wantChain(t, c, "b", "b", "c", "a", trunk)
		wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	})

	t.Run("naming it is an error", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		freeze(t, c, "a")
		err := Reorder(c, ReorderOpts{Order: []string{"a", "b", "c"}})
		if err == nil || !strings.Contains(err.Error(), `"a" is frozen`) {
			t.Fatalf("error = %v, want one saying a is frozen", err)
		}
		wantChain(t, c, "c", "c", "b", "a", trunk)
	})

	t.Run("fewer than two movable branches never opens the editor", func(t *testing.T) {
		c, trunk := newMoveStack(t)
		freeze(t, c, "b")
		edit := func(string) (string, error) {
			t.Error("editor opened with nothing to reorder")
			return "", nil
		}
		if err := Reorder(c, ReorderOpts{Edit: edit}); err != nil {
			t.Fatalf("Reorder: %v", err)
		}
		wantChain(t, c, "c", "c", "b", "a", trunk)
	})
}

// A worktree with uncommitted changes refuses the rebase before it starts.
// The new order is already in the graph, nothing is paused, and a plain
// restack after cleaning up finishes the job correctly.
func TestReorder_DirtyWorktree_OrderRecorded_RestackFinishes(t *testing.T) {
	c, trunk := newMoveStack(t)
	path := filepath.Join(c.Git.Dir, "c.txt")
	if err := os.WriteFile(path, []byte("uncommitted edit"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := Reorder(c, ReorderOpts{Order: []string{"b", "c", "a"}})
	if err == nil {
		t.Fatal("Reorder succeeded over uncommitted changes; want the restack to fail")
	}
	if !strings.Contains(err.Error(), "new order is recorded") || !strings.Contains(err.Error(), "sr restack") {
		t.Errorf("error = %q, want it to say the order is recorded and point at `sr restack`", err)
	}
	if strings.Contains(err.Error(), "sr continue") {
		t.Errorf("error = %q mentions `sr continue` although nothing is paused", err)
	}
	if c.Store.HasRebaseState() {
		t.Error("rebase state was left behind although no rebase started")
	}
	wantChain(t, c, "b", "b", "c", "a", trunk)
	g, _ := c.Store.ReadGraph()
	if !NeedsRestack(c, g, "c") {
		t.Error("c is not reported as needing a restack although it was repointed and never replayed")
	}

	if _, err := c.Git.RunGitCapture("checkout", "--", "c.txt"); err != nil {
		t.Fatal(err)
	}
	if err := Restack(c, RestackOpts{}); err != nil {
		t.Fatalf("Restack after cleaning up: %v", err)
	}
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// newConflictingReorderStack builds trunk <- a <- b <- c where c also edits
// b's file, so replaying c without b conflicts.
func newConflictingReorderStack(t *testing.T) (*context.Context, string) {
	t.Helper()
	c, trunk := newMoveStack(t)
	commitFile(t, c, "b.txt", "from b, edited by c", "c: edit b's file")
	syncTip(t, c, "c")
	return c, trunk
}

// A conflict pauses the reorder like any restack; resolving it and running
// `sr continue` completes the remaining branches.
func TestReorder_Conflict_ContinueFinishes(t *testing.T) {
	c, trunk := newConflictingReorderStack(t)

	err := Reorder(c, ReorderOpts{Order: []string{"b", "c", "a"}})
	if err == nil || !strings.Contains(err.Error(), "sr continue") {
		t.Fatalf("error = %v, want a paused conflict pointing at `sr continue`", err)
	}
	if !c.Store.HasRebaseState() {
		t.Fatal("no rebase state after a conflict")
	}

	// Resolve: c no longer has b's file to edit.
	if _, err := c.Git.RunGitCapture("rm", "-f", "--quiet", "b.txt"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	t.Setenv("GIT_EDITOR", "true")
	if err := Continue(c); err != nil {
		t.Fatalf("Continue: %v", err)
	}

	wantChain(t, c, "b", "b", "c", "a", trunk)
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// Aborting a paused reorder abandons the restack, not the order: the graph
// keeps what was asked for, and reordering again — here back to the original
// order — works.
func TestReorder_Conflict_AbortKeepsOrder_ReorderBack(t *testing.T) {
	c, trunk := newConflictingReorderStack(t)
	tips := map[string]string{}
	for _, n := range []string{"a", "b", "c"} {
		tips[n], _ = c.Git.RevParse(n)
	}

	if err := Reorder(c, ReorderOpts{Order: []string{"b", "c", "a"}}); err == nil {
		t.Fatal("Reorder succeeded; want a conflict")
	}
	if err := Abort(c); err != nil {
		t.Fatalf("Abort: %v", err)
	}

	wantChain(t, c, "b", "b", "c", "a", trunk)
	for n, tip := range tips {
		if now, _ := c.Git.RevParse(n); now != tip {
			t.Errorf("%s moved although the restack was aborted", n)
		}
	}
	if cur, _ := c.Git.CurrentBranch(); cur != "c" {
		t.Errorf("current branch = %q after abort, want c", cur)
	}

	// c is now in the middle, so the whole stack is listed only from b.
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	if err := Reorder(c, ReorderOpts{Order: []string{"c", "b", "a"}}); err != nil {
		t.Fatalf("Reorder back to the original order: %v", err)
	}
	wantChain(t, c, "c", "c", "b", "a", trunk)
	wantFiles(t, c, "a", trunk, "a.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt")
	wantFiles(t, c, "c", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// The repointed mark lives in the graph, so a move whose restack was skipped
// is still replayed correctly by a later restack: c moved down onto its own
// ancestor a must shed b's commit.
func TestMoveNoRestack_LaterRestackReplaysOwnCommitsOnly(t *testing.T) {
	c, trunk := newMoveStack(t)

	if err := Move(c, MoveOpts{Source: "c", Onto: "a", NoRestack: true}); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if err := Restack(c, RestackOpts{Branch: "c"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}

	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantNoRepointed(t, c)
}

// An empty branch has the same tip as the branch below it. Reordered to sit
// under that branch, it must not be taken as evidence that the branch was
// built on it: a keeps its own commit.
func TestReorder_EmptyBranchBelowItsOldParent_KeepsCommits(t *testing.T) {
	c, trunk := newBaseRepo(t)
	if err := Create(c, CreateOpts{Name: "a"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "a.txt", "from a", "a: work")
	syncTip(t, c, "a")
	if err := Create(c, CreateOpts{Name: "b"}); err != nil { // no commits of its own
		t.Fatal(err)
	}
	if err := Create(c, CreateOpts{Name: "c"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "c.txt", "from c", "c: work")
	syncTip(t, c, "c")

	if err := Reorder(c, ReorderOpts{Order: []string{"a", "b", "c"}}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}

	wantChain(t, c, "a", "a", "b", "c", trunk)
	wantFiles(t, c, "c", trunk, "c.txt")
	wantFiles(t, c, "b", trunk, "c.txt")
	wantFiles(t, c, "a", trunk, "a.txt", "c.txt")
	wantNoRepointed(t, c)
}

// Git allows a branch named "#topic". It is a line in the list, not a comment.
func TestReorder_BranchNameStartingWithHash(t *testing.T) {
	c, trunk := newBaseRepo(t)
	for _, n := range []string{"a", "#topic"} {
		if err := Create(c, CreateOpts{Name: n}); err != nil {
			t.Fatalf("create %s: %v", n, err)
		}
		commitFile(t, c, strings.TrimPrefix(n, "#")+".txt", "from "+n, n+": work")
		syncTip(t, c, n)
	}

	unchanged := func(initial string) (string, error) { return initial, nil }
	if err := Reorder(c, ReorderOpts{Edit: unchanged}); err != nil {
		t.Fatalf("saving the list unchanged: %v", err)
	}
	wantChain(t, c, "#topic", "#topic", "a", trunk)

	swap := func(string) (string, error) { return "# a note\n#\na\n#topic\n", nil }
	if err := Reorder(c, ReorderOpts{Edit: swap}); err != nil {
		t.Fatalf("Reorder: %v", err)
	}
	wantChain(t, c, "a", "a", "#topic", trunk)
	wantFiles(t, c, "#topic", trunk, "topic.txt")
}

// refusedReorder reorders a clean stack while a tracked file is modified, so
// the order is recorded but nothing is replayed, then cleans up.
func refusedReorder(t *testing.T, c *context.Context, file string, order ...string) {
	t.Helper()
	path := filepath.Join(c.Git.Dir, file)
	if err := os.WriteFile(path, []byte("uncommitted edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Reorder(c, ReorderOpts{Order: order}); err == nil {
		t.Fatal("Reorder succeeded over uncommitted changes; want the restack refused")
	}
	if _, err := c.Git.RunGitCapture("checkout", "--", file); err != nil {
		t.Fatal(err)
	}
}

// A second reorder while the first one's replay is still pending must replay
// the pending lower branches first. Replaying a and b onto a d that still
// holds their commits would make git drop them as duplicates, and they would
// be gone from every branch once d was finally replayed.
func TestReorder_SecondReorderWhileFirstIsPending_KeepsCommits(t *testing.T) {
	c, trunk := newMoveStack(t)
	if err := Create(c, CreateOpts{Name: "d"}); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "d.txt", "from d", "d: work")
	syncTip(t, c, "d")

	refusedReorder(t, c, "d.txt", "a", "b", "d", "c") // trunk <- c <- d <- b <- a, nothing replayed
	if err := c.Git.Checkout("a"); err != nil {
		t.Fatal(err)
	}
	if err := Reorder(c, ReorderOpts{Order: []string{"b", "a", "d", "c"}}); err != nil {
		t.Fatalf("second Reorder: %v", err)
	}

	wantChain(t, c, "b", "b", "a", "d", "c", trunk)
	wantFiles(t, c, "c", trunk, "c.txt")
	wantFiles(t, c, "d", trunk, "c.txt", "d.txt")
	wantFiles(t, c, "a", trunk, "a.txt", "c.txt", "d.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt", "d.txt")
	wantNoRepointed(t, c)
}

// The same prerequisite holds for any restack, whatever its scope: asking for
// only the top branch still replays the repointed branch underneath it first.
func TestRestack_Only_ReplaysPendingRepointedAncestorFirst(t *testing.T) {
	c, trunk := newMoveStack(t)
	refusedReorder(t, c, "c.txt", "b", "c", "a") // trunk <- a <- c <- b, nothing replayed

	if err := Restack(c, RestackOpts{Branch: "b", Only: true}); err != nil {
		t.Fatalf("Restack: %v", err)
	}

	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// Folding a branch that was repointed but never replayed must replay it
// first: its history still holds the old parent's commits, and the survivor
// must not inherit them.
func TestFold_RepointedBranchIsReplayedFirst(t *testing.T) {
	c, trunk := newMoveStack(t)
	refusedReorder(t, c, "c.txt", "b", "c", "a") // trunk <- a <- c <- b, nothing replayed

	if err := Fold(c, FoldOpts{}); err != nil { // on c: fold c into a
		t.Fatalf("Fold: %v", err)
	}

	wantFiles(t, c, "a", trunk, "a.txt", "c.txt")
}

// The parent of the branch being folded can be the one still waiting to be
// replayed, while the branch itself carries no mark and looks stacked. With
// --keep the unmarked branch survives, so the mark would vanish with the
// parent and its old parent's commits would stay in the survivor for good.
func TestFold_Keep_ParentPendingReplay_IsReplayedFirst(t *testing.T) {
	c, trunk := newMoveStack(t)
	refusedReorder(t, c, "c.txt", "a", "c", "b") // trunk <- b <- c <- a; only b and a are marked

	if err := Fold(c, FoldOpts{KeepName: true}); err != nil { // on c: fold b into c
		t.Fatalf("Fold: %v", err)
	}
	wantFiles(t, c, "c", trunk, "b.txt", "c.txt")

	if err := Restack(c, RestackOpts{Branch: "a"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}
	wantChain(t, c, "a", "a", "c", trunk)
	wantFiles(t, c, "a", trunk, "a.txt", "b.txt", "c.txt")
	wantFiles(t, c, "c", trunk, "b.txt", "c.txt")
	wantNoRepointed(t, c)
}

// The restack a fold runs first can replay the parent too. The fold must then
// delete the parent where it now is, not where it was before.
func TestFold_RestackMovedTheParent_StillFolds(t *testing.T) {
	c, trunk := newMoveStack(t)
	refusedReorder(t, c, "c.txt", "a", "b", "c") // trunk <- c <- b <- a, nothing replayed
	if err := c.Git.CheckoutQuiet("a"); err != nil {
		t.Fatal(err)
	}

	if err := Fold(c, FoldOpts{}); err != nil { // fold a into b
		t.Fatalf("Fold: %v", err)
	}
	wantChain(t, c, "b", "b", "c", trunk)
	wantFiles(t, c, "b", trunk, "a.txt", "b.txt", "c.txt")
	wantFiles(t, c, "c", trunk, "c.txt")
	wantNoRepointed(t, c)
}

// A frozen branch below stops the restack without an error. The fold must not
// read that as "replayed" and go on to merge two branches still waiting on it.
func TestFold_FrozenBranchBlocksTheReplay_NothingFolded(t *testing.T) {
	c, trunk := newMoveStack(t)
	refusedReorder(t, c, "c.txt", "a", "c", "b") // trunk <- b <- c <- a
	freeze(t, c, "b")
	if err := c.Git.CheckoutQuiet("a"); err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, name := range []string{"a", "b", "c"} {
		rev, err := c.Git.RevParse(name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = rev
	}

	err := Fold(c, FoldOpts{}) // fold a into c
	if err == nil {
		t.Fatal("Fold succeeded although a frozen branch kept a from being replayed")
	}
	if !strings.Contains(err.Error(), "nothing was folded") {
		t.Errorf("error = %q, want it to say nothing was folded", err)
	}
	for name, rev := range before {
		if now, rerr := c.Git.RevParse(name); rerr != nil || now != rev {
			t.Errorf("%s moved or disappeared: was %.7s, now %.7s (%v)", name, rev, now, rerr)
		}
	}
	wantChain(t, c, "a", "a", "c", "b", trunk)
	g, _ := c.Store.ReadGraph()
	if !g.Branches["a"].Repointed || !g.Branches["b"].Repointed {
		t.Error("the pending replay marks on a and b were lost")
	}
}
