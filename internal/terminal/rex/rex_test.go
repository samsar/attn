package rex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

// The ids are made up, in Rex's shapes; the answers are Rex's, recorded
// with their ids and names faked (testdata).
const (
	boardSession = "session:01a19caf-0000-7000-8000-00000000000a"
	boardBlock   = "block:01a19caf-0000-7000-8000-00000000000b"
	boardWindow  = "window:01a19caf-0000-7000-8000-00000000000c"
	board        = boardSession + "/" + boardBlock
	// otherSession's panes are 11 and 14, in windows 13 and 15.
	otherSession = "session:01a18d62-0000-7000-8000-000000000012"
	otherPane    = otherSession + "/block:01a19cb1-0000-7000-8000-000000000011"
	otherWindow  = "window:01a18d62-0000-7000-8000-000000000013"
	gonePane     = otherSession + "/block:01a19cb1-0000-7000-8000-0000000000ff"
	// The board's session has two more panes: a split in the board's tab, and
	// one in another tab, 17.
	boardSplit = boardSession + "/block:01a19cb1-0000-7000-8000-000000000016"
	boardTab   = boardSession + "/block:01a19cb1-0000-7000-8000-000000000018"
	tabWindow  = "window:01a19caf-0000-7000-8000-000000000017"
	newWindow  = "window:01a19cb1-0000-7000-8000-00000000000d" // window-new.json's
	appClient  = "client:01a19291-0000-7000-8000-0000000000c1"
	attn       = "/Users/test/Library/Application Support/attn tools/attn"
)

// The CLI's failures, as procutil reports them, in Rex's own words.
var (
	notFoundErr = &procutil.ExitError{Code: exitNotFound, Stderr: `Error: stream response "control-3" failed: block not found in any window (status=404 code=not_found)`}
	noServerErr = &procutil.ExitError{Code: exitNoServer, Stderr: "Error: no Rex server is running at /Users/test/Library/Application Support/rex/server.sock, and autostart is disabled"}
	refusedErr  = &procutil.ExitError{Code: 1, Stderr: "Error: Rex.app is not accepting actions. Turn on Remote Control in its Settings under Rex Server."}
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeRex is a test's Rex CLI: the panes its server has, by id, and its
// answer to each kind of call, with every call recorded. Without a server,
// every call fails as the real CLI does then.
type fakeRex struct {
	t     *testing.T
	panes []string
	// windows maps a pane id to the window block inspect reports; any
	// other pane gets block-inspect.json's, the board's.
	windows  map[string]string
	listing  []byte
	listErr  error
	clients  []byte
	selected error
	opened   []byte
	noServer bool
	// activateErr is the result of bringing Rex to the front.
	activateErr error

	calls     [][]string
	activated int
}

func newFakeRex(t *testing.T) *fakeRex {
	t.Helper()
	return &fakeRex{t: t, panes: []string{board, otherPane, boardSplit, boardTab}, windows: map[string]string{boardTab: tabWindow}, listing: fixture(t, "blocks.json"), clients: fixture(t, "client-ls.json"), opened: fixture(t, "window-new.json")}
}

func (f *fakeRex) run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	if f.noServer {
		return nil, noServerErr
	}
	switch {
	case len(args) == 4 && args[0] == "api" && args[2] == "session.focus_block":
		var target map[string]string
		if err := json.Unmarshal([]byte(args[3]), &target); err != nil || len(target) != 2 {
			f.t.Errorf("focus_block with %q", args[3])
		}
		return f.has(target["session_id"] + "/" + target["block_id"])
	case args[0] == "do":
		if !slices.Equal(args, []string{"do", "-e", blocksScript, "--json"}) {
			f.t.Errorf("rex %q", args)
		}
		return f.listing, f.listErr
	case slices.Equal(args, []string{"client", "ls", "--json"}):
		return f.clients, nil
	case args[0] == "block":
		if len(args) != 6 || args[1] != "inspect" || args[2] != "-s" || args[5] != "--json" {
			f.t.Errorf("rex %q", args)
		}
		if _, err := f.has(args[3] + "/" + args[4]); err != nil {
			return nil, err
		}
		if window, ok := f.windows[args[3]+"/"+args[4]]; ok {
			return []byte(`{"block": {"window_id": "` + window + `"}}`), nil
		}
		return fixture(f.t, "block-inspect.json"), nil
	case args[0] == "-C":
		return nil, f.selected
	case args[0] == "window", args[0] == "split":
		session := args[slices.Index(args, "-s")+1]
		if _, err := f.has(session + "/" + boardBlock); err != nil {
			return nil, err
		}
		return f.opened, nil
	case args[0] == "send", args[0] == "send-key":
		return f.has(args[2] + "/" + args[4])
	}
	f.t.Errorf("rex %q: no such call", args)
	return nil, errors.New("no such call")
}

