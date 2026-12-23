package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/terminal/locate"
)

var attachCommand = tmux.Command{Path: tmux38.Path, Args: []string{"-u", "-S", "/h/tmux/sock", "-f", "/h/tmux/tmux.conf", "attach-session", "-t", "=r-0123456789ab"}}

// attn attach finds the agent's run through the daemon, marks the agent
// read and execs tmux in this shell's environment.
func TestAttach(t *testing.T) {
	// The terminal's description is there, so an attach off a Mac keeps TERM.
	info := t.TempDir()
	if err := os.MkdirAll(filepath.Join(info, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info, "x", "xterm-ghostty"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c := &testCLI{t: t, term: true, env: []string{"HOME=/Users/test", "TERM=xterm-ghostty", "TERMINFO=" + info}, tmux: &fakeTmux{command: attachCommand}}
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	id := state.AgentID("local", "pid:5:5")
	if a, ok := s.State.AgentOfRun("pid:5:5"); !ok || !a.Unread {
		t.Fatalf("the hosted agent: %+v, %v; want it unread", a, ok)
	}
	if code := c.run("attach", id); code != 0 {
		t.Fatalf("exit %d:\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if want := [][2]string{{"r-0123456789ab", ""}}; !slices.Equal(c.tmux.attached, want) {
		t.Errorf("attached %v, want %v", c.tmux.attached, want)
	}
	if len(c.execs) != 1 || c.execs[0].path != tmux38.Path || !slices.Equal(c.execs[0].argv, append([]string{tmux38.Path}, attachCommand.Args...)) ||
		!slices.Equal(c.execs[0].env, c.env) {
		t.Errorf("ran %+v", c.execs)
	}
	if a, _ := s.State.AgentOfRun("pid:5:5"); a.Unread {
		t.Error("attaching left the agent unread")
	}
	if c.stderr.Len() != 0 {
		t.Errorf("said %q", c.stderr.String())
	}

	// Attaching again to a read agent still counts as a look, so the card's
	// "since you looked" moves on.
	if _, err := s.State.WriteCard(id, model.AuthorYou, 0, model.CardPatch{Goal: new("ship it")}, cliNow); err != nil {
		t.Fatal(err)
	}
	again := &testCLI{t: t, term: true, env: c.env, tmux: &fakeTmux{command: attachCommand}}
	if code := again.run("attach", id); code != 0 {
		t.Fatalf("attached again: exit %d:\n%s", code, again.stderr.String())
	}
	if card, err := s.State.Card(id, nil); err != nil || card.Seen != 1 {
		t.Errorf("attached again, read: seen %d, %v; want its card's version 1", card.Seen, err)
	}
}

// A run id, which attn new prints while Claude hasn't listed the run,
// attaches without starting the daemon.
func TestAttachByRunID(t *testing.T) {
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("attach", "r-00000000000f"); code != 0 || c.ensured != 0 {
		t.Fatalf("exit %d, the daemon asked %d times:\n%s", code, c.ensured, c.stderr.String())
	}
	if want := [][2]string{{"r-00000000000f", ""}}; !slices.Equal(c.tmux.attached, want) || len(c.execs) != 1 {
		t.Errorf("attached %v, ran %d", c.tmux.attached, len(c.execs))
	}
}

// attn attach shows the status line for its place (a tab, the board's
// split with --beside, or the board's terminal with --board) as the
// home's daemon serves config.yaml's status_line and view:, never
// starting a daemon. With no daemon, or an older one, it uses on and zen.
func TestAttachWithTheStatusLine(t *testing.T) {
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	if err := os.WriteFile(filepath.Join(s.Home, "config.yaml"), []byte("status_line: board\nview: full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !s.Keys.Reload() {
		t.Fatal("the daemon didn't take config.yaml")
	}
	id := state.AgentID("local", "pid:5:5")
	for _, tt := range []struct {
		name string
		args []string
		want shownLine
	}{
		{"an agent, in a tab", []string{"attach", id}, shownLine{model.PlaceTab, model.StatusLineBoard, model.ViewFull}},
		{"a run, in a tab", []string{"attach", "r-0123456789ab"}, shownLine{model.PlaceTab, model.StatusLineBoard, model.ViewFull}},
		{"the board's split", []string{"attach", "--beside", "/dev/ttys001", id}, shownLine{model.PlaceSplit, model.StatusLineBoard, model.ViewFull}},
		{"the board's own terminal", []string{"attach", "--board", id}, shownLine{model.PlaceBoard, model.StatusLineBoard, model.ViewFull}},
	} {
		c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
		if code := c.run(tt.args...); code != 0 || len(c.execs) != 1 {
			t.Fatalf("%s: exit %d, ran %d:\n%s", tt.name, code, len(c.execs), c.stderr.String())
		}
		if want := []shownLine{tt.want}; !slices.Equal(c.tmux.lines, want) {
			t.Errorf("%s: shown with %+v, want %+v", tt.name, c.tmux.lines, want)
		}
	}

	t.Setenv("ATTN_HOME", t.TempDir())
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("attach", "r-0123456789ab"); code != 0 || c.ensured != 0 || !slices.Equal(c.tmux.lines, []shownLine{{model.PlaceTab, model.StatusLineOn, model.ViewZen}}) {
		t.Errorf("no daemon: exit %d, the daemon started %d times, shown with %+v; want on and zen, no daemon started", code, c.ensured, c.tmux.lines)
	}
	startOldDaemon(t, boardRuns())
	c = &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("attach", "r-0123456789ab"); code != 0 || !slices.Equal(c.tmux.lines, []shownLine{{model.PlaceTab, model.StatusLineOn, model.ViewZen}}) {
		t.Errorf("a daemon from before the setting: exit %d, shown with %+v; want on and zen", code, c.tmux.lines)
	}
}

// attn attach notes its tab before tmux takes the terminal: in iTerm2 the
// session and tab from ITERM_SESSION_ID; in Ghostty the focused terminal,
// asked only when TERM_PROGRAM agrees. The note also carries this tty,
// this pid and the ref. Elsewhere it notes nothing, and a failed note
// never stops the attach or prints anything. The ids are made up.
func TestAttachNotesItsTab(t *testing.T) {
	const tab = "0D5F2A6E-1111-4222-8333-944455556666"
	here := func(app model.Terminal) locate.Place { return locate.Place{TTY: "/dev/ttys021", App: app} }
	thisTab := []tmux.Viewer{{TTY: "/dev/ttys021", PID: os.Getpid(), ID: tab, Ref: "r-00000000000f"}}
	thisITermTab := []tmux.Viewer{{TTY: "/dev/ttys021", PID: os.Getpid(), ID: tab, Tab: "w0t1", Ref: "r-00000000000f"}}
	answers := func(id string, err error) func(context.Context) (string, error) {
		return func(context.Context) (string, error) { return id, err }
	}
	for _, tt := range []struct {
		name         string
		place        locate.Place
		iTermSession string
		termProgram  string
		ghostty      func(context.Context) (string, error)
		noteErr      error
		asked        int
		noted        []tmux.Viewer
	}{
		{"iTerm2", here(model.TerminalITerm2), "w0t1p0:" + tab, "iTerm.app", nil, nil, 0, thisITermTab},
		{"iTerm2, no session id", here(model.TerminalITerm2), "", "iTerm.app", nil, nil, 0, nil},
		{"iTerm2, a session id that isn't one", here(model.TerminalITerm2), `w0t1p0:" & (do shell script "x") & "`, "iTerm.app", nil, nil, 0, nil},
		{"iTerm2, noting it fails", here(model.TerminalITerm2), "w0t1p0:" + tab, "iTerm.app", nil, errors.New("tmux: protocol version mismatch"), 0, thisITermTab},
		{"Ghostty", here(model.TerminalGhostty), "", "ghostty", answers(tab, nil), nil, 1, thisTab},
		{"Ghostty, TERM_PROGRAM another's", here(model.TerminalGhostty), "", "iTerm.app", answers(tab, nil), nil, 0, nil},
		{"Ghostty, not answering", here(model.TerminalGhostty), "", "ghostty", answers("", errors.New("Ghostty: not permitted to control the app")), nil, 1, nil},
		{"Ghostty, an iTerm2 session id inherited", here(model.TerminalGhostty), "w0t1p0:" + tab, "ghostty", answers("", errors.New("no window")), nil, 1, nil},
		{"Terminal.app", here(model.TerminalApple), "w0t1p0:" + tab, "Apple_Terminal", answers(tab, nil), nil, 0, nil},
		{"your own tmux", here(model.TerminalTmux), "w0t1p0:" + tab, "tmux", answers(tab, nil), nil, 0, nil},
		{"a terminal attn can't tell", locate.Place{TTY: "/dev/ttys021"}, "w0t1p0:" + tab, "ghostty", answers(tab, nil), nil, 0, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ITERM_SESSION_ID", tt.iTermSession)
			t.Setenv("TERM_PROGRAM", tt.termProgram)
			c := &testCLI{t: t, term: true, place: tt.place, ghostty: tt.ghostty, tmux: &fakeTmux{command: attachCommand, noteErr: tt.noteErr}}
			if code := c.run("attach", "r-00000000000f"); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
				t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
			}
			noted := make([]tmux.Viewer, 0, len(c.tmux.noted))
			for _, n := range c.tmux.noted {
				if n.run != "r-00000000000f" {
					t.Errorf("noted run %s", n.run)
				}
				noted = append(noted, n.viewer)
			}
			if !slices.Equal(noted, tt.noted) || c.ghosttyAsked != tt.asked {
				t.Errorf("noted %+v, asked Ghostty %d times; want %+v, %d", noted, c.ghosttyAsked, tt.noted, tt.asked)
			}
		})
	}
}

// In Rex, attn attach notes the pane REX_SESSION and REX_BLOCK name as the
// tab's id, and the window Rex reports as its tab: just the pane when Rex
// doesn't answer, and nothing (with no question to Rex) when the
// environment names no pane. Outside Rex, inherited Rex variables are
// ignored. The ids are made up.
func TestAttachNotesItsRexPane(t *testing.T) {
	const session, block, window = "session:01a19caf-0000-7000-8000-00000000000a", "block:01a19caf-0000-7000-8000-00000000000b", "window:01a19caf-0000-7000-8000-00000000000c"
	const pane = session + "/" + block
	inRex := locate.Place{TTY: "/dev/ttys021", App: model.TerminalRex}
	rexSays := func(window string, err error) func(context.Context, string) (string, error) {
		return func(context.Context, string) (string, error) { return window, err }
	}
	for _, tt := range []struct {
		name   string
		place  locate.Place
		block  string
		window func(context.Context, string) (string, error)
		asked  []string
		noted  []tmux.Viewer
	}{
		{"Rex", inRex, block, rexSays(window, nil), []string{pane},
			[]tmux.Viewer{{TTY: "/dev/ttys021", PID: os.Getpid(), ID: pane, Tab: window, Ref: "r-00000000000f"}}},
		{"Rex, not saying its window", inRex, block, rexSays("", errors.New("Rex: no Rex server runs")), []string{pane},
			[]tmux.Viewer{{TTY: "/dev/ttys021", PID: os.Getpid(), ID: pane, Ref: "r-00000000000f"}}},
		{"Rex, no pane", inRex, "", rexSays(window, nil), nil, nil},
		{"your own tmux, started in Rex", locate.Place{TTY: "/dev/ttys021", App: model.TerminalTmux}, block, rexSays(window, nil), nil, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("REX_SESSION", session)
			t.Setenv("REX_BLOCK", tt.block)
			c := &testCLI{t: t, term: true, place: tt.place, rexWindow: tt.window, tmux: &fakeTmux{command: attachCommand}}
			if code := c.run("attach", "r-00000000000f"); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
				t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
			}
			var noted []tmux.Viewer
			for _, n := range c.tmux.noted {
				noted = append(noted, n.viewer)
			}
			if !slices.Equal(noted, tt.noted) || !slices.Equal(c.rexAsked, tt.asked) {
				t.Errorf("noted %+v, asked Rex about %q; want %+v, %q", noted, c.rexAsked, tt.noted, tt.asked)
			}
		})
	}
}

