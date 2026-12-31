package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The command palette (docs/ui.md): its key (: or ctrl+k by default) opens
// one search over the views you can go to, actions on the current agent,
// every board agent plus Archived matches for your words, the themes, and
// the mouse and status line settings. Each row shows its kind and the key
// that does the same from where you are, so the palette teaches the keys.
// Enter runs the selected row through its key's own path: an action asks,
// confirms and toasts as its key does. It is an overlay: Esc closes it and
// leaves you where you were.

const (
	// maxPaletteResults bounds the rows a search ranks; beyond it, the palette
	// says how many more match.
	maxPaletteResults = 50
	// maxRecent is how many recently run rows the palette remembers, to rank
	// them first.
	maxRecent = 8
	// maxListedAgents bounds the board agents listed before you type to the
	// tallest palette page, so the list stays a few pages long with hundreds of
	// agents. Words find the rest.
	maxListedAgents = maxPaletteRows
	// paletteSearchAfter is how long the words must hold still before Archived
	// is searched, so typing a word is one search.
	paletteSearchAfter = 150 * time.Millisecond
)

// itemKind is a palette row's kind, in ranking order within one match tier.
type itemKind int

const (
	kindAction itemKind = iota
	kindView
	kindAgent
	kindArchived
	kindTheme
	kindSetting
	kindStatusLine
)

// word is the kind's name as a row shows it.
func (k itemKind) word() string {
	switch k {
	case kindAction:
		return "action"
	case kindView:
		return "view"
	case kindAgent:
		return "agent"
	case kindArchived:
		return "archived"
	case kindTheme:
		return "theme"
	case kindSetting, kindStatusLine:
		return "setting"
	}
	return ""
}

// paletteItem is one palette row: what it is, does and says.
type paletteItem struct {
	// id identifies the row across refreshes and in the recent list.
	id   string
	kind itemKind
	// name is the action, binding or view name, or a theme or setting value;
	// agent is the agent an agent row goes to.
	name  string
	agent model.Agent
	// label is the row's text; detail follows it, fainter.
	label, detail string
	// key is the binding whose first key does the same from where you are;
	// note replaces it when none does.
	key, note string
	// why says why the row doesn't apply now: it shows dimmed and does nothing.
	// ofAgent means the row acts on the palette's agent (paletteAgent).
	why     string
	ofAgent bool
	// warns is what running the row does besides, under the rows while it is
	// selected.
	warns string
	hay   haystack
	// found is the words the daemon found an Archived row for, "" for any
	// other: it reads more than hay holds, like what was said, so the row
	// matches those words whatever hay says. said is the line they were said
	// in, if that is where.
	found, said string
}

// paletteLine is a line of the palette list: a row, or, while browsing, a
// section heading or a section-end hint, which the selection skips.
type paletteLine struct {
	item paletteItem
	// heading and hint are set for those lines. section is a row's heading,
	// "" in search results; a recent row appears under RECENT and its own.
	heading, hint, section string
}

// isRow reports whether l is a selectable row.
func (l paletteLine) isRow() bool { return l.heading == "" && l.hint == "" }

// commandPalette is the open palette: the query, the rows offered from
// where you are, and the lines listed.
type commandPalette struct {
	open  bool
	query field
	// items are every row offered; lines are what the list shows: up to
	// maxPaletteResults ranked rows, with more counting the rest, or while
	// browsing, every kind in its own section. row is the selected line,
	// always a row when one exists; start is the first line shown.
	items      []paletteItem
	lines      []paletteLine
	more       int
	row, start int
	// archived are the agents the daemon's Archived search found for the
	// words at the time (its Search); searchErr is why the last search failed,
	// until one works.
	archived  model.Archived
	searchErr string
	// gen counts query changes across openings, so a search due for stale
	// words is dropped. searching means one is in flight; again means the words
	// changed meanwhile, so search once more.
	gen       int
	searching bool
	again     bool
	// target is the agent selected on the board or in Archived when the palette
	// opened, which its actions act on (paletteAgent), and host the host that
	// was in Hosts, which its verbs act on (paletteHost).
	// signIns are the harnesses it signs in, or connects an account in, on
	// signInOn (signInsHere), logIn the login of ssh it does (hostToLogIn), and
	// keyChanged the host whose key it replaces (Model.keyChanged), zero for
	// none.
	target     model.Agent
	host       string
	signInOn   string
	signIns    []string
	logIn      logIn
	keyChanged string
}

func (c commandPalette) selected() (paletteItem, bool) {
	if c.row < len(c.lines) && c.lines[c.row].isRow() {
		return c.lines[c.row].item, true
	}
	return paletteItem{}, false
}

// words is the query as the palette matches it, which is also what the
// Archived search is asked for.
func (c commandPalette) words() string { return strings.Join(matchWords(c.query.value()), " ") }

// browsing reports whether the palette lists every kind by section, as it
// does until there are words to rank by (spaces and punctuation don't
// count).
func (c commandPalette) browsing() bool { return c.words() == "" }

type (
	// paletteSearchDueMsg: the words of change gen have held still, so
	// search Archived for them.
	paletteSearchDueMsg struct{ gen int }
	// paletteArchivedMsg is the Archived agents the daemon matched words to.
	paletteArchivedMsg struct {
		words string
		list  model.Archived
		err   error
	}
	// settingSavedMsg is the result of writing a setting to config.yaml: the
	// keys and settings the daemon returns.
	settingSavedMsg struct {
		change model.KeyChange
		keys   model.KeyMap
		err    error
	}
)

