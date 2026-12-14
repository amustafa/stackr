package ui

import (
	"errors"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/term"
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
	// width is the terminal's width in columns; 0 when not yet known.
	width int
}

func (m confirmModel) Init() tea.Cmd {
	return func() tea.Msg { return nil }
}

func (m confirmModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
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

// View wraps the question itself rather than leaving it to the terminal. The
// renderer erases the previous frame by counting the newlines in it, so a
// question the terminal wrapped onto a second row would leave that row on
// screen — under the next question, where it reads as part of it.
//
// Once answered, the question stays as a line of its own with the answer
// beside it, and whatever is printed next starts below it.
func (m confirmModel) View() string {
	suffix := " [y/n] "
	if m.done {
		switch {
		case m.interrupted:
			suffix = " cancelled"
		case m.accepted:
			suffix = " yes"
		default:
			suffix = " no"
		}
	}
	text := titleStyle.Render(m.prompt) + normalStyle.Render(suffix)
	// One column short of the edge: a line that exactly fills the row makes
	// some terminals wrap the cursor onto the next one.
	if m.width > 1 {
		text = lipgloss.NewStyle().Width(m.width - 1).Render(text)
	}
	if m.done {
		text += "\n"
	}
	return text
}

// Confirm presents an interactive yes/no prompt.
// Returns true for y/enter, false for n/esc, and ErrInterrupted for Ctrl-C.
func Confirm(prompt string) (bool, error) {
	m := confirmModel{prompt: prompt}
	// Known before the first frame, so even that one is wrapped correctly;
	// the program reports the size (and later resizes) itself after that.
	if w, _, err := term.GetSize(os.Stderr.Fd()); err == nil {
		m.width = w
	}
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
