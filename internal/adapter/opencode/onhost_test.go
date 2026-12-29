package opencode

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/shellenv"
)

// fakeCLI is a fake OpenCode's commands: each answered by its arguments, and
// kept as it was run.
type fakeCLI struct {
	answers map[string]string
	ran     []procutil.Cmd
}

func (a *fakeCLI) run(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
	a.ran = append(a.ran, cmd)
	out, ok := a.answers[strings.Join(cmd.Args, " ")]
	if !ok {
		return nil, &procutil.ExitError{Code: 1}
	}
	return []byte(out), nil
}

func (a *fakeCLI) commands() []string {
	out := make([]string, 0, len(a.ran))
	for _, cmd := range a.ran {
		out = append(out, strings.Join(cmd.Args, " "))
	}
	return out
}

// installs writes an opencode at path as an installer does: another file
// renamed into its place.
func installs(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".new", []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

// onHost configures an adapter as a host's node does, whose own PATH has no
// opencode, asking o.
func onHost(t *testing.T, o *fakeCLI) Config {
	t.Helper()
	attn, userHome := filepath.Join(t.TempDir(), "bin", "attn"), t.TempDir()
	installs(t, attn, "")
	unset := func(string) string { return "" }
	return Config{
		OnHost: true, Attn: attn, WorkDir: t.TempDir(), UserHome: userHome,
		ConfigDir: ConfigDir(unset, userHome), Database: DatabasePath(unset, userHome), Run: o.run,
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
	}
}

// A host's OpenCode is the one its login shell finds, one installed since
// the node started with it, and before any on the node's own PATH, which is
// it only where the login shell finds none. Each file is asked its version once, in a home
// of its own that is gone after; one replaced is asked again.
func TestAHostsOpenCode(t *testing.T) {
	o := &fakeCLI{answers: map[string]string{"--version": "opencode v2.6.6\n"}}
	cfg := onHost(t, o)
	a := New(cfg)
	bin := filepath.Join(t.TempDir(), "bin")
	env := []string{"PATH=relative:" + bin, "HOME=/home/dev"}
	a.Login(env)
	if _, err := a.Accounts(t.Context(), env); !errors.Is(err, node.ErrNotInstalled) || a.Path() != "" {
		t.Fatalf("before any install: %v, at %q", err, a.Path())
	}
	path := filepath.Join(bin, "opencode")
	installs(t, path, "six")
	if a.Path() != path {
		t.Fatalf("installed since: at %q", a.Path())
	}
	for range 2 {
		if v := a.InstalledVersion(path); v != "2.6.6" {
			t.Errorf("version %q", v)
		}
	}
	if got := o.commands(); !slices.Equal(got, []string{"--version"}) {
		t.Errorf("asked %q, want its version once", got)
	}
	home := shellenv.Value(o.ran[0].Env, "HOME")
	if _, err := os.Stat(home); home == "" || home == "/home/dev" || !errors.Is(err, fs.ErrNotExist) || o.ran[0].Dir != home || o.ran[0].Timeout != versionTimeout {
		t.Errorf("asked in %q (%v), %+v", home, err, o.ran[0])
	}
	o.answers["--version"] = "2.6.7"
	installs(t, path, "seven")
	if v := a.InstalledVersion(path); v != "2.6.7" {
		t.Errorf("replaced: version %q", v)
	}
	if v := a.InstalledVersion(filepath.Join(bin, "none")); v != "" {
		t.Errorf("of no file: %q", v)
	}

	own := filepath.Join(t.TempDir(), "opencode")
	installs(t, own, "the node's own")
	cfg.LookPath = func(string) (string, error) { return own, nil }
	a = New(cfg)
	if a.Path() != own {
		t.Errorf("before the login shell is read: at %q, want the node's own", a.Path())
	}
	a.Login(env)
	if a.Path() != path {
		t.Errorf("both PATHs have one: at %q, want the login shell's", a.Path())
	}
	if _, _, err := PutPlugin(cfg.ConfigDir, cfg.Attn); err != nil {
		t.Fatal(err)
	}
	if cmd, err := a.Launch(node.RunSpec{Begin: minted, Env: env}); err != nil || cmd.Argv[0] != path {
		t.Errorf("both PATHs have one: Launch = %q, %v; want the login shell's", cmd.Argv, err)
	}
	o.answers, o.ran = map[string]string{"auth list --standalone --format json": "[]", "models --standalone": "opencode/one"}, nil
	if _, err := a.Accounts(t.Context(), env); err != nil || o.ran[0].Path != path {
		t.Errorf("both PATHs have one: asked %+v, %v; want the login shell's", o.ran, err)
	}
}

// What a host's login shell says of where OpenCode keeps its files is read
// as the node last read that shell, not as it began.
func TestAHostsOpenCodeMoves(t *testing.T) {
	o := &fakeCLI{answers: map[string]string{"--version": "2.6.7"}}
	cfg := onHost(t, o)
	bin, moved := t.TempDir(), filepath.Join(t.TempDir(), "elsewhere")
	installs(t, filepath.Join(bin, "opencode"), "x")
	a := New(cfg)
	if _, _, err := PutPlugin(cfg.ConfigDir, cfg.Attn); err != nil {
		t.Fatal(err)
	}
	a.Login([]string{"PATH=" + bin})
	if !a.HooksInstalled() {
		t.Fatal("the plugin isn't seen where it is")
	}
	env := []string{"PATH=" + bin, "OPENCODE_CONFIG_DIR=" + moved, DatabaseEnv + "=" + filepath.Join(moved, "db")}
	a.Login(env)
	if _, err := a.Launch(node.RunSpec{Begin: minted, Env: env}); a.HooksInstalled() || !errors.Is(err, node.ErrNoHooks) {
		t.Errorf("its config moved: hooks installed %v, Launch = %v", a.HooksInstalled(), err)
	}
	if got := a.database().path; got != filepath.Join(moved, "db") {
		t.Errorf("its database moved: read at %q", got)
	}
	if _, _, err := PutPlugin(moved, cfg.Attn); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Launch(node.RunSpec{Begin: minted, Env: env}); !a.HooksInstalled() || err != nil {
		t.Errorf("put in there: hooks installed %v, Launch = %v", a.HooksInstalled(), err)
	}

	here := New(Config{ConfigDir: cfg.ConfigDir, LookPath: cfg.LookPath})
	here.Login(env)
	if here.Path() != "" || !here.HooksInstalled() {
		t.Error("this machine's took a host's login shell")
	}
}

// A file that doesn't say its version is asked again only later, and never
// says one attn can't read.
func TestAVersionUnsaid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode")
	installs(t, path, "x")
	now := time.UnixMicro(1_792_400_000_000_000)
	o := &fakeCLI{answers: map[string]string{}}
	cfg := onHost(t, o)
	cfg.Now = func() time.Time { return now }
	a := New(cfg)
	for range 2 {
		if v := a.InstalledVersion(path); v != "" {
			t.Errorf("version %q", v)
		}
	}
	if len(o.ran) != 1 {
		t.Errorf("asked %d times", len(o.ran))
	}
	now = now.Add(versionRetry)
	o.answers["--version"] = "2.6.7"
	if v := a.InstalledVersion(path); v != "2.6.7" {
		t.Errorf("later: %q", v)
	}
	for _, says := range []string{"", "\n", "opencode, the coding agent"} {
		o.answers["--version"] = says
		if v, err := VersionOf(t.Context(), o.run, path); err == nil {
			t.Errorf("%q read as %q", says, v)
		}
	}
}

