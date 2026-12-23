package tui

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

var update = flag.Bool("update", false, "rewrite the golden frames in testdata")

// TestGolden renders frames of the board and compares their text, styling
// stripped, with testdata/<name>.golden. Run with -update to rewrite them.
func TestGolden(t *testing.T) {
	cases := []struct {
		name string
		w, h int
		make func(t *testing.T) Model
	}{
		{"mixed_120x32", 120, 32, fixtureModel("mixed")},
		{"mixed_80x24", 80, 24, fixtureModel("mixed")},
		{"crowded_100x24", 100, 24, func(t *testing.T) Model {
			return boardModel(t, crowded(), 100, 24)
		}},
		{"ten_agents_60x24", 60, 24, func(t *testing.T) Model {
			return boardModel(t, tenAgents(t), 60, 24)
		}},
		{"short_100x13", 100, 13, fixtureModel("mixed")},
		{"ten_agents_80x24", 80, 24, func(t *testing.T) Model {
			return boardModel(t, tenAgents(t), 80, 24)
		}},
		{"ten_agents_120x32", 120, 32, func(t *testing.T) Model {
			return boardModel(t, tenAgents(t), 120, 32)
		}},
		{"ten_agents_160x40", 160, 40, func(t *testing.T) Model {
			return boardModel(t, tenAgents(t), 160, 40)
		}},
		{"ten_agents_200x50", 200, 50, func(t *testing.T) Model {
			return boardModel(t, tenAgents(t), 200, 50)
		}},
		{"empty_120x32", 120, 32, func(t *testing.T) Model {
			return boardModel(t, empty(t), 120, 32)
		}},
		{"degraded_120x32", 120, 32, fixtureModel("degraded")},
		{"disconnected_120x32", 120, 32, func(t *testing.T) Model {
			m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
			m = send(t, m, disconnectedMsg{err: "EOF", at: testNow.Add(30 * time.Second)})
			return send(t, m, tickMsg(testNow.Add(10*time.Minute)))
		}},
		{"hostile_100x24", 100, 24, fixtureModel("hostile")},
		{"outdated_80x24", 80, 24, func(t *testing.T) Model {
			m := boardModel(t, loadFixture(t, "mixed"), 80, 24)
			m.outdated = func(model.DaemonInfo) bool { return true }
			return run(t, m, m.fetchCmd())
		}},
		{"selected_l_j_120x32", 120, 32, func(t *testing.T) Model {
			return press(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), "l", "j")
		}},
		{"too_small_39x20", 39, 20, fixtureModel("mixed")},
		{"waiting_on_note_120x32", 120, 32, func(t *testing.T) Model {
			return press(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), "j", "w", "6", "d", "o", "c", "s")
		}},
		{"drop_confirm_100x24", 100, 24, func(t *testing.T) Model {
			return press(t, boardModel(t, loadFixture(t, "mixed"), 100, 24), "X")
		}},
		{"enter_not_permitted_120x32", 120, 32, func(t *testing.T) Model {
			m, _, term := enterModel(t, loadFixture(t, "mixed"), 120, 32)
			term.err = terminal.ErrNotPermitted
			return run(t, m, cmdOf(t, m, "enter"))
		}},
		{"two_harnesses_80x24", 80, 24, func(t *testing.T) Model {
			return boardModel(t, twoHarnesses(t), 80, 24)
		}},
		{"two_harnesses_160x40", 160, 40, func(t *testing.T) Model {
			return boardModel(t, twoHarnesses(t), 160, 40)
		}},
		// The zen view, as a fresh attn opens: the board alone, two-line cards,
		// the zen key as the status bar's only item, then a line card where two
		// lines don't fit; an agent view, Archived and the chief's; and the
		// daemon lost.
		{"zen_mixed_120x32", 120, 32, zenFixture("mixed", nil)},
		{"zen_mixed_80x24", 80, 24, zenFixture("mixed", nil)},
		{"zen_ten_agents_200x50", 200, 50, func(t *testing.T) Model {
			m, _ := zenModel(t, tenAgents(t), 200, 50)
			return m
		}},
		{"zen_short_100x12", 100, 12, zenFixture("mixed", nil)},
		{"zen_short_100x11", 100, 11, zenFixture("mixed", nil)},
		{"zen_agent_120x32", 120, 32, zenFixture("mixed", func(t *testing.T, m Model) Model { return press(t, m, "d") })},
		{"zen_archived_120x32", 120, 32, func(t *testing.T) Model {
			m, api := zenModel(t, cardFixture(t), 120, 32)
			api.archived = archivedAgents()
			m, cmd := pressCmd(t, m, "a")
			return settle(t, m, cmd)
		}},
		{"zen_chief_120x32", 120, 32, zenFixture("mixed", func(_ *testing.T, m Model) Model { return inChief(m) })},
		{"zen_disconnected_120x32", 120, 32, zenFixture("mixed", func(t *testing.T, m Model) Model {
			return send(t, m, disconnectedMsg{err: "EOF", at: testNow.Add(30 * time.Second)})
		})},
		{"toast_120x32", 120, 32, func(t *testing.T) Model {
			m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
			api.result = model.ActionResult{Agent: paused(m.board.Columns[0].Rows[0]), Change: 7}
			m, cmd := pressCmd(t, m, "p")
			return run(t, m, cmd)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.make(t)
			m = send(t, m, tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			checkGolden(t, tc.name, ansi.Strip(m.View().Content))
		})
	}
}

