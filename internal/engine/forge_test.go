package engine

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
	"github.com/amustafa/stackr/internal/ui"
)

// recordPR writes a pr_info.json entry for a branch.
func recordPR(t *testing.T, c *context.Context, branch string, pr store.BranchPR) {
	t.Helper()
	info, err := c.Store.ReadPRInfo()
	if err != nil {
		t.Fatalf("read pr info: %v", err)
	}
	info.Branches[branch] = &pr
	if err := c.Store.WritePRInfo(info); err != nil {
		t.Fatalf("write pr info: %v", err)
	}
}

// clean runs cleanMergedBranches against the stored graph and returns what it
// deleted and what it printed. The graph it ran on is kept in lastCleanGraph:
// cleanup edits that instance and leaves persisting it to Sync, so it is the
// one to inspect.
func clean(t *testing.T, c *context.Context, trunk string, confirm bool) ([]cleanedBranch, string) {
	t.Helper()
	c.Quiet = false
	g, err := c.Store.ReadGraph()
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	lastCleanGraph = g
	var cleaned []cleanedBranch
	out := captureStdout(t, func() { cleaned, _ = cleanMergedBranches(c, g, trunk, confirm) })
	return cleaned, out
}

var lastCleanGraph *graph.Graph

func wantCleaned(t *testing.T, c *context.Context, cleaned []cleanedBranch, reason string) {
	t.Helper()
	if len(cleaned) != 1 || cleaned[0].Name != "feature" {
		t.Fatalf("expected [feature] cleaned, got %v", cleaned)
	}
	if !strings.Contains(cleaned[0].Reason, reason) {
		t.Errorf("reason = %q, want it to contain %q", cleaned[0].Reason, reason)
	}
	if exists, _ := c.Git.BranchExists("feature"); exists {
		t.Error("feature still exists in git")
	}
	if lastCleanGraph.Has("feature") {
		t.Error("feature is still in the graph")
	}
}

func wantKept(t *testing.T, c *context.Context, cleaned []cleanedBranch) {
	t.Helper()
	if len(cleaned) != 0 {
		t.Fatalf("expected nothing cleaned, got %v", cleaned)
	}
	if exists, _ := c.Git.BranchExists("feature"); !exists {
		t.Error("feature was deleted")
	}
	if !lastCleanGraph.Has("feature") {
		t.Error("feature was dropped from the graph")
	}
}

// The bug this lookup exists for: a PR that merged weeks ago is nowhere in a
// capped list of the repository's recent PRs. Asked about by name, it is
// found however old it is — and the capped list is never consulted (stubLookup
// fails the test if it is).
func TestCleanMergedBranches_PRMergedLongAgo_FoundByName(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	asked := stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}}},
	})

	cleaned, _ := clean(t, c, trunk, false)

	wantCleaned(t, c, cleaned, "PR #7 merged")
	if len(*asked) != 1 || (*asked)[0] != (prAsk{Branch: "feature"}) {
		t.Errorf("asked = %v, want feature by name with no PR number", *asked)
	}
}

// A recorded PR is asked for by number, and counts even when its head name
// no longer matches the branch.
func TestCleanMergedBranches_RecordedPRIsLookedUpByNumber(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	recordPR(t, c, "feature", store.BranchPR{Number: 7, State: "OPEN"})
	asked := stubLookup(t, map[string]prAnswer{
		"feature": {Recorded: &forgePR{Number: 7, State: "MERGED", HeadRefName: "renamed-on-github", HeadOID: tipOf(t, c, "feature")}},
	})

	cleaned, _ := clean(t, c, trunk, false)

	wantCleaned(t, c, cleaned, "PR #7 merged")
	if len(*asked) != 1 || (*asked)[0] != (prAsk{Branch: "feature", Number: 7}) {
		t.Errorf("asked = %v, want feature with PR number 7", *asked)
	}
}

