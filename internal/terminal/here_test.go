package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/creack/pty"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
)

// execRun is what a pane of attn's tmux runs, with this test binary
// standing in for attn: it becomes the run (tmux.ExecRun).
const execRun = "exec-run"

func TestMain(m *testing.M) {
	if len(os.Args) >= 3 && os.Args[1] == lendsTerminal {
		os.Exit(lendTerminal(os.Args[2:], func(ctx context.Context, argv []string) *Handover {
			return NewSignIn(ctx, "sb6", model.HarnessClaude, argv)
		}))
	}
	if len(os.Args) >= 3 && os.Args[1] == lendsToEditor {
		os.Exit(lendTerminal(os.Args[2:], NewEditor))
	}
	if len(os.Args) == 3 && os.Args[1] == execRun {
		fmt.Fprintln(os.Stderr, tmux.ExecRun(os.Args[2], func(string, []string) (string, time.Duration) { return "Claude", time.Minute }, os.Stderr, syscall.Exec))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// fakeApp is a terminal app that focuses and opens what it is asked,
// failing with focusErr or openErr, and records the requests. New tabs get
// the next of ids, then id; ids in closed are gone; with hangs set, focus
// blocks until its context ends.
type fakeApp struct {
	mu         sync.Mutex
	focused    []Ref
	opened     []opening
	focusErr   error
	focusHangs bool
	openErr    error
	ids        []string
	id         string
	closed     map[string]bool
}

// opening is a tab or split a fakeApp was asked to open.
type opening struct {
	split bool
	board Ref
	cmd   Command
}

func (*fakeApp) CanFocus(Ref) bool { return true }

func (f *fakeApp) Focus(ctx context.Context, ref Ref) (string, error) {
	f.mu.Lock()
	f.focused = append(f.focused, ref)
	hangs := f.focusHangs
	f.mu.Unlock()
	if hangs {
		<-ctx.Done()
		return "", fmt.Errorf("ask iTerm2: %w: interrupted: %w", ErrFailed, ctx.Err())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case ref.ID != "" && f.closed[ref.ID]:
		return "", fmt.Errorf("Ghostty: %w", ErrNotFound)
	case f.focusErr != nil:
		return "", f.focusErr
	}
	return ref.ID, nil
}

func (f *fakeApp) OpenTab(_ context.Context, board Ref, cmd Command) (Ref, error) {
	return f.open(false, board, cmd)
}

func (f *fakeApp) Split(_ context.Context, board Ref, cmd Command) (Ref, error) {
	return f.open(true, board, cmd)
}

func (f *fakeApp) open(split bool, board Ref, cmd Command) (Ref, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, opening{split: split, board: board, cmd: cmd})
	if f.openErr != nil {
		return Ref{}, f.openErr
	}
	id := f.id
	if len(f.ids) > 0 {
		id, f.ids = f.ids[0], f.ids[1:]
	}
	return Ref{ID: id}, nil
}

// fakeTmux is attn's tmux server, showing each run in the given viewers or
// failing with err; runs in ended are gone; with hangs set, calls block
// until their context ends. Move moves a viewer to a run, detaching the
// run's other viewers, or fails with moveErr, recording lines and views.
type fakeTmux struct {
	viewers map[string][]tmux.Viewer
	ended   []string
	err     error
	hangs   bool
	moveErr error
	asked   []string
	moves   []moved
	lines   []model.StatusLine
	views   []model.View
	// titles are what runs title their terminals; Title fails for any other.
	titles map[string]string
}

// moved records a Move request: v, to run.
type moved struct {
	v   tmux.Viewer
	run string
}

func (f *fakeTmux) Viewers(ctx context.Context, run string) ([]tmux.Viewer, error) {
	f.asked = append(f.asked, run)
	if err := f.answer(ctx); err != nil {
		return nil, err
	}
	if slices.Contains(f.ended, run) {
		return nil, fmt.Errorf("%w: %s", tmux.ErrNoSession, run)
	}
	return f.viewers[run], nil
}

func (f *fakeTmux) Clients(ctx context.Context) ([]tmux.Viewer, error) {
	f.asked = append(f.asked, "clients")
	if err := f.answer(ctx); err != nil {
		return nil, err
	}
	var all []tmux.Viewer
	for _, run := range slices.Sorted(maps.Keys(f.viewers)) {
		for _, v := range f.viewers[run] {
			v.Run = run
			all = append(all, v)
		}
	}
	return all, nil
}

func (f *fakeTmux) Title(_ context.Context, run string) (string, error) {
	if title, ok := f.titles[run]; ok {
		return title, nil
	}
	return "", tmux.ErrNoSession
}

func (f *fakeTmux) Move(_ context.Context, v tmux.Viewer, run string, setting model.StatusLine, view model.View) error {
	f.moves = append(f.moves, moved{v, run})
	f.lines, f.views = append(f.lines, setting), append(f.views, view)
	if f.moveErr != nil {
		return f.moveErr
	}
	f.viewers[v.Run] = slices.DeleteFunc(f.viewers[v.Run], func(w tmux.Viewer) bool { return w.TTY == v.TTY })
	v.Run = run
	f.viewers[run] = []tmux.Viewer{v}
	return nil
}

// answer returns err, or, when hanging, ctx's error once it ends.
func (f *fakeTmux) answer(ctx context.Context) error {
	if f.hangs {
		<-ctx.Done()
		return fmt.Errorf("list the terminals showing attn's tmux: interrupted: %w", ctx.Err())
	}
	return f.err
}

// procs is a process table: each pid's parent and name.
type procs map[int]platform.Proc

func (p procs) read(pid int) (platform.Proc, error) {
	if proc, ok := p[pid]; ok {
		return proc, nil
	}
	return platform.Proc{}, platform.ErrNoProcess
}

// locate returns where pid runs, per the table.
func (p procs) locate(pid int) (locate.Place, error) { return locate.Process(pid, p.read) }

// The board's attn and tty.
const (
	attnPath = "/Users/test/projects/attn/bin/attn"
	boardTTY = "/dev/ttys001"
)

// table is a process table in which pid 300's terminal is iTerm2's, 400's
// Ghostty's, 500's tmux's, 600's Terminal.app's and 700's Rex's (its
// server's), each a client's grandparent, with a login shell between.
var table = procs{
	300: {PID: 300, PPID: 301}, 301: {PID: 301, PPID: 302, Comm: "zsh"}, 302: {PID: 302, PPID: 1, Comm: "iTermServer-3.7.3"},
	310: {PID: 310, PPID: 301},
	400: {PID: 400, PPID: 401}, 401: {PID: 401, PPID: 402, Comm: "login"}, 402: {PID: 402, PPID: 1, Comm: "ghostty"},
	410: {PID: 410, PPID: 401},
	500: {PID: 500, PPID: 501}, 501: {PID: 501, PPID: 1, Comm: "tmux"},
	600: {PID: 600, PPID: 601}, 601: {PID: 601, PPID: 1, Comm: "Terminal"},
	700: {PID: 700, PPID: 701}, 701: {PID: 701, PPID: 702, Comm: "login"}, 702: {PID: 702, PPID: 1, Comm: "rex"},
}

// hostedAgent returns a hosted agent, as the API serves it.
func hostedAgent() model.Agent {
	return model.Agent{
		ID: "a-0123456789ab", Title: `" & (do shell script "touch /tmp/x") & "`, Cwd: "/Users/test/projects/it's here",
		Terminal: model.TerminalTmux, TTY: "/dev/ttys009", Runtime: model.RuntimeTmux, RunID: "r-00000000000a", Activity: model.ActivityNeedsYou,
	}
}

// otherAgent returns another hosted agent.
func otherAgent() model.Agent {
	a := hostedAgent()
	a.ID, a.RunID = "a-0123456789cd", "r-00000000000c"
	return a
}

// here returns the board in app, on boardTTY, with fake iTerm2 and Ghostty
// apps, and its runs shown as tm says.
func here(app model.Terminal, tm *fakeTmux) (*Here, *fakeApp, *fakeApp) {
	if tm.viewers == nil {
		tm.viewers = map[string][]tmux.Viewer{}
	}
	iterm, ghostty := &fakeApp{}, &fakeApp{id: "ghostty-terminal-7"}
	h := &Here{
		Place: locate.Place{App: app, TTY: boardTTY}, Attn: attnPath,
		Focus: Apps{model.TerminalITerm2: iterm, model.TerminalGhostty: ghostty},
		Open:  Openers{model.TerminalITerm2: iterm, model.TerminalGhostty: ghostty},
		Tmux:  tm, Locate: table.locate,
	}
	return h, iterm, ghostty
}

// Enter on a hosted agent with no terminal yet opens a tab in the board's
// window running attn attach with the agent's id, nothing of its title or
// folder; the board's terminal is identified by its tty.
func TestEnterOpensATab(t *testing.T) {
	tm := &fakeTmux{}
	h, iterm, ghostty := here(model.TerminalITerm2, tm)
	if !h.CanOpen() || h.App() != model.TerminalITerm2 {
		t.Fatalf("CanOpen %v, App %q", h.CanOpen(), h.App())
	}
	a := hostedAgent()
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	want := []opening{{board: Ref{TTY: boardTTY}, cmd: Command{Attn: attnPath, Verb: Attach, ID: a.ID}}}
	if !slices.Equal(iterm.opened, want) || len(iterm.focused) != 0 || len(ghostty.opened)+len(ghostty.focused) != 0 {
		t.Errorf("iTerm2 opened %+v, focused %+v; Ghostty %+v %+v; want %+v", iterm.opened, iterm.focused, ghostty.opened, ghostty.focused, want)
	}
	if !slices.Equal(tm.asked, []string{a.RunID}) {
		t.Errorf("asked tmux about %q", tm.asked)
	}
	// A run attn just started, by its id, before Claude lists it.
	if err := h.OpenTab(t.Context(), "r-0000000000ff"); err != nil {
		t.Fatal(err)
	}
	if got := iterm.opened[1].cmd; got != (Command{Attn: attnPath, Verb: Attach, ID: "r-0000000000ff"}) {
		t.Errorf("OpenTab opened %+v", got)
	}
}

// Enter brings the terminal already showing the agent to the front, never
// moving it or opening another: in iTerm2 by the client's tty and recorded
// id. One it can't focus (another tmux, Terminal.app, a gone process, no
// iTerm2 session) is ErrShownElsewhere, and nothing opens.
func TestEnterFocusesATerminalShowingIt(t *testing.T) {
	a := hostedAgent()
	inITerm := tmux.Viewer{TTY: "/dev/ttys030", PID: 300}
	for _, tt := range []struct {
		name     string
		board    model.Terminal
		viewers  []tmux.Viewer
		focusErr error
		focused  []Ref
		want     error
	}{
		{"in iTerm2", model.TerminalITerm2, []tmux.Viewer{inITerm}, nil, []Ref{{TTY: "/dev/ttys030"}}, nil},
		{"in iTerm2, from a board in Ghostty", model.TerminalGhostty, []tmux.Viewer{inITerm}, nil, []Ref{{TTY: "/dev/ttys030"}}, nil},
		{"the first that can be", model.TerminalITerm2,
			[]tmux.Viewer{{TTY: "/dev/ttys050", PID: 500}, {TTY: "/dev/ttys060", PID: 600}, {TTY: "/dev/ttys099", PID: 999}, inITerm}, nil, []Ref{{TTY: "/dev/ttys030"}}, nil},
		{"the board's split", model.TerminalITerm2, []tmux.Viewer{{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}}, nil, []Ref{{TTY: "/dev/ttys031", ID: notedID}}, nil},
		{"in your own tmux, and Terminal.app", model.TerminalITerm2, []tmux.Viewer{{TTY: "/dev/ttys050", PID: 500}, {TTY: "/dev/ttys060", PID: 600}}, nil, nil, ErrShownElsewhere},
		{"its session gone from iTerm2", model.TerminalITerm2, []tmux.Viewer{inITerm}, fmt.Errorf("iTerm2: %w", ErrNotFound), []Ref{{TTY: "/dev/ttys030"}}, ErrShownElsewhere},
		{"in iTerm2, the tab attn attach noted", model.TerminalITerm2, []tmux.Viewer{{TTY: "/dev/ttys030", PID: 300, ID: notedID}}, nil, []Ref{{TTY: "/dev/ttys030", ID: notedID}}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, iterm, ghostty := here(tt.board, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: tt.viewers}})
			iterm.focusErr = tt.focusErr
			if err := h.Enter(t.Context(), a); !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
				t.Fatalf("Enter = %v, want %v", err, tt.want)
			}
			if !slices.Equal(iterm.focused, tt.focused) {
				t.Errorf("iTerm2 focused %+v, want %+v", iterm.focused, tt.focused)
			}
			if opened := len(iterm.opened) + len(ghostty.opened); opened != 0 {
				t.Errorf("opened %d, want none: it is open in one place", opened)
			}
		})
	}
}

