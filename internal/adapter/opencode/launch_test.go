package opencode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

const (
	minted  = "ses_fffe5d2c3a1bABCDEFabcdef12"
	resumed = "ses_fakedone0002"
)

// hosted returns an adapter that starts runs: opencode at bin (a stand-in,
// never OpenCode), this attn's plugin installed for attn, an executable of
// the test's own.
func hosted(t *testing.T, bin string) (*Adapter, Config) {
	t.Helper()
	attn := filepath.Join(t.TempDir(), "attn")
	if err := os.WriteFile(attn, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	files, err := PluginFiles(attn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallPlugin(config, files); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Bin: bin, Attn: attn, ConfigDir: config, Database: filepath.Join(t.TempDir(), "opencode.db")}
	return New(cfg), cfg
}

// standIn is the stand-in opencode under testdata.
func standIn(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs("testdata/opencode-standin.sh")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// envOf is the value of name in env, and whether env sets it.
func envOf(env []string, name string) (string, bool) {
	for _, kv := range env {
		if n, v, _ := strings.Cut(kv, "="); n == name {
			return v, true
		}
	}
	return "", false
}

// Launch starts `opencode --session <id>` for a begin and a resume alike,
// carrying --auto however it is spelled and, on a begin alone, the prompt.
// Its environment turns tabs off, merged into your own CLI settings, and
// drops OpenCode's password, its client and route, and what ties it to the
// session that ran attn new.
func TestLaunch(t *testing.T) {
	bin := standIn(t)
	a, _ := hosted(t, bin)
	for _, tt := range []struct {
		name string
		spec node.RunSpec
		argv []string
	}{
		{"a begin", node.RunSpec{Begin: minted}, []string{bin, "--session", minted}},
		{"a resume", node.RunSpec{Resume: resumed}, []string{bin, "--session", resumed}},
		{"a begin with --auto and a prompt", node.RunSpec{Begin: minted, Args: []string{"--auto", "--prompt", "fix it"}},
			[]string{bin, "--session", minted, "--auto", "--prompt", "fix it"}},
		{"-p on a begin", node.RunSpec{Begin: minted, Args: []string{"-p", "fix it"}}, []string{bin, "--session", minted, "--prompt", "fix it"}},
		{"--prompt= on a begin", node.RunSpec{Begin: minted, Args: []string{"--prompt=fix it"}}, []string{bin, "--session", minted, "--prompt", "fix it"}},
		{"a resume drops the prompt", node.RunSpec{Resume: resumed, Args: []string{"--yolo", "-p", "fix it"}}, []string{bin, "--session", resumed, "--auto"}},
		{"an alias of --auto", node.RunSpec{Resume: resumed, Args: []string{"--dangerously-skip-permissions"}}, []string{bin, "--session", resumed, "--auto"}},
		{"a log level", node.RunSpec{Begin: minted, Args: []string{"--log-level", "debug"}}, []string{bin, "--session", minted}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd, err := a.Launch(tt.spec)
			if err != nil || !slices.Equal(cmd.Argv, tt.argv) {
				t.Errorf("Launch = %q, %v; want %q", cmd.Argv, err, tt.argv)
			}
		})
	}

	env := []string{
		"HOME=/Users/test", "OPENCODE_PASSWORD=PLANTED", "OPENCODE_SERVER_PASSWORD=PLANTED", "OPENCODE_SESSION_ID=ses_fakeroot0001",
		"OPENCODE_CLIENT=desktop", "OPENCODE_ROUTE=x", "OPENCODE_DRIVE=x", "OPENCODE_STORY=x", "OPENCODE_DB=/Users/test/oc.db",
		`OPENCODE_CLI_CONFIG_CONTENT={"theme":"dark","tabs":{"scope":"global","mode":"on"}}`,
		"CLAUDECODE=1", "CLAUDE_CODE_ENTRYPOINT=cli", "CLAUDE_CODE_OAUTH_CLIENT_ID=yours",
	}
	cmd, err := a.Launch(node.RunSpec{Begin: minted, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cmd.Env, "\n"); strings.Contains(got, "PLANTED") || strings.Contains(got, "OPENCODE_SESSION_ID") ||
		strings.Contains(got, "OPENCODE_CLIENT") || strings.Contains(got, "OPENCODE_ROUTE") || strings.Contains(got, "CLAUDECODE") ||
		strings.Contains(got, "CLAUDE_CODE_ENTRYPOINT") {
		t.Errorf("env kept what it drops:\n%s", got)
	}
	for _, kv := range []string{"HOME=/Users/test", "OPENCODE_DB=/Users/test/oc.db", "CLAUDE_CODE_OAUTH_CLIENT_ID=yours",
		`OPENCODE_CLI_CONFIG_CONTENT={"tabs":{"mode":"off","scope":"global"},"theme":"dark"}`} {
		if !slices.Contains(cmd.Env, kv) {
			t.Errorf("env lacks %s: %q", kv, cmd.Env)
		}
	}
	for value, want := range map[string]string{
		"":              `{"tabs":{"mode":"off"}}`,
		"[1,2]":         `{"tabs":{"mode":"off"}}`,
		"not json":      `{"tabs":{"mode":"off"}}`,
		`{"tabs":"on"}`: `{"tabs":{"mode":"off"}}`,
	} {
		got, _ := LaunchEnv([]string{cliConfigEnv + "=" + value})
		if v, _ := envOf(got, cliConfigEnv); v != want {
			t.Errorf("over %q: %s, want %s", value, v, want)
		}
	}
	if got, _ := LaunchEnv(nil); !slices.Equal(got, []string{`OPENCODE_CLI_CONFIG_CONTENT={"tabs":{"mode":"off"}}`}) {
		t.Errorf("with none set: %q", got)
	}
}

// Launch refuses an OpenCode it can't find or that is older than 2, a
// plugin that isn't this attn's, and an id that isn't OpenCode's, each in
// words naming the fix.
func TestLaunchRefuses(t *testing.T) {
	bin := standIn(t)
	cellar := filepath.Join(t.TempDir(), "Cellar", "opencode", "1.19.3", "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(cellar), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cellar, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		setup func(cfg *Config)
		spec  node.RunSpec
		is    error
		says  string
	}{
		{"no opencode", func(cfg *Config) {
			cfg.Bin, cfg.LookPath = "", func(string) (string, error) { return "", errors.New("not found") }
		}, node.RunSpec{Begin: minted}, node.ErrCantStart, "attn can't find opencode: ATTN_OPENCODE_BIN"},
		{"no opencode at its path", func(cfg *Config) { cfg.Bin = filepath.Join(t.TempDir(), "opencode") }, node.RunSpec{Begin: minted}, node.ErrCantStart, "attn can't find opencode at"},
		{"OpenCode 1", func(cfg *Config) { cfg.Bin = cellar }, node.RunSpec{Begin: minted}, node.ErrCantStart, "OpenCode 1.19.3 is older than OpenCode 2"},
		{"the plugin missing", func(cfg *Config) { cfg.ConfigDir = t.TempDir() }, node.RunSpec{Begin: minted}, node.ErrCantStart, "attn install hooks"},
		{"another attn's plugin", func(cfg *Config) { cfg.Attn = bin }, node.RunSpec{Begin: minted}, node.ErrCantStart, "from another attn"},
		{"no id", func(*Config) {}, node.RunSpec{}, node.ErrCantBegin, "an id of its own shape"},
		{"an id of another shape", func(*Config) {}, node.RunSpec{Resume: "00000000-0000-4000-8000-0000000000a1"}, node.ErrCantBegin, "an id of its own shape"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, cfg := hosted(t, bin)
			tt.setup(&cfg)
			_, err := New(cfg).Launch(tt.spec)
			if !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("Launch = %v, want %v saying %q", err, tt.is, tt.says)
			}
		})
	}

	// A plugin an older attn wrote differs from this one's.
	_, cfg := hosted(t, bin)
	tui := filepath.Join(PluginDir(cfg.ConfigDir), "tui.js")
	b, err := os.ReadFile(tui)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tui, append(b, "// older\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg).Launch(node.RunSpec{Begin: minted}); !errors.Is(err, ErrPluginNotCurrent) {
		t.Errorf("an older plugin: %v", err)
	}
}

