package tui

import (
	"context"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The Archived view (docs/ui.md) lists agents off the board, most recently
// archived first, one level in from the board: a opens it, Esc returns, and
// d opens an agent one level further. / searches as you type over titles,
// folders, goals and done-whens (the daemon matches). u restores the
// selected agent: the daemon resumes it while its process lives; otherwise
// picking it up is left to you.

type archivedView struct {
	open bool
	// list is the last fetch for the shown search (have); err is why the last
	// fetch failed, until one works.
	list model.Archived
	have bool
	err  string
	// cols are the column widths, sized to the unsearched view and only
	// widened during a search, so they stay put as you type.
	cols   archivedColumns
	search search
	// row is the selected row and start the first shown; selID is the selected
	// agent, which the selection follows across fetches.
	row, start int
	selID      string
}

// archivedMsg is a fetch of the Archived view for search.
type archivedMsg struct {
	search string
	list   model.Archived
	err    error
}

func (m Model) openArchived() (Model, tea.Cmd) {
	m.archived = archivedView{open: true}
	m.leaveChief()
	fetch := m.fetchArchived()
	return m, fetch
}

// fetchArchived fetches the Archived view alone for the shown search, or,
// if a fetch is in flight, queues exactly one more after it. Opening the view
// and typing a search need nothing else from the board.
func (m *Model) fetchArchived() tea.Cmd {
	if m.archivedFetching {
		m.archivedAgain = true
		return nil
	}
	m.archivedFetching = true
	ctx, api, words := m.ctx, m.api, m.archived.search.words()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		list, err := api.Archived(ctx, words)
		return archivedMsg{search: words, list: list, err: err}
	}
}

// onArchivedFetched takes in a view-only fetch, refreshes the palette, then
// makes the queued fetch if the view is still open.
func (m Model) onArchivedFetched(msg archivedMsg) (tea.Model, tea.Cmd) {
	m.archivedFetching = false
	m.onArchived(msg)
	m.refreshPalette()
	if !m.archivedAgain {
		return m, nil
	}
	m.archivedAgain = false
	if !m.archived.open {
		return m, nil
	}
	return m, m.fetchArchived()
}

// onArchived takes in an Archived fetch. Only a fetch for the shown search
// is shown (a newer one follows otherwise), but an unsearched fetch always
// sizes the columns, since it holds every agent.
func (m *Model) onArchived(msg archivedMsg) {
	if !m.archived.open {
		return
	}
	shown := msg.search == m.archived.search.words()
	switch {
	case msg.err != nil:
		if shown {
			m.archived.err = cleanErr(msg.err)
		}
	case shown:
		m.archived.list, m.archived.have, m.archived.err = cleanArchived(msg.list), true, ""
		m.sizeArchived(m.archived.list.Agents)
		m.followArchived()
	case msg.search == "":
		// The unsearched view, landing after a search began.
		m.sizeArchived(cleanArchived(msg.list).Agents)
	}
}

// sizeArchived sizes the columns to rows. During a search they only widen,
// so they never narrow or jump as you type.
func (m *Model) sizeArchived(rows []model.Agent) {
	cols := archivedColumnsOf(rows)
	if m.archived.search.on() {
		cols = cols.widest(m.archived.cols)
	}
	m.archived.cols = cols
}

// followArchived keeps the selection on the selected agent wherever the
// list moved it, or on its row once that agent is gone.
func (m *Model) followArchived() {
	rows := m.archived.list.Agents
	if i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.ID == m.archived.selID }); m.archived.selID != "" && i >= 0 {
		m.archived.row = i
	}
	m.archived.row = max(min(m.archived.row, len(rows)-1), 0)
	m.trackArchived()
}

// trackArchived records the agent under the cursor and scrolls it into view.
func (m *Model) trackArchived() {
	m.archived.selID = ""
	if a, ok := m.archivedSelected(); ok {
		m.archived.selID = a.ID
	}
	_, h := m.bodySize()
	m.archived.start, _ = rowStack.window(len(m.archived.list.Agents), h-archivedHeaderRows, m.archived.row, m.archived.start)
}

func (m Model) archivedSelected() (model.Agent, bool) {
	rows := m.archived.list.Agents
	if m.archived.row < len(rows) {
		return rows[m.archived.row], true
	}
	return model.Agent{}, false
}

// onArchivedKey handles a key in the Archived view: the search box while
// typing, then movement, search, in and out, then keys shared with the board.
func (m Model) onArchivedKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.archived.search.typing {
		return m.onArchivedSearchKey(msg)
	}
	k := msg.String()
	if k == keys.Esc {
		if m.archived.search.on() {
			m.archived.search.clear()
			return m, m.fetchArchived()
		}
		m.archived = archivedView{}
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewArchived, k); name {
	case keys.Back:
		m.archived = archivedView{}
		return m, nil
	case keys.Search:
		m.archived.search.start()
		return m, nil
	case keys.Details, keys.Transcript:
		if a, ok := m.archivedSelected(); ok {
			return m.openAgent(a, tabOpened(name))
		}
		return m, nil
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		_, h := m.bodySize()
		m.archived.row, m.archived.start = moved(name, m.archived.row, m.archived.start, len(m.archived.list.Agents), h-archivedHeaderRows)
		m.trackArchived()
		return m, nil
	default:
		return m.onSharedKey(name)
	}
}

// onArchivedSearchKey handles a key while typing a search; the list
// follows with its first match selected, and ↑ and ↓ still move.
func (m Model) onArchivedSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.archived.search.key(msg) {
	case typedWords:
		return m.searchArchived()
	case typedUp:
		m.archived.row--
	case typedDown:
		m.archived.row++
	case typedNothing:
		return m, nil
	}
	m.archived.row = max(min(m.archived.row, len(m.archived.list.Agents)-1), 0)
	m.trackArchived()
	return m, nil
}

// searchArchived searches for the typed words, selecting the first match
// when the list arrives.
func (m Model) searchArchived() (Model, tea.Cmd) {
	m.archived.row, m.archived.start, m.archived.selID = 0, 0, ""
	return m, m.fetchArchived()
}

// canPickUp reports whether a is yours to pick up: its process has ended
// and the daemon can't restore it, so resuming the conversation is left to
// you.
func canPickUp(a model.Agent) bool {
	return !live(a) && !slices.Contains(a.Actions, model.ActionResume)
}

// cleanArchived cleans every string of v that gets drawn.
func cleanArchived(v model.Archived) model.Archived {
	v.Search = clean(v.Search)
	agents := make([]model.Agent, len(v.Agents))
	for i, a := range v.Agents {
		agents[i] = cleanAgent(a)
	}
	v.Agents = agents
	return v
}