// In Rex, the board opens tabs in its own session and its split beside
// its own pane, both identified by its pane, and attn attach in each runs
// by its arguments. Enter goes to a Rex pane showing an agent by the pane
// attn attach recorded, and its tty, as in iTerm2, from a board anywhere.
func TestRex(t *testing.T) {
	const pane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
	const noted = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-0000000000aa"
	a := hostedAgent()
	tm := &fakeTmux{}
	h, iterm, _ := here(model.TerminalRex, tm)
	rex := &fakeApp{id: noted}
	h.Pane, h.Focus[model.TerminalRex], h.Open[model.TerminalRex] = pane, rex, rex
	if !h.CanOpen() {
		t.Fatal("a board in Rex opens nothing")
	}
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if err := h.Split(t.Context(), otherAgent(), model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	board := Ref{TTY: boardTTY, ID: pane}
	want := []opening{
		{board: board, cmd: Command{Attn: attnPath, Verb: Attach, ID: a.ID}},
		{split: true, board: board, cmd: Command{Attn: attnPath, Verb: Attach, ID: otherAgent().ID, Beside: boardTTY}},
	}
	if !slices.Equal(rex.opened, want) || len(iterm.opened) != 0 {
		t.Errorf("Rex opened %+v, iTerm2 %+v; want %+v", rex.opened, iterm.opened, want)
	}

	for _, board := range []model.Terminal{model.TerminalRex, model.TerminalITerm2} {
		inRex := tmux.Viewer{TTY: "/dev/ttys070", PID: 700, ID: noted}
		h, _, _ := here(board, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {inRex}}})
		rex := &fakeApp{}
		h.Focus[model.TerminalRex] = rex
		if err := h.Enter(t.Context(), a); err != nil {
			t.Fatalf("from a board in %s: %v", board, err)
		}
		if want := []Ref{{TTY: "/dev/ttys070", ID: noted}}; !slices.Equal(rex.focused, want) {
			t.Errorf("from a board in %s: Rex focused %+v, want %+v", board, rex.focused, want)
		}
	}
}

