package tui

import (
	"context"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The agent view's Conversations and Events tabs: tables, most recent
// first, with one selected row that scrolling follows, drawn by the table
// component without its box. Enter on a conversation opens its transcript,
// one level further in.

const (
	// eventsPage is how many events one read asks for.
	eventsPage = 200
	// maxAgentEvents caps how many events the Events tab keeps in memory.
	maxAgentEvents = 2000
	// listHeaderRows is a tab table's header height.
	listHeaderRows = 1
	// minHowEnded is the narrowest how a conversation ended is cut to;
	// maxEventType the widest an event's type grows, and minEventWhat the
	// narrowest what happened is cut to.
	minHowEnded  = 12
	maxEventType = 20
	minEventWhat = 12
)

// listView is a tab's table's selection: the selected row and the first
// shown.
type listView struct {
	row, start int
}

// move moves the selection as binding name does, in a table of n rows with
// room for so many, scrolling with it.
func (l *listView) move(name string, n, room int) {
	l.row, l.start = moved(name, l.row, l.start, n, room)
}

// moved is the selection and first shown row over n rows after binding
// name, h rows showing them (stack.window): a row or either end moves the
// selection and the view follows (movedRow); a page moves the view and the
// selection with it, like vim's ctrl+f and ctrl+b (stack.turn).
func moved(name string, row, start, n, h int) (int, int) {
	switch name {
	case keys.PageDown, keys.PageUp:
		d := 1
		if name == keys.PageUp {
			d = -1
		}
		shown, end := rowStack.window(n, h, row, start)
		start, row, _ = rowStack.turn(n, h, shown, end, d)
	default:
		row = movedRow(name, row, n, rowStack.page(h))
	}
	start, _ = rowStack.window(n, h, row, start)
	return row, start
}

// movedRow is row moved by binding name over n rows, page being a page's
// size: a row, a page or to either end, clamped, so a page on zero or one
// rows stays on the first; any other binding leaves row. The Overview's
// first shown line and the chief view's selection move this way, pages
// included; a list's selection pages by moved.
func movedRow(name string, row, n, page int) int {
	switch name {
	case keys.MoveDown:
		row++
	case keys.MoveUp:
		row--
	case keys.PageDown:
		row += page
	case keys.PageUp:
		row -= page
	case keys.First:
		row = 0
	case keys.Last:
		row = n - 1
	}
	return max(min(row, n-1), 0)
}

// track scrolls the selection into view in a table of n rows with room for so many.
func (l *listView) track(n, room int) {
	l.row = max(min(l.row, n-1), 0)
	l.start, _ = rowStack.window(n, room, l.row, l.start)
}

type conversationsView struct {
	listView
	list     []model.Conversation
	have     bool
	err      string
	fetching bool
	// selID is the selected conversation, kept across refetches.
	selID string
}

func (c *conversationsView) move(name string, room int) { c.listView.move(name, len(c.list), room) }

// eventsView is the Events tab: events newest first, as far back as read;
// more means older ones remain.
type eventsView struct {
	listView
	list     []model.AgentEvent
	more     bool
	have     bool
	err      string
	fetching bool
	// older means a page before the last is in flight. selSeq is the selected
	// event, kept across refetches.
	older  bool
	selSeq int64
}

func (e *eventsView) move(name string, room int) { e.listView.move(name, len(e.list), room) }

type (
	conversationsMsg struct {
		agent string
		cs    model.Conversations
		err   error
	}
	// eventsMsg is a page of events: the newest, or with older, those before
	// seq before.
	eventsMsg struct {
		agent  string
		older  bool
		before int64
		page   model.AgentEvents
		err    error
	}
)

// fetchConversations reads the open agent's conversations unless a read is
// in flight.
func (m *Model) fetchConversations() tea.Cmd {
	if m.open.conversations.fetching {
		return nil
	}
	m.open.conversations.fetching = true
	ctx, api, id := m.ctx, m.api, m.open.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		cs, err := api.Conversations(ctx, id)
		return conversationsMsg{agent: id, cs: cs, err: err}
	}
}

func (m *Model) onConversations(msg conversationsMsg) {
	if msg.agent != m.open.id {
		return
	}
	c := &m.open.conversations
	c.fetching = false
	if msg.err != nil {
		c.err = cleanErr(msg.err)
		return
	}
	c.list, c.have, c.err = cleanConversations(msg.cs.Conversations), true, ""
	if i := slices.IndexFunc(c.list, func(cv model.Conversation) bool { return cv.SessionID == c.selID }); c.selID != "" && i >= 0 {
		c.row = i
	}
	m.trackConversations()
}

func (m *Model) trackConversations() {
	c := &m.open.conversations
	_, h := m.tabContentSize()
	c.track(len(c.list), m.conversationsTable().room(h))
	c.selID = ""
	if c.row < len(c.list) {
		c.selID = c.list[c.row].SessionID
	}
}

