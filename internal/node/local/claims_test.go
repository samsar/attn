package local

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// orphanKey is a shell whose parent has exited: a hook it runs walks up to
// launchd, not to Claude.
const orphanKey = "pid:6161:3000000"

func sessionEnd(id, reason string, at time.Time) model.HookEvent {
	e := hookEvent(id, claude.HookSessionEnd, at)
	e.Kind = reason
	return e
}

func unmatched(n *Node) model.UnmatchedHooks {
	return n.Snapshot().Health.Harness("claude").Hooks.Unmatched
}

// Claude Code (2.1.289) drops a session from its list, then runs
// SessionEnd, then exits, and a poll can come between any two. In every
// order, an exit you made is done and one you didn't needs you.
func TestExitReasonsInEveryOrder(t *testing.T) {
	type step func(t *testing.T, n *Node, obs *fakeObserver)
	var (
		listed = func(_ *testing.T, _ *Node, obs *fakeObserver) { obs.setRuns() }
		polled = func(t *testing.T, n *Node, _ *fakeObserver) { poll(t, n) }
		hook   = func(reason string, ancestry ...string) step {
			return func(_ *testing.T, n *Node, _ *fakeObserver) {
				e := sessionEnd("end", reason, time.Now())
				e.Ancestry = ancestry
				n.Ingest(e)
			}
		}
		graceOver = func(t *testing.T, n *Node, _ *fakeObserver) {
			time.Sleep(exitGrace)
			poll(t, n)
		}
	)
	const crashed, closed = "ended · it crashed or was killed", "ended · its terminal closed, or it was stopped"
	tests := []struct {
		name   string
		steps  []step
		state  model.State
		detail string
		lost   model.UnmatchedHooks
	}{
		{"SessionEnd before the poll", []step{hook("prompt_input_exit", shellKey, runKey), listed, polled}, model.StateDone, "", model.UnmatchedHooks{}},
		{"SessionEnd after the poll", []step{listed, polled, hook("prompt_input_exit", shellKey, runKey)}, model.StateDone, "", model.UnmatchedHooks{}},
		{"its terminal closed, after the poll", []step{listed, polled, hook("other", shellKey, runKey)}, model.StateNeedsYou, closed, model.UnmatchedHooks{}},
		{"from a hook whose parent is no longer Claude", []step{listed, polled, hook("prompt_input_exit", orphanKey)}, model.StateDone, "", model.UnmatchedHooks{}},
		{"from a hook that named no process", []step{listed, polled, hook("prompt_input_exit")}, model.StateDone, "", model.UnmatchedHooks{}},
		{"no SessionEnd: it crashed", []step{listed, polled, graceOver}, model.StateNeedsYou, crashed, model.UnmatchedHooks{}},
		{"SessionEnd past the grace", []step{listed, polled, graceOver, hook("prompt_input_exit", shellKey, runKey)}, model.StateNeedsYou, crashed, model.UnmatchedHooks{AfterEnd: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
				n := startWith(t, withHooks(t, obs), Options{})
				st, err := state.New(state.Options{Start: t0, NodeID: "local", Harnesses: n.Info().Harnesses, Store: sqlitetest.Open(t), Log: slog.New(slog.DiscardHandler)})
				if err != nil {
					t.Fatal(err)
				}
				// The daemon applies the node's snapshot at every change.
				sync := func() { st.Apply(n.Snapshot(), time.Now()) }
				n.Ingest(hookEvent("e0", claude.HookStop, t0)) // its hooks report
				sync()
				agent := func() model.Agent {
					d, err := st.Agent(state.AgentID("local", runKey))
					if err != nil {
						t.Fatal(err)
					}
					return d.Agent
				}
				for _, step := range tt.steps {
					step(t, n, obs)
					sync()
					if a := agent(); a.Detail == crashed && tt.detail != crashed {
						t.Fatalf("showed as crashed on the way: %+v", a)
					}
				}
				if a := agent(); a.State != tt.state || a.Activity != model.ActivityEnded || (tt.detail != "" && a.Detail != tt.detail) {
					t.Errorf("ended as %s (%s, %q), want %s %q", a.State, a.Activity, a.Detail, tt.state, tt.detail)
				}
				if got := unmatched(n); got != tt.lost {
					t.Errorf("unmatched %+v, want %+v", got, tt.lost)
				}
			})
		})
	}
}

