package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// A test's servers: the first, and the one a resume starts.
const (
	server1 = "4242@1791858682"
	server2 = "4300@1791869999"
)

// loginEnv is the environment the tests' login shell gives.
var loginEnv = []string{"HOME=/Users/test", "PATH=/opt/homebrew/bin:/usr/bin:/bin", "FROM_PROFILE=yes"}

// present is a transcript reader that finds every conversation.
type present struct{}

func (present) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}}, nil
}

// absentFor is a transcript reader that finds every conversation except
// session's.
type absentFor struct{ session string }

func (a absentFor) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: q.SessionID == a.session}, nil
}

// hostingFixture serves a node that starts runs, whose login shell gives
// loginEnv and whose transcripts all exist, over a store the test keeps
// (db), with agents started by attn new in the test's folders, one run each
// on server1, found by the poll, each conversation begun (Claude titled it):
// what a recovery starts from. It returns each agent's run by key.
func hostingFixture(t *testing.T, db store.Store, keys ...string) (*fixture, map[string]node.Run) {
	t.Helper()
	return hosting(t, db, true, keys...)
}

// unbegunFixture is hostingFixture with no conversation begun: no message
// was sent in any, so Claude titled none.
func unbegunFixture(t *testing.T, db store.Store, keys ...string) (*fixture, map[string]node.Run) {
	t.Helper()
	return hosting(t, db, false, keys...)
}

// hosting is hostingFixture, its conversations begun or not.
func hosting(t *testing.T, db store.Store, begun bool, keys ...string) (*fixture, map[string]node.Run) {
	t.Helper()
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts, so.Log = true, o.Log })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	f.node.transcripts = present{}
	runs := map[string]node.Run{}
	all := make([]node.Run, 0, len(keys))
	ids := make([]string, 0, len(keys))
	for i, key := range keys {
		r := testRun(key, model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Cwd = t.TempDir()
		r.Conversation.SessionID = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		r.Terminal, r.RunID = model.TerminalTmux, state.RunID("k-"+key)
		if !begun {
			r.Conversation.Title = ""
		}
		if err := f.srv.opts.State.BeginHosted(node.RunSpec{ID: r.RunID, Harness: "claude", Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}}, testNow); err != nil {
			t.Fatal(err)
		}
		runs[key] = r
		all = append(all, r)
		ids = append(ids, r.RunID)
	}
	f.node.set(all...)
	f.srv.Sync()
	f.node.hosting = node.Hosting{Server: server1, Runs: ids}
	f.srv.recover(t.Context())
	return f, runs
}

// lose has attn's tmux lose every run with its server: the poll shows none,
// and no server runs.
func (f *fixture) lose() {
	f.node.mu.Lock()
	f.node.hosting = node.Hosting{}
	f.node.mu.Unlock()
	f.node.set()
	f.srv.Sync()
}

// archiveEnding takes action (done or drop) on the fixture's one agent,
// whose first run was key, ending its Claude: the recovery the state
// signals stops its run, its Claude exits, and the next judging ends its
// record.
func (f *fixture) archiveEnding(t *testing.T, key, action string) {
	t.Helper()
	rec := f.post(t, key, action, "k-"+action, "")
	if res := decode[model.ActionResult](t, rec, "application/json"); rec.Code != http.StatusOK || res.Ending == "" {
		t.Fatalf("%s: %d %+v; want its Claude ending", action, rec.Code, res)
	}
	f.srv.recover(t.Context())
	f.node.set()
	f.srv.Sync()
	f.srv.recover(t.Context())
}

// startResumed has the node start each run it is asked to with Claude
// listing it at once, carrying the conversation it resumes, in the run's
// folder, on server2.
func (f *fixture) startResumed() {
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		f.node.mu.Lock()
		defer f.node.mu.Unlock()
		key := "pid:" + spec.ID
		r := testRun(key, model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Cwd, r.Conversation.SessionID, r.Terminal, r.RunID = spec.Dir, cmp.Or(spec.Resume, spec.Begin), model.TerminalTmux, spec.ID
		if spec.Begin != "" {
			r.Conversation.Title = ""
		}
		f.node.snap.Runs = append(f.node.snap.Runs, r)
		f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
		return node.Started{ID: spec.ID, Key: key}, nil
	}
}

// agentOf is the agent whose first run was key, as the API serves it.
func (f *fixture) agentOf(t *testing.T, key string) model.Agent {
	t.Helper()
	d, err := f.srv.opts.State.Agent(state.AgentID("local", key))
	if err != nil {
		t.Fatal(err)
	}
	return d.Agent
}