// One answer carries the old merged PR and the new open one for the same
// name. The open PR means the branch is live.
func TestCleanMergedBranches_Lookup_MergedOldPRAndOpenNewPR_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	tip := tipOf(t, c, "feature")
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{
			{Number: 9, State: "OPEN", HeadRefName: "feature", HeadOID: tip},
			{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tip},
		}},
	})

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if !strings.Contains(out, "#7") || !strings.Contains(out, "#9") {
		t.Errorf("expected the report to name both PRs, got %q", out)
	}
}

// An open PR withdraws the branch from every test, including plain ancestry.
func TestCleanMergedBranches_Lookup_OpenPRKeepsBranchContainedInTrunk(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	if _, err := c.Git.RunGitCapture("merge", "--ff-only", "feature"); err != nil {
		t.Fatalf("fast-forward trunk to feature: %v", err)
	}
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 9, State: "OPEN", HeadRefName: "feature"}}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)
}

// A name with more PRs than the lookup read may hide an open one. Unknown
// counts as open.
func TestCleanMergedBranches_Lookup_TruncatedAnswer_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubLookup(t, map[string]prAnswer{
		"feature": {
			ByName:    []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}},
			Truncated: true,
		},
	})

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if !strings.Contains(out, "did not say whether") {
		t.Errorf("expected a note that the open state is unknown, got %q", out)
	}
}

// A fork can use the same branch name. Its PR merging is not this branch
// landing.
func TestCleanMergedBranches_ForkPRWithSameHeadName_IsNotCounted(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature"), CrossRepo: true}}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)
}

// Nor is a fork's open PR a reason to keep a branch whose work is provably on
// trunk: with the forge's answer about the name muddied, the local tests run.
func TestCleanMergedBranches_ForkPRWithSameHeadName_LocalProofStillCounts(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "OPEN", HeadRefName: "feature", CrossRepo: true}}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "equivalent on "+trunk)
}

// The PR stackr recorded for a branch counts wherever its head lives: in a
// fork-based workflow every PR of the user's own is cross-repository.
func TestCleanMergedBranches_RecordedPRFromAFork_IsCounted(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	recordPR(t, c, "feature", store.BranchPR{Number: 7, State: "OPEN"})
	pr := forgePR{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature"), CrossRepo: true}
	stubLookup(t, map[string]prAnswer{"feature": {Recorded: &pr, ByName: []forgePR{pr}}})

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "PR #7 merged")
}

// A merged PR proves the PR's commits landed, not the branch's. Work
// committed after the PR's last commit exists nowhere else.
func TestCleanMergedBranches_LocalTipAheadOfMergedPR_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	prHead := tipOf(t, c, "feature")
	if err := c.Git.Checkout("feature"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "later.txt", "written after the merge", "feat: one more thing")
	syncTip(t, c, "feature")
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatal(err)
	}
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: prHead}}},
	})

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if !strings.Contains(out, "Keeping feature") || !strings.Contains(out, "PR #7 merged") || !strings.Contains(out, "not in that PR") {
		t.Errorf("expected a note that feature holds commits beyond PR #7, got %q", out)
	}

	// The same holds with the operator there to ask: the branch is not even
	// offered.
	prompts := stubConfirm(t, true)
	cleaned, _ = clean(t, c, trunk, true)
	wantKept(t, c, cleaned)
	if len(*prompts) != 0 {
		t.Errorf("branch with work beyond its merged PR was offered for deletion: %q", *prompts)
	}
}

// A branch restacked since its last push has a different tip from the PR's
// head but no work beyond it: the same patches under new SHAs.
func TestCleanMergedBranches_RestackedSincePush_StillCleaned(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	prHead := tipOf(t, c, "feature")
	commitFile(t, c, "trunk.txt", "trunk moved", "chore: trunk moves on")
	if err := Restack(c, RestackOpts{Branch: "feature"}); err != nil {
		t.Fatalf("restack: %v", err)
	}
	if tipOf(t, c, "feature") == prHead {
		t.Fatal("test setup is wrong: the restack must rewrite feature's tip")
	}
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: prHead}}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "PR #7 merged")
}

