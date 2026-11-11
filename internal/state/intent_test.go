package state

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

func TestActionsSetIntents(t *testing.T) {
	until := t0.Add(3 * time.Hour)
	tests := []struct {
		action string
		req    model.ActionRequest
		state  model.State
		detail string
		column model.ColumnID // "" when off the board
	}{
		{model.ActionPark, model.ActionRequest{}, model.StatePaused, "paused", model.ColumnPaused},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, model.StateWaiting, "waiting: CI", model.ColumnWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnReview, Note: "from infra"}, model.StateWaiting, "waiting: review · from infra", model.ColumnWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnAgent}, model.StateWaiting, "waiting: another agent", model.ColumnWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnQuota}, model.StateWaiting, "waiting: quota", model.ColumnWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: until}, model.StateWaiting, "waiting until 15:00", model.ColumnWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnOther, Note: "design\nreview"}, model.StateWaiting, "waiting: design review", model.ColumnWaiting},
		{model.ActionDone, model.ActionRequest{}, model.StateDone, "done", ""},
		{model.ActionDrop, model.ActionRequest{}, model.StateDropped, "dropped", ""},
	}
	for _, tt := range tests {
		t.Run(tt.action+" "+string(tt.req.On), func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
			seq := f.Seq()
			res := f.act("a", tt.action, tt.req, t0)
			a := res.Agent
			if a.State != tt.state || a.Detail != tt.detail || !a.Since.Equal(t0) || a.Display != model.DisplayFor(tt.state, a.Because) {
				t.Errorf("agent %s %q since %s, display %+v", a.State, a.Detail, a.Since, a.Display)
			}
			if res.Change == 0 || f.Seq() != seq+1 {
				t.Errorf("change %d, seq %d (was %d)", res.Change, f.Seq(), seq)
			}
			if got := f.agent("a"); got.State != tt.state {
				t.Errorf("the state holds %s", got.State)
			}
			if tt.column == "" {
				if b := f.Board(""); b.Counts.Total != 0 {
					t.Errorf("a %s agent is on the board", tt.state)
				}
			} else if col := f.column(tt.column); !slices.Equal(col, ids("a")) {
				t.Errorf("column %s = %v", tt.column, col)
			}
			events := f.rec.eventsOf(a.ID, store.EventIntent)
			if len(events) != 1 || events[0].Seq != res.Change || events[0].Source != store.SourceYou {
				t.Errorf("intent events %+v", events)
			}
		})
	}
}

func TestActValidation(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	tests := []struct {
		name   string
		id     string
		action string
		req    model.ActionRequest
		want   error
		reason string
	}{
		{"an unknown agent", "a-ffffffffffff", model.ActionPark, model.ActionRequest{}, ErrNotFound, "no agent a-ffffffffffff"},
		{"an unknown action", id, "explode", model.ActionRequest{}, ErrNotFound, `no action "explode"`},
		{"park with a param", id, model.ActionPark, model.ActionRequest{Note: "x"}, ErrInvalid, "park takes no params"},
		{"park until, gone", id, "park_until", model.ActionRequest{Until: t0.Add(time.Hour)}, ErrNotFound, `no action "park_until"`},
		{"park with until", id, model.ActionPark, model.ActionRequest{Until: t0.Add(time.Hour)}, ErrInvalid, "park takes no params"},
		{"wait on nothing", id, model.ActionWait, model.ActionRequest{}, ErrInvalid, "on must be"},
		{"wait on a bad thing", id, model.ActionWait, model.ActionRequest{On: "weather"}, ErrInvalid, `not "weather"`},
		{"wait on a time without one", id, model.ActionWait, model.ActionRequest{On: model.WaitingOnTime}, ErrInvalid, "until is required"},
		{"wait on a time past", id, model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(-time.Minute)}, ErrInvalid, "until must be in the future"},
		{"wait on a time next year", id, model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(400 * 24 * time.Hour)}, ErrInvalid, "within a year"},
		{"wait on CI until", id, model.ActionWait, model.ActionRequest{On: model.WaitingOnCI, Until: t0.Add(time.Hour)}, ErrInvalid, "until goes with on time"},
		{"wait on something unsaid", id, model.ActionWait, model.ActionRequest{On: model.WaitingOnOther, Note: " \t "}, ErrInvalid, "takes a note"},
		{"seen with a param", id, model.ActionSeen, model.ActionRequest{Note: "x"}, ErrInvalid, "takes no params"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := f.Act(tt.id, tt.action, tt.req, nextKey(), t0)
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.reason) {
				t.Errorf("err = %v, want %v saying %q", err, tt.want, tt.reason)
			}
			// The reason is for the person who asked, so the kind isn't in it.
			if r, ok := errors.AsType[*Refusal](err); !ok || strings.HasPrefix(r.Reason, tt.want.Error()) {
				t.Errorf("refusal %#v", err)
			}
		})
	}
	if a := f.agent("a"); a.Intent != model.IntentActive {
		t.Errorf("a refused action changed the intent to %s", a.Intent)
	}
}

// An action that changes nothing answers without a change and writes no
// event.
func TestActionThatChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	seq := f.Seq()
	res := f.act("a", model.ActionResume, model.ActionRequest{}, t0)
	if res.Change != 0 || res.Agent.State != model.StateRunning || f.Seq() != seq {
		t.Errorf("resume of an active agent: change %d, state %s, seq %d (was %d)", res.Change, res.Agent.State, f.Seq(), seq)
	}
	if n := len(f.rec.eventsOf(res.Agent.ID, store.EventIntent)); n != 0 {
		t.Errorf("%d intent events", n)
	}
}

