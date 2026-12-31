package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// phoneW and phoneH are a phone's size with its keyboard up.
const phoneW, phoneH = 48, 44

func resized(t *testing.T, m Model, w, h int) Model {
	t.Helper()
	return send(t, m, tea.WindowSizeMsg{Width: w, Height: h})
}

// frame is m's frame, its styling stripped, a line each.
func frame(m Model) []string { return strings.Split(stripped(m), "\n") }

// narrowFixture is ten agents, nine of them in Needs you, with one of each thing a
// card has to fit: a long title, wide characters, the chief's mark, a host, and one
// asleep.
func narrowFixture(t *testing.T) fixture {
	t.Helper()
	f := tenAgents(t)
	rows := f.Board.Columns[0].Rows
	rows[0].Title = "a title far longer than any phone is wide, which goes on and on past the edge of it"
	rows[1].Title = "导入书签存档的夜间任务和它的所有后续工作以及更多"
	rows[2].Task = "t-1"
	rows[3].Host, rows[3].Detail = "box", "approve Bash: go test -race ./... and then push it all"
	rows[4].Host, rows[4].Machine = "a-host-with-a-long-name", model.MachineAsleep
	return f
}

func TestNarrowGolden(t *testing.T) {
	zen := func(f fixture, w, h int) Model { m, _ := zenModel(t, f, w, h); return m }
	mixed := func(w, h int) Model { return boardModel(t, loadFixture(t, "mixed"), w, h) }
	for name, m := range map[string]Model{
		"narrow_zen_48x44":          zen(narrowFixture(t), phoneW, phoneH),
		"narrow_full_48x44":         boardModel(t, narrowFixture(t), phoneW, phoneH),
		"narrow_short_48x18":        press(t, zen(narrowFixture(t), phoneW, 18), "j", "j"),
		"narrow_least_40x8":         press(t, zen(narrowFixture(t), minWidth, minHeight), "j", "j", "j", "j"),
		"narrow_waiting_48x24":      press(t, mixed(phoneW, 24), "l", "l"),
		"narrow_empty_48x24":        boardModel(t, empty(t), phoneW, 24),
		"narrow_disconnected_48x24": send(t, mixed(phoneW, 24), disconnectedMsg{err: "EOF", at: testNow.Add(30 * time.Second)}),
		"narrow_typing_48x24":       press(t, mixed(phoneW, 24), "/", "r", "e"),
	} {
		t.Run(name, func(t *testing.T) { golden(t, name, m) })
	}
}

// One column shows at a time, the arrows (and h and l) going to the next and
// stopping at the ends, each column keeping its own selection.
func TestNarrowMovesBetweenColumns(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH)
	m = press(t, m, "left")
	for _, step := range []struct {
		key       string
		col       int
		shows     string
		notShowns []string
	}{
		{"down", 0, "fix token refresh race", []string{"ingest pipeline perf", "curio M5 review"}},
		{"right", 1, "ingest pipeline perf", []string{"fix token refresh race", "curio M5 review"}},
		{"l", 2, "curio M5 review", []string{"fix token refresh race", "ingest pipeline perf"}},
		{"right", 3, "", []string{"fix token refresh race", "ingest pipeline perf", "curio M5 review"}},
		{"right", 3, "", nil},
		{"left", 2, "curio M5 review", nil},
		{"h", 1, "ingest pipeline perf", nil},
		{"left", 0, "fix token refresh race", nil},
	} {
		m = press(t, m, step.key)
		got := stripped(m)
		if m.col != step.col || !strings.Contains(got, step.shows) || slices.ContainsFunc(step.notShowns, func(s string) bool { return strings.Contains(got, s) }) {
			t.Fatalf("after %s: column %d, want %d, with %q and none of %q:\n%s", step.key, m.col, step.col, step.shows, step.notShowns, got)
		}
		for _, name := range []string{"Needs you 5", "Running 3", "Waiting 2", "Parked 2"} {
			if !strings.Contains(got, name) {
				t.Errorf("after %s the strip lacks %q", step.key, name)
			}
		}
	}
	if m.rows[0] != 1 {
		t.Errorf("Needs you came back on row %d, want 1", m.rows[0])
	}
}