// openConversation opens the selected conversation's transcript one level
// further in, followed while it runs.
func (m Model) openConversation() (tea.Model, tea.Cmd) {
	c := m.open.conversations
	if c.row >= len(c.list) {
		return m, nil
	}
	m.open.drill = m.newTranscript(m.open.id, c.list[c.row].SessionID)
	return m, m.tabCmd()
}

// fetchEvents reads the open agent's newest events, or with older, the page
// before the oldest read once the selection nears it, unless a read of the
// same kind is in flight.
func (m *Model) fetchEvents(older bool) tea.Cmd {
	e := &m.open.events
	var before int64
	switch {
	case !older && e.fetching:
		return nil
	case older && (e.older || !e.more || len(e.list) == 0 || len(e.list) >= maxAgentEvents || e.row < len(e.list)-pageBack):
		return nil
	case older:
		e.older, before = true, e.list[len(e.list)-1].Seq
	default:
		e.fetching = true
	}
	ctx, api, id := m.ctx, m.api, m.open.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		page, err := api.Events(ctx, id, before, eventsPage)
		return eventsMsg{agent: id, older: older, before: before, page: page, err: err}
	}
}

func (m *Model) onEvents(msg eventsMsg) {
	if msg.agent != m.open.id {
		return
	}
	e := &m.open.events
	if msg.older {
		e.older = false
	} else {
		e.fetching = false
	}
	if msg.err != nil {
		e.err = cleanErr(msg.err)
		return
	}
	page := cleanEvents(msg.page.Events)
	switch {
	case msg.older && (len(e.list) == 0 || e.list[len(e.list)-1].Seq != msg.before):
		// An older page for a list since replaced by a newest page that didn't
		// reach it: appending would leave a gap.
		return
	case msg.older:
		e.list, e.more = slices.Concat(e.list, page), msg.page.More
	case len(page) == 0:
		e.list, e.more = nil, false
	case !msg.page.More || len(e.list) == 0 || page[len(page)-1].Seq > e.list[0].Seq:
		// All of them, or a page that doesn't reach those read before.
		e.list, e.more = page, msg.page.More
	default:
		// The newest page, then the older ones read before it.
		oldest := page[len(page)-1].Seq
		i := slices.IndexFunc(e.list, func(ev model.AgentEvent) bool { return ev.Seq < oldest })
		if i < 0 {
			i = len(e.list)
		}
		e.list = slices.Concat(page, e.list[i:])
	}
	if len(e.list) > maxAgentEvents {
		e.list = slices.Clone(e.list[:maxAgentEvents])
		e.more = false
	}
	e.have, e.err = true, ""
	if i := slices.IndexFunc(e.list, func(ev model.AgentEvent) bool { return ev.Seq == e.selSeq }); e.selSeq != 0 && i >= 0 {
		e.row = i
	}
	m.trackEvents()
}

func (m *Model) trackEvents() {
	e := &m.open.events
	_, h := m.tabContentSize()
	e.track(len(e.list), m.eventsTable().room(h))
	e.selSeq = 0
	if e.row < len(e.list) {
		e.selSeq = e.list[e.row].Seq
	}
}

// ── Drawing them ────────────────────────────────────────────────────────

// The tabs' tables are the table component's, bare: the tab line frames
// them, as a box frames the full-screen tables, so they have no box of
// their own; the tab line's right end says how many there are.

// conversationsBody is the Conversations table, w by h.
func (m Model) conversationsBody(w, h int) []string {
	c := m.open.conversations
	if lines, ok := m.listState(c.have, c.err, len(c.list), "conversations", "no conversation yet"); !ok {
		return lines
	}
	return strings.Split(m.conversationsTable().draw(tableState{listView: c.listView}, w, h), "\n")
}

// conversationsTable is the open agent's conversations, the most recent
// first: its number, how it ended (current, in the running color), when it
// started and ended, and its session; on a narrow screen the session goes
// first, then when it ended.
func (m Model) conversationsTable() table[model.Conversation] {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	return table[model.Conversation]{bare: true, slim: m.narrow(), rows: m.open.conversations.list, pal: m.pal, cols: []column[model.Conversation]{
		{header: "#", width: fitUpTo(0), right: true, name: true, slim: slimLead, cell: func(cv model.Conversation) string { return text.Render(strconv.Itoa(cv.Number)) }},
		{header: "HOW IT ENDED", width: flexFrom(minHowEnded), slim: slimText, most: 1, cell: func(cv model.Conversation) string {
			if cv.End == model.EndCurrent {
				return lipgloss.NewStyle().Foreground(m.pal.running).Render(cv.End.Words())
			}
			return subtle.Render(cv.End.Words())
		}},
		{header: "STARTED", width: fitUpTo(0), slim: slimEnd, cell: func(cv model.Conversation) string { return subtle.Render(when(cv.StartedAt, m.now)) }},
		{header: "ENDED", width: fitUpTo(0), drop: 2, cell: func(cv model.Conversation) string {
			if cv.EndedAt.IsZero() {
				return subtle.Render("–")
			}
			return subtle.Render(when(cv.EndedAt, m.now))
		}},
		{header: "SESSION", width: fitUpTo(0), drop: 1, cell: func(cv model.Conversation) string { return subtle.Render(shortID(cv.SessionID)) }},
	}}
}

