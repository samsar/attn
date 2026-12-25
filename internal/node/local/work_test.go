package local

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// fakeWork answers Running from a per-session table and records the
// sessions asked for and each KeepWork count.
type fakeWork struct {
	mu      sync.Mutex
	running map[string]workAnswer
	asked   []string
	since   []time.Time
	keep    []int
}

type workAnswer struct {
	counts model.WorkCounts
	jobs   []string
}

func (*fakeWork) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Missing: true}, nil
}

func (f *fakeWork) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, q.SessionID)
	f.since = append(f.since, q.Since)
	a := f.running[q.SessionID]
	return a.counts, a.jobs
}

func (f *fakeWork) KeepWork(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keep = append(f.keep, n)
}

func (*fakeWork) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}}, nil
}

func (*fakeWork) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	return model.Facts{SessionID: q.SessionID, Missing: true}, nil
}

func (f *fakeWork) set(sessionID string, a workAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running == nil {
		f.running = map[string]workAnswer{}
	}
	f.running[sessionID] = a
}

func (f *fakeWork) askedFor() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked...)
}

func bgJobRun(id, session string, activity model.Activity) node.Run {
	return node.Run{Key: jobKeyPrefix + id, Kind: model.KindBackground, Activity: activity, Conversation: node.Conversation{SessionID: session}}
}

func sessionRun(key, session string, activity model.Activity) node.Run {
	return node.Run{Key: key, Kind: model.KindInteractive, Activity: activity, Conversation: node.Conversation{SessionID: session}}
}

func TestReadWork(t *testing.T) {
	running, idle := model.ActivityRunning, model.ActivityNeedsYou
	twoShells := workAnswer{counts: model.WorkCounts{Shells: 2}}
	tests := []struct {
		name    string
		runs    []node.Run
		answers map[string]workAnswer
		asked   []string
		work    map[string]model.WorkCounts // by run key
		started map[string]string           // job run key -> StartedBy
	}{
		{
			name:    "only the runs that run are read",
			runs:    []node.Run{sessionRun("pid:1:1", "sA", running), sessionRun("pid:2:2", "sB", idle)},
			answers: map[string]workAnswer{"sA": twoShells, "sB": twoShells},
			asked:   []string{"sA"},
			work:    map[string]model.WorkCounts{"pid:1:1": {Shells: 2}},
		},
		{
			name: "a job listed has every run read, and sits under the one that started it",
			runs: []node.Run{
				sessionRun("pid:1:1", "sA", running), sessionRun("pid:2:2", "sB", idle), bgJobRun("7c0ffee1", "sJ", running),
			},
			answers: map[string]workAnswer{"sB": {jobs: []string{"0a1b2c3d", "7c0ffee1"}}},
			asked:   []string{"sA", "sB", "sJ"},
			work:    map[string]model.WorkCounts{"pid:2:2": {Jobs: 1}},
			started: map[string]string{"bg:7c0ffee1": "pid:2:2"},
		},
		{
			name:    "a job that waits on you isn't counted running",
			runs:    []node.Run{sessionRun("pid:1:1", "sA", running), bgJobRun("7c0ffee1", "sJ", idle)},
			answers: map[string]workAnswer{"sA": {counts: model.WorkCounts{Subagents: 1}, jobs: []string{"7c0ffee1"}}},
			asked:   []string{"sA", "sJ"},
			work:    map[string]model.WorkCounts{"pid:1:1": {Subagents: 1}},
			started: map[string]string{"bg:7c0ffee1": "pid:1:1"},
		},
		{
			name: "a job a session parked is that session's agent, never another's job",
			runs: func() []node.Run {
				j := bgJobRun("7c0ffee1", "sJ", running)
				j.Pane = node.Pane{Key: "pid:3:3", SessionID: "sP"}
				return []node.Run{sessionRun("pid:1:1", "sA", running), j}
			}(),
			answers: map[string]workAnswer{"sA": {jobs: []string{"7c0ffee1"}}},
			asked:   []string{"sA", "sJ"},
			work:    map[string]model.WorkCounts{},
		},
		{
			name:    "a job never starts itself",
			runs:    []node.Run{bgJobRun("7c0ffee1", "sJ", running)},
			answers: map[string]workAnswer{"sJ": {jobs: []string{"7c0ffee1"}}},
			asked:   []string{"sJ"},
			work:    map[string]model.WorkCounts{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &fakeWork{running: tt.answers}
			n := newNode(&fakeObserver{transcripts: w}, Options{})
			runs := append([]node.Run(nil), tt.runs...)
			n.watches[0].readWork(runs)
			if got := w.askedFor(); !reflect.DeepEqual(got, tt.asked) {
				t.Errorf("read %v, want %v", got, tt.asked)
			}
			if !reflect.DeepEqual(w.keep, []int{len(tt.asked)}) {
				t.Errorf("asked to keep %v, want [%d]", w.keep, len(tt.asked))
			}
			for _, r := range runs {
				if r.Work != tt.work[r.Key] {
					t.Errorf("%s: work %+v, want %+v", r.Key, r.Work, tt.work[r.Key])
				}
				if r.StartedBy != tt.started[r.Key] {
					t.Errorf("%s: started by %q, want %q", r.Key, r.StartedBy, tt.started[r.Key])
				}
			}
		})
	}
}

