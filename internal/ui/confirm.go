package ui

import (
	"errors"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
)

// ErrInterrupted is returned by a prompt the user left with Ctrl-C. It is not
// an answer: Ctrl-C means "stop what you are doing", where n and esc mean "no
// to this question, carry on".
var ErrInterrupted = errors.New("interrupted")

type confirmModel struct {
	prompt      string
	accepted    bool
	interrupted bool
	done        bool
}

func (m confirmModel) Init() tea.Cmd {
	return func() tea.Msg { return nil }
}

func (m confirmModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "y", "Y", "enter":
			m.accepted = true
			m.done = true
			return m, tea.Quit
		case "n", "N", "esc":
			m.done = true
			return m, tea.Quit
		case "ctrl+c":
			m.interrupted = true
			m.done = true
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m confirmModel) View() string {
	return titleStyle.Render(m.prompt) + normalStyle.Render(" [y/n] ")
}

// Confirm presents an interactive yes/no prompt.
// Returns true for y/enter, false for n/esc, and ErrInterrupted for Ctrl-C.
func Confirm(prompt string) (bool, error) {
	m := confirmModel{prompt: prompt}
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr))
	result, err := p.Run()
	if err != nil {
		return false, fmt.Errorf("confirm error: %w", err)
	}
	final := result.(confirmModel)
	if final.interrupted {
		return false, ErrInterrupted
	}
	return final.accepted, nil
}
