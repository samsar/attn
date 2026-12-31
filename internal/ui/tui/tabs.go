package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The agent view's tabs (docs/ui.md): Overview, Transcript (the current
// conversation, live), Conversations, Events, and Background. Conversations
// and Background items open one level further in. Each tab is its own key
// view, so a key, Enter included, can mean different things on each.

type agentTab int

const (
	tabOverview agentTab = iota
	tabTranscript
	tabConversations
	tabEvents
	tabBackground
)

// tabSpec is a tab: its name, the binding that shows it, and the key view it
// acts in.
type tabSpec struct {
	name    string
	binding string
	view    model.KeyView
}

var tabs = []tabSpec{
	{"Overview", keys.OverviewTab, model.KeyViewAgent},
	{"Transcript", keys.TranscriptTab, model.KeyViewTranscript},
	{"Conversations", keys.ConversationsTab, model.KeyViewConversations},
	{"Events", keys.EventsTab, model.KeyViewEvents},
	{"Background", keys.BackgroundTab, model.KeyViewBackground},
}

// tabRows is the rows above a tab's content, but on a narrow screen (agentTop): the
// tabs' line and a blank one.
const tabRows = 2

func (m Model) tabContentSize() (w, h int) {
	w, h = m.bodySize()
	return w, max(h-m.agentTop(), 1)
}

// agentKeyView is the key view for the open agent: its tab's, or the
// transcript's for a drilled-in conversation or piece of work.
func (m Model) agentKeyView() model.KeyView {
	if m.open.drilled() {
		return model.KeyViewTranscript
	}
	return tabs[m.open.tab].view
}

// showTab shows tab t of the open agent, closing any drilled-in conversation,
// and reads what it shows.
func (m Model) showTab(t agentTab) (Model, tea.Cmd) {
	m.open.transcript.endFind()
	m.open.drill = transcriptView{}
	m.open.tab = t
	return m, m.tabCmd()
}

// tabCmd reads what the shown tab needs. The Overview's facts and the
// background work, which it shows too, are re-read only while shown; the transcript is followed.
func (m *Model) tabCmd() tea.Cmd {
	switch {
	case m.open.id == "":
		return nil
	case m.overview():
		return tea.Batch(m.factsCmd(), m.fetchWork())
	case m.open.drilled() || m.open.tab == tabTranscript:
		if tv := m.shownTranscript(); tv != nil {
			m.placeTranscript(tv)
		}
		return tea.Batch(m.readShown(), m.pageBackCmd())
	case m.open.tab == tabConversations:
		return m.fetchConversations()
	case m.open.tab == tabEvents:
		return m.fetchEvents(false)
	case m.open.tab == tabBackground:
		return m.fetchWork()
	}
	return nil
}

// tabOpened is the tab the binding name opens an agent on: Transcript (t, like
// k9s's logs) or Overview (d).
func tabOpened(name string) agentTab {
	if name == keys.Transcript {
		return tabTranscript
	}
	return tabOverview
}

// refreshTab re-reads the shown tab's list after the board changes. A
// transcript follows by itself.
func (m *Model) refreshTab() tea.Cmd {
	switch {
	case m.open.id == "" || m.open.drilled():
		return nil
	case m.open.tab == tabConversations:
		return m.fetchConversations()
	case m.open.tab == tabEvents:
		return m.fetchEvents(false)
	case m.open.tab == tabBackground:
		return m.fetchWork()
	}
	return nil
}

// placeTabs keeps each tab's selection in view at the window's size.
func (m *Model) placeTabs() {
	if m.open.id == "" {
		return
	}
	for _, tv := range []*transcriptView{&m.open.transcript, &m.open.drill} {
		m.placeTranscript(tv)
	}
	m.trackConversations()
	m.trackEvents()
	m.trackWork()
}

// tabFor is the tab the binding name shows, if any.
func tabFor(name string) (agentTab, bool) {
	i := slices.IndexFunc(tabs, func(t tabSpec) bool { return t.binding == name })
	return agentTab(i), i >= 0
}

// tabBar is the open agent's tabs on one line, the shown one in the accent,
// each after its key, with the tab's summary on the right. A drilled-in
// conversation or piece of work has its own line instead.
func (m Model) tabBar(w int) string {
	if m.open.drilled() {
		line := m.conversationLine()
		if m.open.drill.item != "" {
			line = m.workLine()
		}
		return spread(line, m.followHint(m.open.drill), w)
	}
	var right string
	switch m.open.tab {
	case tabTranscript:
		right = m.followHint(m.open.transcript)
	case tabConversations:
		right = m.conversationsCount()
	case tabEvents:
		right = m.eventsCount()
	case tabBackground:
		right = m.workCount()
	case tabOverview:
	}
	chips := strings.Join(m.tabChips(w), " ")
	if lipgloss.Width(chips)+2+lipgloss.Width(right) > w {
		right = ""
	}
	return spread(chips, right, w)
}

// tabChips is each tab as a chip, key first, in the widest form that fits in
// w: every tab named, or only the shown one named and the rest by key.
func (m Model) tabChips(w int) []string {
	chip := func(i int, label string) string {
		if agentTab(i) == m.open.tab {
			return m.pal.pill(label, m.pal.accent)
		}
		return lipgloss.NewStyle().Foreground(m.pal.subtle).Background(m.pal.keyBg).Padding(0, 1).Render(label)
	}
	full := make([]string, len(tabs))
	short := make([]string, len(tabs))
	for i, t := range tabs {
		key := m.keys.cap(t.binding)
		full[i] = chip(i, strings.TrimSpace(key+" "+t.name))
		short[i] = full[i]
		if agentTab(i) != m.open.tab && key != "" {
			short[i] = chip(i, key)
		}
	}
	if lipgloss.Width(strings.Join(full, " ")) <= w {
		return full
	}
	return short
}

