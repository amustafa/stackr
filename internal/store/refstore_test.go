package store

import (
	"testing"

	"github.com/amustafa/stackr/internal/git"
	"github.com/amustafa/stackr/internal/graph"
)

func tempRefStore(t *testing.T) *RefStore {
	t.Helper()
	dir := t.TempDir()
	r := &git.Runner{Dir: dir}
	if _, err := r.RunGitCapture("init"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	r.RunGitCapture("config", "user.email", "test@test.com")
	r.RunGitCapture("config", "user.name", "Test")

	gitDir, err := r.GitCommonDir()
	if err != nil {
		t.Fatalf("GitCommonDir: %v", err)
	}

	rs := NewRefStore(r, gitDir)
	if err := rs.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return rs
}

func TestRefStoreConfigRoundTrip(t *testing.T) {
	rs := tempRefStore(t)
	cfg := &Config{Trunk: "main", Remote: "origin"}
	if err := rs.WriteConfig(cfg); err != nil {
		t.Fatalf("WriteConfig: %v", err)
	}

	got, err := rs.ReadConfig()
	if err != nil {
		t.Fatalf("ReadConfig: %v", err)
	}
	if got.Trunk != "main" || got.Remote != "origin" {
		t.Fatalf("unexpected config: %+v", got)
	}
}

func TestRefStoreGraphRoundTrip(t *testing.T) {
	rs := tempRefStore(t)

	g := graph.New()
	g.AddTrunk("main", "abc123")
	g.AddBranch("feat-a", "main", "abc123", "def456")

	if err := rs.WriteGraph(g); err != nil {
		t.Fatalf("WriteGraph: %v", err)
	}

	got, err := rs.ReadGraph()
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	if !got.Has("main") || !got.Has("feat-a") {
		t.Fatal("expected main and feat-a in graph")
	}
	if got.Parent("feat-a") != "main" {
		t.Fatalf("expected feat-a parent 'main', got %q", got.Parent("feat-a"))
	}
}

func TestRefStorePRInfoRoundTrip(t *testing.T) {
	rs := tempRefStore(t)

	info := &PRInfo{Branches: map[string]*BranchPR{
		"feat-a": {Number: 42, URL: "https://github.com/test/pr/42", State: "open"},
	}}
	if err := rs.WritePRInfo(info); err != nil {
		t.Fatalf("WritePRInfo: %v", err)
	}

	got, err := rs.ReadPRInfo()
	if err != nil {
		t.Fatalf("ReadPRInfo: %v", err)
	}
	if got.Branches["feat-a"] == nil || got.Branches["feat-a"].Number != 42 {
		t.Fatalf("unexpected PR info: %+v", got)
	}
}

func TestRefStoreExistsAfterWrite(t *testing.T) {
	rs := tempRefStore(t)

	// Before any write, the ref doesn't exist (only local dir does).
	// Exists() should still return true because Init() created .stackr/.
	if !rs.Exists() {
		t.Fatal("expected Exists() true after Init")
	}

	// Write something to create the ref.
	cfg := &Config{Trunk: "main", Remote: "origin"}
	rs.WriteConfig(cfg)

	if !rs.Exists() {
		t.Fatal("expected Exists() true after write")
	}
}

func TestRefStoreMultipleWritesCreateCommitChain(t *testing.T) {
	rs := tempRefStore(t)

	// First write.
	cfg := &Config{Trunk: "main", Remote: "origin"}
	rs.WriteConfig(cfg)
	sha1, _ := rs.git.ReadRef(rs.ref)

	// Second write.
	g := graph.New()
	g.AddTrunk("main", "abc123")
	rs.WriteGraph(g)
	sha2, _ := rs.git.ReadRef(rs.ref)

	if sha1 == sha2 {
		t.Fatal("expected different SHAs for different commits")
	}

	// sha1 should be ancestor of sha2.
	isAnc, _ := rs.git.IsAncestor(sha1, sha2)
	if !isAnc {
		t.Fatal("expected first commit to be ancestor of second")
	}
}

func TestRefStoreEmptyReadReturnsDefaults(t *testing.T) {
	rs := tempRefStore(t)

	// Reading before any write should return empty/default values.
	g, err := rs.ReadGraph()
	if err != nil {
		t.Fatalf("ReadGraph: %v", err)
	}
	if len(g.Branches) != 0 {
		t.Fatalf("expected empty graph, got %d branches", len(g.Branches))
	}

	info, err := rs.ReadPRInfo()
	if err != nil {
		t.Fatalf("ReadPRInfo: %v", err)
	}
	if len(info.Branches) != 0 {
		t.Fatalf("expected empty PR info, got %d", len(info.Branches))
	}
}

func TestRefStoreRebaseStateStaysLocal(t *testing.T) {
	rs := tempRefStore(t)

	if rs.HasRebaseState() {
		t.Fatal("expected no rebase state initially")
	}

	state := &RebaseState{
		Operation:     "restack",
		OrigBranch:    "feat-a",
		Pending:       []string{"feat-b"},
		Completed:     []string{},
		CurrentBranch: "feat-a",
	}
	if err := rs.WriteRebaseState(state); err != nil {
		t.Fatalf("WriteRebaseState: %v", err)
	}
	if !rs.HasRebaseState() {
		t.Fatal("expected rebase state to exist")
	}

	got, err := rs.ReadRebaseState()
	if err != nil {
		t.Fatalf("ReadRebaseState: %v", err)
	}
	if got.Operation != "restack" {
		t.Fatalf("unexpected operation: %q", got.Operation)
	}

	if err := rs.ClearRebaseState(); err != nil {
		t.Fatalf("ClearRebaseState: %v", err)
	}
	if rs.HasRebaseState() {
		t.Fatal("expected no rebase state after clear")
	}
}

func TestRefStoreUndoSnapshot(t *testing.T) {
	rs := tempRefStore(t)

	g := graph.New()
	g.AddTrunk("main", "abc123")
	rs.WriteGraph(g)

	if err := rs.SaveSnapshot("create", "feat-a"); err != nil {
		t.Fatalf("SaveSnapshot: %v", err)
	}

	event, data, err := rs.PopSnapshot()
	if err != nil {
		t.Fatalf("PopSnapshot: %v", err)
	}
	if event.Operation != "create" || event.Branch != "feat-a" {
		t.Fatalf("unexpected event: %+v", event)
	}
	if len(data) == 0 {
		t.Fatal("expected snapshot data")
	}

	_, _, err = rs.PopSnapshot()
	if err == nil {
		t.Fatal("expected error on empty undo stack")
	}
}

func TestRefStoreGetStateRoundTrip(t *testing.T) {
	rs := tempRefStore(t)

	if rs.HasGetState() {
		t.Fatal("expected no get state initially")
	}

	state := &GetState{
		Operation:     "get",
		OrigBranch:    "main",
		Target:        "feat-c",
		WalkPath:      []string{"feat-a", "feat-b", "feat-c"},
		Completed:     []string{"feat-a"},
		CurrentBranch: "feat-b",
		Flags: GetFlags{
			Force:     true,
			Worktree:  false,
			Downstack: true,
		},
	}
	if err := rs.WriteGetState(state); err != nil {
		t.Fatalf("WriteGetState: %v", err)
	}
	if !rs.HasGetState() {
		t.Fatal("expected get state to exist")
	}

	got, err := rs.ReadGetState()
	if err != nil {
		t.Fatalf("ReadGetState: %v", err)
	}
	if got.Operation != "get" {
		t.Fatalf("unexpected operation: %q", got.Operation)
	}
	if got.Target != "feat-c" {
		t.Fatalf("unexpected target: %q", got.Target)
	}
	if len(got.WalkPath) != 3 {
		t.Fatalf("unexpected walk path length: %d", len(got.WalkPath))
	}
	if got.CurrentBranch != "feat-b" {
		t.Fatalf("unexpected current branch: %q", got.CurrentBranch)
	}
	if !got.Flags.Force {
		t.Fatal("expected Force flag to be true")
	}
	if !got.Flags.Downstack {
		t.Fatal("expected Downstack flag to be true")
	}

	if err := rs.ClearGetState(); err != nil {
		t.Fatalf("ClearGetState: %v", err)
	}
	if rs.HasGetState() {
		t.Fatal("expected no get state after clear")
	}
}

func TestPRInfoBranchForPR(t *testing.T) {
	info := &PRInfo{
		Branches: map[string]*BranchPR{
			"feat-a": {Number: 42, State: "open"},
			"feat-b": {Number: 99, State: "merged"},
			"feat-c": {Number: 0, State: "open"},
		},
	}

	if got := info.BranchForPR(42); got != "feat-a" {
		t.Fatalf("BranchForPR(42) = %q, want feat-a", got)
	}
	if got := info.BranchForPR(99); got != "feat-b" {
		t.Fatalf("BranchForPR(99) = %q, want feat-b", got)
	}
	if got := info.BranchForPR(999); got != "" {
		t.Fatalf("BranchForPR(999) = %q, want empty", got)
	}

	// nil PRInfo should return empty.
	var nilInfo *PRInfo
	if got := nilInfo.BranchForPR(42); got != "" {
		t.Fatalf("nil BranchForPR(42) = %q, want empty", got)
	}
}

// A sync reads pr_info.json, spends seconds asking GitHub, then updates it. A
// submit in another worktree can add an entry in between. The update must
// land on the file as it is by then, not replace it with the earlier copy.
func TestRefStoreUpdatePRInfo_KeepsConcurrentChanges(t *testing.T) {
	a := tempRefStore(t)
	if err := a.WritePRInfo(&PRInfo{Branches: map[string]*BranchPR{"old": {Number: 1, State: "OPEN"}}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := a.ReadPRInfo(); err != nil { // a now holds a cached copy
		t.Fatalf("read: %v", err)
	}

	// Another process — its own store over the same repository — adds a PR.
	b := NewRefStore(a.git, a.gitDir)
	theirs, err := b.ReadPRInfo()
	if err != nil {
		t.Fatalf("read b: %v", err)
	}
	theirs.Branches["new"] = &BranchPR{Number: 2, State: "OPEN"}
	if err := b.WritePRInfo(theirs); err != nil {
		t.Fatalf("write b: %v", err)
	}

	calls := 0
	err = a.UpdatePRInfo(func(info *PRInfo) bool {
		calls++
		info.Branches["old"].State = "MERGED"
		return true
	})
	if err != nil {
		t.Fatalf("UpdatePRInfo: %v", err)
	}

	got, err := NewRefStore(a.git, a.gitDir).ReadPRInfo()
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if got.Branches["old"] == nil || got.Branches["old"].State != "MERGED" {
		t.Errorf("old = %+v, want MERGED", got.Branches["old"])
	}
	if got.Branches["new"] == nil || got.Branches["new"].Number != 2 {
		t.Errorf("the entry added meanwhile was lost: %+v", got.Branches)
	}
	if calls != 1 {
		t.Errorf("apply ran %d times, want 1", calls)
	}

	// Nothing to change: nothing written.
	before, _ := a.git.ReadRef(a.ref)
	if err := a.UpdatePRInfo(func(*PRInfo) bool { return false }); err != nil {
		t.Fatalf("no-op UpdatePRInfo: %v", err)
	}
	if after, _ := a.git.ReadRef(a.ref); after != before {
		t.Error("a no-op update wrote a new metadata commit")
	}
}
