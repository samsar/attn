package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// yoursKey is a Claude you started in an iTerm2 tab.
const yoursKey = "pid:30:30"

// moveFixture serves a node that starts runs, with loginEnv as your login
// shell's environment, following your Claude at its prompt in its own
// folder, its conversation begun with a transcript, its arguments read. It
// returns that run.
func moveFixture(t *testing.T) (*fixture, node.Run) {
	t.Helper()
	return moveFixtureOn(t, sqlitetest.Open(t))
}

// moveFixtureOn is moveFixture over db.
func moveFixtureOn(t *testing.T, db store.Store) (*fixture, node.Run) {
	t.Helper()
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts, so.Log = true, o.Log })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	f.node.transcripts = present{}
	r := testRun(yoursKey, model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Cwd, r.TTY, r.Terminal = t.TempDir(), "/dev/ttys030", model.TerminalITerm2
	r.Conversation.SessionID = "00000000-0000-4000-8000-000000000030"
	r.Args, r.ArgsRead = []string{"--model", "opus"}, true
	f.node.set(r)
	f.srv.Sync()
	return f, r
}

// moveAgent asks for a move of r's agent under key and returns the answer's
// status and operation.
func (f *fixture) moveAgent(t *testing.T, r node.Run, key string) (int, model.Operation) {
	t.Helper()
	rec := f.send(t, http.MethodPost, "/v1/agents/"+state.AgentID("local", r.Key)+"/move", http.Header{"Idempotency-Key": {key}}, "")
	if rec.Code >= 300 {
		return rec.Code, model.Operation{}
	}
	return rec.Code, decode[model.Operation](t, rec, "application/json")
}

// takeMoveSteps takes the due move steps, as RunMoves does, and waits for
// them.
func (f *fixture) takeMoveSteps(ctx context.Context) {
	var g errgroup.Group
	f.srv.takeMoveSteps(ctx, &g)
	_ = g.Wait() // every one returns nil
}

// A move preview is what the node reports compared with your login shell's
// environment, by name, or unknown when the node finds no environment to
// read; an agent attn can't move, or whose login shell can't be read, is
// refused, saying why.
func TestMovePreview(t *testing.T) {
	f, r := moveFixture(t)
	f.node.mu.Lock()
	f.node.leftBehind = []string{"AWS_PROFILE", "VIRTUAL_ENV"}
	f.node.mu.Unlock()
	path := "/v1/agents/" + state.AgentID("local", r.Key) + "/move"
	rec := f.do(t, http.MethodGet, path, nil)
	if got := decode[model.MovePreview](t, rec, "application/json"); rec.Code != http.StatusOK || !slices.Equal(got.Variables, []string{"AWS_PROFILE", "VIRTUAL_ENV"}) {
		t.Errorf("GET move: %d %+v", rec.Code, got)
	}
	f.node.mu.Lock()
	f.node.leftBehind = nil
	f.node.mu.Unlock()
	if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusOK || rec.Body.String() != `{"variables":[]}`+"\n" {
		t.Errorf("nothing left behind: %d %s", rec.Code, rec.Body)
	}
	f.node.mu.Lock()
	f.node.leftBehindErr = fmt.Errorf("pid 30: %w", node.ErrNoEnv)
	f.node.mu.Unlock()
	if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusOK || rec.Body.String() != `{"variables":[],"unknown":true}`+"\n" {
		t.Errorf("no environment to read: %d %s", rec.Code, rec.Body)
	}
	f.node.mu.Lock()
	f.node.leftBehindErr = nil
	f.node.mu.Unlock()

	f.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("exit status 1") }
	if rec := f.do(t, http.MethodGet, path, nil); rec.Code != http.StatusConflict {
		t.Errorf("no login shell: %d %s", rec.Code, rec.Body)
	}
	hosted := r
	hosted.Terminal, hosted.RunID = model.TerminalTmux, "r-000000000030"
	f.node.set(hosted)
	f.srv.Sync()
	if p := decode[model.Problem](t, f.do(t, http.MethodGet, path, nil), "application/problem+json"); p.Type != problemCantMove || p.Detail != "attn hosts it already: it runs in attn's tmux" {
		t.Errorf("hosted: %+v", p)
	}
}