// However far down the selection is, its card is whole on screen, and the rows
// over and under the cards count the rest.
func TestNarrowScrolls(t *testing.T) {
	f := narrowFixture(t)
	for i := range f.Board.Columns[0].Rows {
		f.Board.Columns[0].Rows[i].Title = fmt.Sprintf("agent %02d", i)
	}
	n := len(f.Board.Columns[0].Rows)
	for _, h := range []int{minHeight, 12, 18, 23, 24, 30, phoneH} {
		for _, zen := range []bool{true, false} {
			m := boardModel(t, f, phoneW, h)
			if zen {
				m, _ = zenModel(t, f, phoneW, h)
			}
			for i, k := range slices.Concat(slices.Repeat([]string{"down"}, n), slices.Repeat([]string{"up"}, n), []string{"G", "g", "!", "!"}) {
				if i > 0 {
					m = press(t, m, k)
				}
				got := stripped(m)
				a, _ := m.selected()
				if !strings.Contains(got, a.Title) || !strings.Contains(got, ansi.Truncate(a.Detail, 12, "")) {
					t.Fatalf("%d rows, zen %v, after %d keys: %q isn't whole:\n%s", h, zen, i, a.Title, got)
				}
				shown, over, under := strings.Count(got, "agent "), 0, 0
				for _, l := range frame(m) {
					_, _ = fmt.Sscanf(strings.TrimSpace(l), "▲ %d more", &over)
					_, _ = fmt.Sscanf(strings.TrimSpace(l), "▼ %d more", &under)
				}
				if shown+over+under != n {
					t.Fatalf("%d rows, zen %v, after %d keys: %d shown, %d over and %d under of %d:\n%s", h, zen, i, shown, over, under, n, got)
				}
			}
		}
	}
}

// The phone, its keyboard up, has the cards, all nine of them in zen; a screen
// under 24 rows has two lines an agent. Each says how long it has been so.
func TestNarrowCards(t *testing.T) {
	for _, tt := range []struct {
		h     int
		zen   bool
		want  density
		shown int
	}{
		{phoneH, true, zenCards, 9},
		{phoneH, false, framedCards, 7},
		{24, true, zenCards, 4},
		{23, true, barCards, 9},
		{23, false, barCards, 9},
		{18, true, barCards, 7},
	} {
		m := boardModel(t, tenAgents(t), phoneW, tt.h)
		if tt.zen {
			m, _ = zenModel(t, tenAgents(t), phoneW, tt.h)
		}
		got := stripped(m)
		if d, _ := m.density(); d != tt.want {
			t.Errorf("%d rows, zen %v: density %d, want %d", tt.h, tt.zen, d, tt.want)
		}
		if n := strings.Count(got, "◆ "); n != tt.shown {
			t.Errorf("%d rows, zen %v: %d agents, want %d:\n%s", tt.h, tt.zen, n, tt.shown, got)
		}
		for i, since := range []string{"3m", "10m", "17m", "24m"} {
			if l := frame(m)[cellRow(t, m, m.board.Columns[0].Rows[i].Title[:12])]; !strings.Contains(l, " "+since+" ") {
				t.Errorf("%d rows, zen %v: %q lacks %s", tt.h, tt.zen, l, since)
			}
		}
	}
}

func cellRow(t *testing.T, m Model, text string) int {
	t.Helper()
	_, y := cellOf(t, m, text)
	return y
}

func TestNarrowEmptyColumns(t *testing.T) {
	m := boardModel(t, tenAgents(t), phoneW, phoneH)
	for _, says := range []string{"nothing waiting", "nothing parked"} {
		for !strings.Contains(stripped(m), says) {
			if m.col == len(m.board.Columns)-1 {
				t.Fatalf("no column says %q", says)
			}
			m = press(t, m, "right")
		}
		if got := stripped(press(t, m, "down", "enter", "d", "D")); !strings.Contains(got, says) {
			t.Errorf("%q went as keys were pressed:\n%s", says, got)
		}
	}
	m = boardModel(t, empty(t), phoneW, 24)
	words := strings.Join(strings.Fields(stripped(m)), " ")
	for _, want := range []string{"nothing needs you", "Start claude in any terminal, and it shows up here.", "goes on when you close the terminal."} {
		if !strings.Contains(words, want) {
			t.Errorf("an empty board lacks %q:\n%s", want, stripped(m))
		}
	}
}

