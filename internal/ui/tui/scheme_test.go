package tui

import (
	"bytes"
	"image/color"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The terminal's light/dark notices (mode 2031), on and off.
const (
	noticesOn  = "\x1b[?2031h"
	noticesOff = "\x1b[?2031l"
)

// askSet is the background query moment cmd schedules, if any, askAfter away.
func askSet(t *testing.T, cmd tea.Cmd) (askMsg, bool) {
	t.Helper()
	for _, msg := range msgsOf(cmd) {
		timed, ok := msg.(timedMsg)
		if !ok {
			continue
		}
		if ask, ok := timed.msg.(askMsg); ok {
			if timed.d != askAfter {
				t.Errorf("the ask set %v away, want %v", timed.d, askAfter)
			}
			return ask, true
		}
	}
	return askMsg{}, false
}

// asks reports whether cmd queries the terminal's background.
func asks(cmd tea.Cmd) bool {
	for _, msg := range msgsOf(cmd) {
		if msg == tea.RequestBackgroundColor() {
			return true
		}
	}
	return false
}

// atAsk is m once the query moment cmd scheduled arrives, and whether it
// queried then; it fails if cmd scheduled none.
func atAsk(t *testing.T, m Model, cmd tea.Cmd) (Model, bool) {
	t.Helper()
	ask, ok := askSet(t, cmd)
	if !ok {
		t.Fatal("no moment to ask set")
	}
	next, cmd := m.Update(ask)
	return next.(Model), asks(cmd)
}

// A scheme notice on auto queries the background once, a moment later,
// drawing as before meanwhile (as the notice says only when there was no
// background yet); then it draws on the answer, which can be the old
// background despite the notice, as with Ghostty's notice on every config
// reload, which reports macOS's appearance.
func TestANoticeAsksAgain(t *testing.T) {
	darkBg, lightBg := hex("#282a36"), hex("#fafafa")
	tests := []struct {
		name   string
		had    color.Color
		notice tea.Msg
		// drawn is the palette auto uses until the terminal answers.
		drawn  palette
		answer color.Color
	}{
		{"dark, then light", darkBg, uv.LightColorSchemeEvent{}, autoPalette(darkBg), lightBg},
		{"light, then dark", lightBg, uv.DarkColorSchemeEvent{}, autoPalette(lightBg), darkBg},
		{"dark, and dark again", darkBg, uv.DarkColorSchemeEvent{}, autoPalette(darkBg), hex("#1e1e2e")},
		{"light, and light again", lightBg, uv.LightColorSchemeEvent{}, autoPalette(lightBg), hex("#ffffff")},
		{"dark, a notice of light, dark still", darkBg, uv.LightColorSchemeEvent{}, autoPalette(darkBg), darkBg},
		{"no answer yet, then light", nil, uv.LightColorSchemeEvent{}, lightPalette(), lightBg},
		{"no answer yet, then dark", nil, uv.DarkColorSchemeEvent{}, darkPalette(), darkBg},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
			if tt.had != nil {
				m = send(t, m, tea.BackgroundColorMsg{Color: tt.had})
			}
			next, cmd := m.Update(tt.notice)
			m = next.(Model)
			if asks(cmd) {
				t.Error("the notice asked at once, rather than a moment later")
			}
			if m.pal != tt.drawn {
				t.Errorf("until it answers, auto draws with raised %v, want %v", m.pal.raised, tt.drawn.raised)
			}
			m, asked := atAsk(t, m, cmd)
			if !asked {
				t.Fatal("the moment came, and the board didn't ask")
			}
			if _, again := m.Update(askMsg{drawn: m.termBg.drawn}); asks(again) {
				t.Error("the board asked twice for one notice")
			}
			m = send(t, m, tea.BackgroundColorMsg{Color: tt.answer})
			if m.pal != autoPalette(tt.answer) {
				t.Errorf("answered %v, auto draws with raised %v", tt.answer, m.pal.raised)
			}
		})
	}
}

// unansweredSet is the moment, askWait away, the board gives up on cmd's
// query; it fails if cmd schedules none.
func unansweredSet(t *testing.T, cmd tea.Cmd) unansweredMsg {
	t.Helper()
	for _, msg := range msgsOf(cmd) {
		if timed, ok := msg.(timedMsg); ok {
			if u, ok := timed.msg.(unansweredMsg); ok {
				if timed.d != askWait {
					t.Errorf("the ask given up %v away, want %v", timed.d, askWait)
				}
				return u
			}
		}
	}
	t.Fatal("the ask set no moment to give up on it")
	return unansweredMsg{}
}