// A move end to end: taken at your Claude's safe point; your Claude ended by
// its run key; its conversation resumed in attn's tmux, in your login
// shell's environment, in its folder, with its arguments, under the move's
// run id; once the node sees that run it has started, as the same agent,
// hosted.
func TestMoveEndsThenStarts(t *testing.T) {
	f, r := moveFixture(t)
	code, op := f.moveAgent(t, r, "k-m1")
	if code != http.StatusCreated || op.Kind != model.OperationMove || op.State != model.OperationWaiting || op.From == nil || op.From.Run != r.Key {
		t.Fatalf("POST move: %d %+v", code, op)
	}
	if again, retried := f.moveAgent(t, r, "k-m1"); again != http.StatusOK || retried.ID != op.ID {
		t.Errorf("a retry: %d %+v", again, retried)
	}
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		back := r
		back.Key, back.PID, back.Terminal, back.TTY, back.RunID, back.Args, back.ArgsRead = "pid:31:31", 31, model.TerminalTmux, "", spec.ID, nil, false
		f.node.set(back)
		return node.Started{ID: spec.ID, Key: back.Key}, nil
	}
	f.takeMoveSteps(t.Context())
	if ended := f.node.ended; !slices.Equal(ended, []string{r.Key}) {
		t.Errorf("ended %q, want your Claude alone", ended)
	}
	starts := f.node.Starts()
	want := node.RunSpec{Harness: "claude", ID: op.Run, Dir: r.Cwd, Args: []string{"--model", "opus"}, Env: loginEnv, Resume: r.Conversation.SessionID}
	if len(starts) != 1 || starts[0].ID != want.ID || starts[0].Dir != want.Dir || !slices.Equal(starts[0].Args, want.Args) ||
		!slices.Equal(starts[0].Env, want.Env) || starts[0].Resume != want.Resume || starts[0].Begin != "" {
		t.Errorf("started %+v, want %+v", starts, want)
	}
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationStarted {
		t.Errorf("once the node saw its run: %+v", got)
	}
	d, err := f.srv.opts.State.Agent(state.AgentID("local", r.Key))
	if err != nil || d.Agent.Runtime != model.RuntimeTmux || d.Agent.RunID != op.Run {
		t.Errorf("moved: %+v, %v", d.Agent, err)
	}
}

// A move whose resume would fail ends nothing: no login shell, its folder
// gone, or a begun conversation with no transcript fails it, leaving your
// Claude as is; a node that can't end it fails it too; one whose Claude
// outlives End's wait starts nothing and stays ending.
func TestMoveFailsBeforeItStarts(t *testing.T) {
	for _, tt := range []struct {
		name    string
		breakIt func(f *fixture, r *node.Run)
		state   model.OperationState
		ended   bool
	}{
		{"no login shell", func(f *fixture, _ *node.Run) {
			f.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("exit status 1") }
		}, model.OperationFailed, false},
		{"its folder gone", func(_ *fixture, r *node.Run) { r.Cwd = filepath.Join(os.TempDir(), "attn-gone-folder") }, model.OperationFailed, false},
		{"no transcript", func(f *fixture, _ *node.Run) { f.node.transcripts = nil }, model.OperationFailed, false},
		{"the node can't end it", func(f *fixture, _ *node.Run) {
			f.node.end = func(context.Context) error {
				return fmt.Errorf("signal process 30: %w", errors.New("operation not permitted"))
			}
		}, model.OperationFailed, true},
		{"it runs past End's wait", func(f *fixture, _ *node.Run) {
			f.node.end = func(context.Context) error { return fmt.Errorf("%w: pid 30", node.ErrNotExited) }
		}, model.OperationEnding, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, r := moveFixture(t)
			tt.breakIt(f, &r)
			f.node.set(r)
			f.srv.Sync()
			_, op := f.moveAgent(t, r, "k-m2")
			f.takeMoveSteps(t.Context())
			if got, _ := f.srv.opts.State.Operation(op.ID); got.State != tt.state {
				t.Errorf("the move: %+v; want %s", got, tt.state)
			}
			if ended := len(f.node.ended) > 0; ended != tt.ended {
				t.Errorf("ended %q; want ended %t", f.node.ended, tt.ended)
			}
			if starts := f.node.Starts(); len(starts) != 0 {
				t.Errorf("started %+v; want nothing", starts)
			}
		})
	}
}

