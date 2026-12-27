package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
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

// N starts a Codex on this Mac.
func TestNewAgentOfCodex(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	m, api := apiModel(t, f, 120, 32)
	m, cmd := pressCmd(t, m, "N")
	m = press(t, settle(t, m, cmd), "shift+tab")
	if plain := ansi.Strip(m.View().Content); m.picker.harness != model.HarnessCodex || !strings.Contains(plain, "New agent  Codex in attn's tmux, opened here") {
		t.Errorf("shift+tab: on %q of %q\n%s", m.picker.harness, m.picker.harnesses, plain)
	}
	dir := t.TempDir()
	m, look := pressCmd(t, typePicker(t, m, dir), "enter")
	next, start := m.Update(look())
	settle(t, next.(Model), start)
	if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessCodex || api.starts[0].Dir != dir || api.starts[0].Host != "" {
		t.Errorf("started %+v", api.starts)
	}
}

// codexThere is Codex on a host as its node says it: installed, signed in, its
// hooks not in it, each change made to it.
func codexThere(changes ...func(*model.HostHarness)) model.HostHarness {
	hh := model.HostHarness{ID: model.HarnessCodex, Name: "Codex", Version: "0.180.0", SignedIn: new(true), Method: "chatgpt"}
	for _, change := range changes {
		change(&hh)
	}
	return hh
}

// On a host, N starts a Codex as it does here, saying before Enter that attn's
// hooks go in it, or that those in it wait for you, and nothing where it runs
// them, or where nothing tells that it does. One that is missing says where to
// get it.
func TestNewAgentOfCodexOnAHost(t *testing.T) {
	const puts = "puts attn's hooks in Codex on box, which attn host remove takes out"
	const waits = "attn's hooks in it wait for you: trust them there"
	for _, c := range []struct {
		name  string
		hh    model.HostHarness
		says  string
		hooks bool
	}{
		{"no hooks yet", codexThere(), puts, true},
		{"its hooks trusted", codexThere(plugged), "", false},
		{"its hooks not trusted", codexThere(func(hh *model.HostHarness) { hh.HooksWaiting = "trust them there" }), waits, false},
		{"nothing tells", codexThere(func(hh *model.HostHarness) { hh.HooksUnsure = "Codex didn't say" }), "", false},
	} {
		m, api := boxPicker(t, 120, 32, c.hh)
		m = press(t, m, "shift+tab")
		plain := ansi.Strip(m.View().Content)
		if !strings.Contains(plain, "New agent on box  Codex in attn's tmux, opened here") || !strings.Contains(plain, c.says) ||
			strings.Contains(plain, puts) != (c.says == puts) || strings.Contains(plain, waits) != (c.says == waits) {
			t.Errorf("%s: want %q in\n%s", c.name, c.says, plain)
		}
		m, cmd := pressCmd(t, m, "enter")
		run(t, m, cmd)
		if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessCodex || api.starts[0].Host != "box" || api.starts[0].Hooks != c.hooks {
			t.Errorf("%s: started %+v", c.name, api.starts)
		}
	}
	m, api := boxPicker(t, 120, 32, codexThere(missing))
	m, _ = pressCmd(t, press(t, m, "shift+tab"), "enter")
	if m.picker == nil || !strings.HasPrefix(m.picker.note, "Codex isn't on box's login PATH: install it there (https://") || len(api.starts) != 0 {
		t.Errorf("Enter where it is missing: %+v, started %+v", m.picker, api.starts)
	}
}

// codexOn has fresh say whether Claude there (nil for one that is missing) and
// Codex are signed in.
func codexOn(claude *bool, in bool) func(api *fakeAPI) {
	return func(api *fakeAPI) {
		freshOf(api).Harnesses = []model.HostHarness{
			{ID: model.HarnessClaude, Name: "Claude Code", Version: "2.1.328", SignedIn: claude, Missing: claude == nil, Hooks: true},
			codexThere(func(hh *model.HostHarness) { hh.SignedIn = &in }),
		}
	}
}

