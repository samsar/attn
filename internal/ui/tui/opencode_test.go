package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// openCodeSession makes a an OpenCode session: OpenCode's harness, a run with
// no process of its own, folder proj-1.
func openCodeSession(a *model.Agent) {
	a.Harness, a.SessionID, a.PID = model.HarnessOpenCode, "ses_fakeroot0001", 0
	a.Cwd, a.Folder, a.Job = "/Users/test/projects/proj-1", "proj-1", ""
}

// Enter on an OpenCode session no TUI shows, its turn running in OpenCode's
// server, shows the command that opens it in its folder, first and whole on
// its line; the agent view's needs-you line says it too.
func TestEnterOnAnOpenCodeSessionNoTUIShows(t *testing.T) {
	f := backgroundFixture(t, func(a *model.Agent) {
		openCodeSession(a)
		a.TTY, a.Terminal = "", ""
	})
	m, _, term := enterModel(t, f, 120, 32)
	m = onAgent(t, m, nightlyID)
	m, cmd := pressCmd(t, m, "enter")
	if cmd != nil {
		m = runAll(t, m, cmd)
	}
	want := "opencode --session ses_fakeroot0001 in /Users/test/projects/proj-1 opens “nightly import”: attn found no TUI showing it"
	if got := toastTexts(m); !slices.Equal(got, []string{want}) || len(term.refs) != 0 {
		t.Errorf("toasts %q, the terminal asked %+v\nwant %q", got, term.refs, want)
	}
	a, _ := m.current()
	if _, _, where := m.needsYou(a); where != "opencode --session ses_fakeroot0001 opens it, in its folder" {
		t.Errorf("where to answer it: %q", where)
	}
}

// u on an OpenCode agent whose TUI ended resumes it in attn's tmux where
// the daemon offers resume, as for Claude; where it doesn't (no tmux here),
// it says how to pick it up by its session, naming OpenCode.
func TestPickUpAnOpenCodeAgent(t *testing.T) {
	f := cardFixture(t)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessOpenCode, Name: "OpenCode",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}})
	ended := &f.Board.Columns[0].Rows[2]
	openCodeSession(ended)
	ended.Activity, ended.Because = model.ActivityEnded, model.BecauseExited
	ended.Detail, ended.Display = "ended · its TUI went", model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
	ended.Actions = slices.DeleteFunc(slices.Clone(ended.Actions), func(s string) bool { return s == model.ActionResume })
	m := press(t, boardModel(t, f, 120, 32), "j", "j", "u")
	if m.pickUp == nil || m.pickUp.ID != ended.ID {
		t.Fatalf("u: %+v", m.pickUp)
	}
	if got := pickUpText(*m.pickUp, m.harnessWord(*m.pickUp), testNow); got != "Its process has ended. attn can't start OpenCode here: run this in a terminal, and the same agent goes on as its conversation resumes." {
		t.Errorf("text %q", got)
	}
	if got := m.pickUp.PickUp(); !slices.Equal(got, []string{"cd /Users/test/projects/proj-1", "opencode --session ses_fakeroot0001"}) {
		t.Errorf("commands %q", got)
	}

	ended.Actions = append(ended.Actions, model.ActionResume)
	m = press(t, boardModel(t, f, 120, 32), "j", "j")
	m, _ = pressCmd(t, m, "u")
	if m.pickUp != nil || m.opening == nil || !strings.HasPrefix(m.opening.what, "Resuming ") {
		t.Errorf("u with resume offered: pick-up %v, under way %+v", m.pickUp != nil, m.opening)
	}
}

// openCodeBehind is the board on its first column's second agent, an OpenCode session
// of yours as edit has it, OpenCode 2.6.7 installed and its server still 2.5.1.
func openCodeBehind(t *testing.T, edit func(*model.Agent)) (Model, *fakeAPI) {
	t.Helper()
	f := cardFixture(t)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{
		ID: model.HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", ServerVersion: "2.5.1",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt", "restart", "move", "reply", "queue"},
	})
	f.Board.Harnesses = append(f.Board.Harnesses, model.HarnessVersions{ID: model.HarnessOpenCode, Installed: "2.6.7", Behind: 1})
	a := &f.Board.Columns[0].Rows[1]
	openCodeSession(a)
	edit(a)
	m, api := apiModel(t, f, 120, 32)
	return press(t, m, "j"), api
}