// A run lost with attn's tmux comes back as its conversation resumed in the
// runtime: claude --resume its session, in its folder, with its original
// arguments, in the login shell's environment, under a run id derived from
// the lost run. Its agent is found again in the new run, its card saying it
// was resumed after a restart. The server is ended once it hosts nothing,
// never while it does. Judged again, nothing starts twice.
func TestRecover(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	if n := f.node.endIdles; n != 0 {
		t.Errorf("ended a server hosting a run: %d", n)
	}
	r := runs["pid:1:1"]
	f.lose()
	f.startResumed()
	f.srv.recover(t.Context())

	want := node.RunSpec{
		ID: state.RunID("restart:" + r.RunID), Harness: "claude", Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"},
		Env: loginEnv, Resume: r.Conversation.SessionID,
	}
	if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) {
		t.Errorf("started %+v\nwant %+v", f.node.starts, want)
	}
	a := f.agentOf(t, "pid:1:1")
	if a.RunID != want.ID || a.Activity != model.ActivityNeedsYou || a.Detail != "resumed after a restart" || !a.Hosted() {
		t.Errorf("the agent: run %s, %s, %q, hosted %v", a.RunID, a.Activity, a.Detail, a.Hosted())
	}
	op, err := f.srv.opts.State.Operation(operationID(t, "restart:"+r.RunID))
	if err != nil || op.Kind != model.OperationResume || op.State != model.OperationStarted || op.Run != want.ID {
		t.Errorf("its operation: %+v, %v", op, err)
	}

	f.srv.recover(t.Context())
	if len(f.node.Starts()) != 1 {
		t.Errorf("judged again: %d starts", len(f.node.Starts()))
	}
	f.node.set()
	f.node.mu.Lock()
	f.node.hosting.Runs = nil
	f.node.mu.Unlock()
	f.srv.Sync()
	f.srv.recover(t.Context())
	if len(f.node.Starts()) != 1 || f.node.endIdles != 1 {
		t.Errorf("its process exited, the server running: %d starts, %d ends of an idle server; want none started, the server ended", len(f.node.Starts()), f.node.endIdles)
	}
}

// A reboot brings back many agents: they start a few at a time, never more
// than resumeConcurrency at once.
func TestRecoverStaggers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := []string{"pid:1:1", "pid:2:2", "pid:3:3", "pid:4:4", "pid:5:5"}
		f, _ := hostingFixture(t, sqlitetest.Open(t), keys...)
		f.lose()
		var (
			mu      sync.Mutex
			running int
		)
		release := make(chan struct{})
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			mu.Lock()
			running++
			mu.Unlock()
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return node.Started{ID: spec.ID}, nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.recover(t.Context())
		}()
		for started := range keys {
			synctest.Wait()
			mu.Lock()
			if want := min(resumeConcurrency, len(keys)-started); running != want {
				t.Errorf("after %d started: %d starting at once, want %d", started, running, want)
			}
			mu.Unlock()
			release <- struct{}{}
		}
		<-done
		if n := len(f.node.Starts()); n != len(keys) {
			t.Errorf("%d started, want %d", n, len(keys))
		}
	})
}

// A resume that can't start says why on its agent, which needs you, and its
// operation fails: the login shell gives no environment, its folder is gone,
// its begun conversation's transcript is gone, Claude exits as it starts, or
// the node can't start runs. Only the last two start anything, which the
// node refuses.
func TestRecoverFails(t *testing.T) {
	for _, tt := range []struct {
		name    string
		breakIt func(*fixture, node.Run)
		why     string
		cause   string
	}{
		{"no environment", func(f *fixture, _ node.Run) {
			f.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("SHELL doesn't name your login shell") }
		}, "attn couldn't read your login shell's environment to start it in: SHELL doesn't name your login shell", "login_shell"},
		{"folder gone", func(_ *fixture, r node.Run) {
			if err := os.Remove(r.Cwd); err != nil {
				panic(err)
			}
		}, "its folder, %s, is gone", "folder_gone"},
		{"transcript gone", func(f *fixture, _ node.Run) { f.node.transcripts = nil }, "its conversation's transcript is gone", "no_transcript"},
		{"exited", func(f *fixture, _ node.Run) {
			f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, node.ErrExited }
		}, "Claude exited as it resumed it; to see why, run this in a terminal: cd %s && claude --resume 00000000-0000-4000-8000-000000000001", "exited"},
		{"no tmux", func(f *fixture, _ node.Run) {
			f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
				return node.Started{}, fmt.Errorf("%w: tmux isn't installed; brew install tmux", node.ErrCantStart)
			}
		}, "can't start agents here: tmux isn't installed; brew install tmux", "cant_start"},
		{"tmux fails", func(f *fixture, _ node.Run) {
			f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
				return node.Started{}, errors.New("start run r-1 in attn's tmux: exit status 1: server exited unexpectedly")
			}
		}, "attn's tmux failed: start run r-1 in attn's tmux: exit status 1: server exited unexpectedly", "tmux_error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
			r := runs["pid:1:1"]
			f.lose()
			tt.breakIt(f, r)
			f.srv.recover(t.Context())
			why := tt.why
			if strings.Contains(why, "%s") {
				why = fmt.Sprintf(why, r.Cwd)
			}
			a := f.agentOf(t, "pid:1:1")
			if a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+why || !slices.Contains(a.Actions, model.ActionResume) {
				t.Errorf("the agent: %s, %q, actions %v", a.State, a.Detail, a.Actions)
			}
			op, err := f.srv.opts.State.Operation(operationID(t, "restart:"+r.RunID))
			if err != nil || op.State != model.OperationFailed || op.Detail != why {
				t.Errorf("its operation: %+v, %v", op, err)
			}
			logs := f.log.String()
			if !strings.Contains(logs, `"cause":"`+tt.cause+`"`) || !strings.Contains(logs, `"msg":"how the resumes went","started":0,"starting":0,"failed":1`) {
				t.Errorf("the log doesn't say how it went, or why (%s):\n%s", tt.cause, logs)
			}
			if op.Fresh || a.SessionID != r.Conversation.SessionID || len(f.node.recalls) != 0 {
				t.Errorf("fresh %t, on %q, its lost run asked about %d times; want its conversation, not looked for", op.Fresh, a.SessionID, len(f.node.recalls))
			}
			if strings.Contains(logs, r.Cwd) {
				t.Errorf("the log names its folder:\n%s", logs)
			}
		})
	}
}

