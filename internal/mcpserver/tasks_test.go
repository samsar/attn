package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// fakeTasks answers the task tools as the daemon would, keeping what they
// asked; answer is what a start answers.
type fakeTasks struct {
	mu     sync.Mutex
	given  []model.StartTask
	keys   []string
	answer model.Task
	refuse bool
	// op is what a message comes to, and did what the other tools asked.
	op  model.Operation
	did []string
	// record is what was said about a task as it ends.
	record model.TaskRecord
}

func (f *fakeTasks) MessageTask(_ context.Context, id string, req model.MessageAgent, key string) (model.Operation, error) {
	return f.op, f.do("message", id, req.Text, key != "")
}

func (f *fakeTasks) EndTask(_ context.Context, id string, req model.EndTask, key string) (model.Task, error) {
	return model.Task{ID: id, Phase: model.TaskEnded, Ended: req.How, Outcome: req.Outcome}, f.do("end", id, string(req.How), req.Outcome, key != "")
}

func (f *fakeTasks) LeaveTask(_ context.Context, id string, quiet bool) (model.Task, error) {
	return model.Task{ID: id, Phase: model.TaskStarted, Quiet: quiet}, f.do("quiet", id, quiet)
}

func (f *fakeTasks) TellPerson(_ context.Context, req model.TellPerson) (model.ChiefSays, error) {
	return model.ChiefSays{At: testTime, Text: req.Text, Task: req.Task, Why: req.Why, Choices: req.Choices, Suggest: req.Suggest}, f.do("tell", req.Text)
}

func (f *fakeTasks) do(what ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.did = append(f.did, strings.TrimSuffix(fmt.Sprintln(what...), "\n"))
	if f.refuse {
		return &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemCantReply, Detail: "the person has its terminal open"}}
	}
	return nil
}

func (*fakeTasks) Tasks(context.Context) (model.Tasks, error) {
	agent := &model.Agent{ID: "a-000000000001", State: model.StateNeedsYou, Detail: "asks " + planted}
	return model.Tasks{
		Requests: []model.TaskRequest{
			{ID: "q-1", Text: "fix " + planted + "\nand the docs", At: testTime, Tasks: []model.Task{
				{ID: "t-1", Title: "Fix it", Phase: model.TaskStarted, Agent: agent, Stands: "half done", NextStep: "the rest", CreatedAt: testTime},
				{ID: "t-2", Title: "Docs", Phase: model.TaskQueued, After: "t-1", Waits: "after Fix it", CreatedAt: testTime},
				{ID: "t-3", Title: "Release", Phase: model.TaskQueued, After: "t-4", Waits: "after Tag it, which was dropped", Held: true, CreatedAt: testTime},
			}},
			{ID: "q-0", At: testTime.Add(-time.Hour), Tasks: []model.Task{
				{ID: "t-4", Title: "Tag it", Phase: model.TaskEnded, Ended: model.TaskDropped, CreatedAt: testTime},
				{ID: "t-5", Title: "Try it", Phase: model.TaskEnded, Ended: model.TaskFailed, Why: "tmux isn't installed", CreatedAt: testTime},
			}},
		},
		Limits: model.TaskLimits{Agents: 1, MaxAgents: 5, Today: 5, MaxADay: 30},
	}, nil
}

func (f *fakeTasks) TaskRecord(context.Context, string) (model.TaskRecord, error) {
	return f.record, nil
}

func (*fakeTasks) Task(_ context.Context, id string) (model.TaskDetail, error) {
	return model.TaskDetail{
		Task: model.Task{ID: id, Title: "Fix it", Phase: model.TaskStarting}, Request: model.TaskRequest{Text: "fix it", At: testTime}, Prompt: "This task is\n**Brief:** " + planted,
		Messages: []model.TaskMessage{{At: testTime, Text: "Go on.\nBoth."}, {At: testTime, Text: "And this", Failed: "it exited"}},
	}, nil
}

func (f *fakeTasks) StartTask(_ context.Context, req model.StartTask, key string) (model.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.given, f.keys = append(f.given, req), append(f.keys, key)
	if f.refuse {
		return model.Task{}, &client.APIError{Status: http.StatusTooManyRequests, Problem: model.Problem{Type: model.ProblemTaskCap, Detail: "the chief gave 30 today"}}
	}
	return f.answer, nil
}

