package engine

import (
	"errors"
	"fmt"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
	"github.com/amustafa/stackr/internal/store"
	"github.com/amustafa/stackr/internal/ui"
)

// chooseRemoteAction asks the operator what to do about a remote that sync
// will not settle by itself. A variable so tests can answer without a terminal.
var chooseRemoteAction = ui.Select

const (
	syncOptPull      = "Pull down changes   (replay the commits only the remote has onto your branch)"
	syncOptOverwrite = "Overwrite local     (make your branch exactly what the remote holds)"
	syncOptSkip      = "Skip                (leave both as they are; your branch is still restacked)"

	// Offered in place of the overwrite when both sides hold the same commits
	// and only the base differs.
	syncOptKeepLocalBase  = "Keep local base     (your branch stays as it is; `sr submit` will push it without asking)"
	syncOptTakeRemoteBase = "Take remote base    (move your branch to the remote's; what is above it is restacked)"
)

// remoteGap is how a branch and its remote differ in what they contain, as
// opposed to which commit ids they hold: commits that make the same change on
// both sides are not in it.
type remoteGap struct {
	localOnly  []string
	remoteOnly []string
}

func (gap remoteGap) String() string {
	l, r := len(gap.localOnly), len(gap.remoteOnly)
	switch {
	case l == 0 && r == 0:
		return "same commits, different base"
	case l == 0:
		return plural(r, "new commit", "new commits") + " on the remote"
	case r == 0:
		return fmt.Sprintf("the remote lacks %s your branch has", plural(l, "commit", "commits"))
	default:
		return fmt.Sprintf("%s only on the remote, %s only on your branch",
			plural(r, "commit", "commits"), plural(l, "commit", "commits"))
	}
}

// sameCommits reports that the two sides differ in nothing but the base their
// commits sit on.
func (gap remoteGap) sameCommits() bool {
	return len(gap.localOnly) == 0 && len(gap.remoteOnly) == 0
}

// measureGap compares the two commits a classification looked at. Trunk's own
// commits are left out on both sides: a branch rebased onto a newer trunk has
// not gained them as work of its own. ok is false when git cannot compare.
func measureGap(c *context.Context, trunk, remote string, class Classification) (gap remoteGap, ok bool) {
	var exclude []string
	for _, ref := range []string{trunk, remote + "/" + trunk} {
		if _, err := c.Git.RevParse(ref); err == nil {
			exclude = append(exclude, ref)
		}
	}
	var err error
	gap.localOnly, gap.remoteOnly, err = c.Git.DivergedCommits(class.LocalSHA, class.RemoteSHA, exclude...)
	return gap, err == nil
}

// canPull reports whether the commits only the remote has can be replayed
// onto the local branch one by one.
func (gap remoteGap) canPull(c *context.Context) bool {
	if len(gap.remoteOnly) == 0 || len(gap.remoteOnly) > maxUnmatchedCommits {
		return false
	}
	for _, sha := range gap.remoteOnly {
		if merge, err := c.Git.IsMergeCommit(sha); err != nil || merge {
			return false
		}
	}
	return true
}

