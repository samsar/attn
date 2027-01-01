package terminal

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
)

// Tmux is attn's tmux server (internal/runtime/tmux), or a test fake: the
// terminals showing its runs, and switching one to another run.
type Tmux interface {
	// Viewers lists the terminals showing a run, and Clients those
	// showing any run, each with the run it shows.
	Viewers(ctx context.Context, run string) ([]tmux.Viewer, error)
	Clients(ctx context.Context) ([]tmux.Viewer, error)
	// Move switches a terminal showing one run to run, in place,
	// detaching any other terminal showing run, with its status line as
	// setting and view have it.
	Move(ctx context.Context, v tmux.Viewer, run string, setting model.StatusLine, view model.View) error
	// Title is what a run titles its terminal now, which the window showing
	// it takes for its own.
	Title(ctx context.Context, run string) (string, error)
}

// Here is the terminal the board runs in, which opens hosted agents: in a
// tab or the split beside the board, each running attn itself (Command),
// or in its own terminal in place of the board (Handover). A hosted agent
// is open in at most one place. Enter goes to the terminal showing it,
// except the board's split, which the board zooms, and shows it in the
// board's terminal if none does; o goes there too, split included, and
// opens a tab if none does; b shows it in the board's single split in
// place of the split's agent, detaching any tab showing it. Where the app
// can't split, the split is a window of its own (OpensWindows), the same
// otherwise.
// It is safe for concurrent use, since the board calls it from its
// commands. The zero Here opens nothing.
type Here struct {
	// Place is where the board runs: the terminal app its process
	// ancestry leads to, and its own tty, by which iTerm2 finds its
	// session and the board's split is recognized as its own.
	Place locate.Place
	// Pane is the board's own pane as its app names it in the board's
	// environment, when Place says the board runs in that app: Rex's
	// (model.RexPane), kitty's or WezTerm's, by which each opens a tab or a
	// split beside the board.
	Pane string
	// Attn is attn's absolute path, and Home the board's home when
	// ATTN_HOME names it: what every tab and split runs, and what the
	// board hands its own terminal to (Handover).
	Attn, Home string
	// InAttnTmux reports that the board runs in a pane of attn's own tmux,
	// where attn attach would switch the terminal away from the board to
	// the agent rather than show it in the pane.
	InAttnTmux bool
	// Focus focuses a terminal showing an agent; Open opens tabs and
	// splits in the board's app.
	Focus Apps
	Open  Openers
	// Tmux lists the terminals attached to hosted runs and moves the
	// board's split between them; Locate says where a process runs
	// (locate.Process over the process table), to tell each terminal's
	// app.
	Tmux   Tmux
	Locate func(pid int) (locate.Place, error)
	// Shells finds the shell a user-started session runs under and whether
	// it is back at its prompt (tab.go), from the process table; its zero
	// value finds none.
	Shells locate.Shells

	// stat checks an agent's folder: os.Stat, except in tests.
	stat func(name string) (fs.FileInfo, error)

	mu sync.Mutex
	// tabs maps an agent (or run) id to every Ghostty tab attn opened for
	// it, most recent last, and split is the Ghostty terminal of the
	// board's split, as Ghostty named each when opened. Ghostty's scripting
	// can't report a terminal's tty, so this is how they're found again
	// while the board runs, when attn attach recorded no id.
	tabs  map[string][]Ref
	split Ref
}

// viewersTimeout bounds asking attn's tmux which terminals show a run,
// within Enter's own time. It answers in milliseconds, so one this slow
// is stuck (ErrTmuxStuck), which a toast can say, rather than leaving
// the user to wonder whether a macOS permission prompt is waiting.
const viewersTimeout = 2 * time.Second

// focusAhead is how long before the caller's deadline b gives up bringing
// the board's split to the front once it shows the agent, and Enter gives
// up bringing a tab showing it to the front. An unresponsive app is then
// reported by b (ErrShownNotFocused, the agent in the split) or Enter
// (ErrShownElsewhere), rather than the caller's deadline expiring with no
// word of where the agent is.
const focusAhead = 500 * time.Millisecond

