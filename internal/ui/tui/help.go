package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The keys (?): what each key does in each view, the registry's actions,
// and rebinding. Select a row, press the rebind key, then the new key: a
// key free wherever the binding acts is saved to config.yaml at once, one
// held by another binding there is offered as a swap, and a reserved key
// (ctrl+c included) is refused with why; esc gives up. The reset key
// restores a binding's defaults, asking to undo a swap if one is involved.
// The key pressed as the new key is never acted on. / searches the rows as
// you type, as the board's search does; the box keeps one size meanwhile.

const (
	// maxHelpWidth is the keys panel's widest in two columns, wideHelpWidth in
	// three, when the screen has room.
	maxHelpWidth  = 78
	wideHelpWidth = 116
	// minHelpColumn is the narrowest key column.
	minHelpColumn = 30
	// minKeyWidth and maxKeyWidth bound the key column: the widest keys of a
	// row plus key-cap padding and a gap.
	minKeyWidth = 8
	maxKeyWidth = 16
	// helpSearchKey focuses the keys' search where no binding of the keys
	// view has it, as / searches the board.
	helpSearchKey = "/"
)

// stage is where a rebinding stands.
type stage int

const (
	browsing  stage = iota
	recording       // the next key pressed is the new key
	asking          // swap the key with another binding, or reset both?
	saving          // the change is on its way to the daemon
)

// keysHelp is the open keys view: the selected row among those the search
// keeps, the first line shown, the search, and the rebinding's stage.
type keysHelp struct {
	open       bool
	row, start int
	search     search
	stage      stage
	// change is what the rebinding saves (asked about while asking, sent while
	// saving); rebound is the binding being changed, other the binding a swap
	// takes its key from, or a reset restores with it.
	change  model.KeyChange
	rebound string
	other   string
	// note is the keys view's last message: a refusal or a question.
	note string
}

// keyRow is one row of the keys: a binding by name and what it does in its
// section's view, or a reserved key, shown but never selected.
type keyRow struct {
	name, does string
	reserved   string
}

type keySection struct {
	title string
	rows  []keyRow
}

// keyRef is a binding row by its section and binding, which stay the same
// as the search narrows and widens the rows.
type keyRef struct{ section, name string }

