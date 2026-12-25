package api

import (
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

	"golang.org/x/sync/errgroup"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// restartFixture is hostingFixture with the agent's Claude older than the
// installed one and attn's hooks installed: what a restart starts from. It
// returns the agent's run.
func restartFixture(t *testing.T) (*fixture, node.Run) {
	t.Helper()
	f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:20:20")
	return f, behindIn(f, runs["pid:20:20"])
}

// behindIn has f's node show r on an older Claude than the installed one,
// with attn's hooks installed, and returns it.
func behindIn(f *fixture, r node.Run) node.Run {
	r.Version = "2.1.300"
	f.node.mu.Lock()
	f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.Version, c.Hooks.Installed = "2.1.301", true })
	f.node.mu.Unlock()
	f.node.set(r)
	f.srv.Sync()
	return r
}

// takeRestartSteps takes the due restart steps, as RunRestarts does, and
// waits for them.
func (f *fixture) takeRestartSteps(ctx context.Context) {
	var g errgroup.Group
	f.srv.takeRestartSteps(ctx, &g)
	_ = g.Wait() // every one returns nil
}

// restartAgent asks for a restart of r's agent under key, saving first or
// not, and returns the answer's status and operation.
func (f *fixture) restartAgent(t *testing.T, r node.Run, key string, save bool) (int, model.Operation) {
	t.Helper()
	body := ""
	if !save {
		body = `{"no_save":true}`
	}
	rec := f.send(t, http.MethodPost, "/v1/agents/"+state.AgentID("local", r.Key)+"/restart",
		http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}, body)
	if rec.Code >= 300 {
		return rec.Code, model.Operation{}
	}
	return rec.Code, decode[model.Operation](t, rec, "application/json")
}

// A restart that saves first, end to end: taken at the agent's safe point,
// its save prompt typed at the run's prompt as a reply is; Claude takes it
// and the save turn ends; then the agent's Claude is ended and its
// conversation resumed in its run, in your login shell's environment, with
// its original arguments, replacing its process; once the node sees the new
// process there, it has started.
func TestRestartSavesThenStarts(t *testing.T) {
	f, r := restartFixture(t)
	code, op := f.restartAgent(t, r, "k-r1", true)
	if code != http.StatusCreated || op.Kind != model.OperationRestart || op.State != model.OperationSaving || op.Version != "2.1.301" {
		t.Fatalf("POST restart: %d %+v", code, op)
	}
	if again, retried := f.restartAgent(t, r, "k-r1", true); again != http.StatusOK || retried.ID != op.ID {
		t.Errorf("a retry: %d %+v", again, retried)
	}
	f.takeRestartSteps(t.Context())
	if sent := f.node.sends; len(sent) != 1 || sent[0] != r.RunID+" "+state.SavePrompt("Claude Code", "Claude") {
		t.Fatalf("typed %q; want the save prompt at its run", sent)
	}
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationSaving {
		t.Fatalf("typed: %+v", got)
	}

	// Claude takes it and saves, then is back at its prompt.
	working, done := r, r
	working.Activity, working.Because = model.ActivityRunning, ""
	took := node.Prompt{Hash: model.PromptHash(state.SavePrompt("Claude Code", "Claude")), At: testNow.Add(time.Second)}
	f.node.mu.Lock()
	f.node.snap.Prompts = map[string][]node.Prompt{r.Key: {took}}
	f.node.mu.Unlock()
	f.srv.opts.Now = func() time.Time { return testNow.Add(2 * time.Second) }
	f.node.set(working)
	f.srv.Sync()
	f.srv.opts.Now = func() time.Time { return testNow.Add(time.Minute) }
	f.node.set(done)
	f.srv.Sync()

	f.node.restart = func(_ context.Context, spec node.RestartSpec) (node.Started, error) {
		back := r
		back.Key, back.PID, back.Version = "pid:21:21", 21, "2.1.301"
		f.node.mu.Lock()
		f.node.snap.Runs = []node.Run{back}
		f.node.mu.Unlock()
		return node.Started{ID: spec.ID, Key: back.Key}, nil
	}
	f.takeRestartSteps(t.Context())
	restarts := f.node.Restarts()
	want := node.RestartSpec{ID: r.RunID, Harness: "claude", Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}, Env: loginEnv,
		Resume: r.Conversation.SessionID, Replace: r.Key}
	if len(restarts) != 1 || !sameSpec(restarts[0].RunSpec, want.RunSpec) || restarts[0].Replace != want.Replace {
		t.Errorf("restarted %+v, want %+v", restarts, want)
	}
	got, err := f.srv.opts.State.Operation(op.ID)
	if err != nil || got.State != model.OperationStarted || got.Version != "2.1.301" {
		t.Errorf("after: %+v, %v", got, err)
	}
	if !strings.Contains(f.log.String(), `"msg":"restarted an agent's Claude"`) || strings.Contains(f.log.String(), "memory") {
		t.Errorf("the log:\n%s", f.log.String())
	}
}

