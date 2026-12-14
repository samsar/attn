package tui

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// cutOffWords is what the board says on stderr of the host's command under
// way as it ended, or ended by itself since: that alone, without signalling
// it or waiting.
func cutOffWords(t *testing.T, m Model, attn *fakeAttn) []string {
	t.Helper()
	var said []string
	start := time.Now()
	if err := m.runs.cutOff(func(words string) { said = append(said, words) }); err != nil {
		t.Errorf("cut off: %v", err)
	}
	if child := attn.last(); len(child.signals) != 0 || time.Since(start) != 0 {
		t.Errorf("a command that had ended got %q, in %s", child.signals, time.Since(start))
	}
	return said
}

// quitWhile is m once ctrl+c is pressed on it and what then comes of cmd,
// its host's command having ended with err, is taken in; the command ends
// before the ctrl+c or, where late, the hosts are being read by then. The
// board must open nothing and say nothing itself.
func quitWhile(t *testing.T, m Model, cmd tea.Cmd, attn *fakeAttn, err error, late bool) Model {
	t.Helper()
	attn.last().ended <- err
	synctest.Wait()
	quit := func() { m, _ = pressCmd(t, m, "ctrl+c") }
	if !late {
		quit()
	}
	for cmd != nil {
		msg := cmd()
		switch msg.(type) {
		case addHeldMsg, actHeldMsg:
			if late {
				quit()
			}
		}
		next, then := m.Update(msg)
		m, cmd = next.(Model), then
	}
	if here := openerOf(m); len(here.signIns) != 0 || m.opening != nil || len(m.toasts) != 0 {
		t.Errorf("quitting: opened %q, opening %+v, toasts %q", here.opened, m.opening, toastTexts(m))
	}
	return m
}

// An add that ends while the board quits hands the terminal to no sign-in,
// though its host's Claude isn't signed in, and how it went is said on stderr
// as the board ends, not lost with a toast no one reads.
func TestAddEndsWhileQuitting(t *testing.T) {
	for _, c := range []struct {
		name, said, err, want string
		exit                  error
	}{
		{"well", "", "", "sb3 was added", nil},
		{"failed", "sb3: " + addSteps[0], "attn: sb3: exe didn't make sb3-3fa9c2: no credit", "couldn't add sb3: exe didn't make sb3-3fa9c2: no credit", errExit1},
		{"failed without a word", "", "", "couldn't add sb3: attn host new ended: exit status 1", errExit1},
		{"held, but not connected", "sb3: added to config.yaml; restarted the daemon; sb3 isn't connected after 1m0s: no route to host", "attn: sb3 isn't connected",
			"sb3 was added, but isn't connected yet: no route to host", errExit1},
		{"held, the daemon not restarted", "sb3: " + addSteps[6], "attn: the daemon didn't start", "sb3 was added, but isn't connected yet: the daemon didn't start", errExit1},
	} {
		for _, late := range []bool{false, true} {
			name := c.name + ", before the quit"
			if late {
				name = c.name + ", its hosts read since"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					out := false
					m, api, attn := addModel(t, 160, 40)
					m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
					if c.exit == nil {
						addedWith(t, api, attn, &model.HostTmux{Version: "3.5a", Starts: true}, &out, foundSignedOut)
					}
					if c.said != "" {
						attn.last().say(t, c.said)
					}
					if c.err != "" {
						attn.last().sayErr(t, c.err)
					}
					m = quitWhile(t, m, cmd, attn, c.exit, late)
					if said := cutOffWords(t, m, attn); !slices.Equal(said, []string{c.want}) {
						t.Errorf("said %q, want %q", said, c.want)
					}
				})
			})
		}
	}
}

// A pause, a resume or a destroy that ends while the board quits is told of
// on stderr as the board ends too.
func TestHostActEndsWhileQuitting(t *testing.T) {
	for _, c := range []struct {
		name, host, key string
		said, err, want string
		exit            error
	}{
		{"paused", "sb7", "p", "paused; attn host start sb7 goes on with it", "", "sb7 was paused", nil},
		{"not paused", "sb7", "p", "", "attn: sb7: exe didn't pause its machine: no", "couldn't pause sb7: exe didn't pause its machine: no", errExit1},
		{"resumed", "sb1", "u", "starting; attn connects once it runs", "", "sb1 was resumed", nil},
		{"destroyed", "sb7", "X", "out of config.yaml; restarted the daemon; exe's machine sb7-3fa9c2 destroyed", "", "sb7 was destroyed", nil},
	} {
		for _, late := range []bool{false, true} {
			name := c.name + ", before the quit"
			if late {
				name = c.name + ", its hosts read since"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m, _, attn := actModel(t, 120, 32)
					m = onHost(t, m, c.host)
					key := c.key
					if key == "X" {
						m, key = press(t, m, "X"), "y"
					}
					m, cmd := acts(t, m, key, c.host)
					if c.said != "" {
						attn.last().say(t, c.host+": "+c.said)
					}
					if c.err != "" {
						attn.last().sayErr(t, c.err)
					}
					m = quitWhile(t, m, cmd, attn, c.exit, late)
					if said := cutOffWords(t, m, attn); !slices.Equal(said, []string{c.want}) {
						t.Errorf("said %q, want %q", said, c.want)
					}
				})
			})
		}
	}
}

