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
// is known, and filterChrome the lines the roomy layout spends on everything
// else: title, input, blank, the "more" line above and below, blank, help.
const (
	filterRowsDefault = 12
	filterChrome      = 7
)

// filterLayout is how the view spends the terminal's height.
type filterLayout struct {
	rows int // items listed at once
	// roomy adds the blank lines and the "n more" markers. A terminal too
	// short for them drops them first, then the help line, then the title:
	// the input and the selected row are what must stay on screen.
	roomy, help, title bool
}

func (m filterModel) layout() filterLayout {
	switch h := m.height; {
	case h <= 0:
		return filterLayout{rows: filterRowsDefault, roomy: true, help: true, title: true}
	case h > filterChrome:
		return filterLayout{rows: h - filterChrome, roomy: true, help: true, title: true}
	default:
		l := filterLayout{title: h >= 3, help: h >= 4}
		l.rows = h - 1 // the input
		if l.title {
			l.rows--
		}
		if l.help {
			l.rows--
		}
		if l.rows < 1 {
			l.rows = 1
		}
		return l
	}
}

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
	width    int
	selected string
	done     bool
}

// rows is how many items fit on screen at once.
func (m filterModel) rows() int { return m.layout().rows }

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
		m.height, m.width = msg.Height, msg.Width
		// Give the input a viewport, so a query wider than the terminal
		// scrolls to keep the cursor in sight instead of running off the
		// edge. Room is kept for the prompt and the cursor itself.
		if w := msg.Width - len([]rune(m.input.Prompt)) - 1; w > 0 {
			m.input.Width = w
			// The input only re-cuts its visible slice when the cursor
			// leaves it, so send the cursor to the end and back: that cuts
			// the slice to the new width around where the cursor really is.
			pos := m.input.Position()
			m.input.CursorEnd()
			m.input.SetCursor(pos)
		}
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
	}
	// Everything else goes to the input — keys, and also a paste, which
	// arrives as a message of its own. Whatever changed the query, a new
	// query is a new list: start again from its first match.
	before := m.input.Value()
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if m.input.Value() != before {
		m.cursor, m.top = 0, 0
		m.refilter()
	}
	return m, cmd
}

func (m filterModel) View() string {
	l := m.layout()
	var lines []string
	if l.title {
		lines = append(lines, titleStyle.Render(m.title))
	}
	lines = append(lines, m.input.View())
	if l.roomy {
		lines = append(lines, "")
	}
	if len(m.filtered) == 0 {
		lines = append(lines, dimStyle.Render("  (no matches)"))
	}
	end := m.top + l.rows
	if end > len(m.filtered) {
		end = len(m.filtered)
	}
	if l.roomy && m.top > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("    ↑ %d more", m.top)))
	}
	for i := m.top; i < end; i++ {
		it := m.filtered[i]
		label, detail := m.fit(it)
		line := normalStyle.Render("    " + label)
		if i == m.cursor {
			line = selectedStyle.Render("  > " + label)
		}
		if detail != "" {
			line += "  " + dimStyle.Render(detail)
		}
		lines = append(lines, line)
	}
	if rest := len(m.filtered) - end; l.roomy && rest > 0 {
		lines = append(lines, dimStyle.Render(fmt.Sprintf("    ↓ %d more", rest)))
	}
	if l.help {
		if l.roomy {
			lines = append(lines, "")
		}
		lines = append(lines, dimStyle.Render("  type to filter • ↑/↓ move • enter select • esc cancel"))
	}
	return strings.Join(lines, "\n")
}

// filterIndent is the width of the marker column before each label.
const filterIndent = 4

// fit returns the item's label and detail as they are drawn: each row is one
// line of the terminal, which is what the window of rows is counted in. Only
// the first line of a detail is shown — the rest is still searched — and the
// row is cut to the terminal's width so it cannot wrap onto a second line.
func (m filterModel) fit(it FilterItem) (label, detail string) {
	label = it.Label
	detail, more, _ := strings.Cut(strings.TrimSpace(it.Detail), "\n")
	detail = strings.TrimSpace(detail)
	if more != "" {
		detail += " …"
	}
	if m.width <= 0 {
		return label, detail
	}
	room := m.width - filterIndent
	label = cutTo(label, room)
	room -= len([]rune(label)) + 2 // the gap before the detail
	if room < 2 {
		return label, ""
	}
	return label, cutTo(detail, room)
}

// cutTo shortens s to at most n characters, marking a cut with "…".
func cutTo(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:max(n, 0)])
	}
	return string(r[:n-1]) + "…"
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
