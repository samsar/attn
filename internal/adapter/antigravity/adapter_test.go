package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal/locate"
)

func describeEvent(e model.HookEvent) string { return fmt.Sprintf("%+v", e) }

func TestTheHarness(t *testing.T) {
	a := New(Config{LookPath: func(name string) (string, error) { return "/found/" + name, nil }})
	if a.ID() != "antigravity" || a.Name() != "Antigravity" || a.Path() != "/found/agy" {
		t.Errorf("%q, %q at %q", a.ID(), a.Name(), a.Path())
	}
	if got := New(Config{Bin: "/mine/agy"}).Path(); got != "/mine/agy" {
		t.Errorf("configured, at %q", got)
	}
	if got := New(Config{LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}).Path(); got != "" {
		t.Errorf("not installed, at %q", got)
	}
	if got := a.Rules(); got != (harness.Rules{ByProcess: true, NeverBySession: true, RecordsWaits: true, RecordsTurns: true, RecordsWork: true}) {
		t.Errorf("rules %+v", got)
	}
}

// A list of processes that can't be read fails the look, so only Antigravity's
// agents are marked.
func TestNoListOfProcesses(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.agy(100)
		w.listErr = errors.New("no such luck")
		if obs, err := w.a.Observe(t.Context()); err == nil || len(obs.Runs) != 0 {
			t.Errorf("%d runs, %v; want an error", len(obs.Runs), err)
		}
	})
}

// plugin writes attn's plugin folder in agy, as agy is to load it.
func (w *world) plugin(hooks string) {
	w.t.Helper()
	dir := filepath.Join(w.home, "config", "plugins", "attn")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	for name, text := range map[string]string{"plugin.json": `{"name":"attn","version":"1.0.0"}`, "hooks.json": hooks} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
}

func TestHooksInstalled(t *testing.T) {
	set := func(events ...string) string {
		out := make([]string, 0, len(events))
		for _, e := range events {
			out = append(out, `"`+e+`":[{"type":"command","command":"/opt/attn hook antigravity `+e+`","timeout":2}]`)
		}
		return `{"attn":{` + strings.Join(out, ",") + `}}`
	}
	inWorld(t, func(t *testing.T, w *world) {
		if w.a.HooksInstalled() {
			t.Error("installed in a home without it")
		}
		for _, tt := range []struct {
			name, hooks string
			want        bool
		}{
			{"both", set(HookPreInvocation, HookStop), true},
			{"one alone", set(HookStop), false},
			{"another's words", strings.ReplaceAll(set(HookPreInvocation, HookStop), "antigravity", "claude"), false},
			{"another's set", strings.Replace(set(HookPreInvocation, HookStop), `"attn"`, `"theirs"`, 1), false},
			{"no JSON", "{", false},
			{"both again", set(HookPreInvocation, HookStop, "PreToolUse"), true},
		} {
			w.plugin(tt.hooks)
			for range 2 {
				if got := w.a.HooksInstalled(); got != tt.want {
					t.Errorf("%s: installed = %v, want %v", tt.name, got, tt.want)
				}
			}
		}
		if err := os.Remove(filepath.Join(w.home, "config", "plugins", "attn", "plugin.json")); err != nil {
			t.Fatal(err)
		}
		if w.a.HooksInstalled() {
			t.Error("installed without its plugin.json, which agy needs")
		}
	})
}

// Nothing the adapter does writes in agy's home: it installs no hook there.
func TestNothingIsWrittenInAgysHome(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.cfg.Run = func(context.Context, procutil.Cmd) ([]byte, error) { return []byte("1.6.4\n"), nil }
		w.restart()
		p := onTurn(w, at(w.now, 1, stepTool, statusWaiting).calls("run_command"))
		before := listing(t, w.home)
		w.look()
		w.a.HooksInstalled()
		w.a.InstalledVersion(os.Args[0])
		w.a.Recheck(node.ProcessKey(100, p.Start))
		if _, err := w.a.Launch(node.RunSpec{}); err == nil {
			t.Error("it started one")
		}
		w.end(100)
		w.look()
		w.look()
		if after := listing(t, w.home); !maps.Equal(before, after) {
			t.Errorf("files %v became %v", before, after)
		}
	})
}