// tasks lists each request with its tasks' phases, agents and cards' lines, one
// task with what its agent read first; start_task sends the task under a key of
// its own and says what became of it, or why attn refused it.
func TestTaskTools(t *testing.T) {
	f := &fakeTasks{}
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}, Tasks: f})
	got := textOfResult(t, call(t, cs, "tasks", map[string]any{}))
	const want = `2026-10-02 12:00:00, the person: “fix tests fail and the docs”
  t-1 · “Fix it” · started · a-000000000001 needs_you: asks tests fail · stands: half done · next: the rest
  t-2 · “Docs” · queued, waits: after Fix it
  t-3 · “Release” · held after Tag it, which was dropped
2026-10-02 11:00:00, the person: what they asked couldn't be read
  t-4 · “Tag it” · dropped
  t-5 · “Try it” · failed: tmux isn't installed
1 of 5 agents at work; 5 of 30 tasks given today.
`
	if got != want {
		t.Errorf("tasks:\n%s\nwant\n%s", got, want)
	}
	if got = textOfResult(t, call(t, cs, "tasks", map[string]any{"id": "t-1"})); !strings.HasSuffix(got, "Its agent read first:\nThis task is\n**Brief:** tests fail\n2026-10-02 12:00:00, you told it: Go on.\nBoth.\n2026-10-02 12:00:00, you told it: And this\n  it didn't take that: it exited\n") || strings.Contains(got, "t-2") {
		t.Errorf("one task:\n%s", got)
	}

	args := map[string]any{"title": "Fix it", "folder": "~/p", "brief": "It drops jobs.\nRead it.", "done_when": "none dropped", "after": "t-0",
		"elsewhere": []map[string]any{{"source": "OPS-1", "text": "it hangs"}}}
	agent := &model.Agent{ID: "a-000000000001", State: model.StateRunning}
	for _, tt := range []struct {
		answer model.Task
		want   string
	}{
		{model.Task{ID: "t-1", Phase: model.TaskStarted, Agent: agent}, "Started, as t-1: agent a-000000000001 has it.\n"},
		{model.Task{ID: "t-1", Phase: model.TaskStarting}, "Starting, as t-1: its agent isn't on the board yet; tasks says when it is, or why it failed.\n"},
		{model.Task{ID: "t-1", Phase: model.TaskQueued, Waits: "a place: 5 of 5 agents are at work"}, "Queued, as t-1, and starts by itself; it waits: a place: 5 of 5 agents are at work.\n"},
		{model.Task{ID: "t-1", Phase: model.TaskQueued, Waits: "after Tag it, which was dropped", Held: true}, "Queued, as t-1, but held after Tag it, which was dropped: it won't start by itself.\n"},
		{model.Task{ID: "t-1", Phase: model.TaskEnded, Ended: model.TaskFailed, Why: "tmux isn't installed"},
			"Its agent didn't start: tmux isn't installed. The task, t-1, has ended as failed: give it again once that is put right, or tell the person.\n"},
	} {
		f.mu.Lock()
		f.answer = tt.answer
		f.mu.Unlock()
		if got := textOfResult(t, call(t, cs, "start_task", args)); got != tt.want {
			t.Errorf("start_task: %q, want %q", got, tt.want)
		}
	}
	f.mu.Lock()
	req, keys := f.given[0], slices.Clone(f.keys)
	f.refuse = true
	f.mu.Unlock()
	if req.Title != "Fix it" || req.Folder != "~/p" || req.Brief != "It drops jobs.\nRead it." || req.DoneWhen != "none dropped" || req.After != "t-0" ||
		len(req.Elsewhere) != 1 || req.Elsewhere[0] != (model.TaskElsewhere{Source: "OPS-1", Text: "it hangs"}) {
		t.Errorf("gave %+v", req)
	}
	slices.Sort(keys)
	if n := len(slices.Compact(keys)); n != 5 || keys[0] == "" {
		t.Errorf("%d keys for 5 starts: %q", n, keys)
	}
	if res := call(t, cs, "start_task", args); !res.IsError || !strings.Contains(textOfResult(t, res), "the chief gave 30 today") {
		t.Errorf("a refused task: %+v", res)
	}
	delete(args, "brief")
	if res := call(t, cs, "start_task", args); !res.IsError {
		t.Error("a task with no brief")
	}
}