// checkGolden compares a frame's text with testdata/<name>.golden, or with
// -update writes it.
func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	checkTestdata(t, name+".golden", got)
}

// checkTestdata compares got with testdata/<file>, or with -update writes
// it.
func checkTestdata(t *testing.T, file, got string) {
	t.Helper()
	path := filepath.Join("testdata", file)
	if *update {
		if err := os.WriteFile(path, []byte(got+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if diff := lineDiff(strings.TrimSuffix(string(want), "\n"), got); diff != "" {
		t.Errorf("frame differs from %s (run with -update if the change is intended):\n%s", path, diff)
	}
}

func fixtureModel(name string) func(t *testing.T) Model {
	return func(t *testing.T) Model {
		return boardModel(t, loadFixture(t, name), 120, 32)
	}
}

// zenFixture is fixture name's board in the zen view, then transformed by
// then if given.
func zenFixture(name string, then func(t *testing.T, m Model) Model) func(t *testing.T) Model {
	return func(t *testing.T) Model {
		m, _ := zenModel(t, loadFixture(t, name), 120, 32)
		if then != nil {
			m = then(t, m)
		}
		return m
	}
}

// crowded is more agents than fit even as one-line cards at 100×24.
func crowded() fixture {
	needs, running := make([]model.Agent, 0, 20), make([]model.Agent, 0, 8)
	for i := range 20 {
		a := model.Agent{
			ID: fmt.Sprintf("a-%012x", i), Title: fmt.Sprintf("needs you %02d", i), Folder: "repo",
			Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
			Display: model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone), Since: testNow.Add(-time.Duration(60-i) * time.Minute),
		}
		if i%4 != 3 {
			a.Context = &model.Context{UsedPercent: i * 5}
		}
		needs = append(needs, a)
	}
	for i := range 8 {
		running = append(running, model.Agent{
			ID: fmt.Sprintf("a-%012x", 100+i), Title: fmt.Sprintf("running %02d", i), Folder: "repo",
			Activity: model.ActivityRunning, Detail: "busy",
			Display: model.DisplayFor(model.StateRunning, ""), Since: testNow.Add(-time.Duration(30-i) * time.Second),
		})
	}
	return fixture{
		Board: model.Board{
			View: "board", Seq: 1,
			Counts: model.Counts{NeedsYou: 20, Running: 8, Total: 28},
			Columns: []model.Column{
				{ID: model.ColumnNeedsYou, Label: "Needs you", Glyph: "◆", Token: model.TokenNeedsBlocking, Count: 20, Rows: needs},
				{ID: model.ColumnRunning, Label: "Running", Glyph: "●", Token: model.TokenRunning, Count: 8, Rows: running},
			},
		},
		Status: model.Status{Trust: model.Trust{Level: model.TrustOK, Summary: "all 28 agents reporting"}},
	}
}

// tenAgents is a realistic board: nine agents needing you and one running,
// with long titles, folders and details, every context known but one
// (made-up names and numbers).
func tenAgents(t *testing.T) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	needs := []struct {
		title, folder, detail string
		because               model.Because
		ctx                   int // percent; -1 for none
	}{
		{"meters: each card's context, and the usage", "attn", "turn done", model.BecauseTurnDone, 70},
		{"review the parser fix round", "attn", "approve Bash: go test -race ./...", model.BecauseApproval, 55},
		{"nightly import of the bookmark archive", "curio", "turn done", model.BecauseTurnDone, 47},
		{"why does the token refresh flake on CI", "atlas-platform-services", "turn done", model.BecauseTurnDone, 41},
		{"bump protos in every downstream repo", "protos", "asks: which repos first?", model.BecauseQuestion, 35},
		{"q6 planning notes", "git-repos", "turn done", model.BecauseTurnDone, 23},
		{"SRE review of the daemon's restarts", "attn", "turn done", model.BecauseTurnDone, 22},
		{"deploy checklist", "atlas", "turn done", model.BecauseTurnDone, 8},
		{"compacted just now", "curio", "turn done", model.BecauseTurnDone, -1},
	}
	rows := make([]model.Agent, 0, len(needs))
	for i, n := range needs {
		a := model.Agent{
			ID: fmt.Sprintf("a-%012x", i), Title: n.title, Folder: n.folder, Detail: n.detail,
			State: model.StateNeedsYou, Activity: model.ActivityNeedsYou, Because: n.because,
			Display: model.DisplayFor(model.StateNeedsYou, n.because), Since: testNow.Add(-time.Duration(3+7*i) * time.Minute),
		}
		if n.ctx >= 0 {
			a.Context = &model.Context{UsedPercent: n.ctx}
		}
		rows = append(rows, a)
	}
	running := model.Agent{
		ID: "a-0000000000ff", Title: "ingest pipeline perf", Folder: "curio", Detail: "busy",
		State: model.StateRunning, Activity: model.ActivityRunning, Display: model.DisplayFor(model.StateRunning, ""), Since: testNow.Add(-45 * time.Second),
		Context: &model.Context{UsedPercent: 6},
	}
	cols := f.Board.Columns
	cols[0].Rows, cols[0].Count = rows, len(rows)
	cols[1].Rows, cols[1].Count = []model.Agent{running}, 1
	for i := 2; i < len(cols); i++ {
		cols[i].Rows, cols[i].Count = []model.Agent{}, 0
	}
	f.Board.Counts = model.Counts{NeedsYou: len(rows), Running: 1, Total: len(rows) + 1}
	f.Status.Trust.Summary = "all 10 agents reporting"
	return f
}

func empty(t *testing.T) fixture {
	f := loadFixture(t, "mixed")
	for i := range f.Board.Columns {
		f.Board.Columns[i].Rows, f.Board.Columns[i].Count = []model.Agent{}, 0
	}
	f.Board.Counts = model.Counts{}
	f.Status.Trust.Summary = "no agents running"
	return f
}

// lineDiff lists the lines where got differs from want, or "".
func lineDiff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	var b strings.Builder
	for i := range max(len(w), len(g)) {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			fmt.Fprintf(&b, "line %d:\n  want %q\n  got  %q\n", i+1, wl, gl)
		}
	}
	return b.String()
}

