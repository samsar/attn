package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// cliTranscripts serves a made-up conversation: its end, then a call with
// its result and one more record, then nothing until the asker gives up,
// as a follow does. Its first reads find no transcript, and its first
// reads past the end are refused as busy. With reset, the first read past the
// end finds it cut short, and gets its new end.
type cliTranscripts struct {
	mu            sync.Mutex
	reads         []node.TranscriptQuery
	cancel        context.CancelFunc
	missing, busy int
	reset         bool
}

func (c *cliTranscripts) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads = append(c.reads, q)
	t := model.Transcript{SessionID: q.SessionID, Records: []model.Record{}}
	switch {
	case c.missing > 0:
		c.missing--
		t.Missing = true
	case q.After != "" && c.busy > 0:
		c.busy--
		return model.Transcript{}, node.ErrBusy
	case q.After != "" && c.reset:
		c.reset = false
		t.Reset, t.End = true, "e.2"
		t.Records = []model.Record{{ID: "1.0", Kind: model.RecordText, Text: "Starting over."}}
	case q.After == "":
		t.End = "e.1"
		t.Records = []model.Record{
			{ID: "1.0", Kind: model.RecordPrompt, Text: "tidy the parser\nand its tests"},
			{ID: "2.0", Kind: model.RecordNotice, Notice: model.NoticeOutput, Text: "Set model to opus"},
			{ID: "3.0", Kind: model.RecordText, Text: "Tidying."},
			{ID: "4.0", Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./..."}},
			{ID: "5.0", Kind: model.RecordNotice, Notice: model.NoticeCompacted, Text: "Conversation compacted"},
		}
	case q.After == "e.1":
		t.End = "e.2"
		t.Updates = []model.Record{{ID: "4.0", Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./...",
			Result: &model.ToolResult{Lines: 3, Head: []string{"ok  example/a", "ok  example/b", "ok  example/c"}}}}}
		t.Records = []model.Record{{ID: "6.0", Kind: model.RecordText, Text: "All green."}}
	default:
		c.cancel()
		t.End = q.After
	}
	return t, nil
}

