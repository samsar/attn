package tui

import (
	"context"
	"maps"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// A transcript: the agent's current conversation (Transcript tab), a past one
// opened from Conversations, a piece of background work's transcript or
// output, or a conversation no agent had, opened from Search. It shows the
// daemon's records, the end first, pages back as you scroll up, and follows
// new records with a long poll the daemon holds until something arrives
// (followWait). Following keeps the last record selected at the bottom;
// scrolling up stops following, and F or going to the end resumes. One opened
// at a message shows the records around it, and pages on as you scroll down
// until it reaches the end. A long-followed transcript drops its oldest pages,
// re-reading them if you page back.

const (
	// followWait is how long a read past the end waits for something new: the
	// daemon's maximum.
	followWait = 5 * time.Second
	// retryAfter is how soon a read that failed, or found no transcript, is
	// retried.
	retryAfter = 2 * time.Second
	// pageBack is how near the first loaded record the selection gets before the
	// previous page is requested, and how near the last before the next one is.
	pageBack = 5
	// maxRecords caps the records kept: past it the oldest pages go, but never
	// the keepAbove records above the selection.
	maxRecords = 2000
	keepAbove  = 200
)

type transcriptView struct {
	// agent is whose, "" for a conversation no agent had; session the
	// conversation ("" for the current one, which /clear changes); item a piece
	// of its background work read instead; gen tells this opening from earlier
	// ones, whose answers are dropped. host is where a conversation no agent had
	// is, "" for this machine.
	agent, session, item string
	host                 string
	gen                  int
	// at is where it is going, on a record that isn't loaded, until the records
	// around that are read: the message it opens at, or a match (find.go).
	at      place
	records []model.Record
	// start pages back ("" once the records reach the beginning); end follows,
	// or, while there is more after it, pages on. pages are where later pages
	// begin, oldest first, for trim.
	start, end string
	more       bool
	pages      []pageStart
	loaded     bool // the end's page came
	missing    bool // the conversation has no transcript yet
	// keptAt and deletedAt are when attn copied the transcript and Claude
	// deleted it, where the copy is what is read; zero otherwise.
	keptAt, deletedAt time.Time
	// indexed: neither is left, or the host that has it, apart, isn't answering,
	// and what is read is what the search index kept, which nothing is added to.
	indexed bool
	apart   string
	err     string
	// fetching: a page (the end's or one back) is in flight; polling: a read past
	// the end is in flight or due.
	fetching, polling bool
	// following keeps the last record selected at the bottom; unseen counts the
	// records that arrived while not following.
	following bool
	unseen    int
	// sel is the selected record, and off the screen row of its first line,
	// above the top when negative.
	sel, off int
	// expanded is the tool calls shown whole, by record id.
	expanded map[string]bool
	// find is the search in it (find.go).
	find transcriptFind
}

// pageStart is where one of a transcript's pages begins: the records from at
// on came after cursor, so a page before cursor reads the ones before them.
type pageStart struct {
	at     int
	cursor string
}

type (
	// transcriptMsg is a read of a transcript for its opening gen: the end's
	// page, the page before start (back), or what came after end (follow), from
	// cursor from.
	transcriptMsg struct {
		agent, session, item string
		gen                  int
		back, follow         bool
		from                 string
		t                    model.Transcript
		err                  error
	}
	// transcriptDueMsg: a transcript is due another read after one failed or
	// found none.
	transcriptDueMsg struct {
		agent, session, item string
		gen                  int
	}
)

// newTranscript is agent's unread transcript of session ("" for the current
// conversation), with a fresh gen.
func (m *Model) newTranscript(agent, session string) transcriptView {
	m.transcriptGen++
	return transcriptView{agent: agent, session: session, gen: m.transcriptGen, following: true}
}

// newItemTranscript is the unread transcript or output of item, a piece of
// agent's background work.
func (m *Model) newItemTranscript(agent, item string) transcriptView {
	tv := m.newTranscript(agent, "")
	tv.item = item
	return tv
}

// newTranscriptAt is the unread transcript that said is in, of agent's or, with
// "", of no agent's on host, opening at it, searched for the words it was found by.
func (m *Model) newTranscriptAt(agent, host string, said model.SaidLine, found string) transcriptView {
	tv := m.newTranscript(agent, said.Session)
	tv.item, tv.host = said.Item, host
	m.openFound(&tv, said.Record, found)
	return tv
}

// readTranscript reads tv's end page (or the page around the record it is going
// to), the page before its start (back), or what comes after its end
// (follow), waiting for it where nothing does yet.
func (m Model) readTranscript(tv transcriptView, back, follow bool) tea.Cmd {
	ctx, api := m.ctx, m.api
	q := model.TranscriptQuery{Host: tv.host, Session: tv.session, Item: tv.item}
	switch {
	case back:
		q.Before = tv.start
	case follow && tv.more:
		q.After = tv.end
	case follow:
		q.After, q.Wait = tv.end, followWait
	default:
		q.At = tv.at.record
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout+q.Wait)
		defer cancel()
		read := func() (model.Transcript, error) { return api.Transcript(ctx, tv.agent, q) }
		if tv.agent == "" {
			read = func() (model.Transcript, error) { return api.ConversationTranscript(ctx, tv.session, q) }
		}
		t, err := read()
		return transcriptMsg{agent: tv.agent, session: tv.session, item: tv.item, gen: tv.gen, back: back, follow: follow, from: q.Before + q.After, t: t, err: err}
	}
}

