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
	if why := m.unreadWhy(a, "its transcript"); why != "" {
		return wrapped(faint, why, w)
	}
	switch {
	case !tv.loaded && tv.err != "":
		return []string{faint.Render(ansi.Truncate("can't read the transcript: "+tv.err, w, "…"))}
	case !tv.loaded:
		return []string{faint.Render("reading the transcript…")}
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

// copyLines says over tv that it is attn's copy, Claude having deleted the
// transcript, and that resume's key goes on from it where that is so: of the
// current conversation of an agent attn can bring back.
func (m Model) copyLines(tv transcriptView, w int) []string {
	if tv.keptAt.IsZero() {
		return nil
	}
	resumes := ""
	if a, ok := m.openAgentNow(); ok && !live(a) && slices.Contains(a.Actions, model.ActionResume) && (tv.session == "" || tv.session == a.SessionID) {
		resumes = m.keys.says(model.ActionResume, "resumes from it")
	}
	words := model.Transcript{KeptAt: tv.keptAt, DeletedAt: tv.deletedAt}.CopyWords(m.now.Local(), resumes)
	return wrapped(lipgloss.NewStyle().Foreground(m.pal.subtle), words, w)
}

// recordView is record i of tv, w cells wide: a blank row (except before
// command output or an interruption, which attach to the record before, as a
// result does), then its lines after the gutter and, when shown, its time.
func (m Model) recordView(tv transcriptView, i, w int) []string {
	r := tv.records[i]
	stamp := 0
	if m.timestamps {
		stamp = stampWidth
	}
	lines := m.recordLines(r, max(w-gutter-stamp, 1), tv.expanded[r.ID], i == tv.sel)
	out := make([]string, 0, len(lines)+1)
	if r.Notice != model.NoticeOutput && r.Notice != model.NoticeInterrupted && r.Kind != model.RecordOutput {
		out = append(out, "")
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
		out = append(out, lead+l)
	}
	return out
}

// recordLines is a record's lines, w cells wide, plus a closing line when the
// daemon truncated its text (past a few thousand characters, to bound what a
// page and the board hold).
func (m Model) recordLines(r model.Record, w int, expanded, selected bool) []string {
	lines := m.recordBody(r, w, expanded, selected)
	if r.Cut && r.Kind != model.RecordTool {
		more := lipgloss.NewStyle().Foreground(m.pal.faint).Render("… cut short here; the rest is in the session")
		lines = append(lines, ansi.Truncate(resultIndent+more, w, "…"))
	}
	return lines
}

func (m Model) recordBody(r model.Record, w int, expanded, selected bool) []string {
	style := func(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }
	switch r.Kind {
	case model.RecordPrompt:
		return m.bubble(r.Text, w)
	case model.RecordText:
		return lead("⏺ ", style(m.pal.text).Render("⏺ "), r.Text, style(m.pal.text), w)
	case model.RecordTool:
		return m.toolLines(*r.Tool, w, expanded, selected)
	case model.RecordOutput:
		return lead("", "", r.Text, style(m.pal.text), w)
	case model.RecordNotice:
	}
	switch r.Notice {
	case model.NoticeError:
		return lead("⏺ ", style(m.pal.errored).Render("⏺ "), r.Text, style(m.pal.errored), w)
	case model.NoticeInterrupted:
		return lead(resultIndent, style(m.pal.faint).Render(resultIndent), r.Text, style(m.pal.errored), w)
	case model.NoticeOutput:
		return lead(resultIndent, style(m.pal.faint).Render(resultIndent), r.Text, style(m.pal.subtle), w)
	case model.NoticeCompacted, model.NoticeTask:
		return lead("✻ ", style(m.pal.subtle).Render("✻ "), r.Text, style(m.pal.subtle), w)
	case model.NoticeInfo:
	}
	return lead("※ ", style(m.pal.faint).Render("※ "), r.Text, style(m.pal.faint), w)
}

// lead is text wrapped to w cells after prefix, the first line drawn as
// styled and the rest indented to match, in style.
func lead(prefix, styled, text string, style lipgloss.Style, w int) []string {
	pw := lipgloss.Width(prefix)
	wrapped := strings.Split(ansi.Wrap(text, max(w-pw, 1), ""), "\n")
	out := make([]string, len(wrapped))
	for i, l := range wrapped {
		p := strings.Repeat(" ", pw)
		if i == 0 {
			p = styled
		}
		out[i] = p + style.Render(ansi.Truncate(l, max(w-pw, 1), "…"))
	}
	return out
}

// bubble is one of your prompts: its lines on raised gray, as wide as the
// longest, after an accent ›.
func (m Model) bubble(text string, w int) []string {
	const pad = 4 // " › " before, " " after
	inner := max(w-pad, 1)
	lines := strings.Split(ansi.Wrap(text, inner, ""), "\n")
	width := 0
	for _, l := range lines {
		width = max(width, lipgloss.Width(l))
	}
	width = min(width, inner)
	strong := lipgloss.NewStyle().Foreground(m.pal.strong)
	out := make([]string, len(lines))
	for i, l := range lines {
		mark := "   "
		if i == 0 {
			mark = " " + lipgloss.NewStyle().Foreground(m.pal.accent).Render("›") + " "
		}
		out[i] = withBg(mark+strong.Render(fit(ansi.Truncate(l, width, "…"), width))+" ", width+pad, m.pal.raised)
	}
	return out
}

// toolLines is a tool call, Name(input) after a ⏺ colored by its outcome
// (running while it has no result), then its result, folded or whole.
func (m Model) toolLines(t model.ToolCall, w int, expanded, selected bool) []string {
	glyph := m.pal.running
	switch {
	case t.Result == nil:
		glyph = m.pal.faint
	case t.Result.Error:
		glyph = m.pal.errored
	}
	call := lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true).Render(t.Name)
	if t.Input != "" {
		call += lipgloss.NewStyle().Foreground(m.pal.subtle).Render("(" + t.Input + ")")
	}
	return slices.Concat([]string{lipgloss.NewStyle().Foreground(glyph).Render("⏺ ") + ansi.Truncate(call, max(w-2, 1), "…")},
		m.resultLines(t.Result, w, expanded, selected))
}

