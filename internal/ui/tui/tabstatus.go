package tui

import (
	"strconv"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The board's tab shows what needs you through the program status protocol
// (OSC 7501): blocked with a count while any agent needs you, else idle. It
// is sent only to a terminal that answers the startup probe (iTerm2 3.7.5+);
// Ghostty and tmux don't answer and drop the probe.
//
// Bubble Tea resends the status whenever it changes. It stays on the tab
// while an agent is shown in the board's place, where tmux's status line
// keeps the count, and on exit, where putBack clears it.

const statusApp = "attn"

// tabStatus is the status for the board's tab, or nil while the terminal
// hasn't answered the probe, before the first board, and while the daemon is
// unreachable. The count is the whole board's, whatever a search shows, and the
// one tmux's status line has (model.Attention). Agents attn can't tell of never
// block the tab: the title names them.
func (m Model) tabStatus() *tea.ProgramStatus {
	if !m.termShowsStatus || !m.haveData || m.stale {
		return nil
	}
	n := m.board.Attends().NeedsYou
	if n == 0 {
		return &tea.ProgramStatus{State: tea.ProgramStateIdle, App: statusApp}
	}
	return &tea.ProgramStatus{State: tea.ProgramStateBlocked, App: statusApp, Message: needYou(n)}
}

func needYou(n int) string {
	if n == 1 {
		return "1 agent needs you"
	}
	return strconv.Itoa(n) + " agents need you"
}

// clearTabStatus is the sequence that clears the board's status from its tab
// on exit; empty for a terminal that never answered the probe.
func (m Model) clearTabStatus() string {
	if !m.termShowsStatus {
		return ""
	}
	return ansi.ClearProgramStatus
}