// CanOpen reports whether attn opens tabs in the board's terminal.
func (h *Here) CanOpen() bool {
	_, ok := h.Open[h.Place.App]
	return ok
}

// CanSplit reports whether attn opens agents and shells beside the board, in
// splits or, where OpensWindows, in windows. It opens tabs too then.
func (h *Here) CanSplit() bool {
	_, ok := h.Open[h.Place.App].(Splitter)
	return ok || h.OpensWindows()
}

// OpensWindows reports whether what opens beside the board is a window, since
// its terminal can't be told to split.
func (h *Here) OpensWindows() bool {
	app := h.Open[h.Place.App]
	_, splits := app.(Splitter)
	_, ok := app.(WindowOpener)
	return ok && !splits
}

// App is the terminal app the board runs in; "" when attn can't tell.
func (h *Here) App() model.Terminal { return h.Place.App }

// InPlace reports whether the board shows hosted agents in its own
// terminal, in place of itself (Handover): in any terminal, including over
// ssh and inside the user's own tmux, except a pane of attn's tmux.
func (h *Here) InPlace() bool { return h.Attn != "" && !h.InAttnTmux }

// Relaunch is the command that brings the board back in its terminal once
// the terminal restarts: attn at Attn, run with no arguments. A board whose
// home ATTN_HOME names has none, since the terminal starts the command in a
// fresh environment and attn has no flag to carry the home; nor has one
// without a path to attn, or run from a temporary build (go run), which is
// gone by then.
func (h *Here) Relaunch() []string {
	if h.Attn == "" || h.Home != "" || executable.TemporaryDir(h.Attn) != "" {
		return nil
	}
	return []string{h.Attn}
}

// Handover returns attn attach --board on id (an agent's or a run's) for
// the board to hand its own terminal to until the agent detaches or ends,
// ending with ctx. It returns ErrCantOpen when the board doesn't show
// agents in place (InPlace). synced means the board's terminal draws in
// synchronized updates, as the board does, so attn attach holds the
// terminal's frame as tmux takes it and gives it back (--synced). The
// process inherits the board's environment, ATTN_HOME included.
func (h *Here) Handover(ctx context.Context, id string, synced bool) (*Handover, error) {
	if err := h.handsOver(); err != nil {
		return nil, err
	}
	if !madeID.MatchString(id) {
		return nil, fmt.Errorf("%q isn't an id attn made", id)
	}
	argv := []string{h.Attn, string(Attach), boardFlag}
	if synced {
		argv = append(argv, syncedFlag)
	}
	return NewHandover(ctx, append(argv, id)), nil
}

// handsOver says why the board can't hand its own terminal over, an
// ErrCantOpen, where it can't (InPlace).
func (h *Here) handsOver() error {
	switch {
	case h.Attn == "":
		return fmt.Errorf("%w: %w", ErrCantOpen, errNoAttn)
	case h.InAttnTmux:
		return fmt.Errorf("%w: %w", ErrCantOpen, errInAttnTmux)
	}
	return nil
}

// Enter is o on a, a hosted agent: it brings the terminal showing it (a
// tab or the board's split, in iTerm2, Ghostty or Rex) to the front and
// never moves it; with none, it opens a tab in the board's window running
// attn attach. It returns ErrShownElsewhere when only terminals attn can't
// bring to the front show it (another app, over ssh), since a board tab
// would take it from there, and ErrRunEnded once attn's tmux no longer
// runs it. An agent on another host always opens in a new tab: this Mac
// can't tell which of its tabs holds an ssh to it, and attn attach there
// lets go of any other.
func (h *Here) Enter(ctx context.Context, a model.Agent) error {
	if a.Remote() {
		if err := hosted(a); err != nil {
			return err
		}
		return h.OpenTab(ctx, a.ID)
	}
	if err := h.front(ctx, a); !errors.Is(err, ErrNotShown) {
		return err
	}
	return h.OpenTab(ctx, a.ID)
}

