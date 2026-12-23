package store

import (
	"encoding/json"
	"testing"

	"github.com/amustafa/stackr/internal/graph"
)

func marshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

func TestMergeGraphsNoConflict(t *testing.T) {
	// Base has main + feat-a.
	base := graph.New()
	base.AddTrunk("main", "aaa")
	base.AddBranch("feat-a", "main", "aaa", "bbb")

	// Local adds feat-b.
	local := graph.New()
	local.AddTrunk("main", "aaa")
	local.AddBranch("feat-a", "main", "aaa", "bbb")
	local.AddBranch("feat-b", "main", "aaa", "ccc")

	// Remote adds feat-c.
	remote := graph.New()
	remote.AddTrunk("main", "aaa")
	remote.AddBranch("feat-a", "main", "aaa", "bbb")
	remote.AddBranch("feat-c", "main", "aaa", "ddd")

	result, err := mergeGraphs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeGraphs: %v", err)
	}

	if !result.Has("main") {
		t.Fatal("missing main")
	}
	if !result.Has("feat-a") {
		t.Fatal("missing feat-a")
	}
	if !result.Has("feat-b") {
		t.Fatal("missing feat-b (added by local)")
	}
	if !result.Has("feat-c") {
		t.Fatal("missing feat-c (added by remote)")
	}
}

func TestMergeGraphsDeletedByRemote(t *testing.T) {
	base := graph.New()
	base.AddTrunk("main", "aaa")
	base.AddBranch("feat-a", "main", "aaa", "bbb")

	// Local unchanged.
	local := graph.New()
	local.AddTrunk("main", "aaa")
	local.AddBranch("feat-a", "main", "aaa", "bbb")

	// Remote deleted feat-a.
	remote := graph.New()
	remote.AddTrunk("main", "aaa")

	result, err := mergeGraphs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeGraphs: %v", err)
	}

	if result.Has("feat-a") {
		t.Fatal("feat-a should be deleted (remote deleted)")
	}
}

func TestMergeGraphsDescriptionConflict(t *testing.T) {
	base := graph.New()
	base.AddTrunk("main", "aaa")
	base.AddBranch("feat-a", "main", "aaa", "bbb")
	base.SetDescription("feat-a", "original desc")

	// Local changes description.
	local := graph.New()
	local.AddTrunk("main", "aaa")
	local.AddBranch("feat-a", "main", "aaa", "bbb")
	local.SetDescription("feat-a", "local desc")

	// Remote changes description.
	remote := graph.New()
	remote.AddTrunk("main", "aaa")
	remote.AddBranch("feat-a", "main", "aaa", "bbb")
	remote.SetDescription("feat-a", "remote desc")

	result, err := mergeGraphs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeGraphs: %v", err)
	}

	desc := result.Description("feat-a")
	if desc != "remote desc" {
		t.Fatalf("expected remote desc to win, got %q", desc)
	}
}

func TestMergeGraphsContextByKey(t *testing.T) {
	base := graph.New()
	base.AddTrunk("main", "aaa")
	base.AddBranch("feat-a", "main", "aaa", "bbb")
	base.SetContext("feat-a", graph.BranchContext{Key: "shared", Text: "original"})

	// Local adds a context entry.
	local := graph.New()
	local.AddTrunk("main", "aaa")
	local.AddBranch("feat-a", "main", "aaa", "bbb")
	local.SetContext("feat-a", graph.BranchContext{Key: "shared", Text: "original"})
	local.SetContext("feat-a", graph.BranchContext{Key: "local-only", Text: "from local"})

	// Remote modifies the shared context.
	remote := graph.New()
	remote.AddTrunk("main", "aaa")
	remote.AddBranch("feat-a", "main", "aaa", "bbb")
	remote.SetContext("feat-a", graph.BranchContext{Key: "shared", Text: "updated by remote"})
	remote.SetContext("feat-a", graph.BranchContext{Key: "remote-only", Text: "from remote"})

	result, err := mergeGraphs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeGraphs: %v", err)
	}

	ctx := result.GetContext("feat-a")
	ctxMap := make(map[string]string)
	for _, c := range ctx {
		ctxMap[c.Key] = c.Text
	}

	if ctxMap["shared"] != "updated by remote" {
		t.Fatalf("expected shared to be updated by remote, got %q", ctxMap["shared"])
	}
	if ctxMap["local-only"] != "from local" {
		t.Fatalf("expected local-only context, got %q", ctxMap["local-only"])
	}
	if ctxMap["remote-only"] != "from remote" {
		t.Fatalf("expected remote-only context, got %q", ctxMap["remote-only"])
	}
}

