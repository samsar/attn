package tui

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Paging: ctrl+f and pgdown page down, ctrl+b and pgup page up, as vim's
// ctrl+f and ctrl+b do, in Archived, an agent's tabs, the chief's view and the
// keys (?). The last row shown becomes the first on the next page (the first
// becomes the last, going up), selected, so no row goes by unseen.

// A page of h rows is the rows between the above/below counts, less one, and
// at least one.
func TestStackPage(t *testing.T) {
	for h, want := range map[int]int{-1: 1, 0: 1, 1: 1, 3: 1, 4: 1, 5: 2, 10: 7, 22: 19} {
		if got := rowStack.page(h); got != want {
			t.Errorf("a page of %d rows: %d, want %d", h, got, want)
		}
	}
}

// Moving a selection by a row, a page, or to either end, within the rows; a
// page over zero or one rows stays on the first; other bindings leave it.
func TestMovedRow(t *testing.T) {
	for _, c := range []struct {
		name               string
		row, n, page, want int
	}{
		{keys.PageDown, 0, 30, 7, 7},
		{keys.PageDown, 25, 30, 7, 29},
		{keys.PageUp, 10, 30, 7, 3},
		{keys.PageUp, 3, 30, 7, 0},
		{keys.MoveDown, 29, 30, 7, 29},
		{keys.MoveUp, 0, 30, 7, 0},
		{keys.First, 12, 30, 7, 0},
		{keys.Last, 0, 30, 7, 29},
		{keys.PageDown, 0, 0, 7, 0},
		{keys.PageUp, 0, 0, 7, 0},
		{keys.Last, 0, 0, 7, 0},
		{keys.PageDown, 0, 1, 7, 0},
		{keys.PageDown, 40, 30, 7, 29},
		{keys.Help, 4, 30, 7, 4},
	} {
		if got := movedRow(c.name, c.row, c.n, c.page); got != c.want {
			t.Errorf("%s from %d of %d, a page %d: %d, want %d", c.name, c.row, c.n, c.page, got, c.want)
		}
	}
}

// Turning a page over n items of which [start, end) show in h rows gives the
// window's new start and the selected item: going down the last shown comes
// first, going up the first shown comes last, and the window stops at either
// end; if it already shows that end, it selects the first or last item.
func TestStackTurn(t *testing.T) {
	for _, c := range []struct {
		n, h, start, end, d int
		top, item           int
		ok                  bool
	}{
		// 30 items in 10 rows: 9 from the first (a ▼ row under them), 8 between ▲
		// and ▼, 9 to the last.
		{30, 10, 0, 9, 1, 8, 8, true},
		{30, 10, 8, 16, 1, 15, 15, true},
		// Near the end, the window stops at the last item; the item shown last is
		// selected, now second.
		{30, 10, 15, 23, 1, 21, 22, true},
		{30, 10, 21, 30, 1, 21, 29, false},
		{30, 10, 21, 30, -1, 14, 21, true},
		{30, 10, 14, 22, -1, 7, 14, true},
		// Near the start, the window goes back to the first item, never leaving a ▲
		// row over a single one.
		{30, 10, 7, 15, -1, 0, 7, true},
		{30, 10, 0, 9, -1, 0, 0, false},
		// All of them show: nothing turns.
		{5, 10, 0, 5, 1, 0, 4, false},
		{5, 10, 0, 5, -1, 0, 0, false},
		{0, 10, 0, 0, 1, 0, 0, false},
		// A window of one item between ▲ and ▼ moves an item at least.
		{10, 3, 0, 2, 1, 1, 1, true},
		{10, 3, 1, 2, 1, 2, 2, true},
		{10, 3, 2, 3, -1, 0, 1, true},
		// At the end of 60 in 3 rows, the window shows the last two, and one row
		// between ▲ and ▼ can't keep the first of them.
		{60, 3, 58, 60, -1, 57, 57, true},
	} {
		top, item, ok := rowStack.turn(c.n, c.h, c.start, c.end, c.d)
		if top != c.top || item != c.item || ok != c.ok {
			t.Errorf("%d items in %d rows, [%d, %d) shown, way %d: from %d, item %d, %v; want from %d, item %d, %v",
				c.n, c.h, c.start, c.end, c.d, top, item, ok, c.top, c.item, c.ok)
		}
	}
}

// listShown is a list as a page leaves it: its rows, the selected one, and
// the rows [start, end) on screen.
type listShown struct{ n, row, start, end int }

// shownOf is a list of n rows, h tall, scrolled from start, with row selected.
func shownOf(n, h, row, start int) listShown {
	start, end := rowStack.window(n, h, row, start)
	return listShown{n: n, row: row, start: start, end: end}
}

// pageThrough presses k until nothing moves, checking each press as vim pages:
// going down, the last row shown comes first on the next page, selected,
// unless the window stops at the end; going up, the reverse. When the window
// already showed that end, the selection goes to the last or first row.
// Every press short of the end scrolls, and every row shows on the way.
func pageThrough(t *testing.T, what string, m Model, k string, shown func(Model) listShown) Model {
	t.Helper()
	d := 1
	if k == "ctrl+b" || k == "pgup" {
		d = -1
	}
	was := shown(m)
	seen := map[int]bool{}
	see := func(s listShown) {
		for i := s.start; i < s.end; i++ {
			seen[i] = true
		}
	}
	see(was)
	for range was.n + 1 {
		m = pressAll(t, m, k)
		now := shown(m)
		see(now)
		switch {
		case d > 0 && was.end >= was.n, d < 0 && was.start == 0:
			if want := max(min(d*was.n, was.n-1), 0); now.row != want || now.start != was.start {
				t.Fatalf("%s: %s with rows %d–%d shown, at the end: row %d, from %d; want row %d", what, k, was.start, was.end-1, now.row, now.start, want)
			}
		case d > 0:
			if edge := max(was.end-1, was.start+1); now.row != edge || now.start <= was.start || now.start != edge && now.end != now.n {
				t.Fatalf("%s: %s from rows %d–%d to %d–%d, row %d selected; want row %d first, or the last rows", what, k, was.start, was.end-1, now.start, now.end-1, now.row, edge)
			}
		default:
			edge := max(min(was.start, was.end-2), 0)
			if now.end <= edge {
				// Too few rows to keep one: the row before shows last.
				edge--
			}
			if now.row != edge || now.start >= was.start || now.end-1 != edge && now.start != 0 || now.end < was.start {
				t.Fatalf("%s: %s from rows %d–%d to %d–%d, row %d selected; want row %d last, or the first rows", what, k, was.start, was.end-1, now.start, now.end-1, now.row, edge)
			}
		}
		if now == was {
			break
		}
		was = now
	}
	for i := range was.n {
		if !seen[i] {
			t.Errorf("%s: %s never showed row %d", what, k, i)
		}
	}
	return m
}

