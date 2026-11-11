// Package termtest tells tests what a terminal could have shown while
// programs wrote to it.
package termtest

import (
	"bytes"
	"io"
	"slices"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
)

// Shown is what a terminal could show At bytes into the output: whether
// the alternate screen is up (Alt), and whether it is empty (Blank).
type Shown struct {
	At         int
	Alt, Blank bool
}

// Replay feeds out to a w×h emulator one sequence or text run at a time
// and returns every change in what the terminal could show. A terminal
// draws when it likes, so any point outside a synchronized update (DECSET
// 2026) may be a frame, and an update's end is one. During an update the
// terminal keeps showing what it showed when the update began (iTerm2
// draws a snapshot, Ghostty its last frame), so a Shown lasts until the
// next one. The bytes carry no timing.
func Replay(out []byte, w, h int) []Shown {
	emu := vt.NewEmulator(w, h)
	stop := answered(emu)
	defer stop()
	var (
		shown   []Shown
		syncing bool
		state   byte
	)
	for at := 0; at < len(out); {
		n := next(out[at:], &state)
		seq := out[at : at+n]
		at += n
		// The emulator ignores the update markers; the terminal acts on them.
		_, _ = emu.Write(seq)
		switch {
		case bytes.Equal(seq, []byte(ansi.SetModeSynchronizedOutput)):
			syncing = true
		case bytes.Equal(seq, []byte(ansi.ResetModeSynchronizedOutput)):
			syncing = false
		}
		if syncing {
			continue
		}
		now := Shown{At: at, Alt: emu.IsAltScreen(), Blank: blank(emu)}
		if len(shown) == 0 || shown[len(shown)-1].Alt != now.Alt || shown[len(shown)-1].Blank != now.Blank {
			shown = append(shown, now)
		}
	}
	return shown
}

// Screen is what a w×h terminal shows after out is written, and whether
// it is the alternate screen.
func Screen(out []byte, w, h int) (screen string, alt bool) {
	emu := vt.NewEmulator(w, h)
	stop := answered(emu)
	defer stop()
	_, _ = emu.Write(out)
	return emu.Render(), emu.IsAltScreen()
}

// next returns the length of the first sequence or text run in b, at
// least one byte. A text run fills cells and switches no screen.
func next(b []byte, state *byte) int {
	n := 0
	for n < len(b) {
		_, width, m, st := ansi.DecodeSequence(b[n:], *state, nil)
		if width == 0 && n > 0 {
			return n
		}
		*state = st
		n += max(m, 1)
		if width == 0 {
			return n
		}
	}
	return n
}

func blank(emu *vt.Emulator) bool {
	for y := range emu.Height() {
		for x := range emu.Width() {
			if c := emu.CellAt(x, y); c != nil && !slices.Contains([]string{"", " "}, c.Content) {
				return false
			}
		}
	}
	return true
}

// answered drains emu's replies to queries (an emulator blocks a write
// until its reply is read) until the returned func closes the reply pipe
// and waits. Closing the emulator instead would race its reads.
func answered(emu *vt.Emulator) (stop func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, emu)
	}()
	return func() {
		if answers, ok := emu.InputPipe().(io.Closer); ok {
			_ = answers.Close()
			<-done
		}
	}
}
