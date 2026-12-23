package engine

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	gitpkg "github.com/amustafa/stackr/internal/git"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
	"github.com/amustafa/stackr/internal/ui"
)

// confirmUpdate asks the operator to approve bringing remote commits into one
// branch. A variable so tests can answer without a terminal.
var confirmUpdate = ui.Confirm

// stackOf lists the non-trunk branches of name's stack, parents first: its
// lineage down to trunk, then everything stacked on it.
func stackOf(g *graph.Graph, name string) []string {
	var out []string
	ds := g.Downstack(name)
	for i := len(ds) - 1; i >= 0; i-- {
		if !g.IsTrunk(ds[i]) {
			out = append(out, ds[i])
		}
	}
	return append(out, g.UpstackTopo(name)...)
}

// stackTops lists the branches of scope that are still tracked and have no
// tracked child in scope, in name order.
func stackTops(g *graph.Graph, scope map[string]bool) []string {
	var tops []string
	for name := range scope {
		if !g.Has(name) {
			continue
		}
		top := true
		for _, child := range g.ChildrenOf(name) {
			if scope[child] && g.Has(child) {
				top = false
			}
		}
		if top {
			tops = append(tops, name)
		}
	}
	sort.Strings(tops)
	return tops
}

// remoteNews is what a remote branch holds that its local branch lacks, in a
// shape sync can bring down without a judgement call.
type remoteNews struct {
	commits []string
	// fastForward is true when local is simply behind: the remote tip becomes
	// the local tip. Otherwise the commits are replayed on top of local.
	fastForward bool
	// localSHA and remoteSHA are the two tips that were inspected. Bringing
	// remoteSHA into the branch as it stood at localSHA is what gets approved,
	// and it is the only thing applied.
	localSHA  string
	remoteSHA string
}

// findRemoteNews reports the commits others added to remote/branch. unsettled
// is a reason when the remote differs in a way only the operator can settle —
// somebody rewrote it — which sync reports and leaves alone.
func findRemoteNews(c *context.Context, remote, branch string) (news *remoteNews, unsettled string, err error) {
	news, unsettled, _, err = inspectRemote(c, remote, branch)
	return news, unsettled, err
}

// inspectRemote is findRemoteNews that also hands back the classification it
// was read from, for the caller that goes on to ask about an unsettled remote.
func inspectRemote(c *context.Context, remote, branch string) (news *remoteNews, unsettled string, class Classification, err error) {
	class, err = ClassifyBranch(c, remote, branch)
	if err != nil {
		return nil, "", class, err
	}
	if class.Disposition != DispNeedsDecision {
		return nil, "", class, nil
	}

	// A remote that no longer holds what we last left there was rewritten,
	// even when it happens to sit ahead of local. That is never ours to adopt,
	// and neither is one we cannot show was only added to.
	if class.RemoteRewritten || class.EvidenceUnclear {
		return nil, class.Reason, class, nil
	}

	// Everything from here works on the two commits that were inspected, never
	// on the refs: a fetch or a commit from another worktree may move either
	// while the operator is still reading the prompt.
	news = &remoteNews{localSHA: class.LocalSHA, remoteSHA: class.RemoteSHA}
	if isAncestor(c, class.LocalSHA, class.RemoteSHA) {
		news.commits, err = c.Git.RevListBetween(class.LocalSHA, class.RemoteSHA)
		if err != nil {
			return nil, "", class, err
		}
		news.fastForward = true
		return news, "", class, nil
	}
	if why := cannotReplay(c, class); why != "" {
		return nil, why, class, nil
	}
	news.commits = class.RemoteOnly
	return news, "", class, nil
}

// cannotReplay says why sync cannot replay a diverged remote's additions onto
// the local branch, or "" when it can. `sr submit` uses the same answer to
// decide whether sending the operator to `sr sync --update` would help.
func cannotReplay(c *context.Context, class Classification) string {
	if !class.RemoteAdded || len(class.RemoteOnly) == 0 || len(class.RemoteOnly) > maxUnmatchedCommits {
		return class.Reason
	}
	// A merge commit cannot be replayed as one commit, and replaying what it
	// merged commit by commit would bring the same changes in twice.
	for _, sha := range class.RemoteOnly {
		merge, err := c.Git.IsMergeCommit(sha)
		if err != nil {
			return fmt.Sprintf("%s, and one of them (%s) could not be inspected", class.Reason, abbrev(sha))
		}
		if merge {
			return fmt.Sprintf("%s, one of them a merge (%s), which cannot be replayed onto your branch",
				class.Reason, abbrev(sha))
		}
	}
	return ""
}