// has answers a call about pane as Rex does: {"revision"} while it has
// it, not found otherwise.
func (f *fakeRex) has(pane string) ([]byte, error) {
	if !slices.Contains(f.panes, pane) {
		return nil, notFoundErr
	}
	return []byte(`{"revision": 4}`), nil
}

// verbs returns each call's first word, or -C's action after its client.
func (f *fakeRex) verbs() []string {
	var verbs []string
	for _, c := range f.calls {
		switch c[0] {
		case "api":
			verbs = append(verbs, c[2])
		case "-C":
			verbs = append(verbs, c[1]+" "+c[3])
		default:
			verbs = append(verbs, c[0])
		}
	}
	return verbs
}

// ttys maps each pane process's pid to its tty, as blocks.json lists them:
// the board's pane and the other session's two.
var ttys = map[int]string{54968: "/dev/ttys006", 55012: "/dev/ttys011", 55040: "/dev/ttys014"}

func ttyOf(pid int) (string, error) {
	if tty, ok := ttys[pid]; ok {
		return tty, nil
	}
	return "", errors.New("no such process")
}

// adapter returns the Rex adapter over f for a board on boardPane ("" for
// a board in another app).
func (f *fakeRex) adapter(boardPane string) Terminal {
	return New(Config{Run: f.run, TTYOf: ttyOf, Board: boardPane, Activate: func(context.Context) error {
		f.activated++
		return f.activateErr
	}})
}

