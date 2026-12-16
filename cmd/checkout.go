package cmd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/amustafa/stackr/internal/engine"
	"github.com/amustafa/stackr/internal/ui"
	"github.com/spf13/cobra"
)

var checkoutCmd = &cobra.Command{
	Use:     "checkout [branch | filter]",
	Aliases: []string{"co"},
	Short:   "Switch to a branch",
	Long: `Switch to a branch.

With no argument, pick from the tracked branches: type to filter the list by
name or description (space-separated terms must all match, in any order).

An exact branch name is always switched to directly, as is anything else git
knows by name: a tag, a remote branch, "-". Any other argument is treated as
a filter when it matches at least one tracked branch: the picker opens already filtered by it, so "sr co sync" lists every
tracked branch matching "sync". An argument that matches nothing, or any
non-branch argument in a non-interactive run, fails as an unknown branch.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ctx.RequireInit(); err != nil {
			return err
		}

		var target string

		if checkoutFlagTrunk {
			g, err := ctx.Store.ReadGraph()
			if err != nil {
				return err
			}
			target = g.TrunkName()
		} else if len(args) == 0 {
			if !ctx.Interactive {
				return fmt.Errorf("branch name required")
			}
			selected, err := pickBranch("")
			if err != nil {
				return err
			}
			target = selected
		} else {
			target = args[0]
			// An argument git cannot place is a filter: open the picker on
			// the tracked branches it matches. It never switches on a partial
			// match by itself, and with nothing to offer the checkout below
			// fails as it would for any unknown name.
			if ctx.Interactive && !namesARef(target) {
				items, err := checkoutItems()
				if err != nil {
					return err
				}
				if anyMatch(items, target) {
					selected, err := ui.FilterSelectFrom("Switch to branch:", items, target)
					if err != nil {
						return err
					}
					target = selected
				}
			}
		}

		result, err := engine.NavigateToBranch(ctx, target)
		if err != nil {
			return err
		}
		handleNavigateResult(result)
		return nil
	},
}

var checkoutFlagTrunk bool

// pickBranch asks which tracked branch to switch to, with the picker's filter
// starting at query.
func pickBranch(query string) (string, error) {
	items, err := checkoutItems()
	if err != nil {
		return "", err
	}
	if len(items) == 0 {
		return "", fmt.Errorf("no tracked branches")
	}
	return ui.FilterSelectFrom("Switch to branch:", items, query)
}

// checkoutItems lists the tracked non-trunk branches by name, each with its
// description — which the filter searches too — and a mark on the current one.
// The current branch sorts by its name, not its mark.
func checkoutItems() ([]ui.FilterItem, error) {
	g, err := ctx.Store.ReadGraph()
	if err != nil {
		return nil, err
	}
	current, _ := ctx.Git.CurrentBranch()
	var items []ui.FilterItem
	for name, b := range g.Branches {
		if b.IsTrunk {
			continue
		}
		detail := b.Description
		if name == current {
			detail = strings.TrimSpace("(current) " + detail)
		}
		items = append(items, ui.FilterItem{Value: name, Label: name, Detail: detail})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Value < items[j].Value })
	return items, nil
}

// namesARef reports whether git can check target out as it stands: a branch,
// a tag, a remote branch, or "-" for the previous branch. Such an argument is
// never read as a filter, whatever tracked branches it also happens to match.
func namesARef(target string) bool {
	if target == "-" {
		return true
	}
	if exists, _ := ctx.Git.BranchExists(target); exists {
		return true
	}
	return ctx.Git.RefName(target) != ""
}

func anyMatch(items []ui.FilterItem, query string) bool {
	for _, it := range items {
		if it.Matches(query) {
			return true
		}
	}
	return false
}

func init() {
	checkoutCmd.Flags().BoolVarP(&checkoutFlagTrunk, "trunk", "t", false, "checkout trunk branch")
	rootCmd.AddCommand(checkoutCmd)
}
