package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// cardFixture is the mixed board where every agent is editable and has an
// age, a model and a session, and "fix token refresh race" asks for an
// approval and has a card under a title of yours.
func cardFixture(t *testing.T) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	for ci := range f.Board.Columns {
		for ri := range f.Board.Columns[ci].Rows {
			a := &f.Board.Columns[ci].Rows[ri]
			a.Actions = append(a.Actions, model.ActionEdit)
			a.CreatedAt = testNow.Add(-50 * time.Hour)
			a.Model = "claude-opus-5-5"
		}
	}
	race := &f.Board.Columns[0].Rows[1]
	race.Title, race.TitleSource = "token refresh, safely", model.TitleFromYou
	race.SessionTitle, race.SessionTitleSource = "fix token refresh race", model.TitleFromAITitle
	race.Goal = "Refresh tokens without the race between two tabs that both see an expired one."
	race.DoneWhen = "CI green on feat/auth, and the race test passes 100 times in a row."
	race.Detail = "approve Bash: git push origin feat/auth"
	race.Pending = &model.Pending{ID: "r-1", Kind: model.PendingApproval, Tool: "Bash", Wants: "git push origin feat/auth", Since: testNow.Add(-14 * time.Minute)}
	return f
}

// raceProcess is the process use of "fix token refresh race".
var raceProcess = model.Process{
	PID: 4002, StartedAt: testNow.Add(-3 * time.Hour), Processes: 4,
	Under:      []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "curio-mcp", Count: 1}},
	CPUPercent: 12.4, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 858_000_000, ReadAt: testNow,
}

// raceFacts is the facts since you last looked, for every agent.
var raceFacts = model.Facts{
	Prompt:    &model.Fact{Text: "the race test still flakes: run it 100 times\nand fix what fails", At: testNow.Add(-40 * time.Minute), From: model.FromTranscript},
	Words:     &model.Fact{Text: "It passes 100 times now; pushing needs your approval.", At: testNow.Add(-15 * time.Minute), From: model.FromTranscript},
	ToolCalls: model.Fact{Count: 23, At: testNow.Add(-15 * time.Minute), From: model.FromTranscript},
	Files:     model.Fact{Count: 2, Items: []string{"internal/auth/refresh.go", "internal/auth/refresh_test.go"}, From: model.FromTranscript},
	Commits:   model.Fact{Count: 1, Items: []string{"fix(auth): refresh under a lock"}, From: model.FromTranscript},
	PRs:       &model.Fact{Count: 1, Items: []string{"atlas/api#412"}, From: model.FromPRLink},
}

// openModel is the board on f at w×h with the agent at col, row open in
// its view and every read its opening made answered.
func openModel(t *testing.T, f fixture, w, h, col, row int) (Model, *fakeAPI) {
	t.Helper()
	return openModelWith(t, f, w, h, col, row, nil)
}

// openModelWith is openModel with the API set up by setup first.
func openModelWith(t *testing.T, f fixture, w, h, col, row int, setup func(*fakeAPI)) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, f, w, h)
	api.processes, api.facts = map[string]model.Process{}, map[string]model.Facts{}
	for _, a := range m.boardOrder() {
		p := raceProcess
		p.PID = a.PID
		api.processes[a.ID] = p
		api.facts[a.ID] = raceFacts
	}
	if setup != nil {
		setup(api)
	}
	m.col, m.rows[col] = col, row
	m.track()
	m, cmd := pressCmd(t, m, "d")
	return settle(t, m, cmd), api
}

// settle runs cmd and every command its messages bring, except timers, for
// a bounded number of rounds: an on-screen transcript rereads itself after
// each read, forever.
func settle(t *testing.T, m Model, cmd tea.Cmd) Model {
	t.Helper()
	m, _ = settleTimers(t, m, cmd)
	return m
}

// settleTimers is settle, also returning the timers set on the way.
func settleTimers(t *testing.T, m Model, cmd tea.Cmd) (Model, []timedMsg) {
	t.Helper()
	var timers []timedMsg
	queue := []tea.Cmd{cmd}
	for round := 0; len(queue) > 0 && round < 64; round++ {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		switch msg := c().(type) {
		case tea.BatchMsg:
			queue = append(queue, msg...)
		case timedMsg:
			// A timer: the test sends its message when it wants.
			timers = append(timers, msg)
		default:
			next, cmd := m.Update(msg)
			m = next.(Model)
			queue = append(queue, cmd)
		}
	}
	return m, timers
}

// timerOf finds the timer in timers that brings a message of type T.
func timerOf[T any](timers []timedMsg) (timedMsg, bool) {
	for _, tm := range timers {
		if _, ok := tm.msg.(T); ok {
			return tm, true
		}
	}
	return timedMsg{}, false
}

// d opens the selected agent full screen: its view fetched, its processes
// read, and marked read, as Enter does. Esc returns to the board with the
// agent still selected.
func TestOpenAgent(t *testing.T) {
	m, api := openModel(t, cardFixture(t), 120, 32, 0, 0)
	digest := m.board.Columns[0].Rows[0]
	if m.open.id != digest.ID || !m.open.have || api.detailed[digest.ID] != 1 || api.read[digest.ID] != 1 {
		t.Fatalf("open %+v; detailed %v, read %v", m.open, api.detailed, api.read)
	}
	if len(api.acts) != 1 || api.acts[0].action != model.ActionSeen || api.acts[0].id != digest.ID {
		t.Errorf("acts %+v, want the unread agent marked read", api.acts)
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, " ── board › agent  M5 weekly digest ─") || !strings.Contains(plain, "agent 1 of 12 on the board") {
		t.Errorf("the location bar:\n%s", plain)
	}

	m = press(t, m, "esc")
	if m.open.id != "" || selectedTitle(m) != "M5 weekly digest" {
		t.Errorf("after esc: open %q, selected %q", m.open.id, selectedTitle(m))
	}

	// An already-read agent still counts as a look, which the daemon notes;
	// q goes back too, to the agent's current place.
	m, api = openModel(t, cardFixture(t), 120, 32, 0, 1)
	if race := m.board.Columns[0].Rows[1]; len(api.acts) != 1 || api.acts[0].action != model.ActionSeen || api.acts[0].id != race.ID {
		t.Errorf("acts %+v for an agent already read, want its look noted", api.acts)
	}
	f := cardFixture(t)
	race := f.Board.Columns[0].Rows[1]
	f.Board.Columns[0].Rows = slices.Delete(f.Board.Columns[0].Rows, 1, 2)
	f.Board.Columns[2].Rows = append(f.Board.Columns[2].Rows, race)
	m = send(t, m, dataMsg{board: f.Board, status: f.Status, at: testNow})
	if m = press(t, m, "q"); m.open.id != "" || m.col != 2 || selectedTitle(m) != race.Title {
		t.Errorf("after q: open %q, column %d, selected %q", m.open.id, m.col, selectedTitle(m))
	}
}