// transcriptOf is the open transcript a message is for, or nil.
func (m *Model) transcriptOf(agent, session, item string, gen int) *transcriptView {
	switch {
	case agent == "" && m.said.reading() && m.said.read.gen == gen:
		return &m.said.read
	case agent == "" || m.open.id != agent:
		return nil
	case m.open.drilled() && m.open.drill.session == session && m.open.drill.item == item && m.open.drill.gen == gen:
		return &m.open.drill
	case session == "" && item == "" && m.open.transcript.gen == gen && m.open.transcript.agent == agent:
		return &m.open.transcript
	}
	return nil
}

// shownTranscript is the transcript on screen, or nil.
func (m *Model) shownTranscript() *transcriptView {
	switch {
	case m.open.id == "" && m.said.open && m.said.reading():
		return &m.said.read
	case m.open.id == "":
		return nil
	case m.open.drilled():
		return &m.open.drill
	case m.open.tab == tabTranscript:
		return &m.open.transcript
	}
	return nil
}

// readShown reads what the on-screen transcript needs, and searches it for the
// words of its search.
func (m *Model) readShown() tea.Cmd { return tea.Batch(m.readRecords(), m.findShown()) }

// readRecords reads the records the on-screen transcript needs: its first page
// until it has one, or the page it is going to, then, once nothing it hasn't
// read comes after, a follow loop.
func (m *Model) readRecords() tea.Cmd {
	tv := m.shownTranscript()
	switch {
	case tv == nil:
		return nil
	case !tv.loaded || tv.missing || tv.at.record != "":
		if tv.fetching {
			return nil
		}
		tv.fetching = true
		return m.readTranscript(*tv, false, false)
	case tv.more:
		return m.pageOnCmd()
	case tv.polling, tv.indexed:
		return nil
	}
	tv.polling = true
	return m.readTranscript(*tv, false, true)
}

// onTranscript takes a read of a transcript and starts the next: following,
// or retrying after a failure or missing transcript.
func (m Model) onTranscript(msg transcriptMsg) (Model, tea.Cmd) {
	tv := m.transcriptOf(msg.agent, msg.session, msg.item, msg.gen)
	if tv == nil {
		return m, nil
	}
	if msg.follow {
		tv.polling = false
	} else {
		tv.fetching = false
	}
	t := cleanTranscript(msg.t)
	switch {
	case msg.err != nil:
		tv.err = cleanErr(msg.err)
		return m, m.later(retryAfter, transcriptDueMsg{agent: msg.agent, session: msg.session, item: msg.item, gen: msg.gen})
	case t.Missing:
		*tv = transcriptView{agent: tv.agent, session: tv.session, item: tv.item, gen: tv.gen, following: true, loaded: true, missing: true, find: tv.find}
		return m, m.later(retryAfter, transcriptDueMsg{agent: msg.agent, session: msg.session, item: msg.item, gen: msg.gen})
	case !msg.back && !msg.follow && tv.at.record != "":
		m.openAt(tv, t)
	case t.Reset, !msg.back && !msg.follow:
		tv.reset(t)
	case msg.back && msg.from == tv.start:
		tv.prepend(t)
	case msg.follow && msg.from == tv.end:
		tv.extend(t)
	default:
		// The read started from records that no longer exist: the file was
		// replaced and a reset came meanwhile.
	}
	tv.err = ""
	m.placeTranscript(tv)
	cmd := m.readShown()
	if back := m.pageBackCmd(); back != nil {
		cmd = tea.Batch(cmd, back)
	}
	return m, cmd
}

