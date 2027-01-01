//go:build e2e

package e2e

import (
	"bytes"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/termtest"
)

// titlesBack is how the board's terminal ends: its title cleared, then
// the titles it pushed onto the terminal's title stack at start restored.
const titlesBack = "\x1b]0;\x07\x1b[23;0t"

// shellScreen is the shell's screen the board starts over.
const shellScreen = "$ attn"

// TestNoFlashBetweenTheBoardAndTheAgent runs the board in a terminal with
// synchronized updates (as iTerm2 and Ghostty have) against a hosted agent
// at its prompt, switching with Enter and ctrl+\ six times, three of them
// with ctrl+\ sent the instant the board lets go, before tmux has the
// terminal. From the board's first frame until it quits the terminal shows
// only the board or the agent, never the main screen or a blank one: each
// side holds its last frame until the other's first. The board retitles
// the tab on each return and restores the old titles on quit, and toggles
// the light/dark notices around each handover. The shell's screen is
// unchanged after, with nothing in the scrollback.
func TestNoFlashBetweenTheBoardAndTheAgent(t *testing.T) {
	e := enterSetup(t)
	b, emu := switching(t, e, e.env, []bool{false, false, false, true, true, true}, false)
	written := b.written()

	if !bytes.HasSuffix(written, []byte(titlesBack)) || !bytes.HasPrefix(written, []byte("\x1b[22;0t")) {
		t.Errorf("the board's first and last bytes: %q … %q; want the titles kept, then its own cleared and the titles given back", written[:min(len(written), 16)], written[max(len(written)-32, 0):])
	}
	if n := bytes.Count(written, []byte("\x1b]0;attn")); n < 7 {
		t.Errorf("the board titled its tab %d times, want once as it started and again each of the 6 times it was back", n)
	}
	// tmux also turns the notices on as it attaches and off as it detaches.
	on, off := bytes.Count(written, []byte(noticesOn)), bytes.Count(written, []byte(noticesOff))
	lastOn, lastOff := bytes.LastIndex(written, []byte(noticesOn)), bytes.LastIndex(written, []byte(noticesOff))
	if on < 7 || off != on || lastOff < lastOn {
		t.Errorf("the notices on %d times and off %d, the last on at byte %d and off at %d; want on as it started and each of the 6 times it was back, off each time it handed over and as it quit, last", on, off, lastOn, lastOff)
	}
	for _, s := range unlikeEither(written) {
		t.Errorf("between the board's first frame and its quitting, the terminal could show %+v at byte %d of %d", s, s.At, len(written))
	}
	shellAsItWas(t, emu)
}

// TestFlashWhileTheAgentWorks is the same with the agent drawing
// constantly, as Claude does with its spinner, ten times (half with a fast
// ctrl+\), then once more ended by /exit. tmux may redraw the agent as
// ctrl+\ detaches, ending the hold the key began, and /exit begins none,
// so a blank or main screen can show briefly until the board's frame,
// which attn attach's exit brings. Each such moment's length is logged, and
// there may be none; that Replay would see one, TestReplay checks.
// Nothing lands on the main screen or in the scrollback.
func TestFlashWhileTheAgentWorks(t *testing.T) {
	e := enterSetup(t)
	fast := []bool{false, true, false, true, false, true, false, true, false, true}
	b, emu := switching(t, e, append(slices.Clone(e.env), spinEnv+"=1"), fast, true)
	written := b.written()

	shown := termtest.Replay(written, 100, 30)
	var longest time.Duration
	moments := 0
	for _, s := range unlikeEither(written) {
		if !s.Alt {
			moments++
		}
		next := slices.IndexFunc(shown, func(n termtest.Shown) bool { return n.At > s.At && n.Alt && !n.Blank })
		if next < 0 || bytes.Contains(written[s.At:shown[next].At], []byte(ansi.SetModeBracketedPaste)) {
			t.Errorf("the terminal could show %+v at byte %d of %d until Bubble Tea's first frame back, or later; want the board's frame drawn again before it", s, s.At, len(written))
			continue
		}
		longest = max(longest, b.arrived(shown[next].At).Sub(b.arrived(s.At)))
	}
	t.Logf("the main screen could show for a moment in %d of %d switches back, for %v at most", moments, len(fast)+1, longest)
	shellAsItWas(t, emu)
}