// A login shell that timed out, as one may right after the Mac starts:
// recovery reads it again and resumes with what it gives then.
func TestRecoverReadsASlowShellAgain(t *testing.T) {
	f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	f.lose()
	f.startResumed()
	reads := 0
	f.srv.opts.LoginEnv = func(context.Context) ([]string, error) {
		if reads++; reads == 1 {
			return nil, fmt.Errorf("start your login shell, /bin/zsh: timed out after 5s: %w", context.DeadlineExceeded)
		}
		return loginEnv, nil
	}
	f.srv.recover(t.Context())
	if starts := f.node.Starts(); reads != 2 || len(starts) != 1 || !slices.Equal(starts[0].Env, loginEnv) {
		t.Errorf("%d reads, started %+v; want two, then the agent resumed in the environment", reads, starts)
	}
}

// A daemon stopping while a resume reads your login shell cuts it short,
// which isn't a failure: the resume is left starting, its agent not marked
// failed, and the next daemon starts it once. This holds for a recovery's
// resume as the daemon stops (its context ends) and for one you asked for
// as the API shuts down.
func TestResumeCutShortAsTheDaemonStops(t *testing.T) {
	for _, tt := range []struct {
		name string
		// begin has f begin the resume of r's agent, and returns its key and a
		// function that stops the daemon.
		begin func(f *fixture, r node.Run) (string, func())
	}{
		{"a recovery's", func(f *fixture, r node.Run) (string, func()) {
			f.lose()
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.srv.recover(ctx)
			}()
			return "restart:" + r.RunID, func() { cancel(); <-done }
		}},
		{"one you asked for", func(f *fixture, _ node.Run) (string, func()) {
			f.post(t, "pid:1:1", model.ActionDone, "k-done", `{"process":"keep"}`)
			f.node.set()
			f.srv.Sync()
			done := make(chan struct{})
			go func() {
				defer close(done)
				f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
			}()
			return "k-u", func() {
				if err := f.srv.Shutdown(t.Context()); err != nil {
					t.Error(err)
				}
				<-done
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			f, runs := hostingFixture(t, db, "pid:1:1")
			r := runs["pid:1:1"]
			reading := make(chan struct{})
			f.srv.opts.LoginEnv = func(ctx context.Context) ([]string, error) {
				close(reading)
				<-ctx.Done()
				return nil, fmt.Errorf("start your login shell, /bin/zsh: interrupted: %w", ctx.Err())
			}
			key, stop := tt.begin(f, r)
			<-reading
			stop()
			if a := f.agentOf(t, "pid:1:1"); strings.Contains(a.Detail, "couldn't resume") {
				t.Errorf("cut short: %q, want it not failed", a.Detail)
			}
			id := operationID(t, key)
			if op, err := f.srv.opts.State.Operation(id); err != nil || op.State != model.OperationStarting {
				t.Fatalf("cut short: %+v, %v; want it starting still", op, err)
			}

			again := newFixture(t, func(o *Options) {
				o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
				o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
			})
			again.node.transcripts = present{}
			again.startResumed()
			again.srv.resume(t.Context(), again.srv.opts.State.OpenResumes(testNow))
			if op, err := again.srv.opts.State.Operation(id); err != nil || op.State != model.OperationStarted {
				t.Errorf("the next daemon: %+v, %v; want it started", op, err)
			}
			if starts := again.node.Starts(); len(starts) != 1 || starts[0].Resume != r.Conversation.SessionID {
				t.Errorf("the next daemon started %+v, want the resume, once", starts)
			}
		})
	}
}

