package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// The table component: rows of anything, in columns, inside a box as k9s
// frames its tables (docs/ui.md, Agents), or bare where something else
// frames it already. A table knows nothing of what its rows are. Each column says how wide it is, where its cells sit, whether
// zen keeps it, when it goes on a narrow screen, how a row draws in it and,
// if the rows can be sorted by it, how two compare; the caller gives the
// rows in the table's own order and, for a search, each row's text. What a
// table keeps between draws (its selection, scrolling, search and sort) is
// a tableState; the selection and scrolling are listView's.

// tableGap is the cells between columns.
const tableGap = 3

// widthKind is how a column's width is set.
type widthKind int

const (
	// fixedWidth: n cells.
	fixedWidth widthKind = iota
	// fitWidth: its widest cell or header, at most n cells (any, at 0).
	fitWidth
	// flexWidth: a share of what the other columns leave, at least n cells,
	// at most its widest cell or header.
	flexWidth
)

// width is how wide a column is.
type width struct {
	kind widthKind
	n    int
}

func fixedAt(n int) width      { return width{fixedWidth, n} }
func fitUpTo(most int) width   { return width{fitWidth, most} }
func flexFrom(least int) width { return width{flexWidth, least} }

// column is one column of a table of R.
type column[R any] struct {
	header string
	width  width
	// right aligns its cells right, as numbers are.
	right bool
	// zen keeps it in the zen view.
	zen bool
	// drop is when it goes on a narrow screen: the lowest first; never at 0.
	drop int
	// name is drawn bright and bold in the selected row: it names the row.
	name bool
	// lit keeps its colors in a dimmed row: it says why the row is dimmed.
	lit bool
	// once draws its cell in the first alone of the rows shown one after
	// another in one group (the table's), as they share it.
	once bool
	cell func(R) string
	// within, when set, draws the cell where the column is too narrow for it,
	// for one that shows best cut elsewhere than at its end.
	within func(r R, w int) string
	// by names the column for sorting by it (a caller's name, such as a
	// key binding's); sort orders two rows by it, smallest first, and down
	// sorts it biggest first the first time, as times and amounts are most
	// often wanted. A row unknown in it goes last either way. by and sort
	// are both set for a column the rows can be sorted by.
	by      string
	sort    func(a, b R) int
	down    bool
	unknown func(R) bool
	// slim is where a slim table has it, brief its cell in a row there where that is
	// shorter than its cell, and most the lines it may take in the panel, one at 0.
	slim  slimAt
	brief func(R) string
	most  int
}

// table is a table of R as one draw has it.
type table[R any] struct {
	title string
	cols  []column[R]
	rows  []R
	// key names a row, so the selection follows it as the rows move; text is
	// what a search reads of it; dim draws it faint; group names what it shares
	// with those beside it, for the columns drawn once. Each may be nil.
	key   func(R) string
	text  func(R) string
	dim   func(R) bool
	group func(R) string
	// empty is the line in place of rows when there are none; foot are lines
	// under the rows, after a blank one.
	empty string
	foot  []string
	// counted is the box's count where the caller knows it better than the
	// rows given (a page of many, or rows another search chose), as (12) or
	// (2 of 12); "" counts the rows.
	counted string
	// measured are rows the columns are sized by besides those given, never
	// shown: the whole list while the rows given are a search's that the
	// caller ran, so the columns don't move as you type.
	measured []R
	// bare draws the table without its box, its header on the first line:
	// for a table something else frames already, as an agent view's tabs
	// frame theirs. It has no title or count then.
	bare bool
	// slim draws it for a narrow screen (slimtable.go).
	slim bool
	zen  bool
	pal  palette
}

// tableState is what a table keeps between draws: the row selected and the
// first shown, the selected row's key, which the selection follows, its
// search, and the column it is sorted by (its by; "" for the table's own
// order) and whether that is reversed (desc, the biggest first).
type tableState struct {
	listView
	key    string
	search search
	sorted string
	desc   bool
}

