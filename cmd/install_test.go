package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/hookfile"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// userSettings is shaped like a real settings file: an env block, the
// user's own hooks, other keys.
const userSettings = `{
  "env": {
    "EXAMPLE_TOKEN": "not-a-real-secret"
  },
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "~/.config/example/tab-status idle"
          }
        ]
      }
    ]
  },
  "tui": "fullscreen"
}
`

// hooksCLI is a CLI whose attn is this test binary, on PATH, over a fresh
// attn home and a Claude config directory holding settingsJSON.
func hooksCLI(t *testing.T, settingsJSON string) (*testCLI, string) {
	t.Helper()
	t.Setenv("ATTN_HOME", filepath.Join(t.TempDir(), "attn"))
	configDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	path := filepath.Join(configDir, "settings.json")
	if settingsJSON != "" {
		if err := os.WriteFile(path, []byte(settingsJSON), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	self, err := executable.Self()
	if err != nil {
		t.Fatal(err)
	}
	// attn install hooks writes the absolute PATH entry into Claude's hooks;
	// give it one named attn, as a real install has, pointing at this test
	// binary.
	link := filepath.Join(t.TempDir(), "attn")
	if err := os.Symlink(self.Path, link); err != nil {
		t.Fatal(err)
	}
	onPath, err := executable.At(link)
	if err != nil {
		t.Fatal(err)
	}
	return &testCLI{t: t, self: onPath, onPath: map[string]string{"attn": link, "claude": "/opt/test/claude"}}, path
}

// Another harness's hooks go in the file it shares with everyone's, unless
// config.yaml turns it off, and come out exactly, whatever config.yaml says by
// then; one that refuses them, being too old, says why, and Claude's are done.
func TestInstallHooksOfAThirdHarness(t *testing.T) {
	adaptertest.Add(t)
	c, claudes := hooksCLI(t, "")
	thirdHome, bin := t.TempDir(), filepath.Join(t.TempDir(), adaptertest.Command)
	t.Setenv(adaptertest.HomeEnv, thirdHome)
	c.onPath[adaptertest.Command] = bin
	path := filepath.Join(thirdHome, "hooks.json")
	const others = `{"hooks": {"TurnEnded": [{"hooks": [{"type": "command", "command": "say done"}]}]}}`
	for file, content := range map[string]string{path: others, bin: "old"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  third:\n    enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code != 0 || strings.Contains(c.stdout.String(), path) {
		t.Fatalf("with it off: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}
	if err := os.Remove(h.Config()); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code == 0 || !strings.Contains(c.stderr.String(), adaptertest.ErrTooOld.Error()) || c.stdout.String() != "attn: hooks already installed in "+claudes+"\n" {
		t.Errorf("too old: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}
	for file, content := range map[string]string{bin: "new", path: "{not json"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.run("install", "hooks"); code == 0 || !strings.Contains(c.stderr.String(), path+": not a settings file attn can edit") {
		t.Errorf("its file broken: exit %d, %s", code, c.stderr.String())
	}
	if err := os.WriteFile(path, []byte(others), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code != 0 || !strings.HasSuffix(c.stdout.String(), "attn: installed hooks in "+path+"\nApprove them in third: "+adaptertest.Approve+".\n") {
		t.Errorf("install: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), c.onPath["attn"]+" hook third TurnEnded") || !strings.Contains(string(b), "say done") {
		t.Errorf("its hooks: %s, %v", b, err)
	}
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  third:\n    enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("uninstall", "hooks"); code != 0 || c.stdout.String() != "attn: removed attn's hooks from "+claudes+"\nattn: removed attn's hooks from "+path+"\n" {
		t.Errorf("uninstall: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != others {
		t.Errorf("its hooks after: %s, %v; want %s", b, err, others)
	}
	if left, err := filepath.Glob(filepath.Join(h.BackupsDir(), "*.json")); err != nil || len(left) != 0 {
		t.Errorf("copies left: %q, %v", left, err)
	}
}

// testAttn is the absolute path a test's hooks run.
const testAttn = "/opt/attn/bin/attn"

func TestInstallAndUninstallHooks(t *testing.T) {
	c, path := hooksCLI(t, userSettings)
	if code := c.run("install", "hooks"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	if !strings.Contains(c.stderr.String(), "~/.attn unless it sets ATTN_HOME, not to "+os.Getenv("ATTN_HOME")) {
		t.Errorf("no word on the home hooks report to: %q", c.stderr.String())
	}
	out := c.stdout.String()
	if !strings.Contains(out, "installed hooks for 11 events in "+path) || !strings.Contains(out, "backed up to ") {
		t.Errorf("stdout %q", out)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := claude.InspectSettings(b)
	if err != nil || len(r.Events) != len(claude.Hooks) {
		t.Errorf("installed for %v, %v", r.Events, err)
	}
	if !strings.Contains(string(b), c.onPath["attn"]+` hook SessionStart`) {
		t.Errorf("the hooks don't run attn by the absolute path on PATH:\n%s", b)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode().Perm())
	}
	backups, err := filepath.Glob(filepath.Join(home.Home{Path: os.Getenv("ATTN_HOME")}.BackupsDir(), "settings-*.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups %v, %v", backups, err)
	}
	if got, _ := os.ReadFile(backups[0]); string(got) != userSettings {
		t.Errorf("the backup holds %q", got)
	}

	if code := c.run("install", "hooks"); code != 0 || c.stdout.String() != "attn: hooks already installed in "+path+"\n" {
		t.Errorf("again: exit %d, %q", code, c.stdout.String())
	}

	oldBackup := filepath.Join(home.Home{Path: os.Getenv("ATTN_HOME")}.BackupsDir(), "settings-2020-01-01T000000.000000000Z.json")
	if err := os.WriteFile(oldBackup, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("uninstall", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "removed attn's hooks from "+path) {
		t.Fatalf("uninstall: exit %d, %q %q", code, c.stdout.String(), c.stderr.String())
	}
	if backups, _ := filepath.Glob(filepath.Join(home.Home{Path: os.Getenv("ATTN_HOME")}.BackupsDir(), "settings-*.json")); len(backups) != 0 {
		t.Errorf("settings backups after uninstall: %v", backups)
	}
	if got, _ := os.ReadFile(path); string(got) != userSettings {
		t.Errorf("after uninstall:\n%s\nwant\n%s", got, userSettings)
	}
	noop := filepath.Join(home.Home{Path: os.Getenv("ATTN_HOME")}.BackupsDir(), "settings-noop.json")
	if err := os.WriteFile(noop, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("uninstall", "hooks"); code != 0 || c.stdout.String() != "attn: no attn hooks in "+path+"\n" {
		t.Errorf("again: exit %d, %q", code, c.stdout.String())
	}
	if _, err := os.Stat(noop); err == nil {
		t.Error("a settings backup survived the no-op uninstall")
	}
}

// A failed edit leaves the settings backups alone: attn didn't finish the
// uninstall, so it hasn't taken the copies away.
func TestUninstallKeepsBackupsWhenTheEditFails(t *testing.T) {
	c, _ := hooksCLI(t, "{ not json\n")
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.BackupsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(h.BackupsDir(), "settings-old.json")
	if err := os.WriteFile(backup, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("uninstall", "hooks"); code == 0 {
		t.Fatalf("uninstall of an unparseable settings file: exit %d", code)
	}
	if _, err := os.Stat(backup); err != nil {
		t.Errorf("the backup was removed after a failed edit: %v", err)
	}
}

// In a folder that isn't an attn home, uninstall removes the hook but
// leaves that folder's files alone, except the backup it just wrote.
func TestUninstallInAForeignHomeKeepsItsFiles(t *testing.T) {
	hooked := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"` +
		claude.HookCommandAt("Stop", "/opt/attn/bin/attn") + `"}]}]}}`
	c, path := hooksCLI(t, hooked)
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := os.MkdirAll(h.BackupsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	// More than the ten an attn home keeps, so a prune in this folder
	// would show.
	for i := range 12 {
		name := fmt.Sprintf("settings-foreign-%02d.json", i)
		if err := os.WriteFile(filepath.Join(h.BackupsDir(), name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.run("uninstall", "hooks"); code != 0 {
		t.Fatalf("uninstall in a foreign home: exit %d, %q", code, c.stderr.String())
	}
	backups, err := filepath.Glob(filepath.Join(h.BackupsDir(), "settings-*.json"))
	if err != nil || len(backups) != 12 {
		t.Errorf("settings backups %v, %v; want the 12 foreign ones", backups, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(got), "/opt/attn/bin/attn hook Stop") {
		t.Errorf("the attn hook after uninstall: %q, %v", got, err)
	}
}

// Hooks run attn from PATH: without this attn there, attn says how to put
// it there and changes nothing.
func TestInstallHooksNeedsThisAttnOnPath(t *testing.T) {
	other := filepath.Join(t.TempDir(), "attn")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, onPath := range map[string]string{"none": "", "another": other} {
		t.Run(name, func(t *testing.T) {
			c, path := hooksCLI(t, userSettings)
			delete(c.onPath, "attn")
			if onPath != "" {
				c.onPath["attn"] = onPath
			}
			if code := c.run("install", "hooks"); code != exitFailure || !strings.Contains(c.stderr.String(), "PATH") {
				t.Errorf("exit %d, %q", code, c.stderr.String())
			}
			if onPath == "" && !strings.Contains(c.stderr.String(), putOnPath(c.deps(), c.self.Path)+"; then run attn install hooks again") {
				t.Errorf("no way to fix it in %q", c.stderr.String())
			}
			if got, _ := os.ReadFile(path); string(got) != userSettings {
				t.Errorf("settings changed: %s", got)
			}
		})
	}
}

func TestInstallHooksRefusesASettingsFileItCantRead(t *testing.T) {
	c, path := hooksCLI(t, "// a comment\n{}")
	if code := c.run("install", "hooks"); code != exitFailure || !strings.Contains(c.stderr.String(), "not a settings file attn can edit") {
		t.Errorf("exit %d, %q", code, c.stderr.String())
	}
	if got, _ := os.ReadFile(path); string(got) != "// a comment\n{}" {
		t.Errorf("settings changed: %s", got)
	}
}

func installed(t *testing.T) string {
	t.Helper()
	b, err := hookfile.AddHooks([]byte(userSettings), claude.SettingsHooks(testAttn))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An older attn's hooks run attn from PATH. Installing again replaces them
// with this attn's absolute path instead of leaving both to run.
func TestInstallHooksReplacesOlderPathHooks(t *testing.T) {
	old := make([]hookfile.Hook, 0, len(claude.Hooks))
	for _, h := range claude.Hooks {
		old = append(old, hookfile.Hook{Event: h.Event, Command: claude.HookCommand(h.Event), Async: h.Async, Timeout: h.Timeout})
	}
	doc, err := hookfile.AddHooks([]byte(userSettings), old)
	if err != nil {
		t.Fatal(err)
	}
	c, path := hooksCLI(t, string(doc))
	if code := c.run("install", "hooks"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), `"attn hook `) {
		t.Errorf("an old PATH hook is left:\n%s", got)
	}
	if !strings.Contains(string(got), c.onPath["attn"]+` hook Stop`) {
		t.Errorf("the absolute hook is missing:\n%s", got)
	}
	r, err := claude.InspectSettings(got)
	if err != nil || len(r.Events) != len(claude.Hooks) {
		t.Errorf("installed for %v, %v", r.Events, err)
	}
}

// What attn installs: each command by attn's absolute path, per-tool-call
// events async, and a 5s timeout on every hook but SessionEnd's, where a
// timeout would raise Claude's budget for all SessionEnd hooks.
func TestInstalledHookEntries(t *testing.T) {
	text := installed(t)
	var doc struct {
		Hooks map[string][]struct {
			Hooks []map[string]any `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	for _, h := range claude.Hooks {
		groups := doc.Hooks[h.Event]
		got := groups[len(groups)-1].Hooks[0]
		want := map[string]any{"type": "command", "command": testAttn + " hook " + h.Event + " 2>/dev/null || true", "timeout": float64(5)}
		switch h.Event {
		case claude.HookPostToolUse, claude.HookPostToolUseFailure:
			want["async"] = true
		case claude.HookSessionEnd:
			delete(want, "timeout")
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", h.Event, got, want)
		}
	}
	if !strings.Contains(text, `"command": "`+testAttn+` hook Stop 2>/dev/null || true"`) {
		t.Errorf("the commands don't run attn by its absolute path:\n%s", text)
	}
}

func TestDoctorAllWell(t *testing.T) {
	c, path := hooksCLI(t, installed(t))
	h := withClaude(healthy, func(c *node.HarnessHealth) {
		c.Hooks = model.Hooks{Installed: true, LastEventAt: cliNow.Add(-3 * time.Second), Events: 12, FromSpool: 1}
	})
	s := startAPI(t, boardRuns(), h)
	lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if code := c.run("doctor"); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	out := c.stdout.String()
	for _, want := range []string{
		"✓ attn         " + c.self.Path + " on your PATH is this attn",
		"✓ hooks        installed in " + path + " (11 events)",
		"✓ claude       /opt/test/claude",
		"✓ daemon       pid ",
		"✓ events       last heard 3s ago; 12 since the daemon started, 1 of them from the spool",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if c.ensured != 0 {
		t.Error("doctor started the daemon")
	}
}

func TestDoctorFindsWhatsBroken(t *testing.T) {
	c, path := hooksCLI(t, `{"disableAllHooks": true}`)
	c.onPath = nil
	if code := c.run("doctor"); code != exitFailure {
		t.Fatalf("exit %d:\n%s", code, c.stdout.String())
	}
	out := c.stdout.String()
	for _, want := range []string{
		"✗ attn         attn isn't on your PATH",
		"✗ hooks        " + path + " turns every hook off (disableAllHooks)",
		"✗ harnesses    no coding agent found here", "! claude       claude isn't on your PATH",
		"! daemon       not running; any attn command starts it",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "events") {
		t.Errorf("events reported without a daemon:\n%s", out)
	}
}

func TestDoctorOnHooks(t *testing.T) {
	partial, err := hookfile.AddHooks([]byte(userSettings), claude.SettingsHooks(testAttn)[:3])
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		settings string
		hooks    model.Hooks
		want     []string
		code     int
	}{
		{userSettings, model.Hooks{}, []string{"! hooks        not installed in"}, 0},
		{string(partial), model.Hooks{Installed: true}, []string{"! hooks        installed in", "for 3 of 11 events, without [Notification", "! events       none heard since the daemon started"}, 0},
		{installed(t), model.Hooks{Installed: true, LastEventAt: cliNow, Events: 4, Quiet: 1}, []string{"✗ events       the hooks of 1 agent went quiet"}, exitFailure},
		{installed(t), model.Hooks{Installed: true, LastEventAt: cliNow, Events: 4, Unreadable: 2}, []string{"! events       last heard 0s ago", "and 2 spooled lines unreadable"}, 0},
	}
	for _, tt := range tests {
		c, _ := hooksCLI(t, tt.settings)
		h := withClaude(healthy, func(c *node.HarnessHealth) { c.Hooks = tt.hooks })
		s := startAPI(t, nil, h)
		lock, err := daemon.AcquireLock(home.Home{Path: s.Home}.PIDFile())
		if err != nil {
			t.Fatal(err)
		}
		code := c.run("doctor")
		lock.Release()
		out := c.stdout.String()
		if code != tt.code {
			t.Errorf("exit %d, want %d:\n%s", code, tt.code, out)
		}
		for _, want := range tt.want {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in:\n%s", want, out)
			}
		}
	}
}

// The suggested fix: a link in a directory of yours on PATH, or else adding
// attn's own directory to PATH.
func TestPutOnPath(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	in := func(rel string) string { return filepath.Join(userHome, rel) }
	for _, dir := range []string{".local/bin", "bin", ".asdf/shims", ".cargo/bin"} {
		if err := os.MkdirAll(in(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	c := &testCLI{t: t}
	exe := "/Users/test/projects/attn/bin/attn"
	link := func(dir string) string { return "Link this one there: ln -s " + exe + " " + filepath.Join(dir, "attn") }
	const startup = "Add /Users/test/projects/attn/bin to PATH in your shell's startup file"
	for _, tt := range []struct{ name, path, want string }{
		{"~/.local/bin", "/usr/bin:" + in("missing") + ":" + in(".local/bin") + ":/bin", link(in(".local/bin"))},
		{"behind asdf's shims", in(".asdf/shims") + ":/usr/bin:" + in(".local/bin") + "/:" + in("bin"), link(in(".local/bin"))},
		{"~/bin", in(".cargo/bin") + ":" + in("bin") + ":/bin", link(in("bin"))},
		{"only directories tools manage", in(".asdf/shims") + ":" + in(".cargo/bin") + ":/usr/bin", startup},
		{"nothing of yours", "/usr/bin:relative/bin:" + userHome + ":/bin", startup},
	} {
		t.Setenv("PATH", tt.path)
		if got := putOnPath(c.deps(), exe); !strings.HasPrefix(got, tt.want) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Only a new terminal has the new PATH, for the sessions of each harness
// config.yaml has attn run, which are those that get its hooks.
func TestPutOnPathNamesTheHarnessesHere(t *testing.T) {
	adaptertest.Add(t)
	h := home.Home{Path: t.TempDir()}
	t.Setenv("ATTN_HOME", h.Path)
	t.Setenv("PATH", "/usr/bin")
	c := &testCLI{t: t, onPath: map[string]string{"claude": "/opt/test/claude"}}
	for file, want := range map[string]string{
		"": "Claude",
		"harnesses:\n  opencode:\n    enabled: true\n":                              "Claude and OpenCode",
		"harnesses:\n  opencode:\n    enabled: true\n  third:\n    enabled: true\n": "Claude, OpenCode and third",
		"harnesses:\n  nobodys: true\n":                                             "Claude",
	} {
		if err := os.WriteFile(h.Config(), []byte(file), 0o600); err != nil {
			t.Fatal(err)
		}
		want = "Add /opt/attn/bin to PATH in your shell's startup file, then start " + want + " sessions from a new terminal"
		if got := putOnPath(c.deps(), "/opt/attn/bin/attn"); got != want {
			t.Errorf("%q: %q, want %q", file, got, want)
		}
	}
}

// With OpenCode enabled, attn install hooks also writes attn's plugin into
// OpenCode's config folder, running the attn on PATH by path, and notes
// the home it reports to when this home isn't the default. attn uninstall
// hooks removes it, leaving the folder byte for byte as it was. A folder
// of the plugin's name that attn didn't write is refused.
func TestInstallAndUninstallTheOpenCodePlugin(t *testing.T) {
	c, _ := hooksCLI(t, userSettings)
	if err := os.MkdirAll(os.Getenv("ATTN_HOME"), 0o700); err != nil {
		t.Fatal(err)
	}
	markHome(t, os.Getenv("ATTN_HOME"))
	if err := os.WriteFile(filepath.Join(os.Getenv("ATTN_HOME"), "config.yaml"), []byte("harnesses:\n  opencode:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "opencode")
	t.Setenv("OPENCODE_CONFIG_DIR", config)
	if err := os.MkdirAll(config, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "opencode.jsonc"), []byte(`{"$schema":"https://example.invalid"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := dirTree(t, config)

	if code := c.run("install", "hooks"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	plugin := filepath.Join(config, "plugins", "attn")
	if out := c.stdout.String(); !strings.Contains(out, "installed its plugin in "+plugin) {
		t.Errorf("stdout %q", out)
	}
	if !strings.Contains(c.stderr.String(), "its plugin in OpenCode reports to the attn home of OpenCode's environment, ~/.attn unless it sets ATTN_HOME, not to "+os.Getenv("ATTN_HOME")) {
		t.Errorf("stderr %q", c.stderr.String())
	}
	b, err := os.ReadFile(filepath.Join(plugin, "server.js"))
	if err != nil || !strings.Contains(string(b), `const attn = "`+c.self.Path+`"`) {
		t.Errorf("server.js runs another attn: %v\n%s", err, b)
	}
	if code := c.run("install", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "its plugin already installed in "+plugin) {
		t.Errorf("again: exit %d, %q", code, c.stdout.String())
	}
	if code := c.run("uninstall", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "removed its plugin from "+plugin) {
		t.Fatalf("uninstall: exit %d, %q %q", code, c.stdout.String(), c.stderr.String())
	}
	if after := dirTree(t, config); !reflect.DeepEqual(before, after) {
		t.Errorf("OpenCode's config after:\n%v\nwant\n%v", after, before)
	}

	if err := os.MkdirAll(plugin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "notes.txt"), []byte("theirs"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code == 0 || !strings.Contains(c.stderr.String(), "files attn didn't write") {
		t.Errorf("over a foreign folder: exit %d, %q", code, c.stderr.String())
	}
}

func TestInstallHooksWithOpenCodeOff(t *testing.T) {
	c, _ := hooksCLI(t, userSettings)
	config := filepath.Join(t.TempDir(), "opencode")
	t.Setenv("OPENCODE_CONFIG_DIR", config)
	if code := c.run("install", "hooks"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Errorf("OpenCode's config made: %v", err)
	}
}

// attn install hooks goes by what is installed: a harness that never ran gets the
// home it would make, or is no failure where it makes its own alone; and with
// none installed it says which attn runs.
func TestInstallHooksInWhatIsHere(t *testing.T) {
	c, _ := hooksCLI(t, "")
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	delete(c.onPath, "claude")
	if code := c.run("install", "hooks"); code != exitFailure || !strings.Contains(c.stderr.String(), "no coding agent found here: attn shows claude, opencode, codex, agy once one is installed") {
		t.Errorf("with none: exit %d, %q", code, c.stderr.String())
	}
	for _, name := range []string{"claude", "codex", "agy"} {
		c.onPath[name] = filepath.Join(userHome, "bin", name)
	}
	if code := c.run("install", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "nothing put in Antigravity yet") {
		t.Errorf("exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
	for _, file := range []string{".claude/settings.json", ".codex/hooks.json"} {
		if _, err := os.Stat(filepath.Join(userHome, file)); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(filepath.Join(userHome, ".gemini")); !os.IsNotExist(err) {
		t.Errorf("Antigravity's home: %v", err)
	}

	// One too old for attn's plugin, that config.yaml doesn't name, is no failure either.
	if err := errors.Join(os.MkdirAll(filepath.Join(userHome, ".gemini"), 0o700), os.MkdirAll(filepath.Join(userHome, "bin"), 0o700),
		os.WriteFile(c.onPath["agy"], []byte("#!/bin/sh\necho 1.6.2\n"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code != 0 || !strings.Contains(c.stdout.String(), "nothing put in Antigravity yet: attn's plugin needs agy") {
		t.Errorf("an old agy: exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
}

// With a harnesses: attn can't read, which may turn some off, no hooks go anywhere.
func TestInstallHooksWithHarnessesUnread(t *testing.T) {
	c, settings := hooksCLI(t, userSettings)
	c.onPath["codex"] = "/opt/test/codex"
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := errors.Join(h.Ensure(slog.New(slog.DiscardHandler)), os.WriteFile(h.Config(), []byte("harnesses:\n  codex:\n    enabled: fals\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	if code := c.run("install", "hooks"); code != exitFailure || !strings.Contains(c.stderr.String(), "it puts no hooks anywhere") {
		t.Errorf("exit %d, %q", code, c.stderr.String())
	}
	if b, err := os.ReadFile(settings); err != nil || string(b) != userSettings {
		t.Errorf("Claude's settings: %v, %s", err, b)
	}
}

// dirTree maps every file under root to its bytes, plus every folder.
func dirTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || d.IsDir() {
			out[rel+"/"] = ""
			return err
		}
		b, err := os.ReadFile(path)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