// keySections are the keys' sections in selection order: board, agent (all
// four views: the board, Agents, Archived and the agent view), Agents' own
// (its sorting), switching views (everywhere but an agent's view),
// transcript, Archived, Hosts, Conversations tab and Search, Background tab, agent
// view, reserved keys, the keys' own, and the chief's proposals' (on an
// agent's Overview and in the chief's view). A binding shows in each section whose view it acts in;
// Agents takes the board's keys, so its section has only its sorting.
// helpColumns lays them out.
func (m Model) keySections() []keySection {
	board := keySection{"ON THE BOARD", []keyRow{
		{name: keys.MoveLeft, does: "column left"}, {name: keys.MoveRight, does: "column right"},
		{name: keys.MoveDown, does: "move down"}, {name: keys.MoveUp, does: "move up"},
		{name: keys.First, does: "first"}, {name: keys.Last, does: "last"},
		{name: keys.NextNeedsYou, does: "next that needs you"}, {name: keys.Details, does: "details →"},
		{name: keys.Transcript, does: "its transcript →"},
		{name: keys.Archived, does: "archived →"}, {name: keys.Search, does: "search as you type"},
		{name: keys.New, does: "new agent"}, {name: keys.Chief, does: "chief of staff"}, {name: keys.Setup, does: "set up attn"}, {name: keys.Quit, does: "quit"},
	}}
	views := keySection{"OUTSIDE AN AGENT'S VIEW", []keyRow{
		{name: keys.ViewBoard, does: "the board"}, {name: keys.ViewAgents, does: "every agent"}, {name: keys.ViewHosts, does: "the hosts"},
		{name: keys.ViewChief, does: "the chief's view"}, {name: keys.ViewMemory, does: "the chief's memory"},
		{name: keys.ViewSearch, does: "search conversations"},
	}}
	shared := keySection{"ON THE AGENT, IN ALL FOUR VIEWS", []keyRow{
		{name: keys.GoToTab, does: "open here, zoom, go to ↗"},
		{name: keys.OpenTab, does: "open in a tab ↗"},
		{name: keys.Split, does: "open beside the board ↗"}, {name: keys.Shell, does: "shell beside the board ↗"},
	}}
	for _, act := range m.actions {
		if _, bound := m.keys.binding(act.Name); !bound || !usable(act) {
			continue
		}
		does := strings.ToLower(act.Label) + navArrow(act.Nav)
		if act.Confirm {
			does += " (asks first)"
		}
		shared.rows = append(shared.rows, keyRow{name: act.Name, does: does})
	}
	archived := keySection{"IN THE ARCHIVED VIEW", []keyRow{
		{name: keys.Search, does: "search as you type"}, {name: keys.PageDown, does: "page down"}, {name: keys.PageUp, does: "page up"},
	}}
	if _, bound := m.keys.binding(model.ActionResume); bound {
		archived.rows = append(archived.rows, keyRow{name: model.ActionResume, does: "bring it back"})
	}
	archived.rows = append(archived.rows, keyRow{name: keys.Details, does: "details →"}, keyRow{name: keys.Transcript, does: "its transcript →"},
		keyRow{name: keys.Back, does: "back ←"})
	hosts := keySection{"IN HOSTS", []keyRow{{name: keys.HostAgents, does: "its agents →"}, {name: keys.Details, does: "its details →"},
		{name: keys.AddHost, does: "add a host"}, {name: keys.PauseHost, does: "pause it"}, {name: keys.ResumeHost, does: "resume it"},
		{name: keys.DestroyHost, does: "destroy it (asks first)"}}}
	agents := keySection{"IN AGENTS", []keyRow{
		{name: keys.SortTitle, does: "sort by title ↑↓"}, {name: keys.SortFolder, does: "by folder ↑↓"},
		{name: keys.SortHost, does: "by host ↑↓"}, {name: keys.SortSince, does: "by time in state ↑↓"},
		{name: keys.SortAge, does: "by age ↑↓"}, {name: keys.SortContext, does: "by context ↑↓"},
		{name: keys.SortOff, does: "attention order"},
	}}
	agent := keySection{"IN THE AGENT VIEW", []keyRow{
		{name: keys.Back, does: "back ←"}, {name: keys.Previous, does: "previous agent"}, {name: keys.Next, does: "next agent"},
		{name: keys.MoveDown, does: "scroll down"}, {name: keys.MoveUp, does: "scroll up"},
		{name: keys.PageDown, does: "page down"}, {name: keys.PageUp, does: "page up"},
		{name: keys.NextTab, does: "next tab"}, {name: keys.PreviousTab, does: "previous tab"},
		{name: keys.OverviewTab, does: "Overview"}, {name: keys.TranscriptTab, does: "Transcript"},
		{name: keys.ConversationsTab, does: "Conversations"}, {name: keys.EventsTab, does: "Events"},
		{name: keys.BackgroundTab, does: "Background"},
	}}
	transcript := keySection{"IN A TRANSCRIPT", []keyRow{
		{name: keys.Expand, does: "whole output"}, {name: keys.Follow, does: "follow it again"},
		{name: keys.Timestamps, does: "timestamps"}, {name: keys.First, does: "first"}, {name: keys.Last, does: "last, following"},
	}}
	conversations := keySection{"ON CONVERSATIONS, IN SEARCH", []keyRow{{name: keys.OpenConversation, does: "its transcript →"}}}
	background := keySection{"ON THE BACKGROUND TAB", []keyRow{{name: keys.OpenWork, does: "transcript or output →"}}}
	anywhere := keySection{"ANYWHERE", []keyRow{
		{name: keys.Help, does: "these keys"}, {name: keys.Palette, does: "the command palette"},
		{name: keys.Zen, does: strings.ToLower(m.zenLabel())},
		{reserved: keys.Esc, does: "back ←, always"}, {reserved: keys.CtrlC, does: "quit, always"},
	}}
	here := keySection{"IN THE KEYS VIEW", []keyRow{{name: keys.Rebind, does: "rebind the one selected"}, {name: keys.Reset, does: "back to default"}}}
	proposal := keySection{"ON THE CHIEF'S PROPOSALS", []keyRow{{name: keys.AcceptProposal, does: "accept it"}, {name: keys.DeclineProposal, does: "decline it"}}}
	return []keySection{board, shared, agents, views, transcript, archived, hosts, conversations, background, agent, anywhere, here, proposal}
}

// helpColumns splits the sections, in order, into n columns of about equal
// height.
func helpColumns(sections []keySection, n int) [][]keySection {
	switch n {
	case 3:
		return [][]keySection{sections[:3], sections[3:9], sections[9:]}
	case 2:
		return [][]keySection{sections[:4], sections[4:]}
	}
	return [][]keySection{sections}
}

// selectable is every binding row the search keeps, in selection order:
// down the left column, then the right.
func (m Model) selectable() []keyRef {
	var out []keyRef
	for _, s := range m.keySections() {
		for _, r := range s.rows {
			if r.reserved == "" && m.keeps(s, r) {
				out = append(out, keyRef{s.title, r.name})
			}
		}
	}
	return out
}