// Background work words replace the bare label, both for a session kept
// alive by background work and for one Claude records as running only a
// shell command (unheard by hooks, so a turn done). With no work read, the
// label stays.
func TestWordsForBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		w := &fakeWork{}
		n := startWith(t, reading(obs, w), Options{})
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 3))
		if r := only(t, n); r.Detail != detailBackground {
			t.Fatalf("with nothing read: %q", r.Detail)
		}
		w.set("s1", workAnswer{counts: model.WorkCounts{Subagents: 2, Workflows: 1}})
		poll(t, n)
		if r := only(t, n); r.Detail != "2 subagents · 1 workflow" || !r.Background || r.Work.Subagents != 2 {
			t.Fatalf("after a poll read the work: %+v", r)
		}

		shell := busyRun(time.Now())
		shell.Key, shell.PID, shell.Background = "pid:7:7", 7, true
		shell.Conversation.SessionID = "s7"
		w.set("s7", workAnswer{counts: model.WorkCounts{Shells: 1}})
		obs.setRuns(shell)
		poll(t, n)
		if r := only(t, n); r.Detail != "turn done · 1 shell running" {
			t.Fatalf("a session running for a shell alone: %q", r.Detail)
		}
	})
}

// A turn ending with a shell still running: after the Stop, Claude
// records the session as shell and the card shows the work. A minute
// later the idle prompt marks the turn done, and the card says what still
// runs. Once the command ends and Claude records idle, it says only turn
// done.
func TestATurnDoneWithAShellRunningSaysSo(t *testing.T) {
	tests := []struct {
		name    string
		running model.WorkCounts
		before  string // while the command runs
		want    string // after the idle prompt
	}{
		{"a shell", model.WorkCounts{Shells: 1}, "1 shell", "turn done · 1 shell running"},
		{"shells and a monitor", model.WorkCounts{Shells: 2, Monitors: 1}, "2 shells · 1 monitor", "turn done · 2 shells · 1 monitor running"},
		{"nothing of it read", model.WorkCounts{}, "busy", "turn done · a shell running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
				w := &fakeWork{}
				w.set("s1", workAnswer{counts: tt.running})
				n := startWith(t, reading(obs, w), Options{})
				n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0))
				time.Sleep(time.Minute)
				n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0)) // the Stop lists no shell
				obs.setRuns(shellRun(time.Now().Add(100 * time.Millisecond)))
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || r.Detail != tt.before {
					t.Fatalf("once Claude recorded the shell: %+v", r)
				}
				time.Sleep(time.Minute)
				n.Ingest(idlePrompt("e2", time.Now()))
				idle := time.Now()
				for range 30 { // a minute of polls of the same record
					if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Background ||
						r.Detail != tt.want || !r.ShellLeft {
						t.Fatalf("%s after the idle prompt: %+v", time.Since(idle), r)
					}
					poll(t, n)
				}
				obs.setRuns(idleRunAt(time.Now())) // the command ended
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Detail != "turn done" || r.ShellLeft {
					t.Errorf("once the command ended: %+v", r)
				}
			})
		})
	}
}

