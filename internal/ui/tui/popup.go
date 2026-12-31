package tui

// The popup kit (docs/ui.md, Popups): every popup is a pop, said in the kit's
// parts and drawn in one frame. A popup's size comes from the screen and from
// what it asks, never from what is typed or selected: a note that comes and
// goes, or wraps, has its rows kept for it (kit.tallest).

import (
	"image/color"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
)

const (
	popSmall = 60 // questions
	popMid   = 76 // forms and lists
	// popEdges is a popup's cells beside its text: its edges, and two cells
	// inside each.
	popEdges = 6
	// popMoat is the cells kept clear of the screen on each side of a popup, but on a
	// narrow one.
	popMoat = 2
)

// popKey is what a popup's first key does; off while it can't yet.
type popKey struct {
	cap, label string
	off        bool
}

// pop is a popup: its title, the one line something is searched for on, its
// body, the note under it, and its keys.
type pop struct {
	width int // at most
	// danger is for what attn can't put back, and draws it in red.
	danger               bool
	title, subject, meta string
	query                string
	body                 []string
	// note is about the field in use, or what is wrong; noteRows is the rows
	// kept for it, and it is cut to them.
	note     []string
	noteRows int
	primary  popKey
	keys     []string // the other keys, in pairs, the first to stay last
	leave    string   // what esc does, "" where it does nothing
}

// popSpacing is how many of a popup's blank lines and rules a short screen
// leaves it.
type popSpacing int

const (
	popRoomy popSpacing = iota // everything
	popClose                   // no blank lines inside the edges
	popTight                   // none between its parts either
	popBare                    // nor the rule over its keys
)

// chrome is p's lines besides its body.
func (p pop) chrome(s popSpacing) int {
	n := 3 // the edges, and the keys
	if s < popClose {
		n += 2
	}
	gap := 1
	if s >= popTight {
		gap = 0
	}
	if p.query != "" {
		n += 1 + gap
	}
	if p.noteRows > 0 {
		n += p.noteRows + gap
	}
	if s < popBare {
		n++
	}
	return n
}

// popFit is how p is spaced around a body of want lines on this screen, and how
// many of them fit.
func (m Model) popFit(p pop, want int) (popSpacing, int) {
	for s := range popBare {
		if p.chrome(s)+want <= m.h {
			return s, want
		}
	}
	return popBare, max(min(m.h-p.chrome(popBare), want), 1)
}

// squeezed is p as this screen has room for it: on one too short, without its
// body's blank lines, then the rows its note doesn't fill, then the note, and
// at last its body cut around the row in use, which whole denies.
func (m Model) squeezed(p pop) (_ pop, _ popSpacing, whole bool) {
	fits := func() bool { _, room := m.popFit(p, len(p.body)); return room >= len(p.body) }
	if !fits() {
		p.body = slices.DeleteFunc(slices.Clone(p.body), func(l string) bool { return strings.TrimSpace(ansi.Strip(l)) == "" })
	}
	if !fits() {
		p.noteRows = min(p.noteRows, len(p.note))
	}
	for !fits() && p.noteRows > 0 {
		p.noteRows--
	}
	spacing, room := m.popFit(p, len(p.body))
	whole = room >= len(p.body) && p.noteRows >= len(p.note)
	if n := len(p.body); room < n {
		// Around the row in use, which starts with the gutter's ›.
		use := slices.IndexFunc(p.body, func(l string) bool { return strings.HasPrefix(ansi.Strip(l), "› ") })
		start := max(use-room+1, 0)
		p.body = p.body[start : start+room]
	}
	return p, spacing, whole
}

// moat is the cells kept clear on each side of a popup: none on a narrow screen,
// which a popup takes the whole width of.
func (m Model) moat() int {
	if m.narrow() {
		return 0
	}
	return popMoat
}

func (m Model) popWidth(width int) int { return max(min(width, m.w-2*m.moat()), popEdges+1) }