// GoTo is Enter on a, a hosted agent, when a terminal shows it: it brings
// that terminal (a tab, or another board's split or own tab) to the front,
// as o does, and moves nothing. The board's own split, which the board
// zooms, gives ErrInSplit and is left alone. It returns ErrNotShown when no
// terminal shows it, so the board shows it in place of itself;
// ErrShownElsewhere when attn can bring none of them to the front, wrapping
// why the one it tried failed (macOS not permitting it, or the app not
// answering, given up focusAhead before ctx's deadline so GoTo reports
// it), so the board offers to bring it here; and ErrRunEnded once attn's
// tmux no longer runs it.
func (h *Here) GoTo(ctx context.Context, a model.Agent) error {
	if err := hosted(a); err != nil {
		return err
	}
	if h.Tmux == nil {
		return ErrCantOpen
	}
	viewers, err := h.viewers(ctx, a)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(viewers, func(v tmux.Viewer) bool { return v.SplitOf(h.Place.TTY) }) {
		return ErrInSplit
	}
	ctx, cancel := ahead(ctx)
	defer cancel()
	switch err := h.focusAny(ctx, a, viewers); {
	case err == nil, errors.Is(err, ErrShownElsewhere):
		return err
	default:
		return fmt.Errorf("%w: %w", ErrShownElsewhere, err)
	}
}

// OpenTab opens a tab in the board's window running attn attach id: an
// agent's id, or a run's for one attn just started that Claude hasn't
// listed yet. The tab's attn attach takes the run over from any terminal
// showing it. A tab its app wouldn't show (inFront) is
// still kept.
func (h *Here) OpenTab(ctx context.Context, id string) error {
	ref, err := h.openTab(ctx, Command{Verb: Attach, ID: id})
	if ref.ID != "" && inFront(err) {
		h.keepTab(id, ref)
	}
	return err
}

// front brings to the front the terminal already showing a, a hosted
// agent, and opens none. It returns ErrNotShown when no terminal shows it,
// ErrShownElsewhere when attn can focus none of those that do (an
// unscripted terminal, over ssh, a gone process), and ErrRunEnded once
// attn's tmux no longer runs it.
func (h *Here) front(ctx context.Context, a model.Agent) error {
	if err := hosted(a); err != nil {
		return err
	}
	if h.Tmux == nil {
		return ErrCantOpen
	}
	return h.focusViewer(ctx, a)
}

// Split shows a, a hosted agent, in the board's single split: attn attach
// --beside the board's terminal, as attn's tmux recorded it. If the split
// already shows a, it goes there. If it shows another agent, it switches
// to a in place (Tmux.Move), detaching any tab showing a, and comes to
// the front, its status line as setting and view (config.yaml's
// status_line and view:) have it. With no split, one opens to the board's
// right, whose attn attach takes a over from any tab and asks the daemon
// for those settings itself. A split closed since attn's tmux was asked
// is reopened. It returns ErrRunEnded, opening nothing, once attn's tmux
// no longer runs a, since the split would only say so (the board asks
// again when back from zooming an agent whose Claude exited meanwhile),
// and ErrShownNotFocused when a is in the split but the split couldn't be
// brought to the front. a may be a run Claude hasn't listed yet (a resume
// u started), standing in for its agent with the run id as both ID and
// RunID, which attn attach accepts like an agent's. An agent on another
// host opens in a new split: attn's tmux here can't show it, and attn
// attach there lets go of any other terminal.
func (h *Here) Split(ctx context.Context, a model.Agent, setting model.StatusLine, view model.View) error {
	if err := hosted(a); err != nil {
		return err
	}
	if a.Remote() && h.CanSplit() {
		_, err := h.splitBoard(ctx, Command{Verb: Attach, ID: a.ID, Beside: h.Place.TTY})
		return err
	}
	if !h.CanSplit() || h.Tmux == nil {
		return ErrCantOpen
	}
	split, ok, err := h.boardSplit(ctx)
	switch {
	case err != nil:
		return err
	case !ok:
		if _, err := h.viewers(ctx, a); err != nil && !errors.Is(err, ErrNotShown) {
			return err
		}
		return h.openSplit(ctx, a)
	case split.Run == a.RunID:
		return h.focusSplit(ctx, a, split)
	}
	switch err := h.Tmux.Move(ctx, split, a.RunID, setting, view); {
	case errors.Is(err, tmux.ErrNoClient):
		return h.openSplit(ctx, a)
	case errors.Is(err, tmux.ErrNoSession), errors.Is(err, tmux.ErrNoServer):
		return fmt.Errorf("%w: %w", ErrRunEnded, err)
	case err != nil:
		return fmt.Errorf("show it in the split beside the board: %w", err)
	}
	return h.focusSplit(ctx, a, split)
}