// The palette restarts an OpenCode agent attn hosts on the version installed, saying
// under the row, while it is selected, that its server restarts for every session.
func TestThePaletteRestartsAnOpenCodeAgent(t *testing.T) {
	m, _ := openCodeBehind(t, func(a *model.Agent) { a.Runtime, a.RunID, a.Version = model.RuntimeTmux, "r-0123456789ab", "2.5.1" })
	m = press(t, m, ":")
	want := []string{"action Restart on OpenCode 2.6.7", "action Restart on OpenCode 2.6.7 without saving", "action Restart all on OpenCode 2.6.7"}
	if rows := restartRows(m); !slices.Equal(rows, want) {
		t.Errorf("rows %q, want %q", rows, want)
	}
	const warns = "restarts OpenCode's server for every session too: turns there pick up again"
	if note := m.paletteNote(); note == warns {
		t.Errorf("on another row, the note is %q", note)
	}
	for _, text := range []string{"restart on opencode", "restart all"} {
		if note := typePalette(t, m, text).paletteNote(); note != warns {
			t.Errorf("on %q the note is %q, want %q", text, note, warns)
		}
	}
	for i := range m.status.Harnesses {
		m.status.Harnesses[i].ServerVersion = m.status.Harnesses[i].Version
	}
	m = press(t, press(t, m, "esc"), ":")
	if note := typePalette(t, m, "restart on opencode").paletteNote(); note == warns {
		t.Errorf("its server the version installed: %q", note)
	}
}

// A move of an OpenCode session says that nothing ends and that its tab goes on showing
// it, is taken at once, and leaves that tab alone.
func TestThePaletteMovesAnOpenCodeSession(t *testing.T) {
	m, api := openCodeBehind(t, func(a *model.Agent) { a.Activity, a.Because = model.ActivityRunning, "" })
	a, _ := m.selected()
	openerOf(m).tab = iTermTab
	if rows := moveRows(press(t, m, ":")); !slices.Equal(rows, []string{"action Move into attn"}) {
		t.Fatalf("offered %q", rows)
	}
	api.preview = model.MovePreview{Variables: []string{"AWS_PROFILE"}, Replaces: &model.ServerReplaced{From: "2.5.1", To: "2.6.7"}}
	m = runPalette(t, m, "move into attn")
	if m.moving == nil {
		t.Fatalf("no confirmation: %q", toastTexts(m))
	}
	box := boxWords(m)
	for _, words := range []string{
		"its OpenCode goes on; attn opens it in its tmux too, the same agent with its arguments its tab goes on showing it, until you close it there",
		"It restarts OpenCode's server for every session too: turns there pick up again.",
		"left behind AWS_PROFILE",
	} {
		if !strings.Contains(box, words) {
			t.Errorf("the confirmation lacks %q:\n%s", words, box)
		}
	}
	api.moved = model.Operation{ID: "o-1", Kind: model.OperationMove, Agent: a.ID, State: model.OperationWaiting}
	api.looks = []model.Operation{{ID: "o-1", Kind: model.OperationMove, Agent: a.ID, State: model.OperationStarted}}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if got := openerOf(m).reattached; len(got) != 0 {
		t.Errorf("ran attn attach in the tab for %q; its OpenCode runs there yet", got)
	}
	title := "“" + a.Title + "”"
	if texts := toastTexts(m); !slices.Contains(texts, title+" moves into attn's tmux now") || !slices.Contains(texts, title+" moved into attn · Enter opens it") {
		t.Errorf("toasts %q", texts)
	}
}

// Where the daemon says no OpenCode is behind, or moves, as one of an earlier attn
// does, the palette offers an OpenCode agent neither. Restarting every Claude stays
// offered.
func TestThePaletteOnAnOpenCodeAgent(t *testing.T) {
	f := behindFixture(t)
	openCodeSession(&f.Board.Columns[0].Rows[1])
	m := press(t, boardModel(t, f, 120, 32), "j")
	if a, _ := m.selected(); a.Harness != model.HarnessOpenCode {
		t.Fatalf("on %+v", a)
	}
	rows := paletteRows(press(t, m, ":"))
	for _, row := range rows {
		if strings.HasPrefix(row, "action Move into attn") || strings.HasPrefix(row, "action Restart on Claude 2.1.301") {
			t.Errorf("offered %q", row)
		}
	}
	if !slices.ContainsFunc(rows, func(r string) bool { return strings.HasPrefix(r, "action Restart all on Claude 2.1.301") }) {
		t.Errorf("no restart of every Claude in %q", rows)
	}
}