// A held run shows as it last was, and one listed again never ended.
// Without hooks installed, the poll ends a run at once.
func TestHeldRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		obs.setRuns()
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone {
			t.Errorf("held: %+v", r)
		}
		obs.setRuns(idleRunAt(t0)) // Claude listed it again
		poll(t, n)
		time.Sleep(exitGrace)
		poll(t, n)
		if r := only(t, n); r.Key != runKey {
			t.Errorf("shown again: %+v", r)
		}
		n.Ingest(sessionEnd("e1", "prompt_input_exit", time.Now()))
		if s := n.Snapshot(); len(s.Runs) != 1 || s.Exits[runKey] != model.ExitOnPurpose || unmatched(n) != (model.UnmatchedHooks{}) {
			t.Errorf("its SessionEnd while listed: runs %+v, exits %v", s.Runs, s.Exits)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{idleRunAt(time.Now())}}
		n := startWith(t, obs, Options{})
		obs.setRuns()
		poll(t, n)
		if s := n.Snapshot(); len(s.Runs) != 0 {
			t.Errorf("without hooks installed, held: %+v", s.Runs)
		}
	})
}

// A session resumed in a new process ends the held run at once, and the
// old process's late SessionEnd doesn't reach the new run.
func TestAResumeEndsTheHeldRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		obs.setRuns()
		poll(t, n)
		resumed := idleRunAt(t0)
		resumed.Key, resumed.PID = "pid:4343:5000000", 4343
		resumed.StartedAt = time.UnixMicro(5000000)
		obs.setRuns(resumed)
		poll(t, n)
		if r := only(t, n); r.Key != resumed.Key {
			t.Errorf("after the resume: %+v", r)
		}
		n.Ingest(sessionEnd("e1", "prompt_input_exit", time.Now()))
		if s := n.Snapshot(); s.Exits[resumed.Key] != "" || unmatched(n) != (model.UnmatchedHooks{AfterEnd: 1}) {
			t.Errorf("the old process's SessionEnd: exits %v, unmatched %+v", s.Exits, unmatched(n))
		}
	})
}

// An event goes by its session when the hook's walk names no run. A
// session two runs carry matches neither, so only the walk decides.
func TestEventsMatchTheirSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		e.Ancestry = []string{orphanKey}
		n.Ingest(e)
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.By != node.ByHook {
			t.Errorf("from an orphaned hook: %+v", r)
		}

		second := busyRun(t0)
		second.Key, second.PID, second.StartedAt = "pid:4343:5000000", 4343, time.UnixMicro(5000000)
		obs.setRuns(busyRun(t0), second)
		poll(t, n)
		e = hookEvent("e2", claude.HookPermissionRequest, time.Now())
		e.Tool, e.Ancestry = "Bash", []string{shellKey, second.Key}
		n.Ingest(e)
		e = hookEvent("e3", claude.HookPermissionRequest, time.Now())
		e.Tool, e.Ancestry = "Read", nil
		n.Ingest(e)
		for _, r := range n.Snapshot().Runs {
			if want := r.Key == second.Key; (r.Pending.Tool == "Bash") != want || r.Pending.Tool == "Read" {
				t.Errorf("%s pends %+v", r.Key, r.Pending)
			}
		}
		time.Sleep(claimWithin)
		poll(t, n)
		if u := unmatched(n); u != (model.UnmatchedHooks{UnknownSession: 1}) {
			t.Errorf("unmatched %+v", u)
		}
	})
}

