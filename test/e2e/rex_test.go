//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/runtime/tmux"
)

// Rex as the board and attn attach find it; the ids are made up.
const (
	// fakeRexName is Rex's server, as attn finds it above a pane's shell.
	fakeRexName = "rex"
	// rexCallsName is where the fake rex CLI appends each call, in $TMPDIR.
	rexCallsName = "rex.calls"
	// fakeRexSession is the board's Rex session and fakeRexBoard its pane;
	// fakeRexTab and fakeRexSplit are the panes o and b open; fakeRexWindow is
	// the window (a tab) o opens; fakeRexApp is Rex's app as a client of its
	// server.
	fakeRexSession = "session:01a19caf-0000-7000-8000-0000000000e1"
	fakeRexBoard   = "block:01a19caf-0000-7000-8000-0000000000e2"
	fakeRexTab     = "block:01a19caf-0000-7000-8000-0000000000e3"
	fakeRexSplit   = "block:01a19caf-0000-7000-8000-0000000000e4"
	fakeRexWindow  = "window:01a19caf-0000-7000-8000-0000000000e5"
	// fakeRexBoardWindow is the board's tab.
	fakeRexBoardWindow = "window:01a19caf-0000-7000-8000-0000000000e7"
	fakeRexApp         = "client:01a19291-0000-7000-8000-0000000000e8"
)

// fakeRex is Rex's CLI as the board and attn attach run it from
// REX_BIN_DIR: a shell script that records each call (args one per line,
// ended by a unit separator) and answers each call attn makes as Rex does
// (internal/terminal/rex/testdata, recorded): window new, split, block
// inspect, api call, client ls and -C … session.select. Anything else
// fails, as does a call that would start a server.
const fakeRex = `#!/bin/sh
dir=${TMPDIR:?}
call=$(for arg in "$@"; do printf '%s\037' "$arg"; done)
printf '%s\n' "$call" >> "$dir/` + rexCallsName + `"
case "$1 $2" in
'--autostart=false window') printf '{"window_id": "` + fakeRexWindow + `", "block_ids": ["` + fakeRexTab + `"], "revision": 2}' ;;
'--autostart=false split') printf '{"anchor_id": "` + fakeRexBoard + `", "block_ids": ["` + fakeRexSplit + `"], "split_ids": ["split:01a19caf-0000-7000-8000-0000000000e6"], "revision": 4}' ;;
'--autostart=false block')
	window=` + fakeRexWindow + `
	[ "$6" = ` + fakeRexBoard + ` ] && window=` + fakeRexBoardWindow + `
	printf '{"session_id": "` + fakeRexSession + `", "block": {"block_id": "%s", "label": "shell", "creator_name": "com.superlogical.terminal", "placement": "placed", "window_id": "%s"}}' "$6" "$window" ;;
'--autostart=false client') printf '{"clients": [{"client_id": "` + fakeRexApp + `", "info": {"kind": "app", "platform": "macos", "name": "Rex Beta"}, "principal": {"kind": "peer", "transport": "unix"}, "connection_state": "connected"}]}' ;;
'--autostart=false -C') [ "$3 $4 $5" = "` + fakeRexApp + ` do session.select" ] || { echo 'Error: the fake rex takes no such action' >&2; exit 1; }; printf '{}' ;;
'--autostart=false api') printf '{"revision": 4}' ;;
*) echo 'Error: the fake rex takes no such call' >&2; exit 1 ;;
esac
`