// openSplit splits the board's own pane, running attn attach --beside the
// board's terminal, and keeps the id Ghostty gives it.
func (h *Here) openSplit(ctx context.Context, a model.Agent) error {
	ref, err := h.splitBoard(ctx, Command{Verb: Attach, ID: a.ID, Beside: h.Place.TTY})
	if err == nil && ref.ID != "" {
		h.mu.Lock()
		h.split = ref
		h.mu.Unlock()
	}
	return err
}

// boardSplit returns the board's split, the terminal showing a run whose
// attn attach the board opened beside itself, as attn's tmux recorded it,
// and whether there is one. It asks within viewersTimeout, like Enter:
// ErrTmuxStuck past it; ErrRunEnded with no server, which ran every hosted
// run. A board whose terminal attn can't tell has no split.
func (h *Here) boardSplit(ctx context.Context) (tmux.Viewer, bool, error) {
	if h.Place.TTY == "" {
		return tmux.Viewer{}, false, nil
	}
	clients, err := askTmux(ctx, h.Tmux.Clients)
	switch {
	case errors.Is(err, tmux.ErrNoServer):
		return tmux.Viewer{}, false, fmt.Errorf("%w: %w", ErrRunEnded, err)
	case err != nil:
		return tmux.Viewer{}, false, fmt.Errorf("find the split beside the board: %w", err)
	}
	i := slices.IndexFunc(clients, func(v tmux.Viewer) bool { return v.SplitOf(h.Place.TTY) })
	if i < 0 {
		return tmux.Viewer{}, false, nil
	}
	return clients[i], true, nil
}

// focusSplit brings the board's split, showing a, to the front, as b
// focuses a split it opens. One attn can't find in its app is left alone,
// beside the board, showing a. Any other failure, including an app that
// hasn't answered focusAhead before ctx's deadline, is ErrShownNotFocused,
// with a in the split regardless.
func (h *Here) focusSplit(ctx context.Context, a model.Agent, split tmux.Viewer) error {
	app, ok := h.appOf(split)
	if !ok {
		return nil
	}
	ctx, cancel := ahead(ctx)
	defer cancel()
	switch err := h.focusOn(ctx, a, app, split); {
	case err == nil, errors.Is(err, ErrNotFound):
		return nil
	default:
		return fmt.Errorf("%w: %w", ErrShownNotFocused, err)
	}
}

// Shell opens a shell in a's folder in a split of the board's own pane,
// running attn shell, for any agent, hosted or not, ended too. It returns
// ErrNoFolder, opening nothing, when the folder is gone or unknown, since
// attn shell would only say so in a split held open for it. A shell's
// split is never the board's split, which shows agents.
func (h *Here) Shell(ctx context.Context, a model.Agent) error {
	if !h.CanSplit() {
		return ErrCantOpen
	}
	if err := h.folderThere(ctx, a.Cwd); err != nil {
		return err
	}
	_, err := h.splitBoard(ctx, Command{Verb: Shell, ID: a.ID})
	return err
}

