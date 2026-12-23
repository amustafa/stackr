package engine

import (
	"errors"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/store"
)

// fakeDeleteForge stands in for GitHub: it answers the lookup with live and records
// the pull requests the delete closed.
type fakeDeleteForge struct {
	live    map[int]*PRResult
	lookups []int
	closed  []int
}

func stubDeleteForge(t *testing.T, live map[int]*PRResult) *fakeDeleteForge {
	t.Helper()
	f := &fakeDeleteForge{live: live}
	prevLookup, prevClose := deleteLookupPR, deleteClosePR
	deleteLookupPR = func(_ string, number int, _ string) (*PRResult, error) {
		f.lookups = append(f.lookups, number)
		return f.live[number], nil
	}
	deleteClosePR = func(_ string, number int, _ string) error {
		f.closed = append(f.closed, number)
		return nil
	}
	t.Cleanup(func() { deleteLookupPR, deleteClosePR = prevLookup, prevClose })
	return f
}

// repoWithSubmittedBranch returns a repo with branch "a" on trunk and pull
// request #7 on record for it, checked out on trunk.
func repoWithSubmittedBranch(t *testing.T) *context.Context {
	t.Helper()
	c, trunk := newBaseRepo(t)
	if err := Create(c, CreateOpts{Name: "a"}); err != nil {
		t.Fatalf("create a: %v", err)
	}
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
	info := &store.PRInfo{Branches: map[string]*store.BranchPR{
		"a": {Number: 7, State: "OPEN", BaseBranch: trunk},
	}}
	if err := c.Store.WritePRInfo(info); err != nil {
		t.Fatalf("write pr info: %v", err)
	}
	return c
}

func recordedState(t *testing.T, c *context.Context, branch string) string {
	t.Helper()
	info, err := c.Store.ReadPRInfo()
	if err != nil {
		t.Fatalf("read pr info: %v", err)
	}
	if info.Branches[branch] == nil {
		return ""
	}
	return info.Branches[branch].State
}

func TestDelete_ClosePR_ClosesTheOpenPullRequest(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	forge := stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "OPEN"}})

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true, ClosePR: true}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if len(forge.closed) != 1 || forge.closed[0] != 7 {
		t.Errorf("closed = %v, want [7]", forge.closed)
	}
	if got := recordedState(t, c, "a"); got != "CLOSED" {
		t.Errorf("recorded state = %q, want CLOSED", got)
	}
	if branchExists(t, c, "a") {
		t.Error("branch a still exists after delete")
	}
}

func TestDelete_ConfirmClosePR_IsAskedAndObeyed(t *testing.T) {
	for _, answer := range []bool{true, false} {
		c := repoWithSubmittedBranch(t)
		forge := stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "OPEN", Title: "Add a"}})
		var asked []int
		confirm := func(branch string, number int, title string) (bool, error) {
			asked = append(asked, number)
			return answer, nil
		}

		if _, err := Delete(c, DeleteOpts{Name: "a", Force: true, ConfirmClosePR: confirm}); err != nil {
			t.Fatalf("delete (answer %v): %v", answer, err)
		}

		if len(asked) != 1 || asked[0] != 7 {
			t.Errorf("answer %v: asked = %v, want [7]", answer, asked)
		}
		if closed := len(forge.closed) == 1; closed != answer {
			t.Errorf("answer %v: closed = %v", answer, forge.closed)
		}
		if branchExists(t, c, "a") {
			t.Errorf("answer %v: branch a still exists after delete", answer)
		}
	}
}

func TestDelete_ConfirmClosePR_InterruptDeletesNothing(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	forge := stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "OPEN"}})
	interrupted := errors.New("interrupted")
	confirm := func(string, int, string) (bool, error) { return false, interrupted }

	_, err := Delete(c, DeleteOpts{Name: "a", Force: true, ConfirmClosePR: confirm})

	if !errors.Is(err, interrupted) {
		t.Fatalf("err = %v, want the interrupt", err)
	}
	if !branchExists(t, c, "a") {
		t.Error("branch a was deleted despite the interrupt")
	}
	if len(forge.closed) != 0 {
		t.Errorf("closed = %v, want none", forge.closed)
	}
}

func TestDelete_NoClosePRAndNoPrompt_LeavesThePullRequestOpen(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	forge := stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "OPEN"}})

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if len(forge.closed) != 0 {
		t.Errorf("closed = %v, want none", forge.closed)
	}
	if got := recordedState(t, c, "a"); got != "OPEN" {
		t.Errorf("recorded state = %q, want OPEN", got)
	}
}

func TestDelete_PullRequestNoLongerOpen_IsNotAskedAbout(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	forge := stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "MERGED"}})
	confirm := func(string, int, string) (bool, error) {
		t.Error("asked about a merged pull request")
		return true, nil
	}

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true, ClosePR: true, ConfirmClosePR: confirm}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if len(forge.closed) != 0 {
		t.Errorf("closed = %v, want none", forge.closed)
	}
}