// When the PR's last commit is not in the repository and cannot be fetched,
// there is nothing to compare the branch against, and it stays.
func TestCleanMergedBranches_MergedPRHeadUnavailable_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	fetched := 0
	origFetch := fetchPRHead
	fetchPRHead = func(_ *context.Context, number int) error {
		fetched = number
		return errors.New("offline")
	}
	t.Cleanup(func() { fetchPRHead = origFetch })
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: strings.Repeat("ab", 20)}}},
	})

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if fetched != 7 {
		t.Errorf("fetched PR head %d, want an attempt to fetch PR #7's", fetched)
	}
	if !strings.Contains(out, "could not be fetched") {
		t.Errorf("expected a note that the PR head could not be fetched, got %q", out)
	}
}

// Closed-without-merging PRs reach sync in the same answer as merged ones,
// but are still only acted on with the operator's consent.
func TestCleanMergedBranches_Lookup_ClosedPR_NeedsExplicitConsent(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 12, State: "CLOSED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)

	prompts := stubConfirm(t, true)
	cleaned, _ = clean(t, c, trunk, true)
	wantCleaned(t, c, cleaned, "closed without merging")
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "closed without merging") {
		t.Errorf("expected one prompt warning the PR closed unmerged, got %q", *prompts)
	}
}

// With the forge asked about every branch by name, "no merged PR" is final
// and the slow local scans are skipped.
func TestCleanMergedBranches_Lookup_NoPR_SkipsLocalFallbacks(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk) // the local tests WOULD call this landed
	stubLookup(t, map[string]prAnswer{"feature": {}})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)
}

// stubFallback makes the batched lookup fail and answers the capped recent
// merged list with the given rows.
func stubFallback(t *testing.T, mergedRows []forgePR) {
	t.Helper()
	stubForge(t, nil, nil)
	recentPRs = func(_, state string) ([]forgePR, bool) {
		if state != "merged" {
			return nil, true
		}
		return mergedRows, true
	}
}

func unrelatedMergedRows(n int) []forgePR {
	rows := make([]forgePR, n)
	for i := range rows {
		rows[i] = forgePR{Number: 1000 + i, State: "MERGED", HeadRefName: fmt.Sprintf("someone-else-%d", i)}
	}
	return rows
}

// The batched lookup failing must not stop sync from working: the capped
// recent list takes over, and what it reports as merged is acted on.
func TestCleanMergedBranches_LookupFails_FallbackTakesOver(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubFallback(t, []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}})

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "PR #7 merged")
}

// A recent list cut off at its cap knows nothing of a PR that merged before
// its last row. A branch absent from it is unknown, not unmerged, so the
// local tests must run — this is the branch that used to stay tracked
// forever.
func TestCleanMergedBranches_Fallback_FullWindow_AbsentBranchGetsLocalTests(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubFallback(t, unrelatedMergedRows(recentPRLimit))

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "equivalent on "+trunk)
}

// A recent list shorter than its cap is the whole list: absence from it is an
// answer, and the local scans stay skipped.
func TestCleanMergedBranches_Fallback_ShortWindow_AbsentBranchIsNotMerged(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubFallback(t, unrelatedMergedRows(3))

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)
}

// The fallback's rows carry the same fork flag and are held to the same rule.
func TestCleanMergedBranches_Fallback_ForkPRWithSameHeadName_IsNotCounted(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubFallback(t, []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature"), CrossRepo: true}})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)
}

// With no forge at all, the local tests are all there is — unchanged.
func TestCleanMergedBranches_NoForge_LocalTestsRun(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubForge(t, nil, nil)
	recentPRs = func(string, string) ([]forgePR, bool) { return nil, false }

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "equivalent on "+trunk)
}

