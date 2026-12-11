package engine

import (
	"fmt"
	"strings"

	"github.com/amustafa/stackr/internal/context"
	"github.com/amustafa/stackr/internal/graph"
)

// ReorderOpts holds options for reordering the current branch's downstack.
type ReorderOpts struct {
	// Order is the new order, top of the stack first. When empty the order is
	// asked for through Edit.
	Order []string

	// Edit shows the list to the user and returns what they saved. Nil when
	// there is nobody to ask, in which case Order is required.
	Edit func(initial string) (string, error)
}

// reorderPlan is the current branch's downstack split into the part that may
// be reordered and the part that may not.
type reorderPlan struct {
	// movable is the current branch and the branches below it down to, but
	// not including, the highest frozen branch — top of the stack first.
	movable []string
	// fixed is the highest frozen branch and everything below it, top first,
	// trunk excluded.
	fixed []string
	// anchor is the branch the bottom movable branch sits on: the highest
	// frozen branch, or trunk.
	anchor string
	trunk  string
}

// Reorder changes the order of the branches in the current branch's downstack.
//
// Like Move it is a single graph repoint followed by a restack, and performs
// no rebase of its own: every branch whose parent changed is marked Repointed
// and the restack replays each one's own commits onto its new parent. A
// conflict pauses for `sr continue` exactly as any restack does; `sr abort`
// abandons the restack and leaves the new order in the graph.
//
// Branches outside the list — the current branch's upstack and any side
// branches — keep the parent they had by name, and are restacked with it.
func Reorder(c *context.Context, opts ReorderOpts) error {
	g, err := c.Store.ReadGraph()
	if err != nil {
		return err
	}
	current, err := c.Git.CurrentBranch()
	if err != nil {
		return err
	}
	if !g.Has(current) {
		return fmt.Errorf("branch %q not tracked", current)
	}
	if g.IsTrunk(current) {
		return fmt.Errorf("cannot reorder from trunk — check out a branch in the stack you want to reorder")
	}

	plan := planReorder(g, current)

	order := opts.Order
	if len(order) == 0 {
		if len(plan.movable) < 2 {
			if !c.Quiet {
				fmt.Println(nothingToReorder(plan, current))
			}
			return nil
		}
		if opts.Edit == nil {
			return fmt.Errorf("no terminal to open an editor in — pass the new order as arguments, top of the stack first:\n  sr reorder %s", strings.Join(plan.movable, " "))
		}
		edited, err := opts.Edit(reorderFile(plan))
		if err != nil {
			return err
		}
		order = parseReorderFile(edited)
		if len(order) == 0 {
			if !c.Quiet {
				fmt.Println("Reorder cancelled — the list was empty")
			}
			return nil
		}
	}

	if err := validateReorder(plan, order); err != nil {
		return err
	}
	if equalStrings(order, plan.movable) {
		if !c.Quiet {
			fmt.Println("Nothing to reorder — the order is unchanged")
		}
		return nil
	}

	SaveUndoPoint(c, "reorder", current)

	// The repoint. As in Move, ParentBranchRevision is left alone: it is the
	// cut point that tells the restack which commits are each branch's own.
	newParent := make(map[string]string, len(order))
	for i, name := range order {
		if i == len(order)-1 {
			newParent[name] = plan.anchor
		} else {
			newParent[name] = order[i+1]
		}
	}
	lowestChanged := ""
	for _, name := range order {
		b := g.Branches[name]
		if b.ParentBranchName == newParent[name] {
			continue
		}
		if old := g.Branches[b.ParentBranchName]; old != nil {
			old.Children = removeFromSlice(old.Children, name)
		}
		lowestChanged = name // order is top first, so the last one seen is the lowest
	}
	for _, name := range order {
		b := g.Branches[name]
		if b.ParentBranchName == newParent[name] {
			continue
		}
		np := g.Branches[newParent[name]]
		np.Children = append(np.Children, name)
		b.ParentBranchName = newParent[name]
		b.Repointed = true
	}

	if err := c.Store.WriteGraph(g); err != nil {
		return err
	}
	if !c.Quiet {
		fmt.Printf("Reordered: %s (top first)\n", strings.Join(order, ", "))
	}

	// Everything from the lowest branch that moved upward sits on something
	// new — the listed branches and whatever hangs off them. The branches
	// being named are never frozen (frozen ones are fixed), so naming the
	// lowest as the restack's subject lifts no wall.
	err = Restack(c, RestackOpts{Branch: lowestChanged, Upstack: true})
	if err != nil && !c.Store.HasRebaseState() {
		// Refused rather than paused (uncommitted changes, say): there is
		// nothing for `sr continue` to resume. The order is already recorded.
		return fmt.Errorf("%w\nThe new order is recorded. Fix that, then run `sr restack` to finish.", err)
	}
	return err
}