// pagedAgents is n made-up archived agents, most recent first.
func pagedAgents(n int) []model.Agent {
	out := make([]model.Agent, n)
	for i := range out {
		a := archivedAgents()[3]
		a.ID, a.Title = fmt.Sprintf("a-%012x", i+1), fmt.Sprintf("agent %02d", i)
		a.Left.At = testNow.Add(-time.Duration(i) * time.Hour)
		out[i] = a
	}
	return out
}

func archivedShown(m Model) listShown {
	_, h := m.bodySize()
	return shownOf(len(m.archived.list.Agents), m.archivedTable().room(h), m.archived.table.row, m.archived.table.start)
}

// In Archived, at every height, ctrl+f and pgdown page from the first row to
// the last, and ctrl+b and pgup back.
func TestArchivedPages(t *testing.T) {
	for h := minHeight; h <= 40; h++ {
		m, _ := archivedModelOf(t, pagedAgents(60), 80, h)
		for _, way := range [][2]string{{"ctrl+f", "ctrl+b"}, {"pgdown", "pgup"}} {
			what := fmt.Sprintf("80x%d", h)
			if m = pageThrough(t, what, m, way[0], archivedShown); m.archived.table.row != 59 {
				t.Fatalf("%s: %s stopped at row %d", what, way[0], m.archived.table.row)
			}
			if m = pageThrough(t, what, m, way[1], archivedShown); m.archived.table.row != 0 {
				t.Fatalf("%s: %s stopped at row %d", what, way[1], m.archived.table.row)
			}
		}
	}
}

// A page uses the window's current size: a taller window pages further, from
// where the shorter one left off.
func TestArchivedPageFollowsTheWindow(t *testing.T) {
	m, _ := archivedModelOf(t, pagedAgents(60), 80, 16)
	was := archivedShown(m)
	if m = press(t, m, "ctrl+f"); m.archived.table.row != was.end-1 || archivedShown(m).start != was.end-1 {
		t.Fatalf("a page at 80x16 from rows %d–%d: row %d", was.start, was.end-1, m.archived.table.row)
	}
	m = send(t, m, tea.WindowSizeMsg{Width: 80, Height: 40})
	was = archivedShown(m)
	if m = press(t, m, "ctrl+f"); m.archived.table.row != was.end-1 || was.end-was.start <= 16 {
		t.Errorf("a page at 80x40 from rows %d–%d: row %d", was.start, was.end-1, m.archived.table.row)
	}
}

// A page on an empty list, or a single-row one, stays where it is.
func TestPagesOnShortLists(t *testing.T) {
	for _, n := range []int{0, 1, 3} {
		m, _ := archivedModelOf(t, pagedAgents(n), 80, 24)
		for _, k := range []string{"ctrl+f", "pgdown", "ctrl+b", "pgup"} {
			m = press(t, m, k)
		}
		if m.archived.table.row != 0 {
			t.Errorf("%d agents: row %d after a page each way", n, m.archived.table.row)
		}
		if m = press(t, m, "ctrl+f"); m.archived.table.row != max(n-1, 0) {
			t.Errorf("%d agents: a page down to row %d", n, m.archived.table.row)
		}
	}
}

// pagedModel is tabsModel with n conversations, n events and n pieces of
// background work, its view open on tab key.
func pagedModel(t *testing.T, w, h, n int, tab string) (Model, *fakeAPI) {
	t.Helper()
	m, api := tabsModel(t, w, h)
	a := m.board.Columns[0].Rows[1]
	cs := model.Conversations{Agent: a.ID}
	events := make([]model.AgentEvent, n)
	work := model.Work{SessionID: "9b07d3f1-0000-4000-8000-0000000000c3"}
	for i := range n {
		cs.Conversations = append(cs.Conversations, model.Conversation{
			SessionID: fmt.Sprintf("00000000-0000-4000-8000-%012d", n-i), Number: n - i,
			StartedAt: testNow.Add(-time.Duration(i+1) * time.Hour), EndedAt: testNow.Add(-time.Duration(i) * time.Hour), End: model.EndNext,
		})
		events[i] = model.AgentEvent{Seq: int64(n - i), Source: "poll", Type: "activity", Summary: fmt.Sprintf("event %02d", i), At: testNow.Add(-time.Duration(i) * time.Minute)}
		work.Items = append(work.Items, model.WorkItem{
			ID: fmt.Sprintf("bsh%06d", i), Kind: model.WorkShell, Label: fmt.Sprintf("command %02d", i), Status: model.WorkFinished,
			StartedAt: testNow.Add(-time.Duration(i+1) * time.Minute), EndedAt: testNow.Add(-time.Duration(i) * time.Minute), Readable: true,
		})
	}
	cs.Conversations[0].EndedAt, cs.Conversations[0].End = time.Time{}, model.EndCurrent
	api.conversations[a.ID], api.events[a.ID], api.work = cs, events, map[string]model.Work{a.ID: work}
	return pressAll(t, m, "d", tab), api
}

func tabShown(l func(Model) (listView, int)) func(Model) listShown {
	return func(m Model) listShown {
		lv, n := l(m)
		_, h := m.tabContentSize()
		return shownOf(n, h-listHeaderRows, lv.row, lv.start)
	}
}