// After a reboot the daemon's first poll failed (claude agents --json failed
// or timed out): no hosted agent is judged lost while the agents aren't
// observed, and once the poll works each is resumed.
func TestRecoverAfterAFailedFirstPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := sqlitetest.Open(t)
		hostingFixture(t, db, "pid:1:1", "pid:2:2")
		f := newFixture(t, func(o *Options) {
			n := o.Node.(*fakeNode)
			n.snap.Health = nodeHealth(15*time.Second, node.HarnessHealth{LastAttempt: testNow, ConsecutiveFailures: 1, LastError: "boom", Stale: true})
			o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
			o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
		})
		f.node.transcripts = present{}
		f.startResumed()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunRecovery(ctx)
		}()
		synctest.Wait()
		if starts := f.node.Starts(); len(starts) != 0 {
			t.Errorf("before the poll worked: %+v, want nothing started", starts)
		}
		f.node.mu.Lock()
		f.node.snap.Health = nodeHealth(15*time.Second, node.HarnessHealth{LastAttempt: testNow, LastSuccess: testNow})
		f.node.mu.Unlock()
		f.srv.Sync()
		synctest.Wait()
		if starts := f.node.Starts(); len(starts) != 2 {
			t.Errorf("once the poll worked: %+v, want both resumed", starts)
		}
		cancel()
		<-done
	})
}

// A daemon that stops while resuming an agent: the next one starts it again
// under the same run id, which the runtime starts once; one whose run the
// poll shows started isn't started again.
func TestRecoverAfterACrash(t *testing.T) {
	db := sqlitetest.Open(t)
	f, runs := hostingFixture(t, db, "pid:1:1")
	r := runs["pid:1:1"]
	f.lose()
	stopping, stop := context.WithCancel(t.Context())
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		stop()
		return node.Started{}, fmt.Errorf("start run: %w", context.Canceled)
	}
	f.srv.recover(stopping)
	id := operationID(t, "restart:"+r.RunID)
	if op, err := f.srv.opts.State.Operation(id); err != nil || op.State != model.OperationStarting {
		t.Fatalf("cut short: %+v, %v; want it starting still", op, err)
	}

	again := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	again.node.transcripts = present{}
	again.startResumed()
	again.srv.resume(t.Context(), again.srv.opts.State.OpenResumes(testNow))
	if op, err := again.srv.opts.State.Operation(id); err != nil || op.State != model.OperationStarted {
		t.Errorf("started again: %+v, %v", op, err)
	}
	if starts := again.node.Starts(); len(starts) != 1 || starts[0].ID != state.RunID("restart:"+r.RunID) {
		t.Errorf("started %+v, want the resume, under its run id, once", starts)
	}

	third := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	third.node.set(again.node.Snapshot().Runs...)
	third.srv.Sync()
	if open := third.srv.opts.State.OpenResumes(testNow); len(open) != 0 {
		t.Errorf("a resume the poll shows started is open: %+v", open)
	}
}

