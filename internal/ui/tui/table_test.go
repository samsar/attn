package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
)

// thing is a row of the tables these tests draw: the component knows
// nothing of what its rows are.
type thing struct {
	name, kind, note string
	n                int
}

// things is n rows named item00, item01…, each with a note as long as its
// number.
func things(n int) []thing {
	out := make([]thing, n)
	for i := range out {
		out[i] = thing{name: fmt.Sprintf("item%02d", i), kind: "fruit", note: strings.Repeat("x", i), n: i}
	}
	return out
}

// thingTable is a table of rows: NAME (as wide as its widest, up to 10),
// KIND (fixed 6, dropped second), NOTE (sharing the rest, at least 5), N
// (fixed 3, right, dropped first). Zen keeps NAME and NOTE.
func thingTable(rows []thing) table[thing] {
	return table[thing]{title: "items", rows: rows, pal: darkPalette(), empty: "no items",
		cols: []column[thing]{
			{header: "NAME", width: fitUpTo(10), zen: true, name: true, cell: func(r thing) string { return r.name }},
			{header: "KIND", width: fixedAt(6), drop: 2, cell: func(r thing) string { return r.kind }},
			{header: "NOTE", width: flexFrom(5), zen: true, cell: func(r thing) string { return r.note }},
			{header: "N", width: fixedAt(3), right: true, drop: 1, cell: func(r thing) string { return strconv.Itoa(r.n) }},
		},
		key:  func(r thing) string { return r.name },
		text: func(r thing) string { return r.name + " " + r.note },
	}
}

// widths is each column laid out w cells wide, as header:width.
func widths(t table[thing], w int) []string {
	cells := make([][]string, len(t.cols))
	for c, col := range t.cols {
		for _, r := range t.rows {
			cells[c] = append(cells[c], col.cell(r))
		}
	}
	cols := t.layout(w, cells, "")
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		out = append(out, fmt.Sprintf("%s:%d", c.header, c.w))
	}
	return out
}

