package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/samsar/attn/internal/procutil"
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
		{"a default the node doesn't run", "", "meridian", http.StatusConflict, ""},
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

// A harness attn only watches starts nothing, and leaves no run or folder
// behind.
func TestStartRunOfAWatchedHarness(t *testing.T) {
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = append(slices.Clip(known), model.HarnessWords{ID: "third", Word: "Third", Command: "third", Facts: model.HarnessFacts{Watched: true}})
	db := sqlitetest.Open(t)
	f := newFixture(t, func(o *Options) { o.State = newTestState(t, db) })
	f.node.harnesses = append(slices.Clone(testHarnesses), node.HarnessInfo{ID: "third", Name: "Third", Capabilities: []string{"hooks", "versions"}})
	dir := filepath.Join(t.TempDir(), "new")
	rec := f.startRun(t, "k", runBody(t, model.RunRequest{Harness: "third", Dir: dir, Create: true}))
	p := decode[model.Problem](t, rec, "application/problem+json")
	live, err := db.LiveHosted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || p.Type != problemCantStart || p.Detail != "attn doesn't start Third yet; run third in a terminal, and it is on the board" || len(f.node.starts) != 0 || len(live) != 0 {
		t.Errorf("%d %s %q, started %+v, recorded %+v", rec.Code, p.Type, p.Detail, f.node.starts, live)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder was made: %v", err)
	}
}

// A harness attn has on this Mac alone starts here, and on no host, whether or not
// that answers, with nothing recorded or made there.
func TestStartRunOfAHarnessOfThisMacAlone(t *testing.T) {
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = append(slices.Clip(known), model.HarnessWords{ID: "third", Word: "Third", Facts: model.HarnessFacts{LocalOnly: true}})
	db := sqlitetest.Open(t)
	box := newFakeNode()
	at := &model.Host{Name: "box", Kind: model.HostKindSSH, Harnesses: []model.HostHarness{{ID: "third", Name: "Third"}}}
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db)
		o.Hosts = boxHosts{local: o.Node, box: box, status: at}
	})
	f.node.harnesses = append(slices.Clone(testHarnesses), node.HarnessInfo{ID: "third", Name: "Third", Capabilities: []string{"hosts_alone"}})
	dir := filepath.Join(t.TempDir(), "new")
	for _, answers := range []model.HostState{model.HostConnected, model.HostOffline} {
		at.State = answers
		rec := f.startRun(t, "k-"+string(answers), runBody(t, model.RunRequest{Host: "box", Harness: "third", Dir: dir, Create: true}))
		p := decode[model.Problem](t, rec, "application/problem+json")
		live, err := db.LiveHosted(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if rec.Code != http.StatusConflict || p.Type != problemNoHarness || p.Detail != "attn doesn't start Third on a host yet" ||
			len(f.node.starts)+len(box.starts) != 0 || len(live) != 0 {
			t.Errorf("on a host that is %s: %d %s %q, recorded %+v", answers, rec.Code, p.Type, p.Detail, live)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the folder was made: %v", err)
		}
	}
}