// A turn ending with nothing left running says only turn done: at its
// Stop, once Claude records idle, and after the idle prompt.
func TestATurnDoneWithNothingRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0))
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0))
		turnDone := func(when string) {
			t.Helper()
			if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Detail != "turn done" || r.ShellLeft {
				t.Fatalf("%s: %+v", when, r)
			}
		}
		turnDone("at its Stop")
		obs.setRuns(idleRunAt(time.Now().Add(100 * time.Millisecond)))
		poll(t, n)
		turnDone("once Claude recorded it idle")
		time.Sleep(time.Minute)
		n.Ingest(idlePrompt("e2", time.Now()))
		turnDone("at the idle prompt")
		poll(t, n)
		turnDone("after the idle prompt")
	})
}

// While a shell runs on, a later approval or error shows as usual,
// without the shell suffix. Before any hook, Claude's record alone makes
// it a turn done with the shell running.
func TestOtherNeedsWhileAShellRuns(t *testing.T) {
	request := func(at time.Time) model.HookEvent {
		e := hookEvent("e1", claude.HookPermissionRequest, at)
		e.Tool, e.Wants = "Bash", "git push"
		return e
	}
	prompt := func(at time.Time) model.HookEvent {
		e := hookEvent("e1", claude.HookNotification, at)
		e.Kind = "permission_prompt"
		return e
	}
	failure := func(at time.Time) model.HookEvent {
		e := hookEvent("e1", claude.HookStopFailure, at)
		e.Kind = "rate_limit"
		return e
	}
	tests := []struct {
		name    string
		event   func(time.Time) model.HookEvent
		because model.Because
		detail  string
	}{
		{"a permission request", request, model.BecauseApproval, "approve Bash: git push"},
		{"a permission prompt", prompt, model.BecauseApproval, "permission prompt"},
		{"a turn's error", failure, model.BecauseError, "error: rate limited"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := &fakeObserver{runs: []node.Run{shellRun(time.Now())}}
				w := &fakeWork{}
				w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
				n := startWith(t, reading(obs, w), Options{})
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done · 1 shell running" {
					t.Fatalf("nothing heard, the command running: %+v", r)
				}
				time.Sleep(time.Minute)
				n.Ingest(tt.event(time.Now()))
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != tt.because || r.Detail != tt.detail {
					t.Errorf("%+v", r)
				}
			})
		})
	}
}

// idlePrompt is Claude's idle_prompt notification at at, sent once a
// session has waited at its prompt a while.
func idlePrompt(id string, at time.Time) model.HookEvent {
	e := hookEvent(id, claude.HookNotification, at)
	e.Kind = "idle_prompt"
	return e
}

// preCompact is an automatic PreCompact at at.
func preCompact(id string, at time.Time) model.HookEvent {
	e := hookEvent(id, claude.HookPreCompact, at)
	e.Kind = "auto"
	return e
}

// compactEnd is the SessionStart that ends a compaction, at at. Claude
// 2.1.301 sends it a moment before it rewrites its session record.
func compactEnd(id string, at time.Time) model.HookEvent {
	e := hookEvent(id, claude.HookSessionStart, at)
	e.Kind = "compact"
	return e
}