// TestEnterInRex runs the board in a pane attn takes for Rex's (a process
// named rex above it, Rex's session and pane in its environment), with a
// fake rex CLI in a folder with a space, as Rex's own has. Enter shows a
// hosted agent in the board's own pane, asking Rex nothing. o opens a tab
// of the board's session running attn attach with no shell
// (--shell=none) and has Rex's app show it; the tab notes its pane and
// window. Enter then focuses that pane and shows its tab; b opens a split
// right of the board's pane. Every call says --autostart=false, and none
// holds the agent's title or folder.
func TestEnterInRex(t *testing.T) {
	e := enterSetup(t)
	rexApp := e.app(t, fakeRexName)
	binDir := filepath.Join(e.fakes, "Rex Server", "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "rex"), []byte(fakeRex), 0o700); err != nil {
		t.Fatal(err)
	}
	inRex := func(block string) []string {
		return append(slices.Clone(e.env), "REX_SESSION="+fakeRexSession, "REX_BLOCK="+block, "REX_BIN_DIR="+binDir)
	}
	out, code := attn(t, e.bin, e.env, "new", e.work)
	id, run := startedAgent(t, out, code)
	b := runIn(t, exec.Command(rexApp, e.bin), inRex(fakeRexBoard))
	boardTTY := ttyOf(t, b.cmd.Process.Pid)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	b.waitFor(t, "the board", shows("⏎  open here   o  open in a tab ↗   b  open beside ↗"))

	// Enter: the agent in the board's own pane, noted by its tty alone, Rex
	// asked nothing.
	b.send(t, "\r")
	b.waitFor(t, "the agent in the board's pane", func(s string) bool {
		return strings.Contains(s, hostedMark) && strings.Contains(s, tmux.DetachKey+" back to the board")
	})
	if v := shownIn(t, e.srv, run, 1)[0]; v.TTY != boardTTY || v.Beside != boardTTY || v.ID != "" || v.Tab != "" {
		t.Errorf("the board's pane, as attn attach --board noted it: %+v, want its tty alone", v)
	}
	if calls := readRexCalls(t, e.fakes); len(calls) != 0 {
		t.Errorf("Enter, showing the agent in the board's pane, asked Rex %q", calls)
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", shows("⏎  open here   o  open in a tab ↗"))
	shownIn(t, e.srv, run, 0)

	// o: a tab of the board's session running attn attach with the home,
	// which Rex's app is asked to show.
	argv := []string{"/usr/bin/env", "ATTN_HOME=" + e.home.Path, e.bin, "attach", id}
	calls := pressForRex(t, b, "o", e.fakes, 3)
	if want := append([]string{"--autostart=false", "window", "new", "-s", fakeRexSession, "--json", "--shell=none", "--"}, argv...); !slices.Equal(calls[0], want) {
		t.Fatalf("o: rex %q, want %q", calls[0], want)
	}
	if want := showTab(fakeRexWindow); !slices.Equal(calls[2], want) {
		t.Errorf("o: rex %q, want %q", calls[2], want)
	}

	// The tab's command opens the agent and notes its pane and window, as Rex
	// reports them.
	tab := runIn(t, exec.Command(rexApp, argv...), inRex(fakeRexTab))
	tab.waitFor(t, "the agent's screen in the tab", shows(hostedMark))
	if v := shownIn(t, e.srv, run, 1)[0]; v.ID != fakeRexSession+"/"+fakeRexTab || v.Tab != fakeRexWindow || v.Beside != "" {
		t.Errorf("the tab, as attn attach noted it: %+v, want pane %s/%s of %s", v, fakeRexSession, fakeRexTab, fakeRexWindow)
	}
	calls = readRexCalls(t, e.fakes)
	if want := []string{"--autostart=false", "block", "inspect", "-s", fakeRexSession, fakeRexTab, "--json"}; len(calls) != 4 || !slices.Equal(calls[3], want) {
		t.Fatalf("attn attach in the tab: rex %q, want %q after o's", calls, want)
	}
	b.waitFor(t, "the status bar saying Enter goes to it", shows("⏎  go to it ↗   b  open beside ↗"))

	// Enter focuses the tab by the noted pane, in the board's session, and
	// has Rex's app show that tab.
	calls = pressForRex(t, b, "\r", e.fakes, 9)
	focused := calls[4]
	var target map[string]string
	if len(focused) != 5 || !slices.Equal(focused[:4], []string{"--autostart=false", "api", "call", "session.focus_block"}) ||
		json.Unmarshal([]byte(focused[4]), &target) != nil || target["session_id"] != fakeRexSession || target["block_id"] != fakeRexTab || len(target) != 2 {
		t.Errorf("Enter: rex %q, want session.focus_block on %s/%s", focused, fakeRexSession, fakeRexTab)
	}
	if want := showTab(fakeRexWindow); !slices.Equal(calls[8], want) {
		t.Errorf("Enter: rex %q, want %q", calls[8], want)
	}

	// b: the split to the right of the board's own pane.
	calls = pressForRex(t, b, "b", e.fakes, 10)
	split := append([]string{"--autostart=false", "split", "-s", fakeRexSession, "-b", fakeRexBoard, "--split=right", "--json", "--shell=none", "--",
		"/usr/bin/env", "ATTN_HOME=" + e.home.Path, e.bin, "attach", "--beside", boardTTY}, id)
	if !slices.Equal(calls[9], split) {
		t.Errorf("b: rex %q, want %q", calls[9], split)
	}

	for _, c := range readRexCalls(t, e.fakes) {
		text := strings.Join(c, " ")
		if c[0] != "--autostart=false" || (slices.Contains(c, "-C") && !slices.Contains(c, "session.select")) || strings.Contains(text, "e2e hosted session") || strings.Contains(text, e.work) {
			t.Errorf("rex %q: a call that could start a server, asks Rex's app for more than a tab, or holds the agent's title or folder", c)
		}
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Errorf("detaching the tab: %v", err)
	}
	stopDaemon(t, e.bin, e.env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work, fakeRexTab})
}

// readRexCalls is every call of the fake rex in dir so far, each its
// arguments.
func readRexCalls(t *testing.T, dir string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rexCallsName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	for line := range strings.Lines(string(b)) {
		calls = append(calls, strings.Split(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\x1f"), "\x1f"))
	}
	return calls
}

// showTab is the call that has Rex's app show window, a tab of the board's
// session.
func showTab(window string) []string {
	return []string{"--autostart=false", "-C", fakeRexApp, "do", "session.select", "--args", `{"session_id":"` + fakeRexSession + `","window_id":"` + window + `"}`}
}

// pressForRex is pressFor for the fake rex CLI.
func pressForRex(t *testing.T, b *attached, key, dir string, n int) [][]string {
	t.Helper()
	for range 5 {
		b.send(t, key)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			switch calls := readRexCalls(t, dir); {
			case len(calls) == n:
				return calls
			case len(calls) > n:
				t.Fatalf("rex was called %d times, want %d: %q", len(calls), n, calls)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("rex was never called a %dth time", n)
	return nil
}