// openPalette opens the palette with an empty query over where you are,
// closing the keys (?). A search due for earlier words is dropped.
func (m *Model) openPalette() {
	m.help = keysHelp{}
	m.command = commandPalette{open: true, query: newField("", maxSearchRunes), gen: m.command.gen + 1, searching: m.command.searching}
	if m.open.id == "" {
		m.command.target, _ = m.current()
	}
	m.command.host, m.command.keyChanged = m.paletteHost(), m.keyChanged()
	m.command.signInOn, m.command.signIns = m.signInsHere()
	m.command.logIn, _ = m.hostToLogIn()
	m.refreshPalette()
}

// closePalette closes the palette, keeping the state that tells a pending
// search from the next opening's.
func (m *Model) closePalette() {
	m.command = commandPalette{gen: m.command.gen, searching: m.command.searching}
}

// refreshPalette rebuilds the rows offered from where you are, ranked for
// the query, keeping the selection on its row.
func (m *Model) refreshPalette() {
	if !m.command.open {
		return
	}
	if a, ok := m.current(); ok && a.ID == m.command.target.ID {
		m.command.target = a
	}
	m.command.items = m.paletteItems()
	m.rankPalette(true)
}

// paletteAgent is the agent the palette's actions act on and whose tabs its
// views show: the open agent in its view; on the board and in Archived, the
// one selected when the palette opened, if any. gone means the selection
// has moved off it since, so its rows say why (leftWhy) and do nothing,
// rather than act on an agent you didn't pick.
func (m Model) paletteAgent() (a model.Agent, ok, gone bool) {
	a, ok = m.current()
	switch target := m.command.target; {
	case m.open.id != "", ok && a.ID == target.ID:
		return a, ok, false
	case target.ID == "":
		return model.Agent{}, false, false
	}
	return m.command.target, true, true
}

// leftWhy is why the palette agent's rows don't apply once the selection
// moved off it: it left the board, Archived or the chief's tasks, or is no longer selected.
func (m Model) leftWhy() string {
	view, where := m.boardOrder(), "the board"
	switch {
	case m.archived.open:
		view, where = m.archived.list.Agents, "Archived"
	case m.chiefOpen:
		view, where = m.taskAgents(), "the chief's tasks"
	}
	if slices.ContainsFunc(view, func(a model.Agent) bool { return a.ID == m.command.target.ID }) {
		return "it is no longer selected"
	}
	return "it left " + where
}

// rankPalette lists the rows for the query, keeping the selection when keep
// (keptLine), else on the first row.
func (m *Model) rankPalette(keep bool) {
	was, at := m.command.lines, m.command.row
	_, had := m.command.selected()
	m.command.lines, m.command.more = paletteLines(m.command.items, m.command.query.value(), m.recent)
	m.command.row = 0
	switch rows := rowLines(m.command.lines); {
	case len(rows) == 0:
	case keep && had:
		m.command.row = keptLine(m.command.lines, was, at)
	default:
		m.command.row = rows[0]
	}
	m.trackPalette()
}

// keptLine is where the selection goes in lines when they replace was, the
// selection having been on row at: the same row in the same section; if that
// row is gone (it left the board, or the cap now excludes it), the row now in
// its place in that section, or the section's last, so you keep your place;
// if the section is empty, the last row above its heading, else the first.
// lines has at least one row.
func keptLine(lines, was []paletteLine, at int) int {
	sel := was[at]
	now := sectionRows(lines, sel.section)
	if i := slices.IndexFunc(now, func(r int) bool { return lines[r].item.id == sel.item.id }); i >= 0 {
		return now[i]
	}
	if len(now) > 0 {
		place := slices.Index(sectionRows(was, sel.section), at)
		return now[min(place, len(now)-1)]
	}
	// Search results have no headings and always a row; only a section can
	// end up empty.
	heading := slices.IndexFunc(lines, func(l paletteLine) bool { return l.heading == sel.section })
	if above := rowLines(lines[:max(heading, 0)]); len(above) > 0 {
		return above[len(above)-1]
	}
	return rowLines(lines)[0]
}

// sectionRows is the indices of the rows under heading section, in order;
// "" selects every row of search results.
func sectionRows(lines []paletteLine, section string) []int {
	var rows []int
	for i, l := range lines {
		if l.isRow() && l.section == section {
			rows = append(rows, i)
		}
	}
	return rows
}

// paletteLines is what the list shows of items for query: without words,
// every kind in its section (sectioned); with words, the ranked rows, flat,
// each showing its kind, plus how many more match.
func paletteLines(items []paletteItem, query string, recent []string) ([]paletteLine, int) {
	if len(matchWords(query)) == 0 {
		return sectioned(items, recent), 0
	}
	ranked, matched := rankItems(items, query, recent)
	lines := make([]paletteLine, len(ranked))
	for i, it := range ranked {
		lines[i] = paletteLine{item: it}
	}
	return lines, matched - len(ranked)
}

// rowLines is the indices of the lines that are rows.
func rowLines(lines []paletteLine) []int {
	var rows []int
	for i, l := range lines {
		if l.isRow() {
			rows = append(rows, i)
		}
	}
	return rows
}