// A restart without saving starts at once at the safe point; one whose
// folder has gone, or whose login shell can't be read, fails without ending
// its Claude; one whose conversation never began starts it afresh. A
// stopping daemon types and ends nothing, leaving each where it was.
func TestRestartStartsOrFails(t *testing.T) {
	stopping, stop := context.WithCancel(t.Context())
	stop()
	for _, save := range []bool{true, false} {
		f, r := restartFixture(t)
		_, op := f.restartAgent(t, r, fmt.Sprintf("k-stop-%v", save), save)
		f.takeRestartSteps(stopping)
		if got, _ := f.srv.opts.State.Operation(op.ID); len(f.node.sends) != 0 || len(f.node.Restarts()) != 0 || got.State != op.State {
			t.Errorf("saving %v, the daemon stopping: typed %q, restarted %+v, %s; want nothing done, it %s still", save, f.node.sends, f.node.Restarts(), got.State, op.State)
		}
	}

	p, back := restartFixture(t)
	_, op := p.restartAgent(t, back, "k-stop-restore", false)
	restoring, stop := context.WithCancel(t.Context())
	p.srv.opts.Transcripts = &fakeKept{restore: func() (bool, error) {
		stop()
		return false, context.Canceled
	}}
	p.takeRestartSteps(restoring)
	if got, _ := p.srv.opts.State.Operation(op.ID); got.State != op.State || len(p.node.Restarts()) != 0 {
		t.Errorf("stopped as it put the transcript back: %s, restarted %+v; want it %s still", got.State, p.node.Restarts(), op.State)
	}

	f, r := restartFixture(t)
	if code, _ := f.restartAgent(t, r, "k-r1", false); code != http.StatusCreated {
		t.Fatalf("POST restart: %d", code)
	}
	if err := os.Remove(r.Cwd); err != nil {
		t.Fatal(err)
	}
	f.takeRestartSteps(t.Context())
	if len(f.node.Restarts()) != 0 || len(f.node.sends) != 0 {
		t.Errorf("restarted %+v, typed %q; want nothing, its folder gone", f.node.Restarts(), f.node.sends)
	}
	op, err := f.srv.opts.State.Operation(operationID(t, "k-r1"))
	if err != nil || op.State != model.OperationFailed || !strings.Contains(op.Detail, "is gone") {
		t.Errorf("its folder gone: %+v, %v", op, err)
	}
	if a := f.agentOf(t, r.Key); a.Version != "2.1.300" || a.Restart != nil {
		t.Errorf("after: %+v", a)
	}

	g, s := restartFixture(t)
	g.srv.opts.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("your shell exited 1") }
	g.restartAgent(t, s, "k-r2", false)
	g.takeRestartSteps(t.Context())
	if op, _ := g.srv.opts.State.Operation(operationID(t, "k-r2")); op.State != model.OperationFailed || !strings.Contains(op.Detail, "login shell") {
		t.Errorf("no login shell: %+v", op)
	}

	h, runs := unbegunFixture(t, sqlitetest.Open(t), "pid:20:20")
	u := behindIn(h, runs["pid:20:20"])
	h.node.transcripts = absentFor{u.Conversation.SessionID}
	h.restartAgent(t, u, "k-r3", false)
	h.takeRestartSteps(t.Context())
	if rs := h.node.Restarts(); len(rs) != 1 || rs[0].Resume != "" || rs[0].Begin != u.Conversation.SessionID {
		t.Errorf("its conversation unbegun, no transcript: %+v; want it begun afresh", rs)
	}
}