// updateFromRemote offers to bring down commits that others pushed onto our
// branches, parents first.
//
// Asking mirrors the deletion prompts: an operator is asked per branch, update
// set brings everything down unasked, and an unattended sync without it only
// reports. Nothing here pushes. A branch whose remote was rewritten is never
// touched unasked: that is a decision, put to an operator who is there to
// make it and otherwise left for `sr submit`.
func updateFromRemote(c *context.Context, g *graph.Graph, cfg *store.Config, only map[string]bool, update bool) error {
	for _, name := range g.UpstackTopo(g.TrunkName()) {
		b := g.Branches[name]
		if b == nil || b.IsTrunk || (only != nil && !only[name]) {
			continue
		}
		// A tracked branch can have no local ref: deleted with raw git, or
		// tracked from a clone that never checked it out. There is nothing
		// here to bring commits into, and it must not stop the sync.
		if exists, _ := c.Git.BranchExists(name); !exists {
			continue
		}
		if exists, _ := c.Git.RemoteBranchExists(cfg.Remote, name); !exists {
			continue
		}

		news, unsettled, class, err := inspectRemote(c, cfg.Remote, name)
		if err != nil {
			return err
		}
		// A frozen branch is not moved by a sweep; say what was passed over.
		if b.Frozen {
			if !c.Quiet && (news != nil || unsettled != "") {
				fmt.Printf("%s: frozen — its remote has changed, left as it is\n", name)
			}
			continue
		}
		if unsettled != "" {
			// Say what the difference amounts to, not only that there is one:
			// the same commits on another base and a rewrite read alike above.
			gap, measured := measureGap(c, g.TrunkName(), cfg.Remote, class)
			if measured && c.Interactive && !update {
				moved, err := decideUnsettledRemote(c, g, cfg, name, unsettled, class, gap)
				if err != nil {
					return err
				}
				if moved {
					if rev, rerr := c.Git.RevParse(name); rerr == nil {
						b.BranchRevision = rev
					}
					if err := c.Store.WriteGraph(g); err != nil {
						return err
					}
				}
				continue
			}
			if !c.Quiet {
				if measured {
					unsettled = fmt.Sprintf("%s (%s)", unsettled, gap)
				}
				fmt.Printf("%s: %s — left as it is; `sr submit` will ask what to do\n", name, unsettled)
			}
			continue
		}
		if news == nil {
			continue
		}

		summary := fmt.Sprintf("%s/%s has %s", cfg.Remote, name,
			plural(len(news.commits), "new commit", "new commits"))
		switch {
		case update:
		case c.Interactive:
			ok, err := confirmUpdate(fmt.Sprintf("%s:\n%s\nUpdate %s?", summary, subjectLines(c, news.commits), name))
			if errors.Is(err, ui.ErrInterrupted) {
				return ErrSyncUpdateCancelled
			}
			if err != nil || !ok {
				continue
			}
		default:
			if !c.Quiet {
				fmt.Printf("%s — pass --update to bring them into %s\n", summary, name)
			}
			continue
		}

		// Children built on this branch's current tip must keep that tip as
		// their base, or the restack that follows would take an older recorded
		// base and replay this branch's own commits into them.
		if tip, terr := c.Git.RevParse(name); terr == nil {
			pinChildBases(c, g, name, tip)
		}
		if note := applyRemoteNews(c, cfg.Remote, name, news); note != "" {
			if !c.Quiet {
				fmt.Printf("%s: not updated — %s\n", name, note)
			}
			continue
		}
		if rev, err := c.Git.RevParse(name); err == nil {
			b.BranchRevision = rev
		}
		if err := c.Store.WriteGraph(g); err != nil {
			return err
		}
		if !c.Quiet {
			fmt.Printf("Updated %s with %s from %s\n", name,
				plural(len(news.commits), "commit", "commits"), cfg.Remote)
		}
	}
	return nil
}

// subjectLines renders commits as an indented list for a prompt, capped so a
// long run does not push the question off the screen.
func subjectLines(c *context.Context, commits []string) string {
	const shown = 8
	var lines []string
	for i, sha := range commits {
		if i == shown {
			lines = append(lines, fmt.Sprintf("  … and %d more", len(commits)-shown))
			break
		}
		lines = append(lines, fmt.Sprintf("  %s %s", abbrev(sha), c.Git.Subject(sha)))
	}
	return strings.Join(lines, "\n")
}

