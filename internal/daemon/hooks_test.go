package daemon

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
)

// hookedHome is a host's home with a node installed, its user's home and
// login shell (CLAUDE_CONFIG_DIR set where config is), and Claude's
// settings there holding theme alone.
func hookedHome(t *testing.T, config string) (HooksOptions, string) {
	t.Helper()
	x := newHostHome(t)
	userHome := filepath.Dir(x.h.Path)
	if err := writeRecord(x.h, hostinstall.Record{Build: strings.Repeat("ab", 32), At: time.Unix(1, 0).UTC(), By: "c-0123456789ab", Linger: hostinstall.LingerOff}); err != nil {
		t.Fatal(err)
	}
	var env []string
	dir := filepath.Join(userHome, ".claude")
	if config != "" {
		dir = filepath.Join(userHome, config)
		env = []string{"CLAUDE_CONFIG_DIR=" + dir}
	}
	path := filepath.Join(dir, "settings.json")
	writeFile(t, path, "{\n  \"theme\": \"dark\"\n}\n")
	return HooksOptions{
		Home: x.h, LoginEnv: func(context.Context) ([]string, error) { return env, nil },
		goos: "linux", now: func() time.Time { return time.Unix(1791858682, 0) }, userHome: func() (string, error) { return userHome, nil },
	}, path
}