// resultLines is a tool's result under its call: running while there is none;
// otherwise its lines, folded to foldedLines (or the first plus a count) or
// whole when expanded; or what it was when too long to keep.
func (m Model) resultLines(r *model.ToolResult, w int, expanded, selected bool) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	body := lipgloss.NewStyle().Foreground(m.pal.subtle)
	if r != nil && r.Error {
		body = lipgloss.NewStyle().Foreground(m.pal.errored)
	}
	room := max(w-len(resultIndent), 1)
	line := func(i int, s string) string {
		indent := strings.Repeat(" ", len(resultIndent))
		if i == 0 {
			indent = faint.Render(resultIndent)
		}
		return indent + s
	}
	var lines []string
	switch {
	case r == nil:
		return []string{line(0, faint.Render("running…"))}
	case r.TooLong, r.Lines == 0:
		return []string{line(0, faint.Render(r.Summary()))}
	case expanded || r.Lines <= foldedLines:
		for _, l := range r.Head {
			lines = append(lines, body.Render(ansi.Truncate(l, room, "…")))
		}
		if more := r.Lines - len(r.Head); more > 0 {
			lines = append(lines, faint.Render(fmt.Sprintf("… %d more lines, not shown here", more)))
		}
	default:
		more := fmt.Sprintf("… +%d lines", r.Lines-1)
		if says := m.keys.says(keys.Expand, "shows them"); selected && says != "" {
			more += " · " + says
		}
		lines = append(lines, body.Render(ansi.Truncate(r.Head[0], room, "…")), faint.Render(ansi.Truncate(more, room, "…")))
	}
	for i := range lines {
		lines[i] = line(i, lines[i])
	}
	return lines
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
		tv.following = true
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
		tv.sel, tv.following = n-1, true
	case d < 0 && l.first == 0 && l.tops[0] >= 0:
		tv.sel, tv.off = 0, 0
	default:
		keep, top := l.pageKeeps(h, d)
		k := l.landing(keep, top, h, d)
		tv.sel, tv.off = l.first+k, l.tops[k]-l.placed(k, top, h)
		if d > 0 && tv.sel == n-1 && tv.off+len(l.lines[k]) <= h {
			tv.following = true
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
// last follows.
func (m *Model) transcriptTo(tv *transcriptView, i int) {
	tv.sel, tv.off = i, 0
	tv.following = i >= len(tv.records)-1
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
