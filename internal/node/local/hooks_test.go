package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/hookfile"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// The run the test hooks come from: an interactive session keyed by its
// process, with a shell between it and its hooks.
const (
	runKey   = "pid:4242:1000000"
	shellKey = "pid:5151:2000000"
)

func busyRun(changedAt time.Time) node.Run {
	return node.Run{
		Key: runKey, PID: 4242, StartedAt: time.UnixMicro(1000000), Kind: model.KindInteractive,
		Conversation: node.Conversation{SessionID: "s1", Title: "a title"},
		Activity:     model.ActivityRunning, Detail: "busy", ChangedAt: changedAt,
	}
}

func idleRunAt(changedAt time.Time) node.Run {
	r := busyRun(changedAt)
	r.Activity, r.Because, r.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
	return r
}

// waitingRun is the run as Claude records it while a dialog is up.
func waitingRun(changedAt time.Time, because model.Because, words string) node.Run {
	r := busyRun(changedAt)
	r.Activity, r.Because, r.Detail = model.ActivityNeedsYou, because, words
	return r
}

// setRuns replaces the runs the observer shows.
func (f *fakeObserver) setRuns(runs ...node.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs = append([]node.Run{}, runs...)
}

func (f *fakeObserver) rechecked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.rechecks...)
}

// hookEvent is event from the run, via its shell, at at.
func hookEvent(id, event string, at time.Time) model.HookEvent {
	return model.HookEvent{V: 1, ID: id, At: at, Event: event, SessionID: "s1", Ancestry: []string{shellKey, runKey}}
}

// installedSettings writes a Claude settings file with attn's hooks.
func installedSettings(t *testing.T) string {
	t.Helper()
	hooks := make([]hookfile.Hook, 0, len(claude.Hooks))
	for _, h := range claude.Hooks {
		hooks = append(hooks, hookfile.Hook{Event: h.Event, Command: claude.HookCommand(h.Event), Async: h.Async, Timeout: h.Timeout})
	}
	b, err := hookfile.AddHooks(nil, hooks)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func withHooks(t *testing.T, obs *fakeObserver) *fakeObserver {
	t.Helper()
	obs.settings = installedSettings(t)
	return obs
}

func reading(obs *fakeObserver, w harness.Transcripts) *fakeObserver {
	obs.transcripts = w
	return obs
}

func startWith(t *testing.T, obs *fakeObserver, opts Options) *Node {
	t.Helper()
	opts.Host = "test-mac"
	if opts.Log == nil {
		opts.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	n := newNode(obs, opts)
	if opts.Served != nil {
		n.SetTakes(n.Info().HarnessIDs())
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := n.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
	return n
}

// poll makes the node observe now and waits for it.
func poll(t *testing.T, n *Node) {
	t.Helper()
	time.Sleep(freshFor)
	if err := n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

func only(t *testing.T, n *Node) node.Run {
	t.Helper()
	s := n.Snapshot()
	if len(s.Runs) != 1 {
		t.Fatalf("%d runs, want 1", len(s.Runs))
	}
	return s.Runs[0]
}

// A Stop shows at once and holds while the poll still shows the turn
// running from before it: Claude writes its record only after hooks run.
func TestHookStandsUntilThePollIsNewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		time.Sleep(10 * time.Second)
		stop := t0.Add(10 * time.Second)
		n.Ingest(hookEvent("e1", claude.HookStop, stop))
		r := only(t, n)
		if r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || !r.ChangedAt.Equal(stop) || r.By != node.ByHook || !r.HeardAt.Equal(stop) {
			t.Fatalf("after Stop: %+v", r)
		}
		if got := obs.rechecked(); len(got) != 1 || got[0] != runKey {
			t.Errorf("rechecks %v, want the run's", got)
		}

		poll(t, n) // still busy since t0, before the hook
		if r := only(t, n); r.Activity != model.ActivityNeedsYou {
			t.Errorf("a poll older than the hook won: %+v", r)
		}

		obs.setRuns(busyRun(stop.Add(time.Second))) // a turn began after the Stop
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.By == node.ByHook || !r.ChangedAt.Equal(stop.Add(time.Second)) {
			t.Errorf("a newer poll lost: %+v", r)
		}
	})
}

// An approval answered within one poll interval: the poll shows busy
// again, with a record dated after the request.
func TestAnsweredApprovalShowsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		req := hookEvent("e1", claude.HookPermissionRequest, t0.Add(time.Second))
		req.Tool, req.Wants = "Bash", "git push"
		n.Ingest(req)
		r := only(t, n)
		want := model.Pending{ID: "r-e1", Kind: model.PendingApproval, Tool: "Bash", Wants: "git push", Since: req.At}
		if r.Because != model.BecauseApproval || r.Detail != "approve Bash: git push" || r.Pending != want {
			t.Fatalf("after the request: %+v", r)
		}
		obs.setRuns(busyRun(t0.Add(1500 * time.Millisecond)))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Pending != (model.Pending{}) {
			t.Errorf("after the answer: %+v", r)
		}
	})
}

// An undated poll wins once it begins hookLead after the hook.
func TestUndatedPollWinsAfterTheLead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Time{})}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e1", claude.HookStop, t0))
		poll(t, n) // freshFor (2s) after the hook
		if r := only(t, n); r.Activity != model.ActivityNeedsYou {
			t.Errorf("within the lead: %+v", r)
		}
		poll(t, n) // 4s after
		if r := only(t, n); r.Activity != model.ActivityRunning {
			t.Errorf("past the lead: %+v", r)
		}
	})
}

// When the poll agrees, the hook's detail and time stand, and an event that
// adds nothing (a permission prompt after its request) changes nothing.
func TestAgreeingPollKeepsTheHooksWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{waitingRun(t0.Add(2*time.Second), model.BecauseApproval, "permission prompt")}}
		n := startWith(t, obs, Options{})
		req := hookEvent("e1", claude.HookPermissionRequest, t0.Add(time.Second))
		req.Tool, req.Wants = "Edit", "/src/main.go"
		n.Ingest(req)
		prompt := hookEvent("e2", claude.HookNotification, t0.Add(7*time.Second))
		prompt.Kind = "permission_prompt"
		n.Ingest(prompt)
		r := only(t, n)
		if r.Detail != "approve Edit: /src/main.go" || r.Pending.Tool != "Edit" || !r.ChangedAt.Equal(req.At) || !r.HeardAt.Equal(prompt.At) {
			t.Errorf("agreeing: %+v", r)
		}
	})
}