// A turn begun since the last look is found before anything ends: the move waits
// for it.
func TestMoveLooksAgainBeforeItEnds(t *testing.T) {
	f, r := moveFixture(t)
	_, op := f.moveAgent(t, r, "k-m6")
	busy := r
	busy.Activity, busy.Because = model.ActivityRunning, ""
	f.node.mu.Lock()
	f.node.sees = []node.Run{busy}
	f.node.mu.Unlock()
	f.takeMoveSteps(t.Context())
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || len(f.node.ended) != 0 {
		t.Errorf("at work since: %+v, ended %q; want it waiting", got, f.node.ended)
	}
	f.node.mu.Lock()
	f.node.sees = []node.Run{r}
	f.node.mu.Unlock()
	f.node.set(r)
	f.srv.Sync()
	f.takeMoveSteps(t.Context())
	if ended := f.node.ended; !slices.Equal(ended, []string{r.Key}) {
		t.Errorf("its turn over: ended %q, want your Claude", ended)
	}
}

// Where the node can't look anew, a move and a restart end nothing, and look
// again only once an ordinary look has succeeded: never at once, as each would
// make the step due again.
func TestNothingEndsWithoutALook(t *testing.T) {
	seen := func(f *fixture, at time.Time) {
		f.node.mu.Lock()
		f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.LastSuccess = at })
		f.node.mu.Unlock()
		f.srv.Sync()
	}
	moving, r := moveFixture(t)
	restarting, hosted := restartFixture(t)
	for _, tt := range []struct {
		name  string
		f     *fixture
		asks  func() model.Operation
		takes func()
		ended func() int
	}{
		{"a move", moving, func() model.Operation { _, op := moving.moveAgent(t, r, "k-m7"); return op },
			func() { moving.takeMoveSteps(t.Context()) }, func() int { return len(moving.node.ended) }},
		{"a restart", restarting, func() model.Operation { _, op := restarting.restartAgent(t, hosted, "k-r7", false); return op },
			func() { restarting.takeRestartSteps(t.Context()) }, func() int { return len(restarting.node.Restarts()) }},
	} {
		seen(tt.f, testNow)
		tt.f.node.lookErr = errors.New("observe claude: exit status 1")
		op := tt.asks()
		for range 3 {
			tt.takes()
			tt.f.srv.Sync()
		}
		if got, _ := tt.f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || tt.ended() != 0 || tt.f.node.looks != 1 {
			t.Errorf("%s, the look failed: %+v, ended %d, %d looks; want it waiting, after one", tt.name, got, tt.ended(), tt.f.node.looks)
		}
		tt.f.node.lookErr = nil
		tt.takes()
		if tt.ended() != 0 {
			t.Errorf("%s, not seen since: ended", tt.name)
		}
		seen(tt.f, testNow.Add(15*time.Second))
		tt.takes()
		if tt.ended() != 1 || tt.f.node.looks != 2 {
			t.Errorf("%s, seen again: ended %d, %d looks; want one, after a second look", tt.name, tt.ended(), tt.f.node.looks)
		}
	}
}