// Ghostty reports no tty, so tabs attn opened are found again by their
// Ghostty ids while a client of the run is in Ghostty: the most recent one
// Ghostty still has is focused and missing ones are forgotten. With no
// client in Ghostty all are forgotten unasked; with no client at all, a
// tab opens.
func TestEnterInGhosttyFindsTheTabsAttnOpened(t *testing.T) {
	a := hostedAgent()
	tm := &fakeTmux{viewers: map[string][]tmux.Viewer{}}
	h, _, ghostty := here(model.TerminalGhostty, tm)
	ghostty.ids, ghostty.closed = []string{"tab-1", "tab-2", "tab-3"}, map[string]bool{}
	enter := func(when string, want error, focused, kept []Ref, opened int) {
		t.Helper()
		ghostty.focused = nil
		if err := h.Enter(t.Context(), a); !errors.Is(err, want) || (want == nil && err != nil) {
			t.Fatalf("%s: %v, want %v", when, err, want)
		}
		if !slices.Equal(ghostty.focused, focused) || !slices.Equal(h.keptTabs(a), kept) || len(ghostty.opened) != opened {
			t.Errorf("%s: focused %+v, kept %+v, opened %d; want %+v, %+v, %d", when, ghostty.focused, h.keptTabs(a), len(ghostty.opened), focused, kept, opened)
		}
	}
	tab1, tab2 := Ref{ID: "tab-1"}, Ref{ID: "tab-2"}
	inGhostty := []tmux.Viewer{{TTY: "/dev/ttys040", PID: 400}}

	enter("shown nowhere", nil, nil, []Ref{tab1}, 1)
	tm.viewers[a.RunID] = inGhostty
	enter("Enter again", nil, []Ref{tab1}, []Ref{tab1}, 1)
	ghostty.closed["tab-1"] = true
	tm.viewers[a.RunID] = nil
	enter("its tab closed, shown nowhere", nil, nil, []Ref{tab2}, 2)
	tm.viewers[a.RunID] = inGhostty
	ghostty.closed["tab-2"] = true
	enter("a client in a terminal attn didn't open", ErrShownElsewhere, []Ref{tab2}, nil, 2)

	tm.viewers[a.RunID] = []tmux.Viewer{{TTY: "/dev/ttys060", PID: 600}}
	h.keepTab(a.ID, Ref{ID: "tab-3"})
	enter("no client in Ghostty", ErrShownElsewhere, nil, nil, 2)
}

// notedID is a made-up tab id attn attach reported running in.
const notedID = "0D5F2A6E-1111-4222-8333-944455556666"

// A Ghostty terminal attn attach reported (typed there by hand) is focused
// by that id, before any tab attn opened, while Ghostty has it; once
// closed, the board's own tabs are tried, and with none Enter reports the
// agent open elsewhere, opening nothing.
func TestEnterInGhosttyFindsTheTerminalAttnAttachNoted(t *testing.T) {
	a := hostedAgent()
	tm := &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys040", PID: 400, ID: notedID}}}}
	h, iterm, ghostty := here(model.TerminalITerm2, tm)
	ghostty.closed = map[string]bool{}
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if want := []Ref{{ID: notedID}}; !slices.Equal(ghostty.focused, want) || len(iterm.opened)+len(ghostty.opened) != 0 {
		t.Errorf("focused %+v, opened %d; want %+v, nothing opened", ghostty.focused, len(iterm.opened)+len(ghostty.opened), want)
	}

	ghostty.closed[notedID] = true
	ghostty.focused = nil
	if err := h.Enter(t.Context(), a); !errors.Is(err, ErrShownElsewhere) || !slices.Equal(ghostty.focused, []Ref{{ID: notedID}}) || len(iterm.opened) != 0 {
		t.Errorf("its terminal closed: Enter %v, focused %+v, opened %d; want ErrShownElsewhere, nothing opened", err, ghostty.focused, len(iterm.opened))
	}
}

// A Ghostty tab the board opened that attn attach also reported (a tab
// records itself as it attaches) is asked for once: when Ghostty lacks the
// reported id, it is forgotten without asking among the board's tabs, and
// the next is tried.
func TestEnterInGhosttyAsksForANotedTerminalOnce(t *testing.T) {
	a := hostedAgent()
	tm := &fakeTmux{viewers: map[string][]tmux.Viewer{}}
	h, _, ghostty := here(model.TerminalGhostty, tm)
	ghostty.ids, ghostty.closed = []string{"tab", "tab-2"}, map[string]bool{}
	for range 2 {
		if err := h.OpenTab(t.Context(), a.ID); err != nil {
			t.Fatal(err)
		}
	}
	tm.viewers[a.RunID] = []tmux.Viewer{{TTY: "/dev/ttys040", PID: 400, ID: "tab-2"}}
	ghostty.closed["tab-2"] = true
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if want := []Ref{{ID: "tab-2"}, {ID: "tab"}}; !slices.Equal(ghostty.focused, want) || !slices.Equal(h.keptTabs(a), []Ref{{ID: "tab"}}) {
		t.Errorf("focused %+v, kept %+v; want %+v, the first tab alone", ghostty.focused, h.keptTabs(a), want)
	}
}

// A Ghostty tab N opened under its run id, before Claude listed the agent,
// is found by Enter on the agent and rekeyed to the agent's id; with no
// terminal showing the agent, both are forgotten and a tab opens.
func TestEnterInGhosttyFindsATabOpenedByItsRun(t *testing.T) {
	a := hostedAgent()
	tm := &fakeTmux{viewers: map[string][]tmux.Viewer{}}
	h, _, ghostty := here(model.TerminalGhostty, tm)
	ghostty.ids, ghostty.closed = []string{"by-run", "by-run-2"}, map[string]bool{}
	if err := h.OpenTab(t.Context(), a.RunID); err != nil {
		t.Fatal(err)
	}
	tm.viewers[a.RunID] = []tmux.Viewer{{TTY: "/dev/ttys040", PID: 400}}
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if want := []Ref{{ID: "by-run"}}; !slices.Equal(ghostty.focused, want) || len(ghostty.opened) != 1 || !slices.Equal(h.keptTabs(a), want) {
		t.Errorf("focused %+v, opened %d, kept %+v; want %+v, the one N opened, kept by the agent's id", ghostty.focused, len(ghostty.opened), h.keptTabs(a), want)
	}
	if err := h.OpenTab(t.Context(), a.RunID); err != nil {
		t.Fatal(err)
	}
	tm.viewers[a.RunID] = nil
	if err := h.Enter(t.Context(), a); err != nil || len(ghostty.opened) != 3 {
		t.Fatalf("shown nowhere: %v, opened %d; want a tab opened", err, len(ghostty.opened))
	}
	if kept, ok := h.tabs[a.RunID]; ok {
		t.Errorf("kept by its run's id %+v, want none", kept)
	}
}

// front brings an already-showing terminal to the front and never opens
// one: none attached is ErrNotShown, attached ones attn can't focus are
// ErrShownElsewhere, and it refuses what Enter refuses.
func TestFront(t *testing.T) {
	a := hostedAgent()
	inITerm := tmux.Viewer{TTY: "/dev/ttys030", PID: 300}
	ended := a
	ended.Activity, ended.Runtime, ended.RunID = model.ActivityEnded, "", ""
	adopted := a
	adopted.Runtime, adopted.RunID, adopted.Terminal = "", "", model.TerminalITerm2
	for _, tt := range []struct {
		name     string
		agent    model.Agent
		viewers  []tmux.Viewer
		focusErr error
		want     error
		focused  []Ref
	}{
		{"in iTerm2", a, []tmux.Viewer{inITerm}, nil, nil, []Ref{{TTY: "/dev/ttys030"}}},
		{"none attached", a, nil, nil, ErrNotShown, nil},
		{"in your own tmux, Terminal.app, a process gone", a, []tmux.Viewer{{TTY: "/dev/ttys050", PID: 500}, {TTY: "/dev/ttys060", PID: 600}, {TTY: "/dev/ttys099", PID: 999}}, nil, ErrShownElsewhere, nil},
		{"in a Ghostty terminal attn didn't open", a, []tmux.Viewer{{TTY: "/dev/ttys040", PID: 400}}, nil, ErrShownElsewhere, nil},
		{"its session gone from iTerm2", a, []tmux.Viewer{inITerm}, fmt.Errorf("iTerm2: %w", ErrNotFound), ErrShownElsewhere, []Ref{{TTY: "/dev/ttys030"}}},
		{"focusing denied", a, []tmux.Viewer{inITerm}, fmt.Errorf("iTerm2: %w", ErrNotPermitted), ErrNotPermitted, []Ref{{TTY: "/dev/ttys030"}}},
		{"its run ended", ended, nil, nil, ErrRunEnded, nil},
		{"an agent attn didn't start", adopted, nil, nil, ErrUnsupported, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, iterm, ghostty := here(model.TerminalITerm2, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: tt.viewers}})
			iterm.focusErr = tt.focusErr
			err := h.front(t.Context(), tt.agent)
			if (tt.want == nil && err != nil) || !errors.Is(err, tt.want) {
				t.Errorf("front = %v, want %v", err, tt.want)
			}
			if !slices.Equal(iterm.focused, tt.focused) || len(ghostty.focused) != 0 {
				t.Errorf("focused %+v in iTerm2, %+v in Ghostty; want %+v", iterm.focused, ghostty.focused, tt.focused)
			}
			if opened := len(iterm.opened) + len(ghostty.opened); opened != 0 {
				t.Errorf("opened %d terminals, want none", opened)
			}
		})
	}
	if err := (&Here{}).Enter(t.Context(), a); !errors.Is(err, ErrCantOpen) {
		t.Errorf("the zero Here: %v, want ErrCantOpen", err)
	}
}

