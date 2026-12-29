package cmd

import (
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// harnessCLI is a CLI whose attn is this test binary, on PATH beside a
// claude, over a fresh attn home with configYAML (none when empty) and a
// fresh user home.
func harnessCLI(t *testing.T, configYAML string) (c *testCLI, userHome string) {
	t.Helper()
	userHome = t.TempDir()
	t.Setenv("HOME", userHome)
	attnHome := filepath.Join(t.TempDir(), "attn")
	t.Setenv("ATTN_HOME", attnHome)
	if configYAML != "" {
		if err := os.MkdirAll(attnHome, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(attnHome, "config.yaml"), []byte(configYAML), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self, err := executable.Self()
	if err != nil {
		t.Fatal(err)
	}
	return &testCLI{t: t, self: self, onPath: map[string]string{"attn": self.Path, "claude": "/opt/test/claude"}}, userHome
}

// installedAt is a claude in a folder named for its version, as Claude's
// native installer lays it out.
func installedAt(t *testing.T, version string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "versions", version)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// doctor names the harnesses attn runs with their versions, the default
// and its source, and where its claude came from (ATTN_CLAUDE_BIN,
// config.yaml or PATH), with its home when not ~/.claude; a set path that
// isn't an executable is a warning. A problem elsewhere in config.yaml
// leaves harnesses: in force; one in harnesses: falls back to attn's.
func TestDoctorOnHarnesses(t *testing.T) {
	installed := installedAt(t, "2.1.304")
	folder := t.TempDir()
	notExecutable := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(notExecutable, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, config, bin, configDir string
		lines                        []string // ~/ for the user's home
		keys                         string   // what the keys line says, "" for none of it
	}{
		{name: "attn's own", lines: []string{
			"✓ harnesses    claude (Claude Code), the default (attn's); not found: OpenCode, Codex, Antigravity", "✓ claude       /opt/test/claude (PATH)",
		}},
		{name: "config.yaml's", config: "harnesses:\n  default: claude\n  claude:\n    path: " + installed + "\n", lines: []string{
			"✓ harnesses    claude (Claude Code 2.1.304), the default (config.yaml); not found: OpenCode, Codex, Antigravity", "✓ claude       " + installed + " (config.yaml)",
		}},
		{name: "config.yaml's, from ~, not there", config: "harnesses:\n  claude:\n    path: ~/bin/claude\n", lines: []string{
			"✓ harnesses    claude (Claude Code), the default (attn's); not found: OpenCode, Codex, Antigravity",
			"! claude       ~/bin/claude isn't there, so the daemon can't list your sessions; it is set in config.yaml (harnesses: claude: path:)",
		}},
		{name: "the variable's, a folder", bin: folder, lines: []string{
			"! claude       " + folder + " isn't a file, so the daemon can't list your sessions; it is set in ATTN_CLAUDE_BIN",
		}},
		{name: "config.yaml's, not executable", config: "harnesses:\n  claude:\n    path: " + notExecutable + "\n", lines: []string{
			"! claude       " + notExecutable + " isn't executable, so the daemon can't list your sessions; it is set in config.yaml (harnesses: claude: path:)",
		}},
		{name: "the variable over config.yaml's", config: "harnesses:\n  claude:\n    path: /opt/elsewhere/claude\n", bin: installed, lines: []string{
			"✓ harnesses    claude (Claude Code 2.1.304), the default (attn's); not found: OpenCode, Codex, Antigravity", "✓ claude       " + installed + " (ATTN_CLAUDE_BIN)",
		}},
		{name: "its home elsewhere", configDir: "/Users/test/.claude-work", lines: []string{
			"✓ claude       /opt/test/claude (PATH); its home is /Users/test/.claude-work (CLAUDE_CONFIG_DIR)",
		}},
		{name: "its home ~/.claude, named", configDir: "~/.claude", lines: []string{"✓ claude       /opt/test/claude (PATH)"}},
		{name: "config.yaml with a problem: Claude alone", config: "harnesses:\n  default: opencode\n  opencode:\n    enabled: false\n", lines: []string{
			"✓ harnesses    claude (Claude Code), the default (attn's)", "✓ claude       /opt/test/claude (PATH)",
		}, keys: "harnesses: default: opencode is turned off: take out harnesses: opencode: enabled: false"},
		{name: "a problem in keys: config.yaml's harnesses", config: "keys:\n  archivd: A\nharnesses:\n  default: claude\n  claude:\n    path: " + installed + "\n", lines: []string{
			"✓ harnesses    claude (Claude Code 2.1.304), the default (config.yaml); not found: OpenCode, Codex, Antigravity", "✓ claude       " + installed + " (config.yaml)",
		}, keys: `there is no "archivd"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, userHome := harnessCLI(t, tt.config)
			t.Setenv("ATTN_CLAUDE_BIN", tt.bin)
			t.Setenv("CLAUDE_CONFIG_DIR", strings.Replace(tt.configDir, "~", userHome, 1))
			c.run("doctor")
			out := c.stdout.String()
			lines := strings.Split(out, "\n")
			for _, want := range tt.lines {
				if want = strings.ReplaceAll(want, "~/", userHome+"/"); !slices.Contains(lines, want) {
					t.Errorf("no line %q in:\n%s", want, out)
				}
			}
			if tt.keys != "" && !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "! keys") && strings.Contains(l, tt.keys) }) {
				t.Errorf("no keys line saying %q in:\n%s", tt.keys, out)
			}
		})
	}
}

// A daemon running other harnesses than config.yaml says is a warning
// naming the difference and attn daemon restart. With the launchd agent
// loaded it names attn daemon install, since the plist may set
// ATTN_CLAUDE_BIN, which wins at every restart.
func TestDoctorOnADaemonRunningOtherHarnesses(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		launchd      bool
		want         string
	}{
		{"as config.yaml says", "harnesses:\n  default: claude\n  claude:\n    path: /opt/test/claude\n", false,
			"✓ harnesses    claude (Claude Code), the default (config.yaml); not found: OpenCode, Codex, Antigravity\n"},
		{"another path", "harnesses:\n  claude:\n    path: /opt/new/claude\n", false,
			"! harnesses    claude (Claude Code), the default (attn's); not found: OpenCode, Codex, Antigravity; the daemon runs claude from /opt/test/claude, not as config.yaml says: attn daemon restart takes it\n"},
		{"another path, under launchd", "harnesses:\n  claude:\n    path: /opt/new/claude\n", true,
			"! harnesses    claude (Claude Code), the default (attn's); not found: OpenCode, Codex, Antigravity; the daemon runs claude from /opt/test/claude, not as config.yaml says: attn daemon install takes it\n"},
		{"as config.yaml says, under launchd", "harnesses:\n  claude:\n    path: /opt/test/claude\n", true,
			"✓ harnesses    claude (Claude Code), the default (attn's); not found: OpenCode, Codex, Antigravity\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := harnessCLI(t, "")
			c.loaded = tt.launchd
			t.Setenv("ATTN_CLAUDE_BIN", "")
			s := startAPI(t, boardRuns(), healthy)
			if err := os.WriteFile(filepath.Join(s.Home, "config.yaml"), []byte(tt.config), 0o600); err != nil {
				t.Fatal(err)
			}
			lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			c.run("doctor")
			if !strings.Contains(c.stdout.String(), tt.want) {
				t.Errorf("no %q in:\n%s", tt.want, c.stdout.String())
			}
		})
	}
}

func TestDaemonDiffers(t *testing.T) {
	running := []model.HarnessStatus{{ID: "claude", Default: true, Path: "/opt/test/claude"}}
	if got := daemonDiffers(harnessesFor("opencode"), nil, running); !slices.Equal(got, []string{"claude as the default"}) {
		t.Errorf("another default: %q", got)
	}
	if got := daemonDiffers(harnessesFor(""), nil, running); len(got) != 0 {
		t.Errorf("attn's own default: %q", got)
	}
}

// attn status prints a line per harness: Claude's with its config
// directory; OpenCode's with the plugin's state, which processes report
// and how reads go; one that meters its own use with where the numbers are
// from. The JSON has them all.
func TestStatusHarnesses(t *testing.T) {
	now := cliNow
	reporting := &model.Reporting{Servers: 1, TUIs: 2}
	st := model.Status{
		Claude: model.ClaudeInfo{Path: "/opt/test/claude", Version: "2.1.304", ConfigDir: "/Users/test/.claude"},
		Harnesses: []model.HarnessStatus{
			{ID: "claude", Name: "Claude Code", Default: true, Path: "/opt/test/claude", Version: "2.1.304"},
			{ID: "opencode", Name: "OpenCode", Path: "/opt/test/opencode", Version: "2.1.0",
				Hooks: model.Hooks{Installed: true, Reporting: reporting}, Poll: model.Poll{LastSuccessAt: now.Add(-2 * time.Second)}},
			{ID: "opencode", Name: "OpenCode", Hooks: model.Hooks{Reporting: &model.Reporting{}},
				Poll: model.Poll{ConsecutiveFailures: 3, LastError: "opencode.db isn't OpenCode 2's: it has no session_v2"}},
			{ID: "another", Name: "Another"},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{Cache: model.UsageCached, FetchedAt: now.Add(-3 * time.Minute), RefreshedAt: now.Add(-time.Minute), RefreshError: "offline"}},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{Error: "permission denied"}},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{Cache: model.UsageNotCached, Error: "permission denied"}},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{Cache: model.UsageOtherAccount}},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{Cache: model.UsageNoAccount}},
			{ID: "metered", Path: "/opt/test/metered", Usage: &model.UsageSource{}},
		},
	}
	lines := make([]string, 0, len(st.Harnesses))
	for _, hs := range runningHarnesses(st) {
		lines = append(lines, hs.ID+" "+harnessLine(hs, st.Claude, now))
	}
	want := []string{
		"claude /opt/test/claude (2.1.304) · config /Users/test/.claude",
		"opencode /opt/test/opencode (2.1.0) · plugin installed, 1 server and 2 TUIs reporting · read 2s ago",
		"opencode (not found yet) · plugin not installed (attn install hooks) · ⚠ read failing 3 times: opencode.db isn't OpenCode 2's: it has no session_v2",
		"another (not found yet)",
		"metered /opt/test/metered · usage from 3m ago · refresh failed 1m ago (offline)",
		"metered /opt/test/metered · can't read its usage: permission denied",
		"metered /opt/test/metered · no usage reported yet · last read failed (permission denied)",
		"metered /opt/test/metered · usage held is another account's",
		"metered /opt/test/metered · no account with usage limits signed in",
		"metered /opt/test/metered · usage not read yet",
	}
	if !slices.Equal(lines, want) {
		t.Errorf("lines\n %q\nwant\n %q", lines, want)
	}
	// An older daemon lists none: Claude's line comes from status.claude.
	if got := runningHarnesses(model.Status{Claude: st.Claude}); len(got) != 1 || got[0].ID+" "+harnessLine(got[0], st.Claude, now) != want[0] {
		t.Errorf("from an older daemon: %+v", got)
	}

	s := startAPI(t, boardRuns(), withClaude(healthy, func(c *node.HarnessHealth) { c.Version = "2.1.301" }))
	lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	c := &testCLI{t: t}
	if code := c.run("status", "--json"); code != 0 {
		t.Fatalf("--json: exit %d", code)
	}
	var got model.Status
	if err := json.Unmarshal(c.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if wantJSON := []model.HarnessStatus{{ID: "claude", Name: "Claude Code", Default: true, Path: "/opt/test/claude", Version: "2.1.301", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "usage", "versions", "restart", "move", "reply"}}}; !slices.EqualFunc(got.Harnesses, wantJSON, sameHarness) {
		t.Errorf("--json harnesses %+v, want %+v", got.Harnesses, wantJSON)
	}
}

func sameHarness(a, b model.HarnessStatus) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Default == b.Default && a.Path == b.Path && a.Version == b.Version && slices.Equal(a.Capabilities, b.Capabilities)
}

// When config.yaml names a claude, the plist carries no ATTN_CLAUDE_BIN
// (which would override it) whatever this shell sets, and its PATH starts
// with that claude's folder.
func TestDaemonInstallLeavesConfigYAMLsClaude(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd is macOS's")
	}
	c, userHome := harnessCLI(t, "harnesses:\n  claude:\n    path: ~/.local/bin/claude\n")
	t.Setenv("ATTN_CLAUDE_BIN", "/opt/test/claude")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if code := c.run("daemon", "install"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	if c.installed == nil || c.installed.Dirs[0] != filepath.Join(userHome, ".local", "bin") ||
		slices.ContainsFunc(c.installed.Env, func(v loginitem.Var) bool { return v.Name == "ATTN_CLAUDE_BIN" }) {
		t.Errorf("installed %+v; want config.yaml's claude, left to it", c.installed)
	}
}

// The plist carries what this shell sets of where each harness attn runs
// keeps its things, and nothing of one config.yaml leaves off.
func TestDaemonInstallCarriesWhereEachHarnessKeepsItsThings(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd is macOS's")
	}
	always := []loginitem.Var{{Name: "ATTN_CLAUDE_BIN", Value: "/opt/test/claude"}, {Name: "CLAUDE_CONFIG_DIR", Value: "/c"}}
	for file, want := range map[string][]loginitem.Var{
		"harnesses:\n  opencode:\n    enabled: false\n": always,
		"": append(slices.Clip(always), loginitem.Var{Name: "OPENCODE_DB", Value: "/o/db"}, loginitem.Var{Name: "XDG_CONFIG_HOME", Value: "/x"}),
	} {
		c, _ := harnessCLI(t, file)
		for _, kv := range [][2]string{{"ATTN_CLAUDE_BIN", "/opt/test/claude"}, {"CLAUDE_CONFIG_DIR", "/c"}, {"OPENCODE_DB", "/o/db"}, {"OPENCODE_CONFIG_DIR", ""}, {"XDG_CONFIG_HOME", "/x"}, {"XDG_DATA_HOME", ""}, {"XDG_STATE_HOME", ""}, {"CODEX_HOME", ""}} {
			t.Setenv(kv[0], kv[1])
		}
		if code := c.run("daemon", "install"); code != 0 {
			t.Fatalf("exit %d: %s", code, c.stderr.String())
		}
		if !slices.Equal(c.installed.Env, want) {
			t.Errorf("with %q the plist carries %v, want %v", file, c.installed.Env, want)
		}
	}
}

// The daemon runs the harnesses config.yaml knows, Claude's adapter under
// the control plane's id for Claude, the default; each as harnesses: says.
func TestDaemonHarnesses(t *testing.T) {
	if claude.ID != model.HarnessClaude || state.HarnessClaude != model.HarnessClaude || config.DefaultHarness != model.HarnessClaude {
		t.Errorf("Claude's adapter is %q, the control plane's %q, attn's default %q; want %q", claude.ID, state.HarnessClaude, config.DefaultHarness, model.HarnessClaude)
	}
	userHome := t.TempDir()
	noEnv := func(string) string { return "" }
	ids := func(cfg config.Harnesses) []string {
		reg := daemonHarnesses(cfg, noEnv, home.Home{Path: t.TempDir()}, userHome, slog.New(slog.DiscardHandler))
		out := make([]string, 0, len(reg.All()))
		for _, h := range reg.All() {
			out = append(out, h.ID())
		}
		return out
	}
	if got := ids(config.Harnesses{Set: map[string]config.HarnessSetting{"claude": {Path: "~/bin/claude"}, "opencode": {Enabled: true}}}); !slices.Equal(got, config.KnownHarnesses()) {
		t.Errorf("none off: the daemon runs %q, config.yaml knows %q", got, config.KnownHarnesses())
	}
	if got := ids(config.Harnesses{Set: map[string]config.HarnessSetting{"opencode": {Off: true}, "antigravity": {Off: true}}}); !slices.Equal(got, []string{"claude", "codex"}) {
		t.Errorf("OpenCode and Antigravity off: the daemon runs %q", got)
	}
	reg := daemonHarnesses(config.Harnesses{Set: map[string]config.HarnessSetting{"claude": {Path: "~/bin/claude"}}}, noEnv, home.Home{Path: t.TempDir()}, userHome, slog.New(slog.DiscardHandler))
	a, ok := reg.Get(state.HarnessClaude)
	if !ok {
		t.Fatal("no claude")
	}
	if path, err := a.(*claude.Adapter).ClaudePath(); err != nil || path != filepath.Join(userHome, "bin", "claude") {
		t.Errorf("Claude's adapter runs %q, %v; want config.yaml's", path, err)
	}
}

// A host's node runs OpenCode, Codex and Antigravity beside Claude where attn installed
// itself, whose hooks run the attn there, and Claude alone anywhere else.
func TestHostHarnesses(t *testing.T) {
	for _, installed := range []bool{true, false} {
		reg := hostHarnesses(config.Harnesses{}, func(string) string { return "" }, home.Home{Path: t.TempDir()}, t.TempDir(), &hostNode{installed: installed}, slog.New(slog.DiscardHandler))
		for _, id := range []string{opencode.ID, codex.ID, antigravity.ID} {
			if _, runs := reg.Get(id); runs != installed {
				t.Errorf("installed %v: runs %s %v", installed, id, runs)
			}
		}
		if _, runs := reg.Get(claude.ID); !runs {
			t.Errorf("installed %v: doesn't run Claude", installed)
		}
	}
}

// A host's node finds agy where the login shell does, not on its own PATH, and asks it in
// attn's home there, where the note of when it last asked is kept.
func TestAHostsAgyIsAskedInAttnsHome(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // the node's own, with no agy
	h, user, bin := home.Home{Path: t.TempDir()}, t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\npwd -P > \"$HOME/asked-in\"\necho 'Signed in as someone'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	agy, _ := hostHarnesses(config.Harnesses{}, func(string) string { return "" }, h, user, &hostNode{installed: true}, slog.New(slog.DiscardHandler)).Get(antigravity.ID)
	env := []string{"HOME=" + user, "PATH=" + bin}
	agy.(harness.InLogin).Login(env)
	auth, err := agy.(harness.Authed).Auth(t.Context(), env, harness.Routine)
	if err != nil || !auth.SignedIn {
		t.Errorf("signed in: %t, %v", auth.SignedIn, err)
	}
	in, _ := os.ReadFile(filepath.Join(user, "asked-in"))
	if want, err := filepath.EvalSymlinks(h.Path); err != nil || strings.TrimSpace(string(in)) != want {
		t.Errorf("asked in %q, want %q (%v)", in, want, err)
	}
}

// The daemon takes harnesses: whenever that section reads well, even if
// another doesn't (a typo in keys: leaves claude as configured), and
// attn's defaults when harnesses: itself has a problem.
func TestHarnessesOf(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		want         config.Harnesses
	}{
		{"none", "", config.Harnesses{}},
		{"read well", "harnesses:\n  claude:\n    path: /opt/claude/claude\n", config.Harnesses{Set: map[string]config.HarnessSetting{"claude": {Path: "/opt/claude/claude"}}}},
		{"a typo in keys:", "keys:\n  archivd: A\nharnesses:\n  claude:\n    path: /opt/claude/claude\n", config.Harnesses{Set: map[string]config.HarnessSetting{"claude": {Path: "/opt/claude/claude"}}}},
		{"a problem in harnesses:", "keys:\n  archived: A\nharnesses:\n  claude:\n    path: bin/claude\n", config.Harnesses{Set: map[string]config.HarnessSetting{"opencode": {Off: true}, "codex": {Off: true}, "antigravity": {Off: true}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			harnessCLI(t, tt.config)
			h, err := home.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			if got := harnessesOf(h); !got.Equal(tt.want) {
				t.Errorf("harnessesOf = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func harnessesFor(def string) config.Harnesses { return config.Harnesses{Default: def} }

// openCodeAt is an opencode installed as Homebrew lays it out: a Cellar
// folder named for version, linked onto PATH.
func openCodeAt(t *testing.T, version string) string {
	t.Helper()
	root := t.TempDir()
	exe := filepath.Join(root, "Cellar", "opencode", version, "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "bin", "opencode")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	return link
}

// openCodeDB builds an opencode.db from the adapter's named fixtures.
func openCodeDB(t *testing.T, fixtures ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, f := range fixtures {
		b, err := os.ReadFile(filepath.Join("..", "internal", "adapter", "opencode", "testdata", f))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// With OpenCode enabled, doctor reports which opencode attn reads the
// version of and from where, whether it and its database are OpenCode 2's,
// and whether attn's plugin is the one this attn writes. With OpenCode
// off, it says nothing of either.
func TestDoctorOnOpenCode(t *testing.T) {
	v2, v1 := openCodeAt(t, "2.1.0"), openCodeAt(t, "1.19.3")
	good := openCodeDB(t, "schema-2.1.0.sql")
	old := openCodeDB(t, "forbidden-2.1.0.sql")
	on := "harnesses:\n  opencode:\n    enabled: true\n"
	for _, tt := range []struct {
		name, config, bin, db string
		onPath                bool
		plugin                string // "", "this", "other", "foreign"
		lines                 []string
	}{
		{name: "off", config: "", lines: nil},
		{name: "not on PATH", config: on, db: good, lines: []string{
			"! opencode     opencode isn't on your PATH, so attn can't tell which version is installed; set ATTN_OPENCODE_BIN to its path, or give it in config.yaml (harnesses: opencode: path:)",
			"! plugin       not installed in ~/oc-config/plugins/attn, so attn shows no OpenCode agents: attn install hooks writes it",
		}},
		{name: "on PATH, no database", config: on, onPath: true, db: filepath.Join(t.TempDir(), "opencode.db"), lines: []string{
			"! opencode     " + v2 + " (PATH), OpenCode 2.1.0; no database at {db}: OpenCode makes it as it first runs",
		}},
		{name: "OpenCode 1's database", config: on, bin: v2, db: old, lines: []string{
			"! opencode     " + v2 + " (ATTN_OPENCODE_BIN), OpenCode 2.1.0; opencode.db isn't OpenCode 2's: it has no session_v2 ({db}): OpenCode 2 migrates it as it first runs",
		}},
		{name: "OpenCode 1", config: on + "    path: " + v1 + "\n", db: good, lines: []string{
			"! opencode     " + v1 + " (config.yaml), OpenCode 1.19.3, isn't OpenCode 2, which attn supports alone: upgrade it",
		}},
		{name: "all well", config: on + "    path: " + v2 + "\n", db: good, plugin: "this", lines: []string{
			"✓ opencode     " + v2 + " (config.yaml), OpenCode 2.1.0; its database {db}, OpenCode 2's",
			"✓ plugin       installed in ~/oc-config/plugins/attn",
		}},
		{name: "another attn's plugin", config: on, bin: v2, db: good, plugin: "other", lines: []string{
			"! plugin       installed in ~/oc-config/plugins/attn by another attn: attn install hooks writes this one's",
		}},
		{name: "a foreign plugin folder", config: on, bin: v2, db: good, plugin: "foreign", lines: []string{
			"✗ plugin       ~/oc-config/plugins/attn holds files attn didn't write, which it leaves as they are: move them, then attn install hooks",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, userHome := harnessCLI(t, tt.config)
			if tt.onPath {
				c.onPath["opencode"] = v2
			}
			t.Setenv("ATTN_OPENCODE_BIN", tt.bin)
			t.Setenv("OPENCODE_DB", tt.db)
			config := filepath.Join(userHome, "oc-config")
			t.Setenv("OPENCODE_CONFIG_DIR", config)
			switch tt.plugin {
			case "this", "other":
				attn := c.self.Path
				if tt.plugin == "other" {
					attn = "/opt/other/attn"
				}
				files, err := opencode.PluginFiles(attn)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := opencode.InstallPlugin(config, files); err != nil {
					t.Fatal(err)
				}
			case "foreign":
				if err := os.MkdirAll(opencode.PluginDir(config), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(opencode.PluginDir(config), "index.js"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c.run("doctor")
			out := c.stdout.String()
			lines := strings.Split(out, "\n")
			for _, want := range tt.lines {
				want = strings.ReplaceAll(strings.ReplaceAll(want, "~/", userHome+"/"), "{db}", tt.db)
				if !slices.Contains(lines, want) {
					t.Errorf("no line %q in:\n%s", want, out)
				}
			}
			if tt.lines == nil && (strings.Contains(out, "opencode ") || strings.Contains(out, "plugin ")) {
				t.Errorf("OpenCode off, doctor says:\n%s", out)
			}
		})
	}
}

// doctor's plugin line names the servers and TUIs the daemon hears from,
// and any OpenCode TUI started before attn's plugin was written (it
// reports once restarted).
func TestDoctorOnThePluginsReports(t *testing.T) {
	c, userHome := harnessCLI(t, "harnesses:\n  opencode:\n    enabled: true\n")
	ocConfig := filepath.Join(userHome, "oc-config")
	t.Setenv("OPENCODE_CONFIG_DIR", ocConfig)
	files, err := opencode.PluginFiles(c.self.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opencode.InstallPlugin(ocConfig, files); err != nil {
		t.Fatal(err)
	}
	written, err := opencode.PluginWritten(ocConfig)
	if err != nil {
		t.Fatal(err)
	}
	c.openCodeTUIs = []opencode.TUI{
		{PID: 901, Start: written.Add(-time.Hour), TTY: "/dev/ttys003"},
		{PID: 902, Start: written.Add(time.Minute), TTY: "/dev/ttys004"},
	}
	st := model.Status{Harnesses: []model.HarnessStatus{{ID: "opencode", Hooks: model.Hooks{Installed: true, Reporting: &model.Reporting{Servers: 1, TUIs: 1}}}}}
	got := checkPlugin(c.deps(), userHome, st, true)
	want := "installed in " + opencode.PluginDir(ocConfig) + "; 1 server and 1 TUI report; " +
		"the OpenCode TUI on ttys003 started before it was written, so it doesn't report: restart it"
	if got.verdict != warn || got.text != want {
		t.Errorf("plugin: %v %q\nwant  %q", got.verdict, got.text, want)
	}

	// Once every TUI reports, the one that started before has loaded it again.
	st.Harnesses[0].Poll.LastSuccessAt, st.Harnesses[0].Hooks.Reporting.TUIs = cliNow, 2
	want = "installed in " + opencode.PluginDir(ocConfig) + "; 1 server and 2 TUIs report"
	if got := checkPlugin(c.deps(), userHome, st, true); got.verdict != pass || got.text != want {
		t.Errorf("all report: %v %q\nwant  %q", got.verdict, got.text, want)
	}
}

// doctor counts running OpenCode TUIs that started after the plugin was
// written but don't report (a policy refusing it, or a failed load), but
// only once the daemon has observed OpenCode, since until then they may
// not have reported yet.
func TestDoctorOnTUIsThatDontReport(t *testing.T) {
	c, userHome := harnessCLI(t, "harnesses:\n  opencode:\n    enabled: true\n")
	ocConfig := filepath.Join(userHome, "oc-config")
	t.Setenv("OPENCODE_CONFIG_DIR", ocConfig)
	files, err := opencode.PluginFiles(c.self.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opencode.InstallPlugin(ocConfig, files); err != nil {
		t.Fatal(err)
	}
	written, err := opencode.PluginWritten(ocConfig)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		c.openCodeTUIs = append(c.openCodeTUIs, opencode.TUI{PID: 901 + i, Start: written.Add(time.Minute), TTY: "/dev/ttys00" + strconv.Itoa(i)})
	}
	status := func(observed time.Time) model.Status {
		return model.Status{Harnesses: []model.HarnessStatus{{ID: "opencode", Poll: model.Poll{LastSuccessAt: observed},
			Hooks: model.Hooks{Installed: true, Reporting: &model.Reporting{Servers: 1, TUIs: 1}}}}}
	}
	text := "installed in " + opencode.PluginDir(ocConfig) + "; 1 server and 1 TUI report"
	if got := checkPlugin(c.deps(), userHome, status(time.Time{}), true); got.verdict != pass || got.text != text {
		t.Errorf("before the daemon observed OpenCode: %v %q", got.verdict, got.text)
	}
	want := text + "; 2 OpenCode TUIs running don't report: restart them, and where one still doesn't report, OpenCode's log says why it didn't load attn's plugin"
	if got := checkPlugin(c.deps(), userHome, status(cliNow), true); got.verdict != warn || got.text != want {
		t.Errorf("plugin: %v %q\nwant  %q", got.verdict, got.text, want)
	}
}

// A daemon that couldn't read which harnesses are on says so, as it runs without those
// config.yaml may have turned on: nothing kept of them is deleted then.
func TestHarnessesReadAsTheDaemonBegins(t *testing.T) {
	for file, want := range map[string]bool{
		"": true, "harnesses:\n  antigravity:\n    enabled: true\n": true, "keys:\n  nope: [\"x\"]\n": true,
		"harnesses:\n  antigravity:\n    enabled: maybe\n": false,
	} {
		h := home.Home{Path: t.TempDir()}
		if err := os.WriteFile(h.Config(), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		opts, err := daemonOptions(h, slog.New(slog.DiscardHandler))
		if err != nil || opts.HarnessesRead != want {
			t.Errorf("with %q: read %v, %v; want %v", file, opts.HarnessesRead, err, want)
		}
	}
}