// A look waits a moment for a version, and what OpenCode says later the next look has;
// it is asked once meanwhile. One that took too long is asked again soon, twice as
// long after each more, and no look waits for it.
func TestASlowVersion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "opencode")
		installs(t, path, "x")
		var takes time.Duration
		var asked atomic.Int64
		cfg := onHost(t, &fakeCLI{})
		cfg.Now = time.Now
		cfg.Run = func(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
			asked.Add(1)
			time.Sleep(min(takes, cmd.Timeout))
			if takes >= cmd.Timeout {
				return nil, fmt.Errorf("opencode: %w", procutil.ErrTimeout)
			}
			return []byte("2.6.7"), nil
		}
		a := New(cfg)
		look := func(when, want string, waits time.Duration, asks int64) {
			t.Helper()
			began := time.Now()
			v, waited := a.InstalledVersion(path), time.Since(began)
			synctest.Wait()
			if v != want || waited != waits || asked.Load() != asks {
				t.Errorf("%s: %q after %s, asked %d times; want %q after %s, asked %d", when, v, waited, asked.Load(), want, waits, asks)
			}
		}
		takes = time.Minute
		look("the first look", "", versionWait, 1)
		look("while it is asked", "", 0, 1)
		time.Sleep(versionTimeout)
		look("just after it ran out of time", "", 0, 1)
		time.Sleep(versionSoon)
		look("soon", "", 0, 2)
		time.Sleep(versionTimeout + versionSoon)
		look("as soon after a second", "", 0, 2)
		takes = 5 * time.Second
		time.Sleep(versionSoon)
		look("twice as long after", "", 0, 3)
		time.Sleep(takes + time.Second)
		look("once it has said so", "2.6.7", 0, 3)
	})
}

