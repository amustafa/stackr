package cmd

import (
	"github.com/amustafa/stackr/internal/engine"
	"github.com/amustafa/stackr/internal/ui"
	"github.com/spf13/cobra"
)

var reorderCmd = &cobra.Command{
	Use:   "reorder [branch...]",
	Short: "Reorder the branches below and including the current one",
	Long: `Reorder the current branch and the branches below it.

With no arguments, the list opens in your editor ($EDITOR, then $VISUAL, then
vi), top of the stack first as in ` + "`sr log`" + `. Move the lines into the order you
want and save. Delete every line to cancel.

With arguments, they are the new order, top of the stack first:

  sr reorder c a b

Either way the new order must name every listed branch exactly once; anything
else is an error and changes nothing. Trunk is never part of the list, and a
frozen branch fixes itself and everything below it in place.

A reorder is a graph repoint followed by a restack. Branches not in the list —
the current branch's upstack and side branches — keep their parent and are
restacked along with it. A conflict pauses for ` + "`sr continue`" + `; ` + "`sr abort`" + `
abandons the restack but keeps the new order.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ctx.RequireInit(); err != nil {
			return err
		}
		opts := engine.ReorderOpts{Order: args}
		if ctx.Interactive {
			opts.Edit = ui.EditText
		}
		return engine.Reorder(ctx, opts)
	},
}

func init() {
	rootCmd.AddCommand(reorderCmd)
}
