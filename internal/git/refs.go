package git

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RevParse resolves a revision to a full SHA.
func (r *Runner) RevParse(rev string) (string, error) {
	return r.RunGitCapture("rev-parse", rev)
}

// CheckoutKnows reports whether "git checkout name" has something to switch
// to by that name: a ref — a branch, a tag, a remote-tracking branch, or a
// name that resolves to one such as HEAD or @{-1} — or a branch on a remote
// that checkout would create a local branch for. It is false for a name git
// cannot place, and also for a commit hash or an expression like HEAD~2,
// which name commits rather than refs.
func (r *Runner) CheckoutKnows(name string) bool {
	if name == "" {
		return false
	}
	out, _, err := r.RunGitCaptureAll("rev-parse", "--verify", "--quiet", "--symbolic-full-name", name)
	if err == nil && strings.TrimSpace(out) != "" {
		return true
	}
	// A name shared by two refs (a tag and a remote branch both called
	// origin/release) resolves with no symbolic name at all, so ask for each
	// place a ref of that name could be.
	for _, ns := range []string{"refs/heads/", "refs/tags/", "refs/remotes/"} {
		if r.refExists(ns + name) {
			return true
		}
	}
	// With no ref of its own, checkout guesses: a branch of that name on a
	// remote becomes a new local branch tracking it, unless checkout.guess
	// turns the guessing off.
	if guess, _, _ := r.RunGitCaptureAll("config", "--type=bool", "--get", "checkout.guess"); strings.TrimSpace(guess) == "false" {
		return false
	}
	remotes, _, err := r.RunGitCaptureAll("remote")
	if err != nil {
		return false
	}
	// Git only guesses when the choice is unambiguous: one remote has the
	// branch, or checkout.defaultRemote picks among several.
	var have []string
	for _, remote := range strings.Fields(remotes) {
		if r.refExists("refs/remotes/" + remote + "/" + name) {
			have = append(have, remote)
		}
	}
	if len(have) <= 1 {
		return len(have) == 1
	}
	preferred, _, _ := r.RunGitCaptureAll("config", "--get", "checkout.defaultRemote")
	preferred = strings.TrimSpace(preferred)
	for _, remote := range have {
		if remote == preferred {
			return true
		}
	}
	return false
}

func (r *Runner) refExists(ref string) bool {
	_, _, err := r.RunGitCaptureAll("show-ref", "--verify", "--quiet", ref)
	return err == nil
}

// RevParseShort resolves a revision to a short SHA.
func (r *Runner) RevParseShort(rev string) (string, error) {
	return r.RunGitCapture("rev-parse", "--short", rev)
}

// MergeBase returns the best common ancestor of two commits.
func (r *Runner) MergeBase(a, b string) (string, error) {
	return r.RunGitCapture("merge-base", a, b)
}

// IsAncestor returns true if ancestor is an ancestor of descendant.
func (r *Runner) IsAncestor(ancestor, descendant string) (bool, error) {
	_, _, err := r.RunGitCaptureAll("merge-base", "--is-ancestor", ancestor, descendant)
	if err != nil {
		return false, nil
	}
	return true, nil
}

// ForkPoint returns the commit where branch diverged from ref, or "" when git
// cannot determine one.
//
// Unlike a plain merge-base, this consults ref's reflog, so it can still find
// the divergence point after ref's history has been rewritten (amend, rebase,
// squash). That makes it the one recovery mechanism that stays correct when a
// recorded base pointer has been lost. It is best-effort: reflogs are local and
// expire, so a "" result is normal and must be handled, not treated as an error.
func (r *Runner) ForkPoint(ref, branch string) string {
	sha, err := r.RunGitCapture("merge-base", "--fork-point", ref, branch)
	if err != nil {
		return ""
	}
	return sha
}

// HasReflog reports whether ref has at least one reflog entry.
//
// This must gate every use of ForkPoint. When the reflog is missing or expired,
// `merge-base --fork-point` does not fail — it silently falls back to a plain
// merge-base and returns a confident-looking SHA with none of the information
// that made fork-point trustworthy. A plain merge-base is precisely the wrong
// answer after a parent has been rewritten: it walks back past the rewritten
// commit, so the child's range swallows the parent's superseded work.
func (r *Runner) HasReflog(ref string) bool {
	out, _, err := r.RunGitCaptureAll("reflog", "show", "--format=%H", "-n", "1", ref)
	return err == nil && strings.TrimSpace(out) != ""
}

// HasCommitsSince reports whether branch has any commits after base.
func (r *Runner) HasCommitsSince(base, branch string) (bool, error) {
	out, err := r.RunGitCapture("rev-list", "--count", base+".."+branch)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "0", nil
}