// shellLeft puts n's one run into turn done with a shell running (Stop,
// shell record, idle prompt) and returns when the idle prompt came.
func shellLeft(t *testing.T, n *Node, obs *fakeObserver) time.Time {
	t.Helper()
	n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, time.Now()))
	time.Sleep(time.Minute)
	n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0))
	obs.setRuns(shellRun(time.Now().Add(100 * time.Millisecond)))
	poll(t, n)
	time.Sleep(time.Minute)
	idle := time.Now()
	n.Ingest(idlePrompt("e2", idle))
	poll(t, n)
	if r := only(t, n); r.Activity != model.ActivityNeedsYou || !r.ShellLeft {
		t.Fatalf("after the idle prompt: %+v", r)
	}
	return idle
}

// An automatic compaction an hour into a turn done with a shell running:
// the card shows compacting while the record says busy. No turn ran, so
// no Stop or idle prompt follows; once the record says shell again the run
// is back to turn done with the shell running, dated by that record, then
// plain turn done once the command ends.
func TestACompactionWhileIdleWithAShellRunning(t *testing.T) {
	tests := []struct {
		name    string
		running model.WorkCounts
		want    string
	}{
		{"a shell", model.WorkCounts{Shells: 1}, "turn done · 1 shell running"},
		{"nothing of it read", model.WorkCounts{}, "turn done · a shell running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
				w := &fakeWork{}
				w.set("s1", workAnswer{counts: tt.running})
				n := startWith(t, reading(obs, w), Options{})
				shellLeft(t, n, obs)
				time.Sleep(time.Hour)

				began := time.Now()
				n.Ingest(preCompact("e3", began))
				compacting := func(when string) {
					t.Helper()
					if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "compacting" || r.Background || r.ShellLeft || !r.ChangedAt.Equal(began) {
						t.Fatalf("%s: %+v", when, r)
					}
				}
				compacting("at its PreCompact")
				poll(t, n)
				compacting("at a poll before Claude's record")
				obs.setRuns(busyRun(began.Add(50 * time.Millisecond)))
				poll(t, n)
				compacting("once Claude recorded it busy")
				time.Sleep(37 * time.Second)
				n.Ingest(compactEnd("e4", time.Now()))
				poll(t, n)
				compacting("at its SessionStart, before Claude's record")

				ended := time.Now().Add(500 * time.Millisecond)
				obs.setRuns(shellRun(ended))
				for i := range 30 { // a minute of polls of the same record
					poll(t, n)
					if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Background ||
						r.Detail != tt.want || !r.ShellLeft || r.By != node.ByHook || !r.ChangedAt.Equal(ended) {
						t.Fatalf("poll %d after Claude's record of the shell: %+v", i, r)
					}
				}
				obs.setRuns(idleRunAt(time.Now())) // the command ended
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Detail != "turn done" || r.ShellLeft {
					t.Errorf("once the command ended: %+v", r)
				}
			})
		})
	}
}

// A turn after a compaction with a shell running runs from its prompt,
// though the shell record is older; once Claude records it busy, it stays
// dated by the prompt, not by the compaction's start.
func TestATurnAfterACompactionWhileIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		w := &fakeWork{}
		w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
		n := startWith(t, reading(obs, w), Options{})
		shellLeft(t, n, obs)
		time.Sleep(time.Hour)
		began := time.Now()
		n.Ingest(preCompact("e3", began))
		obs.setRuns(busyRun(began.Add(50 * time.Millisecond)))
		poll(t, n)
		time.Sleep(37 * time.Second)
		n.Ingest(compactEnd("e4", time.Now()))
		obs.setRuns(shellRun(time.Now().Add(500 * time.Millisecond)))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || !r.ShellLeft {
			t.Fatalf("after the compaction: %+v", r)
		}

		time.Sleep(10 * time.Minute)
		prompt := time.Now()
		n.Ingest(hookEvent("e5", claude.HookUserPromptSubmit, prompt))
		for _, when := range []string{"at its prompt", "at a poll before Claude's record"} {
			if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" || r.Background || r.ShellLeft || !r.ChangedAt.Equal(prompt) {
				t.Fatalf("%s: %+v", when, r)
			}
			poll(t, n)
		}
		obs.setRuns(busyRun(prompt.Add(time.Second)))
		poll(t, n)
		time.Sleep(time.Minute)
		n.Ingest(hookEvent("e6", claude.HookPostToolUse, time.Now()))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" || r.ShellLeft || !r.ChangedAt.Equal(prompt) {
			t.Errorf("once Claude recorded the turn: %+v", r)
		}
	})
}

