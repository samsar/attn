package tui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// config.yaml's mouse: sets how the board takes the mouse. "on" reports the
// mouse and acts on clicks and the wheel (mouse.go). "wheel", the default,
// reports nothing, leaving the terminal free to select text, and turns on
// alternate scroll mode, so the wheel arrives as ↑ and ↓ keys. "off" asks for
// neither.
//
// The board must restore the mode itself, since Bubble Tea restores only its
// own modes, and it restores the terminal's original setting, queried at
// start: Ghostty enables it by default, so a plain reset on exit would break
// the next program in that terminal.

// modeAltScroll is the terminal's alternate scroll mode (DECSET 1007).
const modeAltScroll = ansi.DECMode(1007)

// altScroll tracks what the board has sent of the alternate scroll mode and
// what the terminal had.
type altScroll struct {
	// had is the terminal's own setting from DECRQM: ModeNotRecognized until it
	// answers, or if it doesn't know the mode.
	had ansi.ModeSetting
	// sent is the setting last sent: ModeNotRecognized until start.
	sent ansi.ModeSetting
}

// startScroll is what Init sends: a query for the terminal's own mode, then
// the set the default (wheel) wants. The terminal answers the query before
// applying the set.
func startScroll() string { return ansi.RequestMode(modeAltScroll) + ansi.SetMode(modeAltScroll) }

// start records Init's set as sent once the board gets its first message.
// Bubble Tea runs Init before any message; if it fails before Init, it
// returns the board unchanged, with nothing sent to restore.
func (s *altScroll) start() {
	if s.sent == ansi.ModeNotRecognized {
		s.sent = ansi.ModeSet
	}
}

// to is the sequence that sets the mode for the wheel, or else restores the
// terminal's own (reset if unknown); "" when nothing needs sending.
func (s *altScroll) to(wheel bool) string {
	var want ansi.ModeSetting
	switch {
	case wheel:
		want = ansi.ModeSet
	case s.sent == ansi.ModeNotRecognized:
		return ""
	case s.had.IsSet():
		want = ansi.ModeSet
	default:
		want = ansi.ModeReset
	}
	if s.sent == want {
		return ""
	}
	s.sent = want
	if want == ansi.ModeSet {
		return ansi.SetMode(modeAltScroll)
	}
	return ansi.ResetMode(modeAltScroll)
}

// takeTheme takes and draws in the theme the daemon serves; none (older
// daemon) or an unknown one draws as auto.
func (m *Model) takeTheme(served model.Theme) {
	if !served.Known() {
		served = model.ThemeAuto
	}
	m.theme = served
	m.pal = paletteFor(served, m.termBg)
}

// takeMouse takes the mouse setting the daemon serves and returns what to
// send the terminal; none (older daemon) or an unknown one means the default.
func (m *Model) takeMouse(served model.Mouse) tea.Cmd {
	if !served.Known() {
		served = model.MouseWheel
	}
	m.mouse = served
	return raw(m.scroll.to(served == model.MouseWheel))
}

// onModeReport takes the terminal's answer to the mode query: the setting to
// restore when the mouse isn't wheel, including a reset sent before it
// answered.
func (m Model) onModeReport(msg tea.ModeReportMsg) (tea.Model, tea.Cmd) {
	if msg.Mode != modeAltScroll {
		return m, nil
	}
	m.scroll.had = msg.Value
	return m, raw(m.scroll.to(m.mouse == model.MouseWheel))
}

// restore puts the mode back as the terminal had it (reset if unknown),
// whatever was last sent: Bubble Tea drops queued output on quit, so the last
// send may never have been written. Empty if the board never started.
func (s altScroll) restore() string {
	switch {
	case s.sent == ansi.ModeNotRecognized:
		return ""
	case s.had.IsSet():
		return ansi.SetMode(modeAltScroll)
	}
	return ansi.ResetMode(modeAltScroll)
}

// resend re-sends the board's last mode after it gets its terminal back from
// a program that saw the restored mode; "" if nothing was ever sent.
func (s altScroll) resend() string {
	if s.sent == ansi.ModeNotRecognized {
		return ""
	}
	if s.sent.IsSet() {
		return ansi.SetMode(modeAltScroll)
	}
	return ansi.ResetMode(modeAltScroll)
}

// raw is a command that writes seq to the terminal; nil for "".
func raw(seq string) tea.Cmd {
	if seq == "" {
		return nil
	}
	return tea.Raw(seq)
}