// shown is the indexes of the rows shown, in the order shown: sorted as s
// says, then those the search keeps, whose text holds each of its words,
// whatever the case, as the board's search matches.
func (t table[R]) shown(s tableState) []int {
	words := strings.Fields(strings.ToLower(s.search.words()))
	out := make([]int, 0, len(t.rows))
	for _, i := range t.order(s) {
		if len(words) == 0 || t.text != nil && holdsEach(strings.ToLower(t.text(t.rows[i])), words) {
			out = append(out, i)
		}
	}
	return out
}

// order is the indexes of the rows sorted as s says: by its column, the
// smallest first or, desc, the biggest, rows that compare the same and
// those unknown in it in the table's own order, the unknown last; the
// table's own order where s sorts by nothing or by no column of t's.
func (t table[R]) order(s tableState) []int {
	out := make([]int, len(t.rows))
	for i := range out {
		out[i] = i
	}
	c, ok := t.sortColumn(s)
	if !ok {
		return out
	}
	unknown := func(i int) bool { return c.unknown != nil && c.unknown(t.rows[i]) }
	slices.SortStableFunc(out, func(a, b int) int {
		switch ua, ub := unknown(a), unknown(b); {
		case ua || ub:
			return cmpBool(ua, ub)
		case s.desc:
			return c.sort(t.rows[b], t.rows[a])
		}
		return c.sort(t.rows[a], t.rows[b])
	})
	return out
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// sortColumn is the column s sorts by, if it is one of t's that sorts.
func (t table[R]) sortColumn(s tableState) (column[R], bool) {
	if s.sorted == "" {
		return column[R]{}, false
	}
	i := slices.IndexFunc(t.cols, func(c column[R]) bool { return c.by == s.sorted && c.sort != nil })
	if i < 0 {
		return column[R]{}, false
	}
	return t.cols[i], true
}

// sortBy sorts s's rows by the column named by: the first time its own way
// (smallest first, or biggest where the column says down), again the other
// way; by "" goes back to the table's own order. The selection stays on its
// row. It reports false, changing nothing, for a column t has none of or
// can't sort by.
func (t table[R]) sortBy(s *tableState, by string) bool {
	next := *s
	switch c, ok := t.sortColumn(tableState{sorted: by}); {
	case by == "":
		next.sorted, next.desc = "", false
	case !ok:
		return false
	case by == s.sorted:
		next.desc = !s.desc
	default:
		next.sorted, next.desc = by, c.down
	}
	shown := t.shown(*s)
	i := t.at(*s, shown)
	*s = next
	if i < 0 {
		return true
	}
	t.pick(s, slices.Index(t.shown(*s), shown[i]))
	return true
}

// holdsEach reports whether text holds each of words.
func holdsEach(text string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// at is the selection among shown: its key's row while it is there, else
// the row at its place, clamped; -1 for none shown.
func (t table[R]) at(s tableState, shown []int) int {
	if len(shown) == 0 {
		return -1
	}
	if t.key != nil && s.key != "" {
		if i := slices.IndexFunc(shown, func(r int) bool { return t.key(t.rows[r]) == s.key }); i >= 0 {
			return i
		}
	}
	return max(min(s.row, len(shown)-1), 0)
}

// selected is the row selected, and whether one is.
func (t table[R]) selected(s tableState) (R, bool) {
	shown := t.shown(s)
	if i := t.at(s, shown); i >= 0 {
		return t.rows[shown[i]], true
	}
	var none R
	return none, false
}

// shownRows is the rows the search keeps, in order.
func (t table[R]) shownRows(s tableState) []R {
	shown := t.shown(s)
	out := make([]R, len(shown))
	for i, r := range shown {
		out[i] = t.rows[r]
	}
	return out
}

// pick selects the i-th row shown, keeping its key.
func (t table[R]) pick(s *tableState, i int) {
	shown := t.shown(*s)
	if len(shown) == 0 {
		s.row, s.start, s.key = 0, 0, ""
		return
	}
	s.row = max(min(i, len(shown)-1), 0)
	s.key = ""
	if t.key != nil {
		s.key = t.key(t.rows[shown[s.row]])
	}
}

// move moves the selection as binding name does in a box h rows tall,
// scrolling with it (moved).
func (t table[R]) move(s *tableState, name string, h int) {
	shown := t.shown(*s)
	row, start := moved(name, max(t.at(*s, shown), 0), s.start, len(shown), t.room(h))
	s.start = start
	t.pick(s, row)
}

// over is the lines over the rows: the box's top edge (none bare) and the
// header, which a slim table has none of.
func (t table[R]) over() int {
	n := listHeaderRows
	if t.slim {
		n = 0
	}
	if t.bare {
		return n
	}
	return n + 1
}

// room is the rows a table h rows tall shows: less the lines over them, the
// box's bottom edge, and its foot with the blank row over it; one at least.
func (t table[R]) room(h int) int {
	if t.slim {
		return t.slimRoom(h)
	}
	r := h - t.over()
	if !t.bare {
		r--
	}
	if len(t.foot) > 0 {
		r -= len(t.foot) + 1
	}
	return max(r, 1)
}

// rowAt is the row shown at line y of the table h rows tall (0 its top
// edge, or its header bare), as an index among those shown, if one is
// there.
func (t table[R]) rowAt(s tableState, y, h int) (int, bool) {
	shown := t.shown(s)
	start, end := rowStack.window(len(shown), t.room(h), max(t.at(s, shown), 0), s.start)
	return stackItemAt(rowStack, y-t.over(), start, end)
}

// count is the box's count: how many rows, or how many of them a search
// keeps; the caller's where it gives one.
func (t table[R]) count(s tableState, shown int) string {
	switch {
	case t.counted != "":
		return t.counted
	case s.search.on():
		return fmt.Sprintf("(%d of %d)", shown, len(t.rows))
	}
	return fmt.Sprintf("(%d)", len(t.rows))
}

// moreAbove and moreBelow say how many rows are out of sight.
func moreAbove(n int) string { return fmt.Sprintf("▲ %d more", n) }
func moreBelow(n int) string { return fmt.Sprintf("▼ %d more", n) }

// arrow is the mark after the header of the column the rows are sorted by:
// ↑ the smallest first, ↓ the biggest.
func arrow(desc bool) string {
	if desc {
		return "↓"
	}
	return "↑"
}

// laid is a column kept, at its width, with its place among the table's.
type laid[R any] struct {
	column[R]
	at, w int
}

// layout is the columns that fit w cells, at their widths, given each one's
// pre-rendered cells (cells[c][r]).
func (t table[R]) layout(w int, cells [][]string, by string) []laid[R] {
	widest := make([]int, len(t.cols))
	for c := range t.cols {
		for _, cell := range cells[c] {
			widest[c] = max(widest[c], lipgloss.Width(cell))
		}
	}
	return t.layoutWidths(w, widest, by)
}

// layoutWidths is the columns that fit w cells, at their widths, given each
// column's widest measured cell (widest[c]), the header of the one sorted by
// (by) a cell wider for its arrow: zen's alone in zen.
func (t table[R]) layoutWidths(w int, widest []int, by string) []laid[R] {
	var cols []laid[R]
	var want []int
	for c, col := range t.cols {
		if t.zen && !col.zen {
			continue
		}
		cw := max(widest[c], lipgloss.Width(col.header))
		if by != "" && col.by == by {
			cw = max(cw, lipgloss.Width(col.header)+1)
		}
		least := col.width.n
		switch col.width.kind {
		case fitWidth:
			least = cw
			if col.width.n > 0 {
				least = min(least, col.width.n)
			}
		case flexWidth:
			cw = max(cw, least)
		case fixedWidth:
		}
		cols, want = append(cols, laid[R]{col, c, least}), append(want, cw)
	}
	total := func() int {
		sum := tableGap * max(len(cols)-1, 0)
		for _, c := range cols {
			sum += c.w
		}
		return sum
	}
	for total() > w {
		i := -1
		for j, c := range cols {
			if c.drop > 0 && (i < 0 || c.drop < cols[i].drop) {
				i = j
			}
		}
		if i < 0 {
			break
		}
		cols, want = slices.Delete(cols, i, i+1), slices.Delete(want, i, i+1)
	}
	room := w - total()
	for changed := true; changed && room != 0; {
		changed = false
		for i := range cols {
			switch {
			case cols[i].width.kind != flexWidth:
			case room > 0 && cols[i].w < want[i]:
				cols[i].w, room, changed = cols[i].w+1, room-1, true
			case room < 0 && cols[i].w > 1:
				cols[i].w, room, changed = cols[i].w-1, room+1, true
			}
		}
	}
	return cols
}

// line lays a row's cells (by column index) out in cols, tableGap apart,
// each fit to its width and side; w cells in all, cut at the end if they
// still don't fit.
func line[R any](cols []laid[R], cells []string, w int) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if c.right {
			parts[i] = fitRight(cells[i], c.w)
		} else {
			parts[i] = fit(cells[i], c.w)
		}
	}
	return fit(strings.Join(parts, spaces(tableGap)), w)
}

