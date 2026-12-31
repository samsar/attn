package state

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// aPrompt is a turn of the desk's, answering a prompt of yours.
var aPrompt = FromDesk{Ref: "session-desk#p1", Turn: t0, Prompt: t0}

// aTask is a task the chief gives, called title.
func aTask(title string) NewTask {
	return NewTask{
		Title: title, Folder: "/Users/test/projects/app", Brief: "what " + title + " is", Goal: "why " + title, DoneWhen: title + " is done", Harness: "claude",
		Prompt: "first, " + title, Asked: "do it all", From: aPrompt,
	}
}

// after is n, to start after task id.
func after(n NewTask, id string) NewTask { n.After = id; return n }

// give records n, whose title is its key, and returns its id.
func (f *fixture) give(n NewTask, now time.Time) string {
	f.t.Helper()
	id, repeat, err := f.StartTask(n, n.Title, now)
	if err != nil || repeat {
		f.t.Fatalf("give %s: repeat %v, %v", n.Title, repeat, err)
	}
	return id
}

// taskNow is task id as clients see it.
func (f *fixture) taskNow(id string) model.Task {
	f.t.Helper()
	d, err := f.Task(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return d.Task
}

// wantTask fails unless task id is phase, ended as ended.
func (f *fixture) wantTask(when, id string, phase model.TaskPhase, ended model.TaskEnd) {
	f.t.Helper()
	if got := f.taskNow(id); got.Phase != phase || got.Ended != ended {
		f.t.Errorf("%s: %s is %s %s (%s), want %s %s", when, got.Title, got.Phase, got.Ended, got.Why, phase, ended)
	}
}

// record records t's run, as the daemon does before it starts it.
func (f *fixture) record(t TaskStart, now time.Time) {
	f.t.Helper()
	if err := f.BeginHosted(node.RunSpec{ID: t.Run, Harness: t.Harness, Dir: t.Folder}, now); err != nil {
		f.t.Fatal(err)
	}
}

// begins starts every task due as the daemon does, each agent waiting on
// you in the process named for its task's title, and returns their runs.
func (f *fixture) begins(now time.Time, others ...node.Run) []node.Run {
	f.t.Helper()
	runs := others
	for _, t := range f.TasksDue(now) {
		f.record(t, now)
		f.StartedOn(t.Run, server1, now)
		r := hosted(run("task:"+f.taskNow(t.ID).Title, model.ActivityNeedsYou, model.BecauseTurnDone), t.Run)
		r.Conversation.SessionID = t.Session
		runs = append(runs, r)
	}
	f.Apply(snapshot(runs...), now)
	return runs
}

// goes has every process attn's tmux had end but those of left.
func (f *fixture) goes(now time.Time, left ...node.Run) {
	f.t.Helper()
	f.Apply(snapshot(left...), now)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: runIDs(left)}, now)
}

// bringBack brings the agent of the task called title back to work, as u does,
// and has it show beside others.
func (f *fixture) bringBack(title string, now time.Time, others ...node.Run) node.Run {
	f.t.Helper()
	id := AgentID("local", "task:"+title)
	res, ok, err := f.BeginResume(id, nextKey(), now)
	if err != nil || !ok {
		f.t.Fatalf("bring %s back: %v, %v", title, ok, err)
	}
	runID := f.resuming[id].RunID
	f.StartedOn(runID, server1, now)
	r := hosted(run("task:"+title+":again", model.ActivityNeedsYou, model.BecauseTurnDone), runID)
	r.Conversation.SessionID = res.Session
	f.Apply(snapshot(append(others, r)...), now)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: runIDs(append(others, r))}, now)
	f.ResumeStarted(res.Op.ID, now)
	return r
}

func runIDs(runs []node.Run) []string {
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.RunID)
	}
	return ids
}

// hostingTasks is a fixture whose node starts runs.
func hostingTasks(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.hosts = true
	f.restart()
	return f
}