// Focus finds a pane by id, else by tty. A pane outside the board's tab is
// shown in Rex's app at its window, which needs Remote Control; a board in
// another app also activates Rex, unless no app is open. An unfound pane
// or no server is ErrNotFound, two on a tty ErrAmbiguous.
func TestFocus(t *testing.T) {
	for _, tt := range []struct {
		name      string
		board     string
		ref       terminal.Ref
		setup     func(*fakeRex)
		want      string
		err       error
		verbs     []string
		activated int
	}{
		{"the board's own pane", board, terminal.Ref{ID: board, TTY: "/dev/ttys006"}, nil, board, nil,
			[]string{"session.focus_block"}, 0},
		{"by id, in the board's tab", board, terminal.Ref{ID: boardSplit}, nil, boardSplit, nil,
			[]string{"session.focus_block", "block", "block"}, 0},
		{"by id, in another tab of the board's session", board, terminal.Ref{ID: boardTab}, nil, boardTab, nil,
			[]string{"session.focus_block", "block", "block", "client", appClient + " session.select"}, 0},
		{"Remote Control off, another tab of the board's session", board, terminal.Ref{ID: boardTab}, func(f *fakeRex) { f.selected = refusedErr }, boardTab, terminal.ErrRemoteControlOff,
			[]string{"session.focus_block", "block", "block", "client", appClient + " session.select"}, 0},
		{"by id, in another session", board, terminal.Ref{ID: otherPane}, nil, otherPane, nil,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 0},
		{"by id, from a board in another app", "", terminal.Ref{ID: otherPane}, nil, otherPane, nil,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 1},
		{"by its tty, its id gone", board, terminal.Ref{ID: gonePane, TTY: "/dev/ttys011"}, nil, otherPane, nil,
			[]string{"session.focus_block", "do", "session.focus_block", "client", appClient + " session.select"}, 0},
		{"by its tty, no id", "", terminal.Ref{TTY: "/dev/ttys011"}, nil, otherPane, nil,
			[]string{"do", "session.focus_block", "client", appClient + " session.select"}, 1},
		{"Remote Control off, from a board in another app", "", terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.selected = refusedErr }, otherPane, terminal.ErrRemoteControlOff,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 1},
		{"Remote Control off, from a board in Rex", board, terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.selected = refusedErr }, otherPane, terminal.ErrRemoteControlOff,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 0},
		{"Remote Control off, Rex not coming to the front", "", terminal.Ref{ID: otherPane}, func(f *fakeRex) {
			f.selected, f.activateErr = refusedErr, errors.New("bring Rex to the front: exit status 1")
		}, otherPane, terminal.ErrFailed, []string{"session.focus_block", "client", "block", appClient + " session.select"}, 1},
		{"the app failing otherwise", board, terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.selected = &procutil.ExitError{Code: 1, Stderr: "Error: timed out"} }, otherPane, terminal.ErrFailed,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 0},
		{"the app failing otherwise, from a board in another app", "", terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.selected = &procutil.ExitError{Code: 1, Stderr: "Error: timed out"} }, otherPane, terminal.ErrFailed,
			[]string{"session.focus_block", "client", "block", appClient + " session.select"}, 0},
		{"no app open", board, terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.clients = []byte(`{"clients": []}`) }, otherPane, terminal.ErrAppClosed,
			[]string{"session.focus_block", "client"}, 0},
		{"no app open, from a board in another app", "", terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.clients = []byte(`{"clients": []}`) }, otherPane, terminal.ErrAppClosed,
			[]string{"session.focus_block", "client"}, 0},
		{"no pane on its tty", board, terminal.Ref{ID: gonePane, TTY: "/dev/ttys099"}, nil, "", terminal.ErrNotFound,
			[]string{"session.focus_block", "do"}, 0},
		{"its id gone, no tty", board, terminal.Ref{ID: gonePane}, nil, "", terminal.ErrNotFound,
			[]string{"session.focus_block"}, 0},
		{"two panes on its tty", board, terminal.Ref{TTY: "/dev/ttys011"}, func(f *fakeRex) {
			f.listing = []byte(strings.ReplaceAll(string(f.listing), `"pid": 55040`, `"pid": 55012`))
		}, "", terminal.ErrAmbiguous, []string{"do"}, 0},
		{"no panes at all", board, terminal.Ref{TTY: "/dev/ttys011"}, func(f *fakeRex) { f.listing = []byte("{}") }, "", terminal.ErrNotFound,
			[]string{"do"}, 0},
		{"no server", "", terminal.Ref{ID: otherPane, TTY: "/dev/ttys011"}, func(f *fakeRex) { f.noServer = true }, "", terminal.ErrNotFound,
			[]string{"session.focus_block"}, 0},
		{"a listing that fails", board, terminal.Ref{TTY: "/dev/ttys011"}, func(f *fakeRex) { f.listErr = &procutil.ExitError{Code: 1, Stderr: "Error: -e:3: boom"} }, "", terminal.ErrFailed,
			[]string{"do"}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeRex(t)
			if tt.setup != nil {
				tt.setup(f)
			}
			got, err := f.adapter(tt.board).Focus(t.Context(), tt.ref)
			if got != tt.want || !errors.Is(err, tt.err) || (tt.err == nil) != (err == nil) {
				t.Errorf("Focus = %q, %v; want %q, %v", got, err, tt.want, tt.err)
			}
			if !slices.Equal(f.verbs(), tt.verbs) || f.activated != tt.activated {
				t.Errorf("asked Rex %q, brought it to the front %d times; want %q, %d", f.verbs(), f.activated, tt.verbs, tt.activated)
			}
		})
	}
}

// The app is shown the session at the pane's window, through the app's own
// client (the macOS app on this Mac): the listing's window when found by
// tty, or the pane's own, as Rex reports it, when found by id.
func TestFocusShowsTheSessionAtItsWindow(t *testing.T) {
	for _, tt := range []struct {
		ref     terminal.Ref
		session string
		window  string
	}{
		{terminal.Ref{TTY: "/dev/ttys011"}, otherSession, otherWindow},
		{terminal.Ref{ID: otherPane}, otherSession, boardWindow}, // block-inspect.json's
		{terminal.Ref{ID: boardTab}, boardSession, tabWindow},
	} {
		f := newFakeRex(t)
		if _, err := f.adapter(board).Focus(t.Context(), tt.ref); err != nil {
			t.Fatal(err)
		}
		last := f.calls[len(f.calls)-1]
		want := []string{"-C", appClient, "do", "session.select", "--args", `{"session_id":"` + tt.session + `","window_id":"` + tt.window + `"}`}
		if !slices.Equal(last, want) {
			t.Errorf("%+v: rex %q, want %q", tt.ref, last, want)
		}
	}
}

