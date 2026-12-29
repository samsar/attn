package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	wordrule "github.com/samsar/attn/internal/words"
)

// Search in a transcript (docs/ui.md): / opens the box the other views have,
// and the records that hold every word are its matches, which the daemon finds
// in the whole transcript and the board marks where they show. It goes to the
// match nearest above where you pressed /, n and N to the next and the previous
// one, around the ends. The match you are at is the record selected; one gone
// to shows whole while you are. Enter keeps the search and Esc drops it, going
// back to where you were. A transcript opened at a message found has its words
// already.

const (
	// findAfter is how long the words stay as they are before they are searched
	// for: typing isn't a search a key.
	findAfter = 150 * time.Millisecond
	// findAgain is how soon what was written since the last answer is searched, or
	// a search that failed made again.
	findAgain = 2 * time.Second
	// tooLong is why a transcript isn't searched that the count says itself, so that
	// no toast does.
	tooLong = "too long to search"
)

// place is where to be in a transcript: on record, shown as put says, or, with
// none, at its end, followed.
type place struct {
	record string
	put    put
	off    int // where put is putBack
}

// put is what of a record to show.
type put int

const (
	putBest  put = iota // the lines that hold the most of the words searched for, or its first
	putFirst            // the first line with one
	putLast             // the last
	putBack             // its first line at the row place.off, as it was
)

// transcriptFind is the search in a transcript; the zero value is none.
type transcriptFind struct {
	search search
	// gen is that of the words: what answers a search for others is dropped.
	gen int
	// query is the words marked, and found the records that hold them, once an
	// answer came (have). While fresh, they are those of the words before.
	query       wordrule.Query
	found       model.Matches
	have, fresh bool
	// err is why the words aren't searched for; refused, that they won't be.
	err     string
	refused bool
	// said is the last err a toast said, so that other words don't say it again.
	said string
	// asking: a search is in flight, or due.
	asking bool
	// from is where / was pressed last, which the words are looked for from, and
	// before where it was first, which Esc goes back to.
	from, before place
	// lands: the answer goes to a match, unless you move first.
	lands bool
	// carried: the words are those the transcript was found by, so Esc goes back
	// to what was found.
	carried bool
	// at is the match gone to, shown whole until the selection leaves it.
	at string
	// note is what n or N said of the last one gone to.
	note string
}

// finding is the search in flight, for the words of gen.
type finding struct {
	gen    int
	cancel context.CancelFunc
}

type (
	// matchesMsg is what a search for the words of gen found.
	matchesMsg struct {
		gen   int
		found model.Matches
		err   error
	}
	// findDueMsg: the words of gen are due a search.
	findDueMsg struct{ gen int }
)

// yours reports whether the search is on and you typed it, so Esc drops it.
func (f transcriptFind) yours() bool { return f.search.on() && !f.carried }

// index is where the match record is among those found, or would be.
func (f transcriptFind) index(record string) (int, bool) {
	return slices.BinarySearchFunc(f.found.Matches, record, func(m model.Match, id string) int { return model.CompareRecords(m.Record, id) })
}

// match is r as a match, if it is one: the daemon found it, or what it shows
// holds every word.
func (f transcriptFind) match(r model.Record) (model.Match, bool) {
	if len(f.query) == 0 {
		return model.Match{}, false
	}
	if i, ok := f.index(r.ID); ok {
		return f.found.Matches[i], true
	}
	return model.Match{Record: r.ID}, f.query.All(f.query.Shown(r))
}

// moved is that you moved in the transcript, so the answer doesn't.
func (f *transcriptFind) moved() { f.lands, f.note = false, "" }

// clear is the search without what it found.
func (f *transcriptFind) clear() {
	*f = transcriptFind{search: f.search, gen: f.gen, from: f.from, before: f.before, said: f.said}
}

// ── Going places in a transcript ────────────────────────────────────────

// here is where you are in tv, or are going.
func (tv transcriptView) here() place {
	r, ok := tv.selected()
	switch {
	case tv.at.record != "":
		return tv.at
	case !ok || tv.following:
		return place{}
	}
	return place{record: r.ID, put: putBack, off: tv.off}
}