// In the board's split, attn attach --beside notes the board's terminal
// with the tab so the board can find its split again, with or without
// the tab's id (Ghostty not answering, an app attn can't ask). A --beside
// that isn't a terminal is a usage error. The ids are made up.
func TestAttachBesideTheBoard(t *testing.T) {
	const tab, board = "0D5F2A6E-1111-4222-8333-944455556666", "/dev/ttys001"
	here := func(app model.Terminal) locate.Place { return locate.Place{TTY: "/dev/ttys021", App: app} }
	for _, tt := range []struct {
		name         string
		place        locate.Place
		iTermSession string
		termProgram  string
		ghostty      func(context.Context) (string, error)
		noted        tmux.Viewer
	}{
		{"iTerm2", here(model.TerminalITerm2), "w0t1p0:" + tab, "iTerm.app", nil, tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), ID: tab, Beside: board, Tab: "w0t1", Ref: "r-00000000000f"}},
		{"Ghostty, not answering", here(model.TerminalGhostty), "", "ghostty",
			func(context.Context) (string, error) {
				return "", errors.New("Ghostty: not permitted to control the app")
			},
			tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: board, Ref: "r-00000000000f"}},
		{"a terminal attn can't ask", here(model.TerminalApple), "", "Apple_Terminal", nil, tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: board, Ref: "r-00000000000f"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ITERM_SESSION_ID", tt.iTermSession)
			t.Setenv("TERM_PROGRAM", tt.termProgram)
			c := &testCLI{t: t, term: true, place: tt.place, ghostty: tt.ghostty, tmux: &fakeTmux{command: attachCommand}}
			if code := c.run("attach", "--beside", board, "r-00000000000f"); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
				t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
			}
			if want := []notedViewer{{"r-00000000000f", tt.noted}}; !slices.Equal(c.tmux.noted, want) {
				t.Errorf("noted %+v, want %+v", c.tmux.noted, want)
			}
		})
	}
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("attach", "--beside", "/dev/ttys001; rm -rf ~", "r-00000000000f"); code != exitUsage || len(c.execs) != 0 || !strings.Contains(c.stderr.String(), "--beside takes the board's terminal") {
		t.Errorf("a --beside that isn't a terminal: exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
	}
}

