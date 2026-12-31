package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// slimScreen is a screen with a table, what each row starts with, first to last, and
// how a tap on the selected row shows that it opened, or "" where it does nothing.
type slimScreen struct {
	name  string
	at    func(t *testing.T, w, h int) Model
	rows  []string
	opens string
}

func slimScreens() []slimScreen {
	titlesOf := func(agents []model.Agent) (out []string) {
		for _, a := range agents {
			out = append(out, ansi.Truncate(a.Title, 9, ""))
		}
		return out
	}
	return []slimScreen{
		{name: "agents", rows: nil, opens: "agent", at: func(t *testing.T, w, h int) Model {
			m, _ := zenModel(t, narrowFixture(t), w, h)
			return press(t, m, "2")
		}},
		{name: "hosts", rows: []string{"local", "box", "lab", "gpu", "edge", "fresh", "ci", "vm"}, opens: "hosts › local", at: func(t *testing.T, w, h int) Model {
			m, _ := hostsModel(t, w, h, true)
			return switchBy(t, m, "3")
		}},
		{name: "host_agents", rows: []string{"M5 weekly", "ingest pi"}, opens: "agent", at: func(t *testing.T, w, h int) Model {
			m, _ := hostsModel(t, w, h, true)
			return switchBy(t, onHost(t, switchBy(t, m, "3"), "box"), "enter")
		}},
		{name: "archived", rows: titlesOf(archivedAgents()), opens: "agent", at: func(t *testing.T, w, h int) Model {
			m, _ := archivedModelOf(t, withCards(archivedAgents()), w, h)
			return m
		}},
		{name: "search", opens: "conversation", at: func(t *testing.T, w, h int) Model {
			m, _ := foundCommas(t, w, h)
			return m
		}},
		{name: "library", opens: "library", rows: []string{"Comments", "everything", "no-heading", "Scope", "Large fea", "Status up", "Success c"}, at: func(t *testing.T, w, h int) Model {
			m, _ := libraryModel(t, linkless(t, libraryFiles(t)), w, h)
			return m
		}},
		{name: "memory", rows: []string{"its CI ne", "prefers s", "(forgotte", "the canar"}, at: func(t *testing.T, w, h int) Model {
			m, _ := memoryModel(t, w, h)
			return m
		}},
		{name: "conversations", opens: "conversation", rows: []string{"3 ", "2 ", "1 "}, at: func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, "d", "3")
			return m
		}},
		{name: "events", rows: []string{"active", "needs you", "running", "you edite", "paused", "a new con", "attn foun"}, at: func(t *testing.T, w, h int) Model {
			m, _ := tabsModel(t, w, h, "d", "4")
			return m
		}},
		{name: "background", opens: "its page", at: func(t *testing.T, w, h int) Model {
			m, _ := workModel(t, w, h, "d", "5")
			return m
		}},
	}
}

// slimBar is the line of the selected row in m's frame.
func slimBar(m Model) (row int, line string) {
	for i, l := range frame(m) {
		if strings.Contains(l, "│▌ ") || strings.HasPrefix(l, " ▌ ") {
			return i, l
		}
	}
	return -1, ""
}

// Every table at the size of the phone, and three of them on short screens.
func TestSlimTableGolden(t *testing.T) {
	for _, s := range slimScreens() {
		sizes := [][2]int{{phoneW, phoneH}}
		if slices.Contains([]string{"agents", "hosts", "events"}, s.name) {
			sizes = append(sizes, [2]int{phoneW, 18}, [2]int{minWidth, minHeight})
		}
		for _, size := range sizes {
			name := fmt.Sprintf("narrow_%s_%dx%d", s.name, size[0], size[1])
			t.Run(name, func(t *testing.T) { golden(t, name, press(t, s.at(t, size[0], size[1]), "j")) })
		}
	}
	u, _ := archivedModelOf(t, unexited(), phoneW, 30)
	golden(t, "narrow_archived_not_exited_48x30", u)
	none, _ := archivedModelOf(t, nil, phoneW, 24)
	golden(t, "narrow_archived_none_48x24", none)
	m, _ := zenModel(t, narrowFixture(t), phoneW, 24)
	golden(t, "narrow_agents_none_48x24", press(t, m, "2", "/", "z", "z", "enter"))
	golden(t, "narrow_agents_typing_48x24", press(t, m, "2", "/", "r", "e"))
	golden(t, "narrow_agents_sorted_48x24", press(t, m, "2", "T"))
	golden(t, "narrow_host_details_48x44", switchBy(t, onHost(t, slimScreens()[1].at(t, phoneW, phoneH), "lab"), "d"))
}

