package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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