// What the chief does about a task once its agent runs, in the daemon's words where
// it refuses, each under a key of its own.
func TestTaskActs(t *testing.T) {
	f := &fakeTasks{record: model.TaskRecord{Messages: 1, Said: []model.PersonSaid{{Text: "always rebase first"}, {Text: "the second", Asked: "Which way?"}}}}
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}, Tasks: f})
	say := map[string]any{"task": "t-1", "text": "Keep both."}
	for _, tt := range []struct {
		op   model.Operation
		tool string
		args map[string]any
		want string
	}{
		{model.Operation{State: model.OperationDelivered}, "message_agent", say, "It took your message, and goes on.\n"},
		{model.Operation{State: model.OperationSent}, "message_agent", say, "Your message is typed; attn hasn't seen it take it yet. attn tells you when it ends its turn.\n"},
		{model.Operation{State: model.OperationFailed, Detail: "it exited"}, "message_agent", say, "It didn't take your message: it exited.\n"},
		{model.Operation{State: model.OperationUnconfirmed, Detail: "nothing said so"}, "message_agent", say, "Your message was typed, and attn can't say that it took it: nothing said so. Look at it with agent before you send it again.\n"},
		{model.Operation{}, "end_task", map[string]any{"task": "t-1", "how": "done", "outcome": "PR 12 is open"}, "t-1 has ended: done.\nYou wrote to its agent once. What the person said about it themselves:\n" +
			"  0001-01-01 00:00:00: “always rebase first”\n  0001-01-01 00:00:00: “the second”, when you asked “Which way?”\n" +
			"Would any of it hold for work to come, and you don't have it yet? Then propose_lesson, one at most. Most tasks teach nothing.\n"},
		{model.Operation{}, "leave_alone", map[string]any{"task": "t-1"}, "attn tells you nothing more of t-1, until you ask for it again.\n"},
		{model.Operation{}, "leave_alone", map[string]any{"task": "t-1", "again": true}, "attn tells you of t-1 again.\n"},
		{model.Operation{}, "tell_person", map[string]any{"text": "Two PRs wait for you"}, "The person sees it as a card until they come to you: Two PRs wait for you\n"},
		{model.Operation{}, "tell_person", map[string]any{"text": "Which?", "task": "t-1", "choices": []string{"This", "That"}, "suggest": 1},
			"The person sees it as a card, with your answers to pick from: Which?\nattn tells you what they answer.\n"},
	} {
		f.op = tt.op
		if got := textOfResult(t, call(t, cs, tt.tool, tt.args)); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.tool, got, tt.want)
		}
	}
	want := []string{"message t-1 Keep both. true", "message t-1 Keep both. true", "message t-1 Keep both. true", "message t-1 Keep both. true",
		"end t-1 done PR 12 is open true", "quiet t-1 true", "quiet t-1 false", "tell Two PRs wait for you", "tell Which?"}
	if !slices.Equal(f.did, want) {
		t.Errorf("asked %q, want %q", f.did, want)
	}
	f.record = model.TaskRecord{}
	if got := textOfResult(t, call(t, cs, "end_task", map[string]any{"task": "t-1", "how": "done", "outcome": "PR 12 is open"})); got != "t-1 has ended: done.\nThe person had nothing to say about it. You didn't write to its agent.\n" {
		t.Errorf("end_task, nothing said: %q", got)
	}
	for _, args := range []map[string]any{{"task": "t-1", "how": "failed", "outcome": "x"}, {"task": "t-1", "how": "done"}} {
		if res := call(t, cs, "end_task", args); !res.IsError {
			t.Errorf("end_task took %v", args)
		}
	}
	f.refuse = true
	if res := call(t, cs, "message_agent", say); !res.IsError || !strings.Contains(textOfResult(t, res), "the person has its terminal open") {
		t.Errorf("a refused message: %+v", res)
	}
}

// The task tools are the chief's alone; those that change anything destroy
// nothing, and all but a message do so once however often they are asked.
func TestTaskToolsAnnotations(t *testing.T) {
	cs := connectWith(t, fixture(), "", Options{Memory: &fakeMemory{}, Tasks: &fakeTasks{}})
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tool := range list.Tools {
		a := tool.Annotations
		switch tool.Name {
		case "tasks":
			n++
			if !a.ReadOnlyHint {
				t.Error("tasks isn't read-only")
			}
		case "start_task", "message_agent", "end_task", "leave_alone", "tell_person":
			n++
			if a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.IdempotentHint == (tool.Name == "message_agent") {
				t.Errorf("%s: %+v", tool.Name, a)
			}
		}
		if tool.OutputSchema == nil {
			t.Errorf("%s has no output schema", tool.Name)
		}
	}
	plain, err := connect(t, fixture(), "").ListTools(t.Context(), nil)
	if n != len(chiefsWork) || err != nil || slices.ContainsFunc(plain.Tools, func(tool *mcp.Tool) bool { return strings.Contains(tool.Name, "task") }) {
		t.Errorf("%d task tools for the chief; an attn mcp not the chief's has one: %v", n, err)
	}
}
