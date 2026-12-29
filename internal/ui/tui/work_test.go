package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

// Made-up ids of the background work below.
const (
	workSubagent = "a0b1c2d3e4f500001"
	workShell    = "bsh000001"
	workFlow     = "wtk000001"
	workFlowDone = "a0b1c2d3e4f500101"
)

// backgroundWork is made-up background work as the daemon serves it, newest
// first: a job waiting on you and one running, a finished monitor, a failed
// shell command and a running one, a stopped workflow with two agents, a
// finished subagent, and one with a long, wide label.
func backgroundWork() model.Work {
	ago := func(m int) time.Time { return testNow.Add(-time.Duration(m) * time.Minute) }
	return model.Work{SessionID: "9b07d3f1-0000-4000-8000-0000000000c3", Items: []model.WorkItem{
		{ID: "0a1b2c3d", Kind: model.WorkJob, Label: "write the release notes", Status: model.WorkNeedsYou, Detail: "approve Bash: git push", StartedAt: ago(5), Readable: true, Agent: "a-00000000000f"},
		{ID: "7c0ffee1", Kind: model.WorkJob, Label: "triage the flaky test", Status: model.WorkRunning, StartedAt: ago(3), Readable: true, Agent: "a-00000000000e"},
		{ID: "bmo000001", Kind: model.WorkMonitor, Label: "Watch the build log", Status: model.WorkFinished, StartedAt: ago(50), EndedAt: ago(40)},
		{ID: "bsh000002", Kind: model.WorkShell, Label: "make build-all", Status: model.WorkFailed, StartedAt: ago(70), EndedAt: ago(68), Readable: true},
		{ID: workShell, Kind: model.WorkShell, Label: "Run the tests", Status: model.WorkRunning, StartedAt: ago(12), Readable: true},
		{ID: workFlow, Kind: model.WorkWorkflow, Label: "review-loop", Status: model.WorkStopped, StartedAt: ago(120), EndedAt: ago(60)},
		{ID: "a0b1c2d3e4f500102", Kind: model.WorkWorkflowAgent, Parent: workFlow, Type: "review", Label: "review the fix", Status: model.WorkUnknown, StartedAt: ago(100), Readable: true},
		{ID: workFlowDone, Kind: model.WorkWorkflowAgent, Parent: workFlow, Type: "build", Label: "implement the fix", Status: model.WorkFinished, StartedAt: ago(119), EndedAt: ago(101), Readable: true},
		{ID: workSubagent, Kind: model.WorkSubagent, Type: "Explore", Label: "Survey the parser tests", Status: model.WorkFinished, StartedAt: ago(180), EndedAt: ago(170), Readable: true},
		{ID: "a0b1c2d3e4f500003", Kind: model.WorkSubagent, Type: "general-purpose", Label: "Read every caller of the widget parser and say which still expect the old error 文字化け 🎉", Status: model.WorkUnknown, Detail: "its session ended before it said"},
	}, Running: model.WorkCounts{Shells: 1, Jobs: 1}}
}

