package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
)

// The forge calls sync makes. Variables so tests can answer without a GitHub
// remote.
var (
	// lookupPRs asks about exactly the tracked branches; recentPRs is the
	// capped list sync falls back to when that fails, and openPRForHead the
	// per-branch question the fallback needs on top of it.
	lookupPRs     = ghLookupPRs
	recentPRs     = ghRecentPRs
	openPRForHead = ghOpenPRForHead

	// fetchPRHead brings a PR's head commit into the local repository.
	fetchPRHead = gitFetchPRHead
)

// forgeView is what GitHub said about the tracked branches' pull requests.
//
// A PR is a claim about a head NAME, and a name outlives the PR, so each
// branch can have one of each kind at once: reordering a GitHub stack closes
// a branch's PR as merged while the branch carries on under a new, open one.
type forgeView struct {
	// answered is false when GitHub said nothing at all — gh missing,
	// offline, errored — and the local tests are all there is.
	answered bool
	// windowFull is set when the view was built from the capped recent list
	// and that list was cut off at its cap, so a PR finished longer ago than
	// its last row is simply not in it.
	windowFull bool

	// fallback is set when the view came from the capped recent list, which
	// says nothing about open PRs: those are asked about per branch, and only
	// for the branches in openAsked so far. dir is where to ask.
	fallback  bool
	dir       string
	openAsked map[string]bool

	open   map[string]*forgePR
	merged map[string]*forgePR
	closed map[string]*forgePR // closed without merging

	// openUnknown marks branches GitHub did not give a full answer about, so
	// whether one has an open PR is not known. Unknown counts as open.
	openUnknown map[string]bool
	// foreign marks branches whose name also heads a PR from another
	// repository. That PR is not counted, but it does mean GitHub's silence
	// about the branch is not proof that nothing merged.
	foreign map[string]bool

	// recorded holds, per branch, the PR that pr_info.json records for it,
	// as GitHub now describes it.
	recorded map[string]*forgePR
}

func newForgeView() *forgeView {
	return &forgeView{
		open:        map[string]*forgePR{},
		merged:      map[string]*forgePR{},
		closed:      map[string]*forgePR{},
		openUnknown: map[string]bool{},
		foreign:     map[string]bool{},
		recorded:    map[string]*forgePR{},
		openAsked:   map[string]bool{},
	}
}

// knowsNotMerged reports whether a branch having no merged PR in the view is
// proof that no PR for it merged. Only then may the local patch-equivalence
// tests be skipped for it.
func (v *forgeView) knowsNotMerged(name string) bool {
	return v.answered && !v.windowFull && !v.openUnknown[name] && !v.foreign[name]
}

// askOpen makes sure the view knows whether the branch has an open PR. The
// batched lookup always does. The fallback only asked about branches with a
// finished PR, so a branch that the local tests are about to nominate — which
// they can, once a cut-off list stops vouching for "not merged" — is asked
// about here, before anything is deleted on their word.
func (v *forgeView) askOpen(name string) {
	if !v.fallback || v.openAsked[name] {
		return
	}
	v.openAsked[name] = true
	number, answered := openPRForHead(v.dir, name)
	switch {
	case !answered:
		v.openUnknown[name] = true
	case number != 0:
		v.add(name, forgePR{Number: number, State: "OPEN", HeadRefName: name})
	}
}

// add files pr under the branch. Within one state the highest-numbered PR —
// the newest — is the relevant claim.
func (v *forgeView) add(branch string, pr forgePR) {
	var into map[string]*forgePR
	switch pr.State {
	case "OPEN":
		into = v.open
	case "MERGED":
		into = v.merged
	case "CLOSED":
		into = v.closed
	default:
		return
	}
	if have := into[branch]; have == nil || pr.Number > have.Number {
		p := pr
		into[branch] = &p
	}
}

// surveyForge asks GitHub about every tracked branch's pull requests.
//
// A PR counts for a branch when it is the one pr_info.json records for it, or
// when its head ref has the branch's name AND lives in this repository. A
// fork is free to use the same branch name; its PR merging says nothing about
// the branch here.
//
// The primary source is lookupPRs: exactly the tracked branches, however long
// ago their PRs finished. If that fails the capped recent list stands in, and
// the view records how much less it knows (windowFull). wantClosed says
// whether the caller will act on closed-without-merging PRs; the fallback
// only pays for that list when it will.
func surveyForge(c *context.Context, g *graph.Graph, prInfo *store.PRInfo, wantClosed bool) *forgeView {
	v := newForgeView()

	var asks []prAsk
	for name, b := range g.Branches {
		if b.IsTrunk {
			continue
		}
		ask := prAsk{Branch: name}
		if prInfo != nil {
			if pr := prInfo.Branches[name]; pr != nil {
				ask.Number = pr.Number
			}
		}
		asks = append(asks, ask)
	}
	if len(asks) == 0 {
		return v
	}
	sort.Slice(asks, func(i, j int) bool { return asks[i].Branch < asks[j].Branch })

	if answers, err := lookupPRs(c.Git.Dir, asks); err == nil {
		v.answered = true
		for _, ask := range asks {
			ans, ok := answers[ask.Branch]
			if !ok {
				// Asked and not answered: nothing is known about this one.
				v.openUnknown[ask.Branch] = true
				continue
			}
			if ans.Truncated {
				v.openUnknown[ask.Branch] = true
			}
			if ans.Recorded != nil {
				v.recorded[ask.Branch] = ans.Recorded
				v.add(ask.Branch, *ans.Recorded)
			}
			for _, pr := range ans.ByName {
				if pr.Number == ask.Number {
					continue // the recorded PR, already counted
				}
				if pr.CrossRepo {
					v.foreign[ask.Branch] = true
					continue
				}
				v.add(ask.Branch, pr)
			}
		}
		return v
	}

	// Fallback: the capped, repository-wide recent lists.
	mergedRows, ok := recentPRs(c.Git.Dir, "merged")
	if !ok {
		return v
	}
	v.answered = true
	v.fallback = true
	v.dir = c.Git.Dir
	v.windowFull = len(mergedRows) >= recentPRLimit

	byNumber := map[int]string{}
	tracked := map[string]bool{}
	for _, ask := range asks {
		tracked[ask.Branch] = true
		if ask.Number > 0 {
			byNumber[ask.Number] = ask.Branch
		}
	}
	file := func(pr forgePR) {
		if branch, ok := byNumber[pr.Number]; ok {
			p := pr
			v.recorded[branch] = &p
			v.add(branch, pr)
			return
		}
		if !tracked[pr.HeadRefName] {
			return
		}
		if pr.CrossRepo {
			v.foreign[pr.HeadRefName] = true
			return
		}
		v.add(pr.HeadRefName, pr)
	}
	for _, pr := range mergedRows {
		if pr.State == "MERGED" {
			file(pr)
		}
	}
	if wantClosed {
		closedRows, _ := recentPRs(c.Git.Dir, "closed")
		for _, pr := range closedRows {
			if pr.State == "CLOSED" {
				file(pr)
			}
		}
	}

	// The recent lists say nothing about open PRs, so every branch with a
	// finished one is asked about individually.
	for _, ask := range asks {
		if v.merged[ask.Branch] != nil || v.closed[ask.Branch] != nil {
			v.askOpen(ask.Branch)
		}
	}
	return v
}

