package state

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// hooked returns r as a run whose hooks reported at at.
func hooked(r node.Run, at time.Time) node.Run {
	r.HeardAt = at
	return r
}

// withHooks returns a snapshot of runs from a node with hooks installed, with
// the exits they reported.
func withHooks(exits map[string]model.Exit, runs ...node.Run) node.Snapshot {
	s := snapshot(runs...)
	s.Health = withClaude(s.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	s.Exits = exits
	return s
}

func TestExitYouMadeIsDone(t *testing.T) {
	f := newFixture(t)
	f.Apply(withHooks(nil, hooked(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0)), t0)
	f.Apply(withHooks(map[string]model.Exit{"a": model.ExitOnPurpose}), t0.Add(time.Minute))
	if _, ok := f.find("a"); ok {
		t.Error("an agent you exited is still followed")
	}
	events := f.rec.eventsOf(AgentID("local", "a"), store.EventIntent, store.EventRunEnded)
	if len(events) != 2 {
		t.Fatalf("events %+v", events)
	}
	var ended runPayload
	if err := json.Unmarshal(events[0].Payload, &ended); err != nil || ended.Exit != model.ExitOnPurpose {
		t.Errorf("run.ended %s, %v", events[0].Payload, err)
	}
	var p intentPayload
	if err := json.Unmarshal(events[1].Payload, &p); err != nil || p.To.Kind != model.IntentDone || events[1].Source != store.SourceHook || p.Why != "you ended its session" {
		t.Errorf("intent event %+v: %s", events[1], events[1].Payload)
	}
}

// An exit you make leaves a held agent where you put it, ended, and a time you
// set it until still comes, as the reminder you set.
func TestExitYouMadeLeavesAHeldAgentHeld(t *testing.T) {
	due := t0.Add(time.Hour)
	tests := []struct {
		name  string
		hold  func(*fixture)
		state model.State
		comes bool
	}{
		{"parked", func(f *fixture) { f.act("a", model.ActionPark, model.ActionRequest{}, t0) }, model.StatePaused, false},
		// In attn.db only, from an older attn's park_until.
		{"paused until a time", func(f *fixture) { f.pausedUntil("a", due, t0) }, model.StatePaused, true},
		{"waiting on a time", func(f *fixture) {
			f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: due}, t0)
		}, model.StateWaiting, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(withHooks(nil, hooked(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0)), t0)
			tt.hold(f)
			held := len(f.rec.eventsOf(AgentID("local", "a"), store.EventIntent))
			f.Apply(withHooks(map[string]model.Exit{"a": model.ExitOnPurpose}), t0.Add(time.Minute))
			a, ok := f.find("a")
			if !ok || a.State != tt.state || a.Activity != model.ActivityEnded || !strings.HasSuffix(a.Detail, "· ended") {
				t.Fatalf("after you exited it: %+v (followed %v)", a, ok)
			}
			if events := f.rec.eventsOf(a.ID, store.EventIntent); len(events) != held {
				t.Errorf("its status changed again: %+v", events)
			}
			if !tt.comes {
				return
			}
			f.Expire(due)
			if a := f.agent("a"); a.State != model.StateNeedsYou || a.Detail != "ended · its time came" {
				t.Errorf("when its time came: %+v", a)
			}
		})
	}
}

// An agent whose terminal closed, or whose process vanished while its hooks
// reported, needs you, across a restart too, until you say what to do with it.
func TestExitYouDidntMakeNeedsYou(t *testing.T) {
	tests := []struct {
		name   string
		exits  map[string]model.Exit
		detail string
	}{
		{"closed", map[string]model.Exit{"a": model.ExitClosed}, "ended · its terminal closed, or it was stopped"},
		{"vanished", nil, "ended · it crashed or was killed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(withHooks(nil, hooked(run("a", model.ActivityRunning, ""), t0)), t0)
			end := t0.Add(time.Minute)
			f.Apply(withHooks(tt.exits), end)
			a := f.agent("a")
			if a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Detail != tt.detail || !a.Since.Equal(end) {
				t.Fatalf("after it ended: %+v", a)
			}
			if got := f.column(model.ColumnNeedsYou); len(got) != 1 {
				t.Errorf("needs you %v", got)
			}
			f.restart()
			f.Apply(withHooks(nil), t0.Add(2*time.Minute))
			if a := f.agent("a"); a.State != model.StateNeedsYou || a.Detail != tt.detail {
				t.Errorf("after a restart: %+v", a)
			}
			f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(3*time.Minute))
			if _, ok := f.find("a"); ok {
				t.Error("still followed after done")
			}
		})
	}
}