// workModel is tabsModel with the agent's background work served, plus its
// subagent's transcript and its shell command's output.
func workModel(t *testing.T, w, h int, pressed ...string) (Model, *fakeAPI) {
	t.Helper()
	m, api := tabsModel(t, w, h)
	a := m.board.Columns[0].Rows[1]
	api.work = map[string]model.Work{a.ID: backgroundWork()}
	api.transcripts[itemKey(a.ID, workSubagent)] = []model.Record{
		{ID: "0.0", Kind: model.RecordPrompt, Text: "Find every test of the parser."},
		{ID: "1.0", Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Grep", Input: "func TestParse", Result: &model.ToolResult{Lines: 2, Head: []string{"parser_test.go:12", "parser_test.go:40"}}}},
		{ID: "2.0", Kind: model.RecordText, Text: "Twelve tests cover the parser."},
	}
	api.transcripts[itemKey(a.ID, workShell)] = []model.Record{
		{ID: "0.0", Kind: model.RecordOutput, Text: "=== RUN   TestParse"},
		{ID: "20.0", Kind: model.RecordOutput, Text: "--- PASS: TestParse (0.01s)"},
		{ID: "48.0", Kind: model.RecordOutput},
		{ID: "49.0", Kind: model.RecordOutput, Text: "ok      example/parser    0.2s"},
	}
	return pressAll(t, m, pressed...), api
}

// Golden Background tab: its table at each size, and a subagent's transcript
// and a command's output opened from it.
func TestBackgroundGolden(t *testing.T) {
	cases := []struct {
		name    string
		w, h    int
		pressed []string
	}{
		{"background_80x24", 80, 24, []string{"d", "5"}},
		{"background_120x32", 120, 32, []string{"d", "5"}},
		{"background_200x50", 200, 50, []string{"d", "5"}},
		{"background_60x24", 60, 24, []string{"d", "5"}},
		{"background_40x20", 40, 20, []string{"d", "5"}},
		{"background_subagent_120x32", 120, 32, []string{"d", "5", "G", "k", "enter"}},
		{"background_output_120x32", 120, 32, []string{"d", "5", "j", "j", "j", "j", "enter"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := workModel(t, tc.w, tc.h, tc.pressed...)
			golden(t, tc.name, m)
			fitsTheWindow(t, m)
		})
	}
}

// 5 shows the Background tab; j and k move through the work; Enter on a piece
// with a transcript or output opens it one level in, the rule and the line
// over it naming it, and Esc returns; a workflow, or a piece with nothing to
// read, says so in a toast. The status bar says what Enter opens.
func TestBackgroundKeys(t *testing.T) {
	m, api := workModel(t, 120, 32, "d", "5")
	a := m.board.Columns[0].Rows[1]
	if m.open.tab != tabBackground || !m.open.work.have || len(m.open.work.work.Items) != 10 || api.workReads != 2 { // the Overview read it too
		t.Fatalf("5: tab %d, %d items, %d reads", m.open.tab, len(m.open.work.work.Items), api.workReads)
	}
	frame := stripped(m)
	for _, want := range []string{"5 Background", "2 running · 8 in all", "its transcript →", "◆ needs you"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the tab lacks %q:\n%s", want, frame)
		}
	}
	if m = pressAll(t, m, "j", "j", "j"); !strings.Contains(stripped(m), "its output →") {
		t.Errorf("on a command: %s", stripped(m))
	}
	// The workflow has no transcript of its own.
	m = pressAll(t, m, "j", "j", "enter")
	if it, _ := m.selectedWork(); it.ID != workFlow || m.open.drilled() || len(m.toasts) == 0 || !strings.Contains(m.toasts[len(m.toasts)-1].text, "its agents, under it") {
		t.Errorf("enter on the workflow: drilled %v, toasts %+v", m.open.drilled(), m.toasts)
	}
	// One of its agents opens.
	m = pressAll(t, m, "j", "j", "enter")
	if !m.open.drilled() || m.open.drill.item != workFlowDone {
		t.Fatalf("enter on a workflow's agent: drill %+v", m.open.drill)
	}
	m = pressAll(t, m, "esc")
	if m.open.drilled() || m.open.tab != tabBackground || m.open.id != a.ID {
		t.Errorf("esc: drilled %v, tab %d", m.open.drilled(), m.open.tab)
	}
	// The last has nothing to read.
	m = pressAll(t, m, "G", "enter")
	if m.open.drilled() || !strings.Contains(m.toasts[len(m.toasts)-1].text, "can't find a transcript or output") {
		t.Errorf("enter on what can't be read: drilled %v, toasts %+v", m.open.drilled(), m.toasts)
	}
	// Nor has a command whose output comes at its end, while it runs.
	i := m.open.work.row
	m.open.work.work.Items[i].Kind, m.open.work.work.Items[i].Status = model.WorkShell, model.WorkRunning
	if m = pressAll(t, m, "enter"); m.open.drilled() || !strings.HasPrefix(m.toasts[len(m.toasts)-1].text, "No output of ") {
		t.Errorf("enter on a command that runs: drilled %v, toasts %+v", m.open.drilled(), m.toasts)
	}
	// The subagent: its transcript, with the rule and the line over it.
	m = pressAll(t, m, "k", "enter")
	frame = stripped(m)
	for _, want := range []string{" ── board › agent › subagent Survey the parser tests  ", "subagent · Explore · Survey the parser tests · finished · ran 10m", "Twelve tests cover the parser.", "agent ←"} {
		if !strings.Contains(frame, want) {
			t.Errorf("the subagent's transcript lacks %q:\n%s", want, frame)
		}
	}
	if q := api.transcriptQueries[len(api.transcriptQueries)-1]; q.Item != workSubagent || q.Session != "" {
		t.Errorf("asked %+v", q)
	}
	// ] keeps the tab for the next agent.
	m = pressAll(t, m, "esc", "]")
	if m.open.tab != tabBackground || m.open.id == a.ID {
		t.Errorf("]: tab %d of %q", m.open.tab, m.open.id)
	}
}