// [ and ] open the previous and next agent in board order without going
// back, and stop at either end.
func TestStepThroughAgents(t *testing.T) {
	m, api := openModel(t, cardFixture(t), 120, 32, 0, 4)
	order := m.boardOrder()
	for _, want := range []int{5, 6, 7, 8} {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, "]")
		m = settle(t, m, cmd)
		if m.open.id != order[want].ID || api.detailed[order[want].ID] != 1 {
			t.Fatalf("] opened %q, want %q", m.open.id, order[want].ID)
		}
	}
	if m = press(t, m, "[", "[", "]"); m.open.id != order[7].ID {
		t.Errorf("[ [ ] opened %q, want %q", m.open.id, order[7].ID)
	}
	m, _ = openModel(t, cardFixture(t), 120, 32, 3, 1)
	if m, cmd := pressCmd(t, m, "]"); cmd != nil || m.open.id != order[len(order)-1].ID {
		t.Errorf("] past the last: %q, cmd %v", m.open.id, cmd != nil)
	}
	m, _ = openModel(t, cardFixture(t), 120, 32, 0, 0)
	if m, cmd := pressCmd(t, m, "["); cmd != nil || m.open.id != order[0].ID {
		t.Errorf("[ before the first: %q, cmd %v", m.open.id, cmd != nil)
	}
}

// The view reads process use every processEvery while open, and stops once
// it closes, its agent changes, or its process ends.
func TestProcessPolling(t *testing.T) {
	m, api := openModel(t, cardFixture(t), 120, 32, 0, 1)
	race := m.open.id
	if m.open.process == nil || m.open.process.Processes != 4 || !m.open.polling {
		t.Fatalf("after opening: %+v", m.open)
	}
	due := processDueMsg{id: race, gen: m.open.gen}
	next, cmd := m.Update(due)
	next, cmd = next.(Model).Update(cmd())
	m = next.(Model)
	if api.read[race] != 2 {
		t.Errorf("%d reads after one came due", api.read[race])
	}
	if timed, ok := cmd().(timedMsg); !ok || timed.d != processEvery || timed.msg != due {
		t.Errorf("after a read, the next is due: %+v", timed)
	}
	// A read due after the view closed, or for an earlier opening of the same
	// agent, reads nothing.
	if _, cmd := m.Update(processDueMsg{id: "a-000000000001", gen: m.open.gen}); cmd != nil {
		t.Error("a read came due for an agent not open")
	}
	closed := press(t, m, "esc")
	if _, cmd := closed.Update(due); cmd != nil {
		t.Error("a read came due once the view closed")
	}
	reopened := press(t, closed, "d")
	if reopened.open.id != race {
		t.Fatalf("reopened %q", reopened.open.id)
	}
	if _, cmd := reopened.Update(due); cmd != nil {
		t.Error("a read an earlier opening set going came due")
	}
	// Process gone: no more reads.
	delete(api.processes, race)
	next, cmd = m.Update(due)
	m = settle(t, next.(Model), cmd)
	if m.open.polling || m.open.process != nil {
		t.Errorf("once its process ended: %+v", m.open)
	}
}

// Another user's process under the agent gets its own row, and the CPU and
// memory totals say they leave it out.
func TestAgentViewUnreadableProcess(t *testing.T) {
	m, api := openModel(t, cardFixture(t), 120, 44, 0, 1)
	p := raceProcess
	p.Unreadable = 1
	api.processes[m.open.id] = p
	next, cmd := m.Update(processDueMsg{id: m.open.id, gen: m.open.gen})
	m = settle(t, next.(Model), cmd)
	plain := ansi.Strip(m.View().Content)
	for _, want := range []string{
		"can't read   1, another user's: left out below",
		"CPU          12% of one core, 3 of 4, over the last 2s",
		"memory       858 MB, 3 of 4",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("the view lacks %q:\n%s", want, plain)
		}
	}
}