// A Codex signed out beside a Claude that can run is nothing wrong with its
// host: N opens the picker, whose Enter on Codex signs it in first, and the
// palette offers it only while it is signed out. Where nothing there can run, N
// signs it in, by a code you type in a browser.
func TestSignsCodexIn(t *testing.T) {
	signsIn := func(t *testing.T, m Model, cmd tea.Cmd, here *fakeOpener) {
		t.Helper()
		if cmd == nil || len(here.signIns) != 1 || here.opened[len(here.opened)-1] != "sign in fresh codex" || m.opening == nil || m.opening.what != "Signing Codex in on fresh" ||
			!strings.Contains(ansi.Strip(here.signIns[0].Before), "type the code there: it is good for 15 minutes. ctrl+c goes back to the board.") {
			t.Fatalf("opened %q, opening %+v, toasts %q", here.opened, m.opening, toastTexts(m))
		}
	}
	model120 := func(t *testing.T, says func(*fakeAPI)) (Model, *fakeOpener) {
		t.Helper()
		m, api, here := signInModel(t, 120, 32)
		return serve(t, m, api, func() { says(api) }), here
	}

	m, here := model120(t, codexOn(new(true), false))
	if h := m.hostSelected(); m.toSignIn(h) != "" || len(m.hostProblems(h)) != 1 || m.hostProblems(h)[0].short != "codex not signed in" || m.hostProblems(h)[0].trouble != merelySo || len(m.hostFixes(h)) != 0 {
		t.Errorf("beside Claude: signs in %q first, wrong there %+v, fixes %q", m.toSignIn(h), m.hostProblems(h), m.hostFixes(h))
	}
	if screen := ansi.Strip(switchBy(t, m, "d").View().Content); !strings.Contains(screen, "0.180.0 · not signed in · attn's hooks go in as an agent starts") {
		t.Errorf("its details\n%s", screen)
	}
	if _, offers := m.signInsHere(); !slices.Equal(offers, []string{model.HarnessCodex}) {
		t.Errorf("the palette signs in %q", offers)
	}
	picking := press(t, pickerOnFresh(t, m), "shift+tab")
	picking, cmd := pressCmd(t, picking, "enter")
	signsIn(t, picking, cmd, here)

	m, _ = model120(t, codexOn(new(true), true))
	if _, offers := m.signInsHere(); len(offers) != 0 {
		t.Errorf("signed in, the palette signs in %q", offers)
	}

	m, here = model120(t, codexOn(nil, false))
	if fixes := m.hostFixes(m.hostSelected()); !slices.Equal(fixes, []string{"N signs it in, as attn host signin fresh --harness codex does"}) || len(m.hostProblems(m.hostSelected())) != 1 {
		t.Errorf("alone: fixes %q, wrong there %+v", fixes, m.hostProblems(m.hostSelected()))
	}
	m, cmd = pressCmd(t, m, "N")
	signsIn(t, m, cmd, here)
}

// Adding a host never goes on to sign Codex in, by its node or its doctor, nor
// waits to hear whether it is: its sign-in is yours to ask for. Claude's goes on
// beside it, and where Codex alone is there, the toast says what signs it in.
func TestAddHostLeavesCodexsSignIn(t *testing.T) {
	const found = "✗ codex   codex 0.180.0 at /usr/bin/codex; not signed in: attn host signin sb3 --harness codex signs it in; attn's hooks go in as an agent starts"
	m, api, _ := signInModel(t, 120, 32)
	for _, c := range []struct {
		name   string
		claude *bool
		want   string
	}{
		{"Claude signed in", new(true), ""},
		{"Claude signed out", new(false), model.HarnessClaude},
		{"no Claude", nil, ""},
	} {
		at := serve(t, m, api, func() { codexOn(c.claude, false)(api) })
		at.status.Harnesses = []model.HarnessStatus{{ID: model.HarnessCodex, Default: true}}
		if got := at.needsSignIn(at.hostSelected(), heard{toLook: []string{found}}); got != c.want {
			t.Errorf("%s: goes on to sign in %q, want %q", c.name, got, c.want)
		}
		if c.claude == nil {
			const says = "fresh connected: N signs Codex in there"
			if got := at.addedWords("fresh", heard{toLook: []string{found}}); got != says {
				t.Errorf("%s: %q, want %q", c.name, got, says)
			}
		}
	}
	unsaid := m.hostSelected()
	unsaid.Harnesses = []model.HostHarness{{ID: model.HarnessClaude, SignedIn: new(true)}, {ID: model.HarnessCodex}}
	if signInUnsaid([]model.Host{unsaid}, "fresh") {
		t.Error("waits to hear whether Codex is signed in")
	}
}