// Everything the wide board's bars say, the narrow board says somewhere.
func TestNarrowNotices(t *testing.T) {
	mixed := func(t *testing.T) Model { return boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH) }
	tests := []struct {
		name string
		make func(t *testing.T) Model
		want []string
	}{
		{"disconnected", func(t *testing.T) Model {
			return send(t, mixed(t), disconnectedMsg{err: "EOF", at: testNow.Add(30 * time.Second)})
		}, []string{"showing the board as of 12:00:00", "⚠ disconnected · retrying"}},
		{"an old build", func(t *testing.T) Model {
			m := mixed(t)
			m.outdated = func(model.DaemonInfo) bool { return true }
			return run(t, m, m.fetchCmd())
		}, []string{"attn was upgraded · reopens by itself"}},
		{"usage, in full", mixed, []string{"claude 5h 61% resets in 2 hrs  7d 34%"}},
		{"usage near a limit, in zen", func(t *testing.T) Model {
			m, _ := zenModel(t, withUsage(t, window(82, testNow.Add(2*time.Hour)), window(34, testNow.Add(48*time.Hour))), phoneW, phoneH)
			return m
		}, []string{"claude 5h 82% resets in 2 hrs  7d 34%"}},
		{"the ask for a star", func(t *testing.T) Model {
			m, _, _ := askingModel(t, phoneW, phoneH)
			return m
		}, []string{"★ if attn helps, a star helps it", "star ↗"}},
		{"agents attn can't tell of", func(t *testing.T) Model { return boardModel(t, loadFixture(t, "degraded"), phoneW, phoneH) },
			[]string{"⚠ 1 of 12 agents unknown"}},
		{"a failed fetch", func(t *testing.T) Model {
			m := mixed(t)
			m.fetchErr = "the daemon said no, and went on to say so at some length"
			return m
		}, []string{"⚠ the daemon said no"}},
		{"connecting", func(t *testing.T) Model {
			return resized(t, newModel(t.Context(), &fakeAPI{}, nil, &fakeOpener{}, func() time.Time { return testNow }), phoneW, phoneH)
		}, []string{"loading the board…", "connecting…"}},
		{"setup", func(t *testing.T) Model {
			m := mixed(t)
			m.setup.glance = model.SetupGlance{Newest: "9.9.9"}
			return m
		}, []string{"attn 9.9.9 is out: attn upgrade"}},
		{"the chief's news", func(t *testing.T) Model {
			m := mixed(t)
			m.chief.Says, m.chief.Proposals = []model.ChiefSays{{Text: "done", At: testNow}}, &model.ChiefProposals{Open: 3}
			return m
		}, []string{chiefHasNews, "◇ 3 proposals"}},
		{"disconnected, with a kept search", func(t *testing.T) Model {
			m := press(t, mixed(t), "/", "a", "t", "l", "a", "s", "enter")
			return send(t, m, disconnectedMsg{err: "EOF", at: testNow.Add(30 * time.Second)})
		}, []string{"/atlas · as of 12:00:00"}},
		{"a long kept search, and the chief's news", func(t *testing.T) Model {
			m := press(t, mixed(t), append(append([]string{"/"}, strings.Split("tokenrefreshrace", "")...), "enter")...)
			m.board.Search = "tokenrefreshrace"
			m.chief.Says = []model.ChiefSays{{Text: "done", At: testNow}}
			return m
		}, []string{"/token", " chief "}},
		{"a kept search", func(t *testing.T) Model {
			m := press(t, mixed(t), "/", "a", "t", "l", "a", "s", "enter")
			m.board.Search = "atlas"
			return m
		}, []string{"/atlas · 12 of 12 match"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.make(t)
			for _, want := range tt.want {
				if got := stripped(m); !strings.Contains(got, want) {
					t.Errorf("no %q:\n%s", want, got)
				}
			}
			sweep(t, m)
		})
	}
}

