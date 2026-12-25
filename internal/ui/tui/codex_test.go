package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const codexThread = "01b00000-0000-7000-8000-000000000054"

// codexSession makes a a thread of Codex's server that attn can't tell the
// terminal of, in folder proj-1.
func codexSession(a *model.Agent) {
	a.Harness, a.SessionID, a.PID, a.Kind = model.HarnessCodex, codexThread, 0, model.KindInteractive
	a.Cwd, a.Folder, a.Job, a.TTY, a.Terminal = "/Users/test/projects/proj-1", "proj-1", "", "", ""
}

// codexStatus lists Codex as its daemon does.
func codexStatus(f *fixture) {
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessCodex, Name: "Codex",
		Capabilities: []string{"hooks", "transcripts", "end", "quit", "arguments", "versions", "tokens", "served", "hosts_alone", "restart", "move", "reply", "queue"}})
}

// Where attn can't tell which terminal shows a thread, Enter and its view say
// so, and name no command of another harness's.
func TestEnterOnACodexThreadNoTerminalIsKnownOf(t *testing.T) {
	f := backgroundFixture(t, codexSession)
	codexStatus(&f)
	m, _, term := enterModel(t, f, 120, 32)
	m = onAgent(t, m, nightlyID)
	a, _ := m.current()
	for form, want := range map[placeForm]string{noPlace: "", shortPlace: "terminal ?", longPlace: "terminal unknown"} {
		if got := ansi.Strip(m.place(a, form)); got != want {
			t.Errorf("its card says %q, want %q", got, want)
		}
	}
	placed := a
	placed.TTY = "/dev/ttys001"
	if got := m.place(placed, longPlace); got != "" {
		t.Errorf("one whose terminal is known says %q", got)
	}
	if got := m.enterHint(a); got != "where is it" {
		t.Errorf("Enter's hint %q", got)
	}
	m, cmd := pressCmd(t, m, "enter")
	if cmd != nil {
		m = runAll(t, m, cmd)
	}
	want := "attn can't tell which terminal shows “nightly import”, which Codex's server runs: it's in proj-1"
	if got := toastTexts(m); !slices.Equal(got, []string{want}) || len(term.refs) != 0 {
		t.Errorf("toasts %q, the terminal asked %+v\nwant %q", got, term.refs, want)
	}
	if got := ansi.Strip(strings.Join(m.where(a, 120), "\n")); !strings.Contains(got, "attn can't tell") {
		t.Errorf("its view says:\n%s", got)
	}
	for _, line := range append(m.needsYou(a, 160), m.session(160)...) {
		if s := ansi.Strip(line); strings.Contains(s, "claude") || strings.Contains(s, "opencode") || strings.Contains(s, "/clear") {
			t.Errorf("another harness's words: %q", s)
		}
	}
}

func TestPickUpACodexAgent(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	ended := &f.Board.Columns[0].Rows[2]
	codexSession(ended)
	ended.Activity, ended.Because = model.ActivityEnded, model.BecauseExited
	ended.Actions = slices.DeleteFunc(slices.Clone(ended.Actions), func(s string) bool { return s == model.ActionResume })
	m := press(t, boardModel(t, f, 120, 32), "j", "j", "u")
	if m.pickUp == nil || m.pickUp.ID != ended.ID {
		t.Fatalf("u: %+v", m.pickUp)
	}
	if got := pickUpText(*m.pickUp, m.harnessWord(*m.pickUp), testNow); got != "Its process has ended. attn can't start Codex here: run this in a terminal, and the same agent goes on as its conversation resumes." {
		t.Errorf("text %q", got)
	}
	if got := ansi.Strip(m.pickUpBox(*m.pickUp)); !strings.Contains(got, "codex resume "+codexThread) {
		t.Errorf("the panel:\n%s", got)
	}
	if lines := m.needsYou(*ended, 160); !strings.Contains(ansi.Strip(lines[len(lines)-1]), "resume it in its folder (codex resume)") {
		t.Errorf("the needs-you line %q", ansi.Strip(lines[len(lines)-1]))
	}
}