// attn attach --board, run by the board's Enter with the board's pipes as
// stdout and stderr: it attaches through BoardCommand, marks the agent
// read and notes the terminal as the board's own, asking neither Ghostty
// nor Rex. It takes the agent from anywhere, its own tab's panes included,
// silently and without opening a shell. Inside your own tmux it attaches
// nested, without $TMUX. The ids are made up.
func TestAttachInTheBoard(t *testing.T) {
	const split = "3C9B7E10-2222-4333-8444-A55566677788"
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	id := state.AgentID("local", "pid:5:5")
	shownBeside := []tmux.Viewer{{TTY: "/dev/ttys005", PID: 4242, Run: "r-0123456789ab", ID: split, Beside: "/dev/ttys021", Tab: "w0t1", Ref: id}}
	rexSays := func(context.Context, string) (string, error) {
		return "window:01a19caf-0000-7000-8000-00000000000c", nil
	}
	for _, tt := range []struct {
		name, app, session, tmuxEnv string
		place                       locate.Place
		noted                       tmux.Viewer
		env                         []string
	}{
		{"iTerm2, its split showing the agent", "iTerm.app", "w0t1p0:" + split, "", locate.Place{TTY: "/dev/ttys021", App: model.TerminalITerm2},
			tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: "/dev/ttys021", Tab: "w0t1", Ref: id}, []string{"HOME=/Users/test"}},
		{"Ghostty", "ghostty", "", "", locate.Place{TTY: "/dev/ttys021", App: model.TerminalGhostty},
			tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: "/dev/ttys021", Ref: id}, []string{"HOME=/Users/test"}},
		{"a tmux of yours", "tmux", "", "/private/tmp/tmux-501/default,99,1", locate.Place{TTY: "/dev/ttys021", App: model.TerminalTmux},
			tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: "/dev/ttys021", Ref: id}, []string{"HOME=/Users/test", "TMUX=/private/tmp/tmux-501/default,99,1"}},
		{"Rex", "", "", "", locate.Place{TTY: "/dev/ttys021", App: model.TerminalRex},
			tmux.Viewer{TTY: "/dev/ttys021", PID: os.Getpid(), Beside: "/dev/ttys021", Ref: id}, []string{"HOME=/Users/test"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ITERM_SESSION_ID", tt.session)
			t.Setenv("TERM_PROGRAM", tt.app)
			t.Setenv("TMUX", tt.tmuxEnv)
			t.Setenv("REX_SESSION", "session:01a19caf-0000-7000-8000-00000000000a")
			t.Setenv("REX_BLOCK", "block:01a19caf-0000-7000-8000-00000000000b")
			c := &testCLI{t: t, stdinTerm: true, env: tt.env, place: tt.place, ghostty: func(context.Context) (string, error) { return "7F1A9C2E", nil },
				rexWindow: rexSays, tmux: &fakeTmux{command: attachCommand, viewers: shownBeside, owns: "/h/tmux/sock,1,0"}}
			markUnread(t, s, "pid:5:5")
			if code := c.run("attach", "--board", id); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
				t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
			}
			if want := [][2]string{{"r-0123456789ab", "board"}}; !slices.Equal(c.tmux.attached, want) || !slices.Equal(c.tmux.heldBy, []int{0}) {
				t.Errorf("attached %v, held by %v; want %v, held by none", c.tmux.attached, c.tmux.heldBy, want)
			}
			if ran := c.execs[0]; ran.path != tmux38.Path || !slices.Equal(ran.env, []string{"HOME=/Users/test"}) {
				t.Errorf("ran %+v, want tmux, without $TMUX", ran)
			}
			if want := []notedViewer{{"r-0123456789ab", tt.noted}}; !slices.Equal(c.tmux.noted, want) || c.ghosttyAsked != 0 || len(c.rexAsked) != 0 {
				t.Errorf("noted %+v, asked Ghostty %d times, Rex about %q; want %+v, neither asked", c.tmux.noted, c.ghosttyAsked, c.rexAsked, want)
			}
			if agentUnread(t, s, "pid:5:5") {
				t.Error("left the agent unread")
			}
		})
	}
}

// With --synced, tmux's client (this process after exec) is held by its
// pid (tmux.Server.BoardCommand). The ids are made up.
func TestAttachInTheBoardSynced(t *testing.T) {
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	id := state.AgentID("local", "pid:5:5")
	markUnread(t, s, "pid:5:5")
	c := &testCLI{t: t, stdinTerm: true, env: []string{"HOME=/Users/test"}, place: locate.Place{TTY: "/dev/ttys021", App: model.TerminalGhostty},
		tmux: &fakeTmux{command: attachCommand}}
	if code := c.run("attach", "--board", "--synced", id); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
		t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
	}
	if want := []int{os.Getpid()}; !slices.Equal(c.tmux.heldBy, want) {
		t.Errorf("the board's own terminal held by %v, want this process, %v", c.tmux.heldBy, want)
	}
}