func TestMergeConfigTrunkRemoteWins(t *testing.T) {
	base := &Config{Trunk: "main", Remote: "origin"}
	local := &Config{Trunk: "main", Remote: "origin"}
	remote := &Config{Trunk: "develop", Remote: "origin"}

	result, err := mergeConfigs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeConfigs: %v", err)
	}
	if result.Trunk != "develop" {
		t.Fatalf("expected trunk 'develop', got %q", result.Trunk)
	}
}

func TestMergeConfigRemoteLocalWins(t *testing.T) {
	base := &Config{Trunk: "main", Remote: "origin"}
	local := &Config{Trunk: "main", Remote: "upstream"}
	remote := &Config{Trunk: "main", Remote: "fork"}

	result, err := mergeConfigs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeConfigs: %v", err)
	}
	// Remote name is clone-local, so local wins.
	if result.Remote != "upstream" {
		t.Fatalf("expected remote 'upstream' (local wins), got %q", result.Remote)
	}
}

func TestMergePRInfoPerBranch(t *testing.T) {
	base := &PRInfo{Branches: map[string]*BranchPR{
		"feat-a": {Number: 1, State: "open"},
	}}
	local := &PRInfo{Branches: map[string]*BranchPR{
		"feat-a": {Number: 1, State: "open"},
		"feat-b": {Number: 2, State: "open"},
	}}
	remote := &PRInfo{Branches: map[string]*BranchPR{
		"feat-a": {Number: 1, State: "merged"},
		"feat-c": {Number: 3, State: "open"},
	}}

	result, err := mergePRInfos(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergePRInfos: %v", err)
	}

	// feat-a: remote updated state to "merged", which ranks higher.
	if result.Branches["feat-a"].State != "merged" {
		t.Fatalf("expected feat-a state 'merged', got %q", result.Branches["feat-a"].State)
	}
	// feat-b: added by local.
	if result.Branches["feat-b"] == nil {
		t.Fatal("expected feat-b from local")
	}
	// feat-c: added by remote.
	if result.Branches["feat-c"] == nil {
		t.Fatal("expected feat-c from remote")
	}
}

func TestMergeGraphsChildrenUnion(t *testing.T) {
	// Base: main has child feat-a.
	base := graph.New()
	base.AddTrunk("main", "aaa")
	base.AddBranch("feat-a", "main", "aaa", "bbb")

	// Local adds feat-b as child of main.
	local := graph.New()
	local.AddTrunk("main", "aaa")
	local.AddBranch("feat-a", "main", "aaa", "bbb")
	local.AddBranch("feat-b", "main", "aaa", "ccc")

	// Remote adds feat-c as child of main.
	remote := graph.New()
	remote.AddTrunk("main", "aaa")
	remote.AddBranch("feat-a", "main", "aaa", "bbb")
	remote.AddBranch("feat-c", "main", "aaa", "ddd")

	result, err := mergeGraphs(marshalJSON(t, base), marshalJSON(t, local), marshalJSON(t, remote))
	if err != nil {
		t.Fatalf("mergeGraphs: %v", err)
	}

	children := result.ChildrenOf("main")
	childSet := make(map[string]bool)
	for _, c := range children {
		childSet[c] = true
	}
	if !childSet["feat-a"] {
		t.Fatal("missing feat-a in main's children")
	}
	if !childSet["feat-b"] {
		t.Fatal("missing feat-b in main's children")
	}
	if !childSet["feat-c"] {
		t.Fatal("missing feat-c in main's children")
	}
}