// A daemon that stops while resuming an agent, and a next one that can't read that
// agent's record as it takes the resume over: the agent comes back by itself at the
// first poll after it can, under the same run id, once. u says why until then.
func TestRecoverOnceTheAgentCanBeRead(t *testing.T) {
	for _, tt := range []struct {
		harness string
		hosting func(t *testing.T, db store.Store) (*fixture, node.Run)
		start   func(f *fixture)
	}{
		{model.HarnessClaude, func(t *testing.T, db store.Store) (*fixture, node.Run) {
			f, runs := hostingFixture(t, db, "pid:1:1")
			return f, runs["pid:1:1"]
		}, (*fixture).startResumed},
		{model.HarnessAntigravity, func(t *testing.T, db store.Store) (*fixture, node.Run) {
			return agyHostingOver(t, db, "00000000-0000-4000-8000-0000000000a7")
		}, (*fixture).startAgys},
	} {
		t.Run(tt.harness, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				db := &failingStore{Store: sqlitetest.Open(t)}
				f, r := tt.hosting(t, db)
				f.lose()
				stopping, stop := context.WithCancel(t.Context())
				f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
					stop()
					return node.Started{}, fmt.Errorf("start run: %w", context.Canceled)
				}
				f.srv.recover(stopping)

				broken := errors.New("disk I/O error")
				db.failing.Store(&broken)
				again := agyFixture(t, db)
				tt.start(again)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					again.srv.RunRecovery(ctx)
				}()
				for range 3 {
					again.srv.Sync()
					synctest.Wait()
				}
				if starts := again.node.Starts(); len(starts) != 0 {
					t.Errorf("before its record can be read: started %+v, want nothing", starts)
				}
				if u := again.post(t, r.Key, model.ActionResume, "k-u", ""); u.Code != http.StatusInternalServerError || !strings.Contains(u.Body.String(), "disk I/O error") {
					t.Errorf("u before its record can be read: %d %s", u.Code, u.Body)
				}

				db.failing.Store(nil)
				for range 3 {
					again.srv.Sync()
					synctest.Wait()
				}
				if starts := again.node.Starts(); len(starts) != 1 || starts[0].ID != state.RunID("restart:"+r.RunID) || starts[0].Resume != r.Conversation.SessionID {
					t.Errorf("once it can: started %+v, want its conversation resumed under its run id, once", starts)
				}
				if a := again.agentOf(t, r.Key); a.RunID != state.RunID("restart:"+r.RunID) || a.PID == 0 || a.Detail != "resumed after a restart" {
					t.Errorf("once it can: run %s, pid %d, %q; want the same agent back", a.RunID, a.PID, a.Detail)
				}
				if op, err := again.srv.opts.State.Operation(operationID(t, "restart:"+r.RunID)); err != nil || op.State != model.OperationStarted {
					t.Errorf("its resume: %+v, %v; want it started", op, err)
				}
				cancel()
				<-done
			})
		})
	}
}