// A turn begun since the last look is found before a restart ends anything: it
// waits for it.
func TestRestartLooksAgainBeforeItEnds(t *testing.T) {
	f, r := restartFixture(t)
	_, op := f.restartAgent(t, r, "k-r8", false)
	busy := r
	busy.Activity, busy.Because = model.ActivityRunning, ""
	f.node.mu.Lock()
	f.node.sees = []node.Run{busy}
	f.node.mu.Unlock()
	f.takeRestartSteps(t.Context())
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationWaiting || len(f.node.Restarts()) != 0 {
		t.Errorf("at work since: %+v, restarted %+v; want it waiting", got, f.node.Restarts())
	}
}

// transcriptsOf finds the transcripts of the conversations it names.
type transcriptsOf []string

func (has transcriptsOf) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: !slices.Contains(has, q.SessionID)}, nil
}

// How a restart starts goes by what its look before the end finds, where that is news: a
// conversation that has begun since, or another one. One that can't be resumed is
// found out before anything ends.
func TestRestartGoesByWhatItsLookFinds(t *testing.T) {
	const next = "00000000-0000-4000-8000-000000000021"
	for _, tt := range []struct {
		name string
		// begun says that something had been said before the look, which finds the
		// conversation finds, untitled where nothing has been said there, and then
		// the transcripts left.
		begun, untitled bool
		finds           func(first string) string
		left            func(first string) transcriptsOf
		resume, begin   func(first string) string
		fails           string
	}{
		{
			name:  "a whole first turn",
			finds: same, left: func(first string) transcriptsOf { return transcriptsOf{first} },
			resume: same, begin: none,
		},
		{
			name:  "a whole first turn, of which nothing is kept",
			finds: same, left: func(string) transcriptsOf { return nil },
			fails: state.WhyNoTranscript,
		},
		{
			name: "another conversation, nothing said in it", begun: true, untitled: true,
			finds: func(string) string { return next }, left: func(first string) transcriptsOf { return transcriptsOf{first} },
			resume: none, begin: func(string) string { return next },
		},
		{
			name:  "another conversation, a whole turn in it",
			finds: func(string) string { return next }, left: func(string) transcriptsOf { return transcriptsOf{next} },
			resume: func(string) string { return next }, begin: none,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, runs := hosting(t, sqlitetest.Open(t), tt.begun, "pid:20:20")
			r := behindIn(f, runs["pid:20:20"])
			first := r.Conversation.SessionID
			f.node.transcripts = transcriptsOf{}
			if tt.begun {
				f.node.transcripts = transcriptsOf{first}
			}
			_, op := f.restartAgent(t, r, "k-r9", false)
			found := r
			found.Conversation.SessionID, found.Conversation.Title = tt.finds(first), "fix the parser"
			if tt.untitled {
				found.Conversation.Title = ""
			}
			f.node.mu.Lock()
			f.node.sees, f.node.looked = []node.Run{found}, func() { f.node.transcripts = tt.left(first) }
			f.node.mu.Unlock()
			f.takeRestartSteps(t.Context())

			got, _ := f.srv.opts.State.Operation(op.ID)
			rs := f.node.Restarts()
			if tt.fails != "" {
				if got.State != model.OperationFailed || got.Detail != tt.fails || len(rs) != 0 {
					t.Errorf("%s: %q, restarted %+v; want it failed, %q, nothing ended", got.State, got.Detail, rs, tt.fails)
				}
				return
			}
			if len(rs) != 1 || rs[0].Resume != tt.resume(first) || rs[0].Begin != tt.begin(first) {
				t.Errorf("restarted %+v; want resume %q, begin %q", rs, tt.resume(first), tt.begin(first))
			}
			if got.Fresh {
				t.Errorf("%+v says that it started afresh", got)
			}
		})
	}
}