// On the Conversations, Events and Background tabs, a page moves through the
// table as in Archived, at every size.
func TestTabsPage(t *testing.T) {
	tabs := []struct {
		name, key string
		list      func(Model) (listView, int)
	}{
		{"Conversations", "3", func(m Model) (listView, int) {
			return m.open.conversations.listView, len(m.open.conversations.list)
		}},
		{"Events", "4", func(m Model) (listView, int) { return m.open.events.listView, len(m.open.events.list) }},
		{"Background", "5", func(m Model) (listView, int) { return m.open.work.listView, len(m.open.work.work.Items) }},
	}
	for _, tab := range tabs {
		for _, size := range [][2]int{{80, 24}, {120, 32}, {200, 50}, {80, minHeight}} {
			m, _ := pagedModel(t, size[0], size[1], 50, tab.key)
			if _, n := tab.list(m); n != 50 {
				t.Fatalf("%s: %d rows", tab.name, n)
			}
			what := fmt.Sprintf("%s at %dx%d", tab.name, size[0], size[1])
			m = pageThrough(t, what, m, "ctrl+f", tabShown(tab.list))
			if lv, _ := tab.list(m); lv.row != 49 {
				t.Fatalf("%s: ctrl+f stopped at row %d", what, lv.row)
			}
			if m = pageThrough(t, what, m, "pgup", tabShown(tab.list)); m.open.tab != tabOf(tab.key) {
				t.Errorf("%s: on tab %d after paging", what, m.open.tab)
			}
		}
	}
}

func tabOf(key string) agentTab {
	t, _ := tabFor(map[string]string{"3": keys.ConversationsTab, "4": keys.EventsTab, "5": keys.BackgroundTab}[key])
	return t
}

// A page down on Events near the end of those loaded requests older ones, as
// j does, one read in flight at a time; further pages reach the last.
func TestEventsPageLoadsOlder(t *testing.T) {
	m, _ := pagedModel(t, 120, 32, 300, "4")
	if e := m.open.events; len(e.list) != eventsPage || !e.more {
		t.Fatalf("the newest: %d events, more %v", len(e.list), e.more)
	}
	var cmd tea.Cmd
	for range eventsPage {
		if m, cmd = pressCmd(t, m, "ctrl+f"); cmd != nil {
			break
		}
	}
	if e := m.open.events; cmd == nil || !e.older || e.row < eventsPage-pageBack {
		t.Fatalf("a page to row %d of %d: read %v", e.row, len(e.list), cmd != nil)
	}
	if _, again := pressCmd(t, m, "ctrl+f"); again != nil {
		t.Error("a second page asked again, a read in flight")
	}
	m = settle(t, m, cmd)
	if e := m.open.events; len(e.list) != 300 || e.more {
		t.Fatalf("after the older: %d events, more %v", len(e.list), e.more)
	}
	for range 300 {
		if m = pressAll(t, m, "ctrl+f"); m.open.events.row == 299 {
			break
		}
	}
	if e := m.open.events; e.row != 299 || e.list[e.row].Summary != "event 299" {
		t.Errorf("paged to the end: row %d", e.row)
	}
}

// The Overview pages by lines: the last line above ▼ becomes the first under
// ▲, and back; to its end and back.
func TestOverviewPages(t *testing.T) {
	m, _ := finishedModel(t, 80, 16, finishedFacts())
	_, h := m.tabContentSize()
	end := m.maxScroll()
	if end <= h {
		t.Fatalf("the Overview scrolls %d lines, the screen is %d: too short to page", end, h)
	}
	// The lines shown from scroll s are s+1 to s+h-2, with the ▲ row over line s
	// (none at 0) and the ▼ row over line s+h-1.
	for m.open.scroll < end {
		was := m.open.scroll
		last := was + h - 2
		if m = press(t, m, "ctrl+f"); m.open.scroll != min(last-1, end) {
			t.Fatalf("ctrl+f from %d: scroll %d, want line %d first", was, m.open.scroll, last)
		}
	}
	if m = press(t, m, "pgdown"); m.open.scroll != end {
		t.Errorf("pgdown at the end: scroll %d", m.open.scroll)
	}
	for m.open.scroll > 0 {
		was := m.open.scroll
		first := was + 1
		if m = press(t, m, "ctrl+b"); m.open.scroll != max(first-h+2, 0) {
			t.Fatalf("ctrl+b from %d: scroll %d, want line %d last", was, m.open.scroll, first)
		}
	}
}

func errandsOnScreen(m Model) listShown {
	n := 0
	if m.errands != nil {
		n = len(m.errands.Errands)
	}
	return shownOf(n, m.errandsRoom(), m.errand.row, m.errand.start)
}

// In the chief's view, a page turns through the errands, and the rows drawn
// match what the page counts on.
func TestChiefErrandsPage(t *testing.T) {
	e := someErrands()
	e.Errands = nil
	for i := range 40 {
		e.Errands = append(e.Errands, model.Errand{
			ID: fmt.Sprintf("e-%012d", 40-i), Agent: "a-000000000001", Title: fmt.Sprintf("chore-%02d", i), Why: model.ErrandAfterTurn,
			State: model.ErrandDone, StartedAt: testNow.Add(-time.Duration(i+1) * time.Minute), EndedAt: testNow.Add(-time.Duration(i) * time.Minute),
		})
	}
	for _, size := range [][2]int{{120, 32}, {80, 24}, {200, 50}} {
		m, _ := errandsModel(t, e, size[0], size[1])
		what := fmt.Sprintf("%dx%d", size[0], size[1])
		drawn := func(m Model) {
			t.Helper()
			s := errandsOnScreen(m)
			frame := stripped(m)
			if got := strings.Count(frame, "chore-"); got != s.end-s.start || !strings.Contains(frame, fmt.Sprintf("chore-%02d", s.start)) {
				t.Errorf("%s: %d errands drawn, %d–%d counted on", what, got, s.start, s.end-1)
			}
		}
		drawn(m)
		m = pageThrough(t, what, m, "ctrl+f", errandsOnScreen)
		drawn(m)
		if m.errand.row != 39 {
			t.Fatalf("%s: ctrl+f stopped at %d", what, m.errand.row)
		}
		if m = pageThrough(t, what, m, "ctrl+b", errandsOnScreen); m.errand.row != 0 {
			t.Fatalf("%s: ctrl+b stopped at %d", what, m.errand.row)
		}
		drawn(m)
	}
	// With nothing loaded, or no errands, a page does nothing.
	m, _ := errandsModel(t, model.Errands{}, 120, 32)
	if m = press(t, m, "ctrl+f", "pgup"); m.errand.row != 0 {
		t.Errorf("no errands: %d selected", m.errand.row)
	}
}