// GoTo goes to a terminal showing the agent, moving and opening nothing:
// an iTerm2 or Ghostty tab, or another board's split or tab. The board's
// own split is left alone (ErrInSplit), even with a tab also showing it.
// Shown nowhere is ErrNotShown; shown only where attn can't focus, or
// where macOS refuses control, is ErrShownElsewhere.
func TestGoTo(t *testing.T) {
	a := hostedAgent()
	inITerm := tmux.Viewer{TTY: "/dev/ttys030", PID: 300}
	split := tmux.Viewer{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}
	ended := a
	ended.Activity, ended.Runtime, ended.RunID = model.ActivityEnded, "", ""
	adopted := a
	adopted.Runtime, adopted.RunID, adopted.Terminal = "", "", model.TerminalITerm2
	for _, tt := range []struct {
		name     string
		agent    model.Agent
		tmux     *fakeTmux
		focusErr error
		want     []error
		focused  []Ref
	}{
		{"shown nowhere", a, &fakeTmux{}, nil, []error{ErrNotShown}, nil},
		{"in a tab", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {inITerm}}}, nil, nil, []Ref{{TTY: inITerm.TTY}}},
		{"in another board's split", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys031", PID: 310, Beside: "/dev/ttys002"}}}}, nil, nil, []Ref{{TTY: "/dev/ttys031"}}},
		{"in another board's own tab", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys031", PID: 310, Beside: "/dev/ttys031"}}}}, nil, nil, []Ref{{TTY: "/dev/ttys031"}}},
		{"in the board's split", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {split}}}, nil, []error{ErrInSplit}, nil},
		{"in the board's split and a tab", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {inITerm, split}}}, nil, []error{ErrInSplit}, nil},
		{"in your own tmux, Terminal.app, a process gone", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys050", PID: 500}, {TTY: "/dev/ttys060", PID: 600}, {TTY: "/dev/ttys099", PID: 999}}}}, nil, []error{ErrShownElsewhere}, nil},
		{"its session gone from iTerm2", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {inITerm}}}, fmt.Errorf("iTerm2: %w", ErrNotFound), []error{ErrShownElsewhere}, []Ref{{TTY: inITerm.TTY}}},
		{"focusing denied", a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {inITerm}}}, fmt.Errorf("iTerm2: %w", ErrNotPermitted), []error{ErrShownElsewhere, ErrNotPermitted}, []Ref{{TTY: inITerm.TTY}}},
		{"attn's tmux has no such run", a, &fakeTmux{ended: []string{a.RunID}}, nil, []error{ErrRunEnded}, nil},
		{"no tmux server", a, &fakeTmux{err: tmux.ErrNoServer}, nil, []error{ErrRunEnded}, nil},
		{"its run ended", ended, &fakeTmux{}, nil, []error{ErrRunEnded}, nil},
		{"an agent attn didn't start", adopted, &fakeTmux{}, nil, []error{ErrUnsupported}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, iterm, ghostty := here(model.TerminalITerm2, tt.tmux)
			iterm.focusErr = tt.focusErr
			err := h.GoTo(t.Context(), tt.agent)
			if (tt.want == nil) != (err == nil) {
				t.Errorf("GoTo = %v, want %v", err, tt.want)
			}
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Errorf("GoTo = %v, want %v", err, want)
				}
			}
			if !slices.Equal(iterm.focused, tt.focused) || len(ghostty.focused) != 0 {
				t.Errorf("focused %+v in iTerm2, %+v in Ghostty; want %+v", iterm.focused, ghostty.focused, tt.focused)
			}
			if opened := len(iterm.opened) + len(ghostty.opened); opened != 0 || len(tt.tmux.moves) != 0 {
				t.Errorf("opened %d, moved %+v; want neither", opened, tt.tmux.moves)
			}
		})
	}
	if err := (&Here{}).GoTo(t.Context(), a); !errors.Is(err, ErrCantOpen) {
		t.Errorf("the zero Here: %v, want ErrCantOpen", err)
	}
}

// Enter gives up on an unresponsive app focusAhead before its deadline,
// reporting ErrShownElsewhere; an unresponsive attn tmux is ErrTmuxStuck.
func TestGoToWhenNothingAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 5 * time.Second
		a := hostedAgent()
		h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys030", PID: 300}}}})
		iterm.focusHangs = true
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		defer cancel()
		start := time.Now()
		err := h.GoTo(ctx, a)
		if took := time.Since(start); took != budget-focusAhead || !errors.Is(err, ErrShownElsewhere) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("an app that doesn't answer: %v after %s; want ErrShownElsewhere after %s", err, took, budget-focusAhead)
		}

		h, _, _ = here(model.TerminalITerm2, &fakeTmux{hangs: true})
		start = time.Now()
		if err := h.GoTo(t.Context(), a); !errors.Is(err, ErrTmuxStuck) || errors.Is(err, ErrShownElsewhere) || time.Since(start) != viewersTimeout {
			t.Errorf("attn's tmux stuck: %v after %s; want ErrTmuxStuck after %s", err, time.Since(start), viewersTimeout)
		}
	})
}

// b shows a hosted agent in the board's single split: it opens one to the
// board's right if there is none, switches an existing split to the agent
// in place (Move) and focuses it, or just goes there if the split already
// shows it. Another board's split doesn't count, and a split gone since
// tmux was asked is reopened.
func TestSplitBesideTheBoard(t *testing.T) {
	a, other := hostedAgent(), otherAgent()
	split := tmux.Viewer{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}
	opened := opening{split: true, board: Ref{TTY: boardTTY}, cmd: Command{Attn: attnPath, Verb: Attach, ID: a.ID, Beside: boardTTY}}
	for _, tt := range []struct {
		name    string
		viewers map[string][]tmux.Viewer
		moveErr error
		moves   []moved
		focused []Ref
		opened  []opening
	}{
		{"no split", nil, nil, nil, nil, []opening{opened}},
		{"another board's split", map[string][]tmux.Viewer{other.RunID: {{TTY: "/dev/ttys031", PID: 310, Beside: "/dev/ttys002"}}}, nil, nil, nil, []opening{opened}},
		{"the board's own tab, as it shows another in its place", map[string][]tmux.Viewer{other.RunID: {{TTY: boardTTY, PID: 300, Beside: boardTTY}}}, nil, nil, nil, []opening{opened}},
		{"its split showing another agent", map[string][]tmux.Viewer{other.RunID: {split}}, nil,
			[]moved{{v: withRun(split, other.RunID), run: a.RunID}}, []Ref{{TTY: split.TTY, ID: notedID}}, nil},
		{"its split showing another, this one in a tab", map[string][]tmux.Viewer{other.RunID: {split}, a.RunID: {{TTY: "/dev/ttys030", PID: 300}}}, nil,
			[]moved{{v: withRun(split, other.RunID), run: a.RunID}}, []Ref{{TTY: split.TTY, ID: notedID}}, nil},
		{"its split showing this agent", map[string][]tmux.Viewer{a.RunID: {split}}, nil, nil, []Ref{{TTY: split.TTY, ID: notedID}}, nil},
		{"its split gone since", map[string][]tmux.Viewer{other.RunID: {split}}, fmt.Errorf("%w: %s", tmux.ErrNoClient, split.TTY),
			[]moved{{v: withRun(split, other.RunID), run: a.RunID}}, nil, []opening{opened}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm := &fakeTmux{viewers: tt.viewers, moveErr: tt.moveErr}
			h, iterm, _ := here(model.TerminalITerm2, tm)
			if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(tm.moves, tt.moves) || !slices.Equal(iterm.focused, tt.focused) || !slices.Equal(iterm.opened, tt.opened) {
				t.Errorf("moved %+v, focused %+v, opened %+v\nwant %+v, %+v, %+v", tm.moves, iterm.focused, iterm.opened, tt.moves, tt.focused, tt.opened)
			}
		})
	}
}