// attn node hooks install puts attn's 11 hooks in the settings of the
// Claude the login shell runs, recording them as attn's; again, it
// changes nothing; uninstall leaves the file byte for byte as it was. Hooks
// of attn's someone else put there are theirs: install adds none beside
// them and records them as theirs, and uninstall leaves them; where attn
// put none, uninstall records the hooks off.
func TestHooksRecordedAndUndone(t *testing.T) {
	for _, config := range []string{"", "claude-work"} {
		o, path := hookedHome(t, config)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := InstallHooks(t.Context(), o)
		if err != nil || !got.Changed || got.Path != path || got.Hooks != hostinstall.HooksAttn || !strings.HasPrefix(got.Backup, o.Home.BackupsDir()) {
			t.Fatalf("%q: install = %+v, %v", config, got, err)
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		report, err := claude.InspectSettings(after)
		if err != nil || len(report.Events) != len(claude.Hooks) || !strings.Contains(string(after), `"theme": "dark"`) ||
			!strings.Contains(string(after), `"`+o.Home.Bin()+` hook Stop 2>/dev/null || true"`) {
			t.Errorf("%q: the settings after install:\n%s", config, after)
		}
		if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksAttn || rec.Settings != path || rec.Build != strings.Repeat("ab", 32) {
			t.Errorf("%q: install.json %+v", config, rec)
		}
		if again, err := InstallHooks(t.Context(), o); err != nil || again.Changed || again.Hooks != hostinstall.HooksAttn {
			t.Errorf("%q: install again = %+v, %v", config, again, err)
		}
		gone, err := UninstallHooks(t.Context(), o)
		if err != nil || !gone.Changed || gone.Hooks != hostinstall.HooksOff {
			t.Errorf("%q: uninstall = %+v, %v", config, gone, err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != string(before) {
			t.Errorf("%q: the settings after uninstall:\n%s\nwant\n%s", config, b, before)
		}
		if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksOff {
			t.Errorf("%q: install.json %+v", config, rec)
		}
	}

	o, path := hookedHome(t, "")
	theirs := "{\n  \"hooks\": {\n    \"Stop\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"attn hook Stop\"}]}]\n  }\n}\n"
	writeFile(t, path, theirs)
	if got, err := InstallHooks(t.Context(), o); err != nil || got.Changed || got.Hooks != hostinstall.HooksTheirs {
		t.Errorf("theirs: install = %+v, %v", got, err)
	}
	if got, err := UninstallHooks(t.Context(), o); err != nil || got.Changed || got.Hooks != hostinstall.HooksTheirs {
		t.Errorf("theirs: uninstall = %+v, %v", got, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != theirs {
		t.Errorf("theirs: the settings:\n%s", b)
	}

	o, path = hookedHome(t, "")
	if got, err := UninstallHooks(t.Context(), o); err != nil || got.Changed || got.Hooks != hostinstall.HooksOff || got.Path != path {
		t.Errorf("never installed: uninstall = %+v, %v", got, err)
	}
	if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksOff || rec.Settings != path {
		t.Errorf("never installed: install.json %+v", rec)
	}
}

// attn node hooks refuses on a Mac, where attn install hooks puts the
// hooks in, in a daemon's home, and where no node is installed; and a login
// shell it can't read installs nothing.
func TestHooksRefused(t *testing.T) {
	o, _ := hookedHome(t, "")
	mac := o
	mac.goos = "darwin"
	if _, err := InstallHooks(t.Context(), mac); !errors.Is(err, ErrHooksRefused) {
		t.Errorf("on a Mac: %v", err)
	}
	if err := os.Remove(o.Home.NodeInstallFile()); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallHooks(t.Context(), o); !errors.Is(err, ErrHooksRefused) {
		t.Errorf("no node installed: %v", err)
	}
	o, path := hookedHome(t, "")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	o.LoginEnv = func(context.Context) ([]string, error) { return nil, errors.New("bash timed out") }
	if _, err := InstallHooks(t.Context(), o); err == nil {
		t.Error("installed without the login shell")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != string(before) {
		t.Errorf("the settings changed: %s", b)
	}
	writeFile(t, o.Home.DB(), "")
	if _, err := InstallHooks(t.Context(), o); !errors.Is(err, ErrHooksRefused) {
		t.Errorf("in a daemon's home: %v", err)
	}
}

// openCodeAt puts an opencode on the login shell's PATH of o, whose config is
// in its user's home, and returns that home's .config.
func openCodeAt(t *testing.T, o *HooksOptions) string {
	t.Helper()
	userHome := filepath.Dir(o.Home.Path)
	bin := filepath.Join(userHome, "bin")
	writeFile(t, filepath.Join(bin, "opencode"), "")
	if err := os.Chmod(filepath.Join(bin, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	o.LoginEnv = func(context.Context) ([]string, error) { return []string{"PATH=" + bin}, nil }
	writeFile(t, o.Home.Bin(), "")
	return filepath.Join(userHome, ".config")
}

// files are the paths under root and their bytes, folders ending in /.
func files(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		if d.IsDir() {
			out[strings.TrimPrefix(path, root)+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(path)
		out[strings.TrimPrefix(path, root)] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// attn node hooks install puts attn's plugin in OpenCode beside Claude's
// hooks, running the home's attn, where the login shell finds OpenCode, and
// uninstall takes both out, leaving OpenCode's config as it was. Each is
// recorded on its own, and either may be asked for alone.
func TestHooksOfOpenCodeToo(t *testing.T) {
	o, _ := hookedHome(t, "")
	config := openCodeAt(t, &o)
	dir := opencode.PluginDir(filepath.Join(config, "opencode"))
	writeFile(t, filepath.Join(config, "other.json"), "{}")
	before := files(t, config)

	stand, err := LookAtHooks(t.Context(), o)
	if err != nil || stand.Hooks != hostinstall.HooksOff || stand.OpenCode == nil || *stand.OpenCode != (hostinstall.Hooked{Path: dir, Hooks: hostinstall.HooksOff}) || !maps.Equal(files(t, config), before) {
		t.Fatalf("status = %+v (%+v), %v", stand, stand.OpenCode, err)
	}
	put, err := InstallHooks(t.Context(), o)
	if err != nil || put.Hooks != hostinstall.HooksAttn || put.OpenCode == nil || *put.OpenCode != (hostinstall.Hooked{Changed: true, Path: dir, Hooks: hostinstall.HooksAttn}) {
		t.Fatalf("install = %+v (%+v), %v", put, put.OpenCode, err)
	}
	if !opencode.PluginRuns(filepath.Join(config, "opencode"), o.Home.Bin()) {
		t.Error("the plugin doesn't run the home's attn")
	}
	if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksAttn || rec.Plugin != hostinstall.HooksAttn || rec.PluginIn != filepath.Join(config, "opencode") {
		t.Errorf("install.json %+v", rec)
	}
	if again, err := InstallHooks(t.Context(), o); err != nil || again.Changed || again.OpenCode.Changed {
		t.Errorf("install again = %+v (%+v), %v", again, again.OpenCode, err)
	}

	alone := o
	alone.Harnesses = []string{"claude"}
	if gone, err := UninstallHooks(t.Context(), alone); err != nil || !gone.Changed || gone.OpenCode != nil || readRecord(o.Home).Plugin != hostinstall.HooksAttn {
		t.Errorf("Claude's alone out = %+v (%+v), %v", gone, gone.OpenCode, err)
	}
	gone, err := UninstallHooks(t.Context(), o)
	if err != nil || gone.OpenCode == nil || *gone.OpenCode != (hostinstall.Hooked{Changed: true, Path: dir, Hooks: hostinstall.HooksOff}) {
		t.Errorf("uninstall = %+v (%+v), %v", gone, gone.OpenCode, err)
	}
	if after := files(t, config); !maps.Equal(after, before) {
		t.Errorf("OpenCode's config after: %v, want %v", after, before)
	}
	if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksOff || rec.Plugin != hostinstall.HooksOff {
		t.Errorf("install.json %+v", rec)
	}
}

// Where the login shell finds no OpenCode, its part goes unsaid and nothing
// is written for it.
func TestHooksWithNoOpenCode(t *testing.T) {
	o, _ := hookedHome(t, "")
	for name, do := range map[string]func(context.Context, HooksOptions) (hostinstall.HookedAll, error){"status": LookAtHooks, "install": InstallHooks, "uninstall": UninstallHooks} {
		if got, err := do(t.Context(), o); err != nil || got.OpenCode != nil {
			t.Errorf("%s = %+v, %v", name, got.OpenCode, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(o.Home.Path), ".config")); !errors.Is(err, fs.ErrNotExist) || readRecord(o.Home).Plugin != "" {
		t.Errorf("made OpenCode a config: %v", err)
	}
}

// A plugin folder this attn didn't write, another attn's or anyone's, is
// theirs: install leaves it, and uninstall too. One replaced since attn put
// it in stays as well.
func TestHooksLeaveAnothersPlugin(t *testing.T) {
	for name, body := range map[string]string{"someone's": "export default {}", "another attn's": ""} {
		o, _ := hookedHome(t, "")
		config := filepath.Join(openCodeAt(t, &o), "opencode")
		theirs := func() {
			if body == "" {
				if _, _, err := opencode.PutPlugin(config, "/opt/other/attn"); err != nil {
					t.Fatal(err)
				}
				return
			}
			writeFile(t, filepath.Join(opencode.PluginDir(config), "server.js"), body)
		}
		theirs()
		before := files(t, config)
		put, err := InstallHooks(t.Context(), o)
		if err != nil || put.Hooks != hostinstall.HooksAttn || put.OpenCode == nil || put.OpenCode.Changed || put.OpenCode.Hooks != hostinstall.HooksTheirs {
			t.Errorf("%s: install = %+v (%+v), %v", name, put, put.OpenCode, err)
		}
		if gone, err := UninstallHooks(t.Context(), o); err != nil || gone.OpenCode != nil || !maps.Equal(files(t, config), before) {
			t.Errorf("%s: uninstall = %+v, %v, leaving %v", name, gone.OpenCode, err, files(t, config))
		}
	}

	o, _ := hookedHome(t, "")
	config := filepath.Join(openCodeAt(t, &o), "opencode")
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	other, err := opencode.PluginFiles("/opt/other/attn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opencode.InstallPlugin(config, other); err != nil {
		t.Fatal(err)
	}
	if gone, err := UninstallHooks(t.Context(), o); err != nil || gone.OpenCode == nil || gone.OpenCode.Changed || !opencode.PluginRuns(config, "/opt/other/attn") {
		t.Errorf("another attn's since: uninstall = %+v, %v", gone.OpenCode, err)
	}
}

// The first start of an OpenCode agent on a host puts attn's plugin in, and
// Claude's hooks stay as they were; one that isn't attn's stops the start,
// saying how to go on.
func TestTheHooksOfAStart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a host's node runs on Linux")
	}
	o, path := hookedHome(t, "")
	config := filepath.Join(openCodeAt(t, &o), "opencode")
	was, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + filepath.Join(filepath.Dir(o.Home.Path), "bin"), "XDG_CONFIG_HOME=" + filepath.Dir(config)}
	put := StartHooks(o.Home)
	if err := put(t.Context(), opencode.ID, env); err != nil || !opencode.PluginRuns(config, o.Home.Bin()) {
		t.Fatalf("a first start: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != string(was) || readRecord(o.Home).Hooks != "" {
		t.Errorf("Claude's settings: %s, %v", b, err)
	}
	writeFile(t, filepath.Join(opencode.PluginDir(config), "mine.js"), "export default {}")
	if err := put(t.Context(), opencode.ID, env); err == nil || !strings.Contains(err.Error(), "which attn leaves alone: move it away") {
		t.Errorf("someone else's file there: %v", err)
	}
}

// thirdAt puts the third harness on the login shell's PATH of o, its home
// holding someone else's hook, and returns its hooks' file and what that says.
func thirdAt(t *testing.T, o *HooksOptions) (path, others string) {
	t.Helper()
	userHome := filepath.Dir(o.Home.Path)
	bin := filepath.Join(userHome, "bin")
	writeFile(t, filepath.Join(bin, adaptertest.Command), "")
	if err := os.Chmod(filepath.Join(bin, adaptertest.Command), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin, adaptertest.HomeEnv + "=" + filepath.Join(userHome, "third-home")}
	o.LoginEnv = func(context.Context) ([]string, error) { return env, nil }
	path, others = filepath.Join(userHome, "third-home", "hooks.json"), `{"hooks": {"TurnEnded": [{"hooks": [{"type": "command", "command": "say done"}]}]}}`
	writeFile(t, path, others)
	return path, others
}

// A harness beside Claude and OpenCode has attn's hooks put in the file it
// shares, and taken out exactly, by the same commands; its part of the record
// and the answer is under its id, and only where it was asked for: an attn that
// didn't ask may refuse a part it doesn't know, and its uninstall takes the
// hooks out all the same.
func TestHooksOfAThirdHarness(t *testing.T) {
	adaptertest.Add(t)
	o, _ := hookedHome(t, "")
	path, others := thirdAt(t, &o)
	asking := o
	asking.Harnesses = []string{"claude", "opencode", adaptertest.ID}
	off := hostinstall.Hooked{Path: path, Hooks: hostinstall.HooksOff}

	if stand, err := LookAtHooks(t.Context(), asking); err != nil || stand.Harnesses[adaptertest.ID] != off || stand.OpenCode != nil {
		t.Errorf("status = %+v, %v", stand, err)
	}
	if put, err := InstallHooks(t.Context(), o); err != nil || put.Harnesses != nil || readRecord(o.Home).Harnesses != nil {
		t.Errorf("not asked for: install = %+v, %v", put, err)
	}
	put, err := InstallHooks(t.Context(), asking)
	one := put.Harnesses[adaptertest.ID]
	if err != nil || put.Hooks != hostinstall.HooksAttn || !one.Changed || one.Path != path || one.Hooks != hostinstall.HooksAttn || !strings.HasPrefix(one.Backup, filepath.Join(o.Home.BackupsDir(), "hooks-")) {
		t.Fatalf("install = %+v, %v", put, err)
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), o.Home.Bin()+" hook third TurnEnded") || !strings.Contains(string(b), "say done") {
		t.Errorf("its hooks: %s, %v", b, err)
	}
	if rec := readRecord(o.Home); rec.Harnesses[adaptertest.ID] != (hostinstall.HooksRecord{Hooks: hostinstall.HooksAttn, In: path}) {
		t.Errorf("install.json %+v", rec)
	}
	for name, by := range map[string]HooksOptions{"an attn that asks for it": asking, "one that doesn't": o} {
		if _, err := InstallHooks(t.Context(), asking); err != nil {
			t.Fatal(err)
		}
		gone, err := UninstallHooks(t.Context(), by)
		if _, said := gone.Harnesses[adaptertest.ID]; err != nil || said != (len(by.Harnesses) > 0) {
			t.Errorf("%s: uninstall = %+v, %v", name, gone, err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != others {
			t.Errorf("%s: its hooks after: %s, %v; want %s", name, b, err, others)
		}
		if rec := readRecord(o.Home); rec.HooksOf(adaptertest.ID).Hooks != hostinstall.HooksOff {
			t.Errorf("%s: install.json %+v", name, rec)
		}
	}

	writeFile(t, path, `{"hooks": {"TurnEnded": [{"hooks": [{"type": "command", "command": "/opt/other/attn hook third TurnEnded"}]}]}}`)
	before := files(t, filepath.Dir(path))
	if put, err := InstallHooks(t.Context(), asking); err != nil || put.Harnesses[adaptertest.ID].Hooks != hostinstall.HooksTheirs || !maps.Equal(files(t, filepath.Dir(path)), before) {
		t.Errorf("another attn's there: install = %+v, %v", put, err)
	}

	writeFile(t, filepath.Join(filepath.Dir(o.Home.Path), "bin", adaptertest.Command), "old")
	if put, err := InstallHooks(t.Context(), asking); !errors.Is(err, adaptertest.ErrTooOld) || put.Hooks != hostinstall.HooksAttn {
		t.Errorf("too old: install = %+v, %v; want its reason, and Claude's done", put, err)
	}
	asking.Harnesses = []string{"claude", "fourth"}
	if _, err := InstallHooks(t.Context(), asking); !errors.Is(err, ErrHooksRefused) || !strings.Contains(err.Error(), `no harness "fourth"`) {
		t.Errorf("a harness this attn doesn't know: %v", err)
	}
}

// attn's plugin goes in a host's agy once agy has a home there, which attn never makes,
// not even as one starts, and comes out leaving that home as it was. An agy too old for it
// is refused.
func TestHooksOfAntigravity(t *testing.T) {
	o, _ := hookedHome(t, "")
	userHome := filepath.Dir(o.Home.Path)
	agyHome, agy := filepath.Join(userHome, ".gemini"), filepath.Join(userHome, "bin", "agy")
	says := func(version string) {
		t.Helper()
		writeFile(t, agy, "#!/bin/sh\necho "+version+"\n")
		if err := os.Chmod(agy, 0o700); err != nil {
			t.Fatal(err)
		}
		// macOS and a scanner look at a new program as it first runs, which on a
		// busy machine takes longer than an install waits for its version.
		if err := exec.CommandContext(t.Context(), agy).Run(); err != nil {
			t.Fatal(err)
		}
	}
	says("1.6.4")
	env := []string{"PATH=" + filepath.Dir(agy)}
	o.LoginEnv = func(context.Context) ([]string, error) { return env, nil }
	o.Harnesses = []string{model.HarnessAntigravity}
	starting := o
	starting.starting = true
	path := filepath.Join(agyHome, "config", "plugins", "attn")
	if put, err := InstallHooks(t.Context(), starting); err != nil || *put.Of(model.HarnessAntigravity) != (hostinstall.Hooked{Path: path, Hooks: hostinstall.HooksOff}) {
		t.Errorf("never run there: install = %+v, %v", put, err)
	}
	if _, err := os.Stat(agyHome); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("attn made agy's home: %v", err)
	}

	writeFile(t, filepath.Join(agyHome, "settings.json"), "{}")
	before := files(t, agyHome)
	says("1.6.2")
	if _, err := InstallHooks(t.Context(), o); err == nil || !strings.Contains(err.Error(), "attn's plugin needs agy 1.6.3 or later") || !maps.Equal(files(t, agyHome), before) {
		t.Errorf("too old: %v, left %q", err, files(t, agyHome))
	}
	says("1.6.4")
	if put, err := InstallHooks(t.Context(), o); err != nil || *put.Of(model.HarnessAntigravity) != (hostinstall.Hooked{Changed: true, Path: path, Hooks: hostinstall.HooksAttn}) {
		t.Errorf("install = %+v, %v", put, err)
	}
	if b, err := os.ReadFile(filepath.Join(path, "hooks.json")); err != nil || !strings.Contains(string(b), o.Home.Bin()+" hook antigravity Stop") {
		t.Errorf("its hooks: %s, %v", b, err)
	}
	if gone, err := UninstallHooks(t.Context(), o); err != nil || !gone.Of(model.HarnessAntigravity).Changed || !maps.Equal(files(t, agyHome), before) {
		t.Errorf("uninstall = %+v, %v, left %q", gone, err, files(t, agyHome))
	}
}

// An uninstall asked for a harness this attn doesn't know, which a newer one put
// hooks in, takes the others' out all the same: its answer leaves that one out,
// and the record still says where its hooks are. A status refuses it.
func TestUninstallPassesOverAnUnknownHarness(t *testing.T) {
	o, path := hookedHome(t, "")
	config := filepath.Join(openCodeAt(t, &o), "opencode")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	newer := hostinstall.HooksRecord{Hooks: hostinstall.HooksAttn, In: "/home/dev/.fourth/hooks.json"}
	rec := readRecord(o.Home)
	rec.SetHooks("fourth", newer)
	if err := writeRecord(o.Home, *rec); err != nil {
		t.Fatal(err)
	}
	o.Harnesses = rec.Recorded()
	if _, err := LookAtHooks(t.Context(), o); !errors.Is(err, ErrHooksRefused) {
		t.Errorf("status: %v", err)
	}
	gone, err := UninstallHooks(t.Context(), o)
	if err != nil || !gone.Changed || gone.OpenCode == nil || !gone.OpenCode.Changed || gone.Of("fourth") != nil {
		t.Errorf("uninstall = %+v, %v", gone, err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) || opencode.PluginRuns(config, o.Home.Bin()) {
		t.Errorf("Claude's settings after: %s, %v; the plugin runs: %v", after, err, opencode.PluginRuns(config, o.Home.Bin()))
	}
	if rec := readRecord(o.Home); rec.Hooks != hostinstall.HooksOff || rec.Plugin != hostinstall.HooksOff || rec.HooksOf("fourth") != newer {
		t.Errorf("install.json %+v", rec)
	}
}

// One harness's hooks failing leaves the other's done, and says so.
func TestHooksFailingApart(t *testing.T) {
	o, path := hookedHome(t, "")
	config := filepath.Join(openCodeAt(t, &o), "opencode")
	writeFile(t, path, "not json")
	if _, err := InstallHooks(t.Context(), o); err == nil || !opencode.PluginRuns(config, o.Home.Bin()) || readRecord(o.Home).Plugin != hostinstall.HooksAttn {
		t.Errorf("Claude's settings unreadable: %v, install.json %+v", err, readRecord(o.Home))
	}

	o, path = hookedHome(t, "")
	config = filepath.Join(openCodeAt(t, &o), "opencode")
	writeFile(t, config, "a file where its config is")
	if _, err := InstallHooks(t.Context(), o); err == nil || readRecord(o.Home).Hooks != hostinstall.HooksAttn || readRecord(o.Home).Plugin != "" {
		t.Errorf("OpenCode's config unwritable: %v, install.json %+v", err, readRecord(o.Home))
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), o.Home.Bin()) {
		t.Errorf("Claude's settings: %s, %v", b, err)
	}
}

// OpenCode's config moved since attn put its plugin in: install takes it out
// of the folder it was in.
func TestHooksFollowOpenCodesConfig(t *testing.T) {
	o, _ := hookedHome(t, "")
	was := filepath.Join(openCodeAt(t, &o), "opencode")
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	now := filepath.Join(filepath.Dir(o.Home.Path), "oc")
	env, err := o.LoginEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	o.LoginEnv = func(context.Context) ([]string, error) { return append(env, "OPENCODE_CONFIG_DIR="+now), nil }
	if put, err := InstallHooks(t.Context(), o); err != nil || put.OpenCode.Path != opencode.PluginDir(now) || readRecord(o.Home).PluginIn != now {
		t.Errorf("install = %+v, %v", put.OpenCode, err)
	}
	if _, err := os.Stat(was); !errors.Is(err, fs.ErrNotExist) || !opencode.PluginRuns(now, o.Home.Bin()) {
		t.Errorf("the folder it was in: %v", err)
	}
}

// An install of another build brings the plugin attn put in up to it, and
// leaves one another attn has replaced.
func TestRefreshPlugin(t *testing.T) {
	o, _ := hookedHome(t, "")
	config := filepath.Join(openCodeAt(t, &o), "opencode")
	if changed, err := refreshPlugin(o.Home, *readRecord(o.Home), opencode.Kind, o.now()); changed || err != nil {
		t.Errorf("none put in: %v, %v", changed, err)
	}
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if changed, err := refreshPlugin(o.Home, *readRecord(o.Home), opencode.Kind, o.now()); changed || err != nil {
		t.Errorf("this build's: %v, %v", changed, err)
	}
	tui := filepath.Join(opencode.PluginDir(config), "tui.js")
	b, err := os.ReadFile(tui)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, tui, string(b)+"// older\n")
	if changed, err := refreshPlugin(o.Home, *readRecord(o.Home), opencode.Kind, o.now()); !changed || err != nil {
		t.Errorf("an older build's: %v, %v", changed, err)
	}
	if now, err := os.ReadFile(tui); err != nil || string(now) != string(b) {
		t.Errorf("an older build's, after: %v", err)
	}
	other, err := opencode.PluginFiles("/opt/other/attn")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := opencode.InstallPlugin(config, other); err != nil {
		t.Fatal(err)
	}
	if changed, err := refreshPlugin(o.Home, *readRecord(o.Home), opencode.Kind, o.now()); changed || err != nil || !opencode.PluginRuns(config, "/opt/other/attn") {
		t.Errorf("another attn's: %v, %v", changed, err)
	}
}

// codexAt puts Codex on the login shell's PATH of o, which names home as
// Codex's, "" for none, and returns its hooks' file.
func codexAt(t *testing.T, o *HooksOptions, home string) string {
	t.Helper()
	userHome := filepath.Dir(o.Home.Path)
	bin := filepath.Join(userHome, "bin")
	writeFile(t, filepath.Join(bin, "codex"), "")
	if err := os.Chmod(filepath.Join(bin, "codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + bin}
	if home != "" {
		env = append(env, "CODEX_HOME="+home)
	}
	o.LoginEnv, o.Harnesses = func(context.Context) ([]string, error) { return env, nil }, []string{codex.ID}
	return codex.HooksFile(cmp.Or(home, filepath.Join(userHome, ".codex")))
}

// A Codex that never ran has no home for attn's hooks: attn host add makes none,
// and records them off; an agent's start, which would make it, does, where it is
// Codex's default. They come out exactly.
func TestHooksOfACodexThatNeverRan(t *testing.T) {
	o, _ := hookedHome(t, "")
	path := codexAt(t, &o, "")
	off := hostinstall.Hooked{Path: path, Hooks: hostinstall.HooksOff}
	if put, err := InstallHooks(t.Context(), o); err != nil || put.Harnesses[codex.ID] != off {
		t.Errorf("added: %+v, %v", put, err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Codex's home was made: %v", err)
	}
	o.starting = true
	if put, err := InstallHooks(t.Context(), o); err != nil || put.Harnesses[codex.ID] != (hostinstall.Hooked{Changed: true, Path: path, Hooks: hostinstall.HooksAttn}) {
		t.Errorf("as an agent starts: %+v, %v", put, err)
	}
	if events, err := codex.InstalledHooks(filepath.Dir(path)); err != nil || len(events) != len(codex.Hooks("")) {
		t.Errorf("in it: %v, %v", events, err)
	}
	if took, err := UninstallHooks(t.Context(), o); err != nil || took.Harnesses[codex.ID].Hooks != hostinstall.HooksOff || !took.Harnesses[codex.ID].Changed {
		t.Errorf("taken out: %+v, %v", took, err)
	}
	if events, err := codex.InstalledHooks(filepath.Dir(path)); err != nil || len(events) != 0 {
		t.Errorf("left in it: %v, %v", events, err)
	}

	gone := filepath.Join(t.TempDir(), "gone")
	path = codexAt(t, &o, gone)
	if put, err := InstallHooks(t.Context(), o); err != nil || put.Harnesses[codex.ID] != (hostinstall.Hooked{Path: path, Hooks: hostinstall.HooksOff}) {
		t.Errorf("a home that is named and isn't there: %+v, %v", put, err)
	}
	if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it was made: %v", err)
	}
}

// A Codex home that moved leaves none of attn's hooks in the old one, which no
// uninstall would look in any more.
func TestHooksFollowCodexsHome(t *testing.T) {
	o, _ := hookedHome(t, "")
	was, now := t.TempDir(), t.TempDir()
	const mine = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/usr/bin/true"}]}]}}`
	writeFile(t, codexAt(t, &o, was), mine)
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	path := codexAt(t, &o, now)
	if put, err := InstallHooks(t.Context(), o); err != nil || put.Harnesses[codex.ID].Path != path || readRecord(o.Home).HooksOf(codex.ID).In != path {
		t.Errorf("moved: %+v, %v", put, err)
	}
	if b, err := os.ReadFile(codex.HooksFile(was)); err != nil || string(b) != mine {
		t.Errorf("left in the old one: %s, %v", b, err)
	}
}