// Enter and the action keys act on the open agent, as on the board.
func TestAgentViewActs(t *testing.T) {
	f := cardFixture(t)
	m, api, term := enterModel(t, f, 120, 32)
	m = press(t, m, "j")
	m, cmd := pressCmd(t, m, "d")
	m = settle(t, m, cmd)
	m, cmd = pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if len(term.refs) != 1 || term.refs[0].Title != "fix token refresh race" || term.refs[0].TitleSource != model.TitleFromAITitle {
		t.Errorf("Enter focused %+v, want the tab by Claude's title", term.refs)
	}
	// Opening it and going to it (already read) are two looks.
	race := f.Board.Columns[0].Rows[1]
	if len(api.acts) != 2 || api.acts[0].action != model.ActionSeen || api.acts[1].action != model.ActionSeen || api.acts[1].id != race.ID {
		t.Errorf("acts %+v, want the looks of its view and Enter noted", api.acts)
	}
	api.acts = nil
	api.result = model.ActionResult{Agent: paused(race), Change: 9}
	m, cmd = pressCmd(t, m, "p")
	settle(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionPark || api.acts[0].id != race.ID {
		t.Errorf("acts %+v", api.acts)
	}
}

// The view's frames: an agent needing approval with its card, processes
// and session, wide and narrow; an empty card; an ended process; one too
// tall for the screen, scrolled.
func TestAgentViewGolden(t *testing.T) {
	cases := []struct {
		name     string
		w, h     int
		col, row int
		keys     []string
		edit     func(*fixture)
	}{
		{"agent_approval_120x32", 120, 32, 0, 1, nil, nil},
		{"agent_approval_200x50", 200, 50, 0, 1, nil, nil},
		{"agent_approval_160x40", 160, 40, 0, 1, nil, nil},
		{"agent_approval_80x24", 80, 24, 0, 1, nil, nil},
		{"agent_approval_60x24", 60, 24, 0, 1, nil, nil},
		{"agent_scrolled_80x24", 80, 24, 0, 1, []string{"j", "j", "j"}, nil},
		{"agent_empty_card_120x32", 120, 32, 1, 0, nil, nil},
		{"agent_ended_120x32", 120, 32, 2, 0, nil, func(f *fixture) {
			a := &f.Board.Columns[2].Rows[0]
			a.Activity, a.Detail, a.TTY, a.Terminal, a.Context, a.Model = model.ActivityEnded, "waiting: CI · ended", "", "", nil, ""
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := cardFixture(t)
			if tc.edit != nil {
				tc.edit(&f)
			}
			m, _ := openModel(t, f, tc.w, tc.h, tc.col, tc.row)
			m = press(t, m, tc.keys...)
			golden(t, tc.name, m)
		})
	}
}

// openCodeAPI makes the fake daemon answer for OpenCode agent id with
// made-up values: its TUI showing two sessions, OpenCode's shared server,
// facts with no pull requests (OpenCode records none), a transcript with a
// line per tool call (one failed), and subagent sessions (one running).
func openCodeAPI(api *fakeAPI, id string) {
	api.processes[id] = model.Process{
		PID: 901, StartedAt: testNow.Add(-2 * time.Hour), Processes: 2, Under: []model.ProcessCount{{Name: "gopls", Count: 1}},
		CPUPercent: 3, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 230_000_000, ReadAt: testNow, Shows: 2,
		Server: &model.Process{PID: 900, StartedAt: testNow.Add(-5 * time.Hour), Processes: 4, Under: []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "go", Count: 1}},
			CPUPercent: 41, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 604_000_000, ReadAt: testNow},
	}
	api.facts[id] = model.Facts{
		Prompt:    &model.Fact{Text: "fix the parser, then the lexer", At: testNow.Add(-20 * time.Minute), From: model.FromTranscript},
		Words:     &model.Fact{Text: "The parser passes; on to the lexer.", At: testNow.Add(-5 * time.Minute), From: model.FromTranscript},
		ToolCalls: model.Fact{Count: 20, At: testNow.Add(-5 * time.Minute), From: model.FromTranscript},
		Files:     model.Fact{Count: 3, Items: []string{"internal/ast.go", "internal/lexer.go", "internal/parser.go"}, From: model.FromTranscript},
		Commits:   model.Fact{Count: 1, Items: []string{"feat: fake parser fix"}, From: model.FromTranscript},
	}
	result := func(failed bool, lines ...string) *model.ToolResult {
		return &model.ToolResult{Error: failed, Lines: len(lines), Head: lines}
	}
	if api.transcripts == nil {
		api.transcripts = map[string][]model.Record{}
	}
	api.transcripts[transcriptKey(id, "")] = []model.Record{
		{ID: "8.0", At: testNow.Add(-20 * time.Minute), Kind: model.RecordPrompt, Text: "fix the parser, then the lexer"},
		{ID: "12.2", At: testNow.Add(-19 * time.Minute), Kind: model.RecordText, Text: "Running the tests first."},
		{ID: "12.3", At: testNow.Add(-19 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "shell", Input: "go test ./...", Result: result(false, "ok  fake/lexer")}},
		{ID: "12.4", At: testNow.Add(-18 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "shell", Input: "go test ./parser",
			Result: result(true, "--- FAIL: TestFakeParse", "FAIL")}},
		{ID: "12.5", At: testNow.Add(-17 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "edit", Input: "internal/parser.go", Result: result(false, "Edited internal/parser.go")}},
		{ID: "12.14", At: testNow.Add(-16 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "execute", Input: "const a = await tools.edit({ path: \"internal/ast.go\" }) … · 2 calls",
			Result: result(false, "fake execute output")}},
		{ID: "14.1", At: testNow.Add(-10 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "subagent", Input: "fake background task",
			Result: result(false, "The subagent is working in the background.")}},
		{ID: "17.0", At: testNow.Add(-8 * time.Minute), Kind: model.RecordNotice, Notice: model.NoticeCompacted, Text: "conversation compacted (auto)"},
		{ID: "22.0", At: testNow.Add(-5 * time.Minute), Kind: model.RecordText, Text: "The parser passes; on to the lexer."},
		{ID: "22.1", At: testNow.Add(-4 * time.Minute), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "shell", Input: "go test ./lexer"}},
	}
	api.work = map[string]model.Work{id: {Running: model.WorkCounts{Subagents: 1}, Items: []model.WorkItem{
		{ID: "ses_fakegkid0014", Kind: model.WorkSubagent, Parent: "ses_fakekid00012", Type: "general", Label: "fake grandchild task", Status: model.WorkFailed,
			StartedAt: testNow.Add(-12 * time.Minute), EndedAt: testNow.Add(-11 * time.Minute), Readable: true},
		{ID: "ses_fakekid00013", Kind: model.WorkSubagent, Type: "explore", Label: "fake background task", Status: model.WorkRunning,
			StartedAt: testNow.Add(-10 * time.Minute), Readable: true},
		{ID: "ses_fakekid00012", Kind: model.WorkSubagent, Type: "general", Label: "fake foreground task", Status: model.WorkFinished,
			StartedAt: testNow.Add(-15 * time.Minute), EndedAt: testNow.Add(-11 * time.Minute), Readable: true},
	}}}
}

// An OpenCode agent's view, next to Claude agents, uses no Claude wording:
// the header gives model, context, tokens and spend; the Overview has no
// pull-request row and its process panel shows the TUI, its sessions and
// OpenCode's shared server; the Transcript shows prompts, replies and a
// line per tool call; Background shows subagent sessions.
func TestOpenCodeAgentViewGolden(t *testing.T) {
	for _, tab := range []struct {
		name string
		keys []string
	}{{"", nil}, {"_transcript", []string{"2"}}, {"_background", []string{"5"}}} {
		for _, size := range [][2]int{{80, 24}, {160, 40}} {
			name := fmt.Sprintf("agent_opencode%s_%dx%d", tab.name, size[0], size[1])
			t.Run(name, func(t *testing.T) {
				f := twoHarnesses(t)
				for ci := range f.Board.Columns {
					for ri := range f.Board.Columns[ci].Rows {
						a := &f.Board.Columns[ci].Rows[ri]
						a.CreatedAt = testNow.Add(-50 * time.Hour)
						a.Actions = append(a.Actions, model.ActionEdit)
					}
				}
				id := f.Board.Columns[0].Rows[0].ID
				m, _ := openModelWith(t, f, size[0], size[1], 0, 0, func(api *fakeAPI) { openCodeAPI(api, id) })
				m = pressAll(t, m, tab.keys...)
				golden(t, name, m)
				fitsTheWindow(t, m)
				if strings.Contains(ansi.Strip(m.View().Content), "Claude") {
					t.Error("a word of Claude's on an OpenCode agent's view")
				}
			})
		}
	}
}

