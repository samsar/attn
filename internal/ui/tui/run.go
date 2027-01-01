package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/desktop"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/ghostty"
	"github.com/samsar/attn/internal/terminal/iterm2"
	"github.com/samsar/attn/internal/terminal/kitty"
	"github.com/samsar/attn/internal/terminal/locate"
	"github.com/samsar/attn/internal/terminal/rex"
	"github.com/samsar/attn/internal/terminal/wezterm"
)

// ErrRestore means the board ended but couldn't restore the terminal's
// settings, leaving it misbehaving until `stty sane`. It is reported however
// the board ended, a signal included.
var ErrRestore = errors.New("restore the terminal's settings (run stty sane)")

// Options are what the board is given beside the daemon.
type Options struct {
	// Outdated reports whether the daemon runs a newer attn, in which case the
	// board asks to be reopened; nil means never.
	Outdated func(model.DaemonInfo) bool
	// Here is the board's terminal, which opens attn-hosted agents, and Focus
	// brings agents' tabs to the front.
	Here  Opener
	Focus Focuser
	// Attn runs this attn's commands, which add and change hosts; one still
	// running as the board ends is cut off, saying on stderr where it left its
	// host.
	Attn RunAttn
	// Setup is attn's setup, which the board opens on where SetUp is set.
	Setup Setup
	SetUp bool
	// Reopens has a board whose file was upgraded end with a ReopenError once
	// you leave it alone, and At is where the one before it stood.
	Reopens bool
	At      Place
	// Started is where an earlier board last started an agent, and KeepStart
	// keeps where this one does, for the next.
	Started   Start
	KeepStart func(Start) error
}

// Run shows the board in the terminal until the user quits or ctx ends, or it
// is to open again (ReopenError).
func Run(ctx context.Context, c *client.Client, o Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := newModel(ctx, c, o.Focus, o.Here, time.Now)
	m.outdated, m.browse, m.runs.attn = o.Outdated, openURL, o.Attn
	m.setup.of, m.setup.open, m.leadsNew = o.Setup, o.SetUp, runtime.GOOS != "darwin"
	m.started, m.keepsStart = o.Started, o.KeepStart
	var again Place
	if m.renews.at = o.At; o.Reopens {
		m.renews.again = &again
	}
	// Without a home dir, the new agent folder picker shows full paths and
	// doesn't accept ~.
	m.homeDir, _ = os.UserHomeDir()
	m.out = newScreen(os.Stdout)
	p := tea.NewProgram(m, tea.WithContext(ctx), tea.WithInput(os.Stdin), tea.WithOutput(m.out), tea.WithEnvironment(takeResumeToken()))
	go watch(ctx, streams(c), p.Send, time.Now)
	err := withTabsExpanded(ttyModes{get: term.GetState, set: term.SetState}, os.Stdin.Fd(), os.Stderr, func() error {
		return runBoard(ctx, p, m.out)
	})
	if err == nil && ctx.Err() == nil && again != (Place{}) {
		return &ReopenError{again}
	}
	return errors.Join(err, m.runs.cutOff(func(words string) { fmt.Fprintln(os.Stderr, "attn: "+words) }))
}

// runBoard runs p until it ends, with the terminal's titles pushed on its
// title stack meanwhile (title.go), then restores what Bubble Tea doesn't,
// however it ended. Ending with ctx means a signal, not a failure.
func runBoard(ctx context.Context, p *tea.Program, out io.Writer) error {
	if _, err := io.WriteString(out, pushTitle); err != nil {
		return fmt.Errorf("keep the terminal's titles: %w", err)
	}
	final, err := p.Run()
	switch {
	case ctx.Err() != nil:
		err = nil
	case err != nil:
		err = fmt.Errorf("run the board: %w", err)
	}
	return errors.Join(err, putTerminalBack(out, final))
}

// putBacker is a board that can say what restores its terminal after it
// ends: the board, or a test's wrapper around it.
type putBacker interface{ putBack() string }

// putBack is what restores the terminal settings the board changed that
// Bubble Tea doesn't restore: the scheme notices (scheme.go), alternate
// scroll mode (wheel.go), the tab status (tabstatus.go), any open
// synchronized update (screen.go), and the title (title.go).
func (m Model) putBack() string {
	return m.termBg.off() + m.scroll.restore() + m.clearTabStatus() + m.endHold() + m.untitle()
}