// The tab re-reads the work every workEvery while it or an opened piece is
// shown, and stops once a tab that shows none is.
func TestBackgroundRefreshes(t *testing.T) {
	m, api := workModel(t, 120, 32, "d")
	m.open.work.polling = false // the Overview's own read is due no more
	next, cmd := m.Update(key("5"))
	m = next.(Model)
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				msg = c()
			}
		}
	}
	next, cmd = m.Update(msg)
	m = next.(Model)
	due, ok := cmd().(timedMsg)
	if !ok || due.d != workEvery {
		t.Fatalf("after the first read, %#v", due)
	}
	reads := api.workReads
	m = settle(t, m, func() tea.Msg { return due.msg })
	if api.workReads != reads+1 {
		t.Errorf("a due read while shown: %d reads, want %d", api.workReads, reads+1)
	}
	m = pressAll(t, m, "enter")
	reads = api.workReads
	m = settle(t, m, func() tea.Msg { return due.msg })
	if !m.open.drilled() || api.workReads != reads+1 {
		t.Errorf("a due read with a piece opened: drilled %v, %d reads, want %d", m.open.drilled(), api.workReads, reads+1)
	}
	m = pressAll(t, m, "4")
	reads = api.workReads
	m = settle(t, m, func() tea.Msg { return due.msg })
	if api.workReads != reads || m.open.work.polling {
		t.Errorf("a due read on another tab: %d reads, polling %v", api.workReads, m.open.work.polling)
	}
	// A read for a since-closed opening is dropped.
	stale := workMsg{agent: m.open.id, gen: m.open.gen - 1, w: model.Work{Items: []model.WorkItem{}}}
	if got := send(t, m, stale); len(got.open.work.work.Items) != len(backgroundWork().Items) {
		t.Errorf("a stale read replaced the work: %d items", len(got.open.work.work.Items))
	}
}

// An opened piece of work keeps its status current: a command that ends
// while its output is open says so on the line above, with a run time that
// stops growing.
func TestBackgroundOpenedKeepsUp(t *testing.T) {
	m, api := workModel(t, 120, 32, "d", "5", "j", "j", "j", "j", "enter")
	a := m.board.Columns[0].Rows[1]
	if m.open.drill.item != workShell || !strings.Contains(stripped(m), "shell · Run the tests · running for 12m") {
		t.Fatalf("opened %q:\n%s", m.open.drill.item, stripped(m))
	}
	w := backgroundWork()
	w.Items[4].Status, w.Items[4].EndedAt = model.WorkFinished, testNow.Add(-2*time.Minute)
	w.Running = model.WorkCounts{Jobs: 1}
	api.work[a.ID] = w
	reads := api.workReads
	m = settle(t, m, func() tea.Msg { return workDueMsg{agent: a.ID, gen: m.open.gen} })
	m.now = testNow.Add(time.Hour)
	if frame := stripped(m); api.workReads != reads+1 || !strings.Contains(frame, "shell · Run the tests · finished · ran 10m") {
		t.Errorf("%d reads, want %d; the line:\n%s", api.workReads, reads+1, frame)
	}
}

// What the tab says without work: no transcript yet, nothing in the
// background, or why it can't read it.
func TestBackgroundStates(t *testing.T) {
	m, api := workModel(t, 120, 32)
	a := m.board.Columns[0].Rows[1]
	for _, c := range []struct {
		name string
		work model.Work
		err  error
		want string
	}{
		{"missing", model.Work{Missing: true, Items: []model.WorkItem{}}, nil, "no transcript yet"},
		{"none", model.Work{Items: []model.WorkItem{}}, nil, "nothing in the background"},
		{"failing", model.Work{}, errors.New("daemon unreachable"), "can't show its background work: daemon unreachable"},
	} {
		api.work[a.ID] = c.work
		mm := pressAll(t, m, "d", "5")
		if c.err != nil {
			mm = send(t, mm, workMsg{agent: a.ID, gen: mm.open.gen, err: c.err})
			mm.open.work.have = false
		}
		if frame := stripped(mm); !strings.Contains(frame, c.want) {
			t.Errorf("%s: %s", c.name, frame)
		}
	}
}

// With the mouse on, a click on the Background tab shows it; a click selects
// a piece of work, and a click on the selected one opens it.
func TestBackgroundMouse(t *testing.T) {
	m, _ := workModel(t, 120, 32, "d")
	m = withMouse(m, model.MouseOn)
	if m = click(t, m, "Background"); m.open.tab != tabBackground {
		t.Fatalf("a click on Background: tab %d", m.open.tab)
	}
	m = click(t, m, "Survey the parser tests")
	if it, _ := m.selectedWork(); it.ID != workSubagent || m.open.drilled() {
		t.Fatalf("a click selected %q, drilled %v", it.ID, m.open.drilled())
	}
	if m = click(t, m, "Survey the parser tests"); !m.open.drilled() || m.open.drill.item != workSubagent {
		t.Errorf("a second click: drill %+v", m.open.drill)
	}
}