// An OpenCode agent running with no TUI is read from OpenCode's server
// alone, and one with neither says so; zero spend is not shown.
func TestOpenCodeProcessPanel(t *testing.T) {
	f := twoHarnesses(t)
	bg := &f.Board.Columns[1].Rows[1]
	bg.Kind, bg.TTY, bg.Terminal, bg.TerminalID, bg.Tab, bg.CreatedAt = model.KindBackground, "", "", "", nil, testNow.Add(-50*time.Hour)
	a := *bg
	m, _ := openModelWith(t, f, 160, 40, 1, 1, func(api *fakeAPI) {
		openCodeAPI(api, a.ID)
		p := api.processes[a.ID]
		api.processes[a.ID] = model.Process{Server: p.Server}
	})
	golden(t, "agent_opencode_server_alone_160x40", m)
	text := func(lines []string) string { return strings.TrimSpace(ansi.Strip(strings.Join(lines, "\n"))) }
	m.open.process, m.open.gone = nil, true
	if got, want := text(m.processLines(a, 160)[1:]), "none: neither a TUI that shows it nor OpenCode's server runs"; got != want {
		t.Errorf("neither: %q, want %q", got, want)
	}
	if got := text(m.agentHeader(a, 160)); !strings.Contains(got, "1.2M tokens") || strings.Contains(got, "$") {
		t.Errorf("the header: %q, want tokens and no spend", got)
	}
}

// A live Claude agent with no pid of its own (a parked or background job)
// whose process the daemon can't find has ended: Claude has no TUI or
// server to name.
func TestClaudeProcessPanelWithNoPID(t *testing.T) {
	f := cardFixture(t)
	m, _ := openModel(t, f, 160, 40, 0, 1)
	m.open.process, m.open.gone = nil, true
	for _, harness := range []string{"", model.HarnessClaude} {
		a := f.Board.Columns[0].Rows[1]
		a.Harness, a.PID, a.Kind = harness, 0, model.KindBackground
		got := strings.TrimSpace(ansi.Strip(strings.Join(m.processLines(a, 160)[1:], "\n")))
		if want := "none: its process has ended"; got != want {
			t.Errorf("harness %q: %q, want %q", harness, got, want)
		}
	}
}

// The card in the view: fields the chief changed since you looked are
// marked, plus decisions and links, wide and narrow; and the facts when
// nothing came since you looked.
func TestAgentCardGolden(t *testing.T) {
	f := cardFixture(t)
	race := f.Board.Columns[0].Rows[1]
	written := func(by model.Author, ago time.Duration, v int64, changed bool) model.Written {
		return model.Written{By: by, At: testNow.Add(-ago), Version: v, Changed: changed}
	}
	card := rowCard(race)
	card.Version, card.Seen, card.SeenAt = 4, 2, testNow.Add(-3*time.Hour)
	card.Stands = model.Field[string]{Value: "pushed; the soak test runs", Written: written(model.AuthorChief, 10*time.Minute, 4, true)}
	card.NextStep = model.Field[string]{Value: "approve the push, then watch CI", Written: written(model.AuthorYou, 5*time.Hour, 2, false)}
	card.Decisions = model.Field[[]string]{Value: []string{"refresh under a lock, not a queue", "keep the old token valid for 30s"}, Written: written(model.AuthorChief, 2*time.Hour, 3, true)}
	card.Links = model.Field[[]model.Link]{Value: []model.Link{{URL: "https://github.com/atlas/api/pull/412", Label: "the PR"}}, Written: written(model.AuthorYou, 5*time.Hour, 2, false)}
	quiet := raceFacts
	quiet.ToolCalls, quiet.Files, quiet.Commits, quiet.PRs = model.Fact{From: model.FromTranscript}, model.Fact{From: model.FromTranscript},
		model.Fact{From: model.FromTranscript}, &model.Fact{From: model.FromPRLink}
	prompt, words := *raceFacts.Prompt, *raceFacts.Words
	prompt.At, words.At = testNow.Add(-5*time.Hour), testNow.Add(-4*time.Hour)
	quiet.Prompt, quiet.Words = &prompt, &words
	// How it's going, the chief's verdict since you looked, and its recap next
	// to your prompt and its words.
	judged := card
	judged.Version = 5
	judged.Health = model.Field[model.HealthLine]{Value: model.HealthLine{Verdict: model.VerdictStuck, Why: "the soak test failed 4 times the same way, sync.go edited between each"},
		Written: written(model.AuthorChief, 3*time.Minute, 5, true)}
	recapped := raceFacts
	recapped.Recap = &model.Fact{Text: "Token refresh races fixed under a lock; the soak test is the last check.", At: testNow.Add(-20 * time.Minute), From: model.FromRecap}
	for _, tc := range []struct {
		name  string
		w, h  int
		card  model.Card
		facts model.Facts
	}{
		{"agent_card_changed_160x40", 160, 40, card, raceFacts},
		{"agent_card_changed_80x40", 80, 40, card, raceFacts},
		{"agent_card_quiet_160x40", 160, 40, card, quiet},
		{"agent_card_health_160x40", 160, 40, judged, recapped},
		{"agent_card_health_80x40", 80, 40, judged, recapped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, api := openModelWith(t, f, tc.w, tc.h, 0, 1, func(api *fakeAPI) {
				api.cards = map[string]model.Card{race.ID: tc.card}
				api.facts[race.ID] = tc.facts
			})
			if len(api.factReads) == 0 || !api.factReads[0].since.Equal(card.SeenAt) {
				t.Errorf("facts read %+v, want since you last looked", api.factReads)
			}
			golden(t, tc.name, m)
		})
	}
}

// golden compares m's frame with testdata/<name>.golden, as TestGolden does.
func golden(t *testing.T, name string, m Model) {
	t.Helper()
	checkGolden(t, name, ansi.Strip(m.View().Content))
}