// switching runs the board over a shell's screen in a terminal with
// synchronized updates (reported off when asked) against a hosted agent
// started with newEnv. It does Enter and ctrl+\ once per entry in fast
// (ctrl+\ sent the instant the board lets go where true); with exit,
// Enter once more and the agent's Claude exits, bringing the board back;
// then the board quits. It returns the board and the terminal.
func switching(t *testing.T, e enterTest, newEnv []string, fast []bool, exit bool) (*attached, *cvt.SafeEmulator) {
	t.Helper()
	terminalApp := e.app(t, fakeTerminalName)
	out, code := attn(t, e.bin, newEnv, "new", e.work)
	startedAgent(t, out, code)

	emu := cvt.NewSafeEmulator(100, 30)
	// Told the mode is off, the emulator reports it when asked, as a terminal
	// with synchronized updates does.
	if _, err := emu.Write([]byte(shellScreen + "\r\n" + ansi.ResetModeSynchronizedOutput)); err != nil {
		t.Fatal(err)
	}
	b := runOn(t, exec.Command(terminalApp, e.bin), e.env, emu)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	// The board may title its tab after the frame that shows it: a key sent between
	// the two would go before the title.
	titled := func(written []byte) bool { return bytes.Contains(written, []byte("\x1b]0;attn")) }
	b.waitFor(t, "the board, the agent selected", func(s string) bool {
		return shows("⏎  open here   o  open in a tab ↗")(s) && titled(b.written())
	})
	// back waits until the board has its terminal back: the screen as board
	// says, and since tmux left the alternate screen, its tab titled and Bubble
	// Tea's bracketed paste set again.
	back := func(board func(string) bool) {
		b.waitFor(t, "the board back", func(s string) bool {
			written := b.written()
			left := bytes.LastIndex(written, []byte(ansi.ResetModeAltScreenSaveCursor))
			return board(s) && left >= 0 && titled(written[left:]) && bytes.Contains(written[left:], []byte(ansi.SetModeBracketedPaste))
		})
	}

	for _, now := range fast {
		left := bytes.Count(b.written(), []byte(ansi.ResetModeAltScreenSaveCursor))
		b.send(t, "\r")
		if now {
			// The instant the board lets go of its terminal, before tmux has it; tmux
			// takes the key first.
			waitUntil(t, "the board to hand its terminal over", func() bool {
				return bytes.Count(b.written(), []byte(ansi.ResetModeAltScreenSaveCursor)) > left
			})
		} else {
			b.waitFor(t, "the agent in the board's terminal", shows(hostedMark))
		}
		b.send(t, "\x1c")
		back(shows("⏎  open here"))
	}
	if exit {
		b.send(t, "\r")
		b.waitFor(t, "the agent in the board's terminal", shows(hostedMark))
		b.send(t, "q")
		back(func(s string) bool { return !strings.Contains(s, hostedMark) })
	}
	b.send(t, "q")
	if err := b.exited(t); err != nil {
		t.Fatalf("the board quit: %v", err)
	}
	return b, emu
}

// unlikeEither is what the terminal could show other than the board or the
// agent, from the board's first frame until it quit.
func unlikeEither(written []byte) []termtest.Shown {
	quit := bytes.LastIndex(written, []byte(ansi.ResetModeAltScreenSaveCursor))
	shown := termtest.Replay(written, 100, 30)
	first := slices.IndexFunc(shown, func(s termtest.Shown) bool { return s.Alt && !s.Blank })
	var unlike []termtest.Shown
	for _, s := range shown[first+1:] {
		if s.At <= quit && (!s.Alt || s.Blank) {
			unlike = append(unlike, s)
		}
	}
	return unlike
}

// shellAsItWas checks the terminal shows the shell's screen as before the
// board, with nothing in its scrollback.
func shellAsItWas(t *testing.T, emu *cvt.SafeEmulator) {
	t.Helper()
	if screen := strings.TrimRight(ansi.Strip(emu.Render()), "\n "); screen != shellScreen || emu.ScrollbackLen() != 0 {
		t.Errorf("the shell's screen after the board: %q, %d lines in the scrollback; want %q alone, none", screen, emu.ScrollbackLen(), shellScreen)
	}
}