// popup draws p.
func (m Model) popup(p pop) string {
	w := m.popWidth(p.width)
	in := w - popEdges
	p, spacing, _ := m.squeezed(p)
	var gap []string
	if spacing < popTight {
		gap = []string{""}
	}
	var lines []string
	if spacing < popClose {
		lines = append(lines, "")
	}
	if p.query != "" {
		lines = append(append(lines, p.query), gap...)
	}
	lines = append(lines, p.body...)
	if p.noteRows > 0 {
		lines = append(append(lines, gap...), p.noteLines(in)...)
	}
	if spacing < popClose {
		lines = append(lines, "")
	}

	edge := fg(m.popTone(p))
	row := func(s string) string {
		return withBg(edge.Render("│")+"  "+fit(s, in)+"  "+edge.Render("│"), w, m.pal.raised)
	}
	out := make([]string, 0, len(lines)+4)
	out = append(out, m.popTop(p, w))
	for _, l := range lines {
		out = append(out, row(l))
	}
	if spacing < popBare {
		out = append(out, withBg(edge.Render("├"+strings.Repeat("─", w-2)+"┤"), w, m.pal.raised))
	}
	return strings.Join(append(out, row(m.popKeys(p, in)),
		withBg(edge.Render("╰"+strings.Repeat("─", w-2)+"╯"), w, m.pal.raised)), "\n")
}

// noteLines is p's note in exactly its rows, w cells wide, … at its end where
// it is cut.
func (p pop) noteLines(w int) []string {
	out := make([]string, p.noteRows)
	copy(out, p.note)
	if len(p.note) > p.noteRows {
		last := &out[p.noteRows-1]
		*last = ansi.Truncate(*last, w-2, "") + " …"
	}
	return out
}

func (m Model) popTone(p pop) color.Color {
	if p.danger {
		return m.pal.errored
	}
	return m.pal.accent
}

// popTop is p's top edge, with its title and subject in it, and meta at its
// right.
func (m Model) popTop(p pop, w int) string {
	edge := fg(m.popTone(p))
	meta := ""
	if p.meta != "" {
		meta = " " + fg(m.pal.subtle).Render(ansi.Truncate(p.meta, w/2, "…")) + " "
	}
	title := fg(m.popTone(p)).Bold(true).Render(p.title)
	if p.subject != "" {
		title += "  " + fg(m.pal.text).Render(p.subject)
	}
	room := w - 4 // the corners, and an edge's cell beside each
	title = " " + ansi.Truncate(title, max(room-2-lipgloss.Width(meta), 1), "…") + " "
	fill := max(room-lipgloss.Width(title)-lipgloss.Width(meta), 0)
	return withBg(edge.Render("╭─")+title+edge.Render(strings.Repeat("─", fill))+meta+edge.Render("─╮"), w, m.pal.raised)
}

// popKeys is p's keys in w cells: what the first one does, the rest after it,
// as many as fit, and the way out always at the right.
func (m Model) popKeys(p pop, w int) string {
	esc := ""
	if p.leave != "" {
		esc = m.pal.keyHint(keys.Esc, p.leave)
	}
	left := ""
	if p.primary.cap != "" {
		pill, words := m.pal.pill(p.primary.cap, m.popTone(p)), fg(m.pal.strong).Bold(true)
		if p.primary.off {
			pill, words = fg(m.pal.faint).Background(m.pal.keyBg).Padding(0, 1).Render(p.primary.cap), fg(m.pal.faint)
		}
		left = pill + " " + words.Render(p.primary.label)
	}
	for i := 0; i+1 < len(p.keys); i += 2 {
		next := m.pal.keyHint(p.keys[i], p.keys[i+1])
		if left != "" {
			next = left + "   " + next
		}
		if lipgloss.Width(next)+2+lipgloss.Width(esc) > w {
			break
		}
		left = next
	}
	if esc == "" {
		return left
	}
	return spread(left, esc, w)
}

// popTopRow is the row a popup h lines tall begins on: the same for all that
// leave as much room under them.
func (m Model) popTopRow(h int) int { return max(min(m.h/6, (m.h-h)/2), 0) }

// ── The parts ───────────────────────────────────────────────────────────

// kit draws a popup's parts, w cells wide, its fields' labels in label cells.
type kit struct {
	m        Model
	w, label int
}

func (m Model) kit(width, label int) kit {
	return kit{m: m, w: m.popWidth(width) - popEdges, label: label}
}

func fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