// A fixed column is its width; a fitted one its widest cell or header, up
// to its cap; a flexible one shares what the others leave, up to its
// widest, at least its minimum; on a narrow screen columns drop, the lowest
// drop first, then flexible ones give cells back; zen keeps its own.
func TestTableLayout(t *testing.T) {
	long := things(3)
	long[1].name, long[2].note = "a name longer than ten", strings.Repeat("y", 40)
	for _, c := range []struct {
		name string
		rows []thing
		w    int
		zen  bool
		want []string
	}{
		{"room to spare", things(3), 60, false, []string{"NAME:6", "KIND:6", "NOTE:5", "N:3"}},
		{"a fitted column's cap", long, 60, false, []string{"NAME:10", "KIND:6", "NOTE:32", "N:3"}},
		{"the flexible one wide", long, 100, false, []string{"NAME:10", "KIND:6", "NOTE:40", "N:3"}},
		{"N drops first", long, 30, false, []string{"NAME:10", "KIND:6", "NOTE:8"}},
		{"then KIND", long, 20, false, []string{"NAME:10", "NOTE:7"}},
		{"then NOTE gives cells back", long, 15, false, []string{"NAME:10", "NOTE:2"}},
		{"zen", long, 60, true, []string{"NAME:10", "NOTE:40"}},
	} {
		tab := thingTable(c.rows)
		tab.zen = c.zen
		if got := widths(tab, c.w); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Two flexible columns share what is left a cell at a time, each up to its
// widest: one that wants less gets it, the other the rest.
func TestTableFlexShare(t *testing.T) {
	tab := table[thing]{rows: []thing{{name: strings.Repeat("n", 30), note: "short"}}, pal: darkPalette(), cols: []column[thing]{
		{header: "NAME", width: flexFrom(4), cell: func(r thing) string { return r.name }},
		{header: "NOTE", width: flexFrom(4), cell: func(r thing) string { return r.note }},
	}}
	if got, want := widths(tab, 20), []string{"NAME:12", "NOTE:5"}; !slices.Equal(got, want) {
		t.Errorf("20 cells: %v, want %v", got, want)
	}
	if got, want := widths(tab, 40), []string{"NAME:30", "NOTE:5"}; !slices.Equal(got, want) {
		t.Errorf("40 cells: %v, want %v", got, want)
	}
}

// A cell too long for its column is cut with …, keeping its colors; the
// header is bright and bold; every line of the box is as wide as the box,
// at 80 columns (78 inside the margins) as at any.
func TestTableDraw(t *testing.T) {
	tab := thingTable(things(3))
	red := lipgloss.NewStyle().Foreground(tab.pal.errored)
	tab.rows[2].note = strings.Repeat("z", 200)
	tab.cols[2].cell = func(r thing) string { return red.Render(r.note) }
	for _, w := range []int{78, 40} {
		lines := strings.Split(tab.draw(tableState{}, w, 8), "\n")
		if len(lines) != 8 {
			t.Fatalf("%d wide: %d lines", w, len(lines))
		}
		for i, l := range lines {
			if lipgloss.Width(l) != w {
				t.Errorf("%d wide, line %d is %d: %q", w, i, lipgloss.Width(l), ansi.Strip(l))
			}
		}
	}
	lines := strings.Split(tab.draw(tableState{}, 78, 8), "\n")
	plain := ansi.Strip(strings.Join(lines, "\n"))
	for _, want := range []string{"╭─ items (3) ─", "│  NAME     KIND     NOTE", "│▌ item00   fruit", "z…", "╰──"} {
		if !strings.Contains(plain, want) {
			t.Errorf("the box lacks %q:\n%s", want, plain)
		}
	}
	cut := lines[4]
	if color, _, _ := strings.Cut(red.Render("z"), "z"); !strings.Contains(cut, color+"zz") || !strings.Contains(cut, "z…\x1b[m") {
		t.Errorf("the cut cell lost its color: %q", cut)
	}
	if head := lines[1]; !strings.Contains(head, lipgloss.NewStyle().Foreground(tab.pal.strong).Bold(true).Render("NAME")) {
		t.Errorf("the header isn't bright and bold: %q", head)
	}
}

// The selection moves as the keys do, the rows shown following it with ▲
// and ▼ rows counting those out of sight; a page turns as vim's ctrl+f.
// It follows its row's key as the rows move, and keeps its place once that
// row is gone.
func TestTableSelection(t *testing.T) {
	tab := thingTable(things(20))
	const h = 10 // 7 rows: the edges and the header take 3
	var s tableState
	for range 9 {
		tab.move(&s, keys.MoveDown, h)
	}
	if r, _ := tab.selected(s); r.name != "item09" || s.key != "item09" {
		t.Fatalf("9 down: %s, key %q", r.name, s.key)
	}
	plain := ansi.Strip(tab.draw(s, 60, h))
	if !strings.Contains(plain, "▲ 5 more") || !strings.Contains(plain, "▼ 10 more") || !strings.Contains(plain, "▌ item09") {
		t.Errorf("scrolled to item09:\n%s", plain)
	}
	tab.move(&s, keys.Last, h)
	if r, _ := tab.selected(s); r.name != "item19" {
		t.Errorf("last: %s", r.name)
	}
	tab.move(&s, keys.First, h)
	tab.move(&s, keys.PageDown, h)
	if r, _ := tab.selected(s); r.name != "item05" {
		t.Errorf("a page down from the first: %s", r.name)
	}

	moved := slices.Clone(tab.rows)
	slices.Reverse(moved)
	tab.rows = moved
	if r, _ := tab.selected(s); r.name != "item05" {
		t.Errorf("after the rows moved: %s, want item05 still", r.name)
	}
	tab.rows = slices.DeleteFunc(slices.Clone(moved), func(r thing) bool { return r.name == "item05" })
	if r, _ := tab.selected(s); r.name != tab.rows[s.row].name {
		t.Errorf("its row gone: %s, want the row at its place", r.name)
	}
}

// A search keeps the rows whose text holds each word, whatever the case;
// the count says how many of how many; with none, the empty line shows; the
// widths stay as the whole table's.
func TestTableSearch(t *testing.T) {
	tab := thingTable(things(12))
	var s tableState
	s.search.box = newField("ITEM1 x", maxSearchRunes)
	got := tab.shownRows(s)
	if len(got) != 2 || got[0].name != "item10" || got[1].name != "item11" {
		t.Errorf("item1 x: %v", got)
	}
	plain := ansi.Strip(tab.draw(s, 60, 10))
	if !strings.Contains(plain, "items (2 of 12)") {
		t.Errorf("the count:\n%s", plain)
	}
	s.search.box = newField("nothing", maxSearchRunes)
	if plain = ansi.Strip(tab.draw(s, 60, 10)); !strings.Contains(plain, "│  no items") || !strings.Contains(plain, "(0 of 12)") {
		t.Errorf("no match:\n%s", plain)
	}
	if _, ok := tab.selected(s); ok {
		t.Error("a row selected among none")
	}
}

// With no rows, the empty line stands where they would; the foot follows
// the rows after a blank line and takes from their room.
func TestTableEmptyAndFoot(t *testing.T) {
	tab := thingTable(nil)
	tab.foot = []string{"a note under the rows"}
	lines := strings.Split(ansi.Strip(tab.draw(tableState{}, 50, 8)), "\n")
	want := []string{"╭─ items (0) ─", "│  NAME   KIND", "│  no items", "│     ", "│  a note under the rows"}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d %q, want %q", i, lines[i], w)
		}
	}
	if r := thingTable(things(3)).room(8); r != 5 {
		t.Errorf("room without a foot %d", r)
	}
	if r := tab.room(8); r != 3 {
		t.Errorf("room with a foot of one line %d", r)
	}
}