// Done on an agent attn is resuming skips the resume. Archived while the
// resume reads your login shell, it starts nothing. Archived while its run
// waits for Claude to list it, that run is stopped and the agent stays
// archived even if Claude lists it first, and u is refused until it stops; a
// run that won't stop is retried at every judging, logged once. Archived as
// the run u asked for starts, u is refused, saying why. The log says how
// each went.
func TestArchivingStopsAResume(t *testing.T) {
	t.Run("as it reads your login shell", func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		reading, archived := make(chan struct{}), make(chan struct{})
		f.srv.opts.LoginEnv = func(context.Context) ([]string, error) {
			close(reading)
			<-archived
			return loginEnv, nil
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.recover(t.Context())
		}()
		<-reading
		if rec := f.post(t, "pid:1:1", model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
			t.Fatalf("done: %d %s", rec.Code, rec.Body)
		}
		close(archived)
		<-done
		if starts := f.node.Starts(); len(starts) != 0 {
			t.Errorf("started %+v, want nothing", starts)
		}
		op, err := f.srv.opts.State.Operation(operationID(t, "restart:"+runs["pid:1:1"].RunID))
		if err != nil || op.State != model.OperationSkipped || op.Detail != "you archived it as attn resumed it" {
			t.Errorf("its resume: %+v, %v", op, err)
		}
		if !strings.Contains(f.log.String(), `"msg":"how the resumes went","started":0,"starting":0,"failed":0,"skipped":1`) {
			t.Errorf("the log doesn't say how it went:\n%s", f.log.String())
		}
	})
	t.Run("as its run waits for Claude", func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		resumed := state.RunID("restart:" + runs["pid:1:1"].RunID)
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			f.node.mu.Lock()
			defer f.node.mu.Unlock()
			f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
			return node.Started{ID: spec.ID}, nil
		}
		f.srv.recover(t.Context())
		if rec := f.post(t, "pid:1:1", model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
			t.Fatalf("done: %d %s", rec.Code, rec.Body)
		}
		listed := testRun("pid:"+resumed, model.ActivityNeedsYou, model.BecauseTurnDone)
		listed.Cwd, listed.Terminal, listed.RunID = runs["pid:1:1"].Cwd, model.TerminalTmux, resumed
		f.node.set(listed)
		f.srv.Sync()
		if a := f.agentOf(t, "pid:1:1"); a.Intent != model.IntentDone {
			t.Errorf("Claude listing its run first: intent %s, want done", a.Intent)
		}
		rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume {
			t.Errorf("u before its run stopped: %d %+v", rec.Code, p)
		}

		f.srv.recover(t.Context())
		if stops := f.node.stops; !slices.Equal(stops, []string{resumed}) || f.node.endIdles != 1 {
			t.Errorf("stopped %q, %d ends of an idle server; want its run stopped, then the server ended", stops, f.node.endIdles)
		}
		if !strings.Contains(f.log.String(), `"msg":"ending a run in attn's tmux","run":"`+resumed+`"`) {
			t.Errorf("the log doesn't say it stopped it:\n%s", f.log.String())
		}
		f.node.set()
		f.srv.Sync()
		f.srv.recover(t.Context())
		if a := f.agentOf(t, "pid:1:1"); a.State != model.StateDone || len(f.node.Starts()) != 1 || len(f.node.stops) != 1 {
			t.Errorf("once stopped: %s, %d starts, %d stops; want it done, nothing more", a.State, len(f.node.Starts()), len(f.node.stops))
		}
	})
	t.Run("as its run won't stop", func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		resumed := state.RunID("restart:" + runs["pid:1:1"].RunID)
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			f.node.mu.Lock()
			defer f.node.mu.Unlock()
			f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
			return node.Started{ID: spec.ID, Server: server2}, nil
		}
		f.srv.recover(t.Context())
		f.post(t, "pid:1:1", model.ActionDone, "k-done", "")
		f.node.mu.Lock()
		f.node.stopErr = fmt.Errorf("end run %s in attn's tmux: exit status 1: lost server", resumed)
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		f.srv.recover(t.Context())
		if n := strings.Count(f.log.String(), `"msg":"can't stop a run attn ends; trying again at every poll until it stops","run":"`+resumed+`"`); n != 1 || len(f.node.stops) != 2 {
			t.Errorf("tried %d times, the log saying it can't %d times; want twice, said once:\n%s", len(f.node.stops), n, f.log.String())
		}
		f.node.mu.Lock()
		f.node.stopErr = nil
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		if !strings.Contains(f.log.String(), `"msg":"ending a run in attn's tmux","run":"`+resumed+`"`) || len(f.node.stops) != 3 {
			t.Errorf("stopped %q; the log:\n%s", f.node.stops, f.log.String())
		}
	})
	t.Run("as its run takes its time to quit", func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		run := runs["pid:1:1"].RunID
		f.post(t, "pid:1:1", model.ActionDone, "k-done", "")
		f.node.mu.Lock()
		f.node.quits = true
		f.node.mu.Unlock()
		for range 3 {
			f.srv.recover(t.Context())
		}
		if len(f.node.stops) != 3 || f.node.endIdles != 0 {
			t.Errorf("stopped it %d times, %d ends of a server that hosts it; want it asked at each poll, and none", len(f.node.stops), f.node.endIdles)
		}
		f.node.mu.Lock()
		f.node.hosting.Runs = nil
		f.node.mu.Unlock()
		f.node.set()
		f.srv.Sync()
		f.srv.recover(t.Context())
		if len(f.node.stops) != 3 || f.node.endIdles != 1 || f.srv.opts.State.Stopping(run) {
			t.Errorf("once it quit: %d stops, %d ends of its server, stopping still: %v", len(f.node.stops), f.node.endIdles, f.srv.opts.State.Stopping(run))
		}
		if logs := f.log.String(); strings.Count(logs, `"msg":"ending a run in attn's tmux"`) != 1 || strings.Contains(logs, "no longer stopping") || len(f.srv.stops) != 0 {
			t.Errorf("the log, want it stopped once and nothing more; %d kept:\n%s", len(f.srv.stops), logs)
		}
	})
	t.Run("as its run won't stop, until its server goes", func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		resumed := state.RunID("restart:" + runs["pid:1:1"].RunID)
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			f.node.mu.Lock()
			defer f.node.mu.Unlock()
			f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
			return node.Started{ID: spec.ID, Server: server2}, nil
		}
		f.srv.recover(t.Context())
		f.post(t, "pid:1:1", model.ActionDone, "k-done", "")
		f.node.mu.Lock()
		f.node.stopErr = fmt.Errorf("end run %s in attn's tmux: exit status 1: lost server", resumed)
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		f.node.mu.Lock()
		f.node.hosting = node.Hosting{}
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		f.srv.recover(t.Context())
		if n := strings.Count(f.log.String(), `"msg":"no longer stopping a run attn ends: it ended","run":"`+resumed+`"`); n != 1 {
			t.Errorf("the log says %d times that it no longer stops it, want once:\n%s", n, f.log.String())
		}
		if strings.Contains(f.log.String(), `"msg":"ending a run in attn's tmux"`) || len(f.node.Starts()) != 1 {
			t.Errorf("stopped %q, started %d; want no stop, nothing started again:\n%s", f.node.stops, len(f.node.Starts()), f.log.String())
		}
	})
	t.Run("as the run u asked for starts", func(t *testing.T) {
		f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.archiveEnding(t, "pid:1:1", model.ActionDrop)
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			if rec := f.post(t, "pid:1:1", model.ActionDone, "k-done", ""); rec.Code != http.StatusOK {
				t.Errorf("done: %d %s", rec.Code, rec.Body)
			}
			return node.Started{ID: spec.ID}, nil
		}
		rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume ||
			p.Detail != "you archived it as attn resumed it" {
			t.Errorf("u: %d %+v", rec.Code, p)
		}
	})
}

