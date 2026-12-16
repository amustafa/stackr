package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestFilterItemMatches(t *testing.T) {
	it := FilterItem{Value: "feat-auth", Label: "feat-auth", Detail: "awaiting-input — JWT or sessions?"}
	cases := map[string]bool{
		"":         true,  // empty query matches all
		"feat":     true,  // label substring
		"AUTH":     true,  // case-insensitive
		"jwt":      true,  // detail substring
		"sessions": true,  // detail substring
		"nomatch":  false, // no match
	}
	for q, want := range cases {
		if got := it.Matches(q); got != want {
			t.Errorf("matches(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestRefilterKeepsCursorInBounds(t *testing.T) {
	m := filterModel{all: []FilterItem{
		{Label: "alpha"}, {Label: "beta"}, {Label: "gamma"},
	}}
	m.cursor = 2
	m.input.SetValue("a") // matches alpha, beta(no), gamma -> alpha, gamma
	m.refilter()
	if m.cursor >= len(m.filtered) {
		t.Fatalf("cursor %d out of bounds for %d filtered", m.cursor, len(m.filtered))
	}
	m.input.SetValue("zzz")
	m.refilter()
	if len(m.filtered) != 0 || m.cursor != 0 {
		t.Fatalf("empty filter should reset cursor to 0, got cursor=%d filtered=%d", m.cursor, len(m.filtered))
	}
}

func TestFilterItemMatches_EveryTermInAnyOrder(t *testing.T) {
	it := FilterItem{Label: "fix-sync-prompt", Detail: "wraps the delete question"}
	cases := map[string]bool{
		"sync fix":     true,  // both terms, out of order
		"  sync   ":    true,  // surrounding space is not a term
		"prompt wraps": true,  // one term from the label, one from the detail
		"sync reorder": false, // every term must match
	}
	for q, want := range cases {
		if got := it.Matches(q); got != want {
			t.Errorf("Matches(%q) = %v, want %v", q, got, want)
		}
	}
}

func filterItems(n int) []FilterItem {
	items := make([]FilterItem, n)
	for i := range items {
		name := fmt.Sprintf("branch-%02d", i)
		items[i] = FilterItem{Value: name, Label: name}
	}
	return items
}

func filterPress(m filterModel, keys ...tea.KeyMsg) filterModel {
	for _, k := range keys {
		next, _ := m.Update(k)
		m = next.(filterModel)
	}
	return m
}

func typed(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

var (
	keyDown  = tea.KeyMsg{Type: tea.KeyDown}
	keyEnter = tea.KeyMsg{Type: tea.KeyEnter}
)

func TestFilterModel_TypingNarrowsAndEnterPicksTheMatch(t *testing.T) {
	m := newFilterModel("Switch to branch:", []FilterItem{
		{Value: "alpha", Label: "alpha"},
		{Value: "sync-fix", Label: "sync-fix"},
		{Value: "sync-prompt", Label: "sync-prompt"},
	}, "")
	m = filterPress(m, keyDown, keyDown) // cursor on sync-prompt
	m = filterPress(m, typed("sync"))
	if len(m.filtered) != 2 {
		t.Fatalf("filtered = %d items, want 2", len(m.filtered))
	}
	// A new query starts from its first match, not wherever the cursor was.
	if m.cursor != 0 {
		t.Fatalf("cursor = %d after typing, want 0", m.cursor)
	}
	m = filterPress(m, keyEnter)
	if m.selected != "sync-fix" {
		t.Fatalf("selected = %q, want sync-fix", m.selected)
	}
}

func TestFilterModel_InitialQueryIsAppliedBeforeAnyKey(t *testing.T) {
	m := newFilterModel("t", filterItems(30), "branch-2")
	if got := len(m.filtered); got != 10 {
		t.Fatalf("filtered = %d, want the 10 branches matching branch-2", got)
	}
	if m.input.Value() != "branch-2" {
		t.Fatalf("input = %q, want the query shown for editing", m.input.Value())
	}
}

func TestFilterModel_EnterWithNoMatchesSelectsNothing(t *testing.T) {
	m := newFilterModel("t", filterItems(3), "zzz")
	m = filterPress(m, keyEnter)
	if m.selected != "" {
		t.Fatalf("selected = %q with no matches, want nothing", m.selected)
	}
}

// A list longer than the terminal must scroll under the input, not push it
// off the top of the screen.
func TestFilterModel_LongListStaysWithinTheTerminal(t *testing.T) {
	const height = 12
	m := newFilterModel("Switch to branch:", filterItems(40), "")
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
	m = next.(filterModel)

	check := func(when string) {
		t.Helper()
		view := m.View()
		if lines := strings.Count(view, "\n") + 1; lines > height {
			t.Fatalf("%s: view is %d lines, terminal is %d:\n%s", when, lines, height, view)
		}
		if want := "> " + m.filtered[m.cursor].Label; !strings.Contains(view, want) {
			t.Fatalf("%s: selected row %q is not on screen:\n%s", when, want, view)
		}
	}
	check("at the top")
	if !strings.Contains(m.View(), "more") {
		t.Fatalf("view does not say that rows are hidden:\n%s", m.View())
	}
	for i := 0; i < 39; i++ {
		m = filterPress(m, keyDown)
		check(fmt.Sprintf("after %d downs", i+1))
	}
	if m.cursor != 39 {
		t.Fatalf("cursor = %d, want the last row", m.cursor)
	}
	// Narrowing the list from the bottom must not leave the window past its end.
	m = filterPress(m, typed("branch-0"))
	check("after narrowing")
	if m.top != 0 {
		t.Fatalf("top = %d after narrowing, want 0", m.top)
	}
}

// A terminal too short for the roomy layout gives up blank lines, markers,
// help and title — in that order — before it lets the input or the selected
// row scroll off.
func TestFilterModel_VeryShortTerminalKeepsInputAndSelectedRow(t *testing.T) {
	for height := 2; height <= 8; height++ {
		m := newFilterModel("Switch to branch:", filterItems(40), "")
		next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: height})
		m = next.(filterModel)
		for i := 0; i < 5; i++ {
			m = filterPress(m, keyDown)
			view := m.View()
			if lines := strings.Count(view, "\n") + 1; lines > height {
				t.Fatalf("height %d after %d downs: view is %d lines:\n%s", height, i+1, lines, view)
			}
			if !strings.Contains(view, m.input.View()) {
				t.Fatalf("height %d: the filter input is not in the view:\n%s", height, view)
			}
			if want := "> " + m.filtered[m.cursor].Label; !strings.Contains(view, want) {
				t.Fatalf("height %d: selected row %q is not in the view:\n%s", height, want, view)
			}
		}
	}
}

// Rows are counted in terminal lines, so one item must draw as one line
// whatever its detail holds. The hidden part is still searched.
func TestFilterModel_MultiLineOrOverlongDetailStaysOnOneLine(t *testing.T) {
	items := []FilterItem{
		{Value: "a", Label: "alpha", Detail: "first line\nsecond line\nthird line"},
		{Value: "b", Label: "beta", Detail: strings.Repeat("wide ", 40)},
	}
	m := newFilterModel("t", items, "")
	next, _ := m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	m = next.(filterModel)

	view := m.View()
	if strings.Contains(view, "second line") {
		t.Errorf("a later line of the detail was drawn:\n%s", view)
	}
	if !strings.Contains(view, "first line") {
		t.Errorf("the detail's first line is missing:\n%s", view)
	}
	// title, input, blank, two rows, blank, help
	if lines := strings.Count(view, "\n") + 1; lines != 7 {
		t.Errorf("view is %d lines, want 7 (one per item):\n%s", lines, view)
	}
	for _, it := range items {
		label, detail := m.fit(it)
		if n := filterIndent + len([]rune(label)) + 2 + len([]rune(detail)); n > 40 {
			t.Errorf("row for %s is %d columns wide in a 40-column terminal", it.Label, n)
		}
	}

	m = filterPress(m, typed("third"))
	if len(m.filtered) != 1 || m.filtered[0].Value != "a" {
		t.Errorf("filtering by text on a hidden detail line found %v, want alpha", m.filtered)
	}
}

// A query wider than the terminal scrolls inside the input rather than
// running off the right edge with the cursor.
func TestFilterModel_QueryWiderThanTheTerminalStaysInView(t *testing.T) {
	const width = 20
	query := strings.Repeat("abcdefghij", 4) // 40 characters
	m := newFilterModel("t", []FilterItem{{Value: "x", Label: query}, {Value: "y", Label: "other"}}, query)
	next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
	m = next.(filterModel)

	shown := ansi.Strip(m.input.View())
	if n := len([]rune(shown)); n > width {
		t.Fatalf("input is %d columns wide in a %d-column terminal: %q", n, width, shown)
	}
	if !strings.Contains(shown, "hij") || strings.Contains(shown, "abcdefghijabcdefghijabc") {
		t.Errorf("input does not show the end of the query, where the cursor is: %q", shown)
	}
	if len(m.filtered) != 1 || m.filtered[0].Value != "x" {
		t.Errorf("filtered = %v, want the whole query still matched", m.filtered)
	}
}

// Shrinking the terminal with the cursor in the middle of a long query must
// re-cut the visible slice: the old, wider slice still holds the cursor, so
// nothing else would shorten it.
func TestFilterModel_ShrinkingTheTerminalKeepsTheCursorInView(t *testing.T) {
	query := strings.Repeat("abcdefghij", 4) // 40 characters
	m := newFilterModel("t", []FilterItem{{Value: "x", Label: query}}, query)
	next, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m = next.(filterModel)
	m.input.SetCursor(20)

	const width = 20
	next, _ = m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
	m = next.(filterModel)

	if got := m.input.Position(); got != 20 {
		t.Errorf("cursor moved to %d, want it left at 20", got)
	}
	if m.input.Value() != query {
		t.Errorf("query changed to %q", m.input.Value())
	}
	shown := ansi.Strip(m.input.View())
	if n := len([]rune(shown)); n > width {
		t.Fatalf("input is %d columns wide in a %d-column terminal: %q", n, width, shown)
	}

	// Widening again shows the whole query.
	next, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 12})
	m = next.(filterModel)
	if shown := ansi.Strip(m.input.View()); !strings.Contains(shown, query) {
		t.Errorf("widened input does not show the whole query: %q", shown)
	}
}

// Rows are budgeted in terminal columns: a wide character takes two, and a row
// counted in characters would overrun the terminal and be clipped unmarked.
func TestFilterModel_WideCharactersAreCutToTheTerminalWidth(t *testing.T) {
	const width = 40
	wide := strings.Repeat("語", 30) // 60 columns
	for _, it := range []FilterItem{
		{Value: "x", Label: "ab", Detail: wide},
		{Value: "x", Label: wide},
		{Value: "x", Label: wide, Detail: wide},
	} {
		m := newFilterModel("t", []FilterItem{it, {Value: "y", Label: "other"}}, "")
		next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 12})
		m = next.(filterModel)
		for _, line := range strings.Split(ansi.Strip(m.View()), "\n") {
			if !strings.Contains(line, "語") {
				continue
			}
			if w := ansi.StringWidth(line); w > width {
				t.Errorf("row is %d columns wide in a %d-column terminal: %q", w, width, line)
			}
			if !strings.HasSuffix(line, "…") {
				t.Errorf("cut row is not marked with an ellipsis: %q", line)
			}
		}
	}
}