// putTerminalBack writes final's putBack to out, then pops the titles
// runBoard pushed. Without a board (after a panic) it resets everything the
// board may have set; a terminal that never answered the status probe or
// reported synchronized updates ignores those resets just as it ignored the
// probe.
func putTerminalBack(out io.Writer, final tea.Model) error {
	seq := ansi.ResetModeLightDark + ansi.ResetMode(modeAltScroll) + ansi.ClearProgramStatus + ansi.ResetModeSynchronizedOutput + ansi.SetIconNameWindowTitle("")
	if b, ok := final.(putBacker); ok {
		seq = b.putBack()
	}
	if _, err := io.WriteString(out, seq+popTitle); err != nil {
		return fmt.Errorf("put back the terminal's notices, alternate scroll mode, tab status, updates and titles: %w", err)
	}
	return nil
}

// driver is a terminal app attn drives: it focuses agents' tabs there, and
// opens tabs, and splits where it is a terminal.Splitter.
type driver interface {
	terminal.Terminal
	terminal.Opener
}

// drivers are the terminal apps attn drives from a board at place, Rex through
// r, and the board's own window or pane of kitty's or WezTerm's, "" elsewhere.
// iTerm2 and Ghostty are scripted on macOS; Ghostty on Linux is asked over the
// session bus.
func drivers(r rex.Terminal, place locate.Place, getenv func(string) string) (map[model.Terminal]driver, string) {
	var pane string
	if place.App == model.TerminalKitty || place.App == model.TerminalWezTerm {
		if id := model.TerminalIDIn(getenv); place.App.NamesTab(id) {
			pane = id
		}
	}
	own := func(app model.Terminal) string {
		if place.App != app {
			return ""
		}
		return pane
	}
	kittyCLI := terminal.FindCLI("kitten", exec.LookPath, "/Applications/kitty.app/Contents/MacOS/kitten")
	weztermCLI := terminal.FindCLI("wezterm", exec.LookPath, "/Applications/WezTerm.app/Contents/MacOS/wezterm")
	all := map[model.Terminal]driver{
		model.TerminalRex: r,
		model.TerminalKitty: kitty.New(kitty.Config{
			Run: terminal.RunCLI(kittyCLI), TTYOf: locate.TTY, Board: own(model.TerminalKitty), Listen: getenv("KITTY_LISTEN_ON"),
		}),
		model.TerminalWezTerm: wezterm.New(wezterm.Config{
			Run: terminal.RunCLI(weztermCLI), Board: own(model.TerminalWezTerm), Dir: wezterm.Dir(getenv),
		}),
	}
	if terminal.Scriptable {
		all[model.TerminalITerm2] = iterm2.New(terminal.Osascript)
		all[model.TerminalGhostty] = ghostty.New(terminal.Osascript)
	} else {
		all[model.TerminalGhostty] = linuxGhostty(getenv)
	}
	return all, pane
}

// linuxGhostty is the adapter for Ghostty on Linux. Its command is the one
// beside the Ghostty the board runs in, where that says so, else on PATH.
func linuxGhostty(getenv func(string) string) ghostty.Linux {
	cli := terminal.FindCLI("ghostty", exec.LookPath, filepath.Join(getenv("GHOSTTY_BIN_DIR"), "ghostty"))
	const bus = "DBUS_SESSION_BUS_ADDRESS"
	var env []string
	if address := getenv(bus); address != "" {
		env = append(env, bus+"="+address)
	}
	return ghostty.NewLinux(ghostty.LinuxConfig{
		Bus: ghostty.SessionBus{}, Run: terminal.RunCLI(cli), Env: env,
		Surface: func(pid int, tty string) (string, error) { return locate.ChildVar(pid, tty, ghostty.SurfaceVar) },
	})
}

// windowed is app as the board focuses agents in it: Ghostty on Linux with its
// windows brought forward too, where the desktop is one attn knows, Hyprland,
// and app itself elsewhere.
func windowed(app driver, getenv func(string) string) terminal.Terminal {
	l, ok := app.(ghostty.Linux)
	instance := getenv(desktop.HyprlandVar)
	if !ok || instance == "" {
		return app
	}
	return terminal.Windowed{
		Terminal: l,
		Desktop: desktop.Hyprland{
			Run: terminal.RunCLI(terminal.FindCLI("hyprctl", exec.LookPath)),
			Env: []string{desktop.HyprlandVar + "=" + instance},
		},
		ProcessOn: func(tty string) (int, error) { return locate.ProcessOn(model.TerminalGhostty, tty) },
	}
}

// opensNothing reports whether app can't open tabs for a board at place, though
// it focuses them: Ghostty on Linux, where the board's isn't the one that
// answers on the session bus. Asked once, as the board starts, since that
// doesn't change while the board's Ghostty runs.
func opensNothing(app driver, place locate.Place) bool {
	l, ok := app.(ghostty.Linux)
	return ok && (place.App != model.TerminalGhostty || !l.Drives(context.Background(), place.TTY))
}