// What takes a while comes before the last look: a turn begun during it ends with no
// process, of a move or a restart, which goes on once that turn is over. Where the
// conversation couldn't go on in a new process, they fail with nothing ended.
func TestATurnBegunWhileTheNodeGetsReadyIsLeft(t *testing.T) {
	moving, yours := moveFixture(t)
	restarting, hosted := restartFixture(t)
	for _, tt := range []struct {
		name  string
		f     *fixture
		r     node.Run
		asks  func(key string) model.Operation
		takes func()
		ended func() int
		says  string
	}{
		{"a move", moving, yours, func(key string) model.Operation { _, op := moving.moveAgent(t, yours, key); return op },
			func() { moving.takeMoveSteps(t.Context()) }, func() int { return len(moving.node.ended) },
			"attn left its Claude as it is: its conversation is open in another process: in Ghostty"},
		{"a restart", restarting, hosted, func(key string) model.Operation { _, op := restarting.restartAgent(t, hosted, key, false); return op },
			func() { restarting.takeRestartSteps(t.Context()) }, func() int { return len(restarting.node.Restarts()) },
			"its conversation is open in another process: in Ghostty"},
	} {
		n := tt.f.node
		n.ready = func() error { return fmt.Errorf("%w: in Ghostty", node.ErrInUse) }
		op := tt.asks("k-w1")
		tt.takes()
		if got, _ := tt.f.srv.opts.State.Operation(op.ID); got.State != model.OperationFailed || !strings.Contains(got.Detail, tt.says) || tt.ended() != 0 {
			t.Errorf("%s, open elsewhere: %+v, ended %d; want it failed, saying %q", tt.name, got, tt.ended(), tt.says)
		}

		busy := tt.r
		busy.Activity, busy.Because = model.ActivityRunning, ""
		n.ready = func() error {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.sees = []node.Run{busy}
			return nil
		}
		op = tt.asks("k-w2")
		tt.takes()
		if got, _ := tt.f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || tt.ended() != 0 {
			t.Errorf("%s, a turn begun meanwhile: %+v, ended %d; want it waiting", tt.name, got, tt.ended())
		}

		n.ready, n.sees = nil, nil
		n.set(tt.r)
		tt.f.srv.Sync()
		tt.takes()
		if tt.ended() != 1 {
			t.Errorf("%s, that turn over: ended %d; want one", tt.name, tt.ended())
		}
	}
}

// A move a daemon left ending whose session has exited since has nothing left to
// end: the next daemon resumes it at once, without a look, which may fail, and
// each of those would make the step due again.
func TestAMoveWhoseSessionIsGoneIsResumedWithoutALook(t *testing.T) {
	db := sqlitetest.Open(t)
	f, r := moveFixtureOn(t, db)
	_, op := f.moveAgent(t, r, "k-m8")
	stopping, stop := context.WithCancel(t.Context())
	f.node.end = func(ctx context.Context) error {
		stop()
		return ctx.Err()
	}
	f.takeMoveSteps(stopping)

	reads := 0
	next := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { reads++; return loginEnv, nil }
	})
	next.node.transcripts = present{}
	next.node.lookErr = errors.New("observe claude: exit status 1")
	for range 3 {
		next.takeMoveSteps(t.Context())
		next.srv.Sync()
	}
	if starts := next.node.Starts(); len(starts) != 1 || starts[0].ID != op.Run || starts[0].Resume != r.Conversation.SessionID {
		t.Errorf("started %+v; want its conversation resumed, once", starts)
	}
	if next.node.looks != 0 || reads != 1 {
		t.Errorf("%d looks and %d reads of your login shell; want none, and one", next.node.looks, reads)
	}
}

// leftEnding is a daemon that takes up a move which the one before it left
// ending, with the run and the operation; env reads your login shell.
func leftEnding(t *testing.T, key string, env func() []string) (*fixture, node.Run, model.Operation) {
	t.Helper()
	db := sqlitetest.Open(t)
	f, r := moveFixtureOn(t, db)
	_, op := f.moveAgent(t, r, key)
	stopping, stop := context.WithCancel(t.Context())
	f.node.end = func(ctx context.Context) error {
		stop()
		return ctx.Err()
	}
	f.takeMoveSteps(stopping)
	next := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return env(), nil }
	})
	next.node.transcripts = present{}
	return next, r, op
}