// A run whose server a listing doesn't name is lost only once that server's
// process has gone. While it runs (too busy to answer, say), nothing is
// resumed, neither a lost run's agent nor one whose resume waits for Claude,
// even when no listing has named the server yet but its start did; u is
// refused meanwhile. Once it has gone, each is resumed once.
func TestRecoverWaitsForTheServerToGo(t *testing.T) {
	t.Run("a lost run", func(t *testing.T) {
		f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		f.node.running = map[string]bool{server1: true}
		f.startResumed()
		f.srv.recover(t.Context())
		if starts := f.node.Starts(); len(starts) != 0 {
			t.Errorf("its server's process runs: started %+v, want nothing", starts)
		}
		f.node.mu.Lock()
		f.node.running = nil
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		f.srv.recover(t.Context())
		if starts := f.node.Starts(); len(starts) != 1 {
			t.Errorf("its server gone: started %+v, want its agent resumed, once", starts)
		}
	})
	t.Run("a resume waiting for Claude", func(t *testing.T) {
		f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
		f.lose()
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			f.node.mu.Lock()
			defer f.node.mu.Unlock()
			f.node.hosting.Server, f.node.hosting.Runs = server2, append(f.node.hosting.Runs, spec.ID)
			return node.Started{ID: spec.ID}, nil
		}
		f.srv.recover(t.Context())
		f.node.mu.Lock()
		f.node.hosting, f.node.running = node.Hosting{}, map[string]bool{server2: true}
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		if starts := f.node.Starts(); len(starts) != 1 {
			t.Errorf("its server's process runs: %d starts, want the first alone", len(starts))
		}
		f.node.mu.Lock()
		f.node.running = nil
		f.node.mu.Unlock()
		f.srv.recover(t.Context())
		f.srv.recover(t.Context())
		if starts := f.node.Starts(); len(starts) != 2 {
			t.Errorf("its server gone: %d starts, want it resumed again, once", len(starts))
		}
	})
	t.Run("a resume no listing named the server of", func(t *testing.T) {
		db := sqlitetest.Open(t)
		f, runs := hostingFixture(t, db, "pid:1:1")
		f.lose()
		f.node.running = map[string]bool{server2: true}
		f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
			return node.Started{ID: spec.ID, Server: server2}, nil
		}
		f.srv.recover(t.Context())
		resumed := state.RunID("restart:" + runs["pid:1:1"].RunID)
		if live, err := db.LiveHosted(t.Context()); err != nil || len(live) != 1 || live[0].RunID != resumed || live[0].Server != server2 {
			t.Errorf("live %+v, %v; want its run on the server its start named", live, err)
		}
		if op, err := f.srv.opts.State.Operation(operationID(t, "restart:"+runs["pid:1:1"].RunID)); err != nil || op.State != model.OperationStarting {
			t.Errorf("its server's process runs: %+v, %v; want it waiting", op, err)
		}
		rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume {
			t.Errorf("u while it waits: %d %+v", rec.Code, p)
		}
		if starts := f.node.Starts(); len(starts) != 1 {
			t.Errorf("its server's process runs: %d starts, want the first alone", len(starts))
		}
		f.node.mu.Lock()
		f.node.running = nil
		f.node.mu.Unlock()
		f.startResumed()
		f.srv.recover(t.Context())
		if starts := f.node.Starts(); len(starts) != 2 {
			t.Errorf("its server gone: %d starts, want it resumed again", len(starts))
		}
	})
}

// A resume a daemon left waiting for Claude to list its run, on the server
// its start named: the next daemon starts nothing while no server answers
// and that server's process runs (a start would take that for no server and
// start its own); once it has gone, the agent is resumed again, once.
func TestRecoverAfterARestartWaitsForARunItStarted(t *testing.T) {
	db := sqlitetest.Open(t)
	f, runs := hostingFixture(t, db, "pid:1:1")
	f.lose()
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		return node.Started{ID: spec.ID, Server: server2}, nil
	}
	f.node.running = map[string]bool{server2: true}
	f.srv.recover(t.Context())
	id := operationID(t, "restart:"+runs["pid:1:1"].RunID)

	again := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts, so.Log = true, o.Log })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	again.node.transcripts = present{}
	again.node.running = map[string]bool{server2: true}
	again.startResumed()
	again.srv.Sync()
	again.srv.resume(t.Context(), again.srv.opts.State.OpenResumes(testNow))
	again.srv.recover(t.Context())
	if starts := again.node.Starts(); len(starts) != 0 {
		t.Errorf("its server's process runs: started %+v, want nothing", starts)
	}
	if op, err := again.srv.opts.State.Operation(id); err != nil || op.State != model.OperationStarting {
		t.Errorf("its server's process runs: %+v, %v; want it waiting", op, err)
	}
	again.node.mu.Lock()
	again.node.running = nil
	again.node.mu.Unlock()
	again.srv.recover(t.Context())
	again.srv.recover(t.Context())
	if starts := again.node.Starts(); len(starts) != 1 || starts[0].ID != state.RunID("restart:"+state.RunID("restart:"+runs["pid:1:1"].RunID)) {
		t.Errorf("its server gone: started %+v, want it resumed again, once", starts)
	}
}