// slotOf is e's first line of the card field name.
func slotOf(t *testing.T, e *editor, name string) field {
	t.Helper()
	i := slices.IndexFunc(e.slots, func(s slot) bool { return s.name == name })
	if i < 0 {
		t.Fatalf("no line for %s", name)
	}
	return e.slots[i].field
}

// e edits every field of the current agent's card: tab moves between them,
// ctrl+u clears one, a paste goes in on one line, and Enter writes only the
// changed fields, at the version the card was read at.
func TestEditCard(t *testing.T) {
	f := cardFixture(t)
	m, api := openModel(t, f, 120, 32, 0, 1)
	race := f.Board.Columns[0].Rows[1]
	m = press(t, m, "e")
	if m.editor == nil || slotOf(t, m.editor, model.FieldTitle).value() != "token refresh, safely" || slotOf(t, m.editor, model.FieldGoal).value() != race.Goal ||
		m.editor.card.Version != 1 {
		t.Fatalf("editor %+v", m.editor)
	}
	golden(t, "editor_120x32", press(t, m, "tab"))

	m = press(t, m, "ctrl+u")
	m = send(t, m, tea.PasteMsg{Content: "safe token\nrefresh"})
	m = press(t, m, "tab", "tab", "ctrl+u", "x")
	m, cmd := pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if len(api.writes) != 1 {
		t.Fatalf("writes %+v", api.writes)
	}
	if p := api.writes[0]; p.Version == nil || *p.Version != 1 || p.Title == nil || *p.Title != "safe token refresh" || p.Goal != nil ||
		p.DoneWhen == nil || *p.DoneWhen != "x" || p.Decisions != nil || p.Links != nil {
		t.Errorf("write %+v", p)
	}
	if m.editor != nil || len(m.toasts) != 1 || m.toasts[0].text != "saved the card of “token refresh, safely” · version 2" {
		t.Errorf("after saving: editor %v, toasts %+v", m.editor != nil, m.toasts)
	}
	if c := m.open.card; c == nil || c.Version != 2 || c.DoneWhen.Value != "x" || c.DoneWhen.Changed {
		t.Errorf("the view's card after the write: %+v; want it read again, nothing of yours changed", c)
	}

	// Esc cancels; Enter with nothing changed writes nothing, and says so.
	m = press(t, m, "e", "a", "esc")
	if m.editor != nil || len(api.writes) != 1 {
		t.Errorf("esc: editor %v, writes %d", m.editor != nil, len(api.writes))
	}
	m = press(t, m, "e", "x", "backspace", "enter")
	if len(api.writes) != 1 || m.toasts[len(m.toasts)-1].text != "nothing changed on “token refresh, safely”'s card" {
		t.Errorf("nothing changed: writes %d, toasts %+v", len(api.writes), m.toasts)
	}

	// On the board, e reads the selected agent's card, then edits it.
	m = press(t, m, "esc")
	m, cmd = pressCmd(t, m, "e")
	m = settle(t, m, cmd)
	if m.editor == nil || m.editor.agent.ID != race.ID || m.editor.card.Version != 2 {
		t.Errorf("e on the board edits %+v", m.editor)
	}
}

// Lists are one item per line, ending in an empty line for typing a new
// item, which grows the list; a link is its URL, then its label. A cleared
// item leaves the list.
func TestEditCardLists(t *testing.T) {
	f := cardFixture(t)
	m, api := openModel(t, f, 120, 40, 0, 1)
	m = press(t, m, "e", "shift+tab", "shift+tab")
	if s := m.editor.slots[m.editor.focus]; s.name != model.FieldDecisions || !s.field.empty() {
		t.Fatalf("two lines up from the title: %+v", s)
	}
	m = send(t, m, tea.PasteMsg{Content: "a mutex, not a queue"})
	m = press(t, m, "tab")
	m = send(t, m, tea.PasteMsg{Content: "keep the old token 30s"})
	m = press(t, m, "tab", "tab")
	m = send(t, m, tea.PasteMsg{Content: "https://github.com/o/r/pull/12 the PR"})
	golden(t, "editor_lists_120x40", m)
	m, cmd := pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if len(api.writes) != 1 {
		t.Fatalf("writes %+v", api.writes)
	}
	p := api.writes[0]
	if p.Decisions == nil || !slices.Equal(*p.Decisions, []string{"a mutex, not a queue", "keep the old token 30s"}) ||
		p.Links == nil || !slices.Equal(*p.Links, []model.Link{{URL: "https://github.com/o/r/pull/12", Label: "the PR"}}) || p.Title != nil || p.Goal != nil {
		t.Errorf("write %+v", p)
	}

	// Clearing the first decision leaves one.
	m = press(t, m, "e")
	i := slices.IndexFunc(m.editor.slots, func(s slot) bool { return s.name == model.FieldDecisions })
	m.editor.focus = i
	m = press(t, m, "ctrl+u")
	m, cmd = pressCmd(t, m, "enter")
	settle(t, m, cmd)
	if p := api.writes[len(api.writes)-1]; p.Decisions == nil || !slices.Equal(*p.Decisions, []string{"keep the old token 30s"}) || p.Links != nil {
		t.Errorf("after clearing a decision: %+v", p)
	}
}

// A write refused because the card changed since it was read saves
// nothing, says so, and rereads the card.
func TestEditCardStale(t *testing.T) {
	f := cardFixture(t)
	m, api := openModel(t, f, 120, 32, 0, 1)
	race := f.Board.Columns[0].Rows[1]
	m = press(t, m, "e", "tab", "x")
	api.mu.Lock()
	c := rowCard(race)
	c.Version = 3
	api.cards = map[string]model.Card{race.ID: c}
	api.mu.Unlock()
	m, cmd := pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if len(m.toasts) == 0 || !strings.Contains(m.toasts[len(m.toasts)-1].text, "changed since you opened it, so nothing was saved") {
		t.Errorf("toasts %+v", m.toasts)
	}
	if m.open.card == nil || m.open.card.Version != 3 {
		t.Errorf("the card after the refusal: %+v; want it read again", m.open.card)
	}
}

