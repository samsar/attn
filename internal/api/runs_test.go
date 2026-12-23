package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// startRun sends a run's request under idempotency key key.
func (f *fixture) startRun(t *testing.T, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := http.Header{"Content-Type": {"application/json"}}
	if key != "" {
		h.Set("Idempotency-Key", key)
	}
	return f.send(t, http.MethodPost, "/v1/runs", h, body)
}

// runBody is the JSON request body for req.
func runBody(t *testing.T, req model.RunRequest) string {
	t.Helper()
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A run's id derives from its idempotency key (the same key, the same run)
// and names a tmux session.
func TestRunID(t *testing.T) {
	a, b := state.RunID("k-1"), state.RunID("k-2")
	if a != state.RunID("k-1") || a == b || !regexp.MustCompile(`^r-[0-9a-f]{12}$`).MatchString(a) {
		t.Errorf("runID: %q, %q", a, b)
	}
}

// A started run is noted on the server the node started it on, before any
// judging, which judges it by that server.
func TestStartRunNotesItsServer(t *testing.T) {
	db := sqlitetest.Open(t)
	f := newFixture(t, func(o *Options) { o.State = newTestState(t, db) })
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		return node.Started{ID: spec.ID, Server: server1}, nil
	}
	if rec := f.startRun(t, "k-1", runBody(t, model.RunRequest{Dir: t.TempDir()})); rec.Code != http.StatusCreated {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if live, err := db.LiveHosted(t.Context()); err != nil || len(live) != 1 || live[0].RunID != state.RunID("k-1") || live[0].Server != server1 {
		t.Errorf("live %+v, %v; want the run on %s", live, err, server1)
	}
}

// A run starts as asked under the id its key makes, and is answered with its
// agent once the node has seen it, or without one while it hasn't; the wait
// is bounded.
func TestStartRun(t *testing.T) {
	hosted := testRun("pid:5:5", model.ActivityNeedsYou, model.BecauseTurnDone)
	hosted.Terminal, hosted.RunID = model.TerminalTmux, state.RunID("k-1")
	f := newFixture(t, nil, hosted)
	var deadline time.Duration
	f.node.start = func(ctx context.Context, spec node.RunSpec) (node.Started, error) {
		if dl, ok := ctx.Deadline(); ok {
			deadline = time.Until(dl)
		}
		if spec.ID == state.RunID("k-1") {
			return node.Started{ID: spec.ID, Key: "pid:5:5"}, nil
		}
		return node.Started{ID: spec.ID}, nil
	}
	req := model.RunRequest{Dir: t.TempDir(), Args: []string{"--model", "opus"}, Env: []string{"HOME=/Users/test", "EMPTY="}}

	rec := f.startRun(t, "k-1", runBody(t, req))
	res := decode[model.RunResult](t, rec, "application/json")
	if rec.Code != http.StatusCreated || res.Run != (model.HostedRun{ID: state.RunID("k-1"), Runtime: model.RuntimeTmux, Dir: req.Dir}) {
		t.Errorf("%d, %+v", rec.Code, res.Run)
	}
	if a := res.Agent; a == nil || a.ID != state.AgentID("local", "pid:5:5") || a.Runtime != model.RuntimeTmux || a.RunID != state.RunID("k-1") {
		t.Errorf("its agent: %+v", a)
	}
	if want := []node.RunSpec{{ID: state.RunID("k-1"), Harness: "claude", Dir: req.Dir, Args: req.Args, Env: req.Env}}; !slices.EqualFunc(f.node.starts, want, sameSpec) {
		t.Errorf("started %+v, want %+v", f.node.starts, want)
	}
	if deadline <= 0 || deadline > startWait {
		t.Errorf("the start waited up to %v, want at most %v", deadline, startWait)
	}

	rec = f.startRun(t, "k-2", runBody(t, req))
	if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Run.ID != state.RunID("k-2") || res.Agent != nil {
		t.Errorf("a run not seen yet: %d, %+v", rec.Code, res)
	}
}

// attn.db keeps a run's resume-carrying arguments, not its positional
// prompt, while the run itself starts with everything asked for.
func TestStartRunKeepsResumeArgs(t *testing.T) {
	db := sqlitetest.Open(t)
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db, func(so *state.Options) {
			so.Carried = func(string, []string) ([]string, bool) {
				return []string{"--model", "opus"}, true
			}
		})
	})
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		return node.Started{ID: spec.ID, Key: "pid:7:7"}, nil
	}
	args := []string{"--model", "opus", "a prompt that must not be kept"}
	rec := f.startRun(t, "k-args", runBody(t, model.RunRequest{Dir: t.TempDir(), Args: args}))
	if rec.Code != http.StatusCreated {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if len(f.node.starts) != 1 || !slices.Equal(f.node.starts[0].Args, args) {
		t.Errorf("started %+v, want the arguments asked for", f.node.starts)
	}
	live, err := db.LiveHosted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 1 || !slices.Equal(live[0].Args, []string{"--model", "opus"}) {
		t.Errorf("recorded %+v, want only the arguments a resume carries", live)
	}
}