// A daemon that stops as it checks what its look found has ended nothing: the next one
// says so, and starts nothing.
func TestRestartCutShortAsItChecksAgain(t *testing.T) {
	db := sqlitetest.Open(t)
	f, runs := unbegunFixture(t, db, "pid:20:20")
	r := behindIn(f, runs["pid:20:20"])
	_, op := f.restartAgent(t, r, "k-r10", false)
	stopping, stop := context.WithCancel(t.Context())
	kept := &fakeKept{}
	kept.restore = func() (bool, error) {
		if len(kept.restored) == 2 {
			stop()
		}
		return false, stopping.Err()
	}
	f.srv.opts.Transcripts = kept
	begun := r
	begun.Conversation.Title = "fix the parser"
	f.node.mu.Lock()
	f.node.sees = []node.Run{begun}
	f.node.mu.Unlock()
	f.takeRestartSteps(stopping)
	if got, _ := f.srv.opts.State.Operation(op.ID); got.State != model.OperationStarting || len(f.node.Restarts()) != 0 || len(kept.restored) != 2 {
		t.Fatalf("cut short: %s, restarted %+v, %d checks; want it starting, nothing ended, after two", got.State, f.node.Restarts(), len(kept.restored))
	}

	next := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	})
	next.node.set(begun)
	next.srv.Sync()
	next.takeRestartSteps(t.Context())
	const why = "the daemon stopped before it ended its Claude: nothing changed, so restart it again"
	if got, _ := next.srv.opts.State.Operation(op.ID); got.State != model.OperationFailed || got.Detail != why || len(next.node.Restarts()) != 0 {
		t.Errorf("the next daemon: %s, %q, restarted %+v; want it failed, %q", got.State, got.Detail, next.node.Restarts(), why)
	}
	if a := next.agentOf(t, r.Key); a.RunID != r.RunID || a.State != model.StateNeedsYou || a.Restart != nil {
		t.Errorf("its agent: %+v; want it as it was", a)
	}
}

func same(first string) string { return first }
func none(string) string       { return "" }

// A restart that didn't start fails with the node's words: the new Claude
// exiting, with the command that shows why; the run gone or another process
// in it, nothing ended; no runtime; tmux failing.
func TestRestartFailure(t *testing.T) {
	res := state.Resume{Dir: "/Users/test/projects/attn", Session: "00000000-0000-4000-8000-000000000001"}
	for _, tt := range []struct {
		err   error
		cause string
		says  string
	}{
		{fmt.Errorf("%w: run r-1 ended before Claude listed it", node.ErrExited), causeRestartCut, "Claude exited as attn restarted it; to see why, run this in a terminal: cd /Users/test/projects/attn && claude --resume 00000000-0000-4000-8000-000000000001"},
		{fmt.Errorf("%w: its pane runs another process", node.ErrNoRun), causeNoRun, "attn's tmux no longer ran its Claude as attn went to restart it, so nothing was ended: no such run: its pane runs another process"},
		{fmt.Errorf("%w: tmux isn't installed", node.ErrCantStart), causeCantStart, "can't start agents here: tmux isn't installed"},
		{fmt.Errorf("%w: in Ghostty", node.ErrInUse), causeInUse, "its conversation is open in another process: in Ghostty; end it there, then restart it here"},
		{errors.New("exit status 1"), causeTmux, "attn's tmux failed: exit status 1"},
	} {
		if got := restartFailure(tt.err, res, false, node.RunSpec{}); got.Cause != tt.cause || got.Text != tt.says {
			t.Errorf("%v: %+v, want %s: %q", tt.err, got, tt.cause, tt.says)
		}
	}
	// The desk's restart failure says so in the chief's words, with its recipe's
	// command, never an agent's claude --resume.
	desk := node.RunSpec{Dir: "/Users/test/.attn/chief", Resume: res.Session, Args: []string{"--restricted", "--name", "chief"}}
	got := restartFailure(fmt.Errorf("%w: run r-1 ended before Claude listed it", node.ErrExited), res, true, desk)
	want := "the chief's Claude exited as attn reloaded the desk; to see why, run this in a terminal: cd /Users/test/.attn/chief && claude --resume " +
		res.Session + " --restricted --name chief"
	if got.Cause != causeRestartCut || got.Text != want {
		t.Errorf("the desk's: %+v, want %q", got, want)
	}
}