// A click maps the box's lines to rows: its edge and header are none, the
// ▲ row is none, and rows past the last are none.
func TestTableRowAt(t *testing.T) {
	tab := thingTable(things(20))
	var s tableState
	for range 9 {
		tab.move(&s, keys.MoveDown, 10)
	}
	for _, c := range []struct {
		y  int
		i  int
		ok bool
	}{{0, 0, false}, {1, 0, false}, {2, 0, false}, {3, 5, true}, {7, 9, true}, {8, 0, false}} {
		i, ok := tab.rowAt(s, c.y, 10)
		if ok != c.ok || ok && i != c.i {
			t.Errorf("line %d: %d %v, want %d %v", c.y, i, ok, c.i, c.ok)
		}
	}
	few := thingTable(things(2))
	if _, ok := few.rowAt(tableState{}, 4, 10); ok {
		t.Error("a row past the last")
	}
}

// A dimmed row is faint but for its lit columns, which keep their colors.
func TestTableDim(t *testing.T) {
	tab := thingTable(things(2))
	red := lipgloss.NewStyle().Foreground(tab.pal.errored)
	tab.cols[1].cell = func(r thing) string { return red.Render(r.kind) }
	tab.cols[2].lit = true
	tab.cols[2].cell = func(r thing) string { return red.Render("why " + r.name) }
	tab.dim = func(r thing) bool { return r.name == "item01" }
	row := strings.Split(tab.draw(tableState{}, 60, 6), "\n")[3]
	faint := lipgloss.NewStyle().Foreground(tab.pal.faint)
	if !strings.Contains(row, faint.Render("fruit")) || !strings.Contains(row, red.Render("why item01")) {
		t.Errorf("the dimmed row: %q", row)
	}
}

// sortable is thingTable with NAME sortable A to Z first and N biggest
// first, a row whose note is "?" unknown in N.
func sortable(rows []thing) table[thing] {
	tab := thingTable(rows)
	tab.cols[0].by, tab.cols[0].sort = "name", func(a, b thing) int { return strings.Compare(a.name, b.name) }
	tab.cols[3].by, tab.cols[3].down = "n", true
	tab.cols[3].sort = func(a, b thing) int { return a.n - b.n }
	tab.cols[3].unknown = func(r thing) bool { return r.note == "?" }
	return tab
}

// names is the names of the rows shown, in order.
func names(tab table[thing], s tableState) []string {
	rows := tab.shownRows(s)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.name)
	}
	return out
}