// selectedRef is the selected row, or none while no row is kept.
func (m Model) selectedRef() keyRef {
	if rows := m.selectable(); m.help.row < len(rows) {
		return rows[m.help.row]
	}
	return keyRef{}
}

// selectedBinding is the selected row's binding.
func (m Model) selectedBinding() (model.Binding, bool) {
	return m.keys.binding(m.selectedRef().name)
}

// keeps reports whether the search keeps row r of section s: whether its
// text (keyText) holds each of the words, whatever the case, as a table's
// search matches its rows.
func (m Model) keeps(s keySection, r keyRow) bool {
	return holdsEach(m.keyText(s, r), strings.Fields(strings.ToLower(m.help.search.words())))
}

// keyText is what the search reads of row r in section s, in lower case:
// its keys as shown and as typed, what it does, the section's title, and
// its binding's name, label and synonyms.
func (m Model) keyText(s keySection, r keyRow) string {
	b, _ := m.keys.binding(r.name)
	text := slices.Concat([]string{m.rowCaps(r), r.does, s.title, b.Name, b.Label}, b.Keys, synonymsOf(r.name))
	return strings.ToLower(strings.Join(text, " "))
}

// synonymsOf is the other words the palette finds binding name's row by:
// its action's, or those of the tab or view it goes to.
func synonymsOf(name string) []string {
	if s, ok := actionSynonyms[name]; ok {
		return s
	}
	if i := slices.IndexFunc(tabs, func(t tabSpec) bool { return t.binding == name }); i >= 0 {
		return tabSynonyms[i]
	}
	return viewSynonyms[bindingViews[name]]
}

// bindingViews is the palette's view row for each binding that goes to a
// view.
var bindingViews = map[string]string{
	keys.ViewBoard: viewBoard, keys.ViewAgents: viewAgents, keys.ViewHosts: viewHosts, keys.ViewChief: viewChief,
	keys.ViewMemory: memoryRow, keys.ViewSearch: viewSearch, keys.Archived: viewArchived, keys.Help: viewKeys,
}

// openHelp opens the keys with the first row selected.
func (m *Model) openHelp() { m.help = keysHelp{open: true} }

// stepHelp moves the selection d rows among those the search keeps.
func (m *Model) stepHelp(d int) {
	m.help.row, m.help.note = max(min(m.help.row+d, len(m.selectable())-1), 0), ""
	m.trackHelp()
}

// keepHelpRow selects ref's row where the search keeps it, else the first,
// and scrolls to it.
func (m *Model) keepHelpRow(ref keyRef) {
	m.help.row = max(slices.Index(m.selectable(), ref), 0)
	m.trackHelp()
}

// searchedHelp follows a change of the search's words: the note goes, and
// the list shows from its top with the selection on ref's row while the
// search keeps it, else on the first match.
func (m *Model) searchedHelp(ref keyRef) {
	m.help.note, m.help.start = "", 0
	m.keepHelpRow(ref)
}

// onHelpSearchKey handles a key while you type the search: each change of
// the words narrows the rows (searchedHelp); ↑ and ↓, and ctrl+p and ctrl+n
// as in the palette, move among them; Enter keeps the search and Esc
// clears it, both returning the keys to the list (search.key).
func (m Model) onHelpSearchKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ref := m.selectedRef()
	switch msg.String() {
	case "ctrl+p":
		m.stepHelp(-1)
		return m, nil
	case "ctrl+n":
		m.stepHelp(1)
		return m, nil
	}
	switch m.help.search.key(msg) {
	case typedWords:
		m.searchedHelp(ref)
	case typedUp:
		m.stepHelp(-1)
	case typedDown:
		m.stepHelp(1)
	case typedNothing:
	}
	return m, nil
}

// pasteInHelp pastes into the search while you type it.
func (m *Model) pasteInHelp(text string) {
	ref := m.selectedRef()
	if m.help.search.paste(text) {
		m.searchedHelp(ref)
	}
}

// recording reports whether the keys wait for a new key, which then
// receives every key press, ctrl+c included.
func (m Model) recording() bool { return m.help.open && m.help.stage == recording }

