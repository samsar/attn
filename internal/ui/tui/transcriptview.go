package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	wordrule "github.com/samsar/attn/internal/words"
)

// A transcript is drawn as Claude Code draws a session: your prompts as
// raised bubbles, Claude's words and tool calls after ⏺, each result under
// its call after ⎿, folded to a line or two, and Claude Code's own notes
// faint. A blank row precedes each record; the selected one has an accent
// bar down its left. Widths are in cells (wide runes and emoji take two).

const (
	// gutter is the cells left of a record, holding the selection bar.
	gutter = 2
	// stampWidth is a timestamp's cells (15:04:05), gap included.
	stampWidth = 9
	// foldedLines is the most result lines shown folded; a longer result shows
	// its first line and how many more.
	foldedLines = 2
	// resultIndent is where a result's lines begin, after its ⎿.
	resultIndent = "  ⎿  "
)

// transcriptBody is tv on screen, w by h: the selected record at its row,
// with as many before and after as fit; for a harness whose sessions attn
// doesn't read, why there is no transcript.
func (m Model) transcriptBody(tv transcriptView, w, h int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	a, _ := m.openAgentNow()
	if why := m.unreadWhy(a, "its transcript"); tv.agent != "" && why != "" {
		return wrapped(faint, why, w)
	}
	switch {
	case !tv.loaded && tv.err != "":
		return []string{faint.Render(ansi.Truncate("can't read the transcript: "+tv.err, w, "…"))}
	case !tv.loaded:
		return []string{faint.Render("reading the transcript…")}
	case tv.missing && tv.agent == "":
		return []string{faint.Render("nothing to read: its transcript is gone, and attn has no copy")}
	case tv.missing && tv.item != "":
		return []string{faint.Render("nothing of it to read: attn can't find a transcript or output of it, or " + m.harnessWord(a) + " no longer keeps it")}
	case tv.missing && tv.session != "" && tv.session != a.SessionID:
		return []string{faint.Render(m.harnessWords(a).NoEarlierTranscript())}
	case tv.missing:
		return []string{faint.Render(m.noTranscript(a, model.NoCopyNow))}
	}
	from := m.copyLines(tv, w)
	if len(tv.records) == 0 {
		return append(from, faint.Render("nothing to show yet"))
	}
	h = max(h-len(from), 1)
	rows := make([]string, h)
	put := func(lines []string, top int) {
		for i, l := range lines {
			if r := top + i; r >= 0 && r < h {
				rows[r] = l
			}
		}
	}
	sel := m.recordView(tv, tv.sel, w)
	put(sel, tv.off)
	for i, bottom := tv.sel-1, tv.off; i >= 0 && bottom > 0; i-- {
		lines := m.recordView(tv, i, w)
		bottom -= len(lines)
		put(lines, bottom)
	}
	for i, top := tv.sel+1, tv.off+len(sel); i < len(tv.records) && top < h; i++ {
		lines := m.recordView(tv, i, w)
		put(lines, top)
		top += len(lines)
	}
	return append(from, rows...)
}

// copyLines says over tv what it is where it isn't an agent's own: what the
// search index alone kept, a conversation no agent had, with how to go on with
// it, or attn's copy, Claude having deleted the transcript, with resume's key
// where that goes on from it: of the current conversation of an agent attn can
// bring back.
func (m Model) copyLines(tv transcriptView, w int) []string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	switch {
	case tv.indexed && tv.item != "":
		return wrapped(subtle, model.IndexReport, w)
	case tv.indexed:
		return wrapped(subtle, model.IndexWords, w)
	case tv.agent == "" && len(m.said.of.Resume) > 0:
		lines := wrapped(subtle, "attn doesn't know this conversation · to go on with it, in a terminal:", w)
		for _, l := range m.said.of.Resume {
			lines = append(lines, wrapped(lipgloss.NewStyle().Foreground(m.pal.strong), l, w)...)
		}
		return lines
	case tv.keptAt.IsZero():
		return nil
	}
	resumes := ""
	if a, ok := m.openAgentNow(); ok && !live(a) && slices.Contains(a.Actions, model.ActionResume) && (tv.session == "" || tv.session == a.SessionID) {
		resumes = m.keys.says(model.ActionResume, "resumes from it")
	}
	words := model.Transcript{KeptAt: tv.keptAt, DeletedAt: tv.deletedAt}.CopyWords(m.now.Local(), resumes)
	return wrapped(subtle, words, w)
}

