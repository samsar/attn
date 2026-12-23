package daemon

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/adapter/opencode"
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
		report, err := settings.Inspect(after, claude.IsHookCommand)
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

	claude := o
	claude.Harnesses = []string{"claude"}
	if gone, err := UninstallHooks(t.Context(), claude); err != nil || !gone.Changed || gone.OpenCode != nil || readRecord(o.Home).Plugin != hostinstall.HooksAttn {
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
	settings, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + filepath.Join(filepath.Dir(o.Home.Path), "bin"), "XDG_CONFIG_HOME=" + filepath.Dir(config)}
	put := StartHooks(o.Home)
	if err := put(t.Context(), opencode.ID, env); err != nil || !opencode.PluginRuns(config, o.Home.Bin()) {
		t.Fatalf("a first start: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != string(settings) || readRecord(o.Home).Hooks != "" {
		t.Errorf("Claude's settings: %s, %v", b, err)
	}
	writeFile(t, filepath.Join(opencode.PluginDir(config), "mine.js"), "export default {}")
	if err := put(t.Context(), opencode.ID, env); err == nil || !strings.Contains(err.Error(), "which attn leaves alone: move it away") {
		t.Errorf("someone else's file there: %v", err)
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
	if changed, err := refreshPlugin(o.Home, readRecord(o.Home)); changed || err != nil {
		t.Errorf("none put in: %v, %v", changed, err)
	}
	if _, err := InstallHooks(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if changed, err := refreshPlugin(o.Home, readRecord(o.Home)); changed || err != nil {
		t.Errorf("this build's: %v, %v", changed, err)
	}
	tui := filepath.Join(opencode.PluginDir(config), "tui.js")
	b, err := os.ReadFile(tui)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, tui, string(b)+"// older\n")
	if changed, err := refreshPlugin(o.Home, readRecord(o.Home)); !changed || err != nil {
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
	if changed, err := refreshPlugin(o.Home, readRecord(o.Home)); changed || err != nil || !opencode.PluginRuns(config, "/opt/other/attn") {
		t.Errorf("another attn's: %v, %v", changed, err)
	}
}
