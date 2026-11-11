package tui

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The board's program status protocol (OSC 7501) output as the terminal
// reads it: the probe, and the clear.
const (
	statusProbe = "\x1b]7501;?\x07"
	statusClear = "\x1b]7501;state=clear\x07"
)

// statusReport is the report sent while n agents need you, as the terminal
// reads it: blocked, with the count in its base64 message; idle with none.
func statusReport(n int) string {
	switch n {
	case 0:
		return "\x1b]7501;state=idle:app=attn\x07"
	case 1:
		return "\x1b]7501;state=blocked:app=attn:msg=" + base64.StdEncoding.EncodeToString([]byte("1 agent needs you")) + "\x07"
	}
	return "\x1b]7501;state=blocked:app=attn:msg=" + base64.StdEncoding.EncodeToString([]byte(strconv.Itoa(n)+" agents need you")) + "\x07"
}

// needingYou is the mixed fixture with n agents needing you, as the daemon
// counts them on the whole board.
func needingYou(t *testing.T, n int) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	f.Board.Counts.NeedsYou = n
	return f
}

// The tab says blocked with the count while any agent needs you, and idle
// with none (including a board with no agents), only to a terminal that
// answered the probe, and only once there is a board it can trust: nothing
// before the first, and nothing from losing the daemon until a board fetched
// after it returns, not the old count: not when the stream returns, nor
// after a failed fetch then, nor for a board fetched while it was lost.
func TestTabStatus(t *testing.T) {
	blocked := func(msg string) *tea.ProgramStatus {
		return &tea.ProgramStatus{State: tea.ProgramStateBlocked, App: "attn", Message: msg}
	}
	idle := &tea.ProgramStatus{State: tea.ProgramStateIdle, App: "attn"}
	answered := tea.ProgramStatusSupportMsg{}
	lost := disconnectedMsg{err: "connection refused", at: testNow}
	fetched := func(n int) dataMsg {
		f := needingYou(t, n)
		return dataMsg{board: f.Board, status: f.Status, at: testNow}
	}
	failed := dataMsg{err: errors.New("connection refused"), at: testNow}
	tests := []struct {
		name string
		f    fixture
		msgs []tea.Msg
		want *tea.ProgramStatus
	}{
		{"several need you", needingYou(t, 5), []tea.Msg{answered}, blocked("5 agents need you")},
		{"one needs you", needingYou(t, 1), []tea.Msg{answered}, blocked("1 agent needs you")},
		{"none needs you", needingYou(t, 0), []tea.Msg{answered}, idle},
		{"no agents at all", fixture{}, []tea.Msg{answered}, idle},
		{"a terminal that didn't answer", needingYou(t, 5), nil, nil},
		{"the daemon out of reach", needingYou(t, 5), []tea.Msg{answered, lost}, nil},
		{"the daemon back, before its board", needingYou(t, 5), []tea.Msg{answered, lost, connectedMsg{}}, nil},
		{"the daemon back, its board fetched", needingYou(t, 5), []tea.Msg{answered, lost, connectedMsg{}, fetched(2)}, blocked("2 agents need you")},
		{"the daemon back, its fetch failing", needingYou(t, 5), []tea.Msg{answered, lost, connectedMsg{}, failed}, nil},
		{"a board fetched while it was lost", needingYou(t, 5), []tea.Msg{answered, lost, fetched(2), connectedMsg{}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := boardModel(t, tt.f, 120, 32)
			for _, msg := range tt.msgs {
				m = send(t, m, msg)
			}
			if got := m.View().ProgramStatus; !sameStatus(got, tt.want) {
				t.Errorf("the tab's status: %+v, want %+v", got, tt.want)
			}
		})
	}

	m := newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	if got := send(t, m, answered).View().ProgramStatus; got != nil {
		t.Errorf("before the first board: %+v, want none", got)
	}
}

// sameStatus reports whether a and b are both nil or equal.
func sameStatus(a, b *tea.ProgramStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// The tab shows what needs you whatever is open over the board or in its
// place, the count following each fetch: an agent's view, Archived, the
// command palette and the keys.
func TestTabStatusInEveryView(t *testing.T) {
	for _, tt := range []struct {
		name, key string
		open      func(Model) bool
	}{
		{"an agent's view", "d", func(m Model) bool { return m.open.id != "" }},
		{"Archived", "a", func(m Model) bool { return m.archived.open }},
		{"the command palette", ":", func(m Model) bool { return m.command.open }},
		{"the keys", "?", func(m Model) bool { return m.help.open }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := apiModel(t, needingYou(t, 5), 120, 32)
			m = press(t, send(t, m, tea.ProgramStatusSupportMsg{}), tt.key)
			if !tt.open(m) {
				t.Fatalf("%s didn't open with %s", tt.name, tt.key)
			}
			api.mu.Lock()
			api.f.Board.Counts.NeedsYou = 2
			api.mu.Unlock()
			m = send(t, m, m.fetchCmd()())
			want := &tea.ProgramStatus{State: tea.ProgramStateBlocked, App: "attn", Message: "2 agents need you"}
			if got := m.View().ProgramStatus; !sameStatus(got, want) {
				t.Errorf("with %s open: %+v, want %+v", tt.name, got, want)
			}
		})
	}
}