// Codex starts on this Mac and on a host alike, by the arguments attn starts one
// with, attn's hooks put in it first where asked; one signed out there starts
// nothing, saying what signs it in.
func TestStartRunOfCodex(t *testing.T) {
	codex := node.HarnessInfo{ID: "codex", Name: "Codex", Capabilities: []string{"arguments", "hosts_alone"}}
	at := &model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Harnesses: []model.HostHarness{{ID: "codex", Name: "Codex", SignedIn: new(true)}}}
	f := newFixture(t, func(o *Options) { o.Hosts = boxHosts{local: o.Node, box: o.Node, status: at} })
	f.node.harnesses = append(slices.Clone(testHarnesses), codex)
	args := []string{"-s", "read-only"}

	rec := f.startRun(t, "k-box", runBody(t, model.RunRequest{Host: "box", Harness: "codex", Dir: "/srv/code", Hooks: true, Args: args}))
	if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Harness != "codex" || len(f.node.starts) != 1 ||
		!strings.HasPrefix(f.node.starts[0].ID, "box/") || !f.node.starts[0].Hooks || !slices.Equal(f.node.starts[0].Args, args) {
		t.Errorf("on box: %d %+v, asked %+v", rec.Code, res, f.node.starts)
	}
	at.Harnesses[0].SignedIn = new(false)
	rec = f.startRun(t, "k-out", runBody(t, model.RunRequest{Host: "box", Harness: "codex", Dir: "/srv/code"}))
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != problemSignedOut ||
		!strings.Contains(p.Detail, "attn host signin box --harness codex") || len(f.node.starts) != 1 {
		t.Errorf("signed out: %d %s %q, asked %+v", rec.Code, p.Type, p.Detail, f.node.starts)
	}
	rec = f.startRun(t, "k-here", runBody(t, model.RunRequest{Harness: "codex", Dir: t.TempDir(), Args: args}))
	if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Harness != "codex" ||
		len(f.node.starts) != 2 || strings.Contains(f.node.starts[1].ID, "/") || !slices.Equal(f.node.starts[1].Args, args) {
		t.Errorf("here: %d %+v, asked %+v", rec.Code, res, f.node.starts)
	}
}

// openCodeHarnesses is a node's harnesses with OpenCode's, as its adapter
// lists its capabilities.
func openCodeHarnesses() []node.HarnessInfo {
	return append(slices.Clone(testHarnesses), node.HarnessInfo{ID: "opencode", Name: "OpenCode",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}})
}