// b switches the split in place with the given status line setting and
// view, which decide the line the split shows.
func TestSplitMovesWithTheSetting(t *testing.T) {
	a, other := hostedAgent(), otherAgent()
	split := tmux.Viewer{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}
	tm := &fakeTmux{viewers: map[string][]tmux.Viewer{other.RunID: {split}}}
	h, _, _ := here(model.TerminalITerm2, tm)
	if err := h.Split(t.Context(), a, model.StatusLineBoard, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tm.lines, []model.StatusLine{model.StatusLineBoard}) || !slices.Equal(tm.views, []model.View{model.ViewFull}) {
		t.Errorf("moved with %q in %q, want board in full", tm.lines, tm.views)
	}
}

// u, resuming an agent Claude hasn't listed yet, shows its run in the
// board's split, the run standing in for the agent by its id, which attn
// attach accepts like an agent's: with no split, one opens on the run id;
// with the split showing another agent, it switches to the run in place.
// A run on another host opens in a split of its own, this Mac's tmux not
// running it.
func TestSplitARunNotYetListed(t *testing.T) {
	const run = "r-0000000000ff"
	starting := model.Agent{ID: run, RunID: run, Runtime: model.RuntimeTmux}
	other := otherAgent()
	split := tmux.Viewer{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}

	tm := &fakeTmux{}
	h, iterm, _ := here(model.TerminalITerm2, tm)
	if err := h.Split(t.Context(), starting, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	want := []opening{{split: true, board: Ref{TTY: boardTTY}, cmd: Command{Attn: attnPath, Verb: Attach, ID: run, Beside: boardTTY}}}
	if !slices.Equal(iterm.opened, want) || len(tm.moves) != 0 {
		t.Errorf("no split: opened %+v, moved %+v; want %+v", iterm.opened, tm.moves, want)
	}

	tm = &fakeTmux{viewers: map[string][]tmux.Viewer{other.RunID: {split}}}
	h, iterm, _ = here(model.TerminalITerm2, tm)
	if err := h.Split(t.Context(), starting, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	if moves := []moved{{v: withRun(split, other.RunID), run: run}}; !slices.Equal(tm.moves, moves) || len(iterm.opened) != 0 {
		t.Errorf("the split showing another: moved %+v, opened %+v; want %+v", tm.moves, iterm.opened, moves)
	}

	onBox := model.Agent{ID: "box/" + run, RunID: "box/" + run, Runtime: model.RuntimeTmux, Host: "box"}
	tm = &fakeTmux{viewers: map[string][]tmux.Viewer{other.RunID: {split}}}
	h, iterm, _ = here(model.TerminalITerm2, tm)
	if err := h.Split(t.Context(), onBox, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	want = []opening{{split: true, board: Ref{TTY: boardTTY}, cmd: Command{Attn: attnPath, Verb: Attach, ID: onBox.ID, Beside: boardTTY}}}
	if !slices.Equal(iterm.opened, want) || len(tm.moves) != 0 {
		t.Errorf("a run on box: opened %+v, moved %+v; want %+v", iterm.opened, tm.moves, want)
	}
}

// When b can't bring the split to the front, it returns ErrShownNotFocused
// and opens nothing, since the agent is in the split regardless; an
// unresponsive app is given up on focusAhead before b's deadline.
func TestSplitShownNotFocused(t *testing.T) {
	a, other := hostedAgent(), otherAgent()
	split := tmux.Viewer{TTY: "/dev/ttys031", PID: 310, ID: notedID, Beside: boardTTY}
	denied := fmt.Errorf("iTerm2: %w", ErrNotPermitted)
	for _, tt := range []struct {
		name  string
		shows string
		moves int
	}{
		{"switched to it", other.RunID, 1},
		{"there already", a.RunID, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tm := &fakeTmux{viewers: map[string][]tmux.Viewer{tt.shows: {split}}}
			h, iterm, _ := here(model.TerminalITerm2, tm)
			iterm.focusErr = denied
			err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen)
			if !errors.Is(err, ErrShownNotFocused) || !errors.Is(err, ErrNotPermitted) || len(tm.moves) != tt.moves || len(iterm.opened) != 0 {
				t.Errorf("%v, moved %d, opened %d; want ErrShownNotFocused for ErrNotPermitted, %d moved, none opened", err, len(tm.moves), len(iterm.opened), tt.moves)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		const budget = 5 * time.Second
		tm := &fakeTmux{viewers: map[string][]tmux.Viewer{other.RunID: {split}}}
		h, iterm, _ := here(model.TerminalITerm2, tm)
		iterm.focusHangs = true
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		defer cancel()
		start := time.Now()
		err := h.Split(ctx, a, model.StatusLineOn, model.ViewZen)
		if took := time.Since(start); took != budget-focusAhead || !errors.Is(err, ErrShownNotFocused) || !errors.Is(err, context.DeadlineExceeded) || len(tm.moves) != 1 {
			t.Errorf("an app that doesn't answer: %v after %s, moved %d; want ErrShownNotFocused after %s, the split moved", err, took, len(tm.moves), budget-focusAhead)
		}
	})
}

// withRun returns v showing run.
func withRun(v tmux.Viewer, run string) tmux.Viewer {
	v.Run = run
	return v
}

// In Ghostty, the board's split is found by the id attn attach recorded,
// else by the id Ghostty gave it when the board opened it, even after b
// switched it to another agent; an id Ghostty no longer has is forgotten,
// and the split still shows the agent.
func TestSplitInGhostty(t *testing.T) {
	a, other := hostedAgent(), otherAgent()
	tm := &fakeTmux{}
	h, _, ghostty := here(model.TerminalGhostty, tm)
	ghostty.ids, ghostty.closed = []string{"split"}, map[string]bool{}
	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	// What the split's attn attach recorded: the board's terminal, and no id
	// (Ghostty didn't answer).
	tm.viewers[a.RunID] = []tmux.Viewer{{TTY: "/dev/ttys041", PID: 410, Beside: boardTTY}}
	if err := h.Split(t.Context(), other, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	if want := []Ref{{ID: "split"}}; len(tm.moves) != 1 || tm.moves[0].run != other.RunID || !slices.Equal(ghostty.focused, want) || len(ghostty.opened) != 1 {
		t.Errorf("moved %+v, focused %+v, opened %d; want the split moved to the other, focused by Ghostty's id", tm.moves, ghostty.focused, len(ghostty.opened))
	}
	ghostty.focused = nil
	if err := h.Enter(t.Context(), other); err != nil || !slices.Equal(ghostty.focused, []Ref{{ID: "split"}}) {
		t.Errorf("Enter on the agent in the split: %v, focused %+v", err, ghostty.focused)
	}
	ghostty.closed["split"] = true
	ghostty.focused = nil
	if err := h.Split(t.Context(), other, model.StatusLineOn, model.ViewZen); err != nil || !slices.Equal(ghostty.focused, []Ref{{ID: "split"}}) {
		t.Errorf("b on the agent in a split Ghostty can't find: %v, focused %+v", err, ghostty.focused)
	}
	ghostty.focused = nil
	if err := h.Split(t.Context(), other, model.StatusLineOn, model.ViewZen); err != nil || len(ghostty.focused) != 0 {
		t.Errorf("b again, the split's id forgotten: %v, focused %+v; want nothing asked", err, ghostty.focused)
	}
}

// What Enter, Split and Shell refuse, and how their failures come back:
// typed, for the board to fall back on, with nothing opened where it
// mustn't be.
func TestOpeningRefused(t *testing.T) {
	a := hostedAgent()
	there := a
	there.Cwd = t.TempDir()
	file := filepath.Join(there.Cwd, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	notDir := a
	notDir.Cwd = file
	unknown := a
	unknown.Cwd = ""
	ended := a
	ended.Activity, ended.Runtime, ended.RunID = model.ActivityEnded, "", ""
	adopted := a
	adopted.Runtime, adopted.RunID, adopted.Terminal = "", "", model.TerminalITerm2
	denied := fmt.Errorf("iTerm2: %w", ErrNotPermitted)
	split := map[string][]tmux.Viewer{"r-00000000000c": {{TTY: "/dev/ttys031", PID: 310, Beside: boardTTY}}}
	// beside is b's Split, with the status line on, the default.
	beside := func(h *Here, ctx context.Context, a model.Agent) error {
		return h.Split(ctx, a, model.StatusLineOn, model.ViewZen)
	}
	for _, tt := range []struct {
		name     string
		board    model.Terminal
		agent    model.Agent
		tmux     *fakeTmux
		focusErr error
		openErr  error
		do       func(*Here, context.Context, model.Agent) error
		want     error
		opened   int
	}{
		{"Enter, its run ended", model.TerminalITerm2, ended, &fakeTmux{}, nil, nil, (*Here).Enter, ErrRunEnded, 0},
		{"Enter, attn's tmux has no such run", model.TerminalITerm2, a, &fakeTmux{err: fmt.Errorf("%w: r-00000000000a", tmux.ErrNoSession)}, nil, nil, (*Here).Enter, ErrRunEnded, 0},
		{"Enter, no tmux server", model.TerminalITerm2, a, &fakeTmux{err: tmux.ErrNoServer}, nil, nil, (*Here).Enter, ErrRunEnded, 0},
		{"Enter, an agent attn didn't start", model.TerminalITerm2, adopted, &fakeTmux{}, nil, nil, (*Here).Enter, ErrUnsupported, 0},
		{"Enter, the board in tmux", model.TerminalTmux, a, &fakeTmux{}, nil, nil, (*Here).Enter, ErrCantOpen, 0},
		{"Enter, the board somewhere attn can't tell", "", a, &fakeTmux{}, nil, nil, (*Here).Enter, ErrCantOpen, 0},
		{"Enter, scripting denied", model.TerminalITerm2, a, &fakeTmux{}, nil, denied, (*Here).Enter, ErrNotPermitted, 1},
		{"Enter, focusing denied", model.TerminalITerm2, a, &fakeTmux{viewers: map[string][]tmux.Viewer{a.RunID: {{TTY: "/dev/ttys030", PID: 300}}}}, denied, nil, (*Here).Enter, ErrNotPermitted, 0},
		{"Split, an agent attn didn't start", model.TerminalITerm2, adopted, &fakeTmux{}, nil, nil, beside, ErrUnsupported, 0},
		{"Split, its run ended", model.TerminalITerm2, ended, &fakeTmux{}, nil, nil, beside, ErrRunEnded, 0},
		{"Split, no tmux server", model.TerminalITerm2, a, &fakeTmux{err: tmux.ErrNoServer}, nil, nil, beside, ErrRunEnded, 0},
		{"Split, attn's tmux has no such run", model.TerminalITerm2, a, &fakeTmux{viewers: split, moveErr: fmt.Errorf("%w: r-00000000000a", tmux.ErrNoSession)}, nil, nil, beside, ErrRunEnded, 0},
		{"Split, no split, attn's tmux has no such run", model.TerminalITerm2, a, &fakeTmux{ended: []string{a.RunID}}, nil, nil, beside, ErrRunEnded, 0},
		{"Split, the split's switch failing", model.TerminalITerm2, a, &fakeTmux{viewers: split, moveErr: errors.New("tmux: protocol version mismatch")}, nil, nil, beside, nil, 0},
		{"Split, the board in Terminal.app", model.TerminalApple, a, &fakeTmux{}, nil, nil, beside, ErrCantOpen, 0},
		{"Split, scripting denied", model.TerminalITerm2, a, &fakeTmux{}, nil, denied, beside, ErrNotPermitted, 1},
		{"Shell, the board in VS Code", model.TerminalVSCode, a, &fakeTmux{}, nil, nil, (*Here).Shell, ErrCantOpen, 0},
		{"Shell, attn's path", model.TerminalITerm2, there, &fakeTmux{}, nil, fmt.Errorf("%w: %q", ErrPath, "/My Tools/attn"), (*Here).Shell, ErrPath, 1},
		{"Shell, its folder gone", model.TerminalITerm2, a, &fakeTmux{}, nil, nil, (*Here).Shell, ErrNoFolder, 0},
		{"Shell, its folder a file", model.TerminalGhostty, notDir, &fakeTmux{}, nil, nil, (*Here).Shell, ErrNoFolder, 0},
		{"Shell, its folder unknown", model.TerminalITerm2, unknown, &fakeTmux{}, nil, nil, (*Here).Shell, ErrNoFolder, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, iterm, ghostty := here(tt.board, tt.tmux)
			iterm.focusErr, iterm.openErr = tt.focusErr, tt.openErr
			err := tt.do(h, t.Context(), tt.agent)
			if tt.want == nil && err == nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("%v, want %v", err, tt.want)
			}
			if opened := len(iterm.opened) + len(ghostty.opened); opened != tt.opened {
				t.Errorf("opened %d, want %d", opened, tt.opened)
			}
		})
	}
	// A listing that fails otherwise opens nothing, since attn attach would
	// fail on it too.
	for name, do := range map[string]func(*Here, context.Context, model.Agent) error{"Enter": (*Here).Enter, "Split": beside} {
		h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{err: errors.New("tmux: protocol version mismatch")})
		if err := do(h, t.Context(), a); err == nil || errors.Is(err, ErrShownElsewhere) || len(iterm.opened) != 0 {
			t.Errorf("%s, a failed listing: %v, opened %d", name, err, len(iterm.opened))
		}
	}
	if (&Here{}).CanOpen() {
		t.Error("the zero Here opens")
	}
}

// attn's tmux gets viewersTimeout to say which terminals show the runs;
// slower is ErrTmuxStuck, distinct from an unresponsive terminal app, and
// nothing opens. Enter's own deadline expiring first isn't ErrTmuxStuck.
func TestEnterWhenAttnsTmuxIsStuck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := hostedAgent()
		beside := func(h *Here, ctx context.Context, a model.Agent) error {
			return h.Split(ctx, a, model.StatusLineOn, model.ViewZen)
		}
		for name, do := range map[string]func(*Here, context.Context, model.Agent) error{"Enter": (*Here).Enter, "Split": beside} {
			h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{hangs: true})
			start := time.Now()
			err := do(h, t.Context(), a)
			if took := time.Since(start); !errors.Is(err, ErrTmuxStuck) || !errors.Is(err, context.DeadlineExceeded) || took != viewersTimeout || len(iterm.opened) != 0 {
				t.Errorf("%s: %v after %s, opened %d; want ErrTmuxStuck after %s, nothing opened", name, err, took, len(iterm.opened), viewersTimeout)
			}
		}
		h, _, _ := here(model.TerminalITerm2, &fakeTmux{hangs: true})
		ctx, cancel := context.WithTimeout(t.Context(), viewersTimeout/2)
		defer cancel()
		if err := h.Enter(ctx, a); errors.Is(err, ErrTmuxStuck) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Enter's own time run out: %v", err)
		}
	})
}