// In the keys (?), a page turns lines as a list turns rows, in three, two or
// one columns: the last line shown (going down) or the first (going up) stays
// on the next page, and the selection lands between it and the window's
// other end, nearest the row it was on; at either end it goes to the last or
// first row. Every row shows on the way down and back, and back at the first
// row the window starts at the section titles. Down to 10 rows, every page
// moves: the title of a section's first row doesn't pull the window back.
// The rows a search keeps page alike.
func TestKeysPage(t *testing.T) {
	for _, size := range [][2]int{{200, 50}, {120, 32}, {120, 24}, {100, 16}, {80, 24}, {80, 16}, {60, 20}, {60, 12}, {40, 10}, {124, 10}, {200, 10}, {80, 11}, {40, 11}, {40, 12}, {80, 10}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			keysPageThrough(t, size[0], size[1])
		})
	}
	for _, size := range [][2]int{{120, 24}, {80, 24}, {60, 20}, {40, 12}} {
		t.Run(fmt.Sprintf("searched %dx%d", size[0], size[1]), func(t *testing.T) {
			keysPageThrough(t, size[0], size[1], "/", "a", "g", "e", "n", "t", "enter")
		})
	}
}

// keysPageThrough pages the keys (?) on a w×h screen with each of the four
// page keys, as TestKeysPage describes, after pressing pressed.
func keysPageThrough(t *testing.T, w, h int, pressed ...string) {
	t.Helper()
	m, _ := tabsModel(t, w, h, append([]string{"?"}, pressed...)...)
	if len(pressed) > 0 {
		if all, _ := tabsModel(t, w, h, "?"); len(m.selectable()) >= len(all.selectable()) {
			t.Fatalf("%q kept every row", pressed)
		}
		if lines, _ := m.keyLines(m.helpInner()); len(lines) <= m.helpRoom() {
			t.Fatalf("%q kept %d lines, which fit the room of %d", pressed, len(lines), m.helpRoom())
		}
	}
	lines, at := m.keyLines(m.helpInner())
	// When few lines show between ▲ and ▼, a run of row-less lines (a section's
	// blank line and title, the reserved keys) can be taller than the window,
	// so a page skips some of them, as j and k do. With one line, it is the
	// selected row's alone, and a page can't keep its edge line.
	shows, run, was := m.helpRoom()-2, 0, -1
	for _, a := range at {
		run, was = max(run, a.line-was-1), a.line
	}
	small, one := shows < run, shows <= 1
	for _, k := range []string{"ctrl+f", "ctrl+b", "pgdown", "pgup"} {
		d := 1
		if k == "ctrl+b" || k == "pgup" {
			d = -1
		}
		seen := map[int]bool{}
		shown := func(m Model) (start, end int) {
			start, end = rowStack.window(len(lines), m.helpRoom(), m.helpLine(at), m.help.start)
			for i, a := range at {
				seen[i] = seen[i] || a.line >= start && a.line < end
			}
			return start, end
		}
		rowsIn := func(lo, hi int) bool {
			return slices.ContainsFunc(at, func(a keyAt) bool { return a.line >= lo && a.line <= hi })
		}
		start, end := shown(m)
		for range lines {
			was := m.help.row
			m = press(t, m, k)
			now := m.help.row
			nowStart, nowEnd := shown(m)
			line := at[now].line
			edge := end - 1
			if d < 0 {
				edge = start
			}
			switch {
			case d > 0 && end >= len(lines), d < 0 && start == 0:
				// At that end: the furthest row that way it shows.
				for i := now + d; i >= 0 && i < len(at); i += d {
					if at[i].line >= nowStart && at[i].line < nowEnd {
						t.Fatalf("%s at the end selected row %d, not row %d, further and shown", k, now, i)
					}
				}
			case d*(nowStart-start) <= 0 && d*(nowEnd-end) <= 0:
				// Short of that end, the window moves.
				t.Fatalf("%s from lines %d–%d to %d–%d didn't scroll", k, start, end-1, nowStart, nowEnd-1)
			case d > 0 && nowStart > end && (!small || rowsIn(end, nowStart-1)), d < 0 && nowEnd < start && (!small || rowsIn(nowEnd, start-1)):
				t.Errorf("%s from lines %d–%d to %d–%d passed a line unseen", k, start, end-1, nowStart, nowEnd-1)
			case !one && (edge < nowStart || edge >= nowEnd) && at[now].head != nowStart && rowsIn(edge, edge):
				// A small window can give up the kept line for the title of the section the
				// selected row heads, and, where that line holds no row, move on to one that
				// does.
				t.Errorf("%s from lines %d–%d to %d–%d, the edge not kept", k, start, end-1, nowStart, nowEnd-1)
			case line < nowStart || line >= nowEnd:
				t.Errorf("%s selected row %d on line %d, out of lines %d–%d", k, now, line, nowStart, nowEnd-1)
			case d > 0 && line < end-1 && rowsIn(end-1, nowEnd-1), d < 0 && line > start && rowsIn(nowStart, start):
				t.Errorf("%s from lines %d–%d to %d–%d selected row %d on line %d, back where it was", k, start, end-1, nowStart, nowEnd-1, now, line)
			}
			if now == was && nowStart == start {
				break
			}
			start, end = nowStart, nowEnd
		}
		if d > 0 && end < len(lines) || d < 0 && m.help.row != 0 {
			t.Errorf("%s stopped at row %d, lines %d–%d of %d", k, m.help.row, start, end-1, len(lines))
		}
		if d < 0 && m.help.start != 0 {
			t.Errorf("%s back to the first row shows from line %d, not the sections' titles", k, m.help.start)
		}
		for i := range at {
			if !seen[i] {
				t.Errorf("%s never showed row %d, %s", k, i, m.selectable()[i].name)
			}
		}
	}
}

