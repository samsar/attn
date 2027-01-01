package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/rex"
)

// Enter focuses the selected agent's tab in its terminal, found by tty,
// directory and title; one Enter at a time. Once there, the Enter is over
// and a separate command marks the agent read, with its own timestamp. A
// tab it reached needs no toast.
func TestEnterFocusesAndMarksRead(t *testing.T) {
	m, api, term := enterModel(t, loadFixture(t, "mixed"), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	m, cmd := pressCmd(t, m, "enter")
	if cmd == nil || m.opening == nil {
		t.Fatalf("enter: cmd %v, opening %v", cmd != nil, m.opening)
	}
	if _, again := pressCmd(t, m, "enter"); again != nil {
		t.Error("a second Enter went ahead while the first was in flight")
	}
	open, _ := opens(t, cmd)
	next, mark := m.Update(open())
	m = next.(Model)
	want := terminal.Ref{TTY: "/dev/ttys001", Cwd: "/Users/test/projects/curio", Title: "M5 weekly digest", TitleSource: model.TitleFromAITitle, Harness: model.HarnessClaude}
	if len(term.refs) != 1 || term.refs[0] != want {
		t.Errorf("focused %+v, want %+v", term.refs, want)
	}
	if m.opening != nil || mark == nil || len(api.acts) != 0 {
		t.Fatalf("there: opening %v, marking read %v, acts %+v; want the Enter ended, its marking read to come", m.opening, mark != nil, api.acts)
	}
	m = run(t, m, mark)
	if len(api.acts) != 1 || api.acts[0].id != digest.ID || api.acts[0].action != model.ActionSeen || api.acts[0].req != (model.ActionRequest{}) || !keyShape.MatchString(api.acts[0].key) {
		t.Errorf("acts %+v, want seen on %s", api.acts, digest.ID)
	}
	if m.opening != nil || len(m.toasts) != 0 {
		t.Errorf("after: opening %v, toasts %+v", m.opening, m.toasts)
	}
	if _, cmd := pressCmd(t, m, "enter"); cmd == nil {
		t.Error("Enter does nothing once the first is done")
	}
}

// Enter also asks for an agent's tab by the id its run's hooks gave, which
// the app addresses directly.
func TestEnterByTheTabsID(t *testing.T) {
	f := loadFixture(t, "mixed")
	const id = "0D5F2A6E-1111-4222-8333-944455556666"
	f.Board.Columns[0].Rows[0].TerminalID = id
	m, _, term := enterModel(t, f, 120, 32)
	run(t, m, cmdOf(t, m, "enter"))
	if len(term.refs) != 1 || term.refs[0].ID != id || term.refs[0].TTY != "/dev/ttys001" {
		t.Errorf("focused %+v, want the tab by its id %s and its tty", term.refs, id)
	}
}

// Enter on an already-read agent goes to its tab with nothing to mark.
func TestEnterOnAReadAgent(t *testing.T) {
	m, api, term := enterModel(t, loadFixture(t, "mixed"), 120, 32)
	m = press(t, m, "j")
	m = run(t, m, cmdOf(t, m, "enter"))
	if len(term.refs) != 1 || term.refs[0].Title != "fix token refresh race" {
		t.Errorf("focused %+v", term.refs)
	}
	if len(api.acts) != 0 || len(m.toasts) != 0 {
		t.Errorf("acts %+v, toasts %+v; want neither", api.acts, m.toasts)
	}
}

// When the tab can't be focused, a toast says why in the board's own words,
// and where the agent is, and the agent stays unread.
func TestEnterSaysWhereTheAgentIs(t *testing.T) {
	denied := fmt.Errorf("iTerm2: %w: %w", terminal.ErrNotPermitted,
		&procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"})
	gone := fmt.Errorf("ask iTerm2: %w: %w", terminal.ErrFailed,
		&procutil.ExitError{Code: 1, Stderr: "123:456: execution error: iTerm2 got an error: Can’t get window 1. (-1728)"})
	timedOut := fmt.Errorf("ask iTerm2: %w: interrupted: %w", terminal.ErrFailed, context.DeadlineExceeded)
	tests := []struct {
		name    string
		keys    []string // to the agent, from the first card
		err     error    // the terminal app's
		asked   bool     // whether the terminal app was asked
		kind    toastKind
		message string
	}{
		{"no tab", nil, fmt.Errorf("iTerm2: %w", terminal.ErrNotFound), true, toastInfo,
			"No iTerm2 tab shows “M5 weekly digest”: it's on ttys001, in curio"},
		{"several tabs", []string{"j"}, fmt.Errorf("Ghostty: %w", terminal.ErrAmbiguous), true, toastInfo,
			"Several Ghostty tabs could be “fix token refresh race”: it's on ttys002, in atlas"},
		{"not permitted", nil, denied, true, toastErr,
			"“M5 weekly digest” is on ttys001, in curio. macOS doesn't let attn control iTerm2: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"},
		{"no answer", nil, timedOut, true, toastErr,
			"iTerm2 didn't answer in 5s: “M5 weekly digest” is on ttys001, in curio. If macOS asks whether attn may control iTerm2, allow it, then try again"},
		{"an AppleScript error", nil, gone, true, toastErr,
			"Couldn't switch to iTerm2 (AppleScript error -1728): “M5 weekly digest” is on ttys001, in curio"},
		{"an answer attn didn't expect", nil, fmt.Errorf("iTerm2 answered %q: %w", "maybe", terminal.ErrFailed), true, toastErr,
			"Couldn't switch to iTerm2: “M5 weekly digest” is on ttys001, in curio"},
		{"in tmux", []string{"j", "j", "j", "j"}, nil, false, toastInfo,
			"attn can't switch to tmux yet: “git-repos-q6” is on ttys006, in git-repos"},
		{"in the background", []string{"j", "j"}, nil, false, toastInfo,
			"claude agents lists “nightly import”: Claude runs it in the background, and no terminal attn can find shows it"},
		{"in a terminal attn can't tell", []string{"l", "j", "j"}, nil, false, toastInfo,
			"attn can't tell which terminal “~” runs in: it's on ttys009, in ~"},
		{"its run ended", []string{"l", "l", "l", "j"}, nil, false, toastInfo,
			"“flaky test hunt” has ended: it has no tab to go to (it was in atlas)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, api, term := enterModel(t, loadFixture(t, "mixed"), 120, 32)
			term.err = tt.err
			m = press(t, m, tt.keys...)
			m = run(t, m, cmdOf(t, m, "enter"))
			if asked := len(term.refs) > 0; asked != tt.asked {
				t.Errorf("the terminal app was asked: %v, want %v", asked, tt.asked)
			}
			if len(api.acts) != 0 {
				t.Errorf("marked read: %+v", api.acts)
			}
			if len(m.toasts) != 1 || m.toasts[0].kind != tt.kind || m.toasts[0].text != tt.message {
				t.Errorf("toasts %+v\nwant %q", m.toasts, tt.message)
			}
		})
	}
}

// A tab not found is named by the title it was searched for: Claude's, for
// an agent you titled.
func TestFallbackNamesTheTabsTitle(t *testing.T) {
	a := model.Agent{
		Title: "token refresh, safely", TitleSource: model.TitleFromYou, SessionTitle: "fix token refresh race",
		Folder: "atlas", TTY: "/dev/ttys002", Terminal: model.TerminalGhostty,
	}
	if _, text := fallback(a, fmt.Errorf("Ghostty: %w", terminal.ErrNotFound)); text != "No Ghostty tab shows “fix token refresh race”: it's on ttys002, in atlas" {
		t.Errorf("not found: %q", text)
	}
	if _, text := fallback(a, fmt.Errorf("Ghostty: %w", terminal.ErrAmbiguous)); text != "Several Ghostty tabs could be “fix token refresh race”: it's on ttys002, in atlas" {
		t.Errorf("ambiguous: %q", text)
	}
}

// A tab that was focused but whose agent couldn't be marked read says so.
func TestEnterWhenMarkingReadFails(t *testing.T) {
	m, api, _ := enterModel(t, loadFixture(t, "mixed"), 120, 32)
	api.err = errors.New("the attn daemon is not reachable")
	m = runAll(t, m, cmdOf(t, m, "enter"))
	if len(m.toasts) != 1 || m.toasts[0].kind != toastErr || m.toasts[0].text != "mark read “M5 weekly digest”: the attn daemon is not reachable" {
		t.Errorf("toasts %+v", m.toasts)
	}
}

// The status bar says where Enter goes: the agent's tab in its app, or,
// where attn can't focus it, that Enter says where it is. The board decides
// from the API's agent data without asking the apps. In Ghostty, a tty agent
// is offered whoever titled its tab; a folder-titled one with no tty isn't.
func TestEnterHint(t *testing.T) {
	f := loadFixture(t, "mixed")
	needsYou := f.Board.Columns[0].Rows
	needsYou[3].TTY = ""                            // design attn, in iTerm2
	needsYou[1].TitleSource = model.TitleFromFolder // fix token refresh race, in Ghostty
	if a := needsYou[1]; a.TTY == "" || a.Terminal != model.TerminalGhostty {
		t.Fatalf("the fixture's second agent isn't in Ghostty on a tty: %+v", a)
	}
	m := boardModel(t, f, 200, 32)
	m.focus = terminal.NewTabs(macApps())
	tests := []struct {
		name string
		keys []string
		want string
	}{
		{"in iTerm2", nil, "⏎  go to its iTerm2 tab ↗"},
		{"in Ghostty, on a tty, titled after its folder", []string{"j"}, "⏎  go to its Ghostty tab ↗"},
		{"in iTerm2, with no tty", []string{"j", "j"}, "⏎  where is it"},
		{"in tmux", []string{"j", "j", "j"}, "⏎  where is it"},
		{"in Ghostty", []string{"l", "l", "k", "k"}, "⏎  go to its Ghostty tab ↗"},
	}
	for _, tt := range tests {
		bar := ansi.Strip(press(t, m, tt.keys...).statusBar())
		if !strings.HasPrefix(strings.TrimSpace(bar), tt.want) {
			t.Errorf("%s: %q, want it to start %q", tt.name, bar, tt.want)
		}
	}
	needsYou[1].TTY = ""
	m = boardModel(t, f, 200, 32)
	m.focus = terminal.NewTabs(macApps())
	if bar := ansi.Strip(press(t, m, "j").statusBar()); !strings.HasPrefix(strings.TrimSpace(bar), "⏎  where is it") {
		t.Errorf("in Ghostty, with no tty, titled after its folder: %q, want it to start %q", bar, "⏎  where is it")
	}
	// In Rex, by its pane, or its tty.
	for _, rexAgent := range []model.Agent{
		{TTY: "", TerminalID: "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"},
		{TTY: "/dev/ttys011"},
	} {
		needsYou[1].Terminal, needsYou[1].TTY, needsYou[1].TerminalID = model.TerminalRex, rexAgent.TTY, rexAgent.TerminalID
		m = boardModel(t, f, 200, 32)
		m.focus = terminal.NewTabs(macApps())
		if bar := ansi.Strip(press(t, m, "j").statusBar()); !strings.HasPrefix(strings.TrimSpace(bar), "⏎  go to its Rex tab ↗") {
			t.Errorf("in Rex, its pane %q, its tty %q: %q, want it to start %q", rexAgent.TerminalID, rexAgent.TTY, bar, "⏎  go to its Rex tab ↗")
		}
	}
}

// The permission toast, the longest, keeps all it says, even at 80
// columns with a long title: where the agent is, and where to allow it.
func TestNotPermittedToastFits(t *testing.T) {
	const long = "migrate the billing webhooks to the new queue consumer"
	for _, w := range []int{80, 100, 120, 200} {
		f := loadFixture(t, "mixed")
		f.Board.Columns[0].Rows[0].Title = long
		m, _, term := enterModel(t, f, w, 24)
		term.err = terminal.ErrNotPermitted
		m = run(t, m, cmdOf(t, m, "enter"))
		box := m.toastBox(m.toasts[0], maxToastLines)
		if got := toastText(box); got != m.toasts[0].text {
			t.Errorf("at %d columns the toast says\n%q\nwant\n%q", w, got, m.toasts[0].text)
		}
		for _, want := range []string{"ttys001", "in curio", "Automation"} {
			if !strings.Contains(m.toasts[0].text, want) {
				t.Errorf("at %d columns the toast lacks %q", w, want)
			}
		}
		if lipgloss.Height(box) > 24-2 {
			t.Errorf("at %d columns the toast is %d lines high", w, lipgloss.Height(box))
		}
	}
}

// Enter on an agent whose tab kitty or WezTerm couldn't bring forward says what
// to do about it.
func TestLinuxTerminalToasts(t *testing.T) {
	for _, tt := range []struct {
		app  model.Terminal
		err  error
		want string
	}{
		{model.TerminalWezTerm, terminal.ErrNotRaised, "“M5 weekly digest”'s tab is in front in another window, on ttys001, in curio. " + notRaised},
		{model.TerminalGhostty, terminal.ErrWindowBehind, "“M5 weekly digest”'s tab is in front in another window, on ttys001, in curio. " + windowBehind},
		{model.TerminalKitty, terminal.ErrNotListening, "“M5 weekly digest” is on ttys001, in curio. " + notListening},
		{model.TerminalKitty, terminal.CLIFailed("kitty", "kitten", &procutil.ExitError{Code: 1, Stderr: "Error: boom"}), "Couldn't switch to kitty (kitten exited 1): “M5 weekly digest” is on ttys001, in curio"},
		{model.TerminalKitty, context.DeadlineExceeded, "kitty didn't answer in time: “M5 weekly digest” is on ttys001, in curio"},
	} {
		a := loadFixture(t, "mixed").Board.Columns[0].Rows[0]
		a.Terminal = tt.app
		if _, said := fallback(cleanAgent(a), fmt.Errorf("x: %w", tt.err)); said != tt.want {
			t.Errorf("%s, %v:\n%q, want\n%q", tt.app, tt.err, said, tt.want)
		}
	}
}

// Enter on a Rex agent that Rex couldn't show says why in the board's own
// words, and where the agent is, whole at 80 columns: with Remote Control
// off, that the app may show another session and how to turn it on (a board
// outside Rex can't tell which it shows); with the app closed, that it isn't
// open, though the pane is in front; for a CLI that didn't answer, no time,
// since each call ends before Enter's 5s; and for an unknown failure, the
// CLI's exit status.
func TestRexToasts(t *testing.T) {
	exited := fmt.Errorf("ask Rex: %w: %w", terminal.ErrFailed, &rex.CLIError{Exit: &procutil.ExitError{Code: 1, Stderr: "Error: boom"}})
	timedOut := fmt.Errorf("ask Rex: %w: %w after 3s: %w", terminal.ErrFailed, procutil.ErrTimeout, context.DeadlineExceeded)
	for _, tt := range []struct {
		name string
		err  error
		want string
	}{
		{"Remote Control off", fmt.Errorf("Rex: %w", terminal.ErrRemoteControlOff),
			"“M5 weekly digest” is in front in its Rex session, on ttys001, in curio. " +
				"If Rex shows another tab, turn on Remote Control in Rex's Settings, under Rex Server: Rex switches tabs for attn only with it on"},
		{"its app closed", fmt.Errorf("Rex has no app of its open on this machine: %w", terminal.ErrAppClosed),
			"Rex isn't open: “M5 weekly digest” is in front in its Rex session, on ttys001, in curio"},
		{"no answer", timedOut, "Rex didn't answer in time: “M5 weekly digest” is on ttys001, in curio"},
		{"its CLI failing", exited, "Couldn't switch to Rex (rex exited 1): “M5 weekly digest” is on ttys001, in curio"},
	} {
		for _, w := range []int{80, 200} {
			f := loadFixture(t, "mixed")
			f.Board.Columns[0].Rows[0].Terminal = model.TerminalRex
			m, _, term := enterModel(t, f, w, 24)
			term.err = tt.err
			m = run(t, m, cmdOf(t, m, "enter"))
			if len(m.toasts) != 1 || m.toasts[0].kind != toastErr {
				t.Fatalf("%s, at %d columns: toasts %+v", tt.name, w, m.toasts)
			}
			if got := toastText(m.toastBox(m.toasts[0], maxToastLines)); m.toasts[0].text != tt.want || got != tt.want {
				t.Errorf("%s, at %d columns, the toast says\n%q, shows\n%q\nwant\n%q", tt.name, w, m.toasts[0].text, got, tt.want)
			}
		}
	}
}

// On the smallest boards a fallback toast still says where the agent is: as
// wide as the board allows, cut to its rows rather than dropped.
func TestFallbackToastsOnSmallBoards(t *testing.T) {
	for _, size := range [][2]int{{40, 8}, {40, 12}, {60, 10}} {
		for _, err := range []error{terminal.ErrNotPermitted, terminal.ErrNotFound, terminal.ErrAmbiguous} {
			m, _, term := enterModel(t, loadFixture(t, "mixed"), size[0], size[1])
			term.err = err
			m = run(t, m, cmdOf(t, m, "o"))
			frame := ansi.Strip(m.View().Content)
			if !strings.Contains(frame, "ttys001") || !strings.Contains(frame, "curio") {
				t.Errorf("%dx%d, %v: the frame doesn't say where the agent is:\n%s", size[0], size[1], err, frame)
			}
			if n := strings.Count(frame, "\n") + 1; n != size[1] {
				t.Errorf("%dx%d, %v: the frame is %d lines", size[0], size[1], err, n)
			}
		}
	}
}

// toastText is a toast box's text, its lines rejoined.
func toastText(box string) string {
	var words []string
	for l := range strings.SplitSeq(ansi.Strip(box), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(l, "▌"))
		if l = strings.TrimPrefix(l, "✖ "); l != "" {
			words = append(words, l)
		}
	}
	return strings.Join(words, " ")
}

// A longer toast wraps and stays longer.
func TestLongToasts(t *testing.T) {
	m, _, term := enterModel(t, loadFixture(t, "mixed"), 120, 32)
	term.err = terminal.ErrNotPermitted
	m = run(t, m, cmdOf(t, m, "enter"))
	if box := ansi.Strip(m.toastBox(m.toasts[0], maxToastLines)); strings.Count(box, "\n") < 3 || !strings.Contains(box, "Automation") {
		t.Errorf("the toast doesn't wrap:\n%s", box)
	}
	if m = send(t, m, tickMsg(testNow.Add(toastFor))); len(m.toasts) != 1 {
		t.Error("a long toast left after five seconds")
	}
	if m = send(t, m, tickMsg(testNow.Add(longToastFor))); len(m.toasts) != 0 {
		t.Error("a long toast stayed past ten seconds")
	}
}