// Shell's check of the agent's folder ends with its context, though a
// stat ignores contexts (one on a hung network mount waits forever), and
// opens nothing, then or when the stat ends. Time is synctest's.
func TestShellWhenItsFolderHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{})
		hung := make(chan struct{})
		h.stat = func(string) (fs.FileInfo, error) {
			<-hung
			return nil, fs.ErrNotExist
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := h.Shell(ctx, hostedAgent()); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNoFolder) {
			t.Errorf("%v, want the context's error", err)
		}
		close(hung)
		synctest.Wait()
		if len(iterm.opened) != 0 {
			t.Errorf("opened %+v", iterm.opened)
		}
	})
}

// The board's split runs attn attach --beside the board's terminal for a
// hosted agent, and a shell's split runs attn shell for any agent, ended
// or adopted too, by id alone, and is never the board's split; the
// board's home, when ATTN_HOME names one, goes with them.
func TestSplitAndShell(t *testing.T) {
	a := hostedAgent()
	a.Cwd = t.TempDir()
	adopted := a
	adopted.Runtime, adopted.RunID, adopted.Terminal = "", "", model.TerminalITerm2
	ended := a
	ended.Activity, ended.Runtime, ended.RunID = model.ActivityEnded, "", ""
	h, _, ghostty := here(model.TerminalGhostty, &fakeTmux{})
	h.Home = "/var/folders/xx/T/attn1/h"
	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	for _, b := range []model.Agent{adopted, ended} {
		if err := h.Shell(t.Context(), b); err != nil {
			t.Fatal(err)
		}
	}
	board := Ref{TTY: boardTTY}
	want := []opening{
		{split: true, board: board, cmd: Command{Attn: attnPath, Home: h.Home, Verb: Attach, ID: a.ID, Beside: boardTTY}},
		{split: true, board: board, cmd: Command{Attn: attnPath, Home: h.Home, Verb: Shell, ID: a.ID}},
		{split: true, board: board, cmd: Command{Attn: attnPath, Home: h.Home, Verb: Shell, ID: a.ID}},
	}
	if !slices.Equal(ghostty.opened, want) {
		t.Errorf("opened %+v\nwant %+v", ghostty.opened, want)
	}
	if h.split != (Ref{ID: "ghostty-terminal-7"}) || len(h.keptTabs(a)) != 0 {
		t.Errorf("kept the split %+v, tabs %+v; want the agent's split alone", h.split, h.keptTabs(a))
	}
}