// attn agent log prints a conversation as Claude Code shows it. --follow
// prints what is written after, until ctrl-c, retrying later when the
// daemon is busy; --json prints each window as served; --session reads
// another of the agent's conversations.
func TestAgentLog(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	ctx, cancel := context.WithCancel(t.Context())
	tr := &cliTranscripts{cancel: cancel, busy: 2}
	s.Node.SetTranscripts(tr)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}

	if code := c.run("agent", "log", id); code != 0 {
		t.Fatalf("log: exit %d: %s", code, c.stderr.String())
	}
	want := "> tidy the parser\n  and its tests\n  ⎿  Set model to opus\n⏺ Tidying.\n⏺ Bash(go test ./...)\n  ⎿  running…\n✻ Conversation compacted\n"
	if got := c.stdout.String(); got != want {
		t.Errorf("log printed:\n%s\nwant:\n%s", got, want)
	}

	c.stdout.Reset()
	d := c.deps()
	if code := run(ctx, newRootCmd(d), []string{"agent", "log", id, "--follow", "--limit", "5"}, &c.stdout, &c.stderr); code != exitInterrupted || c.stderr.Len() > 0 {
		t.Fatalf("log --follow, then ctrl-c: exit %d: %s", code, c.stderr.String())
	}
	if got := c.stdout.String(); !strings.HasSuffix(got, "⏺ Bash(go test ./...)\n  ⎿  ok  example/a\n     … +2 lines\n⏺ All green.\n") {
		t.Errorf("log --follow printed:\n%s", got)
	}
	tr.mu.Lock()
	reads := tr.reads[1:]
	tr.mu.Unlock()
	if len(reads) != 5 || reads[0].Limit != 5 || reads[3].After != "e.1" || reads[3].Wait != followWait || reads[4].After != "e.2" {
		t.Errorf("reads %+v", reads)
	}
	if !slices.Equal(c.paused, []time.Duration{retryAfter, retryAfter}) {
		t.Errorf("two busy reads paused %v", c.paused)
	}

	if code := c.run("agent", "log", id, "--json", "--session", "00000000-0000-4000-8000-000000000001"); code != 0 {
		t.Fatalf("log --json: exit %d: %s", code, c.stderr.String())
	}
	var got model.Transcript
	if err := json.Unmarshal(c.stdout.Bytes(), &got); err != nil || got.Agent != id || len(got.Records) != 5 || got.End != "e.1" {
		t.Errorf("--json: %v %+v", err, got)
	}

	// No transcript yet: following, it is looked for every 2 s and its end
	// printed once Claude writes it.
	c.stdout.Reset()
	c.paused = nil
	ctx, cancel = context.WithCancel(t.Context())
	tr.mu.Lock()
	tr.missing, tr.cancel = 3, cancel
	tr.mu.Unlock()
	if code := run(ctx, newRootCmd(c.deps()), []string{"agent", "log", id, "--follow"}, &c.stdout, &c.stderr); code != exitInterrupted {
		t.Fatalf("log --follow of a missing transcript: exit %d: %s", code, c.stderr.String())
	}
	if got := c.stdout.String(); strings.Count(got, "no transcript yet") != 1 || !strings.Contains(got, "no transcript yet: Claude writes it from the conversation's first message\n> tidy the parser") ||
		!strings.HasSuffix(got, "⏺ All green.\n") || len(c.paused) != 2 {
		t.Errorf("a missing transcript followed, %d pauses:\n%s", len(c.paused), got)
	}
	if code := c.run("agent", "log", "a-ffffffffffff"); code != exitFailure || !strings.Contains(c.stderr.String(), "no agent") {
		t.Errorf("an unknown agent: exit %d, %q", code, c.stderr.String())
	}
}

// A transcript cut short while --follow prints it says so, guessing at what
// did it in its harness's words, and goes on from its end.
func TestAgentLogCutShort(t *testing.T) {
	for harness, says := range map[string]string{
		model.HarnessClaude:   "※ the transcript was replaced or cut short (a /clear?): its end\n⏺ Starting over.\n",
		model.HarnessOpenCode: "※ the transcript was cut short (a revert?), or more changed than attn reads at once: its end\n⏺ Starting over.\n",
		modeltest.Meridian:    "※ the transcript was replaced or cut short (a /rewind?): its end\n⏺ Starting over.\n",
	} {
		t.Run(harness, func(t *testing.T) {
			run1 := boardRuns()[0]
			run1.Harness = harness
			s := harnessAPI(t, harness, run1)
			ctx, cancel := context.WithCancel(t.Context())
			s.Node.SetTranscripts(&cliTranscripts{cancel: cancel, reset: true})
			c := &testCLI{t: t}
			if code := run(ctx, newRootCmd(c.deps()), []string{"agent", "log", state.AgentID("local", run1.Key), "--follow"}, &c.stdout, &c.stderr); code != exitInterrupted {
				t.Fatalf("exit %d: %s", code, c.stderr.String())
			}
			if got := c.stdout.String(); !strings.HasSuffix(got, says) {
				t.Errorf("printed:\n%s\nwant its end\n%s", got, says)
			}
		})
	}
}

