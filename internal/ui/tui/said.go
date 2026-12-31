package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Search, a top-level view beside the board, opened by its key (6 by
// default) or the palette's Search conversations…: what was said in every
// conversation, found as you type. Its box has the keys from the start, as
// there is nothing else to do there until you type. The daemon finds the
// conversations where one message holds every word, the last spoken in first;
// the table has a row for each message shown, the words marked, under its
// conversation. Enter opens the transcript at that message: in its agent's
// view, or, for a conversation no agent had, one level in from here, with how
// to resume it. Switching away keeps the words and the selection.

// viewSearch is Search's name in the rule, and the palette's row for it.
const viewSearch = "search"

// Search's columns: the narrowest a conversation's name and a line are cut to.
const (
	minSaidName = 20
	minSaidLine = 36
)

// saidAgain is how soon a search that missed conversations still being read is
// made again.
const saidAgain = 2 * time.Second

// saidView is Search, kept for the board's run: whether it shows, its search,
// what was found and for which words ("" before any), why the last search
// failed, and the selection. asking: a search is in flight; again: the words
// changed meanwhile; due: one waits for saidAgain. read is the conversation
// opened from it, one no agent had, and of what was found of it.
type saidView struct {
	open               bool
	search             search
	found              model.Found
	words              string
	err                string
	list               tableState
	asking, again, due bool
	read               transcriptView
	of                 model.FoundConversation
}

// reading reports whether a conversation is open one level in.
func (v saidView) reading() bool { return v.read.session != "" }

// wanted is the words to search for, "" for none.
func (v saidView) wanted() string { return strings.TrimSpace(v.search.words()) }

type (
	// saidMsg is what a search for words found.
	saidMsg struct {
		words string
		found model.Found
		err   error
	}
	// saidDueMsg: the last search missed conversations: search again.
	saidDueMsg struct{}
)

// hit is a message found and the conversation it is in.
type hit struct {
	in   model.FoundConversation
	said model.SaidLine
}

// searchItem is the palette's row that opens Search, showing key's key.
func (m Model) searchItem(key string) paletteItem {
	it := newItem(kindView, viewSearch, "Search conversations…", key, viewSynonyms[viewSearch])
	it.detail = "what was said in " + m.status.Searched()
	return it
}

// openSearch switches to Search with the words and selection you left,
// searched for again, or ready for / where there are none. There
// already, it does nothing.
func (m Model) openSearch() (Model, tea.Cmd) {
	if m.topViewShown() == viewSearch {
		return m, nil
	}
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.said.open = true
	m.said.search.typing = false
	if !m.said.search.on() {
		return m, closed
	}
	find := m.findSaid()
	return m, tea.Batch(closed, find)
}

// findSaid searches for the words typed; with a search in flight, it queues
// exactly one more. Without words nothing is found.
func (m *Model) findSaid() tea.Cmd {
	words := m.said.wanted()
	switch {
	case words == "":
		m.said.found, m.said.words, m.said.err = model.Found{}, "", ""
		return nil
	case m.said.asking:
		m.said.again = true
		return nil
	}
	m.said.asking = true
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		found, err := api.Search(ctx, words, 0)
		return saidMsg{words: words, found: found, err: err}
	}
}

// onSaid takes in what a search found, unless the words changed since, then
// makes the one queued, or, while conversations are still being read, another
// in a while.
func (m Model) onSaid(msg saidMsg) (tea.Model, tea.Cmd) {
	m.said.asking = false
	if msg.words == m.said.wanted() {
		m.takeSaid(msg)
	}
	switch {
	case m.said.again:
		m.said.again = false
		return m, m.findSaid()
	case m.said.found.State != model.SearchBuilding || m.said.due:
		return m, nil
	}
	m.said.due = true
	return m, m.later(saidAgain, saidDueMsg{})
}