func sameSpec(a, b node.RunSpec) bool {
	return a.ID == b.ID && a.Harness == b.Harness && a.Dir == b.Dir && slices.Equal(a.Args, b.Args) && slices.Equal(a.Env, b.Env) &&
		a.Resume == b.Resume && a.Begin == b.Begin
}

// A run starts on the harness it asks for, else the daemon's default; one the
// node doesn't run is refused with nothing recorded or started.
func TestStartRunsHarness(t *testing.T) {
	dir := t.TempDir()
	for _, tt := range []struct {
		name, asked, def string
		status           int
		started          string
	}{
		{"none asked: the default", "", "claude", http.StatusCreated, "claude"},
		{"one asked", "claude", "claude", http.StatusCreated, "claude"},
		{"one the node doesn't run", "opencode", "claude", http.StatusConflict, ""},
		{"a default the node doesn't run", "", "codex", http.StatusConflict, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			f := newFixture(t, func(o *Options) {
				o.State = newTestState(t, db, func(so *state.Options) { so.DefaultHarness = tt.def })
			})
			rec := f.startRun(t, "k", runBody(t, model.RunRequest{Harness: tt.asked, Dir: dir}))
			live, err := db.LiveHosted(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if tt.started == "" {
				p := decode[model.Problem](t, rec, "application/problem+json")
				want := fmt.Sprintf("attn doesn't run %q here: it runs claude", cmp.Or(tt.asked, tt.def))
				if rec.Code != tt.status || p.Type != problemNoHarness || p.Detail != want || len(f.node.starts) != 0 || len(live) != 0 {
					t.Errorf("%d %s %q, started %+v, recorded %+v; want %d no-harness %q, nothing started or recorded",
						rec.Code, p.Type, p.Detail, f.node.starts, live, tt.status, want)
				}
				return
			}
			if rec.Code != tt.status || len(f.node.starts) != 1 || f.node.starts[0].Harness != tt.started || len(live) != 1 || live[0].Harness != tt.started {
				t.Errorf("%d, started %+v, recorded %+v; want %d, %s started and recorded", rec.Code, f.node.starts, live, tt.status, tt.started)
			}
		})
	}
}

// A run of a harness attn only observes (OpenCode) is refused in words with
// nothing recorded or started.
func TestStartRunOfAnObservedHarness(t *testing.T) {
	db := sqlitetest.Open(t)
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db)
	})
	f.node.harnesses = append(slices.Clone(testHarnesses), node.HarnessInfo{ID: "opencode", Name: "OpenCode", Capabilities: []string{"hooks", "versions"}})
	rec := f.startRun(t, "k", runBody(t, model.RunRequest{Harness: "opencode", Dir: t.TempDir()}))
	p := decode[model.Problem](t, rec, "application/problem+json")
	live, err := db.LiveHosted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || p.Type != problemCantStart || p.Detail != "can't start agents here: attn doesn't start OpenCode agents yet" ||
		len(f.node.starts) != 0 || len(live) != 0 {
		t.Errorf("%d %s %q, started %+v, recorded %+v", rec.Code, p.Type, p.Detail, f.node.starts, live)
	}
}