// A notice whose query goes unanswered for askWait, or answered with an
// unreadable background: auto follows the notice when the known background
// is of the other scheme, and keeps it when it matches. The give-up moment
// of a query since answered or superseded changes nothing.
func TestANoticeUnanswered(t *testing.T) {
	darkBg := hex("#282a36")
	asked := func(t *testing.T, notice tea.Msg) (Model, unansweredMsg) {
		t.Helper()
		m := send(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), tea.BackgroundColorMsg{Color: darkBg})
		next, cmd := m.Update(notice)
		ask, ok := askSet(t, cmd)
		if !ok {
			t.Fatal("the notice set no moment to ask")
		}
		next, cmd = next.(Model).Update(ask)
		if !asks(cmd) {
			t.Fatal("the moment came, and the board didn't ask")
		}
		return next.(Model), unansweredSet(t, cmd)
	}

	m, gaveUp := asked(t, uv.LightColorSchemeEvent{})
	if m = send(t, m, gaveUp); m.pal != lightPalette() || m.termBg.color != nil {
		t.Errorf("unanswered, a notice of light on dark: auto draws with raised %v, the terminal's background %v", m.pal.raised, m.termBg.color)
	}
	m, _ = asked(t, uv.LightColorSchemeEvent{})
	if m = send(t, m, tea.BackgroundColorMsg{Color: ansi.XParseColor("rgb:zz")}); m.pal != lightPalette() {
		t.Errorf("answered with what it couldn't read, auto draws with raised %v", m.pal.raised)
	}
	m, gaveUp = asked(t, uv.DarkColorSchemeEvent{})
	if m = send(t, m, gaveUp); m.pal != autoPalette(darkBg) {
		t.Errorf("unanswered, a notice of dark on dark: auto draws with raised %v", m.pal.raised)
	}

	m, gaveUp = asked(t, uv.LightColorSchemeEvent{})
	if m = send(t, send(t, m, tea.BackgroundColorMsg{Color: darkBg}), gaveUp); m.pal != autoPalette(darkBg) {
		t.Errorf("answered dark, then the moment: auto draws with raised %v", m.pal.raised)
	}
	m, gaveUp = asked(t, uv.LightColorSchemeEvent{})
	next, cmd := m.Update(uv.LightColorSchemeEvent{})
	m, _ = atAsk(t, next.(Model), cmd)
	if m = send(t, m, gaveUp); m.pal != autoPalette(darkBg) {
		t.Errorf("asked again, then the first ask's moment: auto draws with raised %v", m.pal.raised)
	}
}

// toAuto presses ↓ in the palette at least once until the Auto theme row is
// selected, returning m and the last press's command.
func toAuto(t *testing.T, m Model) (Model, tea.Cmd) {
	t.Helper()
	for range 20 {
		var cmd tea.Cmd
		m, cmd = pressCmd(t, m, "down")
		if strings.HasPrefix(paletteRows(m)[m.command.row], "theme Auto") {
			return m, cmd
		}
	}
	t.Fatalf("theme Auto never selected: %q", paletteRows(m))
	return m, nil
}