// A compaction inside a turn doesn't end it: the turn runs until its Stop
// and a shell it leaves runs the card until the idle prompt. If the node
// missed the turn's prompt (daemon started mid-turn), the turn's next tool
// overrides the compaction.
func TestACompactionInsideATurn(t *testing.T) {
	for _, heardPrompt := range []bool{true, false} {
		t.Run(fmt.Sprintf("heard its prompt %v", heardPrompt), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
				w := &fakeWork{}
				w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
				n := startWith(t, reading(obs, w), Options{})
				if heardPrompt {
					n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0))
				}
				time.Sleep(time.Minute)
				n.Ingest(preCompact("e1", time.Now()))
				poll(t, n)
				time.Sleep(40 * time.Second)
				n.Ingest(compactEnd("e2", time.Now()))
				poll(t, n)
				n.Ingest(hookEvent("e3", claude.HookPostToolUse, time.Now()))
				for range 5 {
					if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" || r.Background || r.ShellLeft || !r.ChangedAt.Equal(t0) {
						t.Fatalf("its turn going on: %+v", r)
					}
					poll(t, n)
				}
				time.Sleep(time.Minute)
				n.Ingest(withBackground(hookEvent("e4", claude.HookStop, time.Now()), 0))
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done" || r.ShellLeft {
					t.Fatalf("at its Stop: %+v", r)
				}
				obs.setRuns(shellRun(time.Now().Add(100 * time.Millisecond)))
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || r.Detail != "1 shell" {
					t.Fatalf("once Claude recorded the shell: %+v", r)
				}
				time.Sleep(time.Minute)
				n.Ingest(idlePrompt("e5", time.Now()))
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done · 1 shell running" {
					t.Errorf("at the idle prompt: %+v", r)
				}
			})
		})
	}
}

// A compaction while idle with nothing running ends in plain turn done,
// dated by Claude's new record, and later polls ask for no recheck.
func TestACompactionWithNothingRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startWith(t, reading(obs, &fakeWork{}), Options{})
		n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, time.Now()))
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0))
		obs.setRuns(idleRunAt(time.Now().Add(100 * time.Millisecond)))
		poll(t, n)
		time.Sleep(time.Hour)
		began := time.Now()
		n.Ingest(preCompact("e2", began))
		obs.setRuns(busyRun(began.Add(50 * time.Millisecond)))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "compacting" {
			t.Fatalf("compacting: %+v", r)
		}
		time.Sleep(37 * time.Second)
		n.Ingest(compactEnd("e3", time.Now()))
		ended := time.Now().Add(500 * time.Millisecond)
		obs.setRuns(idleRunAt(ended))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Detail != "turn done" || r.ShellLeft || !r.ChangedAt.Equal(ended) {
			t.Errorf("once it ended: %+v", r)
		}
		before := len(obs.rechecked())
		for range 3 {
			poll(t, n)
		}
		if got := len(obs.rechecked()) - before; got != 0 {
			t.Errorf("3 polls after it ended asked for %d rechecks, want none", got)
		}
	})
}