// takeSaid shows what a search found, the selection staying on its message. A
// search that failed leaves what one for the same words found before.
func (m *Model) takeSaid(msg saidMsg) {
	if msg.err != nil {
		if m.said.words != msg.words {
			m.said.found = model.Found{}
		}
		m.said.words, m.said.err = msg.words, whyNotSearched(msg.err)
		return
	}
	m.said.found, m.said.words, m.said.err = cleanFound(msg.found), msg.words, ""
	t := m.hitsTable()
	t.pick(&m.said.list, t.at(m.said.list, t.shown(m.said.list)))
}

// onSaidDue searches again while Search shows.
func (m Model) onSaidDue() (tea.Model, tea.Cmd) {
	m.said.due = false
	if m.topViewShown() != viewSearch {
		return m, nil
	}
	return m, m.findSaid()
}

// whyNotSearched is why a search failed, in the daemon's words where it says
// that there is no index to search.
func whyNotSearched(err error) string {
	apiErr, ok := errors.AsType[*client.APIError](err)
	switch {
	case ok && slices.Contains([]string{model.ProblemSearchOff, model.ProblemNoIndex}, apiErr.Problem.Type):
		return clean(apiErr.Problem.Detail)
	case ok && apiErr.Status == http.StatusNotFound:
		return "this daemon can't search conversations: it runs an attn from before that search (attn daemon restart runs this one)"
	}
	return "conversations can't be searched: " + cleanErr(err)
}

// cleanFound cleans every string of f that gets drawn.
func cleanFound(f model.Found) model.Found {
	f.Note = clean(f.Note)
	found := make([]model.FoundConversation, len(f.Conversations))
	for i, c := range f.Conversations {
		c.Host, c.SessionID, c.Title, c.Folder, c.Cwd = clean(c.Host), clean(c.SessionID), clean(c.Title), clean(c.Folder), clean(c.Cwd)
		c.Agent, c.AgentTitle = clean(c.Agent), clean(c.AgentTitle)
		said, resume := make([]model.SaidLine, len(c.Said)), make([]string, len(c.Resume))
		for j, s := range c.Said {
			said[j] = cleanSaid(s)
		}
		for j, line := range c.Resume {
			resume[j] = clean(line)
		}
		c.Said, c.Resume = said, resume
		found[i] = c
	}
	f.Conversations = found
	return f
}

// cleanSaid is s safe to draw. A line that cleaning changes loses its marks,
// which would mark other runes than the words.
func cleanSaid(s model.SaidLine) model.SaidLine {
	s.Session, s.Item, s.Record = clean(s.Session), clean(s.Item), clean(s.Record)
	line := clean(s.Line)
	if line != s.Line {
		s.Marks = nil
	}
	s.Line = line
	return s
}

// ── Keys ────────────────────────────────────────────────────────────────

// onSaidKey handles a key in Search: the conversation opened from it, the box
// while it has the keys, then moving, /, Enter and back. Esc in a box with
// nothing typed goes back at once, as there is nothing to clear.
func (m Model) onSaidKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch {
	case m.said.reading():
		return m.onReadingKey(msg)
	case m.said.search.typing && (k != keys.Esc || !m.said.search.box.empty()):
		return m.onSaidTyping(msg)
	case k == keys.Esc && m.said.search.on():
		m.said.search.clear()
		m.said.list = tableState{}
		return m, m.findSaid()
	case k == keys.Esc:
		m.leaveViews()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewSearch, k); name {
	case keys.Back:
		m.leaveViews()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		m.moveSaid(name)
	case keys.Search:
		m.said.search.start()
	case keys.OpenConversation:
		return m.openHit()
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

// onSaidTyping handles a key while you type: changed words are searched for,
// the first message found selected; ↑ and ↓ move through them.
func (m Model) onSaidTyping(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch m.said.search.key(msg) {
	case typedWords:
		m.said.list = tableState{}
		return m, m.findSaid()
	case typedUp:
		m.moveSaid(keys.MoveUp)
	case typedDown:
		m.moveSaid(keys.MoveDown)
	case typedNothing:
	}
	return m, nil
}

func (m *Model) moveSaid(name string) {
	_, h := m.bodySize()
	m.hitsTable().move(&m.said.list, name, h)
}

// onReadingKey handles a key in the conversation opened from Search: the search
// in it, back to what was found, the transcript's keys, then the shared ones.
func (m Model) onReadingKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if cmd, ok := m.findKey(msg); ok {
		return m, cmd
	}
	k := msg.String()
	name := m.keys.in(model.KeyViewTranscript, k)
	if k == keys.Esc || name == keys.Back {
		m.said.read, m.said.of = transcriptView{}, model.FoundConversation{}
		return m, nil
	}
	if cmd, ok := m.transcriptKey(name); ok {
		return m, cmd
	}
	return m.onSharedKey(name)
}