// harnessCan follows the capabilities in the daemon's status: Claude Code's
// transcripts (by id or empty) and OpenCode's; only what's listed for a
// harness without transcripts; nothing for an unlisted harness. A status
// listing no harnesses (an older daemon) grants everything, so its agents
// show in full.
func TestHarnessCan(t *testing.T) {
	m := boardModel(t, withPi(twoHarnesses(t)), 120, 32)
	for _, tc := range []struct {
		id, part string
		want     bool
	}{
		{model.HarnessClaude, model.CapTranscripts, true},
		{"", model.CapTranscripts, true},
		{model.HarnessOpenCode, model.CapTranscripts, true},
		{"pi", model.CapTranscripts, false},
		{"pi", "hooks", true},
		{"codex", model.CapTranscripts, false},
	} {
		if got := m.harnessCan(tc.id, tc.part); got != tc.want {
			t.Errorf("%q can %q: %v, want %v", tc.id, tc.part, got, tc.want)
		}
	}
	m.status.Harnesses = nil
	for _, id := range []string{model.HarnessClaude, "", "pi"} {
		if !m.harnessCan(id, model.CapTranscripts) {
			t.Errorf("an older daemon: %q can't read transcripts", id)
		}
	}
}

// withPi is f with its first agent on a made-up harness, listed in the
// status, whose sessions attn doesn't read.
func withPi(f fixture) fixture {
	a := &f.Board.Columns[0].Rows[0]
	a.Harness, a.Spent, a.Tab = "pi", nil, nil
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: "pi", Name: "Pi", Capabilities: []string{"hooks"}})
	return f
}

// Agent view panels filled from a harness's sessions say why they're empty
// when attn doesn't read that harness, naming it, never Claude: the
// since-you-looked card, the Transcript and Background tabs, and a
// conversation from Conversations. A Claude agent beside it is unaffected,
// the daemon answering for both.
func TestPanelsOfAHarnessAttnReadsNoSessionsOf(t *testing.T) {
	f := withPi(twoHarnesses(t))
	for ci := range f.Board.Columns {
		for ri := range f.Board.Columns[ci].Rows {
			a := &f.Board.Columns[ci].Rows[ri]
			a.Actions = append(a.Actions, model.ActionEdit)
		}
	}
	panels := func(t *testing.T, col, row int) map[string]string {
		t.Helper()
		a := f.Board.Columns[col].Rows[row]
		m, _ := openModelWith(t, f, 200, 50, col, row, func(api *fakeAPI) {
			api.cards = map[string]model.Card{a.ID: {Agent: a.ID}}
			api.work = map[string]model.Work{a.ID: {Items: []model.WorkItem{}, Missing: true}}
			api.conversations = map[string]model.Conversations{a.ID: {Agent: a.ID, Conversations: []model.Conversation{
				{SessionID: a.SessionID, Number: 1, StartedAt: testNow.Add(-time.Hour), End: model.EndCurrent},
			}}}
			if a.Harness == "pi" {
				delete(api.facts, a.ID)
			}
		})
		text := func(lines []string) string { return strings.TrimSpace(ansi.Strip(strings.Join(lines, "\n"))) }
		out := map[string]string{
			"overview": overviewText(m, a, 200, 40),
			"process":  cellsText(m.uses(a)),
		}
		m = pressAll(t, m, "3", "enter")
		if !m.open.drilled() {
			t.Fatal("enter on its conversation opened nothing")
		}
		out["drilled"] = text(m.transcriptBody(m.open.drill, 200, 10))
		m = pressAll(t, m, "esc", "2")
		out["transcript"] = text(m.transcriptBody(m.open.transcript, 200, 10))
		m = pressAll(t, m, "5")
		out["background"] = text(m.workBody(200, 10))
		return out
	}
	t.Run("Pi", func(t *testing.T) {
		got := panels(t, 0, 0)
		if want := " pi       ▌ attn doesn't read Pi's sessions: what its session says can't show here"; !strings.Contains(got["overview"], want) {
			t.Errorf("the Overview: %q\nwant %q", got["overview"], want)
		}
		for panel, want := range map[string]string{
			"transcript": "attn doesn't read Pi's sessions: its transcript can't show here",
			"drilled":    "attn doesn't read Pi's sessions: its transcript can't show here",
			"background": "attn doesn't read Pi's sessions: its background work can't show here",
		} {
			if got[panel] != want {
				t.Errorf("%s: %q\nwant %q", panel, got[panel], want)
			}
		}
	})
	t.Run("Claude", func(t *testing.T) {
		got := panels(t, 0, 1)
		for panel, want := range map[string]string{
			"transcript": "no transcript yet: Claude writes it from the conversation's first message",
			"drilled":    "no transcript yet: Claude writes it from the conversation's first message",
			"background": "no transcript yet: Claude writes it from the conversation's first message",
		} {
			if got[panel] != want {
				t.Errorf("%s: %q\nwant %q", panel, got[panel], want)
			}
		}
		if !strings.Contains(got["overview"], "\n you      ▌ ") || !strings.HasPrefix(got["process"], "process 4") {
			t.Errorf("the Overview %q, process %q", got["overview"], got["process"])
		}
	})
}

