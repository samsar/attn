package tui

import (
	"bytes"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/termtest"
)

// The board's terminal, asked to hold as it hands over, begins a
// synchronized update with its next write and keeps it open through the
// write that leaves the alternate screen, dropping the ends of Bubble Tea's
// own updates (its last frame, and the blank one it draws as it lets go) up
// to the leave; the handover's writes then pass unchanged (its Before, and
// the board's frame in an update of its own). Asked to hold again, it begins
// an update at once and drops the ends of Bubble Tea's frames until the
// first frame after the board asks it to release, which ends the hold, and
// writes everything after unchanged. Bubble Tea that never let go (no leave)
// is released the same way. A terminal not held is left alone, and a failed
// write reports its error.
func TestScreenHolds(t *testing.T) {
	const (
		frame  = ansi.SetModeSynchronizedOutput + "\x1b[Hthe board" + ansi.ResetModeSynchronizedOutput
		blank  = ansi.SetModeSynchronizedOutput + "\x1b[H\x1b[2J" + ansi.ResetModeSynchronizedOutput
		gone   = "\x1b[>4m\x1b[32;1H" + ansi.ResetModeAltScreenSaveCursor + "\x1b[?25h"
		before = "\x1b[?2031l"
		back   = ansi.SetModeSynchronizedOutput + ansi.SetModeAltScreenSaveCursor + "the board again" + ansi.ResetModeSynchronizedOutput + "\x1b]2;attn\x07"
		query  = "\x1b[?2026$p"
	)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	s := newScreen(w)
	write := func(p string) {
		t.Helper()
		if n, err := s.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	held := func() {
		t.Helper()
		if err := s.holdBack(); err != nil {
			t.Fatal(err)
		}
	}
	held() // not held: nothing written
	write(gone)
	s.hold()
	write(frame)
	write(blank + gone + before)
	write(back)
	held()
	write(blank)
	write(query)
	s.release()
	write(query)
	write(frame)
	write(frame)
	s.hold()
	write(frame)
	s.release()
	write(blank)
	write(frame)
	w.Close()
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	open := func(s string) string { return strings.TrimSuffix(s, ansi.ResetModeSynchronizedOutput) }
	begin := ansi.SetModeSynchronizedOutput
	want := gone +
		begin + open(frame) + open(blank) + gone + before + back +
		begin + open(blank) + query + query + frame + frame +
		begin + open(frame) + blank + frame
	if string(got) != want {
		t.Errorf("wrote %q,\nwant %q", got, want)
	}
	if n, err := s.Write([]byte(frame)); n != 0 || err == nil {
		t.Errorf("a write to a closed terminal: %d, %v", n, err)
	}
	s.hold()
	if err := s.holdBack(); err == nil {
		t.Error("holding a closed terminal: no error")
	}
}

// In a terminal reporting synchronized updates (iTerm2, Ghostty), Enter hands
// the terminal to attn attach --synced (a fake, holding as tmux does: its
// first frame in an update, and an update begun before it leaves the
// alternate screen on ctrl+\), and the terminal shows only the board and the
// agent from Enter until the board is back: never the main screen, nor a
// blank one. The board begins an update as Bubble Tea lets go, ended by the
// agent's first frame, and the handover redraws the board the moment attn
// attach exits, in an update that ends the detach's, then holds it until the
// board has drawn itself again, past the blank view Bubble Tea keeps. Where tmux redrew the
// agent and ended that update, or began none (Claude exiting), a blank and
// the main screen can show as tmux leaves, but only until that frame. A
// resize meanwhile gets no old-size frame, the update held until Bubble
// Tea's first frame at the new size. In a terminal without synchronized
// updates, the board holds nothing, doesn't ask attn attach to, and doesn't
// redraw first, so the main screen shows in between.
func TestTerminalHoldsTheBoardThroughTheSwitch(t *testing.T) {
	const (
		w, h = 120, 32
		// leaving is how the fake attach exits, as tmux does: clear its screen, then
		// leave the alternate screen.
		leaving = "\x1b[H\x1b[2J" + ansi.ResetModeAltScreenSaveCursor
		attach  = `id=$0; [ "$0" = --synced ] && held=1 && id=$1
printf '\033[?1049h\033[H\033[2J' >&0
printf '\033[?2026hFAKE-ATTACH %s\033[?2026l' "$id" >&0
read line
[ -n "$held" ] && [ -z "$EXITED" ] && printf '\033[?2026h' >&0
[ -n "$REDRAWN" ] && printf '\033[?2026h\033[HFAKE-ATTACH again\033[?2026l' >&0
printf '\033[H\033[2J\033[?1049l' >&0
echo "[detached (from session r-0123456789ab)]"`
	)
	tests := []struct {
		name    string
		syncs   bool
		env     string
		resized bool
	}{
		{"a terminal with synchronized updates", true, "", false},
		{"one whose hold tmux ended, drawing the agent again", true, "REDRAWN", false},
		{"one the agent's Claude exited in, no hold begun", true, "EXITED", false},
		{"one resized while the agent showed", true, "", true},
		{"one without", false, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.env != "" {
				t.Setenv(tt.env, "1")
			}
			here := &fakeOpener{app: model.TerminalITerm2, attach: []string{"/bin/sh", "-c", attach}}
			b := startIn(t, hostedFixture(t), w, h, here, terminalAnswers{syncs: tt.syncs})
			b.waitForView(t, "the first frame")
			b.typeKeys(t, "j", "⏎  open here")
			since := len(b.written())
			if _, err := b.pty.Write([]byte("\r")); err != nil {
				t.Fatal(err)
			}
			b.waitForScreen(t, "the agent in the board's place", "FAKE-ATTACH a-000000000002")
			handedOver := b.view.get()
			if tt.resized {
				b.resize(t, w+10, h+2)
			}
			if _, err := b.pty.Write([]byte("x\r")); err != nil {
				t.Fatal(err)
			}
			// Bubble Tea has the terminal back once it re-enables bracketed paste, after
			// the fake has left.
			b.waitForWritten(t, "the board back", func(out []byte) bool {
				left := bytes.LastIndex(out, []byte(leaving))
				return left >= 0 && bytes.Contains(out[left:], []byte(ansi.SetModeBracketedPaste))
			})
			b.waitForView(t, "the board back")
			out := b.written()
			left := bytes.LastIndex(out, []byte(leaving)) + len(leaving)
			drawn := drawnBack(out[left:])
			var unlike []termtest.Shown
			for _, s := range termtest.Replay(out, w, h) {
				if s.At > since && (!s.Alt || s.Blank) {
					unlike = append(unlike, s)
				}
			}
			switch held := tt.syncs && !tt.resized; {
			case !slices.Equal(here.synced, []bool{tt.syncs}):
				t.Errorf("attach held %v, want %v", here.synced, tt.syncs)
			case !tt.syncs:
				if !slices.ContainsFunc(unlike, func(s termtest.Shown) bool { return !s.Alt }) {
					t.Errorf("from Enter until the board was back, the terminal could show %+v; want its main screen between, as before", unlike)
				}
			case held != (drawn > 0):
				t.Errorf("the handover drew the board's frame before Bubble Tea's first: %v, want %v", drawn > 0, held)
			case tt.env == "" && len(unlike) > 0:
				t.Errorf("from Enter until the board was back, the terminal could show %+v; want the board and the agent alone", unlike)
			case tt.env != "" && slices.ContainsFunc(unlike, func(s termtest.Shown) bool { return s.At < left-len(leaving) || s.At >= left+drawn }):
				t.Errorf("but from tmux's leaving to the board's frame drawn again, the terminal could show %+v", unlike)
			}
			if drawn > 0 {
				if screen, alt := termtest.Screen(out[:left+drawn], w, h); !alt || plain(screen) != handedOver {
					t.Errorf("the handover's frame, on the alternate screen %v, shows:\n%s", alt, lineDiff(handedOver, plain(screen)))
				}
			}
		})
	}
}

