package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/state/statetest"
	"github.com/samsar/attn/internal/terminal/locate"
)

const fakeClaude = "/opt/test/bin/claude"

var testNow = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

// gonePIDs are the fixtures' pids whose process is gone.
var gonePIDs = map[int]bool{9001: true, 9002: true}

const fakeDaemon = 4000

// fakeStart is the kernel start time the tests give pid.
func fakeStart(pid int) (time.Time, error) {
	if gonePIDs[pid] {
		return time.Time{}, fmt.Errorf("pid %d: %w", pid, platform.ErrNoProcess)
	}
	return time.UnixMicro(1_790_000_000_000_000 + int64(pid)), nil
}

func pidKey(pid int) string {
	start, _ := fakeStart(pid)
	return fmt.Sprintf("pid:%d:%d", pid, start.UnixMicro())
}

// rig is an Adapter over a fake claude and a temporary config dir.
type rig struct {
	t         *testing.T
	configDir string
	output    []byte // what the fake claude prints
	runErr    error
	cmds      []procutil.Cmd
	lookups   int
	now       time.Time
	kernel    sync.Mutex        // guards what ProcInfo reads, against a node's loop (says)
	starts    map[int]time.Time // overrides fakeStart
	procErrs  map[int]error     // what the kernel fails to say of each pid
	parents   map[int]int       // each pid's parent; none by default
	groups    map[int]int       // each pid's process group; its own by default
	dead      map[int]bool      // the pids that ended, their parents yet to collect them
	located   []int             // the pids Locate was asked about
	locateErr error
	adapter   *Adapter
}

// fakePlace is where the tests put pid: in iTerm2, on a tty named for it.
func fakePlace(pid int) locate.Place {
	return locate.Place{TTY: fmt.Sprintf("/dev/ttys%03d", pid%1000), App: model.TerminalITerm2}
}

func newHarness(t *testing.T, cfg func(*Config)) *rig {
	t.Helper()
	h := &rig{t: t, configDir: t.TempDir(), now: testNow, starts: map[int]time.Time{}, procErrs: map[int]error{}, parents: map[int]int{}, groups: map[int]int{}}
	c := Config{
		ConfigDir: h.configDir,
		WorkDir:   "/tmp/attn-home",
		Env:       []string{"PATH=/usr/bin", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CONFIG_DIR=" + h.configDir},
		Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			h.cmds = append(h.cmds, c)
			return h.output, h.runErr
		},
		LookPath: func(file string) (string, error) {
			h.lookups++
			if file != "claude" {
				t.Errorf("LookPath(%q), want claude", file)
			}
			return fakeClaude, nil
		},
		Self: fakeDaemon,
		ProcInfo: func(pid int) (platform.Proc, error) {
			h.kernel.Lock()
			defer h.kernel.Unlock()
			if err := h.procErrs[pid]; err != nil {
				return platform.Proc{}, err
			}
			start, ok := h.starts[pid]
			if !ok {
				var err error
				if start, err = fakeStart(pid); err != nil {
					return platform.Proc{}, err
				}
			}
			return platform.Proc{PID: pid, PPID: h.parents[pid], PGID: cmp.Or(h.groups[pid], pid), Start: start, Dead: h.dead[pid]}, nil
		},
		Locate: func(pid int) (locate.Place, error) {
			h.located = append(h.located, pid)
			if h.locateErr != nil {
				return locate.Place{}, h.locateErr
			}
			return fakePlace(pid), nil
		},
		Now: func() time.Time { return h.now },
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if cfg != nil {
		cfg(&c)
	}
	h.adapter = New(c)
	return h
}

// says has change alter what the kernel says of the pids while a node's loop
// runs, which may be asking.
func (h *rig) says(change func()) {
	h.kernel.Lock()
	defer h.kernel.Unlock()
	change()
}

func (h *rig) fixture(name string) {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "agents", name))
	if err != nil {
		h.t.Fatal(err)
	}
	h.output = b
}

func (h *rig) observe() harness.Observation {
	h.t.Helper()
	obs, err := h.adapter.Observe(h.t.Context())
	if err != nil {
		h.t.Fatalf("Observe: %v", err)
	}
	return obs
}

