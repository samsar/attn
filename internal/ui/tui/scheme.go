package tui

import (
	"image/color"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

// Auto draws on the terminal's own background, queried at start (OSC 11) and
// again whenever the terminal signals its scheme may have changed via
// light/dark notices (mode 2031, CSI ? 997 ; 1|2 n), which the board enables
// at start; terminals without them ignore the request. A notice only
// triggers a new query. Only if the terminal doesn't answer within askWait
// does auto fall back to dark's or light's own surfaces, as the notice said.
// Ghostty sends a notice on every config reload, reporting macOS's appearance
// rather than its background, so drawing on the notice alone would flash.
//
// While the board draws dark or light, the terminal's background is the
// board's canvas, so it asks only once auto is drawn again, and askAfter
// later: Bubble Tea writes queued output, queries included, ahead of each
// frame, so an immediate query would precede the frame that restores the
// terminal's background (OSC 111). An answer equal to a board canvas is
// never taken as the terminal's.
//
// The board turns the notices off when it hands its terminal to another
// program (attn attach) and back on, with a fresh query, when it returns;
// and on quit. Quitting turns them off while still reading input, then asks
// for DA1, which every terminal answers in order, and quits on that answer
// and any outstanding query, waiting askWait at most: anything arriving later
// would land in the shell as text (iTerm2 sends a notice when Bubble Tea
// restores the background after it stops reading). A board ended by a signal
// turns them off in run.go. The board doesn't use DSR 996 at start: Rex
// sometimes doesn't answer OSC 11 and then reports dark regardless of scheme.

// askAfter is how long auto is drawn before the board queries the
// background: past the frame that restores the terminal's own (Bubble Tea
// draws at 60 fps). askWait is how long it waits for an answer, to a query or
// on quit; terminals answer at once or never (Rex, sometimes).
const (
	askAfter = 50 * time.Millisecond
	askWait  = 250 * time.Millisecond
)

type background struct {
	// color is the terminal's last reported background: nil until it answers,
	// and after an unanswered query following a notice of the other scheme.
	color color.Color
	// light: the last notice said light, which auto uses while color is nil;
	// heard: a notice came since the terminal last answered.
	light, heard bool
	// owed: a notice came, or the terminal came back, since the last query;
	// the board queries once auto is drawn (askMsg).
	owed bool
	// drawn counts switches to auto from dark or light, so a query goes out only
	// after auto has been drawn throughout askAfter.
	drawn int
	// on: the board has turned the notices on, which it does on its first
	// message after Init.
	on bool
	// asks counts the queries; waiting: the last is unanswered.
	asks    int
	waiting bool
	// quitting: the board quits once the terminal has answered DA1 (attributed)
	// and any outstanding query.
	quitting, attributed bool
}

// askMsg is the moment to query, tagged with drawn at the time; it is stale
// if dark or light was drawn since. unansweredMsg fires askWait after query
// ask, and is superseded by later queries. quitMsg ends a quit's wait.
type (
	askMsg        struct{ drawn int }
	unansweredMsg struct{ ask int }
	quitMsg       struct{}
)

// auto is the palette auto draws in: derived from the terminal's background
// once known, else dark's or light's own as the last notice said, dark by
// default.
func (b background) auto() palette {
	switch {
	case b.color != nil:
		return autoPalette(b.color)
	case b.light:
		return lightPalette()
	}
	return darkPalette()
}

// off is the sequence that turns the notices off; empty if they were never
// on, or already turned off as the quit began.
func (b background) off() string {
	if !b.on || b.quitting {
		return ""
	}
	return ansi.ResetModeLightDark
}

// Update handles msg (update, with the ask for a star around it), stops a
// transcript's search no longer wanted (dropFinding), starts the pause for an
// agent that left the narrow board's selection (startPause), then, if
// the board switched from dark or light to auto and owes a query, schedules
// it.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.termBg.quitting && !takenQuitting(msg) {
		return m, nil
	}
	canvas := m.onCanvas()
	next, cmd := m.updateRenewal(msg)
	n, ok := next.(Model)
	if !ok {
		return next, cmd
	}
	if pause := n.startPause(); pause != nil {
		cmd = tea.Batch(cmd, pause)
	}
	if n.dropFinding(); !canvas || n.onCanvas() {
		return n, cmd
	}
	n.termBg.drawn++
	return n, tea.Batch(cmd, n.askSoon())
}

// onCanvas reports whether the board draws in dark or light (in use,
// previewed or saving), so the terminal's background is the board's canvas.
func (m Model) onCanvas() bool {
	t, ok := m.drawnTheme()
	if !ok {
		t = m.theme
	}
	return paletteFor(t, background{}).canvas != nil
}

