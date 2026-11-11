package local

import (
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// A job a session parks its conversation in (← at the prompt, Claude Code
// 2.1.292): its own process, a fork of the conversation, shown in the
// session's pane.
const (
	jobKey     = "bg:5f3e9a1c"
	jobProcess = "pid:6262:3000000"
	jobShell   = "pid:6363:4000000"
	forkID     = "5f3e9a1c-0000-4000-8000-000000006262"
)

// jobRun is the job, blocked on a dialog since changedAt, and shown in the
// session's pane when parked.
func jobRun(changedAt time.Time, parked bool) node.Run {
	r := node.Run{
		Key: jobKey, PID: 6262, StartedAt: time.UnixMicro(3000000), Kind: model.KindBackground,
		Conversation: node.Conversation{SessionID: forkID, Title: "a title"},
		Activity:     model.ActivityNeedsYou, Because: model.BecauseDialog, Detail: "blocked", ChangedAt: changedAt,
		TTY: "/dev/ttys062",
	}
	if parked {
		r.Pane = node.Pane{Key: runKey, PID: 4242, StartedAt: time.UnixMicro(1000000), SessionID: "s1"}
		r.TTY, r.Terminal = "/dev/ttys042", model.TerminalITerm2
	}
	return r
}

// jobEvent is a hook event from the job, through its shell.
func jobEvent(id, event string, at time.Time) model.HookEvent {
	return model.HookEvent{V: 1, ID: id, At: at, Event: event, SessionID: forkID, Ancestry: []string{jobShell, jobProcess}}
}

// A session parked on a job goes on as that job: it isn't held or ended,
// the job's hooks are the agent's, and the pane's SessionEnd is neither an
// exit nor counted as lost. With the pane closed, the agent goes on in the
// job, on the job's own tty.
func TestAParkedSessionGoesOnInItsJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		st, err := state.New(state.Options{Start: t0, NodeID: "local", Harnesses: n.Info().Harnesses, Store: sqlitetest.Open(t), Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		sync := func() { st.Apply(n.Snapshot(), time.Now()) }
		n.Ingest(hookEvent("e0", claude.HookStop, t0)) // the session's hooks report
		sync()
		id := state.AgentID("local", runKey)

		obs.setRuns(jobRun(t0.Add(time.Second), true))
		poll(t, n)
		sync()
		s := n.Snapshot()
		if len(s.Runs) != 1 || s.Runs[0].Key != jobKey || len(s.Exits) != 0 {
			t.Fatalf("parked: runs %+v, exits %v; want the job alone", s.Runs, s.Exits)
		}
		time.Sleep(exitGrace)
		poll(t, n)
		sync()
		agents := st.Agents().Agents
		if len(agents) != 1 || agents[0].ID != id || agents[0].Activity != model.ActivityNeedsYou || agents[0].TTY != "/dev/ttys042" {
			t.Fatalf("past the exit grace, the agents are %+v; want the session's, needing you, on its pane's tty", agents)
		}

		ask := jobEvent("j1", claude.HookPermissionRequest, time.Now())
		ask.Tool, ask.Wants = "Bash", "make test"
		n.Ingest(ask)
		sync()
		if a := st.Agents().Agents[0]; a.ID != id || a.Because != model.BecauseApproval || a.HeardAt.IsZero() {
			t.Errorf("after the job's permission request: %+v", a)
		}

		// Leaving the agents view, or closing the pane, ends the session
		// and its pane.
		bye := sessionEnd("p1", "other", time.Now())
		n.Ingest(bye)
		obs.setRuns(jobRun(time.Now(), false))
		poll(t, n)
		sync()
		late := sessionEnd("p2", "other", time.Now())
		n.Ingest(late)
		if s := n.Snapshot(); len(s.Exits) != 0 || s.Health.Harness("claude").Hooks.Unmatched != (model.UnmatchedHooks{}) {
			t.Errorf("the pane's SessionEnd: exits %v, unmatched %+v; want neither", s.Exits, s.Health.Harness("claude").Hooks.Unmatched)
		}
		agents = st.Agents().Agents
		if len(agents) != 1 || agents[0].ID != id || agents[0].Activity == model.ActivityEnded || agents[0].TTY != "/dev/ttys062" || agents[0].Terminal != "" {
			t.Errorf("with its pane closed: %+v; want the agent going on, on the job's own tty, in no terminal", agents)
		}
		n.Ingest(jobEvent("j2", claude.HookUserPromptSubmit, time.Now()))
		sync()
		if a := st.Agents().Agents[0]; a.Activity != model.ActivityRunning {
			t.Errorf("after the job's prompt: %+v", a)
		}
	})
}

// A run held for its exit that turns out parked never ended.
func TestAHeldRunThatParked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		n.Ingest(hookEvent("e0", claude.HookStop, t0))
		obs.setRuns() // off Claude's list, before the job is
		poll(t, n)
		if s := n.Snapshot(); len(s.Runs) != 1 || s.Runs[0].Key != runKey {
			t.Fatalf("held: %+v", s.Runs)
		}
		obs.setRuns(jobRun(time.Now(), true))
		poll(t, n)
		time.Sleep(exitGrace)
		poll(t, n)
		s := n.Snapshot()
		if len(s.Runs) != 1 || s.Runs[0].Key != jobKey || len(s.Exits) != 0 {
			t.Errorf("runs %+v, exits %v; want the job alone", s.Runs, s.Exits)
		}
		n.Ingest(sessionEnd("p1", "other", time.Now()))
		if u := unmatched(n); u != (model.UnmatchedHooks{}) {
			t.Errorf("the pane's SessionEnd counted: %+v", u)
		}
	})
}

// A session Claude lists again after parking is a run again, whose hooks
// count; the job, still listed, keeps its own.
func TestAnUnparkedSessionIsARunAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{jobRun(t0, true)}}
		n := startWith(t, withHooks(t, obs), Options{})
		obs.setRuns(idleRunAt(t0), jobRun(t0, false))
		poll(t, n)
		n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, time.Now()))
		n.Ingest(jobEvent("j1", claude.HookUserPromptSubmit, time.Now()))
		for _, r := range n.Snapshot().Runs {
			if r.Activity != model.ActivityRunning || r.HeardAt.IsZero() {
				t.Errorf("%s: %+v", r.Key, r)
			}
		}
	})
}