// mapped is the part of a run the status mapping decides.
type mapped struct {
	key      string
	activity model.Activity
	because  model.Because
	detail   string
}

func mappedRuns(runs []node.Run) []mapped {
	out := make([]mapped, 0, len(runs))
	for _, r := range runs {
		out = append(out, mapped{r.Key, r.Activity, r.Because, r.Detail})
	}
	return out
}

func TestObserveFixtures(t *testing.T) {
	needsApproval := func(key, detail string) mapped {
		return mapped{key, model.ActivityNeedsYou, model.BecauseApproval, detail}
	}
	dialog := func(key, detail string) mapped {
		return mapped{key, model.ActivityNeedsYou, model.BecauseDialog, detail}
	}
	turnDone := func(key, detail string) mapped {
		return mapped{key, model.ActivityNeedsYou, model.BecauseTurnDone, detail}
	}
	running := func(key, detail string) mapped { return mapped{key, model.ActivityRunning, "", detail} }

	recorded := []mapped{
		running(pidKey(4276), "busy"),
		running(pidKey(4729), "busy"),
		turnDone(pidKey(5157), "turn done"),
		turnDone(pidKey(6829), "turn done"),
		turnDone(pidKey(6935), "turn done"),
		turnDone(pidKey(7087), "turn done"),
		turnDone(pidKey(7190), "turn done"),
		turnDone(pidKey(50876), "turn done"),
		turnDone(pidKey(31823), "turn done"),
	}
	recordedAll := append([]mapped{turnDone("bg:a1b2c3d4", "done")}, recorded...)

	tests := []struct {
		fixture          string
		want             []mapped
		skipped, ignored int
	}{
		{fixture: "recorded-2.1.288.json", want: recorded},
		{fixture: "recorded-2.1.288-all.json", want: recordedAll},
		{
			fixture: "waiting-for.json",
			want: []mapped{
				needsApproval(pidKey(1001), "permission prompt"),
				needsApproval(pidKey(1002), "sandbox request"),
				needsApproval(pidKey(1003), "worker request"),
				{pidKey(1004), model.ActivityNeedsYou, model.BecauseQuestion, "input needed"},
				dialog(pidKey(1005), "dialog open"),
				dialog(pidKey(1006), "goal proposal"),
				dialog(pidKey(1007), "waiting"),
			},
		},
		{
			fixture: "background.json",
			want: []mapped{
				running("bg:0a1b2c3d", "working"),
				running("bg:1a1b2c3d", "working"),
				needsApproval("bg:2a1b2c3d", "permission prompt"),
				{"bg:3a1b2c3d", model.ActivityNeedsYou, model.BecauseQuestion, "waiting for you"}, // no state to say what it needs
				turnDone("bg:4a1b2c3d", "done"),
				{"bg:5a1b2c3d", model.ActivityNeedsYou, model.BecauseError, "failed"},
				{"bg:6a1b2c3d", model.ActivityEnded, "", "stopped"},
				turnDone(pidKey(2008), "turn done"),
				{"bg:8a1b2c3d", model.ActivityUnknown, "", `unknown: state "paused"`},
				dialog("bg:9a1b2c3d", "goal proposal"),
				running("bg:7a1b2c3d", "working"),
			},
		},
		{
			fixture: "unknown.json",
			want: []mapped{
				{pidKey(3001), model.ActivityUnknown, "", "unknown: no status"},
				{pidKey(3002), model.ActivityUnknown, "", `unknown: status "thinking"`},
				running(pidKey(3006), "busy"), // its duplicate is dropped
			},
			// no pid, 42, null, a string pid, and gone pid 9001
			skipped: 5,
			ignored: 1, // kind daemon
		},
		{fixture: "empty.json", want: []mapped{}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			h := newHarness(t, nil)
			h.fixture(tt.fixture)
			obs := h.observe()
			if got := mappedRuns(obs.Runs); !slices.Equal(got, tt.want) {
				t.Errorf("runs:\n got %v\nwant %v", got, tt.want)
			}
			if obs.Skipped != tt.skipped || obs.Ignored != tt.ignored {
				t.Errorf("skipped %d, ignored %d; want %d, %d", obs.Skipped, obs.Ignored, tt.skipped, tt.ignored)
			}
			// Every run names its harness and the poll as its source: the control
			// plane takes an agent's harness from it.
			for _, r := range obs.Runs {
				if r.Harness != ID || r.By != node.ByPoll {
					t.Errorf("%s: harness %q, by %q; want %q, %q", r.Key, r.Harness, r.By, ID, node.ByPoll)
				}
			}
		})
	}
}