// Refuses names every argument attn can't start a TUI with, and why: --auto
// with a value among them, whatever the value.
func TestRefuses(t *testing.T) {
	for _, tt := range []struct {
		args []string
		says string
	}{
		{nil, ""},
		{[]string{"--auto", "--prompt", "fix it", "-p", "again"}, ""},
		{[]string{"--yolo", "--dangerously-skip-permissions"}, ""},
		{[]string{"--log-level", "debug", "--yolo"}, "attn starts OpenCode with --auto and --prompt alone: leave out --log-level"},
		{[]string{"--model", "x/y"}, "--auto and --prompt alone: leave out --model"},
		{[]string{"--model=x/y"}, "leave out --model"},
		{[]string{"--auto", "--mode", "plan"}, "leave out --mode"},
		{[]string{"--fork"}, "leave out --fork"},
		{[]string{"--agent=build"}, "leave out --agent"},
		{[]string{"-sses_x"}, "leave out -sses_x"},
		{[]string{"run", "--model", "x"}, "not opencode run: leave it out"},
		{[]string{"--session", "ses_fakeroot0001"}, "attn chooses the session: leave out --session"},
		{[]string{"--session=ses_fakeroot0001"}, "leave out --session"},
		{[]string{"-s", "ses_fakeroot0001"}, "leave out -s"},
		{[]string{"-c"}, "leave out -c"},
		{[]string{"--continue"}, "leave out --continue"},
		{[]string{"--standalone"}, "its shared server, so its turns outlive the TUI: leave out --standalone"},
		{[]string{"--server", "http://127.0.0.1:4096"}, "leave out --server"},
		{[]string{"."}, "give the folder to attn new, not to opencode"},
		{[]string{"--auto", "/Users/test/projects/proj-1"}, "give the folder to attn new"},
		{[]string{"--", "--auto"}, "give the folder to attn new"},
		{[]string{"run", "fix it"}, "not opencode run: leave it out"},
		{[]string{"machine"}, "not opencode machine"},
		{[]string{"--print-logs"}, "into the agent's pane: leave out --print-logs"},
		{[]string{"-h"}, "it starts no TUI: leave out -h"},
		{[]string{"--help"}, "leave out --help"},
		{[]string{"-v"}, "leave out -v"},
		{[]string{"--version"}, "leave out --version"},
		{[]string{"--wizard"}, "leave out --wizard"},
		{[]string{"--completions", "zsh"}, "leave out --completions"},
		{[]string{"-p", "run"}, ""},
		{[]string{"--prompt=fix it", "-p=again", "--auto"}, ""},
		{[]string{"--auto=false"}, "attn takes --auto without a value: write --auto, or leave it out"},
		{[]string{"--auto=true"}, "attn takes --auto without a value"},
		{[]string{"--auto="}, "attn takes --auto without a value"},
		{[]string{"--yolo=false"}, "attn takes --yolo without a value: write --yolo, or leave it out"},
		{[]string{"--dangerously-skip-permissions=false"}, "attn takes --dangerously-skip-permissions without a value"},
		{[]string{"--auto", "--yolo=false"}, "attn takes --yolo without a value"},
		{[]string{"--prompt", "fix it", "--auto=false", "."}, "attn takes --auto without a value"},
		{[]string{"--prompt", "--auto=false"}, ""},
		{[]string{"--standalone=false"}, "leave out --standalone"},
		{[]string{"-c=false"}, "attn chooses the session: leave out -c"},
		{[]string{"--print-logs=false"}, "leave out --print-logs"},
		{[]string{"--no-auto"}, "--auto and --prompt alone: leave out --no-auto"},
	} {
		got := Refuses(tt.args)
		if (tt.says == "") != (got == "") || !strings.Contains(got, tt.says) {
			t.Errorf("Refuses(%q) = %q, want %q", tt.args, got, tt.says)
		}
	}
}