// At every narrow width and height, each row is a line that fits, the selected one in
// view wherever the keys take it, and what is out of sight counted.
func TestSlimTableSweep(t *testing.T) {
	for _, s := range slimScreens() {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			m := s.at(t, phoneW, phoneH)
			for w := minWidth; w < narrowWidth; w++ {
				for _, h := range []int{minHeight, 9, 10, 12, 15, 18, 22, 23, 24, 30, phoneH, 70} {
					m := press(t, resized(t, m, w, h), "g")
					keys := append(slices.Repeat([]string{"j"}, 10), "g", "G", "ctrl+b", "ctrl+f", "k")
					if w%5 != 0 {
						keys = []string{"j", "G"}
					}
					for i, k := range append([]string{""}, keys...) {
						if k != "" {
							m = press(t, m, k)
						}
						lines := frame(m)
						if len(lines) != h {
							t.Fatalf("%dx%d: %d rows", w, h, len(lines))
						}
						for i, l := range lines {
							if n := ansi.StringWidth(l); n > w {
								t.Fatalf("%dx%d: row %d is %d cells: %q", w, h, i, n, l)
							}
						}
						_, bar := slimBar(m)
						if bar == "" {
							t.Fatalf("%dx%d, after %d keys, %s: no row selected in view:\n%s", w, h, i, k, stripped(m))
						}
						if i < len(s.rows) && (k == "" || k == "j") && !strings.Contains(bar, s.rows[i]) {
							t.Fatalf("%dx%d, after %d down: %q selected, want %q:\n%s", w, h, i, bar, s.rows[i], stripped(m))
						}
					}
				}
			}
		})
	}
}

// The rows over and under those shown, and those, are all there are, and moving
// through them leaves the rule over the panel where it is.
func TestSlimTableCounts(t *testing.T) {
	const n = 60
	f := tenAgents(t)
	rows := f.Board.Columns[0].Rows
	one := rows[0]
	rows = nil
	for i := range n {
		a := one
		a.ID, a.Title, a.Detail = fmt.Sprintf("a-%02d", i), fmt.Sprintf("agent %02d", i), strings.Repeat("word ", i)
		rows = append(rows, a)
	}
	f.Board.Columns[0].Rows, f.Board.Columns[0].Count = rows, n
	for i := range f.Board.Columns[1:] {
		f.Board.Columns[i+1].Rows, f.Board.Columns[i+1].Count = nil, 0
	}
	f.Board.Counts = model.Counts{Total: n, NeedsYou: n}
	for _, h := range []int{minHeight, 12, 18, 24, phoneH} {
		m := press(t, boardModel(t, f, phoneW, h), "2")
		ruleAt := func(m Model) int {
			return slices.IndexFunc(frame(m), func(l string) bool { return strings.Contains(l, "├") })
		}
		was := ruleAt(m)
		for i, k := range slices.Concat(slices.Repeat([]string{"j"}, n), slices.Repeat([]string{"ctrl+b"}, 3), []string{"ctrl+f", "g", "G"}) {
			m = press(t, m, k)
			shown, over, under := 0, 0, 0
			for _, l := range frame(m)[:max(ruleAt(m), 0)+(h-1)*min(1, max(-ruleAt(m), 0))] {
				if strings.Contains(l, " ◆ agent ") {
					shown++
				}
				l = strings.Trim(l, "│ ")
				_, _ = fmt.Sscanf(l, "▲ %d more", &over)
				_, _ = fmt.Sscanf(l, "▼ %d more", &under)
			}
			if at := m.agentsView.table.start; at != over && over+at > 1 {
				t.Fatalf("%d rows, after %d keys: it scrolled to row %d, and %d are over those shown", h, i+1, at, over)
			}
			if shown+over+under != n || ruleAt(m) != was {
				t.Fatalf("%d rows, after %d keys: %d shown, %d over, %d under of %d, the rule on %d, was on %d:\n%s", h, i+1, shown, over, under, n, ruleAt(m), was, stripped(m))
			}
		}
	}
}