// Claude sends a permission_prompt Notification 6 s after any dialog
// opens, AskUserQuestion's included. The dialog keeps the reason known
// from Claude's record or its PermissionRequest; a follow-up arriving
// before the poll shows the dialog stands only until it does.
func TestFollowUpsKeepTheDialogsReason(t *testing.T) {
	type shown struct {
		because model.Because
		detail  string
		pending model.PendingKind
	}
	question := shown{model.BecauseQuestion, "input needed", ""}
	tests := map[string]struct {
		// dialog is Claude's record once the dialog opened.
		dialog func(opened time.Time) node.Run
		// lagging, if set, is what the poll shows before it sees the dialog.
		lagging func(opened time.Time) node.Run
		request *model.HookEvent
		// first is the card after the follow-up; then, after the poll sees
		// the dialog.
		first, then shown
	}{
		"a question Claude's record showed first": {
			dialog: func(at time.Time) node.Run { return waitingRun(at, model.BecauseQuestion, "input needed") },
			first:  question, then: question,
		},
		"a question its PermissionRequest named": {
			dialog:  func(at time.Time) node.Run { return waitingRun(at, model.BecauseQuestion, "input needed") },
			request: &model.HookEvent{Tool: "AskUserQuestion", Wants: "Which database?"},
			first:   shown{model.BecauseQuestion, "question: Which database?", model.PendingQuestion},
			then:    shown{model.BecauseQuestion, "question: Which database?", model.PendingQuestion},
		},
		"a goal proposal": {
			dialog: func(at time.Time) node.Run { return waitingRun(at, model.BecauseDialog, "goal proposal") },
			first:  shown{model.BecauseDialog, "goal proposal", ""},
			then:   shown{model.BecauseDialog, "goal proposal", ""},
		},
		"a question the poll hadn't seen yet": {
			dialog:  func(at time.Time) node.Run { return waitingRun(at, model.BecauseQuestion, "input needed") },
			lagging: func(at time.Time) node.Run { return busyRun(at.Add(-time.Minute)) },
			first:   shown{model.BecauseApproval, "permission prompt", ""},
			then:    question,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				opened := time.Now() // 12:05:48 in a real session
				first := tt.dialog(opened)
				if tt.lagging != nil {
					first = tt.lagging(opened)
				}
				obs := &fakeObserver{runs: []node.Run{first}}
				n := startWith(t, obs, Options{})
				if tt.request != nil {
					req := hookEvent("e1", claude.HookPermissionRequest, opened)
					req.Tool, req.Wants = tt.request.Tool, tt.request.Wants
					n.Ingest(req)
				}
				time.Sleep(6 * time.Second)
				prompt := hookEvent("e2", claude.HookNotification, time.Now()) // 12:05:54
				prompt.Kind = "permission_prompt"
				n.Ingest(prompt)
				if r := only(t, n); (shown{r.Because, r.Detail, r.Pending.Kind}) != tt.first {
					t.Fatalf("after the follow-up: %+v", r)
				}
				obs.setRuns(tt.dialog(opened))
				for range 3 {
					poll(t, n)
					if r := only(t, n); (shown{r.Because, r.Detail, r.Pending.Kind}) != tt.then {
						t.Fatalf("%s after the follow-up: %+v", time.Since(prompt.At), r)
					}
				}
			})
		})
	}
}

// An event older than what was heard (an async PostToolUse arriving
// after the Stop) doesn't roll the run back.
func TestOlderEventsDontWin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e2", claude.HookStop, t0.Add(2*time.Second)))
		n.Ingest(hookEvent("e1", claude.HookPostToolUse, t0.Add(time.Second)))
		if r := only(t, n); r.Activity != model.ActivityNeedsYou {
			t.Errorf("%+v", r)
		}
	})
}

// A hook whose Claude is above its grandparent (a print session run by
// one of the run's hooks) isn't the run's.
func TestOnlyTheNearestAncestorsCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		e.SessionID, e.Ancestry = "print-1", []string{"pid:7:7", "pid:8:8", runKey}
		n.Ingest(e)
		if r := only(t, n); r.Activity != model.ActivityRunning || !r.HeardAt.IsZero() {
			t.Errorf("%+v", r)
		}
	})
}

func TestExitsAreReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookSessionEnd, t0)
		e.Kind = "other"
		n.Ingest(e)
		exits := n.Snapshot().Exits
		if exits[runKey] != model.ExitClosed {
			t.Errorf("exits %v", exits)
		}
		obs.setRuns() // the process is gone
		poll(t, n)
		if exits := n.Snapshot().Exits; exits[runKey] != model.ExitClosed {
			t.Errorf("after it ended: %v", exits)
		}
	})
}

// /clear starts a conversation the poll may not show yet.
func TestNewConversationFromTheHook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, obs, Options{})
		e := hookEvent("e1", claude.HookSessionStart, t0.Add(time.Second))
		e.Kind, e.SessionID = "clear", "s2"
		n.Ingest(e)
		if c := only(t, n).Conversation; c != (node.Conversation{SessionID: "s2"}) {
			t.Errorf("conversation %+v", c)
		}
		poll(t, n)
		poll(t, n) // past the lead, the poll wins again
		if c := only(t, n).Conversation; c.SessionID != "s1" {
			t.Errorf("conversation %+v", c)
		}
	})
}

// An unpolled session triggers a poll, at most once per freshFor.
func TestUnknownSessionPollsSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{}}
		n := startWith(t, obs, Options{})
		time.Sleep(freshFor)
		e := hookEvent("e1", claude.HookSessionStart, time.Now())
		e.Ancestry = []string{"pid:99:99"}
		n.Ingest(e)
		wantCalls(t, obs, 2, "after a new session's SessionStart")
		e.ID = "e2"
		n.Ingest(e)
		wantCalls(t, obs, 2, "after another at once")
		e.ID, e.Event = "e3", claude.HookStop
		time.Sleep(freshFor)
		n.Ingest(e)
		wantCalls(t, obs, 2, "after another event of an unknown process")
	})
}

// A session's exit polls at once, however fresh the last poll, so its run
// ends with it rather than at the next one due.
func TestAnExitPollsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		obs.setRuns() // Claude drops it from its list before its SessionEnd
		e := hookEvent("e1", claude.HookSessionEnd, t0)
		e.Kind = "prompt_input_exit"
		n.Ingest(e)
		wantCalls(t, obs, 2, "after a session's exit")
		if s := n.Snapshot(); len(s.Runs) != 0 || s.Exits[runKey] != model.ExitOnPurpose || !time.Now().Equal(t0) {
			t.Errorf("%s after the exit: runs %+v, exits %v", time.Since(t0), s.Runs, s.Exits)
		}
		n.Ingest(e)
		wantCalls(t, obs, 2, "after the same exit again")
	})
}

