package cmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/launchd"
	"github.com/samsar/attn/internal/model"
)

func TestDaemonInstall(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd is macOS's: TestDaemonInstallElsewhere")
	}
	dir := t.TempDir()
	t.Setenv("ATTN_HOME", filepath.Join(dir, "h"))
	t.Setenv("ATTN_CLAUDE_BIN", "/opt/test/claude")
	t.Setenv("CLAUDE_CONFIG_DIR", "/Users/test/.claude-work")
	c := &testCLI{t: t}
	if code := c.run("daemon", "install"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(dir, "h")
	want := launchdSpec(exe, h, "/opt/test/claude", "/Users/test/.claude-work")
	if c.installed == nil || *c.installed != want {
		t.Errorf("installed %+v, want %+v", c.installed, want)
	}
	if out := c.stdout.String(); !strings.Contains(out, "installed the launchd agent com.github.samsar.attn.daemon") || !strings.Contains(out, "(pid 4242)") {
		t.Errorf("stdout %q", out)
	}

	// Without ATTN_CLAUDE_BIN, the claude on this shell's PATH.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATTN_CLAUDE_BIN", "")
	t.Setenv("PATH", bin)
	if code := c.run("daemon", "install"); code != 0 || c.installed.ClaudeBin != filepath.Join(bin, "claude") {
		t.Errorf("exit %d, claude %q", code, c.installed.ClaudeBin)
	}
	// With neither, the daemon couldn't poll anything.
	t.Setenv("PATH", t.TempDir())
	if code := c.run("daemon", "install"); code != exitFailure || !strings.Contains(c.stderr.String(), "set ATTN_CLAUDE_BIN") {
		t.Errorf("without claude: exit %d, %q", code, c.stderr.String())
	}
}

// Off macOS there is no launchd: attn daemon install says so, and that any
// attn command starts the daemon there.
func TestDaemonInstallElsewhere(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("macOS has launchd: TestDaemonInstall")
	}
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t}
	if code := c.run("daemon", "install"); code != exitFailure || c.installed != nil || !strings.Contains(c.stderr.String(), "any attn command starts the daemon") {
		t.Errorf("exit %d, installed %+v, %q", code, c.installed, c.stderr.String())
	}
}

func TestDaemonUninstall(t *testing.T) {
	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t, removed: true}
	if code := c.run("daemon", "uninstall"); code != 0 || !strings.Contains(c.stdout.String(), "removed the launchd agent") {
		t.Errorf("exit %d, %q", code, c.stdout.String())
	}
	c.removed = false
	if code := c.run("daemon", "uninstall"); code != 0 || c.stdout.String() != "attn daemon: no launchd agent was installed\n" {
		t.Errorf("exit %d, %q", code, c.stdout.String())
	}
}

func launchdSpec(program, home, claude, configDir string) launchd.Spec {
	return launchd.Spec{Program: program, Home: home, Log: filepath.Join(home, "logs", "daemon.log"), ClaudeBin: claude, ClaudeConfigDir: configDir}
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
		{"under launchd", daemon.Restarted{Stopped: 4242, Daemon: running, Launchd: true, This: true},
			"attn daemon: launchd restarted it (pid 5151; it was pid 4242)\n"},
		{"under launchd, as another attn", daemon.Restarted{Stopped: 4242, Daemon: running, Launchd: true},
			"attn daemon: launchd restarted it (pid 5151; it was pid 4242), as another attn (v5); attn daemon install has launchd run this one\n"},
		{"under launchd, after attn daemon stop", daemon.Restarted{Daemon: running, Launchd: true, This: true},
			"attn daemon: launchd started it (pid 5151)\n"},
	}
	for _, tt := range tests {
		c := &testCLI{t: t, restarted: tt.r}
		if code := c.run("daemon", "restart"); code != 0 || c.stdout.String() != tt.want {
			t.Errorf("%s: exit %d, %q; want %q", tt.name, code, c.stdout.String(), tt.want)
		}
	}
}