// Card fields are text fields: the cursor goes anywhere and stays put as
// tab moves between fields; Enter writes what changed. A field longer than
// its four lines shows the lines around the cursor, with … for the rest.
func TestEditCardCursor(t *testing.T) {
	f := cardFixture(t)
	m, api := openModel(t, f, 120, 32, 0, 1)
	m = press(t, m, "e", "alt+b", "ctrl+w", "f", "o", "r", "space")
	if got := at(slotOf(t, m.editor, model.FieldTitle)); got != "token for |safely" {
		t.Fatalf("title %q", got)
	}
	m = press(t, m, "tab", "ctrl+a", "alt+f", "alt+f", "alt+f", "alt+f", "alt+f", "alt+f", "alt+f", "alt+f", "alt+f")
	golden(t, "editor_cursor_120x32", m)
	m = press(t, m, "space", "o", "n", "c", "e", "shift+tab", "right")
	if got := at(slotOf(t, m.editor, model.FieldTitle)); got != "token for s|afely" {
		t.Errorf("back in the title: %q", got)
	}
	m, cmd := pressCmd(t, m, "enter")
	settle(t, m, cmd)
	title, goal := "token for safely", "Refresh tokens without the race between two tabs that once both see an expired one."
	if p := api.writes[0]; p.Title == nil || *p.Title != title || p.Goal == nil || *p.Goal != goal || p.DoneWhen != nil {
		t.Errorf("write %+v", p)
	}

	m, _ = openModel(t, f, 120, 32, 0, 1)
	m = press(t, m, "e", "tab", "ctrl+u")
	next, _ := m.Update(tea.PasteMsg{Content: strings.Repeat("the race between two tabs that both see an expired token ", 6)})
	m = press(t, next.(Model), "ctrl+a")
	for range 30 {
		m = press(t, m, "alt+f")
	}
	golden(t, "editor_long_goal_120x32", m)
}

// A field takes as much as the daemon keeps and no control characters; a
// list grows no further than a card holds.
func TestEditorFieldLimits(t *testing.T) {
	e := newEditor(model.Agent{Title: "t"}, model.Card{})
	e.paste(strings.Repeat("x", 300) + "\x1b[31m")
	if n := utf8.RuneCountInString(slotOf(t, e, model.FieldTitle).value()); n != fieldLimits[model.FieldTitle] {
		t.Errorf("title of %d runes", n)
	}
	e.focus = 1
	e.paste("a\tb\x07c")
	if got := slotOf(t, e, model.FieldGoal).value(); got != "a bc" {
		t.Errorf("goal %q", got)
	}
	e.focus = slices.IndexFunc(e.slots, func(s slot) bool { return s.name == model.FieldDecisions })
	for range maxListItems + 5 {
		e.paste("a decision")
		e.focus++
	}
	if got := len(e.items(model.FieldDecisions)); got != maxListItems {
		t.Errorf("%d decisions, want %d at most", got, maxListItems)
	}
}

// A card with full lists opens with no empty line to type another item
// into, which the daemon would refuse.
func TestEditorFullList(t *testing.T) {
	c := model.Card{}
	for i := range maxListItems {
		c.Decisions.Value = append(c.Decisions.Value, fmt.Sprintf("decision %d", i))
		c.Links.Value = append(c.Links.Value, model.Link{URL: fmt.Sprintf("https://example.test/%d", i)})
	}
	e := newEditor(model.Agent{Title: "t"}, c)
	for _, name := range []string{model.FieldDecisions, model.FieldLinks} {
		lines := 0
		for _, s := range e.slots {
			if s.name == name {
				lines++
			}
		}
		if lines != maxListItems || len(e.items(name)) != maxListItems {
			t.Errorf("%s: %d lines, %d items; want %d of each", name, lines, len(e.items(name)), maxListItems)
		}
	}
	e.focus = slices.IndexFunc(e.slots, func(s slot) bool { return s.name == model.FieldLinks }) + maxListItems - 1
	e.paste("/more")
	if got := len(e.items(model.FieldLinks)); got != maxListItems || len(e.slots) != len(model.CardFields)-2+2*maxListItems {
		t.Errorf("typing in the last link: %d links, %d lines", got, len(e.slots))
	}
	c.Decisions.Value = c.Decisions.Value[:maxListItems-1]
	if e := newEditor(model.Agent{Title: "t"}, c); len(slices.DeleteFunc(slices.Clone(e.slots), func(s slot) bool { return s.name != model.FieldDecisions })) != maxListItems {
		t.Error("a list one short of full has no line to type its last item into")
	}
}

// The view scrolls only until its end shows; k scrolls back at once.
func TestAgentViewScrollStops(t *testing.T) {
	m, _ := openModel(t, cardFixture(t), 80, 24, 0, 1)
	end := m.maxScroll()
	if end == 0 {
		t.Fatal("the view fits 80×24")
	}
	for range end + 5 {
		m = press(t, m, "j")
	}
	if m.open.scroll != end {
		t.Errorf("scrolled to %d, want %d", m.open.scroll, end)
	}
	if m = press(t, m, "k"); m.open.scroll != end-1 {
		t.Errorf("k from the end: %d", m.open.scroll)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "SESSION") {
		t.Error("the view's end isn't shown")
	}
}

// A board change refreshes the open agent's view; a process that came back
// is read again.
func TestAgentViewRefetches(t *testing.T) {
	m, api := openModel(t, cardFixture(t), 120, 32, 0, 1)
	race := m.open.id
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	m = settle(t, next.(Model), cmd)
	if api.detailed[race] != 2 {
		t.Errorf("%d fetches of the view after a change", api.detailed[race])
	}
	m.open.polling, m.open.gone = false, true
	next, cmd = m.Update(agentMsg{id: race, detail: model.AgentDetail{Agent: m.open.detail.Agent}})
	if !next.(Model).open.polling || cmd == nil {
		t.Error("a live agent nothing reads wasn't read again")
	}
}