// Resuming its conversation brings an exited agent back to what its new run
// does.
func TestExitedAgentComesBackWhenResumed(t *testing.T) {
	f := newFixture(t)
	f.Apply(withHooks(nil, hooked(run("a", model.ActivityRunning, ""), t0)), t0)
	f.Apply(withHooks(map[string]model.Exit{"a": model.ExitClosed}), t0.Add(time.Minute))
	resumed := withSession(run("b", model.ActivityRunning, ""), "session-a")
	f.Apply(withHooks(nil, resumed), t0.Add(2*time.Minute))
	if a := f.agent("a"); a.State != model.StateRunning || a.Because != "" {
		t.Errorf("after the resume: %+v", a)
	}
}

// Without word from its hooks (hooks not installed, or never heard from this
// run), an ended run leaves the board; a held agent stays held.
func TestEndsHooksCantTellAbout(t *testing.T) {
	tests := []struct {
		name      string
		installed bool
		heard     bool
		intent    string
	}{
		{"no hooks installed", false, true, ""},
		{"no hook heard", true, false, ""},
		{"held", true, true, model.ActionPark},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			r := run("a", model.ActivityRunning, "")
			if tt.heard {
				r = hooked(r, t0)
			}
			snap := snapshot(r)
			snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = tt.installed })
			f.Apply(snap, t0)
			if tt.intent != "" {
				f.act("a", tt.intent, model.ActionRequest{}, t0)
			}
			gone := snapshot()
			gone.Health = withClaude(gone.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = tt.installed })
			gone.Exits = map[string]model.Exit{"a": model.ExitClosed}
			if !tt.heard || !tt.installed {
				gone.Exits = nil
			}
			f.Apply(gone, t0.Add(time.Minute))
			a, ok := f.find("a")
			switch {
			case tt.intent == "" && ok:
				t.Errorf("still followed: %+v", a)
			case tt.intent != "" && (a.State != model.StatePaused || a.Detail != "paused · ended"):
				t.Errorf("held: %+v", a)
			}
		})
	}
}

func TestPendingAndHeardShow(t *testing.T) {
	f := newFixture(t)
	p := model.Pending{ID: "r-1", Kind: model.PendingApproval, Tool: "Bash", Wants: "git push", Since: t0}
	r := hooked(run("a", model.ActivityNeedsYou, model.BecauseApproval), t0.Add(time.Second))
	r.Pending, r.By, r.Detail = p, node.ByHook, "approve Bash: git push"
	f.Apply(withHooks(nil, r), t0.Add(2*time.Second))
	a := f.agent("a")
	if a.Pending == nil || *a.Pending != p || !a.HeardAt.Equal(t0.Add(time.Second)) || a.Detail != "approve Bash: git push" {
		t.Fatalf("%+v", a)
	}
	// Parked, it shows paused: what its run asks for isn't for now.
	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Second))
	if a := f.agent("a"); a.Pending != nil {
		t.Errorf("parked: %+v", a.Pending)
	}
}

// A change a hook reported is attributed to the hook in the event log.
func TestActivityFromAHookIsTheHooks(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, "")), t0)
	done := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	done.By = node.ByHook
	f.Apply(snapshot(done), t0.Add(time.Second))
	events := f.rec.eventsOf(AgentID("local", "a"), store.EventActivity)
	if len(events) != 1 || events[0].Source != store.SourceHook {
		t.Errorf("events %+v", events)
	}
}

// Hooks report every turn, so a waiting agent picks itself up even when its
// turn began and ended between two polls.
func TestHooksCatchShortTurns(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("a", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0.Add(time.Second))
	running := run("a", model.ActivityRunning, "")
	running.By = node.ByHook
	f.Apply(snapshot(running), t0.Add(2*time.Second))
	done := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	done.By = node.ByHook
	f.Apply(snapshot(done), t0.Add(3*time.Second))
	if a := f.agent("a"); a.Intent != model.IntentActive || a.State != model.StateNeedsYou {
		t.Errorf("%+v", a)
	}
}

// inBackground returns r working only in the background, its turn over, as the
// node shows a run whose hooks said its turn ended at at leaving background
// work, dated from that turn's end.
func inBackground(r node.Run, at time.Time) node.Run {
	r.Activity, r.Because, r.Detail, r.Background, r.By, r.ChangedAt = model.ActivityRunning, "", "working in the background", true, node.ByHook, at
	return r
}

// A session whose turn ended while its background work goes on is running,
// described in words, dated from its turn's end, and logged.
func TestBackgroundWorkRuns(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), t0)), t0)
	ended := t0.Add(time.Minute)
	f.Apply(snapshot(inBackground(run("a", model.ActivityRunning, ""), ended)), ended.Add(time.Second))
	a := f.agent("a")
	if a.State != model.StateRunning || a.Detail != "working in the background" || !a.Since.Equal(ended) || !slices.Contains(f.column(model.ColumnRunning), a.ID) {
		t.Errorf("%+v", a)
	}
	events := f.rec.eventsOf(a.ID, store.EventActivity)
	if len(events) != 1 || events[0].Source != store.SourceHook || string(events[0].Payload) != `{"activity":"running","background":true}` {
		t.Errorf("events %+v", events)
	}
}

