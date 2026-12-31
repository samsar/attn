package tui

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Agents, a top-level view beside the board, opened by its key (2 by
// default) or the palette's Agents (docs/ui.md, Agents): every agent the
// board shows, on every host, in one table in a box, in the board's
// attention order. A host's agents, one level into Hosts, are the same
// table but for its HOST column. A row takes the board's keys (Enter, d,
// t, o, b, s, the actions, N); / searches the table as you type, its title,
// Claude's title, its folder and its host; Esc clears a search kept, then
// goes back. T, W, H, S, A and C sort it by a column, again the other way,
// and 0 puts it back in attention order. Switching away keeps the agent
// selected, the search and the sort; a host's agents keep their sort from
// host to host.

// viewAgents is the palette's row that opens Agents, and its name in the
// rule.
const viewAgents = "agents"

// agentsView is Agents, kept for the board's run: whether it shows, and
// its table's selection and search.
type agentsView struct {
	open  bool
	table tableState
}

// Agents' columns: the widest a host, folder, harness and model grow, and
// the narrowest a title and what is going on are cut to.
const (
	maxAgentHostWidth = 16
	maxHarnessWidth   = 10
	maxModelWidth     = 18
	minAgentText      = 18
)

// claudeModel is a Claude model id: its family, version and the date it
// may end in (claude-opus-4-1-20250805).
var claudeModel = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)

// modelWords is a model as MODEL says it: a Claude id as its family and
// version, opus 5.5 for claude-opus-5-5; any other as it is. The agent's
// view says the id whole.
func modelWords(id string) string {
	m := claudeModel.FindStringSubmatch(id)
	switch {
	case m == nil:
		return id
	case m[3] == "":
		return m[1] + " " + m[2]
	}
	return m[1] + " " + m[2] + "." + m[3]
}

// agentsItem is the palette's row that opens Agents, showing key's key.
func (Model) agentsItem(key string) paletteItem {
	it := newItem(kindView, viewAgents, "Agents", key, viewSynonyms[viewAgents])
	it.detail = "every agent on every host, in one table"
	return it
}

// openAgents switches to Agents, its selection and search as you left
// them; there already, it does nothing. It reads nothing: the board's
// refresh reads the agents.
func (m Model) openAgents() (Model, tea.Cmd) {
	if m.topViewShown() == viewAgents {
		return m, nil
	}
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.agentsView.open = true
	return m, closed
}

// everyAgent is Agents' table: the board's agents in its order, their
// hosts shown while some runs off this Mac.
func (m Model) everyAgent() table[model.Agent] {
	rows := m.boardOrder()
	t := m.agentsTable(rows, slices.ContainsFunc(rows, model.Agent.Remote))
	t.empty = m.noAgents(m.agentsView.table.search, "no agents yet", startsOne)
	return t
}

// What N does, as a table of agents with none to show says it, but for a
// sign-in (signsInWords).
const (
	startsOne = "starts one"
	logsIn    = "logs in there"
	showsKeys = "shows both, and asks"
)

// noAgents is what a table of agents says with none to show: that its
// search s matches none, or that the board's search kept does, else none,
// and what N does, "" where it starts none.
func (m Model) noAgents(s search, none, starts string) string {
	switch {
	case s.on():
		return "no agents match “" + strings.TrimSpace(s.words()) + "”"
	case m.searched():
		return "no agents match the board's search"
	}
	if says := m.keys.says(keys.New, starts); starts != "" && says != "" {
		return none + ": " + says
	}
	return none
}