// applyRemoteNews brings the commits into the local branch. It returns a note
// saying why when the branch was left alone; the branch is then unchanged.
//
// The work runs where the branch is checked out, the way restack rebases a
// branch inside the worktree that owns it. A branch checked out nowhere is
// fast-forwarded by moving its ref; replaying onto it needs a working tree, so
// that case borrows this one and puts it back.
func applyRemoteNews(c *context.Context, remote, name string, news *remoteNews) string {
	runner := *c.Git
	borrowed := ""

	// The approval was for the branch as it stood when it was inspected. If it
	// has moved since, what is there now was never looked at.
	const moved = "it changed while this was being decided; run sync again"
	before := news.localSHA
	if now, err := c.Git.RevParse(name); err != nil || now != before {
		return moved
	}

	wtPath, _ := c.Git.WorktreeForBranch(name)
	switch {
	case wtPath != "":
		runner.Dir = wtPath
	case news.fastForward:
		// Compare-and-swap from the tip that was inspected to the remote
		// commit that was inspected: nothing else can slip in.
		if err := c.Git.UpdateRef("refs/heads/"+name, news.remoteSHA, before); err != nil {
			return fmt.Sprintf("could not fast-forward it (%v)", err)
		}
		recordAdopted(c, remote, name, news.remoteSHA)
		return ""
	default:
		cur, err := c.Git.CurrentBranch()
		if err != nil || cur == "" {
			return "it is checked out nowhere and this worktree has no branch to return to"
		}
		if dirty, derr := c.Git.HasUncommittedChanges(); derr != nil || dirty {
			return "it is checked out nowhere and this worktree has uncommitted changes"
		}
		if op := c.Git.OperationInProgress(); op != "" {
			return fmt.Sprintf("it is checked out nowhere and this worktree is in the middle of %s", op)
		}
		if err := c.Git.CheckoutQuiet(name); err != nil {
			return fmt.Sprintf("could not check it out (%v)", err)
		}
		borrowed = cur
	}
	if borrowed != "" {
		defer func() {
			if err := c.Git.CheckoutQuiet(borrowed); err != nil && !c.Quiet {
				fmt.Printf("Could not return this worktree to %s (%v); it is on %s\n", borrowed, err, name)
			}
		}()
	}

	// An operation already under way there is somebody else's: a replay of
	// ours would be refused, and cleaning up after it would end theirs. A
	// sequence paused between commits leaves the tree clean, so the dirty
	// check below does not see it.
	if op := runner.OperationInProgress(); op != "" {
		return fmt.Sprintf("its worktree at %s is in the middle of %s", runner.Dir, op)
	}
	if dirty, err := runner.HasUncommittedChanges(); err != nil || dirty {
		return fmt.Sprintf("its worktree at %s has uncommitted changes", runner.Dir)
	}
	// The worktree was found by the branch's name. Make sure it still has that
	// branch out, at the inspected tip, before running anything in it.
	if cur, err := runner.CurrentBranch(); err != nil || cur != name {
		return moved
	}
	if head, err := runner.RevParse("HEAD"); err != nil || head != before {
		return moved
	}

	if news.fastForward {
		if err := runner.RunGit("merge", "--quiet", "--ff-only", news.remoteSHA); err != nil {
			return fmt.Sprintf("could not fast-forward it (%v)", err)
		}
		// Local now holds exactly what the remote holds, and we accept it as
		// ours — a Push Record write even though nothing was pushed (ADR-0014).
		recordAdopted(c, remote, name, news.remoteSHA)
		return ""
	}

	if err := runner.CherryPick(news.commits...); err != nil {
		// A replay can stop part-way without a conflict — on a commit git
		// refuses outright — leaving the earlier commits applied and the
		// sequencer open. Whatever stopped it, put the branch back: the
		// worktree was clean and idle when this started, so nothing of the
		// operator's is in the way of a hard reset.
		_ = runner.CherryPickAbort()
		_, _, _ = runner.RunGitCaptureAll("cherry-pick", "--quit")
		if now, rerr := runner.RevParse("HEAD"); rerr != nil || now != before {
			_ = runner.ResetHard(before)
		}
		if now, rerr := c.Git.RevParse(name); rerr != nil || now != before {
			return fmt.Sprintf("replaying the new commits failed (%v) and the branch could not be put back to %s; check it before going on",
				err, abbrev(before))
		}
		if gitpkg.IsMergeConflict(err) {
			return "the new commits conflict with it; bring them in by hand"
		}
		return fmt.Sprintf("could not replay the new commits (%v)", err)
	}
	// Local now carries everything the remote holds, so that remote commit is
	// settled: recorded as what we left there, the way a push would be. Left
	// unrecorded, the same commits would be judged again against a branch
	// that already has them — and a pair that cancels out, a commit and its
	// revert, would be replayed on every sync.
	recordAdopted(c, remote, name, news.remoteSHA)
	return ""
}

// recordAdopted writes the Push Record for a remote commit the local branch
// now holds in full. A failed write is said out loud: the old record would make the
// next sync or submit read this remote as somebody else's.
func recordAdopted(c *context.Context, remote, name, sha string) {
	if err := c.Store.SetPushRecord(remote, name, sha); err != nil && !c.Quiet {
		fmt.Printf("%s: updated, but the push record could not be written (%v); `sr submit` may ask about this remote\n", name, err)
	}
}