// A task is recorded, then started: its agent, once attn sees it in the run
// attn started, has it, its card's title, goal and done-when the chief's. It
// follows that agent, done, brought back and dropped.
func TestTask(t *testing.T) {
	f := hostingTasks(t)
	id := f.give(aTask("fix"), t0)
	f.wantTask("given", id, model.TaskStarting, "")
	due := f.TasksDue(t0)
	if len(due) != 1 || due[0].ID != id || due[0].Again || due[0].Folder != "/Users/test/projects/app" || due[0].Harness != "claude" ||
		!regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(due[0].Session) {
		t.Fatalf("due %+v", due)
	}
	if prompt, err := f.TaskPrompt(id); err != nil || prompt != "first, fix" {
		t.Errorf("its agent reads first %q, %v", prompt, err)
	}
	seq := f.Seq()
	f.begins(t0.Add(time.Second))
	if len(f.TasksDue(t0.Add(time.Second))) != 0 || f.Seq() == seq {
		t.Error("it is due once its agent is seen, or that changed nothing")
	}

	a := f.agent("task:fix")
	if a.Task != id || a.Title != "fix" || a.TitleSource != model.TitleFromChief || a.SessionTitle != "title task:fix" || a.Goal != "why fix" || a.DoneWhen != "fix is done" {
		t.Errorf("its agent: %+v", a)
	}
	card, err := f.Card(a.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if by := card.Title.By; by != model.AuthorChief {
		t.Errorf("its title is by %q", by)
	}
	got := f.taskNow(id)
	if got.Phase != model.TaskStarted || !got.StartedAt.Equal(t0.Add(time.Second)) || got.Agent == nil || got.Agent.ID != a.ID {
		t.Errorf("the task: %+v", got)
	}

	f.act("task:fix", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.wantTask("done", id, model.TaskEnded, model.TaskDone)
	if got := f.taskNow(id); !got.EndedAt.Equal(t0.Add(time.Minute)) || got.Agent == nil || got.Agent.Task != id {
		t.Errorf("once done: %+v", got)
	}
	f.goes(t0.Add(time.Minute))
	f.bringBack("fix", t0.Add(2*time.Minute))
	f.wantTask("brought back", id, model.TaskStarted, "")
	if got := f.taskNow(id); !got.EndedAt.IsZero() {
		t.Errorf("brought back, it ended at %v", got.EndedAt)
	}
	f.act("task:fix", model.ActionDrop, model.ActionRequest{}, t0.Add(3*time.Minute))
	f.wantTask("dropped", id, model.TaskEnded, model.TaskDropped)

	f.restart()
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	f.wantTask("after a restart", id, model.TaskEnded, model.TaskDropped)
	if err := f.CancelTask(id, t0.Add(4*time.Minute)); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("calling it off: %v", err)
	}
}

// Its title, goal and done-when are yours once you write them, and a process
// that ends without your word leaves the task going.
func TestTaskYours(t *testing.T) {
	f := newFixture(t)
	id := f.give(aTask("fix"), t0)
	f.begins(t0)
	a := f.agent("task:fix")
	card, err := f.Card(a.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteCard(a.ID, model.AuthorYou, card.Version, model.CardPatch{Title: new("mine"), Goal: new("my why")}, t0); err != nil {
		t.Fatal(err)
	}
	if a = f.agent("task:fix"); a.Title != "mine" || a.TitleSource != model.TitleFromYou || a.Goal != "my why" || a.DoneWhen != "fix is done" {
		t.Errorf("once you wrote them: %+v", a)
	}
	f.restart()
	f.goes(t0.Add(time.Minute))
	f.wantTask("once its process ended", id, model.TaskStarted, "")
	if limits := f.limits(t0.Add(time.Minute)); limits.Agents != 0 {
		t.Errorf("%d agents at work once its process ended", limits.Agents)
	}
}

func (f *fixture) limits(now time.Time) model.TaskLimits {
	f.t.Helper()
	all, err := f.Tasks(now)
	if err != nil {
		f.t.Fatal(err)
	}
	return all.Limits
}

// A task given again is the same task: under its key, or word for word in the
// same turn of the desk's while it is open. A key goes with one task.
func TestTaskAgain(t *testing.T) {
	f := newFixture(t)
	id := f.give(aTask("fix"), t0)
	for _, key := range []string{"fix", "another"} {
		if again, repeat, err := f.StartTask(aTask("fix"), key, t0.Add(time.Second)); err != nil || !repeat || again != id {
			t.Errorf("again under %s: %s, %v, %v; want %s", key, again, repeat, err, id)
		}
	}
	if _, _, err := f.StartTask(aTask("other"), "fix", t0); !errors.Is(err, ErrKeyReused) {
		t.Errorf("another task under its key: %v", err)
	}
	next := aTask("fix")
	next.From = FromDesk{Ref: "session-desk#p2", Turn: t0, Prompt: t0.Add(time.Minute)}
	next.Asked = "again"
	if other, repeat, err := f.StartTask(next, "third", t0.Add(time.Minute)); err != nil || repeat || other == id {
		t.Errorf("the same words in another turn: %s, %v, %v", other, repeat, err)
	}
	all, err := f.Tasks(t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Requests) != 2 || all.Requests[0].Text != "again" || all.Requests[1].Text != "do it all" || len(all.Requests[1].Tasks) != 1 {
		t.Errorf("requests %+v", all.Requests)
	}
}

// What one turn asks for is one request, its tasks in the order given. Turns
// attn read no prompt of are told apart by when they began, and where it knows
// neither, each task is its own request.
func TestTaskRequests(t *testing.T) {
	f := newFixture(t)
	bare := FromDesk{Ref: "session-desk", Turn: t0.Add(time.Minute)}
	// The prompt is the same one where its record was out of reach.
	far := FromDesk{Ref: "session-desk", Turn: t0, Prompt: t0}
	for i, from := range []FromDesk{aPrompt, far, bare, bare, {Ref: "session-desk", Turn: t0.Add(2 * time.Minute)}, {Ref: "session-desk"}, {}} {
		n := aTask(fmt.Sprint("task ", i))
		n.From = from
		f.give(n, t0.Add(time.Hour))
	}
	all, err := f.Tasks(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(all.Requests))
	for _, r := range all.Requests {
		var titles []string
		for _, task := range r.Tasks {
			titles = append(titles, task.Title)
		}
		got = append(got, fmt.Sprint(titles))
	}
	want := map[string]bool{"[task 0 task 1]": true, "[task 2 task 3]": true, "[task 4]": true, "[task 5]": true, "[task 6]": true}
	for _, g := range got {
		if !want[g] {
			t.Errorf("a request of %s", g)
		}
	}
	if len(got) != len(want) {
		t.Errorf("requests %v", got)
	}
}

// At most so many of the chief's agents work at once: the next task waits, and
// goes as one of them stops working, or as config.yaml lets more.
func TestTaskPlaces(t *testing.T) {
	f := newFixture(t)
	f.chief = model.ChiefSetting{Agents: 2}
	f.give(aTask("a"), t0)
	f.give(aTask("b"), t0)
	c, d, e := f.give(aTask("c"), t0), f.give(aTask("d"), t0), f.give(aTask("e"), t0)
	runs := f.begins(t0)
	if len(runs) != 2 {
		t.Fatalf("%d started, want 2", len(runs))
	}
	f.wantTask("past the places", c, model.TaskQueued, "")
	if got := f.taskNow(c); got.Waits != "a place: 2 of 2 agents are at work" || got.Held {
		t.Errorf("it waits for %q, held %v", got.Waits, got.Held)
	}
	if limits := f.limits(t0); limits != (model.TaskLimits{Agents: 2, MaxAgents: 2, Today: 5, MaxADay: model.ChiefStartsADay}) {
		t.Errorf("limits %+v", limits)
	}

	// Marked done, an agent whose process runs holds its place.
	f.act("task:a", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	if due := f.TasksDue(t0.Add(time.Minute)); len(due) != 0 {
		t.Errorf("started %+v while the done agent's process runs", due)
	}
	f.goes(t0.Add(2*time.Minute), runs[1])
	runs = f.begins(t0.Add(2*time.Minute), runs[1])
	f.wantTask("once one's process ended", c, model.TaskStarted, "")
	f.wantTask("behind it", d, model.TaskQueued, "")

	f.chief.Off = true
	f.chief.Agents = 3
	if due := f.TasksDue(t0.Add(3 * time.Minute)); len(due) != 0 {
		t.Errorf("started %+v with chief: off", due)
	}
	if got := f.taskNow(d); got.Waits != "while config.yaml says chief: off" {
		t.Errorf("with chief: off it waits for %q", got.Waits)
	}
	f.chief.Off = false
	f.begins(t0.Add(4*time.Minute), runs...)
	f.wantTask("with a place more", d, model.TaskStarted, "")
	f.wantTask("with none more", e, model.TaskQueued, "")
}

func TestTaskRefusals(t *testing.T) {
	f := newFixture(t)
	f.chief = model.ChiefSetting{StartsADay: 2}
	f.give(aTask("yesterday"), t0.Add(-24*time.Hour))
	f.give(aTask("a"), t0)
	f.give(aTask("b"), t0)
	refused := func(n NewTask, kind error, want string) {
		t.Helper()
		if _, _, err := f.StartTask(n, "k", t0); !errors.Is(err, kind) || err.Error() != want {
			t.Errorf("%v, want %s", err, want)
		}
	}
	refused(aTask("c"), ErrTasksToday, "the chief gave 2 today, the most config.yaml lets it (chief: starts_a_day: 2): the person can raise it, or start this agent themselves")
	f.chief.StartsADay = 3
	refused(after(aTask("c"), "t-1"), ErrInvalid, "after: there is no task t-1: tasks lists them by id")
	f.chief.Off = true
	refused(aTask("c"), ErrChiefOff, "config.yaml says chief: off, so attn starts no agent for the chief until the person takes it out")
	f.chief.Off = false
	f.give(aTask("c"), t0)
	if _, err := f.Task("t-1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a task attn doesn't know: %v", err)
	}
	if err := f.CancelTask("t-1", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("calling off one attn doesn't know: %v", err)
	}
}

// A task starts after another is done, and is held once that one ended another
// way, until it is brought back and done.
func TestTaskAfter(t *testing.T) {
	f := hostingTasks(t)
	first := f.give(aTask("first"), t0)
	next := f.give(after(aTask("next"), first), t0)
	last := f.give(after(aTask("last"), next), t0)
	beside := f.give(aTask("beside"), t0)
	runs := f.begins(t0)
	f.wantTask("while the first goes on", next, model.TaskQueued, "")
	f.wantTask("behind one that waits", beside, model.TaskStarted, "")
	if got := f.taskNow(next); got.Waits != "after first" || got.Held {
		t.Errorf("it waits for %q, held %v", got.Waits, got.Held)
	}

	f.act("task:first", model.ActionDrop, model.ActionRequest{}, t0.Add(time.Minute))
	f.goes(t0.Add(time.Minute), runs[1:]...)
	runs = f.begins(t0.Add(time.Minute), runs[1:]...)
	if got := f.taskNow(next); got.Phase != model.TaskQueued || got.Waits != "after first, which was dropped" || !got.Held {
		t.Errorf("once that was dropped: %+v", got)
	}
	runs = append(runs, f.bringBack("first", t0.Add(2*time.Minute), runs...))
	if got := f.taskNow(next); got.Waits != "after first" || got.Held {
		t.Errorf("once that was brought back it waits for %q, held %v", got.Waits, got.Held)
	}
	f.act("task:first", model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Minute))
	select {
	case <-f.TasksWait():
	default:
		t.Error("nothing told that the first is done")
	}
	f.begins(t0.Add(3*time.Minute), runs...)
	f.wantTask("once the first is done", next, model.TaskStarted, "")
	f.wantTask("behind it", last, model.TaskQueued, "")

	called := f.give(after(aTask("called"), last), t0)
	behind := f.give(after(aTask("behind"), called), t0)
	if err := f.CancelTask(called, t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.wantTask("called off", called, model.TaskEnded, model.TaskCanceled)
	if err := f.CancelTask(called, t0.Add(5*time.Minute)); err != nil {
		t.Errorf("calling it off again: %v", err)
	}
	if got := f.taskNow(behind); got.Waits != "after called, which was called off" || !got.Held {
		t.Errorf("behind it: waits for %q, held %v", got.Waits, got.Held)
	}
	if err := f.CancelTask(next, t0.Add(4*time.Minute)); !errors.Is(err, ErrTaskBegun) {
		t.Errorf("calling off one with an agent: %v", err)
	}
}

// A task whose Claude stops at something before it lists its session has the run
// that opens it, and says so once a minute has passed.
func TestTaskUnseen(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(), t0)
	id := f.give(aTask("fix"), t0)
	start := f.TasksDue(t0)[0]
	f.record(start, t0)
	if got := f.taskNow(id); got.RunID != "" || !got.StartedAt.IsZero() {
		t.Errorf("before its run started: run %q, at %v", got.RunID, got.StartedAt)
	}
	f.StartedOn(start.Run, server1, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{start.Run}}, t0.Add(time.Hour))
	got := f.taskNow(id)
	if got.Phase != model.TaskStarting || got.RunID != start.Run || !got.StartedAt.Equal(t0) {
		t.Fatalf("the task: %+v", got)
	}
	if soon, late := got.Unseen(t0.Add(30*time.Second)), got.Unseen(t0.Add(time.Hour)); soon != "" || !strings.Contains(late, "attn attach "+start.Run) {
		t.Errorf("it says %q at first and %q later", soon, late)
	}
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Hour))
	if got := f.taskNow(id); got.Ended != model.TaskFailed || got.RunID != "" {
		t.Errorf("once you ended it: %+v", got)
	}
}