// drawnBack is the length, in the output after tmux left, of the handover's
// redrawn board frame: the first synchronized update to end there, if it ends
// before Bubble Tea takes the terminal back (re-enabling bracketed paste); 0
// if Bubble Tea's own first frame comes first.
func drawnBack(after []byte) int {
	end := bytes.Index(after, []byte(ansi.ResetModeSynchronizedOutput))
	restored := bytes.Index(after, []byte(ansi.SetModeBracketedPaste))
	if end < 0 || (restored >= 0 && restored < end) {
		return 0
	}
	return end + len(ansi.ResetModeSynchronizedOutput)
}

// The redrawn last frame is the whole view at its size, in one synchronized
// update: the alternate screen entered, the cursor hidden, the theme's canvas
// and text set where the view sets them, and colors as Bubble Tea draws them.
func TestLastFrame(t *testing.T) {
	const w, h = 100, 30
	for _, tt := range []struct {
		name    string
		theme   model.Theme
		profile colorprofile.Profile
		colors  string
	}{
		{"the terminal's own background, 256 colors", model.ThemeAuto, colorprofile.ANSI256, ""},
		{"the dark theme's canvas, true color", model.ThemeDark, colorprofile.TrueColor, ansi.SetBackgroundColor("#0d1014")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := boardModel(t, loadFixture(t, "mixed"), w, h)
			m.theme, m.pal = tt.theme, paletteFor(tt.theme, background{})
			for _, msg := range []tea.Msg{tea.EnvMsg{"TERM=xterm-256color"}, tea.ColorProfileMsg{Profile: tt.profile}} {
				m = send(t, m, msg)
			}
			f := m.lastFrame()
			if f.W != w || f.H != h {
				t.Errorf("drawn at %d×%d, want the board's %d×%d", f.W, f.H, w, h)
			}
			if !strings.HasPrefix(f.Seq, ansi.SetModeSynchronizedOutput+ansi.SetModeAltScreenSaveCursor+ansi.ResetModeTextCursorEnable) || !strings.HasSuffix(f.Seq, ansi.ResetModeSynchronizedOutput) {
				t.Errorf("begins %q, ends %q; want an update, the alternate screen entered and the cursor hidden, to its end", f.Seq[:min(len(f.Seq), 24)], f.Seq[max(len(f.Seq)-8, 0):])
			}
			if set := strings.Contains(f.Seq, "\x1b]11;"); set != (tt.colors != "") || !strings.Contains(f.Seq, tt.colors) {
				t.Errorf("the terminal's background set %v, want %q", set, tt.colors)
			}
			if trueColor := strings.Contains(f.Seq, "38;2;"); trueColor != (tt.profile == colorprofile.TrueColor) {
				t.Errorf("in true color %v, for a terminal of %v", trueColor, tt.profile)
			}
			emu := vt.NewEmulator(w, h)
			if _, err := emu.Write([]byte("$ attn\r\n" + f.Seq)); err != nil {
				t.Fatal(err)
			}
			if got, want := plain(emu.Render()), plain(m.View().Content); !emu.IsAltScreen() || got != want {
				t.Errorf("on the alternate screen %v, showing:\n%s", emu.IsAltScreen(), lineDiff(want, got))
			}
		})
	}
}