// agentsTable is rows as a table of agents: TITLE, STATE, HOST (with
// host), FOLDER, NOW, HARNESS, MODEL, CONTEXT, SINCE and AGE; zen keeps
// TITLE, STATE, HOST, NOW and SINCE. On a narrow screen AGE goes first,
// then HARNESS, MODEL, HOST, FOLDER and CONTEXT; TITLE and NOW share what
// is left. A search reads the title, Claude's, the folder and the host.
// TITLE, FOLDER and HOST sort A to Z first; SINCE, AGE and CONTEXT the
// longest, oldest and fullest first, a context attn can't tell last.
func (m Model) agentsTable(rows []model.Agent, host bool) table[model.Agent] {
	st := m.pal.styles()
	text := st.text
	subtle := st.subtle
	faint := st.faint
	hostOf := func(a model.Agent) string { return cmp.Or(a.Host, model.HostLocal) }
	cols := []column[model.Agent]{
		{header: "TITLE", width: flexFrom(minAgentText), zen: true, name: true, slim: slimText, cell: func(a model.Agent) string { return m.titleText(a, text, lipgloss.Width(a.Title)+2) },
			within: func(a model.Agent, w int) string { return m.titleText(a, text, w) },
			by:     keys.SortTitle, sort: func(a, b model.Agent) int { return foldCompare(a.Title, b.Title) }},
		{header: "STATE", width: fitUpTo(0), zen: true, slim: slimLead, cell: func(a model.Agent) string {
			return m.statusStyle(a.Display.Token).Render(a.Display.Glyph + " " + a.Display.Label)
		}, brief: m.stateGlyph},
	}
	if host {
		cols = append(cols, column[model.Agent]{header: "HOST", width: fitUpTo(maxAgentHostWidth), zen: true, drop: 4, cell: func(a model.Agent) string {
			return subtle.Render(hostOf(a))
		}, by: keys.SortHost, sort: func(a, b model.Agent) int { return foldCompare(hostOf(a), hostOf(b)) }})
	}
	cols = append(cols,
		column[model.Agent]{header: "FOLDER", width: fitUpTo(maxFolderWidth), drop: 5, cell: func(a model.Agent) string { return subtle.Render(a.Folder) },
			by: keys.SortFolder, sort: func(a, b model.Agent) int { return foldCompare(a.Folder, b.Folder) }},
		column[model.Agent]{header: "NOW", width: flexFrom(minAgentText), zen: true, most: 2, cell: m.detailText},
		column[model.Agent]{header: "HARNESS", width: fitUpTo(maxHarnessWidth), drop: 2, cell: func(a model.Agent) string { return subtle.Render(a.Harness) }},
		column[model.Agent]{header: "MODEL", width: fitUpTo(maxModelWidth), drop: 3, cell: func(a model.Agent) string {
			if a.Model == "" {
				return faint.Render("–")
			}
			return subtle.Render(modelWords(a.Model))
		}},
		column[model.Agent]{header: "CONTEXT", width: fitUpTo(0), right: true, drop: 6, cell: func(a model.Agent) string {
			if !showsContext(a) {
				return faint.Render("–")
			}
			return m.contextText(a.Context, meterForm{})
		}, by: keys.SortContext, down: true, sort: func(a, b model.Agent) int { return cmp.Compare(a.Context.UsedPercent, b.Context.UsedPercent) },
			unknown: func(a model.Agent) bool { return !showsContext(a) || a.Context == nil }},
		column[model.Agent]{header: "SINCE", width: fitUpTo(0), right: true, zen: true, slim: slimEnd, cell: func(a model.Agent) string {
			return subtle.Render(model.FormatSince(m.now.Sub(a.Since)))
		}, by: keys.SortSince, down: true, sort: func(a, b model.Agent) int { return b.Since.Compare(a.Since) },
			unknown: func(a model.Agent) bool { return a.Since.IsZero() }},
		column[model.Agent]{header: "AGE", width: fitUpTo(0), right: true, drop: 1, cell: func(a model.Agent) string {
			if a.CreatedAt.IsZero() {
				return faint.Render("–")
			}
			return faint.Render(model.FormatSince(m.now.Sub(a.CreatedAt)))
		}, by: keys.SortAge, down: true, sort: func(a, b model.Agent) int { return b.CreatedAt.Compare(a.CreatedAt) },
			unknown: func(a model.Agent) bool { return a.CreatedAt.IsZero() }},
	)
	return table[model.Agent]{
		title: viewAgents, cols: cols, rows: rows, slim: m.narrow(), zen: m.zen(), pal: m.pal,
		key: func(a model.Agent) string { return a.ID },
		text: func(a model.Agent) string {
			return strings.Join([]string{a.Title, a.SessionTitle, a.Cwd, a.Folder, a.Host}, "\n")
		},
	}
}

