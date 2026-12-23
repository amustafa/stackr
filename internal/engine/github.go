package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const ghTimeout = 15 * time.Second

// PRResult holds metadata returned from GitHub about a pull request.
type PRResult struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Draft  bool   `json:"isDraft"`
}

// GHCreateOpts holds options for creating a PR via gh.
type GHCreateOpts struct {
	Base  string // base branch (parent)
	Head  string // head branch (current)
	Title string
	Body  string
	Draft bool
}

// ghCheckInstalled verifies that the gh CLI is available on PATH.
func ghCheckInstalled() error {
	_, err := exec.LookPath("gh")
	if err != nil {
		return fmt.Errorf("gh CLI not found — install it from https://cli.github.com")
	}
	return nil
}

// ghPRForBranch checks whether a PR exists for the given branch.
// Returns nil, nil when no PR exists.
//
// gh exits 1 both for "no pull requests found" and for server-side failures
// (HTTP 503 and friends), so the exit code cannot distinguish "no PR" from
// "GitHub didn't answer". Mistaking the second for the first made submit
// offer to create PRs that already existed — the answer has to come from the
// error text. Server-side failures are retried before giving up, since one
// flaky call otherwise poisons a whole stack survey.
func ghPRForBranch(branch string) (*PRResult, error) {
	const attempts = 3
	var lastErr error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			time.Sleep(time.Duration(i) * time.Second)
		}
		result, stderr, err := ghPRView(branch)
		switch {
		case err == nil:
			return result, nil
		case ghNoPRFound(stderr):
			return nil, nil
		case !ghServerError(stderr):
			return nil, err
		}
		lastErr = err
	}
	return nil, lastErr
}

// ghPRView runs one `gh pr view` and returns its stderr alongside the error,
// so the caller can classify the failure. It never interprets exit codes.
func ghPRView(branch string) (*PRResult, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "pr", "view", branch,
		"--json", "number,url,state,title,isDraft")
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, "", fmt.Errorf("gh pr view timed out after %s", ghTimeout)
		}
		msg := strings.TrimSpace(stderr.String())
		return nil, msg, fmt.Errorf("gh pr view failed: %s: %w", msg, err)
	}

	var result PRResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		return nil, "", fmt.Errorf("failed to parse gh output: %w", err)
	}
	return &result, "", nil
}

// ghNoPRFound reports whether a gh failure means the branch genuinely has no
// pull request — gh prints `no pull requests found for branch "x"` for it.
func ghNoPRFound(stderr string) bool {
	return strings.Contains(stderr, "no pull requests found")
}

// ghServerError reports whether a gh failure is GitHub's, not ours: an HTTP
// 5xx from the API (gh prints "HTTP 503: ..."). Worth retrying; everything
// else (auth, rate limits, bad requests) fails the same way again.
func ghServerError(stderr string) bool {
	return strings.Contains(stderr, "HTTP 5")
}

// prRef is how gh is told which pull request is meant: its URL when one is on
// record, which names the repository as well, and otherwise its number in
// whatever repository gh resolves for dir.
func prRef(number int, url string) string {
	if url != "" {
		return url
	}
	return fmt.Sprint(number)
}

// ghPRByNumber reads one pull request. url, when known, pins the repository;
// without it the pull request is looked up in the repository checked out at
// dir.
func ghPRByNumber(dir string, number int, url string) (*PRResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "pr", "view", prRef(number, url),
		"--json", "number,url,state,title,isDraft")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("gh pr view %d timed out after %s", number, ghTimeout)
		}
		return nil, fmt.Errorf("gh pr view %d failed: %s", number, strings.TrimSpace(stderr.String()))
	}

	var result PRResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		return nil, fmt.Errorf("failed to parse gh output: %w", err)
	}
	return &result, nil
}