// goToPlace goes to p in tv, reading the records around it first where they
// aren't loaded.
func (m *Model) goToPlace(tv *transcriptView, p place) tea.Cmd {
	if p.record == "" {
		return m.goToEnd(tv)
	}
	i := slices.IndexFunc(tv.records, func(r model.Record) bool { return r.ID == p.record })
	if i < 0 || tv.at.record != "" {
		tv.at = p
		return m.reread(tv)
	}
	m.put(tv, i, p)
	return m.pageCmd()
}

// put selects record i of tv and shows of it what p says. The screen stays as
// it is where that shows already; else it goes a third of the way down.
func (m *Model) put(tv *transcriptView, i int, p place) {
	w, h := m.transcriptArea(tv)
	top, ok := m.topOf(tv, i, w, h)
	if !ok {
		top = h / 3
	}
	if p.put == putBack {
		top = p.off
	}
	tv.sel, tv.off, tv.following, tv.find.at = i, top, false, ""
	if _, ok := tv.find.match(tv.records[i]); ok && p.put != putBack {
		tv.find.at = tv.records[i].ID
		if row, ok := markedRow(m.recordRows(*tv, i, w), tv.find.query, p.put, h); ok && (top+row < 0 || top+row >= h) {
			tv.off = h/3 - row
		}
	}
	m.placeTranscript(tv)
}

// topOf is the screen row record i of tv begins at, if any of it shows.
func (m Model) topOf(tv *transcriptView, i, w, h int) (int, bool) {
	l := m.layOut(tv, w, 0, h)
	k := i - l.first
	if k < 0 || k >= len(l.tops) || l.tops[k] >= h || l.end(k) <= 0 {
		return 0, false
	}
	return l.tops[k], true
}

// markedRow is which of a match's rows put shows on a screen of h, if any is
// marked. The best is the first of those with the most of q's words from it on.
func markedRow(rows []recordRow, q wordrule.Query, how put, h int) (int, bool) {
	best, most := -1, -1
	held := make([]wordrule.Set, len(rows))
	for i, r := range rows {
		if r.marked {
			held[i] = q.Held(ansi.Strip(r.text))
		}
	}
	for i, r := range rows {
		if !r.marked || how == putFirst && best >= 0 {
			continue
		}
		var from wordrule.Set
		for _, s := range held[i:min(i+max(h/2, 1), len(rows))] {
			from |= s
		}
		if n := bits.OnesCount16(uint16(from)); how != putBest || n > most {
			best, most = i, n
		}
	}
	return best, best >= 0
}

// ── Keys ────────────────────────────────────────────────────────────────

// findKey handles a key of the search of the transcript on screen: any while
// you type it, and Esc where it is yours; false for another.
func (m *Model) findKey(msg tea.KeyPressMsg) (tea.Cmd, bool) {
	tv := m.shownTranscript()
	switch {
	case tv == nil:
		return nil, false
	case tv.find.search.typing:
		return m.onFindTyping(tv, msg), true
	case msg.String() == keys.Esc && tv.find.yours():
		return m.dropFind(tv), true
	}
	return nil, false
}

// startFind opens tv's search box.
func (tv *transcriptView) startFind() {
	f := &tv.find
	f.from = tv.here()
	if !f.yours() {
		f.before = f.from
	}
	f.search.start()
}

// onFindTyping handles a key while you type: changed words are searched for, ↑
// and ↓ go through the matches, Enter keeps the search and Esc drops it.
func (m *Model) onFindTyping(tv *transcriptView, msg tea.KeyPressMsg) tea.Cmd {
	did := tv.find.search.key(msg)
	if !tv.find.search.typing && !tv.find.search.on() {
		return m.dropFind(tv)
	}
	switch did {
	case typedWords:
		return m.findWords(tv)
	case typedUp:
		return m.stepFound(tv, -1)
	case typedDown:
		return m.stepFound(tv, 1)
	case typedNothing:
	}
	return nil
}

// pasteInFind pastes into the search box of the transcript on screen, where it
// is open.
func (m *Model) pasteInFind(text string) tea.Cmd {
	tv := m.shownTranscript()
	if tv == nil || !tv.find.search.typing || !tv.find.search.paste(text) {
		return nil
	}
	return m.findWords(tv)
}

// endFind closes the search box as Enter does, for a click that leaves the
// transcript.
func (tv *transcriptView) endFind() {
	if !tv.find.search.typing {
		return
	}
	if tv.find.search.end(tv.find.search.on()); !tv.find.search.on() {
		tv.find = transcriptFind{}
	}
}