// rankItems is the rows of items that query matches, at most
// maxPaletteResults, and the total matched. Ranking: by the loosest word's
// match (whole word, then word start, then letters in order, as does what the
// daemon alone found); then label before synonym matches, applicable before
// not, by kind, recent first (newest first), then items' order.
func rankItems(items []paletteItem, query string, recent []string) ([]paletteItem, int) {
	words := matchWords(query)
	type ranked struct {
		item         paletteItem
		tier         tier
		own, applies bool
		lately, at   int
	}
	matched := make([]ranked, 0, len(items))
	for i, it := range items {
		t, own := it.hay.match(words)
		switch {
		case t != unmatched:
		case it.found != "" && it.found == strings.Join(words, " "):
			t = looseMatch
		default:
			continue
		}
		lately := slices.Index(recent, it.id)
		if lately < 0 {
			lately = len(recent)
		}
		matched = append(matched, ranked{item: it, tier: t, own: own, applies: it.why == "", lately: lately, at: i})
	}
	first := func(b bool) int {
		if b {
			return 0
		}
		return 1
	}
	slices.SortFunc(matched, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b.tier, a.tier), cmp.Compare(first(a.own), first(b.own)), cmp.Compare(first(a.applies), first(b.applies)),
			cmp.Compare(a.item.kind, b.item.kind), cmp.Compare(a.lately, b.lately), cmp.Compare(a.at, b.at))
	})
	out := make([]paletteItem, 0, min(len(matched), maxPaletteResults))
	for _, r := range matched[:min(len(matched), maxPaletteResults)] {
		out = append(out, r.item)
	}
	return out, len(matched)
}

// sections are the browse list's sections after RECENT: each heading and
// its row kind. Archived agents have none; they come only for words.
var sections = [...]struct {
	heading string
	kind    itemKind
}{
	{"ACTIONS", kindAction}, {"VIEWS", kindView}, {"AGENTS", kindAgent}, {"THEMES", kindTheme}, {"MOUSE", kindSetting},
	{"STATUS LINE", kindStatusLine},
}

// sectioned is the browse list, so everything is reachable by moving
// alone: recent rows that still apply (RECENT, newest first, also in their
// own sections), then each kind under its heading, applicable rows first,
// then the rest saying why. Without an agent there are no actions. Board
// agents, in board order, are capped at maxListedAgents and end with a
// hint: words find the rest, and Archived's, which the palette never reads
// whole.
func sectioned(items []paletteItem, recent []string) []paletteLine {
	var lines []paletteLine
	add := func(heading string, rows []paletteItem, hint string) {
		lines = append(lines, paletteLine{heading: heading})
		for _, it := range rows {
			lines = append(lines, paletteLine{item: it, section: heading})
		}
		if hint != "" {
			lines = append(lines, paletteLine{hint: hint})
		}
	}
	var lately []paletteItem
	for _, id := range recent {
		if i := slices.IndexFunc(items, func(it paletteItem) bool { return it.id == id }); i >= 0 && items[i].why == "" {
			lately = append(lately, items[i])
		}
	}
	if len(lately) > 0 {
		add("RECENT", lately, "")
	}
	for _, s := range sections {
		rows := applyingFirst(items, s.kind)
		switch {
		case s.kind == kindAgent:
			hint := "type to search Archived"
			if more := len(rows) - maxListedAgents; more > 0 {
				rows, hint = rows[:maxListedAgents], fmt.Sprintf("+%d more, type to search them and Archived", more)
			}
			add(s.heading, rows, hint)
		case len(rows) > 0:
			add(s.heading, rows, "")
		}
	}
	return lines
}

// applyingFirst is the items of kind, applicable ones first, each in
// items' order.
func applyingFirst(items []paletteItem, kind itemKind) []paletteItem {
	var applies, not []paletteItem
	for _, it := range items {
		switch {
		case it.kind != kind:
		case it.why == "":
			applies = append(applies, it)
		default:
			not = append(not, it)
		}
	}
	return append(applies, not...)
}

// ranLately is recent with id newest, at most maxRecent long.
func ranLately(recent []string, id string) []string {
	out := append([]string{id}, slices.DeleteFunc(slices.Clone(recent), func(r string) bool { return r == id })...)
	return out[:min(len(out), maxRecent)]
}

// ── What it offers ──────────────────────────────────────────────────────

// paletteItems is every row offered from where you are: actions on the
// current agent, new agent, the chief's desk (go to or start new), the view
// switch, starring attn, views, agents (board, then Archived matches),
// themes, and the mouse and status line settings.
func (m Model) paletteItems() []paletteItem {
	a, ok, gone := m.paletteAgent()
	var items []paletteItem
	if ok {
		items = append(items, m.actionItems(a)...)
	}
	items = append(items, m.restartItems(a, ok)...)
	items = append(items, m.moveItems(a, ok)...)
	items = append(items, newItem(kindAction, keys.New, "New agent", keys.New, actionSynonyms[keys.New]))
	items = append(append(append(items, m.logInItems()...), m.replaceKeyItems()...), m.signInItems()...)
	items = append(items, m.hostVerbItems()...)
	items = append(items, m.addHostItem())
	items = append(items, m.libraryItems()...)
	items = append(items, m.chiefItems()...)
	items = append(items, newItem(kindAction, keys.Chief, "Chief of staff", keys.Chief, actionSynonyms[keys.Chief]), m.newChiefItem())
	items = append(items, m.zenItem(), setupItem(), newsItem(), starItem())
	items = append(items, m.sortItems()...)
	items = append(items, m.viewItems(a, ok)...)
	if gone {
		why := m.leftWhy()
		for i := range items {
			if items[i].ofAgent {
				items[i].why = why
			}
		}
	}
	items = append(items, m.agentItems()...)
	items = append(items, m.settingItems()...)
	return items
}

