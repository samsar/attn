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
// folders, goals, done-whens and what was said in the agents' conversations
// (the daemon matches): t on an agent found by what was said opens its
// transcript at the message. u restores the
// selected agent: the daemon resumes it while its process lives; otherwise
// picking it up is left to you.

type archivedView struct {
	open bool
	// list is the last fetch for the shown search (have); err is why the last
	// fetch failed, until one works.
	list model.Archived
	have bool
	err  string
	// all is the agents of the last fetch without a search, which size the
	// columns beside those shown, so they stay put as you type a search.
	all    []model.Agent
	search search
	// table is the selection, which follows the agent selected (its key)
	// across fetches, and scrolling.
	table tableState
}

// archivedMsg is a fetch of the Archived view for search.
type archivedMsg struct {
	search string
	list   model.Archived
	err    error
}

func (m Model) openArchived() (Model, tea.Cmd) {
	m.archived = archivedView{open: true}
	m.leaveViews()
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
	if msg.err == nil && msg.search == "" {
		m.archived.all = cleanArchived(msg.list).Agents
	}
	switch {
	case msg.err != nil:
		if shown {
			m.archived.err = cleanErr(msg.err)
		}
	case shown:
		m.archived.list, m.archived.have, m.archived.err = cleanArchived(msg.list), true, ""
		m.followArchived()
	}
}

// followArchived keeps the selection on the selected agent wherever the
// list moved it, or on its row once that agent is gone, and records the
// agent it is on.
func (m *Model) followArchived() {
	t, s := m.archivedTable(), &m.archived.table
	t.pick(s, t.at(*s, t.shown(*s)))
}

func (m Model) archivedSelected() (model.Agent, bool) {
	agents := m.archived.list.Agents
	if len(agents) == 0 {
		return model.Agent{}, false
	}
	s := m.archived.table
	if s.key != "" {
		if i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.ID == s.key }); i >= 0 {
			return agents[i], true
		}
	}
	return agents[max(min(s.row, len(agents)-1), 0)], true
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
		a, ok := m.archivedSelected()
		if !ok {
			return m, nil
		}
		if said, ok := m.archived.list.Said[a.ID]; ok && name == keys.Transcript {
			return m.openAgentAt(a, tabTranscript, &said, m.archived.list.Search)
		}
		return m.openAgent(a, tabOpened(name))
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		_, h := m.bodySize()
		m.archivedTable().move(&m.archived.table, name, h)
		return m, nil
	default:
		return m.onSharedKey(name)
	}
}

// onArchivedSearchKey handles a key while typing a search; the list
// follows with its first match selected, and ↑ and ↓ still move.
func (m Model) onArchivedSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	_, h := m.bodySize()
	switch m.archived.search.key(msg) {
	case typedWords:
		return m.searchArchived()
	case typedUp:
		m.archivedTable().move(&m.archived.table, keys.MoveUp, h)
	case typedDown:
		m.archivedTable().move(&m.archived.table, keys.MoveDown, h)
	case typedNothing:
	}
	return m, nil
}

// searchArchived searches for the typed words, selecting the first match
// when the list arrives.
func (m Model) searchArchived() (Model, tea.Cmd) {
	m.archived.table = tableState{}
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
	v.Agents, v.Note = agents, clean(v.Note)
	said := make(map[string]model.SaidLine, len(v.Said))
	for id, s := range v.Said {
		said[id] = cleanSaid(s)
	}
	v.Said = said
	return v
}
