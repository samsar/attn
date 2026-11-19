package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
)

// Switching views (docs/ui.md, Navigation): the board, the chief's view and
// the chief's memory are the top-level views, each a key (1, 3 and 4 by
// default) acting on them and in Archived, never in an agent's view, where
// the numbers pick its tabs, nor while you type, where no binding acts.
// Switching stacks no history: Esc from the chief's view or memory goes to
// the board. Each keeps its own state for the board's run (memory's search,
// notes and selection; the chief view's selection), and the rule under the
// app bar names them (pathRule).

// topViews are the top-level views, in the order the rule names them.
var topViews = []string{viewBoard, viewChief, memoryRow}

// topView is the top-level view shown, or the one the view shown one level
// in was opened from: an agent's view from the chief's, Archived from the
// board.
func (m Model) topView() string {
	switch {
	case m.chiefOpen && m.mem.open:
		return memoryRow
	case m.chiefOpen:
		return viewChief
	}
	return viewBoard
}

// topViewShown is the top-level view shown, or "" one level in (Archived,
// an agent's view).
func (m Model) topViewShown() string {
	if m.open.id != "" || m.archived.open {
		return ""
	}
	return m.topView()
}

// openBoard switches to the board, closing whatever is open over it; the
// chief's view and memory keep their state for the next switch to them.
func (m Model) openBoard() (Model, tea.Cmd) {
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveChief()
	m.track()
	return m, closed
}

// leaveChief takes the chief's view and memory off the screen, each keeping
// its state.
func (m *Model) leaveChief() { m.chiefOpen, m.mem.open = false, false }

// viewRowKey is the binding a palette row for a view names: name, the
// view's own key, where it acts; else back, where back goes to that view;
// else none.
func (m Model) viewRowKey(name string, back bool) string {
	switch {
	case m.keyHere(name) != "":
		return name
	case back:
		return keys.Back
	}
	return ""
}