// The lookup that decides cleanup also corrects the cached PR state, so
// `sr log` stops showing a merged PR as an open draft.
func TestCleanMergedBranches_RefreshesCachedPRState(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	recordPR(t, c, "feature", store.BranchPR{Number: 7, State: "OPEN", Draft: true, Title: "keep me", StackNumber: 3})
	tip := tipOf(t, c, "feature")
	stubLookup(t, map[string]prAnswer{
		"feature": {
			Recorded: &forgePR{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tip},
			// A different PR under the same name must not be mistaken for
			// the recorded one. It also keeps the branch, so the record is
			// still there to inspect.
			ByName: []forgePR{{Number: 9, State: "OPEN", HeadRefName: "feature", HeadOID: tip}},
		},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantKept(t, c, cleaned)

	info, err := c.Store.ReadPRInfo()
	if err != nil {
		t.Fatalf("read pr info: %v", err)
	}
	got := info.Branches["feature"]
	if got == nil || got.Number != 7 || got.State != "MERGED" || got.Draft {
		t.Fatalf("recorded PR = %+v, want #7 MERGED and not a draft", got)
	}
	if got.Title != "keep me" || got.StackNumber != 3 {
		t.Errorf("refresh disturbed fields it does not own: %+v", got)
	}
}

func TestPRLookupQuery(t *testing.T) {
	q := prLookupQuery([]prAsk{{Branch: "feat/a", Number: 12}, {Branch: `we"ird`}})

	for _, want := range []string{
		"n0:pullRequest(number:12)",
		`h0:pullRequests(headRefName:"feat/a",states:[OPEN,MERGED,CLOSED]`,
		`h1:pullRequests(headRefName:"we\"ird"`,
		"isCrossRepository",
		"headRefOid",
	} {
		if !strings.Contains(q, want) {
			t.Errorf("query is missing %q:\n%s", want, q)
		}
	}
	if strings.Contains(q, "n1:") {
		t.Errorf("query asks for a PR by number for a branch with none recorded:\n%s", q)
	}
}

func TestParsePRLookup(t *testing.T) {
	chunk := []prAsk{{Branch: "a", Number: 12}, {Branch: "b", Number: 99999}, {Branch: "c"}}
	body := `{"data":{"repository":{
		"n0":{"number":12,"state":"MERGED","isDraft":false,"headRefName":"a","headRefOid":"abc","isCrossRepository":false},
		"h0":{"totalCount":1,"nodes":[{"number":12,"state":"MERGED","isDraft":false,"headRefName":"a","headRefOid":"abc","isCrossRepository":false}]},
		"n1":null,
		"h1":{"totalCount":0,"nodes":[]},
		"h2":{"totalCount":30,"nodes":[{"number":5,"state":"OPEN","isDraft":true,"headRefName":"c","headRefOid":"def","isCrossRepository":true}]}
	}},"errors":[{"type":"NOT_FOUND","path":["repository","n1"],"message":"Could not resolve to a PullRequest with the number of 99999."}]}`

	got, err := parsePRLookup(chunk, []byte(body))
	if err != nil {
		t.Fatalf("parsePRLookup: %v", err)
	}
	if a := got["a"]; a.Recorded == nil || a.Recorded.Number != 12 || a.Recorded.State != "MERGED" || a.Recorded.HeadOID != "abc" || len(a.ByName) != 1 || a.Truncated {
		t.Errorf("a = %+v", a)
	}
	if b, ok := got["b"]; !ok || b.Recorded != nil || len(b.ByName) != 0 || b.Truncated {
		t.Errorf("b = %+v (present %v), want an empty answer: a recorded number that names no PR is not a failure", b, ok)
	}
	if c := got["c"]; len(c.ByName) != 1 || !c.ByName[0].CrossRepo || !c.ByName[0].Draft || !c.Truncated {
		t.Errorf("c = %+v, want one fork PR and Truncated", c)
	}
}

// Anything but a missing recorded PR means the answer cannot be trusted as
// complete, and the lookup must fail so the fallback takes over.
func TestParsePRLookup_Failures(t *testing.T) {
	chunk := []prAsk{{Branch: "a", Number: 12}}
	cases := map[string]string{
		"rate limited":        `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`,
		"no repository":       `{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository"}]}`,
		"by-name field error": `{"data":{"repository":{"n0":null,"h0":null}},"errors":[{"type":"NOT_FOUND","path":["repository","h0"],"message":"boom"}]}`,
		"by-name missing":     `{"data":{"repository":{"n0":null}}}`,
		"not json":            `HTTP 502`,
	}
	for name, body := range cases {
		if got, err := parsePRLookup(chunk, []byte(body)); err == nil {
			t.Errorf("%s: parsePRLookup = %+v, want an error", name, got)
		}
	}
}

// gh exits non-zero when a response carries errors beside its data. A stale
// recorded number must not turn the whole lookup into a failure.
func TestGHLookupPRs_PartialNotFoundIsAnAnswer(t *testing.T) {
	stubGHScript(t, `cat <<'JSON'
{"data":{"repository":{"n0":null,"h0":{"totalCount":1,"nodes":[{"number":8,"state":"MERGED","isDraft":false,"headRefName":"a","headRefOid":"abc","isCrossRepository":false}]}}},"errors":[{"type":"NOT_FOUND","path":["repository","n0"],"message":"Could not resolve to a PullRequest with the number of 7."}]}
JSON
echo 'gh: Could not resolve to a PullRequest with the number of 7.' >&2
exit 1
`)

	got, err := ghLookupPRs(t.TempDir(), []prAsk{{Branch: "a", Number: 7}})
	if err != nil {
		t.Fatalf("ghLookupPRs: %v", err)
	}
	if a := got["a"]; a.Recorded != nil || len(a.ByName) != 1 || a.ByName[0].Number != 8 {
		t.Errorf("a = %+v, want no recorded PR and PR #8 by name", a)
	}
}

func TestGHLookupPRs_FailureIsAnError(t *testing.T) {
	stubGHScript(t, `echo 'HTTP 401: Bad credentials (https://api.github.com/graphql)' >&2
exit 1
`)
	if got, err := ghLookupPRs(t.TempDir(), []prAsk{{Branch: "a"}}); err == nil {
		t.Fatalf("ghLookupPRs = %+v, want an error", got)
	}
}

// More branches than fit one request are asked about in several, and every
// one of them is answered.
func TestGHLookupPRs_ChunksLargeBranchSets(t *testing.T) {
	calls := t.TempDir() + "/calls"
	// Answers every by-name alias a chunk can hold with an empty list.
	var fields []string
	for i := 0; i < prLookupChunk; i++ {
		fields = append(fields, fmt.Sprintf(`"h%d":{"totalCount":0,"nodes":[]}`, i))
	}
	stubGHScript(t, fmt.Sprintf("echo x >> %q\ncat <<'JSON'\n{\"data\":{\"repository\":{%s}}}\nJSON\n", calls, strings.Join(fields, ",")))

	var asks []prAsk
	for i := 0; i < prLookupChunk*2+3; i++ {
		asks = append(asks, prAsk{Branch: fmt.Sprintf("b%d", i)})
	}
	got, err := ghLookupPRs(t.TempDir(), asks)
	if err != nil {
		t.Fatalf("ghLookupPRs: %v", err)
	}
	if len(got) != len(asks) {
		t.Errorf("answered %d branches, want %d", len(got), len(asks))
	}
	data, _ := os.ReadFile(calls)
	if n := strings.Count(string(data), "x"); n != 3 {
		t.Errorf("gh ran %d times, want 3 requests for %d branches", n, len(asks))
	}
}

// With the recent list cut off, the local tests run for a branch absent from
// it — and the fallback never asked whether that branch has an open PR,
// because it had no finished one. It must ask before deleting on local proof.
func TestCleanMergedBranches_Fallback_FullWindow_OpenPRKeepsLocallyLandedBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubFallback(t, unrelatedMergedRows(recentPRLimit))
	openPRForHead = func(_, head string) (int, bool) { return map[string]int{"feature": 9}[head], true }

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if !strings.Contains(out, "Keeping feature") || !strings.Contains(out, "#9") {
		t.Errorf("expected a note naming the open PR, got %q", out)
	}
}

// And not knowing is still not permission.
func TestCleanMergedBranches_Fallback_FullWindow_OpenCheckFails_KeepsBranch(t *testing.T) {
	c, trunk := newBaseRepo(t)
	squashMergeFeatureLocally(t, c, trunk)
	stubFallback(t, unrelatedMergedRows(recentPRLimit))
	openPRForHead = func(string, string) (int, bool) { return 0, false }

	cleaned, out := clean(t, c, trunk, false)

	wantKept(t, c, cleaned)
	if !strings.Contains(out, "did not say whether") {
		t.Errorf("expected a note that the open state is unknown, got %q", out)
	}
}

// The verdict and the operator's consent are about the branch as it stood. A
// commit that lands on it while the prompt is up — from another worktree —
// was never judged, so the branch must survive.
func TestCleanMergedBranches_BranchMovesDuringPrompt_IsNotDeleted(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	stubLookup(t, map[string]prAnswer{
		"feature": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}}},
	})
	orig := confirmDelete
	confirmDelete = func(string) (bool, error) {
		newTip, err := c.Git.RunGitCapture("commit-tree", "-p", "feature", "-m", "landed during the prompt", "feature^{tree}")
		if err != nil {
			t.Fatalf("commit-tree: %v", err)
		}
		if _, err := c.Git.RunGitCapture("update-ref", "refs/heads/feature", newTip); err != nil {
			t.Fatalf("update-ref: %v", err)
		}
		return true, nil
	}
	t.Cleanup(func() { confirmDelete = orig })

	cleaned, out := clean(t, c, trunk, true)

	wantKept(t, c, cleaned)
	if got, _ := c.Git.RunGitCapture("log", "-1", "--format=%s", "feature"); got != "landed during the prompt" {
		t.Errorf("feature tip subject = %q, want the commit that landed during the prompt", got)
	}
	if !strings.Contains(out, "changed while sync was deciding") {
		t.Errorf("expected a note that the branch changed, got %q", out)
	}
}