// Restart all takes one restart per hosted agent that is behind; the API
// answers with their operations, and cancelling one answers it skipped,
// then that none is open.
func TestRestartAllAndCallOff(t *testing.T) {
	f, r := restartFixture(t)
	rec := f.send(t, http.MethodPost, "/v1/restarts", http.Header{"Idempotency-Key": {"k-all"}}, "")
	rs := decode[model.Restarts](t, rec, "application/json")
	if rec.Code != http.StatusCreated || len(rs.Operations) != 1 || rs.Operations[0].Agent != state.AgentID("local", r.Key) {
		t.Fatalf("POST /v1/restarts: %d %+v", rec.Code, rs)
	}
	path := "/v1/agents/" + state.AgentID("local", r.Key) + "/restart"
	// It waits: a turn of its own.
	working := r
	working.Activity, working.Because = model.ActivityRunning, ""
	f.node.set(working)
	f.srv.Sync()
	rec = f.send(t, http.MethodDelete, path, nil, "")
	if op := decode[model.Operation](t, rec, "application/json"); rec.Code != http.StatusOK || op.State != model.OperationSkipped {
		t.Errorf("DELETE: %d %+v", rec.Code, op)
	}
	if rec = f.send(t, http.MethodDelete, path, nil, ""); rec.Code != http.StatusConflict {
		t.Errorf("DELETE again: %d", rec.Code)
	}
}