// onHelpKey handles a key in the keys view: the new key while recording, y
// or n while asking about a swap or two-binding reset, the search's while
// you type it; otherwise moving, searching, rebinding, resetting, closing,
// the palette, or switching the view beneath. Esc clears a kept search
// before it closes the keys. Nothing else acts.
func (m Model) onHelpKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch m.help.stage {
	case recording:
		return m.record(k)
	case asking:
		switch k {
		case "y":
			return m.saveChange()
		case "n", keys.Esc:
			m.help.stage, m.help.note = browsing, ""
		}
		return m, nil
	case browsing, saving:
	}
	if m.help.search.typing {
		return m.onHelpSearchKey(msg)
	}
	if k == keys.Esc {
		if m.help.search.on() {
			ref := m.selectedRef()
			m.help.search.clear()
			m.searchedHelp(ref)
			return m, nil
		}
		m.help = keysHelp{}
		return m, nil
	}
	switch m.keys.in(model.KeyViewKeys, k) {
	case "":
		if k == helpSearchKey {
			m.help.search.start()
			m.help.note = ""
		}
	case keys.Back, keys.Help:
		m.help = keysHelp{}
	case keys.Palette:
		m.openPalette()
		return m, nil
	case keys.Zen:
		return m.switchView()
	case keys.MoveDown:
		m.stepHelp(1)
	case keys.MoveUp:
		m.stepHelp(-1)
	case keys.PageDown:
		m.pageHelp(1)
		return m, nil
	case keys.PageUp:
		m.pageHelp(-1)
		return m, nil
	case keys.Rebind:
		if _, ok := m.selectedBinding(); ok && m.help.stage == browsing && m.canSaveKeys() {
			m.help.stage, m.help.note = recording, ""
		}
	case keys.Reset:
		if m.help.stage == browsing && m.canSaveKeys() {
			return m.resetSelected()
		}
	}
	m.trackHelp()
	return m, nil
}

// canSaveKeys reports whether the daemon serves keys, and so accepts
// changes; if not, the note says so.
func (m *Model) canSaveKeys() bool {
	if !m.keys.served {
		m.help.note = "this daemon can't save keys: it runs an attn from before your keys (attn daemon restart runs this one)"
	}
	return m.keys.served
}

// record takes k as the selected binding's new key: saved at once if free
// wherever it acts, asked about if another binding has it there, refused
// with why if no binding can take it (ctrl+c and reserved keys) or a swap
// would leave a key bound twice; then another key can be pressed. Esc gives
// up.
func (m Model) record(k string) (tea.Model, tea.Cmd) {
	if k == keys.Esc {
		m.help.stage, m.help.note = browsing, ""
		return m, nil
	}
	b, ok := m.selectedBinding()
	if !ok {
		m.help.stage = browsing
		return m, nil
	}
	key, err := keys.Parse(k)
	if err != nil {
		m.help.note = err.Error()
		return m, nil
	}
	set, other, err := keys.Rebinding(m.keys.bindings, b.Name, key)
	if err != nil {
		m.help.note = strings.TrimPrefix(err.Error(), keys.ErrRebind.Error()+": ")
		return m, nil
	}
	m.help.change, m.help.rebound, m.help.other = model.KeyChange{Set: set}, b.Name, ""
	if other == nil {
		return m.saveChange()
	}
	m.help.stage, m.help.other = asking, other.Binding.Name
	m.help.note = fmt.Sprintf("%s is already %s: swap them?", keys.Cap(key), other)
	if len(b.Keys) == 0 {
		m.help.note = fmt.Sprintf("%s is already %s: take it from %s, which keeps no key?", keys.Cap(key), other, other.Binding.Label)
	}
	return m, nil
}

// resetSelected restores the selected binding's defaults: at once if no
// other binding now has one of them; after asking if that binding can also
// return to its defaults (undoing a swap); refused with why if the defaults
// are already set or restoring would bind a key twice.
func (m Model) resetSelected() (tea.Model, tea.Cmd) {
	b, ok := m.selectedBinding()
	switch {
	case !ok:
		return m, nil
	case !b.Yours:
		m.help.note = b.Label + " has default keys already"
		return m, nil
	}
	reset, key, err := keys.Resetting(m.keys.bindings, b.Name)
	if err != nil {
		m.help.note = strings.TrimPrefix(err.Error(), keys.ErrReset.Error()+": ")
		return m, nil
	}
	m.help.change, m.help.rebound, m.help.other = model.KeyChange{Reset: reset}, b.Name, ""
	if len(reset) == 1 {
		return m.saveChange()
	}
	other, _ := m.keys.binding(reset[1])
	m.help.stage, m.help.other = asking, other.Name
	m.help.note = fmt.Sprintf("%s is %s now: put both back to default?", keys.Cap(key), other.Label)
	return m, nil
}

// keysSavedMsg is the result of a key change: the daemon's resulting keys.
type keysSavedMsg struct {
	change         model.KeyChange
	rebound, other string
	keys           model.KeyMap
	err            error
}

func (m Model) saveChange() (tea.Model, tea.Cmd) {
	m.help.stage, m.help.note = saving, ""
	ctx, api, change, rebound, other := m.ctx, m.api, m.help.change, m.help.rebound, m.help.other
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		km, err := api.ChangeKeys(ctx, change)
		return keysSavedMsg{change: change, rebound: rebound, other: other, keys: km, err: err}
	}
}