// A run's place is looked up once per process: again only for a new pid
// under the same key (a respawned background job), or after a failed
// lookup.
func TestObservePlacesRuns(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(`[
		{"pid": 4276, "cwd": "/Users/test/a", "kind": "interactive", "sessionId": "s-a", "status": "busy"},
		{"pid": 2001, "id": "0a1b2c3d", "cwd": "/Users/test/b", "kind": "background", "sessionId": "s-b", "state": "working"},
		{"id": "1a1b2c3d", "cwd": "/Users/test/c", "kind": "background", "sessionId": "s-c", "state": "working"}
	]`)
	runs := h.observe().Runs
	if runs[0].TTY != "/dev/ttys276" || runs[0].Terminal != model.TerminalITerm2 || runs[1].TTY != "/dev/ttys001" || runs[2].TTY != "" || runs[2].Terminal != "" {
		t.Errorf("runs placed %+v", runs)
	}
	h.observe()
	if !slices.Equal(h.located, []int{4276, 2001}) {
		t.Errorf("located %v; want each live pid once", h.located)
	}

	h.output = []byte(`[{"pid": 2002, "id": "0a1b2c3d", "cwd": "/Users/test/b", "kind": "background", "sessionId": "s-b", "state": "working"}]`)
	if runs := h.observe().Runs; runs[0].TTY != "/dev/ttys002" {
		t.Errorf("the respawned job is placed at %q", runs[0].TTY)
	}

	h.located, h.locateErr = nil, errors.New("sysctl failed")
	h.output = []byte(`[{"pid": 4300, "cwd": "/Users/test/d", "kind": "interactive", "sessionId": "s-d", "status": "busy"}]`)
	if runs := h.observe().Runs; runs[0].TTY != "" || runs[0].Terminal != "" {
		t.Errorf("a run that couldn't be placed: %+v", runs[0])
	}
	h.locateErr = nil
	if runs := h.observe().Runs; runs[0].TTY != "/dev/ttys300" || !slices.Equal(h.located, []int{4300, 4300}) {
		t.Errorf("placed again: %q, located %v", runs[0].TTY, h.located)
	}
}

// A session whose process has ended has no run, though its parent hasn't
// collected it and Claude lists it still.
func TestObserveADeadSession(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(`[
		{"pid": 4276, "cwd": "/Users/test/a", "kind": "interactive", "sessionId": "s-a", "status": "idle"},
		{"pid": 4277, "cwd": "/Users/test/b", "kind": "interactive", "sessionId": "s-b", "status": "idle"}
	]`)
	if obs := h.observe(); len(obs.Runs) != 2 {
		t.Fatalf("%d runs, want both", len(obs.Runs))
	}
	h.dead = map[int]bool{4276: true}
	if obs := h.observe(); len(obs.Runs) != 1 || obs.Runs[0].PID != 4277 || obs.Skipped != 1 {
		t.Errorf("runs %+v, %d skipped; want the live one alone", obs.Runs, obs.Skipped)
	}
}

