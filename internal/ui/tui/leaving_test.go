package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const running, parked = 1, 3

// leavingModel is the board of tenAgents on the phone, on its second agent, with a clock
// the test moves.
func leavingModel(t *testing.T, w int) (Model, *fakeAPI, *time.Time) {
	t.Helper()
	f := tenAgents(t)
	actions := make([]string, 0, len(registry()))
	for _, act := range registry() {
		actions = append(actions, act.Name)
	}
	for i := range f.Board.Columns[0].Rows {
		f.Board.Columns[0].Rows[i].Actions = actions
	}
	m, api := apiModel(t, f, w, phoneH)
	now := testNow
	m.clock = func() time.Time { return now }
	return press(t, m, "j"), api, &now
}

func foot(m Model) string {
	lines := frame(m)
	return strings.TrimSpace(lines[len(lines)-1])
}

// acted reports whether m did anything a key on an agent does: opened it, a form or a
// card's fields, or asked the daemon or the terminal for something.
func acted(m Model, cmd tea.Cmd, api *fakeAPI, was int) bool {
	if cmd != nil {
		if timed, ok := cmd().(timedMsg); !ok || timed.d != leaveSaid {
			return true
		}
	}
	return m.open.id != "" || m.overlaid() || len(api.acts) != was
}

// A key pressed right as the selected agent leaves the column does nothing to the next
// one, whichever it is, and says so; the same key acts once the pause is over.
func TestKeysPauseAsTheSelectedAgentLeaves(t *testing.T) {
	names := []string{"enter", "d", "t", "o"}
	m, _, _ := leavingModel(t, phoneW)
	next := m.board.Columns[0].Rows[2]
	for _, act := range m.actions {
		if b, ok := m.keys.binding(act.Name); ok && len(b.Keys) > 0 && slices.Contains(next.Actions, act.Name) && slices.Contains(b.Views, model.KeyViewBoard) {
			names = append(names, b.Keys[0])
		}
	}
	if len(names) < 7 {
		t.Fatalf("only %q to press", names)
	}
	for _, k := range names {
		t.Run(k, func(t *testing.T) {
			m, api, now := leavingModel(t, phoneW)
			gone := m.board.Columns[0].Rows[1]
			api.f = moveAgent(t, api.f, gone.ID, running)
			m = refetched(t, m, api)
			was := len(api.acts)
			for _, after := range []time.Duration{0, time.Second, leavePause - 1} {
				*now = testNow.Add(after)
				got, cmd := pressCmd(t, m, k)
				if acted(got, cmd, api, was) || got.selID != next.ID {
					t.Fatalf("%v after, %s acts on %q", after, k, next.Title)
				}
				if f := foot(got); !strings.Contains(f, "did nothing: “") || !strings.HasSuffix(f, "” went to Running") {
					t.Errorf("it says %q", f)
				}
			}
			*now = testNow.Add(leavePause)
			if got, cmd := pressCmd(t, m, k); !acted(got, cmd, api, was) && len(got.toasts) == 0 {
				t.Errorf("after the pause, %s does nothing", k)
			}
		})
	}
}

// Moving works in the pause and doesn't end it: a key after it does nothing still.
func TestMovingInThePause(t *testing.T) {
	m, api, now := leavingModel(t, phoneW)
	rows := m.board.Columns[0].Rows
	api.f = moveAgent(t, api.f, rows[1].ID, running)
	m = refetched(t, m, api)
	if m = press(t, m, "j"); m.selID != rows[3].ID {
		t.Errorf("j: %q selected", m.selID)
	}
	if got := press(t, m, "d"); got.open.id != "" {
		t.Error("d after j opens an agent in the pause")
	}
	if m = press(t, m, "k", "k"); m.selID != rows[0].ID {
		t.Errorf("k: %q selected", m.selID)
	}
	if m = press(t, m, "l"); m.col != running {
		t.Errorf("l: column %d", m.col)
	}
	for k, open := range map[string]func(Model) bool{
		"2": func(m Model) bool { return m.agentsView.open },
		"?": func(m Model) bool { return m.help.open },
		"/": func(m Model) bool { return m.search.typing },
		"a": func(m Model) bool { return m.archived.open },
	} {
		if !open(press(t, m, k)) {
			t.Errorf("%s does nothing in the pause", k)
		}
	}
	*now = testNow.Add(leavePause)
	if m = press(t, m, "h", "d"); m.open.id != rows[0].ID {
		t.Errorf("after the pause, d opened %q", m.open.id)
	}
}

// The last line says what moved until its time is up, or a key after the pause.
func TestSaysWhatMoved(t *testing.T) {
	m, api, now := leavingModel(t, phoneW)
	gone := m.board.Columns[0].Rows[1]
	const long = "a title far longer than any phone is wide"
	api.f.Board.Columns[0].Rows[1].Title = long
	m = refetched(t, m, api)
	hints := foot(m)
	api.f = moveAgent(t, api.f, gone.ID, running)
	m = refetched(t, m, api)
	want := "“a title far longer than any…” went to Running"
	if f := foot(m); f != want {
		t.Errorf("says %q, want %q", f, want)
	}
	golden(t, "narrow_left_48x44", m)
	golden(t, "narrow_left_ignored_48x44", press(t, m, "d"))
	if got := send(t, m, leftMsg{gen: m.left.gen}); strings.Contains(foot(got), "went to") {
		t.Errorf("its time up: %q", foot(got))
	}
	if got := send(t, press(t, m, "d"), leftMsg{gen: m.left.gen}); !strings.Contains(foot(got), "did nothing") {
		t.Errorf("the first one's time up, the second is gone too: %q", foot(got))
	}
	*now = testNow.Add(leavePause)
	if got := press(t, m, "g"); foot(got) != hints {
		t.Errorf("after the pause and a key: %q, want %q", foot(got), hints)
	}
	*now = testNow
	for w := minWidth; w < narrowWidth; w++ {
		for _, m := range []Model{resized(t, m, w, phoneH), resized(t, press(t, m, "d"), w, phoneH)} {
			for i, l := range frame(m) {
				if n := ansi.StringWidth(l); n != w {
					t.Fatalf("%d columns: row %d is %d cells: %q\n%s", w, i, n, l, stripped(m))
				}
			}
		}
	}
}