// attn agent conversations lists them newest first with how each ended;
// attn agent events lists the newest events, saying when older ones are
// left out.
func TestAgentConversationsAndEvents(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	id := state.AgentID("local", "pid:1:1")
	runs := boardRuns()
	runs[0].Conversation.SessionID = "00000000-0000-4000-8000-000000000009"
	s.Node.Set(node.Snapshot{Runs: runs, Health: healthy})
	s.API.Sync()
	c := &testCLI{t: t}

	if code := c.run("agent", "conversations", id); code != 0 {
		t.Fatalf("conversations: exit %d: %s", code, c.stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "#  STARTED") || !strings.Contains(lines[1], "current · its process runs") ||
		!strings.Contains(lines[2], "/clear or /resume began the next") || !strings.HasSuffix(lines[2], "00000000-0000-4000-8000-000000000001") {
		t.Errorf("conversations:\n%s", c.stdout.String())
	}
	if code := c.run("agent", "conversations", id, "--json"); code != 0 {
		t.Fatal(c.stderr.String())
	}
	var cs model.Conversations
	if err := json.Unmarshal(c.stdout.Bytes(), &cs); err != nil || len(cs.Conversations) != 2 {
		t.Errorf("--json: %v %+v", err, cs)
	}

	if code := c.run("agent", "events", id, "--limit", "1"); code != 0 {
		t.Fatalf("events: exit %d: %s", code, c.stderr.String())
	}
	lines = strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "SEQ") || !strings.Contains(lines[1], "poll    conversation.started  a new conversation in its process") ||
		!strings.Contains(lines[2], "older events are left") {
		t.Errorf("events:\n%s", c.stdout.String())
	}
	if code := c.run("agent", "events", id, "--json"); code != 0 {
		t.Fatal(c.stderr.String())
	}
	var ev model.AgentEvents
	if err := json.Unmarshal(c.stdout.Bytes(), &ev); err != nil || len(ev.Events) != 2 || ev.More {
		t.Errorf("--json: %v %+v", err, ev)
	}
}

// --snapshot-tab renders a tab of an agent's view without a terminal; it
// is refused without an agent or for an unknown tab.
func TestSnapshotTab(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	tr := &cliTranscripts{cancel: func() {}}
	s.Node.SetTranscripts(tr)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}
	for tab, want := range map[string]string{"transcript": "⏺ Bash(go test ./...)", "conversations": "current · its process runs", "events": "attn found it"} {
		if code := c.run("--snapshot", "120x30", "--snapshot-agent", id, "--snapshot-tab", tab); code != 0 || !strings.Contains(c.stdout.String(), want) {
			t.Errorf("%s: exit %d\n%s%s", tab, code, c.stdout.String(), c.stderr.String())
		}
	}
	for _, args := range [][]string{{"--snapshot", "120x30", "--snapshot-tab", "events"}, {"--snapshot", "120x30", "--snapshot-agent", id, "--snapshot-tab", "card"}} {
		if code := c.run(args...); code != exitUsage {
			t.Errorf("%q: exit %d", args, code)
		}
	}
}

// cliWork serves made-up background work: a running subagent, a workflow
// with one of its agents, and a failed command, the read partial; or only err.
type cliWork struct{ err error }

func (w cliWork) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	if w.err != nil {
		return model.Work{}, w.err
	}
	return model.Work{SessionID: q.SessionID, Partial: true, Items: []model.WorkItem{
		{ID: "a0b1c2d3e4f500001", Kind: model.WorkSubagent, Type: "Explore", Label: "Survey the parser tests", Status: model.WorkRunning, StartedAt: cliNow.Add(-4 * time.Minute), Readable: true},
		{ID: "wtk000001", Kind: model.WorkWorkflow, Label: "review-loop", Status: model.WorkRunning, StartedAt: cliNow.Add(-time.Hour)},
		{ID: "a0b1c2d3e4f500101", Kind: model.WorkWorkflowAgent, Parent: "wtk000001", Type: "build", Label: "implement the fix", Status: model.WorkFinished, Readable: true},
		{ID: "bsh000002", Kind: model.WorkShell, Label: "make build-all", Status: model.WorkFailed, StartedAt: cliNow.Add(-2 * time.Hour), EndedAt: cliNow.Add(-110 * time.Minute)},
	}}, nil
}