// A Codex that runs its own threads has a process; a thread of its server's
// is read in that server, and in its TUI where attn can tell which it is.
func TestACodexAgentsProcesses(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	m := boardModel(t, f, 120, 32)
	thread := f.Board.Columns[0].Rows[2]
	codexSession(&thread)
	own := thread
	own.PID = 901
	server := &model.Process{PID: 801, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow}
	tui := model.Process{PID: 901, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow, Shows: 1, Server: server}
	for _, tt := range []struct {
		name string
		a    model.Agent
		p    *model.Process
		gone bool
		want []string
	}{
		{"its terminal unknown", thread, &model.Process{Server: server}, false, []string{"its TUI", "– (attn can't tell which shows it)", "shared by every Codex session"}},
		{"placed", thread, &tui, false, []string{"pid 901", "shows 1 session", "shared by every Codex session"}},
		{"its server gone", thread, nil, true, []string{"none: Codex's server, which runs it, isn't there now"}},
		{"its own process", own, &model.Process{PID: 901, StartedAt: testNow.Add(-time.Hour), ReadAt: testNow}, false, []string{"901"}},
		{"which ended", own, nil, true, []string{"none: its process has ended"}},
	} {
		m.open.process, m.open.gone = tt.p, tt.gone
		got := ansi.Strip(strings.Join(m.processLines(tt.a, 160), "\n"))
		for _, want := range tt.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in\n%s", tt.name, want, got)
			}
		}
	}
	if got := startsNext(own); got != "/new, a resume or a fork" {
		t.Errorf("its next conversation: %q", got)
	}
}

// codexAPI makes the fake daemon answer for Codex agent id, with made-up
// values in the shapes its adapter gives them: a question it asked without
// waiting and your answer, a patch of two files, a subagent with one of its
// own, and a command left running.
func codexAPI(api *fakeAPI, id string) {
	api.processes[id] = model.Process{Server: &model.Process{PID: 801, StartedAt: testNow.Add(-5 * time.Hour), Processes: 3, Under: []model.ProcessCount{{Name: "go", Count: 2}},
		CPUPercent: 41, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 604_000_000, ReadAt: testNow}}
	api.facts[id] = model.Facts{
		Prompt:    &model.Fact{Text: "fix the lexer", At: testNow.Add(-20 * time.Minute), From: model.FromTranscript},
		Words:     &model.Fact{Text: "The lexer passes.", At: testNow.Add(-5 * time.Minute), From: model.FromTranscript},
		ToolCalls: model.Fact{Count: 7, At: testNow.Add(-5 * time.Minute), From: model.FromTranscript},
		Files:     model.Fact{Count: 2, Items: []string{"go.mod", "lexer.go"}, From: model.FromTranscript},
		Commits:   model.Fact{Count: 1, Items: []string{"fix: fake lexer"}, From: model.FromTranscript},
	}
	call := func(name, input string, failed bool, lines ...string) *model.ToolCall {
		return &model.ToolCall{Name: name, Input: input, Result: &model.ToolResult{Error: failed, Lines: len(lines), Head: lines}}
	}
	api.transcripts = map[string][]model.Record{transcriptKey(id, ""): {
		{ID: "8.0", At: testNow.Add(-20 * time.Minute), Kind: model.RecordPrompt, Text: "fix the lexer"},
		{ID: "12.0", At: testNow.Add(-19 * time.Minute), Kind: model.RecordTool, Tool: call("Bash", "go test ./lexer", true, "--- FAIL: TestFakeLex", "FAIL")},
		{ID: "16.0", At: testNow.Add(-18 * time.Minute), Kind: model.RecordText, Text: "Keep the old tokens?\n- keep\n- drop"},
		{ID: "20.0", At: testNow.Add(-16 * time.Minute), Kind: model.RecordTool, Tool: call("request_user_input_async", "Keep the old tokens?", false, "drop")},
		{ID: "24.0", At: testNow.Add(-14 * time.Minute), Kind: model.RecordTool, Tool: call("apply_patch", "go.mod, lexer.go", false)},
		{ID: "28.0", At: testNow.Add(-12 * time.Minute), Kind: model.RecordTool, Tool: call("spawn_agent", "look for callers", false, "Fakename: pending_init")},
		{ID: "32.0", At: testNow.Add(-6 * time.Minute), Kind: model.RecordNotice, Notice: model.NoticeInterrupted, Text: "interrupted by you"},
		{ID: "36.0", At: testNow.Add(-5 * time.Minute), Kind: model.RecordText, Text: "The lexer passes."},
	}}
	api.work = map[string]model.Work{id: {Running: model.WorkCounts{Subagents: 1, Shells: 1}, Items: []model.WorkItem{
		{ID: "call_fake1.0", Kind: model.WorkShell, Label: "go test ./...", Status: model.WorkRunning, StartedAt: testNow.Add(-4 * time.Minute)},
		{ID: "01b00000-0000-7000-8000-000000000056", Kind: model.WorkSubagent, Parent: "01b00000-0000-7000-8000-000000000055", Type: "Fakenick", Label: "look closer",
			Status: model.WorkFinished, StartedAt: testNow.Add(-11 * time.Minute), EndedAt: testNow.Add(-10 * time.Minute), Readable: true},
		{ID: "01b00000-0000-7000-8000-000000000055", Kind: model.WorkSubagent, Type: "Fakename", Label: "look for callers", Status: model.WorkRunning,
			StartedAt: testNow.Add(-12 * time.Minute), Readable: true},
		{ID: "exec-fake", Kind: model.WorkShell, Label: "make lint", Status: model.WorkFailed, StartedAt: testNow.Add(-15 * time.Minute), EndedAt: testNow.Add(-13 * time.Minute), Readable: true},
	}}}
}