// tabAt is the tab whose chip is at cell x of the tabs' line, if any.
func (m Model) tabAt(x int) (agentTab, bool) {
	w, _ := m.bodySize()
	at := 0
	for i, c := range m.tabChips(w) {
		w := lipgloss.Width(c)
		if x >= at && x < at+w {
			return agentTab(i), true
		}
		at += w + 1
	}
	return 0, false
}

// conversationLine is the line over a drilled-in conversation: which it is,
// of how many, when it began and how it ended.
func (m Model) conversationLine() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	session := m.open.drill.session
	i := slices.IndexFunc(m.open.conversations.list, func(c model.Conversation) bool { return c.SessionID == session })
	if i < 0 {
		return subtle.Render("conversation " + shortID(session))
	}
	c := m.open.conversations.list[i]
	text := fmt.Sprintf("conversation %d of %d · began %s", c.Number, len(m.open.conversations.list), when(c.StartedAt, m.now))
	if !c.EndedAt.IsZero() {
		text += " · ended " + when(c.EndedAt, m.now)
	}
	return subtle.Render(text + " · " + c.End.Words())
}

// shortID is a session id as the crumbs show it: its first eight characters.
func shortID(session string) string {
	if len(session) > 8 {
		return session[:8]
	}
	return session
}

// onAgentKey handles a key in the agent view: the search in a transcript, back
// one level, next or previous agent on the same tab, the tabs, moving, the shown
// tab's keys, then the keys shared with the board.
func (m Model) onAgentKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if cmd, ok := m.findKey(msg); ok {
		return m, cmd
	}
	k := msg.String()
	if k == keys.Esc {
		return m.agentBack()
	}
	name := m.keys.in(m.agentKeyView(), k)
	if name == "" {
		if next, cmd, ok := m.arrowTab(k); ok {
			return next, cmd
		}
	}
	if t, ok := tabFor(name); ok {
		return m.showTab(t)
	}
	if cmd, ok := m.transcriptKey(name); ok {
		return m, cmd
	}
	switch name {
	case keys.Back:
		return m.agentBack()
	case keys.Previous:
		return m.step(-1)
	case keys.Next:
		return m.step(1)
	case keys.NextTab:
		return m.showTab((m.open.tab + 1) % agentTab(len(tabs)))
	case keys.PreviousTab:
		return m.showTab((m.open.tab + agentTab(len(tabs)) - 1) % agentTab(len(tabs)))
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		return m.moveInTab(name)
	case keys.OpenConversation:
		return m.openConversation()
	case keys.OpenWork:
		return m.openWork()
	case keys.AcceptProposal, keys.DeclineProposal:
		return m.answer(name == keys.AcceptProposal)
	}
	return m.onSharedKey(name)
}

// transcriptKey does what binding name does in the transcript on screen: moving
// (which reads more of it near an end), searching it, timestamps, following and
// a tool's whole output; false for any other binding, or with none on screen.
func (m *Model) transcriptKey(name string) (tea.Cmd, bool) {
	tv := m.shownTranscript()
	if tv == nil {
		return nil, false
	}
	switch name {
	case keys.Search:
		tv.startFind()
		return nil, true
	case keys.NextMatch:
		return m.stepFound(tv, 1), true
	case keys.PreviousMatch:
		return m.stepFound(tv, -1), true
	case keys.Timestamps:
		m.timestamps = !m.timestamps
		m.placeTranscript(tv)
		return m.pageCmd(), true
	}
	tv.find.moved()
	switch name {
	case keys.MoveDown:
		m.scrollTranscript(tv, 1)
	case keys.MoveUp:
		m.scrollTranscript(tv, -1)
	case keys.PageDown:
		m.pageTranscript(tv, 1)
	case keys.PageUp:
		m.pageTranscript(tv, -1)
	case keys.First:
		m.transcriptTo(tv, 0)
	case keys.Last, keys.Follow:
		return m.goToEnd(tv), true
	case keys.Expand:
		tv.toggle()
		m.placeTranscript(tv)
	default:
		return nil, false
	}
	return m.pageCmd(), true
}

// agentBack goes back one level: from a drilled-in item to its tab, else out
// of the agent view.
func (m Model) agentBack() (tea.Model, tea.Cmd) {
	if m.open.drilled() {
		m.open.drill = transcriptView{}
		return m, m.tabCmd()
	}
	return m, m.closeAgent()
}

// moveInTab moves within the shown tab, any but a transcript (transcriptKey),
// by a row, a page, or to either end. Moving down the events loads older ones
// near the last.
func (m Model) moveInTab(name string) (tea.Model, tea.Cmd) {
	_, h := m.tabContentSize()
	switch m.open.tab {
	case tabOverview:
		// The overview scrolls as a selection would over its scrollable lines, a
		// page leaving the last line shown at the top.
		m.open.scroll = movedRow(name, m.open.scroll, m.maxScroll()+1, rowStack.page(m.overviewRoom()))
	case tabConversations:
		m.open.conversations.move(name, m.conversationsTable().room(h))
		m.trackConversations()
	case tabEvents:
		m.open.events.move(name, m.eventsTable().room(h))
		m.trackEvents()
		return m, m.fetchEvents(true)
	case tabBackground:
		m.open.work.move(name, m.workTable().room(h))
		m.trackWork()
	case tabTranscript:
	}
	return m, nil
}