// dropFind ends tv's search, and goes back to where you were before it.
func (m *Model) dropFind(tv *transcriptView) tea.Cmd {
	before := tv.find.before
	tv.find = transcriptFind{}
	return m.goToPlace(tv, before)
}

// stepFound goes to the next match from the one selected, down (d 1) or up
// (-1), around the ends; or, first, on in the one gone to, where more of its
// words are past the screen.
func (m *Model) stepFound(tv *transcriptView, d int) tea.Cmd {
	f := &tv.find
	n := len(f.found.Matches)
	if f.fresh || n == 0 {
		return nil
	}
	if f.moved(); m.scrollToMark(tv, d) {
		return nil
	}
	here, _ := tv.selected()
	at, on := f.index(cmp.Or(tv.at.record, here.ID))
	next, how := at, putFirst
	switch {
	case d < 0:
		next, how = at-1, putLast
	case on:
		next = at + 1
	}
	switch {
	case on && n == 1:
		next, f.note = at, "no other match"
	case next >= n:
		next, f.note = 0, "from the top again"
	case next < 0:
		next, f.note = n-1, "from the end again"
	}
	return m.goToPlace(tv, place{record: f.found.Matches[next].Record, put: how})
}

// scrollToMark scrolls the match gone to to its next line with a word marked
// that is past the screen in direction d; false where there is none.
func (m *Model) scrollToMark(tv *transcriptView, d int) bool {
	r, ok := tv.selected()
	if !ok || tv.at.record != "" || r.ID != tv.find.at {
		return false
	}
	w, h := m.transcriptArea(tv)
	next := -1
	for i, row := range m.recordRows(*tv, tv.sel, w) {
		switch at := tv.off + i; {
		case !row.marked:
		case d < 0 && at < 0:
			next = i
		case d > 0 && at >= h && next < 0:
			next = i
		}
	}
	if next < 0 {
		return false
	}
	tv.off, tv.following = h/3-next, false
	m.placeTranscript(tv)
	return true
}

// ── Searching ───────────────────────────────────────────────────────────

// openFound has tv open at record, found by a search for typed: searched for
// the same words, which show marked at once.
func (m *Model) openFound(tv *transcriptView, record, typed string) {
	m.findGen++
	tv.at = place{record: record}
	f := &tv.find
	f.search.box = newField(typed, maxSearchRunes)
	f.gen, f.query = m.findGen, wordrule.Parse(typed)
	f.from, f.fresh, f.lands, f.carried = tv.at, true, true, true
}

// findWords searches tv for the words typed, once they stay the same for a
// moment. Without any, it goes back to where they were looked for from.
func (m *Model) findWords(tv *transcriptView) tea.Cmd {
	m.findGen++
	f := &tv.find
	f.gen, f.err, f.refused, f.carried, f.note = m.findGen, "", false, false, ""
	if len(wordrule.Parse(f.search.words())) == 0 {
		f.clear()
		f.have = f.search.on() // signs alone, which nothing matches
		return m.goToPlace(tv, f.from)
	}
	f.fresh, f.lands, f.asking = true, true, true
	return m.later(findAfter, findDueMsg{gen: f.gen})
}

// findOf is the open transcript whose search's words are of gen, or nil.
func (m *Model) findOf(gen int) *transcriptView {
	for _, tv := range []*transcriptView{&m.open.transcript, &m.open.drill, &m.said.read} {
		if tv.find.search.on() && tv.find.gen == gen {
			return tv
		}
	}
	return nil
}

// onFindDue searches for the words of a search due one, while they show.
func (m Model) onFindDue(msg findDueMsg) (Model, tea.Cmd) {
	tv := m.findOf(msg.gen)
	if tv == nil {
		return m, nil
	}
	tv.find.asking = false
	return m, m.findShown()
}

