// Package terminal brings agents' tabs to the front, and opens hosted
// agents in tabs and splits.
//
// The node locates each run (internal/terminal/locate: its controlling
// terminal, and the terminal app its process ancestry leads to), and the
// API serves that, with the app's tab id where the run's hooks name it
// (iTerm2's session, Rex's pane). The board focuses a tab through that
// app's adapter (iterm2 and ghostty script it with osascript, one script
// per request; rex runs Rex's CLI): by tab id first, which the app
// addresses at once, else by searching every tab in one request, keeping
// the id it found (Tabs). A hosted agent is open in at most one place: the
// board finds the terminal attached to its run, by the tab attn attach
// recorded with the run, or opens one in its own terminal, a tab or the
// single split beside the board (Here), each running attn (Command). The
// board, not the daemon, runs the adapters, because macOS grants
// permission to control another app to the terminal the board runs in.
package terminal

import (
	"context"
	"errors"
	"sync"

	"github.com/samsar/attn/internal/model"
)

// Errors Focus returns when it can't bring an agent's tab to the front,
// each wrapped with what failed. The board falls back to saying where the
// agent is.
var (
	// ErrRunEnded means the agent's process is gone, so it has no tab.
	ErrRunEnded = errors.New("its run has ended")
	// ErrUnsupported means attn can't focus tabs in the agent's terminal
	// (tmux, Terminal.app, VS Code…), or can't tell which one it is.
	ErrUnsupported = errors.New("attn can't focus tabs in its terminal")
	// ErrNotFound means no tab of the terminal app shows the agent.
	ErrNotFound = errors.New("no tab shows it")
	// ErrNotShown means no terminal shows a hosted agent: no client of
	// attn's tmux is attached to its run.
	ErrNotShown = errors.New("no terminal shows it")
	// ErrShownElsewhere means only terminals attn can't bring to the front
	// (another app, over ssh) show a hosted agent, and since an agent is
	// open in one place at most, going there is up to the user.
	ErrShownElsewhere = errors.New("it's open in a terminal attn can't bring to the front")
	// ErrInSplit means the split beside the board shows a hosted agent,
	// which Enter zooms (showing it in the board's own terminal, then the
	// split again once back) rather than bringing the split to the front.
	ErrInSplit = errors.New("it's in the split beside the board")
	// ErrShownNotFocused means b put a hosted agent in the split beside
	// the board, or found it there, but couldn't bring the split to the
	// front; it wraps why. The agent is in the split regardless, so
	// opening it elsewhere would only take it from there.
	ErrShownNotFocused = errors.New("it's in the split beside the board, which attn couldn't bring to the front")
	// ErrAmbiguous means several tabs could show the agent, and attn won't
	// guess.
	ErrAmbiguous = errors.New("several tabs could show it")
	// ErrNotPermitted means macOS didn't let attn control the terminal app
	// (Automation, under Privacy & Security; error -1743).
	ErrNotPermitted = errors.New("not permitted to control the app")
	// ErrRemoteControlOff means the app focused the agent's tab within its
	// session but won't bring that session to the front: Rex refuses such
	// actions from attn while its Remote Control is off (Settings, under
	// Rex Server). The tab is still focused, in front wherever the app
	// shows its session.
	ErrRemoteControlOff = errors.New("the app takes no actions from attn: its Remote Control is off")
	// ErrAppClosed means the app's server focused the agent's tab within
	// its session, but the app isn't open to show it: Rex's server keeps
	// running after its app quits. The tab is still focused for when the
	// app opens.
	ErrAppClosed = errors.New("the app isn't open")
	// ErrWindowBehind means the agent's tab is in front of its window, but the
	// desktop didn't bring that window forward (Windowed).
	ErrWindowBehind = errors.New("its window stayed behind")
	// ErrNotListening means the app takes commands only once its own settings
	// say so: kitty, with no listen_on in kitty.conf.
	ErrNotListening = errors.New("the app takes no commands: its settings don't let it")
	// ErrNotRaised means the app brought the agent's tab to the front of its
	// window, but has no way to bring that window forward: WezTerm, for a
	// window other than the board's.
	ErrNotRaised = errors.New("the app can't bring that window forward")
	// ErrFailed means asking the terminal app failed otherwise: it didn't
	// answer in time, or gave an unexpected answer.
	ErrFailed = errors.New("couldn't ask the app")
	// ErrCantOpen means the board's terminal can't open tabs or splits for
	// attn: attn doesn't drive it (tmux, Terminal.app, VS Code…), attn can't tell which it is, or Rex's server isn't running.
	ErrCantOpen = errors.New("attn can't open tabs or splits in the terminal it runs in")
	// ErrPath means attn's own path holds something a command line would
	// read as more than a path (a space, a quote), so no tab can run it as
	// is.
	ErrPath = errors.New("attn's path can't go on a terminal's command line as it is")
	// ErrNoFolder means the agent's folder is gone or unknown, so no shell
	// opens in it.
	ErrNoFolder = errors.New("its folder is gone")
	// ErrTmuxStuck means attn's tmux didn't say in time which terminals
	// show an agent's run: its server is stopped or swamped. attn attach
	// would wait on it too.
	ErrTmuxStuck = errors.New("attn's tmux didn't answer")
)