func (k kit) text(s string) string   { return fg(k.m.pal.text).Render(s) }
func (k kit) subtle(s string) string { return fg(k.m.pal.subtle).Render(s) }
func (k kit) faint(s string) string  { return fg(k.m.pal.faint).Render(s) }
func (k kit) strong(s string) string { return fg(k.m.pal.strong).Bold(true).Render(s) }
func (k kit) accent(s string) string { return fg(k.m.pal.accent).Bold(true).Render(s) }

// well is the surface what you type sits in, sunk under the popup's.
func (p palette) well() color.Color {
	switch {
	case isLight(p.raised):
		return mix(p.raised, black, 0.07)
	case p.canvas != nil:
		return p.canvas
	}
	return mix(p.raised, black, 0.45)
}

func (k kit) well(s string) string { return withBg(s, k.w, k.m.pal.well()) }

// gutter starts a row: › where the keys act.
func (k kit) gutter(on bool) string {
	if on {
		return k.accent("› ")
	}
	return "  "
}

func (k kit) name(label string, on bool) string {
	label = fit(label, k.label)
	if on {
		return k.gutter(true) + k.accent(label)
	}
	return k.gutter(false) + k.subtle(label)
}

// room is the cells right of a field's label.
func (k kit) room() int { return max(k.w-2-k.label, 1) }

// input is a text field in w cells: while the keys act on it, in a well, on as
// many as most lines around its cursor; else its text, cut, on one. Empty, it
// says hint.
func (k kit) input(f field, hint string, on bool, w, most int) []string {
	if !on {
		if f.empty() {
			return []string{" " + k.faint(ansi.Truncate(hint, w-2, "…"))}
		}
		return []string{" " + k.text(ansi.Truncate(f.value(), w-2, "…"))}
	}
	st := k.m.pal.fieldStyle(k.m.pal.strong)
	well := func(s string) string { return withBg(" "+s, w, k.m.pal.well()) }
	switch {
	case f.empty():
		return []string{well(f.line(1, st) + k.subtle(ansi.Truncate(hint, max(w-3, 0), "…")))}
	case most <= 1:
		return []string{well(f.line(max(w-2, 1), st))}
	}
	lines, at := f.lines(max(w-2, 1), st, true)
	start := max(min(at-most+1, len(lines)-most), 0)
	end := min(start+most, len(lines))
	out := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		l := lines[i]
		if i == start && start > 0 || i == end-1 && end < len(lines) {
			l = ansi.Truncate(l, max(w-4, 1), "") + k.subtle(" …")
		}
		out = append(out, well(l))
	}
	return out
}

// field is a labelled input.
func (k kit) field(label string, f field, hint string, on bool, most int) []string {
	lines := k.input(f, hint, on, k.room(), most)
	for i := range lines {
		if i == 0 {
			lines[i] = k.name(label, on) + lines[i]
		} else {
			lines[i] = spaces(2+k.label) + lines[i]
		}
	}
	return lines
}

// choice shows a field's options at once, the chosen one as a pill. Where they
// don't all fit it shows those around it, ‹ and › saying there are more.
func (k kit) choice(label string, options []string, chosen int, on bool) string {
	pill := fg(k.m.pal.strong).Background(k.m.pal.keyBg).Bold(true).Padding(0, 1)
	if on {
		pill = fg(k.m.pal.ink).Background(k.m.pal.accent).Bold(true).Padding(0, 1)
	}
	width := func(i int) int { return lipgloss.Width(options[i]) + 3 } // its padding, and a gap
	const marks = 4                                                    // ‹ and ›, and a space beside each
	total := 0
	for i := range options {
		total += width(i)
	}
	// The page of options the chosen one is on, so that they stay in place as
	// you go through them.
	from, to := 0, len(options)
	if total-1 > k.room() {
		used := 0
		for i := range options {
			if used += width(i); used-1 > k.room()-marks && i > from {
				if i > chosen {
					to = i
					break
				}
				from, used = i, width(i)
			}
		}
	}
	most := k.room() - 2 // its padding
	if from > 0 {
		most -= marks / 2
	}
	if to < len(options) {
		most -= marks / 2
	}
	parts := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		if i == chosen {
			parts = append(parts, pill.Render(ansi.Truncate(options[i], max(most, 1), "…")))
		} else {
			parts = append(parts, fg(k.m.pal.subtle).Padding(0, 1).Render(options[i]))
		}
	}
	line := strings.Join(parts, " ")
	if from > 0 {
		line = k.subtle("‹ ") + line
	}
	if to < len(options) {
		line += k.subtle(" ›")
	}
	return k.name(label, on) + line
}