// A page is the rows a slim table shows, in a tab's list too: none is skipped.
func TestSlimTablePages(t *testing.T) {
	const n = 80
	m, _ := tabsModel(t, phoneW, phoneH, "d", "4")
	one := m.open.events.list[0]
	m.open.events.list = nil
	for i := range n {
		e := one
		e.Seq, e.Summary = int64(n-i), fmt.Sprintf("event %02d", i)
		m.open.events.list = append(m.open.events.list, e)
	}
	for _, h := range []int{14, 18, 24, phoneH} {
		m := press(t, resized(t, m, phoneW, h), "g")
		seen := map[int]bool{}
		for range n {
			first, last := n, 0
			for _, l := range frame(m) {
				if i := strings.Index(l, "event "); i >= 0 {
					var at int
					_, _ = fmt.Sscanf(l[i:], "event %d", &at)
					seen[at], first, last = true, min(first, at), max(last, at)
				}
			}
			if first > 1 && m.open.events.start != first {
				t.Fatalf("%d rows: it scrolled to %d, and shows from %d:\n%s", h, m.open.events.start, first, stripped(m))
			}
			if last == n-1 {
				break
			}
			m = press(t, m, "ctrl+f")
		}
		if len(seen) != n {
			t.Errorf("%d rows: paging showed %d of %d", h, len(seen), n)
		}
	}
}

// The panel has what the row leaves out, whole: a long title, and each column by name;
// a screen under 24 rows keeps the first of them, one shorter still a line, and the
// shortest none.
func TestSlimPanel(t *testing.T) {
	at := func(h int) string {
		m, _ := zenModel(t, narrowFixture(t), phoneW, h)
		return stripped(press(t, m, "2", "j", "j", "j"))
	}
	for _, tt := range []struct {
		h     int
		has   []string
		lacks []string
	}{
		{phoneH, []string{"why does the token refresh flake on CI", "now      approve Bash: go test -race ./...", "and then push it all", "state    ◆ needs you", "host     box", "folder   atlas-platform-services", "context  41%"}, nil},
		{18, []string{"why does the token refresh flake on CI", "and then push it all", "state"}, []string{"context", "folder"}},
		{14, []string{"now  approve Bash: go test -race ./..."}, []string{"push it all", "state"}},
		{minHeight, nil, []string{"├", "approve Bash"}},
	} {
		got := at(tt.h)
		for _, want := range tt.has {
			if !strings.Contains(got, want) {
				t.Errorf("%d rows: lacks %q:\n%s", tt.h, want, got)
			}
		}
		for _, not := range tt.lacks {
			if strings.Contains(got, not) {
				t.Errorf("%d rows: has %q:\n%s", tt.h, not, got)
			}
		}
	}
}

// A connected host's dot has the color of what is wrong on it.
func TestSlimHostDots(t *testing.T) {
	m, _ := hostsModel(t, phoneW, phoneH, true)
	m = switchBy(t, m, "3")
	for _, r := range m.hostRows().rows {
		dot := m.hostDot(r)
		filled := answers(r.Host)
		if got := strings.Contains(dot, "●"); got != filled {
			t.Errorf("%s: %q", r.Name, dot)
		}
		if ok := dot == fg(m.pal.running).Render("●"); ok != (filled && len(m.hostProblems(r.Host)) == 0) {
			t.Errorf("%s, with %d problems: %q", r.Name, len(m.hostProblems(r.Host)), dot)
		}
	}
}