func TestIdempotencyKeys(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0)
	id := AgentID("local", "a")
	first, err := f.Act(id, model.ActionPark, model.ActionRequest{}, "k-1", t0)
	if err != nil {
		t.Fatal(err)
	}
	// Resumed meanwhile: a retry of the park must not park it again.
	f.act("a", model.ActionResume, model.ActionRequest{}, t0.Add(time.Second))
	again, err := f.Act(id, model.ActionPark, model.ActionRequest{}, "k-1", t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if again.Change != first.Change || again.Agent.State != model.StatePaused {
		t.Errorf("the retry answered change %d, %s; want the first answer, change %d, paused", again.Change, again.Agent.State, first.Change)
	}
	if a := f.agent("a"); a.State != model.StateRunning {
		t.Errorf("the retry was applied again: %s", a.State)
	}
	if n := len(f.rec.eventsOf(id, store.EventIntent)); n != 2 {
		t.Errorf("%d intent events, want the park and the resume", n)
	}

	for name, retry := range map[string]func() error{
		"another action": func() error {
			_, err := f.Act(id, model.ActionDone, model.ActionRequest{}, "k-1", t0)
			return err
		},
		"another agent": func() error {
			_, err := f.Act(AgentID("local", "b"), model.ActionPark, model.ActionRequest{}, "k-1", t0)
			return err
		},
		"other params": func() error {
			_, err := f.Act(id, model.ActionPark, model.ActionRequest{Note: "x"}, "k-1", t0)
			return err
		},
	} {
		if err := retry(); !errors.Is(err, ErrKeyReused) {
			t.Errorf("%s under a used key: %v", name, err)
		}
	}
}

// What you set survives a restart: a new State over the same store shows the
// same agents, ids and intents.
func TestStatusesSurviveARestart(t *testing.T) {
	f := newFixture(t)
	// With the registry's hints, as Claude gives them, an active agent's since
	// survives the restart too.
	hint := t0.Add(-time.Hour)
	runs := snapshot(
		withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), hint),
		withHint(run("b", model.ActivityRunning, ""), hint),
		withHint(run("c", model.ActivityNeedsYou, model.BecauseTurnDone), hint),
		withHint(run("d", model.ActivityRunning, ""), hint),
	)
	f.Apply(runs, t0)
	f.act("a", model.ActionPark, model.ActionRequest{}, t0)
	f.act("b", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(24 * time.Hour)}, t0)
	f.act("c", model.ActionDone, model.ActionRequest{}, t0)
	before := f.Agents().Agents

	f.restart()
	f.Apply(runs, t0.Add(time.Minute))
	after := f.Agents().Agents
	if len(after) != len(before) {
		t.Fatalf("%d agents after the restart, %d before", len(after), len(before))
	}
	for i := range before {
		b, a := before[i], after[i]
		if a.ID != b.ID || a.State != b.State || a.Detail != b.Detail || !a.Until.Equal(b.Until) || !a.Since.Equal(b.Since) {
			t.Errorf("after the restart %s is %s %q since %s; before, %s %s %q since %s", a.ID, a.State, a.Detail, a.Since, b.ID, b.State, b.Detail, b.Since)
		}
	}
	if !slices.Equal(f.column(model.ColumnPaused), ids("a")) || !slices.Equal(f.column(model.ColumnWaiting), ids("b")) {
		t.Errorf("paused %v, waiting %v", f.column(model.ColumnPaused), f.column(model.ColumnWaiting))
	}
	for _, a := range after {
		if a.Unread != slices.ContainsFunc(before, func(b model.Agent) bool { return b.ID == a.ID && b.Unread }) {
			t.Errorf("%s turned unread %v across the restart", a.ID, a.Unread)
		}
	}
}

// An agent whose process ends leaves the board unless you hold it; then it
// stays in its column, marked ended, across restarts, until you mark it done
// or drop it.
func TestEndedAgents(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(inITerm2(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), run("b", model.ActivityRunning, ""), run("c", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionPark, model.ActionRequest{}, t0)
	f.act("b", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0)

	f.Apply(snapshot(), t0.Add(time.Minute))
	a := f.agent("a")
	if a.State != model.StatePaused || a.Activity != model.ActivityEnded || a.Detail != "paused · ended" || a.PID != 0 || a.TTY != "" || a.Terminal != "" {
		t.Errorf("a: %s, %s, %q, pid %d, tty %q, terminal %q", a.State, a.Activity, a.Detail, a.PID, a.TTY, a.Terminal)
	}
	if b := f.agent("b"); b.Detail != "waiting: CI · ended" {
		t.Errorf("b: %q", b.Detail)
	}
	if _, ok := f.find("c"); ok {
		t.Error("c, active, is still listed after its run ended")
	}
	for _, key := range []string{"a", "b", "c"} {
		if n := len(f.rec.eventsOf(AgentID("local", key), store.EventRunEnded)); n != 1 {
			t.Errorf("%s: %d run.ended events", key, n)
		}
	}

	f.restart()
	f.Apply(snapshot(), t0.Add(2*time.Minute))
	if !slices.Equal(f.column(model.ColumnPaused), ids("a")) || !slices.Equal(f.column(model.ColumnWaiting), ids("b")) {
		t.Fatalf("after a restart: paused %v, waiting %v", f.column(model.ColumnPaused), f.column(model.ColumnWaiting))
	}
	if a := f.agent("a"); a.Detail != "paused · ended" {
		t.Errorf("after a restart a says %q", a.Detail)
	}

	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Minute))
	f.act("b", model.ActionDrop, model.ActionRequest{}, t0.Add(3*time.Minute))
	if b := f.Board(""); b.Counts.Total != 0 || len(f.Agents().Agents) != 0 {
		t.Errorf("done and dropped, they're still followed: %+v", b.Counts)
	}
}

func TestRunsEndOnlyWhenObserved(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.restart()
	if a := f.agent("a"); a.State != model.StateUnknown {
		t.Errorf("before the first poll: %s", a.State)
	}
	notYet := snapshot()
	notYet.Health = withClaude(notYet.Health, func(c *node.HarnessHealth) { c.LastSuccess = time.Time{} })
	f.Apply(notYet, t0.Add(time.Minute))
	if _, ok := f.find("a"); !ok {
		t.Fatal("a poll that hasn't happened ended the run")
	}
	f.Apply(staleSnapshot(), t0.Add(2*time.Minute))
	if _, ok := f.find("a"); !ok {
		t.Fatal("a stale view ended the run")
	}
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if _, ok := f.find("a"); ok {
		t.Error("an observed poll without the run left it live")
	}
}