// sweep draws m at every narrow width, on short screens and tall, at each column:
// always as many rows as the screen has, each exactly as wide.
func sweep(t *testing.T, m Model) {
	t.Helper()
	for w := minWidth; w < narrowWidth; w++ {
		for _, h := range []int{minHeight, 12, 23, 24, phoneH} {
			m := resized(t, m, w, h)
			for col := range max(len(m.board.Columns), 1) {
				if col > 0 && h != 12 && h != 24 {
					break
				}
				m.col = col
				m.track()
				lines := frame(m)
				if len(lines) != h {
					t.Fatalf("%dx%d, column %d: %d rows", w, h, col, len(lines))
				}
				for i, l := range lines {
					if n := ansi.StringWidth(l); n != w {
						t.Fatalf("%dx%d, column %d: row %d is %d cells: %q", w, h, col, i, n, l)
					}
				}
			}
		}
	}
}

func TestNarrowSweep(t *testing.T) {
	many := narrowFixture(t)
	for i := range many.Board.Columns {
		many.Board.Columns[i].Count, many.Board.Columns[i].Matching = 1234, 567
	}
	searched := many
	searched.Board.Search = "x"
	for name, f := range map[string]fixture{
		"narrow": narrowFixture(t), "hostile": loadFixture(t, "hostile"), "mixed": loadFixture(t, "mixed"), "empty": empty(t),
		"many": many, "searched": searched,
	} {
		t.Run(name, func(t *testing.T) {
			sweep(t, boardModel(t, f, phoneW, phoneH))
			zen, _ := zenModel(t, f, phoneW, phoneH)
			sweep(t, zen)
			sweep(t, press(t, zen, "/", "r", "e"))
		})
	}
}

// Crossing 60 columns either way, on any column and in either view, keeps the
// agent selected and shows it.
func TestCrossingNarrowKeepsTheSelection(t *testing.T) {
	for _, keysTo := range [][]string{{}, {"j", "j", "j", "j", "j", "j"}, {"G"}, {"l"}} {
		for _, zen := range []bool{true, false} {
			m := boardModel(t, tenAgents(t), 100, phoneH)
			if zen {
				m, _ = zenModel(t, tenAgents(t), 100, phoneH)
			}
			m = press(t, m, keysTo...)
			want := m.selID
			for _, size := range [][2]int{{60, phoneH}, {59, phoneH}, {60, phoneH}, {phoneW, 18}, {100, 30}, {40, 8}, {120, 32}, {59, 24}} {
				m = resized(t, m, size[0], size[1])
				a, _ := m.selected()
				// Beside the others a column cuts titles short.
				if got := stripped(m); m.selID != want || a.ID != want || !strings.Contains(got, a.Title[:2]) {
					t.Fatalf("after %q at %v: %q selected, want %q:\n%s", keysTo, size, m.selID, want, got)
				}
				if sides := strings.Contains(stripped(m), "NEED"); sides != (size[0] >= narrowWidth) {
					t.Errorf("at %v: columns side by side %v", size, sides)
				}
			}
		}
	}
}

// The board is as you left it once you come back from an agent's view, what came
// meanwhile included.
func TestNarrowKeepsItsScroll(t *testing.T) {
	m, api := zenModel(t, tenAgents(t), phoneW, 24)
	m = press(t, m, "G", "k", "k")
	before := stripped(m)
	m = press(t, m, "d")
	m = refetched(t, m, api)
	if got := stripped(press(t, m, "esc")); got != before {
		t.Errorf("back from an agent:\n%s\nwant\n%s", got, before)
	}
}

// moveAgent is f with agent id at the end of column to.
func moveAgent(t *testing.T, f fixture, id string, to int) fixture {
	t.Helper()
	columns := slices.Clone(f.Board.Columns)
	var moving []model.Agent
	for i := range columns {
		var stays []model.Agent
		for _, a := range columns[i].Rows {
			if a.ID == id {
				moving = append(moving, a)
			} else {
				stays = append(stays, a)
			}
		}
		columns[i].Rows, columns[i].Count = stays, len(stays)
	}
	if len(moving) != 1 {
		t.Fatalf("%d agents %q", len(moving), id)
	}
	columns[to].Rows = append(columns[to].Rows, moving[0])
	columns[to].Count++
	f.Board.Columns = columns
	return f
}