// Whatever would open something or take the terminal on a board still
// running does neither once it quits: not a key or a click after the ctrl+c,
// nor what a key before it brings back since.
func TestQuittingOpensNothing(t *testing.T) {
	race := func(m Model) model.Agent { a, _ := m.selected(); return a }
	for _, c := range []struct {
		name string
		msg  func(t *testing.T, m Model) tea.Msg
		// does reports whether a board that took msg in, which brought cmd, goes
		// on to open something.
		does func(next Model, cmd tea.Cmd) bool
	}{
		{"Enter", func(*testing.T, Model) tea.Msg { return key("enter") }, func(next Model, _ tea.Cmd) bool { return next.opening != nil }},
		{"a click on the card selected", func(t *testing.T, m Model) tea.Msg {
			x, y := cellOf(t, m, "token refresh")
			return tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}
		}, func(next Model, _ tea.Cmd) bool { return next.open.id != "" }},
		{"an agent no tab shows", func(_ *testing.T, m Model) tea.Msg { return wentMsg{agent: race(m), err: terminal.ErrNotShown} },
			func(next Model, _ tea.Cmd) bool { return len(openerOf(next).handovers) == 1 }},
		{"an agent started", func(_ *testing.T, m Model) tea.Msg {
			a := race(m)
			return startedMsg{dir: a.Cwd, host: model.HostLocal, res: model.RunResult{Agent: &a}}
		}, func(next Model, _ tea.Cmd) bool { return len(openerOf(next).handovers) == 1 }},
		{"an agent back from a zoom", func(_ *testing.T, m Model) tea.Msg { return backMsg{agent: race(m), zoomed: true} },
			func(next Model, _ tea.Cmd) bool { return next.opening != nil }},
		{"an agent moved, for its tab", func(_ *testing.T, m Model) tea.Msg {
			return moveFollowedMsg{follow: moveFollow{agent: race(m), id: "o-1"}, op: model.Operation{State: model.OperationStarted}}
		}, func(_ Model, cmd tea.Cmd) bool { return cmd != nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, _ := hostedModel(t, model.TerminalITerm2, 120, 32)
			m = withMouse(m, model.MouseOn)
			msg := c.msg(t, m)
			next, cmd := m.Update(msg)
			if !c.does(next.(Model), cmd) {
				t.Fatalf("not quitting: %T does nothing", msg)
			}
			m, _, _ = hostedModel(t, model.TerminalITerm2, 120, 32)
			m = withMouse(m, model.MouseOn)
			m = press(t, m, "ctrl+c")
			if !m.quits.Load() {
				t.Error("a handover can't tell that the board quits")
			}
			next, cmd = m.Update(msg)
			if got := next.(Model); c.does(got, cmd) || cmd != nil || len(openerOf(got).asked()) != 0 {
				t.Errorf("quitting: %T opens %+v, asking for %q, command %v", msg, got.opening, openerOf(got).asked(), cmd != nil)
			}
		})
	}
}

// A board that is quitting still hears how its terminal was, which it puts
// back as it ends.
func TestQuittingHearsTheTerminal(t *testing.T) {
	m := boardModel(t, loadFixture(t, "mixed"), 120, 32)
	if got := m.putBack(); !strings.Contains(got, ansi.ResetMode(modeAltScroll)) {
		t.Fatalf("a terminal that said nothing: put back %q", got)
	}
	m = send(t, press(t, m, "ctrl+c"), tea.ModeReportMsg{Mode: modeAltScroll, Value: ansi.ModeSet})
	if got := m.putBack(); !strings.Contains(got, ansi.SetMode(modeAltScroll)) {
		t.Errorf("one that had the mode on: put back %q", got)
	}
}