// A sign-in you declined as the host asked, having found Codex signed in or
// not telling, is no word on whether it is: the board goes by what the host's
// node says once it has asked again. Signed in, what you were at goes on.
func TestDecliningCodexsSignIn(t *testing.T) {
	declined := &terminal.HandoverError{Left: true, Unchanged: true, Err: errors.New("exit status 4")}
	unsure := func(api *fakeAPI) {
		freshOf(api).Harnesses = []model.HostHarness{codexThere(func(hh *model.HostHarness) { hh.SignedIn, hh.Method = nil, "" })}
	}
	for _, c := range []struct {
		name  string
		err   error
		then  signInFor
		later func(*fakeAPI)
		took  time.Duration
		says  string
		picks bool
	}{
		{"signed in", declined, signInAlone, codexOn(new(true), true), time.Second, "Codex is signed in on fresh", false},
		{"signed in, on the way to an agent", declined, signInToPick, codexOn(new(true), true), time.Second, "", true},
		{"it can't tell", declined, signInToPick, unsure, time.Second, "attn can't tell whether Codex is signed in on fresh, and any sign-in it has stands", false},
		{"signed out after all", declined, signInAlone, codexOn(new(true), false), hostSettles, "Codex still isn't signed in on fresh", false},
		{"one begun, then left", &terminal.HandoverError{Left: true, Err: errors.New("exit status 130")}, signInAlone, codexOn(new(true), true), 0, "Codex still isn't signed in on fresh", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, _ := signInModel(t, 120, 32)
			m = serve(t, m, api, func() { codexOn(new(true), false)(api) })
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				time.AfterFunc(time.Second, func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					c.later(api)
				})
				_, read := m.Update(signedInMsg{host: "fresh", harness: model.HarnessCodex, then: c.then, level: m.hostView.level, err: c.err})
				at := m
				for _, msg := range msgsOf(read) {
					if msg, ok := msg.(signInReadMsg); ok {
						next, _ := m.Update(msg)
						at = next.(Model)
					}
				}
				if took := time.Since(began); took < c.took || took > c.took+2*hostSettleEvery {
					t.Errorf("read the hosts for %s, want %s", took, c.took)
				}
				if lastToast(at) != c.says || (at.picker != nil) != c.picks {
					t.Errorf("picker %+v, toasts %q; want %q", at.picker, toastTexts(at), c.says)
				}
				time.Sleep(time.Second)
			})
		})
	}
}

// A Codex that attn hosts on another host ends from the board as one here does: D
// asks where that would cut something short, X's confirmation says that its Codex
// ends, and e ends it. Restarting it onto a new version, or moving one of yours
// there into attn, is offered nowhere: the rows say why they don't apply, and a
// restart of all counts none.
func TestACodexOnAnotherHostEnds(t *testing.T) {
	f := hostedFixture(t)
	codexStatus(&f)
	f.Board.Harnesses = append(f.Board.Harnesses, model.HarnessVersions{ID: model.HarnessCodex, Installed: "0.181.0", Behind: 1})
	race := &f.Board.Columns[0].Rows[1]
	race.Host, race.RunID, race.Harness, race.Version = "box", "box/r-0123456789ab", model.HarnessCodex, "0.180.0"

	m, _ := apiModel(t, f, 120, 32)
	m = press(t, m, "j", "X")
	if m.form == nil || !strings.Contains(ansi.Strip(m.formBox(*m.form)), "attn ends its Codex; u resumes it later") {
		t.Errorf("X on one at its prompt: %+v", m.form)
	}
	for _, busy := range []string{"has 1 other session running", "may be working"} {
		race.Busy = busy
		for key, action := range map[string]string{"D": model.ActionDone, "X": model.ActionDrop} {
			m, api := apiModel(t, f, 120, 32)
			api.result = model.ActionResult{Agent: archivedAs(*race, action), Change: 9, Ending: race.RunID}
			m = press(t, m, "j", key)
			if m.form == nil || m.form.busy != "“token refresh, safely” "+busy || len(api.acts) != 0 {
				t.Fatalf("%s on one that %s: form %+v, acts %+v; want it to ask", key, busy, m.form, api.acts)
			}
			m, cmd := pressCmd(t, m, keyEndIt)
			m = run(t, m, cmd)
			if len(api.acts) != 1 || api.acts[0].action != action || api.acts[0].req.Process != model.ProcessEnd ||
				len(m.toasts) != 1 || !strings.HasSuffix(m.toasts[0].text, "; attn is ending its Codex") {
				t.Errorf("%s, then e: acts %+v, toasts %+v", key, api.acts, m.toasts)
			}
		}
	}

	m, _ = apiModel(t, f, 120, 32)
	yours := *race
	yours.Runtime, yours.RunID = model.RuntimeAdopted, ""
	const restart, move = "it runs on box: restarting an agent onto a new version on another host comes later", "it runs on box: moving an agent into attn's tmux on another host comes later"
	for name, want := range map[string]string{restartRow: restart, restartPlainRow: restart, moveRow: move, restartAllRow: "no agent attn started runs an older Codex, with no restart open"} {
		items := append(m.restartItems(*race, true), m.moveItems(yours, true)...)
		i := slices.IndexFunc(items, func(it paletteItem) bool { return it.name == name })
		if i < 0 || items[i].why != want {
			t.Errorf("%s: %+v; want it to say %q", name, items, want)
		}
	}
}