// A listing is trusted whole or not at all: a pane with non-Rex ids, a
// field Rex never lists, or an answer of another shape is ErrFailed,
// focusing nothing.
func TestFocusRefusesAListingOfAnotherShape(t *testing.T) {
	good := string(fixture(t, "blocks.json"))
	for name, listing := range map[string]string{
		"a session that isn't one": strings.Replace(good, `"session:01a18d62-0000-7000-8000-000000000012"`, `"session:x; rm -rf ~"`, 1),
		"a window that isn't one":  strings.Replace(good, `"window:01a18d62-0000-7000-8000-000000000013"`, `"block:01a18d62-0000-7000-8000-000000000013"`, 1),
		"no process":               strings.Replace(good, `"pid": 55012`, `"pid": 0`, 1),
		"a field Rex never lists":  strings.Replace(good, `"pid": 55012`, `"pid": 55012, "title": "x"`, 1),
		"a list for the answer":    `[]`,
		"no JSON":                  `Error: boom`,
	} {
		f := newFakeRex(t)
		f.listing = []byte(listing)
		if _, err := f.adapter(board).Focus(t.Context(), terminal.Ref{TTY: "/dev/ttys011"}); !errors.Is(err, terminal.ErrFailed) || !slices.Equal(f.verbs(), []string{"do"}) {
			t.Errorf("%s: %v, asked %q; want ErrFailed, nothing focused", name, err, f.verbs())
		}
	}
}

// A session or pane Rex can't read during the listing is skipped, not
// fatal: every call after the list is wrapped in pcall and nil answers are
// checked. The script was verified against real Rex; no test here runs
// Lua.
func TestBlocksScriptSkipsWhatFails(t *testing.T) {
	if n := strings.Count(blocksScript, "rex.call("); n != 1 || !strings.Contains(blocksScript, `rex.call("session.list")`) {
		t.Errorf("the script calls Rex unguarded %d times, want only for the list of sessions", n)
	}
	for _, method := range []string{"session.attach", "session.list_blocks", "block.method"} {
		if !strings.Contains(blocksScript, `pcall(rex.call, "`+method+`"`) {
			t.Errorf("the script calls %s unguarded", method)
		}
	}
	for _, checked := range []string{"ipairs(ok and listed and listed.blocks or {})", "if found and p and p.child and p.child.pid then"} {
		if !strings.Contains(blocksScript, checked) {
			t.Errorf("the script reads an answer unchecked: it lacks %q", checked)
		}
	}
}

// A pane is found by a Rex pane id or a tty, and nothing else.
func TestCanFocus(t *testing.T) {
	for _, tt := range []struct {
		ref  terminal.Ref
		want bool
	}{
		{terminal.Ref{ID: board}, true},
		{terminal.Ref{TTY: "/dev/ttys006"}, true},
		{terminal.Ref{ID: "0D5F2A6E-1111-4222-8333-944455556666"}, false},
		{terminal.Ref{TTY: "ttys006", Cwd: "/Users/test/x", Title: "x"}, false},
		{terminal.Ref{}, false},
	} {
		if got := (Terminal{}).CanFocus(tt.ref); got != tt.want {
			t.Errorf("CanFocus(%+v) = %v, want %v", tt.ref, got, tt.want)
		}
	}
	f := newFakeRex(t)
	if _, err := f.adapter(board).Focus(t.Context(), terminal.Ref{Cwd: "/Users/test/x"}); !errors.Is(err, terminal.ErrNotFound) || len(f.calls) != 0 {
		t.Errorf("a ref with nothing to find it by: %v, asked %q", err, f.calls)
	}
}