// onKeysSaved takes in the keys a change returned and toasts it; a failed
// change is reported in the keys view while open, else in a toast. The
// selection stays on its row while the search, which reads the keys, keeps
// it.
func (m Model) onKeysSaved(msg keysSavedMsg) (tea.Model, tea.Cmd) {
	if m.help.stage == saving {
		m.help.stage = browsing
	}
	if msg.err != nil {
		label := msg.rebound
		if b, ok := m.keys.binding(msg.rebound); ok {
			label = b.Label
		}
		text := "rebind " + label + ": " + cleanErr(msg.err)
		if m.help.open {
			m.help.note = text
		} else {
			m.addToast(toastErr, text)
		}
		return m, nil
	}
	ref := m.selectedRef()
	m.keys = servedKeymap(msg.keys, m.actions)
	if m.help.open {
		m.keepHelpRow(ref)
	}
	m.addToast(toastOK, m.savedText(msg))
	return m, nil
}

// savedText says what a saved change did to the keys.
func (m Model) savedText(msg keysSavedMsg) string {
	label := func(name string) string {
		b, _ := m.keys.binding(name)
		return b.Label
	}
	when, end := "now", "saved in config.yaml"
	if len(msg.change.Reset) > 0 {
		when, end = "again", "back to default; config.yaml no longer sets it"
		if msg.other != "" {
			end = "back to default; config.yaml no longer sets them"
		}
	}
	text := fmt.Sprintf("%s is %s %s", label(msg.rebound), m.keys.caps(msg.rebound), when)
	if msg.other != "" {
		text += fmt.Sprintf(", and %s %s", label(msg.other), m.keys.caps(msg.other))
	}
	return text + ", " + end
}

// trackHelp scrolls the selected row into view, with its section title
// when it is the section's first (titledHelp).
func (m *Model) trackHelp() {
	lines, at := m.keyLines(m.helpWidth() - 3)
	m.help.start, _ = m.titledHelp(len(lines), at, m.help.start)
}

// titledHelp is the lines [start, end) of the keys' n lines that show the
// selected row from start, given each row's position at (keyLines),
// including its section title when it is the first row, as the palette does
// with headings.
func (m Model) titledHelp(n int, at []keyAt, start int) (int, int) {
	room := m.helpRoom()
	if m.help.row < len(at) {
		start, _ = rowStack.window(n, room, at[m.help.row].head, start)
	}
	return rowStack.window(n, room, m.helpLine(at), start)
}

// pageHelp turns the keys the search keeps a page in direction d (1 down,
// -1 up) by lines, as a list turns its rows (stack.turn), selecting a row
// the page shows (pagedRow). Selecting a section's first row brings its
// title into view (titledHelp), but going down only if the window still
// shows a new line: in a one- or two-line window, the title sits just above
// the kept row and showing it would undo the page on every press. If the
// window already shows that end, it stays and the selection goes to the
// furthest row shown (furthestRow).
func (m *Model) pageHelp(d int) {
	lines, at := m.keyLines(m.helpWidth() - 3)
	if len(at) == 0 {
		return
	}
	n, room := len(lines), m.helpRoom()
	shown, end := rowStack.window(n, room, m.helpLine(at), m.help.start)
	m.help.note = ""
	start, line, ok := rowStack.turn(n, room, shown, end, d)
	if !ok {
		m.help.row = furthestRow(at, d, shown, end)
		return
	}
	start, last := rowStack.window(n, room, line, start)
	m.help.row = pagedRow(at, m.help.row, d, line, start, last)
	m.help.start = start
	if titled, last := m.titledHelp(n, at, start); d < 0 || last > end {
		m.help.start = titled
	}
}

// pagedRow is the row a page in direction d selects from row, given each
// row's position at, the window then showing [start, end) and line being
// the one the page brought to its edge: the row nearest row in j/k order
// between that line and the window's other end; if a small window shows no
// row there (a section's blank line and title, the reserved keys), the
// first row past them, which the window follows, so no row goes by unseen.
func pagedRow(at []keyAt, row, d, line, start, end int) int {
	lo, hi := line, end-1
	if d < 0 {
		lo, hi = start, line
	}
	if r, found := nearestRow(at, row, d, func(l int) bool { return l >= lo && l <= hi }); found {
		return r
	}
	next, found := 0, false
	for _, a := range at {
		if d*(a.line-line) > 0 && (!found || d*(a.line-next) < 0) {
			next, found = a.line, true
		}
	}
	if !found {
		return row
	}
	r, _ := nearestRow(at, row, d, func(l int) bool { return l == next })
	return r
}