// A page in the keys turns the window as it showed under a three-line refusal
// note: the last line shown appears on the next page, and the note gives way
// to the row's own.
func TestKeysPageFromUnderANote(t *testing.T) {
	m, _ := tabsModel(t, 80, 16, "?")
	lines, at := m.keyLines(m.helpInner())
	m.help.note = strings.Repeat("a refusal long enough to wrap under the keys ", 6)
	start, end := rowStack.window(len(lines), m.helpRoom(), m.helpLine(at), m.help.start)
	m = press(t, m, "ctrl+f")
	nowStart, nowEnd := rowStack.window(len(lines), m.helpRoom(), m.helpLine(at), m.help.start)
	if m.help.note != "" || nowStart <= start || nowStart > end-1 || nowEnd <= end-1 {
		t.Errorf("from lines %d–%d under the note, a page showed %d–%d, the note %q", start, end-1, nowStart, nowEnd-1, m.help.note)
	}
}

// Moving onto a section's first row in the keys shows the section's title too,
// as the palette does with headings: going up with k, the window never starts
// under the title of a selected first row, and at the first row it starts at
// the titles, not a count of the one line above.
func TestKeysShowASectionsTitleWithItsFirstRow(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {60, 20}, {120, 24}} {
		m, _ := tabsModel(t, size[0], size[1], "?")
		what := fmt.Sprintf("%dx%d", size[0], size[1])
		_, at := m.keyLines(m.helpInner())
		for range at {
			m = press(t, m, "j")
		}
		titles := 0
		for m.help.row > 0 {
			m = press(t, m, "k")
			if a := at[m.help.row]; a.head != a.line {
				titles++
				if m.help.start > a.head {
					t.Fatalf("%s: row %d selected shows from line %d, under its title on line %d", what, m.help.row, m.help.start, a.head)
				}
			}
		}
		if m.help.start != 0 || titles == 0 {
			t.Errorf("%s: back at the first row, from line %d (%d sections' first rows met)", what, m.help.start, titles)
		}
	}
}

// laidEnd is a transcript's records laid end to end as shown, w cells wide:
// every line, each record's first line, and top, the screen's first line.
type laidEnd struct {
	lines  []string
	starts []int
	top    int
}

func layEnd(m Model, tv transcriptView) laidEnd {
	w, _ := m.transcriptArea(&tv)
	var l laidEnd
	for i := range tv.records {
		if i == tv.sel {
			l.top = len(l.lines) - tv.off
		}
		l.starts = append(l.starts, len(l.lines))
		l.lines = append(l.lines, m.recordView(tv, i, w)...)
	}
	return l
}

func (l laidEnd) height(i int) int {
	if i+1 < len(l.starts) {
		return l.starts[i+1] - l.starts[i]
	}
	return len(l.lines) - l.starts[i]
}

func (l laidEnd) blank(i int) bool { return strings.Trim(ansi.Strip(l.lines[i]), " ▌") == "" }

// placed is where an h-line screen begins with record i selected and wanted
// at top: record i whole where it fits, else covering the screen.
func (l laidEnd) placed(i, top, h int) int {
	a, b := l.starts[i], l.starts[i]+l.height(i)-h
	return max(min(top, max(a, b)), min(a, b))
}

// wantPage is a reference model of paging the transcript in l in direction d
// on an h-line screen from l.top. The screen moves h-1 lines, keeping its
// last line (down) or first (up), or the nearest with words. The selection is
// the first record starting from there (down) or the last ending on screen
// (up) if placing it keeps that line; else the one before (after, going up)
// if taller than the screen; else the first anyway if it skips no unseen
// line; else the one before. It returns the new top, the selection, and
// which case applied.
func (l laidEnd) wantPage(h, d int) (top, sel int, kind string) {
	n, total := len(l.starts), len(l.lines)
	end := func(i int) int { return l.starts[i] + l.height(i) }
	unkept := func(r int) string {
		if l.height(r) > h {
			return "a tall record"
		}
		return "a record that doesn't fit under the line kept"
	}
	if d > 0 {
		if l.top+h >= total {
			return total - min(h, total), n - 1, "at the end"
		}
		keep := l.top + max(h-1, 1)
		for keep > l.top+1 && l.blank(keep) {
			keep--
		}
		t := min(keep, total-h)
		r := slices.IndexFunc(l.starts, func(s int) bool { return s >= t })
		switch {
		case r < 0:
			return t, n - 1, "within a tall record"
		case l.placed(r, t, h) <= keep:
			return l.placed(r, t, h), r, kindOf(l.placed(r, t, h), t, keep, l.top+h-1)
		case r > 0 && l.height(r-1) > h && l.placed(r-1, t, h) > l.top:
			return l.placed(r-1, t, h), r - 1, "within a tall record"
		case l.placed(r, t, h) <= l.top+h:
			return l.placed(r, t, h), r, unkept(r)
		}
		return l.placed(r-1, t, h), r - 1, "a record that doesn't fit the screen"
	}
	if l.top <= 0 {
		return 0, 0, "at the end"
	}
	keep := l.top
	for keep < l.top+h-2 && l.blank(keep) {
		keep++
	}
	t := max(min(keep-h+1, l.top-1), 0)
	r := -1
	for i := range l.starts {
		if end(i) <= t+h {
			r = i
		}
	}
	switch {
	case r < 0:
		return t, 0, "within a tall record"
	case l.placed(r, t, h)+h > keep:
		return l.placed(r, t, h), r, kindOf(l.placed(r, t, h), t, keep-h+1, l.top-h+1)
	case r < n-1 && l.height(r+1) > h && l.placed(r+1, t, h) < l.top:
		return l.placed(r+1, t, h), r + 1, "within a tall record"
	case l.placed(r, t, h)+h >= l.top:
		return l.placed(r, t, h), r, unkept(r)
	}
	return l.placed(r+1, t, h), r + 1, "a record that doesn't fit the screen"
}