// recordRow is a line of a record as drawn. marked says that words searched for
// are on it, or in what it stands for that isn't shown.
type recordRow struct {
	text   string
	marked bool
}

// recordLook is how a record is drawn: selected; a tool's output whole; and, of
// a match of the transcript's search, the words to mark, how, and those past
// what the record holds.
type recordLook struct {
	selected, whole bool
	query           wordrule.Query
	mark            lipgloss.Style
	past            *model.Passage
}

func (m Model) recordLook(tv transcriptView, i int) recordLook {
	r := tv.records[i]
	l := recordLook{selected: i == tv.sel, whole: tv.whole(r)}
	if match, ok := tv.find.match(r); ok {
		l.query, l.past, l.mark = tv.find.query, match.Past, m.pal.found()
		if l.selected {
			l.mark = m.pal.foundHere()
		}
	}
	return l
}

// recordView is recordRows as the screen has them.
func (m Model) recordView(tv transcriptView, i, w int) []string {
	rows := m.recordRows(tv, i, w)
	out := make([]string, len(rows))
	for j, r := range rows {
		out[j] = r.text
	}
	return out
}

// recordRows is record i of tv, w cells wide: a blank row (except before
// command output or an interruption, which attach to the record before, as a
// result does), then its lines after the gutter and, when shown, its time.
func (m Model) recordRows(tv transcriptView, i, w int) []recordRow {
	r := tv.records[i]
	stamp := 0
	if m.timestamps {
		stamp = stampWidth
	}
	lines := m.recordLines(r, max(w-gutter-stamp, 1), m.recordLook(tv, i))
	out := make([]recordRow, 0, len(lines)+1)
	if r.Notice != model.NoticeOutput && r.Notice != model.NoticeInterrupted && r.Kind != model.RecordOutput {
		out = append(out, recordRow{})
	}
	bar := "  "
	if i == tv.sel {
		bar = lipgloss.NewStyle().Foreground(m.pal.accent).Render("▌ ")
	}
	for j, l := range lines {
		lead := bar
		if stamp > 0 {
			t := strings.Repeat(" ", stampWidth)
			if j == 0 && !r.At.IsZero() {
				t = lipgloss.NewStyle().Foreground(m.pal.faint).Render(r.At.Local().Format("15:04:05")) + " "
			}
			lead += t
		}
		l.text = lead + l.text
		out = append(out, l)
	}
	return out
}

// recordLines is a record's lines, w cells wide, plus, when the daemon
// truncated its text (past a few thousand characters, to bound what a page and
// the board hold), the words searched for past that, or a closing line.
func (m Model) recordLines(r model.Record, w int, l recordLook) []recordRow {
	lines := m.recordBody(r, w, l)
	if r.Kind == model.RecordTool {
		return lines
	}
	var rest []recordRow
	switch {
	case l.past != nil:
		body := lipgloss.NewStyle().Foreground(m.pal.text)
		rest = m.passage(l, strings.Count(r.Text, "\n")+1, "; the rest is in the session", body, max(w-len(resultIndent), 1))
	case r.Cut:
		rest = []recordRow{m.aside("… cut short here; the rest is in the session", max(w-len(resultIndent), 1))}
	}
	return append(lines, m.under(rest)...)
}