// Ref is what finds an agent's tab: its run's controlling terminal, its
// working directory, its title and the title's source, and the app's tab
// id when attn knows it.
type Ref struct {
	TTY         string
	Cwd         string
	Title       string
	TitleSource model.TitleSource
	// Harness is the agent's, which Title is from.
	Harness string
	// ID names the tab as its app does: iTerm2's session id or Rex's pane
	// (model.RexPane), as the run's hooks or attn attach reported it;
	// Ghostty's terminal id, for one attn opened or found before; Rex's
	// pane, for one attn opened. A script addresses the tab by it in one
	// request, where a search reads every tab, and falls back to the rest
	// only when the app has no such tab. It is opaque, and reaches a
	// script only as an argument, never in its source.
	ID string
}

// refOf returns the Ref that finds a's tab. Claude titles its terminal
// with its own session title, never one the user or the chief gave the
// agent.
func refOf(a model.Agent) Ref {
	title, source := a.Title, a.TitleSource
	if source.Given() {
		title, source = a.SessionTitle, a.SessionTitleSource
	}
	return Ref{TTY: a.TTY, Cwd: a.Cwd, Title: title, TitleSource: source, Harness: a.Harness, ID: a.TerminalID}
}

// Terminal focuses agents' tabs in one terminal app.
type Terminal interface {
	// CanFocus reports whether ref has what the app finds tabs by. For a
	// ref without it, Focus fails with ErrNotFound without asking the
	// app.
	CanFocus(ref Ref) bool
	// Focus brings the tab showing the agent at ref to the front, with
	// its app: the tab with ref's id, else the one the rest of ref finds.
	// It returns the app's id for the focused tab, or "" if it read none.
	Focus(ctx context.Context, ref Ref) (string, error)
}

// TTYFinder is a Terminal that finds any of its terminals by tty alone, one
// attn didn't open too, so Here needs no ids kept for it.
type TTYFinder interface {
	Terminal
	FindsByTTY()
}

// Opener opens tabs in one terminal app, each running attn itself (cmd),
// never anything from an agent's title or folder.
type Opener interface {
	// OpenTab opens a tab running cmd in the window of the board, whose
	// own terminal is board, and brings it to the front. It returns the
	// Ref that finds the tab again.
	OpenTab(ctx context.Context, board Ref, cmd Command) (Ref, error)
}

// Splitter is an Opener whose app opens splits too, which Ghostty on Linux
// doesn't.
type Splitter interface {
	Opener
	// Split splits the board's own pane, at board, running cmd in the new
	// pane beside it, which it focuses. It returns the Ref that finds the
	// pane again.
	Split(ctx context.Context, board Ref, cmd Command) (Ref, error)
}