// A task whose agent didn't start failed, and says why; the one behind it is
// held. Its agent, seen after all, has it again.
func TestTaskFailed(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fails func(f *fixture, s TaskStart)
		why   string
	}{
		{"its start failed", func(f *fixture, s TaskStart) { f.TaskFailed(s.ID, "there's no claude", t0) }, "there's no claude"},
		{"it exited at once", func(f *fixture, s TaskStart) {
			f.record(s, t0)
			f.StartedOn(s.Run, server1, t0)
			f.JudgeHosting(node.Hosting{Server: server1}, t0)
		}, "Claude exited as it started"},
		{"attn's tmux stopped", func(f *fixture, s TaskStart) {
			f.record(s, t0)
			f.StartedOn(s.Run, server1, t0)
			f.JudgeHosting(node.Hosting{Server: server2}, t0)
		}, "attn's tmux stopped as Claude started"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(), t0)
			id := f.give(aTask("fix"), t0)
			behind := f.give(after(aTask("behind"), id), t0)
			start := f.TasksDue(t0)[0]
			tt.fails(f, start)
			if got := f.taskNow(id); got.Ended != model.TaskFailed || got.Why != tt.why || got.EndedAt.IsZero() {
				t.Fatalf("the task: %+v", got)
			}
			if got := f.taskNow(behind); got.Waits != "after fix, which didn't start" || !got.Held {
				t.Errorf("behind it: waits for %q, held %v", got.Waits, got.Held)
			}
			f.Apply(snapshot(hosted(run("late", model.ActivityRunning, ""), start.Run)), t0.Add(time.Minute))
			got := f.taskNow(id)
			if got.Phase != model.TaskStarted || got.Why != "" || !got.EndedAt.IsZero() || got.Agent == nil {
				t.Errorf("once its agent was seen: %+v", got)
			}
		})
	}
}