// A tab opens in the board's session and a split right of the board's
// pane, each running attn by its arguments, so a path with a space works.
// A new tab needs Remote Control to be shown, but opens regardless.
// Without the board's pane nothing is called; a vanished pane is
// ErrNotFound and no server ErrCantOpen.
func TestOpen(t *testing.T) {
	cmd := terminal.Command{Attn: attn, Home: "/Users/test/attn home", Verb: terminal.Attach, ID: "a-0123456789ab", Beside: "/dev/ttys006"}
	argv := []string{"/usr/bin/env", "ATTN_HOME=/Users/test/attn home", attn, "attach", "--beside", "/dev/ttys006", "a-0123456789ab"}
	f := newFakeRex(t)
	a := f.adapter(board)
	ref, err := a.OpenTab(t.Context(), terminal.Ref{TTY: "/dev/ttys006", ID: board}, cmd)
	if want := boardSession + "/block:01a19cb1-0000-7000-8000-00000000000e"; err != nil || ref != (terminal.Ref{ID: want}) {
		t.Errorf("OpenTab = %+v, %v; want %s", ref, err, want)
	}
	f.opened = fixture(t, "split.json")
	ref, err = a.Split(t.Context(), terminal.Ref{TTY: "/dev/ttys006", ID: board}, cmd)
	if want := boardSession + "/block:01a19cb1-0000-7000-8000-00000000000f"; err != nil || ref != (terminal.Ref{ID: want}) {
		t.Errorf("Split = %+v, %v; want %s", ref, err, want)
	}
	want := [][]string{
		append([]string{"window", "new", "-s", boardSession, "--json", "--shell=none", "--"}, argv...),
		{"client", "ls", "--json"},
		{"-C", appClient, "do", "session.select", "--args", `{"session_id":"` + boardSession + `","window_id":"` + newWindow + `"}`},
		append([]string{"split", "-s", boardSession, "-b", boardBlock, "--split=right", "--json", "--shell=none", "--"}, argv...),
	}
	if !slices.EqualFunc(f.calls, want, slices.Equal) {
		t.Errorf("rex %q, want %q", f.calls, want)
	}

	for _, tt := range []struct {
		name  string
		board terminal.Ref
		setup func(*fakeRex)
		err   error
		calls int
	}{
		{"no pane of the board's", terminal.Ref{TTY: "/dev/ttys006"}, nil, terminal.ErrNotFound, 0},
		{"its session gone", terminal.Ref{ID: board}, func(f *fakeRex) { f.panes = nil }, terminal.ErrNotFound, 1},
		{"no server", terminal.Ref{ID: board}, func(f *fakeRex) { f.noServer = true }, terminal.ErrCantOpen, 1},
		{"no pane named", terminal.Ref{ID: board}, func(f *fakeRex) { f.opened = []byte(`{"revision": 2}`) }, nil, 1},
	} {
		f := newFakeRex(t)
		if tt.setup != nil {
			tt.setup(f)
		}
		ref, err := f.adapter(board).OpenTab(t.Context(), tt.board, cmd)
		if !errors.Is(err, tt.err) || (tt.err == nil) != (err == nil) || ref != (terminal.Ref{}) || len(f.calls) != tt.calls {
			t.Errorf("%s: %+v, %v, %d calls; want %v, %d calls", tt.name, ref, err, len(f.calls), tt.err, tt.calls)
		}
	}
	f = newFakeRex(t)
	f.selected = refusedErr
	ref, err = f.adapter(board).OpenTab(t.Context(), terminal.Ref{ID: board}, cmd)
	if want := boardSession + "/block:01a19cb1-0000-7000-8000-00000000000e"; !errors.Is(err, terminal.ErrRemoteControlOff) || ref != (terminal.Ref{ID: want}) {
		t.Errorf("OpenTab, Remote Control off = %+v, %v; want %s, %v", ref, err, want, terminal.ErrRemoteControlOff)
	}
	f = newFakeRex(t)
	if _, err := f.adapter(board).Split(t.Context(), terminal.Ref{ID: board}, terminal.Command{Attn: "bin/attn", Verb: terminal.Attach, ID: "a-0123456789ab"}); !errors.Is(err, terminal.ErrPath) || len(f.calls) != 0 {
		t.Errorf("a relative path: %v, %d calls", err, len(f.calls))
	}
}