// WindowOpener is an Opener whose app can't split, and opens a window instead,
// which the desktop places as it does any: on a tiling one beside the board's.
// Ghostty on Linux is one.
type WindowOpener interface {
	Opener
	// OpenWindow opens a window running cmd, in the app the board at board
	// runs in, and returns the Ref that finds it again.
	OpenWindow(ctx context.Context, board Ref, cmd Command) (Ref, error)
}

// Openers are the terminal apps attn opens tabs in, and splits or windows
// beside the board where one is a Splitter or a WindowOpener, keyed by terminal.
type Openers map[model.Terminal]Opener

// Apps are the terminal apps attn can focus agents in, keyed by
// terminal.
type Apps map[model.Terminal]Terminal

// Tabs brings agents' tabs to the front in their terminal apps and, while
// the board runs, remembers per run the tab id each app returned, so the
// next focus addresses that tab at once where the first may have searched
// every tab (Ghostty by tty, or in 1.3.x by folder and title; iTerm2 by
// tty when the hooks named no session or a stale one). It is safe for
// concurrent use, since the board calls it from its commands.
type Tabs struct {
	apps Apps

	mu    sync.Mutex
	found map[run]string
}

// maxFound bounds the tabs Tabs remembers; past it, it forgets them all,
// as a reopened board would, and finds each again next time.
const maxFound = 512

// run names an agent's live run: its agent and process. A run keeps its
// tab for life; a new run of the agent is in another.
type run struct {
	agent string
	pid   int
}

// NewTabs returns Tabs over apps, remembering no tab yet.
func NewTabs(apps Apps) *Tabs { return &Tabs{apps: apps, found: map[run]string{}} }

// CanFocus reports whether Focus can look for a's tab: its run is live,
// in a scriptable terminal app that can find a tab from what attn knows
// of a.
func (t *Tabs) CanFocus(a model.Agent) bool {
	app, ok := t.apps[a.Terminal]
	return ok && live(a) && app.CanFocus(t.refOf(a))
}

// Focus brings a's tab to the front in its run's terminal app, by the id
// Focus found before, else the one the run's hooks gave, falling back to
// the rest of the Ref when the app has no tab with that id. It remembers
// the app's id for the focused tab, and forgets one the app no longer
// has.
func (t *Tabs) Focus(ctx context.Context, a model.Agent) error {
	if !live(a) {
		return ErrRunEnded
	}
	app, ok := t.apps[a.Terminal]
	if !ok {
		return ErrUnsupported
	}
	id, err := app.Focus(ctx, t.refOf(a))
	t.keep(a, id, err)
	return err
}

// refOf returns a's Ref, with the id Focus found it by before.
func (t *Tabs) refOf(a model.Agent) Ref {
	ref := refOf(a)
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.found[run{a.ID, a.PID}]; ok {
		ref.ID = id
	}
	return ref
}

// inFront reports whether err, of focusing a tab, leaves the tab found: it is in
// front where its app has it, though the app may not have come forward.
func inFront(err error) bool {
	return err == nil || errors.Is(err, ErrRemoteControlOff) || errors.Is(err, ErrAppClosed) || errors.Is(err, ErrNotRaised) || errors.Is(err, ErrWindowBehind)
}

// keep records how focusing a's tab went: the id it was found by, kept
// whether or not the app then came forward (inFront), or forgotten after a
// search that found no tab, or several.
func (t *Tabs) keep(a model.Agent, id string, err error) {
	if a.PID <= 0 {
		return // no process to tell this run from the agent's next
	}
	key := run{a.ID, a.PID}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case id != "" && inFront(err):
		if len(t.found) >= maxFound {
			clear(t.found)
		}
		t.found[key] = id
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrAmbiguous):
		delete(t.found, key)
	}
}

// live reports whether a's run is still going.
func live(a model.Agent) bool {
	return a.Activity != model.ActivityEnded
}
