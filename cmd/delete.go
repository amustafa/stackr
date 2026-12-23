package cmd

import (
	"fmt"
	"sort"

	"github.com/amustafa/stackr/internal/engine"
	"github.com/amustafa/stackr/internal/ui"
	"github.com/spf13/cobra"
)

var deleteCmd = &cobra.Command{
	Use:     "delete [branch]",
	Aliases: []string{"dl"},
	Short:   "Delete a branch (and its worktree) and reparent its children",
	Long: `Delete a branch (and its worktree) and reparent its children.

When the branch has an open pull request, sr delete offers to close it, and
--close-pr closes it without asking. Without a terminal and without --close-pr
the pull request is reported and left open. The remote branch is kept, because
it can still be the base of the children's pull requests: run sr submit to
retarget those first.`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ctx.RequireInit(); err != nil {
			return err
		}
		opts := engine.DeleteOpts{
			Force:   deleteFlagForce,
			Upstack: deleteFlagUpstack,
			ClosePR: deleteFlagClosePR,
		}
		if ctx.Interactive {
			opts.ConfirmClosePR = func(branch string, number int, title string) (bool, error) {
				return ui.Confirm(fmt.Sprintf("PR #%d (%s) is open for %s. Close it?", number, title, branch))
			}
		}
		if len(args) > 0 {
			opts.Name = args[0]
		} else if ctx.Interactive {
			branches, err := engine.TrackedBranches(ctx)
			if err != nil {
				return err
			}
			if len(branches) == 0 {
				return fmt.Errorf("no tracked branches")
			}
			sort.Strings(branches)
			current, _ := ctx.Git.CurrentBranch()
			selected, err := ui.SelectWithDefault("Delete branch:", branches, current)
			if err != nil {
				return err
			}
			opts.Name = selected
		}
		// Non-interactive with no arg: engine defaults to the current branch.
		result, err := engine.Delete(ctx, opts)
		// Report the navigation even when the delete failed partway — if we
		// already stepped down into a worktree, the shell should still cd.
		handleNavigateResult(result)
		return err
	},
}

var (
	deleteFlagForce   bool
	deleteFlagUpstack bool
	deleteFlagClosePR bool
)

func init() {
	deleteCmd.Flags().BoolVarP(&deleteFlagForce, "force", "f", false, "delete an unmerged branch; if its linked worktree has to be removed, discard uncommitted changes there")
	deleteCmd.Flags().BoolVar(&deleteFlagUpstack, "upstack", false, "delete all upstack branches too")
	deleteCmd.Flags().BoolVar(&deleteFlagClosePR, "close-pr", false, "close the branch's open pull request without asking")
	rootCmd.AddCommand(deleteCmd)
}