// stateGlyph is a's state as its glyph alone.
func (m Model) stateGlyph(a model.Agent) string {
	return m.statusStyle(a.Display.Token).Render(a.Display.Glyph)
}

// foldCompare orders a and b as words, whatever their case, without allocating
// on ASCII strings.
func foldCompare(a, b string) int {
	n := min(len(a), len(b))
	for i := range n {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			return strings.Compare(strings.ToLower(a[i:]), strings.ToLower(b[i:]))
		}
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(len(a), len(b))
}

// sorts are the bindings that sort a table of agents, in the order the
// palette lists them; sort_off puts it back in attention order.
var sorts = []string{keys.SortTitle, keys.SortFolder, keys.SortHost, keys.SortSince, keys.SortAge, keys.SortContext, keys.SortOff}

// sortAgents sorts the table of agents shown as binding name asks, the
// selection staying on its agent; a column it doesn't show at all (HOST,
// where every agent is on one host) says so.
func (m *Model) sortAgents(name string) {
	t, s, ok := m.agentList()
	if !ok {
		return
	}
	by := name
	if name == keys.SortOff {
		by = ""
	}
	if !t.sortBy(s, by) {
		m.addToast(toastInfo, "No HOST column to sort by: every agent here is on one host")
	}
}

// agentList is the table of agents shown, Agents' or a host's, and its
// state, an agent's view open over it or not; ok false where neither
// shows.
func (m *Model) agentList() (table[model.Agent], *tableState, bool) {
	switch {
	case m.agentsView.open:
		return m.everyAgent(), &m.agentsView.table, true
	case m.hostView.open && m.hostView.level == hostAgentsLevel:
		return m.hostAgents(), &m.hostView.agents, true
	}
	return table[model.Agent]{}, nil, false
}

// onAgentsKey handles a key in Agents, back going to the board.
func (m Model) onAgentsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return m.onAgentListKey(msg, (*Model).leaveViews)
}