// folderThere returns ErrNoFolder when dir is unknown (""), gone, or not
// a directory. The board and the agent share this machine. A stat ignores
// contexts (one on a hung network mount waits forever), so it runs in a
// goroutine, and ctx ending ends the wait.
func (h *Here) folderThere(ctx context.Context, dir string) error {
	if dir == "" {
		return ErrNoFolder
	}
	stat := h.stat
	if stat == nil {
		stat = os.Stat
	}
	looked := make(chan error, 1) // buffered, so a stat finishing after the wait ends doesn't block
	go func() {
		info, err := stat(dir)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()) {
			looked <- ErrNoFolder
			return
		}
		// Any other stat failure (an unreadable folder) is for attn shell to
		// report, in the split it holds open to say it.
		looked <- nil
	}()
	select {
	case err := <-looked:
		return err
	case <-ctx.Done():
		return fmt.Errorf("look for its folder: %w", ctx.Err())
	}
}

// hosted refuses an agent attn doesn't host live: ErrRunEnded for one
// whose run has ended, ErrUnsupported for one attn didn't start.
func hosted(a model.Agent) error {
	switch {
	case !live(a):
		return ErrRunEnded
	case !a.Hosted() || a.RunID == "":
		return fmt.Errorf("%w: attn didn't start it", ErrUnsupported)
	}
	return nil
}

// ahead returns ctx ending focusAhead before its deadline, if it has one,
// so an unresponsive terminal app is reported by the caller rather than
// its caller's deadline expiring with no word of where the agent is.
func ahead(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-focusAhead))
	}
	return ctx, func() {}
}

// focusViewer brings the terminal attached to a's run to the front
// (focusAny). It returns ErrNotShown when none is attached.
func (h *Here) focusViewer(ctx context.Context, a model.Agent) error {
	viewers, err := h.viewers(ctx, a)
	if err != nil {
		return err
	}
	return h.focusAny(ctx, a, viewers)
}

// viewers returns the terminals attached to a's run, as attn's tmux lists
// them: ErrNotShown when none is (forgetting the tabs kept for a),
// ErrRunEnded once attn's tmux no longer runs it, and ErrTmuxStuck when it
// didn't answer within viewersTimeout.
func (h *Here) viewers(ctx context.Context, a model.Agent) ([]tmux.Viewer, error) {
	viewers, err := askTmux(ctx, func(ctx context.Context) ([]tmux.Viewer, error) { return h.Tmux.Viewers(ctx, a.RunID) })
	switch {
	case errors.Is(err, tmux.ErrNoServer), errors.Is(err, tmux.ErrNoSession):
		return nil, fmt.Errorf("%w: %w", ErrRunEnded, err)
	case err != nil:
		return nil, fmt.Errorf("find the terminals showing it: %w", err)
	case len(viewers) == 0:
		h.forget(a)
		return nil, ErrNotShown
	}
	return viewers, nil
}

// focusAny brings to the front the first of viewers, the terminals
// attached to a's run, that it can: by the tab id attn attach reported,
// when it did (attn's tmux keeps it with the run); else one in iTerm2 or
// Rex by its tty, or in Ghostty the board's split or a tab attn opened for
// a. It returns ErrShownElsewhere when none can be focused.
func (h *Here) focusAny(ctx context.Context, a model.Agent, viewers []tmux.Viewer) error {
	inGhostty := false
	for _, v := range viewers {
		app, ok := h.appOf(v)
		if !ok {
			continue
		}
		inGhostty = inGhostty || app == model.TerminalGhostty
		if err := h.focusOn(ctx, a, app, v); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if !inGhostty {
		// No client of its run is in Ghostty, so none of the tabs attn opened
		// there shows it now.
		h.forget(a)
	}
	return fmt.Errorf("no terminal attn can bring to the front shows it: %w", ErrShownElsewhere)
}

// askTmux asks attn's tmux within viewersTimeout, returning ErrTmuxStuck
// when that runs out, but not when ctx ran out first.
func askTmux(ctx context.Context, ask func(context.Context) ([]tmux.Viewer, error)) ([]tmux.Viewer, error) {
	asked, cancel := context.WithTimeout(ctx, viewersTimeout)
	defer cancel()
	viewers, err := ask(asked)
	if err != nil && asked.Err() != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("%w: %w", ErrTmuxStuck, err)
	}
	return viewers, err
}

