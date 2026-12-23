package git

import (
	"strconv"
	"strings"
	"time"
)

// OwnPush is one push this clone made to a remote branch.
type OwnPush struct {
	SHA string
	At  time.Time
}

// pushReflogMessage is what git writes to a remote-tracking ref's reflog when a
// push from this clone moves it. A fetch writes "fetch ...", so the message
// says who put the commit on the remote: us, or somebody else.
const pushReflogMessage = "update by push"

// LastOwnPush returns the most recent push this clone made to remote/branch, by
// any means — stackr, a raw `git push`, or another worktree of the same clone.
// ok is false when the reflog holds no push: never pushed, expired, or reflogs
// are off.
func (r *Runner) LastOwnPush(remote, branch string) (push OwnPush, ok bool) {
	out, err := r.RunGitCapture("log", "-g", "--date=unix",
		"--format=%H%x09%gd%x09%gs", "refs/remotes/"+remote+"/"+branch)
	if err != nil {
		return OwnPush{}, false
	}
	for _, line := range nonEmptyLines(out) {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 || !strings.HasPrefix(fields[2], pushReflogMessage) {
			continue
		}
		at, ok := reflogSelectorTime(fields[1])
		if !ok || !isSHA(fields[0]) {
			continue
		}
		return OwnPush{SHA: fields[0], At: at}, true
	}
	return OwnPush{}, false
}

// BranchReflogStart returns the time of the oldest entry in a local branch's
// reflog — in practice, when this branch was created under that name. Git
// deletes the reflog with the branch, so a name that was deleted and reused
// starts again from the reuse. ok is false when there is no reflog to read.
func (r *Runner) BranchReflogStart(branch string) (start time.Time, ok bool) {
	out, err := r.RunGitCapture("log", "-g", "--date=unix", "--format=%gd", "refs/heads/"+branch)
	if err != nil {
		return time.Time{}, false
	}
	lines := nonEmptyLines(out)
	if len(lines) == 0 {
		return time.Time{}, false
	}
	return reflogSelectorTime(lines[len(lines)-1])
}

// ForgetOwnPushes drops the record git keeps of this clone's pushes to branch
// on every remote, by emptying the remote-tracking refs' reflogs. Called when a
// branch is deleted, so the name carries no claim into a later life.
func (r *Runner) ForgetOwnPushes(branch string) {
	remotes, err := r.RunGitCapture("remote")
	if err != nil {
		return
	}
	for _, remote := range strings.Fields(remotes) {
		ref := "refs/remotes/" + remote + "/" + branch
		if _, _, err := r.RunGitCaptureAll("show-ref", "--verify", "--quiet", ref); err != nil {
			continue
		}
		_, _, _ = r.RunGitCaptureAll("reflog", "expire", "--expire=all", ref)
	}
}

// IsMergeCommit reports whether sha has more than one parent.
func (r *Runner) IsMergeCommit(sha string) bool {
	out, err := r.RunGitCapture("rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return false
	}
	return len(strings.Fields(out)) > 2
}

// reflogSelectorTime reads the time out of a `ref@{<unix seconds>}` selector.
func reflogSelectorTime(selector string) (time.Time, bool) {
	open := strings.LastIndex(selector, "@{")
	if open < 0 || !strings.HasSuffix(selector, "}") {
		return time.Time{}, false
	}
	secs, err := strconv.ParseInt(selector[open+2:len(selector)-1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(secs, 0), true
}

// RevListBetween lists the commits in base..tip, oldest first.
func (r *Runner) RevListBetween(base, tip string) ([]string, error) {
	out, err := r.RunGitCapture("rev-list", "--reverse", base+".."+tip)
	if err != nil {
		return nil, err
	}
	return nonEmptyLines(out), nil
}

// Subject returns a commit's subject line.
func (r *Runner) Subject(sha string) string {
	out, err := r.RunGitCapture("log", "-1", "--format=%s", sha)
	if err != nil {
		return ""
	}
	return out
}