// rexAt is the Rex adapter for a board at place, and the board's own Rex
// pane. Inside Rex, the pane is the one REX_SESSION and REX_BLOCK name, where
// tabs and splits open beside, with the CLI in REX_BIN_DIR; elsewhere there
// is no pane and the CLI is at rex.Path. Panes are found by their process's
// tty, without walking its ancestors.
func rexAt(place locate.Place, getenv func(string) string) (rex.Terminal, string) {
	inRex := place.App == model.TerminalRex
	var board string
	if inRex {
		board = model.RexPane(getenv("REX_SESSION"), getenv("REX_BLOCK"))
	}
	cli := rex.CLI{Path: rex.Path(inRex, getenv, exec.LookPath)}
	return rex.New(rex.Config{Run: cli.Run, TTYOf: locate.TTY, Board: board, Activate: rex.Activate}), board
}

// Tabs focuses the terminal tabs of agents attn adopted, using here to focus
// terminals showing a hosted agent.
func Tabs(here *terminal.Here) Focuser { return terminal.NewTabs(here.Focus) }

// RexWindow is the Rex window (tab) containing pane, as Rex reports it now;
// attn attach records it as its tab. It uses the CLI in REX_BIN_DIR, since
// only a process descended from Rex asks. Only this package talks to
// terminal apps.
func RexWindow(ctx context.Context, pane string) (string, error) {
	cli := rex.CLI{Path: rex.Path(true, os.Getenv, exec.LookPath)}
	return rex.New(rex.Config{Run: cli.Run}).Window(ctx, pane)
}

// GhosttyTab is Ghostty's id for the terminal you are typing in (the focused
// one in its front window), which attn attach records so the board can find
// it: Ghostty puts no id in a terminal's environment. Only this package
// scripts terminal apps. It is "" on Linux, where a terminal is found by its tty.
func GhosttyTab(ctx context.Context) (string, error) {
	if !terminal.Scriptable {
		return "", nil
	}
	return ghostty.New(terminal.Osascript).Current(ctx)
}

// Here is the terminal this board runs in, as where reports it (app and
// tty). It shows attn-hosted agents in place of the board, opens them in tabs
// and its split by running attn at path attn (with ATTN_HOME=home when set),
// finds and focuses the terminals showing a run through attn's tmux and
// where, and runs attn attach in the tab a session moved into attn's tmux
// left, once shells reports its shell back at the prompt. inAttnTmux means
// the board runs in a pane of attn's tmux, which shows no agent in its
// place; getenv reads the environment for Rex's pane (rexAt). Without a path
// to attn, nothing is shown or opened in place: Enter says how to open an
// agent but still focuses a terminal showing it. If attn can't place the
// board, it opens no tabs or splits.
func Here(attn, home string, tm terminal.Tmux, where func(pid int) (locate.Place, error), shells locate.Shells, inAttnTmux bool, getenv func(string) string) *terminal.Here {
	place, placeErr := where(os.Getpid())
	rexApp, pane := rexAt(place, getenv)
	apps, own := drivers(rexApp, place, getenv)
	if pane == "" {
		pane = own
	}
	focus, open := terminal.Apps{}, terminal.Openers{}
	for name, app := range apps {
		focus[name] = windowed(app, getenv)
		if !opensNothing(app, place) {
			open[name] = app
		}
	}
	h := &terminal.Here{Focus: focus, Tmux: tm, Locate: where, Shells: shells}
	if attn == "" {
		return h
	}
	h.Attn, h.Home, h.InAttnTmux = attn, home, inAttnTmux
	if placeErr != nil {
		return h
	}
	h.Place, h.Pane = place, pane
	h.Open = open
	return h
}

// ttyModes reads and sets a terminal's modes: x/term's functions, or a
// test's.
type ttyModes struct {
	get func(fd uintptr) (*term.State, error)
	set func(fd uintptr, s *term.State) error
}

// withTabsExpanded runs run with fd marked as expanding tabs, which stops
// Bubble Tea from moving the cursor with tab characters. Bubble Tea assumes
// stops every 8 columns across the width, but sets them (DECST8C) only at
// start, and iTerm2 only up to the width at that moment; once the window
// grows, a tab past the old width jumps to the last column and later output
// wraps into the next row. Raw mode disables output processing, so the
// terminal expands nothing.
//
// A non-terminal fd is left alone: Bubble Tea uses no raw mode or tabs on
// it. If the modes can't be set, the board still runs, with a warning on
// stderr. A failure to restore the terminal is always reported.
func withTabsExpanded(modes ttyModes, fd uintptr, stderr io.Writer, run func() error) error {
	saved, err := modes.get(fd)
	if err != nil {
		return run()
	}
	expanding := *saved
	expanding.Oflag = expanding.Oflag&^unix.TABDLY | unix.TAB3
	if err := modes.set(fd, &expanding); err != nil {
		fmt.Fprintf(stderr, "attn: can't mark the terminal as expanding tabs (%v); the board may leave stray characters once its window grows\n", err) //nolint:errcheck // stderr is the process's own: a failed write has no one left to report to
		return run()
	}
	err = run()
	if rerr := modes.set(fd, saved); rerr != nil {
		err = errors.Join(err, fmt.Errorf("%w: %w", ErrRestore, rerr))
	}
	return err
}