// onTranscriptDue re-reads a transcript while it is on screen.
func (m Model) onTranscriptDue(msg transcriptDueMsg) (Model, tea.Cmd) {
	if tv := m.shownTranscript(); tv == nil || m.transcriptOf(msg.agent, msg.session, msg.item, msg.gen) != tv {
		return m, nil
	}
	return m, m.readShown()
}

// openAt shows t, the records around the one tv is going to, with that one
// selected a third of the way down, or where its search put it. A transcript
// that has it no longer shows its end, saying so.
func (m *Model) openAt(tv *transcriptView, t model.Transcript) {
	to, expanded := tv.at, tv.expanded
	at := slices.IndexFunc(t.Records, func(r model.Record) bool { return r.ID == to.record })
	tv.reset(t)
	if at < 0 {
		m.addToast(toastInfo, "That message is no longer in the transcript: this is its end")
		return
	}
	_, h := m.transcriptArea(tv)
	tv.sel, tv.off, tv.expanded = at, h/3, expanded
	m.put(tv, at, to)
}

// goToEnd shows tv's last records and follows it, reading them first where
// they aren't loaded: at once, or, from the index, a page after another.
func (m *Model) goToEnd(tv *transcriptView) tea.Cmd {
	going := tv.at.record != ""
	if going {
		tv.at = place{}
		m.dropReads(tv)
	}
	if (going || tv.more) && !tv.indexed {
		return m.reread(tv)
	}
	tv.following = true
	m.placeTranscript(tv)
	return m.pageOnCmd()
}

// reread reads tv at the record it is going to, or its end, in place of the
// records it has.
func (m *Model) reread(tv *transcriptView) tea.Cmd {
	m.dropReads(tv)
	tv.fetching = true
	return m.readTranscript(*tv, false, false)
}

// dropReads has what the reads of tv in flight bring dropped.
func (m *Model) dropReads(tv *transcriptView) {
	m.transcriptGen++
	tv.gen, tv.fetching, tv.polling = m.transcriptGen, false, false
}

// pageCmd requests the page before or after the on-screen transcript's
// records, or both, where the selection nears that end of them.
func (m *Model) pageCmd() tea.Cmd { return tea.Batch(m.pageBackCmd(), m.pageOnCmd()) }

// pageOnCmd requests the page after the on-screen transcript's records once
// the selection nears the last of them, where one comes after.
func (m *Model) pageOnCmd() tea.Cmd {
	tv := m.shownTranscript()
	if tv == nil || !tv.more || tv.polling || tv.sel < len(tv.records)-pageBack {
		return nil
	}
	tv.polling = true
	return m.readTranscript(*tv, false, true)
}

// pageBackCmd requests the page before the on-screen transcript's records
// once the selection nears the first of them.
func (m *Model) pageBackCmd() tea.Cmd {
	tv := m.shownTranscript()
	if tv == nil || !tv.loaded || tv.start == "" || tv.fetching || tv.sel >= pageBack {
		return nil
	}
	tv.fetching = true
	return m.readTranscript(*tv, true, false)
}

// reset replaces what was shown with t, a transcript's end: on the first
// read, after /clear (a new conversation), or when the transcript was replaced
// or truncated. It no longer goes to a record.
func (tv *transcriptView) reset(t model.Transcript) {
	*tv = transcriptView{
		agent: tv.agent, session: tv.session, item: tv.item, host: tv.host, gen: tv.gen, polling: tv.polling,
		records: t.Records, start: t.Start, end: t.End, loaded: true, following: true,
		more: t.More, keptAt: t.KeptAt, deletedAt: t.DeletedAt, indexed: t.Indexed, apart: t.Apart, find: tv.find,
	}
	tv.sel = max(len(tv.records)-1, 0)
}

// prepend puts the previous page in front of the records, keeping the same
// record selected in the same place.
func (tv *transcriptView) prepend(t model.Transcript) {
	n := len(t.Records)
	pages := make([]pageStart, 0, len(tv.pages)+1)
	if n > 0 {
		pages = append(pages, pageStart{at: n, cursor: tv.start})
	}
	for _, p := range tv.pages {
		pages = append(pages, pageStart{at: p.at + n, cursor: p.cursor})
	}
	tv.records, tv.pages = slices.Concat(t.Records, tv.records), pages
	tv.sel += n
	tv.start = t.Start
}

