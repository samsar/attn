package tui

import (
	"bytes"
	"fmt"
	"image/color"
	"os"
	"slices"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/lucasb-eyer/go-colorful"

	"github.com/samsar/attn/internal/terminal"
)

// Enter and ctrl+\ switch between the board and an agent without a frame of
// the terminal's main screen, or a blank one, showing, where the terminal
// supports synchronized updates (DECSET 2026; iTerm2 and Ghostty), as the
// board learns from Bubble Tea's mode query (syncs). Inside an update the
// terminal keeps showing what it showed when the update began.
//
// Handing over, Bubble Tea draws a blank frame (so that its last view isn't
// left on an inline screen), then leaves the alternate screen before tmux
// enters it. So the board's terminal begins an update with Bubble Tea's next
// write once the board hands over (screen.hold), keeping the board through
// the blank frame and the leave, and tmux's first agent frame ends it.
//
// Coming back, attn attach --synced has tmux begin an update as ctrl+\
// detaches (internal/runtime/tmux). tmux sometimes ends it itself by
// redrawing the agent, and nothing begins one when Claude exits or another
// terminal takes the agent, so when attn attach exits, the handover writes
// the board's last frame (lastFrame) in an update of its own, leaving at
// most the ~1-18 ms attach takes to exit. Then the terminal holds that
// frame (screen.holdBack) until the board has drawn itself again
// (screen.release): Bubble Tea keeps the blank view until the board's next
// frame, and draws it if its first frame comes first, as on a busy machine.
// Without update support, the board holds nothing and doesn't redraw.

// screen is the board's terminal as Bubble Tea writes to it. Asked to hold
// (hold), it begins a synchronized update with its next write and drops the
// ends of Bubble Tea's own updates, through the write that leaves the
// alternate screen; then it passes the handover's own writes until the
// handover asks it to hold again (holdBack), dropping the ends again, until
// the end of the first frame Bubble Tea draws once the board asks it to
// release. It changes nothing else written.
type screen struct {
	f *os.File

	mu sync.Mutex
	// held: holding, from hold until a frame after release; begun: the hold's
	// update has begun; away: Bubble Tea has left the alternate screen, so the
	// handover's writes pass until holdBack; releasing: release was asked.
	held, begun, away, releasing bool
}

func newScreen(f *os.File) *screen { return &screen{f: f} }

// leave is Bubble Tea's sequence for leaving the alternate screen; begin
// starts a synchronized update and endUpdate ends one.
var (
	leave     = []byte(ansi.ResetModeAltScreenSaveCursor)
	begin     = []byte(ansi.SetModeSynchronizedOutput)
	endUpdate = []byte(ansi.ResetModeSynchronizedOutput)
)

// hold holds what the terminal shows from the next write, as the board
// hands it over.
func (s *screen) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held, s.begun, s.away, s.releasing = true, false, false, false
}

// holdBack holds what the terminal shows from now, the handover having
// written its last: the board's frame, where it fits. A terminal not held
// is left alone.
func (s *screen) holdBack() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.held {
		return nil
	}
	s.away, s.begun = false, true
	if _, err := s.f.Write(begin); err != nil {
		return fmt.Errorf("hold the board's terminal: %w", err)
	}
	return nil
}

// release ends the hold with the next frame Bubble Tea draws (its next
// write that ends an update), which the board asks for once it has drawn
// itself again. Bubble Tea couldn't let the terminal go if it never left:
// that frame ends the hold too.
func (s *screen) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held {
		s.releasing = true
	}
}

// Write writes p to the terminal, held as hold, holdBack and release say.
func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := p
	switch {
	case !s.held, s.away:
	case s.releasing && bytes.Contains(p, endUpdate):
		s.held, s.begun, s.releasing = false, false, false
	default:
		held, rest := p, []byte(nil)
		if i := bytes.Index(p, leave); i >= 0 {
			held, rest = p[:i], p[i:]
		}
		var first []byte
		if !s.begun {
			first = begin
		}
		out = slices.Concat(first, bytes.ReplaceAll(held, endUpdate, nil), rest)
		s.begun = true
		if rest != nil {
			s.away, s.begun = true, false
		}
	}
	if _, err := s.f.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Read, Close and Fd pass through to the terminal: Bubble Tea uses them for
// its size and settings. File is the terminal itself, which your editor draws
// on.
func (s *screen) Read(p []byte) (int, error) { return s.f.Read(p) }
func (s *screen) Close() error               { return s.f.Close() }
func (s *screen) Fd() uintptr                { return s.f.Fd() }
func (s *screen) File() *os.File             { return s.f }

// drawing is how Bubble Tea draws on the board's terminal, as it reported:
// the environment (TERM), the color profile, character widths, and graphemes
// when the terminal supports mode 2027. lastFrame draws with it, so the frame
// matches Bubble Tea's own.
type drawing struct {
	env     []string
	profile colorprofile.Profile
	widths  ansi.Method
}

// told is d updated from msg, Bubble Tea's report about the terminal.
func (d drawing) told(msg tea.Msg) drawing {
	switch msg := msg.(type) {
	case tea.EnvMsg:
		d.env = []string(msg)
	case tea.ColorProfileMsg:
		d.profile = msg.Profile
	case tea.ModeReportMsg:
		if msg.Mode == ansi.ModeUnicodeCore && slices.Contains([]ansi.ModeSetting{ansi.ModeSet, ansi.ModeReset, ansi.ModePermanentlySet}, msg.Value) {
			d.widths = ansi.GraphemeWidth
		}
	}
	return d
}

// lastFrame draws the board's current frame whole, for the handover to write
// the moment attn attach exits (terminal.Handover's Back), so the terminal
// shows the board rather than what tmux left until Bubble Tea's first frame
// back. It is one synchronized update, entering the alternate screen and
// setting colors and cursor as the view has them, then the view exactly as
// Bubble Tea draws it, so its next frame changes nothing.
func (m Model) lastFrame() terminal.Frame {
	v := m.View()
	var out bytes.Buffer
	out.WriteString(ansi.SetModeSynchronizedOutput + ansi.SetModeAltScreenSaveCursor + ansi.ResetModeTextCursorEnable)
	for _, c := range []struct {
		c   color.Color
		set func(string) string
	}{{v.BackgroundColor, ansi.SetBackgroundColor}, {v.ForegroundColor, ansi.SetForegroundColor}} {
		if c.c == nil {
			continue
		}
		if col, ok := colorful.MakeColor(c.c); ok {
			out.WriteString(c.set(col.Hex()))
		}
	}
	cells := uv.NewScreenBuffer(m.w, m.h)
	cells.Method = m.drawing.widths
	uv.NewStyledString(v.Content).Draw(cells, cells.Bounds())
	r := uv.NewTerminalRenderer(&out, m.drawing.env)
	r.SetColorProfile(m.drawing.profile)
	r.SetFullscreen(true)
	r.SetRelativeCursor(false)
	r.Redraw(cells.RenderBuffer)
	_ = r.Flush() // into out, which takes every write
	out.WriteString(ansi.ResetModeSynchronizedOutput)
	return terminal.Frame{Seq: out.String(), W: m.w, H: m.h}
}

// endHold ends a synchronized update the board may have left open on exit (a
// quit or signal arriving before Bubble Tea's next frame), which would freeze
// the terminal on the board's last frame for up to a second. Ending none is
// harmless.
func (m Model) endHold() string {
	if !m.syncs {
		return ""
	}
	return ansi.ResetModeSynchronizedOutput
}