// planReorder splits current's downstack at the highest frozen branch.
func planReorder(g *graph.Graph, current string) reorderPlan {
	plan := reorderPlan{trunk: g.TrunkName()}
	plan.anchor = plan.trunk
	frozenSeen := false
	for _, name := range g.Downstack(current) {
		if g.IsTrunk(name) {
			break
		}
		if !frozenSeen && g.Branches[name].Frozen {
			frozenSeen = true
			plan.anchor = name
		}
		if frozenSeen {
			plan.fixed = append(plan.fixed, name)
		} else {
			plan.movable = append(plan.movable, name)
		}
	}
	return plan
}

func nothingToReorder(plan reorderPlan, current string) string {
	switch {
	case len(plan.movable) == 0:
		return fmt.Sprintf("Nothing to reorder — %s is frozen, which fixes it and everything below it in place", current)
	case len(plan.fixed) > 0:
		return fmt.Sprintf("Nothing to reorder — %s is the only branch above %s, which is frozen", plan.movable[0], plan.anchor)
	default:
		return fmt.Sprintf("Nothing to reorder — %s is the only branch between here and %s", plan.movable[0], plan.trunk)
	}
}

// reorderFile renders the list the user edits: one movable branch per line in
// `sr log` orientation (top of the stack first), then everything that cannot
// move as comments.
func reorderFile(plan reorderPlan) string {
	var sb strings.Builder
	for _, name := range plan.movable {
		sb.WriteString(name + "\n")
	}
	sb.WriteString("\n")
	for _, name := range plan.fixed {
		note := "fixed: below a frozen branch"
		if name == plan.anchor {
			note = "fixed: frozen"
		}
		fmt.Fprintf(&sb, "# %s  (%s)\n", name, note)
	}
	fmt.Fprintf(&sb, "# %s  (trunk)\n", plan.trunk)
	sb.WriteString(`#
# Reorder the stack by moving the lines above. The top of the stack is first,
# as in ` + "`sr log`" + `; the last line sits on the first branch in the comments.
#
# Every branch must stay in the list exactly once — a missing, repeated or
# unknown name is an error and changes nothing.
# Lines starting with "# " are ignored. Delete every line to cancel.
`)
	return sb.String()
}

// parseReorderFile returns the non-comment, non-blank lines, trimmed. Each
// line is kept whole: a line holding more than a branch name is for
// validateReorder to reject, not for the parser to guess at.
//
// A comment is "#" followed by a space, or a bare "#". Git allows a branch
// to be named "#topic" but never to contain a space, so the space is what
// tells the two apart.
func parseReorderFile(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "#" || strings.HasPrefix(line, "# ") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// validateReorder checks that order is a permutation of the movable branches.
// It is the single gate for both the editor and the argument form, and
// reports every problem at once so a list is fixed in one pass.
func validateReorder(plan reorderPlan, order []string) error {
	movable := make(map[string]bool, len(plan.movable))
	for _, name := range plan.movable {
		movable[name] = true
	}
	fixed := make(map[string]bool, len(plan.fixed))
	for _, name := range plan.fixed {
		fixed[name] = true
	}

	var problems []string
	seen := map[string]bool{}
	for _, name := range order {
		switch {
		case seen[name]:
			problems = append(problems, fmt.Sprintf("%q is listed more than once", name))
		case name == plan.trunk:
			problems = append(problems, fmt.Sprintf("%q is trunk and cannot be reordered", name))
		case name == plan.anchor && fixed[name]:
			problems = append(problems, fmt.Sprintf("%q is frozen and cannot be reordered — `sr unfreeze %s` first", name, name))
		case fixed[name]:
			problems = append(problems, fmt.Sprintf("%q is below the frozen branch %s and cannot be reordered", name, plan.anchor))
		case !movable[name]:
			problems = append(problems, fmt.Sprintf("%q is not one of the branches being reordered", name))
		}
		seen[name] = true
	}
	for _, name := range plan.movable {
		if !seen[name] {
			problems = append(problems, fmt.Sprintf("%q is missing", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("invalid order — nothing was changed:\n  %s\nThe branches to order, top of the stack first: %s",
		strings.Join(problems, "\n  "), strings.Join(plan.movable, " "))
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
