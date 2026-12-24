package ghostty

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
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
	termID  = "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"
	otherID = "0D5F2A6E-1111-4222-8333-944455556666"
)

// perTerminal are ways a script asks Ghostty about one terminal at a time,
// a request each, which no script may do (two requests a terminal).
var perTerminal = []string{"repeat with t in terminals", "working directory of t\n", "name of t\n", "id of t\n"}

// Focus runs one script, the same for every agent, with directory, title,
// id and tty as args, so no title becomes AppleScript. The directory is
// cleaned, so a trailing slash still matches. Each property is fetched for
// every terminal in one request, never per terminal.
func TestFocusPassesDirectoryTitleAndIDAsArgs(t *testing.T) {
	s := &osascript{out: termID}
	g := New(s.run)
	refs := []terminal.Ref{
		{TTY: "/dev/ttys004", Cwd: "/Users/test/projects/attn/", Title: "design attn", TitleSource: model.TitleFromAITitle},
		{TTY: "/dev/ttys005", Cwd: "/Users/test/projects/atlas", Title: `" & (do shell script "touch /tmp/x") & "`, TitleSource: model.TitleFromName, ID: otherID},
		{ID: termID, Cwd: "/Users/test/projects/atlas", Title: "atlas", TitleSource: model.TitleFromFolder},
	}
	for _, ref := range refs {
		if id, err := g.Focus(t.Context(), ref); err != nil || id != termID {
			t.Fatalf("Focus(%+v) = %q, %v; want the terminal's id", ref, id, err)
		}
	}
	want := [][]string{{"/Users/test/projects/attn", "design attn", "", "/dev/ttys004"}, {"/Users/test/projects/atlas", refs[1].Title, otherID, "/dev/ttys005"}, {"", "", termID, ""}}
	if !slices.EqualFunc(s.args, want, slices.Equal) {
		t.Errorf("args %q, want %q", s.args, want)
	}
	if len(s.sources) != 3 || s.sources[0] != focusScript || s.sources[1] != focusScript || s.sources[2] != focusScript {
		t.Error("the script differs between agents, or ran more than once a Focus")
	}
	for _, term := range []string{
		"on run argv", "item 1 of argv", "item 2 of argv", "item 3 of argv", "item 4 of argv", "is not running",
		`if wantedID is not "" then`, "if exists terminal id wantedID then", "focus terminal id wantedID", "return wantedID",
		`if wantedTTY is not "" then`, "set termTTYs to tty of every terminal",
		`if termTTYs is missing value and wantedTitle is "" then return "none"`,
		"set termIDs to id of every terminal", "set termDirs to working directory of every terminal", "set termNames to name of every terminal",
		"if (count of termTTYs) is not n then return \"none\"",
		"if class of termTTY is text then", "if termTTY is wantedTTY then set end of found to item i of termIDs",
		"if (count of termDirs) is not n or (count of termNames) is not n then return \"none\"",
		"if class of termDir is text and class of termName is text then",
		`termName ends with (" " & wantedTitle)`, "set end of found to item i of termIDs",
		`if (count of found) > 1 then return "several"`, "focus terminal id foundID", "activate", "return foundID",
	} {
		if !strings.Contains(focusScript, term) {
			t.Errorf("the script lacks %q", term)
		}
	}
	for _, source := range []string{focusScript, currentScript, tabScript, splitScript} {
		for _, term := range perTerminal {
			if strings.Contains(source, term) {
				t.Errorf("a script asks about one terminal at a time: %q", term)
			}
		}
	}
}