// ghClosePR closes a pull request and leaves its branch in place. url and dir
// select it as for ghPRByNumber.
func ghClosePR(dir string, number int, url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "pr", "close", prRef(number, url))
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("gh pr close %d timed out after %s", number, ghTimeout)
		}
		return fmt.Errorf("gh pr close %d failed: %s", number, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// ghUpdatePRBase retargets an existing PR's base branch on GitHub.
//
// This is REST, not `gh pr edit --base`: that command's mutation also
// requests project-card data GitHub has since deprecated, which makes the
// whole edit fail with a GraphQL error even though the base-branch change
// itself would have succeeded. PATCHing the REST endpoint directly sidesteps
// that field entirely.
func ghUpdatePRBase(number int, base string) error {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "api",
		"--method", "PATCH",
		fmt.Sprintf("repos/{owner}/{repo}/pulls/%d", number),
		"-f", "base="+base)
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("gh api PATCH pulls/%d timed out after %s", number, ghTimeout)
		}
		return fmt.Errorf("gh api PATCH pulls/%d failed: %s", number, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// forgePR is one pull request as GitHub describes it. The JSON names are the
// ones both `gh pr list --json` and the GraphQL API use.
type forgePR struct {
	Number      int    `json:"number"`
	State       string `json:"state"` // OPEN, MERGED or CLOSED
	Draft       bool   `json:"isDraft"`
	HeadRefName string `json:"headRefName"`
	// HeadOID is the PR's head commit: for a merged PR, the last commit that
	// was part of it.
	HeadOID string `json:"headRefOid"`
	// CrossRepo is set when the head branch lives in another repository — a
	// fork. Its head name says nothing about a branch of the same name here.
	CrossRepo bool `json:"isCrossRepository"`
}

// prAsk is one tracked branch to ask GitHub about: by head name always, and
// by PR number too when stackr recorded one.
type prAsk struct {
	Branch string
	Number int // 0 when no PR is recorded for the branch
}

// prAnswer is what GitHub said about one prAsk.
type prAnswer struct {
	// Recorded is the PR with the recorded number, or nil when there was no
	// number to ask about or GitHub has no PR by that number.
	Recorded *forgePR
	// ByName holds the PRs whose head ref has the branch's name, from any
	// repository, most recently updated first.
	ByName []forgePR
	// Truncated is set when the name carries more PRs than ByName holds.
	Truncated bool
}

const (
	// prLookupChunk is how many branches go into one GraphQL request. Each
	// costs two aliased fields; this keeps a request far below GitHub's node
	// and complexity limits while a typical repository still fits in one.
	prLookupChunk = 25
	// prLookupPerName is how many PRs are read per head name. A name rarely
	// carries more than two or three; past this the answer is marked
	// Truncated rather than paged.
	prLookupPerName = 20
)

// ghLookupPRs asks GitHub about exactly the given branches, with no cap on
// how long ago their PRs were last touched: each recorded PR by number, and
// every PR by head name — a branch can have a PR stackr never recorded, and a
// name can carry several PRs over time.
//
// This is the only reliable way to detect a squash-merged or rebase-merged
// branch: those strategies rewrite the commits when landing them, so no local
// ancestry test will ever recognize them as merged.
//
// One GraphQL request per prLookupChunk branches, each under the usual
// timeout. Any failure fails the whole lookup — a partial answer would be
// trusted as complete — and the caller falls back to ghRecentPRs.
//
// dir is the repository the query is about. gh resolves the target repo from
// the git remotes of its working directory, and this can differ from the
// process cwd (`--cwd`, worktrees, tests) — an answer about the wrong repo
// would be trusted as final and silently disable the local fallbacks.
func ghLookupPRs(dir string, asks []prAsk) (map[string]prAnswer, error) {
	out := make(map[string]prAnswer, len(asks))
	for start := 0; start < len(asks); start += prLookupChunk {
		end := start + prLookupChunk
		if end > len(asks) {
			end = len(asks)
		}
		chunk := asks[start:end]

		stdout, err := ghGraphQL(dir, prLookupQuery(chunk))
		if err != nil && len(stdout) == 0 {
			return nil, err
		}
		// gh exits non-zero whenever the response carries errors, including
		// the harmless "no PR by that number"; the body decides.
		answers, perr := parsePRLookup(chunk, stdout)
		if perr != nil {
			return nil, perr
		}
		for name, a := range answers {
			out[name] = a
		}
	}
	return out, nil
}

// prLookupQuery builds the GraphQL document for one chunk of asks: alias n<i>
// is the recorded PR of chunk[i], alias h<i> the PRs under its head name.
func prLookupQuery(chunk []prAsk) string {
	var q strings.Builder
	q.WriteString("query($owner:String!,$name:String!){repository(owner:$owner,name:$name){\n")
	for i, ask := range chunk {
		if ask.Number > 0 {
			fmt.Fprintf(&q, "n%d:pullRequest(number:%d){...pr}\n", i, ask.Number)
		}
		// A JSON string is a valid GraphQL string literal.
		name, _ := json.Marshal(ask.Branch)
		fmt.Fprintf(&q, "h%d:pullRequests(headRefName:%s,states:[OPEN,MERGED,CLOSED],first:%d,orderBy:{field:UPDATED_AT,direction:DESC}){totalCount nodes{...pr}}\n",
			i, name, prLookupPerName)
	}
	q.WriteString("}}\nfragment pr on PullRequest{number state isDraft headRefName headRefOid isCrossRepository}")
	return q.String()
}

// parsePRLookup reads the response to prLookupQuery(chunk).
//
// The only error tolerated is NOT_FOUND on a by-number alias: the recorded
// number names no PR (a stale record), which is an answer. Anything else —
// rate limiting, a missing repository, a by-name field that did not come
// back — means the answer cannot be trusted as complete.
func parsePRLookup(chunk []prAsk, body []byte) (map[string]prAnswer, error) {
	var resp struct {
		Data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Path    []any  `json:"path"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse PR lookup: %w", err)
	}
	for _, e := range resp.Errors {
		alias := ""
		if len(e.Path) == 2 {
			alias, _ = e.Path[1].(string)
		}
		if e.Type == "NOT_FOUND" && strings.HasPrefix(alias, "n") {
			continue
		}
		return nil, fmt.Errorf("PR lookup failed: %s", e.Message)
	}
	if resp.Data.Repository == nil {
		return nil, fmt.Errorf("PR lookup returned no repository")
	}

	out := make(map[string]prAnswer, len(chunk))
	for i, ask := range chunk {
		var ans prAnswer

		if raw := resp.Data.Repository[fmt.Sprintf("n%d", i)]; len(raw) > 0 && string(raw) != "null" {
			var pr forgePR
			if err := json.Unmarshal(raw, &pr); err != nil {
				return nil, fmt.Errorf("failed to parse PR #%d: %w", ask.Number, err)
			}
			ans.Recorded = &pr
		}

		raw := resp.Data.Repository[fmt.Sprintf("h%d", i)]
		if len(raw) == 0 || string(raw) == "null" {
			return nil, fmt.Errorf("PR lookup did not answer for branch %s", ask.Branch)
		}
		var byName struct {
			TotalCount int       `json:"totalCount"`
			Nodes      []forgePR `json:"nodes"`
		}
		if err := json.Unmarshal(raw, &byName); err != nil {
			return nil, fmt.Errorf("failed to parse PRs for branch %s: %w", ask.Branch, err)
		}
		ans.ByName = byName.Nodes
		ans.Truncated = byName.TotalCount > len(byName.Nodes)

		out[ask.Branch] = ans
	}
	return out, nil
}

// ghGraphQL runs one GraphQL query against the repository of dir and returns
// the response body. gh fills {owner} and {repo} in from dir's remotes. The
// body is returned even alongside an error: gh exits non-zero for a response
// that carries errors next to its data.
func ghGraphQL(dir, query string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "api", "graphql",
		"-F", "owner={owner}",
		"-F", "name={repo}",
		"-f", "query="+query)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("gh api graphql timed out after %s", ghTimeout)
		}
		return stdout.Bytes(), fmt.Errorf("gh api graphql failed: %s: %w", strings.TrimSpace(stderr.String()), err)
	}
	return stdout.Bytes(), nil
}

// ghOpenPRForHead returns the number of an open PR whose head is the given
// branch, or 0 when there is none. The bool reports whether GitHub answered.
//
// Used only when the batched lookup (ghLookupPRs) is unavailable and sync is
// working from the capped recent list. Asked per branch there rather than
// from a third capped list: a repository can hold more open PRs than any one
// page, and an open PR left untouched for weeks is exactly the one a
// recency-sorted page would miss.
func ghOpenPRForHead(dir, head string) (int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", "pr", "list",
		"--state", "open",
		"--head", head,
		"--limit", "1",
		"--json", "headRefName,number,state")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil

	if err := cmd.Run(); err != nil {
		return 0, false
	}

	var prs []forgePR
	if err := json.Unmarshal(stdout.Bytes(), &prs); err != nil {
		return 0, false
	}
	if len(prs) == 0 {
		return 0, true
	}
	return prs[0].Number, true
}

// recentPRLimit is the row cap of ghRecentPRs. A result this long has been
// cut off, and says nothing about PRs older than its last row.
const recentPRLimit = 200

// ghRecentPRs lists the repository's most recently updated PRs in the given
// state ("merged" or "closed"), newest first, capped at recentPRLimit. The
// bool reports whether gh answered.
//
// This is the fallback for when ghLookupPRs fails. It is repository-wide,
// with no author or branch filter, so in a busy repository the cap covers
// only a few days: a PR finished before that is simply absent, and absence
// from a full list must be read as "unknown", never as "not merged".
func ghRecentPRs(dir, state string) ([]forgePR, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), ghTimeout)
	defer cancel()

	// Without an explicit sort, gh orders by creation date, so a branch merged
	// today but created long ago could fall outside the window.
	// "sort:updated-desc" orders by recency of the state change instead.
	//
	// gh routes --search through GitHub's search API, where "closed" includes
	// merged PRs; callers tell them apart by the state field.
	cmd := exec.CommandContext(ctx, "gh", "pr", "list",
		"--state", state,
		"--search", "sort:updated-desc",
		"--limit", fmt.Sprint(recentPRLimit),
		"--json", "headRefName,number,state,isDraft,headRefOid,isCrossRepository")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil

	if err := cmd.Run(); err != nil {
		return nil, false
	}

	var prs []forgePR
	if err := json.Unmarshal(stdout.Bytes(), &prs); err != nil {
		return nil, false
	}
	return prs, true
}

// ghCreatePR creates a new PR via gh and returns the result.
func ghCreatePR(opts GHCreateOpts) (*PRResult, error) {
	args := []string{"pr", "create",
		"--base", opts.Base,
		"--head", opts.Head,
		"--title", opts.Title,
		"--body", opts.Body,
	}
	if opts.Draft {
		args = append(args, "--draft")
	}

	fmt.Printf("Creating PR: %s -> %s", opts.Head, opts.Base)
	if opts.Draft {
		fmt.Print(" (draft)")
	}
	fmt.Println()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(cmd.Environ(), "GH_PROMPT_DISABLED=1")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("gh pr create timed out")
		}
		return nil, fmt.Errorf("gh pr create failed: %s: %w", strings.TrimSpace(stderr.String()), err)
	}

	fmt.Println("Fetching PR metadata...")

	// gh pr create prints the PR URL on success. Fetch full metadata.
	result, err := ghPRForBranch(opts.Head)
	if err != nil {
		return nil, fmt.Errorf("PR created but failed to fetch metadata: %w", err)
	}
	if result == nil {
		// Shouldn't happen, but handle gracefully.
		url := strings.TrimSpace(stdout.String())
		return &PRResult{URL: url, State: "OPEN", Title: opts.Title, Draft: opts.Draft}, nil
	}
	return result, nil
}