// The board in a terminal probes it at start. A terminal that answers
// (iTerm2 3.7.5+) gets the tab status: blocked with the count, updated as it
// changes, idle with none, and cleared on quit after alternate scroll is
// restored. One that doesn't (Ghostty, tmux) gets only the probe, which it
// drops.
func TestTerminalTabStatus(t *testing.T) {
	for _, answers := range []bool{true, false} {
		t.Run(map[bool]string{true: "a terminal that answers", false: "one that doesn't"}[answers], func(t *testing.T) {
			b := startIn(t, needingYou(t, 5), 120, 32, &fakeOpener{app: model.TerminalITerm2}, terminalAnswers{status: answers})
			b.waitForViewShowing(t, "the first board", "NEEDS YOU")
			b.waitForWritten(t, "the probe", func(out []byte) bool { return bytes.Contains(out, []byte(statusProbe)) })
			if !answers {
				since := len(b.written())
				b.serveNeedingYou(1)
				b.waitForWritten(t, "the board's title after a change", func(out []byte) bool { return bytes.Contains(out[since:], []byte("1 needs you")) })
				b.quit(t, altScrollReset+titlesBack)
				if out := string(b.written()); strings.Count(out, "\x1b]7501;") != 1 {
					t.Errorf("a terminal that didn't answer was sent more than the probe:\n%q", out)
				}
				return
			}
			b.waitForReport(t, 5)
			b.serveNeedingYou(1)
			b.waitForReport(t, 1)
			b.serveNeedingYou(0)
			b.waitForReport(t, 0)
			b.quit(t, altScrollReset+statusClear+titlesBack)
		})
	}
}

// Enter on an attn-hosted agent leaves the tab status alone while the agent
// fills the terminal: no OSC 7501 is written meanwhile, so the tab keeps the
// count from the handover. Back, after the title is set and the alternate
// screen re-entered, the board sends it again, then whatever changed.
func TestTerminalTabStatusThroughAHandover(t *testing.T) {
	attach := `printf '\033[?1049h\033[2J\033[HFAKE-ATTACH %s' "$0" >&0; read line; printf '\033[?1049l' >&0`
	b := startIn(t, hostedFixture(t), 120, 32, &fakeOpener{app: model.TerminalITerm2, attach: []string{"/bin/sh", "-c", attach}}, terminalAnswers{status: true})
	b.waitForView(t, "the first frame")
	b.waitForReport(t, 5)
	b.typeKeys(t, "j", "⏎  open here")
	since := len(b.written())
	if _, err := b.pty.Write([]byte("\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForScreen(t, "the agent in the board's place", "FAKE-ATTACH a-000000000002")
	if handing := string(b.written()[since:]); strings.Contains(handing, "\x1b]7501;") {
		t.Errorf("the board wrote OSC 7501 as it handed over:\n%q", handing)
	}

	b.api.mu.Lock()
	b.api.f.Board.Counts.NeedsYou = 2
	b.api.mu.Unlock()
	since = len(b.written())
	if _, err := b.pty.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the board back, saying what needs you again", func(out []byte) bool {
		back := string(out[since:])
		title, screen, again := strings.Index(back, titled(5)), strings.Index(back, "\x1b[?1049h"), strings.Index(back, statusReport(5))
		return title >= 0 && screen > title && again > screen
	})
	b.waitForWritten(t, "what changed meanwhile, after", func(out []byte) bool {
		back := string(out[since:])
		again, now := strings.Index(back, statusReport(5)), strings.Index(back, statusReport(2))
		return again >= 0 && now > again
	})
	b.quit(t, altScrollReset+statusClear+titlesBack)
}

// serveNeedingYou has the fake daemon count n agents needing you and tells
// the board, as a board change does.
func (b *inTerminal) serveNeedingYou(n int) {
	b.api.mu.Lock()
	b.api.f.Board.Counts.NeedsYou = n
	b.api.mu.Unlock()
	b.p.Send(noticeMsg{event: client.Event{Type: client.EventChange}})
}

// waitForReport waits until the board has told the terminal n agents need
// you.
func (b *inTerminal) waitForReport(t *testing.T, n int) {
	t.Helper()
	b.waitForWritten(t, "the report of "+strconv.Itoa(n), func(out []byte) bool { return bytes.Contains(out, []byte(statusReport(n))) })
}

// waitForViewShowing waits until the board's last view shows text and the
// screen shows that view.
func (b *inTerminal) waitForViewShowing(t *testing.T, what, text string) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		view := b.view.get()
		if strings.Contains(view, text) && plain(b.screen.Render()) == view {
			return
		}
		select {
		case <-b.drawn:
		case <-timeout.C:
			t.Fatalf("%s: the view doesn't show %q, or the terminal the view:\n%s", what, text, lineDiff(view, plain(b.screen.Render())))
		}
	}
}