// A look can miss a Claude that runs on (an entry of its list that attn can't
// read, say). A move that a daemon left ending asks the node before it takes such
// a one for ended: it signals nothing, starts nothing, and looks again only once
// a later look has succeeded. Once the process has ended, its session is resumed;
// found again, it is ended as any other.
func TestAMoveWhoseSessionALookMissed(t *testing.T) {
	for _, tt := range []struct {
		name string
		// seen is whether the daemon's first look finds it, so that the one right
		// before attn ends it is the look that misses it.
		seen bool
		// cant is whether the node can't tell whether it runs, as long as it does.
		cant bool
		// found is whether a later look finds it, instead of its process ending.
		found bool
	}{
		{name: "by the poll"},
		{name: "by the poll, the node unable to tell", cant: true},
		{name: "by the look before it ends", seen: true},
		{name: "by the poll, then found", found: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			reads := 0
			f, r, op := leftEnding(t, "k-m9", func() []string { reads++; return loginEnv })
			at := testNow
			look := func(runs ...node.Run) {
				at = at.Add(15 * time.Second)
				f.node.set(runs...)
				f.node.mu.Lock()
				f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.LastSuccess = at })
				f.node.mu.Unlock()
				f.srv.Sync()
			}
			pid, start, _ := node.ParseProcessKey(r.Key)
			asked, runs := 0, true
			f.node.gone = func(process string) (bool, error) {
				asked++
				if want := node.ServerName(pid, start); process != want {
					t.Errorf("asked about %q, want %q", process, want)
				}
				if tt.cant && runs {
					return false, errors.New("operation not permitted")
				}
				return !runs, nil
			}
			left := func(when string, asks, envs int) {
				t.Helper()
				got, _ := f.srv.opts.State.Operation(op.ID)
				if starts := f.node.Starts(); got.State != model.OperationEnding || len(f.node.ended) != 0 || len(starts) != 0 {
					t.Errorf("%s: %+v, asked to end %q, started %+v; want it ending, nothing done", when, got, f.node.ended, starts)
				}
				if asked != asks || reads != envs {
					t.Errorf("%s: asked the node %d times, read your login shell %d times; want %d and %d", when, asked, reads, asks, envs)
				}
			}

			envs := 0
			if tt.seen {
				look(r)
				f.node.sees, envs = []node.Run{}, 1
			} else {
				look()
			}
			for range 3 {
				f.takeMoveSteps(t.Context())
				f.srv.Sync()
			}
			left("missed", 1, envs)
			look()
			f.takeMoveSteps(t.Context())
			left("missed again", 2, envs)

			var ended []string
			if tt.found {
				look(r)
				ended = []string{r.Key}
			} else {
				runs = false
				look()
			}
			f.takeMoveSteps(t.Context())
			if starts := f.node.Starts(); len(starts) != 1 || starts[0].ID != op.Run || starts[0].Resume != r.Conversation.SessionID || !slices.Equal(f.node.ended, ended) {
				t.Errorf("asked to end %q, started %+v; want %q ended and its conversation resumed", f.node.ended, starts, ended)
			}
			if looks := f.node.looks; (looks == 1) != (tt.seen || tt.found) {
				t.Errorf("%d looks", looks)
			}
		})
	}
}