// Background work a turn left running is no new turn: a put-away agent stays
// put while it runs and after the last background agent ends, and comes back
// only when a turn of its own starts.
func TestBackgroundWorkIsNoNewTurn(t *testing.T) {
	put := []struct {
		action string
		req    model.ActionRequest
		intent model.Intent
	}{
		{model.ActionPark, model.ActionRequest{}, model.IntentPaused},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnAgent}, model.IntentWaiting},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: t0.Add(time.Hour)}, model.IntentWaiting},
		{model.ActionDone, model.ActionRequest{}, model.IntentDone},
		{model.ActionDrop, model.ActionRequest{}, model.IntentDropped},
	}
	ended := t0.Add(time.Minute)
	for _, p := range put {
		for when, set := range map[string]time.Time{"in its turn": ended.Add(-30 * time.Second), "after it": ended.Add(30 * time.Second)} {
			t.Run(p.action+" "+string(p.req.On)+" "+when, func(t *testing.T) {
				f := newFixture(t)
				f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), t0)), t0)
				if set.Before(ended) {
					f.act("a", p.action, p.req, set)
				}
				f.Apply(snapshot(inBackground(run("a", model.ActivityRunning, ""), ended)), ended.Add(time.Second))
				if set.After(ended) {
					f.act("a", p.action, p.req, set)
				}
				// The last background agent ends; Claude records nothing yet.
				f.Apply(snapshot(inBackground(run("a", model.ActivityRunning, ""), ended)), ended.Add(2*time.Minute))
				if a := f.agent("a"); a.Intent != p.intent {
					t.Fatalf("while its background work goes on: %s", a.Intent)
				}
				report := ended.Add(3 * time.Minute)
				f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), report)), report.Add(time.Second))
				a := f.agent("a")
				if a.Intent != model.IntentActive || a.State != model.StateRunning {
					t.Fatalf("once it reports back: %s, %s", a.Intent, a.State)
				}
				events := f.rec.eventsOf(a.ID, store.EventIntent)
				if last := events[len(events)-1]; !strings.Contains(string(last.Payload), `"why":"it started running again"`) {
					t.Errorf("its last intent event %s", last.Payload)
				}
			})
		}
	}
}

// A shell left running past a turn is no new turn either, even when Claude
// rewrites its record as the last background agent ends.
func TestAShellLeftRunningIsNoNewTurn(t *testing.T) {
	ended := t0.Add(time.Minute)
	for name, end := range map[string]node.Run{
		"after its turn":              withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), ended),
		"after its background agents": inBackground(run("a", model.ActivityRunning, ""), ended),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), t0)), t0)
			f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(30*time.Second))
			f.Apply(snapshot(end), ended.Add(time.Second))
			shell := withHint(run("a", model.ActivityRunning, ""), t0.Add(5*time.Minute))
			shell.Background = true
			f.Apply(snapshot(shell), t0.Add(5*time.Minute+time.Second))
			if a := f.agent("a"); a.Intent != model.IntentPaused {
				t.Fatalf("with a shell left running: %s", a.Intent)
			}
			turn := t0.Add(6 * time.Minute)
			f.Apply(snapshot(withHint(run("a", model.ActivityRunning, ""), turn)), turn.Add(time.Second))
			if a := f.agent("a"); a.Intent != model.IntentActive {
				t.Errorf("once a turn of its own began: %s", a.Intent)
			}
		})
	}
}

// An agent put away while its background work goes on: when the work stops, a
// done or dropped one is back, as at a turn's end, since the session needs you
// again; a parked or waiting one stays put.
func TestPutAwayWhileInTheBackground(t *testing.T) {
	for _, tt := range []struct {
		action string
		req    model.ActionRequest
		want   model.Intent
	}{
		{model.ActionPark, model.ActionRequest{}, model.IntentPaused},
		{model.ActionWait, model.ActionRequest{On: model.WaitingOnAgent}, model.IntentWaiting},
		{model.ActionDone, model.ActionRequest{}, model.IntentActive},
		{model.ActionDrop, model.ActionRequest{}, model.IntentActive},
	} {
		t.Run(tt.action, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(inBackground(run("a", model.ActivityRunning, ""), t0)), t0)
			f.act("a", tt.action, tt.req, t0.Add(time.Minute))
			stopped := t0.Add(2 * time.Minute)
			f.Apply(snapshot(withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), stopped)), stopped.Add(5*time.Second))
			if a := f.agent("a"); a.Intent != tt.want {
				t.Errorf("once its background work stopped: %s, want %s", a.Intent, tt.want)
			}
		})
	}
}