// An agent that leaves the board, or a kept search, pauses keys as well; one that you
// move away from yourself, one another agent than the selected, a search you type, and
// a wide board don't.
func TestWhatPauses(t *testing.T) {
	drop := func(t *testing.T, f fixture, id string) fixture {
		f = moveAgent(t, f, id, running)
		rows := f.Board.Columns[running].Rows
		f.Board.Columns[running].Rows, f.Board.Columns[running].Count = rows[:len(rows)-1], len(rows)-1
		return f
	}
	for _, tt := range []struct {
		name string
		w    int
		do   func(t *testing.T, m Model, api *fakeAPI) Model
		want string
	}{
		{"left the board", phoneW, func(t *testing.T, m Model, api *fakeAPI) Model {
			api.f = drop(t, api.f, m.selID)
			return refetched(t, m, api)
		}, "left the board"},
		{"parked by you", phoneW, func(t *testing.T, m Model, api *fakeAPI) Model {
			api.f = moveAgent(t, api.f, m.selID, parked)
			return refetched(t, m, api)
		}, "went to Parked"},
		{"another agent", phoneW, func(t *testing.T, m Model, api *fakeAPI) Model {
			api.f = moveAgent(t, api.f, m.board.Columns[0].Rows[0].ID, running)
			return refetched(t, m, api)
		}, ""},
		{"nothing", phoneW, refetched, ""},
		{"your own move", phoneW, func(t *testing.T, m Model, _ *fakeAPI) Model { return press(t, m, "j", "l", "h") }, ""},
		{"new words searched for", phoneW, func(t *testing.T, m Model, api *fakeAPI) Model {
			f := drop(t, api.f, m.selID)
			f.Board.Search = "x"
			m = press(t, m, "/", "x")
			return send(t, m, dataMsg{board: f.Board, search: "x", status: f.Status, at: testNow})
		}, ""},
		{"at 60 columns", narrowWidth, func(t *testing.T, m Model, api *fakeAPI) Model {
			api.f = drop(t, api.f, m.selID)
			return refetched(t, m, api)
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, _ := leavingModel(t, tt.w)
			m = tt.do(t, m, api)
			if m.paused() != (tt.want != "") || !strings.HasSuffix(ansi.Strip(m.leftLine(200)), tt.want) {
				t.Errorf("paused: %v, %q; want %q", m.paused(), m.leftLine(200), tt.want)
			}
		})
	}
}

// Behind a popup or another view the pause waits for the board to show.
func TestPauseWaitsForTheBoard(t *testing.T) {
	for _, tt := range []struct{ name, open, shut string }{
		{"the keys", "?", "esc"},
		{"the palette", "ctrl+k", "esc"},
		{"Agents", "2", "1"},
		{"Archived", "a", "esc"},
		{"the agent's view", "d", "esc"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api, now := leavingModel(t, phoneW)
			gone := m.selID
			m = press(t, m, tt.open)
			if m.narrowBoard() && !m.overlaid() {
				t.Fatalf("%s opened nothing", tt.open)
			}
			api.f = moveAgent(t, api.f, gone, running)
			m = refetched(t, m, api)
			*now = testNow.Add(time.Minute)
			m = press(t, m, tt.shut)
			if !m.paused() || !strings.HasSuffix(foot(m), "went to Running") {
				t.Fatalf("back on the board: paused %v, %q", m.paused(), foot(m))
			}
			if got := press(t, m, "d"); got.open.id != "" {
				t.Error("d opens the next agent")
			}
			*now = now.Add(leavePause)
			if got := press(t, m, "d"); got.open.id == "" || got.open.id == gone {
				t.Errorf("after the pause d opened %q", got.open.id)
			}
		})
	}
	m, api, _ := leavingModel(t, phoneW)
	first := m.selID
	m = press(t, m, "d", "]") // on to the next one, which stays
	api.f = moveAgent(t, api.f, first, running)
	if m = press(t, refetched(t, m, api), "esc"); m.paused() {
		t.Error("back from an agent you stepped to, still there, keys pause")
	}
}

// A second tap doesn't open the agent that took the place of the one tapped.
func TestTapInThePause(t *testing.T) {
	m, api, now := leavingModel(t, phoneW)
	next := m.board.Columns[0].Rows[2]
	api.f = moveAgent(t, api.f, m.selID, running)
	m = refetched(t, m, api)
	if got := click(t, m, next.Title[:20]); got.open.id != "" || !strings.HasPrefix(foot(got), "The tap did nothing") {
		t.Errorf("a tap opened %q, and says %q", got.open.id, foot(got))
	}
	*now = testNow.Add(leavePause)
	if got := click(t, m, next.Title[:20]); got.open.id != next.ID {
		t.Errorf("after the pause a tap opened %q", got.open.id)
	}
}