// Against real tmux on a private socket: Enter finds and focuses the
// client attached to the agent's run by its tty; once it detaches, front
// finds none and Enter opens a tab.
func TestEnterFindsTheClientAttached(t *testing.T) {
	srv, bin := tmuxServer(t)
	const run = "r-0000000000aa"
	work := t.TempDir()
	if _, err := srv.Create(t.Context(), tmux.Spec{ID: run, Dir: work, Argv: []string{"/bin/sleep", "600"}, Env: []string{"PATH=/usr/bin:/bin"}}); err != nil {
		t.Fatal(err)
	}
	c, err := srv.AttachCommand(t.Context(), run, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
	if err != nil {
		t.Fatal(err)
	}
	client := attachIn(t, c)
	waitFor(t, "the client to attach", func() bool {
		v, err := srv.Viewers(t.Context(), run)
		return err == nil && len(v) == 1
	})
	a := hostedAgent()
	a.RunID = run
	h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{})
	h.Tmux = srv
	h.Locate = inITerm2(client.Process.Pid)
	if err := h.Enter(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	tty, err := platform.ProcInfo(client.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Ref{{TTY: tty.TTY}}; !slices.Equal(iterm.focused, want) || len(iterm.opened) != 0 {
		t.Fatalf("focused %+v, opened %+v; want %+v", iterm.focused, iterm.opened, want)
	}

	if err := client.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the client to go", func() bool {
		v, err := srv.Viewers(t.Context(), run)
		return err == nil && len(v) == 0
	})
	if err := h.front(t.Context(), a); !errors.Is(err, ErrNotShown) || len(iterm.opened) != 0 {
		t.Errorf("front with none attached: %v, opened %d; want ErrNotShown, nothing opened", err, len(iterm.opened))
	}
	if err := h.Enter(t.Context(), a); err != nil || len(iterm.opened) != 1 || len(iterm.focused) != 1 {
		t.Errorf("with none attached: %v, opened %d, focused %d; want a tab opened", err, len(iterm.opened), len(iterm.focused))
	}
	kill(t, srv, bin)
	if err := h.Enter(t.Context(), a); !errors.Is(err, ErrRunEnded) {
		t.Errorf("with the server gone: %v, want ErrRunEnded", err)
	}
}

// Against real tmux on a private socket: b on an agent open in a tab
// switches the board's split to it in place, detaching the tab's client,
// keeps the split marked as the board's, and focuses it; b again only
// goes there.
func TestSplitMovesInPlace(t *testing.T) {
	srv, _ := tmuxServer(t)
	const shown, moved = "r-0000000000ab", "r-0000000000ac"
	for _, run := range []string{shown, moved} {
		if _, err := srv.Create(t.Context(), tmux.Spec{ID: run, Dir: t.TempDir(), Argv: []string{"/bin/sleep", "600"}, Env: []string{"PATH=/usr/bin:/bin"}}); err != nil {
			t.Fatal(err)
		}
	}
	attach := func(run string) (*exec.Cmd, string) {
		t.Helper()
		c, err := srv.AttachCommand(t.Context(), run, "", model.PlaceTab, model.StatusLineOn, model.ViewFull)
		if err != nil {
			t.Fatal(err)
		}
		client := attachIn(t, c)
		waitFor(t, "the client to attach", func() bool {
			v, err := srv.Viewers(t.Context(), run)
			return err == nil && len(v) == 1
		})
		p, err := platform.ProcInfo(client.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		return client, p.TTY
	}
	split, splitTTY := attach(shown)
	tab, _ := attach(moved)
	if err := srv.SetViewer(t.Context(), shown, tmux.Viewer{TTY: splitTTY, PID: split.Process.Pid, Beside: boardTTY}); err != nil {
		t.Fatal(err)
	}
	a := hostedAgent()
	a.RunID = moved
	h, iterm, _ := here(model.TerminalITerm2, &fakeTmux{})
	h.Tmux = srv
	h.Locate = inITerm2(split.Process.Pid)

	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	if err := tab.Wait(); err != nil {
		t.Errorf("the tab's attn attach: %v, want exit 0 as it let go of the agent", err)
	}
	v, err := srv.Viewers(t.Context(), moved)
	if want := []tmux.Viewer{{TTY: splitTTY, PID: split.Process.Pid, Run: moved, Beside: boardTTY}}; err != nil || !slices.Equal(v, want) {
		t.Errorf("showing it: %+v, %v; want the split alone, still the board's, %+v", v, err, want)
	}
	if want := []Ref{{TTY: splitTTY}}; !slices.Equal(iterm.focused, want) || len(iterm.opened) != 0 {
		t.Errorf("focused %+v, opened %+v; want the split brought to the front, nothing opened", iterm.focused, iterm.opened)
	}
	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil || len(iterm.focused) != 2 || len(iterm.opened) != 0 {
		t.Errorf("b again: %v, focused %+v, opened %d; want the split again", err, iterm.focused, len(iterm.opened))
	}
}

// inITerm2 locates processes from the kernel's table, except client, which
// it reports as a child of iTerm2.
func inITerm2(client int) func(int) (locate.Place, error) {
	proc := func(pid int) (platform.Proc, error) {
		if pid == 999 {
			return platform.Proc{PID: 999, PPID: 1, Comm: "iTermServer-3.7.3"}, nil
		}
		p, err := platform.ProcInfo(pid)
		if pid == client {
			p.PPID = 999
		}
		return p, err
	}
	return func(pid int) (locate.Place, error) { return locate.Process(pid, proc) }
}

// tmuxServer returns attn's tmux server in a directory short enough for
// its socket, its panes running this test binary as attn exec-run, killed
// when the test ends; it skips without tmux 3.5 or later.
func tmuxServer(t *testing.T) (*tmux.Server, string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "tmx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("remove %s: %v", dir, err)
		}
	})
	srv := tmux.New(filepath.Join(dir, "tmux"), tmux.Options{Env: os.Environ(), Exec: []string{self, execRun}})
	b, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	t.Cleanup(func() { kill(t, srv, b.Path) })
	return srv, b.Path
}

