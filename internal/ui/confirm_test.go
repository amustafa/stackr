package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Ctrl-C must be told apart from "no": callers stop the whole operation on
// it instead of moving on to the next question.
func TestConfirmModel_CtrlCIsAnInterruptNotANo(t *testing.T) {
	cases := []struct {
		name                  string
		key                   tea.KeyMsg
		accepted, interrupted bool
	}{
		{"y", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}, true, false},
		{"enter", tea.KeyMsg{Type: tea.KeyEnter}, true, false},
		{"n", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}, false, false},
		{"esc", tea.KeyMsg{Type: tea.KeyEsc}, false, false},
		{"ctrl+c", tea.KeyMsg{Type: tea.KeyCtrlC}, false, true},
	}
	for _, tc := range cases {
		next, cmd := confirmModel{prompt: "?"}.Update(tc.key)
		m := next.(confirmModel)
		if cmd == nil || !m.done {
			t.Errorf("%s: prompt did not finish", tc.name)
		}
		if m.accepted != tc.accepted || m.interrupted != tc.interrupted {
			t.Errorf("%s: accepted=%v interrupted=%v, want %v and %v", tc.name, m.accepted, m.interrupted, tc.accepted, tc.interrupted)
		}
	}
}

// A question wider than the terminal must be wrapped by the view, with real
// newlines. The renderer erases a frame by counting its newlines; a row the
// terminal wrapped on its own is left behind, under the next question.
func TestConfirmModel_LongPromptIsWrappedToTheTerminalWidth(t *testing.T) {
	prompt := "Delete feature-with-a-long-name? — PR #12 was closed without merging; its commits are NOT on main"
	m := confirmModel{prompt: prompt, width: 40}

	lines := strings.Split(m.View(), "\n")
	if len(lines) < 2 {
		t.Fatalf("view is one line of %d columns in a 40-column terminal:\n%q", lipgloss.Width(m.View()), m.View())
	}
	for _, line := range lines {
		if w := lipgloss.Width(line); w >= 40 {
			t.Errorf("line is %d columns wide, want under 40: %q", w, line)
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(ansi.Strip(m.View())), " "), "NOT on main [y/n]") {
		t.Errorf("wrapped view lost part of the question:\n%s", m.View())
	}
}

// An answered question stays on screen as its own line, so the next one is
// drawn below it instead of over it.
func TestConfirmModel_AnsweredPromptEndsItsLine(t *testing.T) {
	cases := []struct {
		key  tea.KeyMsg
		want string
	}{
		{tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")}, "Delete x? yes"},
		{tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")}, "Delete x? no"},
		{tea.KeyMsg{Type: tea.KeyCtrlC}, "Delete x? cancelled"},
	}
	for _, tc := range cases {
		next, _ := confirmModel{prompt: "Delete x?", width: 80}.Update(tc.key)
		view := next.(confirmModel).View()
		if !strings.HasSuffix(view, "\n") {
			t.Errorf("%s: answered view does not end its line: %q", tc.want, view)
		}
		if got := strings.TrimSpace(ansi.Strip(view)); got != tc.want {
			t.Errorf("answered view = %q, want %q", got, tc.want)
		}
	}
}

func TestConfirmModel_TracksTerminalResize(t *testing.T) {
	next, _ := confirmModel{prompt: "?", width: 80}.Update(tea.WindowSizeMsg{Width: 30, Height: 10})
	if got := next.(confirmModel).width; got != 30 {
		t.Errorf("width = %d after a resize to 30", got)
	}
}