// A daemon stopped at any point of a start leaves the task to the next one,
// which starts it once more under the same run, unless attn's tmux has it.
func TestTaskOutlivesTheDaemon(t *testing.T) {
	f := newFixture(t)
	id := f.give(aTask("fix"), t0)
	was := f.TasksDue(t0)[0]

	// Stopped after the task's record.
	f.restart()
	due := f.TasksDue(t0.Add(time.Second))
	if len(due) != 1 || due[0] != was {
		t.Fatalf("after its record, due %+v, want %+v", due, was)
	}

	// Stopped after its run's: attn's tmux doesn't have the run, which hasn't
	// ended all the same.
	f.record(was, t0.Add(time.Second))
	f.restart()
	f.Apply(snapshot(), t0.Add(2*time.Second))
	for _, h := range []node.Hosting{{}, {Server: server1}} {
		f.JudgeHosting(h, t0.Add(2*time.Second))
	}
	again := was
	again.Again = true
	if due = f.TasksDue(t0.Add(3 * time.Second)); len(due) != 1 || due[0] != again {
		t.Fatalf("after its run's record, due %+v, want %+v", due, again)
	}
	f.wantTask("until then", id, model.TaskStarting, "")

	// Stopped after tmux started it, before attn noted that.
	f.restart()
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{was.Run}}, t0.Add(4*time.Second))
	if due = f.TasksDue(t0.Add(4 * time.Second)); len(due) != 0 {
		t.Errorf("attn's tmux has it, and due %+v", due)
	}
	f.Apply(snapshot(hosted(run("pid:1:1", model.ActivityRunning, ""), was.Run)), t0.Add(5*time.Second))
	f.wantTask("once its agent is seen", id, model.TaskStarted, "")
	if live := f.liveHosted(); len(live) != 1 || live[0].State != store.HostedLive {
		t.Errorf("runs %+v", live)
	}
}