// kindOf names how a page that kept its line went: to top, wanting t, with the
// kept line at want and a whole page at page.
func kindOf(top, t, want, page int) string {
	switch {
	case top != t:
		return "a record placed whole"
	case t != want:
		return "stopped at an end"
	case t != page:
		return "a shorter page"
	}
	return "a page"
}

// pagedRecords is n made-up records of one to six, ten or fifteen lines, then
// one taller than the screen, then n one-line records.
func pagedRecords(n int) []model.Record {
	out := make([]model.Record, 0, 2*n+1)
	add := func(text string) {
		out = append(out, model.Record{ID: fmt.Sprintf("%d.0", len(out)), Kind: model.RecordText, Text: text})
	}
	for i := range n {
		lines := []int{1, 2, 3, 4, 5, 6, 10, 15}[i%8]
		add(strings.TrimSuffix(strings.Repeat(fmt.Sprintf("record %d\n", i), lines), "\n"))
	}
	add(strings.TrimSuffix(strings.Repeat("a line of a long plan\n", 60), "\n"))
	for i := range n {
		add(fmt.Sprintf("after the plan %d", i))
	}
	return out
}

// pageTranscript pages tv with k to the end that way, checking each page
// against wantPage and, independently, that no line goes by unseen, each page
// moves, the selection never moves against it, a read keeps the screen where
// the page left it, and a line with words from each screen shows on the next
// (except onto a record taller than the screen). It counts the cases met in
// kinds.
func pageTranscript(t *testing.T, what string, m Model, k string, tv func(Model) transcriptView, kinds map[string]int) Model {
	t.Helper()
	d := map[string]int{"ctrl+f": 1, "pgdown": 1, "ctrl+b": -1, "pgup": -1}[k]
	_, h := m.transcriptArea(&m.open.transcript)
	l := layEnd(m, tv(m))
	seen := make([]bool, len(l.lines))
	for range len(l.lines) + 1 {
		for i := max(l.top, 0); i < min(l.top+h, len(l.lines)); i++ {
			seen[i] = true
		}
		top, sel, kind := l.wantPage(h, d)
		was := tv(m).sel
		m = pressAll(t, m, k)
		now := layEnd(m, tv(m))
		// Earlier records loaded on the way are inserted before the existing ones.
		added, shift := len(now.starts)-len(l.starts), 0
		if added > 0 {
			shift = now.starts[added]
			kinds["read back"]++
		}
		kinds[kind]++
		got := tv(m).sel - added
		if d*(got-was) < 0 {
			t.Errorf("%s: %s from record %d selected record %d, going back", what, k, was, got)
		}
		placed := tv(m)
		if m.placeTranscript(&placed); placed.sel != tv(m).sel || placed.off != tv(m).off {
			t.Errorf("%s: %s left record %d at %d, which a read places at record %d at %d", what, k, tv(m).sel, tv(m).off, placed.sel, placed.off)
		}
		if now.top-shift != top || got != sel {
			t.Fatalf("%s: %s from line %d (%s): line %d, record %d; want line %d, record %d", what, k, l.top, kind, now.top-shift, got, top, sel)
		}
		if kind == "at the end" {
			if want := d > 0; tv(m).following != want {
				t.Errorf("%s: %s at the end: following %v", what, k, tv(m).following)
			}
			break
		}
		// The lines of one screen the next keeps: [top, l.top+h) going down,
		// [l.top, top+h) going up.
		from, to := max(top, l.top), min(top, l.top)+h
		switch {
		case d*(top-l.top) <= 0:
			t.Fatalf("%s: %s from line %d to %d", what, k, l.top, top)
		case d > 0 && top > l.top+h, d < 0 && top+h < l.top:
			t.Errorf("%s: %s from line %d to %d passed a line unseen", what, k, l.top, top)
		case kind == "a tall record", kind == "a record that doesn't fit under the line kept":
		case from >= to || !slices.ContainsFunc(l.lines[from:to], func(s string) bool { return strings.Trim(ansi.Strip(s), " ▌") != "" }):
			t.Errorf("%s: %s from line %d to %d kept no line with words", what, k, l.top, top)
		}
		seen, l = append(make([]bool, shift), seen...), now
	}
	for i, ok := range seen {
		if !ok {
			t.Fatalf("%s: %s never showed line %d of %d", what, k, i, len(l.lines))
		}
	}
	return m
}

// On a transcript, a page turns as vim's ctrl+f and ctrl+b do (wantPage),
// from the first record to following the last and back, at sizes that hit
// every case: a full page, a shorter one, an end, a record taller than the
// screen, and one that doesn't fit where it begins.
func TestTranscriptPages(t *testing.T) {
	kinds := map[string]int{}
	for _, size := range [][2]int{{120, 32}, {80, 24}, {80, minHeight}, {100, 16}} {
		m, api := apiModel(t, cardFixture(t), size[0], size[1])
		a := m.board.Columns[0].Rows[1]
		api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): pagedRecords(40)}
		m = pressAll(t, m, "j", "t", "g")
		what := fmt.Sprintf("%dx%d", size[0], size[1])
		shown := func(m Model) transcriptView { return m.open.transcript }
		for _, k := range []string{"ctrl+f", "ctrl+b", "pgdown", "pgup"} {
			m = pageTranscript(t, what, m, k, shown, kinds)
			if tv := m.open.transcript; k == "ctrl+f" && (!tv.following || tv.sel != len(tv.records)-1) || k == "ctrl+b" && (tv.following || tv.sel != 0) {
				t.Errorf("%s: %s stopped on record %d, following %v", what, k, tv.sel, tv.following)
			}
		}
	}
	for _, kind := range []string{"a page", "a shorter page", "stopped at an end", "within a tall record", "a tall record", "a record that doesn't fit under the line kept", "a record that doesn't fit the screen", "at the end"} {
		if kinds[kind] == 0 {
			t.Errorf("no page met %s: %v", kind, kinds)
		}
	}
}

