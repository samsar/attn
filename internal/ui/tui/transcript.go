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
// opened from Conversations, or a piece of background work's transcript or
// output. It shows the daemon's records, the end first, pages back as you
// scroll up, and follows new records with a long poll the daemon holds until
// something arrives (followWait). Following keeps the last record selected
// at the bottom; scrolling up stops following, and F or going to the end
// resumes. A long-followed transcript drops its oldest pages, re-reading
// them if you page back.

const (
	// followWait is how long a read past the end waits for something new: the
	// daemon's maximum.
	followWait = 5 * time.Second
	// retryAfter is how soon a read that failed, or found no transcript, is
	// retried.
	retryAfter = 2 * time.Second
	// pageBack is how near the first loaded record the selection gets before the
	// previous page is requested.
	pageBack = 5
	// maxRecords caps the records kept: past it the oldest pages go, but never
	// the keepAbove records above the selection.
	maxRecords = 2000
	keepAbove  = 200
)

type transcriptView struct {
	// agent is whose; session the conversation ("" for the current one, which
	// /clear changes); item a piece of its background work read instead; gen
	// tells this opening from earlier ones, whose answers are dropped.
	agent, session, item string
	gen                  int
	records              []model.Record
	// start pages back ("" once the records reach the beginning); end follows.
	// pages are where later pages begin, oldest first, for trim.
	start, end string
	pages      []pageStart
	loaded     bool // the end's page came
	missing    bool // the conversation has no transcript yet
	// keptAt and deletedAt are when attn copied the transcript and Claude
	// deleted it, where the copy is what is read; zero otherwise.
	keptAt, deletedAt time.Time
	err               string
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

// readTranscript reads tv's end page, the page before its start (back), or
// what comes after its end (follow).
func (m Model) readTranscript(tv transcriptView, back, follow bool) tea.Cmd {
	ctx, api := m.ctx, m.api
	q := model.TranscriptQuery{Session: tv.session, Item: tv.item}
	switch {
	case back:
		q.Before = tv.start
	case follow:
		q.After, q.Wait = tv.end, followWait
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout+q.Wait)
		defer cancel()
		t, err := api.Transcript(ctx, tv.agent, q)
		return transcriptMsg{agent: tv.agent, session: tv.session, item: tv.item, gen: tv.gen, back: back, follow: follow, from: q.Before + q.After, t: t, err: err}
	}
}

// transcriptOf is the open transcript a message is for, or nil.
func (m *Model) transcriptOf(agent, session, item string, gen int) *transcriptView {
	switch {
	case m.open.id != agent:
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
	case m.open.id == "":
		return nil
	case m.open.drilled():
		return &m.open.drill
	case m.open.tab == tabTranscript:
		return &m.open.transcript
	}
	return nil
}

// readShown reads what the on-screen transcript needs: its end page until it
// has one, then a follow loop.
func (m *Model) readShown() tea.Cmd {
	tv := m.shownTranscript()
	switch {
	case tv == nil:
		return nil
	case !tv.loaded || tv.missing:
		if tv.fetching {
			return nil
		}
		tv.fetching = true
		return m.readTranscript(*tv, false, false)
	case tv.polling:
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
		*tv = transcriptView{agent: tv.agent, session: tv.session, item: tv.item, gen: tv.gen, following: true, loaded: true, missing: true}
		return m, m.later(retryAfter, transcriptDueMsg{agent: msg.agent, session: msg.session, item: msg.item, gen: msg.gen})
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
// or truncated.
func (tv *transcriptView) reset(t model.Transcript) {
	*tv = transcriptView{
		agent: tv.agent, session: tv.session, item: tv.item, gen: tv.gen, polling: tv.polling,
		records: t.Records, start: t.Start, end: t.End, loaded: true, following: true,
		keptAt: t.KeptAt, deletedAt: t.DeletedAt,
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
	}
	tv.records = slices.Concat(tv.records, t.Records)
	if t.End != "" {
		tv.end = t.End
	}
	if tv.following {
		tv.sel = max(len(tv.records)-1, 0)
	} else {
		tv.unseen += len(t.Records)
	}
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
	pages := make([]pageStart, 0, len(tv.pages)-i-1)
	for _, p := range tv.pages[i+1:] {
		pages = append(pages, pageStart{at: p.at - cut, cursor: p.cursor})
	}
	tv.records, tv.pages, tv.start = tv.records[cut:], pages, tv.pages[i].cursor
	tv.sel -= cut
}

func (tv transcriptView) selected() (model.Record, bool) {
	if tv.sel < len(tv.records) {
		return tv.records[tv.sel], true
	}
	return model.Record{}, false
}

func expandable(r model.Record) bool {
	return r.Tool != nil && r.Tool.Result != nil && r.Tool.Result.Lines > foldedLines
}

// toggle expands the selected tool call, or folds it again.
func (tv *transcriptView) toggle() {
	r, ok := tv.selected()
	if !ok || !expandable(r) {
		return
	}
	tv.expanded = maps.Clone(tv.expanded)
	if tv.expanded == nil {
		tv.expanded = map[string]bool{}
	}
	if tv.expanded[r.ID] {
		delete(tv.expanded, r.ID)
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
				res.Head = make([]string, len(tool.Result.Head))
				for j, l := range tool.Result.Head {
					res.Head[j] = textutil.OneLine(l)
				}
				tool.Result = &res
			}
			r.Tool = &tool
		}
		out[i] = r
	}
	return out
}