// furthestRow is the row furthest in direction d, in j/k order, among those
// the lines [start, end) show: where a page goes when the window already
// shows that end, as vim's cursor goes to the last or first line.
func furthestRow(at []keyAt, d, start, end int) int {
	far := 0
	if d > 0 {
		far = len(at) - 1
	}
	r, _ := nearestRow(at, far, d, func(l int) bool { return l >= start && l < end })
	return r
}

// nearestRow is the row of at nearest row whose line satisfies in, looking
// in direction d first, then the other way; found is false (and the result
// row) when none does.
func nearestRow(at []keyAt, row, d int, in func(line int) bool) (int, bool) {
	for _, way := range []int{d, -d} {
		for i := row; i >= 0 && i < len(at); i += way {
			if in(at[i].line) {
				return i, true
			}
		}
	}
	return row, false
}

// helpLine is the selected row's line, given every row's position at
// (keyLines).
func (m Model) helpLine(at []keyAt) int {
	if m.help.row < len(at) {
		return at[m.help.row].line
	}
	return 0
}

// helpBox is the keys, in two columns when they fit, under a fixed title and
// the search, with a line about the selected binding or the rebinding in
// progress. Keys taller than the screen scroll with the selection, the first
// and last rows counting those above and below. The list and the note each
// keep their height for the screen's size (helpHeight, noteRoom), so nothing
// moves as the selection, the search or the rebinding changes them.
func (m Model) helpBox() string {
	w := m.helpWidth()
	inner := w - 3
	lines, at := m.keyLines(inner)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	var shown []string
	if len(lines) == 0 {
		shown = append(shown, faint.Render(ansi.Truncate("no key matches “"+strings.TrimSpace(m.help.search.words())+"”", inner, "…")))
	} else {
		start, end := rowStack.window(len(lines), m.helpRoom(), m.helpLine(at), m.help.start)
		shown = slices.Clone(lines[start:end])
		if start > 0 {
			shown = append([]string{faint.Render(fmt.Sprintf("▲ %d more lines", start))}, shown...)
		}
		if end < len(lines) {
			shown = append(shown, faint.Render(fmt.Sprintf("▼ %d more lines", len(lines)-end)))
		}
	}
	for len(shown) < m.helpHeight(inner) {
		shown = append(shown, "")
	}
	note := m.helpNote(inner)
	for len(note) < m.noteRoom() {
		note = append(note, "")
	}
	title := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("Keys")
	out := append([]string{spread(title, m.helpHints(inner-lipgloss.Width(title)-2), inner), m.helpSearch(inner), ""}, shown...)
	out = append(out, "")
	out = append(out, note...)
	return m.panel(out, w, m.pal.accent)
}

// helpSearch is the line under the title: / and the words searched for,
// with the cursor while you type them; without words, faintly, what the
// search reads.
func (m Model) helpSearch(w int) string {
	const reads = "keys, what they do, where they act"
	s := m.help.search
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	if !s.typing && s.box.empty() {
		return faint.Render(ansi.Truncate(helpSearchKey+" search "+reads, w, "…"))
	}
	line := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render(helpSearchKey) + " "
	switch {
	case !s.typing:
		return line + lipgloss.NewStyle().Foreground(m.pal.strong).Render(ansi.Truncate(strings.TrimSpace(s.words()), w-2, "…"))
	case s.box.empty():
		return line + s.box.line(w-2, m.pal.fieldStyle(m.pal.strong)) + faint.Render(ansi.Truncate(" "+reads, w-3, "…"))
	}
	return line + s.box.line(w-2, m.pal.fieldStyle(m.pal.strong))
}

// helpHints are the keys view's own hints, as many as fit in w: search
// drops first (the line under them shows it), then reset and select, then
// rebind; close stays, or clear while a search is kept. While you type the
// search, its own keys.
func (m Model) helpHints(w int) string {
	forms := [][]string{{"↑ ↓", "select", "⏎", "keep", keys.Esc, "clear"}, {"⏎", "keep", keys.Esc, "clear"}, {keys.Esc, "clear"}}
	if !m.help.search.typing {
		selecting := m.keys.pairOf(keys.MoveDown, keys.MoveUp, " ", "select")
		rebinding, resetting := m.keys.pair(keys.Rebind, "rebind"), m.keys.pair(keys.Reset, "default")
		searching, closing := []string{helpSearchKey, "search"}, []string{keys.Esc, "close"}
		if m.help.search.on() {
			searching[1], closing[1] = "edit", "clear"
		}
		if m.keys.in(model.KeyViewKeys, helpSearchKey) != "" {
			searching = nil
		}
		forms = [][]string{
			slices.Concat(selecting, searching, rebinding, resetting, closing),
			slices.Concat(selecting, rebinding, resetting, closing),
			slices.Concat(selecting, rebinding, closing),
			slices.Concat(rebinding, closing),
			closing,
		}
	}
	var hints string
	for _, form := range forms {
		if hints = m.pal.keyHints(form...); lipgloss.Width(hints) <= w {
			break
		}
	}
	return hints
}