// While the board draws dark or light (in use, previewed or saving), a notice
// queries nothing, since the terminal would report the board's canvas: the
// board queries once auto is drawn again, a moment later, and not if dark or
// light is drawn again first. Auto drawn again with nothing owed queries
// nothing.
func TestANoticeOnACanvasWaitsForAuto(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	m = send(t, m, tea.BackgroundColorMsg{Color: hex("#fafafa")})
	api.theme = model.ThemeDark
	m = run(t, m, m.fetchCmd())

	m, cmd := toAuto(t, typePalette(t, press(t, m, ":"), "th"))
	if _, ok := askSet(t, cmd); ok {
		t.Error("auto previewed with nothing owed set a moment to ask")
	}
	m = press(t, m, "esc")

	next, cmd := m.Update(uv.DarkColorSchemeEvent{})
	m = next.(Model)
	if _, ok := askSet(t, cmd); ok || asks(cmd) {
		t.Fatal("a notice while dark is drawn asked")
	}
	if m.pal != paletteFor(model.ThemeDark, background{}) || !sameColor(m.termBg.color, hex("#fafafa")) {
		t.Errorf("dark drawn with raised %v, the terminal's background %v", m.pal.raised, m.termBg.color)
	}

	// Previewing auto schedules a moment, voided by previewing dark before it;
	// previewing auto again schedules another, which the first's arrival doesn't
	// satisfy.
	m, cmd = toAuto(t, typePalette(t, press(t, m, ":"), "th"))
	first, ok := askSet(t, cmd)
	if !ok {
		t.Fatal("auto previewed after the notice set no moment to ask")
	}
	if v := m.View(); v.BackgroundColor != nil {
		t.Errorf("auto previewed on %v", v.BackgroundColor)
	}
	m, cmd = pressCmd(t, m, "down")
	if _, ok := askSet(t, cmd); ok || !strings.HasPrefix(paletteRows(m)[m.command.row], "theme Dark") {
		t.Errorf("on %q, a moment to ask set", paletteRows(m)[m.command.row])
	}
	if _, cmd := m.Update(first); asks(cmd) {
		t.Error("asked with dark previewed")
	}
	m, cmd = pressCmd(t, m, "up")
	second, ok := askSet(t, cmd)
	if !ok {
		t.Fatal("auto previewed again set no moment to ask")
	}
	if _, cmd := m.Update(first); asks(cmd) {
		t.Error("the first moment asked for the second")
	}
	next, cmd = m.Update(second)
	if !asks(cmd) {
		t.Fatal("auto previewed throughout, the board didn't ask")
	}
	m = send(t, next.(Model), tea.BackgroundColorMsg{Color: hex("#1e1e2e")})
	if !sameColor(m.termBg.color, hex("#1e1e2e")) {
		t.Errorf("the terminal's background %v", m.termBg.color)
	}

	// A notice while dark is in use, then auto saved by hand.
	m = press(t, m, "esc")
	next, cmd = m.Update(uv.LightColorSchemeEvent{})
	m = next.(Model)
	if _, ok := askSet(t, cmd); ok {
		t.Fatal("a notice while dark is drawn set a moment to ask")
	}
	api.theme = model.ThemeAuto
	next, cmd = m.Update(m.fetchCmd()())
	if _, asked := atAsk(t, next.(Model), cmd); !asked {
		t.Error("auto served after the notice, the board didn't ask")
	}
}

// An answer equal to one of the board's canvases, or one the board couldn't
// read, isn't taken as the terminal's background: auto draws as before.
func TestAnAnswerOfTheBoardsOwnCanvas(t *testing.T) {
	bg := hex("#282a36")
	m := send(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), tea.BackgroundColorMsg{Color: bg})
	for _, c := range []color.Color{ansi.XParseColor("rgb:0d0d/1010/1414"), ansi.XParseColor("rgb:f7f7/f8f8/fafa"), darkCanvas, lightCanvas, ansi.XParseColor("rgb:zz")} {
		if m = send(t, m, tea.BackgroundColorMsg{Color: c}); !sameColor(m.termBg.color, bg) || m.pal != autoPalette(bg) {
			t.Errorf("answered %v, the terminal's background %v", c, m.termBg.color)
		}
	}
}

// quits reports whether cmd ends the board.
func quits(cmd tea.Cmd) bool {
	for _, msg := range msgsOf(cmd) {
		if _, ok := msg.(tea.QuitMsg); ok {
			return true
		}
	}
	return false
}

// attributes is Rex's answer to the board's DA1 query.
var attributes = uv.PrimaryDeviceAttributesEvent{62, 22}

// beginsToQuit reports whether next and cmd, from a key, are the board
// starting to quit: cmd asks for DA1 (quit), and the board then quits on the
// answer.
func beginsToQuit(next tea.Model, cmd tea.Cmd) bool {
	m, ok := next.(Model)
	if !ok || !m.termBg.quitting {
		return false
	}
	asked := false
	for _, msg := range msgsOf(cmd) {
		if raw, ok := msg.(tea.RawMsg); ok {
			s, _ := raw.Msg.(string)
			asked = asked || strings.HasSuffix(s, ansi.RequestPrimaryDeviceAttributes)
		}
	}
	_, answered := m.Update(attributes)
	return asked && quits(answered)
}