// A start that says create has its folder made, parents too, the node asked
// for no more; refused for anything else, or where it can't be made, it makes
// nothing and starts nothing.
func TestStartRunMakesItsFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	made := filepath.Join(dir, "new", "app")
	for _, body := range []string{
		runBody(t, model.RunRequest{Dir: made, Create: true, Env: []string{"HOME"}}),
		runBody(t, model.RunRequest{Dir: made, Create: true, Harness: "pi"}),
		runBody(t, model.RunRequest{Dir: filepath.Join(file, "app"), Create: true}),
	} {
		rec := f.startRun(t, "k", body)
		if _, err := os.Stat(filepath.Dir(made)); rec.Code < 400 || !os.IsNotExist(err) || len(f.node.starts) != 0 {
			t.Errorf("%s: %d, its folder %v, %d started; want nothing made or started", body, rec.Code, err, len(f.node.starts))
		}
	}
	rec := f.startRun(t, "k-1", runBody(t, model.RunRequest{Dir: made, Create: true}))
	if info, err := os.Stat(made); rec.Code != http.StatusCreated || err != nil || !info.IsDir() || len(f.node.starts) != 1 || f.node.starts[0].Dir != made || f.node.starts[0].Create {
		t.Errorf("%d %s; the folder %v; started %+v", rec.Code, rec.Body, err, f.node.starts)
	}
}

// What the daemon refuses before starting anything, and what a failed start
// answers.
func TestStartRunRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, key, body string
		status          int
		says            string
	}{
		{"no key", "", runBody(t, model.RunRequest{Dir: dir}), http.StatusBadRequest, "Idempotency-Key"},
		{"not JSON", "k", "dir=/tmp", http.StatusBadRequest, "decode the body"},
		{"an unknown field", "k", `{"dir":"` + dir + `","cmd":"sh"}`, http.StatusBadRequest, "unknown field"},
		{"a relative dir", "k", runBody(t, model.RunRequest{Dir: "projects/attn"}), http.StatusBadRequest, "absolute"},
		{"no dir", "k", `{}`, http.StatusBadRequest, "absolute"},
		{"a dir that isn't", "k", runBody(t, model.RunRequest{Dir: filepath.Join(dir, "gone")}), http.StatusBadRequest, "no such file"},
		{"a file", "k", runBody(t, model.RunRequest{Dir: file}), http.StatusBadRequest, "isn't a directory"},
		{"an env entry without =", "k", runBody(t, model.RunRequest{Dir: dir, Env: []string{"HOME"}}), http.StatusBadRequest, "NAME=value"},
		{"an env entry without a name", "k", runBody(t, model.RunRequest{Dir: dir, Env: []string{"=x"}}), http.StatusBadRequest, "NAME=value"},
		{"a NUL", "k", runBody(t, model.RunRequest{Dir: dir, Args: []string{"a\x00b"}}), http.StatusBadRequest, "NUL"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, nil)
			rec := f.startRun(t, tt.key, tt.body)
			p := decode[model.Problem](t, rec, "application/problem+json")
			if rec.Code != tt.status || !strings.Contains(p.Detail, tt.says) || len(f.node.starts) != 0 {
				t.Errorf("%d %q, %d started; want %d saying %q, none started", rec.Code, p.Detail, len(f.node.starts), tt.status, tt.says)
			}
		})
	}

	for _, tt := range []struct {
		name   string
		err    error
		status int
		typ    string
		says   string
	}{
		{"no tmux", fmt.Errorf("%w: tmux isn't installed: install it with brew install tmux", node.ErrCantStart), http.StatusServiceUnavailable,
			problemCantStart, "brew install tmux"},
		{"exited", fmt.Errorf("%w: run r-1 ended", node.ErrExited), http.StatusUnprocessableEntity,
			problemExited, "to see why, run it in a terminal: cd " + dir + " && claude --model 'opus 5'"},
		{"a harness the node refuses", fmt.Errorf("%w: %w: %q", node.ErrCantStart, node.ErrNoHarness, "claude"), http.StatusConflict,
			problemNoHarness, `attn doesn't run "claude" here`},
		{"anything else", errors.New("tmux: exit status 1"), http.StatusInternalServerError, problemInternal, "exit status 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, tt.err }
			rec := f.startRun(t, "k", runBody(t, model.RunRequest{Dir: dir, Args: []string{"--model", "opus 5"}}))
			p := decode[model.Problem](t, rec, "application/problem+json")
			if rec.Code != tt.status || p.Type != tt.typ || !strings.Contains(p.Detail, tt.says) {
				t.Errorf("%d %s %q; want %d %s saying %q", rec.Code, p.Type, p.Detail, tt.status, tt.typ, tt.says)
			}
		})
	}
}