// Opening an agent reads its card and facts before marking it read, so
// changes are judged from the previous look: the first read's seen and
// seen_at, which refetches keep using though the daemon's have moved. A
// never-viewed agent has its facts read from the conversation's start.
func TestAgentViewReadsTheCardBeforeMarkingRead(t *testing.T) {
	f := cardFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Unread = true
	seenAt := testNow.Add(-3 * time.Hour)
	m, api := openModelWith(t, f, 120, 32, 0, 1, func(api *fakeAPI) {
		c := rowCard(*race)
		c.Seen, c.SeenAt = 1, seenAt
		api.cards = map[string]model.Card{race.ID: c}
	})
	if len(api.cardReads) != 1 || api.cardReads[0].since != nil {
		t.Errorf("card reads %+v, want one as the daemon judges it", api.cardReads)
	}
	if len(api.factReads) != 1 || !api.factReads[0].since.Equal(seenAt) {
		t.Errorf("fact reads %+v, want since %v", api.factReads, seenAt)
	}
	if len(api.acts) != 1 || api.acts[0].action != model.ActionSeen || api.acts[0].id != race.ID {
		t.Errorf("acts %+v, want it marked read after", api.acts)
	}
	if !m.open.based || m.open.seen != 1 || !m.open.seenAt.Equal(seenAt) {
		t.Errorf("where you were: based %v, seen %d at %v", m.open.based, m.open.seen, m.open.seenAt)
	}

	api.mu.Lock()
	c := api.cards[race.ID]
	c.Seen, c.SeenAt = 1, testNow
	api.cards[race.ID] = c
	api.mu.Unlock()
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	settle(t, next.(Model), cmd)
	if last := api.cardReads[len(api.cardReads)-1]; last.since == nil || *last.since != 1 {
		t.Errorf("the refetch read the card %+v, want since version 1", last)
	}
	if last := api.factReads[len(api.factReads)-1]; !last.since.Equal(seenAt) {
		t.Errorf("the refetch read the facts since %v, want %v", last.since, seenAt)
	}

	_, api = openModel(t, cardFixture(t), 120, 32, 1, 0)
	if len(api.factReads) != 1 || !api.factReads[0].since.Equal(time.Unix(0, 0)) {
		t.Errorf("an agent you never looked at: facts read since %+v, want its conversation's beginning", api.factReads)
	}
}

// A failed first card read marks nothing read and reads no facts, since
// the previous look is unknown. The card is retried as a first read after
// cardRetry and at each refetch; once one works the agent is marked read
// and its facts are read since the previous look.
func TestAgentViewFirstReadFails(t *testing.T) {
	f := cardFixture(t)
	race := f.Board.Columns[0].Rows[1]
	seenAt := testNow.Add(-3 * time.Hour)
	m, api := openModelWith(t, f, 120, 32, 0, 1, func(api *fakeAPI) {
		c := rowCard(race)
		c.Seen, c.SeenAt = 1, seenAt
		api.cards = map[string]model.Card{race.ID: c}
		api.cardErr = errors.New("the store is busy")
	})
	if len(api.acts) != 0 || len(api.factReads) != 0 || m.open.based || m.open.cardErr != "the store is busy" {
		t.Fatalf("after a first read that failed: acts %+v, fact reads %+v, based %v, %q", api.acts, api.factReads, m.open.based, m.open.cardErr)
	}
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "can't read its card: the store is busy") {
		t.Errorf("the view:\n%s", plain)
	}
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	m, timers := settleTimers(t, next.(Model), cmd)
	if last := api.cardReads[len(api.cardReads)-1]; len(api.cardReads) != 2 || last.since != nil || len(api.acts) != 0 {
		t.Errorf("a refetch: card reads %+v, acts %+v; want a first read again, nothing marked", api.cardReads, api.acts)
	}
	due, ok := timerOf[cardDueMsg](timers)
	if !ok || due.d != cardRetry {
		t.Fatalf("timers %+v, want the card read again %v later", timers, cardRetry)
	}
	api.mu.Lock()
	api.cardErr = nil
	api.mu.Unlock()
	next, cmd = m.Update(due.msg)
	m = settle(t, next.(Model), cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionSeen || api.acts[0].id != race.ID {
		t.Errorf("acts %+v, want it marked read once its card was read", api.acts)
	}
	if !m.open.based || m.open.seen != 1 || !m.open.seenAt.Equal(seenAt) || m.open.cardErr != "" || m.open.card == nil {
		t.Errorf("where you were: based %v, seen %d at %v, %q", m.open.based, m.open.seen, m.open.seenAt, m.open.cardErr)
	}
	if len(api.factReads) != 1 || !api.factReads[0].since.Equal(seenAt) {
		t.Errorf("fact reads %+v, want one since %v", api.factReads, seenAt)
	}
	// Once one has worked there are no more first reads: a due retry is
	// dropped, and a late first read is not used as the baseline.
	reads := len(api.cardReads)
	if _, cmd := m.Update(due.msg); cmd != nil {
		t.Error("a retry due after a first read worked read the card again")
	}
	late := cardMsg{id: race.ID, gen: m.open.gen, first: true, cardAsked: true, card: rowCard(race)}
	if next, _ := m.Update(late); next.(Model).open.seen != 1 || len(api.cardReads) != reads {
		t.Error("a late first read moved where you were")
	}
}