// twoHarnesses is the mixed board with two of its agents OpenCode sessions
// shown by one OpenCode TUI (the first as its second tab, the second as its
// first), neither with its own process, next to Claude agents, the daemon
// running both harnesses (made-up values); the first has spent tokens and
// money, the second only tokens.
func twoHarnesses(t *testing.T) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	for i, at := range [][2]int{{0, 0}, {1, 1}} {
		a := &f.Board.Columns[at[0]].Rows[at[1]]
		a.Harness, a.Folder, a.Cwd, a.Version, a.Model = model.HarnessOpenCode, "proj-1", "/Users/test/projects/proj-1", "2.1.0", "opencode/fake-model"
		a.PID, a.SessionID = 0, fmt.Sprintf("ses_fake%04d", i+1)
		a.TTY, a.Terminal, a.Tab = "/dev/ttys001", model.TerminalITerm2, &model.Tab{N: 2 - i, Of: 2}
		a.Spent = &model.Spent{Input: 66000, Output: 5150, Reasoning: 1000, CacheRead: 1_140_000, CacheWrite: 3500, CostUSD: 0.42}
		if i == 1 {
			a.Spent.CostUSD = 0
		}
	}
	f.Board.Harnesses = []model.HarnessVersions{{ID: model.HarnessClaude, Installed: "2.1.304"}, {ID: model.HarnessOpenCode, Installed: "2.1.0"}}
	f.Status.Harnesses = append(f.Status.Harnesses,
		model.HarnessStatus{ID: model.HarnessOpenCode, Name: "OpenCode", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}})
	return f
}
