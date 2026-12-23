package git

import (
	"bufio"
	"os"
	"path/filepath"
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

// BranchReflogStart returns the time of the oldest entry left in a local
// branch's reflog. created says that entry is the branch coming into being
// under this name: git deletes the reflog with the branch, so a name that was
// deleted and reused starts again from the reuse. When created is false the
// branch is older than start by an unknown amount — its first entries have
// expired, or the reflog could not be read closely enough to tell. ok is false
// when there is no reflog at all.
func (r *Runner) BranchReflogStart(branch string) (start time.Time, created, ok bool) {
	out, err := r.RunGitCapture("log", "-g", "--date=unix", "--format=%gd", "refs/heads/"+branch)
	if err != nil {
		return time.Time{}, false, false
	}
	lines := nonEmptyLines(out)
	if len(lines) == 0 {
		return time.Time{}, false, false
	}
	start, ok = reflogSelectorTime(lines[len(lines)-1])
	return start, ok && r.reflogBeginsAtCreation(branch), ok
}

// reflogBeginsAtCreation reports whether the first entry of a local branch's
// reflog records the ref being created, which git writes as a move from the
// all-zero commit. No format placeholder exposes that old value, so it is read
// from the log file; a ref store that keeps no such file answers false.
func (r *Runner) reflogBeginsAtCreation(branch string) bool {
	path, ok := r.gitPath("logs/refs/heads/" + branch)
	if !ok {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	line, _ := bufio.NewReader(f).ReadString('\n')
	old, _, _ := strings.Cut(line, " ")
	return len(old) >= 40 && strings.Trim(old, "0") == ""
}

// gitPath resolves a path inside this worktree's git directory, absolute.
func (r *Runner) gitPath(rel string) (string, bool) {
	out, err := r.RunGitCapture("rev-parse", "--path-format=absolute", "--git-path", rel)
	if err != nil || out == "" {
		// git before 2.31 has no --path-format and answers relative to where
		// it ran.
		if out, err = r.RunGitCapture("rev-parse", "--git-path", rel); err != nil || out == "" {
			return "", false
		}
	}
	if filepath.IsAbs(out) {
		return out, true
	}
	base := r.Dir
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", false
		}
		base = wd
	}
	return filepath.Join(base, out), true
}

// OperationInProgress names the git operation this worktree is in the middle
// of, or "" when there is none. It counts a sequence that is merely paused
// between commits, which leaves the index and working tree clean.
func (r *Runner) OperationInProgress() string {
	for _, probe := range []struct{ path, what string }{
		{"rebase-merge", "a rebase"},
		{"rebase-apply", "a rebase"},
		{"MERGE_HEAD", "a merge"},
		{"CHERRY_PICK_HEAD", "a cherry-pick"},
		{"REVERT_HEAD", "a revert"},
		{"sequencer", "a cherry-pick or revert"},
	} {
		if path, ok := r.gitPath(probe.path); ok {
			if _, err := os.Stat(path); err == nil {
				return probe.what
			}
		}
	}
	return ""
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
func (r *Runner) IsMergeCommit(sha string) (bool, error) {
	out, err := r.RunGitCapture("rev-list", "--parents", "-n", "1", sha)
	if err != nil {
		return false, err
	}
	return len(strings.Fields(out)) > 2, nil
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