// Bubble Tea measures graphemes once the terminal answers for mode 2027, set
// or reset, since it can turn it on; the redrawn frame measures them the
// same way. Its environment and colors are as Bubble Tea reported.
func TestDrawingAsTold(t *testing.T) {
	for setting, want := range map[ansi.ModeSetting]ansi.Method{
		ansi.ModeNotRecognized:    ansi.WcWidth,
		ansi.ModeSet:              ansi.GraphemeWidth,
		ansi.ModeReset:            ansi.GraphemeWidth,
		ansi.ModePermanentlySet:   ansi.GraphemeWidth,
		ansi.ModePermanentlyReset: ansi.WcWidth,
	} {
		if got := (drawing{}).told(tea.ModeReportMsg{Mode: ansi.ModeUnicodeCore, Value: setting}).widths; got != want {
			t.Errorf("mode 2027 answered %d: widths %v, want %v", setting, got, want)
		}
	}
	if got := (drawing{}).told(tea.ModeReportMsg{Mode: ansi.ModeSynchronizedOutput, Value: ansi.ModeReset}).widths; got != ansi.WcWidth {
		t.Errorf("mode 2026 answered: widths %v", got)
	}
	d := (drawing{}).told(tea.EnvMsg{"TERM=xterm-ghostty"}).told(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	if !slices.Equal(d.env, []string{"TERM=xterm-ghostty"}) || d.profile != colorprofile.TrueColor {
		t.Errorf("told the environment and the colors: %+v", d)
	}
}