// A quit turns the notices off, asks for DA1, and waits for that answer and
// for any outstanding background answer, either of which (like a notice)
// would land in the shell as text after the board exits. It quits once it
// has both, or askWait after the quit, ignoring keys meanwhile.
func TestAQuitWaitsForTheTerminal(t *testing.T) {
	answer := tea.BackgroundColorMsg{Color: hex("#282a36")}
	asked := func(t *testing.T) Model {
		t.Helper()
		m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
		next, cmd := m.Update(uv.DarkColorSchemeEvent{})
		m, ok := atAsk(t, next.(Model), cmd)
		if !ok {
			t.Fatal("no ask")
		}
		return m
	}
	for _, key := range []string{"q", "ctrl+c"} {
		m, cmd := pressCmd(t, boardModel(t, loadFixture(t, "mixed"), 120, 32), key)
		if quits(cmd) {
			t.Fatalf("%s quit at once", key)
		}
		msgs := msgsOf(cmd)
		if len(msgs) != 2 || msgs[0] != (tea.RawMsg{Msg: noticesOff + ansi.RequestPrimaryDeviceAttributes}) || msgs[1] != (timedMsg{askWait, quitMsg{}}) {
			t.Errorf("%s brought %+v, want the notices off and the attributes asked for, then a quit askWait away", key, msgs)
		}
		if got := m.putBack(); strings.Contains(got, noticesOff) {
			t.Errorf("%s, then ended: put back %q, the notices off again", key, got)
		}
		col, row := m.col, m.rows[m.col]
		if m, cmd = pressCmd(t, m, "j"); cmd != nil || m.col != col || m.rows[col] != row {
			t.Errorf("j while waiting to quit: column %d, row %d", m.col, m.rows[m.col])
		}
		if _, cmd := m.Update(attributes); !quits(cmd) {
			t.Errorf("%s, then the attributes: no quit", key)
		}
		if _, cmd := m.Update(quitMsg{}); !quits(cmd) {
			t.Errorf("%s, then no answer: no quit", key)
		}
	}

	m := press(t, asked(t), "q")
	next, cmd := m.Update(attributes)
	if quits(cmd) {
		t.Error("q, then the attributes, with an ask out: quit")
	}
	if _, cmd = next.(Model).Update(answer); !quits(cmd) {
		t.Error("q, then the attributes, then the answer: no quit")
	}
	next, cmd = press(t, asked(t), "q").Update(answer)
	if quits(cmd) {
		t.Error("q, then the answer, without the attributes: quit")
	}
	if _, cmd = next.(Model).Update(attributes); !quits(cmd) {
		t.Error("q, then the answer, then the attributes: no quit")
	}
	if _, cmd := boardModel(t, loadFixture(t, "mixed"), 120, 32).Update(attributes); cmd != nil {
		t.Error("the attributes, not quitting, brought a command")
	}
}

// Back from an agent shown in its place, the board queries the background a
// moment later, since the scheme may have changed while notices were off;
// with light in use, it queries once auto is drawn again.
func TestBackAsksAgain(t *testing.T) {
	m, api, _ := hostedModel(t, model.TerminalITerm2, 120, 32)
	race := m.board.Columns[0].Rows[1]
	m, _ = entered(t, m)
	next, cmd := m.Update(backMsg{agent: race})
	if _, asked := atAsk(t, next.(Model), cmd); !asked {
		t.Error("back on auto, the board didn't ask")
	}

	api.theme = model.ThemeLight
	m = run(t, next.(Model), next.(Model).fetchCmd())
	m, _ = entered(t, m)
	next, cmd = m.Update(backMsg{agent: race})
	if _, ok := askSet(t, cmd); ok {
		t.Error("back on light, the board set a moment to ask")
	}
	api.theme = model.ThemeAuto
	m = next.(Model)
	next, cmd = m.Update(m.fetchCmd()())
	if _, asked := atAsk(t, next.(Model), cmd); !asked {
		t.Error("auto served once back on light, the board didn't ask")
	}
}

// The board in a terminal enables scheme notices at start; a notice then
// makes it query the background again; and the notices are off after it
// quits.
func TestTerminalTakesNotices(t *testing.T) {
	b := startInTerminal(t, loadFixture(t, "mixed"), 120, 32)
	b.waitForView(t, "the first frame")
	ask := []byte(ansi.RequestBackgroundColor)
	b.waitForWritten(t, "the notices on, and the first ask", func(out []byte) bool {
		return bytes.Contains(out, []byte(noticesOn)) && bytes.Contains(out, ask)
	})
	since := len(b.written())
	if _, err := b.pty.Write([]byte("\x1b[?997;2n")); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the ask after the notice", func(out []byte) bool { return bytes.Contains(out[since:], ask) })
	b.quit(t, noticesOff+altScrollReset+titlesBack)
}