// A first card read that keeps failing marks the agent read anyway after
// firstTries. One closed before any read worked is marked read on close.
func TestAgentViewNeverReadsTheCard(t *testing.T) {
	m, api := openModelWith(t, cardFixture(t), 120, 32, 0, 1, func(api *fakeAPI) { api.cardErr = errors.New("the store is busy") })
	for try := 2; try <= firstTries; try++ {
		if len(api.acts) != 0 {
			t.Fatalf("marked read after %d tries", try-1)
		}
		next, cmd := m.Update(cardDueMsg{id: m.open.id, gen: m.open.gen})
		m = settle(t, next.(Model), cmd)
	}
	if len(api.acts) != 1 || api.acts[0].action != model.ActionSeen || len(api.cardReads) != firstTries {
		t.Errorf("after %d tries: acts %+v, card reads %d", firstTries, api.acts, len(api.cardReads))
	}
	if len(m.toasts) != 0 {
		t.Errorf("toasts %+v", m.toasts)
	}

	m, api = openModelWith(t, cardFixture(t), 120, 32, 0, 1, func(api *fakeAPI) { api.cardErr = errors.New("the store is busy") })
	m, cmd := pressCmd(t, m, "esc")
	settle(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionSeen {
		t.Errorf("closed before its card was read: acts %+v, want it marked read", api.acts)
	}
	// And one stepped away from to the next: each marked once.
	m, api = openModelWith(t, cardFixture(t), 120, 32, 0, 0, func(api *fakeAPI) { api.cardErr = errors.New("the store is busy") })
	m, cmd = pressCmd(t, m, "]")
	m = settle(t, m, cmd)
	m, cmd = pressCmd(t, m, "esc")
	settle(t, m, cmd)
	if len(api.acts) != 2 || api.acts[0].id == api.acts[1].id {
		t.Errorf("stepped from one to the next, then closed: acts %+v, want each marked once", api.acts)
	}
}

// Facts are read only while the Overview shows: a view opened on the
// Transcript reads the card, marks it read, and reads facts once the
// Overview shows; a refetch meanwhile reads only the card.
func TestAgentViewReadsFactsOnTheOverview(t *testing.T) {
	f := cardFixture(t)
	m, api := apiModel(t, f, 120, 32)
	api.facts = map[string]model.Facts{}
	m.col, m.rows[0] = 0, 1
	m.track()
	m, cmd := pressCmd(t, m, "t")
	m = settle(t, m, cmd)
	if m.open.tab != tabTranscript || len(api.cardReads) != 1 || len(api.factReads) != 0 || len(api.acts) != 1 || !m.open.based {
		t.Fatalf("opened on its Transcript: tab %d, card reads %d, fact reads %+v, acts %+v", m.open.tab, len(api.cardReads), api.factReads, api.acts)
	}
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	m = settle(t, next.(Model), cmd)
	if len(api.cardReads) != 2 || len(api.factReads) != 0 {
		t.Errorf("a refetch on its Transcript: card reads %d, fact reads %+v; want the card alone", len(api.cardReads), api.factReads)
	}
	m, cmd = pressCmd(t, m, "1")
	m = settle(t, m, cmd)
	if len(api.factReads) != 1 || !api.factReads[0].since.Equal(time.Unix(0, 0)) || m.open.facts == nil {
		t.Errorf("on its Overview: fact reads %+v, want one since you never looked", api.factReads)
	}
}

// While a live agent's Overview shows, its facts are reread factsEvery
// after each read, one due at a time; not on another tab or after the run
// ends.
func TestAgentViewRefreshesFacts(t *testing.T) {
	f := cardFixture(t)
	m, api := apiModel(t, f, 120, 32)
	api.facts = map[string]model.Facts{}
	m.col, m.rows[0] = 0, 1
	m.track()
	m, cmd := pressCmd(t, m, "d")
	m, timers := settleTimers(t, m, cmd)
	due, ok := timerOf[factsDueMsg](timers)
	if !ok || due.d != factsEvery || len(api.factReads) != 1 {
		t.Fatalf("timers %+v, fact reads %d; want the facts read again %v later", timers, len(api.factReads), factsEvery)
	}
	// A refetch meanwhile reads them but sets no second timer.
	next, cmd := m.Update(noticeMsg{event: client.Event{Type: client.EventChange}})
	m, timers = settleTimers(t, next.(Model), cmd)
	if _, again := timerOf[factsDueMsg](timers); again || len(api.factReads) != 2 {
		t.Errorf("a refetch: fact reads %d, a second timer %v", len(api.factReads), again)
	}
	next, cmd = m.Update(due.msg)
	m, timers = settleTimers(t, next.(Model), cmd)
	if len(api.factReads) != 3 || len(api.cardReads) != 2 {
		t.Errorf("when due: fact reads %d, card reads %d; want the facts alone", len(api.factReads), len(api.cardReads))
	}
	if due, ok = timerOf[factsDueMsg](timers); !ok {
		t.Fatal("no next read due")
	}
	m, cmd = pressCmd(t, m, "2")
	m = settle(t, m, cmd)
	if next, cmd := m.Update(due.msg); cmd != nil || len(api.factReads) != 3 {
		t.Errorf("due on its Transcript: read %d, cmd %v", len(api.factReads), cmd != nil)
	} else {
		m = next.(Model)
	}

	ended := f
	ended.Board.Columns[0].Rows[1].Activity = model.ActivityEnded
	m, api = apiModel(t, ended, 120, 32)
	m.col, m.rows[0] = 0, 1
	m.track()
	m, cmd = pressCmd(t, m, "d")
	if _, timers = settleTimers(t, m, cmd); len(api.factReads) != 1 {
		t.Errorf("an ended agent: fact reads %d", len(api.factReads))
	}
	if _, ok := timerOf[factsDueMsg](timers); ok {
		t.Error("an ended agent's facts are read again")
	}
}

// Enter or o on an already-read agent notes the look, as opening does; an
// unread one is marked read once, by Enter's own code; one it couldn't go
// to isn't a look.
func TestEnterNotesTheLook(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	digest, race := m.board.Columns[0].Rows[0], m.board.Columns[0].Rows[1]
	for _, tt := range []struct {
		name  string
		msg   tea.Msg
		looks []string
	}{
		{"Enter to an agent attn hosts, read", wentMsg{agent: race}, []string{race.ID}},
		{"o, or Enter, to its tab, read", enteredMsg{agent: race}, []string{race.ID}},
		{"o, or Enter, to its tab, unread", enteredMsg{agent: digest}, []string{digest.ID}},
		{"o, or Enter, that couldn't go", enteredMsg{agent: race, err: errors.New("no such tab")}, nil},
	} {
		api.acts = nil
		next, cmd := m.Update(tt.msg)
		settle(t, next.(Model), cmd)
		var looks []string
		for _, a := range api.acts {
			if a.action == model.ActionSeen {
				looks = append(looks, a.id)
			}
		}
		if !slices.Equal(looks, tt.looks) || len(looks) != len(api.acts) {
			t.Errorf("%s: acts %+v, want seen of %q", tt.name, api.acts, tt.looks)
		}
	}
}

// Marking an opened agent read can fail, and a toast says so. A failed
// look at an already-read agent is silent.
func TestOpenAgentMarkReadFails(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	api.err = errors.New("attn.db is full")
	m, cmd := pressCmd(t, m, "d")
	m = settle(t, m, cmd)
	if len(m.toasts) != 1 || m.toasts[0].text != "mark read “M5 weekly digest”: attn.db is full" {
		t.Errorf("toasts %+v", m.toasts)
	}

	m, api = openModelWith(t, cardFixture(t), 120, 32, 0, 1, func(api *fakeAPI) { api.err = errors.New("attn.db is full") })
	if len(api.acts) != 1 || len(m.toasts) != 0 {
		t.Errorf("a look at one read already that failed: acts %+v, toasts %+v", api.acts, m.toasts)
	}
}
