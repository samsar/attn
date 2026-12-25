package tmux

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// ExecRun consumes the run's file and execs the command in its folder, with
// its env, PWD set, and tmux's pane variables taken from its own env. A file
// that isn't a run's is left alone.
func TestExecRun(t *testing.T) {
	dir := t.TempDir()
	// ExecRun changes directory; t.Chdir restores it.
	t.Chdir(t.TempDir())
	own := map[string]string{
		"TERM": "tmux-256color", "TERM_PROGRAM": "tmux", "TERM_PROGRAM_VERSION": "3.8", "COLORTERM": "truecolor",
		"TMUX": "/h/tmux/sock,7,0", "TMUX_PANE": "%0", "HOME": "/Users/server", "PATH": "/usr/bin:/bin",
	}
	for name, value := range own {
		t.Setenv(name, value)
	}
	s := New(shortDir(t), Options{})
	path, err := s.writeLaunch(Spec{ID: "r-0123456789ab", Dir: dir, Argv: []string{"/opt/test/claude", "--model", "opus;"},
		Env: []string{"HOME=/Users/test", "PATH=/opt/homebrew/bin:/usr/bin", "TERM=xterm-ghostty", "LC_TERMINAL=iTerm2", "PWD=/elsewhere"}})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the run's file: %v, %v; want mode 0600", info, err)
	}

	var ran []string
	var ranEnv []string
	err = ExecRun(path, noWait(t), io.Discard, func(argv0 string, argv, env []string) error {
		ran, ranEnv = append([]string{argv0}, argv...), env
		return errors.New("exec stopped by the test")
	})
	if err == nil || !strings.Contains(err.Error(), "exec stopped by the test") {
		t.Errorf("ExecRun = %v, want exec's error", err)
	}
	if want := []string{"/opt/test/claude", "/opt/test/claude", "--model", "opus;"}; !slices.Equal(ran, want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	want := []string{"HOME=/Users/test", "PATH=/opt/homebrew/bin:/usr/bin", "PWD=" + dir, "TERM=tmux-256color", "TERM_PROGRAM=tmux",
		"TERM_PROGRAM_VERSION=3.8", "COLORTERM=truecolor", "TMUX=/h/tmux/sock,7,0", "TMUX_PANE=%0"}
	slices.Sort(want)
	slices.Sort(ranEnv)
	if !slices.Equal(ranEnv, want) {
		t.Errorf("env %q, want %q", ranEnv, want)
	}
	if cwd, err := os.Getwd(); err != nil || !samePath(cwd, dir) {
		t.Errorf("ran in %q (%v), want %q", cwd, err, dir)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the run's file: %v, want it removed", err)
	}

	run := `{"dir":"/","argv":["/bin/sh"],"env":[]}`
	for name, tt := range map[string]struct{ dir, file, content string }{
		"junk":                {launchesName, "r-00000000000f", "not json"},
		"another's":           {launchesName, "r-00000000000f", `{"dir":"/","argv":["/bin/sh"],"env":[],"more":1}`},
		"no command":          {launchesName, "r-00000000000f", `{"dir":"/","argv":[],"env":[]}`},
		"not named by a run":  {launchesName, "notes.txt", run},
		"not in runs' folder": {"documents", "r-00000000000f", run},
	} {
		other := filepath.Join(t.TempDir(), tt.dir, tt.file)
		if err := os.MkdirAll(filepath.Dir(other), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(other, []byte(tt.content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := ExecRun(other, noWait(t), io.Discard, func(string, []string, []string) error { t.Errorf("%s: exec'd", name); return nil })
		if _, statErr := os.Stat(other); err == nil || statErr != nil {
			t.Errorf("%s: ExecRun = %v, file %v; want an error, the file left", name, err, statErr)
		}
	}
}

// A run that replaces a process waits as long as ExecRun's wait says for
// the run's env, says so on the pane, and writes its note (if any) before
// it starts.
func TestExecRunWaitsForTheProcessItReplaces(t *testing.T) {
	t.Chdir(t.TempDir())
	s := New(shortDir(t), Options{})
	env := []string{"HOME=/Users/test", "BUDGET=1"}
	gone := Process{PID: os.Getpid(), Start: time.Unix(1, 0)} // pid since reused
	const note = "attn restarted the desk onto build v2 (attn's build changed); your conversation continues"
	for _, tt := range []struct {
		name, note string
		want       []string
	}{
		{"with a note", note, []string{"attn: restarting Claude; waiting for the one before to exit", note}},
		{"without one", "", []string{"attn: restarting Claude; waiting for the one before to exit"}},
	} {
		path, err := s.writeLaunch(Spec{ID: "r-0123456789ab", Dir: t.TempDir(), Argv: []string{"/opt/test/claude"}, Env: env, Replaces: gone, Note: tt.note})
		if err != nil {
			t.Fatal(err)
		}
		var waitedWith []string
		wait := func(harness string, env []string) (string, time.Duration) {
			if harness != "" {
				t.Errorf("%s: a file naming no harness gave %q, want none", tt.name, harness)
			}
			waitedWith = env
			return "Claude", time.Second
		}
		var pane bytes.Buffer
		var execd bool
		err = ExecRun(path, wait, &pane, func(string, []string, []string) error {
			execd = true
			return errors.New("exec stopped by the test")
		})
		if !execd || !slices.Equal(waitedWith, env) {
			t.Errorf("%s: ExecRun = %v, exec'd %v; waited with %q, want %q", tt.name, err, execd, waitedWith, env)
		}
		if got := strings.Split(strings.TrimSuffix(pane.String(), "\n"), "\n"); !slices.Equal(got, tt.want) {
			t.Errorf("%s: the pane says %q, want %q", tt.name, got, tt.want)
		}
	}

	// A run that replaces nothing writes its note before it starts too: a new
	// desk says why attn began it.
	path, err := s.writeLaunch(Spec{ID: "r-0123456789ac", Dir: t.TempDir(), Argv: []string{"/opt/test/claude"}, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	var pane bytes.Buffer
	_ = ExecRun(path, noWait(t), &pane, func(string, []string, []string) error { return errors.New("exec stopped by the test") })
	if pane.String() != note+"\n" {
		t.Errorf("a new run wrote %q on its pane, want its note", pane.String())
	}
}

// A run file names its harness, whose shutdown a run replacing it waits
// out, in its words.
func TestExecRunNamesItsHarness(t *testing.T) {
	t.Chdir(t.TempDir())
	s := New(shortDir(t), Options{})
	gone := Process{PID: os.Getpid(), Start: time.Unix(1, 0)} // pid since reused
	path, err := s.writeLaunch(Spec{ID: "r-0123456789ad", Harness: "opencode", Dir: t.TempDir(), Argv: []string{"/opt/test/opencode"}, Replaces: gone})
	if err != nil {
		t.Fatal(err)
	}
	var asked string
	var pane bytes.Buffer
	_ = ExecRun(path, func(harness string, _ []string) (string, time.Duration) {
		asked = harness
		return "OpenCode", time.Second
	}, &pane, func(string, []string, []string) error { return errors.New("exec stopped by the test") })
	if asked != "opencode" || pane.String() != "attn: restarting OpenCode; waiting for the one before to exit\n" {
		t.Errorf("asked of %q; the pane says %q", asked, pane.String())
	}
}

// A run that replaces one had to quit first waits for as long as that may take
// as well.
func TestExecRunWaitsForTheOneItReplacesToQuit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, err := platform.ProcStart(os.Getpid())
		if err != nil {
			t.Fatal(err)
		}
		const exit = 2 * time.Second
		for quits, want := range map[bool]time.Duration{false: exit, true: exit + QuitWithin} {
			path, err := New(t.TempDir(), Options{}).writeLaunch(Spec{ID: "r-0123456789ab", Dir: t.TempDir(), Argv: []string{"/opt/test/codex"},
				Quits: quits, Replaces: Process{PID: os.Getpid(), Start: start}})
			if err != nil {
				t.Fatal(err)
			}
			began := time.Now()
			err = ExecRun(path, func(string, []string) (string, time.Duration) { return "Codex", exit }, io.Discard, func(string, []string, []string) error {
				t.Error("started beside the one it replaces")
				return nil
			})
			if waited := time.Since(began); err == nil || waited != want {
				t.Errorf("quits %t: ExecRun = %v after %s, want it to give up after %s", quits, err, waited, want)
			}
		}
	})
}

// noWait is an ExecRun wait that fails the test if called.
func noWait(t *testing.T) Shutdown {
	return func(string, []string) (string, time.Duration) {
		t.Error("asked how long to wait for a run that replaces nothing")
		return "", 0
	}
}

// fakeTmuxRun is a serverless tmux 3.8 whose new-session fails with
// "command too long"; it records the new-session args.
type fakeTmuxRun struct{ created []string }

func (f *fakeTmuxRun) run(_ context.Context, c procutil.Cmd) ([]byte, error) {
	switch {
	case slices.Contains(c.Args, "-V"):
		return []byte("tmux 3.8\n"), nil
	case slices.Contains(c.Args, "list-sessions"):
		return nil, &procutil.ExitError{Code: 1, Stderr: "no server running on " + c.Args[1]}
	case slices.Contains(c.Args, "new-session"):
		f.created = c.Args
	}
	return nil, &procutil.ExitError{Code: 1, Stderr: "command too long"}
}

// tmux's command line carries only the run id (the run's file holds the
// folder, args and env, so they don't show in ps). Create removes the file
// when tmux refuses, and sweeps unread files older than staleAfter.
func TestCreateHandsTheRunAFile(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &fakeTmuxRun{}
	s := New(shortDir(t), Options{
		LookPaths: func(string) []string { return []string{bin} }, Run: f.run,
		Exec: []string{"/opt/attn/attn", "exec-run"}, Verify: func(context.Context, string) bool { return true },
	})
	if err := os.MkdirAll(s.launchesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	stale, fresh := filepath.Join(s.launchesDir(), "r-000000000001"), filepath.Join(s.launchesDir(), "r-000000000002")
	for _, path := range []string{stale, fresh} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(stale, time.Now(), time.Now().Add(-2*staleAfter)); err != nil {
		t.Fatal(err)
	}

	spec := Spec{ID: "r-0123456789ab", Dir: "/Users/test/secret-folder", Argv: []string{"/opt/test/claude", "--secret-arg"}, Env: []string{"SECRET=value"}}
	_, err := s.Create(t.Context(), spec)
	if err == nil || !strings.Contains(err.Error(), "start run r-0123456789ab in attn's tmux: exit status 1: command too long") {
		t.Errorf("Create = %v, want tmux's refusal", err)
	}
	file := ""
	if i := slices.Index(f.created, "exec-run"); i >= 0 && i+1 < len(f.created) {
		file = f.created[i+1]
	}
	if !strings.HasPrefix(file, filepath.Join(s.launchesDir(), spec.ID)+"-") {
		t.Errorf("the run's file is %q, want it in %s by the run's id", file, s.launchesDir())
	}
	want := []string{"-S", s.Socket(), "-f", s.ConfigFile(), "new-session", "-d", "-P", "-F", serverFormat, "-s", spec.ID, "--", "/opt/attn/attn", "exec-run",
		file, ";", "set-option", "-t", "=r-0123456789ab:", "@attn_run", spec.ID}
	if !slices.Equal(f.created, want) {
		t.Errorf("tmux was asked %q, want %q", f.created, want)
	}
	files, err := os.ReadDir(s.launchesDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != filepath.Base(fresh) {
		t.Errorf("%d runs' files left, want the fresh one alone", len(files))
	}
}

// Create sweeps abandoned run files even when the server already hosts the
// run, the case that returns before writeLaunch.
func TestCreateSweepsAbandonedRunFiles(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "tmux")
	if err := os.WriteFile(bin, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	h := hostedTmux{}
	s := New(shortDir(t), Options{
		LookPaths: func(string) []string { return []string{bin} }, Run: h.run,
		Exec: []string{"/opt/attn/attn", "exec-run"}, Verify: func(context.Context, string) bool { return true },
	})
	if err := os.MkdirAll(s.launchesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	stale, fresh := filepath.Join(s.launchesDir(), "r-000000000001"), filepath.Join(s.launchesDir(), "r-000000000002")
	for _, path := range []string{stale, fresh} {
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(stale, time.Now(), time.Now().Add(-2*staleAfter)); err != nil {
		t.Fatal(err)
	}

	host, err := s.Create(t.Context(), Spec{ID: "r-0123456789ab", Dir: "/Users/test", Argv: []string{"/opt/test/claude"}})
	if err != nil || host.PID != 4242 {
		t.Fatalf("Create = %+v, %v; want the hosted server", host, err)
	}
	for path, want := range map[string]bool{stale: false, fresh: true} {
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s exists = %t, want %t (err %v)", path, err == nil, want, err)
		}
	}
}

// hostedTmux answers tmux's server query for a run already hosted.
type hostedTmux struct{}

func (hostedTmux) run(_ context.Context, c procutil.Cmd) ([]byte, error) {
	switch {
	case slices.Contains(c.Args, "-V"):
		return []byte("tmux 3.8\n"), nil
	case slices.Contains(c.Args, "display-message"):
		return []byte("4242 1700000000 3.8\nr-0123456789ab\n"), nil
	}
	return nil, &procutil.ExitError{Code: 1, Stderr: "unexpected tmux command"}
}

// Create refuses, before starting anything, an id unsafe as a file name,
// a relative folder or command, or an empty command.
func TestCreateRefuses(t *testing.T) {
	never := func(context.Context, procutil.Cmd) ([]byte, error) {
		t.Error("ran tmux")
		return nil, errors.New("no tmux")
	}
	exec := []string{"/opt/attn/attn", "exec-run"}
	good := Spec{ID: "r-0123456789ab", Dir: "/Users/test", Argv: []string{"/opt/test/claude"}}
	for _, tt := range []struct {
		name string
		exec []string
		spec func(*Spec)
		says string
	}{
		{"a path for an id", exec, func(s *Spec) { s.ID = "../r-1" }, "letters, digits and dashes only"},
		{"an empty id", exec, func(s *Spec) { s.ID = "" }, "letters, digits and dashes only"},
		{"a relative folder", exec, func(s *Spec) { s.Dir = "projects" }, "isn't absolute"},
		{"a relative command", exec, func(s *Spec) { s.Argv = []string{"claude"} }, "absolute path"},
		{"no command", exec, func(s *Spec) { s.Argv = nil }, "absolute path"},
		{"nothing for the pane to run", nil, func(*Spec) {}, "no command to start runs with"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spec := good
			tt.spec(&spec)
			s := New(t.TempDir(), Options{Run: never, Exec: tt.exec})
			if _, err := s.Create(t.Context(), spec); err == nil || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("Create = %v, want it to say %q", err, tt.says)
			}
		})
	}
}