// RunRestarts takes each step as it comes due, restart all's restarts a few
// at once.
func TestRunRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		keys := []string{"pid:1:1", "pid:2:2", "pid:3:3", "pid:4:4", "pid:5:5"}
		f, runs := hostingFixture(t, sqlitetest.Open(t), keys...)
		all := make([]node.Run, 0, len(runs))
		for _, k := range keys {
			r := runs[k]
			r.Version = "2.1.300"
			all = append(all, r)
		}
		f.node.mu.Lock()
		f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.Version = "2.1.301" })
		f.node.mu.Unlock()
		f.node.set(all...)
		f.srv.Sync()
		var (
			mu               sync.Mutex
			running, maximum int
		)
		release := make(chan struct{})
		f.node.restart = func(_ context.Context, spec node.RestartSpec) (node.Started, error) {
			mu.Lock()
			running++
			maximum = max(maximum, running)
			mu.Unlock()
			<-release
			mu.Lock()
			running--
			mu.Unlock()
			return node.Started{ID: spec.ID}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunRestarts(ctx)
		}()
		rec := f.send(t, http.MethodPost, "/v1/restarts", http.Header{"Idempotency-Key": {"k-all"}, "Content-Type": {"application/json"}}, `{"no_save":true}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /v1/restarts: %d %s", rec.Code, rec.Body)
		}
		for range keys {
			synctest.Wait()
			release <- struct{}{}
		}
		synctest.Wait()
		if n := len(f.node.Restarts()); n != len(keys) || maximum != restartConcurrency {
			t.Errorf("%d restarted, at most %d at once; want all %d, %d at once", n, maximum, len(keys), restartConcurrency)
		}
		cancel()
		<-done
	})
}

// A restart whose run ends while the Claude it hung up runs on, as the node
// reports, isn't failed at once: judging the runs fails it once the poll
// has seen that Claude end, saying why, its agent needing you.
func TestRestartOutlivedItsRun(t *testing.T) {
	f, r := restartFixture(t)
	if code, _ := f.restartAgent(t, r, "k-r1", false); code != http.StatusCreated {
		t.Fatalf("POST restart: %d", code)
	}
	f.node.restart = func(_ context.Context, spec node.RestartSpec) (node.Started, error) {
		f.node.mu.Lock()
		f.node.hosting = node.Hosting{Server: server1}
		f.node.mu.Unlock()
		return node.Started{ID: spec.ID}, fmt.Errorf("%w: pid %d", node.ErrNotExited, r.PID)
	}
	f.takeRestartSteps(t.Context())
	f.srv.recover(t.Context())
	if op, _ := f.srv.opts.State.Operation(operationID(t, "k-r1")); op.State != model.OperationStarting {
		t.Errorf("its run ended, the old Claude running on: %+v; want it starting still", op)
	}
	if a := f.agentOf(t, r.Key); a.Detail != fmt.Sprintf("the Claude attn hung up to restart it hasn't exited (pid %d)", r.PID) {
		t.Errorf("its card meanwhile: %q", a.Detail)
	}

	f.node.set()
	f.srv.Sync()
	f.srv.recover(t.Context())
	op, _ := f.srv.opts.State.Operation(operationID(t, "k-r1"))
	if op.State != model.OperationFailed || !strings.Contains(op.Detail, "took longer to exit than attn waits for it") {
		t.Errorf("once it ended: %+v", op)
	}
	if a := f.agentOf(t, r.Key); a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+op.Detail {
		t.Errorf("after: %s, %q", a.State, a.Detail)
	}
	if logs := f.log.String(); !strings.Contains(logs, `"cause":"not_exited"`) {
		t.Errorf("the log:\n%s", logs)
	}
}

// A restart whose hangup attn's tmux didn't answer isn't failed: once the old
// process has gone after all, with the new one having given up, attn starts the
// agent's session again, in a run of its own.
func TestRestartHungUpLate(t *testing.T) {
	f, r := restartFixture(t)
	if code, _ := f.restartAgent(t, r, "k-r1", false); code != http.StatusCreated {
		t.Fatalf("POST restart: %d", code)
	}
	f.node.restart = func(context.Context, node.RestartSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: timed out after 5s", node.ErrMaybeHungUp)
	}
	f.takeRestartSteps(t.Context())
	f.srv.recover(t.Context())
	if op, _ := f.srv.opts.State.Operation(operationID(t, "k-r1")); op.State != model.OperationStarting || len(f.node.Starts()) != 0 {
		t.Errorf("no answer to its hangup: %+v, started %+v; want it starting still", op, f.node.Starts())
	}

	f.node.mu.Lock()
	f.node.hosting = node.Hosting{Server: server1}
	f.node.mu.Unlock()
	f.node.set()
	f.srv.Sync()
	f.srv.recover(t.Context())
	if op, _ := f.srv.opts.State.Operation(operationID(t, "k-r1")); op.State != model.OperationFailed || !strings.Contains(op.Detail, "which ended later: attn resumes it") {
		t.Errorf("once it was hung up: %+v", op)
	}
	starts := f.node.Starts()
	if len(starts) != 1 || starts[0].ID == f.node.Restarts()[0].ID || starts[0].Resume != f.node.Restarts()[0].Resume || starts[0].Resume == "" {
		t.Fatalf("started %+v; want its session resumed once", starts)
	}
	again := r
	again.Key, again.PID, again.RunID, again.Version = "pid:21:21", 21, starts[0].ID, "2.1.301"
	f.node.set(again)
	f.srv.Sync()
	if a := f.agentOf(t, r.Key); a.State != model.StateNeedsYou || a.PID != 21 || a.Intent != model.IntentActive {
		t.Errorf("after: %+v", a)
	}
}

// A long-waiting start holds up no other restart's step: a save prompt that
// comes due meanwhile is typed while it waits.
func TestRestartStepsGoOnTheirOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, runs := hostingFixture(t, sqlitetest.Open(t), "pid:1:1", "pid:2:2")
		slow, saving := runs["pid:1:1"], runs["pid:2:2"]
		slow.Version, saving.Version = "2.1.300", "2.1.300"
		f.node.mu.Lock()
		f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.Version, c.Hooks.Installed = "2.1.301", true })
		f.node.mu.Unlock()
		f.node.set(slow, saving)
		f.srv.Sync()
		release := make(chan struct{})
		f.node.restart = func(_ context.Context, spec node.RestartSpec) (node.Started, error) {
			<-release
			return node.Started{ID: spec.ID}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.srv.RunRestarts(ctx)
		}()
		f.restartAgent(t, slow, "k-slow", false)
		synctest.Wait()
		if n := len(f.node.Restarts()); n != 1 {
			t.Fatalf("%d started, want the slow one", n)
		}
		f.restartAgent(t, saving, "k-save", true)
		synctest.Wait()
		f.node.mu.Lock()
		sent := slices.Clone(f.node.sends)
		f.node.mu.Unlock()
		if len(sent) != 1 || sent[0] != saving.RunID+" "+state.SavePrompt("Claude Code", "Claude") {
			t.Errorf("typed %q as the slow start waits; want the save prompt", sent)
		}
		close(release)
		synctest.Wait()
		cancel()
		<-done
	})
}
