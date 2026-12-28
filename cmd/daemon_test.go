package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/loginitem"
	"github.com/samsar/attn/internal/model"
)

func TestDaemonInstall(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd is macOS's: TestDaemonInstallWithoutSystemd")
	}
	dir := t.TempDir()
	t.Setenv("ATTN_HOME", filepath.Join(dir, "h"))
	t.Setenv("ATTN_CLAUDE_BIN", "/opt/test/claude")
	t.Setenv("CLAUDE_CONFIG_DIR", "/Users/test/.claude-work")
	for _, name := range []string{"CODEX_HOME", "OPENCODE_DB", "OPENCODE_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, "")
	}
	c := &testCLI{t: t}
	if code := c.run("daemon", "install"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(dir, "h")
	want := loginitem.Spec{Program: exe, Home: h, Log: filepath.Join(h, "logs", "daemon.log"), Dirs: []string{"/opt/test", filepath.Join(userHome, ".local/bin"), filepath.Join(userHome, ".opencode/bin")},
		Env: []loginitem.Var{{Name: "ATTN_CLAUDE_BIN", Value: "/opt/test/claude"}, {Name: "CLAUDE_CONFIG_DIR", Value: "/Users/test/.claude-work"}}}
	if c.installed == nil || !reflect.DeepEqual(*c.installed, want) {
		t.Errorf("installed %+v, want %+v", c.installed, want)
	}
	if out := c.stdout.String(); !strings.Contains(out, "installed the launchd agent com.github.samsar.attn.daemon") || !strings.Contains(out, "(pid 4242)") {
		t.Errorf("stdout %q", out)
	}

	// Without ATTN_CLAUDE_BIN, the claude on this shell's PATH.
	t.Setenv("ATTN_CLAUDE_BIN", "")
	c.onPath = map[string]string{"claude": "/n/bin/claude", "codex": "/m/bin/codex"}
	if code := c.run("daemon", "install"); code != 0 || !slices.Equal(c.installed.Dirs[:2], []string{"/n/bin", "/m/bin"}) ||
		c.installed.Env[0] != (loginitem.Var{Name: "ATTN_CLAUDE_BIN", Value: "/n/bin/claude"}) {
		t.Errorf("exit %d, installed %+v; want the folder of each harness on the PATH", code, c.installed)
	}
	// Without claude, the others all the same.
	delete(c.onPath, "claude")
	if code := c.run("daemon", "install"); code != 0 || c.installed.Dirs[0] != "/m/bin" || slices.ContainsFunc(c.installed.Env, func(v loginitem.Var) bool { return v.Name == "ATTN_CLAUDE_BIN" }) {
		t.Errorf("without claude: exit %d, installed %+v, %q", code, c.installed, c.stderr.String())
	}
}

// Where no systemd answers, attn daemon install says so, and that any attn
// command starts the daemon.
func TestDaemonInstallWithoutSystemd(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS has launchd: TestDaemonInstall")
	}
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t, installErr: fmt.Errorf("%w: no manager", loginitem.ErrNoSession)}
	if code := c.run("daemon", "install"); code != exitFailure || c.installed != nil || !strings.Contains(c.stderr.String(), "any attn command starts the daemon") {
		t.Errorf("exit %d, installed %+v, %q", code, c.installed, c.stderr.String())
	}
}

func TestDaemonUninstall(t *testing.T) {
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t, removed: true}
	if code := c.run("daemon", "uninstall"); code != 0 || !strings.Contains(c.stdout.String(), "it no longer starts at login") {
		t.Errorf("exit %d, %q", code, c.stdout.String())
	}
	c.removed = false
	if code := c.run("daemon", "uninstall"); code != 0 || c.stdout.String() != "attn daemon: it wasn't set to start at login\n" {
		t.Errorf("exit %d, %q", code, c.stdout.String())
	}
}

func TestDaemonStop(t *testing.T) {
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t, stopped: 4242}
	if code := c.run("daemon", "stop"); code != 0 || c.stdout.String() != "attn daemon: stopped (pid 4242)\n" {
		t.Errorf("exit %d, %q", code, c.stdout.String())
	}
	c.stopped = 0
	if code := c.run("daemon", "stop"); code != 0 || c.stdout.String() != "attn daemon: not running\n" {
		t.Errorf("with none running: exit %d, %q", code, c.stdout.String())
	}
}

// Restart says what it stopped and started and, when launchd runs another
// attn, how to make it run this one.
func TestDaemonRestart(t *testing.T) {
	t.Setenv("ATTN_HOME", t.TempDir())
	running := model.Health{PID: 5151, Version: "v5"}
	tests := []struct {
		name string
		r    daemon.Restarted
		want string
	}{
		{"none running", daemon.Restarted{Daemon: running, This: true}, "attn daemon: started (pid 5151)\n"},
		{"running", daemon.Restarted{Stopped: 4242, Daemon: running, This: true}, "attn daemon: restarted (pid 5151; it was pid 4242)\n"},
		{"under launchd", daemon.Restarted{Stopped: 4242, Daemon: running, By: "launchd", This: true},
			"attn daemon: launchd restarted it (pid 5151; it was pid 4242)\n"},
		{"under launchd, as another attn", daemon.Restarted{Stopped: 4242, Daemon: running, By: "launchd"},
			"attn daemon: launchd restarted it (pid 5151; it was pid 4242), as another attn (v5); attn daemon install has launchd run this one\n"},
		{"under launchd, after attn daemon stop", daemon.Restarted{Daemon: running, By: "launchd", This: true},
			"attn daemon: launchd started it (pid 5151)\n"},
	}
	for _, tt := range tests {
		c := &testCLI{t: t, restarted: tt.r}
		if code := c.run("daemon", "restart"); code != 0 || c.stdout.String() != tt.want {
			t.Errorf("%s: exit %d, %q; want %q", tt.name, code, c.stdout.String(), tt.want)
		}
	}
}