// A running server's version is the file's it runs, asked when that was the
// one installed, though another has replaced it since; one attn never asked
// goes unsaid.
func TestAHostsServersVersion(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "opencode")
	installs(t, bin, "six")
	runs, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	o := &fakeCLI{answers: map[string]string{"--version": "2.6.6"}}
	serves := func(a *Adapter) string {
		a.Take(withReporter(ServerReport(time.Now()), serverKey))
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.serverVersion()
	}
	cfg := onHost(t, o)
	cfg.ProcArgs = func(int) ([]string, error) { return []string{bin, "serve", "--service"}, nil }
	cfg.ProcFile = func(int) (fs.FileInfo, error) { return runs, nil }
	a := New(cfg)
	a.InstalledVersion(bin)
	o.answers["--version"] = "2.6.7"
	installs(t, bin, "seven")
	if v := a.InstalledVersion(bin); v != "2.6.7" {
		t.Fatalf("installed %q", v)
	}
	if v := serves(a); v != "2.6.6" {
		t.Errorf("the server runs %q, want 2.6.6", v)
	}
	if v := serves(New(cfg)); v != "" {
		t.Errorf("a server attn never asked: %q", v)
	}
}

// What OpenCode has connected: how many accounts, to which of its own
// integrations, and, with none, whether it has a model all the same. Nothing
// a connection says of itself comes back, nor what OpenCode printed as it
// failed.
func TestAccounts(t *testing.T) {
	const list, models = "auth list --standalone --format json", "models --standalone"
	for _, tt := range []struct {
		name    string
		answers map[string]string
		want    harness.Accounts
		err     string
	}{
		{"none, with models of its own", map[string]string{list: "[]", models: "opencode/one\nopencode/two\n"}, harness.Accounts{Models: true}, ""},
		{"none, and no model", map[string]string{list: "[]", models: "\n"}, harness.Accounts{}, ""},
		{"one", map[string]string{list: `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"env","name":"PLANTED"}]}]`},
			harness.Accounts{Count: 1, To: []string{"anthropic"}, Models: true}, ""},
		{"several, one with none and one of yours", map[string]string{list: `[{"id":"openai","connections":[{"label":"PLANTED"},{}]},{"id":"groq","connections":[]},{"id":"https://PLANTED.invalid/","connections":[{}]}]`},
			harness.Accounts{Count: 3, To: []string{"openai"}, Models: true}, ""},
		{"unreadable", map[string]string{list: "PLANTED"}, harness.Accounts{}, "opencode auth list says nothing attn reads of its accounts"},
		{"failing", nil, harness.Accounts{}, "opencode auth exited with status 1"},
		{"no word of its models", map[string]string{list: "[]"}, harness.Accounts{}, "opencode models exited with status 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			o := &fakeCLI{answers: tt.answers}
			got, err := AccountsOf(t.Context(), o.run, Asking{Path: "/usr/local/bin/opencode"})
			if !reflect.DeepEqual(got, tt.want) || (err == nil) != (tt.err == "") || err != nil && err.Error() != tt.err {
				t.Errorf("%+v, %v; want %+v, %q", got, err, tt.want, tt.err)
			}
		})
	}
}

