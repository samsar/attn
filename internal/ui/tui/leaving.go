package tui

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The narrow board's selection moves by itself when the selected agent leaves its
// column (stay, follow) or the board. A key on its way as that happens was meant for
// the agent that left, so for a moment those that act on the selected one do nothing,
// and the last line says what moved. Moving works throughout, and doesn't end the
// pause: the key after it may have been meant for a list as it was too.

const (
	// leavePause is how long keys that act on the selected agent do nothing: a
	// screen's way to a phone, and the time to see it change.
	leavePause = 1500 * time.Millisecond
	// leaveSaid is how long the last line says what moved, unless a key ends it.
	leaveSaid = 4 * time.Second
)

// leaving is the agent the selection left by itself. It is said, and keys pause, from
// when the narrow board shows with nothing over it (gen is 0 until then).
type leaving struct {
	id, title string
	words     string
	until     time.Time
	gen       int
	// ignored is the key, or the tap, that did nothing.
	ignored string
}

// leftMsg ends what the last line says of the agent of that gen.
type leftMsg struct{ gen int }

// leaves notes that the selection is no longer on a, which it was on by your doing.
func (m *Model) leaves(a model.Agent) {
	if m.narrow() && a.ID != "" && m.selID != a.ID {
		m.left = &leaving{id: a.ID, title: a.Title}
	}
}

// startPause starts the pause for an agent that left, once the narrow board shows.
func (m *Model) startPause() tea.Cmd {
	if m.left == nil || m.left.gen > 0 || !m.narrowBoard() || m.overlaid() {
		return nil
	}
	l := *m.left
	l.words, l.until = m.whereWent(l.id), m.clock().Add(leavePause)
	return m.sayLeft(l)
}

func (m *Model) sayLeft(l leaving) tea.Cmd {
	m.leftGen++
	l.gen = m.leftGen
	m.left = &l
	return m.later(leaveSaid, leftMsg{gen: l.gen})
}

// whereWent is what became of the agent id, which was selected.
func (m Model) whereWent(id string) string {
	switch col, _, ok := m.find(id); {
	case ok && col != m.col:
		return "went to " + m.board.Columns[col].Label
	case ok:
		return "left and came back"
	case m.search.on():
		return "no longer matches"
	}
	return "left the board"
}

// paused reports whether keys that act on the selected agent do nothing now.
func (m Model) paused() bool {
	return m.left != nil && m.left.gen > 0 && m.narrowBoard() && m.clock().Before(m.left.until)
}

// actsOnSelected reports whether the binding name acts on the selected agent, opening
// it among that.
func (m Model) actsOnSelected(name string) bool {
	switch name {
	case keys.Details, keys.Transcript, keys.GoToTab, keys.OpenTab, keys.Split, keys.Shell, model.ActionResume:
		return true
	}
	return slices.ContainsFunc(m.actions, func(a model.Action) bool { return a.Name == name })
}

// ignore says that pressed did nothing, and what moved.
func (m Model) ignore(pressed string) (tea.Model, tea.Cmd) {
	l := *m.left
	l.ignored = pressed
	cmd := m.sayLeft(l)
	return m, cmd
}

// leftLine is what the last line says of the agent that left, w cells at most, or "".
func (m Model) leftLine(w int) string {
	if m.left == nil || m.left.gen == 0 || !m.narrowBoard() {
		return ""
	}
	before, style := "“", fg(m.pal.text)
	if m.left.ignored != "" {
		before, style = m.left.ignored+" did nothing: “", fg(m.pal.stuck)
	}
	after := "” " + m.left.words
	room := max(w-ansi.StringWidth(before)-ansi.StringWidth(after), 4)
	return cut(style.Render(before+ansi.Truncate(m.left.title, room, "…")+after), w)
}
