package tui

import (
	"strconv"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// The board titles its terminal's tab with what needs you, readable in any
// terminal: "attn · 3 need you", then "· chief" if the chief's desk waits on
// you, or "attn · chief replied" alone, then, last, what attn can't tell of:
// "· 1 unknown", "· can't see the chief". A tab cuts its title from the end, so
// what needs you is cut last. It is just "attn" while the counts can't be trusted
// (before the first board, or while the daemon is unreachable). The counts are
// the whole board's (model.Attention), agents only.
//
// The title is set with OSC 0 (icon and window), as tmux does: iTerm2 titles
// its tab from the icon title, which Bubble Tea's OSC 2 doesn't set. Bubble
// Tea doesn't keep it, so the board resends it on change and when it takes
// the terminal back from an agent, which tmux retitled meanwhile. The board
// pushes the title stack on start and pops it on exit: iTerm2 restores the
// old title; Ghostty ignores the stack and falls back to its default (the
// folder), so no stale count stays behind.

// The terminal's title stack sequences (XTWINOPS 22 and 23, Ps 0: icon and
// window titles).
const (
	pushTitle = "\x1b[22;0t"
	popTitle  = "\x1b[23;0t"
)

func (m Model) title() string {
	if !m.haveData || m.stale {
		return statusApp
	}
	t := statusApp
	attends := m.board.Attends()
	switch n := attends.NeedsYou; n {
	case 0:
	case 1:
		t += " · 1 needs you"
	default:
		t += " · " + strconv.Itoa(n) + " need you"
	}
	switch {
	case !m.chief.WaitsOnYou():
	case t == statusApp:
		_, because := m.chief.Desk.Counted()
		t += " · " + chiefWhy(because)
	default:
		t += " · chief"
	}
	if n := attends.Unknown; n > 0 {
		t += " · " + strconv.Itoa(n) + " unknown"
	}
	if m.chief.Unseen() {
		t += " · " + chiefUnseen
	}
	return t
}

// retitle titles the terminal from title, or returns nil when it is unchanged.
func (m *Model) retitle() tea.Cmd {
	t := m.title()
	if t == m.titled {
		return nil
	}
	m.titled = t
	return tea.Raw(ansi.SetIconNameWindowTitle(t))
}

// untitle clears the board's title on exit; empty if the board never titled
// its terminal.
func (m Model) untitle() string {
	if m.titled == "" {
		return ""
	}
	return ansi.SetIconNameWindowTitle("")
}

// titledAgain re-sends the board's last title after it gets its terminal back
// from another program; empty if it never titled it.
func (m Model) titledAgain() string {
	if m.titled == "" {
		return ""
	}
	return ansi.SetIconNameWindowTitle(m.titled)
}