// An exit that comes while a poll runs, which may have begun with the
// session still listed, has another poll follow it.
func TestAnExitDuringAPollPollsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		gate := make(chan struct{})
		obs.mu.Lock()
		obs.gate = gate
		obs.mu.Unlock()
		time.Sleep(idleInterval)
		wantCalls(t, obs, 2, "as the next poll runs")
		obs.setRuns()
		e := hookEvent("e1", claude.HookSessionEnd, time.Now())
		e.Kind = "prompt_input_exit"
		n.Ingest(e)
		wantCalls(t, obs, 2, "with that poll still running")
		close(gate)
		wantCalls(t, obs, 3, "once it ended")
		if s := n.Snapshot(); len(s.Runs) != 0 {
			t.Errorf("after both polls: runs %+v", s.Runs)
		}
	})
}

// With attn's hooks installed, a turn that began with no hook means the
// hooks went quiet: the run shows unknown until one reports again.
func TestQuietHooksMakeTheRunUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		heard := t0.Add(time.Second)
		n.Ingest(hookEvent("e1", claude.HookStop, heard))
		time.Sleep(5 * time.Second)
		poll(t, n)                       // still idle
		obs.setRuns(busyRun(time.Now())) // no UserPromptSubmit came
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning {
			t.Fatalf("before the hook is due: %+v", r)
		}
		time.Sleep(hookDue + time.Second)
		s := n.Snapshot()
		r := s.Runs[0]
		if r.Activity != model.ActivityUnknown || r.Detail != "unknown: no hook events since "+heard.Local().Format(time.TimeOnly) || s.Health.Harness("claude").Hooks.Quiet != 1 {
			t.Fatalf("past due: %+v, hooks %+v", r, s.Health.Harness("claude").Hooks)
		}
		n.Ingest(hookEvent("e2", claude.HookPostToolUse, time.Now()))
		if r := only(t, n); r.Activity != model.ActivityRunning {
			t.Errorf("after a hook again: %+v", r)
		}
	})
}

// A turn its hook reported sets no expectation, nor does any turn while
// attn's hooks aren't installed.
func TestReportedTurnsAndNoHooksAreFine(t *testing.T) {
	for _, installed := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
			if installed {
				withHooks(t, obs)
			}
			n := startWith(t, obs, Options{})
			time.Sleep(5 * time.Second)
			if installed {
				n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, time.Now()))
			}
			obs.setRuns(busyRun(time.Now()))
			poll(t, n)
			time.Sleep(2 * hookDue)
			if s := n.Snapshot(); s.Runs[0].Activity != model.ActivityRunning || s.Health.Harness("claude").Hooks.Installed != installed {
				t.Errorf("installed %v: %+v, hooks %+v", installed, s.Runs[0], s.Health.Harness("claude").Hooks)
			}
		})
	}
}

// Spooled events are ingested at the next poll, once even if also
// delivered.
func TestSpooledEventsAreTakenOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		spool := hook.Spool{Path: filepath.Join(t.TempDir(), "spool", "hooks.jsonl")}
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{Spool: spool.Path})
		stop := hookEvent("e1", claude.HookStop, t0.Add(time.Second))
		for _, e := range []model.HookEvent{stop, hookEvent("e0", claude.HookPostToolUse, t0)} {
			if err := spool.Append(e); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(spool.Path+".draining", []byte("not json\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		n.Ingest(stop) // delivered too
		poll(t, n)
		s := n.Snapshot()
		h := s.Health.Harness("claude").Hooks
		if h.Events != 2 || h.FromSpool != 1 || h.Unreadable != 1 || !h.LastEventAt.Equal(stop.At) {
			t.Errorf("hooks %+v", h)
		}
		if s.Runs[0].Activity != model.ActivityNeedsYou {
			t.Errorf("run %+v", s.Runs[0])
		}
		if _, err := os.Stat(spool.Path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the spool is still there: %v", err)
		}
	})
}

// A stale node trusts no hook: the poll alone says which runs live.
func TestStaleNodeIgnoresHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		obs.fail(errors.New("boom"), errors.New("boom"), errors.New("boom"), errors.New("boom"))
		time.Sleep(50 * time.Second)
		synctest.Wait()
		n.Ingest(hookEvent("e1", claude.HookStop, time.Now()))
		if r := only(t, n); r.Activity != model.ActivityUnknown {
			t.Errorf("%+v", r)
		}
	})
}

// An event goes to its run, not to the shell between them (new for every
// event). An event with no known run waits for the poll that shows it; one
// that waits claimWithin with no run is lost and counted.
func TestEventsWaitForTheirRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{}}
		n := startWith(t, obs, Options{})
		heard := func() []string {
			n.mu.Lock()
			defer n.mu.Unlock()
			return slices.Sorted(maps.Keys(n.watches[0].heard))
		}
		n.Ingest(hookEvent("e1", claude.HookStop, t0))
		other := hookEvent("e2", claude.HookStop, t0)
		other.SessionID, other.Ancestry = "print-1", []string{"pid:7:7", "pid:8:8"}
		n.Ingest(other)
		if got := heard(); len(got) != 0 {
			t.Errorf("before the poll, heard by %v", got)
		}
		obs.setRuns(busyRun(t0.Add(-time.Minute)))
		poll(t, n)
		if got := heard(); !slices.Equal(got, []string{runKey}) {
			t.Errorf("after the poll that shows the run, heard by %v", got)
		}
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || !r.HeardAt.Equal(t0) {
			t.Errorf("the run after the poll: %+v", r)
		}
		time.Sleep(claimWithin)
		poll(t, n)
		if u := n.Snapshot().Health.Harness("claude").Hooks.Unmatched; u != (model.UnmatchedHooks{UnknownSession: 1}) {
			t.Errorf("unmatched %+v", u)
		}
	})
}

// A turn counts as reported if any hook came since the last poll, even if
// the last says it needs you: a prompt then a permission request (the
// allowed tool may run for minutes without a hook), or a prompt just
// before the last poll that Claude hadn't recorded yet.
func TestReportedTurnsArentQuiet(t *testing.T) {
	tests := map[string]func(t *testing.T, n *Node){
		"an approval before the poll": func(_ *testing.T, n *Node) {
			n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, time.Now()))
			req := hookEvent("e2", claude.HookPermissionRequest, time.Now().Add(time.Second))
			req.Tool, req.Wants = "Bash", "go test ./..."
			n.Ingest(req)
			time.Sleep(3 * time.Second)
		},
		"a prompt just before the last poll": func(t *testing.T, n *Node) {
			n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, time.Now()))
			poll(t, n) // still idle
		},
	}
	for name, turn := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := &fakeObserver{runs: []node.Run{idleRunAt(time.Now())}}
				n := startWith(t, withHooks(t, obs), Options{})
				time.Sleep(5 * time.Second)
				turn(t, n)
				obs.setRuns(busyRun(time.Now()))
				poll(t, n)
				time.Sleep(hookDue + 5*time.Second)
				if s := n.Snapshot(); s.Runs[0].Activity != model.ActivityRunning || s.Health.Harness("claude").Hooks.Quiet != 0 {
					t.Errorf("%+v, hooks %+v", s.Runs[0], s.Health.Harness("claude").Hooks)
				}
			})
		})
	}
}