// A Codex agent's view says what any other's does, in Codex's words alone:
// its Overview, its transcript and what runs behind its turn.
func TestCodexAgentViewGolden(t *testing.T) {
	for name, keys := range map[string][]string{
		"agent_codex_160x40": nil, "agent_codex_transcript_160x40": {"2"}, "agent_codex_transcript_80x24": {"2"}, "agent_codex_background_160x40": {"5"},
	} {
		t.Run(name, func(t *testing.T) {
			f := cardFixture(t)
			codexStatus(&f)
			a := &f.Board.Columns[0].Rows[0]
			codexSession(a)
			a.Model, a.Version = "gpt-fake", "0.180.0"
			a.Context = model.ContextOf(64_600, 258_400)
			a.Spent = &model.Spent{Input: 15_432, Output: 334, Reasoning: 106, CacheRead: 122_512}
			w, h := 160, 40
			if strings.HasSuffix(name, "_80x24") {
				w, h = 80, 24
			}
			m, _ := openModelWith(t, f, w, h, 0, 0, func(api *fakeAPI) { codexAPI(api, a.ID) })
			m = pressAll(t, m, keys...)
			golden(t, name, m)
			fitsTheWindow(t, m)
			if s := ansi.Strip(m.View().Content); strings.Contains(s, "Claude") || strings.Contains(s, "OpenCode") {
				t.Error("another harness's word on a Codex agent's view")
			}
		})
	}
}

// N starts a Codex on this Mac, and offers none on a host, even one whose node
// says it runs it.
func TestNewAgentOfCodex(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	m, api := apiModel(t, f, 120, 32)
	api.mu.Lock()
	api.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev",
		Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}, {ID: model.HarnessCodex, Name: "Codex"}}}}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m, cmd := pressCmd(t, m, "N")
	m = press(t, settle(t, m, cmd), "shift+tab")
	if plain := ansi.Strip(m.View().Content); m.picker.harness != model.HarnessCodex || !strings.Contains(plain, "New agent on this Mac  Codex in attn's tmux, opened here") {
		t.Errorf("shift+tab: on %q of %q\n%s", m.picker.harness, m.picker.harnesses, plain)
	}
	if onBox := press(t, m, "tab"); onBox.picker.host != "box" || !slices.Equal(onBox.picker.harnesses, []string{model.HarnessClaude}) {
		t.Errorf("tab to box: %q of %q", onBox.picker.host, onBox.picker.harnesses)
	}
	dir := t.TempDir()
	m, look := pressCmd(t, typePicker(t, m, dir), "enter")
	next, start := m.Update(look())
	settle(t, next.(Model), start)
	if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessCodex || api.starts[0].Dir != dir || api.starts[0].Host != "" {
		t.Errorf("started %+v", api.starts)
	}
}
