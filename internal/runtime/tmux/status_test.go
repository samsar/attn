package tmux

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"os"
	"slices"
	"strings"
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// Each place gets its own status line, one row off the window: the board's
// tab shows the way back plus SetHints' hint ("#" literal); a tab shows
// "attn's tmux" and how to detach; the split shows that and how to close,
// including after Move. SetStatusLines applies setting changes live: the
// board-only setting drops the split's line, off drops all lines.
func TestStatusLineInEveryPlace(t *testing.T) {
	s, b := server(t)
	const id, other = "r-000000000021", "r-000000000022"
	create(t, s, id, agentEnv())
	create(t, s, other, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	heights := func() string {
		t.Helper()
		return ctl(t, s, b.Path, "display-message", "-p", "-t", paneTarget(id), "#{status} #{window_height}")
	}
	tabLine, splitLine := attnsTmux+hintGap+detach, attnsTmux+hintGap+closeSplit

	c, err := s.BoardCommand(t.Context(), id, model.StatusLineOn, model.ViewFull, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Concat([]string{"-u", "-S", s.Socket(), "-f", s.ConfigFile()}, statusLine(id, model.PlaceBoard, model.StatusLineOn, model.ViewFull),
		[]string{";", "attach-session", "-d", "-t", "=" + id})
	if !slices.Equal(c.Args, want) {
		t.Errorf("the board's attach %q, want %q", c.Args, want)
	}
	board := runIn(t, c, env)
	waitFor(t, "the agent's screen with the way back", func() bool {
		return board.shows(agentMark) && board.shows(backToBoard)
	})
	if got := heights(); got != "on 29" {
		t.Errorf("status and window height in the board's tab: %q, want a line and 29 rows", got)
	}
	if err := s.SetHints(t.Context(), map[string]string{id: "◆ 2 others need you", other: ""}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "what else needs you", func() bool { return board.shows("◆ 2 others need you" + hintGap + backToBoard) })
	if err := s.SetHints(t.Context(), map[string]string{id: "◆ #[fg=red]#{pid}"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hint as it is", func() bool { return board.shows("◆ #[fg=red]#{pid}") })
	board.send(t, "\x1c")
	if err := board.exited(t); err != nil {
		t.Fatalf("detaching the board's tab: %v", err)
	}

	tab := runIn(t, mustAttach(t, s, id), env)
	waitFor(t, "the agent's screen in a tab, with its line", func() bool { return tab.shows(agentMark) && tab.shows(tabLine) })
	if got := heights(); got != "on 29" || tab.shows(backToBoard) || tab.shows("need you") {
		t.Errorf("in a tab after the board's: %q, the board's words shown %v; want a tab's line, 29 rows", got, tab.shows(backToBoard))
	}
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}

	split := runIn(t, mustAttachIn(t, s, other, model.PlaceSplit, model.StatusLineOn, model.ViewFull), env)
	waitFor(t, "the split's agent, with its line", func() bool { return split.shows(agentMark) && split.shows(splitLine) })
	proc, err := platform.ProcInfo(split.cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	v := Viewer{TTY: proc.TTY, PID: split.cmd.Process.Pid, Beside: "/dev/ttys001"}
	if err := s.SetViewer(t.Context(), other, v); err != nil {
		t.Fatal(err)
	}
	if err := s.Move(t.Context(), v, id, model.StatusLineOn, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the split on the run", func() bool {
		viewers, err := s.Viewers(t.Context(), id)
		return err == nil && len(viewers) == 1
	})
	if got := heights(); got != "on 29" || !split.shows(splitLine) {
		t.Errorf("the split switched to the run: %q, its line shown %v; want the split's line, 29 rows", got, split.shows(splitLine))
	}

	if err := s.SetStatusLines(t.Context(), model.StatusLineBoard, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the split's line gone", func() bool { return !split.shows(splitLine) && heights() == "off 30" })
	if err := s.SetStatusLines(t.Context(), model.StatusLineOn, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the split's line back", func() bool { return split.shows(splitLine) && heights() == "on 29" })
	split.send(t, "\x1c")
	if err := split.exited(t); err != nil {
		t.Fatal(err)
	}

	board = runIn(t, mustAttachIn(t, s, id, model.PlaceBoard, model.StatusLineOff, model.ViewFull), env)
	waitFor(t, "the agent's screen in the board's tab", func() bool { return board.shows(agentMark) })
	if proc, err = platform.ProcInfo(board.cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if err := s.SetViewer(t.Context(), id, Viewer{TTY: proc.TTY, PID: board.cmd.Process.Pid, Beside: proc.TTY}); err != nil {
		t.Fatal(err)
	}
	if got := heights(); got != "off 30" || board.shows(backToBoard) {
		t.Errorf("the board's tab with the line off: %q, the way back shown %v; want no line, 30 rows", got, board.shows(backToBoard))
	}
	if err := s.SetStatusLines(t.Context(), model.StatusLineBoard, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the board's tab's line, on again", func() bool { return board.shows(backToBoard) && heights() == "on 29" })
}

// The split's and a tab's line is right-aligned and faint: "attn's tmux",
// then the way out. "attn's tmux" needs 40 columns in the split and 30 in
// a tab, and is dropped whole, never truncated, when there's less.
func TestPlaceStatusLineFits(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000028"
	create(t, s, id, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color", "COLORTERM=truecolor"}
	split, tab := closeSplit+" ", detach+" "
	for _, tt := range []struct {
		name  string
		place model.Place
		width uint16
		line  string
	}{
		{"the split", model.PlaceSplit, 80, attnsTmux + hintGap + split},
		{"the split, room for attn's tmux", model.PlaceSplit, 40, attnsTmux + hintGap + split},
		{"the split, a column short", model.PlaceSplit, 39, split},
		{"the split, narrower", model.PlaceSplit, 25, split},
		{"a tab", model.PlaceTab, 80, attnsTmux + hintGap + tab},
		{"a tab, room for attn's tmux", model.PlaceTab, 30, attnsTmux + hintGap + tab},
		{"a tab, a column short", model.PlaceTab, 29, tab},
	} {
		term := runSized(t, mustAttachIn(t, s, id, tt.place, model.StatusLineOn, model.ViewFull), env, tt.width, 10, nil)
		want := strings.Repeat(" ", int(tt.width)-ansi.StringWidth(tt.line)) + tt.line
		var row []uv.Cell
		waitFor(t, tt.name+": the line", func() bool {
			row = term.lastRow()
			return text(row) == want
		})
		for _, c := range row {
			if c.Content != " " && (c.Style.Attrs&uv.AttrFaint == 0 || c.Style.Attrs&uv.AttrBold != 0 || c.Style.Fg != nil) {
				t.Errorf("%s: %q in %v, attributes %v; want faint, in the terminal's color", tt.name, c.Content, c.Style.Fg, c.Style.Attrs)
			}
		}
		term.send(t, "\x1c")
		if err := term.exited(t); err != nil {
			t.Fatalf("%s: detaching: %v", tt.name, err)
		}
	}
}

// In the zen view every place's line is only the faint detach key, with a
// run's note before it in the needs-you color; SetStatusLines switches
// between the full and zen lines live.
func TestQuietStatusLine(t *testing.T) {
	s, _ := server(t)
	const id = "r-000000000029"
	create(t, s, id, agentEnv())
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color", "COLORTERM=truecolor"}
	if err := s.SetHints(t.Context(), map[string]string{id: "◆ 2 others need you"}); err != nil {
		t.Fatal(err)
	}
	const width = 80
	key := DetachKey + " "
	right := func(line string) string { return strings.Repeat(" ", width-ansi.StringWidth(line)) + line }
	for _, place := range []model.Place{model.PlaceBoard, model.PlaceSplit, model.PlaceTab} {
		term := runSized(t, mustAttachIn(t, s, id, place, model.StatusLineOn, model.ViewZen), env, width, 10, nil)
		var row []uv.Cell
		waitFor(t, string(place)+": the key alone", func() bool {
			row = term.lastRow()
			return text(row) == right(key)
		})
		for _, c := range row {
			if c.Content != " " && (c.Style.Attrs&uv.AttrFaint == 0 || c.Style.Attrs&uv.AttrBold != 0 || c.Style.Fg != nil) {
				t.Errorf("%s: %q in %v, attributes %v; want faint, in the terminal's color", place, c.Content, c.Style.Fg, c.Style.Attrs)
			}
		}
		term.send(t, "\x1c")
		if err := term.exited(t); err != nil {
			t.Fatalf("%s: detaching: %v", place, err)
		}
	}

	const note = "attn restarts the desk once you leave it"
	if err := s.SetNote(t.Context(), id, note); err != nil {
		t.Fatal(err)
	}
	tab := runSized(t, mustAttachIn(t, s, id, model.PlaceTab, model.StatusLineOn, model.ViewZen), env, width, 10, nil)
	waitFor(t, "the note before the key", func() bool { return text(tab.lastRow()) == right(note+hintGap+key) })
	if err := s.SetStatusLines(t.Context(), model.StatusLineOn, model.ViewFull); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the note before a tab's way out, in full", func() bool { return text(tab.lastRow()) == right(note+hintGap+detach+" ") })
	if err := s.SetNote(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a tab's whole line, in full", func() bool { return text(tab.lastRow()) == right(attnsTmux+hintGap+detach+" ") })
	if err := s.SetStatusLines(t.Context(), model.StatusLineOn, model.ViewZen); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the key alone again, in zen", func() bool { return text(tab.lastRow()) == right(key) })
	tab.send(t, "\x1c")
	if err := tab.exited(t); err != nil {
		t.Fatal(err)
	}
}

// The board tab's line is right-aligned: the hint in the needs-you color
// for a dark or light background (the terminal's own color before tmux
// 3.8, which lacks theme colors), then the faint way back. The hint needs
// 49 columns (50 for a two-digit count) and is dropped whole, never
// truncated; status-right-length doesn't cut the line.
func TestBoardStatusLineFits(t *testing.T) {
	s, b := server(t)
	themed := b.Version.atLeast(Version{Major: 3, Minor: 8, Name: "3.8"})
	const id = "r-000000000026"
	create(t, s, id, agentEnv())
	// With COLORTERM set (as iTerm2 and Ghostty do), tmux draws exact
	// colors rather than the nearest of 256.
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin", "TERM=xterm-256color", "COLORTERM=truecolor"}
	dark, light := color.RGBA{0xff, 0xd7, 0x5f, 0xff}, color.RGBA{0x7b, 0x5f, 0x06, 0xff}
	const two, twelve, back = "◆ 2 others need you", "◆ 12 others need you", backToBoard + " "
	const both, unknown = two + hintGap + "1 unknown", "1 other unknown"
	for _, tt := range []struct {
		name  string
		width uint16
		bg    color.Color
		hint  string
		line  string
		needs color.Color // the hint's color on tmux 3.8+, nil when hidden
	}{
		{"a dark terminal", 80, nil, two, two + hintGap + back, dark},
		{"a light terminal", 80, color.White, two, two + hintGap + back, light},
		// 50 cells, beyond status-right-length's 40.
		{"60 columns", 60, nil, twelve, twelve + hintGap + back, dark},
		{"room for the count", 49, nil, two, two + hintGap + back, dark},
		{"a column short", 48, nil, two, back, nil},
		{"room for a longer count", 50, nil, twelve, twelve + hintGap + back, dark},
		{"a column short of it", 49, nil, twelve, back, nil},
		{"40 columns", 40, color.White, two, back, nil},
		{"none other", 80, nil, "", back, nil},
		{"one unknown too", 80, nil, both, both + hintGap + back, dark},
		// both, the gap and the way back take 63 cells.
		{"room for both", 63, nil, both, both + hintGap + back, dark},
		{"a column short of both", 62, nil, both, two + hintGap + back, dark},
		{"room for neither", 48, nil, both, back, nil},
		{"one unknown alone", 80, nil, hintGap + unknown, unknown + hintGap + back, nil},
	} {
		if err := s.SetHints(t.Context(), map[string]string{id: tt.hint}); err != nil {
			t.Fatal(err)
		}
		// words is what the line says in the needs-you color.
		words, _, _ := strings.Cut(tt.hint, hintGap)
		shown, needs := words != "" && tt.line != back, tt.needs
		if !themed {
			needs = nil // no theme colors: the terminal's default
		}
		board := runSized(t, mustBoard(t, s, id), env, tt.width, 10, tt.bg)
		start := int(tt.width) - ansi.StringWidth(tt.line)
		want := strings.Repeat(" ", start) + tt.line
		var row []uv.Cell
		waitFor(t, tt.name+": the line", func() bool {
			row = board.lastRow()
			i := slices.IndexFunc(row, func(c uv.Cell) bool { return c.Content == "◆" })
			return text(row) == want && (!shown || i >= 0 && sameColor(row[i].Style.Fg, needs))
		})
		// Check the hint's cells, then those of what attn can't tell of and of
		// the way back, skipping blanks.
		count := 0
		if shown {
			count = ansi.StringWidth(words)
		}
		for i, c := range row {
			switch faint, bold := c.Style.Attrs&uv.AttrFaint != 0, c.Style.Attrs&uv.AttrBold != 0; {
			case c.Content == " ":
			case i < start+count:
				if faint || bold || !sameColor(c.Style.Fg, needs) {
					t.Errorf("%s: %q of the count in %v, faint %v, bold %v; want plain, in %v", tt.name, c.Content, c.Style.Fg, faint, bold, needs)
				}
			case !faint || bold || c.Style.Fg != nil:
				t.Errorf("%s: %q of the rest in %v, faint %v, bold %v; want faint, in the terminal's color", tt.name, c.Content, c.Style.Fg, faint, bold)
			}
		}
		board.send(t, "\x1c")
		if err := board.exited(t); err != nil {
			t.Fatalf("%s: detaching: %v", tt.name, err)
		}
	}
}

// statusLine follows the setting per place; an empty setting (from an
// older daemon) means on. Any view but full, unknown ones included, gets
// the quiet line. The theme colors are set first with -q because tmux
// before 3.8 lacks those options and stops a command list at its first
// error, which would leave the run never shown or a switch half done.
func TestStatusLine(t *testing.T) {
	const id = "r-000000000027"
	shows := func(format string) []string {
		return []string{
			"set-option", "-sq", "dark-theme-yellow", NeedsDark, ";",
			"set-option", "-sq", "light-theme-yellow", NeedsLight, ";",
			"set-option", "-t", "=" + id + ":", "status", "on", ";",
			"set-option", "-t", "=" + id + ":", "status-style", "default", ";",
			"set-option", "-t", "=" + id + ":", "status-format[0]", format,
		}
	}
	themed, quiet := shows(boardStatus), shows(quietStatus)
	none := []string{"set-option", "-u", "-t", "=" + id + ":", "status"}
	full, zen := model.ViewFull, model.ViewZen
	for _, tt := range []struct {
		place   model.Place
		setting model.StatusLine
		view    model.View
		want    []string
	}{
		{model.PlaceBoard, model.StatusLineOn, full, themed},
		{model.PlaceSplit, model.StatusLineOn, full, shows(splitStatus)},
		{model.PlaceTab, model.StatusLineOn, full, shows(tabStatus)},
		{model.PlaceBoard, model.StatusLineBoard, full, themed},
		{model.PlaceSplit, model.StatusLineBoard, full, none},
		{model.PlaceTab, model.StatusLineBoard, full, none},
		{model.PlaceBoard, model.StatusLineOff, full, none},
		{model.PlaceSplit, model.StatusLineOff, full, none},
		{model.PlaceTab, model.StatusLineOff, full, none},
		{model.PlaceTab, "", full, shows(tabStatus)},
		{model.PlaceBoard, model.StatusLineOn, zen, quiet},
		{model.PlaceSplit, model.StatusLineOn, zen, quiet},
		{model.PlaceTab, model.StatusLineOn, zen, quiet},
		{model.PlaceBoard, model.StatusLineBoard, zen, quiet},
		{model.PlaceSplit, model.StatusLineBoard, zen, none},
		{model.PlaceBoard, model.StatusLineOff, zen, none},
		{model.PlaceTab, model.StatusLineOn, "", quiet},
		{model.PlaceSplit, model.StatusLineOn, "calm", quiet},
	} {
		if got := statusLine(id, tt.place, tt.setting, tt.view); !slices.Equal(got, tt.want) {
			t.Errorf("a %s, %q, %q: %q, want %q", tt.place, tt.setting, tt.view, got, tt.want)
		}
	}
}

// SetStatusLines lists the clients and sets each run's line for its place
// in one command list; a run shown in two terminals takes the noted one's
// place. No clients means no further command, no server is ErrNoServer,
// and tmux's refusal is returned.
func TestSetStatusLines(t *testing.T) {
	const board, split, tab, both = "r-000000000031", "r-000000000032", "r-000000000033", "r-000000000034"
	listed := strings.Join([]string{
		"/dev/ttys001 101 " + board + " " + board + " /dev/ttys001 101 - /dev/ttys001 - -",
		"/dev/ttys004 104 " + split + " " + split + " /dev/ttys004 104 - /dev/ttys001 - -",
		"/dev/ttys005 105 " + tab + " " + tab + " /dev/ttys005 105 0D5F2A6E-1111-4222-8333-944455556666 - - -",
		"/dev/ttys006 106 " + both + " " + both + " /dev/ttys007 107 - /dev/ttys001 - -",
		"/dev/ttys007 107 " + both + " " + both + " /dev/ttys007 107 - /dev/ttys001 - -",
		"/dev/ttys008 108 yours  ",
	}, "\n") + "\n"
	refused := &procutil.ExitError{Code: 1, Stderr: "can't find session: =" + split}
	for _, tt := range []struct {
		name    string
		listing string
		setErr  error
		want    []string // the command list after list-clients, nil for none
		wantErr error
	}{
		{"every place", listed, nil, slices.Concat(
			statusLine(board, model.PlaceBoard, model.StatusLineBoard, model.ViewFull), []string{";"},
			statusLine(split, model.PlaceSplit, model.StatusLineBoard, model.ViewFull), []string{";"},
			statusLine(tab, model.PlaceTab, model.StatusLineBoard, model.ViewFull), []string{";"},
			statusLine(both, model.PlaceSplit, model.StatusLineBoard, model.ViewFull),
		), nil},
		{"no terminal", "", nil, nil, nil},
		{"a run gone meanwhile", listed, refused, []string{}, refused},
	} {
		var ran [][]string
		s := fakeServer(t, func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			args := c.Args[4:] // after -S <socket> -f <config>
			ran = append(ran, args)
			if args[0] == "list-clients" {
				return []byte(tt.listing), nil
			}
			return nil, tt.setErr
		})
		if err := s.SetStatusLines(t.Context(), model.StatusLineBoard, model.ViewFull); !errors.Is(err, tt.wantErr) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.wantErr)
		}
		switch {
		case tt.want == nil && len(ran) != 1:
			t.Errorf("%s: ran %q, want the listing alone", tt.name, ran)
		case tt.want != nil && (len(ran) != 2 || len(tt.want) > 0 && !slices.Equal(ran[1], tt.want)):
			t.Errorf("%s: ran %q, want the listing, then %q", tt.name, ran, tt.want)
		}
	}
	s, _ := server(t)
	if err := s.SetStatusLines(t.Context(), model.StatusLineOn, model.ViewFull); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
}

// Many lines or hints are split into command lists each within tmux's
// client limit, together covering all of them in order.
func TestSetInBatches(t *testing.T) {
	const n = 300
	var listed strings.Builder
	hints := map[string]string{}
	lines, hinted := make([][]string, 0, n), make([][]string, 0, n)
	for i := range n {
		id := fmt.Sprintf("r-%012x", i)
		fmt.Fprintf(&listed, "/dev/ttys%03d %d %s %s /dev/ttys%03d %d - /dev/ttys999 - -\n", i, 1000+i, id, id, i, 1000+i)
		hints[id] = "◆ 12 others need you"
		lines = append(lines, statusLine(id, model.PlaceSplit, model.StatusLineOn, model.ViewFull))
		hinted = append(hinted, hintLine(id, hints[id]))
	}
	for _, tt := range []struct {
		name string
		set  func(*Server) error
		want [][]string
	}{
		{"the lines", func(s *Server) error { return s.SetStatusLines(t.Context(), model.StatusLineOn, model.ViewFull) }, lines},
		{"the hints", func(s *Server) error { return s.SetHints(t.Context(), hints) }, hinted},
	} {
		var ran [][]string
		s := fakeServer(t, func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			if args := c.Args[4:]; args[0] == "list-clients" { // after -S <socket> -f <config>
				return []byte(listed.String()), nil
			} else if args[0] != "display-message" {
				ran = append(ran, args)
			}
			return nil, nil
		})
		if err := tt.set(s); err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		var all []string
		for _, args := range ran {
			if n := argBytes(args); n > maxCommand {
				t.Errorf("%s: a command list of %d bytes, over %d", tt.name, n, maxCommand)
			}
			all = append(all, ";")
			all = append(all, args...)
		}
		var want []string
		for _, list := range tt.want {
			want = append(append(want, ";"), list...)
		}
		if len(ran) < 2 || !slices.Equal(all, want) {
			t.Errorf("%s: %d command lists, together %d arguments; want several, together all %d, in order", tt.name, len(ran), len(all), len(want))
		}
	}
}

// inBatches joins command lists with ";" while they fit in maxCommand; an
// oversized list gets a batch of its own.
func TestInBatches(t *testing.T) {
	// of returns a list of n bytes as tmux counts it: one argument plus NUL.
	of := func(n int) []string { return []string{strings.Repeat("x", n-1)} }
	half := maxCommand/2 - 1 // two of them and the ";" between fill a batch
	for _, tt := range []struct {
		name  string
		lists [][]string
		want  [][]string
	}{
		{"none", nil, nil},
		{"one", [][]string{{"set-option", "a"}}, [][]string{{"set-option", "a"}}},
		{"two that fit", [][]string{of(half), of(half)}, [][]string{slices.Concat(of(half), []string{";"}, of(half))}},
		{"two a byte over", [][]string{of(half), of(half + 1)}, [][]string{of(half), of(half + 1)}},
		{"one too long, alone", [][]string{of(10), of(maxCommand + 1), of(10)}, [][]string{of(10), of(maxCommand + 1), of(10)}},
	} {
		got := inBatches(tt.lists)
		if !slices.EqualFunc(got, tt.want, slices.Equal) {
			t.Errorf("%s: %d batches, want %d", tt.name, len(got), len(tt.want))
		}
	}
}

// sameColor reports whether a and b are the same color, or both none.
func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	return ar>>8 == br>>8 && ag>>8 == bg>>8 && ab>>8 == bb>>8
}

// mustBoard returns the command that shows run id in the board's terminal.
func mustBoard(t *testing.T, s *Server, id string) Command {
	t.Helper()
	return mustAttachIn(t, s, id, model.PlaceBoard, model.StatusLineOn, model.ViewFull)
}

// mustAttachIn returns the command that shows run id in place, with the
// status line for setting and view.
func mustAttachIn(t *testing.T, s *Server, id string, place model.Place, setting model.StatusLine, view model.View) Command {
	t.Helper()
	c, err := s.AttachCommand(t.Context(), id, "", place, setting, view)
	if place == model.PlaceBoard {
		c, err = s.BoardCommand(t.Context(), id, setting, view, 0)
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// SetHints runs nothing for no hints, rejects an invalid run id before
// calling tmux, and returns ErrNoServer with no server. A run that ended
// meanwhile is skipped and the runs around it still get their hints.
func TestSetHints(t *testing.T) {
	var ran int
	quiet := fakeServer(t, func(context.Context, procutil.Cmd) ([]byte, error) { ran++; return nil, nil })
	if err := quiet.SetHints(t.Context(), nil); err != nil || ran != 0 {
		t.Errorf("nothing to say: %v, %d commands run", err, ran)
	}
	if err := quiet.SetHints(t.Context(), map[string]string{"r-1;kill-server": "x"}); err == nil || ran != 0 {
		t.Errorf("a run id that isn't one: %v, %d commands run", err, ran)
	}

	s, b := server(t)
	if err := s.SetHints(t.Context(), map[string]string{"r-000000000023": "x"}); !errors.Is(err, ErrNoServer) {
		t.Errorf("no server: %v, want ErrNoServer", err)
	}
	const id, after = "r-000000000023", "r-000000000024"
	create(t, s, id, agentEnv())
	create(t, s, after, agentEnv())
	if err := s.SetHints(t.Context(), map[string]string{id: "◆ 1 other needs you", "r-000000000023x": "gone", after: "◆ 2 others need you"}); err != nil {
		t.Errorf("a run that ended among them: %v", err)
	}
	// Without a UTF-8 locale, tmux prints ◆ as _ here; the screen shows it
	// correctly (TestBoardStatusLineFits).
	for run, want := range map[string]string{id: "1 other needs you", after: "2 others need you"} {
		if got := ctl(t, s, b.Path, "show-options", "-v", "-t", paneTarget(run), hintOption); !strings.HasSuffix(got, " "+want) {
			t.Errorf("%s says %q, want it to end %q", run, got, want)
		}
	}
}

// Failures other than a vanished run are returned: tmux refusing though
// every run exists, or the follow-up listing failing.
func TestSetHintsFails(t *testing.T) {
	refused := &procutil.ExitError{Code: 1, Stderr: "protocol version mismatch"}
	for _, tt := range []struct {
		name    string
		listed  []byte
		listErr error
	}{
		{"every run there", []byte("r-000000000025\n"), nil},
		{"the listing failing", nil, refused},
	} {
		s := fakeServer(t, func(_ context.Context, c procutil.Cmd) ([]byte, error) {
			if c.Args[4] == "list-sessions" { // after -S <socket> -f <config>
				return tt.listed, tt.listErr
			}
			return nil, refused
		})
		if err := s.SetHints(t.Context(), map[string]string{"r-000000000025": "x"}); !errors.Is(err, refused) {
			t.Errorf("%s: %v, want tmux's refusal", tt.name, err)
		}
	}
}

// A viewer whose board is its own terminal is the board; one opened from
// that board in another terminal is the split; anything else is a tab.
func TestViewerPlaces(t *testing.T) {
	const board = "/dev/ttys001"
	for _, tt := range []struct {
		name           string
		v              Viewer
		inBoard, split bool
		place          model.Place
	}{
		{"the board's own tab", Viewer{TTY: board, Beside: board}, true, false, model.PlaceBoard},
		{"its split", Viewer{TTY: "/dev/ttys004", Beside: board}, false, true, model.PlaceSplit},
		{"another board's split", Viewer{TTY: "/dev/ttys004", Beside: "/dev/ttys002"}, false, false, model.PlaceSplit},
		{"a tab", Viewer{TTY: "/dev/ttys004"}, false, false, model.PlaceTab},
		{"a tab on the board's terminal, noted nowhere", Viewer{TTY: board}, false, false, model.PlaceTab},
	} {
		if got := tt.v.InBoard(); got != tt.inBoard {
			t.Errorf("%s: InBoard %v", tt.name, got)
		}
		if got := tt.v.SplitOf(board); got != tt.split {
			t.Errorf("%s: SplitOf %v", tt.name, got)
		}
		if got := tt.v.Place(); got != tt.place {
			t.Errorf("%s: Place %q, want %q", tt.name, got, tt.place)
		}
	}
	if (Viewer{TTY: "/dev/ttys004"}).SplitOf("") {
		t.Error("a split of no board")
	}
}