func (m Model) recordBody(r model.Record, w int, l recordLook) []recordRow {
	style := func(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
	lead := func(prefix string, glyph, text color.Color) []recordRow {
		return l.lead(style(glyph).Render(prefix), w, span{text: r.Text, style: style(text)})
	}
	switch r.Kind {
	case model.RecordPrompt:
		return m.bubble(r.Text, w, l)
	case model.RecordText:
		return lead("⏺ ", m.pal.text, m.pal.text)
	case model.RecordTool:
		return m.toolLines(*r.Tool, w, l)
	case model.RecordOutput:
		return lead("", m.pal.text, m.pal.text)
	case model.RecordNotice:
	}
	switch r.Notice {
	case model.NoticeError:
		return lead("⏺ ", m.pal.errored, m.pal.errored)
	case model.NoticeInterrupted:
		return lead(resultIndent, m.pal.faint, m.pal.errored)
	case model.NoticeOutput:
		return lead(resultIndent, m.pal.faint, m.pal.subtle)
	case model.NoticeCompacted, model.NoticeTask:
		return lead("✻ ", m.pal.subtle, m.pal.subtle)
	case model.NoticeInfo:
	}
	return lead("※ ", m.pal.faint, m.pal.faint)
}

// lead is spans wrapped to w cells after prefix, the lines after the first
// indented to match.
func (l recordLook) lead(prefix string, w int, spans ...span) []recordRow {
	pw := lipgloss.Width(prefix)
	out := l.wrap(max(w-pw, 1), spans...)
	for i := range out {
		if i > 0 {
			prefix = strings.Repeat(" ", pw)
		}
		out[i].text = prefix + out[i].text
	}
	return out
}

// bubble is one of your prompts: its lines on raised gray, as wide as the
// longest, after an accent ›.
func (m Model) bubble(text string, w int, l recordLook) []recordRow {
	const pad = 4 // " › " before, " " after
	inner := max(w-pad, 1)
	out := l.wrap(inner, span{text: text, style: lipgloss.NewStyle().Foreground(m.pal.strong)})
	width := 0
	for _, r := range out {
		width = max(width, lipgloss.Width(r.text))
	}
	width = min(width, inner)
	for i, r := range out {
		mark := "   "
		if i == 0 {
			mark = " " + lipgloss.NewStyle().Foreground(m.pal.accent).Render("›") + " "
		}
		out[i].text = withBg(mark+fit(r.text, width)+" ", width+pad, m.pal.raised)
	}
	return out
}

// toolLines is a tool call, Name(input) after a ⏺ colored by its outcome
// (running while it has no result), then its result, folded or whole. Whole,
// the call's line runs on where its end holds words searched for, and those
// past what it shows come under it.
func (m Model) toolLines(t model.ToolCall, w int, l recordLook) []recordRow {
	glyph := m.pal.running
	switch {
	case t.Result == nil:
		glyph = m.pal.faint
	case t.Result.Error:
		glyph = m.pal.errored
	}
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	call := []span{{text: t.Name, style: lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)}}
	if t.Input != "" {
		call = append(call, span{text: "(" + t.Input + ")", style: subtle})
	}
	const lead = "⏺ "
	room := max(w-lipgloss.Width(lead), 1)
	out, hides := l.cut(room, call...)
	past := l.past != nil && l.past.Input
	switch {
	case l.whole && hides:
		out = l.wrap(room, call...)
	case !l.whole && past && !hides:
		out = l.hidden("…", room, call...)
	}
	for i := range out {
		if i == 0 {
			out[i].text = lipgloss.NewStyle().Foreground(glyph).Render(lead) + out[i].text
			continue
		}
		out[i].text = strings.Repeat(" ", lipgloss.Width(lead)) + out[i].text
	}
	if l.whole && past {
		for _, r := range m.passage(l, 1, " of what it was given", subtle, max(w-len(resultIndent), 1)) {
			r.text = strings.Repeat(" ", len(resultIndent)) + r.text
			out = append(out, r)
		}
	}
	return append(out, m.under(m.resultLines(t.Result, max(w-len(resultIndent), 1), l))...)
}

// under is lines after a ⎿, as a result is under its call.
func (m Model) under(lines []recordRow) []recordRow {
	indent := lipgloss.NewStyle().Foreground(m.pal.faint).Render(resultIndent)
	for i := range lines {
		lines[i].text = indent + lines[i].text
		indent = strings.Repeat(" ", len(resultIndent))
	}
	return lines
}

// aside is attn's own words in a record, on a line of w cells.
func (m Model) aside(text string, w int) recordRow {
	return recordRow{text: lipgloss.NewStyle().Foreground(m.pal.faint).Render(ansi.Truncate(text, w, "…"))}
}

// hidden is before then more, on a line of w cells, more marked as standing for
// words searched for that aren't shown.
func (l recordLook) hidden(more string, w int, before ...span) []recordRow {
	room := max(w-lipgloss.Width(more), 1)
	out := []recordRow{{}}
	if len(before) > 0 {
		out, _ = l.cut(room, before...)
	}
	out[0].text, out[0].marked = out[0].text+l.mark.Render(ansi.Truncate(more, w, "…")), true
	return out
}