// A daemon stopping while a move waits for your Claude to exit leaves it
// ending for the next daemon, starting nothing; one stopping before it began
// leaves it waiting, nothing ended.
func TestMoveCutShort(t *testing.T) {
	f, r := moveFixture(t)
	_, op := f.moveAgent(t, r, "k-m3")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	f.takeMoveSteps(stopped)
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || len(f.node.ended) != 0 {
		t.Errorf("stopped before it began: %+v, ended %q", got, f.node.ended)
	}

	g, r := moveFixture(t)
	_, op = g.moveAgent(t, r, "k-m4")
	stopping, stop := context.WithCancel(t.Context())
	g.node.end = func(ctx context.Context) error {
		stop()
		<-ctx.Done()
		return ctx.Err()
	}
	g.takeMoveSteps(stopping)
	if got, _ := g.srv.opts.State.Operation(op.ID); got.State != model.OperationEnding {
		t.Errorf("stopped as it waited for your Claude: %+v", got)
	}
	if starts := g.node.Starts(); len(starts) != 0 {
		t.Errorf("started %+v; want nothing", starts)
	}

	h, r := moveFixture(t)
	_, op = h.moveAgent(t, r, "k-m5")
	restoring, stop := context.WithCancel(t.Context())
	h.srv.opts.Transcripts = &fakeKept{restore: func() (bool, error) {
		stop()
		return false, context.Canceled
	}}
	h.takeMoveSteps(restoring)
	if got, _ := h.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || len(h.node.ended) != 0 {
		t.Errorf("stopped as it put the transcript back: %+v, ended %q", got, h.node.ended)
	}
}

// A move of an OpenCode session ends nothing and looks at nothing first: it opens the
// session in attn's tmux, in your login shell's environment, while your TUI and its turn
// go on. Asked, it says that OpenCode's server restarts where another version is
// installed than the one running.
func TestAMoveOpensAnOpenCodeSessionBeside(t *testing.T) {
	info := node.HarnessInfo{ID: model.HarnessOpenCode, Name: "OpenCode", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "restart", "move"}}
	f := newFixture(t, func(o *Options) {
		n := o.Node.(*fakeNode)
		n.harnesses, n.transcripts = append(slices.Clone(testHarnesses), info), present{}
		n.snap.Health.Harnesses = append(n.snap.Health.Harnesses, node.HarnessHealth{Harness: info.ID, LastAttempt: testNow, LastSuccess: testNow, Version: "2.6.7", ServerVersion: "2.5.1"})
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) {
			so.Hosts, so.Log, so.Harnesses = true, o.Log, append(slices.Clone(testHarnesses), info)
		})
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	r := testRun("opencode:ses_a", model.ActivityRunning, "")
	r.Harness, r.PID, r.Cwd, r.TTY, r.Terminal = info.ID, 0, t.TempDir(), "/dev/ttys030", model.TerminalITerm2
	r.Pane = node.Pane{Key: "pid:30:30", PID: 30}
	r.Conversation.SessionID, r.Args, r.ArgsRead = "ses_a", []string{"--auto"}, true
	f.node.set(r)
	f.srv.Sync()

	rec := f.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", r.Key)+"/move", nil)
	if got := decode[model.MovePreview](t, rec, "application/json"); got.Replaces == nil || *got.Replaces != (model.ServerReplaced{From: "2.5.1", To: "2.6.7"}) {
		t.Errorf("GET move: %d %+v", rec.Code, got)
	}
	code, op := f.moveAgent(t, r, "k-m1")
	if code != http.StatusCreated {
		t.Fatalf("POST move: %d", code)
	}
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		beside := r
		beside.Pane, beside.Terminal, beside.RunID = node.Pane{Key: "pid:31:31", PID: 31, Screen: true}, model.TerminalTmux, spec.ID
		f.node.set(beside)
		return node.Started{ID: spec.ID, Key: r.Key}, nil
	}
	looks := f.node.looks
	f.takeMoveSteps(t.Context())
	if len(f.node.ended) != 0 || f.node.looks != looks {
		t.Errorf("ended %q, looked %d times; want your TUI left alone", f.node.ended, f.node.looks-looks)
	}
	if starts := f.node.Starts(); len(starts) != 1 || starts[0].Resume != "ses_a" || !slices.Equal(starts[0].Args, r.Args) || !slices.Equal(starts[0].Env, loginEnv) {
		t.Errorf("started %+v", starts)
	}
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationStarted {
		t.Errorf("once attn's TUI shows it: %+v", got)
	}
}
