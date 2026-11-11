package iterm2

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

// osascript is a fake osascript that records each run and answers out, err.
type osascript struct {
	sources []string
	args    [][]string
	out     string
	err     error
}

func (s *osascript) run(_ context.Context, source string, args ...string) (string, error) {
	s.sources, s.args = append(s.sources, source), append(s.args, args)
	return s.out, s.err
}

// The ids below are made up.
const (
	sessionID = "0D5F2A6E-1111-4222-8333-944455556666"
	otherID   = "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
	// rexPane is a Rex pane id, which no iTerm2 script accepts.
	rexPane = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
)

// perSession matches ways a script asks iTerm2 about one session, tab or
// window at a time in a loop, a request each, which no script may do (37
// ms a session; 0.68 s with 18). Asking about one session once, by its
// known position (id of session s of tab t of …), doesn't count.
var perSession = regexp.MustCompile(`repeat with [wts] in |\b(tty|id) of s\b|\bsessions of t\b|\btabs of w\b`)

// requests counts how many times source asks iTerm2 for every session's
// value, per request.
func requests(source string) map[string]int {
	n := map[string]int{}
	for _, of := range []string{"id", "tty"} {
		n[of] = strings.Count(source, of+" of every session of every tab of every window")
	}
	return n
}

// Focus runs one script, the same for every agent, with only the tty and
// session id as args, so nothing about an agent becomes AppleScript; it
// fetches every session's id, then tty only if needed, never per session.
// A malformed id, such as a Rex pane's, is passed as none.
func TestFocusPassesTheTTYAndIDAsArgs(t *testing.T) {
	s := &osascript{out: sessionID}
	it := New(s.run)
	refs := []terminal.Ref{
		{TTY: "/dev/ttys003", ID: sessionID, Cwd: "/Users/test/projects/atlas", Title: "fix it"},
		{TTY: "/dev/ttys004"},
		{TTY: `/dev/ttys005" & do shell script "touch /tmp/x`, ID: `" & (do shell script "touch /tmp/x") & "`},
		{TTY: "/dev/ttys006", ID: rexPane},
	}
	for _, ref := range refs {
		id, err := it.Focus(t.Context(), ref)
		if err != nil || id != sessionID {
			t.Fatalf("Focus(%+v) = %q, %v; want the session's id", ref, id, err)
		}
	}
	want := [][]string{{"/dev/ttys003", sessionID}, {"/dev/ttys004", ""}, {refs[2].TTY, ""}, {"/dev/ttys006", ""}}
	if !slices.EqualFunc(s.args, want, slices.Equal) {
		t.Errorf("args %q, want %q", s.args, want)
	}
	if len(s.sources) != len(refs) || slices.ContainsFunc(s.sources, func(source string) bool { return source != focusScript }) {
		t.Error("the script differs between agents, or ran more than once a Focus")
	}
	// A tab's sessions are its panes (iTerm2.sdef: a tab's session elements),
	// so a session in a split pane is found and selected.
	for _, term := range []string{
		"on run argv", "item 1 of argv", "item 2 of argv", "is not running",
		"set sessionIDs to id of every session of every tab of every window",
		`if wantedID is not "" then set found to my sessionAt(sessionIDs, {wantedID})`,
		"set byID to found is not missing value",
		"if not byID then set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(wantedTTY))",
		"set windowID to id of window w", "select window id windowID", "select tab t of window id windowID",
		"select session s of tab t of window id windowID", "activate",
		"on sessionAt(nested, wanted)", "on ttyNames(ttyPath)", "text 6 thru -1 of ttyPath",
	} {
		if !strings.Contains(focusScript, term) {
			t.Errorf("the script lacks %q", term)
		}
	}
	if n := requests(focusScript); n["id"] != 1 || n["tty"] != 1 {
		t.Errorf("the script asks for every session's id %d times and tty %d times, want once each", n["id"], n["tty"])
	}
	for _, source := range []string{focusScript, tabScript, splitScript} {
		if term := perSession.FindString(source); term != "" {
			t.Errorf("a script asks about one at a time: %q", term)
		}
	}
}

// Found by tty, the selected session is asked for its id again, since a
// session opening or closing between the two listings shifts positions,
// and the board would keep another session's id. A session whose id can't
// be read is still focused ("focused").
func TestFocusReturnsTheSelectedSessionsID(t *testing.T) {
	_, branches, ok := strings.Cut(focusScript, "\t\tif byID then\n")
	idPath, rest, ok2 := strings.Cut(branches, "\t\telse\n")
	ttyPath, _, ok3 := strings.Cut(rest, "\t\tend if\n")
	if !ok || !ok2 || !ok3 {
		t.Fatal("the script doesn't return the id by how it found the session")
	}
	words := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	if got, want := words(idPath), "set foundID to item s of item t of item w of sessionIDs"; got != want {
		t.Errorf("found by its id, the script returns %q, want %q", got, want)
	}
	if got, want := words(ttyPath), "try set foundID to id of session s of tab t of window id windowID end try"; got != want {
		t.Errorf("found by its tty, the script returns %q, want %q", got, want)
	}
	selected := strings.Index(focusScript, "select session s of tab t of window id windowID")
	if read := strings.Index(focusScript, "id of session s of tab t of window id windowID"); read < selected {
		t.Error("the script reads the session's id before selecting it")
	}
	for term, want := range map[string]int{
		"id of session s of tab t of window id windowID": 1, "item w of sessionIDs": 1, "set foundID to missing value": 1,
		`if class of foundID is text then return foundID` + "\n\treturn \"focused\"": 1,
	} {
		if n := strings.Count(focusScript, term); n != want {
			t.Errorf("the script has %q %d times, want %d", term, n, want)
		}
	}
}