// An event naming nothing is lost at once; one for an ended run counts as
// after-end until that run is forgotten, then as an unknown session.
func TestLostEventsAreCounted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(model.HookEvent{V: 1, ID: "e1", At: t0, Event: claude.HookStop})
		if u := unmatched(n); u != (model.UnmatchedHooks{NoSession: 1}) {
			t.Errorf("an event naming nothing: %+v", u)
		}
		obs.setRuns()
		poll(t, n)
		n.Ingest(hookEvent("e2", claude.HookStop, time.Now()))
		if u := unmatched(n); u != (model.UnmatchedHooks{AfterEnd: 1, NoSession: 1}) {
			t.Errorf("an event after its run ended: %+v", u)
		}
		time.Sleep(forgetHeardAfter + time.Minute)
		poll(t, n)
		n.Ingest(hookEvent("e3", claude.HookStop, time.Now()))
		time.Sleep(claimWithin)
		poll(t, n)
		if u := unmatched(n); u != (model.UnmatchedHooks{AfterEnd: 1, UnknownSession: 1, NoSession: 1}) {
			t.Errorf("an event long after its run ended: %+v", u)
		}
	})
}

// A background job's exit is reported by its run key, which is how the
// state looks it up, not by its process key.
func TestABackgroundJobsExitKeepsItsKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		job := busyRun(time.Now())
		job.Key, job.Kind = "bg:job1", model.KindBackground
		obs := &fakeObserver{runs: []node.Run{job}}
		n := startWith(t, withHooks(t, obs), Options{})
		n.Ingest(sessionEnd("e1", "other", time.Now()))
		obs.setRuns()
		poll(t, n)
		if s := n.Snapshot(); len(s.Runs) != 0 || s.Exits[job.Key] != model.ExitClosed {
			t.Errorf("runs %+v, exits %v", s.Runs, s.Exits)
		}
	})
}

// A full walk naming no run came from a Claude the node doesn't show yet.
// Its events never go to a run by session; they wait for the poll that
// shows their process.
func TestAnotherClaudesEventsArentTheRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		e.Ancestry = []string{"pid:7:7", "pid:8:8"}
		n.Ingest(e)
		if r := only(t, n); r.Activity != model.ActivityRunning || !r.HeardAt.IsZero() {
			t.Fatalf("another Claude's Stop reached the run: %+v", r)
		}
		second := busyRun(t0)
		second.Key, second.PID, second.StartedAt = "pid:8:8", 8, time.UnixMicro(8)
		obs.setRuns(busyRun(t0), second)
		poll(t, n)
		for _, r := range n.Snapshot().Runs {
			if heard := !r.HeardAt.IsZero(); heard != (r.Key == second.Key) {
				t.Errorf("%s heard %v", r.Key, r.HeardAt)
			}
		}
		if u := unmatched(n); u != (model.UnmatchedHooks{}) {
			t.Errorf("unmatched %+v", u)
		}
	})
}

// The hook and the daemon can read a process's start slightly apart (on
// Linux, each from its own boot time). Within platform.StartSlack it is the
// same run; a process of the same pid begun 2 s off is not.
func TestAStartReadApartIsTheSameProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		run := busyRun(t0)
		obs := &fakeObserver{runs: []node.Run{run}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		e.Ancestry = []string{shellKey, node.ProcessKey(run.PID, run.StartedAt.Add(10*time.Millisecond))}
		n.Ingest(e)
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.By != node.ByHook {
			t.Errorf("its start read a hundredth apart: %+v", r)
		}
		e = hookEvent("e2", claude.HookPermissionRequest, t0.Add(2*time.Second))
		e.Tool, e.Ancestry = "Bash", []string{shellKey, node.ProcessKey(run.PID, run.StartedAt.Add(2*time.Second))}
		n.Ingest(e)
		n.mu.Lock()
		waiting := len(n.watches[0].unclaimed)
		n.mu.Unlock()
		if r := only(t, n); r.Pending.Tool != "" || waiting != 1 {
			t.Errorf("a process of its pid begun 2 s later: %d waiting, %+v", waiting, r)
		}
	})
}