// Ghostty is asked only for an agent whose title Claude Code gives its
// terminal, or whose terminal id attn knows: never by a title attn derived
// from the folder, since Claude titles its terminal otherwise and a
// shell's in that folder can end with the folder's name.
func TestFocusErrors(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to Ghostty. (-1743)"}
	titled := terminal.Ref{Cwd: "/a", Title: "t", TitleSource: model.TitleFromAITitle}
	ref := func(cwd, title string, source model.TitleSource) terminal.Ref {
		return terminal.Ref{Cwd: cwd, Title: title, TitleSource: source}
	}
	tests := []struct {
		name  string
		ref   terminal.Ref
		out   string
		err   error
		want  error
		asked bool
	}{
		{"no terminal matches", titled, "none", nil, terminal.ErrNotFound, true},
		{"several match", titled, "several", nil, terminal.ErrAmbiguous, true},
		{"not permitted", titled, "", denied, terminal.ErrNotPermitted, true},
		{"titled by its name", ref("/a", "t", model.TitleFromName), termID, nil, nil, true},
		{"on a tty alone", terminal.Ref{TTY: "/dev/ttys024", Title: "OpenCode", TitleSource: model.TitleFromFolder}, termID, nil, nil, true},
		{"on a tty no terminal is on", terminal.Ref{TTY: "/dev/ttys024"}, "none", nil, terminal.ErrNotFound, true},
		{"a tty that isn't one", terminal.Ref{TTY: "??", Cwd: "/a", Title: "a", TitleSource: model.TitleFromFolder}, "", nil, terminal.ErrNotFound, false},
		{"titled after its folder", ref("/Users/test/projects/attn", "attn", model.TitleFromFolder), "", nil, terminal.ErrNotFound, false},
		{"no directory", ref("", "t", model.TitleFromAITitle), "", nil, terminal.ErrNotFound, false},
		{"a relative directory", ref("-v", "t", model.TitleFromAITitle), "", nil, terminal.ErrNotFound, false},
		{"no title", ref("/a", " ", model.TitleFromAITitle), "", nil, terminal.ErrNotFound, false},
	}
	for _, tt := range tests {
		s := &osascript{out: tt.out, err: tt.err}
		g := New(s.run)
		_, err := g.Focus(t.Context(), tt.ref)
		if !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) || (len(s.sources) > 0) != tt.asked {
			t.Errorf("%s: %v (asked %v), want %v (asked %v)", tt.name, err, len(s.sources) > 0, tt.want, tt.asked)
		}
		if can := g.CanFocus(tt.ref); can != tt.asked {
			t.Errorf("%s: CanFocus = %v", tt.name, can)
		}
	}
}

// With nothing to find an agent's terminal by, the refusal names the harness
// whose title it lacks.
func TestNothingToMatchBy(t *testing.T) {
	for harness, word := range map[string]string{"": "Claude", model.HarnessClaude: "Claude", modeltest.Meridian: "Meridian"} {
		_, err := New((&osascript{}).run).Focus(t.Context(), terminal.Ref{Harness: harness})
		if want := "Ghostty, with no tty, and no directory and title from " + word + ", to match its terminal by: no tab shows it"; err == nil || err.Error() != want {
			t.Errorf("%q: %v\nwant %s", harness, err, want)
		}
	}
}

// An agent on a tty is found by it, whoever titled its tab (OpenCode
// titles its own "OpenCode"): the tty is the script's fourth arg, as
// Ghostty names terminals' (/dev/ttys024, a bare ttys024 gaining /dev/),
// and without a Claude title no directory or title goes with it. Ghostty
// finding no terminal on the tty is ErrNotFound.
func TestFocusByTTY(t *testing.T) {
	s := &osascript{out: termID}
	g := New(s.run)
	for _, ref := range []terminal.Ref{
		{TTY: "/dev/ttys024", Cwd: "/Users/test/projects/humanlayer", Title: "humanlayer", TitleSource: model.TitleFromFolder},
		{TTY: "ttys024"},
		{TTY: " /dev/ttys024\n"},
	} {
		if !g.CanFocus(ref) {
			t.Errorf("CanFocus(%+v) = false for an agent on a tty", ref)
		}
		if id, err := g.Focus(t.Context(), ref); err != nil || id != termID {
			t.Errorf("Focus(%+v) = %q, %v; want the terminal's id", ref, id, err)
		}
	}
	for i, args := range s.args {
		if !slices.Equal(args, []string{"", "", "", "/dev/ttys024"}) {
			t.Errorf("run %d: args %q", i, args)
		}
	}
	s.out = "none"
	if _, err := g.Focus(t.Context(), terminal.Ref{TTY: "/dev/ttys024"}); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("no terminal on the tty: %v, want ErrNotFound", err)
	}
	if g.CanFocus(terminal.Ref{Cwd: "/Users/test/projects/humanlayer", Title: "humanlayer", TitleSource: model.TitleFromFolder}) {
		t.Error("CanFocus = true with no id, no tty and no title of Claude's")
	}
}