// eventsBody is the Events table, w by h.
func (m Model) eventsBody(w, h int) []string {
	e := m.open.events
	if lines, ok := m.listState(e.have, e.err, len(e.list), "events", "no events in the log, which keeps 30 days"); !ok {
		return lines
	}
	return strings.Split(m.eventsTable().draw(tableState{listView: e.listView}, w, h), "\n")
}

// eventsTable is the open agent's events, the most recent first, as a log
// has them: when, the source as a tag chip, the type and what happened,
// which takes the room the others leave.
func (m Model) eventsTable() table[model.AgentEvent] {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	return table[model.AgentEvent]{bare: true, slim: m.narrow(), rows: m.open.events.list, pal: m.pal, cols: []column[model.AgentEvent]{
		{header: "WHEN", width: fitUpTo(0), slim: slimEnd, cell: func(ev model.AgentEvent) string { return subtle.Render(when(ev.At, m.now)) }},
		{header: "SOURCE", width: fitUpTo(0), cell: func(ev model.AgentEvent) string { return m.sourceChip(ev.Source) }},
		{header: "TYPE", width: fitUpTo(maxEventType), drop: 1, cell: func(ev model.AgentEvent) string { return subtle.Render(ev.Type) }},
		{header: "WHAT", width: flexFrom(minEventWhat), slim: slimText, most: 3, cell: func(ev model.AgentEvent) string { return text.Render(ev.Summary) }},
	}}
}

// listState is what a tab's table shows before it has rows: loading, why it
// can't, or none; ok when it has rows.
func (m Model) listState(have bool, err string, n int, what, none string) ([]string, bool) {
	w, _ := m.bodySize()
	switch {
	case !have && err != "":
		return m.tabSays("can't show its "+what+": "+err, w), false
	case !have:
		return m.tabSays("loading its "+what+"…", w), false
	case n == 0:
		return m.tabSays(none, w), false
	}
	return nil, true
}

// sourceChip is an event source as a tag chip: each of the four in its own
// hue that no state uses (docs/ui.md), unknown sources in the neutral one.
func (m Model) sourceChip(source string) string {
	slot, ok := map[string]int{"you": 0, "poll": 1, "hook": 2, "timer": 3}[source]
	if !ok {
		slot = len(m.pal.tags) - 1
	}
	return tagChip(source, m.pal.tags[slot])
}

func tagChip(text string, hue [2]color.Color) string {
	return lipgloss.NewStyle().Foreground(hue[0]).Background(hue[1]).Padding(0, 1).Render(text)
}

// conversationsCount says how many conversations the agent has had.
func (m Model) conversationsCount() string {
	c := m.open.conversations
	if !c.have {
		return ""
	}
	text := fmt.Sprintf("%d conversations · the most recent first", len(c.list))
	if len(c.list) == 1 {
		text = "1 conversation"
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(text)
}

// eventsCount says how many of the agent's events show.
func (m Model) eventsCount() string {
	e := m.open.events
	if !e.have {
		return ""
	}
	text := fmt.Sprintf("%d events · the most recent first", len(e.list))
	if e.more {
		text = fmt.Sprintf("the %d most recent events · more below", len(e.list))
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(text)
}

// when formats a time for a table: today's and yesterday's by clock, older
// ones with the day too.
func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	y, mo, d := t.Date()
	ny, nmo, nd := now.Date()
	switch {
	case y == ny && mo == nmo && d == nd:
		return "today " + t.Format("15:04")
	case t.Add(24*time.Hour).Format(time.DateOnly) == now.Format(time.DateOnly):
		return "yesterday " + t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

func cleanConversations(cs []model.Conversation) []model.Conversation {
	out := make([]model.Conversation, len(cs))
	for i, c := range cs {
		c.SessionID, c.End = clean(c.SessionID), model.ConversationEnd(clean(string(c.End)))
		out[i] = c
	}
	return out
}

func cleanEvents(es []model.AgentEvent) []model.AgentEvent {
	out := make([]model.AgentEvent, len(es))
	for i, e := range es {
		e.Source, e.Type, e.SessionID, e.Summary = clean(e.Source), clean(e.Type), clean(e.SessionID), clean(e.Summary)
		out[i] = e
	}
	return out
}
