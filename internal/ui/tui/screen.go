package tui

import (
	"bytes"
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
// the terminal's main screen showing, where the terminal supports
// synchronized updates (DECSET 2026; iTerm2 and Ghostty), as the board learns
// from Bubble Tea's mode query (syncs). Handing over, Bubble Tea leaves the
// alternate screen before tmux enters it, which would flash the main screen.
// So the board begins an update just before Bubble Tea leaves
// (screen.holdLeaving), and tmux's first agent frame ends it; attn attach
// --synced has tmux begin one as ctrl+\ detaches (internal/runtime/tmux).
//
// Inside an update the terminal keeps showing what it showed when the update
// began. tmux sometimes ends the update itself by redrawing the agent, and
// nothing begins one when Claude exits or another terminal takes the agent;
// then the main screen shows until Bubble Tea's next frame, ~20 ms later. So
// when attn attach exits, the handover writes the board's last frame
// (lastFrame) in an update of its own before Bubble Tea takes the terminal
// back, leaving at most the ~1-18 ms attach takes to exit. Without update
// support, the board begins none and doesn't redraw.

// screen is the board's terminal as Bubble Tea writes to it. When asked
// (holdLeaving), it begins a synchronized update in the write that leaves the
// alternate screen, before the leave, so nothing of the main screen shows. It
// changes nothing else written.
type screen struct {
	f *os.File

	mu      sync.Mutex
	holding bool
}

func newScreen(f *os.File) *screen { return &screen{f: f} }

// leave is Bubble Tea's sequence for leaving the alternate screen; begin
// starts a synchronized update.
var (
	leave = []byte(ansi.ResetModeAltScreenSaveCursor)
	begin = []byte(ansi.SetModeSynchronizedOutput)
)

// holdLeaving sets whether the next write that leaves the alternate screen
// begins a synchronized update first.
func (s *screen) holdLeaving(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holding = on
}

// Write writes p to the terminal, beginning an update before it leaves the
// alternate screen once, when holdLeaving asked.
func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := p
	if s.holding {
		if i := bytes.Index(p, leave); i >= 0 {
			out = slices.Concat(p[:i], begin, p[i:])
			s.holding = false
		}
	}
	if _, err := s.f.Write(out); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Read, Close and Fd pass through to the terminal: Bubble Tea uses them for
// its size and settings.
func (s *screen) Read(p []byte) (int, error) { return s.f.Read(p) }
func (s *screen) Close() error               { return s.f.Close() }
func (s *screen) Fd() uintptr                { return s.f.Fd() }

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