// appOf returns the app viewer v runs in, if attn focuses terminals there.
// A viewer whose process is gone, or that runs in another app (another
// tmux, Terminal.app), has none.
func (h *Here) appOf(v tmux.Viewer) (model.Terminal, bool) {
	place, err := h.Locate(v.PID)
	if err != nil {
		return "", false
	}
	_, ok := h.Focus[place.App]
	return place.App, ok
}

// focusOn focuses v, a terminal in app showing agent a's run: by the id attn
// attach recorded and its tty; in a Ghostty that isn't a TTYFinder (macOS's,
// which before 1.4 tells no ttys) as focusInGhostty finds it.
func (h *Here) focusOn(ctx context.Context, a model.Agent, app model.Terminal, v tmux.Viewer) error {
	ref := Ref{TTY: v.TTY, ID: v.ID}
	switch _, byTTY := h.Focus[app].(TTYFinder); {
	case byTTY:
		ref.Title = h.titleOf(ctx, a) // its window's, among several (Windowed)
	case app == model.TerminalGhostty:
		return h.focusInGhostty(ctx, a, v)
	}
	_, err := h.Focus[app].Focus(ctx, ref)
	return err
}

// titleOf is the title a's window has, less its harness's mark, which changes
// as it works: the one a's run gives its terminal, or, where attn's tmux
// doesn't say, the one a's harness is known to give it.
func (h *Here) titleOf(ctx context.Context, a model.Agent) string {
	if h.Tmux != nil {
		asked, cancel := context.WithTimeout(ctx, viewersTimeout)
		defer cancel()
		if title, err := h.Tmux.Title(asked, a.RunID); err == nil && unmarked(title) != "" {
			return unmarked(title)
		}
	}
	return refOf(a).Title
}

// unmarked is title without a first word that is only a mark, as "✳ Fix it".
func unmarked(title string) string {
	mark, rest, ok := strings.Cut(title, " ")
	if ok && !strings.ContainsFunc(mark, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return strings.TrimSpace(rest)
	}
	return title
}