// Random transcripts page the same way: records of a few lines, about a
// screen tall, just under or over it, or two screens, with blank lines
// inside. Screens are at least six lines, since a two-line screen keeps only
// its edge line, which blank lines can make blank.
func TestTranscriptPagesAtRandom(t *testing.T) {
	kinds := map[string]int{}
	for _, size := range [][2]int{{120, 32}, {100, 16}, {90, 12}} {
		for seed := range uint64(6) {
			m, api := apiModel(t, cardFixture(t), size[0], size[1])
			_, h := m.transcriptArea(&m.open.transcript)
			a := m.board.Columns[0].Rows[1]
			api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): randomRecords(seed, 40, h)}
			m = pressAll(t, m, "j", "t", "g")
			what := fmt.Sprintf("%dx%d, seed %d", size[0], size[1], seed)
			shown := func(m Model) transcriptView { return m.open.transcript }
			for _, k := range []string{"ctrl+f", "ctrl+b"} {
				m = pageTranscript(t, what, m, k, shown, kinds)
			}
		}
	}
	if kinds["a page"] == 0 || kinds["within a tall record"] == 0 || kinds["a tall record"] == 0 {
		t.Errorf("pages met %v", kinds)
	}
}

// randomRecords is n records made from seed for an h-line screen: mostly one
// to four lines, some about a screen tall (just under or over), one in twenty
// two screens; mostly text, some prompts and output, one line in six blank.
func randomRecords(seed uint64, n, h int) []model.Record {
	r := rand.New(rand.NewPCG(seed, 1))
	out := make([]model.Record, n)
	for i := range out {
		var lines int
		switch p := r.IntN(20); {
		case p < 12:
			lines = 1 + r.IntN(4)
		case p < 17:
			lines = max(h-3+r.IntN(5), 1)
		case p < 18:
			lines = 2 * h
		default:
			lines = 5 + r.IntN(max(h-7, 1))
		}
		text := make([]string, lines)
		for j := range text {
			if j == 0 || r.IntN(6) > 0 {
				text[j] = fmt.Sprintf("record %d, line %d", i, j)
			}
		}
		kind := []model.RecordKind{model.RecordText, model.RecordText, model.RecordText, model.RecordPrompt, model.RecordOutput}[r.IntN(5)]
		out[i] = model.Record{ID: fmt.Sprintf("%d.0", i), Kind: kind, Text: strings.Join(text, "\n")}
	}
	return out
}

// A transcript drilled into from Conversations or Background pages as the
// agent's own does: down to following its last record and back, loading
// earlier records near the first.
func TestDrilledTranscriptPages(t *testing.T) {
	for _, c := range []struct{ name, tab, session, item string }{
		{"a conversation", "3", "00000000-0000-4000-8000-000000000005", ""},
		{"a background command", "5", "", "bsh000000"},
	} {
		m, api := pagedModel(t, 100, 24, 5, c.tab)
		a := m.board.Columns[0].Rows[1]
		key := transcriptKey(a.ID, c.session)
		if c.item != "" {
			key = itemKey(a.ID, c.item)
		}
		records := make([]model.Record, 0, 250)
		for i := range 250 {
			records = append(records, model.Record{ID: fmt.Sprintf("%d.0", i), Kind: model.RecordText, Text: strings.TrimSuffix(strings.Repeat(fmt.Sprintf("words %d\n", i), i%4+1), "\n")})
		}
		api.transcripts[key] = records
		m = pressAll(t, m, "enter")
		if !m.open.drilled() || len(m.open.drill.records) != 100 || !m.open.drill.following {
			t.Fatalf("%s: drilled %v, %d records, following %v", c.name, m.open.drilled(), len(m.open.drill.records), m.open.drill.following)
		}
		drill := func(m Model) transcriptView { return m.open.drill }
		kinds := map[string]int{}
		for _, k := range []string{"ctrl+b", "pgup"} {
			for range 250 {
				if m = pageTranscript(t, c.name, m, k, drill, kinds); m.open.drill.start == "" {
					break
				}
			}
			if tv := m.open.drill; len(tv.records) != 250 || tv.records[tv.sel].ID != "0.0" || tv.following {
				t.Fatalf("%s: %s back: %d records, %s selected, following %v", c.name, k, len(tv.records), tv.records[tv.sel].ID, tv.following)
			}
			down := map[string]string{"ctrl+b": "ctrl+f", "pgup": "pgdown"}[k]
			if m = pageTranscript(t, c.name, m, down, drill, kinds); !m.open.drill.following || m.open.drill.records[m.open.drill.sel].ID != "249.0" {
				t.Errorf("%s: %s: %s selected, following %v", c.name, down, m.open.drill.records[m.open.drill.sel].ID, m.open.drill.following)
			}
		}
		if kinds["a page"] == 0 || m.open.tab != tabOf(c.tab) || !m.open.drilled() {
			t.Errorf("%s: pages %v, on tab %d, drilled %v", c.name, kinds, m.open.tab, m.open.drilled())
		}
	}
}