// findShown searches the on-screen transcript for its search's words: all of it
// first, then what was written since. What only the index has is searched once,
// as nothing is added to it.
func (m *Model) findShown() tea.Cmd {
	tv := m.shownTranscript()
	if tv == nil {
		return nil
	}
	f := &tv.find
	done := f.have && !f.fresh && f.found.Indexed && !f.found.More
	if f.asking || f.refused || done || len(wordrule.Parse(f.search.words())) == 0 {
		return nil
	}
	q := model.MatchQuery{Search: f.search.words(), Host: tv.host, Session: tv.session, Item: tv.item}
	if !f.fresh {
		q.After = f.found.End
	}
	ctx, cancel := context.WithTimeout(m.ctx, fetchTimeout)
	f.asking, m.finding = true, &finding{gen: f.gen, cancel: cancel}
	api, agent, gen := m.api, tv.agent, f.gen
	return func() tea.Msg {
		defer cancel()
		find := func() (model.Matches, error) { return api.Matches(ctx, agent, q) }
		if agent == "" {
			find = func() (model.Matches, error) { return api.ConversationMatches(ctx, q.Session, q) }
		}
		found, err := find()
		if err != nil && errors.Is(ctx.Err(), context.Canceled) {
			err = ctx.Err()
		}
		return matchesMsg{gen: gen, found: found, err: err}
	}
}

// dropFinding stops the search in flight once the words it is for changed, or
// their transcript is off the screen.
func (m *Model) dropFinding() {
	if m.finding == nil {
		return
	}
	if tv := m.shownTranscript(); tv != nil && tv.find.asking && tv.find.gen == m.finding.gen {
		return
	}
	m.finding.cancel()
	m.finding = nil
}

// onMatches takes in what a search found and goes to the match the words were
// typed for, once all of the transcript was searched: at once on from where the
// daemon ran out of time, else again in a while, for what is written meanwhile.
func (m Model) onMatches(msg matchesMsg) (Model, tea.Cmd) {
	tv := m.findOf(msg.gen)
	if tv == nil {
		return m, nil
	}
	f := &tv.find
	f.asking = false
	switch {
	case errors.Is(msg.err, context.Canceled):
		return m, m.findShown() // the transcript left the screen, and may be back
	case msg.err != nil:
		return m, m.notFound(tv, msg.err)
	}
	stuck := !f.fresh && msg.found.End == f.found.End
	f.take(msg.found)
	var land tea.Cmd
	if f.lands && !f.found.More {
		land = m.land(tv)
	}
	m.placeTranscript(tv)
	if f.found.More && !stuck {
		return m, tea.Batch(land, m.findShown())
	}
	f.asking = true
	return m, tea.Batch(land, m.later(findAgain, findDueMsg{gen: f.gen}))
}

// take adds what an answer found to what was found before it, in place of it
// where the words or the transcript are others since.
func (f *transcriptFind) take(t model.Matches) {
	t.Matches = cleanMatches(t.Matches)
	before, fresh := f.found, f.fresh
	if fresh && !f.carried {
		f.query, f.at = wordrule.Parse(f.search.words()), ""
	}
	f.have, f.fresh, f.err, f.said, f.found = true, false, "", "", t
	if fresh || before.End == "" || t.Reset || t.Missing {
		return
	}
	kept := make([]model.Match, 0, len(before.Matches)+len(t.Matches))
	f.found.Total, f.found.InTools = before.Total+t.Total, before.InTools+t.InTools
	for _, m := range before.Matches {
		// A call that got its result since is among them again.
		if _, again := slices.BinarySearchFunc(t.Matches, m, compareMatches); !again {
			kept = append(kept, m)
			continue
		}
		f.found.Total--
		if m.Tool {
			f.found.InTools--
		}
	}
	kept = append(kept, t.Matches...)
	slices.SortFunc(kept, compareMatches)
	f.found.Matches = kept[max(len(kept)-model.MaxMatches, 0):]
	if f.found.TooLong = max(before.TooLong, t.TooLong); before.More {
		f.found.TooLong = before.TooLong + t.TooLong
	}
	f.found.End = cmp.Or(t.End, before.End)
}

func compareMatches(a, b model.Match) int { return model.CompareRecords(a.Record, b.Record) }

// land goes to the match nearest above where / was pressed, or below where none
// is above; back there where nothing matches. A transcript opened at a match is
// at it already, but only the answer has its words past what the record holds.
func (m *Model) land(tv *transcriptView) tea.Cmd {
	f := &tv.find
	f.lands = false
	if f.carried {
		if r, ok := tv.selected(); ok && tv.at.record == "" && r.ID == f.from.record {
			m.put(tv, tv.sel, f.from)
		}
		return nil
	}
	n := len(f.found.Matches)
	if n == 0 {
		return m.goToPlace(tv, f.from)
	}
	i := n - 1
	if f.from.record != "" {
		at, on := f.index(f.from.record)
		if !on {
			at = max(at-1, 0)
		}
		i = min(at, n-1)
	}
	return m.goToPlace(tv, place{record: f.found.Matches[i].Record})
}