// A closed PR recorded for a name says nothing about a branch recreated under
// that name with different work. Offering to delete it would cite a PR that
// never held these commits.
func TestCleanMergedBranches_ClosedPRForRecreatedBranch_IsNotOffered(t *testing.T) {
	c, trunk := newBaseRepo(t)
	// What the old, closed PR held: a commit that is not part of feature.
	if _, err := c.Git.RunGitCapture("checkout", "-b", "old-incarnation"); err != nil {
		t.Fatal(err)
	}
	commitFile(t, c, "old.txt", "the old attempt", "feat: old attempt")
	oldHead := tipOf(t, c, "old-incarnation")
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatal(err)
	}
	unlandedFeature(t, c, trunk)
	recordPR(t, c, "feature", store.BranchPR{Number: 12, State: "OPEN"})
	stubLookup(t, map[string]prAnswer{
		"feature": {Recorded: &forgePR{Number: 12, State: "CLOSED", HeadRefName: "feature", HeadOID: oldHead}},
	})
	prompts := stubConfirm(t, true)

	cleaned, _ := clean(t, c, trunk, true)

	wantKept(t, c, cleaned)
	if len(*prompts) != 0 {
		t.Errorf("recreated branch was offered for deletion on its old PR's word: %q", *prompts)
	}
}