// attn agent work lists the current conversation's work, each workflow's
// agents under it, and notes that earlier work wasn't read; --json prints
// it as served; attn agent log --item reads one piece.
func TestAgentWork(t *testing.T) {
	s := startAPI(t, boardRuns(), healthy)
	s.Node.SetWork(cliWork{})
	tr := &cliTranscripts{cancel: func() {}}
	s.Node.SetTranscripts(tr)
	id := state.AgentID("local", "pid:1:1")
	c := &testCLI{t: t}
	if code := c.run("agent", "work", id); code != 0 {
		t.Fatalf("work: exit %d: %s", code, c.stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	want := []string{
		"STATUS      KIND      TYPE     STARTED              RAN  WHAT                     ID",
		"● running   subagent  Explore  " + cliNow.Add(-4*time.Minute).Local().Format(time.DateTime) + "  4m   Survey the parser tests  a0b1c2d3e4f500001",
		"● running   workflow  –        " + cliNow.Add(-time.Hour).Local().Format(time.DateTime) + "  1h   review-loop              wtk000001",
		"✓ finished    agent   build    –                    –    implement the fix        a0b1c2d3e4f500101",
		"✖ failed    shell     –        " + cliNow.Add(-2*time.Hour).Local().Format(time.DateTime) + "  10m  make build-all           bsh000002",
		"…           work started before the last 4 MiB of its transcript isn't listed",
		"running: 1 subagent · 1 workflow",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("work printed:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if code := c.run("agent", "work", id, "--json"); code != 0 {
		t.Fatal(c.stderr.String())
	}
	var w model.Work
	if err := json.Unmarshal(c.stdout.Bytes(), &w); err != nil || w.Agent != id || len(w.Items) != 4 || !w.Partial || w.Running != (model.WorkCounts{Subagents: 1, Workflows: 1}) {
		t.Errorf("--json: %v %+v", err, w)
	}

	if code := c.run("agent", "log", id, "--item", "a0b1c2d3e4f500001"); code != 0 {
		t.Fatalf("log --item: exit %d: %s", code, c.stderr.String())
	}
	tr.mu.Lock()
	asked := tr.reads[len(tr.reads)-1]
	tr.mu.Unlock()
	if asked.Item != "a0b1c2d3e4f500001" || !strings.HasPrefix(c.stdout.String(), "> tidy the parser") {
		t.Errorf("log --item asked %+v, printed:\n%s", asked, c.stdout.String())
	}
	if code := c.run("agent", "log", id, "--item", "../x"); code != exitFailure || !strings.Contains(c.stderr.String(), "item must be") {
		t.Errorf("a bad item: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "work", "a-ffffffffffff"); code != exitFailure || !strings.Contains(c.stderr.String(), "no agent") {
		t.Errorf("an unknown agent: exit %d, %q", code, c.stderr.String())
	}
	s.Node.SetWork(cliWork{err: fmt.Errorf("its files don't answer in time: %w", node.ErrBusy)})
	if code := c.run("agent", "work", id); code != exitFailure || !strings.Contains(c.stderr.String(), "its files don't answer in time") {
		t.Errorf("files that don't answer: exit %d, %q", code, c.stderr.String())
	}
}

// A background command's output prints as it was printed, one line a
// record; empty output says so.
func TestPrintOutput(t *testing.T) {
	var b strings.Builder
	out := model.Transcript{Item: "bsh000001", Records: []model.Record{{ID: "0.0", Kind: model.RecordOutput, Text: "=== RUN TestParse"}, {ID: "20.0", Kind: model.RecordOutput}}}
	if err := printTranscript(&b, out, false); err != nil || b.String() != "=== RUN TestParse\n\n" {
		t.Errorf("printed %q, %v", b.String(), err)
	}
	b.Reset()
	if err := printTranscript(&b, model.Transcript{Item: "bsh000001", Missing: true}, false); err != nil || !strings.Contains(b.String(), "nothing of it to show") {
		t.Errorf("printed %q, %v", b.String(), err)
	}
}
