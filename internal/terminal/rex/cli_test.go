package rex

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

// fakeCLI writes an executable at dir/name that prints its arguments and
// its environment's variable names, one per line, and exits 0.
func fakeCLI(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\nfor a in \"$@\"; do printf 'arg %s\\n' \"$a\"; done\nenv | cut -d= -f1 | sed 's/^/env /'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The CLI runs by its path, every call starting with --autostart=false and
// each argument passed as is, spaces and quotes included, with the board's
// environment minus Rex's pane, its client and anything a call doesn't
// need; a CLI with no path means no Rex, like no server.
func TestCLIRun(t *testing.T) {
	path := fakeCLI(t, filepath.Join(t.TempDir(), "Rex Server.app"), "rex")
	t.Setenv("REX_SESSION", boardSession)
	t.Setenv("REX_BLOCK", boardBlock)
	t.Setenv("REX_CLIENT", appClient)
	t.Setenv("ATTN_TEST_SECRET", "x")
	t.Setenv("HOME", "/Users/test")
	out, err := CLI{Path: path}.Run(t.Context(), "send", "-s", otherSession, "--", `/a b/attn "x"`)
	if err != nil {
		t.Fatal(err)
	}
	var args, env []string
	for line := range strings.Lines(string(out)) {
		kind, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if kind == "arg" {
			args = append(args, value)
		} else {
			env = append(env, value)
		}
	}
	if want := []string{"--autostart=false", "send", "-s", otherSession, "--", `/a b/attn "x"`}; !slices.Equal(args, want) {
		t.Errorf("args %q, want %q", args, want)
	}
	for _, name := range []string{"REX_SESSION", "REX_BLOCK", "REX_CLIENT", "ATTN_TEST_SECRET"} {
		if slices.Contains(env, name) {
			t.Errorf("the CLI got $%s: %q", name, env)
		}
	}
	if !slices.Contains(env, "HOME") {
		t.Errorf("the CLI got no $HOME, by which it finds the server: %q", env)
	}

	_, err = CLI{}.Run(t.Context(), "client", "ls", "--json")
	if err := failed(err); !errors.Is(err, errNoServer) {
		t.Errorf("no CLI: %v, want no server", err)
	}
}

// The CLI's exit status says what failed: 3 an unknown session or block, 4
// no server; anything else is a failure to ask, quoting the CLI.
func TestFailed(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want error
	}{
		{nil, nil},
		{notFoundErr, terminal.ErrNotFound},
		{noServerErr, errNoServer},
		{refusedErr, terminal.ErrFailed},
		{&procutil.ExitError{Code: 2, Stderr: "Error: unknown flag: --bogus"}, terminal.ErrFailed},
		{procutil.ErrTimeout, terminal.ErrFailed},
	} {
		got := failed(tt.err)
		if !errors.Is(got, tt.want) || (tt.want == nil) != (got == nil) {
			t.Errorf("failed(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
	if got := failed(refusedErr); !strings.Contains(got.Error(), "not accepting actions") {
		t.Errorf("%v: the CLI's words are gone", got)
	}
	// An unrecognized failure keeps the CLI's exit status for a toast to show;
	// a recognized one, or a CLI that didn't exit, has none.
	usage := &procutil.ExitError{Code: 2, Stderr: "Error: unknown flag: --bogus"}
	if cli, ok := errors.AsType[*CLIError](failed(usage)); !ok || cli.Exit.Code != 2 || !errors.Is(failed(usage), usage) {
		t.Errorf("failed(%v): %+v, want the CLI's exit status, 2", usage, cli)
	}
	for _, err := range []error{notFoundErr, noServerErr, procutil.ErrTimeout} {
		if cli, ok := errors.AsType[*CLIError](failed(err)); ok {
			t.Errorf("failed(%v) shows the CLI's exit status %+v", err, cli)
		}
	}
}

// A call runs within the caller's deadline when that is sooner than
// callTimeout: one whose deadline has passed runs nothing and fails as out
// of time, a failure to ask Rex.
func TestCLIRunWithinTheCallersDeadline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rex")
	ran := filepath.Join(dir, "ran")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := CLI{Path: path}.Run(ctx, "client", "ls", "--json")
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(failed(err), terminal.ErrFailed) {
		t.Errorf("a call past the caller's deadline: %v, want it out of time", err)
	}
	if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the CLI ran past the caller's deadline: %v", err)
	}
}

// The board finds the CLI in REX_BIN_DIR when it runs in Rex, else where
// Rex installs its server under HOME, else on PATH, taking the first
// executable file; a REX_BIN_DIR inherited outside Rex, a relative one,
// and a relative PATH result are skipped.
func TestPath(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin dir")
	inBinDir := fakeCLI(t, binDir, "rex")
	home := filepath.Join(root, "home")
	installed := fakeCLI(t, filepath.Dir(filepath.Join(home, serverCLI)), "rex")
	onPath := func(string) (string, error) { return "/opt/test/bin/rex", nil }
	relative := func(string) (string, error) { return "rex", nil }
	nowhere := func(string) (string, error) { return "", errors.New("not on PATH") }
	env := func(vars ...string) func(string) string {
		return func(name string) string {
			for i := 0; i+1 < len(vars); i += 2 {
				if vars[i] == name {
					return vars[i+1]
				}
			}
			return ""
		}
	}
	for _, tt := range []struct {
		name     string
		inRex    bool
		getenv   func(string) string
		lookPath func(string) (string, error)
		want     string
	}{
		{"in Rex", true, env("REX_BIN_DIR", binDir, "HOME", home), onPath, inBinDir},
		{"elsewhere, REX_BIN_DIR inherited", false, env("REX_BIN_DIR", binDir, "HOME", home), onPath, installed},
		{"in Rex, REX_BIN_DIR relative", true, env("REX_BIN_DIR", "bin dir", "HOME", home), onPath, installed},
		{"in Rex, no CLI in REX_BIN_DIR", true, env("REX_BIN_DIR", root, "HOME", home), onPath, installed},
		{"not installed, on PATH", false, env("HOME", root), onPath, "/opt/test/bin/rex"},
		{"PATH relative", false, env("HOME", root), relative, ""},
		{"nowhere", false, env(), nowhere, ""},
	} {
		if got := Path(tt.inRex, tt.getenv, tt.lookPath); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Rex comes to the front through open, by its bundle id, with no
// permission to ask.
func TestActivate(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	fake := filepath.Join(dir, "open")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho \"$*\" >> '"+calls+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := openPath
	openPath = fake
	t.Cleanup(func() { openPath = saved })
	if err := Activate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(calls); err != nil || string(b) != "-b com.superlogical.rex\n" {
		t.Errorf("open ran with %q, %v", b, err)
	}
	openPath = filepath.Join(dir, "missing")
	if err := Activate(t.Context()); err == nil {
		t.Error("a missing open brought Rex to the front")
	}
}