// Frame is what a snapshot shows: the board; Archived when Archived is set;
// or an agent's view when Agent is set. The agent view shows its Overview
// (with Card, Facts or FactsError, and Process when set), or the tab whose
// data is set: Transcript, Conversations, Events or Work (Background). Keys
// default to the defaults.
type Frame struct {
	Board         model.Board
	Status        model.Status
	Usage         model.Usage
	Actions       []model.Action
	Keys          *model.KeyMap
	Archived      *model.Archived
	Agent         *model.AgentDetail
	Card          *model.Card
	Facts         *model.Facts
	FactsError    string
	Process       *model.Process
	Transcript    *model.Transcript
	Conversations *model.Conversations
	Events        *model.AgentEvents
	Work          *model.Work
	// Chief is the chief's desk, nil for a daemon that hosts none, with its
	// open Proposals.
	Chief     *model.Chief
	Proposals []model.Proposal
}

// macApps are the terminal apps a board on the Mac focuses tabs in, able to
// say which tabs they find, and to ask no app.
func macApps() terminal.Apps {
	return terminal.Apps{model.TerminalITerm2: iterm2.Terminal{}, model.TerminalGhostty: ghostty.Terminal{}, model.TerminalRex: rex.Terminal{}}
}

// Snapshot renders one frame at w×h as of now, without ANSI styling, for
// checking the board without a terminal. Nothing is fetched.
func Snapshot(f Frame, w, h int, now time.Time) string {
	m := Model{focus: terminal.NewTabs(macApps()), here: &terminal.Here{}, clock: func() time.Time { return now }, pal: darkPalette(), now: now, actions: cleanActions(f.Actions)}
	m.takeKeys(f.Keys)
	if f.Keys != nil {
		m.takeView(f.Keys.View)
	}
	if f.Chief != nil {
		m.chief = cleanChief(*f.Chief)
		m.takeProposals(&proposalsMsg{proposals: model.Proposals{Proposals: f.Proposals}})
	}
	m.setData(&f.Board, f.Status, &f.Usage, now)
	if f.Archived != nil {
		m.archived = archivedView{open: true, search: search{box: newField(f.Archived.Search, maxSearchRunes)}}
		m.onArchived(archivedMsg{search: f.Archived.Search, list: *f.Archived})
	}
	if f.Agent != nil {
		id := f.Agent.Agent.ID
		m.open = agentView{id: id, transcript: m.newTranscript(id, "")}
		m.onAgent(agentMsg{id: id, detail: *f.Agent})
		if f.Card != nil {
			msg := cardMsg{id: id, gen: m.open.gen, card: *f.Card, first: true, cardAsked: true, factsAsked: true}
			if f.Facts != nil {
				msg.facts = *f.Facts
			} else {
				msg.factsErr = errors.New(f.FactsError)
			}
			m.onCard(msg)
		}
		if f.Process != nil {
			m.onProcess(processMsg{id: id, gen: m.open.gen, p: *f.Process})
		}
		switch {
		case f.Transcript != nil:
			m.open.tab = tabTranscript
			if t := cleanTranscript(*f.Transcript); t.Missing {
				m.open.transcript.loaded, m.open.transcript.missing = true, true
			} else {
				m.open.transcript.reset(t)
			}
		case f.Conversations != nil:
			m.open.tab = tabConversations
			m.onConversations(conversationsMsg{agent: id, cs: *f.Conversations})
		case f.Events != nil:
			m.open.tab = tabEvents
			m.onEvents(eventsMsg{agent: id, page: *f.Events})
		case f.Work != nil:
			m.open.tab = tabBackground
			m.onWork(workMsg{agent: id, gen: m.open.gen, w: *f.Work})
		}
	}
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return ansi.Strip(next.(Model).render())
}

// Edit runs argv, your editor on a file, in the terminal attn runs in, as the
// board does: ctrl+c there is the editor's alone.
func Edit(ctx context.Context, argv []string) error {
	h := terminal.NewEditor(ctx, argv)
	h.SetStdin(os.Stdin)
	h.SetStdout(os.Stdout)
	h.SetStderr(os.Stderr)
	return h.Run()
}