// A start carries --auto alone, from the arguments it began with or a TUI's
// command line, and never where an --auto has a value (--auto=false); a
// process tied to another session has its variables named.
func TestCarried(t *testing.T) {
	a := New(Config{})
	for _, tt := range []struct {
		args, want []string
	}{
		{nil, nil},
		{[]string{"--auto"}, []string{"--auto"}},
		{[]string{"--prompt", "--auto"}, nil},
		{[]string{"-p", "x", "--log-level", "info", "--completions", "zsh", "--dangerously-skip-permissions"}, []string{"--auto"}},
		{[]string{"--session", "ses_fakeroot0001", "--standalone", "."}, nil},
		{[]string{"--auto=false"}, nil},
		{[]string{"--auto=true"}, nil},
		{[]string{"--auto="}, nil},
		{[]string{"--yolo=false"}, nil},
		{[]string{"--dangerously-skip-permissions=false"}, nil},
		{[]string{"--yolo", "--auto=false"}, nil},
		{[]string{"--auto=false", "--yolo"}, nil},
		{[]string{"--prompt=--auto"}, nil},
		{[]string{"-p=x", "--yolo"}, []string{"--auto"}},
	} {
		if got := a.CarriedArgs(tt.args); !slices.Equal(got, tt.want) {
			t.Errorf("CarriedArgs(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
	if got := a.Carried([]string{"/opt/homebrew/bin/opencode", "--yolo", "/Users/test/projects/proj-1"}); !slices.Equal(got, []string{"--auto"}) {
		t.Errorf("a TUI's command line: %q", got)
	}
	if got := a.Carried([]string{"/opt/homebrew/bin/opencode", "--auto=false", "/Users/test/projects/proj-1"}); got != nil {
		t.Errorf("a TUI's command line with --auto=false: %q", got)
	}
	if got := a.Carried([]string{"opencode", "run", "--auto"}); got != nil {
		t.Errorf("opencode run: %q", got)
	}
	env := []string{"OPENCODE_SESSION_ID=ses_fakeroot0001", "CLAUDE_CODE_ENTRYPOINT=cli", "HOME=/Users/test"}
	if got := a.Inherited(env); !slices.Equal(got, []string{"OPENCODE_SESSION_ID"}) {
		t.Errorf("Inherited, no Claude above it: %q", got)
	}
	if got := a.Inherited(slices.Concat(env, []string{"CLAUDECODE=1", "CLAUDE_CODE_OAUTH_CLIENT_ID=x"})); !slices.Equal(got, []string{"OPENCODE_SESSION_ID", "CLAUDE_CODE_ENTRYPOINT", "CLAUDECODE"}) {
		t.Errorf("Inherited, a Claude's command: %q", got)
	}
}

// OpenCode's ids: ses_, 12 hex digits, 14 base62 characters; never twice,
// and a later millisecond's sorting first.
func TestNewSession(t *testing.T) {
	now := time.UnixMilli(1_792_400_000_000)
	a := New(Config{Now: func() time.Time { return now }})
	shape := regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
	seen := map[string]bool{}
	var last string
	for i := range 10_000 {
		if i%100 == 0 {
			now = now.Add(time.Millisecond)
		}
		id := a.NewSession()
		if !shape.MatchString(id) || !sessionShape.MatchString(id) || seen[id] {
			t.Fatalf("id %d: %q", i, id)
		}
		if last != "" && id[:16] >= last[:16] {
			t.Fatalf("%q after %q: a later id sorts first", id, last)
		}
		seen[id], last = true, id
	}
	// As OpenCode makes it: the millisecond times 4096 plus the counter,
	// inverted, its low 48 bits.
	b := New(Config{Now: func() time.Time { return time.UnixMilli(1_792_548_297_027) }})
	if id := b.NewSession(); id[4:16] != "ea3cba6bcffe" {
		t.Errorf("the first id of a millisecond: %s", id[4:16])
	}
}

// Ready runs `opencode service start` in the run's folder, in its
// environment without tmux's or attn's variables or OpenCode's password,
// bounded; a failure says what OpenCode said, and running out of time says
// how long it took.
func TestReady(t *testing.T) {
	bin := standIn(t)
	a, cfg := hosted(t, bin)
	record := filepath.Join(t.TempDir(), "record")
	dir := t.TempDir()
	env := []string{"STANDIN_RECORD=" + record, "TMUX=/private/tmp/tmux-501/attn,1,0", "TMUX_PANE=%1", "ATTN_HOME=/x",
		"OPENCODE_PASSWORD=PLANTED", "HOME=/Users/test", "PATH=/usr/bin:/bin"}
	if err := a.Ready(t.Context(), node.RunSpec{Begin: minted, Dir: dir, Env: env}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	args, envs, _ := strings.Cut(string(b), "\n")
	if args != "service start" || strings.Contains(envs, "TMUX") || strings.Contains(envs, "ATTN_") ||
		strings.Contains(envs, "PLANTED") || !strings.Contains(envs, "HOME=/Users/test") {
		t.Errorf("ran %q in\n%s", args, envs)
	}

	err = a.Ready(t.Context(), node.RunSpec{Begin: minted, Dir: dir, Env: slices.Concat(env, []string{"STANDIN_ANSWER=fail"})})
	if !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), "OpenCode's server didn't start: Invalid service config at") {
		t.Errorf("a failed start: %v", err)
	}

	var ran procutil.Cmd
	cfg.Run = func(_ context.Context, c procutil.Cmd) ([]byte, error) { ran = c; return nil, nil }
	if err := New(cfg).Ready(t.Context(), node.RunSpec{Begin: minted, Dir: dir}); err != nil || ran.Timeout != 7*time.Second || ran.MaxStdout != 4<<10 || ran.Dir != dir {
		t.Errorf("bounds: %+v, %v", ran, err)
	}
	cfg.Run = func(context.Context, procutil.Cmd) ([]byte, error) {
		return nil, fmt.Errorf("%w after 7s: %w", procutil.ErrTimeout, context.DeadlineExceeded)
	}
	if err := New(cfg).Ready(t.Context(), node.RunSpec{Begin: minted, Dir: dir}); !errors.Is(err, node.ErrCantStart) ||
		!strings.HasSuffix(err.Error(), ": OpenCode's server took longer than 7s to start: try again in a moment") {
		t.Errorf("out of time: %v", err)
	}
	cfg.ConfigDir = t.TempDir()
	if err := New(cfg).Ready(t.Context(), node.RunSpec{Begin: minted}); !errors.Is(err, ErrPluginNotCurrent) {
		t.Errorf("without the plugin: %v", err)
	}
}

// Where attn runs in a unit, OpenCode's server starts in a scope of its own.
// The scope failing starts nothing and says so; a start too slow in it, or
// failing, says what it would outside one.
func TestReadyInItsScope(t *testing.T) {
	_, cfg := hosted(t, standIn(t))
	cfg.Scope = &procutil.Scope{Argv: func() []string { return []string{"/usr/bin/systemd-run", "--scope", "--"} }, Env: []string{"XDG_RUNTIME_DIR=/run/user/501"}}
	var ran procutil.Cmd
	for _, tt := range []struct {
		fail error
		says string
	}{
		{nil, ""},
		{&procutil.ExitError{Code: 1, Stderr: "Failed to connect to user scope bus"}, "OpenCode's server can't start in a scope of its own (systemd-run): exit status 1: Failed to connect to user scope bus"},
		{fmt.Errorf("%w after 7s: %w", procutil.ErrTimeout, context.DeadlineExceeded), "OpenCode's server took longer than 7s to start: try again in a moment"},
		{&procutil.ExitError{Code: 1, Stderr: "Invalid service config at"}, "OpenCode's server didn't start: Invalid service config at"},
	} {
		cfg.Run = func(_ context.Context, c procutil.Cmd) ([]byte, error) { ran = c; return nil, tt.fail }
		err := New(cfg).Ready(t.Context(), node.RunSpec{Begin: minted, Env: []string{"HOME=/home/dev", "ATTN_HOME=/x"}})
		if tt.says == "" && err != nil || tt.says != "" && (!errors.Is(err, node.ErrCantStart) || !strings.HasSuffix(err.Error(), ": "+tt.says)) {
			t.Errorf("failing with %v: %v; want %q", tt.fail, err, tt.says)
		}
		if ran.Path != "/usr/bin/systemd-run" || !slices.Equal(ran.Args[2:], []string{cfg.Bin, "service", "start"}) ||
			!slices.Equal(ran.Env, []string{"HOME=/home/dev", "XDG_RUNTIME_DIR=/run/user/501"}) {
			t.Errorf("ran %+v", ran)
		}
	}
}

// Interrupt asks OpenCode's API to stop the session's turn, only while a
// server reports, and reads whether it did; anything else is an error in
// OpenCode's words, whose cause the log names without them.
func TestInterrupt(t *testing.T) {
	bin := standIn(t)
	record := filepath.Join(t.TempDir(), "record")
	a, cfg := hosted(t, bin)
	if _, err := a.Interrupt(t.Context(), resumed); !errors.Is(err, node.ErrNoProcess) {
		t.Errorf("no server known: %v", err)
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an opencode ran with no server known: %v", err)
	}
	for _, tt := range []struct {
		answer      string
		want        bool
		says, cause string
	}{
		{"true", true, "", ""},
		{"false", false, "", ""},
		{"404", false, "opencode api: HTTP 404", "exit status 1"},
		{"big", false, "output too large", "opencode api: output too large"},
		{"none", false, "answered something other than", "opencode api answered something other than whether it interrupted"},
	} {
		cfg.Env = []string{"STANDIN_RECORD=" + record, "STANDIN_ANSWER=" + tt.answer, "TMUX=x", "OPENCODE_PASSWORD=PLANTED"}
		a := New(cfg)
		a.Take(withReporter(ServerReport(time.Now()), serverKey))
		got, err := a.Interrupt(t.Context(), resumed)
		if got != tt.want || (tt.says == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.says)) {
			t.Errorf("answering %s: %v, %v; want %v, %q", tt.answer, got, err, tt.want, tt.says)
		}
		if err != nil && !strings.HasPrefix(procutil.ExitCause(err), tt.cause) {
			t.Errorf("answering %s: cause %q, want %q", tt.answer, procutil.ExitCause(err), tt.cause)
		}
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if args, env, _ := strings.Cut(string(b), "\n"); args != "api POST /api/session/"+resumed+"/interrupt" || strings.Contains(env, "TMUX") || strings.Contains(env, "PLANTED") {
		t.Errorf("ran %q in\n%s", args, env)
	}
	var ran procutil.Cmd
	cfg.Run = func(_ context.Context, c procutil.Cmd) ([]byte, error) {
		ran = c
		return []byte(`{"interrupted":true}`), nil
	}
	b2 := New(cfg)
	b2.Take(withReporter(ServerReport(time.Now()), serverKey))
	if ok, err := b2.Interrupt(t.Context(), resumed); !ok || err != nil || ran.Timeout != 5*time.Second || ran.MaxStdout != 4<<10 {
		t.Errorf("bounds: %+v, %v, %v", ran, ok, err)
	}
	if _, err := b2.Interrupt(t.Context(), "ses_x; rm -rf"); err == nil {
		t.Error("an id not OpenCode's was asked for")
	}
}

// End is SIGTERM, waited 12 s.
func TestEnd(t *testing.T) {
	if sig, wait := New(Config{}).End(); sig.String() != "terminated" || wait != 12*time.Second {
		t.Errorf("End = %v, %v", sig, wait)
	}
}

// A session is opened in attn's tmux beside your TUI, but for one that another server
// than the shared one runs.
func TestMoves(t *testing.T) {
	const elsewhere = ", and attn would open it on OpenCode's shared server, where a turn could run twice: quit it there, and u resumes the session in attn's tmux"
	for _, tt := range []struct {
		argv []string
		want string
	}{
		{[]string{"opencode"}, ""},
		{[]string{"/opt/homebrew/bin/opencode", "--session", "ses_fakeroot0001", "--auto"}, ""},
		{[]string{"opencode", "--standalone"}, "it was started with --standalone" + elsewhere},
		{[]string{"opencode", "--server=http://127.0.0.1:4096"}, "it was started with --server" + elsewhere},
		{[]string{"node", "opencode.js"}, "attn can't tell how its OpenCode was started"},
	} {
		if got := (*Adapter)(nil).Moves(tt.argv); got != tt.want {
			t.Errorf("Moves(%q) = %q, want %q", tt.argv, got, tt.want)
		}
	}
}

// attn gives it no first message yet, and says so rather than start it
// without.
func TestLaunchWithAFirstMessage(t *testing.T) {
	a := New(Config{})
	want := "attn doesn't give " + a.Name() + " a first message yet"
	if _, err := a.Launch(node.RunSpec{Prompt: "fix the parser"}); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), want) {
		t.Errorf("%v, want %s", err, want)
	}
}