// Only a process seen dead takes its session off the board: while its process
// can't be read, however long, the node keeps its run.
func TestAnUnreadableSessionStays(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, nil)
		h.output = []byte(`[{"pid": 4276, "cwd": "/Users/test/a", "kind": "interactive", "sessionId": "s-a", "status": "idle"}]`)
		n := local.New(harness.NewRegistry(h.adapter), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
		// look is the runs the node has an hour on.
		look := func() []node.Run {
			time.Sleep(time.Hour)
			synctest.Wait()
			return n.Snapshot().Runs
		}
		was := look()
		if len(was) != 1 || was[0].Activity != model.ActivityNeedsYou {
			t.Fatalf("runs %+v, want its session's", was)
		}
		h.says(func() { h.procErrs[4276] = syscall.EAGAIN })
		if runs := look(); len(runs) != 1 || runs[0].Key != was[0].Key || runs[0].Activity != model.ActivityUnknown {
			t.Errorf("unreadable: runs %+v; want it still, unknown", runs)
		}
		h.says(func() { delete(h.procErrs, 4276) })
		if runs := look(); len(runs) != 1 || runs[0].Key != was[0].Key || runs[0].Activity != was[0].Activity {
			t.Errorf("read again: runs %+v; want it as it was", runs)
		}
		h.says(func() { h.dead = map[int]bool{4276: true} })
		if runs := look(); len(runs) != 0 {
			t.Errorf("dead: runs %+v, want none", runs)
		}
	})
}

// Attn started anew, a session at work is so at the first look, or, where its
// process can't be read or its status is new to attn, unknown until both can be
// told.
func TestAcrossAStart(t *testing.T) {
	const listed = `[{"pid": 4276, "cwd": "/Users/test/a", "kind": "interactive", "sessionId": "s-a", "status": %q}]`
	for _, tt := range []struct {
		name       string
		lose, back func(h *rig, status *string)
	}{
		{
			"its process can't be read",
			func(h *rig, _ *string) { h.says(func() { h.procErrs[4276] = syscall.EAGAIN }) },
			func(h *rig, _ *string) { h.says(func() { delete(h.procErrs, 4276) }) },
		},
		{
			"its status is new to attn",
			func(_ *rig, status *string) { *status = "thinking" },
			func(_ *rig, status *string) { *status = "busy" },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var cfg Config
				status := "busy"
				h := newHarness(t, func(c *Config) {
					c.Run = func(context.Context, procutil.Cmd) ([]byte, error) {
						return fmt.Appendf(nil, listed, status), nil
					}
					cfg = *c
				})
				statetest.AcrossAStart(t, statetest.Harness{
					Node: func() statetest.Node {
						return local.New(harness.NewRegistry(New(cfg)), local.Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
					},
					Lose: func() { tt.lose(h, &status) },
					Back: func() { tt.back(h, &status) },
				})
			})
		})
	}
}

func TestObserveBadOutput(t *testing.T) {
	for _, fixture := range []string{"not-array.json", "malformed.json"} {
		h := newHarness(t, nil)
		h.fixture(fixture)
		if _, err := h.adapter.Observe(t.Context()); !errors.Is(err, ErrBadOutput) {
			t.Errorf("%s: err = %v, want ErrBadOutput", fixture, err)
		}
	}
}

// The poll runs exactly `claude agents --json`, never --all, within its
// bounds, in the attn home, with the session variables scrubbed.
func TestObserveCommand(t *testing.T) {
	h := newHarness(t, nil)
	h.fixture("empty.json")
	h.observe()
	h.observe()

	if len(h.cmds) != 2 {
		t.Fatalf("%d runs, want 2", len(h.cmds))
	}
	c := h.cmds[0]
	if c.Path != fakeClaude || !slices.Equal(c.Args, []string{"agents", "--json"}) {
		t.Errorf("ran %s %q, want %s [agents --json]", c.Path, c.Args, fakeClaude)
	}
	if c.Dir != "/tmp/attn-home" || c.Timeout != 5*time.Second || c.MaxStdout != 1<<20 || c.MaxStderr != 64<<10 {
		t.Errorf("dir %q, timeout %s, caps %d/%d", c.Dir, c.Timeout, c.MaxStdout, c.MaxStderr)
	}
	if want := []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=" + h.configDir}; !slices.Equal(c.Env, want) {
		t.Errorf("env = %q, want %q", c.Env, want)
	}
	if h.lookups != 2 {
		t.Errorf("claude resolved %d times, want once per attempt", h.lookups)
	}
}