// A run of OpenCode starts as Claude's does, the answer naming its harness;
// an argument OpenCode can't start with is refused in its words, nothing
// recorded or started; a start OpenCode's adapter refuses (attn's plugin
// missing) is 503 can't-start.
func TestStartRunOfOpenCode(t *testing.T) {
	db := sqlitetest.Open(t)
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, db)
	})
	f.node.harnesses = openCodeHarnesses()
	f.node.refuses = func(harness string, argv []string) string {
		if harness == "opencode" && slices.Contains(argv, "--session") {
			return "attn chooses the session: leave out --session"
		}
		return ""
	}
	dir := t.TempDir()
	rec := f.startRun(t, "k-1", runBody(t, model.RunRequest{Harness: "opencode", Dir: dir, Args: []string{"--auto"}}))
	res := decode[model.RunResult](t, rec, "application/json")
	if rec.Code != http.StatusCreated || res.Harness != "opencode" || res.Replaces != nil ||
		len(f.node.starts) != 1 || f.node.starts[0].Harness != "opencode" || !slices.Equal(f.node.starts[0].Args, []string{"--auto"}) {
		t.Errorf("started: %d %+v, node asked %+v", rec.Code, res, f.node.starts)
	}

	rec = f.startRun(t, "k-2", runBody(t, model.RunRequest{Harness: "opencode", Dir: dir, Args: []string{"--session", "ses_x"}}))
	p := decode[model.Problem](t, rec, "application/problem+json")
	live, err := db.LiveHosted(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusBadRequest || p.Type != problemBadRequest || p.Detail != "attn chooses the session: leave out --session" ||
		len(f.node.starts) != 1 || len(live) != 1 {
		t.Errorf("a refused argument: %d %s %q, started %+v, recorded %+v", rec.Code, p.Type, p.Detail, f.node.starts, live)
	}

	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
		return node.Started{}, fmt.Errorf("%w: attn's plugin in OpenCode is missing or from another attn, so attn wouldn't see this agent: attn install hooks", node.ErrCantStart)
	}
	rec = f.startRun(t, "k-3", runBody(t, model.RunRequest{Harness: "opencode", Dir: dir}))
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusServiceUnavailable || p.Type != problemCantStart ||
		!strings.HasSuffix(p.Detail, "attn install hooks") {
		t.Errorf("the plugin missing: %d %s %q", rec.Code, p.Type, p.Detail)
	}

	// default: opencode, and no harness asked for.
	byDefault := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Harnesses, so.DefaultHarness = openCodeHarnesses(), "opencode" })
	})
	byDefault.node.harnesses = openCodeHarnesses()
	rec = byDefault.startRun(t, "k-4", runBody(t, model.RunRequest{Dir: dir}))
	if res := decode[model.RunResult](t, rec, "application/json"); rec.Code != http.StatusCreated || res.Harness != "opencode" ||
		len(byDefault.node.starts) != 1 || byDefault.node.starts[0].Harness != "opencode" {
		t.Errorf("by default: %d %+v, node asked %+v", rec.Code, res, byDefault.node.starts)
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

// hostOpenCode has f's node show an OpenCode agent st recorded as hosted,
// doing activity, and returns its run.
func hostOpenCode(t *testing.T, f *fixture, st *state.State, activity model.Activity) node.Run {
	t.Helper()
	if err := st.BeginHosted(node.RunSpec{ID: "r-000000000001", Harness: "opencode", Dir: "/Users/test/projects/proj"}, testStart); err != nil {
		t.Fatal(err)
	}
	r := node.Run{
		Key: "opencode:ses_a", Harness: "opencode", Kind: model.KindInteractive, Cwd: "/Users/test/projects/proj",
		TTY: "/dev/ttys010", Terminal: model.TerminalTmux, RunID: "r-000000000001",
		Pane:         node.Pane{Key: "pid:900:1", PID: 900, RunID: "r-000000000001", Screen: true},
		Conversation: node.Conversation{SessionID: "ses_a", Title: "a task"}, Activity: activity,
	}
	if activity == model.ActivityNeedsYou {
		r.Because = model.BecauseTurnDone
	}
	f.node.set(r)
	f.srv.Sync()
	f.node.hosting = node.Hosting{Server: server1, Runs: []string{r.RunID}}
	f.srv.recover(t.Context())
	return r
}

// A done with process end that its key answers again, or that is refused,
// stops no turn: a key used for another action is 422 with none stopped,
// and done retried under its own key stops none again.
func TestDoneStopsATurnOnce(t *testing.T) {
	st := newTestState(t, sqlitetest.Open(t), func(o *state.Options) { o.Harnesses = openCodeHarnesses() })
	f := newFixture(t, func(o *Options) { o.State = st })
	f.node.harnesses = openCodeHarnesses()
	f.node.interrupt = func(node.InterruptSpec) (bool, error) { return true, nil }
	id := state.AgentID("local", hostOpenCode(t, f, st, model.ActivityRunning).Key)
	path := "/v1/agents/" + id + "/actions/"
	end := `{"process":"end"}`
	if rec := f.send(t, http.MethodPost, path+"seen", hdr("k1", "application/json"), ""); rec.Code != http.StatusOK {
		t.Fatalf("seen: %d %s", rec.Code, rec.Body)
	}
	if rec := f.send(t, http.MethodPost, path+"done", hdr("k1", "application/json"), end); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("done under seen's key: %d %s, want 422", rec.Code, rec.Body)
	}
	if rec := f.send(t, http.MethodPost, path+"done", hdr("k2", "application/json"), `{"process":"end","note":"x"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("done with a note: %d %s, want 400", rec.Code, rec.Body)
	}
	if len(f.node.interrupts) != 0 {
		t.Fatalf("interrupts %+v for refused requests, want none", f.node.interrupts)
	}
	for range 2 {
		if rec := f.send(t, http.MethodPost, path+"done", hdr("k3", "application/json"), end); rec.Code != http.StatusOK {
			t.Fatalf("done: %d %s", rec.Code, rec.Body)
		}
	}
	if len(f.node.interrupts) != 1 {
		t.Errorf("interrupts %+v, want one: done again under its key stops nothing", f.node.interrupts)
	}
}

// Done with process end on a working hosted OpenCode agent stops its turn
// first, then ends its TUI; where no server runs or the interrupt fails,
// its event says the turn goes on, and the log says a failure's cause at
// warn, never OpenCode's words. Done leaving the process stops neither, and
// on an idle agent ends its TUI alone.
func TestDoneStopsAnOpenCodeTurn(t *testing.T) {
	failed := &procutil.ExitError{Code: 1, Stderr: "Session ses_a not found"}
	for _, tt := range []struct {
		name      string
		activity  model.Activity
		process   model.ProcessChoice
		interrupt func(node.InterruptSpec) (bool, error)
		asked     bool
		says, log string
	}{
		{"working, ended", model.ActivityRunning, model.ProcessEnd, func(node.InterruptSpec) (bool, error) { return true, nil }, true, "attn ended its OpenCode",
			`"level":"INFO","msg":"stopped the turn of an agent you archived"`},
		{"working, no server", model.ActivityRunning, model.ProcessEnd, func(node.InterruptSpec) (bool, error) { return false, node.ErrNoProcess }, true,
			"attn ended its OpenCode · its turn goes on in OpenCode's server: attn couldn't stop it (OpenCode's server isn't running)", `"outcome":"no server"`},
		{"working, failed", model.ActivityRunning, model.ProcessEnd, func(node.InterruptSpec) (bool, error) { return false, fmt.Errorf("opencode api: %w", failed) }, true,
			"its turn goes on in OpenCode's server: attn couldn't stop it (opencode api: exit status 1: Session ses_a not found)",
			`"level":"WARN","msg":"couldn't stop the turn of an agent you archived"`},
		{"working, left", model.ActivityRunning, model.ProcessKeep, nil, false, "you left its OpenCode running", ""},
		{"idle", model.ActivityNeedsYou, model.ProcessEnd, nil, false, "attn ended its OpenCode", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := newTestState(t, sqlitetest.Open(t), func(o *state.Options) { o.Harnesses = openCodeHarnesses() })
			f := newFixture(t, func(o *Options) { o.State = st })
			stoppedFirst := false
			f.node.harnesses = openCodeHarnesses()
			if tt.interrupt != nil {
				f.node.interrupt = func(spec node.InterruptSpec) (bool, error) {
					stoppedFirst = len(f.node.stops) == 0 // Interrupt holds the node's lock
					return tt.interrupt(spec)
				}
			}
			r := hostOpenCode(t, f, st, tt.activity)
			id := state.AgentID("local", r.Key)
			rec := f.send(t, http.MethodPost, "/v1/agents/"+id+"/actions/done", hdr("k", "application/json"), `{"process":"`+string(tt.process)+`"}`)
			res := decode[model.ActionResult](t, rec, "application/json")
			if rec.Code != http.StatusOK {
				t.Fatalf("done: %d %s", rec.Code, rec.Body)
			}
			if asked := len(f.node.interrupts) == 1 && f.node.interrupts[0] == (node.InterruptSpec{Harness: "opencode", Session: "ses_a", Run: r.Key}); asked != tt.asked || (asked && !stoppedFirst) {
				t.Errorf("interrupts %+v, want asked %v, before any stop", f.node.interrupts, tt.asked)
			}
			f.srv.recover(t.Context())
			if ends := tt.process == model.ProcessEnd; (res.Ending == r.RunID) != ends || slices.Equal(f.node.stops, []string{r.RunID}) != ends {
				t.Errorf("ending %q, stopped %q; want its TUI ended %v", res.Ending, f.node.stops, ends)
			}
			events, err := st.Events(id, 0, 10)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(events.Events, func(e model.AgentEvent) bool { return strings.HasSuffix(e.Summary, " · "+tt.says) }) {
				t.Errorf("events %+v, want one ending %q", events.Events, tt.says)
			}
			if logs := f.log.String(); !strings.Contains(logs, tt.log) || strings.Contains(logs, "not found") {
				t.Errorf("logs %s, want %s and nothing OpenCode said", logs, tt.log)
			}
		})
	}
}
