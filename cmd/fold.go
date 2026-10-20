package cmd

import (
	"github.com/amustafa/stackr/internal/engine"
	"github.com/spf13/cobra"
)

var foldCmd = &cobra.Command{
	Use:   "fold",
	Short: "Combine the current branch with its parent",
	Long: `Combine the current branch with its parent into one branch that holds
both sets of commits — the parent's, then the current branch's — and
reparent any children onto it.

By default the parent survives and the current branch is removed:
  A -> B (b1, b2) -> C (c1, c2) -> D   becomes   A -> B (b1, b2, c1, c2) -> D

With --keep the current branch survives and the parent is removed:
  A -> B (b1, b2) -> C (c1, c2) -> D   becomes   A -> C (b1, b2, c1, c2) -> D

Commits are carried over as they are, not squashed. If the current branch is
not built on the parent's tip it is restacked first.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ctx.RequireInit(); err != nil {
			return err
		}
		return engine.Fold(ctx, engine.FoldOpts{
			KeepName: foldFlagKeep,
		})
	},
}

var foldFlagKeep bool

func init() {
	foldCmd.Flags().BoolVarP(&foldFlagKeep, "keep", "k", false, "keep the current branch (name, description, context) and remove the parent instead")
	rootCmd.AddCommand(foldCmd)
}