// decideUnsettledRemote puts a remote that sync will not settle by itself in
// front of the operator: bring down what only the remote has, take the remote
// whole, or leave both alone. moved reports whether the local branch changed.
//
// Either change settles the remote commit that was looked at, the way a push
// would: the operator has seen what is there and said what becomes of it.
func decideUnsettledRemote(c *context.Context, g *graph.Graph, cfg *store.Config, name, why string,
	class Classification, gap remoteGap) (moved bool, err error) {

	title := fmt.Sprintf("%s: %s\n%s", name, why, gap)
	if len(gap.remoteOnly) > 0 {
		title += ":\n" + subjectLines(c, gap.remoteOnly)
	}
	options := []string{syncOptOverwrite, syncOptSkip}
	switch {
	case gap.sameCommits():
		// Only the base differs, so nothing can be lost either way.
		title = fmt.Sprintf("%s: the remote has the same commits on a different base\n(%s)", name, why)
		options = []string{syncOptKeepLocalBase, syncOptTakeRemoteBase, syncOptSkip}
	case gap.canPull(c):
		options = append([]string{syncOptPull}, options...)
	}

	choice, err := chooseRemoteAction(title, options)
	if errors.Is(err, ui.ErrCancelled) || errors.Is(err, ui.ErrInterrupted) {
		return false, ErrSyncUpdateCancelled
	}
	if err != nil {
		return false, err
	}

	var note, done string
	switch choice {
	case syncOptPull:
		news := &remoteNews{commits: gap.remoteOnly, localSHA: class.LocalSHA, remoteSHA: class.RemoteSHA}
		// Children built on this tip keep it as their base; see updateFromRemote.
		pinChildBases(c, g, name, class.LocalSHA)
		note = applyRemoteNews(c, cfg.Remote, name, news)
		done = fmt.Sprintf("Updated %s with %s from %s", name, plural(len(gap.remoteOnly), "commit", "commits"), cfg.Remote)
	case syncOptKeepLocalBase:
		// The remote holds nothing local lacks, so it is settled as it
		// stands: recorded as what we left there, which is what lets submit
		// push over it without asking again.
		recordAdopted(c, cfg.Remote, name, class.RemoteSHA)
		if !c.Quiet {
			fmt.Printf("%s: keeping your base; `sr submit` will push it over %s\n", name, abbrev(class.RemoteSHA))
		}
		return false, nil
	case syncOptOverwrite, syncOptTakeRemoteBase:
		pinChildBases(c, g, name, class.LocalSHA)
		note = overwriteLocalWithRemote(c, cfg.Remote, name, class)
		done = fmt.Sprintf("%s now holds what %s/%s holds (%s); it was at %s",
			name, cfg.Remote, name, abbrev(class.RemoteSHA), abbrev(class.LocalSHA))
	default:
		return false, nil
	}

	if note != "" {
		if !c.Quiet {
			fmt.Printf("%s: not changed — %s\n", name, note)
		}
		return false, nil
	}
	if !c.Quiet {
		fmt.Println(done)
	}
	return true, nil
}

// overwriteLocalWithRemote makes the local branch exactly the remote commit
// that was looked at. It returns a note saying why when the branch was left
// alone. The old tip stays in the branch's reflog.
//
// Like applyRemoteNews it works where the branch is checked out, refuses a
// worktree with uncommitted changes or an operation under way, and only moves
// the branch from the commit that was inspected.
func overwriteLocalWithRemote(c *context.Context, remote, name string, class Classification) string {
	const moved = "it changed while this was being decided; run sync again"
	if now, err := c.Git.RevParse(name); err != nil || now != class.LocalSHA {
		return moved
	}

	wtPath, _ := c.Git.WorktreeForBranch(name)
	if wtPath == "" {
		if err := c.Git.UpdateRef("refs/heads/"+name, class.RemoteSHA, class.LocalSHA); err != nil {
			return fmt.Sprintf("could not move it (%v)", err)
		}
		recordAdopted(c, remote, name, class.RemoteSHA)
		return ""
	}

	runner := *c.Git
	runner.Dir = wtPath
	if op := runner.OperationInProgress(); op != "" {
		return fmt.Sprintf("its worktree at %s is in the middle of %s", wtPath, op)
	}
	if dirty, err := runner.HasUncommittedChanges(); err != nil || dirty {
		return fmt.Sprintf("its worktree at %s has uncommitted changes", wtPath)
	}
	if cur, err := runner.CurrentBranch(); err != nil || cur != name {
		return moved
	}
	if head, err := runner.RevParse("HEAD"); err != nil || head != class.LocalSHA {
		return moved
	}
	if err := runner.ResetHard(class.RemoteSHA); err != nil {
		return fmt.Sprintf("could not reset it (%v)", err)
	}
	recordAdopted(c, remote, name, class.RemoteSHA)
	return ""
}
