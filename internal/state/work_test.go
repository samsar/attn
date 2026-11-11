package state

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// startedJob is a background job a conversation started with claude --bg,
// with activity a and reason b.
func startedJob(id, by string, a model.Activity, b model.Because) node.Run {
	r := run("bg:"+id, a, b)
	r.Kind, r.PID, r.StartedBy = model.KindBackground, 0, by
	return r
}

// A job an agent started sits under it, off the board and its counts, while
// that agent is on the board, unless it waits on you or has gone quiet. Once
// the starting agent leaves the board, the job is on the board on its own.
func TestStartedJobsSitUnderTheirAgent(t *testing.T) {
	f := newFixture(t)
	parent := run("p", model.ActivityRunning, "")
	job := startedJob("7c0ffee1", "p", model.ActivityRunning, "")
	f.Apply(snapshot(parent, job), t0)
	if got := f.column(model.ColumnRunning); !reflect.DeepEqual(got, ids("p")) {
		t.Errorf("running %v, want only the agent that started the job", got)
	}
	if b := f.Board(""); b.Counts.Total != 1 {
		t.Errorf("the board counts %d agents, want 1", b.Counts.Total)
	}
	if tr := f.Status(t0).Trust; tr.Summary != "1 agent reporting" {
		t.Errorf("the trust verdict counts the job: %q", tr.Summary)
	}
	if a := f.agent("bg:7c0ffee1"); a.Parent != AgentID("local", "p") {
		t.Errorf("the job's parent is %q", a.Parent)
	}
	if a := f.agent("p"); a.Parent != "" {
		t.Errorf("the agent that started it has a parent: %q", a.Parent)
	}

	for _, c := range []struct {
		name    string
		a       model.Activity
		b       model.Because
		onBoard bool
	}{
		{"it waits on your approval", model.ActivityNeedsYou, model.BecauseApproval, true},
		{"it has gone quiet", model.ActivityUnknown, "", true},
		{"its turn is done", model.ActivityNeedsYou, model.BecauseTurnDone, false},
		{"it failed", model.ActivityNeedsYou, model.BecauseError, false},
	} {
		f.Apply(snapshot(parent, startedJob("7c0ffee1", "p", c.a, c.b)), t0.Add(time.Minute))
		_, shown := slicesContain(f.Board("").Columns, AgentID("local", "bg:7c0ffee1"))
		if shown != c.onBoard {
			t.Errorf("%s: on the board %v, want %v", c.name, shown, c.onBoard)
		}
	}

	// The starting agent is put away: the job stands on its own.
	f.act("p", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.Apply(snapshot(parent, job), t0.Add(3*time.Minute))
	if got := f.column(model.ColumnRunning); !reflect.DeepEqual(got, ids("bg:7c0ffee1")) {
		t.Errorf("with its agent off the board, running %v", got)
	}
	// Its agent's process ends: nothing started it any more.
	f.Apply(snapshot(startedJob("7c0ffee1", "", model.ActivityRunning, "")), t0.Add(4*time.Minute))
	if a := f.agent("bg:7c0ffee1"); a.Parent != "" {
		t.Errorf("with no run that started it, its parent is %q", a.Parent)
	}
}

func slicesContain(cols []model.Column, id string) (model.ColumnID, bool) {
	for _, c := range cols {
		for _, a := range c.Rows {
			if a.ID == id {
				return c.ID, true
			}
		}
	}
	return "", false
}

// A job a session parked is still that session's agent: the parked merge
// knows nothing of jobs an agent started.
func TestParkedJobIsNoStartedJob(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("p", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	job := run("bg:5f3e9a1c", model.ActivityRunning, "")
	job.Kind, job.Pane = model.KindBackground, node.Pane{Key: "p", PID: 100, SessionID: "session-p"}
	f.Apply(snapshot(job), t0.Add(time.Minute))
	a := f.agent("p")
	if a.Parent != "" || a.State != model.StateRunning {
		t.Errorf("parked: %+v", a)
	}
	if got := f.column(model.ColumnRunning); !reflect.DeepEqual(got, ids("p")) {
		t.Errorf("running %v", got)
	}
}

func TestSettleWork(t *testing.T) {
	f := newFixture(t)
	parent := run("p", model.ActivityRunning, "")
	parent.StartedAt = t0.Add(-time.Hour)
	f.Apply(snapshot(parent,
		startedJob("aaaaaaaa", "p", model.ActivityRunning, ""),
		startedJob("bbbbbbbb", "p", model.ActivityNeedsYou, model.BecauseApproval),
		startedJob("cccccccc", "p", model.ActivityNeedsYou, model.BecauseTurnDone),
		startedJob("dddddddd", "p", model.ActivityNeedsYou, model.BecauseError),
	), t0)
	id := AgentID("local", "p")
	q, live, err := f.Work(id)
	if err != nil || !live || q != (node.WorkQuery{Harness: "claude", SessionID: "session-p", Cwd: "/Users/test/projects/p", Since: stamp(parent.StartedAt)}) {
		t.Fatalf("Work = %+v, %v, %v", q, live, err)
	}
	read := model.Work{SessionID: "session-p", Items: []model.WorkItem{
		{ID: "aaaaaaaa", Kind: model.WorkJob, Label: "Start one", Status: model.WorkRunning},
		{ID: "bbbbbbbb", Kind: model.WorkJob, Status: model.WorkRunning},
		{ID: "cccccccc", Kind: model.WorkJob, Status: model.WorkRunning},
		{ID: "dddddddd", Kind: model.WorkJob, Status: model.WorkRunning},
		{ID: "eeeeeeee", Kind: model.WorkJob, Status: model.WorkRunning},
		{ID: "bsh000001", Kind: model.WorkShell, Status: model.WorkRunning},
		{ID: "bsh000002", Kind: model.WorkShell, Status: model.WorkFailed},
	}}
	w := f.SettleWork(id, read, true)
	want := []struct {
		status model.WorkStatus
		agent  string
		label  string
	}{
		{model.WorkRunning, AgentID("local", "bg:aaaaaaaa"), "title bg:aaaaaaaa"},
		{model.WorkNeedsYou, AgentID("local", "bg:bbbbbbbb"), "title bg:bbbbbbbb"},
		{model.WorkFinished, AgentID("local", "bg:cccccccc"), "title bg:cccccccc"},
		{model.WorkFailed, AgentID("local", "bg:dddddddd"), "title bg:dddddddd"},
		{model.WorkUnknown, "", ""},
		{model.WorkRunning, "", ""},
		{model.WorkFailed, "", ""},
	}
	for i, it := range w.Items {
		if it.Status != want[i].status || it.Agent != want[i].agent || it.Label != want[i].label {
			t.Errorf("item %s: %s, agent %q, label %q; want %+v", it.ID, it.Status, it.Agent, it.Label, want[i])
		}
	}
	if w.Agent != id || w.Running != (model.WorkCounts{Jobs: 1, Shells: 1}) {
		t.Errorf("agent %q, running %+v", w.Agent, w.Running)
	}
	// With no live process running the conversation, work that never said it
	// ended can't be told.
	ended := f.SettleWork(id, model.Work{Items: []model.WorkItem{{ID: "bsh000001", Kind: model.WorkShell, Status: model.WorkRunning}}}, false)
	if it := ended.Items[0]; it.Status != model.WorkUnknown || it.Detail == "" || ended.Running.Any() {
		t.Errorf("an ended session's work: %+v, running %+v", it, ended.Running)
	}
	if empty := f.SettleWork(id, model.Work{}, true); empty.Items == nil {
		t.Error("no items is null, not an empty list")
	}
}

// A job is as its run is, whatever you set its agent to, with the card's line
// saying what you did; one that ended is shown as its run ended.
func TestSettleWorkOfJobsYouSet(t *testing.T) {
	f := newFixture(t)
	ended := t0.Add(-5 * time.Minute)
	done := func(id string) node.Run {
		r := startedJob(id, "p", model.ActivityNeedsYou, model.BecauseTurnDone)
		r.ChangedAt = ended
		return r
	}
	f.Apply(snapshot(run("p", model.ActivityRunning, ""), startedJob("aaaaaaaa", "p", model.ActivityRunning, ""), done("bbbbbbbb"), done("cccccccc")), t0)
	f.act("bg:aaaaaaaa", model.ActionPark, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("bg:bbbbbbbb", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0.Add(time.Minute))
	f.act("bg:cccccccc", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	began := t0.Add(-time.Hour)
	read := model.Work{Items: []model.WorkItem{
		{ID: "aaaaaaaa", Kind: model.WorkJob, Status: model.WorkRunning, StartedAt: began},
		{ID: "bbbbbbbb", Kind: model.WorkJob, Status: model.WorkRunning, StartedAt: began},
		{ID: "cccccccc", Kind: model.WorkJob, Status: model.WorkRunning, StartedAt: began},
	}}
	w := f.SettleWork(AgentID("local", "p"), read, true)
	want := []struct {
		status model.WorkStatus
		detail string
		ended  time.Time
	}{
		{model.WorkRunning, "paused", time.Time{}},
		{model.WorkFinished, "waiting: CI", stamp(ended)},
		{model.WorkFinished, "done", stamp(ended)},
	}
	for i, it := range w.Items {
		if it.Status != want[i].status || it.Detail != want[i].detail || !it.EndedAt.Equal(want[i].ended) {
			t.Errorf("job %s: %s %q, ended %v; want %+v", it.ID, it.Status, it.Detail, it.EndedAt, want[i])
		}
	}
	if w.Running != (model.WorkCounts{Jobs: 1}) {
		t.Errorf("running %+v", w.Running)
	}
}

func TestWorkOfAnAgentNotLive(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("p", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	id := AgentID("local", "p")
	f.act("p", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0.Add(time.Second))
	f.Apply(snapshot(), t0.Add(time.Minute))
	if _, live, err := f.Work(id); err != nil || live {
		t.Errorf("an agent held after its process ended: live %v, %v", live, err)
	}
	if _, _, err := f.Work("a-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Errorf("an agent attn doesn't know: %v", err)
	}
}

func TestJobTranscript(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("p", model.ActivityRunning, ""), run("q", model.ActivityRunning, ""), startedJob("7c0ffee1", "p", model.ActivityRunning, "")), t0)
	q, ok := f.Job(AgentID("local", "p"), "7c0ffee1")
	if want := (node.TranscriptQuery{Harness: "claude", SessionID: "session-bg:7c0ffee1", Cwd: "/Users/test/projects/bg:7c0ffee1"}); !ok || q != want {
		t.Errorf("Job = %+v, %v; want %+v", q, ok, want)
	}
	for _, c := range []struct{ agent, item string }{
		{AgentID("local", "q"), "7c0ffee1"}, // another agent's job
		{AgentID("local", "p"), "00000000"}, // no job attn follows
		{AgentID("local", "p"), "x:y"},
	} {
		if _, ok := f.Job(c.agent, c.item); ok {
			t.Errorf("Job(%s, %s) found one", c.agent, c.item)
		}
	}
}