// focusInGhostty focuses the Ghostty terminal that v, a client of agent
// a's run, draws in: the one attn attach reported, by id, while Ghostty
// has it; else, for the board's split, the terminal Ghostty named when the
// board opened it; else the most recent tab attn opened for the agent, by
// its id or its run's, that Ghostty still has, forgetting those it no
// longer has. One matching the id attn attach reported (a tab or split the
// board opened, which recorded itself) is forgotten without asking, since
// Ghostty just said it doesn't have it. It returns ErrNotFound when
// Ghostty has none of them.
func (h *Here) focusInGhostty(ctx context.Context, a model.Agent, v tmux.Viewer) error {
	ghostty := h.Focus[model.TerminalGhostty]
	said := v.ID
	if said != "" {
		if _, err := ghostty.Focus(ctx, Ref{ID: said}); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	if v.SplitOf(h.Place.TTY) {
		return h.focusBoardSplit(ctx, ghostty, said)
	}
	for _, ref := range slices.Backward(h.keptTabs(a)) {
		if said != "" && ref.ID == said {
			h.dropTab(a.ID, ref)
			continue
		}
		_, err := ghostty.Focus(ctx, ref)
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		h.dropTab(a.ID, ref)
	}
	return fmt.Errorf("no terminal attn opened in Ghostty shows it: %w", ErrNotFound)
}

// focusBoardSplit focuses the board's split in Ghostty by the id Ghostty
// gave it when opened, unless that is said, which Ghostty just reported
// missing; an id Ghostty no longer has is forgotten.
func (h *Here) focusBoardSplit(ctx context.Context, ghostty Terminal, said string) error {
	h.mu.Lock()
	split := h.split
	h.mu.Unlock()
	if split.ID != "" && split.ID != said {
		if _, err := ghostty.Focus(ctx, split); !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	h.mu.Lock()
	if h.split == split {
		h.split = Ref{}
	}
	h.mu.Unlock()
	return fmt.Errorf("the split beside the board isn't a terminal Ghostty has: %w", ErrNotFound)
}

// openTab runs cmd, with attn's path and home, in a tab of the board's
// terminal, and returns the Ref that finds it again.
func (h *Here) openTab(ctx context.Context, cmd Command) (Ref, error) {
	o, ok := h.Open[h.Place.App]
	if !ok {
		return Ref{}, ErrCantOpen
	}
	cmd.Attn, cmd.Home = h.Attn, h.Home
	return o.OpenTab(ctx, h.board(), cmd)
}

// splitBoard is openTab in a split beside the board's own pane, or in a window
// where the app can't split.
func (h *Here) splitBoard(ctx context.Context, cmd Command) (Ref, error) {
	cmd.Attn, cmd.Home = h.Attn, h.Home
	switch o := h.Open[h.Place.App].(type) {
	case Splitter:
		return o.Split(ctx, h.board(), cmd)
	case WindowOpener:
		return o.OpenWindow(ctx, h.board(), cmd)
	}
	return Ref{}, ErrCantOpen
}

// board is what finds the board's own terminal.
func (h *Here) board() Ref { return Ref{TTY: h.Place.TTY, ID: h.Pane} }

func (h *Here) keepTab(id string, ref Ref) {
	const (
		maxTabsPerAgent     = 16
		maxTrackedTabAgents = 128
	)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tabs == nil {
		h.tabs = map[string][]Ref{}
	}
	if _, exists := h.tabs[id]; !exists && len(h.tabs) >= maxTrackedTabAgents {
		for old := range h.tabs {
			delete(h.tabs, old)
			break
		}
	}
	refs := slices.DeleteFunc(h.tabs[id], func(r Ref) bool { return r == ref })
	refs = append(refs, ref)
	if len(refs) > maxTabsPerAgent {
		refs = slices.Clone(refs[len(refs)-maxTabsPerAgent:])
	}
	h.tabs[id] = refs
}

// keptTabs returns a copy of the tabs kept for agent a, most recent last:
// those opened under its id, after those opened under its run's id before
// Claude listed it (N starting it), which are rekeyed to its id from now
// on.
func (h *Here) keptTabs(a model.Agent) []Ref {
	h.mu.Lock()
	defer h.mu.Unlock()
	if byRun, ok := h.tabs[a.RunID]; ok && a.RunID != a.ID {
		h.tabs[a.ID] = append(byRun, h.tabs[a.ID]...)
		delete(h.tabs, a.RunID)
	}
	return slices.Clone(h.tabs[a.ID])
}

// dropTab forgets ref, one of the tabs kept for agent id.
func (h *Here) dropTab(id string, ref Ref) {
	h.mu.Lock()
	defer h.mu.Unlock()
	refs := slices.DeleteFunc(h.tabs[id], func(r Ref) bool { return r == ref })
	if len(refs) == 0 {
		delete(h.tabs, id)
		return
	}
	h.tabs[id] = refs
}

// forget forgets every tab kept for agent a, by its id or its run's.
func (h *Here) forget(a model.Agent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.tabs, a.ID)
	delete(h.tabs, a.RunID)
}