// The narrow board stays on its column as the selected agent moves to another,
// selecting the next agent still there, else the one before; the wide one goes with
// the agent.
func TestNarrowStaysInItsColumn(t *testing.T) {
	const parked = 3
	f := tenAgents(t)
	needs := f.Board.Columns[0].Rows
	last := len(needs) - 1
	id := func(i int) string { return needs[i].ID }
	for _, tt := range []struct {
		name  string
		w     int
		at    int
		moved []int // the agents that move to Parked, in one refetch
		col   int
		want  string
	}{
		{"the first", phoneW, 0, []int{0}, 0, id(1)},
		{"one between", phoneW, 3, []int{3}, 0, id(4)},
		{"with those before it", phoneW, 3, []int{0, 1, 3}, 0, id(4)},
		{"with the next", phoneW, 3, []int{3, 4}, 0, id(5)},
		{"the last", phoneW, last, []int{last}, 0, id(last - 1)},
		{"every one", phoneW, 1, []int{0, 1, 2, 3, 4, 5, 6, 7, 8}, 0, ""},
		{"another than the selected", phoneW, 3, []int{0}, 0, id(3)},
		{"at 59 columns", narrowWidth - 1, 3, []int{3}, 0, id(4)},
		{"at 60 columns", narrowWidth, 3, []int{3}, parked, id(3)},
		{"on a wide board", 120, 3, []int{3}, parked, id(3)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := apiModel(t, f, tt.w, phoneH)
			m = press(t, m, slices.Repeat([]string{"j"}, tt.at)...)
			for _, i := range tt.moved {
				api.f = moveAgent(t, api.f, id(i), parked)
			}
			m = refetched(t, m, api)
			if m.col != tt.col || m.selID != tt.want {
				t.Fatalf("column %d, %q selected; want %d, %q", m.col, m.selID, tt.col, tt.want)
			}
			if a, _ := m.selected(); a.ID != tt.want {
				t.Errorf("the card selected is %q's, want %q's", a.ID, tt.want)
			}
			if tt.want == "" && !strings.Contains(stripped(m), "nothing needs you") {
				t.Errorf("the column left empty doesn't say so:\n%s", stripped(m))
			}
		})
	}
}

// An agent that wasn't in the column shown is one you went to: brought back from
// Archived, say, the board goes to it.
func TestNarrowGoesToAnAgentBroughtBack(t *testing.T) {
	m, api := apiModel(t, tenAgents(t), phoneW, phoneH)
	back := api.f.Board.Columns[0].Rows[2]
	back.ID = "a-00000000beef"
	m.broughtBack(back, "back")
	columns := slices.Clone(api.f.Board.Columns)
	columns[3].Rows = append(slices.Clone(columns[3].Rows), back)
	api.f.Board.Columns = columns
	if m = refetched(t, m, api); m.col != 3 || m.selID != back.ID {
		t.Errorf("column %d, %q selected", m.col, m.selID)
	}
}

// Back from an agent's view, the narrow board shows the column the agent was in as you
// opened it: on the agent where it still is, on another once it has moved.
func TestNarrowBackFromAnAgentThatMoved(t *testing.T) {
	f := tenAgents(t)
	needs := f.Board.Columns[0].Rows
	for _, tt := range []struct {
		name  string
		w     int
		keys  []string
		moves string
		col   int
		want  string
	}{
		{"the one selected moved", phoneW, []string{"j", "d"}, needs[1].ID, 0, needs[2].ID},
		{"one stepped to moved", phoneW, []string{"j", "d", "]"}, needs[2].ID, 0, needs[1].ID},
		{"one stepped to stayed", phoneW, []string{"j", "d", "]"}, needs[1].ID, 0, needs[2].ID},
		{"stepped to another column", phoneW, []string{"G", "d", "]"}, needs[0].ID, 1, f.Board.Columns[1].Rows[0].ID},
		{"wide", 120, []string{"j", "d"}, needs[1].ID, 3, needs[1].ID},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := apiModel(t, f, tt.w, phoneH)
			m = press(t, m, tt.keys...)
			api.f = moveAgent(t, api.f, tt.moves, 3)
			m = press(t, refetched(t, m, api), "esc")
			if m.open.id != "" || m.col != tt.col || m.selID != tt.want {
				t.Errorf("%q open, column %d, %q selected; want column %d, %q", m.open.id, m.col, m.selID, tt.col, tt.want)
			}
		})
	}
}

