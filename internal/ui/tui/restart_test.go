package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// behindFixture is cardFixture's board with Claude 2.1.301 installed: the
// first agent attn-hosted on 2.1.300, the second one of yours on 2.1.299, the
// third attn-hosted on the installed version.
func behindFixture(t *testing.T) fixture {
	t.Helper()
	f := cardFixture(t)
	f.Board.Installed, f.Board.Behind = "2.1.301", 2
	rows := f.Board.Columns[0].Rows
	rows[0].Runtime, rows[0].RunID, rows[0].Version = model.RuntimeTmux, "r-0123456789ab", "2.1.300"
	rows[1].Version = "2.1.299"
	rows[2].Runtime, rows[2].RunID, rows[2].Version = model.RuntimeTmux, "r-0123456789ac", "2.1.301"
	return f
}

// restartRows is the palette's restart rows, as rowText reads them.
func restartRows(m Model) []string {
	var out []string
	for _, it := range m.command.items {
		if isRestartRow(it.name) {
			out = append(out, rowText(m, it))
		}
	}
	return out
}

// The palette offers restarts only while an agent runs an older Claude than
// the installed one: for the keys' agent, saving first or not, dimmed with a
// reason for your own agent, one already current, or one whose version attn
// can't tell; and restarting every attn-hosted agent behind, with a count.
func TestPaletteOffersRestarts(t *testing.T) {
	if rows := restartRows(press(t, boardModel(t, cardFixture(t), 120, 32), ":")); len(rows) != 0 {
		t.Errorf("nothing behind: %q, want no restart rows", rows)
	}
	m := press(t, boardModel(t, behindFixture(t), 120, 32), ":")
	want := []string{"action Restart on Claude 2.1.301", "action Restart on Claude 2.1.301 without saving", "action Restart all on Claude 2.1.301"}
	if rows := restartRows(m); !slices.Equal(rows, want) {
		t.Errorf("on the hosted agent behind: %q, want %q", rows, want)
	}
	all := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == restartAllRow })
	if m.command.items[all].detail != "1 agent attn started" {
		t.Errorf("restart all says %q", m.command.items[all].detail)
	}
	// A search hides agents restart all applies to: it counts none, and still
	// applies.
	searched := behindFixture(t)
	searched.Board.Search = "digest"
	searched.Board.Columns[0].Rows[0].Version = "2.1.301"
	m = press(t, boardModel(t, searched, 120, 32), ":")
	all = slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == restartAllRow })
	if it := m.command.items[all]; it.why != "" || it.detail != "" {
		t.Errorf("restart all on a searched board: %+v", it)
	}
	for _, tt := range []struct {
		row  int
		why  string
		edit func(*model.Agent)
	}{
		{1, "only for agents attn started", nil},
		{2, "it runs Claude 2.1.301", nil},
		{2, "attn can't tell which Claude it runs", func(a *model.Agent) { a.Version = "" }},
		{2, "its process has ended", func(a *model.Agent) { a.Activity = model.ActivityEnded }},
	} {
		f := behindFixture(t)
		if tt.edit != nil {
			tt.edit(&f.Board.Columns[0].Rows[tt.row])
		}
		m := boardModel(t, f, 120, 32)
		for range tt.row {
			m = press(t, m, "j")
		}
		rows := restartRows(press(t, m, ":"))
		if len(rows) != 3 || rows[0] != "action Restart on Claude 2.1.301 ("+tt.why+")" || rows[1] != "action Restart on Claude 2.1.301 without saving ("+tt.why+")" {
			t.Errorf("row %d: %q, want both dimmed: %s", tt.row, rows, tt.why)
		}
	}
}