// openHit opens the transcript at the message selected.
func (m Model) openHit() (tea.Model, tea.Cmd) {
	h, ok := m.hitsTable().selected(m.said.list)
	switch {
	case !ok:
		return m, nil
	case h.in.Agent != "":
		return m.openAgentAt(m.agentFound(h.in), tabTranscript, &h.said, m.said.words)
	}
	m.said.of, m.said.read = h.in, m.newTranscriptAt("", h.in.Host, h.said, m.said.words)
	return m, m.readShown()
}

// agentFound is the agent of c, as the board has it, or as c says while the
// board doesn't show it.
func (m Model) agentFound(c model.FoundConversation) model.Agent {
	if a, ok := m.agentNow(c.Agent); ok {
		return a
	}
	a := model.Agent{ID: c.Agent, Host: cmp.Or(c.Host, model.HostLocal), Title: c.AgentTitle, Harness: c.Harness, Folder: c.Folder, Cwd: c.Cwd, Activity: model.ActivityEnded}
	if c.Current {
		a.SessionID = c.SessionID
	}
	return a
}

// agentsFound is the agents of the conversations found, each once, in order.
func (m Model) agentsFound() []model.Agent {
	var out []model.Agent
	if !m.said.open {
		return nil
	}
	for _, c := range m.said.found.Conversations {
		if c.Agent != "" && !slices.ContainsFunc(out, func(a model.Agent) bool { return a.ID == c.Agent }) {
			out = append(out, m.agentFound(c))
		}
	}
	return out
}

// clickSaid selects the message at line y of Search's box, or opens it if
// already selected.
func (m Model) clickSaid(y int) (tea.Model, tea.Cmd) {
	t, s := m.hitsTable(), &m.said.list
	_, h := m.bodySize()
	i, ok := t.rowAt(*s, y, h)
	switch {
	case !ok:
		return m, nil
	case i == t.at(*s, t.shown(*s)):
		return m.openHit()
	}
	t.pick(s, i)
	return m, nil
}

// ── Drawing it ──────────────────────────────────────────────────────────

// saidBody is Search, w×h: what was found in a box, or the conversation opened
// from it under a line naming it.
func (m Model) saidBody(w, h int) string {
	if !m.said.reading() {
		return m.hitsTable().draw(m.said.list, w, h)
	}
	of := "conversation " + shortID(m.said.read.session)
	if m.said.of.Host != "" {
		of += " · on " + m.said.of.Host
	}
	line := lipgloss.NewStyle().Foreground(m.pal.subtle).Render(of + " · in " + orDash(m.said.of.Cwd))
	if m.narrow() {
		head := m.inPlaceOfTabs(line, w)
		return strings.Join(append(head, m.transcriptBody(m.said.read, w, max(h-len(head), 1))...), "\n")
	}
	head := []string{spread(line, m.followHint(m.said.read), w), ""}
	return strings.Join(slices.Concat(head, m.transcriptBody(m.said.read, w, max(h-tabRows, 1))), "\n")
}