// A tap goes to the column named there, or the nearest; on a card it selects it, and
// on the selected one opens it. It needs no setting, but mouse: off keeps it off, and
// so does a wide screen.
func TestNarrowTaps(t *testing.T) {
	for _, h := range []int{18, phoneH} {
		m, _ := tabsModel(t, phoneW, h)
		if m.View().MouseMode != tea.MouseModeCellMotion {
			t.Fatal("the narrow board doesn't take the mouse")
		}
		if m = click(t, m, "Waiting"); m.col != 2 {
			t.Errorf("%d rows: a tap on Waiting: column %d", h, m.col)
		}
		x, y := cellOf(t, m, "Running")
		next, _ := m.Update(tea.MouseClickMsg{X: x - 1, Y: y, Button: tea.MouseLeft})
		if m = next.(Model); m.col != 1 {
			t.Errorf("%d rows: a tap beside Running: column %d", h, m.col)
		}
		m = click(t, m, "Needs you")
		title := m.board.Columns[0].Rows[2].Title
		if m = click(t, m, title); m.rows[0] != 2 || m.open.id != "" {
			t.Errorf("%d rows: a tap on the third card: row %d, open %q", h, m.rows[0], m.open.id)
		}
		if m = wheel(t, m, 5, h/2, tea.MouseWheelUp); m.col != 0 || m.rows[0] != 1 {
			t.Errorf("%d rows: the wheel: column %d, row %d", h, m.col, m.rows[0])
		}
		m = click(t, m, title)
		if m = click(t, m, title); m.open.id != m.board.Columns[0].Rows[2].ID {
			t.Errorf("%d rows: a second tap: open %q", h, m.open.id)
		}
		if m.View().MouseMode != tea.MouseModeCellMotion {
			t.Error("an agent's page doesn't take the mouse")
		}
	}
	m := boardModel(t, loadFixture(t, "mixed"), phoneW, phoneH)
	if press(t, m, "?").View().MouseMode != tea.MouseModeCellMotion {
		t.Error("the keys don't take the mouse")
	}
	if resized(t, m, narrowWidth, phoneH).View().MouseMode != tea.MouseModeNone {
		t.Error("the wide board takes the mouse")
	}
	off := withMouse(m, model.MouseOff)
	x, y := cellOf(t, off, "Waiting")
	if next, _ := off.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}); off.View().MouseMode != tea.MouseModeNone || next.(Model).col != 0 {
		t.Error("mouse: off, and a tap acts")
	}
}

// A tap on a toast isn't for the card behind it.
func TestNarrowTapOnAToast(t *testing.T) {
	m, _ := zenModel(t, tenAgents(t), phoneW, 40) // the last card ends at the foot
	m = press(t, m, "G")
	m.toasts = []toast{{kind: toastErr, text: "Couldn't do that"}}
	x, y := cellOf(t, m, "Couldn't do that")
	for _, at := range []int{y - 1, y, y + 1} {
		next, _ := m.Update(tea.MouseClickMsg{X: x, Y: at, Button: tea.MouseLeft})
		if got := next.(Model); got.open.id != "" || got.selID != m.selID {
			t.Errorf("a tap on row %d of the toast: %q open, %q selected", at-y, got.open.id, got.selID)
		}
	}
}

// Each column's name on the strip gives way in order: whole, its first word, the
// shown one's alone.
func TestStripNarrows(t *testing.T) {
	f := loadFixture(t, "mixed")
	m := boardModel(t, f, phoneW, phoneH)
	for i, c := range []int{5, 3, 2, 2} {
		m.board.Columns[i].Count = c
	}
	for w, want := range map[int]string{
		59: "Needs you 5     Running 3     Waiting 2     Parked 2",
		46: "Needs you 5   Running 3   Waiting 2   Parked 2",
		42: "Needs 5   Running 3   Waiting 2   Parked 2",
		38: "Needs 5 Running 3 Waiting 2 Parked 2",
		30: "Needs you 5   ● 3   ◌ 2   ‖ 2",
		20: "Needs 5 ● 3 ◌ 2 ‖ 2",
	} {
		if got := strings.TrimRight(ansi.Strip(m.strip(w, 1)[0]), " "); got != want {
			t.Errorf("in %d cells: %q, want %q", w, got, want)
		}
	}
}