// attn attach --board refuses, running nothing, inside attn's own tmux
// (it would switch the terminal away from the board), when input isn't a
// terminal, and as a usage error with --beside or without it for --synced.
func TestAttachInTheBoardRefuses(t *testing.T) {
	for _, tt := range []struct {
		name, tmuxEnv string
		stdinTerm     bool
		args          []string
		code          int
		says          string
	}{
		{"inside attn's tmux", "/h/tmux/sock,1,0", true, []string{"attach", "--board", "r-00000000000f"}, 1, "a pane of attn's own tmux isn't"},
		{"no terminal", "", false, []string{"attach", "--board", "r-00000000000f"}, 1, "its input isn't one"},
		{"beside the board too", "", true, []string{"attach", "--board", "--beside", "/dev/ttys001", "r-00000000000f"}, exitUsage, "not both"},
		{"synced in a tab", "", true, []string{"attach", "--synced", "r-00000000000f"}, exitUsage, "with --board"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMUX", tt.tmuxEnv)
			c := &testCLI{t: t, stdinTerm: tt.stdinTerm, tmux: &fakeTmux{command: attachCommand, owns: "/h/tmux/sock,1,0"}}
			if code := c.run(tt.args...); code != tt.code || len(c.execs) != 0 || len(c.tmux.attached) != 0 || !strings.Contains(c.stderr.String(), tt.says) {
				t.Errorf("exit %d, ran %d, attached %v, said %q; want exit %d saying %q", code, len(c.execs), c.tmux.attached, c.stderr.String(), tt.code, tt.says)
			}
		})
	}
}

// An agent is open in one place: attaching where other terminals show it
// names them (not those showing other agents). With none, or inside attn's
// own tmux where a ! command's output goes unseen, it says nothing.
func TestAttachTakesOver(t *testing.T) {
	shown := []tmux.Viewer{
		{TTY: "/dev/ttys005", PID: 4242, Run: "r-00000000000f"},
		{TTY: "/dev/ttys004", PID: 4241, Run: "r-0123456789ab"},
		{TTY: "/dev/ttys006", PID: 4243, Run: "r-00000000000f"},
	}
	for _, tt := range []struct {
		name, tmuxEnv string
		term          bool
		viewers       []tmux.Viewer
		says          string
	}{
		{"open elsewhere", "", true, shown, "attn: r-00000000000f was open in another terminal (ttys005, ttys006), which lets go of it: it is open here now\n"},
		{"open nowhere", "", true, nil, ""},
		{"from inside attn's tmux", "/h/tmux/sock,1,0", false, shown, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMUX", tt.tmuxEnv)
			c := &testCLI{t: t, term: tt.term, tmux: &fakeTmux{command: attachCommand, viewers: tt.viewers, owns: "/h/tmux/sock,1,0"}}
			if code := c.run("attach", "r-00000000000f"); code != 0 || len(c.execs) != 1 {
				t.Fatalf("exit %d, ran %d: %s", code, len(c.execs), c.stderr.String())
			}
			if c.stderr.String() != tt.says {
				t.Errorf("said %q, want %q", c.stderr.String(), tt.says)
			}
		})
	}
}

func hostedIn(dir string) []node.Run {
	hosted := hostedFixtureRun()
	hosted.Cwd = dir
	return append(boardRuns(), hosted)
}

func secondHostedIn(dir string) node.Run {
	r := boardRuns()[0]
	r.Key, r.TTY, r.Terminal, r.RunID, r.Cwd = "pid:6:6", "/dev/ttys011", model.TerminalTmux, "r-0123456789ac", dir
	return r
}

