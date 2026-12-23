package engine

import (
	"errors"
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
	deleteLookupPR = func(_ string, number int) (*PRResult, error) {
		f.lookups = append(f.lookups, number)
		return f.live[number], nil
	}
	deleteClosePR = func(_ string, number int) error {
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