// askSoon schedules a query askAfter from now if the board owes one and draws
// auto; nothing while dark or light is drawn (Update asks once auto is back).
func (m Model) askSoon() tea.Cmd {
	if !m.termBg.owed || m.onCanvas() {
		return nil
	}
	return m.later(askAfter, askMsg{drawn: m.termBg.drawn})
}

// onAsk queries the terminal's background if the board still owes the query
// and auto has been drawn throughout since it was scheduled.
func (m Model) onAsk(msg askMsg) (tea.Model, tea.Cmd) {
	if !m.termBg.owed || msg.drawn != m.termBg.drawn || m.onCanvas() {
		return m, nil
	}
	m.termBg.owed, m.termBg.waiting = false, true
	m.termBg.asks++
	return m, tea.Batch(tea.RequestBackgroundColor, m.later(askWait, unansweredMsg{ask: m.termBg.asks}))
}

// onUnanswered: askWait after a query with no answer to it or a later one,
// auto falls back to what the last notice said (unheard).
func (m Model) onUnanswered(msg unansweredMsg) (tea.Model, tea.Cmd) {
	if !m.termBg.waiting || msg.ask != m.termBg.asks {
		return m, nil
	}
	m.termBg.waiting = false
	return m.unheard(), nil
}

// unheard drops the known background when it contradicts the scheme the last
// notice reported.
func (m Model) unheard() Model {
	if m.termBg.heard && m.termBg.color != nil && isLight(m.termBg.color) != m.termBg.light {
		m.termBg.color = nil
	}
	m.termBg.heard = false
	m.pal = paletteFor(m.theme, m.termBg)
	return m
}

// quit ends the board once the terminal has sent all it will: it turns the
// notices off, asks for DA1, and quits on that answer and any outstanding
// query, or after askWait. Meanwhile it takes little else
// (takenQuitting), and lends its terminal to nothing (unlessQuitting).
func (m Model) quit() (tea.Model, tea.Cmd) {
	off := m.termBg.off()
	m.termBg.quitting = true
	m.quits.Store(true)
	return m, tea.Batch(tea.Raw(off+ansi.RequestPrimaryDeviceAttributes), m.later(askWait, quitMsg{}))
}

// takenQuitting reports whether a board that is quitting still takes msg:
// what its terminal says, and the quit's own. A key, a click or what a
// command brought back could open something, start an agent or take the
// terminal; and a host's add, pause, resume or destroy that ended then is
// left for hostRunner.cutOff to tell of, as no one would read its toast.
func takenQuitting(msg tea.Msg) bool {
	switch msg.(type) {
	case uv.PrimaryDeviceAttributesEvent, tea.BackgroundColorMsg, unansweredMsg, quitMsg, uv.DarkColorSchemeEvent, uv.LightColorSchemeEvent,
		tea.WindowSizeMsg, tea.ModeReportMsg, tea.EnvMsg, tea.ColorProfileMsg, tea.ProgramStatusSupportMsg, redrawnMsg:
		return true
	}
	return false
}

// onAttributes takes the DA1 answer a quit waits for; the board asks for it
// only then.
func (m Model) onAttributes() (tea.Model, tea.Cmd) {
	if !m.termBg.quitting {
		return m, nil
	}
	m.termBg.attributed = true
	return m, m.quitWhenAnswered()
}

// quitWhenAnswered quits if the board is quitting and the terminal has
// answered everything asked.
func (m Model) quitWhenAnswered() tea.Cmd {
	if !m.termBg.quitting || !m.termBg.attributed || m.termBg.waiting {
		return nil
	}
	return tea.Quit
}

// onScheme takes a light/dark notice: the board queries again once auto is
// drawn, using the notice only until it has an answer.
func (m Model) onScheme(light bool) (tea.Model, tea.Cmd) {
	m.termBg.light, m.termBg.heard, m.termBg.owed = light, true, true
	m.pal = paletteFor(m.theme, m.termBg)
	return m, m.askSoon()
}

// onBackground takes the terminal's background answer. It ignores nil (an
// unreadable answer) and the board's own canvases, which a query sent ahead of
// the restoring frame would get; auto then follows the notice (unheard). A
// quit waiting on it proceeds.
func (m Model) onBackground(c color.Color) (tea.Model, tea.Cmd) {
	m.termBg.waiting = false
	if c == nil || ownCanvas(c) {
		m = m.unheard()
	} else {
		m.termBg.color, m.termBg.heard = c, false
		m.pal = paletteFor(m.theme, m.termBg)
	}
	return m, m.quitWhenAnswered()
}