// helpWidth is the keys panel's width, bar and margins included.
func (m Model) helpWidth() int {
	if m.w-4 >= wideHelpWidth {
		return wideHelpWidth
	}
	return min(maxHelpWidth, m.w-4)
}

const (
	// maxNoteLines is the most lines the note under the keys wraps to, which
	// it always has room for where the screen allows (noteRoom).
	maxNoteLines = 3
	// helpChrome is the keys box's lines besides the list and the note: the
	// padding above and below, the title, the search, and the blank lines over
	// and under the list.
	helpChrome = 6
	// minHelpRoom is the least room the list keeps before the note gives up a
	// line: a row and the counts above and below it.
	minHelpRoom = 3
)

// noteRoom is the lines the note under the keys takes whatever it says, so
// a refusal or a question never moves the list: maxNoteLines, fewer only on
// a screen too short to leave the list minHelpRoom.
func (m Model) noteRoom() int { return min(maxNoteLines, max(m.h-helpChrome-minHelpRoom, 1)) }

// helpRoom is the lines of keys that fit between the search and the note.
func (m Model) helpRoom() int { return max(m.h-helpChrome-m.noteRoom(), 1) }

// helpHeight is the list's height in the box: its room, or the whole list's
// lines where fewer, as if unsearched, so a search that narrows the list
// leaves blank lines under it rather than shrink the box. Computed purely from
// section/row counts without rendering the full help panel a second time.
func (m Model) helpHeight(inner int) int {
	sections := m.keySections()
	colLines := func(secs []keySection) int {
		n := 0
		for _, s := range secs {
			if len(s.rows) == 0 {
				continue
			}
			if n > 0 {
				n++
			}
			n += 1 + len(s.rows)
		}
		return n
	}
	for _, n := range []int{3, 2} {
		if (inner-sectionGap*(n-1))/n < minHelpColumn {
			continue
		}
		tallest := 0
		for _, col := range helpColumns(sections, n) {
			tallest = max(tallest, colLines(col))
		}
		return min(tallest, m.helpRoom())
	}
	total := 0
	for i, col := range helpColumns(sections, 1) {
		if i > 0 {
			total++
		}
		total += colLines(col)
	}
	return min(total, m.helpRoom())
}

// helpNote is the text under the keys, wrapped to w and cut to its room
// (noteRoom): the pending question or refusal; otherwise the selected
// binding, where it acts, and whether its keys are yours; nothing while the
// search keeps no binding.
func (m Model) helpNote(w int) []string {
	b, ok := m.selectedBinding()
	n := m.noteRoom()
	accent := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true)
	warn := lipgloss.NewStyle().Foreground(m.pal.stuck)
	errored := lipgloss.NewStyle().Foreground(m.pal.errored)
	var line string
	switch {
	case m.help.stage == asking:
		yes := "swap"
		if len(m.help.change.Reset) > 0 {
			yes = "put both back"
		}
		lines := append(wrapNote(warn.Render(m.help.note), w, max(n-1, 1)), m.pal.keyHints("y", yes, "n", "keep them"))
		return lines[:min(len(lines), n)]
	case m.help.stage == recording && m.help.note != "":
		line = errored.Render(m.help.note + "; press another key, or esc")
	case m.help.stage == recording:
		line = accent.Render("press the new key for " + b.Label + " · esc gives up · esc and ctrl+c are reserved")
	case m.help.stage == saving:
		line = lipgloss.NewStyle().Foreground(m.pal.faint).Render("saving in config.yaml…")
	case m.help.note != "":
		line = errored.Render(m.help.note)
	case !ok:
		return nil
	default:
		line = m.aboutBinding(b)
	}
	return wrapNote(line, w, n)
}

// wrapNote wraps line to w and cuts it to n lines.
func wrapNote(line string, w, n int) []string {
	lines := strings.Split(ansi.Wrap(line, w, ""), "\n")
	if len(lines) > n {
		lines = lines[:n]
		lines[n-1] = ansi.Truncate(lines[n-1]+" …", w, "…")
	}
	return lines
}

// aboutBinding says where b acts and whether its keys are yours or its
// defaults.
func (m Model) aboutBinding(b model.Binding) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	label := b.Label
	if b.Name == keys.Zen {
		label = m.zenLabel()
	}
	text := label + " · " + keys.ViewsWords(b.Views) + " · "
	defaults := make([]string, len(b.Defaults))
	for i, k := range b.Defaults {
		defaults[i] = keys.Cap(k)
	}
	switch {
	case b.Yours && len(defaults) == 0:
		text += "yours, with no default"
	case b.Yours:
		text += "yours; " + strings.Join(defaults, " ") + " by default"
	default:
		text += "default"
	}
	return subtle.Render(text)
}

