//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/creack/pty"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestEnterInTheBoardsTab runs the board in a fake iTerm2 with a fake
// osascript against hosted agents. Enter hands the board's own terminal to
// attn attach: the agent fills it with a status line counting the others
// that need you (kept current) and how to go back, and the daemon reports
// attached_in board. ctrl+\ after a resize returns the board at the new
// size, the agent still selected. Enter on an agent in the board's split
// zooms it, and ctrl+\ reopens the split; Enter on an agent in a tab
// focuses the tab; on one in a terminal attn can't bring forward, it says
// so, and Enter again brings it here. The split's and tab's status lines
// say what ctrl+\ does there. A Claude exiting returns the board too, and
// N shows the agent it starts here, running no script.
func TestEnterInTheBoardsTab(t *testing.T) {
	e := enterSetup(t)
	terminalApp := e.app(t, fakeTerminalName)
	out, code := attn(t, e.bin, e.env, "new", e.work)
	id, run := startedAgent(t, out, code)
	work2 := filepath.Join(filepath.Dir(e.work), "e2e second")
	if err := os.Mkdir(work2, 0o700); err != nil {
		t.Fatal(err)
	}
	out, code = attn(t, e.bin, e.env, "new", work2, "--", "--second")
	_, run2 := startedAgent(t, out, code)
	b := runIn(t, exec.Command(terminalApp, e.bin), e.env)
	boardTTY := ttyOf(t, b.cmd.Process.Pid)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	b.waitFor(t, "the board", shows("⏎  open here   o  open in a tab ↗"))
	b.send(t, "/project\r")
	b.waitFor(t, "the first agent alone", shows("1 of 2 match"))

	// Enter: the agent in the board's terminal, its status line saying the
	// other agent needs you, then how to go back.
	b.send(t, "\r")
	b.waitFor(t, "the agent in the board's terminal", func(s string) bool {
		return strings.Contains(s, hostedMark) && !strings.Contains(s, `"--second"`) && lastLine(s) == "◆ 1 other needs you  ·  "+tmux.DetachKey+" back to the board"
	})
	if v := shownIn(t, e.srv, run, 1)[0]; v.TTY != boardTTY || v.Beside != boardTTY || v.Ref != id {
		t.Errorf("the board's terminal, as attn attach noted it: %+v, want its own tty as its board, %s", v, boardTTY)
	}
	waitUntil(t, "the daemon to say the board shows it", func() bool { return hostedAgent(t, e.bin, e.env, id).AttachedIn == model.PlaceBoard })
	// One more needs you: the line says so.
	work3 := filepath.Join(filepath.Dir(e.work), "e2e third")
	if err := os.Mkdir(work3, 0o700); err != nil {
		t.Fatal(err)
	}
	out, code = attn(t, e.bin, e.env, "new", work3, "--", "--third")
	_, run3 := startedAgent(t, out, code)
	b.waitFor(t, "the line kept current", func(s string) bool {
		return lastLine(s) == "◆ 2 others need you  ·  "+tmux.DetachKey+" back to the board"
	})

	// Resized, then ctrl+\: the board at the new size, the agent selected.
	b.emu.Resize(110, 32)
	if err := pty.Setsize(b.ptm, &pty.Winsize{Cols: 110, Rows: 32}); err != nil {
		t.Fatal(err)
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back at its new size, the agent selected", func(s string) bool {
		lines := strings.Split(s, "\n")
		return len(lines) >= 32 && strings.Contains(lines[31], "⏎  open here") && strings.Contains(s, "1 of 3 match")
	})
	shownIn(t, e.srv, run, 0)
	waitUntil(t, "the daemon to say it is detached", func() bool { return !hostedAgent(t, e.bin, e.env, id).Attached })
	if b.wrote("[detached") {
		t.Error("what attn attach printed reached the board's terminal")
	}

	// b on the second opens the board's split. Enter on the first leaves it;
	// Enter on the second, in the split, zooms it here, closing the split, and
	// coming back reopens the split on it with b's script.
	search(t, b, "second", "1 of 3 match")
	calls := pressForIn(t, b, "b", e.fakes, 1)
	splitLine := "/usr/bin/env ATTN_HOME=" + e.home.Path + " " + e.bin + " attach --beside " + boardTTY + " " + agentOfRun(t, e, run2)
	if c := calls[0]; !slices.Equal(c.Args, []string{boardTTY, splitLine}) {
		t.Fatalf("b ran a script with %q, want the split's with %q", c.Args, []string{boardTTY, splitLine})
	}
	split := runIn(t, exec.Command(terminalApp, strings.Fields(splitLine)...), append(slices.Clone(e.env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the second agent in the split, with its line", func(s string) bool {
		return strings.Contains(s, `"--second"`) && lastLine(s) == splitStatus
	})
	search(t, b, "project", "1 of 3 match")
	b.send(t, "\r")
	b.waitFor(t, "the first agent in the board's terminal", func(s string) bool {
		return strings.Contains(s, hostedMark) && !strings.Contains(s, `"--second"`)
	})
	if v := shownIn(t, e.srv, run2, 1)[0]; v.TTY == boardTTY || split.wrote("[detached") {
		t.Errorf("the split, as Enter showed another in the board's terminal: %+v, detached %v; want it as it was", v, split.wrote("[detached"))
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", shows("⏎  open here"))
	search(t, b, "second", "1 of 3 match")
	waitUntil(t, "the daemon to say the split shows the second", func() bool {
		return hostedAgent(t, e.bin, e.env, agentOfRun(t, e, run2)).AttachedIn == model.PlaceSplit
	})
	b.waitFor(t, "Enter's hint to zoom", shows("⏎  zoom   b  open beside ↗"))
	b.send(t, "\r")
	b.waitFor(t, "the second agent zoomed into the board's terminal", shows(`"--second"`))
	if err := split.exited(t); err != nil || !split.wrote("[detached") {
		t.Errorf("the split, as Enter zoomed its agent: exited %v, said it detached %v; want exit 0, saying so", err, split.wrote("[detached"))
	}
	if v := shownIn(t, e.srv, run2, 1)[0]; v.TTY != boardTTY {
		t.Errorf("the second agent shown in %+v, want the board's terminal", v)
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", searchCount.MatchString)
	calls = waitCalls(t, e.fakes, 2)
	if c := calls[1]; !strings.Contains(c.Source, "split vertically with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, splitLine}) {
		t.Fatalf("back from the zoom, the board ran a script with %q, want b's split with %q", c.Args, []string{boardTTY, splitLine})
	}
	split = runIn(t, exec.Command(terminalApp, strings.Fields(splitLine)...), append(slices.Clone(e.env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the second agent in the split again", func(s string) bool {
		return strings.Contains(s, `"--second"`) && lastLine(s) == splitStatus
	})
	if v := shownIn(t, e.srv, run2, 1)[0]; v.Beside != boardTTY || v.TTY == boardTTY {
		t.Errorf("the second agent shown in %+v, want the board's split", v)
	}

	// The third in a tab (o), then Enter on it: the tab comes to the front by
	// its tty and noted session, still showing it.
	search(t, b, "third", "1 of 3 match")
	calls = pressForIn(t, b, "o", e.fakes, 3)
	tab := runIn(t, exec.Command(terminalApp, strings.Fields(calls[2].Args[1])...), append(slices.Clone(e.env), "ITERM_SESSION_ID=w0t3p0:"+fakeITermTab))
	tab.waitFor(t, "the third agent in its tab, with its line", func(s string) bool {
		return strings.Contains(s, `"--third"`) && lastLine(s) == tabStatus
	})
	inTab := shownIn(t, e.srv, run3, 1)[0]
	b.waitFor(t, "Enter's hint to go to it", shows("⏎  go to it ↗   b  open beside ↗"))
	calls = pressForIn(t, b, "\r", e.fakes, 4)
	if c := calls[3]; !strings.Contains(c.Source, "select session s of tab t of window id windowID") || !slices.Equal(c.Args, []string{inTab.TTY, fakeITermTab}) {
		t.Errorf("Enter on the third, in a tab, ran a script with %q, want the focusing one with %q", c.Args, []string{inTab.TTY, fakeITermTab})
	}
	if v := shownIn(t, e.srv, run3, 1)[0]; v != inTab || tab.wrote("[detached") {
		t.Errorf("the third agent, after Enter: shown in %+v, its tab detached %v; want its tab still", v, tab.wrote("[detached"))
	}

	// Detached there and attached in a terminal attn can't bring forward (no
	// terminal app above it): Enter says so, running nothing; Enter again
	// brings it here, and that terminal lets go.
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}
	away := attachIn(t, e.bin, e.env, agentOfRun(t, e, run3))
	away.waitFor(t, "the third agent in a terminal attn can't bring to the front", shows(`"--third"`))
	b.send(t, "\r")
	b.waitFor(t, "Enter saying where it is", shows("go there, or ⏎ again brings it here"))
	b.waitFor(t, "Enter's hint to bring it here", shows("⏎  bring it here   b  open beside ↗"))
	if n := len(readCalls(t, e.fakes)); n != 4 {
		t.Errorf("osascript ran %d times, want 4: Enter on an agent attn can't bring to the front runs nothing", n)
	}
	b.send(t, "\r")
	b.waitFor(t, "the third agent in the board's terminal", shows(tmux.DetachKey+" back to the board"))
	if err := away.exited(t); err != nil || !away.wrote("[detached") {
		t.Errorf("the other terminal, as Enter again took its agent: exited %v, said it detached %v; want exit 0, saying so", err, away.wrote("[detached"))
	}

	// Its Claude exits (q, as /exit): the board is back.
	b.send(t, "q")
	b.waitFor(t, "the board back as its Claude exited", searchCount.MatchString)
	waitUntil(t, "its run to end", func() bool {
		_, err := e.srv.Viewers(t.Context(), run3)
		return err != nil
	})

	// The second, zoomed from the split, has its Claude exit there: the board
	// is back with no split reopened (o on the first then runs the first
	// script since, a tab's).
	search(t, b, "second", "1 of 2 match")
	b.send(t, "\r")
	b.waitFor(t, "the second agent zoomed again", shows(`"--second"`))
	if err := split.exited(t); err != nil {
		t.Errorf("the split, as Enter zoomed its agent: %v", err)
	}
	b.send(t, "q")
	b.waitFor(t, "the board back as its Claude exited", searchCount.MatchString)
	waitUntil(t, "its run to end", func() bool {
		_, err := e.srv.Viewers(t.Context(), run2)
		return err != nil
	})
	search(t, b, "project", "1 of 1 match")
	calls = pressForIn(t, b, "o", e.fakes, 5)
	if c := calls[4]; !strings.Contains(c.Source, "create tab with default profile command commandLine") {
		t.Errorf("after the zoomed agent's Claude exited, a script ran with %q, want o's tab next", c.Args)
	}

	// N: the agent it starts shows in the board's terminal, no script run.
	work4 := filepath.Join(filepath.Dir(e.work), "e2e fourth")
	if err := os.Mkdir(work4, 0o700); err != nil {
		t.Fatal(err)
	}
	b.send(t, "\x1b")
	b.waitFor(t, "the search cleared", func(s string) bool { _, ok := boardTotal(s); return ok })
	b.send(t, "N")
	b.waitFor(t, "the picker", shows("Claude in attn's tmux, opened here"))
	b.send(t, work4)
	b.waitFor(t, "the folder typed", shows("the folder you typed"))
	b.send(t, "\r")
	b.waitFor(t, "the new agent in the board's terminal", func(s string) bool {
		return strings.Contains(s, hostedMark) && strings.Contains(s, tmux.DetachKey+" back to the board")
	})
	if n := len(readCalls(t, e.fakes)); n != 5 {
		t.Errorf("osascript ran %d times, want 5: N runs no script", n)
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", shows("⏎  open here"))

	for _, c := range readCalls(t, e.fakes) {
		if text := c.Source + strings.Join(c.Args, " "); strings.Contains(text, "e2e hosted session") || strings.Contains(text, e.work) {
			t.Errorf("a script holds an agent's title or folder: %q", c.Args)
		}
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	stopDaemon(t, e.bin, e.env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work, work2, work3, work4})
}

// The status lines of the board's split and of a tab, as attn's tmux draws
// them at 100 columns.
const (
	splitStatus = "attn's tmux  ·  " + tmux.DetachKey + " closes the split"
	tabStatus   = "attn's tmux  ·  " + tmux.DetachKey + " detach"
)

// TestStatusLineSetting runs the board as TestEnterInTheBoardsTab does,
// changing config.yaml's status_line while attn runs. board, saved by
// hand, removes the line from the open split (the daemon resets open
// terminals' lines) and a tab attached then shows none; off, saved from
// the palette, removes it from the board's own terminal and tabs too; on,
// saved by hand, restores it in the still-open tab, and Enter shows the
// way back again.
func TestStatusLineSetting(t *testing.T) {
	e := enterSetup(t)
	terminalApp := e.app(t, fakeTerminalName)
	out, code := attn(t, e.bin, e.env, "new", e.work)
	id, run := startedAgent(t, out, code)
	b := runIn(t, exec.Command(terminalApp, e.bin), e.env)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	b.waitFor(t, "the board", shows("⏎  open here   o  open in a tab ↗"))
	saved := func(line string) {
		t.Helper()
		if err := os.WriteFile(e.home.Config(), []byte(line+fullView), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	calls := pressForIn(t, b, "b", e.fakes, 1)
	split := runIn(t, exec.Command(terminalApp, strings.Fields(calls[0].Args[1])...), append(slices.Clone(e.env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the agent in the split, with its line", func(s string) bool { return strings.Contains(s, hostedMark) && lastLine(s) == splitStatus })
	saved("status_line: board\n")
	split.waitFor(t, "the split's line gone", func(s string) bool {
		return strings.Contains(s, hostedMark) && !strings.Contains(s, "closes the split")
	})
	tab := attachIn(t, e.bin, e.env, id)
	tab.waitFor(t, "the agent in a tab", shows(hostedMark))
	if err := split.exited(t); err != nil {
		t.Errorf("the split, as the tab took its agent: %v", err)
	}
	if s := ansi.Strip(tab.emu.Render()); strings.Contains(s, "attn's tmux") || strings.Contains(s, tmux.DetachKey) {
		t.Errorf("a tab, the line in the board's tab alone: its bottom row %q", lastLine(s))
	}
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}

	b.send(t, ":")
	b.waitFor(t, "the palette", shows("views, actions, agents, themes, settings"))
	b.send(t, "status line off")
	b.waitFor(t, "the status line's row", shows("nowhere, not even the board's tab"))
	b.send(t, "\r")
	b.waitFor(t, "the setting saved", shows("The status line is off now"))
	if got, err := os.ReadFile(e.home.Config()); err != nil || string(got) != "status_line: off\n"+fullView {
		t.Errorf("config.yaml: %q, %v", got, err)
	}
	b.send(t, "\r")
	b.waitFor(t, "the agent in the board's terminal", shows(hostedMark))
	if v := shownIn(t, e.srv, run, 1)[0]; !v.InBoard() {
		t.Errorf("shown in %+v, want the board's own terminal", v)
	}
	if s := ansi.Strip(b.emu.Render()); strings.Contains(s, "back to the board") {
		t.Errorf("the board's own terminal, the line off: its bottom row %q", lastLine(s))
	}
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", shows("⏎  open here"))

	tab = attachIn(t, e.bin, e.env, id)
	tab.waitFor(t, "the agent in a tab", shows(hostedMark))
	if s := ansi.Strip(tab.emu.Render()); strings.Contains(s, "attn's tmux") || strings.Contains(s, tmux.DetachKey) {
		t.Errorf("a tab, the line off: its bottom row %q", lastLine(s))
	}
	saved("status_line: on\n")
	tab.waitFor(t, "the tab's line back", func(s string) bool { return strings.Contains(s, hostedMark) && lastLine(s) == tabStatus })
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}
	b.send(t, "\r")
	b.waitFor(t, "the agent in the board's terminal, with the way back", func(s string) bool {
		return strings.Contains(s, hostedMark) && lastLine(s) == tmux.DetachKey+" back to the board"
	})
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", shows("⏎  open here"))
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	stopDaemon(t, e.bin, e.env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work})
}

// lastLine is the bottom row of s, trimmed.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// search clears the board's search, then types words until it shows
// matching. Esc and a key sent together read as alt and the key.
func search(t *testing.T, b *attached, words, matching string) {
	t.Helper()
	b.send(t, "\x1b")
	b.waitFor(t, "the search cleared", func(s string) bool { _, ok := boardTotal(s); return ok })
	b.send(t, "/"+words+"\r")
	b.waitFor(t, "the search for "+words, func(s string) bool { return strings.Contains(s, matching) })
}

// agentOfRun is the id of the agent on run, once attn agents lists it.
func agentOfRun(t *testing.T, e enterTest, run string) string {
	t.Helper()
	var id string
	waitUntil(t, "the agent on "+run, func() bool {
		for _, a := range agentsOf(t, e.bin, e.env) {
			if a.RunID == run {
				id = a.ID
				return true
			}
		}
		return false
	})
	return id
}

// waitCalls returns the fake osascript's runs in dir once there are n,
// within 15 s.
func waitCalls(t *testing.T, dir string, n int) []osaCall {
	t.Helper()
	var calls []osaCall
	waitUntil(t, fmt.Sprintf("osascript to run %d times", n), func() bool {
		calls = readCalls(t, dir)
		return len(calls) >= n
	})
	if len(calls) != n {
		t.Fatalf("osascript ran %d times, want %d", len(calls), n)
	}
	return calls
}

// pressForIn is pressFor for the board in a.
func pressForIn(t *testing.T, a *attached, key, dir string, n int) []osaCall {
	t.Helper()
	for range 5 {
		a.send(t, key)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			switch calls := readCalls(t, dir); {
			case len(calls) == n:
				return calls
			case len(calls) > n:
				t.Fatalf("osascript ran %d times, want %d", len(calls), n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	t.Fatalf("osascript never ran a %dth time", n)
	return nil
}
