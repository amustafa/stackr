package engine

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/store"
)

// Tests replace these so they never reach GitHub.
var (
	deleteLookupPR = ghPRByNumber
	deleteClosePR  = ghClosePR
)

// openPR is a pull request on GitHub whose head branch is being deleted.
type openPR struct {
	Branch string
	Number int
	Title  string
	// URL is the pull request as stackr recorded it at submit. It names the
	// repository, so the close cannot land on the same number somewhere else.
	URL string
}

// openPRsToClose returns the open pull requests of the branches about to be
// deleted that should be closed with them. A branch counts as having a pull
// request only when stackr has one on record, so deleting a branch that was
// never submitted makes no GitHub call. The recorded number is looked up, not
// the branch name, which GitHub can also match to an older pull request.
//
// opts.ClosePR closes without asking. Otherwise opts.ConfirmClosePR decides
// each one, and an interrupt there is returned so the delete stops before it
// has changed anything. With neither, the pull request is reported and left
// open.
//
// When the records or GitHub cannot be read, nobody can say whether there is
// a pull request to close. Under opts.ClosePR that stops the delete, which
// was asked to close it and afterwards could not be asked again; otherwise it
// is reported and the delete goes on.
func openPRsToClose(c *context.Context, targets []string, opts DeleteOpts) ([]openPR, error) {
	prInfo, err := c.Store.ReadPRInfo()
	if err != nil {
		if opts.ClosePR {
			return nil, fmt.Errorf("could not read the pull request records, so nothing was deleted: %w", err)
		}
		fmt.Fprintf(os.Stderr, "Could not read the pull request records (%v); any open pull request stays open\n", err)
		return nil, nil
	}
	if prInfo == nil {
		return nil, nil
	}
	var closing []openPR
	for _, b := range targets {
		recorded := prInfo.Branches[b]
		if recorded == nil || recorded.Number == 0 {
			continue
		}
		live, err := deleteLookupPR(c.Git.Dir, recorded.Number, recorded.URL)
		if err != nil {
			if opts.ClosePR {
				return nil, fmt.Errorf("could not check PR #%d for %s, so nothing was deleted: %w", recorded.Number, b, err)
			}
			fmt.Fprintf(os.Stderr, "Could not check PR #%d for %s: %v\n", recorded.Number, b, err)
			continue
		}
		if live == nil || !strings.EqualFold(live.State, "open") {
			continue
		}
		pr := openPR{Branch: b, Number: live.Number, Title: live.Title, URL: recorded.URL}
		switch {
		case opts.ClosePR:
			closing = append(closing, pr)
		case opts.ConfirmClosePR != nil:
			yes, err := opts.ConfirmClosePR(pr.Branch, pr.Number, pr.Title)
			if err != nil {
				return nil, err
			}
			if yes {
				closing = append(closing, pr)
			}
		default:
			fmt.Fprintf(os.Stderr, "PR #%d for %s is open and stays open; pass --close-pr to close it\n", pr.Number, b)
		}
	}
	return closing, nil
}

// closePRs closes each pull request and records it as closed. The branches
// are already gone when this runs, so a failure is reported for every pull
// request instead of stopping at the first. A pull request that was closed
// but could not be recorded as closed is an error too, named apart.
func closePRs(c *context.Context, prs []openPR) error {
	var failed, unrecorded []string
	for _, pr := range prs {
		if err := deleteClosePR(c.Git.Dir, pr.Number, pr.URL); err != nil {
			fmt.Fprintf(os.Stderr, "Could not close PR #%d for %s: %v\n", pr.Number, pr.Branch, err)
			failed = append(failed, fmt.Sprintf("#%d", pr.Number))
			continue
		}
		// The record may have changed since the lookup. One that no longer
		// names this pull request is left alone, and that is said too: the
		// closure happened and nothing here shows it.
		stale := false
		recordErr := c.Store.UpdatePRInfo(func(info *store.PRInfo) bool {
			recorded := info.Branches[pr.Branch]
			if recorded == nil || recorded.Number != pr.Number {
				stale = true
				return false
			}
			if strings.EqualFold(recorded.State, "closed") {
				return false
			}
			recorded.State = "CLOSED"
			return true
		})
		if recordErr == nil && stale {
			recordErr = errors.New("the record for this branch no longer names that pull request")
		}
		if !c.Quiet {
			fmt.Printf("Closed PR #%d for %s\n", pr.Number, pr.Branch)
		}
		if recordErr != nil {
			fmt.Fprintf(os.Stderr, "PR #%d is closed on GitHub, but that could not be recorded here (%v)\n", pr.Number, recordErr)
			unrecorded = append(unrecorded, fmt.Sprintf("#%d", pr.Number))
		}
	}
	var errs []error
	if len(failed) > 0 {
		errs = append(errs, fmt.Errorf("the branch was deleted, but closing %s failed; close it with `gh pr close`",
			strings.Join(failed, ", ")))
	}
	if len(unrecorded) > 0 {
		errs = append(errs, fmt.Errorf("%s closed on GitHub, but still recorded as open here", strings.Join(unrecorded, ", ")))
	}
	return errors.Join(errs...)
}

// reportOrphanedPRBases names the pull requests of the deleted branch's
// children: on GitHub they still target the deleted branch until a submit
// retargets them, and deleting that branch on the remote first would close
// them.
func reportOrphanedPRBases(c *context.Context, name string, children []string) {
	if c.Quiet || len(children) == 0 {
		return
	}
	prInfo, err := c.Store.ReadPRInfo()
	if err != nil || prInfo == nil {
		return
	}
	for _, child := range children {
		pr := prInfo.Branches[child]
		if pr == nil || pr.Number == 0 || !strings.EqualFold(pr.State, "open") || pr.BaseBranch != name {
			continue
		}
		fmt.Printf("PR #%d for %s still targets %s on GitHub; run `sr submit` to retarget it before deleting the remote branch\n", pr.Number, child, name)
	}
}
