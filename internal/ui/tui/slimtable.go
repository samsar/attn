package tui

import (
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// A slim table (docs/ui.md, Narrow windows) is a table on a narrow screen, where its
// columns would leave each other a few letters: a line a row, its text as wide as
// the screen with what tells rows apart before it and at its right, and under the
// rows a panel with the selected row's other columns, each under its name. It has no
// header. The panel is as tall whatever the row, so the rows stay put as you move; on
// a short screen its columns go in the order they would drop, then it is a line, then
// it goes.

// slimAt is where a slim table has a column.
type slimAt int

const (
	slimInPanel slimAt = iota
	slimLead           // before the row's text
	slimText           // the row's text, and the panel's first lines unless a column names it
	slimEnd            // at the row's right
	slimName           // the panel's first lines
)

const (
	// slimPanelRows is the fewest rows inside a slim table that keep a panel of
	// several lines, and slimLineRows those that keep one of a line.
	slimPanelRows, slimLineRows = 14, 6
	// slimHeadLines is the most lines of the panel's first column, unless it says.
	slimHeadLines = 2
	// minSlimText is the fewest cells a row's text keeps beside what is at its right.
	minSlimText = 10
	// maxSlimLabel is the widest a column's name gets in the panel.
	maxSlimLabel = 13
)

// unbroken is words no line of the panel breaks within, and asWritten a line with them
// as they were: with spaces and hyphens lines don't break at, and back.
var (
	unbroken  = strings.NewReplacer(" ", "\u00a0", "-", "\u2011")
	asWritten = strings.NewReplacer("\u00a0", " ", "\u2011", "-")
)

// slimPanel is the panel of a slim table: the lines its first column has at most
// (none on one line), the columns under it and how many lines each has at most, and
// the lines in all.
type slimPanel struct {
	head  int
	cols  []int
	most  []int
	lines int
}

// slimColumn is the index of the column at at, or -1.
func (t table[R]) slimColumn(at slimAt) int {
	return slices.IndexFunc(t.cols, func(c column[R]) bool { return c.slim == at })
}

// slimHead is the index of the column on the panel's first lines.
func (t table[R]) slimHead() int {
	if i := t.slimColumn(slimName); i >= 0 {
		return i
	}
	return t.slimColumn(slimText)
}

// inner is the rows a table h rows tall has inside its box, less its foot and the
// blank row over it.
func (t table[R]) inner(h int) int {
	if !t.bare {
		h -= 2
	}
	if len(t.foot) > 0 {
		h -= len(t.foot) + 1
	}
	return h
}

// panel is t's panel in h rows: text first, as the columns that may take lines are,
// then the rest as the table has them.
func (t table[R]) panel(h int) slimPanel {
	rows := t.inner(h)
	if len(t.rows) == 0 || rows < slimLineRows {
		return slimPanel{}
	}
	head := t.slimHead()
	var p slimPanel
	add := func(texts bool) {
		for i, c := range t.cols {
			// What a row has in brief, or only the start of, is here in full.
			if i != head && (c.slim == slimInPanel || c.brief != nil || c.slim == slimText) && (c.most > 1) == texts {
				p.cols, p.most = append(p.cols, i), append(p.most, max(c.most, 1))
			}
		}
	}
	add(true)
	add(false)
	if rows < slimPanelRows {
		if len(p.cols) == 0 {
			return slimPanel{}
		}
		only := p.cols[0]
		if t.cols[only].most <= 1 {
			// What the row has in brief says less than what it lacks.
			for _, i := range p.cols {
				if t.cols[i].slim == slimInPanel {
					only = i
					break
				}
			}
		}
		return slimPanel{cols: []int{only}, most: []int{1}, lines: 1}
	}
	p.head = t.cols[head].most
	if p.head == 0 {
		p.head = slimHeadLines
	}
	total := func() int {
		n := p.head
		for _, m := range p.most {
			n += m
		}
		return n
	}
	for budget := rows * 2 / 5; total() > budget; {
		last := -1
		for i, c := range p.cols {
			if d := t.cols[c].drop; d > 0 && (last < 0 || d < t.cols[p.cols[last]].drop) {
				last = i
			}
		}
		if last < 0 {
			break
		}
		p.cols, p.most = slices.Delete(p.cols, last, last+1), slices.Delete(p.most, last, last+1)
	}
	p.lines = min(total(), rows-slimLineRows)
	return p
}

// slimRoom is the rows a slim table h rows tall shows.
func (t table[R]) slimRoom(h int) int {
	rows := t.inner(h)
	if p := t.panel(h); p.lines > 0 {
		rows -= p.lines + 1 // the rule over it
	}
	return max(rows, 1)
}

// drawSlim is t drawn slim, w×h.
func (t table[R]) drawSlim(s tableState, w, h int) string {
	inner := w
	if !t.bare {
		inner = w - 2
	}
	st := t.pal.styles()
	shown := t.shown(s)
	sel := t.at(s, shown)
	room, panel := t.slimRoom(h), t.panel(h)
	if len(shown) == 0 {
		panel = slimPanel{}
	}
	start, end := rowStack.window(len(shown), room, max(sel, 0), s.start)
	center := func(text string) string {
		return lipgloss.PlaceHorizontal(inner, lipgloss.Center, st.faint.Render(text))
	}
	var lines []string
	if len(shown) == 0 {
		for _, l := range wrapped(st.faint, t.empty, max(inner-2, 1)) {
			lines = append(lines, " "+l)
		}
	}
	if start > 0 {
		lines = append(lines, center(moreAbove(start)))
	}
	leadW := 0
	lead := t.slimColumn(slimLead)
	if lead >= 0 {
		for _, r := range t.rows {
			leadW = max(leadW, lipgloss.Width(t.cols[lead].inBrief(r)))
		}
	}
	for i := start; i < end; i++ {
		l := t.slimRow(t.rows[shown[i]], leadW, inner-3, i == sel)
		if i == sel {
			l = st.accent.Render("▌") + withBgSeq(" "+l+" ", inner-1, t.pal.bgSeq(t.pal.selected))
		} else {
			l = "  " + l + " "
		}
		lines = append(lines, l)
	}
	if end < len(shown) {
		lines = append(lines, center(moreBelow(len(shown)-end)))
	}
	if panel.lines > 0 {
		lines = padded(lines, room) // the panel is at the foot
	}
	if len(t.foot) > 0 {
		lines = append(lines, "")
		for _, f := range t.foot {
			lines = append(lines, " "+cut(f, inner-2))
		}
	}
	rule := -1
	if panel.lines > 0 {
		rule = len(lines)
		lines = append(lines, st.outline.Render(strings.Repeat("─", inner)))
		for _, l := range t.slimPanelLines(t.rows[shown[max(sel, 0)]], panel, inner-2) {
			lines = append(lines, " "+l)
		}
	}
	if t.bare {
		for i := range lines {
			lines[i] = fit(lines[i], w)
		}
		return strings.Join(lines[:min(len(lines), max(h, 0))], "\n")
	}
	count := st.subtle.Render(t.count(s, len(shown)))
	if c, sorted := t.sortColumn(s); sorted {
		count += st.subtle.Render(" · by "+strings.ToLower(c.header)+" ") + st.accent.Render(arrow(s.desc))
	}
	return t.pal.ruled(t.pal.box(t.title, count, lines, w, h), rule, inner)
}

// ruled is box with a rule from edge to edge in place of the line rule in it, inner
// cells between the edges; none for -1.
func (p palette) ruled(box string, rule, inner int) string {
	lines := strings.Split(box, "\n")
	if at := rule + 1; rule >= 0 && at < len(lines)-1 {
		lines[at] = p.styles().outline.Render("├" + strings.Repeat("─", inner) + "┤")
	}
	return strings.Join(lines, "\n")
}

// slimRow is r on one line, w cells wide, its lead leadW of them.
func (t table[R]) slimRow(r R, leadW, w int, selected bool) string {
	st := t.pal.styles()
	left, right := "", ""
	if i := t.slimColumn(slimLead); i >= 0 {
		left = fitRight(t.cols[i].inBrief(r), leadW) + " "
	}
	if i := t.slimColumn(slimEnd); i >= 0 {
		right = cut(t.cols[i].inBrief(r), max(w/2, w-leadW-2-minSlimText))
	}
	room := w - lipgloss.Width(left)
	if right != "" {
		room -= lipgloss.Width(right) + 1
	}
	c := t.cols[t.slimColumn(slimText)]
	text := c.cell(r)
	if lipgloss.Width(text) > room {
		if c.within != nil {
			text = c.within(r, room)
		}
		text = cut(text, room)
	}
	switch {
	case selected:
		text = st.strongBold.Render(ansi.Strip(text))
	case t.dim != nil && t.dim(r):
		text = st.faint.Render(ansi.Strip(text))
	}
	return spread(left+text, right, w)
}

// slimPanelLines is p for r, w cells wide.
func (t table[R]) slimPanelLines(r R, p slimPanel, w int) []string {
	st := t.pal.styles()
	var lines []string
	if p.head > 0 {
		head := strings.TrimSpace(ansi.Strip(t.cols[t.slimHead()].cell(r)))
		lines = append(lines, padded(cutLines(wrapped(st.strongBold, head, w), w, p.head, st.strongBold.Render("…")), min(p.head, slimHeadLines))...)
	}
	labelW := 0
	for _, i := range p.cols {
		labelW = max(labelW, min(lipgloss.Width(t.cols[i].header)+2, maxSlimLabel))
	}
	for k, i := range p.cols {
		c, room := t.cols[i], max(w-labelW, 1)
		value := c.cell(r)
		if c.within != nil && lipgloss.Width(value) > room*p.most[k] {
			value = c.within(r, room*p.most[k])
		}
		if strings.TrimSpace(ansi.Strip(value)) == "" {
			value = st.faint.Render("–")
		}
		label := st.subtle.Render(fit(strings.ToLower(c.header), labelW))
		for _, l := range cutLines(strings.Split(lipgloss.Wrap(value, room, ""), "\n"), room, p.most[k], st.faint.Render("…")) {
			lines = append(lines, label+asWritten.Replace(l))
			label = spaces(labelW)
		}
	}
	return lines[:min(len(lines), p.lines)]
}

// inBrief is c's cell for r as a slim row has it.
func (c column[R]) inBrief(r R) string {
	if c.brief != nil {
		return c.brief(r)
	}
	return c.cell(r)
}