// Synonyms are other words that find a row (archive finds Done, Drop and
// the Archived view).
var (
	actionSynonyms = map[string][]string{
		keys.GoToTab:       {"enter", "focus", "terminal", "switch", "open", "attach", "here"},
		keys.OpenTab:       {"tab", "terminal", "focus", "switch", "attach", "window"},
		keys.Split:         {"split", "pane", "answer", "approve", "attach", "side"},
		keys.Shell:         {"terminal", "split", "pane", "folder", "directory", "cd"},
		keys.New:           {"start", "launch", "spawn", "create", "claude", "folder", "session"},
		keys.AddHost:       {"new", "host", "machine", "vm", "create", "provider", "ssh"},
		keys.PauseHost:     {"host", "machine", "vm", "sleep", "suspend", "freeze"},
		keys.ResumeHost:    {"host", "machine", "vm", "start", "wake", "unpause"},
		keys.DestroyHost:   {"host", "machine", "vm", "delete", "remove", "kill"},
		keys.Chief:         {"chief", "staff", "desk", "assistant", "brief", "ask"},
		keys.CallOffTask:   {"cancel", "drop", "remove", "stop", "task"},
		keys.OpenTask:      {"details", "brief", "outcome", "why"},
		keys.AnswerChief:   {"reply", "decide", "choose", "say", "tell"},
		keys.NewItem:       {"add", "create", "write", "rule", "workflow", "note"},
		keys.EditItem:      {"open", "write", "change", "editor", "file"},
		keys.RemoveItem:    {"delete", "drop", "discard"},
		keys.Zen:           {"zen", "view", "full", "minimal", "details", "keys", "more", "less"},
		model.ActionPark:   {"pause", "snooze", "hold", "later", "shelve"},
		model.ActionWait:   {"blocked", "ci", "review", "quota", "agent", "snooze", "later", "remind", "time"},
		model.ActionResume: {"unpark", "unpause", "continue", "active", "bring back", "pick up", "restore"},
		model.ActionDone:   {"archive", "finish", "finished", "complete", "close"},
		model.ActionDrop:   {"archive", "discard", "delete", "remove", "abandon", "cancel"},
		model.ActionEdit:   {"card", "title", "goal", "done when", "rename", "write"},
	}
	viewSynonyms = map[string][]string{
		viewBoard:    {"home", "columns", "kanban", "main"},
		viewAgents:   {"inbox", "list", "table", "every agent", "all agents", "sessions"},
		viewArchived: {"archive", "done", "dropped", "ended", "history", "old"},
		viewKeys:     {"help", "shortcuts", "bindings", "rebind", "keymap"},
		viewChief:    {"chief of staff", "staff", "desk", "assistant"},
		memoryRow:    {"notes", "remember", "forget", "recall", "chief's memory"},
		viewHosts:    {"machines", "nodes", "servers", "remote", "ssh", "linux"},
		viewSearch:   {"find", "said", "transcripts", "history", "sessions", "grep"},
		viewLibrary:  {"rules", "workflows", "notes", "playbooks", "prompts", "markdown", "files"},
	}
	tabSynonyms = [...][]string{
		tabOverview:      {"details", "info", "process", "card", "describe"},
		tabTranscript:    {"log", "logs", "messages", "session", "chat"},
		tabConversations: {"sessions", "history", "resume", "clear"},
		tabEvents:        {"log", "audit", "history"},
		tabBackground:    {"subagents", "workflows", "shells", "jobs", "tasks", "work", "monitors"},
	}
	themeSynonyms      = []string{"color", "colour", "scheme", "appearance", "background"}
	mouseSynonyms      = []string{"click", "scroll", "trackpad", "drag", "select"}
	statusLineSynonyms = []string{"tmux", "bar", "footer", "bottom", "hint", "detach"}
)

// View names a row goes to, besides an agent's tabs.
const (
	viewBoard    = "board"
	viewArchived = "archived"
	viewKeys     = "keys"
	viewChief    = "chief"
)

// actionItems is a row per action on a, as the keys (?) list them: open it
// here or in its tab (also in a tab, as o does, when attn hosts it and Enter
// opens it here); open it or a shell beside the board; then each registry
// action that has a binding and that the board can ask for. Inapplicable
// rows say why; for an ended process, resume shows how to pick it up, as
// its key does.
func (m Model) actionItems(a model.Agent) []paletteItem {
	items := []paletteItem{newItem(kindAction, keys.GoToTab, capitalized(m.enterHint(a)), keys.GoToTab, actionSynonyms[keys.GoToTab])}
	if m.opensTab(a) {
		items = append(items, newItem(kindAction, keys.OpenTab, capitalized(m.tabHint(a)), keys.OpenTab, actionSynonyms[keys.OpenTab]))
	}
	beside := newItem(kindAction, keys.Split, "Open it beside the board", keys.Split, actionSynonyms[keys.Split])
	if !asOpened(a).Hosted() {
		beside.why = "only for agents attn started"
	}
	items = append(items, beside, newItem(kindAction, keys.Shell, "Shell beside the board", keys.Shell, actionSynonyms[keys.Shell]))
	for i := range items {
		items[i].ofAgent = true
	}
	for _, act := range m.actions {
		if _, bound := m.keys.binding(act.Name); !bound || !usable(act) {
			continue
		}
		it := newItem(kindAction, act.Name, act.Label, act.Name, actionSynonyms[act.Name], act.Name)
		switch {
		case act.Name == model.ActionResume && canPickUp(a):
			it = newItem(kindAction, act.Name, "How to pick it up", act.Name, actionSynonyms[act.Name], act.Label, act.Name)
		case !slices.Contains(a.Actions, act.Name):
			it.why = "not while " + whileText(a)
		}
		if act.Confirm {
			it.detail = "asks first"
		}
		it.ofAgent = true
		items = append(items, it)
	}
	return items
}