// A tool's end doesn't end a wait on you: it may be a parallel call or a
// background agent's. The poll ends it once you answer. A background
// agent's tool doesn't wake a session whose turn ended either.
func TestToolsDontEndAWaitOnYou(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		req := hookEvent("e1", claude.HookPermissionRequest, t0.Add(time.Second))
		req.Tool, req.Wants = "Bash", "git push"
		n.Ingest(req)
		obs.setRuns(waitingRun(t0.Add(1500*time.Millisecond), model.BecauseApproval, "permission prompt"))
		poll(t, n)
		alongside := hookEvent("e2", claude.HookPostToolUse, time.Now())
		alongside.Tool = "Read"
		background := hookEvent("e3", claude.HookPostToolUseFailure, time.Now().Add(time.Second))
		background.Tool, background.Subagent = "Bash", true
		n.Ingest(alongside)
		n.Ingest(background)
		if r := only(t, n); r.Because != model.BecauseApproval || r.Pending.Wants != "git push" || !r.HeardAt.Equal(background.At) {
			t.Fatalf("after other tools ended: %+v", r)
		}

		time.Sleep(5 * time.Second)
		obs.setRuns(busyRun(time.Now())) // you approved
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Pending != (model.Pending{}) {
			t.Fatalf("after you approved: %+v", r)
		}

		n.Ingest(hookEvent("e4", claude.HookStop, time.Now()))
		background = hookEvent("e5", claude.HookPostToolUse, time.Now().Add(time.Second))
		background.Subagent = true
		n.Ingest(background)
		if r := only(t, n); r.Because != model.BecauseTurnDone {
			t.Errorf("after a background agent's tool: %+v", r)
		}
	})
}

// cardsOf keeps a board of n's runs, as the daemon does: card is the tests' agent
// after n's latest snapshot, and read marks it read.
func cardsOf(t *testing.T, n *Node) (card func() model.Agent, read func()) {
	t.Helper()
	st, err := state.New(state.Options{Start: time.Now(), NodeID: "local", Harnesses: n.Info().Harnesses, Store: sqlitetest.Open(t), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	id := state.AgentID("local", runKey)
	card = func() model.Agent {
		t.Helper()
		st.Apply(n.Snapshot(), time.Now())
		d, err := st.Agent(id)
		if err != nil {
			t.Fatal(err)
		}
		return d.Agent
	}
	read = func() {
		t.Helper()
		if _, err := st.Act(id, model.ActionSeen, model.ActionRequest{}, "read", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	card()
	return card, read
}

// A request that waits behind another dialog, as a background agent's does behind
// a question of the session's, opens its own once you settle that one, however
// late, and Claude writes its record anew: the card keeps the request's words,
// time and id, and it is no news again.
func TestARequestBehindAnotherDialog(t *testing.T) {
	for _, tt := range []struct {
		words   string
		because model.Because
	}{
		{"input needed", model.BecauseQuestion},
		{"sandbox request", model.BecauseApproval},
		{"dialog open", model.BecauseDialog},
	} {
		t.Run(tt.words, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := withHooks(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}})
				n := startWith(t, obs, Options{})
				card, read := cardsOf(t, n)
				time.Sleep(time.Minute)
				obs.setRuns(waitingRun(time.Now(), tt.because, tt.words))
				poll(t, n)
				card()
				time.Sleep(28 * time.Second)
				req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
				req.Tool, req.Wants, req.Subagent = "Bash", "go test ./...", true
				n.Ingest(req)
				poll(t, n)
				asked := card()
				if asked.Detail != "approve Bash: go test ./..." || asked.Pending == nil {
					t.Fatalf("the request's card: %+v", asked)
				}
				read()
				time.Sleep(subagentLead + 7*time.Second) // you settle the first
				obs.setRuns(waitingRun(time.Now(), model.BecauseApproval, "permission prompt"))
				for range 3 {
					poll(t, n)
					if r := only(t, n); r.Pending.ID != asked.Pending.ID || !r.ChangedAt.Equal(req.At) {
						t.Errorf("its own dialog: request %q since %s; want %q since %s", r.Pending.ID, r.ChangedAt, asked.Pending.ID, req.At)
					}
					if a := card(); a.Unread || a.Detail != asked.Detail || a.Pending == nil || a.Pending.ID != asked.Pending.ID || !a.Since.Equal(asked.Since) {
						t.Errorf("its card: %q since %s, request %+v, unread %v; want it as it was, read", a.Detail, a.Since, a.Pending, a.Unread)
					}
				}
			})
		})
	}
}

// A record written anew under a dialog still open, which Claude isn't known to do,
// tells of nothing new.
func TestARecordWrittenAnewUnderADialog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := withHooks(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}})
		n := startWith(t, obs, Options{})
		card, read := cardsOf(t, n)
		time.Sleep(time.Minute)
		req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
		req.Tool, req.Wants = "Bash", "git push"
		n.Ingest(req)
		obs.setRuns(waitingRun(req.At.Add(50*time.Millisecond), model.BecauseApproval, "permission prompt"))
		poll(t, n)
		asked := card()
		if !asked.Unread || asked.Detail != "approve Bash: git push" {
			t.Fatalf("the request's card: %+v", asked)
		}
		read()
		time.Sleep(20 * time.Second)
		obs.setRuns(waitingRun(time.Now(), model.BecauseApproval, "permission prompt"))
		for range 3 {
			poll(t, n)
			if a := card(); a.Unread || a.State != model.StateNeedsYou || !a.Since.Equal(asked.Since) {
				t.Errorf("%s since %s, unread %v; want it as it was, read", a.State, a.Since, a.Unread)
			}
		}
	})
}