// Focus returns the id of the session the script selected, which differs
// from the requested one when found by tty; none when it read no id; and
// its failures, typed.
func TestFocusErrors(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"}
	tests := []struct {
		name   string
		tty    string
		out    string
		err    error
		wantID string
		want   error
	}{
		{"found by its id", "/dev/ttys003", sessionID, nil, sessionID, nil},
		{"found by its tty, another id", "/dev/ttys003", otherID, nil, otherID, nil},
		{"found, its id unread", "/dev/ttys003", "focused", nil, "", nil},
		{"no session with either", "/dev/ttys003", "none", nil, "", terminal.ErrNotFound},
		{"not permitted", "/dev/ttys003", "", denied, "", terminal.ErrNotPermitted},
		{"no tty", "", "", nil, "", terminal.ErrNotFound},
	}
	for _, tt := range tests {
		s := &osascript{out: tt.out, err: tt.err}
		id, err := New(s.run).Focus(t.Context(), terminal.Ref{TTY: tt.tty, ID: sessionID})
		if id != tt.wantID || !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
			t.Errorf("%s: %q, %v; want %q, %v", tt.name, id, err, tt.wantID, tt.want)
		}
		if tt.tty == "" && len(s.sources) != 0 {
			t.Errorf("%s: asked iTerm2 anyway", tt.name)
		}
		if can := New(s.run).CanFocus(terminal.Ref{TTY: tt.tty}); can != (tt.tty != "") {
			t.Errorf("%s: CanFocus = %v", tt.name, can)
		}
	}
}

// attn is the attn a tab or split runs, with the agent's id.
const (
	attn  = "/Users/test/projects/attn/bin/attn"
	agent = "a-0123456789ab"
)

// Opening scripts take only the board's tty and the line to run, so the
// title and folder in the board's Ref never reach iTerm2. The board's
// session is checked as iTerm2's current one first, else found among every
// session's tty, its window addressed by id.
func TestOpenPassesOnlyTheBoardsTTYAndAttn(t *testing.T) {
	s := &osascript{out: "opened"}
	it := New(s.run)
	board := terminal.Ref{TTY: "/dev/ttys001", Cwd: `/Users/test/it's "here"`, Title: `" & (do shell script "touch /tmp/x") & "`, ID: sessionID}
	if _, err := it.OpenTab(t.Context(), board, terminal.Command{Attn: attn, Verb: terminal.Attach, ID: agent}); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []terminal.Verb{terminal.Attach, terminal.Shell} {
		if _, err := it.Split(t.Context(), board, terminal.Command{Attn: attn, Verb: verb, ID: agent}); err != nil {
			t.Fatal(err)
		}
	}
	want := [][]string{
		{"/dev/ttys001", attn + " attach " + agent},
		{"/dev/ttys001", attn + " attach " + agent},
		{"/dev/ttys001", attn + " shell --hold " + agent},
	}
	if !slices.EqualFunc(s.args, want, slices.Equal) {
		t.Errorf("args %q, want %q", s.args, want)
	}
	if len(s.sources) != 3 || s.sources[0] != tabScript || s.sources[1] != splitScript || s.sources[2] != splitScript {
		t.Error("the scripts differ between agents, or more than one ran a key")
	}
	board2 := []string{"on isBoard(boardTTY)", "tty of current session of current window", "return my ttyNames(boardTTY) contains {currentTTY}"}
	for source, terms := range map[string][]string{
		tabScript: append([]string{"on run argv", "item 1 of argv", "item 2 of argv", "is not running", "if my isBoard(boardTTY) then",
			"tell current window to create tab with default profile command commandLine",
			"set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(boardTTY))",
			"set windowID to id of window (item 1 of found)", "select window id windowID",
			"tell window id windowID to create tab with default profile command commandLine", "activate", `return "opened"`, `return "none"`}, board2...),
		splitScript: append([]string{"on run argv", "item 1 of argv", "item 2 of argv", "is not running", "if my isBoard(boardTTY) then",
			"tell current session of current window to set newSession to (split vertically with default profile command commandLine)",
			"set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(boardTTY))",
			"select window id windowID", "select tab t of window id windowID",
			"tell session s of tab t of window id windowID to set newSession to (split vertically with default profile command commandLine)",
			"select newSession", "activate", `return "opened"`}, board2...),
	} {
		for _, term := range terms {
			if !strings.Contains(source, term) {
				t.Errorf("a script lacks %q", term)
			}
		}
		if n := requests(source); n["tty"] != 1 || n["id"] != 0 {
			t.Errorf("an opening script asks for every session's tty %d times and id %d times, want once and never", n["tty"], n["id"])
		}
	}
}

