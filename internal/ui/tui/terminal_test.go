package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// drawnWithin is how long a test waits for the board to draw something, or to
// end: a race build on a busy two-CPU machine has needed over 5 s. No test
// waits it out unless it fails.
const drawnWithin = 20 * time.Second

// The board runs as Run runs it, in a pseudo-terminal drawn by an emulator
// that, like iTerm2, keeps tab stops only up to the width when they were set.
// The board starts narrow with paused cards' since labels ticking in the
// rightmost column, the terminal grows, and after every frame the screen must
// equal the view. Were the cursor moved with tabs, a label past the old width
// would jump to the last column and wrap into the next row.
func TestTerminalShowsTheViewAfterGrowing(t *testing.T) {
	const narrow, wide, height = 120, 245, 40
	b := startInTerminal(t, ticking(t), narrow, height)

	b.waitForView(t, "the first frame")
	for i := 1; i <= 3; i++ {
		b.tick(t, testNow.Add(time.Duration(i)*time.Second))
	}
	b.grow(t, wide)
	b.waitForView(t, "the frame after growing")
	for i := 4; i <= 8; i++ {
		b.tick(t, testNow.Add(time.Duration(i)*time.Second))
	}
	if out := b.written(); bytes.ContainsAny(out, "\t") || bytes.Contains(out, []byte("\x1b[Z")) {
		t.Error("the board moved the cursor with tabs")
	}
}

// Typing into the board's search through a terminal, what a Mac sends for
// each key edits at the cursor as Bubble Tea reads it: option+arrows as iTerm2
// sends them by default (Esc b), as a modifier-reporting terminal sends them,
// or as Esc then the arrow; fn+delete, ctrl+w and a bracketed paste. The board
// narrows as you type, and after each key the screen equals the view.
func TestTerminalTypesIntoTheSearch(t *testing.T) {
	b := startInTerminal(t, loadFixture(t, "mixed"), 120, 32)
	b.waitForView(t, "the first frame")
	for _, step := range []struct{ sent, want string }{
		// The block cursor can't show in plain text; its position shows in where
		// pastes and deletes land.
		{"/review", "/review"},
		{"\x1bb", "/review"},
		{"\x1b[200~SRE \x1b[201~", "/SRE review"},
		{"\x1b[1;3C", "/SRE review"},
		{"\x1b\x1b[D\x1b[3~", "/SRE eview"},
		{"\x17", "/eview"},
		{"r\r", "/review · 2 of 12 match"},
	} {
		b.typeKeys(t, step.sent, step.want)
	}
	if view := b.view.get(); !strings.Contains(view, " ── 1 board  2 agents  3 hosts  4 chief  5 memory  6 search ─") || !strings.Contains(view, "\n  /review · 2 of 12 match") {
		t.Errorf("the board didn't narrow:\n%s", view)
	}
}