// A dialog no hook tells of (a sandbox's request, a worker's, an elicitation)
// doesn't pass for the request before it, which you read, where attn lost sight of
// the session in between: the node dropped that request, so the card has the
// dialog's own words, and it is news.
func TestADialogNoHookTellsOfIsNewsAfterAGap(t *testing.T) {
	for _, tt := range []struct {
		words, tool string
		because     model.Because
	}{
		{"sandbox request", "Bash", model.BecauseApproval},
		{"worker request", "Bash", model.BecauseApproval},
		{"input needed", "AskUserQuestion", model.BecauseQuestion},
	} {
		for _, gap := range []time.Duration{0, 20 * time.Second} { // within the request's lead, and past it
			t.Run(fmt.Sprintf("%s, lost sight of %s on", tt.words, gap), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					obs := withHooks(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}})
					n := startWith(t, obs, Options{})
					card, read := cardsOf(t, n)
					time.Sleep(time.Minute)
					req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
					req.Tool, req.Wants = tt.tool, "git push"
					n.Ingest(req)
					obs.setRuns(waitingRun(req.At.Add(50*time.Millisecond), tt.because, "permission prompt"))
					poll(t, n)
					if a := card(); a.Pending == nil {
						t.Fatalf("the request's card: %+v", a)
					}
					read()
					time.Sleep(gap)
					lost := busyRun(time.Time{})
					lost.Activity, lost.Detail = model.ActivityUnknown, "unknown: state x"
					obs.setRuns(lost)
					for card().State != model.StateUnknown {
						poll(t, n)
					}
					obs.setRuns(waitingRun(time.Now(), tt.because, tt.words))
					poll(t, n)
					if a := card(); !a.Unread || a.Detail != tt.words || a.Pending != nil {
						t.Errorf("the next dialog's card: %q, request %+v, unread %v; want its own words, news", a.Detail, a.Pending, a.Unread)
					}
				})
			})
		}
	}
}

// A request settled without you (by your own hook, or denied for an agent
// that can't ask) opens no dialog, so a poll past the lead that shows no
// wait wins and tools count again. A subagent's request has the longer
// lead: a background agent's dialog opens only after every
// PermissionRequest hook has run.
func TestRequestsSettledWithoutYou(t *testing.T) {
	tests := map[string]struct {
		subagent bool
		lead     time.Duration
		run      func(changedAt time.Time) node.Run
		want     doing
	}{
		"the main thread's": {false, hookLead, busyRun, doing{model.ActivityRunning, ""}},
		"a subagent's":      {true, subagentLead, busyRun, doing{model.ActivityRunning, ""}},
		"a subagent's after the session's turn ended": {
			true, subagentLead, idleRunAt, doing{model.ActivityNeedsYou, model.BecauseTurnDone},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := &fakeObserver{runs: []node.Run{tt.run(time.Now())}}
				n := startWith(t, obs, Options{})
				time.Sleep(5 * time.Second)
				req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
				req.Tool, req.Wants, req.Subagent = "Bash", "go test ./...", tt.subagent
				n.Ingest(req)
				n.Ingest(hookEvent("e2", claude.HookPostToolUse, time.Now().Add(time.Second)))
				for time.Now().Add(freshFor).Before(req.At.Add(tt.lead)) {
					poll(t, n)
					if r := only(t, n); r.Detail != "approve Bash: go test ./..." || r.Pending.Wants != "go test ./..." {
						t.Fatalf("%s after the request: %+v", time.Since(req.At), r)
					}
				}
				poll(t, n) // the first poll past the lead
				r := only(t, n)
				if (doing{r.Activity, r.Because}) != tt.want || r.Pending != (model.Pending{}) || r.By == node.ByHook {
					t.Fatalf("%s after the request: %+v", time.Since(req.At), r)
				}
				if tt.want.activity != model.ActivityRunning {
					return
				}
				n.Ingest(hookEvent("e3", claude.HookPostToolUse, time.Now()))
				if r := only(t, n); r.Activity != model.ActivityRunning || r.By != node.ByHook {
					t.Errorf("after a tool ended: %+v", r)
				}
			})
		})
	}
}

// While the poll shows the run waiting, a request's detail stands however
// long you take and whatever tools end meanwhile, whether its dialog opened
// before the hook (main thread), after all hooks (background agent), or
// sits under another dialog.
func TestWaitingPollKeepsTheRequest(t *testing.T) {
	tests := map[string]struct {
		dialog  time.Duration // since the request
		because model.Because
		words   string
	}{
		"its dialog opened before the hook": {-50 * time.Millisecond, model.BecauseApproval, "permission prompt"},
		"its dialog opened after the hook":  {time.Second, model.BecauseApproval, "permission prompt"},
		"another dialog on top of it":       {-time.Minute, model.BecauseDialog, "dialog open"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
				n := startWith(t, obs, Options{})
				time.Sleep(2 * time.Minute)
				req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
				req.Tool, req.Wants = "Bash", "git push"
				n.Ingest(req)
				obs.setRuns(waitingRun(req.At.Add(tt.dialog), tt.because, tt.words))
				for i := range 150 { // five minutes of polls
					tool := hookEvent(fmt.Sprintf("t%d", i), claude.HookPostToolUse, time.Now())
					tool.Tool = "Read"
					n.Ingest(tool)
					poll(t, n)
					if r := only(t, n); r.Because != model.BecauseApproval || r.Detail != "approve Bash: git push" || r.Pending.Wants != "git push" {
						t.Fatalf("%s after the request: %+v", time.Since(req.At), r)
					}
				}
			})
		})
	}
}

// Once the poll overrides a hook, a later repeat of the same activity
// without a hook keeps the poll's time, not the old hook's.
func TestSupersededWordsDontComeBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e1", claude.HookStop, t0.Add(time.Second)))
		obs.setRuns(busyRun(t0.Add(2 * time.Second))) // a turn no hook reported
		poll(t, n)
		later := t0.Add(5 * time.Second)
		obs.setRuns(idleRunAt(later)) // and its end, unreported too
		poll(t, n)
		if r := only(t, n); r.Because != model.BecauseTurnDone || !r.ChangedAt.Equal(later) || r.By == node.ByHook {
			t.Errorf("%+v", r)
		}
	})
}

// withBackground is e with a Stop's count of n background agents and
// workflows still running.
func withBackground(e model.HookEvent, n int) model.HookEvent {
	e.Background = new(n)
	return e
}

// subagentStop is a background agent's end at at, with no count: its
// meaning doesn't depend on the list.
func subagentStop(id string, at time.Time) model.HookEvent {
	e := hookEvent(id, claude.HookSubagentStop, at)
	e.Subagent = true
	return e
}