// sortItems are a table of agents' sorts, where one shows: a row per
// column it sorts by, the one sorted by saying again reverses it, then
// attention order; a column the table doesn't have (HOST, every agent on
// one host) and attention order while in it say why not.
func (m Model) sortItems() []paletteItem {
	t, s, ok := m.agentList()
	if !ok || m.open.id != "" {
		return nil
	}
	synonyms := []string{"sort", "order", "arrange", "column", "reverse"}
	var items []paletteItem
	for _, name := range sorts {
		b, bound := m.keys.binding(name)
		if !bound {
			continue
		}
		it := newItem(kindAction, name, b.Label, name, synonyms)
		_, has := t.sortColumn(tableState{sorted: name})
		switch {
		case name == keys.SortOff && s.sorted == "":
			it.why = "in attention order now"
		case name == keys.SortOff:
		case !has:
			it.why = "every agent here is on one host"
		case s.sorted == name:
			it.detail = "sorted so now " + arrow(s.desc) + ": again reverses it"
		}
		items = append(items, it)
	}
	return items
}

// zenItem is the row that switches the view, as the zen key does, labeled
// with what it does (zenLabel) and matching "zen".
func (m Model) zenItem() paletteItem {
	it := newItem(kindAction, keys.Zen, m.zenLabel(), keys.Zen, actionSynonyms[keys.Zen])
	it.detail = "show every hint and detail"
	if !m.zen() {
		it.detail = "show the least"
	}
	return it
}