// Running a restart row asks the daemon on the keys' agent, and a toast says
// what it took; calling off works the same; a refusal is in the daemon's
// words.
func TestPaletteRestarts(t *testing.T) {
	m, api := apiModel(t, behindFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	api.restarted = []model.Operation{{ID: "o-1", Kind: model.OperationRestart, Agent: digest.ID, State: model.OperationWaiting, Save: true, Version: "2.1.301"}}
	m = runPalette(t, m, "restart on claude")
	if len(api.restarts) != 1 || api.restarts[0] != (restartAsked{id: digest.ID}) {
		t.Fatalf("asked %+v", api.restarts)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "“M5 weekly digest” restarts on Claude 2.1.301 once it can, saving first" {
		t.Errorf("toasts %+v", m.toasts)
	}
	api.restarted[0].Save = false
	m = runPalette(t, m, "without saving")
	if len(api.restarts) != 2 || api.restarts[1] != (restartAsked{id: digest.ID, req: model.RestartRequest{NoSave: true}}) ||
		m.toasts[len(m.toasts)-1].text != "“M5 weekly digest” restarts on Claude 2.1.301 once it can, without saving" {
		t.Errorf("without saving: asked %+v, toasts %+v", api.restarts, m.toasts)
	}
	m = runPalette(t, m, "restart all")
	if m.toasts[len(m.toasts)-1].text != "1 agent restarts on Claude 2.1.301 once it can, without saving" {
		t.Errorf("all, one: toasts %+v", m.toasts)
	}
	api.restarted = append(api.restarted, api.restarted[0])
	m = runPalette(t, m, "restart all")
	if len(api.restarts) != 4 || api.restarts[3] != (restartAsked{}) ||
		m.toasts[len(m.toasts)-1].text != "2 agents restart on Claude 2.1.301 once each can, without saving" {
		t.Errorf("all: asked %+v, toasts %+v", api.restarts, m.toasts)
	}

	// With its restart open, the agent offers calling it off.
	f := behindFixture(t)
	f.Board.Columns[0].Rows[0].Restart = &model.Restart{Operation: "o-1", State: model.OperationWaiting, Save: true, Version: "2.1.301", Waits: "its turn to end"}
	m, api = apiModel(t, f, 120, 32)
	if rows := restartRows(press(t, m, ":")); len(rows) != 2 || rows[0] != "action Call off the restart" {
		t.Fatalf("with its restart open: %q", rows)
	}
	api.restarted = []model.Operation{{ID: "o-1", State: model.OperationSkipped}}
	m = runPalette(t, m, "call off")
	if len(api.restarts) != 1 || api.restarts[0] != (restartAsked{id: digest.ID, cancel: true}) ||
		m.toasts[len(m.toasts)-1].text != "The restart of “M5 weekly digest” is called off" {
		t.Errorf("called off: asked %+v, toasts %+v", api.restarts, m.toasts)
	}
	f.Board.Columns[0].Rows[0].Restart.State = model.OperationStarting
	m = press(t, boardModel(t, f, 120, 32), ":")
	if rows := restartRows(m); rows[0] != "action Call off the restart (attn is restarting it now)" {
		t.Errorf("as attn restarts it: %q", rows)
	}

	m, api = apiModel(t, behindFixture(t), 120, 32)
	api.restartErr = errTest
	m = runPalette(t, m, "restart on claude")
	if len(m.toasts) != 1 || m.toasts[0].kind != toastErr || m.toasts[0].text != "restart “M5 weekly digest”: test failure" {
		t.Errorf("refused: toasts %+v", m.toasts)
	}
}

// The board's rule says only the views and its location bar only its keys,
// however many agents are behind; an agent's view shows its Claude version
// against the installed one, and its restart while one is open.
func TestBoardSaysWhoIsBehind(t *testing.T) {
	for _, f := range []fixture{behindFixture(t), cardFixture(t)} {
		m := boardModel(t, f, 160, 40)
		if words := locationWords(m); ruleWords(m) != boardRule || !strings.HasPrefix(words, "~ chief") || strings.Contains(words, "Claude") {
			t.Errorf("the rule %q, the location bar: %q, want the views alone, then the keys", ruleWords(m), words)
		}
	}

	f := behindFixture(t)
	f.Board.Columns[0].Rows[0].Restart = &model.Restart{Operation: "o-1", State: model.OperationSaving, Save: true, Version: "2.1.301", Waits: "its save to end"}
	m, _ := openModel(t, f, 120, 60, 0, 0)
	view := plain(m.View().Content)
	for _, want := range []string{"harness      Claude Code 2.1.300 · 2.1.301 installed", "restart      on Claude 2.1.301: saving first, waits for its save to end"} {
		if !strings.Contains(view, want) {
			t.Errorf("the agent's view lacks %q:\n%s", want, view)
		}
	}
	for _, tt := range []struct{ version, want string }{
		{"2.1.301", "2.1.301, the one installed"},
		{"2.1.302", "2.1.302 · newer than the 2.1.301 installed"},
		{"next", "next"},
	} {
		if got := versionText(model.Agent{Version: tt.version}, "2.1.301"); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.version, got, tt.want)
		}
	}
	if got := versionText(model.Agent{Version: "2.1.300"}, ""); got != "2.1.300" {
		t.Errorf("none installed that attn can tell: %q", got)
	}
}
