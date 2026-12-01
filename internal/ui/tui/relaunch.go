package tui

import (
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// A terminal that restarts (an update, a crash, a reboot) can bring the
// board back in its place through the program resume protocol (OSC 7577; Rex
// supports it). While the board runs, Bubble Tea reports the command that
// does (Opener.Relaunch: attn itself) to a terminal that gave the board a
// token (OSC7577_TOKEN), and again each time the board takes its terminal
// back from an agent shown in its place. Quitting clears it, so the terminal
// doesn't bring back a board the user closed; a signal (the terminal closing,
// a logout) leaves it. The daemon recovers the agents themselves.
//
// The token is the board's alone: it is gone from the board's environment
// once Bubble Tea has it (takeResumeToken), so nothing the board starts
// inherits it or is given it (environ), and no agent shown in the board's
// place or started from it can take the board's place in the terminal's
// record.

// programResume is the command the board reports for its terminal to bring
// it back with; nil without one and once quitting.
func (m Model) programResume() *tea.ProgramResume {
	if len(m.relaunch) == 0 || m.termBg.quitting {
		return nil
	}
	return &tea.ProgramResume{Args: m.relaunch}
}

// takeResumeToken is the environment Bubble Tea gets, the terminal's resume
// token included, having removed the token from the process's environment.
func takeResumeToken() []string {
	env := os.Environ()
	_ = os.Unsetenv(ansi.ProgramResumeTokenEnv) // a valid name: it can't fail
	return env
}