func capitalized(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

// whileText is a's state as a reason phrases it.
func whileText(a model.Agent) string {
	if a.State == model.StateNeedsYou {
		return "it needs you"
	}
	return "it is " + a.Display.Label
}

// viewItems is a row for each view reachable from here, except the current
// one: the board, Agents, Archived, Hosts, the chief view, its memory, Search,
// the library, the agent's tabs when there is one (a, ok), and the keys (?). A top-level
// view's row names its key where it acts, or back where back goes there.
func (m Model) viewItems(a model.Agent, ok bool) []paletteItem {
	inAgent := m.open.id != "" && !m.open.drilled()
	// fromTop is the top-level view back goes to from here, if any: the one an
	// agent's view, a task's page or a conversation was opened from, or, from
	// Archived, the board.
	fromTop, shown := "", m.topViewShown()
	if m.open.id == "" && (m.archived.open || m.said.reading() || m.chiefOpen && m.chiefIn != chiefCards) || inAgent && !m.archived.open {
		fromTop = m.topView()
	}
	var items []paletteItem
	if shown != viewBoard {
		items = append(items, newItem(kindView, viewBoard, "Board", m.viewRowKey(keys.ViewBoard, fromTop == viewBoard), viewSynonyms[viewBoard]))
	}
	if shown != viewAgents {
		items = append(items, m.agentsItem(m.viewRowKey(keys.ViewAgents, fromTop == viewAgents)))
	}
	if !m.archived.open || m.open.id != "" {
		it := newItem(kindView, viewArchived, "Archived", keys.Archived, viewSynonyms[viewArchived])
		if m.archived.open && !m.open.drilled() {
			it.key = keys.Back
		}
		items = append(items, it)
	}
	if shown != viewHosts {
		items = append(items, m.hostsItem(m.viewRowKey(keys.ViewHosts, fromTop == viewHosts)))
	}
	if shown != viewChief {
		items = append(items, newItem(kindView, viewChief, "Chief", m.viewRowKey(keys.ViewChief, fromTop == viewChief), viewSynonyms[viewChief]))
	}
	if shown != memoryRow {
		items = append(items, m.memoryItem(m.viewRowKey(keys.ViewMemory, fromTop == memoryRow)))
	}
	if shown != viewSearch {
		items = append(items, m.searchItem(m.viewRowKey(keys.ViewSearch, fromTop == viewSearch)))
	}
	if shown != viewLibrary {
		items = append(items, libraryItem(m.viewRowKey(keys.ViewLibrary, fromTop == viewLibrary)))
	}
	if ok {
		for i, t := range tabs {
			if inAgent && m.open.tab == agentTab(i) {
				continue
			}
			it := newItem(kindView, t.binding, t.name, m.tabKey(agentTab(i)), tabSynonyms[i])
			if m.open.id == "" {
				it.detail = a.Title
			}
			it.ofAgent = true
			items = append(items, it)
		}
	}
	return append(items, newItem(kindView, viewKeys, "Keys", keys.Help, viewSynonyms[viewKeys]))
}

// tabKey is the binding that shows tab t from where you are: its own in the
// agent view; on the board and in Archived, details for the Overview and
// transcript for the Transcript; none for the others.
func (m Model) tabKey(t agentTab) string {
	if m.open.id != "" {
		return tabs[t].binding
	}
	switch t {
	case tabOverview:
		return keys.Details
	case tabTranscript:
		return keys.Transcript
	case tabConversations, tabEvents, tabBackground:
	}
	return ""
}

// agentItems is a row for each board agent, then each Archived match for
// your words, excluding the open one.
func (m Model) agentItems() []paletteItem {
	var items []paletteItem
	onBoard := map[string]bool{}
	for _, a := range m.boardOrder() {
		onBoard[a.ID] = true
		if a.ID != m.open.id {
			items = append(items, agentItem(kindAgent, a))
		}
	}
	for _, a := range m.command.archived.Agents {
		if onBoard[a.ID] || a.ID == m.open.id {
			continue
		}
		it := agentItem(kindArchived, a)
		it.found = m.command.archived.Search
		if said, ok := m.command.archived.Said[a.ID]; ok {
			it.said = said.Line
			it.detail += " · " + said.Line
		}
		items = append(items, it)
	}
	return items
}

// agentItem is a's row: title, folder, state.
func agentItem(kind itemKind, a model.Agent) paletteItem {
	return paletteItem{
		id: "agent:" + a.ID, kind: kind, agent: a, label: a.Title, detail: a.Folder, note: a.Display.Label,
		hay: newHaystack([]string{a.Title, a.SessionTitle, a.Folder}, nil),
	}
}

// settingItems is a row for each theme, mouse setting and status line
// setting, the current one marked. A daemon that predates settings, or the
// status line setting, can't save them, nor can one the board hasn't heard
// from yet; the rows say so.
func (m Model) settingItems() []paletteItem {
	items := make([]paletteItem, 0, len(model.ThemeChoices)+len(model.MouseChoices)+len(model.StatusLineChoices))
	for _, t := range model.ThemeChoices {
		it := newItem(kindTheme, string(t), capitalized(string(t)), "", themeSynonyms, "theme")
		it.detail = themeDetail(t)
		it.note, it.why = m.settingState(t == m.theme, m.settingsServed)
		items = append(items, it)
	}
	for _, mouse := range model.MouseChoices {
		it := newItem(kindSetting, string(mouse), "Mouse: "+string(mouse), "", mouseSynonyms)
		it.detail = mouseDetail(mouse)
		it.note, it.why = m.settingState(mouse == m.mouse, m.settingsServed)
		items = append(items, it)
	}
	for _, l := range model.StatusLineChoices {
		it := newItem(kindStatusLine, string(l), "Status line: "+string(l), "", statusLineSynonyms)
		// A distinct id: its values are also mouse setting words.
		it.id = "status_line:" + string(l)
		it.detail = statusLineDetail(l)
		it.note, it.why = m.settingState(l == m.statusLine, m.statusLineServed)
		items = append(items, it)
	}
	return items
}

// Reasons a setting row doesn't apply: notConnected before the first fetch
// (which says whether the daemon saves settings); cantSaveSettings when
// the daemon predates settings, or the status line setting. olderDaemon and
// olderForStatusLine are the explanatory line under the rows.
const (
	notConnected       = "not connected yet"
	cantSaveSettings   = "this daemon can't save it"
	olderDaemon        = "this daemon runs an attn from before the theme, and saves no settings: attn daemon restart runs this one"
	olderForStatusLine = "this daemon runs an attn from before the status line setting, and can't save it: attn daemon restart runs this one"
)

// settingState is what a setting row shows instead of a key: "in use", or
// why it doesn't apply, before the first fetch or when the daemon doesn't
// serve (so can't save) the setting.
func (m Model) settingState(inUse, served bool) (note, why string) {
	switch {
	case !m.haveData:
		return "", notConnected
	case !served:
		return "", cantSaveSettings
	case inUse:
		return "in use", ""
	}
	return "", ""
}

// savesNoSettings reports whether the daemon predates settings and saves
// none; savesNoStatusLine, whether it predates the status line setting.
func (m Model) savesNoSettings() bool   { return m.haveData && !m.settingsServed }
func (m Model) savesNoStatusLine() bool { return m.haveData && !m.statusLineServed }

func themeDetail(t model.Theme) string {
	switch t {
	case model.ThemeAuto:
		return "follows the terminal's background"
	case model.ThemeDark:
		return "attn's own dark background"
	case model.ThemeLight:
		return "attn's own light background"
	}
	return ""
}

func statusLineDetail(l model.StatusLine) string {
	switch l {
	case model.StatusLineOn:
		return "everywhere attn shows an agent"
	case model.StatusLineBoard:
		return "in the board's own tab alone"
	case model.StatusLineOff:
		return "nowhere, not even the board's tab"
	}
	return ""
}

func mouseDetail(mouse model.Mouse) string {
	switch mouse {
	case model.MouseWheel:
		return "the wheel scrolls, a drag selects text"
	case model.MouseOn:
		return "clicks select and open"
	case model.MouseOff:
		return "the terminal's own"
	}
	return ""
}

// newItem is a row of kind named name showing label, matched by label, says
// and synonyms; key is the binding that does the same, shown only where it
// acts.
func newItem(kind itemKind, name, label, key string, synonyms []string, says ...string) paletteItem {
	id := kind.word() + ":" + name
	return paletteItem{id: id, kind: kind, name: name, label: label, key: key, hay: newHaystack(append([]string{label}, says...), synonyms)}
}

// ── Keys ────────────────────────────────────────────────────────────────

// onPaletteKey handles a key while the palette is open: Esc closes, Enter
// runs the selected row, ↑ and ↓ (ctrl+p, ctrl+n) move a row, wrapping
// around, pgup and pgdown a page; while browsing, home and end go to the
// first and last row. Every other key edits the words, which rerank the
// rows and, once they hold still, search Archived. No binding fires while
// typing: : and ctrl+k are text, ctrl+k cutting to the end.
func (m Model) onPaletteKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch k := msg.String(); {
	case k == keys.Esc:
		m.closePalette()
	case k == "enter":
		return m.runPalette()
	case k == "up" || k == "ctrl+p":
		m.stepPalette(-1)
	case k == "down" || k == "ctrl+n":
		m.stepPalette(1)
	case k == "pgup":
		m.movePalette(-m.palettePage())
	case k == "pgdown":
		m.movePalette(m.palettePage())
	case k == "home" && m.command.browsing():
		m.movePalette(-len(m.command.lines))
	case k == "end" && m.command.browsing():
		m.movePalette(len(m.command.lines))
	default:
		if m.command.query.key(msg) {
			return m, m.queryChanged()
		}
	}
	return m, nil
}

func (m Model) onPalettePaste(text string) (tea.Model, tea.Cmd) {
	if m.command.query.paste(text) {
		return m, m.queryChanged()
	}
	return m, nil
}

// stepPalette moves the selection to the next row in direction d (1 or
// -1), skipping headings and hints, wrapping at either end.
func (m *Model) stepPalette(d int) {
	rows := rowLines(m.command.lines)
	if len(rows) == 0 {
		return
	}
	i := slices.Index(rows, m.command.row)
	m.command.row = rows[(i+d+len(rows))%len(rows)]
	m.trackPalette()
}

