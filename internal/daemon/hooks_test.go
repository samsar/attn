package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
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