// kill ends srv's server, if running, and waits until it is gone.
func kill(t *testing.T, srv *tmux.Server, bin string) {
	t.Helper()
	if _, err := srv.List(context.Background()); errors.Is(err, tmux.ErrNoServer) {
		return
	}
	if out, err := exec.Command(bin, "-S", srv.Socket(), "kill-server").CombinedOutput(); err != nil {
		t.Errorf("kill attn's tmux server: %v: %s", err, out)
	}
	waitFor(t, "the server to go", func() bool {
		_, err := srv.List(context.Background())
		return errors.Is(err, tmux.ErrNoServer)
	})
}

// attachIn runs c, a tmux client, in a pseudo-terminal, discarding its
// output, until it exits or the test ends.
func attachIn(t *testing.T, c tmux.Command) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	ptm, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		// Until the terminal closes; what tmux draws isn't checked.
		_, _ = io.Copy(io.Discard, ptm)
	}()
	t.Cleanup(func() {
		// The client may have exited already, killed by the test.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		ptm.Close()
		<-drained
	})
	return cmd
}

// waitFor waits up to 10 s for cond, naming what it waited for.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 10s for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// tabsByTTY is a terminal app that opens tabs but no splits, and finds its
// terminals by tty, as Ghostty on Linux.
type tabsByTTY struct{ app *fakeApp }

func (f tabsByTTY) CanFocus(ref Ref) bool                              { return f.app.CanFocus(ref) }
func (f tabsByTTY) Focus(ctx context.Context, ref Ref) (string, error) { return f.app.Focus(ctx, ref) }
func (tabsByTTY) FindsByTTY()                                          {}
func (f tabsByTTY) OpenTab(ctx context.Context, board Ref, cmd Command) (Ref, error) {
	return f.app.OpenTab(ctx, board, cmd)
}

// In a terminal that opens tabs alone, o opens one, and goes to the terminal
// showing the agent by its tty, whoever opened it; b and s open nothing.
func TestTabsWithoutSplits(t *testing.T) {
	a := hostedAgent()
	a.Cwd = t.TempDir()
	tm := &fakeTmux{}
	h, _, app := here(model.TerminalGhostty, tm)
	app.id = ""
	h.Focus[model.TerminalGhostty], h.Open[model.TerminalGhostty] = tabsByTTY{app}, tabsByTTY{app}
	if !h.CanOpen() || h.CanSplit() {
		t.Fatalf("CanOpen %v, CanSplit %v", h.CanOpen(), h.CanSplit())
	}
	if err := h.Enter(t.Context(), a); err != nil || len(app.opened) != 1 || app.opened[0].split {
		t.Fatalf("Enter: %v, opened %+v", err, app.opened)
	}
	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); !errors.Is(err, ErrCantOpen) {
		t.Errorf("Split: %v", err)
	}
	remote := a
	remote.Host = "box"
	if err := h.Split(t.Context(), remote, model.StatusLineOn, model.ViewZen); !errors.Is(err, ErrCantOpen) {
		t.Errorf("Split, on another host: %v", err)
	}
	if err := h.Shell(t.Context(), a); !errors.Is(err, ErrCantOpen) {
		t.Errorf("Shell: %v", err)
	}

	h.Locate = func(int) (locate.Place, error) { return locate.Place{App: model.TerminalGhostty}, nil }
	tm.viewers[a.RunID] = []tmux.Viewer{{TTY: "/dev/pts/7", PID: 700}}
	for name, do := range map[string]func(*Here, context.Context, model.Agent) error{"Enter": (*Here).GoTo, "o": (*Here).Enter} {
		app.focused = nil
		if err := do(h, t.Context(), a); err != nil || !slices.Equal(app.focused, []Ref{{TTY: "/dev/pts/7", Title: a.Title}}) {
			t.Errorf("%s on one a terminal shows: %v, focused %+v", name, err, app.focused)
		}
	}
	if len(app.opened) != 1 {
		t.Errorf("opened %+v", app.opened)
	}
}

// windowApp is a terminal app that opens tabs and windows but no splits, as
// Ghostty on Linux.
type windowApp struct{ tabsByTTY }

func (f windowApp) OpenWindow(_ context.Context, board Ref, cmd Command) (Ref, error) {
	return f.app.open(true, board, cmd)
}

// Where the app can't split, b and s open a window, running what a split would:
// the one window is switched to the next agent in place, then brought forward by
// the title that agent's run gives it, less its harness's mark.
func TestWindowsBesideTheBoard(t *testing.T) {
	a, other := hostedAgent(), otherAgent()
	a.Cwd = t.TempDir()
	tm := &fakeTmux{titles: map[string]string{other.RunID: "◐ Fix the build"}}
	h, _, app := here(model.TerminalGhostty, tm)
	app.id = ""
	h.Focus[model.TerminalGhostty], h.Open[model.TerminalGhostty] = windowApp{tabsByTTY{app}}, windowApp{tabsByTTY{app}}
	h.Locate = func(int) (locate.Place, error) { return locate.Place{App: model.TerminalGhostty}, nil }
	if !h.CanSplit() || !h.OpensWindows() {
		t.Fatalf("CanSplit %v, OpensWindows %v", h.CanSplit(), h.OpensWindows())
	}
	tm.viewers[a.RunID] = nil
	if err := h.Split(t.Context(), a, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	if err := h.Shell(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	board := Ref{TTY: boardTTY}
	want := []opening{
		{split: true, board: board, cmd: Command{Attn: attnPath, Verb: Attach, ID: a.ID, Beside: boardTTY}},
		{split: true, board: board, cmd: Command{Attn: attnPath, Verb: Shell, ID: a.ID}},
	}
	for i := range app.opened {
		app.opened[i].cmd.Home = ""
	}
	if !slices.Equal(app.opened, want) {
		t.Fatalf("opened %+v, want %+v", app.opened, want)
	}

	window := tmux.Viewer{TTY: "/dev/pts/7", PID: 700, Beside: boardTTY}
	tm.viewers[a.RunID] = []tmux.Viewer{window}
	if err := h.Split(t.Context(), other, model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	if len(tm.moves) != 1 || tm.moves[0].run != other.RunID || len(app.opened) != 2 || !slices.Equal(app.focused, []Ref{{TTY: window.TTY, Title: "Fix the build"}}) {
		t.Errorf("another agent: moves %+v, opened %d, focused %+v", tm.moves, len(app.opened), app.focused)
	}

	app.focusErr = ErrWindowBehind
	if err := h.Split(t.Context(), other, model.StatusLineOn, model.ViewZen); !errors.Is(err, ErrShownNotFocused) || !errors.Is(err, ErrWindowBehind) {
		t.Errorf("the window stays behind: %v", err)
	}
	if splits, _, _ := here(model.TerminalITerm2, tm); splits.OpensWindows() || !splits.CanSplit() {
		t.Error("an app that splits opens windows")
	}
}

func TestUnmarked(t *testing.T) {
	for title, want := range map[string]string{
		"✳ Fix it": "Fix it", "⠂ Fix it": "Fix it", "Fix it": "Fix it", "OC | Fix it": "OC | Fix it",
		"2 things": "2 things", "✳": "✳", "✳ ": "", "": "",
	} {
		if got := unmarked(title); got != want {
			t.Errorf("%q: %q, want %q", title, got, want)
		}
	}
}