// keyAt is a binding row's position in the keys' lines: on line, with its
// section title on head if it is the section's first, else head is line.
type keyAt struct{ line, head int }

// keyLines is every key section, inner cells wide, in three or two columns
// when they fit, else stacked, plus each binding row's position, in
// selection order (selectable): the rows the search keeps, each section in
// its own column, those it keeps none of left out, as are columns left
// empty.
func (m Model) keyLines(inner int) (lines []string, at []keyAt) {
	sections := m.keySections()
	searchWords := strings.Fields(strings.ToLower(m.help.search.words()))
	keeps := func(s keySection, r keyRow) bool {
		if len(searchWords) == 0 {
			return true
		}
		return holdsEach(m.keyText(s, r), searchWords)
	}
	row := 0
	// Each column's keys are as wide as its own widest, searched or not, so
	// they keep their place as you type.
	render := func(sections []keySection, w int) ([]string, []keyAt) {
		kw := m.keyWidth(sections)
		var out []string
		var rows []keyAt
		for _, s := range sections {
			var kept []keyRow
			if len(searchWords) == 0 {
				kept = s.rows
			} else {
				for _, r := range s.rows {
					if keeps(s, r) {
						kept = append(kept, r)
					}
				}
			}
			if len(kept) == 0 {
				continue
			}
			if len(out) > 0 {
				out = append(out, "")
			}
			title := len(out)
			out = append(out, m.sectionTitle(s.title))
			first := true
			for _, r := range kept {
				selected := r.reserved == "" && row == m.help.row
				if r.reserved == "" {
					at := keyAt{line: len(out), head: len(out)}
					if first {
						at.head, first = title, false
					}
					rows = append(rows, at)
					row++
				}
				out = append(out, m.keyRowLine(r, kw, w, selected))
			}
		}
		return out, rows
	}
	for _, n := range []int{3, 2} {
		w := (inner - sectionGap*(n-1)) / n
		if w < minHelpColumn {
			continue
		}
		width := 0
		for _, col := range helpColumns(sections, n) {
			l, rows := render(col, w)
			at = append(at, rows...)
			switch {
			case len(l) == 0:
				// A column the search empties gives its place to the next, so the
				// matches start at the left.
			case width == 0:
				lines, width = l, w
			default:
				lines, width = beside(lines, l, width), width+sectionGap+w
			}
		}
		return lines, at
	}
	for i, col := range helpColumns(sections, 1) {
		l, rows := render(col, inner)
		if i > 0 {
			lines = append(lines, "")
		}
		for _, r := range rows {
			at = append(at, keyAt{line: len(lines) + r.line, head: len(lines) + r.head})
		}
		lines = append(lines, l...)
	}
	return lines, at
}

// keyWidth is the key column's width: the widest keys of a row plus key-cap
// padding and a gap, within its bounds.
func (m Model) keyWidth(sections []keySection) int {
	w := 0
	for _, s := range sections {
		for _, r := range s.rows {
			w = max(w, lipgloss.Width(m.rowCaps(r)))
		}
	}
	return min(max(w+3, minKeyWidth), maxKeyWidth)
}

// rowCaps is r's keys as key caps show them.
func (m Model) rowCaps(r keyRow) string {
	if r.reserved != "" {
		return r.reserved
	}
	return m.keys.caps(r.name)
}

// keyRowLine is r, w cells wide with keys kw: key caps, then what it does;
// your own keys in the accent color and marked; the selected row marked on
// the selection surface.
func (m Model) keyRowLine(r keyRow, kw, w int, selected bool) string {
	st := m.pal.styles()
	b, _ := m.keys.binding(r.name)
	capStyle := st.keyCap
	if b.Yours {
		capStyle = st.keyCapAccent
	}
	capped := capStyle.Render(m.rowCaps(r))
	does := st.text.Render(r.does)
	if r.reserved != "" {
		does = st.subtle.Render(r.does)
	}
	if b.Yours {
		does += st.accent.Render("  yours")
	}
	if !selected {
		return " " + fit(capped, kw) + does
	}
	mark := st.accentBold.Render("›")
	return m.pal.withBg(mark+fit(capped, kw)+does, w, m.pal.selected)
}

// navArrow is the arrow a key hint gets for where its action takes you.
func navArrow(n model.Nav) string {
	switch n {
	case model.NavDeeper:
		return " →"
	case model.NavBack:
		return " ←"
	case model.NavLeave:
		return " ↗"
	case model.NavInPlace:
	}
	return ""
}