// A conversation resumed in a new process is the same agent; resumed beside
// a run that is still live, it is a new one.
func TestResume(t *testing.T) {
	f := newFixture(t)
	first := withSession(run("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone), "s-1")
	f.Apply(snapshot(first), t0)
	id := f.agent("pid:1:1").ID
	f.act("pid:1:1", model.ActionPark, model.ActionRequest{}, t0)
	f.Apply(snapshot(), t0.Add(time.Minute))

	f.restart()
	resumed := withSession(run("pid:2:2", model.ActivityRunning, ""), "s-1")
	f.Apply(snapshot(resumed), t0.Add(2*time.Minute))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != id || agents[0].PID != 100 || agents[0].Activity != model.ActivityRunning || agents[0].State != model.StatePaused {
		t.Fatalf("after the resume: %+v", agents)
	}
	if n := len(f.rec.eventsOf(id, store.EventRunStarted)); n != 1 {
		t.Errorf("%d run.started events", n)
	}

	twin := withSession(run("pid:3:3", model.ActivityRunning, ""), "s-1")
	f.Apply(snapshot(twin, resumed), t0.Add(3*time.Minute))
	if a := f.agent("pid:3:3"); a.ID == id {
		t.Error("a second process claimed the agent whose run is live")
	}
}

// A conversation resumed in a new process between two polls: the old run
// ended, and the agent goes on in the new one.
func TestResumeBetweenPolls(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withSession(run("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone), "s-1")), t0)
	id := f.agent("pid:1:1").ID
	f.Apply(snapshot(withSession(run("pid:2:2", model.ActivityRunning, ""), "s-1")), t0.Add(time.Minute))
	if a := f.agent("pid:1:1"); a.Activity != model.ActivityRunning {
		t.Fatalf("after the resume: %+v", a)
	}
	events := f.rec.eventsOf(id, store.EventRunEnded, store.EventRunStarted)
	runs := make([]string, 0, len(events))
	for _, e := range events {
		runs = append(runs, e.Type+" "+string(e.Payload))
	}
	if want := []string{`run.ended {"run":"pid:1:1"}`, `run.started {"run":"pid:2:2","activity":"running"}`}; !slices.Equal(runs, want) {
		t.Errorf("run events %q, want %q", runs, want)
	}
	f.restart()
	f.Apply(snapshot(withSession(run("pid:2:2", model.ActivityRunning, ""), "s-1")), t0.Add(2*time.Minute))
	if n := len(f.rec.eventsOf(id, store.EventRunEnded)); n != 1 {
		t.Errorf("%d run.ended events after a restart, want the one: the old run was left open", n)
	}
}

func TestResumingADoneAgent(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withSession(run("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone), "s-1")), t0)
	f.act("pid:1:1", model.ActionDone, model.ActionRequest{}, t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.Apply(snapshot(withSession(run("pid:2:2", model.ActivityRunning, ""), "s-1")), t0.Add(2*time.Minute))
	a := f.agent("pid:1:1")
	if a.State != model.StateRunning || a.Intent != model.IntentActive {
		t.Errorf("after the resume: %s, %s", a.State, a.Intent)
	}
	events := f.rec.eventsOf(a.ID, store.EventIntent)
	if last := events[len(events)-1]; last.Source != store.SourcePoll || !strings.Contains(string(last.Payload), "resumed") {
		t.Errorf("last intent event %s %s", last.Source, last.Payload)
	}
}

// A done or dropped agent comes back when its session needs you again after
// you set it: moving into needs you from running or from another reason. One
// that already needed you when you set it stays put until it needs you anew.
func TestPutAwayAgentsComeBackWhenTheyNeedYou(t *testing.T) {
	type poll struct {
		activity model.Activity
		because  model.Because
		// changed is when Claude's registry says the run changed, after t0;
		// zero for no word.
		changed time.Duration
		want    model.Intent
	}
	set := t0.Add(time.Minute) // when you mark it done or drop it
	tests := []struct {
		name    string
		action  string
		running bool // what the run did when you set it: running, or its turn done
		polls   []poll
	}{
		{"done while running, then its turn ends", model.ActionDone, true, []poll{
			{model.ActivityNeedsYou, model.BecauseTurnDone, 0, model.IntentActive},
		}},
		{"done while running, and Claude dates its turn's end after", model.ActionDone, true, []poll{
			{model.ActivityNeedsYou, model.BecauseTurnDone, 90 * time.Second, model.IntentActive},
		}},
		{"done at a turn's end, then a poll that can't tell, which isn't news", model.ActionDone, false, []poll{
			{model.ActivityUnknown, "", 0, model.IntentDone},
			{model.ActivityNeedsYou, model.BecauseTurnDone, 0, model.IntentDone},
		}},
		{"dropped while running, then unknown, then its turn ends", model.ActionDrop, true, []poll{
			{model.ActivityUnknown, "", 0, model.IntentDropped},
			{model.ActivityNeedsYou, model.BecauseTurnDone, 0, model.IntentActive},
		}},
		{"dropped while running, then it asks to approve", model.ActionDrop, true, []poll{
			{model.ActivityNeedsYou, model.BecauseApproval, 0, model.IntentActive},
		}},
		{"done at a turn's end, which isn't news", model.ActionDone, false, []poll{
			{model.ActivityNeedsYou, model.BecauseTurnDone, 0, model.IntentDone},
		}},
		{"dropped at a turn's end, then it asks a question", model.ActionDrop, false, []poll{
			{model.ActivityNeedsYou, model.BecauseQuestion, 0, model.IntentActive},
		}},
		{"done just after a turn ended that no poll saw", model.ActionDone, true, []poll{
			{model.ActivityNeedsYou, model.BecauseTurnDone, 30 * time.Second, model.IntentDone},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			first := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
			if tt.running {
				first = run("a", model.ActivityRunning, "")
			}
			f.Apply(snapshot(first), t0)
			f.act("a", tt.action, model.ActionRequest{}, set)
			for i, p := range tt.polls {
				r := run("a", p.activity, p.because)
				if p.changed != 0 {
					r = withHint(r, t0.Add(p.changed))
				}
				f.Apply(snapshot(r), set.Add(time.Duration(i+1)*time.Minute))
				if a := f.agent("a"); a.Intent != p.want {
					t.Fatalf("poll %d (%s %s): %s, want %s", i+1, p.activity, p.because, a.Intent, p.want)
				}
			}
			a := f.agent("a")
			if a.Intent != model.IntentActive {
				if slices.Contains(f.column(model.ColumnNeedsYou), a.ID) {
					t.Errorf("put away, it is on the board in needs you")
				}
				return
			}
			if a.State != model.StateNeedsYou || !slices.Contains(f.column(model.ColumnNeedsYou), a.ID) {
				t.Errorf("back, it is %s, in needs you %v", a.State, f.column(model.ColumnNeedsYou))
			}
			events := f.rec.eventsOf(a.ID, store.EventIntent)
			if last := events[len(events)-1]; last.Source != store.SourcePoll || !strings.Contains(string(last.Payload), `"why":"it needs you again"`) {
				t.Errorf("last intent event %s %s", last.Source, last.Payload)
			}
		})
	}
}

// Any put-away agent goes back to active when a new turn starts after you set
// it. One set while its turn ran, or whose turn began before, stays put; a
// parked or waiting one also stays put when its turn ends.
func TestPutAwayAgentsComeBackWhenATurnStarts(t *testing.T) {
	set := t0.Add(time.Minute)
	put := []struct {
		action string
		req    model.ActionRequest
		intent model.Intent
	}{
		{model.ActionPark, model.ActionRequest{}, model.IntentPaused},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, model.IntentWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, model.IntentWaiting},
		{model.ActionDone, model.ActionRequest{}, model.IntentDone},
		{model.ActionDrop, model.ActionRequest{}, model.IntentDropped},
	}
	for _, p := range put {
		t.Run(p.action+" "+string(p.req.On), func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(run("idle", model.ActivityNeedsYou, model.BecauseTurnDone), run("busy", model.ActivityRunning, ""),
				run("early", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
			for _, id := range []string{"idle", "busy", "early"} {
				f.act(id, p.action, p.req, set)
			}
			f.Apply(snapshot(run("idle", model.ActivityRunning, ""), run("busy", model.ActivityRunning, ""),
				withHint(run("early", model.ActivityRunning, ""), set.Add(-10*time.Second))), set.Add(time.Minute))

			idle := f.agent("idle")
			if idle.Intent != model.IntentActive || idle.State != model.StateRunning || !slices.Contains(f.column(model.ColumnRunning), idle.ID) {
				t.Errorf("idle, a turn started: %s, %s, in running %v", idle.Intent, idle.State, f.column(model.ColumnRunning))
			}
			events := f.rec.eventsOf(idle.ID, store.EventIntent)
			if last := events[len(events)-1]; last.Source != store.SourcePoll || !strings.Contains(string(last.Payload), `"why":"it started running again"`) {
				t.Errorf("idle's last intent event %s %s", last.Source, last.Payload)
			}
			if busy := f.agent("busy"); busy.Intent != p.intent {
				t.Errorf("busy, its turn running on: %s", busy.Intent)
			}
			if early := f.agent("early"); early.Intent != p.intent {
				t.Errorf("early, its turn begun before you set it: %s", early.Intent)
			}
			f.Apply(snapshot(run("busy", model.ActivityNeedsYou, model.BecauseTurnDone)), set.Add(2*time.Minute))
			want := p.intent
			if p.intent == model.IntentDone || p.intent == model.IntentDropped {
				want = model.IntentActive // it needs you again
			}
			if busy := f.agent("busy"); busy.Intent != want {
				t.Errorf("busy, its turn ended: %s, want %s", busy.Intent, want)
			}
		})
	}
}

// A restart is no news: a done agent that the first poll after it sees
// needing you stays done.
func TestPutAwayAgentsStayPutAcrossARestart(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionDone, model.ActionRequest{}, t0)
	f.restart()
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	if a := f.agent("a"); a.Intent != model.IntentDone {
		t.Errorf("after a restart: %s", a.Intent)
	}
}

// A waiting agent that starts running again goes back to active; one set
// waiting while it ran stays waiting until it stops and starts again.
func TestWaitingPicksItselfUp(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("idle", model.ActivityNeedsYou, model.BecauseTurnDone), run("busy", model.ActivityRunning, "")), t0)
	f.act("idle", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0)
	f.act("busy", model.ActionWait, model.ActionRequest{On: model.WaitingOnReview}, t0)

	f.Apply(snapshot(run("idle", model.ActivityRunning, ""), run("busy", model.ActivityRunning, "")), t0.Add(time.Minute))
	idle := f.agent("idle")
	if idle.State != model.StateRunning || idle.Intent != model.IntentActive {
		t.Errorf("idle, running again: %s, %s", idle.State, idle.Intent)
	}
	if busy := f.agent("busy"); busy.State != model.StateWaiting {
		t.Errorf("busy, still running: %s", busy.State)
	}
	f.Apply(snapshot(run("busy", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
	if busy := f.agent("busy"); busy.State != model.StateWaiting || busy.Detail != "waiting: review" {
		t.Errorf("busy, its turn done: %s %q", busy.State, busy.Detail)
	}
	f.Apply(snapshot(run("busy", model.ActivityRunning, "")), t0.Add(3*time.Minute))
	if busy := f.agent("busy"); busy.State != model.StateRunning {
		t.Errorf("busy, running again: %s", busy.State)
	}
}

// A poll that can't tell what a run is doing doesn't count as a move: a
// waiting agent seen running, then unknown, then running stays waiting, and
// one whose turn had ended picks itself up when it runs again.
func TestWaitingIgnoresUnknown(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("busy", model.ActivityRunning, ""), run("idle", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("busy", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0)
	f.act("idle", model.ActionWait, model.ActionRequest{On: model.WaitingOnReview}, t0)
	f.Apply(snapshot(run("busy", model.ActivityUnknown, ""), run("idle", model.ActivityUnknown, "")), t0.Add(time.Minute))
	f.Apply(snapshot(run("busy", model.ActivityRunning, ""), run("idle", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if busy := f.agent("busy"); busy.State != model.StateWaiting {
		t.Errorf("busy, running before and after the poll that couldn't tell: %s", busy.State)
	}
	if idle := f.agent("idle"); idle.State != model.StateRunning || idle.Intent != model.IntentActive {
		t.Errorf("idle, its turn done, then running: %s, %s", idle.State, idle.Intent)
	}
}

func TestTimers(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, ""), run("c", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
	f.act("b", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(2 * time.Hour)}, t0)
	f.act("c", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(30 * time.Minute)}, t0)
	select {
	case <-f.Timers():
	default:
		t.Error("setting an until didn't signal the timers")
	}
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0.Add(time.Minute))

	if next := f.NextTimer(); !next.Equal(t0.Add(30 * time.Minute)) {
		t.Errorf("next timer %s", next)
	}
	if f.Expire(t0.Add(29 * time.Minute)) {
		t.Error("an intent ended before its time")
	}
	f.restart()
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0.Add(31*time.Minute))
	if !f.Expire(t0.Add(31 * time.Minute)) {
		t.Fatal("c's time came and nothing changed")
	}
	if c := f.agent("c"); c.Intent != model.IntentActive {
		t.Errorf("c, ended, is %s once its time came", c.Intent)
	}
	if a := f.agent("a"); a.State != model.StateWaiting {
		t.Errorf("a ended early: %s", a.State)
	}

	if !f.Expire(t0.Add(3 * time.Hour)) {
		t.Fatal("a's and b's times came and nothing changed")
	}
	a, b := f.agent("a"), f.agent("b")
	if a.State != model.StateNeedsYou || b.State != model.StateRunning || !a.Unread {
		t.Errorf("after their times: a %s (unread %v), b %s", a.State, a.Unread, b.State)
	}
	events := f.rec.eventsOf(a.ID, store.EventIntent)
	if last := events[len(events)-1]; last.Source != store.SourceTimer {
		t.Errorf("a's last change came from %s", last.Source)
	}
	if !f.NextTimer().IsZero() {
		t.Errorf("a timer is left: %s", f.NextTimer())
	}
}

// A pause until a time, which no action sets but attn.db may hold from an
// older attn's park_until, loads as it was: paused until its time, in
// Paused, its time the next timer. At its time it goes back to active on its
// own; before then, a new turn brings it back as it does any pause.
func TestPausedUntilATimeStillEnds(t *testing.T) {
	f := newFixture(t)
	atPrompt := snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone))
	f.Apply(atPrompt, t0)
	until := t0.Add(3 * time.Hour)
	f.pausedUntil("a", until, t0)
	f.pausedUntil("b", until, t0)
	f.Apply(atPrompt, t0.Add(time.Minute))
	for _, key := range []string{"a", "b"} {
		a := f.agent(key)
		if a.State != model.StatePaused || a.Detail != "paused until 15:00" || !a.Until.Equal(until) || !slices.Contains(f.column(model.ColumnPaused), a.ID) {
			t.Fatalf("%s, taken in: %s %q until %s, paused %v", key, a.State, a.Detail, a.Until, f.column(model.ColumnPaused))
		}
	}
	if next := f.NextTimer(); !next.Equal(until) {
		t.Errorf("next timer %s, want %s", next, until)
	}

	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if b := f.agent("b"); b.Intent != model.IntentActive || b.State != model.StateRunning {
		t.Errorf("b, a turn started before its time: %s, %s", b.Intent, b.State)
	}
	if f.Expire(until.Add(-time.Minute)) {
		t.Error("a's pause ended before its time")
	}
	if !f.Expire(until) {
		t.Fatal("a's time came and nothing changed")
	}
	a := f.agent("a")
	if a.Intent != model.IntentActive || a.State != model.StateNeedsYou || !slices.Contains(f.column(model.ColumnNeedsYou), a.ID) {
		t.Errorf("a, its time come: %s, %s, needs you %v", a.Intent, a.State, f.column(model.ColumnNeedsYou))
	}
	events := f.rec.eventsOf(a.ID, store.EventIntent)
	if last := events[len(events)-1]; last.Source != store.SourceTimer || !strings.Contains(string(last.Payload), `"why":"its time came"`) {
		t.Errorf("a's last intent event %s %s", last.Source, last.Payload)
	}
	if !f.NextTimer().IsZero() {
		t.Errorf("a timer is left: %s", f.NextTimer())
	}
}

// An agent whose time comes after its process ended stays as the reminder
// you set, needing you across restarts, until you change its status or its
// conversation is resumed.
func TestDueAgents(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withSession(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), "s-a"), run("b", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
	f.act("b", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	f.Apply(snapshot(run("b", model.ActivityRunning, "")), t0.Add(time.Minute))

	due := t0.Add(time.Hour)
	f.Expire(due)
	check := func(when string) {
		t.Helper()
		a := f.agent("a")
		if a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Activity != model.ActivityEnded ||
			a.Detail != "ended · its time came" || !a.Since.Equal(due) || !a.Unread || a.Display.Token != model.TokenNeedsError {
			t.Errorf("%s: a is %s/%s (%s) %q since %s, unread %v, %+v", when, a.State, a.Because, a.Activity, a.Detail, a.Since, a.Unread, a.Display)
		}
		if !slices.Contains(f.column(model.ColumnNeedsYou), a.ID) {
			t.Errorf("%s: needs you %v", when, f.column(model.ColumnNeedsYou))
		}
		if trust := f.Status(due).Trust; trust.Summary != "1 agent reporting" {
			t.Errorf("%s: trust %q counts an agent without a run", when, trust.Summary)
		}
	}
	check("when its time came")
	if b := f.agent("b"); b.State != model.StateRunning {
		t.Errorf("b, live, is %s once its time came", b.State)
	}
	f.Apply(snapshot(run("b", model.ActivityRunning, "")), due.Add(time.Minute))
	f.act("a", model.ActionSeen, model.ActionRequest{}, due.Add(time.Minute))
	if a := f.agent("a"); a.Unread || a.State != model.StateNeedsYou {
		t.Errorf("marked seen, a is %s, unread %v", a.State, a.Unread)
	}
	f.act("a", model.ActionUnread, model.ActionRequest{}, due.Add(time.Minute))
	f.restart()
	f.Apply(snapshot(run("b", model.ActivityRunning, "")), due.Add(2*time.Minute))
	check("after a restart")

	// Resumed, it shows what it is doing, and its run ending again ends it.
	f.Apply(snapshot(withSession(run("pid:2:2", model.ActivityRunning, ""), "s-a")), due.Add(3*time.Minute))
	if a := f.agent("a"); a.State != model.StateRunning || a.Because != "" {
		t.Errorf("resumed, a is %s/%s", a.State, a.Because)
	}
	f.Apply(snapshot(), due.Add(4*time.Minute))
	if _, ok := f.find("a"); ok {
		t.Error("a's resumed run ended, and it is still followed")
	}
}

// One that can't be seen when its time comes (the poll is failing) is due
// too: it needs you if its run turns out gone, and shows what it does if not.
func TestDueWhileUnknown(t *testing.T) {
	for _, gone := range []bool{true, false} {
		f := newFixture(t)
		r := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
		f.Apply(snapshot(r), t0)
		f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
		f.Apply(staleSnapshot(r), t0.Add(30*time.Minute))
		f.Expire(t0.Add(time.Hour))
		if a := f.agent("a"); a.State != model.StateUnknown {
			t.Errorf("unseen when its time came: %s", a.State)
		}
		f.restart()
		want, seen := model.StateNeedsYou, snapshot()
		if !gone {
			want, seen = model.StateRunning, snapshot(run("a", model.ActivityRunning, ""))
		}
		f.Apply(seen, t0.Add(2*time.Hour))
		if a := f.agent("a"); a.State != want {
			t.Errorf("gone %v: %s, want %s", gone, a.State, want)
		}
		if !gone {
			f.Apply(snapshot(), t0.Add(3*time.Hour))
			if _, ok := f.find("a"); ok {
				t.Error("seen live after its time came, it is still followed once its run ended")
			}
		}
	}
}

// Changing its status ends a due agent's reminder: done, it leaves; parked,
// it is paused, and leaves too once you let it go.
func TestDueAgentsLeaveWhenYouAct(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	for _, key := range []string{"a", "b"} {
		f.act(key, model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, t0)
	}
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.Expire(t0.Add(time.Hour))
	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Hour))
	park := f.act("b", model.ActionPark, model.ActionRequest{}, t0.Add(2*time.Hour))
	if park.Agent.State != model.StatePaused || park.Agent.Detail != "paused · ended" {
		t.Errorf("parked again: %s %q", park.Agent.State, park.Agent.Detail)
	}
	f.restart()
	f.Apply(snapshot(), t0.Add(3*time.Hour))
	if _, ok := f.find("a"); ok {
		t.Error("done, a is still followed")
	}
	f.act("b", model.ActionDrop, model.ActionRequest{}, t0.Add(3*time.Hour))
	if _, ok := f.find("b"); ok {
		t.Error("dropped by you with its run gone, b is still followed")
	}
}

// Resume needs the agent's process: for one whose process has ended (done,
// held or active, followed or only stored) it is refused with how to pick it
// up, and nothing about the agent changes, especially how and when it left.
// One without a resumable session gets its folder alone.
func TestResumeNeedsTheProcess(t *testing.T) {
	f := newFixture(t)
	unseen := run("unseen", model.ActivityNeedsYou, model.BecauseTurnDone)
	unseen.Conversation.SessionID = ""
	f.Apply(snapshot(run("done", model.ActivityNeedsYou, model.BecauseTurnDone), run("held", model.ActivityNeedsYou, model.BecauseTurnDone),
		run("gone", model.ActivityRunning, ""), run("live", model.ActivityNeedsYou, model.BecauseTurnDone), unseen), t0)
	f.act("done", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("held", model.ActionPark, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("live", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("unseen", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.Apply(snapshot(run("live", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))

	refused := func(key string) {
		t.Helper()
		id := AgentID("local", key)
		before, err := f.Agent(id)
		if err != nil {
			t.Fatal(err)
		}
		seq, events := f.Seq(), len(f.rec.eventsOf(id))
		_, err = f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(time.Hour))
		want := "its process has ended, and attn can't start Claude here; to pick it up, run this in a terminal: " +
			"cd /Users/test/projects/" + key + " && claude --resume session-" + key
		if key == "unseen" {
			want = "its process has ended, and it has no session attn can resume; to go to its folder, run this in a terminal: " +
				"cd /Users/test/projects/unseen"
		}
		if !errors.Is(err, ErrEnded) || err.Error() != want {
			t.Errorf("resume %s: %v, want ErrEnded saying %q", key, err, want)
		}
		after, err := f.Agent(id)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(after.Agent, before.Agent) || f.Seq() != seq || len(f.rec.eventsOf(id)) != events {
			t.Errorf("a refused resume changed %s:\n %+v\nwas\n %+v", key, after.Agent, before.Agent)
		}
		if slices.Contains(after.Agent.Actions, model.ActionResume) {
			t.Errorf("%s lists resume: %v", key, after.Agent.Actions)
		}
	}
	for _, key := range []string{"done", "held", "gone", "unseen"} {
		refused(key)
	}
	f.restart()
	f.Apply(snapshot(run("live", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Minute))
	refused("done")

	if res := f.act("live", model.ActionResume, model.ActionRequest{}, t0.Add(time.Hour)); res.Agent.State != model.StateNeedsYou || res.Agent.Left != nil {
		t.Errorf("resumed live: %s, left %+v", res.Agent.State, res.Agent.Left)
	}
}

// An action reaches an agent that left the board: dropped once its run ended,
// then parked from the command line, it comes back paused, marked ended.
func TestActingOnAnAgentThatLeft(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.act("a", model.ActionDrop, model.ActionRequest{}, t0.Add(2*time.Minute))
	if _, ok := f.find("a"); ok {
		t.Fatal("dropped and ended, a is still followed")
	}
	park := f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Minute))
	if park.Agent.State != model.StatePaused || park.Agent.Detail != "paused · ended" {
		t.Errorf("parked: %s %q", park.Agent.State, park.Agent.Detail)
	}
	if !slices.Equal(f.column(model.ColumnPaused), ids("a")) {
		t.Errorf("paused column %v", f.column(model.ColumnPaused))
	}
}

// Unread means something you didn't do happened since you last marked an
// agent seen: a new agent, a new activity, a timer. What you do yourself
// never makes it unread.
func TestUnread(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	if a := f.agent("a"); !a.Unread || !slices.Contains(a.Actions, model.ActionSeen) || slices.Contains(a.Actions, model.ActionUnread) {
		t.Errorf("a new agent: unread %v, actions %v", a.Unread, a.Actions)
	}
	seen := f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	if seen.Agent.Unread || seen.Change == 0 || !slices.Contains(seen.Agent.Actions, model.ActionUnread) {
		t.Errorf("seen: unread %v, change %d, actions %v", seen.Agent.Unread, seen.Change, seen.Agent.Actions)
	}
	f.act("a", model.ActionPark, model.ActionRequest{}, t0)
	f.act("a", model.ActionResume, model.ActionRequest{}, t0)
	if a := f.agent("a"); a.Unread {
		t.Error("your own changes made it unread")
	}
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0.Add(time.Second))
	if a := f.agent("a"); a.Unread {
		t.Error("a poll that saw nothing new made it unread")
	}
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	if a := f.agent("a"); !a.Unread {
		t.Error("its turn ended, and it isn't unread")
	}
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0.Add(time.Minute))
	unread := f.act("a", model.ActionUnread, model.ActionRequest{}, t0.Add(2*time.Minute))
	if !unread.Agent.Unread {
		t.Error("marked unread, it is read")
	}
	if again := f.act("a", model.ActionUnread, model.ActionRequest{}, t0.Add(2*time.Minute)); again.Change != 0 {
		t.Errorf("marking an unread agent unread made change %d", again.Change)
	}
}

// Restarting the daemon doesn't turn agents unread because it saw them
// again, and a quiet node is no news.
func TestNoNewsFromRestartsOrQuiet(t *testing.T) {
	f := newFixture(t)
	r := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(r), t0)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	f.Apply(staleSnapshot(r), t0.Add(time.Minute))
	f.Apply(snapshot(r), t0.Add(2*time.Minute))
	f.restart()
	f.Apply(snapshot(r), t0.Add(3*time.Minute))
	if a := f.agent("a"); a.Unread {
		t.Errorf("unread after a stale interlude and a restart; events %+v", f.rec.eventsOf(a.ID))
	}
	if n := len(f.rec.eventsOf(AgentID("local", "a"), store.EventActivity)); n != 0 {
		t.Errorf("%d activity events, want none", n)
	}
}

func TestActionsFor(t *testing.T) {
	unread := store.Agent{AttentionSeq: 2, SeenThrough: 1}
	read := store.Agent{AttentionSeq: 2, SeenThrough: 2}
	tests := []struct {
		state           model.State
		rec             store.Agent
		live, resumable bool
		want            []string
	}{
		{model.StateNeedsYou, unread, true, false, []string{"park", "wait", "done", "drop", "seen", "edit"}},
		{model.StatePaused, read, true, false, []string{"wait", "resume", "done", "drop", "unread", "edit"}},
		{model.StateWaiting, read, true, false, []string{"park", "wait", "resume", "done", "drop", "unread", "edit"}},
		{model.StateDone, read, true, false, []string{"park", "wait", "resume", "drop", "unread", "edit"}},
		{model.StateDropped, unread, true, false, []string{"park", "wait", "resume", "done", "seen", "edit"}},
		// Its process ended: resuming would leave it off the board as ended,
		// unless attn can resume its conversation in its runtime, whatever you
		// set it to.
		{model.StatePaused, read, false, false, []string{"wait", "done", "drop", "unread", "edit"}},
		{model.StateWaiting, read, false, false, []string{"park", "wait", "done", "drop", "unread", "edit"}},
		{model.StateDone, read, false, false, []string{"park", "wait", "drop", "unread", "edit"}},
		{model.StateDropped, read, false, false, []string{"park", "wait", "done", "unread", "edit"}},
		{model.StateNeedsYou, read, false, false, []string{"park", "wait", "done", "drop", "unread", "edit"}},
		{model.StateEnded, read, false, false, []string{"park", "wait", "done", "drop", "unread", "edit"}},
		{model.StatePaused, read, false, true, []string{"wait", "resume", "done", "drop", "unread", "edit"}},
		{model.StateDone, read, false, true, []string{"park", "wait", "resume", "drop", "unread", "edit"}},
		{model.StateNeedsYou, read, false, true, []string{"park", "wait", "resume", "done", "drop", "unread", "edit"}},
		{model.StateEnded, read, false, true, []string{"park", "wait", "resume", "done", "drop", "unread", "edit"}},
	}
	for _, tt := range tests {
		if got := actionsFor(tt.state, tt.rec, tt.live, tt.resumable); !slices.Equal(got, tt.want) {
			t.Errorf("%s (live %v, resumable %v): %v, want %v", tt.state, tt.live, tt.resumable, got, tt.want)
		}
	}
}

func TestRegistry(t *testing.T) {
	actions := Actions()
	keys := map[string][]string{}
	for _, a := range actions {
		keys[a.Key] = append(keys[a.Key], a.Name)
		if a.Nav != model.NavInPlace || a.Executes != "server" || a.Label == "" || len(a.States) == 0 {
			t.Errorf("%s: %+v", a.Name, a)
		}
	}
	for key, names := range keys {
		switch {
		case key == "" && !slices.Equal(names, []string{model.ActionSeen, model.ActionUnread}):
			t.Errorf("%v have no key; only seen and unread go without", names)
		case key != "" && len(names) > 1:
			t.Errorf("key %q is shared by %v", key, names)
		}
	}
	// There is no park_until action or P key: waiting on a time brings an agent
	// back at it.
	if names, ok := keys["P"]; ok || slices.ContainsFunc(actions, func(a model.Action) bool { return a.Name == "park_until" }) {
		t.Errorf("park until in the registry, P %v", names)
	}
	// What a caller does to its copy stays its own.
	actions[0].States[0] = "broken"
	if Actions()[0].States[0] == "broken" {
		t.Error("Actions handed out the registry itself")
	}
}

func TestStoreFailureDegradesTrust(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.rec.fail(errDiskFull)
	if !f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0.Add(time.Minute)) {
		t.Fatal("a failed write changed nothing a client shows")
	}
	trust := f.Status(t0.Add(time.Minute)).Trust
	if trust.Level != model.TrustDegraded || trust.Summary != "can't save to attn.db since "+clock(t0.Add(time.Minute))+": database or disk is full" {
		t.Errorf("trust %s %q", trust.Level, trust.Summary)
	}
	if _, ok := f.find("b"); ok {
		t.Error("an agent that couldn't be saved is shown")
	}
	if _, err := f.Act(AgentID("local", "a"), model.ActionPark, model.ActionRequest{}, nextKey(), t0); !errors.Is(err, errDiskFull) {
		t.Errorf("an action that couldn't be saved: %v", err)
	}
	if a := f.agent("a"); a.State != model.StateRunning {
		t.Errorf("an unsaved park shows: %s", a.State)
	}

	f.rec.fail(nil)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if trust := f.Status(t0.Add(2 * time.Minute)).Trust; trust.Level != model.TrustOK {
		t.Errorf("after writes work again: %s %q", trust.Level, trust.Summary)
	}
	if _, ok := f.find("b"); !ok {
		t.Error("b isn't shown once it could be saved")
	}
}

// While attn.db fails, shown agents still show what their runs do, which
// needs no saving; new agents wait, as do the change events, which are
// written once a write works.
func TestFailingStoreStillShowsActivity(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("w", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("a", model.ActionSeen, model.ActionRequest{}, t0)
	f.act("w", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0)
	f.rec.fail(errDiskFull)
	turn := withHint(run("a", model.ActivityNeedsYou, model.BecauseApproval), t0.Add(30*time.Second))
	failing := snapshot(turn, run("w", model.ActivityRunning, ""), run("b", model.ActivityRunning, ""))
	if !f.Apply(failing, t0.Add(time.Minute)) {
		t.Fatal("nothing a client shows changed")
	}
	if a := f.agent("a"); a.State != model.StateNeedsYou || a.Because != model.BecauseApproval || !a.Since.Equal(t0.Add(30*time.Second)) || a.Unread {
		t.Errorf("a, needing approval meanwhile: %s/%s since %s, unread %v", a.State, a.Because, a.Since, a.Unread)
	}
	if w := f.agent("w"); w.State != model.StateWaiting {
		t.Errorf("w, running again, picked itself up unsaved: %s", w.State)
	}
	if _, ok := f.find("b"); ok {
		t.Error("b, which couldn't be saved, is shown")
	}

	f.rec.fail(nil)
	f.Apply(failing, t0.Add(2*time.Minute))
	if a := f.agent("a"); !a.Unread || len(f.rec.eventsOf(a.ID, store.EventActivity)) != 1 {
		t.Errorf("once saved: unread %v, activity events %v", a.Unread, f.rec.eventsOf(a.ID, store.EventActivity))
	}
	if _, ok := f.find("b"); !ok {
		t.Error("b isn't shown once it could be saved")
	}
}

// While attn.db fails, a change of activity is dated once: later polls that
// see the same activity leave its since, and the sequence, alone.
func TestFailingStoreKeepsSince(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.rec.fail(errDiskFull)
	turn := snapshot(run("a", model.ActivityNeedsYou, model.BecauseApproval))
	f.Apply(turn, t0.Add(time.Minute))
	seq := f.Seq()
	if f.Apply(turn, t0.Add(2*time.Minute)) || f.Seq() != seq {
		t.Error("a poll that saw nothing new changed what clients show")
	}
	if a := f.agent("a"); a.State != model.StateNeedsYou || !a.Since.Equal(t0.Add(time.Minute)) {
		t.Errorf("a is %s since %s, want since %s", a.State, a.Since, t0.Add(time.Minute))
	}
}

// While attn.db fails, since is judged against what was last seen, saved or
// not: an activity that flips back is dated when it did, and once writes
// work, what didn't change keeps its since.
func TestFailingStoreDatesFlipsBack(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	f.rec.fail(errDiskFull)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseApproval)), t0.Add(time.Minute))
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	if a := f.agent("a"); a.State != model.StateRunning || !a.Since.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("running again: %s since %s, want since %s", a.State, a.Since, t0.Add(2*time.Minute))
	}
	f.rec.fail(nil)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0.Add(3*time.Minute))
	if a := f.agent("a"); !a.Since.Equal(t0.Add(2 * time.Minute)) {
		t.Errorf("once saved: since %s, want %s", a.Since, t0.Add(2*time.Minute))
	}
}