// Paging up a transcript loads earlier records, as k does near the first,
// until the beginning, where it requests nothing more; paging down follows
// the end again.
func TestTranscriptPageReadsBack(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[1]
	records := make([]model.Record, 0, 250)
	for i := range 250 {
		records = append(records, model.Record{ID: fmt.Sprintf("%d.0", i), Kind: model.RecordText, Text: fmt.Sprintf("words %d", i)})
	}
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): records}
	m = pressAll(t, m, "j", "t")
	if tv := m.open.transcript; len(tv.records) != 100 || !tv.following {
		t.Fatalf("the end: %d records, following %v", len(tv.records), tv.following)
	}
	for range 250 {
		if m = pressAll(t, m, "ctrl+b"); m.open.transcript.sel == 0 && m.open.transcript.start == "" {
			break
		}
	}
	if tv := m.open.transcript; len(tv.records) != 250 || tv.records[tv.sel].ID != "0.0" || tv.following {
		t.Fatalf("paged back: %d records, %s selected, following %v", len(tv.records), tv.records[tv.sel].ID, tv.following)
	}
	reads := len(api.transcriptQueries)
	if m = pressAll(t, m, "pgup"); len(api.transcriptQueries) != reads {
		t.Errorf("at the beginning, %d more reads", len(api.transcriptQueries)-reads)
	}
	for range 250 {
		if m = pressAll(t, m, "pgdown"); m.open.transcript.following {
			break
		}
	}
	if tv := m.open.transcript; !tv.following || tv.records[tv.sel].ID != "249.0" {
		t.Errorf("paged down: %s selected, following %v", tv.records[tv.sel].ID, tv.following)
	}
}

// A page on a transcript with no records, or not loaded yet, does nothing.
func TestTranscriptPageWithoutRecords(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[1]
	api.transcripts = map[string][]model.Record{transcriptKey(a.ID, ""): nil}
	m = pressAll(t, m, "j", "t", "ctrl+f", "ctrl+b", "pgdown", "pgup")
	if tv := m.open.transcript; tv.sel != 0 || len(tv.records) != 0 {
		t.Errorf("no records: %d selected of %d", tv.sel, len(tv.records))
	}
}

// What terminals send for ctrl+f and ctrl+b reaches the board as the page
// keys (see TestPalettePagingKeysAsTerminalsSendThem for pgup and pgdown).
func TestPageKeysAsTerminalsSendThem(t *testing.T) {
	for sent, want := range map[string]string{"\x06": "ctrl+f", "\x02": "ctrl+b"} {
		if msgs := decode(t, sent); len(msgs) != 1 || msgs[0].(tea.KeyPressMsg).String() != want {
			t.Errorf("%q: %v, want %s", sent, msgs, want)
		}
	}
}

// While typing, ctrl+f and ctrl+b move the cursor a character, as in every
// field: in Archived's search, where the list stays put, and in the palette,
// where pgdown and pgup still page.
func TestFieldsKeepCtrlFAndCtrlB(t *testing.T) {
	m, _ := archivedModelOf(t, pagedAgents(60), 80, 24)
	if m = press(t, m, "/", "ctrl+f", "pgdown"); m.archived.table.row != 0 || !m.archived.search.typing {
		t.Errorf("ctrl+f and pgdown in Archived's search, empty: row %d, typing %v", m.archived.table.row, m.archived.search.typing)
	}
	m = typeText(t, m, "agent")
	m = typeText(t, press(t, m, "ctrl+b", "ctrl+b"), "x")
	if got := m.archived.search.words(); got != "agexnt" {
		t.Errorf("ctrl+b in Archived's search: %q", got)
	}
	if m = typeText(t, press(t, m, "ctrl+f"), "y"); m.archived.search.words() != "agexnyt" {
		t.Errorf("ctrl+f in Archived's search: %q", m.archived.search.words())
	}

	m = typePalette(t, press(t, boardModel(t, cardFixture(t), 80, 24), ":"), "park")
	if m = typePalette(t, press(t, m, "ctrl+b"), "x"); m.command.query.value() != "parxk" {
		t.Errorf("ctrl+b in the palette: %q", m.command.query.value())
	}
	if m = typePalette(t, press(t, m, "ctrl+f"), "y"); m.command.query.value() != "parxky" {
		t.Errorf("ctrl+f in the palette: %q", m.command.query.value())
	}
}

// The page keys can be rebound: your keys page, the defaults no longer do;
// a default page key given to a binding where nothing pages (the board's
// archived) does that there and pages everywhere else.
func TestPageKeysOfYours(t *testing.T) {
	m, _ := archivedModelOf(t, pagedAgents(60), 80, 24)
	m = withKeys(t, m, yourKeys(map[string][]string{keys.PageDown: {"J"}, keys.PageUp: {"K"}}))
	page := archivedShown(m).end - 1
	if m = press(t, m, "J"); m.archived.table.row != page {
		t.Errorf("J, yours: row %d", m.archived.table.row)
	}
	if m = press(t, m, "ctrl+f", "pgdown"); m.archived.table.row != page {
		t.Errorf("ctrl+f and pgdown, no longer the keys: row %d", m.archived.table.row)
	}
	if m = press(t, m, "K"); m.archived.table.row != page || archivedShown(m).start != 0 {
		t.Errorf("K, yours: row %d, from %d", m.archived.table.row, archivedShown(m).start)
	}

	m = withKeys(t, boardModel(t, cardFixture(t), 80, 24), yourKeys(map[string][]string{keys.Archived: {"ctrl+f"}}))
	if m = press(t, m, "ctrl+f"); !m.archived.open {
		t.Fatal("ctrl+f, yours for Archived, didn't open it")
	}
	if !slices.Contains(m.keys.bindings[slices.IndexFunc(m.keys.bindings, func(b model.Binding) bool { return b.Name == keys.PageDown })].Keys, "ctrl+f") {
		t.Error("the page lost ctrl+f")
	}
}

// Golden page frames: Archived two pages down, each page's bottom row at the
// top of the next; and the keys a page down.
func TestPagesGolden(t *testing.T) {
	m, _ := archivedModelOf(t, pagedAgents(60), 80, 24)
	golden(t, "archived_paged_80x24", press(t, m, "ctrl+f", "ctrl+f"))
	k, _ := tabsModel(t, 80, 24, "?", "ctrl+f", "ctrl+f")
	golden(t, "help_paged_80x24", k)
}