// Repointed says the recorded cut point is still waiting to be replayed onto
// the parent, so it travels with the parent that the merge accepts. A merge
// that only brings in an unrelated change must not clear it.
func TestMergeGraphsRepointedFollowsAcceptedParent(t *testing.T) {
	build := func(parent string, repointed bool, desc string) []byte {
		g := graph.New()
		g.AddTrunk("main", "r0")
		g.AddBranch("a", "main", "r0", "ra")
		g.AddBranch("b", "a", "ra", "rb")
		g.AddBranch("c", "b", "rb", "rc")
		if parent != "b" {
			g.Branches["b"].Children = nil
			g.Branches[parent].Children = append(g.Branches[parent].Children, "c")
			g.Branches["c"].ParentBranchName = parent
		}
		g.Branches["c"].Repointed = repointed
		g.Branches["c"].Description = desc
		data, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	t.Run("local move survives a remote description change", func(t *testing.T) {
		merged, err := mergeGraphs(build("b", false, ""), build("a", true, ""), build("b", false, "remote words"))
		if err != nil {
			t.Fatal(err)
		}
		c := merged.Branches["c"]
		if c.ParentBranchName != "a" || !c.Repointed {
			t.Errorf("c = parent %q repointed %v, want parent a still marked repointed", c.ParentBranchName, c.Repointed)
		}
	})

	t.Run("remote move brings its mark", func(t *testing.T) {
		merged, err := mergeGraphs(build("b", false, ""), build("b", false, ""), build("a", true, ""))
		if err != nil {
			t.Fatal(err)
		}
		c := merged.Branches["c"]
		if c.ParentBranchName != "a" || !c.Repointed {
			t.Errorf("c = parent %q repointed %v, want parent a marked repointed", c.ParentBranchName, c.Repointed)
		}
	})
}

// GitHub's states are upper case. A closure recorded that way on one side must
// still win over an open on the other.
func TestMergeBranchPRFields_StateRankIgnoresCase(t *testing.T) {
	base := &BranchPR{Number: 7, State: "OPEN"}
	local := &BranchPR{Number: 7, State: "OPEN", Title: "changed here"}
	remote := &BranchPR{Number: 7, State: "CLOSED"}

	if got := mergeBranchPRFields(base, local, remote).State; got != "CLOSED" {
		t.Errorf("State = %q, want CLOSED: the closure was lost", got)
	}

	// Both sides changed it, differently: the further-along state wins.
	base = &BranchPR{Number: 7, State: "DRAFT"}
	local = &BranchPR{Number: 7, State: "OPEN"}
	remote = &BranchPR{Number: 7, State: "CLOSED"}
	if got := mergeBranchPRFields(base, local, remote).State; got != "CLOSED" {
		t.Errorf("both changed: State = %q, want CLOSED", got)
	}
}

// A branch name reused for a new pull request: the old one's closure must not
// land on its successor.
func TestMergeBranchPRFields_StateFollowsThePullRequestNumber(t *testing.T) {
	base := &BranchPR{Number: 7, State: "CLOSED"}
	local := &BranchPR{Number: 8, State: "OPEN"}
	remote := &BranchPR{Number: 7, State: "CLOSED"}

	got := mergeBranchPRFields(base, local, remote)
	if got.Number != 8 || got.State != "OPEN" {
		t.Errorf("merged = #%d %s, want #8 OPEN", got.Number, got.State)
	}
	got = mergeBranchPRFields(base, remote, local)
	if got.Number != 8 || got.State != "OPEN" {
		t.Errorf("sides swapped: merged = #%d %s, want #8 OPEN", got.Number, got.State)
	}
}

// A pull request reopened on one side, while the other only changed something
// else: the reopening is news, and the stale CLOSED must not undo it.
func TestMergeBranchPRFields_OneSidedStateChangeWinsEitherWay(t *testing.T) {
	base := &BranchPR{Number: 7, State: "CLOSED"}
	local := &BranchPR{Number: 7, State: "OPEN"}
	remote := &BranchPR{Number: 7, State: "CLOSED", Title: "changed there"}

	got := mergeBranchPRFields(base, local, remote)
	if got.State != "OPEN" {
		t.Errorf("State = %q, want OPEN: the reopening was lost", got.State)
	}
	if got.Title != "changed there" {
		t.Errorf("Title = %q, want the other side's change kept", got.Title)
	}
}

// Two clones each replaced the pull request with a different one. The record
// has to be one of them whole, not one's number with the other's URL.
func TestMergeBranchPRFields_DifferentPullRequestsAreNotMixed(t *testing.T) {
	base := &BranchPR{Number: 7, URL: "u7", State: "CLOSED", BaseBranch: "main"}
	local := &BranchPR{Number: 9, URL: "u9", State: "OPEN", BaseBranch: "feat"}
	remote := &BranchPR{Number: 8, URL: "u8", State: "CLOSED", BaseBranch: "main"}

	got := mergeBranchPRFields(base, local, remote)
	want := local
	if got.Number == remote.Number {
		want = remote
	}
	if got.URL != want.URL || got.State != want.State || got.BaseBranch != want.BaseBranch {
		t.Errorf("merged = %+v, want every field from #%d: %+v", *got, want.Number, *want)
	}
}