// passage is the lines around the words searched for past what a record shows,
// its first shown lines, and how many are left out before and after them, those
// after followed by rest.
func (m Model) passage(l recordLook, shown int, rest string, body lipgloss.Style, w int) []recordRow {
	var out []recordRow
	leftOut := func(n int, more, rest string) {
		if n > 0 {
			out = append(out, m.aside(fmt.Sprintf("… %d%s %s%s", n, more, plural(n, "line", "lines"), rest), w))
		}
	}
	leftOut(l.past.Line-1-shown, "", "")
	for _, line := range l.body(l.past.Lines, body) {
		out = append(out, l.wrap(w, line)...)
	}
	leftOut(l.past.Of-l.past.Line+1-len(l.past.Lines), " more", rest)
	return out
}

// resultLines is a tool's result, w cells wide: running while there is none;
// otherwise its lines, folded to foldedLines (or the first plus a count) or
// whole; or what it was when too long to keep. The words searched for past what
// it holds come under it where it is whole; else what stands for them is marked.
func (m Model) resultLines(r *model.ToolResult, w int, l recordLook) []recordRow {
	const notShown = ", not shown here"
	body := lipgloss.NewStyle().Foreground(m.pal.subtle)
	if r != nil && r.Error {
		body = lipgloss.NewStyle().Foreground(m.pal.errored)
	}
	past := l.past != nil && !l.past.Input
	var lines []recordRow
	switch {
	case r == nil:
		return []recordRow{m.aside("running…", w)}
	case r.TooLong, r.Lines == 0:
		if past && !l.whole {
			return l.hidden(r.Summary(), w)
		}
		lines = append(lines, m.aside(r.Summary(), w))
	case !l.whole && r.Lines > foldedLines:
		return m.foldedResult(*r, w, l, body, past)
	default:
		for _, line := range l.body(r.Head, body) {
			row, hides := l.cut(w, line)
			if l.whole && hides {
				row = l.wrap(w, line)
			}
			lines = append(lines, row...)
		}
		if past && !l.whole {
			return append(lines, l.hidden("… cut short here", w)...)
		}
		if more := r.Lines - len(r.Head); more > 0 && !past {
			lines = append(lines, m.aside(fmt.Sprintf("… %d more lines%s", more, notShown), w))
		}
	}
	if past {
		lines = append(lines, m.passage(l, len(r.Head), notShown, body, w)...)
	}
	return lines
}

// foldedResult is a longer result folded: its first line, and how many more,
// marked where they hold words searched for.
func (m Model) foldedResult(r model.ToolResult, w int, l recordLook, body lipgloss.Style, past bool) []recordRow {
	head := l.body(r.Head, body)
	first, _ := l.cut(w, head[0])
	more, shows := fmt.Sprintf("… +%d lines", r.Lines-1), ""
	if says := m.keys.says(keys.Expand, "shows them"); l.selected && says != "" {
		shows = " · " + says
	}
	if !past && !slices.ContainsFunc(head[1:], func(line span) bool { return len(line.marks) > 0 }) {
		return append(first, m.aside(more+shows, w))
	}
	row := l.hidden(more, w)
	row[0].text += m.aside(shows, max(w-lipgloss.Width(more), 0)).text
	return append(first, row...)
}

// ── Where the transcript sits ──────────────────────────────────────────

// transcriptArea is the cells tv's records have, under the agent view's tabs
// or a conversation's header, and the line saying it is a copy.
func (m Model) transcriptArea(tv *transcriptView) (w, h int) {
	w, h = m.tabContentSize()
	return w, max(h-len(m.copyLines(*tv, w)), 1)
}

func (m Model) height(tv *transcriptView, i, w int) int { return len(m.recordView(*tv, i, w)) }

// placeTranscript keeps tv's selected record on screen: the last at the
// bottom while following; whole where it fits, else covering the screen; with
// no blank rows above the first record, nor below the last while earlier
// records could fill them.
func (m *Model) placeTranscript(tv *transcriptView) {
	w, h := m.transcriptArea(tv)
	n := len(tv.records)
	if n == 0 || h <= 0 {
		tv.sel, tv.off = 0, 0
		return
	}
	if tv.following {
		tv.sel = n - 1
		tv.unseen = 0
	}
	tv.sel = max(min(tv.sel, n-1), 0)
	if tv.records[tv.sel].ID != tv.find.at {
		tv.find.at = "" // left: it folds again
	}
	hs := m.height(tv, tv.sel, w)
	if tv.following {
		tv.off = h - hs
	}
	if hs <= h {
		tv.off = max(min(tv.off, h-hs), 0)
	} else {
		tv.off = max(min(tv.off, 0), h-hs)
	}
	above := m.rowsAround(tv, tv.sel-1, -1, w, tv.off+h)
	tv.off = min(tv.off, above)
	if gap := h - (tv.off + hs) - m.rowsAround(tv, tv.sel+1, 1, w, h); gap > 0 {
		tv.off = min(tv.off+gap, above)
	}
}