func TestObserveClaudePath(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.ClaudeBin = "/opt/other/claude" })
	h.fixture("empty.json")
	if obs := h.observe(); obs.Path != "/opt/other/claude" || h.lookups != 0 {
		t.Errorf("Path %q with %d lookups, want ATTN_CLAUDE_BIN and none", obs.Path, h.lookups)
	}

	h = newHarness(t, func(c *Config) { c.ClaudeBin = "bin/claude" })
	if _, err := h.adapter.Observe(t.Context()); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a relative ATTN_CLAUDE_BIN gave %v", err)
	}

	h = newHarness(t, func(c *Config) {
		c.LookPath = func(string) (string, error) { return "", &exec.Error{Name: "claude", Err: exec.ErrNotFound} }
	})
	if obs, err := h.adapter.Observe(t.Context()); err != nil || obs.Path != "" || len(obs.Runs) != 0 {
		t.Errorf("not installed: %+v, %v; want nothing there, and no failure", obs, err)
	}
	// A session that runs says that claude is gone, not that there is none.
	start, _ := fakeStart(1001)
	record := fmt.Sprintf(`{"pid":1001,"procStart":%q,"status":"idle"}`, start.UTC().Format(procStartLayout))
	if err := os.MkdirAll(filepath.Join(h.configDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	for what, text := range map[string]string{
		"open": record, "whose record is half written": record[:20], "whose start is in a form attn doesn't know": `{"pid":1001,"procStart":"4242","status":"idle"}`,
	} {
		if err := os.WriteFile(filepath.Join(h.configDir, "sessions", "1001.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := h.adapter.Observe(t.Context()); !errors.Is(err, ErrClaudeNotFound) {
			t.Errorf("with a session %s: %v, want ErrClaudeNotFound", what, err)
		}
	}
}

func TestObserveRunFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.runErr = &procutil.ExitError{Code: 1, Stderr: "boom"}
	_, err := h.adapter.Observe(t.Context())
	if _, ok := errors.AsType[*procutil.ExitError](err); !ok {
		t.Fatalf("err = %v, want the *procutil.ExitError", err)
	}
	if !strings.Contains(err.Error(), "claude agents --json") {
		t.Errorf("err = %q doesn't say what failed", err)
	}
}

// A start time the kernel won't give, for a reason other than the process
// being gone, fails the attempt rather than silently dropping a session.
func TestObserveProcStartFailure(t *testing.T) {
	h := newHarness(t, func(c *Config) {
		c.ProcInfo = func(int) (platform.Proc, error) { return platform.Proc{}, syscall.EPERM }
	})
	h.fixture("waiting-for.json")
	if _, err := h.adapter.Observe(t.Context()); !errors.Is(err, syscall.EPERM) {
		t.Errorf("err = %v, want EPERM", err)
	}
}

// Every string from Claude is cleaned and capped before it goes anywhere.
func TestObserveCleansStrings(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(`[{"pid": 1001, "kind": "interactive",
		"cwd": "/Users/test/evil\n\u001b[2Jdir",
		"name": "\u001b]52;c;aGk=\u0007` + strings.Repeat("n", 300) + `",
		"sessionId": "00000000-0000-4000-8000-000000001001",
		"status": "waiting", "waitingFor": "dialog\u009b31m open` + strings.Repeat("w", 200) + `"}]`)
	obs := h.observe()
	if len(obs.Runs) != 1 {
		t.Fatalf("runs = %v", obs.Runs)
	}
	r := obs.Runs[0]
	for what, s := range map[string]string{"cwd": r.Cwd, "name": r.Name, "detail": r.Detail} {
		if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || (r >= 0x7f && r <= 0x9f) }) {
			t.Errorf("%s keeps a control character: %q", what, s)
		}
	}
	if r.Cwd != "/Users/test/evil [2Jdir" {
		t.Errorf("cwd = %q", r.Cwd)
	}
	if n := len([]rune(r.Name)); n != 200 {
		t.Errorf("name has %d runes, want the 200 cap", n)
	}
	if n := len([]rune(r.Detail)); n != 120 || r.Because != model.BecauseDialog {
		t.Errorf("detail %q (%d runes, %s), want a dialog capped at 120", r.Detail, n, r.Because)
	}
}

