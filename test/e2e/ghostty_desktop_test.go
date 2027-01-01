//go:build e2e && desktop

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// TestDesktopBoardInGhostty runs the board in a real Ghostty, on the desktop
// test/desktop/run.sh starts, with real key presses: o opens the agent in a tab
// of the board's window; back on the board, Enter goes to that tab and so does
// o, opening nothing more; and ctrl+\ in the tab closes it, the agent running
// on. Then b opens the agent in a window beside the board's, b on another agent
// switches that window to it, and s opens a shell in a window of its own.
func TestDesktopBoardInGhostty(t *testing.T) {
	e := enterAnywhere(t)
	out, code := attn(t, e.bin, e.env, "new", e.work)
	id, run := startedAgent(t, out, code)

	config := t.TempDir()
	if err := os.Mkdir(filepath.Join(config, "ghostty"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := "initial-command = direct:" + e.bin + "\nkeybind = ctrl+shift+f1=goto_tab:1\n"
	if err := os.WriteFile(filepath.Join(config, "ghostty", "config"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, quit := context.WithCancel(context.Background())
	ghostty := exec.CommandContext(ctx, "ghostty", "--gtk-single-instance=true")
	ghostty.Env = append(e.env, "XDG_CONFIG_HOME="+config)
	if err := ghostty.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		quit()
		// Mesa 26.3 crashes it now and then on old Intel graphics, which would
		// read as a tab that never came.
		var ended *exec.ExitError
		if errors.As(ghostty.Wait(), &ended) {
			if by, ok := ended.Sys().(syscall.WaitStatus); ok && by.Signaled() && by.Signal() != syscall.SIGKILL {
				t.Logf("Ghostty itself crashed: %v", ended)
			}
		}
	})

	// Each wtype is a keyboard of its own, which Ghostty needs a moment to take up.
	press := func(args ...string) {
		t.Helper()
		args = append(append([]string{"-s", "600"}, args...), "-s", "100")
		if out, err := exec.CommandContext(t.Context(), "wtype", args...).CombinedOutput(); err != nil {
			t.Fatalf("wtype: %v: %s", err, out)
		}
	}
	type window struct {
		Name    string
		Focused bool
		Rect    struct{ X, Width int }
	}
	windows := func() []window {
		out, err := exec.CommandContext(t.Context(), "sh", "-c", `swaymsg -t get_tree | jq -c '[..|objects|select(.pid? and .type=="con")|{name,focused,rect}]'`).Output()
		var all []window
		if err != nil || json.Unmarshal(out, &all) != nil {
			t.Fatalf("the desktop's windows: %s, %v", out, err)
		}
		return all
	}
	// front is the title of the window with the keyboard, its tab in front's.
	front := func() string {
		for _, w := range windows() {
			if w.Focused {
				return w.Name
			}
		}
		return ""
	}
	onBoard := func() bool { return strings.HasPrefix(front(), "attn · ") }
	onAgent := func() bool { return front() != "" && !strings.HasPrefix(front(), "attn") }

	waitUntil(t, "the board, saying the agent needs you", onBoard)
	press("o")
	tab := shownIn(t, e.srv, run, 1)[0]
	waitUntil(t, "the agent's tab in front", onAgent)
	if p, err := platform.ProcInfo(tab.PID); err != nil || p.TTY != tab.TTY || p.PPID != ghostty.Process.Pid {
		t.Errorf("the tab's process: %+v, %v; want Ghostty's own child, on %s", p, err, tab.TTY)
	}
	for _, key := range [][]string{{"-k", "Return"}, {"o"}} {
		press("-M", "ctrl", "-M", "shift", "-k", "F1")
		waitUntil(t, "the board's tab in front", onBoard)
		press(key...)
		waitUntil(t, fmt.Sprintf("%q to go to the agent's tab", key), onAgent)
		if now := shownIn(t, e.srv, run, 1)[0]; now.PID != tab.PID {
			t.Errorf("%q: shown by %+v, want the same tab, %+v", key, now, tab)
		}
	}

	press("-M", "ctrl", "-k", "backslash")
	shownIn(t, e.srv, run, 0)
	waitUntil(t, "the tab closed, the board in front", onBoard)
	if all := windows(); len(all) != 1 {
		t.Errorf("windows %+v, want the board's alone", all)
	}

	toBoard := func() {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "swaymsg", `[title="^attn · "] focus`).CombinedOutput(); err != nil {
			t.Fatalf("swaymsg: %v: %s", err, out)
		}
		waitUntil(t, "the board in front", onBoard)
	}
	press("b")
	beside := shownIn(t, e.srv, run, 1)[0]
	waitUntil(t, "the agent's window in front", onAgent)
	if beside.Place() != model.PlaceSplit {
		t.Errorf("shown by %+v, want it beside the board", beside)
	}
	if all := windows(); len(all) != 2 || all[0].Rect.X == all[1].Rect.X || all[0].Rect.Width > 1000 {
		t.Errorf("windows %+v, want two side by side", all)
	}
	out, code = attn(t, e.bin, e.env, "new", e.work)
	_, second := startedAgent(t, out, code)
	toBoard()
	press("k") // the newer turn is first
	press("b")
	if now := shownIn(t, e.srv, second, 1)[0]; now.PID != beside.PID || now.TTY != beside.TTY {
		t.Errorf("b on another agent: shown by %+v, want the same window, %+v", now, beside)
	}
	shownIn(t, e.srv, run, 0)
	if all := windows(); len(all) != 2 {
		t.Errorf("windows %+v, want the two there were", all)
	}
	toBoard()
	press("s")
	waitUntil(t, "a shell's window too", func() bool { return len(windows()) == 3 && !onBoard() })
	if now := shownIn(t, e.srv, second, 1)[0]; now.PID != beside.PID {
		t.Errorf("s: the agent shown by %+v, want its window left alone, %+v", now, beside)
	}
	if a := hostedAgent(t, e.bin, e.env, id); a.RunID != run {
		t.Errorf("the agent, its tab closed: run %q, want %s", a.RunID, run)
	}
}