// box is a checkbox.
func (k kit) box(ticked bool) string {
	if ticked {
		return k.accent("[x]")
	}
	return k.subtle("[ ]")
}

// tick is a field that is on or off, and what it means, cut to its line.
func (k kit) tick(label, words string, ticked, on bool) string {
	words = ansi.Truncate(words, max(k.room()-5, 0), "…")
	if ticked {
		words = k.text(words)
	} else {
		words = k.subtle(words)
	}
	return k.name(label, on) + " " + k.box(ticked) + " " + words
}

// fact is what is so of label, wrapped under itself.
func (k kit) fact(label, value string) []string {
	lines := wrapped(fg(k.m.pal.text), value, max(k.w-k.label, 1))
	for i, l := range lines {
		if i == 0 {
			lines[i] = k.subtle(fit(label, k.label)) + l
		} else {
			lines[i] = spaces(k.label) + l
		}
	}
	return lines
}

func (k kit) para(s string) []string { return wrapped(fg(k.m.pal.text), s, k.w) }

// popRow is a row of a popup's list: its number or key, a mark, its label, more
// of it, and, already drawn, what stands at its right.
type popRow struct {
	cap, mark     string
	label, detail string
	right         string
	dim           bool
}

// row draws r, on the selection's surface where it is selected.
func (k kit) row(r popRow, selected bool) string {
	left := k.gutter(selected)
	if r.cap != "" {
		left += k.m.pal.keyHint(r.cap, "") + " "
	}
	if r.mark != "" {
		left += r.mark + " "
	}
	switch {
	case r.dim:
		left += k.faint(r.label)
	case selected:
		left += k.strong(r.label)
	default:
		left += k.text(r.label)
	}
	if r.detail != "" {
		left += "  " + k.subtle(r.detail)
	}
	line := fit(left, k.w)
	if r.right != "" {
		// The label keeps half the row, whatever stands at its right.
		label := lipgloss.Width(left)
		if r.detail != "" {
			label -= 2 + lipgloss.Width(r.detail)
		}
		most := k.w / 2
		if k.m.narrow() {
			most = k.w - 8 // half of it would cut most of them
		}
		line = spread(left, ansi.Truncate(r.right, max(k.w-min(label, most)-1, 1), "…"), k.w)
	}
	if selected {
		return withBg(line, k.w, k.m.pal.selected)
	}
	return line
}

// saysUnder reports whether what a row says beside its label goes under it: on a narrow
// screen with the rows for it, where beside it only its first letters fit.
func (m Model) saysUnder() bool { return m.narrow() && m.roomy() }

// under is what is said under a row.
func (k kit) under(s string) []string {
	const indent = 6
	lines := wrapped(fg(k.m.pal.subtle), s, max(k.w-indent, 1))
	for i, l := range lines {
		lines[i] = spaces(indent) + l
	}
	return lines
}

// The notes: help with the field in use, what is wrong, what to know first, and
// what attn is doing.
func (k kit) help(s string) []string  { return wrapped(fg(k.m.pal.subtle), s, k.w) }
func (k kit) wrong(s string) []string { return k.marked("✖", s, k.m.pal.errored) }
func (k kit) warn(s string) []string  { return k.marked("!", s, k.m.pal.stuck) }
func (k kit) busy(s string) []string  { return k.marked("◌", s, k.m.pal.waiting) }

func (k kit) marked(mark, s string, c color.Color) []string {
	lines := wrapped(fg(c), s, max(k.w-2, 1))
	for i, l := range lines {
		if i == 0 {
			lines[i] = fg(c).Bold(true).Render(mark) + " " + l
		} else {
			lines[i] = "  " + l
		}
	}
	return lines
}

// tallest is the rows that hold each of notes, and at least least.
func (kit) tallest(least int, notes ...[]string) int {
	for _, n := range notes {
		least = max(least, len(n))
	}
	return least
}

// padded is lines with blank ones after them, up to n.
func padded(lines []string, n int) []string {
	for len(lines) < n {
		lines = append(lines, "")
	}
	return lines
}