// Asking starts no server of OpenCode's, runs no automation, has attn's
// plugin report nothing and makes no database: where there is none, OpenCode
// keeps its own in memory. The login shell's providers stay in what is asked
// about.
func TestAskingLeavesAHostAsItWas(t *testing.T) {
	bin := t.TempDir()
	installs(t, filepath.Join(bin, "opencode"), "x")
	o := &fakeCLI{answers: map[string]string{"auth list --standalone --format json": "[]", "models --standalone": "opencode/one"}}
	cfg := onHost(t, o)
	a := New(cfg)
	env := []string{"PATH=" + bin, "ANTHROPIC_API_KEY=yours", "OPENCODE_PASSWORD=PLANTED", `OPENCODE_CONFIG_CONTENT={"provider":{"mine":{}}}`}
	a.Login(env)
	if _, err := a.Accounts(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range o.ran {
		if !slices.Contains(cmd.Args, "--standalone") || cmd.Dir != cfg.WorkDir || cmd.Timeout != accountsTimeout || cmd.MaxStdout == 0 {
			t.Errorf("ran %q in %s for %s at most", cmd.Args, cmd.Dir, cmd.Timeout)
		}
		for key, want := range map[string]string{
			"ATTN_INTERNAL": "1", DatabaseEnv: ":memory:", "ANTHROPIC_API_KEY": "yours", "OPENCODE_PASSWORD": "",
			configContentEnv: `{"automations":false,"provider":{"mine":{}}}`,
		} {
			if got := shellenv.Value(cmd.Env, key); got != want {
				t.Errorf("%q with %s=%s, want %s", cmd.Args, key, got, want)
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(cfg.Database), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.Database, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o.ran = nil
	if _, err := a.Accounts(t.Context(), []string{"PATH=" + bin, configContentEnv + "=not json"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range o.ran {
		if shellenv.Value(cmd.Env, DatabaseEnv) != "" || shellenv.Value(cmd.Env, configContentEnv) != "not json" {
			t.Errorf("over its database, with settings attn can't read: %q", cmd.Env)
		}
	}
}

// On a host, what a start lacks is the Mac's to put right: an OpenCode that
// isn't installed, and a plugin that isn't this attn's, missing, another's or
// an older build's; put in, it starts.
func TestLaunchOnAHost(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "opencode")
	o := &fakeCLI{answers: map[string]string{"--version": "2.6.7"}}
	cfg := onHost(t, o)
	a := New(cfg)
	spec := node.RunSpec{Begin: minted, Env: []string{"PATH=" + filepath.Dir(bin)}}
	starts := func(want error) {
		t.Helper()
		a.Login(spec.Env)
		cmd, err := a.Launch(spec)
		if !errors.Is(err, want) || want == nil && !slices.Equal(cmd.Argv, []string{bin, "--session", minted}) {
			t.Errorf("Launch = %q, %v; want %v", cmd.Argv, err, want)
		}
		if has := a.HooksInstalled(); !errors.Is(want, node.ErrNotInstalled) && has != (want == nil) {
			t.Errorf("hooks installed: %v, starting with %v", has, err)
		}
	}
	starts(node.ErrNotInstalled)
	installs(t, bin, "x")
	starts(node.ErrNoHooks)
	if _, err := InstallPlugin(cfg.ConfigDir, pluginFiles(t, "/opt/other/attn")); err != nil {
		t.Fatal(err)
	}
	starts(node.ErrNoHooks)
	if state, changed, err := PutPlugin(cfg.ConfigDir, cfg.Attn); state != PluginOther || changed || err != nil {
		t.Errorf("over another attn's: %v, %v, %v", state, changed, err)
	}
	if _, err := UninstallPlugin(cfg.ConfigDir); err != nil {
		t.Fatal(err)
	}
	if state, changed, err := PutPlugin(cfg.ConfigDir, cfg.Attn); state != PluginCurrent || !changed || err != nil {
		t.Fatalf("put in: %v, %v, %v", state, changed, err)
	}
	starts(nil)
	tui := filepath.Join(PluginDir(cfg.ConfigDir), "tui.js")
	b, err := os.ReadFile(tui)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tui, append(b, "// older\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	starts(node.ErrNoHooks)
	if state, changed, err := PutPlugin(cfg.ConfigDir, cfg.Attn); state != PluginCurrent || !changed || err != nil {
		t.Errorf("over an older build's: %v, %v, %v", state, changed, err)
	}
	starts(nil)

	installs(t, bin, "an old one")
	o.answers["--version"] = "1.19.3"
	if _, err := a.Launch(spec); !errors.Is(err, node.ErrCantStart) || !strings.Contains(err.Error(), "OpenCode 1.19.3 is older than OpenCode 2") {
		t.Errorf("OpenCode 1: %v", err)
	}
}

// A folder of attn's plugin that holds anyone else's file is left alone, and
// a config folder attn made goes with the plugin, unless OpenCode has used
// it since.
func TestPutPluginLeavesAConfigAsItWas(t *testing.T) {
	const attn = "/home/dev/.attn/bin/attn"
	home := t.TempDir()
	config := filepath.Join(home, "opencode")
	put := func(want PluginState) {
		t.Helper()
		if state, _, err := PutPlugin(config, attn); state != want || err != nil {
			t.Fatalf("put: %v, %v", state, err)
		}
	}
	taken := func() {
		t.Helper()
		if _, err := UninstallPlugin(config); err != nil {
			t.Fatal(err)
		}
	}
	put(PluginCurrent)
	if !PluginRuns(config, attn) || PluginRuns(config, "/opt/other/attn") {
		t.Error("whose attn it runs")
	}
	taken()
	if left := tree(t, home); len(left) != 1 {
		t.Errorf("left %v", left)
	}

	put(PluginCurrent)
	if err := os.WriteFile(filepath.Join(config, "opencode.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	taken()
	if left := tree(t, home); !mapsEqual(left, map[string]string{"./": "", "opencode/": "", "opencode/opencode.json": "{}"}) {
		t.Errorf("used since: left %v", left)
	}

	yours := filepath.Join(PluginDir(config), "server.js")
	installs(t, yours, "export default {}")
	put(PluginForeign)
	if b, err := os.ReadFile(yours); err != nil || string(b) != "export default {}" || PluginRuns(config, attn) {
		t.Errorf("someone else's: %s, %v", b, err)
	}
}