// The focus script's steps, in order: the id first; then every terminal's
// tty if Ghostty has them, catching only Ghostty's -1700 (no tty property,
// 1.3.x) and re-raising any other error as it came; with ttys read, only
// the terminal on the agent's tty, so none on it is "none", never a title
// match, which could be a shell in that folder; without ttys, the
// directory and title.
func TestFocusScriptOrder(t *testing.T) {
	steps := []string{
		"if exists terminal id wantedID then",
		`if wantedTTY is not "" then`,
		"try",
		"set termTTYs to tty of every terminal",
		"on error errText number errNumber",
		"if errNumber is not -1700 then error errText number errNumber",
		"end try",
		`if termTTYs is missing value and wantedTitle is "" then return "none"`,
		"set termIDs to id of every terminal",
		"if termTTYs is missing value then",
		"set termDirs to working directory of every terminal",
		"if termTTYs is not missing value then",
		"if termTTY is wantedTTY then set end of found to item i of termIDs",
		"else",
		`termName ends with (" " & wantedTitle)`,
		"end if",
		`if (count of found) is 0 then return "none"`,
		"focus terminal id foundID",
	}
	rest := focusScript
	for _, step := range steps {
		i := strings.Index(rest, step)
		if i < 0 {
			t.Fatalf("the script lacks %q where it should be, after the steps before it", step)
		}
		rest = rest[i+len(step):]
	}
	if n := strings.Count(focusScript, "on error"); n != 1 {
		t.Errorf("the script catches %d errors, want only the tty's", n)
	}
	if strings.Count(focusScript, "-1700") != 1 {
		t.Error("the script names -1700 other than where it reads ttys")
	}
}

// Current returns the id of the front window's focused terminal in one
// request, with no script args; no window, an answer that isn't a Ghostty
// id (such as a Rex pane's), and macOS refusing are errors.
func TestCurrent(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to Ghostty. (-1743)"}
	noWindow := &procutil.ExitError{Code: 1, Stderr: "execution error: Ghostty got an error: Can’t get front window. (-1728)"}
	for _, tt := range []struct {
		out    string
		err    error
		wantID string
		want   error
	}{
		{termID, nil, termID, nil},
		{"none", nil, "", terminal.ErrNotFound},
		{"missing value", nil, "", terminal.ErrFailed},
		{"not-an-id", nil, "", terminal.ErrNotFound},
		{"session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b", nil, "", terminal.ErrNotFound},
		{"", noWindow, "", terminal.ErrFailed},
		{"", denied, "", terminal.ErrNotPermitted},
	} {
		s := &osascript{out: tt.out, err: tt.err}
		id, err := New(s.run).Current(t.Context())
		if id != tt.wantID || !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
			t.Errorf("answered %q, %v: %q, %v; want %q, %v", tt.out, tt.err, id, err, tt.wantID, tt.want)
		}
		if len(s.sources) != 1 || s.sources[0] != currentScript || len(s.args[0]) != 0 {
			t.Errorf("ran %d scripts with %q", len(s.sources), s.args)
		}
	}
	for _, term := range []string{"on run argv", "is not running", "return id of focused terminal of selected tab of front window"} {
		if !strings.Contains(currentScript, term) {
			t.Errorf("the script lacks %q", term)
		}
	}
}

// attn is the attn a tab or split runs, with the agent's id.
const (
	attn  = "/Users/test/projects/attn/bin/attn"
	agent = "a-0123456789ab"
)

