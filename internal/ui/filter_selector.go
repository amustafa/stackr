package ui

import (
	"fmt"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

// FilterItem is one selectable row: Value is returned on select, Label is the
// primary text, Detail is dimmed secondary text (both are searchable).
type FilterItem struct {
	Value  string
	Label  string
	Detail string
}

// Matches reports whether every whitespace-separated term of q appears in the
// item's label or detail, ignoring case. Terms may match in any order, so
// "sync fix" finds "fix-sync-prompt".
func (it FilterItem) Matches(q string) bool {
	label, detail := strings.ToLower(it.Label), strings.ToLower(it.Detail)
	for _, term := range strings.Fields(strings.ToLower(q)) {
		if !strings.Contains(label, term) && !strings.Contains(detail, term) {
			return false
		}
	}
	return true
}

// filterRowsDefault is how many rows are listed before the terminal's height
// is known, and filterChrome the lines the view spends on everything else:
// title, input, blank, the "more" line above and below, blank, help.
const (
	filterRowsDefault = 12
	filterChrome      = 7
)

type filterModel struct {
	title    string
	input    textinput.Model
	all      []FilterItem
	filtered []FilterItem
	cursor   int
	// top is the index of the first listed row; the list is a window of at
	// most rows() rows so the filter input never scrolls off a short terminal.
	top      int
	height   int
	selected string
	done     bool
}

// rows is how many items fit on screen at once.
func (m filterModel) rows() int {
	if m.height <= 0 {
		return filterRowsDefault
	}
	if n := m.height - filterChrome; n > 1 {
		return n
	}
	return 1
}

// scroll moves the window so the cursor is inside it.
func (m *filterModel) scroll() {
	n := m.rows()
	if m.cursor < m.top {
		m.top = m.cursor
	}
	if m.cursor >= m.top+n {
		m.top = m.cursor - n + 1
	}
	if max := len(m.filtered) - n; m.top > max {
		m.top = max
	}
	if m.top < 0 {
		m.top = 0
	}
}

func (m filterModel) Init() tea.Cmd { return textinput.Blink }

func (m *filterModel) refilter() {
	q := m.input.Value()
	m.filtered = m.filtered[:0]
	for _, it := range m.all {
		if it.Matches(q) {
			m.filtered = append(m.filtered, it)
		}
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.scroll()
}

func (m filterModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.height = msg.Height
		m.scroll()
		return m, nil
	case tea.KeyMsg:
		switch msg.String() {
		case "enter":
			if len(m.filtered) > 0 {
				m.selected = m.filtered[m.cursor].Value
			}
			m.done = true
			return m, tea.Quit
		case "esc", "ctrl+c":
			m.done = true
			return m, tea.Quit
		case "up", "ctrl+p":
			if m.cursor > 0 {
				m.cursor--
			}
			m.scroll()
			return m, nil
		case "down", "ctrl+n":
			if m.cursor < len(m.filtered)-1 {
				m.cursor++
			}
			m.scroll()
			return m, nil
		}
		before := m.input.Value()
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		if m.input.Value() != before {
			// A new query is a new list: start again from its first match.
			m.cursor, m.top = 0, 0
			m.refilter()
		}
		return m, cmd
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m filterModel) View() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.title))
	b.WriteString("\n")
	b.WriteString(m.input.View())
	b.WriteString("\n\n")
	if len(m.filtered) == 0 {
		b.WriteString(dimStyle.Render("  (no matches)") + "\n")
	}
	end := m.top + m.rows()
	if end > len(m.filtered) {
		end = len(m.filtered)
	}
	if m.top > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("    ↑ %d more", m.top)) + "\n")
	}
	for i := m.top; i < end; i++ {
		it := m.filtered[i]
		line := "    " + it.Label
		if i == m.cursor {
			line = selectedStyle.Render("  > " + it.Label)
		} else {
			line = normalStyle.Render(line)
		}
		if it.Detail != "" {
			line += "  " + dimStyle.Render(it.Detail)
		}
		b.WriteString(line + "\n")
	}
	if rest := len(m.filtered) - end; rest > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf("    ↓ %d more", rest)) + "\n")
	}
	b.WriteString(dimStyle.Render("\n  type to filter • ↑/↓ move • enter select • esc cancel"))
	return b.String()
}

func newFilterModel(title string, items []FilterItem, query string) filterModel {
	ti := textinput.New()
	ti.Placeholder = "filter…"
	ti.SetValue(query)
	ti.CursorEnd()
	ti.Focus()
	m := filterModel{title: title, input: ti, all: items}
	m.refilter()
	return m
}

// FilterSelect presents a searchable selector and returns the chosen Value.
// With a single item it returns immediately. Empty list is an error.
func FilterSelect(title string, items []FilterItem) (string, error) {
	return FilterSelectFrom(title, items, "")
}

// FilterSelectFrom is FilterSelect with the filter already holding query, as
// if the user had typed it. A non-empty query always shows the selector, even
// when it narrows the list to one item: the user named a pattern, not an item,
// and gets to see what it matched before anything is chosen.
func FilterSelectFrom(title string, items []FilterItem, query string) (string, error) {
	if len(items) == 0 {
		return "", fmt.Errorf("no items to select from")
	}
	if len(items) == 1 && query == "" {
		return items[0].Value, nil
	}
	m := newFilterModel(title, items, query)
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr))
	res, err := p.Run()
	if err != nil {
		return "", fmt.Errorf("selector error: %w", err)
	}
	final := res.(filterModel)
	if final.selected == "" {
		return "", ErrCancelled
	}
	return final.selected, nil
}