// refreshPRStates brings the state cached in prInfo up to date with what the
// forge reported, and reports whether anything changed. Only a branch's
// recorded PR is touched — matched by number against the prInfo it is handed,
// so a different PR that merely shares the head name never overwrites the
// record, and neither does an answer about a number the record has since
// moved on from.
func refreshPRStates(prInfo *store.PRInfo, v *forgeView) bool {
	if prInfo == nil {
		return false
	}
	changed := false
	for name, pr := range v.recorded {
		entry := prInfo.Branches[name]
		if entry == nil || entry.Number != pr.Number {
			continue
		}
		if !strings.EqualFold(entry.State, pr.State) {
			entry.State = pr.State
			changed = true
		}
		if entry.Draft != pr.Draft {
			entry.Draft = pr.Draft
			changed = true
		}
	}
	return changed
}

// workBeyondPR checks that a finished PR accounts for everything on the local
// branch. It returns "" when it does, and otherwise the reason it does not,
// worded to follow "Keeping <branch>: ". did says how the PR finished
// ("merged", "was closed").
//
// A merged PR proves that the PR's commits landed — not that the branch's
// did. The two differ when work was committed locally after the last push,
// and when the name was reused for a new branch after an older PR under the
// same name finished. Deleting on the PR's word alone would discard that
// work; offering to delete it would cite a PR that never held it.
//
// A local tip that was merely restacked is not "work beyond the PR": its
// commits have different SHAs but the same patches, so the comparison is by
// patch equivalence over the branch's own commits.
func workBeyondPR(c *context.Context, name string, b *graph.BranchState, trunk string, pr *forgePR, did string) string {
	tip, err := c.Git.RevParse(name)
	if err != nil {
		return fmt.Sprintf("PR #%d %s, but the branch's tip could not be read to compare against it", pr.Number, did)
	}
	if pr.HeadOID == "" {
		return fmt.Sprintf("PR #%d %s, but GitHub did not say which commit it ended on, so the branch cannot be compared against it", pr.Number, did)
	}
	if tip == pr.HeadOID {
		return ""
	}
	if !c.Git.ObjectExists(pr.HeadOID) {
		_ = fetchPRHead(c, pr.Number)
		if !c.Git.ObjectExists(pr.HeadOID) {
			return fmt.Sprintf("PR #%d %s, but its last commit (%.7s) is not in this repository and could not be fetched, so the branch cannot be compared against it", pr.Number, did, pr.HeadOID)
		}
	}
	if behind, err := c.Git.IsAncestor(tip, pr.HeadOID); err == nil && behind {
		return ""
	}
	beyond := fmt.Sprintf("PR #%d %s, but the branch has commits that are not in that PR (which ended on %.7s)", pr.Number, did, pr.HeadOID)
	base, err := resolveBase(c, name, b, b.ParentBranchName == trunk)
	if err != nil {
		return beyond
	}
	if has, err := c.Git.HasCommitsSince(base.SHA, name); err == nil && !has {
		return "" // nothing of its own to lose; branchHasLanded's empty-branch guard decides
	}
	// AllCommitsUpstream also refuses a range holding a merge commit the PR
	// lacks: patch IDs cannot vouch for what a merge itself changed.
	if covered, err := c.Git.AllCommitsUpstream(pr.HeadOID, name, base.SHA); err == nil && covered {
		return ""
	}
	return beyond
}

// gitFetchPRHead fetches a PR's head commit from the remote. GitHub keeps it
// reachable as refs/pull/<n>/head after the head branch itself is deleted.
func gitFetchPRHead(c *context.Context, number int) error {
	cfg, err := c.Store.ReadConfig()
	if err != nil {
		return err
	}
	_, _, err = c.Git.RunGitCaptureAll("fetch", "--quiet", "--no-tags", cfg.Remote, fmt.Sprintf("refs/pull/%d/head", number))
	return err
}