// withTabsExpanded marks the terminal as expanding tabs while the board runs
// and restores its settings after, whether the board fails or not. It leaves
// non-terminals alone.
func TestWithTabsExpanded(t *testing.T) {
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer ptm.Close()
	defer tty.Close()
	before, err := term.GetState(tty.Fd())
	if err != nil {
		t.Fatal(err)
	}
	failed := errors.New("the board failed")
	var stderr bytes.Buffer
	err = withTabsExpanded(realModes, tty.Fd(), &stderr, func() error {
		during, err := term.GetState(tty.Fd())
		if err != nil {
			t.Fatal(err)
		}
		if during.Oflag&unix.TABDLY != unix.TAB3 {
			t.Errorf("while the board runs, the tab expansion is %#x, want TAB3", during.Oflag&unix.TABDLY)
		}
		return failed
	})
	if !errors.Is(err, failed) || stderr.Len() != 0 {
		t.Errorf("withTabsExpanded = %v, stderr %q; want the board's error alone", err, stderr.String())
	}
	if after, err := term.GetState(tty.Fd()); err != nil || *after != *before {
		t.Errorf("the terminal's settings weren't put back: %v", err)
	}

	file, err := os.Create(filepath.Join(t.TempDir(), "not-a-terminal"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ran := false
	if err := withTabsExpanded(realModes, file.Fd(), &stderr, func() error { ran = true; return nil }); err != nil || !ran {
		t.Errorf("on a file: ran %v, %v", ran, err)
	}
}

var realModes = ttyModes{get: term.GetState, set: term.SetState}

// A terminal whose modes can't be set still runs the board, warning on
// stderr; one whose modes can't be restored is reported even when the board
// ended without error, as when a signal stops it.
func TestWithTabsExpandedFailures(t *testing.T) {
	refused := errors.New("operation not permitted")
	tests := []struct {
		name      string
		failSet   int // which call to set fails: 1 marks, 2 restores
		wantErr   bool
		wantNote  bool
		wantCalls int
	}{
		{"marking fails", 1, false, true, 1},
		{"restoring fails", 2, true, false, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			modes := ttyModes{
				get: func(uintptr) (*term.State, error) { return &term.State{}, nil },
				set: func(uintptr, *term.State) error {
					calls++
					if calls == tt.failSet {
						return refused
					}
					return nil
				},
			}
			var stderr bytes.Buffer
			ran := false
			err := withTabsExpanded(modes, 0, &stderr, func() error { ran = true; return nil })
			if !ran || errors.Is(err, refused) != tt.wantErr || errors.Is(err, ErrRestore) != tt.wantErr || (stderr.Len() > 0) != tt.wantNote || calls != tt.wantCalls {
				t.Errorf("ran %v, err %v, stderr %q, %d calls to set", ran, err, stderr.String(), calls)
			}
		})
	}
}

// ticking is the mixed board with its paused cards set seconds ago, so their
// since labels change every tick, and titles long enough that a tab would be
// the shortest cursor move from a title's end to its label.
func ticking(t *testing.T) fixture {
	t.Helper()
	titles := []string{"rotate the staging certificates", "write the quarterly planning notes"}
	f := loadFixture(t, "mixed")
	for i, c := range f.Board.Columns {
		if c.ID != model.ColumnPaused {
			continue
		}
		rows := make([]model.Agent, len(c.Rows))
		for j, a := range c.Rows {
			a.Title = titles[j%len(titles)]
			a.Since = testNow.Add(-time.Duration(48+9*j) * time.Second)
			rows[j] = a
		}
		f.Board.Columns[i].Rows = rows
	}
	return f
}

// inTerminal is the board running in a pseudo-terminal, drawn by an emulator.
type inTerminal struct {
	p      *tea.Program
	api    *fakeAPI
	pty    *os.File
	screen *vt.SafeEmulator
	w, h   int
	// ended is closed once the board has ended (as runBoard runs it) and
	// restored the terminal; runErr is its result.
	ended  chan struct{}
	runErr error
	// drawn is signalled whenever the emulator has drawn more of the board's
	// output, which out holds.
	drawn chan struct{}
	out   lockedBuffer
	view  latestView
	quits *atomic.Bool
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// latestView is the view the board rendered last, as plain text.
type latestView struct {
	mu   sync.Mutex
	text string
}

func (v *latestView) set(s string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.text = plain(s)
}

func (v *latestView) get() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.text
}

// clocked is the board with a test-driven clock: the board's own ticks are
// dropped and a testTick advances it. It records every view it renders with the
// agents in it: a key typed before, as on a busy machine, would find none.
type clocked struct {
	Model
	view *latestView
}

type testTick time.Time

func (c clocked) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tickMsg:
		return c, nil
	case testTick:
		return c.update(tickMsg(msg))
	}
	return c.update(msg)
}

func (c clocked) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := c.Model.Update(msg)
	c.Model = next.(Model)
	return c, cmd
}

func (c clocked) View() tea.View {
	v := c.Model.View()
	if c.haveData {
		c.view.set(v.Content)
	}
	return v
}

// startInTerminal runs the board over f in a w×h pseudo-terminal until the
// test ends, in a terminal app that opens tabs and splits.
func startInTerminal(t *testing.T, f fixture, w, h int) *inTerminal {
	t.Helper()
	return startInTerminalWith(t, f, w, h, &fakeOpener{app: model.TerminalITerm2})
}

// startInTerminalWith is startInTerminal with here as the board's terminal.
func startInTerminalWith(t *testing.T, f fixture, w, h int, here *fakeOpener) *inTerminal {
	t.Helper()
	return startIn(t, f, w, h, here, terminalAnswers{})
}

// terminalAnswers is what the emulated terminal answers. status: it answers
// the program status probe (OSC 7501) as iTerm2 3.7.5+ does, else ignores it
// as Ghostty and tmux do. syncs: it reports synchronized updates (DECSET
// 2026) as supported, as iTerm2 and Ghostty do, else ignores the query.
// token: the resume token it gave the board's environment (OSC 7577), as Rex
// does; none when empty.
type terminalAnswers struct {
	status, syncs bool
	token         string
}