// rowsAround is the rows the records from i on, stepping by step, take,
// counting no further than limit.
func (m Model) rowsAround(tv *transcriptView, i, step, w, limit int) int {
	rows := 0
	for ; i >= 0 && i < len(tv.records) && rows < limit; i += step {
		rows += m.height(tv, i, w)
	}
	return rows
}

// scrollTranscript scrolls a line in direction d (1 down, -1 up): within the
// selected record while it runs off screen that way, else to the next record,
// placed as placeTranscript does. Reaching the last record's end follows;
// moving up stops following.
func (m *Model) scrollTranscript(tv *transcriptView, d int) {
	w, h := m.transcriptArea(tv)
	n := len(tv.records)
	if n == 0 {
		return
	}
	if d < 0 {
		tv.following = false
	}
	hs := m.height(tv, tv.sel, w)
	switch next := tv.sel + d; {
	case d > 0 && tv.off+hs > h:
		tv.off--
	case d < 0 && tv.off < 0:
		tv.off++
	case next >= 0 && next < n:
		hn := m.height(tv, next, w)
		if d > 0 {
			tv.off += hs
		} else {
			tv.off -= hn
		}
		tv.sel, hs = next, hn
		switch {
		case hs > h && d > 0:
			tv.off = min(tv.off, 0)
		case hs > h:
			tv.off = max(tv.off, h-hs)
		}
	}
	if d > 0 && tv.sel == n-1 && tv.off+hs <= h {
		tv.following = !tv.more
	}
	m.placeTranscript(tv)
}

// pageTranscript pages in direction d (1 down, -1 up) like vim's ctrl+f and
// ctrl+b: the screen moves by its height less one line, never past the loaded
// records (pageKeeps). It then selects the first record whose start shows
// (down) or the last whose end shows (up), placed as placeTranscript does
// (landing). When the screen already shows that end, it selects the last
// record (following) or the first. Moving up stops following.
func (m *Model) pageTranscript(tv *transcriptView, d int) {
	w, h := m.transcriptArea(tv)
	n := len(tv.records)
	if n == 0 || h <= 0 {
		return
	}
	if d < 0 {
		tv.following = false
	}
	lo, hi := 0, 2*h
	if d < 0 {
		lo, hi = -h, h
	}
	l := m.layOut(tv, w, lo, hi)
	last := len(l.tops) - 1
	switch {
	case d > 0 && l.first+last == n-1 && l.end(last) <= h:
		tv.sel, tv.following = n-1, !tv.more
	case d < 0 && l.first == 0 && l.tops[0] >= 0:
		tv.sel, tv.off = 0, 0
	default:
		keep, top := l.pageKeeps(h, d)
		k := l.landing(keep, top, h, d)
		tv.sel, tv.off = l.first+k, l.tops[k]-l.placed(k, top, h)
		if d > 0 && tv.sel == n-1 && tv.off+len(l.lines[k]) <= h {
			tv.following = !tv.more
		}
	}
	m.placeTranscript(tv)
}

// laidOut is records laid out around the screen, its top row 0: record
// first+k begins at row tops[k] and shows lines[k]; n records in all.
type laidOut struct {
	first, n int
	tops     []int
	lines    [][]string
}

// layOut lays out tv's records w cells wide around the selected one, from
// screen row lo to at least row hi, as far as records go.
func (m Model) layOut(tv *transcriptView, w, lo, hi int) laidOut {
	l := laidOut{first: tv.sel, n: len(tv.records)}
	for i, top := tv.sel-1, tv.off; i >= 0 && top > lo; i-- {
		v := m.recordView(*tv, i, w)
		top -= len(v)
		l.first, l.tops, l.lines = i, append(l.tops, top), append(l.lines, v)
	}
	slices.Reverse(l.tops)
	slices.Reverse(l.lines)
	for i, top := tv.sel, tv.off; i < l.n && (i == tv.sel || top < hi); i++ {
		v := m.recordView(*tv, i, w)
		l.tops, l.lines = append(l.tops, top), append(l.lines, v)
		top += len(v)
	}
	return l
}