// Debug lines about unreadable files carry the run key and the errno,
// never a path, which would name the user and their projects.
func TestDebugLogNamesNoPaths(t *testing.T) {
	var logs strings.Builder
	h := newHarness(t, func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	const session = "00000000-0000-4000-8000-000000001001"
	cwd := "/Users/test/projects/alpha"
	transcript := filepath.Join(h.configDir, "projects", encodeProjectDir(cwd), session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"ai-title","aiTitle":"alpha"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(h.configDir, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "1001.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.output = []byte(`[{"pid":1001,"cwd":"` + cwd + `","kind":"interactive","sessionId":"` + session + `","status":"busy"}]`)
	if r := findRun(t, h.observe(), pidKey(1001)); r.Conversation.Title != "alpha" {
		t.Fatalf("title %q", r.Conversation.Title)
	}

	// The transcript turns unreadable.
	if err := os.Chmod(transcript, 0o000); err != nil {
		t.Fatal(err)
	}
	h.output = []byte(`[{"pid":1001,"cwd":"` + cwd + `","kind":"interactive","sessionId":"` + session + `","status":"idle"}]`)
	h.observe()

	out := logs.String()
	for _, want := range []string{
		`"msg":"session registry unreadable","run":"` + pidKey(1001) + `","err":"decode session registry: `,
		`"msg":"transcript unreadable","run":"` + pidKey(1001) + `","errno":"EACCES"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %s in the log:\n%s", want, out)
		}
	}
	if strings.Contains(out, h.configDir) || strings.Contains(out, "/Users/") {
		t.Errorf("the log names a path:\n%s", out)
	}
}

func TestErrAttr(t *testing.T) {
	_, err := os.Open(filepath.Join(t.TempDir(), "missing"))
	if got := ErrAttr(err); got.Key != "errno" || got.Value.String() != "ENOENT" {
		t.Errorf("ErrAttr(%v) = %v, want errno ENOENT", err, got)
	}
	if got := ErrAttr(errNotRegular); got.Key != "err" || got.Value.String() != "not a regular file" {
		t.Errorf("ErrAttr(errNotRegular) = %v", got)
	}
	if got := ErrAttr(fmt.Errorf("read: %w", syscall.EIO)); got.Value.String() != "EIO" {
		t.Errorf("a wrapped errno logs as %v", got)
	}
}

// attn's own claude -p /usage, a child of the daemon, is never shown,
// even if it exits before its print-session registry record is read; nor
// is one a daemon-run wrapper forked, in the wrapper's group. Other
// children of the daemon's parent are shown, as is a session in a group
// whose leader is gone.
func TestObserveIgnoresAttnsOwnSessions(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(`[
		{"pid": 1001, "kind": "interactive", "cwd": "/tmp/attn-home", "sessionId": "00000000-0000-4000-8000-000000001001", "status": "busy"},
		{"pid": 1002, "kind": "interactive", "cwd": "/Users/test/projects/curio", "sessionId": "00000000-0000-4000-8000-000000001002", "status": "idle"},
		{"pid": 1003, "kind": "interactive", "cwd": "/tmp/attn-home", "sessionId": "00000000-0000-4000-8000-000000001003", "status": "busy"},
		{"pid": 1004, "kind": "interactive", "cwd": "/Users/test/projects/attn", "sessionId": "00000000-0000-4000-8000-000000001004", "status": "idle"},
		{"pid": 1005, "kind": "interactive", "cwd": "/Users/test/projects/protos", "sessionId": "00000000-0000-4000-8000-000000001005", "status": "idle"}
	]`)
	h.parents[1001] = fakeDaemon
	h.parents[1002] = fakeDaemon + 1
	h.parents[1003], h.groups[1003], h.parents[7000] = 7000, 7000, fakeDaemon   // a wrapper the daemon ran
	h.parents[1004], h.groups[1004], h.parents[7100] = 7100, 7100, fakeDaemon+1 // a wrapper in a terminal
	h.parents[1005], h.groups[1005] = fakeDaemon+1, 9001                        // its group's leader gone
	obs := h.observe()
	pids := make([]int, 0, len(obs.Runs))
	for _, r := range obs.Runs {
		pids = append(pids, r.PID)
	}
	if !slices.Equal(pids, []int{1002, 1004, 1005}) || obs.Ignored != 2 {
		t.Errorf("runs of pids %v, ignored %d; want 1002, 1004 and 1005", pids, obs.Ignored)
	}
}