// A turn that ends leaving background agents or workflows: Claude's record
// stays busy from before the Stop. The session shows working in the
// background from the Stop, including between a workflow's agents, until
// the work stops and Claude records idle; it must not show as needing you
// meanwhile.
func TestBackgroundWorkKeepsTheSessionRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		time.Sleep(10 * time.Second)
		n.Ingest(hookEvent("e0", claude.HookPostToolUse, time.Now()))
		time.Sleep(time.Minute)
		ended := time.Now()
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, ended), 2))
		inBackground := func(when string) {
			t.Helper()
			r := only(t, n)
			if r.Activity != model.ActivityRunning || r.Detail != "working in the background" || !r.Background || r.By != node.ByHook || !r.ChangedAt.Equal(ended) {
				t.Fatalf("%s: %+v", when, r)
			}
		}
		inBackground("after the Stop")
		for i := range 5 {
			tool := hookEvent(fmt.Sprintf("t%d", i), claude.HookPostToolUse, time.Now())
			tool.Subagent = true
			n.Ingest(tool)
			poll(t, n)
			inBackground("while a background agent works")
		}
		n.Ingest(subagentStop("e2", time.Now())) // a workflow's agent; the workflow works on
		poll(t, n)
		inBackground("between a workflow's agents")

		time.Sleep(time.Minute)
		end := time.Now()
		obs.setRuns(idleRunAt(end)) // the workflow ends: no hook, only Claude's record
		poll(t, n)
		r := only(t, n)
		if r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone || r.Background || !r.ChangedAt.Equal(end) {
			t.Fatalf("once the work stopped: %+v", r)
		}
	})
}

// backgroundSince after each event: when the last turn ended, if it left
// background work.
func TestFollowBackground(t *testing.T) {
	t0 := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	ev := func(event string, s int) model.HookEvent { return hookEvent("", event, at(s)) }
	inSubagent := func(e model.HookEvent) model.HookEvent { e.Subagent = true; return e }
	leaving := func(n int) model.HookEvent { return withBackground(ev(claude.HookStop, 10), n) }
	tests := []struct {
		name   string
		events []model.HookEvent
		since  time.Time
	}{
		{"a turn that left work", []model.HookEvent{ev(claude.HookUserPromptSubmit, 0), leaving(2)}, at(10)},
		{"a turn that left none", []model.HookEvent{ev(claude.HookUserPromptSubmit, 0), leaving(0)}, time.Time{}},
		{"a Stop from before the list", []model.HookEvent{leaving(2), ev(claude.HookStop, 20)}, time.Time{}},
		{"an agent's end in a turn", []model.HookEvent{ev(claude.HookUserPromptSubmit, 0), subagentStop("", at(5))}, time.Time{}},
		{"an agent's end after it", []model.HookEvent{leaving(1), subagentStop("", at(20))}, at(10)},
		{"a prompt", []model.HookEvent{leaving(1), ev(claude.HookUserPromptSubmit, 20)}, time.Time{}},
		{"a tool call of its own", []model.HookEvent{leaving(1), ev(claude.HookPostToolUseFailure, 20)}, time.Time{}},
		{"a compaction", []model.HookEvent{leaving(1), ev(claude.HookPreCompact, 20)}, time.Time{}},
		{"a new conversation", []model.HookEvent{leaving(1), ev(claude.HookSessionStart, 20)}, time.Time{}},
		{"a background agent's tool call", []model.HookEvent{leaving(1), inSubagent(ev(claude.HookPostToolUse, 20))}, at(10)},
		{"a background agent's request", []model.HookEvent{leaving(1), inSubagent(ev(claude.HookPermissionRequest, 20))}, at(10)},
		{"a tool call from before the Stop", []model.HookEvent{leaving(1), ev(claude.HookPostToolUse, 9)}, at(10)},
		{"a Stop from before a prompt", []model.HookEvent{ev(claude.HookUserPromptSubmit, 20), leaving(1)}, time.Time{}},
	}
	for _, tt := range tests {
		var g heard
		for _, e := range tt.events {
			g.take(e, claude.InterpretHook(e))
		}
		if !g.backgroundSince.Equal(tt.since) {
			t.Errorf("%s: backgroundSince = %v, want %v", tt.name, g.backgroundSince, tt.since)
		}
	}
}

// A background agent's end during a turn of the session's own changes
// nothing: the turn runs unlabeled, dated from its start. Only the turn's
// Stop leaves the work running on its own.
func TestABackgroundAgentsEndInATurnOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, t0))
		time.Sleep(10 * time.Second)
		n.Ingest(hookEvent("e2", claude.HookPostToolUse, time.Now()))
		inItsTurn := func(when string) {
			t.Helper()
			r := only(t, n)
			if r.Activity != model.ActivityRunning || r.Background || r.Detail != "busy" || !r.ChangedAt.Equal(t0) {
				t.Fatalf("%s: %+v", when, r)
			}
		}
		inItsTurn("in its turn")
		time.Sleep(time.Minute)
		n.Ingest(subagentStop("e3", time.Now())) // a workflow's agent; the workflow works on
		inItsTurn("after a background agent's end")
		poll(t, n)
		inItsTurn("after a poll")
		n.Ingest(hookEvent("e4", claude.HookPostToolUse, time.Now()))
		inItsTurn("after its next tool call")
		ended := time.Now()
		n.Ingest(withBackground(hookEvent("e5", claude.HookStop, ended), 1))
		if r := only(t, n); !r.Background || !r.ChangedAt.Equal(ended) {
			t.Errorf("after its Stop: %+v", r)
		}
	})
}

// The last background agent's end only says the work ran until then; the
// session stays in the background, dated from the Stop, until Claude
// records what follows: idle (needs you) or busy again (the reporting
// turn, running as its own turn).
func TestTheLastBackgroundAgentsEnd(t *testing.T) {
	for name, after := range map[string]func(time.Time) node.Run{
		"the work stopped": idleRunAt,
		"it reports back":  busyRun,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
				n := startWith(t, obs, Options{})
				n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0)) // the turn that starts the work
				poll(t, n)
				time.Sleep(time.Minute)
				ended := time.Now()
				n.Ingest(withBackground(hookEvent("e1", claude.HookStop, ended), 1))
				time.Sleep(10 * time.Minute)
				n.Ingest(subagentStop("e2", time.Now()))
				for _, when := range []string{"after the last agent's end", "after a poll"} {
					if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || !r.ChangedAt.Equal(ended) {
						t.Fatalf("%s: %+v", when, r)
					}
					poll(t, n)
				}
				recorded := time.Now()
				obs.setRuns(after(recorded))
				poll(t, n)
				want := after(recorded)
				if r := only(t, n); r.Activity != want.Activity || r.Because != want.Because || r.Background || !r.ChangedAt.Equal(recorded) {
					t.Errorf("once Claude recorded it: %+v", r)
				}
			})
		})
	}
}

// Usually Claude starts a reporting turn before a poll sees the session
// idle; its record is then newer than the work list, so the turn runs as
// any does.
func TestATurnReportsBackOnBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, t0.Add(time.Minute)), 1))
		time.Sleep(10 * time.Minute)
		obs.setRuns(busyRun(time.Now())) // idle, then busy again within a poll
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Background || r.Detail != "busy" {
			t.Fatalf("reporting back: %+v", r)
		}
		done := time.Now()
		n.Ingest(withBackground(hookEvent("e2", claude.HookStop, done), 0))
		if r := only(t, n); r.Because != model.BecauseTurnDone || r.Background || !r.ChangedAt.Equal(done) {
			t.Fatalf("after it reported back: %+v", r)
		}
	})
}

