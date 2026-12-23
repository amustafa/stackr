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