// draw is the table in its box, w×h: the title and count in the top edge,
// the header (the column sorted by marked with its arrow), the rows around
// the selection (with ▲ and ▼ rows counting those out of sight), or the
// empty line, then the foot; bare, the same lines without the box.
func (t table[R]) draw(s tableState, w, h int) string {
	if t.slim {
		return t.drawSlim(s, w, h)
	}
	inner := w - 2
	if t.bare {
		inner = w
	}
	body := inner - 3 // the selection's bar and a cell each side
	shown := t.shown(s)
	sel := t.at(s, shown)
	start, end := rowStack.window(len(shown), t.room(h), max(sel, 0), s.start)
	visCount := max(end-start, 0)

	// Render visible rows once per active column, then measure off-screen rows
	// only when needed to find the column's natural width (stopping early once
	// a column hits its cap).
	visCells := make([][]string, len(t.cols))
	widest := make([]int, len(t.cols))
	var visSet []bool
	if visCount > 0 && visCount < len(t.rows) {
		visSet = make([]bool, len(t.rows))
		for i := start; i < end; i++ {
			visSet[shown[i]] = true
		}
	}
	for c, col := range t.cols {
		if t.zen && !col.zen {
			continue
		}
		vc := make([]string, visCount)
		cw := lipgloss.Width(col.header)
		for k := range visCount {
			cell := col.cell(t.rows[shown[start+k]])
			vc[k] = cell
			if col.width.kind != fixedWidth {
				cw = max(cw, lipgloss.Width(cell))
			}
		}
		visCells[c] = vc
		if col.width.kind == fixedWidth {
			widest[c] = cw
			continue
		}
		capLimit := 0
		switch col.width.kind {
		case fixedWidth: // measured above
		case fitWidth:
			capLimit = col.width.n // 0 means uncapped
		case flexWidth:
			capLimit = max(body, col.width.n)
		}
		if capLimit == 0 || cw < capLimit {
			for r := range t.rows {
				if visSet != nil && visSet[r] {
					continue
				}
				if visSet == nil && visCount == len(t.rows) {
					break
				}
				cw = max(cw, lipgloss.Width(col.cell(t.rows[r])))
				if capLimit > 0 && cw >= capLimit {
					break
				}
			}
		}
		if capLimit == 0 || cw < capLimit {
			for _, row := range t.measured {
				cw = max(cw, lipgloss.Width(col.cell(row)))
				if capLimit > 0 && cw >= capLimit {
					break
				}
			}
		}
		widest[c] = cw
	}

	sortCol, sorted := t.sortColumn(s)
	cols := t.layoutWidths(body, widest, sortCol.by)
	st := t.pal.styles()
	strong := st.strongBold
	faint := st.faint
	accent := st.accent
	plain := func(s string) string { return "  " + s + " " }

	headers := make([]string, len(cols))
	marked := false
	for i, c := range cols {
		headers[i] = strong.Render(c.header)
		if sorted && c.by == sortCol.by {
			headers[i] = strong.Render(ansi.Truncate(c.header, max(c.w-1, 0), "…")) + accent.Render(arrow(s.desc))
			marked = true
		}
	}
	lines := []string{plain(line(cols, headers, body))}
	center := func(text string) string { return lipgloss.PlaceHorizontal(inner, lipgloss.Center, faint.Render(text)) }
	if len(shown) == 0 {
		lines = append(lines, plain(fit(faint.Render(t.empty), body)))
	}
	if start > 0 {
		lines = append(lines, center(moreAbove(start)))
	}
	barSel := accent.Render("▌")
	selBg := t.pal.bgSeq(t.pal.selected)
	row := make([]string, len(cols))
	for i := start; i < end; i++ {
		r := shown[i]
		dim := t.dim != nil && t.dim(t.rows[r])
		again := i > start && t.group != nil && t.group(t.rows[r]) == t.group(t.rows[shown[i-1]])
		for j, c := range cols {
			cell := visCells[c.at][i-start]
			within := c.within != nil && lipgloss.Width(cell) > c.w
			if within {
				cell = c.within(t.rows[r], c.w)
			}
			switch {
			case again && c.once:
				cell = ""
			case i == sel && c.name:
				cell = strong.Render(ansi.Strip(cell))
			case dim && !c.lit && !within:
				cell = faint.Render(ansi.Strip(cell))
			}
			row[j] = cell
		}
		text := line(cols, row, body)
		if i != sel {
			lines = append(lines, plain(text))
			continue
		}
		lines = append(lines, barSel+withBgSeq(" "+text+" ", inner-1, selBg))
	}
	if end < len(shown) {
		lines = append(lines, center(moreBelow(len(shown)-end)))
	}
	if len(t.foot) > 0 {
		lines = append(lines, "")
		for _, f := range t.foot {
			lines = append(lines, plain(fit(f, body)))
		}
	}
	if t.bare {
		for i := range lines {
			lines[i] = fit(lines[i], w)
		}
		return strings.Join(lines[:min(len(lines), max(h, 0))], "\n")
	}
	subtle := st.subtle
	count := subtle.Render(t.count(s, len(shown)))
	if sorted && !marked {
		// The column sorted by doesn't show at this width, or in zen.
		count += subtle.Render(" · by "+strings.ToLower(sortCol.header)+" ") + accent.Render(arrow(s.desc))
	}
	return t.pal.box(t.title, count, lines, w, h)
}

// box frames lines, w×h, as k9s frames its tables: a rounded outline in
// the outline color, title in the accent, bold, and count (drawn already,
// subtle) in its top edge, each line fit between its sides, blank lines to
// its bottom.
func (p palette) box(title, count string, lines []string, w, h int) string {
	st := p.styles()
	edge := st.outline
	inner := max(w-2, 0)
	label := st.accentBold.Render(title)
	if count != "" {
		label += " " + count
	}
	label = " " + ansi.Truncate(label, max(inner-3, 0), "…") + " "
	if title == "" {
		label = ""
	}
	side := edge.Render("│")
	top := edge.Render("╭─") + label + edge.Render(strings.Repeat("─", max(inner-1-lipgloss.Width(label), 0))+"╮")
	out := make([]string, 0, max(h, 2))
	out = append(out, top)
	for i := range max(h-2, 0) {
		l := ""
		if i < len(lines) {
			l = lines[i]
		}
		out = append(out, side+fit(l, inner)+side)
	}
	return strings.Join(append(out, edge.Render("╰"+strings.Repeat("─", inner)+"╯")), "\n")
}