// iTerm2's ⌘D reruns, in the new pane, the command attn opened the tab
// with. In a pane of a tab that shows the agent, or of one opened with the
// same id and --beside, attn attach opens your login shell in the folder
// of the agent that pane shows, attaching, noting and marking nothing.
// That pane may show another agent by then (the board's split after b, or
// a tab switched by a ! command). Everywhere else it takes the agent
// over: another tab or window, a tab attn can't identify (no
// ITERM_SESSION_ID, Ghostty, another tmux), a pane opened with another
// command line, or when attn's tmux can't say what shows where. The ids
// are made up.
func TestAttachInASplitOfItsTab(t *testing.T) {
	const shown, split, board = "0D5F2A6E-1111-4222-8333-944455556666", "3C9B7E10-2222-4333-8444-A55566677788", "/dev/ttys001"
	const run, run2 = "r-0123456789ab", "r-0123456789ac"
	t.Setenv("SHELL", "/bin/zsh")
	dir, dir2 := t.TempDir(), t.TempDir()
	s := startAPI(t, append(hostedIn(dir), secondHostedIn(dir2)), healthy)
	id, id2 := state.AgentID("local", "pid:5:5"), state.AgentID("local", "pid:6:6")
	env := []string{"HOME=/Users/test", "PWD=/Users/test", "TERM=xterm-256color"}
	pane := func(run, ref, beside, tab string) []tmux.Viewer {
		return []tmux.Viewer{{TTY: "/dev/ttys005", PID: 4242, Run: run, ID: shown, Beside: beside, Tab: tab, Ref: ref}}
	}
	titles := map[string]string{dir: "design attn", dir2: "fix token refresh race"}
	for _, tt := range []struct {
		name    string
		app     model.Terminal
		session string
		beside  []string
		viewers []tmux.Viewer
		listErr error
		shellIn string
	}{
		{"a split of its tab", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run, id, "", "w0t1"), nil, dir},
		{"a split of its tab, noted before the id", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run, "", "", "w0t1"), nil, dir},
		{"a split of a tab switched to another agent", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run2, id, "", "w0t1"), nil, dir2},
		{"a split of the board's split", model.TerminalITerm2, "w0t1p2:" + split, []string{"--beside", board}, pane(run, id, board, "w0t1"), nil, dir},
		{"a split of the board's split, switched to another agent", model.TerminalITerm2, "w0t1p2:" + split, []string{"--beside", board}, pane(run2, id, board, "w0t1"), nil, dir2},
		{"a pane beside another agent, opened with its id", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run2, id2, "", "w0t1"), nil, ""},
		{"a pane of the board's tab, without --beside", model.TerminalITerm2, "w0t1p2:" + split, nil, pane(run2, id, board, "w0t1"), nil, ""},
		{"a split of another board's split", model.TerminalITerm2, "w0t1p2:" + split, []string{"--beside", "/dev/ttys002"}, pane(run2, id, board, "w0t1"), nil, ""},
		{"a pane of another tab", model.TerminalITerm2, "w0t2p0:" + split, nil, pane(run, id, "", "w0t1"), nil, ""},
		{"a tab of another window", model.TerminalITerm2, "w1t1p0:" + split, nil, pane(run, id, "", "w0t1"), nil, ""},
		{"shown nowhere", model.TerminalITerm2, "w0t1p1:" + split, nil, nil, nil, ""},
		{"no ITERM_SESSION_ID", model.TerminalITerm2, "", nil, pane(run, id, "", "w0t1"), nil, ""},
		{"its terminal noted before the tab", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run, id, "", ""), nil, ""},
		{"Ghostty", model.TerminalGhostty, "w0t1p1:" + split, nil, pane(run, id, "", "w0t1"), nil, ""},
		{"another tmux", model.TerminalTmux, "w0t1p1:" + split, nil, pane(run, id, "", "w0t1"), nil, ""},
		{"attn's tmux can't say", model.TerminalITerm2, "w0t1p1:" + split, nil, pane(run, id, "", "w0t1"), errors.New("tmux: protocol version mismatch"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ITERM_SESSION_ID", tt.session)
			c := &testCLI{t: t, term: true, env: env, place: locate.Place{TTY: "/dev/ttys021", App: tt.app},
				tmux: &fakeTmux{command: attachCommand, viewers: tt.viewers, listErr: tt.listErr}}
			unread, unread2 := agentUnread(t, s, "pid:5:5"), agentUnread(t, s, "pid:6:6")
			if code := c.run(append(append([]string{"attach"}, tt.beside...), id)...); code != 0 || len(c.execs) != 1 {
				t.Fatalf("exit %d, ran %d: %s", code, len(c.execs), c.stderr.String())
			}
			ran := c.execs[0]
			if tt.shellIn == "" {
				if ran.path != tmux38.Path {
					t.Errorf("ran %+v, want tmux", ran)
				}
				shownThere := tt.listErr == nil && slices.ContainsFunc(tt.viewers, func(v tmux.Viewer) bool { return v.Run == run })
				if took := strings.Contains(c.stderr.String(), "was open in another terminal"); took != shownThere || (!took && c.stderr.Len() != 0) {
					t.Errorf("said %q", c.stderr.String())
				}
				return
			}
			want := execCall{path: "/bin/zsh", argv: []string{"-zsh"}, env: []string{"HOME=/Users/test", "TERM=xterm-256color", "PWD=" + tt.shellIn}}
			if ran.path != want.path || !slices.Equal(ran.argv, want.argv) || !slices.Equal(ran.env, want.env) || !slices.Equal(c.chdirs, []string{tt.shellIn}) {
				t.Errorf("moved to %q, ran %+v; want %s, then %+v", c.chdirs, ran, tt.shellIn, want)
			}
			if title := "\x1b]2;shell · " + titles[tt.shellIn] + "\x07"; c.stdout.String() != title || c.stderr.Len() != 0 {
				t.Errorf("titled %q, said %q; want %q, nothing said", c.stdout.String(), c.stderr.String(), title)
			}
			if len(c.tmux.attached) != 0 || len(c.tmux.noted) != 0 {
				t.Errorf("attached %v, noted %+v; want neither", c.tmux.attached, c.tmux.noted)
			}
			if agentUnread(t, s, "pid:5:5") != unread || agentUnread(t, s, "pid:6:6") != unread2 {
				t.Error("the shell beside an agent changed a read state")
			}
		})
	}
}

// The shell beside an agent takes the folder and title of the daemon's
// agent on that run; a run not listed yet, or a missing folder, starts it
// in your home, saying why. A pane opened for an agent attn no longer
// knows uses the agent it now shows. With no login shell, it says so and
// waits for Enter, since the split closes when attn attach exits.
func TestShellBesideAnAgent(t *testing.T) {
	const shown, split = "0D5F2A6E-1111-4222-8333-944455556666", "3C9B7E10-2222-4333-8444-A55566677788"
	t.Setenv("HOME", "/Users/test")
	t.Setenv("ITERM_SESSION_ID", "w0t1p1:"+split)
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone")
	id, unknown := state.AgentID("local", "pid:5:5"), state.AgentID("local", "pid:9:9")
	goneTmux := attachCommand
	goneTmux.Gone = "/opt/homebrew/Cellar/tmux/3.7/bin/tmux"
	for _, tt := range []struct {
		name, folder, ref, run, shell string
		code                          int
		in, title, says               string
	}{
		{"by its run's id", dir, "r-0123456789ab", "r-0123456789ab", "/bin/zsh", 0, dir, "\x1b]2;shell · design attn\x07", ""},
		{"a run attn doesn't list yet", dir, "r-00000000000f", "r-00000000000f", "/bin/zsh", 0, "/Users/test", "",
			"attn: attn doesn't know r-00000000000f's folder yet; your shell starts in your home\n"},
		{"its folder gone", gone, id, "r-0123456789ab", "/bin/zsh", 0, "/Users/test", "\x1b]2;shell · design attn\x07",
			"attn: " + id + "'s folder, " + gone + ", is gone; your shell starts in your home\n"},
		{"opened with an agent gone since", dir, unknown, "r-0123456789ab", "/bin/zsh", 0, dir, "\x1b]2;shell · design attn\x07", ""},
		{"no login shell", dir, "r-0123456789ab", "r-0123456789ab", "", exitFailure, "", "", "SHELL doesn't name your login shell"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", tt.shell)
			startAPI(t, hostedIn(tt.folder), healthy)
			inTab := []tmux.Viewer{{TTY: "/dev/ttys005", PID: 4242, Run: tt.run, ID: shown, Tab: "w0t1", Ref: tt.ref}}
			c := &testCLI{t: t, term: true, place: locate.Place{TTY: "/dev/ttys021", App: model.TerminalITerm2}, tmux: &fakeTmux{command: goneTmux, viewers: inTab}}
			code := c.run("attach", tt.ref)
			if code != tt.code || !strings.Contains(c.stderr.String(), tt.says) || (tt.says == "" && c.stderr.Len() != 0) {
				t.Fatalf("exit %d, said %q; want %d saying %q", code, c.stderr.String(), tt.code, tt.says)
			}
			if tt.code != 0 {
				if len(c.execs) != 0 || len(c.chdirs) != 0 || !strings.HasSuffix(c.stderr.String(), "Press Enter to close.\n") {
					t.Errorf("moved to %q, ran %+v, said %q; want nothing run, held until Enter", c.chdirs, c.execs, c.stderr.String())
				}
				return
			}
			if len(c.execs) != 1 || c.execs[0].path != tt.shell || !slices.Equal(c.chdirs, []string{tt.in}) || c.stdout.String() != tt.title {
				t.Errorf("moved to %q, ran %+v, titled %q; want %s, %s, %q", c.chdirs, c.execs, c.stdout.String(), tt.in, tt.shell, tt.title)
			}
		})
	}
}