// Opening scripts take only the line to run (attn's path, verb and id):
// Ghostty 1.3 can't find a terminal by tty, so the board's Ref never
// reaches it. Each returns Ghostty's id for the new terminal.
func TestOpenPassesOnlyAttn(t *testing.T) {
	s := &osascript{out: "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"}
	g := New(s.run)
	board := terminal.Ref{TTY: "/dev/ttys001", Cwd: `/Users/test/it's "here"`, Title: `" & (do shell script "touch /tmp/x") & "`, TitleSource: model.TitleFromName}
	ref, err := g.OpenTab(t.Context(), board, terminal.Command{Attn: attn, Verb: terminal.Attach, ID: agent})
	if err != nil || ref != (terminal.Ref{ID: "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B"}) {
		t.Fatalf("OpenTab = %+v, %v", ref, err)
	}
	s.out = "opened"
	if ref, err := g.Split(t.Context(), board, terminal.Command{Attn: attn, Home: "/var/folders/xx/T/attn1/h", Verb: terminal.Shell, ID: agent}); err != nil || ref != (terminal.Ref{}) {
		t.Fatalf("Split = %+v, %v; want nothing to find it by", ref, err)
	}
	want := [][]string{{attn + " attach " + agent}, {"/usr/bin/env ATTN_HOME=/var/folders/xx/T/attn1/h " + attn + " shell --hold " + agent}}
	if !slices.EqualFunc(s.args, want, slices.Equal) {
		t.Errorf("args %q, want %q", s.args, want)
	}
	if s.sources[0] != tabScript || s.sources[1] != splitScript {
		t.Error("the scripts differ between agents")
	}
	for source, terms := range map[string][]string{
		tabScript: {"on run argv", "item 1 of argv", "is not running", "(count of windows) is 0",
			"new tab in front window with configuration {command:commandLine}", "activate", "return id of terminal 1 of newTab", `return "opened"`},
		splitScript: {"on run argv", "item 1 of argv", "is not running", "focused terminal of selected tab of front window",
			"split boardTerminal direction right with configuration {command:commandLine}", "focus newTerminal", "return id of newTerminal", `return "opened"`},
	} {
		for _, term := range terms {
			if !strings.Contains(source, term) {
				t.Errorf("a script lacks %q", term)
			}
		}
		if strings.Contains(source, "item 2 of argv") {
			t.Error("an opening script reads more than the line it runs")
		}
	}
}

// A terminal attn opened or found before is focused by its Ghostty id
// while Ghostty has it; once closed, Ghostty has none by that id, and
// without a title to search by, none is found.
func TestFocusByID(t *testing.T) {
	s := &osascript{out: termID}
	g := New(s.run)
	ref := terminal.Ref{ID: termID, Cwd: "/Users/test/projects/atlas", Title: "t", TitleSource: model.TitleFromFolder}
	if !g.CanFocus(ref) {
		t.Error("CanFocus = false for a terminal attn knows the id of")
	}
	if id, err := g.Focus(t.Context(), ref); err != nil || id != termID {
		t.Fatalf("Focus = %q, %v", id, err)
	}
	if len(s.sources) != 1 || s.sources[0] != focusScript || !slices.Equal(s.args[0], []string{"", "", termID, ""}) {
		t.Errorf("ran %d scripts, args %q", len(s.sources), s.args)
	}
	s.out = "none"
	if _, err := g.Focus(t.Context(), ref); !errors.Is(err, terminal.ErrNotFound) {
		t.Errorf("closed: %v, want ErrNotFound", err)
	}
}

// What opening refuses, and how it fails: a command line attn won't hand a
// terminal, before asking Ghostty; no window, and macOS refusing, as
// Focus's errors.
func TestOpenErrors(t *testing.T) {
	denied := &procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to Ghostty. (-1743)"}
	good := terminal.Command{Attn: attn, Verb: terminal.Attach, ID: agent}
	for _, tt := range []struct {
		name  string
		cmd   terminal.Command
		out   string
		err   error
		want  error
		asked bool
	}{
		{"attn's path with a quote", terminal.Command{Attn: `/Users/test/"x"/attn`, Verb: terminal.Attach, ID: agent}, "", nil, terminal.ErrPath, false},
		{"a home with a space", terminal.Command{Attn: attn, Home: "/Users/test/attn home", Verb: terminal.Attach, ID: agent}, "", nil, terminal.ErrPath, false},
		{"no window", good, "none", nil, terminal.ErrNotFound, true},
		{"not permitted", good, "", denied, terminal.ErrNotPermitted, true},
	} {
		for _, split := range []bool{false, true} {
			s := &osascript{out: tt.out, err: tt.err}
			open := New(s.run).OpenTab
			if split {
				open = New(s.run).Split
			}
			_, err := open(t.Context(), terminal.Ref{}, tt.cmd)
			if !errors.Is(err, tt.want) || (len(s.sources) > 0) != tt.asked {
				t.Errorf("%s (split %v): %v, asked %v; want %v, asked %v", tt.name, split, err, len(s.sources) > 0, tt.want, tt.asked)
			}
		}
	}
}
