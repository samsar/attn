package tmux

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/termtest"
)

// A held board terminal (here the test binary stands in for attn attach
// --board) switches without a flash: tmux draws the agent's first frame in
// a synchronized update, the run records the client's pid, and the detach
// key begins an update before tmux leaves the alternate screen, so the
// agent stays up until the board redraws. A plain tab or an unheld board
// terminal detaches normally, briefly showing the main screen.
func TestBoardHeldThroughTheSwitch(t *testing.T) {
	s, b := server(t)
	const id = "r-000000000041"
	create(t, s, id, agentEnv())
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}

	// The client finds the server by its working directory.
	inDir := Command{Path: "/bin/sh", Args: []string{"-c", `cd "$0" && exec "$1"`, s.dir, self}}
	board := runIn(t, inDir, append(envOf("board"), "TERM=xterm-256color", idEnv+"="+id))
	waitFor(t, "the agent's screen with the way back", func() bool { return board.shows(agentMark) && board.shows(backToBoard) })
	if got := ctl(t, s, b.Path, "show-options", "-v", "-t", paneTarget(id), heldOption); got != strconv.Itoa(board.cmd.Process.Pid) {
		t.Errorf("the run notes its held client as %q, want the client's pid, %d", got, board.cmd.Process.Pid)
	}
	inBoardsUpdate := append([]byte(ansi.SetModeSynchronizedOutput), board.written()...)
	if shown := termtest.Replay(inBoardsUpdate, 100, 30); len(shown) == 0 || slices.ContainsFunc(shown, unlikeAnAgent) {
		t.Errorf("after the board's update began, the terminal could show %+v; want the agent's first frame first, whole", shown)
	}
	if shown := leaving(t, board); slices.ContainsFunc(shown, unlikeAnAgent) {
		t.Errorf("as the held terminal detached, it could show %+v; want the agent's screen held", shown)
	}

	for name, c := range map[string]Command{
		"a tab after it":                   mustAttach(t, s, id),
		"a board's own terminal, not held": mustBoard(t, s, id),
	} {
		tm := runIn(t, c, env)
		waitFor(t, "the agent's screen in "+name, func() bool { return tm.shows(agentMark) })
		if shown := leaving(t, tm); !slices.ContainsFunc(shown, func(s Shown) bool { return !s.Alt }) {
			t.Errorf("%s, detaching, could show %+v; want the main screen, as before", name, shown)
		}
	}
}

// With the agent redrawing constantly (like Claude's spinner), the detach
// key still begins an update every time. But a tmux frame that lands after
// it ends that update early, so the main screen can flash until the board
// redraws (internal/ui/tui, lastFrame). That happens a few times in a
// hundred, more under load; the test logs the rate and requires it rare.
func TestBoardHeldWhileTheAgentWorks(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000044"
	create(t, s, id, envOf("busy"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	inDir := Command{Path: "/bin/sh", Args: []string{"-c", `cd "$0" && exec "$1"`, s.dir, self}}
	const detaches = 20
	held := 0
	for range detaches {
		board := runIn(t, inDir, append(envOf("board"), "TERM=xterm-256color", idEnv+"="+id))
		waitFor(t, "the agent's screen with the way back", func() bool { return board.shows(agentMark) && board.shows(backToBoard) })
		since := len(board.written())
		shown := leaving(t, board)
		// Each tmux frame begins and ends an update; the key adds one
		// unmatched begin.
		after := string(board.written()[since:])
		if strings.Count(after, ansi.SetModeSynchronizedOutput) <= strings.Count(after, ansi.ResetModeSynchronizedOutput) {
			t.Fatal("the detach key began no update")
		}
		if !slices.ContainsFunc(shown, unlikeAnAgent) {
			held++
		}
	}
	t.Logf("held through %d of %d detaches while the agent worked", held, detaches)
	if held < detaches/2 {
		t.Errorf("held through %d of %d detaches while the agent worked; want most", held, detaches)
	}
}

// Shown is what a terminal could show.
type Shown = termtest.Shown

// unlikeAnAgent reports whether s is the main screen or blank.
func unlikeAnAgent(s Shown) bool { return !s.Alt || s.Blank }

// leaving presses the detach key, waits for tmux to exit, and returns what
// the terminal could show from the key on.
func leaving(t *testing.T, tm *terminal) []Shown {
	t.Helper()
	since := len(tm.written())
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Fatalf("detaching: %v", err)
	}
	var after []Shown
	for _, s := range termtest.Replay(tm.written(), 100, 30) {
		if s.At > since {
			after = append(after, s)
		}
	}
	if !strings.Contains(string(tm.written()[since:]), ansi.ResetModeAltScreenSaveCursor) {
		t.Fatal("tmux never left the alternate screen")
	}
	return after
}

// written returns everything the command wrote to the terminal.
func (tm *terminal) written() []byte {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return slices.Clone(tm.out.Bytes())
}

// A held board's command adds -T sync, a detach binding that begins an
// update for that client only, and the client's pid on the run, ahead of
// the status line and attach; an unheld one has none of these.
func TestBoardCommandHeld(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000042"
	create(t, s, id, agentEnv())
	c, err := s.BoardCommand(t.Context(), id, model.StatusLineOn, model.ViewFull, 4242)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Concat([]string{"-T", "sync", "-u", "-S", s.Socket(), "-f", s.ConfigFile()},
		[]string{"bind-key", "-n", `C-\`, "if-shell", "-F", "#{==:#{client_pid},#{@attn_held}}", beginUpdate, `\;`, "detach-client", ";"},
		[]string{"set-option", "-t", "=" + id + ":", "@attn_held", "4242", ";"},
		statusLine(id, model.PlaceBoard, model.StatusLineOn, model.ViewFull), []string{";", "attach-session", "-d", "-t", "=" + id})
	if !slices.Equal(c.Args, want) {
		t.Errorf("the held board's attach %q, want %q", c.Args, want)
	}
	if c, err = s.BoardCommand(t.Context(), id, model.StatusLineOn, model.ViewFull, 0); err != nil || slices.Contains(c.Args, "-T") || slices.Contains(c.Args, heldOption) {
		t.Errorf("the board's attach, not held: %q, %v", c.Args, err)
	}
	if _, err := s.BoardCommand(t.Context(), "r-000000000043", model.StatusLineOn, model.ViewFull, 4242); err == nil {
		t.Error("a held board's attach of a run the server doesn't host: no error")
	}
}