// Claude records a session anew as the shell its last turn left running ends,
// minutes after that turn: the turn ended when the hook said so.
func TestAShellsEndKeepsTheTurnsEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		w := &fakeWork{}
		w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
		n := startWith(t, reading(obs, w), Options{})
		n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, time.Now()))
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0))
		obs.setRuns(shellRun(time.Now().Add(100 * time.Millisecond)))
		poll(t, n)
		time.Sleep(time.Minute)
		told := time.Now()
		n.Ingest(idlePrompt("e2", told))
		want := func(when, detail string) {
			t.Helper()
			if r := only(t, n); r.Because != model.BecauseTurnDone || r.Detail != detail || !r.ChangedAt.Equal(told) {
				t.Errorf("%s: %s, %q since %s; want %q since %s", when, r.Because, r.Detail, r.ChangedAt, detail, told)
			}
		}
		want("at the idle prompt", "turn done · 1 shell running")
		time.Sleep(10 * time.Minute)
		w.set("s1", workAnswer{})
		obs.setRuns(idleRunAt(time.Now()))
		poll(t, n)
		want("once the shell ended", "turn done")
	})
}

// Hook state is in memory only. A daemon started after the idle prompt
// relies on the shell record alone, and a compaction it then sees keeps
// turn done with the shell running. One started mid-compaction sees only
// the SessionStart, and the shell record yields the same, dated by it.
func TestACompactionAcrossADaemonRestart(t *testing.T) {
	t.Run("started before the compaction", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			obs := &fakeObserver{runs: []node.Run{shellRun(time.Now())}} // the record since the turn ended
			w := &fakeWork{}
			w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
			n := startWith(t, reading(obs, w), Options{})
			if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done · 1 shell running" {
				t.Fatalf("at the daemon's start: %+v", r)
			}
			time.Sleep(time.Hour)
			began := time.Now()
			n.Ingest(preCompact("e1", began))
			obs.setRuns(busyRun(began.Add(50 * time.Millisecond)))
			poll(t, n)
			if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "compacting" {
				t.Fatalf("compacting: %+v", r)
			}
			time.Sleep(37 * time.Second)
			n.Ingest(compactEnd("e2", time.Now()))
			obs.setRuns(shellRun(time.Now().Add(500 * time.Millisecond)))
			poll(t, n)
			if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done · 1 shell running" {
				t.Errorf("after the compaction: %+v", r)
			}
		})
	})
	t.Run("started during the compaction", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}} // the record during compaction
			w := &fakeWork{}
			w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
			n := startWith(t, reading(obs, w), Options{})
			if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" {
				t.Fatalf("at the daemon's start: %+v", r)
			}
			time.Sleep(30 * time.Second)
			n.Ingest(compactEnd("e1", time.Now()))
			ended := time.Now().Add(500 * time.Millisecond)
			obs.setRuns(shellRun(ended))
			poll(t, n)
			if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Background ||
				r.Detail != "turn done · 1 shell running" || !r.ShellLeft || r.By == node.ByHook || !r.ChangedAt.Equal(ended) {
				t.Errorf("after the compaction: %+v", r)
			}
		})
	})
}