// Asking Ghostty for the focused terminal takes at most noteTimeout; the
// agent comes up regardless. The time is synctest's.
func TestAttachDoesntWaitOnGhostty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("TERM_PROGRAM", "ghostty")
		hangs := func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}
		c := &testCLI{t: t, term: true, place: locate.Place{TTY: "/dev/ttys021", App: model.TerminalGhostty}, ghostty: hangs, tmux: &fakeTmux{command: attachCommand}}
		start := time.Now()
		if code := c.run("attach", "r-00000000000f"); code != 0 || len(c.execs) != 1 || c.stderr.Len() != 0 {
			t.Fatalf("exit %d, ran %d, said %q", code, len(c.execs), c.stderr.String())
		}
		if took := time.Since(start); took != noteTimeout || len(c.tmux.noted) != 0 {
			t.Errorf("took %s, noted %+v; want %s, nothing", took, c.tmux.noted, noteTimeout)
		}
	})
}

// Inside attn's own tmux the server's switch command runs with $TMUX as
// is; inside another tmux, attn's attaches nested with $TMUX removed,
// since tmux refuses to nest otherwise.
func TestAttachInsideTmux(t *testing.T) {
	for _, tt := range []struct {
		name, tmuxEnv, owns string
		term, keepsTMUX     bool
	}{
		{"attn's", "/h/tmux/sock,1,0", "/h/tmux/sock,1,0", false, true},
		{"another", "/private/tmp/tmux-501/default,99,2", "/h/tmux/sock,1,0", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMUX", tt.tmuxEnv)
			t.Setenv("ITERM_SESSION_ID", "w0t1p0:0D5F2A6E-1111-4222-8333-944455556666")
			c := &testCLI{t: t, term: tt.term, env: []string{"HOME=/Users/test", "TMUX=" + tt.tmuxEnv}, tmux: &fakeTmux{command: attachCommand, owns: tt.owns},
				place: locate.Place{TTY: "/dev/ttys021", App: model.TerminalITerm2}}
			if code := c.run("attach", "r-00000000000f"); code != 0 {
				t.Fatalf("exit %d:\n%s", code, c.stderr.String())
			}
			if c.tmux.attached[0][1] != tt.tmuxEnv {
				t.Errorf("asked from %q, want %q", c.tmux.attached[0][1], tt.tmuxEnv)
			}
			if kept := slices.Contains(c.execs[0].env, "TMUX="+tt.tmuxEnv); kept != tt.keepsTMUX || !slices.Contains(c.execs[0].env, "HOME=/Users/test") {
				t.Errorf("env %q: TMUX kept %v, want %v", c.execs[0].env, kept, tt.keepsTMUX)
			}
			// A switch shows the run in a terminal an earlier attach noted, if any;
			// this pane isn't one.
			if noted := len(c.tmux.noted) > 0; noted == tt.keepsTMUX {
				t.Errorf("noted %+v", c.tmux.noted)
			}
		})
	}
}

func TestAttachRefused(t *testing.T) {
	ended := boardRuns()[2]
	ended.Activity = model.ActivityEnded
	for _, tt := range []struct {
		name    string
		ref     string
		tmuxEnv string
		notTerm bool
		tmux    *fakeTmux
		execErr error
		code    int
		says    string
	}{
		{"an agent attn didn't start", state.AgentID("local", "pid:1:1"), "", false, &fakeTmux{}, nil, exitFailure,
			"isn't an agent attn started (it runs where attn can't tell); attn attach opens those attn new starts"},
		{"no such agent", "a-ffffffffffff", "", false, &fakeTmux{}, nil, exitFailure, "no agent a-ffffffffffff: attn agents lists them"},
		{"no id", "", "", false, &fakeTmux{}, nil, exitUsage, `attn attach takes an agent's id (a-…), as attn agents prints it, a run id (r-…, or box/r-… on a host), or chief, not ""`},
		{"a title", "fix token refresh race", "", false, &fakeTmux{}, nil, exitUsage, "a run id (r-…, or box/r-… on a host), or chief, not \"fix token refresh race\""},
		{"not in a terminal", "r-00000000000f", "", true, &fakeTmux{command: attachCommand}, nil, exitFailure,
			"attn attach shows the agent in this terminal, and this isn't one: run it in a terminal"},
		{"in a pane of attn's tmux no terminal shows", "r-00000000000f", "/h/tmux/sock,1,3", true, &fakeTmux{attachErr: tmux.ErrNotShown, owns: "/h/tmux/sock,1,3"}, nil, exitFailure,
			"this is a pane of attn's tmux that no terminal shows, so there is none to switch to the agent: run attn attach in a terminal"},
		{"its run ended", "r-00000000000f", "", false, &fakeTmux{attachErr: fmt.Errorf("%w: r-00000000000f", tmux.ErrNoSession)}, nil, exitFailure,
			"r-00000000000f isn't running in attn's tmux: its agent has ended"},
		{"no server", "r-00000000000f", "", false, &fakeTmux{attachErr: tmux.ErrNoServer}, nil, exitFailure, "isn't running in attn's tmux"},
		{"no tmux", "r-00000000000f", "", false, &fakeTmux{attachErr: fmt.Errorf("%w: install it with brew install tmux", tmux.ErrNotInstalled)}, nil, exitFailure,
			"attn: tmux isn't installed: install it with brew install tmux"},
		{"tmux won't run", "r-00000000000f", "", false, &fakeTmux{command: attachCommand}, errors.New("exec format error"), exitFailure,
			"attn: run " + tmux38.Path + ": exec format error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMUX", tt.tmuxEnv)
			c := &testCLI{t: t, term: !tt.notTerm, tmux: tt.tmux, execErr: tt.execErr}
			startAPI(t, append(boardRuns(), ended), healthy)
			code := c.run("attach", tt.ref)
			if code != tt.code || !strings.Contains(c.stderr.String(), tt.says) {
				t.Errorf("exit %d, %q; want %d saying %q", code, c.stderr.String(), tt.code, tt.says)
			}
			if tt.execErr == nil && len(c.execs) != 0 {
				t.Errorf("ran %+v", c.execs)
			}
		})
	}
}