// RunRecovery judges the hosted runs at start, resuming the lost ones, and
// again whenever the state says a hosted run ended, until its context ends.
func TestRunRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2")
		f.startResumed()
		f.node.mu.Lock()
		first := f.node.snap.Runs[0]
		f.node.hosting = node.Hosting{}
		f.node.mu.Unlock()
		f.node.set(first)
		f.srv.Sync()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunRecovery(ctx)
		}()
		synctest.Wait()
		if starts := f.node.Starts(); len(starts) != 1 || starts[0].Resume != "00000000-0000-4000-8000-000000000002" {
			t.Errorf("at its start: %+v, want the lost run's agent resumed", starts)
		}
		f.node.set(f.node.Snapshot().Runs[1:]...)
		f.srv.Sync()
		synctest.Wait()
		if starts := f.node.Starts(); len(starts) != 2 || starts[1].Resume != "00000000-0000-4000-8000-000000000001" {
			t.Errorf("once the other's run ended: %+v", starts)
		}
		cancel()
		<-done
	})
}

// resume on an agent whose process ended (done, which ended its Claude)
// starts it in the runtime and answers with the agent back in its run, its
// conversation resumed; asked again under its key, the same, nothing started
// twice. One that can't start is 409 cant-resume saying why; one the node
// can't start runs for is 409 process-ended with how to pick it up yourself;
// likewise one already being resumed.
func TestResumeHosted(t *testing.T) {
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	r := runs["pid:1:1"]
	f.archiveEnding(t, "pid:1:1", model.ActionDone)
	if !slices.Equal(f.node.stops, []string{r.RunID}) || f.srv.opts.State.Stopping(r.RunID) {
		t.Fatalf("done stopped %q, stopping %v; want its run stopped, then judged ended", f.node.stops, f.srv.opts.State.Stopping(r.RunID))
	}
	f.startResumed()

	rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
	res := decode[model.ActionResult](t, rec, "application/json")
	if rec.Code != http.StatusOK || res.Agent.RunID != state.RunID("k-u") || res.Agent.Intent != model.IntentActive || res.Agent.Activity == model.ActivityEnded {
		t.Errorf("%d: %+v", rec.Code, res.Agent)
	}
	if op := res.Operation; op == nil || op.Kind != model.OperationResume || op.State != model.OperationStarted || op.Run != state.RunID("k-u") {
		t.Errorf("its operation: %+v", op)
	}
	want := node.RunSpec{Harness: "claude", ID: state.RunID("k-u"), Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}, Env: loginEnv, Resume: r.Conversation.SessionID}
	if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) {
		t.Errorf("started %+v\nwant %+v", f.node.Starts(), want)
	}
	if again := f.post(t, "pid:1:1", model.ActionResume, "k-u", ""); again.Code != http.StatusOK || len(f.node.Starts()) != 1 {
		t.Errorf("asked again: %d, %d starts", again.Code, len(f.node.Starts()))
	}

	g, gruns := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	g.lose()
	if err := os.Remove(gruns["pid:1:1"].Cwd); err != nil {
		t.Fatal(err)
	}
	// The daemon's recovery judges it lost and fails it.
	g.srv.recover(t.Context())
	rec = g.post(t, "pid:1:1", model.ActionResume, "k-retry", "")
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume ||
		p.Detail != "its folder, "+gruns["pid:1:1"].Cwd+", is gone" {
		t.Errorf("its folder gone: %d %+v", rec.Code, p)
	}

	h, _ := hostingFixture(t, sqlitetest.Open(t), "pid:1:1")
	h.node.set()
	h.srv.Sync()
	h.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: tmux isn't installed; brew install tmux", node.ErrCantStart)
	}
	rec = h.post(t, "pid:1:1", model.ActionResume, "k-tmux", "")
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemProcessEnded ||
		!strings.Contains(p.Detail, "attn can't start Claude here (tmux isn't installed; brew install tmux); to pick it up, run this in a terminal: cd ") ||
		!strings.Contains(p.Detail, "claude --resume 00000000-0000-4000-8000-000000000001") {
		t.Errorf("no tmux: %d %+v", rec.Code, p)
	}
}