// movePalette moves the selection d lines, to the furthest row within them,
// or past headings and hints to the next row. It stops at the first and last
// row (a page, either end, or a wheel turn would otherwise spin the list).
// Landing within the d lines, never past a heading beyond them, keeps every
// row a page passes in view (palettePage).
func (m *Model) movePalette(d int) {
	rows := rowLines(m.command.lines)
	i := slices.Index(rows, m.command.row)
	if i < 0 || d == 0 {
		return
	}
	// The first row at or after the line d away.
	j, found := slices.BinarySearch(rows, m.command.row+d)
	if d > 0 {
		if !found {
			j-- // the last row before it
		}
		i = min(max(j, i+1), len(rows)-1)
	} else {
		i = max(min(j, i-1), 0)
	}
	m.command.row = rows[i]
	m.trackPalette()
}

// queryChanged reranks the rows for the current words, selecting the best,
// and searches Archived once they hold still. Without words, Archived
// agents leave the palette.
func (m *Model) queryChanged() tea.Cmd {
	m.command.gen++
	if m.command.words() == "" {
		m.command.archived, m.command.searchErr = model.Archived{}, ""
		m.command.items = m.paletteItems()
	}
	m.rankPalette(false)
	if m.command.words() == "" {
		return nil
	}
	return m.later(paletteSearchAfter, paletteSearchDueMsg{gen: m.command.gen})
}

// onPaletteSearchDue searches Archived if the words are unchanged. Empty
// words are never due, so the palette never reads Archived whole.
func (m Model) onPaletteSearchDue(msg paletteSearchDueMsg) (tea.Model, tea.Cmd) {
	if !m.command.open || msg.gen != m.command.gen {
		return m, nil
	}
	return m, m.searchArchivedFor()
}

// searchArchivedFor has the daemon search Archived for the palette's words,
// as Archived's own search does (each word in title, folder, goal or
// done-when, or all in one message said); with a search in flight, it queues
// exactly one more. The
// daemon returns at most its 200 most recent matches.
func (m *Model) searchArchivedFor() tea.Cmd {
	if m.command.searching {
		m.command.again = true
		return nil
	}
	m.command.searching = true
	ctx, api, words := m.ctx, m.api, m.command.words()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		list, err := api.Archived(ctx, words)
		return paletteArchivedMsg{words: words, list: list, err: err}
	}
}

// onPaletteArchived takes in Archived matches for the current words only,
// then makes the queued search.
func (m Model) onPaletteArchived(msg paletteArchivedMsg) (tea.Model, tea.Cmd) {
	m.command.searching = false
	if m.command.open && msg.words == m.command.words() {
		if msg.err != nil {
			m.command.searchErr = cleanErr(msg.err)
		} else {
			m.command.archived, m.command.searchErr = cleanArchived(msg.list), ""
			m.command.archived.Search = msg.words
		}
		m.refreshPalette()
	}
	if !m.command.again {
		return m, nil
	}
	m.command.again = false
	if !m.command.open || m.command.words() == "" {
		return m, nil
	}
	return m, m.searchArchivedFor()
}

// ── Running a row ───────────────────────────────────────────────────────

// runPalette closes the palette and runs the selected row, recording it as
// recent: an action through its key's own path; a view, agent, theme or
// setting as below. Inapplicable rows do nothing. Rows follow the board as
// it changes, but an action on the palette's agent rechecks that the
// selection is still on it, since its key acts on the selected agent:
// acting on another is the one thing it must not do. So does one on its
// host.
func (m Model) runPalette() (tea.Model, tea.Cmd) {
	it, ok := m.command.selected()
	if !ok || it.why != "" {
		return m, nil
	}
	target, _, gone := m.paletteAgent()
	_, ofHost := verbNamed(it.name)
	signsIn, ofSignIn := signInOf(it.name)
	signInOn, logs, changed := m.command.signInOn, m.command.logIn, m.command.keyChanged
	needs, _ := m.hostToLogIn()
	if gone && it.ofAgent || ofHost && m.paletteHost() != m.command.host || ofSignIn && !m.offersSignIn(signInOn, signsIn) ||
		it.name == logInRow && needs != logs || it.name == replaceKeyRow && m.keyChanged() != changed {
		m.refreshPalette()
		return m, nil
	}
	m.closePalette()
	m.recent = ranLately(m.recent, it.id)
	switch it.kind {
	case kindAction:
		if isRestartRow(it.name) {
			return m.runRestart(it.name, target)
		}
		if isMoveRow(it.name) {
			return m.runMove(it.name, target)
		}
		if it.name == chiefNewRow {
			return m.askChief(true)
		}
		if it.name == deskRow {
			return m, m.openDesk()
		}
		if t, ok := m.taskHere(); ok && it.name == keys.OpenTask {
			return m.openTask(t)
		}
		if it.name == keys.CallOffTask {
			return m.callOffTask()
		}
		if slices.Contains(sorts, it.name) {
			m.sortAgents(it.name)
			return m, nil
		}
		if it.name == starRow {
			return m.starAttn()
		}
		if it.name == newsRow {
			m.renews.news = &newsPanel{}
			return m, nil
		}
		if it.name == keys.Setup {
			return m.openSetup()
		}
		if ofSignIn {
			return m.signInAlone(signInOn, signsIn)
		}
		if it.name == logInRow {
			return m.logInTo(logs)
		}
		if it.name == replaceKeyRow {
			return m.checkKey(changed)
		}
		return m.onSharedKey(it.name)
	case kindView:
		return m.goTo(it.name)
	case kindAgent, kindArchived:
		return m.goToAgent(it)
	case kindTheme:
		return m.saveSetting(model.KeyChange{Theme: model.Theme(it.name)}, model.Theme(it.name) == m.theme)
	case kindSetting:
		return m.saveSetting(model.KeyChange{Mouse: model.Mouse(it.name)}, model.Mouse(it.name) == m.mouse)
	case kindStatusLine:
		return m.saveSetting(model.KeyChange{StatusLine: model.StatusLine(it.name)}, model.StatusLine(it.name) == m.statusLine)
	}
	return m, nil
}

