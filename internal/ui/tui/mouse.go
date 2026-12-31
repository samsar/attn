package tui

import (
	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// With mouse: on (docs/ui.md; wheel.go for the other settings), a click on a tab
// shows it, and a click on a card, row or record selects it; clicking the selected
// one acts as Enter or d does there, so a double click opens it. The wheel moves
// as j and k do, three lines at a time in a transcript, the Overview or a task's
// page. Under an overlay the mouse does nothing, except that the wheel scrolls the
// palette's and the keys' rows; the pick-up panel leaves selection to the terminal
// so its commands can be copied. A narrow screen's popups take clicks (poptap.go);
// they, and every narrow screen, do with the wheel's setting too
// (takesMouse). Where the mouse isn't taken, any mouse events the terminal still sends
// are ignored.

// takesMouse reports whether the screen takes the mouse: every one with mouse: on,
// and, unless it is off, every narrow one and its popups, for a phone's taps. A terminal that reports the mouse sends no arrows for
// the wheel, so the alternate scroll mode can stay as it is meanwhile.
func (m Model) takesMouse() bool {
	return m.mouse == model.MouseOn || m.mouse != model.MouseOff && (m.slimBands() && !m.overlaid() || m.tapsPopup())
}

// wheelLines is how far one wheel notch scrolls a transcript or the Overview.
const wheelLines = 3

// bodyTop is the screen row the body starts on: below the app bar, the
// location bar, and on a roomy screen the rule and the blank row under the
// location bar (but over a table in a box).
func (m Model) bodyTop() int {
	if m.slimBands() {
		return len(m.narrowTop())
	}
	top := appBarRows + 1
	switch {
	case m.roomy() && m.boxed():
		top++
	case m.roomy():
		top += 2
	}
	return top
}

// onClick acts on a left click at the screen's cell (x, y).
func (m Model) onClick(at tea.Mouse) (tea.Model, tea.Cmd) {
	if !m.takesMouse() || at.Button != tea.MouseLeft || m.overlaid() && !m.tapsPopup() || m.tooSmall() {
		return m, nil
	}
	// On a phone a toast covers most of the width, and a tap on it isn't for the
	// card behind it.
	if (m.slimBands() || m.overlaid()) && m.onToast(at.X, at.Y) {
		return m, nil
	}
	if m.overlaid() {
		return m.tapPopup(at.X, at.Y)
	}
	x, y := at.X-1, at.Y-m.bodyTop()
	w, h := m.bodySize()
	if x < 0 || x >= w || y < 0 || y >= h {
		return m, nil
	}
	switch {
	case m.open.id != "":
		return m.clickAgent(x, y)
	case m.agentsView.open, m.hostView.open:
		return m.clickTable(y)
	case m.said.reading():
		if top := m.agentTop(); y >= top {
			m.clickTranscript(&m.said.read, y-top)
		}
		return m, m.pageCmd()
	case m.said.open:
		return m.clickSaid(y)
	case m.library.open:
		return m.clickLibrary(y)
	case m.chiefOpen && m.mem.open:
		return m.clickMemory(y)
	case m.chiefOpen:
		return m.clickChief(y)
	case m.archived.open:
		return m.clickArchived(y)
	case !m.search.typing:
		return m.clickBoard(x, y)
	}
	return m, nil
}

// onWheel acts on a wheel turn at the screen's cell (x, y).
func (m Model) onWheel(at tea.Mouse) (tea.Model, tea.Cmd) {
	if !m.takesMouse() {
		return m, nil
	}
	name := keys.MoveDown
	if at.Button == tea.MouseWheelUp {
		name = keys.MoveUp
	} else if at.Button != tea.MouseWheelDown {
		return m, nil
	}
	switch {
	case m.command.open:
		m.movePalette(step(name))
		return m, nil
	case m.help.open && m.help.stage == browsing:
		m.stepHelp(step(name))
		return m, nil
	case m.tapsPopup():
		return m.wheelPopup(step(name)), nil
	case m.overlaid():
		return m, nil
	case m.open.id != "":
		return m.wheelAgent(name)
	case m.agentsView.open, m.hostView.open:
		return m.wheelTable(name)
	case m.said.reading():
		return m, m.wheelTranscript(&m.said.read, name)
	case m.said.open:
		m.moveSaid(name)
		return m, nil
	case m.library.open:
		return m.wheelLibrary(name)
	case m.chiefOpen && m.mem.open:
		return m.wheelMemory(name)
	case m.chiefOpen:
		m.wheelChief(name)
		return m, nil
	case m.archived.open:
		_, h := m.bodySize()
		m.archivedTable().move(&m.archived.table, name, h)
		return m, nil
	}
	if col, ok := m.columnAt(at.X - 1); ok {
		m.col = col
	}
	m.moveRow(step(name))
	m.track()
	return m, nil
}

// wheelAgent moves in the agent view as the wheel turns.
func (m Model) wheelAgent(name string) (tea.Model, tea.Cmd) {
	if tv := m.shownTranscript(); tv != nil {
		return m, m.wheelTranscript(tv, name)
	}
	if m.open.tab == tabOverview {
		m.open.scroll = max(min(m.open.scroll+step(name)*wheelLines, m.maxScroll()), 0)
		return m, nil
	}
	return m.moveInTab(name)
}

// clickChief acts on a click at the body's row y in the chief's view, at its
// level: a task's page has nothing to select.
func (m Model) clickChief(y int) (tea.Model, tea.Cmd) {
	switch m.chiefIn {
	case chiefDesk:
		return m.clickDesk(y)
	case chiefCards:
		return m.clickCards(y)
	case chiefTask:
	}
	return m, nil
}

// wheelChief moves in the chief's view, at its level, as the wheel turns.
func (m *Model) wheelChief(name string) {
	switch m.chiefIn {
	case chiefDesk:
		m.moveDesk(name)
		// On a narrow screen, where most of the page is under it, as in the Overview.
		for i, row := 1, m.desk.row; i < wheelLines && m.narrow() && m.desk.row == row; i++ {
			m.moveDesk(name)
		}
	case chiefCards:
		if m.deck.reply == nil {
			m.moveInChief(name)
		}
	case chiefTask:
		m.task.scroll = max(min(m.task.scroll+step(name)*wheelLines, m.maxTaskScroll()), 0)
	}
}

// wheelTranscript scrolls tv as the wheel turns, reading more of it near an
// end.
func (m *Model) wheelTranscript(tv *transcriptView, name string) tea.Cmd {
	tv.find.moved()
	for range wheelLines {
		m.scrollTranscript(tv, step(name))
	}
	return m.pageCmd()
}

// step is the direction binding name moves: 1 down, -1 up.
func step(name string) int {
	if name == keys.MoveUp {
		return -1
	}
	return 1
}

// columnAt is the board's column at body cell x, if one is there: the one shown on a
// narrow board.
func (m Model) columnAt(x int) (int, bool) {
	n := len(m.board.Columns)
	if n == 0 || x < 0 {
		return 0, false
	}
	w, _ := m.bodySize()
	if m.narrow() {
		return m.col, x < w
	}
	cw := (w - columnGap*(n-1)) / n
	col := min(x/(cw+columnGap), n-1)
	return col, x < w && (col == n-1 || x%(cw+columnGap) < cw)
}

// clickBoard selects the card at body cell (x, y), or opens it if already
// selected; a click on a column's header goes to the column.
func (m Model) clickBoard(x, y int) (tea.Model, tea.Cmd) {
	col, ok := m.columnAt(x)
	if !ok {
		return m, nil
	}
	header := headerRows
	if m.narrow() {
		if _, header = m.narrowSize(); y < header {
			col = m.stripAt(x)
		}
	}
	if y < header {
		m.col = col
		m.track()
		return m, nil
	}
	d, columnH := m.density()
	s := d.stack()
	rows := len(m.board.Columns[col].Rows)
	start, end := s.window(rows, columnH, m.rows[col], m.starts[col])
	i, ok := stackItemAt(s, y-header, start, end)
	if !ok {
		return m, nil
	}
	if col == m.col && i == m.rows[col] {
		if m.paused() {
			return m.ignore("The tap")
		}
		return m.openAgent(m.board.Columns[col].Rows[i], tabOverview)
	}
	m.col, m.rows[col] = col, i
	m.track()
	return m, nil
}

// stackItemAt is the item of a stack's window [start, end) at row y, skipping
// the ▲ row when the window has one.
func stackItemAt(s stack, y, start, end int) (int, bool) {
	if start > 0 {
		y--
	}
	if y < 0 || y%(s.size+s.gap) >= s.size {
		return 0, false
	}
	i := start + y/(s.size+s.gap)
	return i, i < end
}

// clickArchived selects the row at line y of Archived's box, or opens its
// agent if already selected.
func (m Model) clickArchived(y int) (tea.Model, tea.Cmd) {
	t, s := m.archivedTable(), &m.archived.table
	_, h := m.bodySize()
	i, ok := t.rowAt(*s, y, h)
	switch {
	case !ok || !m.archived.have:
		return m, nil
	case i == t.at(*s, t.shown(*s)):
		a, _ := t.selected(*s)
		return m.openAgent(a, tabOverview)
	}
	t.pick(s, i)
	return m, nil
}

// clickAgent acts on a click in the agent view at body cell (x, y): a tab
// shows it; elsewhere it selects the record or row there, and on the selected
// one acts as Enter does.
func (m Model) clickAgent(x, y int) (tea.Model, tea.Cmd) {
	if _, ok := m.openAgentNow(); !ok {
		return m, nil // its view, tabs and all, isn't drawn yet
	}
	if top := m.agentTop(); y < top {
		// The tabs' line (or a conversation's line) and the blank row under it:
		// only a tab acts.
		if m.narrowAgent() && !m.open.drilled() {
			w, _ := m.bodySize()
			return m.showTab(agentTab(nearestTab(narrowTabs(w), x)))
		}
		if y > 0 || m.open.drilled() {
			return m, nil
		}
		if t, ok := m.tabAt(x); ok {
			return m.showTab(t)
		}
		return m, nil
	}
	y -= m.agentTop()
	if tv := m.shownTranscript(); tv != nil {
		m.clickTranscript(tv, y)
		return m, m.pageCmd()
	}
	_, h := m.tabContentSize()
	switch m.open.tab {
	case tabConversations:
		c := &m.open.conversations
		if i, ok := m.conversationsTable().rowAt(tableState{listView: c.listView}, y, h); ok {
			if i == c.row {
				return m.openConversation()
			}
			c.row = i
			m.trackConversations()
		}
	case tabEvents:
		e := &m.open.events
		if i, ok := m.eventsTable().rowAt(tableState{listView: e.listView}, y, h); ok {
			e.row = i
			m.trackEvents()
			return m, m.fetchEvents(true)
		}
	case tabBackground:
		wv := &m.open.work
		if i, ok := m.workTable().rowAt(tableState{listView: wv.listView}, y, h); ok {
			if i == wv.row {
				return m.openWork()
			}
			wv.row = i
			m.trackWork()
		}
	case tabOverview, tabTranscript:
	}
	return m, nil
}

// clickTranscript selects the record at row y, or, on the selected one, shows
// its whole output or folds it.
func (m *Model) clickTranscript(tv *transcriptView, y int) {
	tv.find.moved()
	w, _ := m.transcriptArea(tv)
	i, top, ok := m.recordAt(tv, y-len(m.copyLines(*tv, w)), w)
	switch {
	case !ok:
		return
	case i == tv.sel:
		tv.toggle()
	default:
		tv.sel, tv.off = i, top
		tv.following = i == len(tv.records)-1 && tv.following
	}
	m.placeTranscript(tv)
}

// recordAt is the record of tv drawn at row y, w cells wide, and the row its
// first line is on.
func (m Model) recordAt(tv *transcriptView, y, w int) (i, top int, ok bool) {
	if len(tv.records) == 0 || y < 0 {
		return 0, 0, false
	}
	top = tv.off
	i = tv.sel
	for i > 0 && y < top {
		i--
		top -= m.height(tv, i, w)
	}
	for i < len(tv.records) && y >= top+m.height(tv, i, w) {
		top += m.height(tv, i, w)
		i++
	}
	return i, top, i < len(tv.records) && y >= top
}