// hitsTable is the messages found as a table: CONVERSATION (its agent's title,
// or its own), HOST where any is on one, FOLDER and WHEN it was last spoken in,
// once for each conversation, then WHO said it, the line, and how many of the
// conversation's messages match, once too. On a narrow screen MATCHES goes first,
// then WHO, WHEN, FOLDER and HOST. The count is of conversations, of all attn has indexed.
// Under the rows: that only the first are shown, and what the search missed.
func (m Model) hitsTable() table[hit] {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	f := m.said.found
	var rows []hit
	for _, c := range f.Conversations {
		for _, s := range c.Said {
			rows = append(rows, hit{in: c, said: s})
		}
	}
	t := table[hit]{title: viewSearch, rows: rows, slim: m.narrow(), zen: m.zen(), pal: m.pal, empty: m.nothingSaid(), counted: m.saidCount(), cols: []column[hit]{
		{header: "CONVERSATION", width: flexFrom(minSaidName), zen: true, name: true, once: true, slim: slimName, cell: func(h hit) string {
			return text.Render(ansi.Truncate(h.in.Name(), m.titleMost(), "…"))
		}},
		{header: folderLabel, width: fitUpTo(maxFolderWidth), zen: true, once: true, drop: 4, cell: func(h hit) string { return subtle.Render(h.in.Folder) }},
		{header: "WHEN", width: fitUpTo(0), right: true, zen: true, once: true, drop: 3, cell: func(h hit) string { return subtle.Render(spokenAgo(h.in, m.now)) }},
		{header: "WHO", width: fitUpTo(0), drop: 2, slim: slimEnd, cell: func(h hit) string { return subtle.Render(h.said.Who(h.in.Harness)) }},
		{header: saidLabel, width: flexFrom(minSaidLine), zen: true, slim: slimText, most: 3, cell: func(h hit) string { return m.saidText(h.said) },
			within: func(h hit, w int) string { return m.saidText(saidWithin(h.said, w)) }},
		{header: "MATCHES", width: fitUpTo(0), right: true, once: true, drop: 1, cell: func(h hit) string { return subtle.Render(strconv.Itoa(h.in.Matches)) }},
	}}
	if slices.ContainsFunc(f.Conversations, func(c model.FoundConversation) bool { return c.Host != "" }) {
		t.cols = slices.Insert(t.cols, 1, column[hit]{header: "HOST", width: fitUpTo(maxAgentHostWidth), zen: true, once: true, drop: 5, cell: func(h hit) string {
			return subtle.Render(cmp.Or(h.in.Host, model.HostLocal))
		}})
	}
	t.key = func(h hit) string {
		return strings.Join([]string{h.in.Host, h.said.Session, h.said.Item, h.said.Record}, "/")
	}
	t.group = func(h hit) string { return h.in.Host + "/" + h.in.SessionID }
	w, _ := m.bodySize()
	w -= 5 // the box's edges, the selection's bar and a cell each side
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	if n := len(f.Conversations); n < f.Matching {
		t.foot = append(t.foot, wrapped(faint, fmt.Sprintf("the %d last spoken in shown: more words narrow it", n), w)...)
	}
	if f.Note != "" {
		t.foot = append(t.foot, wrapped(faint, f.Note, w)...)
	}
	if m.said.err != "" && len(rows) > 0 {
		t.foot = append(t.foot, wrapped(lipgloss.NewStyle().Foreground(m.pal.stuck), m.said.err, w)...)
	}
	return t
}

// saidText is s's line with the words found marked.
func (m Model) saidText(s model.SaidLine) string {
	line, _ := marked([]rune(s.Line), s.Marks, lipgloss.NewStyle().Foreground(m.pal.text), m.pal.found())
	return line
}