// CountCommits returns the number of commits reachable from tip but not
// from base — the size of base..tip.
func (r *Runner) CountCommits(base, tip string) (int, error) {
	out, err := r.RunGitCapture("rev-list", "--count", base+".."+tip)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// ObjectExists reports whether sha resolves to an existing commit.
func (r *Runner) ObjectExists(sha string) bool {
	if sha == "" {
		return false
	}
	_, _, err := r.RunGitCaptureAll("cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// AllCommitsUpstream reports whether every commit in (base, branch] already has
// a patch-equivalent commit in upstream.
//
// This is how a squash-merged or rebase-merged branch is detected. Those merge
// strategies rewrite the commits when landing them, so the branch never becomes
// an ancestor of trunk and plain ancestry checks report "not merged" forever.
// git cherry compares patch IDs instead of SHAs and sees through the rewrite.
//
// An empty range returns false: a branch with no commits of its own has not
// landed, it simply has nothing in it, and must not be cleaned up as merged.
// So does a range holding a merge commit that upstream lacks: patch IDs
// cannot vouch for a merge.
func (r *Runner) AllCommitsUpstream(upstream, branch, base string) (bool, error) {
	out, err := r.RunGitCapture("cherry", upstream, branch, base)
	if err != nil {
		return false, err
	}
	if out == "" {
		return false, nil
	}
	for _, line := range strings.Split(out, "\n") {
		// git cherry prefixes "+" for commits with no upstream equivalent
		// and "-" for those already applied upstream.
		if strings.HasPrefix(strings.TrimSpace(line), "+") {
			return false, nil
		}
	}
	// git cherry leaves merge commits out altogether, and a merge can carry
	// changes of its own that neither parent has (a hand-resolved conflict, a
	// file added while merging). A merge that upstream does not contain is
	// therefore unaccounted for, whatever the ordinary commits say.
	merges, err := r.RunGitCapture("rev-list", "--merges", "--max-count=1", branch, "--not", base, upstream)
	if err != nil {
		return false, err
	}
	if merges != "" {
		return false, nil
	}
	return true, nil
}

// SquashMergedUpstream reports whether the combined diff of (base, branch]
// matches the diff of some single commit reachable from upstream since base.
//
// AllCommitsUpstream compares patch IDs commit-by-commit, so it never matches
// when GitHub's squash merge collapses this branch's N commits into trunk's 1:
// there is no per-commit equivalent upstream, only a combined one. This
// extends the same patch-id equivalence from one-to-one to many-to-one by
// treating the branch's own commits as a single unit and looking for a
// one-commit match upstream instead.
//
// The upstream side runs as one `git log -p | git patch-id` pipeline rather
// than a diff+patch-id subprocess pair per commit. The range spans every trunk
// commit since the branch's base — thousands, once a branch sits unrestacked
// behind an active trunk — and per-commit spawning turns the scan into minutes
// where the pipeline takes about a second. Merges are excluded: a squash or
// rebase merge always lands as a non-merge commit.
func (r *Runner) SquashMergedUpstream(upstream, branch, base string) (bool, error) {
	branchID, err := r.patchID(base, branch)
	if err != nil || branchID == "" {
		return false, err
	}

	logCmd := r.command("log", "--no-color", "--no-merges", "-p",
		"--format=commit %H", base+".."+upstream)
	pipe, err := logCmd.StdoutPipe()
	if err != nil {
		return false, err
	}

	idCmd := r.command("patch-id", "--stable")
	idCmd.Stdin = pipe
	var stdout bytes.Buffer
	idCmd.Stdout = &stdout

	if err := logCmd.Start(); err != nil {
		return false, err
	}
	if err := idCmd.Run(); err != nil {
		// Unblock git log, which may be stalled writing into the dead pipe,
		// so Wait can reap it.
		pipe.Close()
		_ = logCmd.Wait()
		return false, err
	}
	if err := logCmd.Wait(); err != nil {
		return false, err
	}

	// git patch-id emits one "patch-id commit-sha" line per input commit.
	for _, line := range strings.Split(stdout.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == branchID {
			return true, nil
		}
	}
	return false, nil
}

// patchID returns the stable patch ID for the diff between from and to, or ""
// when the range introduces no changes.
func (r *Runner) patchID(from, to string) (string, error) {
	diff, _, err := r.RunGitCaptureAll("diff", from, to)
	if err != nil {
		return "", err
	}
	if diff == "" {
		return "", nil
	}

	var stdout bytes.Buffer
	cmd := r.command("patch-id", "--stable")
	cmd.Stdin = strings.NewReader(diff)
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	fields := strings.Fields(stdout.String())
	if len(fields) == 0 {
		return "", nil
	}
	return fields[0], nil
}

// RepoRoot returns the absolute path of the repository root.
func (r *Runner) RepoRoot() (string, error) {
	return r.RunGitCapture("rev-parse", "--show-toplevel")
}

// GitDir returns the absolute path to the .git directory.
// In a worktree this returns the worktree-specific dir (e.g. .git/worktrees/name).
func (r *Runner) GitDir() (string, error) {
	return r.absoluteGitPath("--git-dir")
}

// absoluteGitPath resolves one of git's directory queries to an absolute path.
//
// `--path-format=absolute` does this natively from git 2.31; older git needs the
// relative answer joined onto the directory git was run in, which is the
// Runner's Dir (or the process working directory when unset).
func (r *Runner) absoluteGitPath(query string) (string, error) {
	if out, err := r.RunGitCapture("rev-parse", "--path-format=absolute", query); err == nil && out != "" {
		return out, nil
	}

	out, err := r.RunGitCapture("rev-parse", query)
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(out) {
		return out, nil
	}

	base := r.Dir
	if base == "" {
		if wd, wderr := os.Getwd(); wderr == nil {
			base = wd
		}
	}
	return filepath.Join(base, out), nil
}

// GitCommonDir returns the shared .git directory as an absolute path.
// Unlike GitDir, this always returns the main .git dir even from a worktree.
//
// git answers `--git-common-dir` relative to its own working directory, so the
// bare result is usually just ".git". Handing that to the local store would root
// it relative to the *process* working directory: run from a subdirectory, and
// undo snapshots, rebase state and Push Records all land in a stray
// <subdir>/.git/.stackr and become invisible to the next invocation. For the
// Push Record that is not merely untidy — a record that cannot be found silently
// downgrades the one sound tier of the divergence ladder (ADR-0014).
func (r *Runner) GitCommonDir() (string, error) {
	return r.absoluteGitPath("--git-common-dir")
}