// A deleted branch's PR record goes with it, so a branch later created under
// the same name does not inherit a PR it never had.
func TestCleanMergedBranches_DeletedBranchLosesItsPRRecord(t *testing.T) {
	c, trunk := newBaseRepo(t)
	unlandedFeature(t, c, trunk)
	recordPR(t, c, "feature", store.BranchPR{Number: 7, State: "OPEN"})
	recordPR(t, c, "elsewhere", store.BranchPR{Number: 8, State: "OPEN"})
	stubLookup(t, map[string]prAnswer{
		"feature": {Recorded: &forgePR{Number: 7, State: "MERGED", HeadRefName: "feature", HeadOID: tipOf(t, c, "feature")}},
	})

	cleaned, _ := clean(t, c, trunk, false)
	wantCleaned(t, c, cleaned, "PR #7 merged")

	info, err := c.Store.ReadPRInfo()
	if err != nil {
		t.Fatalf("read pr info: %v", err)
	}
	if info.Branches["feature"] != nil {
		t.Errorf("deleted branch kept its PR record: %+v", info.Branches["feature"])
	}
	if info.Branches["elsewhere"] == nil {
		t.Error("another branch's PR record was removed")
	}
}

// While sync waits at a prompt, a deleted branch's name can be reused in
// another worktree and submitted. The record that submit wrote belongs to the
// new branch: only the deleted branch's own record may be dropped.
func TestDropPRRecords_OnlyDropsTheRecordTheDeletedBranchHad(t *testing.T) {
	latest := &store.PRInfo{Branches: map[string]*store.BranchPR{
		"same":     {Number: 7},  // still the deleted branch's PR
		"reused":   {Number: 12}, // name reused; a new PR took the record over
		"appeared": {Number: 13}, // the deleted branch never had a record
		"other":    {Number: 3},  // not a branch sync deleted
	}}
	cleaned := []cleanedBranch{
		{Name: "same", recordedPR: 7},
		{Name: "reused", recordedPR: 8},
		{Name: "appeared"},
		{Name: "gone", recordedPR: 9}, // its record is already gone
	}

	if !dropPRRecords(latest, cleaned) {
		t.Fatal("dropPRRecords reported no change, want the stale record dropped")
	}
	if _, ok := latest.Branches["same"]; ok {
		t.Error("the deleted branch's own record was kept")
	}
	for name, number := range map[string]int{"reused": 12, "appeared": 13, "other": 3} {
		if pr := latest.Branches[name]; pr == nil || pr.Number != number {
			t.Errorf("record for %s = %v, want PR #%d kept", name, pr, number)
		}
	}
	if dropPRRecords(latest, cleaned) {
		t.Error("a second pass reported a change with nothing left to drop")
	}
}