func TestDelete_BranchWithNoRecordedPullRequest_MakesNoLookup(t *testing.T) {
	c, trunk := newBaseRepo(t)
	if err := Create(c, CreateOpts{Name: "a"}); err != nil {
		t.Fatalf("create a: %v", err)
	}
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
	forge := stubDeleteForge(t, nil)

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true, ClosePR: true}); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if len(forge.lookups) != 0 {
		t.Errorf("lookups = %v, want none", forge.lookups)
	}
}

// --close-pr is an instruction to close. If GitHub cannot say whether there is
// a pull request to close, deleting anyway would drop the branch and leave the
// instruction undone, with nothing left to retry it on.
func TestDelete_ClosePR_LookupFailureDeletesNothing(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	stubDeleteForge(t, nil)
	deleteLookupPR = func(string, int, string) (*PRResult, error) { return nil, errors.New("github is down") }

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true, ClosePR: true}); err == nil {
		t.Fatal("Delete succeeded although the pull request could not be checked")
	}
	if !branchExists(t, c, "a") {
		t.Error("a was deleted although its pull request could not be checked")
	}
}

// Without --close-pr the same failure is only reported: the delete was not
// asked to close anything.
func TestDelete_LookupFailureWithoutClosePR_StillDeletes(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	f := stubDeleteForge(t, nil)
	deleteLookupPR = func(string, int, string) (*PRResult, error) { return nil, errors.New("github is down") }

	if _, err := Delete(c, DeleteOpts{Name: "a", Force: true}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if branchExists(t, c, "a") {
		t.Error("a was not deleted")
	}
	if len(f.closed) != 0 {
		t.Errorf("closed %v, want nothing", f.closed)
	}
}

// With --upstack the leaf is deleted before its parent. When the parent then
// cannot be deleted, the leaf's pull request is still closed, and the parent's
// is not.
func TestDelete_Upstack_FailurePartWayClosesOnlyTheDeletedBranchesPRs(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	trunk, _ := c.Git.CurrentBranch()
	// b is created on a while a still equals trunk, so git deletes it freely.
	// a then gains unmerged work, which git refuses to delete without force.
	if err := c.Git.Checkout("a"); err != nil {
		t.Fatal(err)
	}
	if err := Create(c, CreateOpts{Name: "b"}); err != nil {
		t.Fatalf("create b: %v", err)
	}
	if err := c.Git.Checkout("a"); err != nil {
		t.Fatal(err)
	}
	if err := c.Git.RunGit("commit", "-q", "--allow-empty", "-m", "unmerged work on a"); err != nil {
		t.Fatal(err)
	}
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatal(err)
	}
	info := &store.PRInfo{Branches: map[string]*store.BranchPR{
		"a": {Number: 7, State: "OPEN", BaseBranch: trunk},
		"b": {Number: 8, State: "OPEN", BaseBranch: "a"},
	}}
	if err := c.Store.WritePRInfo(info); err != nil {
		t.Fatal(err)
	}
	f := stubDeleteForge(t, map[int]*PRResult{
		7: {Number: 7, State: "OPEN"},
		8: {Number: 8, State: "OPEN"},
	})

	_, err := Delete(c, DeleteOpts{Name: "a", Upstack: true, ClosePR: true})

	if err == nil {
		t.Fatal("setup: deleting unmerged a without force succeeded")
	}
	if branchExists(t, c, "b") || !branchExists(t, c, "a") {
		t.Fatalf("setup: want b deleted and a kept, got b=%v a=%v", branchExists(t, c, "b"), branchExists(t, c, "a"))
	}
	if len(f.closed) != 1 || f.closed[0] != 8 {
		t.Errorf("closed %v, want only #8, the pull request of the branch that was deleted", f.closed)
	}
	// The stored graph has to match git, or a second try would stop on b,
	// which is no longer there to delete.
	g, gerr := c.Store.ReadGraph()
	if gerr != nil {
		t.Fatal(gerr)
	}
	if g.Has("b") || !g.Has("a") {
		t.Errorf("stored graph: b tracked=%v a tracked=%v, want only a", g.Has("b"), g.Has("a"))
	}
}

// The record changed between the lookup and the close and no longer names the
// pull request that was closed. The closure is real and unrecorded: say so.
func TestDelete_ClosePR_RecordThatNoLongerNamesThePRIsReported(t *testing.T) {
	c := repoWithSubmittedBranch(t)
	stubDeleteForge(t, map[int]*PRResult{7: {Number: 7, State: "OPEN"}})
	closeFn := deleteClosePR
	deleteClosePR = func(dir string, number int, url string) error {
		info, _ := c.Store.ReadPRInfo()
		info.Branches["a"].Number = 99
		if err := c.Store.WritePRInfo(info); err != nil {
			t.Fatal(err)
		}
		return closeFn(dir, number, url)
	}

	_, err := Delete(c, DeleteOpts{Name: "a", Force: true, ClosePR: true})

	if err == nil || !strings.Contains(err.Error(), "#7") {
		t.Fatalf("err = %v, want the unrecorded closure of #7 reported", err)
	}
}