// goTo goes to view name: the board, Archived, the chief view, the keys
// (?), or a tab of the current agent, opening its view if needed.
func (m Model) goTo(name string) (tea.Model, tea.Cmd) {
	switch name {
	case viewBoard:
		return m.openBoard()
	case viewAgents:
		return m.openAgents()
	case viewChief:
		return m.openChief()
	case memoryRow:
		return m.openMemory()
	case viewSearch:
		return m.openSearch()
	case viewLibrary:
		return m.openLibrary()
	case viewHosts:
		return m.openHosts()
	case viewArchived:
		var closed tea.Cmd
		if m.open.id != "" {
			closed = m.closeAgent()
			if m.archived.open {
				return m, closed
			}
		}
		next, cmd := m.openArchived()
		return next, tea.Batch(closed, cmd)
	case viewKeys:
		m.openHelp()
		return m, nil
	}
	t, ok := tabFor(name)
	if !ok {
		return m, nil
	}
	if m.open.id != "" {
		return m.showTab(t)
	}
	if a, ok := m.current(); ok {
		return m.openAgent(a, t)
	}
	return m, nil
}

// goToAgent goes to the agent of row it: from an agent view, its view on the
// same tab, as ] does; in a table of agents that lists it, it is selected
// there, a search that hides it cleared; elsewhere, a board agent is
// selected there with Archived closed, and an archived one opens in its
// view.
func (m Model) goToAgent(it paletteItem) (tea.Model, tea.Cmd) {
	switch {
	case m.open.id != "":
		return m.openAgent(it.agent, m.open.tab)
	case it.kind == kindArchived:
		return m.openAgent(it.agent, tabOverview)
	}
	is := func(a model.Agent) bool { return a.ID == it.agent.ID }
	if t, s, ok := m.agentList(); ok && slices.ContainsFunc(t.rows, is) {
		if !slices.ContainsFunc(t.shownRows(*s), is) {
			s.search.clear()
		}
		s.key = it.agent.ID
		return m, nil
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.selID = it.agent.ID
	m.follow()
	return m, nil
}

// saveSetting has the daemon write change (theme, mouse or status line) to
// config.yaml, as a rebinding is written; the board draws in a new theme
// until it answers. A setting already in use is reported and not written.
func (m Model) saveSetting(change model.KeyChange, inUse bool) (tea.Model, tea.Cmd) {
	if inUse {
		what, value := settingWords(change)
		m.addToast(toastInfo, fmt.Sprintf("The %s is %s already", what, value))
		return m, nil
	}
	if change.Theme != "" {
		m.savingTheme = change.Theme
	}
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		km, err := api.ChangeKeys(ctx, change)
		return settingSavedMsg{change: change, keys: km, err: err}
	}
}

// onSettingSaved takes in the keys and settings a change returned, drawing
// and taking the mouse as they say at once, and toasts it; or why it
// wasn't saved, reverting to the board's theme. The saved theme stops being
// drawn as an override unless another was asked for since. A saved view
// isn't toasted: the screen changing says it.
func (m Model) onSettingSaved(msg settingSavedMsg) (tea.Model, tea.Cmd) {
	if msg.change.Theme == m.savingTheme {
		m.savingTheme = ""
	}
	if msg.change.View != "" && msg.change.View == m.savingView {
		m.savingView = ""
	}
	what, value := settingWords(msg.change)
	if msg.err != nil {
		m.addToast(toastErr, fmt.Sprintf("%s %s: %s", what, value, cleanErr(msg.err)))
		m.track()
		return m, nil
	}
	m.keys = servedKeymap(msg.keys, m.actions)
	m.takeTheme(msg.keys.Theme)
	mouse := m.takeMouse(msg.keys.Mouse)
	m.statusLine = msg.keys.StatusLine
	m.takeView(msg.keys.View)
	m.track()
	if msg.change.View == "" {
		m.addToast(toastOK, fmt.Sprintf("The %s is %s now, saved in config.yaml", what, value))
	}
	return m, mouse
}

// settingWords names the setting change sets and its value, for a toast
// (the status line's value as where it shows).
func settingWords(change model.KeyChange) (what, value string) {
	switch {
	case change.Theme != "":
		return "theme", string(change.Theme)
	case change.StatusLine == model.StatusLineOn:
		return "status line", "on everywhere"
	case change.StatusLine == model.StatusLineBoard:
		return "status line", "on in the board's tab alone"
	case change.StatusLine != "":
		return "status line", string(change.StatusLine)
	case change.View != "":
		return "view", string(change.View)
	}
	return "mouse", string(change.Mouse)
}

// previewTheme is the selected row's theme while the palette is open on an
// applicable one: the board draws in it, undimmed, until Enter keeps it or
// the selection or Esc leaves it.
func (m Model) previewTheme() (model.Theme, bool) {
	if !m.command.open {
		return "", false
	}
	if it, ok := m.command.selected(); ok && it.kind == kindTheme && it.why == "" {
		return model.Theme(it.name), true
	}
	return "", false
}

// drawnTheme is the theme drawn instead of the board's own: the palette's
// preview, or else one being saved.
func (m Model) drawnTheme() (model.Theme, bool) {
	if t, ok := m.previewTheme(); ok {
		return t, true
	}
	return m.savingTheme, m.savingTheme != ""
}