// onAgentListKey handles a key on a table of agents: its search while you
// type it; Esc clearing a search kept, else going back, as the back key
// does; moving; d and t into the agent's view; the rest as on the board
// (Enter, o, b, s, the actions, N, the view keys, the keys).
func (m Model) onAgentListKey(msg tea.KeyPressMsg, back func(*Model)) (tea.Model, tea.Cmd) {
	t, s, _ := m.agentList()
	_, h := m.bodySize()
	if s.search.typing {
		switch s.search.key(msg) {
		case typedWords:
			if s.search.on() {
				s.start = 0
				t.pick(s, 0)
			}
		case typedUp:
			t.move(s, keys.MoveUp, h)
		case typedDown:
			t.move(s, keys.MoveDown, h)
		case typedNothing:
		}
		return m, nil
	}
	k := msg.String()
	if k == keys.Esc {
		if s.search.on() {
			s.search.clear()
		} else {
			back(&m)
		}
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewAgents, k); name {
	case keys.Back:
		back(&m)
	case keys.Search:
		s.search.start()
	case keys.Details, keys.Transcript:
		if a, ok := t.selected(*s); ok {
			return m.openAgent(a, tabOpened(name))
		}
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		t.move(s, name, h)
	case keys.SortTitle, keys.SortFolder, keys.SortHost, keys.SortSince, keys.SortAge, keys.SortContext, keys.SortOff:
		m.sortAgents(name)
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

// pasteInList pastes into a table of agents' search while you type it,
// the first match selected; elsewhere it drops it.
func (m *Model) pasteInList(text string) {
	t, s, ok := m.agentList()
	if ok && s.search.typing && s.search.paste(text) && s.search.on() {
		s.start = 0
		t.pick(s, 0)
	}
}

// listMatches is what the status bar says of a table of agents while you
// type its search: how many match, of how many.
func (m Model) listMatches() string {
	t, s, _ := m.agentList()
	return fmt.Sprintf("%d of %d match", len(t.shown(*s)), len(t.rows))
}

// clickTable acts on a click on line y of a table in a box: on a row, it
// selects it, or, on the one selected, opens it as d opens an agent and
// Enter a host.
func (m Model) clickTable(y int) (tea.Model, tea.Cmd) {
	_, h := m.bodySize()
	if t, s, ok := m.agentList(); ok {
		i, hit := t.rowAt(*s, y, h)
		switch {
		case !hit:
		case i == t.at(*s, t.shown(*s)):
			a, _ := t.selected(*s)
			return m.openAgent(a, tabOverview)
		default:
			t.pick(s, i)
		}
		return m, nil
	}
	if !m.hostView.open || m.hostView.level != hostsLevel {
		return m, nil
	}
	t, s := m.hostsTable(), &m.hostView.table
	i, hit := t.rowAt(*s, y, h)
	switch {
	case !hit:
	case i == t.at(*s, t.shown(*s)):
		m.showHostAgents()
	default:
		t.pick(s, i)
	}
	return m, nil
}

// wheelTable moves the selection of a table in a box as binding name does.
func (m Model) wheelTable(name string) (tea.Model, tea.Cmd) {
	_, h := m.bodySize()
	if t, s, ok := m.agentList(); ok {
		t.move(s, name, h)
	} else if m.hostView.open && m.hostView.level == hostsLevel {
		m.hostsTable().move(&m.hostView.table, name, h)
	}
	return m, nil
}

// ── Agents' bands ───────────────────────────────────────────────────────

// agentsBody is Agents, w×h: its table in a box.
func (m Model) agentsBody(w, h int) string {
	if !m.haveData {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render("loading the agents…"))
	}
	return m.everyAgent().draw(m.agentsView.table, w, h)
}

// agentsLocation is Agents' location bar: a table's (tablesLocation), with
// its search kept.
func (m Model) agentsLocation() string {
	return m.tablesLocation(&m.agentsView.table.search, viewAgents)
}

// tablesLocation is the location bar over a table in a box: under
// roomyHeight rows the path, levels (barLeft); then a search s kept, and
// the board's search where it narrows the agents listed; on the right, how
// old the board is, when that matters. No keys: the status bar names ?
// here.
func (m Model) tablesLocation(s *search, levels ...string) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	var rest []string
	if s != nil && s.on() && !s.typing {
		rest = append(rest, m.kept(*s))
	}
	if m.search.on() {
		rest = append(rest, subtle.Render("the board's search ")+m.kept(m.search)+subtle.Render(" narrows the agents"))
	}
	fixed := m.barLeft(strings.Join(rest, subtle.Render(" · ")), levels...)
	return spread(" "+fixed, m.noticeAfter(fixed)+" ", m.w)
}

// agentListKeys are a table of agents' status-bar keys, most important
// first: Enter (saying where it goes), opening in a tab or beside, the
// agent's view, its search (or edit and clear a kept one), back to
// attention order while sorted (by a column the table has), Esc back to
// back, the actions, a new agent (newOne), then moving.
func (m Model) agentListKeys(a model.Agent, ok bool, s tableState, newOne []string, back string) []string {
	var pairs []string
	if ok {
		pairs = append(pairs, m.keys.pair(keys.GoToTab, m.enterHint(a))...)
		pairs = append(pairs, m.tabPair(a)...)
		pairs = append(pairs, m.besideHint(a)...)
		pairs = append(pairs, m.keys.pair(keys.Details, "details →")...)
	}
	pairs = append(pairs, m.searchHints(s.search)...)
	if t, _, ok := m.agentList(); ok {
		if _, sorted := t.sortColumn(s); sorted {
			pairs = append(pairs, m.keys.pair(keys.SortOff, "attention order")...)
		}
	}
	if !s.search.on() {
		pairs = append(pairs, keys.Esc, back+" ←")
	}
	if ok {
		pairs = append(pairs, m.actionHints(a)...)
	}
	pairs = append(pairs, newOne...)
	return append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
}
