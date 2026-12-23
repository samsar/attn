package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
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
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts, so.Log = true, o.Log })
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