// twoMergedBranches builds "alpha" and "beta", each holding one unlanded
// commit and each with a merged PR that ends on its tip.
func twoMergedBranches(t *testing.T, c *context.Context, trunk string) {
	t.Helper()
	answers := map[string]prAnswer{}
	for i, name := range []string{"alpha", "beta"} {
		if err := Create(c, CreateOpts{Name: name}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		commitFile(t, c, name+".txt", name, "feat: "+name)
		syncTip(t, c, name)
		answers[name] = prAnswer{ByName: []forgePR{{Number: 7 + i, State: "MERGED", HeadRefName: name, HeadOID: tipOf(t, c, name)}}}
		if err := c.Git.Checkout(trunk); err != nil {
			t.Fatalf("checkout trunk: %v", err)
		}
	}
	stubLookup(t, answers)
}

// answerDeletes answers sync's deletion prompts in order.
func answerDeletes(t *testing.T, answers ...func() (bool, error)) *int {
	t.Helper()
	asked := 0
	orig := confirmDelete
	confirmDelete = func(string) (bool, error) {
		if asked >= len(answers) {
			t.Fatalf("prompted %d times, expected at most %d", asked+1, len(answers))
		}
		asked++
		return answers[asked-1]()
	}
	t.Cleanup(func() { confirmDelete = orig })
	return &asked
}

func yes() (bool, error)   { return true, nil }
func no() (bool, error)    { return false, nil }
func ctrlC() (bool, error) { return false, ui.ErrInterrupted }

// Ctrl-C is not "no to this one": it stops the cleanup, and that includes the
// branches already answered "yes" to. Nothing may have been deleted.
func TestCleanMergedBranches_CtrlCAtPrompt_CancelsWithNothingDeleted(t *testing.T) {
	c, trunk := newBaseRepo(t)
	twoMergedBranches(t, c, trunk)
	asked := answerDeletes(t, yes, ctrlC)

	g, _ := c.Store.ReadGraph()
	cleaned, err := cleanMergedBranches(c, g, trunk, true)

	if !errors.Is(err, ErrSyncCancelled) {
		t.Fatalf("err = %v, want ErrSyncCancelled", err)
	}
	if len(cleaned) != 0 {
		t.Errorf("cleaned = %v, want nothing", cleaned)
	}
	if *asked != 2 {
		t.Errorf("prompted %d times, want 2", *asked)
	}
	for _, name := range []string{"alpha", "beta"} {
		if exists, _ := c.Git.BranchExists(name); !exists {
			t.Errorf("%s was deleted although the cleanup was cancelled", name)
		}
		if !g.Has(name) {
			t.Errorf("%s was dropped from the graph although the cleanup was cancelled", name)
		}
	}
}

// Declining one branch still moves on to the next.
func TestCleanMergedBranches_NoAtPrompt_DeclinesThatBranchOnly(t *testing.T) {
	c, trunk := newBaseRepo(t)
	twoMergedBranches(t, c, trunk)
	answerDeletes(t, no, yes)

	g, _ := c.Store.ReadGraph()
	cleaned, err := cleanMergedBranches(c, g, trunk, true)

	if err != nil {
		t.Fatalf("cleanMergedBranches: %v", err)
	}
	if len(cleaned) != 1 || cleaned[0].Name != "beta" {
		t.Fatalf("cleaned = %v, want [beta]", cleaned)
	}
	if exists, _ := c.Git.BranchExists("alpha"); !exists {
		t.Error("alpha was deleted although it was declined")
	}
}

// Every branch is judged before any is deleted, so a child is judged while
// its merged parent is still there. Once the parent goes, the child stands on
// trunk and may turn out to hold nothing of its own — a branch sync never
// deletes. That has to be asked again at the moment of deletion.
func TestCleanMergedBranches_ChildLeftEmptyByItsParentsDeletion_IsKept(t *testing.T) {
	c, trunk := newBaseRepo(t)
	if err := Create(c, CreateOpts{Name: "alpha"}); err != nil {
		t.Fatalf("create alpha: %v", err)
	}
	commitFile(t, c, "alpha.txt", "alpha", "feat: alpha")
	syncTip(t, c, "alpha")
	if err := Create(c, CreateOpts{Name: "beta"}); err != nil {
		t.Fatalf("create beta: %v", err)
	}
	// alpha lands on trunk as a squash, and beta is brought up to it.
	if err := c.Git.Checkout(trunk); err != nil {
		t.Fatalf("checkout trunk: %v", err)
	}
	commitFile(t, c, "alpha.txt", "alpha", "feat: alpha (#7)")
	if _, err := c.Git.RunGitCapture("branch", "-f", "beta", trunk); err != nil {
		t.Fatalf("move beta: %v", err)
	}
	syncTip(t, c, "beta")
	stubLookup(t, map[string]prAnswer{
		"alpha": {ByName: []forgePR{{Number: 7, State: "MERGED", HeadRefName: "alpha", HeadOID: tipOf(t, c, "alpha")}}},
		"beta":  {},
	})

	cleaned, out := clean(t, c, trunk, false)

	if len(cleaned) != 1 || cleaned[0].Name != "alpha" {
		t.Fatalf("cleaned = %v, want only alpha\n%s", cleaned, out)
	}
	if exists, _ := c.Git.BranchExists("beta"); !exists {
		t.Error("beta was deleted although it holds no commits of its own")
	}
	if !lastCleanGraph.Has("beta") {
		t.Error("beta was dropped from the graph")
	}
}