// From 60 columns the tables are as they were, with the same row selected.
func TestCrossingNarrowKeepsTheRow(t *testing.T) {
	for _, s := range slimScreens() {
		m := press(t, s.at(t, phoneW, phoneH), "j")
		_, was := slimBar(m)
		wide := resized(t, m, narrowWidth, phoneH)
		if strings.Contains(stripped(wide), "├") {
			t.Errorf("%s: a panel at %d columns", s.name, narrowWidth)
		}
		if _, now := slimBar(resized(t, wide, phoneW, phoneH)); now != was {
			t.Errorf("%s: back on %q, was on %q", s.name, now, was)
		}
	}
}

// A tap selects a row, a second opens it, and the wheel moves, with no setting made;
// a tap on the panel does nothing, nor any with mouse: off, nor under an overlay.
func TestSlimTableTaps(t *testing.T) {
	for _, s := range slimScreens() {
		for _, h := range []int{18, phoneH} {
			t.Run(fmt.Sprintf("%s_%d", s.name, h), func(t *testing.T) {
				m := s.at(t, phoneW, h)
				if m.View().MouseMode != tea.MouseModeCellMotion {
					t.Fatal("the table doesn't take the mouse")
				}
				tap := func(m Model, y int) Model {
					next, cmd := m.Update(tea.MouseClickMsg{X: 10, Y: y, Button: tea.MouseLeft})
					return settle(t, next.(Model), cmd)
				}
				first, _ := slimBar(m)
				if y, _ := slimBar(wheel(t, m, 10, first, tea.MouseWheelDown)); y != first+1 {
					t.Errorf("the wheel went to line %d from %d", y, first)
				}
				m = tap(m, first+1)
				if y, _ := slimBar(m); y != first+1 {
					t.Fatalf("a tap on line %d selected line %d:\n%s", first+1, y, stripped(m))
				}
				if got := tap(m, h-3); stripped(got) != stripped(m) {
					t.Errorf("a tap on the panel acts:\n%s", stripped(got))
				}
				if off := withMouse(m, model.MouseOff); off.View().MouseMode != tea.MouseModeNone || stripped(tap(off, first)) != stripped(off) {
					t.Error("mouse: off, and a tap acts")
				}
				if keys := press(t, m, "?"); keys.View().MouseMode != tea.MouseModeCellMotion {
					t.Error("the keys don't take the mouse")
				}
				opened := tap(m, first+1)
				if s.opens == "" {
					if stripped(opened) != stripped(m) {
						t.Errorf("a second tap acts:\n%s", stripped(opened))
					}
					return
				}
				if stripped(opened) == stripped(m) {
					t.Errorf("a second tap does nothing:\n%s", stripped(m))
				}
			})
		}
	}
}

// Memory does nothing with the mouse while it asks whether to forget a note, nor on a
// wide screen.
func TestMemoryMouse(t *testing.T) {
	m, _ := memoryModel(t, phoneW, phoneH)
	asks := press(t, m, "x")
	y, _ := slimBar(asks)
	if got := wheel(t, asks, 10, y, tea.MouseWheelDown); stripped(got) != stripped(asks) {
		t.Error("the wheel moves while it asks")
	}
	if next, _ := asks.Update(tea.MouseClickMsg{X: 10, Y: y + 1, Button: tea.MouseLeft}); stripped(next.(Model)) != stripped(asks) {
		t.Error("a tap acts while it asks")
	}
	wide := withMouse(resized(t, m, 100, phoneH), model.MouseOn)
	if got := wheel(t, wide, 10, y, tea.MouseWheelDown); stripped(got) != stripped(wide) {
		t.Error("the wheel moves on a wide screen")
	}
}