// An OpenCode session with no record, one never prompted or one OpenCode no
// longer keeps, says it may be either, in its harness's words.
func TestAnOpenCodeSessionWithNoRecord(t *testing.T) {
	f := twoHarnesses(t)
	a := f.Board.Columns[0].Rows[0]
	m, _ := openModelWith(t, f, 200, 50, 0, 0, func(api *fakeAPI) {
		api.work = map[string]model.Work{a.ID: {Items: []model.WorkItem{}, Missing: true}}
	})
	const want = "nothing to read: nothing has been said in it yet, or OpenCode no longer keeps it"
	m = pressAll(t, m, "2")
	if got := strings.TrimSpace(ansi.Strip(strings.Join(m.transcriptBody(m.open.transcript, 200, 10), "\n"))); got != want {
		t.Errorf("the transcript: %q", got)
	}
	m = pressAll(t, m, "5")
	if got := strings.TrimSpace(ansi.Strip(strings.Join(m.workBody(200, 10), "\n"))); got != want {
		t.Errorf("the background: %q", got)
	}
}

// Brought back, an OpenCode agent is waited for as OpenCode's; its own title,
// and a session it no longer keeps, are OpenCode's too.
func TestAnOpenCodeAgentBroughtBack(t *testing.T) {
	for state, want := range map[model.State][]string{
		model.StateNeedsYou: {"“fix it” is resuming beside the board: OpenCode is starting", "“fix it” is resuming in attn's tmux: OpenCode is starting"},
		model.StateDone: {"“fix it” is resuming beside the board: it's on the board once OpenCode shows it",
			"“fix it” is resuming in attn's tmux: it's on the board once OpenCode shows it"},
	} {
		a := model.Agent{ID: "a-1", Activity: model.ActivityEnded, State: state}
		openCodeSession(&a)
		m := boardModel(t, twoHarnesses(t), 120, 32)
		m.sayBeside(a, "“fix it”", false)
		m.sayResuming(a, "“fix it”", false)
		if got := toastTexts(m); !slices.Equal(got, want) {
			t.Errorf("%s: %q\nwant %q", state, got, want)
		}
	}
	if got := whose(model.AuthorClaude, model.HarnessOpenCode); got != "OpenCode's" {
		t.Errorf("a proposal on its title: %q", got)
	}
	m := boardModel(t, twoHarnesses(t), 120, 32)
	m.open.id = m.board.Columns[0].Rows[0].ID
	gone := transcriptView{agent: m.open.id, session: "ses_other", loaded: true, missing: true}
	if got := ansi.Strip(strings.Join(m.transcriptBody(gone, 200, 10), "\n")); got != "OpenCode keeps no transcript of it, and attn has no copy" {
		t.Errorf("another session's transcript: %q", got)
	}
}