// WaitTask answers as the task's start is told, and as things are once the
// wait is over.
func TestWaitTask(t *testing.T) {
	f := newFixture(t)
	id := f.give(aTask("fix"), t0)
	short, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if got, err := f.WaitTask(short, id); err != nil || got.Phase != model.TaskStarting {
		t.Errorf("before it started: %+v, %v", got, err)
	}
	said := make(chan model.Task)
	go func() {
		got, _ := f.WaitTask(t.Context(), id)
		said <- got
	}()
	f.TaskFailed(id, "no claude", t0)
	if got := <-said; got.Ended != model.TaskFailed {
		t.Errorf("once it failed: %+v", got)
	}
}

// A write that fails gives no task.
func TestTaskUnwritten(t *testing.T) {
	f := newFixture(t)
	f.rec.fail(errors.New("disk full"))
	if _, _, err := f.StartTask(aTask("fix"), "k", t0); err == nil || len(f.TasksDue(t0)) != 0 {
		t.Errorf("%v, due %+v", err, f.TasksDue(t0))
	}
	f.rec.fail(nil)
	if id, repeat, err := f.StartTask(aTask("fix"), "k", t0); err != nil || repeat || len(f.TasksDue(t0)) != 1 {
		t.Errorf("then %s, %v, %v", id, repeat, err)
	}
}