// notFound says why a search failed, once, unless it only has to wait or is for
// what was written since the last answer, and makes it again in a while, unless
// it was refused. What the words before these found goes, as it isn't theirs.
func (m *Model) notFound(tv *transcriptView, err error) tea.Cmd {
	f := &tv.find
	why, refused := whyNotFound(err)
	f.refused = refused
	if f.fresh {
		if why != "" && why != tooLong && why != f.said {
			m.addToast(toastErr, why)
			f.said = why
		}
		if !f.carried { // the words it was found by stay marked where they show
			f.query = nil
		}
		f.found, f.have, f.err = model.Matches{}, false, why
	}
	if f.refused {
		return nil
	}
	f.asking = true
	return m.later(findAgain, findDueMsg{gen: f.gen})
}

// whyNotFound is why a transcript's search failed, "" where the daemon was busy
// or it or the host didn't answer, which the status bar says; refused says it
// would again.
func whyNotFound(err error) (why string, refused bool) {
	apiErr, ok := errors.AsType[*client.APIError](err)
	switch {
	case ok && apiErr.Status == http.StatusServiceUnavailable, !ok && unanswered(err):
		return "", false
	case ok && apiErr.Status == http.StatusNotFound && strings.HasPrefix(apiErr.Problem.Detail, "no route "):
		return "this daemon can't search a transcript: it runs an attn from before that search (attn daemon restart runs this one)", true
	case ok && (apiErr.Problem.Type == model.ProblemHostOlder || apiErr.Problem.Type == model.ProblemNotSearched):
		return clean(apiErr.Problem.Detail), true
	case ok && apiErr.Problem.Type == model.ProblemTooLong:
		return tooLong, true
	}
	return "the transcript can't be searched: " + cleanErr(err), false
}

// unanswered reports whether err is of a daemon that isn't there, or went or
// took too long before it had answered.
func unanswered(err error) bool {
	return slices.ContainsFunc([]error{
		client.ErrDaemonUnreachable, io.EOF, io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.EPIPE, context.DeadlineExceeded,
	}, func(is error) bool { return errors.Is(err, is) })
}

// cleanMatches is ms with every line of theirs safe to draw.
func cleanMatches(ms []model.Match) []model.Match {
	out := make([]model.Match, len(ms))
	for i, m := range ms {
		m.Record = clean(m.Record)
		if m.Past != nil {
			past := *m.Past
			past.Lines = cleanLines(past.Lines)
			m.Past = &past
		}
		out[i] = m
	}
	return out
}

// ── What it says ────────────────────────────────────────────────────────

// foundCount is what tv's search found: which match you are at, or how many
// there are, how many are in tool calls, and what of it wasn't searched.
func (tv *transcriptView) foundCount() string {
	f := tv.find
	total := f.found.Total
	switch {
	case !f.search.on():
		return ""
	case f.err == tooLong:
		return tooLong
	case f.err != "":
		return "not searched"
	case !f.have:
		return "searching…"
	}
	count := fmt.Sprintf("%d %s", total, plural(total, "match", "matches"))
	if total == 0 {
		count = "no match"
	}
	if r, ok := tv.selected(); ok {
		if i, on := f.index(r.ID); on {
			count = fmt.Sprintf("%d of %d", total-len(f.found.Matches)+i+1, total)
		}
	}
	if f.found.More {
		count += " so far"
	}
	if n := f.found.InTools; n > 0 {
		count += fmt.Sprintf(" · %d in tool calls", n)
	}
	if n := f.found.TooLong; n > 0 {
		count += fmt.Sprintf(" · %d %s too long to search", n, plural(n, "line", "lines"))
	}
	if f.refused {
		count += " · what's new isn't searched"
	}
	if f.note != "" {
		count += " · " + f.note
	}
	return count
}

// foundKept is the search kept of the transcript on screen and what it found, as
// the location bar has them, or "".
func (m Model) foundKept() string {
	tv := m.shownTranscript()
	if tv == nil || !tv.find.search.on() || tv.find.search.typing {
		return ""
	}
	return m.kept(tv.find.search) + lipgloss.NewStyle().Foreground(m.pal.subtle).Render(" · "+tv.foundCount())
}