// The card editor says whose an OpenCode agent's title is and what clearing
// yours restores: OpenCode's, as it says Claude's for Claude agents.
func TestTheEditorNamesTheTitlesHarness(t *testing.T) {
	m := boardModel(t, twoHarnesses(t), 120, 32)
	a := m.board.Columns[0].Rows[0]
	if got := m.titleNote(a); got != "OpenCode's · type your own to name it, as the board will" {
		t.Errorf("its harness's title: %q", got)
	}
	a.TitleSource, a.SessionTitle = model.TitleFromYou, "fix the digest"
	if got := m.titleNote(a); got != "yours · clear it for OpenCode's, “fix the digest”" {
		t.Errorf("yours: %q", got)
	}
	a.Harness = model.HarnessClaude
	if got := m.titleNote(a); got != "yours · clear it for Claude's, “fix the digest”" {
		t.Errorf("Claude's agent: %q", got)
	}
}

// The card of an OpenCode session whose TUI shows other tabs names its tab,
// after the harness and before the folder. When narrow, the folder is cut
// first (to four letters and an ellipsis), then dropped, then the tab is
// dropped whole, never cut. A board of only OpenCode agents names no harness,
// the tab first. A session alone in its TUI, and Claude agents, show no tab.
func TestACardSaysItsTab(t *testing.T) {
	m := boardModel(t, twoHarnesses(t), 160, 40)
	a := m.board.Columns[0].Rows[0]
	a.Tab = &model.Tab{N: 2, Of: 3}
	line := func(m Model, a model.Agent, w int) string {
		t.Helper()
		got := ansi.Strip(m.folderLine(a, w))
		if width := ansi.StringWidth(got); width != w {
			t.Errorf("%d cells wide, a line of %d: %q", width, w, got)
		}
		return strings.TrimSpace(got)
	}
	for _, tc := range []struct {
		w    int
		want string
	}{
		{40, "opencode · tab 2 of 3 · proj-1"},
		{34, "opencode · tab 2 of 3 · proj-1"},
		{33, "opencode · tab 2 of 3 · proj…"},
		{32, "opencode · tab 2 of 3"},
		{25, "opencode · tab 2 of 3"},
		{24, "tab 2 of 3 · proj-1"},
		{22, "tab 2 of 3 · proj…"},
		{21, "tab 2 of 3"},
		{14, "tab 2 of 3"},
		{13, "opencode…"},
	} {
		if got := line(m, a, tc.w); got != tc.want {
			t.Errorf("at %d: %q, want %q", tc.w, got, tc.want)
		}
	}
	for name, tab := range map[string]*model.Tab{"alone in its TUI": nil, "its TUI's one tab": {N: 1, Of: 1}} {
		alone := a
		alone.Tab = tab
		if got := line(m, alone, 40); got != "opencode · proj-1" {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := line(m, m.board.Columns[0].Rows[1], 40); got != "claude · atlas" {
		t.Errorf("Claude's: %q", got)
	}

	f := twoHarnesses(t)
	for ci := range f.Board.Columns {
		for ri := range f.Board.Columns[ci].Rows {
			f.Board.Columns[ci].Rows[ri].Harness = model.HarnessOpenCode
		}
	}
	alone := boardModel(t, f, 160, 40)
	if got := line(alone, a, 40); got != "tab 2 of 3 · proj-1" {
		t.Errorf("OpenCode's alone: %q", got)
	}
	if got := line(alone, a, 16); got != "tab 2 of 3" {
		t.Errorf("OpenCode's alone, narrow: %q", got)
	}
}

// The agent view's terminal row names which TUI tab an OpenCode session is
// in when that TUI has more than one, and nothing more when it has one or
// none shows it.
func TestTheViewSaysItsTab(t *testing.T) {
	m := boardModel(t, twoHarnesses(t), 160, 40)
	a := m.board.Columns[0].Rows[0]
	terminal := func(a model.Agent) string {
		t.Helper()
		return ansi.Strip(m.runsWhere(a)[1].value)
	}
	if got := terminal(a); got != "iTerm2 ttys001 · tab 2 of 2" {
		t.Errorf("among two tabs: %q", got)
	}
	a.Tab = nil
	if got := terminal(a); got != "iTerm2 ttys001" {
		t.Errorf("alone in its TUI: %q", got)
	}
}