// What opening refuses, and how it fails: a command line attn won't hand a
// terminal, and a board without a tty, before asking iTerm2; no board
// session, and macOS refusing, as Focus's errors.
func TestOpenErrors(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"}
	good := terminal.Command{Attn: attn, Verb: terminal.Attach, ID: agent}
	for _, tt := range []struct {
		name  string
		board terminal.Ref
		cmd   terminal.Command
		out   string
		err   error
		want  error
		asked bool
	}{
		{"attn's path with a space", terminal.Ref{TTY: "/dev/ttys001"}, terminal.Command{Attn: "/Users/test/My Tools/attn", Verb: terminal.Attach, ID: agent}, "", nil, terminal.ErrPath, false},
		{"a title for an id", terminal.Ref{TTY: "/dev/ttys001"}, terminal.Command{Attn: attn, Verb: terminal.Attach, ID: "fix it"}, "", nil, nil, false},
		{"no tty of the board's", terminal.Ref{}, good, "", nil, terminal.ErrNotFound, false},
		{"no session of the board's", terminal.Ref{TTY: "/dev/ttys001"}, good, "none", nil, terminal.ErrNotFound, true},
		{"not permitted", terminal.Ref{TTY: "/dev/ttys001"}, good, "", denied, terminal.ErrNotPermitted, true},
		{"an answer attn didn't expect", terminal.Ref{TTY: "/dev/ttys001"}, good, "", nil, terminal.ErrFailed, true},
	} {
		for _, split := range []bool{false, true} {
			s := &osascript{out: tt.out, err: tt.err}
			open := New(s.run).OpenTab
			if split {
				open = New(s.run).Split
			}
			_, err := open(t.Context(), tt.board, tt.cmd)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) || (len(s.sources) > 0) != tt.asked {
				t.Errorf("%s (split %v): %v, asked %v; want %v, asked %v", tt.name, split, err, len(s.sources) > 0, tt.want, tt.asked)
			}
		}
	}
}

// Type runs one script with only the tty, session id and line as args: it
// writes the line and Enter into the session, focusing nothing. A
// malformed id is passed as none; an unfound session, or a line that isn't
// attn's, is an error.
func TestTypeRunsAttnInTheTab(t *testing.T) {
	s := &osascript{out: "typed"}
	it := New(s.run)
	cmd := terminal.Command{Attn: "/opt/attn/bin/attn", Verb: terminal.Attach, ID: "a-0123456789ab"}
	for _, ref := range []terminal.Ref{{TTY: "/dev/ttys003", ID: sessionID, Title: "fix it"}, {TTY: "/dev/ttys004", ID: `" & quit & "`}, {TTY: "/dev/ttys005", ID: rexPane}} {
		if err := it.Type(t.Context(), ref, cmd); err != nil {
			t.Fatalf("Type(%+v): %v", ref, err)
		}
	}
	line := "/opt/attn/bin/attn attach a-0123456789ab"
	want := [][]string{{"/dev/ttys003", sessionID, line}, {"/dev/ttys004", "", line}, {"/dev/ttys005", "", line}}
	if !slices.EqualFunc(s.args, want, slices.Equal) || slices.ContainsFunc(s.sources, func(source string) bool { return source != typeScript }) {
		t.Errorf("args %q, want %q, the one script", s.args, want)
	}
	for _, term := range []string{"write text commandLine", "item 3 of argv", "window id windowID"} {
		if !strings.Contains(typeScript, term) {
			t.Errorf("the script lacks %q", term)
		}
	}
	for _, term := range []string{"activate", "select "} {
		if strings.Contains(typeScript, term) {
			t.Errorf("the script brings something to the front: %q", term)
		}
	}
	if n := requests(typeScript); n["id"] != 1 || n["tty"] != 1 || perSession.MatchString(typeScript) {
		t.Errorf("the script asks iTerm2 %v, or about each session in turn", n)
	}

	s.out = "none"
	if err := it.Type(t.Context(), terminal.Ref{TTY: "/dev/ttys003"}, cmd); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("no such session: %v", err)
	}
	s.out, s.err = "", &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"}
	if err := it.Type(t.Context(), terminal.Ref{TTY: "/dev/ttys003"}, cmd); !errors.Is(err, terminal.ErrNotPermitted) {
		t.Errorf("not permitted: %v", err)
	}
	runs := len(s.sources)
	if err := it.Type(t.Context(), terminal.Ref{TTY: "/dev/ttys003"}, terminal.Command{Attn: "/opt/my attn/attn", Verb: terminal.Attach, ID: "a-0123456789ab"}); !errors.Is(err, terminal.ErrPath) {
		t.Errorf("a path with a space: %v", err)
	}
	if err := it.Type(t.Context(), terminal.Ref{}, cmd); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("no tty: %v", err)
	}
	if len(s.sources) != runs {
		t.Errorf("ran a script for a line it refused, or a tab it can't find")
	}
}