// Background work never overrides a need (a background agent's approval,
// a question on the main thread). After the approval, Claude's newer record
// shows busy until a background agent's end says the work goes on.
func TestNeedsOverBackgroundWork(t *testing.T) {
	tests := map[string]struct {
		event *model.HookEvent
		want  model.Because
	}{
		"a background agent's approval": {
			event: &model.HookEvent{Event: claude.HookPermissionRequest, Tool: "Bash", Wants: "go test ./...", Subagent: true},
			want:  model.BecauseApproval,
		},
		"a question on the session's thread": {want: model.BecauseQuestion},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
				n := startWith(t, obs, Options{})
				n.Ingest(withBackground(hookEvent("e1", claude.HookStop, t0.Add(time.Minute)), 2))
				time.Sleep(10 * time.Minute)
				asked := time.Now()
				if tt.event != nil {
					e := hookEvent("e2", tt.event.Event, asked)
					e.Tool, e.Wants, e.Subagent = tt.event.Tool, tt.event.Wants, tt.event.Subagent
					n.Ingest(e)
				}
				obs.setRuns(waitingRun(asked, tt.want, "a dialog"))
				for range 3 {
					poll(t, n)
					if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Because != tt.want || r.Background {
						t.Fatalf("%s after: %+v", time.Since(asked), r)
					}
				}
				obs.setRuns(busyRun(time.Now())) // you answered it
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityRunning || r.Background {
					t.Fatalf("once you answered: %+v", r)
				}
				n.Ingest(subagentStop("e3", time.Now()))
				if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background {
					t.Errorf("after a background agent's end said the work went on: %+v", r)
				}
			})
		})
	}
}

// A background agent's dialog outlasts the turn that opened it: the Stop
// keeps the request's detail (which Claude's record lacks) however long
// you take. Once you answer, Claude's newer record makes the session run.
func TestABackgroundAgentsDialogOutlastsTheTurn(t *testing.T) {
	tests := map[string]struct {
		tool, wants string
		because     model.Because
		detail      string
	}{
		"an approval": {"Bash", "go test ./...", model.BecauseApproval, "approve Bash: go test ./..."},
		"a question":  {"AskUserQuestion", "Which database?", model.BecauseQuestion, "question: Which database?"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
				n := startWith(t, obs, Options{})
				n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0)) // the turn that starts the agent
				poll(t, n)
				time.Sleep(time.Minute)
				req := hookEvent("e1", claude.HookPermissionRequest, time.Now())
				req.Tool, req.Wants, req.Subagent = tt.tool, tt.wants, true
				n.Ingest(req)
				obs.setRuns(waitingRun(req.At.Add(time.Second), tt.because, "permission prompt"))
				poll(t, n)
				time.Sleep(time.Minute)
				stop := time.Now()
				n.Ingest(withBackground(hookEvent("e2", claude.HookStop, stop), 1))
				for range 150 { // five minutes of polls
					poll(t, n)
					if r := only(t, n); r.Because != tt.because || r.Detail != tt.detail || r.Pending.Wants != tt.wants {
						t.Fatalf("%s after the turn's Stop: %+v", time.Since(stop), r)
					}
				}
				obs.setRuns(busyRun(time.Now())) // you answered it
				poll(t, n)
				if r := only(t, n); r.Activity != model.ActivityRunning || r.Pending != (model.Pending{}) {
					t.Errorf("once you answered: %+v", r)
				}
			})
		})
	}
}

// A new turn during background work runs as a turn; its Stop lists what
// still runs.
func TestATurnOfItsOwnOverBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, t0.Add(time.Minute)), 1))
		time.Sleep(10 * time.Minute)
		n.Ingest(hookEvent("e2", claude.HookUserPromptSubmit, time.Now())) // Claude's record stays busy
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || r.Background || r.Detail != "busy" {
			t.Fatalf("in its own turn: %+v", r)
		}
		n.Ingest(withBackground(hookEvent("e3", claude.HookStop, time.Now()), 1))
		if r := only(t, n); !r.Background {
			t.Errorf("after its Stop: %+v", r)
		}
	})
}

// shellRun is a run Claude records as status shell (idle but for a
// background shell command) since changedAt, as the adapter reports it:
// busy with Background set.
func shellRun(changedAt time.Time) node.Run {
	r := busyRun(changedAt)
	r.Background = true
	return r
}

// The last background agent's end while a shell runs on: Claude's new
// shell record is newer than the hooks. The session runs in the background
// only, unlabeled and dated from that record, not as a turn of its own;
// the shell record doesn't belong to the turn its Stop ended.
func TestTheLastBackgroundAgentsEndWhileAShellRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		n.Ingest(hookEvent("e0", claude.HookUserPromptSubmit, t0)) // the turn that starts the work
		poll(t, n)
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e1", claude.HookStop, time.Now()), 1)) // an agent and a shell
		time.Sleep(10 * time.Minute)
		n.Ingest(subagentStop("e2", time.Now()))
		shell := time.Now().Add(100 * time.Millisecond)
		obs.setRuns(shellRun(shell))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || r.Detail != "busy" || !r.ChangedAt.Equal(shell) {
			t.Errorf("%+v", r)
		}
	})
}

// A new turn while a shell runs on runs from its prompt, which is newer
// than the shell record. Before any hook, the record alone makes it turn
// done with the shell running; after its Stop and a new shell record it is
// background work again.
func TestATurnOfItsOwnWhileAShellRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{shellRun(t0)}}
		n := startWith(t, obs, Options{})
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || !r.ShellLeft || r.Background || r.Detail != "turn done · a shell running" {
			t.Fatalf("with the shell left running, nothing heard: %+v", r)
		}
		time.Sleep(time.Minute)
		prompt := time.Now()
		n.Ingest(hookEvent("e1", claude.HookUserPromptSubmit, prompt))
		for _, when := range []string{"at its prompt", "at a poll before Claude's record"} {
			if r := only(t, n); r.Activity != model.ActivityRunning || r.Background || r.By != node.ByHook || !r.ChangedAt.Equal(prompt) {
				t.Fatalf("%s: %+v", when, r)
			}
			poll(t, n)
		}
		obs.setRuns(busyRun(prompt.Add(time.Second)))
		poll(t, n)
		if r := only(t, n); r.Background || !r.ChangedAt.Equal(prompt) {
			t.Errorf("once Claude recorded the turn: %+v", r)
		}
		time.Sleep(time.Minute)
		n.Ingest(withBackground(hookEvent("e2", claude.HookStop, time.Now()), 0))
		if r := only(t, n); r.Activity != model.ActivityNeedsYou || r.Background {
			t.Errorf("at its Stop: %+v", r)
		}
		shell := time.Now().Add(100 * time.Millisecond)
		obs.setRuns(shellRun(shell))
		poll(t, n)
		if r := only(t, n); r.Activity != model.ActivityRunning || !r.Background || !r.ChangedAt.Equal(shell) {
			t.Errorf("once Claude recorded the shell: %+v", r)
		}
	})
}