// An action that can't be saved degrades trust as a poll's write does, and
// only a write that works, not a poll that writes nothing, shows writes work
// again.
func TestFailedActionDegradesTrust(t *testing.T) {
	f := newFixture(t)
	r := run("a", model.ActivityRunning, "")
	f.Apply(snapshot(r), t0)
	f.rec.fail(errDiskFull)
	seq := f.Seq()
	if _, err := f.Act(AgentID("local", "a"), model.ActionPark, model.ActionRequest{}, nextKey(), t0.Add(time.Minute)); !errors.Is(err, errDiskFull) {
		t.Fatalf("park: %v", err)
	}
	want := "can't save to attn.db since " + clock(t0.Add(time.Minute)) + ": database or disk is full"
	st := f.Status(t0.Add(time.Minute))
	if st.Trust.Level != model.TrustDegraded || st.Trust.Summary != want {
		t.Errorf("after a failed park: %s %q", st.Trust.Level, st.Trust.Summary)
	}
	if st.Store.WriteError != "database or disk is full" || !st.Store.FailingSince.Equal(t0.Add(time.Minute)) || st.Store.SizeBytes == 0 {
		t.Errorf("store %+v", st.Store)
	}
	if f.Seq() == seq {
		t.Error("the trust verdict changed, and the sequence didn't")
	}

	f.Apply(snapshot(r), t0.Add(2*time.Minute))
	if trust := f.Status(t0.Add(2 * time.Minute)).Trust; trust.Summary != want {
		t.Errorf("after a poll with nothing to write: %s %q", trust.Level, trust.Summary)
	}

	f.rec.fail(nil)
	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Minute))
	if st := f.Status(t0.Add(3 * time.Minute)); st.Trust.Level != model.TrustOK || st.Store.WriteError != "" || !st.Store.FailingSince.IsZero() {
		t.Errorf("after a park that was saved: %+v, %+v", st.Trust, st.Store)
	}
}