// A daemon started while a session waits with a shell running hears no
// hooks, so the shell record alone makes it turn done with the shell
// running, dated by the record, with or without attn's hooks installed. A
// hook that says nothing of the session's activity (a background agent's
// end) leaves it so; a real hook resumes the usual rules.
func TestATurnDoneWithAShellRunningAcrossADaemonRestart(t *testing.T) {
	tests := []struct {
		name    string
		running model.WorkCounts
		hooks   bool
		want    string
	}{
		{"a shell, hooks installed", model.WorkCounts{Shells: 1}, true, "turn done · 1 shell running"},
		{"nothing of it read", model.WorkCounts{}, true, "turn done · a shell running"},
		{"no hooks", model.WorkCounts{Shells: 1}, false, "turn done · 1 shell running"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				recorded := time.Now().Add(-2 * time.Hour) // when the turn ended
				obs := &fakeObserver{runs: []node.Run{shellRun(recorded)}}
				w := &fakeWork{}
				w.set("s1", workAnswer{counts: tt.running})
				if tt.hooks {
					withHooks(t, obs)
				}
				n := startWith(t, reading(obs, w), Options{})
				turnDone := func(when string) {
					t.Helper()
					if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Background ||
						r.Detail != tt.want || !r.ShellLeft || r.By == node.ByHook || !r.ChangedAt.Equal(recorded) {
						t.Fatalf("%s: %+v", when, r)
					}
				}
				turnDone("at the daemon's start")
				for range 30 { // a minute of polls of the same record
					poll(t, n)
				}
				turnDone("a minute on")
				if !tt.hooks {
					obs.setRuns(idleRunAt(time.Now())) // the command ended
					poll(t, n)
					if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done" || r.ShellLeft {
						t.Errorf("once the command ended: %+v", r)
					}
					return
				}
				n.Ingest(subagentStop("e1", time.Now())) // says nothing of the session's activity
				turnDone("after a background agent's end")

				prompt := time.Now()
				n.Ingest(hookEvent("e2", claude.HookUserPromptSubmit, prompt))
				if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" || r.Background || r.ShellLeft || !r.ChangedAt.Equal(prompt) {
					t.Fatalf("at its prompt: %+v", r)
				}
				time.Sleep(time.Minute)
				n.Ingest(withBackground(hookEvent("e3", claude.HookStop, time.Now()), 0))
				obs.setRuns(shellRun(time.Now().Add(100 * time.Millisecond)))
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || r.ShellLeft {
					t.Fatalf("its turn's end, the command running, before the idle prompt: %+v", r)
				}
				obs.setRuns(idleRunAt(time.Now())) // the command ended
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done" || r.ShellLeft {
					t.Errorf("once the command ended: %+v", r)
				}
			})
		})
	}
}

// Where the record shows a subagent at work after a turn (Rules.RecordsWork), the
// run is at work until it is over, whether or not a hook has been heard: without
// the rule, as with Claude's record, only a shell is left and the turn is done.
func TestWorkOnlyTheRecordShows(t *testing.T) {
	for _, tt := range []struct {
		name     string
		rule     bool
		activity model.Activity
		detail   string
	}{
		{"its record shows its work", true, model.ActivityRunning, "1 subagent"},
		{"its record shows a shell alone", false, model.ActivityNeedsYou, "turn done · 1 subagent running"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				left := aloneRun(aloneAgent, 101)
				left.Background, left.Work, left.ChangedAt = true, model.WorkCounts{Subagents: 1}, time.Now().Add(-time.Hour)
				h := &alone{runs: []node.Run{left}, work: tt.rule}
				n := startBeside(t, &fakeObserver{}, h, Options{})
				is := func(when string) {
					t.Helper()
					if r := runOf(t, n.Snapshot(), aloneAgent); r.Activity != tt.activity || r.Detail != tt.detail || r.Background != tt.rule || r.ShellLeft == tt.rule || !r.ChangedAt.Equal(left.ChangedAt) {
						t.Errorf("%s: %+v", when, r)
					}
				}
				is("with nothing heard")
				n.Ingest(aloneEvent("e1", "other", "", aloneAgent)) // says nothing of its activity
				is("with a hook heard")

				done := left
				done.Activity, done.Because, done.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
				done.Background, done.Work, done.ChangedAt = false, model.WorkCounts{}, time.Now()
				h.set(done)
				poll(t, n)
				if r := runOf(t, n.Snapshot(), aloneAgent); r.Activity != model.ActivityNeedsYou || r.Detail != "turn done" || r.ShellLeft {
					t.Errorf("once its subagent is done: %+v", r)
				}
			})
		})
	}
}

