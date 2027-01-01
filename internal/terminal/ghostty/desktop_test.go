//go:build desktop

package ghostty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/locate"
)

// realGhostty is the adapter as the board makes it, over the desktop
// test/desktop/run.sh starts.
func realGhostty(t *testing.T) Linux {
	t.Helper()
	path, err := exec.LookPath("ghostty")
	if err != nil {
		t.Fatal(err)
	}
	return NewLinux(LinuxConfig{
		Bus: SessionBus{}, Run: terminal.RunCLI(path), Env: []string{"DBUS_SESSION_BUS_ADDRESS=" + os.Getenv("DBUS_SESSION_BUS_ADDRESS")},
		Surface: func(pid int, tty string) (string, error) { return locate.ChildVar(pid, tty, SurfaceVar) },
	})
}

// standIn is a program in a folder with a space in its name that stands in for
// attn: it titles its terminal with its last argument, writes its tty to a file
// of that name in dir, and runs until that file is gone.
func standIn(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "My Tools", "attn")
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nfor id; do :; done\nprintf '\\033]2;%s\\007' \"$id\"\ntty >'" + dir + "/'\"$id.new\"\nmv '" + dir + "/'\"$id.new\" '" + dir + "/'\"$id\"\n" +
		"while [ -e '" + dir + "/'\"$id\" ]; do sleep 0.1; done\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within 8s; windows %q", what, windows(t))
		}
	}
}

// windows are the titles of the desktop's windows, each its tab in front.
func windows(t *testing.T) []string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sh", "-c", `swaymsg -t get_tree | jq -c '[..|objects|select(.pid? and .type=="con")|.name]'`).Output()
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	if err := json.Unmarshal(out, &titles); err != nil {
		t.Fatal(err)
	}
	return titles
}

func start(t *testing.T, args ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "ghostty", args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
}

// With a real Ghostty: a tab opens in the board's window, attn's path holding a
// space; each terminal comes to the front of its window by its tty, one attn
// didn't open too; and a tab closes as what it runs ends. A Ghostty started
// with -e isn't on the bus, so attn opens nothing beside it.
func TestDesktopTabs(t *testing.T) {
	dir := t.TempDir()
	attn := standIn(t, dir)
	const agent, board, alone = "a-0123456789ab", "board", "alone"
	config := filepath.Join(os.Getenv("HOME"), ".config", "ghostty")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "config"), fmt.Appendf(nil, "initial-command = direct:%s %s\n", wrapper(t, dir, attn), board), 0o600); err != nil {
		t.Fatal(err)
	}
	start(t, "--gtk-single-instance=true")
	ttyOf := func(name string) string {
		var tty string
		eventually(t, name+" running", func() bool {
			b, err := os.ReadFile(filepath.Join(dir, name))
			tty = strings.TrimSpace(string(b))
			return err == nil
		})
		return tty
	}
	g, boardTTY := realGhostty(t), ttyOf(board)
	eventually(t, "Ghostty on the bus", func() bool { return g.Drives(t.Context(), boardTTY) })

	began := time.Now()
	if _, err := g.OpenTab(t.Context(), terminal.Ref{TTY: boardTTY}, terminal.Command{Attn: attn, Verb: terminal.Attach, ID: agent}); err != nil {
		t.Fatal(err)
	}
	t.Logf("OpenTab took %v", time.Since(began))
	agentTTY := ttyOf(agent)
	inFront := func(title string) func() bool {
		return func() bool { w := windows(t); return len(w) == 1 && w[0] == title }
	}
	eventually(t, "the tab in front, in the board's window", inFront(agent))
	for _, to := range []struct{ tty, title string }{{boardTTY, board}, {agentTTY, agent}, {boardTTY, board}} {
		began := time.Now()
		if _, err := g.Focus(t.Context(), terminal.Ref{TTY: to.tty}); err != nil {
			t.Fatal(err)
		}
		t.Logf("Focus took %v", time.Since(began))
		eventually(t, to.title+" in front", inFront(to.title))
	}

	if err := os.Remove(filepath.Join(dir, agent)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the tab closed", func() bool { return !g.Drives(t.Context(), agentTTY) })
	if _, err := g.Focus(t.Context(), terminal.Ref{TTY: agentTTY}); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("the closed tab: %v", err)
	}

	start(t, "-e", attn, alone)
	if tty := ttyOf(alone); g.Drives(t.Context(), tty) {
		t.Error("drives a Ghostty that isn't on the bus")
	}
}

// wrapper is a path with no space that runs attn, for Ghostty's config, which
// splits a command at spaces.
func wrapper(t *testing.T, dir, attn string) string {
	t.Helper()
	path := filepath.Join(dir, "start")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec '"+attn+"' \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}