// startIn is startInTerminalWith in a terminal that answers as answers says.
func startIn(t *testing.T, f fixture, w, h int, here *fakeOpener, answers terminalAnswers) *inTerminal {
	t.Helper()
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := pty.Setsize(ptm, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)}); err != nil {
		t.Fatal(err)
	}
	b := &inTerminal{pty: ptm, screen: vt.NewSafeEmulator(w, h), w: w, h: h, drawn: make(chan struct{}, 1), api: &fakeAPI{f: f}, ended: make(chan struct{})}

	// Unanswered queries: what the emulator replies is read and dropped until
	// stop, as from a terminal that doesn't know them.
	stop, discarding := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(discarding)
		buf := make([]byte, 4<<10)
		for {
			if _, err := b.screen.Read(buf); err != nil {
				return
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	}()
	drawing := make(chan struct{})
	go func() {
		defer close(drawing)
		buf := make([]byte, 32<<10)
		probes, queries := 0, 0
		for {
			n, err := ptm.Read(buf)
			if n > 0 {
				b.out.mu.Lock()
				b.out.buf.Write(buf[:n])
				b.out.mu.Unlock()
				_, _ = b.screen.Write(buf[:n])
				if answers.status {
					probes = b.answer(ptm, statusProbe, "\x1b]7501;?\x1b\\", probes)
				}
				if answers.syncs {
					queries = b.answer(ptm, ansi.RequestModeSynchronizedOutput, ansi.ReportMode(ansi.ModeSynchronizedOutput, ansi.ModeReset), queries)
				}
				select {
				case b.drawn <- struct{}{}:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Not t.Context(): it ends before the cleanup below runs, and an ended
	// context kills the board, closing its input while the reader still runs.
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	m := clocked{Model: newModel(ctx, b.api, apps(&fakeTerminal{}), here, func() time.Time { return testNow }), view: &b.view}
	m.out, b.quits = newScreen(tty), m.quits
	env := []string{"TERM=xterm-256color"}
	if answers.token != "" {
		env = append(env, ansi.ProgramResumeTokenEnv+"="+answers.token)
	}
	b.p = tea.NewProgram(m, tea.WithInput(tty), tea.WithOutput(m.out), tea.WithContext(ctx), tea.WithEnvironment(env))
	go func() {
		defer close(b.ended)
		b.runErr = withTabsExpanded(realModes, tty.Fd(), io.Discard, func() error { return runBoard(ctx, b.p, m.out) })
	}()
	t.Cleanup(func() {
		// Closing the terminal ends the board's input, stopping its reader; quitting,
		// unlike killing, waits for the reader before closing the input.
		ptm.Close()
		b.p.Quit()
		select {
		case <-b.ended:
		case <-time.After(drawnWithin):
			t.Error("the board didn't quit")
			cancel()
			<-b.ended
		}
		cancel()
		tty.Close()
		<-drawing
		// Asking the emulator for its status makes it answer, which wakes the reader
		// to stop; closing the emulator instead would race its reads. Any
		// synchronized update a fake attach left open is ended first, and the query
		// repeats until the reader stops, since one lost answer would hang the
		// cleanup until the suite times out.
		close(stop)
		if _, err := b.screen.Write([]byte("\x1b[?2026l")); err != nil {
			t.Error(err)
		}
		for deadline := time.Now().Add(drawnWithin); ; {
			if _, err := b.screen.Write([]byte("\x1b[5n")); err != nil {
				t.Error(err)
			}
			select {
			case <-discarding:
				return
			case <-time.After(100 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				t.Error("the emulator's reader didn't stop")
				return
			}
		}
	})
	return b
}

// answer answers each of the board's query writes after the first answered
// ones, as a terminal that knows it would, and returns how many are answered.
func (b *inTerminal) answer(ptm *os.File, query, answer string, answered int) int {
	asked := bytes.Count(b.written(), []byte(query))
	for ; answered < asked; answered++ {
		if _, err := ptm.Write([]byte(answer)); err != nil {
			return answered
		}
	}
	return answered
}

// tick moves the board's clock to now and waits for its frame.
func (b *inTerminal) tick(t *testing.T, now time.Time) {
	t.Helper()
	b.p.Send(testTick(now))
	b.waitForView(t, "the frame at "+now.Format(time.TimeOnly))
}

// grow widens the terminal to w as iTerm2 does, adding columns without tab
// stops, then tells the board as SIGWINCH would.
func (b *inTerminal) grow(t *testing.T, w int) {
	t.Helper()
	b.screen.Resize(w, b.h)
	var stops strings.Builder
	stops.WriteString("\x1b7\x1b[3g") // save the cursor; clear every stop
	for x := 8; x < b.w; x += 8 {
		fmt.Fprintf(&stops, "\x1b[1;%dH\x1bH", x+1)
	}
	stops.WriteString("\x1b8")
	if _, err := b.screen.Write([]byte(stops.String())); err != nil {
		t.Fatal(err)
	}
	if err := pty.Setsize(b.pty, &pty.Winsize{Cols: uint16(w), Rows: uint16(b.h)}); err != nil {
		t.Fatal(err)
	}
	b.w = w
	b.p.Send(tea.WindowSizeMsg{Width: w, Height: b.h})
}

// resize resizes the terminal to w×h while the board has handed it over, as
// when a window is dragged meanwhile; Bubble Tea reads the size when it takes
// the terminal back.
func (b *inTerminal) resize(t *testing.T, w, h int) {
	t.Helper()
	b.screen.Resize(w, h)
	if err := pty.Setsize(b.pty, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)}); err != nil {
		t.Fatal(err)
	}
	b.w, b.h = w, h
}

// waitForView waits until the screen shows exactly the board's last rendered
// view.
func (b *inTerminal) waitForView(t *testing.T, what string) {
	t.Helper()
	timeout := time.NewTimer(drawnWithin)
	defer timeout.Stop()
	for {
		got, want := plain(b.screen.Render()), b.view.get()
		if want != "" && got == want {
			return
		}
		select {
		case <-b.drawn:
		case <-timeout.C:
			t.Fatalf("%s: the terminal doesn't show the view:\n%s", what, lineDiff(want, got))
		}
	}
}

// typeKeys sends what a terminal sends for typed keys and waits until the
// view shows want and the screen equals the view.
func (b *inTerminal) typeKeys(t *testing.T, sent, want string) {
	t.Helper()
	if _, err := b.pty.Write([]byte(sent)); err != nil {
		t.Fatal(err)
	}
	timeout := time.NewTimer(drawnWithin)
	defer timeout.Stop()
	for {
		view := b.view.get()
		if strings.Contains(view, want) && plain(b.screen.Render()) == view {
			return
		}
		select {
		case <-b.drawn:
		case <-timeout.C:
			t.Fatalf("after %q, the view doesn't show %q, or the terminal the view:\n%s", sent, want, lineDiff(view, plain(b.screen.Render())))
		}
	}
}

// quit quits the board and waits until it has ended and the terminal has
// drawn its output, which ends with until.
func (b *inTerminal) quit(t *testing.T, until string) {
	t.Helper()
	b.p.Quit()
	timeout := time.NewTimer(drawnWithin)
	defer timeout.Stop()
	select {
	case <-b.ended:
	case <-timeout.C:
		t.Fatal("the board didn't quit")
	}
	if b.runErr != nil {
		t.Errorf("the board ended: %v", b.runErr)
	}
	b.waitForWritten(t, "what it wrote as it ended", func(out []byte) bool { return bytes.HasSuffix(out, []byte(until)) })
}

// waitForWritten waits until done reports the board's output complete.
func (b *inTerminal) waitForWritten(t *testing.T, what string, done func([]byte) bool) {
	t.Helper()
	timeout := time.NewTimer(drawnWithin)
	defer timeout.Stop()
	for !done(b.written()) {
		select {
		case <-b.drawn:
		case <-timeout.C:
			t.Fatalf("%s: never written; the end of what was:\n%q", what, tail(b.written(), 400))
		}
	}
}

// tail is the last n bytes of out, or all of it.
func tail(out []byte, n int) []byte { return out[max(len(out)-n, 0):] }

// written is everything the board wrote to the terminal.
func (b *inTerminal) written() []byte {
	b.out.mu.Lock()
	defer b.out.mu.Unlock()
	return bytes.Clone(b.out.buf.Bytes())
}

// plain is s without styling, each line without its trailing blanks.
func plain(s string) string {
	lines := strings.Split(ansi.Strip(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// The board in a terminal takes the mouse as served: it queries alternate
// scroll mode, then sets it, reporting no mouse, so the arrows a terminal
// sends for the wheel (CSI B, or SS3 B in application cursor mode) move
// through the keys (?). Serving mouse on turns reporting on and the mode off,
// and serving wheel reverses it; on quit the mode is restored as the
// terminal had it, which this one didn't report.
func TestTerminalTakesTheMouseAsServed(t *testing.T) {
	b := startInTerminal(t, loadFixture(t, "mixed"), 120, 32)
	b.waitForView(t, "the first frame")
	// Alternate scroll follows the fetched mouse setting, which a slow machine
	// may draw a frame before.
	b.waitForWritten(t, "the alternate scroll asked about, then set", func(out []byte) bool {
		query, set := strings.Index(string(out), altScrollQuery), strings.Index(string(out), altScrollSet)
		return query >= 0 && set > query
	})
	out := string(b.written())
	if reporting(out) {
		t.Errorf("the wheel's mouse reports the mouse:\n%q", out)
	}
	b.typeKeys(t, "?", "Column left · on the board · default")
	b.typeKeys(t, "\x1b[B", "Column right · on the board · default")
	b.typeKeys(t, "\x1bOB", "Move down ·")
	b.typeKeys(t, "\x1b[A", "Column right · on the board · default")
	b.typeKeys(t, "\x1b", "NEEDS YOU")

	since := len(b.written())
	b.serveMouse(model.MouseOn)
	b.waitForWritten(t, "the mouse on", func(out []byte) bool {
		s := string(out[since:])
		return strings.Contains(s, altScrollReset) && strings.Contains(s, "\x1b[?1002h") && strings.Contains(s, "\x1b[?1006h")
	})
	since = len(b.written())
	b.serveMouse(model.MouseWheel)
	b.waitForWritten(t, "the wheel again", func(out []byte) bool {
		s := string(out[since:])
		return strings.Contains(s, altScrollSet) && strings.Contains(s, "\x1b[?1002l") && strings.Contains(s, "\x1b[?1006l")
	})
	b.quit(t, altScrollReset+titlesBack)
}

// Enter on an attn-hosted agent hands the terminal to attn attach (a fake that
// draws through its input as tmux does, prints tmux's exit message, and ends
// once a line is typed): the board leaves its alternate screen and restores
// alternate scroll mode, and the fake draws. After a resize meanwhile, the
// board, back, sets the mode again, re-enables scheme notices, and sets its
// title (which tmux would have changed), then enters its alternate screen and
// draws at the new size with the agent still selected. Nothing attach
// printed reaches the terminal.
func TestTerminalShowsAnAgentInTheBoardsPlace(t *testing.T) {
	attach := `printf '\033[?1049h\033[2J\033[HFAKE-ATTACH %s' "$0" >&0; read line; printf '\033[?1049l' >&0; echo "[detached (from session r-0123456789ab)]"`
	b := startInTerminalWith(t, hostedFixture(t), 120, 32, &fakeOpener{app: model.TerminalITerm2, attach: []string{"/bin/sh", "-c", attach}})
	b.waitForView(t, "the first frame")
	b.typeKeys(t, "j", "⏎  open here")
	since := len(b.written())
	if _, err := b.pty.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForScreen(t, "the agent in the board's place", "FAKE-ATTACH a-000000000002")
	out := string(b.written()[since:])
	left, handed := strings.Index(out, "\x1b[?1049l"), strings.Index(out, altScrollReset)
	if left < 0 || handed < left {
		t.Errorf("as it handed over: left the alternate screen at %d, the scroll mode put back at %d:\n%q", left, handed, out)
	}

	b.screen.Resize(130, 34)
	if err := pty.Setsize(b.pty, &pty.Winsize{Cols: 130, Rows: 34}); err != nil {
		t.Fatal(err)
	}
	since = len(b.written())
	if _, err := b.pty.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the board back", func(out []byte) bool {
		back := string(out[since:])
		again, screen := strings.Index(back, altScrollSet+noticesOn+titled(5)), strings.LastIndex(back, "\x1b[?1049h")
		return again >= 0 && screen > again
	})
	b.w, b.h = 130, 34
	b.waitForView(t, "the board at its new size")
	if view := b.view.get(); !strings.Contains(view, "⏎  open here") || len(strings.Split(view, "\n")) != 34 {
		t.Errorf("the board back:\n%s", view)
	}
	if bytes.Contains(b.written(), []byte("[detached")) {
		t.Error("what attn attach printed reached the terminal")
	}
}

// A ctrl+c taken in once Enter's agent is ready to be shown, but before it
// is, leaves the terminal to the board, which quits: the agent is never
// attached to it.
func TestTerminalIsntLentAsTheBoardQuits(t *testing.T) {
	here := &fakeOpener{app: model.TerminalITerm2, attach: []string{"/bin/sh", "-c", `printf 'FAKE-ATTACH %s' "$0" >&0`}}
	b := startIn(t, hostedFixture(t), 120, 32, here, terminalAnswers{syncs: true})
	here.mu.Lock()
	here.handing = func() { b.quits.Store(true) }
	here.mu.Unlock()
	b.waitForView(t, "the first frame")
	b.typeKeys(t, "j", "⏎  open here")
	since := len(b.written())
	if _, err := b.pty.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the board back", func(out []byte) bool {
		left := bytes.Index(out[since:], []byte("\x1b[?1049l"))
		return left >= 0 && bytes.Contains(out[since+left:], []byte("\x1b[?1049h"))
	})
	if _, err := b.pty.Write([]byte{3}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-b.ended:
	case <-time.After(drawnWithin):
		t.Fatal("the board didn't quit")
	}
	if b.runErr != nil || bytes.Contains(b.written(), []byte("FAKE-ATTACH")) {
		t.Errorf("ended with %v, having written:\n%q", b.runErr, b.written()[since:])
	}
}

// Enter on the agent in the board's split zooms it into the board's
// terminal, and once it detaches, the board reopens the split on it, as b
// does.
func TestTerminalZoomsTheSplit(t *testing.T) {
	attach := `printf '\033[?1049h\033[2J\033[HFAKE-ATTACH %s' "$0" >&0; read line; printf '\033[?1049l' >&0`
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Attached, race.AttachedIn = true, model.PlaceSplit
	here := &fakeOpener{app: model.TerminalITerm2, shownIn: model.PlaceSplit, attach: []string{"/bin/sh", "-c", attach}}
	b := startInTerminalWith(t, f, 120, 32, here)
	b.waitForView(t, "the first frame")
	b.typeKeys(t, "j", "⏎  zoom")
	if _, err := b.pty.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForScreen(t, "the agent in the board's place", "FAKE-ATTACH a-000000000002")
	if _, err := b.pty.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	split := "split " + race.ID
	deadline := time.Now().Add(drawnWithin)
	for !slices.Contains(here.asked(), split) {
		if time.Now().After(deadline) {
			t.Fatalf("back from the zoom, the board asked for %q, want the split again", here.asked())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if want := []string{"go " + race.ID, "here " + race.ID, split}; !slices.Equal(here.asked(), want) {
		t.Errorf("asked %q, want %q", here.asked(), want)
	}
}

// An attach that fails gives the board back, saying why in its own words.
func TestTerminalShowsWhyAnAgentDidntOpen(t *testing.T) {
	attach := `echo "attn: $0 has ended: its process is gone" >&2; exit 1`
	b := startInTerminalWith(t, hostedFixture(t), 120, 32, &fakeOpener{app: model.TerminalITerm2, attach: []string{"/bin/sh", "-c", attach}})
	b.waitForView(t, "the first frame")
	b.typeKeys(t, "j", "⏎  open here")
	b.typeKeys(t, "\r", "has ended: its process is gone")
	if view := b.view.get(); !strings.Contains(view, "Couldn't show “token refresh, safely” here:") || !strings.Contains(view, "⏎  open here") {
		t.Errorf("the board back:\n%s", view)
	}
}

// waitForScreen waits until the screen shows text.
func (b *inTerminal) waitForScreen(t *testing.T, what, text string) {
	t.Helper()
	timeout := time.NewTimer(drawnWithin)
	defer timeout.Stop()
	for !strings.Contains(plain(b.screen.Render()), text) {
		select {
		case <-b.drawn:
		case <-timeout.C:
			t.Fatalf("%s: the screen doesn't show %q:\n%s", what, text, plain(b.screen.Render()))
		}
	}
}

// reporting reports whether out turns any mouse reporting on.
func reporting(out string) bool {
	for _, mode := range []string{"\x1b[?9h", "\x1b[?1000h", "\x1b[?1002h", "\x1b[?1003h", "\x1b[?1006h"} {
		if strings.Contains(out, mode) {
			return true
		}
	}
	return false
}

// serveMouse has the fake daemon serve mouse and tells the board, as saving
// config.yaml does.
func (b *inTerminal) serveMouse(mouse model.Mouse) {
	b.api.mu.Lock()
	km := b.api.keyMap()
	km.Mouse = mouse
	b.api.keys = &km
	b.api.mu.Unlock()
	b.p.Send(noticeMsg{event: client.Event{Type: client.EventChange}})
}