// Type types the line into the pane with the ref's id, else the one on its
// tty, then presses Enter there, focusing nothing; the line is for a
// shell, so attn's path must fit on one as is.
func TestType(t *testing.T) {
	cmd := terminal.Command{Attn: "/Users/test/bin/attn", Verb: terminal.Attach, ID: "a-0123456789ab"}
	line := "/Users/test/bin/attn attach a-0123456789ab"
	for _, tt := range []struct {
		name  string
		ref   terminal.Ref
		setup func(*fakeRex)
		calls [][]string
		err   error
	}{
		{"by id", terminal.Ref{ID: otherPane, TTY: "/dev/ttys011"}, nil, [][]string{
			{"send", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-000000000011", "--", line},
			{"send-key", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-000000000011", "enter"},
		}, nil},
		{"by its tty, its id gone", terminal.Ref{ID: gonePane, TTY: "/dev/ttys011"}, nil, [][]string{
			{"send", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-0000000000ff", "--", line},
			{"do", "-e", blocksScript, "--json"},
			{"send", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-000000000011", "--", line},
			{"send-key", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-000000000011", "enter"},
		}, nil},
		{"no pane", terminal.Ref{ID: gonePane}, nil, [][]string{
			{"send", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-0000000000ff", "--", line},
		}, terminal.ErrNotFound},
		{"no server", terminal.Ref{ID: otherPane}, func(f *fakeRex) { f.noServer = true }, [][]string{
			{"send", "-s", otherSession, "-b", "block:01a19cb1-0000-7000-8000-000000000011", "--", line},
		}, terminal.ErrNotFound},
	} {
		f := newFakeRex(t)
		if tt.setup != nil {
			tt.setup(f)
		}
		err := f.adapter("").Type(t.Context(), tt.ref, cmd)
		if !errors.Is(err, tt.err) || (tt.err == nil) != (err == nil) || !slices.EqualFunc(f.calls, tt.calls, slices.Equal) {
			t.Errorf("%s: %v, rex %q; want %v, %q", tt.name, err, f.calls, tt.err, tt.calls)
		}
	}
	f := newFakeRex(t)
	spaced := terminal.Command{Attn: attn, Verb: terminal.Attach, ID: "a-0123456789ab"}
	if err := f.adapter("").Type(t.Context(), terminal.Ref{ID: otherPane}, spaced); !errors.Is(err, terminal.ErrPath) || len(f.calls) != 0 {
		t.Errorf("a path a shell would split: %v, %d calls", err, len(f.calls))
	}
}

// Window returns a pane's current window as Rex reports it; an unknown
// pane, or no Rex, is ErrNotFound, and a malformed window ErrFailed.
func TestWindow(t *testing.T) {
	f := newFakeRex(t)
	if got, err := f.adapter("").Window(t.Context(), board); err != nil || got != boardWindow {
		t.Errorf("Window = %q, %v; want %q", got, err, boardWindow)
	}
	if want := []string{"block", "inspect", "-s", boardSession, boardBlock, "--json"}; !slices.Equal(f.calls[0], want) {
		t.Errorf("rex %q, want %q", f.calls[0], want)
	}
	for name, setup := range map[string]func(*fakeRex){
		"a pane Rex doesn't have": func(f *fakeRex) { f.panes = nil },
		"no server":               func(f *fakeRex) { f.noServer = true },
	} {
		f := newFakeRex(t)
		setup(f)
		if _, err := f.adapter("").Window(t.Context(), board); !errors.Is(err, terminal.ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}
	if _, err := newFakeRex(t).adapter("").Window(t.Context(), "w0t1"); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("no pane: %v, want ErrNotFound", err)
	}
	odd := Terminal{c: Config{Run: func(context.Context, ...string) ([]byte, error) {
		return []byte(`{"block": {"window_id": "window:x y"}}`), nil
	}}}
	if _, err := odd.Window(t.Context(), board); !errors.Is(err, terminal.ErrFailed) {
		t.Errorf("a window that isn't one: %v, want ErrFailed", err)
	}
}
