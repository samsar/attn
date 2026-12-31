package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Switching views (docs/ui.md, Navigation): the board, Agents, Hosts, the
// chief's view, the chief's memory, Search and the library are the top-level
// views, each a key (1 to 7 by default) acting on them and in Archived, never
// in an agent's view, where the numbers pick its tabs, nor while you type,
// where no binding acts. Switching stacks no history: Esc from any but the
// board goes to the board. Each keeps its own state for the board's run
// (memory's search, notes and selection; Agents', Search's and the library's
// search and selection; the chief view's and Hosts' selection), and the rule
// under the app bar names them, each after its key (pathRule).

// topViews are the top-level views, in the order the rule names them, each
// with the binding that switches to it.
var topViews = []struct{ name, binding string }{
	{viewBoard, keys.ViewBoard}, {viewAgents, keys.ViewAgents}, {viewHosts, keys.ViewHosts}, {viewChief, keys.ViewChief}, {memoryRow, keys.ViewMemory},
	{viewSearch, keys.ViewSearch}, {viewLibrary, keys.ViewLibrary},
}

// topView is the top-level view shown, or the one the view shown one level
// in was opened from: an agent's view from the chief's, Archived from the
// board.
func (m Model) topView() string {
	switch {
	case m.agentsView.open:
		return viewAgents
	case m.chiefOpen && m.mem.open:
		return memoryRow
	case m.chiefOpen:
		return viewChief
	case m.hostView.open:
		return viewHosts
	case m.said.open:
		return viewSearch
	case m.library.open:
		return viewLibrary
	}
	return viewBoard
}

// topViewShown is the top-level view shown, or "" one level in (Archived,
// an agent's view, a host's agents or details, a task's page or the desk's, a
// conversation opened from Search, an item of the library).
func (m Model) topViewShown() string {
	if m.open.id != "" || m.archived.open || m.chiefOpen && m.chiefIn != chiefCards || m.hostView.open && m.hostView.level != hostsLevel || m.said.open && m.said.reading() ||
		m.library.open && m.library.reading() {
		return ""
	}
	return m.topView()
}

// openBoard switches to the board, closing whatever is open over it;
// the other top-level views keep their state for the next switch to them.
func (m Model) openBoard() (Model, tea.Cmd) {
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.track()
	return m, closed
}

// leaveViews takes the top-level views beside the board off the screen
// (Agents, the chief's view, memory, Hosts, Search and the library), each
// keeping its state, but for a task's page and the desk's, a conversation
// opened from Search and an item of the library, which close.
func (m *Model) leaveViews() {
	m.agentsView.open, m.chiefOpen, m.mem.open, m.hostView.open, m.said.open, m.library.open = false, false, false, false, false, false
	m.said.read, m.said.of = transcriptView{}, model.FoundConversation{}
	m.library.read = itemView{}
	m.chiefUp()
}

// viewNames are the top-level views' names as the rule says them in full,
// each after its key's cap (none for a view whose key is unbound, or answers the
// card shown).
func (m Model) viewNames() (names, caps []string) {
	answers := chiefCard{}
	if m.onCards() {
		answers, _ = m.cardSelected()
	}
	for _, v := range topViews {
		k := m.keys.cap(v.binding)
		if choiceKey(answers, k) > 0 {
			k = "" // it answers the chief here
		}
		names, caps = append(names, v.name), append(caps, k)
	}
	return names, caps
}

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