// backgroundRun is a background session keyed by its id, shown in the
// pane of the hosted session that handed it over (pane, a run id), or by
// no terminal attn can find ("").
func backgroundRun(job, pane string) node.Run {
	r := boardRuns()[1]
	r.Key, r.Kind, r.TTY, r.Terminal = "bg:"+job, model.KindBackground, "/dev/ttys012", ""
	r.Conversation.SessionID = job + "-0000-4000-8000-000000000012"
	if pane != "" {
		r.TTY, r.Terminal = "/dev/ttys010", model.TerminalTmux
		r.Pane = node.Pane{Key: "pid:12:12", PID: 12, SessionID: "00000000-0000-4000-8000-000000000099", RunID: pane}
	}
	return r
}

// attn attach on a background session opens the pane of attn's tmux that
// shows it, as Enter does, and marks it read; when no terminal attn can
// find shows it, it prints claude attach on its id and runs nothing.
func TestAttachABackgroundSession(t *testing.T) {
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	s := startAPI(t, []node.Run{backgroundRun("5f3e9a1c", "r-0123456789ab"), backgroundRun("6a7b8c9d", "")}, healthy)
	shown := state.AgentID("local", "bg:5f3e9a1c")
	if code := c.run("attach", shown); code != 0 {
		t.Fatalf("exit %d:\n%s", code, c.stderr.String())
	}
	if want := [][2]string{{"r-0123456789ab", ""}}; !slices.Equal(c.tmux.attached, want) || len(c.execs) != 1 {
		t.Errorf("attached %v, ran %d; want the pane's run", c.tmux.attached, len(c.execs))
	}
	if a, _ := s.State.AgentOfRun("bg:5f3e9a1c"); a.Unread {
		t.Error("attaching left the agent unread")
	}

	c = &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	unshown := state.AgentID("local", "bg:6a7b8c9d")
	want := unshown + " runs in Claude's background, and no terminal attn can find shows it: claude attach 6a7b8c9d opens it"
	if code := c.run("attach", unshown); code != exitFailure || !strings.Contains(c.stderr.String(), want) || len(c.execs) != 0 {
		t.Errorf("exit %d, %q, ran %d; want it refused saying %q", code, c.stderr.String(), len(c.execs), want)
	}
}

// attn attach marks an agent read only as tmux is about to show it.
func TestAttachLeavesAnAgentItCantShowUnread(t *testing.T) {
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{attachErr: fmt.Errorf("%w: r-0123456789ab", tmux.ErrNoSession)}}
	s := startAPI(t, append(boardRuns(), hostedFixtureRun()), healthy)
	if code := c.run("attach", state.AgentID("local", "pid:5:5")); code != exitFailure {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	if a, _ := s.State.AgentOfRun("pid:5:5"); !a.Unread {
		t.Error("the agent was marked read")
	}
}

// An agent whose process has ended has nothing to attach to.
func TestAttachToAnEndedAgent(t *testing.T) {
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: attachCommand}}
	s := startAPI(t, []node.Run{hostedFixtureRun()}, healthy)
	id := state.AgentID("local", "pid:5:5")
	if code := c.run("agent", "park", id); code != 0 {
		t.Fatalf("park: exit %d: %s", code, c.stderr.String())
	}
	s.Node.Set(node.Snapshot{Health: healthy})
	s.API.Sync()
	if code := c.run("attach", id); code != exitFailure || !strings.Contains(c.stderr.String(), id+" has ended: its process is gone") || len(c.execs) != 0 {
		t.Errorf("exit %d, %q, ran %d", code, c.stderr.String(), len(c.execs))
	}
}

// When the tmux that started the server is gone, attach says so and uses
// the one installed now.
func TestAttachSaysTheServersTmuxIsGone(t *testing.T) {
	gone := attachCommand
	gone.Gone = "/opt/homebrew/Cellar/tmux/3.7/bin/tmux"
	c := &testCLI{t: t, term: true, tmux: &fakeTmux{command: gone}}
	if code := c.run("attach", "r-00000000000f"); code != 0 || len(c.execs) != 1 {
		t.Fatalf("exit %d, ran %d", code, len(c.execs))
	}
	if want := "attn: the tmux that started attn's tmux server, /opt/homebrew/Cellar/tmux/3.7/bin/tmux, can't be used; attaching with " + tmux38.Path + "\n"; c.stderr.String() != want {
		t.Errorf("said %q, want %q", c.stderr.String(), want)
	}
}