// end is the row after record k's last.
func (l laidOut) end(k int) int { return l.tops[k] + len(l.lines[k]) }

// pageKeeps is the screen row (of h) that a page in direction d keeps in
// view, and the new top row: the last row going down, the first going up; or
// a row further in when that one is blank (usually a record's leading blank
// row), so the next screen keeps a line to go by. The top stays within the
// records and moves at least one row.
func (l laidOut) pageKeeps(h, d int) (keep, top int) {
	if d > 0 {
		keep = max(h-1, 1)
		for keep > 1 && l.blank(keep) {
			keep--
		}
		top = keep
		if last := len(l.tops) - 1; l.first+last == l.n-1 {
			top = min(top, l.end(last)-h)
		}
		return keep, top
	}
	for keep < h-2 && l.blank(keep) {
		keep++
	}
	top = min(keep-h+1, -1)
	if l.first == 0 {
		top = max(top, l.tops[0])
	}
	return keep, top
}

// blank reports whether screen row r shows no words: a record's leading blank
// row, a blank line of its own (ignoring the bar), or no record at all.
func (l laidOut) blank(r int) bool {
	for k, top := range l.tops {
		if r >= top && r < l.end(k) {
			return strings.Trim(ansi.Strip(l.lines[k][r-top]), " ▌") == ""
		}
	}
	return true
}

// landing is the record (index k into those laid out) a page in direction d
// to top, keeping row keep, selects; placing it (placed) can move the screen
// past top. Going down: the first record starting at or below top (or the
// one spanning the screen) if placing it keeps the kept row on screen; else
// the record before it if that one is taller than the screen; else still the
// first if placing it skips no unseen line; else the one before, which moves
// the screen less. Going up mirrors this.
func (l laidOut) landing(keep, top, h, d int) int {
	tall := func(k int) bool { return len(l.lines[k]) > h }
	last := len(l.tops) - 1
	if d > 0 {
		k := slices.IndexFunc(l.tops, func(t int) bool { return t >= top })
		switch {
		case k < 0:
			return last
		case l.placed(k, top, h) <= keep:
			return k
		case k > 0 && tall(k-1) && l.placed(k-1, top, h) > 0:
			return k - 1
		case l.placed(k, top, h) <= h:
			return k
		}
		return max(k-1, 0)
	}
	k := -1
	for j := range l.tops {
		if l.end(j) <= top+h {
			k = j
		}
	}
	switch {
	case k < 0:
		return 0
	case l.placed(k, top, h)+h > keep:
		return k
	case k < last && tall(k+1) && l.placed(k+1, top, h) < 0:
		return k + 1
	case l.placed(k, top, h) >= -h:
		return k
	}
	return min(k+1, last)
}

// placed is the screen's top row when record k is selected with top wanted,
// as placeTranscript places it: whole where it fits, else covering the
// screen.
func (l laidOut) placed(k, top, h int) int {
	a, b := l.tops[k], l.end(k)-h
	return max(min(top, max(a, b)), min(a, b))
}

// transcriptTo selects record i with its start at the top; selecting the
// last follows, where none comes after it.
func (m *Model) transcriptTo(tv *transcriptView, i int) {
	tv.sel, tv.off = i, 0
	tv.following = i >= len(tv.records)-1 && !tv.more
	m.placeTranscript(tv)
}

// followHint says on the tabs' line whether the transcript follows, and if
// not, how to follow again and how much arrived meanwhile.
func (m Model) followHint(tv transcriptView) string {
	switch {
	case !tv.loaded || tv.missing:
		return ""
	case tv.err != "":
		return lipgloss.NewStyle().Foreground(m.pal.stuck).Render(ansi.Truncate("⚠ can't follow: "+tv.err, 60, "…"))
	case tv.indexed:
		return ""
	}
	if tv.following {
		return lipgloss.NewStyle().Foreground(m.pal.running).Render("● following")
	}
	text := "paused"
	if tv.unseen > 0 {
		text += fmt.Sprintf(" · %d new", tv.unseen)
	}
	if says := m.keys.says(keys.Follow, "follows"); says != "" {
		text += " · " + says
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(text)
}