// extend takes what came after the end: changed records in place, and new
// ones after the last, which stays selected while following.
func (tv *transcriptView) extend(t model.Transcript) {
	if len(t.Updates) > 0 {
		tv.records = slices.Clone(tv.records)
		for _, u := range t.Updates {
			if i := slices.IndexFunc(tv.records, func(r model.Record) bool { return r.ID == u.ID }); i >= 0 {
				tv.records[i] = u
			}
		}
	}
	if len(t.Records) > 0 {
		tv.pages = append(slices.Clip(tv.pages), pageStart{at: len(tv.records), cursor: tv.end})
		tv.records = slices.Concat(tv.records, t.Records)
	}
	if t.End != "" {
		tv.end = t.End
	}
	switch {
	case tv.following:
		tv.sel = max(len(tv.records)-1, 0)
	case !tv.more:
		tv.unseen += len(t.Records)
	}
	tv.more = tv.more && t.More
	tv.trim()
}

// trim drops the oldest pages while the records exceed maxRecords, as far as
// keepAbove records above the selection allow, keeping the selection in place
// on screen; paging back re-reads them.
func (tv *transcriptView) trim() {
	excess := len(tv.records) - maxRecords
	if excess <= 0 {
		return
	}
	i := -1
	for j, p := range tv.pages {
		if p.at > tv.sel-keepAbove {
			break
		}
		i = j
		if p.at >= excess {
			break
		}
	}
	if i < 0 {
		return
	}
	cut := tv.pages[i].at
	if len(tv.expanded) > 0 {
		expanded := maps.Clone(tv.expanded)
		for _, r := range tv.records[:cut] {
			delete(expanded, r.ID)
		}
		tv.expanded = expanded
	}
	pages := make([]pageStart, 0, len(tv.pages)-i-1)
	for _, p := range tv.pages[i+1:] {
		pages = append(pages, pageStart{at: p.at - cut, cursor: p.cursor})
	}
	tv.records, tv.pages, tv.start = slices.Clone(tv.records[cut:]), pages, tv.pages[i].cursor
	tv.sel -= cut
}

func (tv transcriptView) selected() (model.Record, bool) {
	if tv.sel < len(tv.records) {
		return tv.records[tv.sel], true
	}
	return model.Record{}, false
}

// expandable reports whether tv folds r, a tool call: its output is longer than
// shows folded, or holds words searched for past that.
func (tv transcriptView) expandable(r model.Record) bool {
	if r.Tool == nil {
		return false
	}
	match, _ := tv.find.match(r)
	return match.Past != nil || r.Tool.Result != nil && r.Tool.Result.Lines > foldedLines
}

// whole reports whether r's output shows whole: you unfolded it, or it is the
// match gone to.
func (tv transcriptView) whole(r model.Record) bool {
	return tv.expanded[r.ID] || r.Tool != nil && tv.find.at == r.ID
}

// toggle expands the selected tool call, or folds it again.
func (tv *transcriptView) toggle() {
	r, ok := tv.selected()
	if !ok || !tv.expandable(r) {
		return
	}
	whole := tv.whole(r)
	tv.expanded = maps.Clone(tv.expanded)
	if tv.expanded == nil {
		tv.expanded = map[string]bool{}
	}
	if whole {
		delete(tv.expanded, r.ID)
		tv.find.at = ""
	} else {
		tv.expanded[r.ID] = true
	}
}

// cleanTranscript is t with every drawn string made safe; a record's text
// keeps its lines, a tool's lines their indent.
func cleanTranscript(t model.Transcript) model.Transcript {
	t.SessionID = clean(t.SessionID)
	t.Records, t.Updates = cleanRecords(t.Records), cleanRecords(t.Updates)
	return t
}

func cleanRecords(rs []model.Record) []model.Record {
	out := make([]model.Record, len(rs))
	for i, r := range rs {
		r.ID = clean(r.ID)
		r.Text, _ = textutil.Text(r.Text, 0)
		if r.Tool != nil {
			tool := *r.Tool
			tool.Name, tool.Input = clean(tool.Name), clean(tool.Input)
			if tool.Result != nil {
				res := *tool.Result
				res.Head = cleanLines(res.Head)
				tool.Result = &res
			}
			r.Tool = &tool
		}
		out[i] = r
	}
	return out
}

// cleanLines is lines safe to draw, with their indent.
func cleanLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = textutil.OneLine(l)
	}
	return out
}