// A run whose hooks went quiet (a turn began that no hook reported) isn't
// held when the poll stops showing it: its SessionEnd won't come either.
func TestQuietRunsArentHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		time.Sleep(5 * time.Second)
		obs.setRuns(busyRun(time.Now())) // a turn no hook reported
		poll(t, n)
		time.Sleep(hookDue + time.Second)
		if r := only(t, n); r.Activity != model.ActivityUnknown {
			t.Fatalf("not quiet: %+v", r)
		}
		obs.setRuns()
		poll(t, n)
		if s := n.Snapshot(); len(s.Runs) != 0 {
			t.Errorf("a quiet run was held: %+v", s.Runs)
		}
	})
}

// Every lost event logs its harness, kind, cause and process keys, never its
// session.
func TestLostEventsAreLogged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log syncBuffer
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startWith(t, obs, Options{Log: slog.New(slog.NewJSONHandler(&log, nil))})
		n.Ingest(model.HookEvent{V: 1, ID: "e1", At: time.Now(), Event: claude.HookStop})
		e := hookEvent("e2", claude.HookSessionEnd, time.Now())
		e.SessionID, e.Ancestry = "00000000-0000-4000-8000-0000000000ff", []string{"pid:7:7", "pid:8:8"}
		n.Ingest(e)
		time.Sleep(claimWithin)
		poll(t, n)
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("log:\n%s", log.String())
		}
		for i, want := range []string{
			`"msg":"hook event lost","harness":"claude","event":"Stop","why":"naming no session"`,
			`"msg":"hook event lost","harness":"claude","event":"SessionEnd","why":"from a session attn doesn't show","after":"30s","ancestry":["pid:7:7","pid:8:8"]`,
		} {
			if !strings.Contains(lines[i], want) {
				t.Errorf("line %d = %s, want %s", i+1, lines[i], want)
			}
		}
		if strings.Contains(log.String(), e.SessionID) {
			t.Errorf("the log names the session:\n%s", log.String())
		}
	})
}

// Past maxUnclaimed waiting events, the oldest is lost and counted, so a
// flood of unclaimed events can't grow without bound.
func TestTheWaitingQueueIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{}}
		n := startWith(t, obs, Options{})
		for i := range maxUnclaimed + 1 {
			e := hookEvent(fmt.Sprintf("e%d", i), claude.HookStop, time.Now())
			e.Ancestry = []string{"pid:7:7", fmt.Sprintf("pid:%d:9", 100+i)}
			n.Ingest(e)
		}
		n.mu.Lock()
		waiting, first := len(n.watches[0].unclaimed), n.watches[0].unclaimed[0].event.ID
		n.mu.Unlock()
		if waiting != maxUnclaimed || first != "e1" {
			t.Errorf("%d waiting, the oldest %s; want %d, from e1", waiting, first, maxUnclaimed)
		}
		if u := unmatched(n); u != (model.UnmatchedHooks{UnknownSession: 1}) {
			t.Errorf("unmatched %+v", u)
		}
		// The dropped event's process now shows, but only the kept one's
		// event is heard.
		lost, kept := busyRun(time.Now()), busyRun(time.Now())
		lost.Key, lost.PID, lost.StartedAt = "pid:100:9", 100, time.UnixMicro(9)
		kept.Key, kept.PID, kept.StartedAt = "pid:101:9", 101, time.UnixMicro(9)
		kept.Conversation.SessionID = "s2"
		obs.setRuns(lost, kept)
		poll(t, n)
		for _, r := range n.Snapshot().Runs {
			if heard := !r.HeardAt.IsZero(); heard != (r.Key == kept.Key) {
				t.Errorf("%s heard %v", r.Key, r.HeardAt)
			}
		}
	})
}

// syncBuffer is a buffer safe for the node's goroutines to log into while
// the test reads it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