// A snapshot carries each run's main-thread prompt hashes, oldest first:
// subagent prompts are excluded, only the newest maxPrompts are kept, and
// a stale poll removes none.
func TestPromptsFromTheHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, obs, Options{})
		var want []node.Prompt
		for i := range maxPrompts + 2 {
			e := hookEvent(fmt.Sprintf("p%d", i), claude.HookUserPromptSubmit, t0.Add(time.Duration(i+1)*time.Second))
			e.PromptHash = model.PromptHash(fmt.Sprintf("prompt %d", i))
			n.Ingest(e)
			want = append(want, node.Prompt{Hash: e.PromptHash, At: e.At})
		}
		sub := hookEvent("sub", claude.HookUserPromptSubmit, t0.Add(time.Minute))
		sub.Subagent, sub.PromptHash = true, model.PromptHash("a subagent's")
		n.Ingest(sub)
		want = want[2:]
		if got := n.Snapshot().Prompts[runKey]; !slices.Equal(got, want) {
			t.Errorf("prompts %+v, want the newest %d of the session's own", got, maxPrompts)
		}

		obs.fail(errors.New("boom"), errors.New("boom"), errors.New("boom"), errors.New("boom"))
		time.Sleep(50 * time.Second)
		synctest.Wait()
		s := n.Snapshot()
		if r := only(t, n); r.Activity != model.ActivityUnknown || !slices.Equal(s.Prompts[runKey], want) {
			t.Errorf("stale: %s with prompts %+v, want unknown with the same prompts", r.Activity, s.Prompts[runKey])
		}
	})
}

// A run in iTerm2 carries the session id from its newest hook; an older,
// invalid or missing id leaves it unchanged, and a stale poll keeps it, as
// it keeps the tty. A run in Rex carries its pane id; neither app's run
// takes the other's id, and a run elsewhere carries none, whatever it
// inherited. The ids are made up.
func TestTerminalIDFromTheHooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const first, second = "0D5F2A6E-1111-4222-8333-944455556666", "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
		t0 := time.Now()
		inITerm := idleRunAt(t0)
		inITerm.Terminal, inITerm.TTY = model.TerminalITerm2, "/dev/ttys003"
		obs := &fakeObserver{runs: []node.Run{inITerm}}
		n := startWith(t, obs, Options{})
		if r := only(t, n); r.TerminalID != "" {
			t.Fatalf("before any hook: %q", r.TerminalID)
		}
		say := func(id, event string, at time.Duration, session string) {
			t.Helper()
			e := hookEvent(id, event, t0.Add(at))
			e.TerminalID = session
			n.Ingest(e)
		}
		for _, step := range []struct {
			name, event string
			at          time.Duration
			session     string
			want        string
		}{
			{"a session's start", claude.HookSessionStart, time.Second, first, first},
			{"an event that says none", claude.HookNotification, 2 * time.Second, "", first},
			{"an id that isn't one", claude.HookStop, 3 * time.Second, `" & (do shell script "x") & "`, first},
			{"a newer event, another session", claude.HookUserPromptSubmit, 4 * time.Second, second, second},
			{"an older event", claude.HookPostToolUse, 3500 * time.Millisecond, first, second},
		} {
			say(step.name, step.event, step.at, step.session)
			if r := only(t, n); r.TerminalID != step.want {
				t.Errorf("%s: %q, want %q", step.name, r.TerminalID, step.want)
			}
		}

		for _, elsewhere := range []model.Terminal{model.TerminalGhostty, model.TerminalVSCode, model.TerminalTmux, model.TerminalRex, ""} {
			r := inITerm
			r.Terminal = elsewhere
			obs.setRuns(r)
			poll(t, n)
			if r := only(t, n); r.TerminalID != "" {
				t.Errorf("a run in %q, its hooks naming iTerm2's session: %q, want none", elsewhere, r.TerminalID)
			}
		}

		// Rex's pane id, used only for a run in Rex.
		const pane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
		inRex := inITerm
		inRex.Terminal = model.TerminalRex
		obs.setRuns(inRex)
		poll(t, n)
		say("a hook in Rex", claude.HookStop, 5*time.Second, pane)
		if r := only(t, n); r.TerminalID != pane {
			t.Errorf("a run in Rex: %q, want its pane %q", r.TerminalID, pane)
		}
		for _, elsewhere := range []model.Terminal{model.TerminalITerm2, model.TerminalTmux} {
			r := inITerm
			r.Terminal = elsewhere
			obs.setRuns(r)
			poll(t, n)
			if r := only(t, n); r.TerminalID != "" {
				t.Errorf("a run in %q, its hooks naming a Rex pane: %q, want none", elsewhere, r.TerminalID)
			}
		}
		say("iTerm2's session again", claude.HookStop, 6*time.Second, second)

		obs.setRuns(inITerm)
		poll(t, n)
		obs.fail(errors.New("boom"), errors.New("boom"), errors.New("boom"), errors.New("boom"))
		time.Sleep(50 * time.Second)
		synctest.Wait()
		if r := only(t, n); r.Activity != model.ActivityUnknown || r.TerminalID != second {
			t.Errorf("stale: %s, %q; want unknown, %q", r.Activity, r.TerminalID, second)
		}
	})
}

func TestExitBeforeClaudeLeavesTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		n := startWith(t, withHooks(t, obs), Options{})
		e := hookEvent("e1", claude.HookSessionEnd, t0)
		e.Kind = "prompt_input_exit"
		n.Ingest(e)
		wantCalls(t, obs, 2, "exit while still listed")
		if len(n.Snapshot().Runs) != 1 {
			t.Fatal("hid a listed process")
		}
		obs.setRuns()
		time.Sleep(recordLag)
		wantCalls(t, obs, 3, "confirm the exit")
		if s := n.Snapshot(); len(s.Runs) != 0 || s.Exits[runKey] != model.ExitOnPurpose {
			t.Fatal(s.Exits)
		}
		time.Sleep(recordLag)
		wantCalls(t, obs, 3, "no repeated polls")
	})
}