// A harness whose record shows its work (Rules.RecordsWork) says itself when only a
// command is left of a turn: the turn is done, a shell running.
func TestOnlyACommandLeftInTheRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		left := aloneRun(aloneAgent, 101)
		left.Activity, left.Because, left.Detail, left.ShellLeft = model.ActivityNeedsYou, model.BecauseTurnDone, "turn done", true
		n := startBeside(t, &fakeObserver{}, &alone{runs: []node.Run{left}, work: true}, Options{})
		for _, when := range []string{"with nothing heard", "with a hook heard"} {
			if r := runOf(t, n.Snapshot(), aloneAgent); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Detail != "turn done · a shell running" || !r.ShellLeft || r.Background {
				t.Errorf("%s: %+v", when, r)
			}
			n.Ingest(aloneEvent("e1", "other", "", aloneAgent)) // says nothing of its activity
		}
	})
}

// After a restart a busy record is still a running turn; only a shell
// record reads as turn done.
func TestABusyRecordAcrossADaemonRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		w := &fakeWork{}
		w.set("s1", workAnswer{counts: model.WorkCounts{Shells: 1}})
		n := startWith(t, withHooks(t, reading(obs, w)), Options{})
		for range 3 {
			if r := only(t, n); r.Activity != model.ActivityRunning || r.Detail != "busy" || r.ShellLeft {
				t.Fatalf("%+v", r)
			}
			poll(t, n)
		}
	})
}

// While an idle-time compaction is the last hook, every poll asks the next
// to reread Claude's record: SessionStart arrives just before the new
// record, so without a reread the post-compaction state would be missed.
// A turn's prompt stops the rereads.
func TestACompactionsEndIsReadAfresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startWith(t, reading(obs, &fakeWork{}), Options{})
		shellLeft(t, n, obs)
		time.Sleep(time.Hour)
		n.Ingest(preCompact("e3", time.Now()))
		obs.setRuns(busyRun(time.Now().Add(50 * time.Millisecond)))
		poll(t, n)
		rechecks := func() int { return len(obs.rechecked()) }
		before := rechecks()
		for range 3 {
			poll(t, n)
		}
		if got := rechecks() - before; got != 3 {
			t.Errorf("3 polls with no hook since the PreCompact asked for %d rechecks, want 3", got)
		}
		n.Ingest(hookEvent("e4", claude.HookUserPromptSubmit, time.Now()))
		poll(t, n)
		before = rechecks()
		for range 3 {
			poll(t, n)
		}
		if got := rechecks() - before; got != 0 {
			t.Errorf("3 polls in a turn asked for %d rechecks, want none", got)
		}
	})
}

// A Stop that leaves background work, or a background agent's end, makes
// the node poll soon; a Stop that leaves none doesn't.
func TestBackgroundHooksPollSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startWith(t, reading(obs, &fakeWork{}), Options{})
		for i, e := range []model.HookEvent{
			withBackground(hookEvent("e1", claude.HookStop, time.Now()), 0),
			withBackground(hookEvent("e2", claude.HookStop, time.Now()), 2),
			subagentStop("e3", time.Now()),
		} {
			time.Sleep(freshFor)
			before := obs.callCount()
			n.Ingest(e)
			synctest.Wait()
			if polled := obs.callCount() > before; polled != (i > 0) {
				t.Errorf("%s (%d): polled %v", e.Event, i, polled)
			}
		}
	})
}

// Work is read from when the run's process started, excluding work an
// earlier process of the same session began.
func TestReadWorkSinceTheProcessBegan(t *testing.T) {
	w := &fakeWork{}
	n := newNode(&fakeObserver{transcripts: w}, Options{})
	r := sessionRun("pid:1:1", "sA", model.ActivityRunning)
	r.StartedAt = time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)
	n.watches[0].readWork([]node.Run{r})
	if len(w.since) != 1 || !w.since[0].Equal(r.StartedAt) {
		t.Errorf("read since %v, want %v", w.since, r.StartedAt)
	}
}