// The installed version is asked for once a file, in a home of its own and with
// updates off, and one that doesn't say is left alone a while.
func TestInstalledVersion(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "agy")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("one")
	says, fails := "1.6.4\n", error(nil)
	var asked []procutil.Cmd
	var log bytes.Buffer
	logged := func(when, level string, times int) {
		t.Helper()
		if n := strings.Count(log.String(), "level="+level); n != times || strings.Contains(log.String(), "PLANTED") {
			t.Errorf("%s: %d lines of %s, want %d:\n%s", when, n, level, times, log.String())
		}
	}
	a := New(Config{Now: func() time.Time { return now }, Log: slog.New(slog.NewTextHandler(&log, nil)), Run: func(_ context.Context, c procutil.Cmd) ([]byte, error) {
		asked = append(asked, c)
		return []byte(says), fails
	}})
	want := func(when, version string, times int) {
		t.Helper()
		if got := a.InstalledVersion(path); got != version || len(asked) != times {
			t.Errorf("%s: %q after asking %d times, want %q after %d", when, got, len(asked), version, times)
		}
	}
	want("at first", "1.6.4", 1)
	want("again", "1.6.4", 1)
	c := asked[0]
	env := strings.Join(c.Env, "\n")
	if c.Path != path || strings.Join(c.Args, " ") != "--version" || !strings.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=1") || !strings.Contains(env, "HOME="+c.Dir) || c.Dir == "" {
		t.Errorf("asked by %q %q in %q with\n%s", c.Path, c.Args, c.Dir, env)
	}
	if c.Timeout <= 0 || c.WaitDelay <= 0 || c.Timeout+c.WaitDelay > 21*time.Second || c.MaxStdout == 0 {
		t.Errorf("asked with no bounds: %v and %v, %d bytes", c.Timeout, c.WaitDelay, c.MaxStdout)
	}
	if _, err := os.Stat(c.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("its home is still there: %v", err)
	}
	write("another")
	says = "agy: who knows"
	want("updated, to one that doesn't say", "", 2)
	want("at once again", "", 2)
	logged("one that doesn't say", "WARN", 1)
	now = now.Add(versionRetry)
	says, fails = "1.6.5", &procutil.ExitError{Code: 1, Stderr: "PLANTED"}
	want("later, failing", "", 3)
	now = now.Add(versionRetry)
	want("later, failing again", "", 4)
	logged("failing", "WARN", 2)
	now = now.Add(versionRetry)
	fails = nil
	want("later still", "1.6.5", 5)
	logged("once it says", "INFO", 1)
	if got := a.InstalledVersion(""); got != "" {
		t.Errorf("of none: %q", got)
	}
	if got := a.InstalledVersion(path + ".gone"); got != "" {
		t.Errorf("of one that isn't there: %q", got)
	}
}

// The real process table: an agy started by a link of another name and moved
// aside by an update since, holding its lock, its database and its log as agy
// does.
func TestARealProcess(t *testing.T) {
	w := newWorld(t)
	w.now = time.Now()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agy, link := filepath.Join(bin, "agy"), filepath.Join(bin, "gravity")
	if err := os.WriteFile(agy, program, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agy, link); err != nil {
		t.Fatal(err)
	}
	lock, log := w.path(locksDir, convA+lockEnd), w.path(logDir, "cli-20261224_1.log")
	w.write(lock, "")
	w.newLog(log, "1.6.4")
	w.write(log, showsLine(time.Now(), convA))
	w.steps(convA)
	cmd := exec.Command(link)
	cmd.Dir = bin
	cmd.Env = append(os.Environ(), holdsEnv+"="+strings.Join([]string{lock, w.path(stepsName(convA)), log}, "\n"))
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := false
	defer func() {
		if !ended {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if exe, err := platform.ProcExe(cmd.Process.Pid); err == nil && strings.Contains(exe, "rosetta") {
		t.Skip("this Linux runs programs in an emulator, whose own file /proc names")
	}
	w.steps(convA, at(time.Now(), 0, stepPrompt, statusDone), at(time.Now(), 1, stepTool, statusWaiting).calls("run_command"))
	w.summary(convA, row{status: summaryRunning})
	if err := os.Rename(agy, agy+".1798086561585268000.old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agy, []byte("the new one"), 0o700); err != nil {
		t.Fatal(err)
	}

	a := New(Config{
		Bin: agy, Home: w.home, UID: os.Getuid(), lookLimit: time.Minute, observeLimit: 5 * time.Minute,
		// Another agy that runs on this machine has its files in another home, and so could be anywhere here.
		Processes: func() ([]platform.Proc, error) {
			procs, err := platform.Processes()
			return slices.DeleteFunc(procs, func(p platform.Proc) bool { return p.PID != cmd.Process.Pid }), err
		},
		Locate: func(int) (locate.Place, error) { return locate.Place{TTY: "/dev/ttys001"}, nil },
	})
	find := func() *node.Run {
		t.Helper()
		obs, err := a.Observe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range obs.Runs {
			if r.PID == cmd.Process.Pid {
				return &r
			}
		}
		return nil
	}
	if r := find(); r == nil || said(*r) != saysApproval || r.Conversation.SessionID != convA || r.Version != "1.6.4" || r.Cwd != bin {
		t.Errorf("%+v", r)
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	ended = true
	if find() == nil {
		t.Error("gone at the first look without it")
	}
	if find() != nil {
		t.Error("still there at the second")
	}
}

// holdsEnv names the files this program holds open, one a line, when run as an
// agy.
const holdsEnv = "ATTN_TEST_HOLDS"

// TestMain has this program hold files open as an agy does, for
// TestARealProcess, until its stdin ends.
func TestMain(m *testing.M) {
	if holds := os.Getenv(holdsEnv); holds != "" {
		os.Exit(hold(holds))
	}
	// A test that doesn't say where agy is finds none, never yours.
	if err := os.Setenv("PATH", filepath.Join(os.TempDir(), "no-programs")); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// hold is what this program does as an agy that holds paths open, one a line.
func hold(paths string) int {
	for path := range strings.SplitSeq(paths, "\n") {
		if _, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Print(".")
	if _, err := os.Stdin.Read(make([]byte, 1)); err == nil {
		return 1
	}
	return 0
}