// saidWithin is s for w cells: its line begins nearer the first words found
// where they would be cut off.
func saidWithin(s model.SaidLine, w int) model.SaidLine {
	line := []rune(s.Line)
	if len(s.Marks) == 0 || s.Marks[0][1] > len(line) || lipgloss.Width(string(line[:s.Marks[0][1]])) < w {
		return s
	}
	first := s.Marks[0][0]
	start := first
	for start > 0 && lipgloss.Width(string(line[start-1:first])) <= w/3 {
		start--
	}
	if start == 0 {
		return s
	}
	marks := make([][2]int, len(s.Marks))
	for i, mark := range s.Marks {
		marks[i] = [2]int{mark[0] - start + 1, mark[1] - start + 1} // 1: the … before them
	}
	s.Line, s.Marks = "…"+string(line[start:]), marks
	return s
}

// spokenAgo is how long ago c was last spoken in, like "3d ago".
func spokenAgo(c model.FoundConversation, now time.Time) string {
	if c.LastAt.IsZero() {
		return "–"
	}
	return model.FormatSince(now.Sub(c.LastAt)) + " ago"
}

// saidCount is how many conversations were found, of how many attn has
// indexed; without a search, those alone.
func (m Model) saidCount() string {
	indexed := 0
	if s := m.status.Search; s != nil {
		indexed = s.Conversations
	}
	if m.said.words == "" || m.said.err != "" {
		return "(" + countOf(indexed, "conversation") + ")"
	}
	found := m.said.found.Matching
	return fmt.Sprintf("(%d of %s)", found, countOf(max(indexed, found), "conversation"))
}

// nothingSaid is the line in place of what was found: what to type, that the
// daemon searches, why it can't, or that nothing holds the words.
func (m Model) nothingSaid() string {
	finds := "finds what was said in " + m.status.Searched()
	switch words := m.said.wanted(); {
	case words == "" && m.said.search.typing:
		return "typing words " + finds
	case words == "":
		return cmp.Or(m.keys.says(keys.Search, finds), "nothing to search for")
	case m.said.err != "":
		return m.said.err
	case m.said.words == "":
		return "searching…"
	}
	return "no message holds “" + m.said.words + "”"
}

// saidTypingCount is what the status bar says of Search while you type.
func (m Model) saidTypingCount() string {
	switch {
	case m.said.wanted() == "":
		return ""
	case m.said.err != "":
		return "not searched"
	case m.said.words == "":
		return "searching…"
	}
	return countOf(m.said.found.Matching, "conversation")
}

// saidLocation is Search's location bar: a search kept; or, for a conversation
// opened from it, the one in it, and, under roomyHeight rows, where it is and
// its title.
func (m Model) saidLocation() string {
	if m.said.reading() {
		fixed := m.barLeft(m.foundKept(), viewSearch, "conversation")
		if !m.roomy() {
			fixed += "  " + lipgloss.NewStyle().Foreground(m.pal.strong).Render(ansi.Truncate(m.said.of.Name(), minLocationTitle, "…"))
		}
		right := cmp.Or(m.noticeAfter(fixed), m.navHints())
		return spread(" "+fixed, right+" ", m.w)
	}
	var kept string
	if s := m.said.search; s.on() && !s.typing {
		kept = m.kept(s)
	}
	fixed := m.barLeft(kept, viewSearch)
	return spread(" "+fixed, m.noticeAfter(fixed)+" ", m.w)
}

// saidKeys are Search's status-bar keys: Enter on a message found, the
// search's (Esc clearing one kept), then Esc to the board; or a transcript's,
// Esc going back to what was found.
func (m Model) saidKeys() []string {
	if m.said.reading() {
		return m.transcriptKeys([]string{keys.Esc, viewSearch + " ←"})
	}
	var pairs []string
	if _, ok := m.hitsTable().selected(m.said.list); ok {
		pairs = m.keys.pair(keys.OpenConversation, "its transcript →")
	}
	pairs = append(pairs, m.searchHints(m.said.search)...)
	if m.said.search.on() {
		return pairs
	}
	return append(pairs, keys.Esc, "board ←")
}
