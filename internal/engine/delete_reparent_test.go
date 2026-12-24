package engine

import "testing"

// A child of a deleted branch still holds that branch's commits. The next
// restack must drop them instead of judging the child up to date.
func TestDelete_ChildShedsDeletedBranchCommitsOnRestack(t *testing.T) {
	c, trunk := newMoveStack(t)

	if _, err := Delete(c, DeleteOpts{Name: "b"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	g, _ := c.Store.ReadGraph()
	if got := g.Branches["c"].ParentBranchName; got != "a" {
		t.Fatalf("c's parent = %q, want a", got)
	}
	if !NeedsRestack(c, g, "c") {
		t.Fatal("c is reported as up to date while it still holds b's commit")
	}
	wantFiles(t, c, "c", trunk, "a.txt", "b.txt", "c.txt")

	if err := Restack(c, RestackOpts{Branch: "c"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantNoRepointed(t, c)
}

// The deleted branch was amended after its child was cut, so the child holds
// the old commit and not the deleted tip. Its own cut point is still what
// separates its commits from the deleted branch's.
func TestDelete_ChildOfAmendedBranchShedsTheOldCommit(t *testing.T) {
	c, trunk := newMoveStack(t)
	if err := c.Git.Checkout("b"); err != nil {
		t.Fatal(err)
	}
	if err := c.Git.RunGit("commit", "--amend", "-m", "b: reworded"); err != nil {
		t.Fatal(err)
	}
	if err := c.Git.Checkout("a"); err != nil {
		t.Fatal(err)
	}

	if _, err := Delete(c, DeleteOpts{Name: "b", Force: true}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := Restack(c, RestackOpts{Branch: "c"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
	wantNoRepointed(t, c)
}

// A deleted branch with no commits of its own leaves its child stacked on the
// new parent as it is: nothing to replay, nothing to mark.
func TestDelete_EmptyBranchLeavesChildStacked(t *testing.T) {
	c, trunk := newBaseRepo(t)
	for _, n := range []string{"a", "b", "c"} {
		if err := Create(c, CreateOpts{Name: n}); err != nil {
			t.Fatalf("create %s: %v", n, err)
		}
		if n != "b" {
			commitFile(t, c, n+".txt", "from "+n, n+": work")
		}
		syncTip(t, c, n)
	}

	if _, err := Delete(c, DeleteOpts{Name: "b"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	g, _ := c.Store.ReadGraph()
	if NeedsRestack(c, g, "c") {
		t.Error("c needs a restack after an empty branch below it was deleted")
	}
	wantNoRepointed(t, c)
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
}

// Two branches deleted one after the other, with no restack between: the
// child sheds both, not only the one deleted last.
func TestDelete_TwoAncestorsDeletedBeforeRestack(t *testing.T) {
	c, trunk := newMoveStack(t)

	for _, name := range []string{"b", "a"} {
		if _, err := Delete(c, DeleteOpts{Name: name}); err != nil {
			t.Fatalf("Delete %s: %v", name, err)
		}
	}
	if err := Restack(c, RestackOpts{Branch: "c"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}
	wantFiles(t, c, "c", trunk, "c.txt")
	wantNoRepointed(t, c)
}

// The deleted branch was fast-forwarded to its child, so its tip is the
// child's. The child's own commit starts at the base it had recorded and must
// survive the restack.
func TestDelete_ParentFastForwardedToChild_ChildKeepsItsCommit(t *testing.T) {
	c, trunk := newMoveStack(t)
	if err := c.Git.RunGit("branch", "-f", "b", "c"); err != nil {
		t.Fatal(err)
	}

	if _, err := Delete(c, DeleteOpts{Name: "b"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := Restack(c, RestackOpts{Branch: "c"}); err != nil {
		t.Fatalf("Restack: %v", err)
	}
	wantFiles(t, c, "c", trunk, "a.txt", "c.txt")
}