// A column sorts its own way first (A to Z, or the biggest first where it
// says down), the same column again reverses it, and none goes back to the
// table's own order; rows that compare the same keep their own order, and a
// row unknown in the column goes last either way. The selection stays on
// its row, a search still narrows the sorted rows, and a column the table
// can't sort by changes nothing.
func TestTableSort(t *testing.T) {
	rows := []thing{{name: "b", n: 2}, {name: "d", n: 1}, {name: "a", n: 2}, {name: "c", n: 9, note: "?"}, {name: "e", n: 5}}
	tab := sortable(rows)
	var s tableState
	tab.move(&s, keys.MoveDown, 20) // d
	for _, c := range []struct {
		by   string
		want []string
		desc bool
	}{
		{"name", []string{"a", "b", "c", "d", "e"}, false},
		{"name", []string{"e", "d", "c", "b", "a"}, true},
		{"n", []string{"e", "b", "a", "d", "c"}, true},
		{"n", []string{"d", "b", "a", "e", "c"}, false},
		{"", []string{"b", "d", "a", "c", "e"}, false},
	} {
		if !tab.sortBy(&s, c.by) {
			t.Fatalf("sorting by %q refused", c.by)
		}
		if got := names(tab, s); !slices.Equal(got, c.want) || s.desc != c.desc {
			t.Errorf("by %q: %v desc %v, want %v desc %v", c.by, got, s.desc, c.want, c.desc)
		}
		if r, _ := tab.selected(s); r.name != "d" {
			t.Errorf("by %q: %s selected, want d still", c.by, r.name)
		}
	}
	if tab.sortBy(&s, "kind") || tab.sortBy(&s, "nothing") || s.sorted != "" {
		t.Errorf("a column that doesn't sort sorted: %q", s.sorted)
	}
	tab.sortBy(&s, "name")
	s.search.box = newField("e", maxSearchRunes)
	if got := names(tab, s); !slices.Equal(got, []string{"e"}) {
		t.Errorf("a search over the sorted rows: %v", got)
	}

	keyless := sortable(rows)
	keyless.key = nil
	var k tableState
	keyless.move(&k, keys.Last, 20) // e
	keyless.sortBy(&k, "name")
	if r, _ := keyless.selected(k); r.name != "e" || k.row != 4 {
		t.Errorf("without keys, sorted: %s at %d, want e still", r.name, k.row)
	}
}

// The header of the column sorted by says which way, in the accent, its
// column a cell wider where the header is its widest (a fitted one's;
// within a fixed one's width); one that doesn't show (in zen, or gone on a
// narrow screen) is named in the box's top edge.
func TestTableSortMark(t *testing.T) {
	tab := sortable(things(3))
	var s tableState
	tab.sortBy(&s, "n")
	plain := ansi.Strip(tab.draw(s, 60, 8))
	if !strings.Contains(plain, " N↓ ") || !strings.Contains(plain, "│▌ item00") || strings.Contains(plain, "· by") {
		t.Errorf("sorted by N:\n%s", plain)
	}
	if head := strings.Split(tab.draw(s, 60, 8), "\n")[1]; !strings.Contains(head, lipgloss.NewStyle().Foreground(tab.pal.accent).Render("↓")) {
		t.Errorf("the arrow isn't in the accent: %q", head)
	}
	tab.sortBy(&s, "n")
	if plain = ansi.Strip(tab.draw(s, 60, 8)); !strings.Contains(plain, "N↑") {
		t.Errorf("reversed:\n%s", plain)
	}
	tab.zen = true
	if plain = ansi.Strip(tab.draw(s, 60, 8)); !strings.Contains(plain, "╭─ items (3) · by n ↑ ─") {
		t.Errorf("sorted by a column zen hides:\n%s", plain)
	}
	tab.zen = false
	if plain = ansi.Strip(tab.draw(s, 24, 8)); !strings.Contains(plain, "· by n ↑") {
		t.Errorf("sorted by a column gone at 24 cells:\n%s", plain)
	}
	tab.sortBy(&s, "")
	if plain = ansi.Strip(tab.draw(s, 60, 8)); strings.ContainsAny(plain, "↑↓") {
		t.Errorf("in its own order:\n%s", plain)
	}
}

// A fitted column whose header is its widest grows a cell for the arrow,
// so the header stays whole.
func TestTableSortWidth(t *testing.T) {
	tab := sortable(things(3))
	tab.cols[3].width = fitUpTo(0)
	if got := widths(tab, 60); !slices.Equal(got, []string{"NAME:6", "KIND:6", "NOTE:5", "N:1"}) {
		t.Errorf("unsorted: %v", got)
	}
	cells := make([][]string, len(tab.cols))
	for c, col := range tab.cols {
		for _, r := range tab.rows {
			cells[c] = append(cells[c], col.cell(r))
		}
	}
	cols := tab.layout(60, cells, "n")
	got := make([]string, 0, len(cols))
	for _, c := range cols {
		got = append(got, fmt.Sprintf("%s:%d", c.header, c.w))
	}
	if !slices.Equal(got, []string{"NAME:6", "KIND:6", "NOTE:5", "N:2"}) {
		t.Errorf("sorted by N: %v", got)
	}
}
