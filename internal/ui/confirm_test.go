package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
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