func TestShowHostedAgent(t *testing.T) {
	c := &testCLI{t: t}
	startAPI(t, []node.Run{hostedFixtureRun()}, healthy)
	id := state.AgentID("local", "pid:5:5")
	if code := c.run("agent", "show", id); code != 0 && code != exitDegraded {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	words := strings.Join(strings.Fields(c.stdout.String()), " ")
	for _, want := range []string{"terminal attn's tmux, /dev/ttys010 attach attn attach " + id + " (run r-0123456789ab) host"} {
		if !strings.Contains(words, want) {
			t.Errorf("no %q in:\n%s", want, c.stdout.String())
		}
	}
}

// attn doctor checks the tmux attn new uses (saying how to install or
// upgrade it) and attn's tmux server.
func TestDoctorOnTmux(t *testing.T) {
	running := tmux.Listing{PID: 4242, Version: "3.8", Client: tmux.Client{Path: tmux38.Path}, Sessions: []tmux.Session{{ID: "r-1", PID: 1}, {ID: "r-2", PID: 2}}}
	older := running
	older.Version = "3.7"
	gone := running
	gone.Client.Gone = "/opt/homebrew/Cellar/tmux/3.7/bin/tmux"
	for _, tt := range []struct {
		name string
		tmux *fakeTmux
		want []string
	}{
		{"installed, no server", &fakeTmux{binary: tmux38, listErr: tmux.ErrNoServer}, []string{
			"✓ tmux         tmux 3.8, /opt/homebrew/Cellar/tmux/3.8/bin/tmux, for the agents attn new starts",
			"✓ hosted       attn's tmux server isn't running; attn new starts it",
		}},
		{"not installed", &fakeTmux{findErr: fmt.Errorf("%w: attn runs agents in tmux 3.5 or later; install it with brew install tmux", tmux.ErrNotInstalled), listErr: tmux.ErrNoServer}, []string{
			"! tmux         tmux isn't installed: attn runs agents in tmux 3.5 or later; install it with brew install tmux",
		}},
		{"too old", &fakeTmux{findErr: fmt.Errorf("%w: /usr/local/Cellar/tmux/3.4/bin/tmux is tmux 3.4; attn needs 3.5 or later: upgrade it with brew upgrade tmux", tmux.ErrTooOld), listErr: tmux.ErrNoServer}, []string{
			"! tmux         tmux is too old: /usr/local/Cellar/tmux/3.4/bin/tmux is tmux 3.4; attn needs 3.5 or later: upgrade it with brew upgrade tmux",
		}},
		{"a server", &fakeTmux{binary: tmux38, listing: running}, []string{
			"✓ hosted       attn's tmux server, pid 4242, tmux 3.8: 2 agents",
		}},
		{"a server of an older tmux", &fakeTmux{binary: tmux38, listing: older}, []string{
			"✓ hosted       attn's tmux server, pid 4242, tmux 3.7: 2 agents; it keeps tmux 3.7 until its agents have ended, when the next attn new starts 3.8",
		}},
		{"a server whose tmux is gone", &fakeTmux{binary: tmux38, listing: gone}, []string{
			"! hosted       attn's tmux server, pid 4242, tmux 3.8: 2 agents. The tmux that started it, /opt/homebrew/Cellar/tmux/3.7/bin/tmux, can't be used",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := hooksCLI(t, installed(t))
			c.tmux = tt.tmux
			if code := c.run("doctor"); code != 0 {
				t.Errorf("exit %d: tmux problems are warnings", code)
			}
			for _, want := range tt.want {
				if !strings.Contains(c.stdout.String(), want) {
					t.Errorf("no %q in:\n%s", want, c.stdout.String())
				}
			}
		})
	}
}

// attn attach on an agent attn started on a host becomes ssh -t there,
// running attn attach on its run there (--board from the board, with
// --synced as given, and ssh drawing on the terminal), the agent marked read first;
// by its agent's id or its run id named after the host. A host that isn't answering is refused before ssh.
func TestAttachOnAHost(t *testing.T) {
	fleet := &vmFleet{vm: model.HostConnected}
	r := boardRuns()[1]
	r.Key, r.Host, r.RunID = node.OnHost("vm", "pid:5:5"), "vm", "vm/r-0123456789ab"
	n := apitest.NewNode(node.Snapshot{Runs: []node.Run{r}, Health: healthy, Hosts: []node.Host{{Name: "vm", Answering: true, Harnesses: []string{"claude"}}}})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	if err := os.WriteFile(filepath.Join(s.Home, "config.yaml"), []byte("hosts:\n  vm:\n    ssh: dev@vm.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := state.AgentID("vm", r.Key)
	ssh := func(args ...string) []string {
		return append([]string{"/usr/bin/ssh", "-t", "--", "dev@vm.example", "attn", "attach"}, args...)
	}
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"attach", id}, ssh("r-0123456789ab")},
		{[]string{"attach", "--board", id}, ssh("--board", "r-0123456789ab")},
		{[]string{"attach", "--board", "--synced", id}, ssh("--board", "--synced", "r-0123456789ab")},
		{[]string{"attach", "--board", "--synced", "vm/r-0123456789ab"}, ssh("--board", "--synced", "r-0123456789ab")},
		{[]string{"attach", "vm/r-0123456789ab"}, ssh("r-0123456789ab")},
	} {
		cli := &testCLI{t: t, term: true, side: newFakeSide(), fleet: fleet}
		if code := cli.run(c.args...); code != 0 || len(cli.execs) != 1 || !slices.Equal(cli.execs[0].argv, c.want) {
			t.Errorf("attn %q: exit %d, ran %+v\n%s", c.args, code, cli.execs, cli.stderr.String())
		}
		// From the board, whose stdout is its own pipe, ssh draws on the
		// terminal it hands over as stdin.
		if board := slices.Contains(c.args, "--board"); (cli.drawnOnStdin == 1) != board {
			t.Errorf("attn %q gave ssh the terminal %d times, want it from the board alone", c.args, cli.drawnOnStdin)
		}
	}
	if a, ok := s.State.AgentOfRun(r.Key); !ok || a.Unread {
		t.Errorf("the vm's agent after attaching: %+v, %v; want it read", a, ok)
	}
	fleet.set(model.HostOffline)
	cli := &testCLI{t: t, term: true, side: newFakeSide(), fleet: fleet}
	if code := cli.run("attach", id); code == 0 || !strings.Contains(cli.stderr.String(), "vm offline since") || len(cli.execs) != 0 {
		t.Errorf("offline: exit %d, %s, ran %+v", code, cli.stderr.String(), cli.execs)
	}
}

// attn attach takes a run id named after a host (box/r-…) as attn makes
// them, and nothing else that names a host.
func TestAHostRunID(t *testing.T) {
	for id, ok := range map[string]bool{
		"box/r-0123456789ab": true, "lab-2/r-0123456789ab": true,
		"Box/r-0123456789ab": false, "box/r-0123": false, "box/../r-0123456789ab": false, "/r-0123456789ab": false,
		"box/a-0123456789ab": false, "box/r-0123456789ab/x": false,
	} {
		if got := hostRunPattern.MatchString(id); got != ok {
			t.Errorf("%q: %v, want %v", id, got, ok)
		}
	}
}

// On a host, attn attach takes TERM as it is where the host's terminfo
// describes it (TERMINFO, ~/.terminfo, TERMINFO_DIRS, then the system's,
// by letter or its hex), and xterm-256color where it doesn't, saying which
// it replaced.
func TestTermFallback(t *testing.T) {
	info, home := t.TempDir(), t.TempDir()
	for _, path := range []string{filepath.Join(info, "x", "xterm-ghostty"), filepath.Join(home, ".terminfo", "61", "alacritty")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"HOME=" + home, "TERMINFO_DIRS=" + info + ":"}
	for term, want := range map[string]bool{"xterm-ghostty": true, "alacritty": true, "xterm-attn-e2e": false, "../x": false} {
		if got := hasTerminfo(term, env); got != want {
			t.Errorf("%s: %v, want %v", term, got, want)
		}
	}
	got, from := knownTerm([]string{"HOME=/h", "TERM=xterm-attn-e2e"}, func(string) bool { return false })
	if from != "xterm-attn-e2e" || !slices.Equal(got, []string{"HOME=/h", "TERM=xterm-256color"}) {
		t.Errorf("an unknown TERM: %q, %q", got, from)
	}
	if got, from := knownTerm([]string{"TERM=xterm-ghostty"}, func(string) bool { return true }); from != "" || !slices.Equal(got, []string{"TERM=xterm-ghostty"}) {
		t.Errorf("a known TERM: %q, %q", got, from)
	}
}
