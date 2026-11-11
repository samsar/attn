package tui

import (
	"errors"
	"strconv"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/model"
)

// titlesBack is how the board's terminal output ends after it titled it: the
// title cleared, then the earlier titles popped.
const titlesBack = "\x1b]0;\x07" + popTitle

// titled is the title sequence while n agents need you, as the terminal reads
// it: icon and window titles (OSC 0).
func titled(n int) string {
	switch n {
	case 0:
		return "\x1b]0;attn\x07"
	case 1:
		return "\x1b]0;attn · 1 needs you\x07"
	}
	return "\x1b]0;attn · " + strconv.Itoa(n) + " need you\x07"
}

// The board titles its terminal with what needs you in words, from the whole
// board's count as the tab status has it: several, one, none, no agents;
// plain attn while the count can't be trusted (daemon unreachable, back
// before its board, back with a failing fetch, a board fetched while it was
// lost); the count again once a board is fetched after it's back. An unread
// chief's desk waiting on you comes after the agents' count, never in it, or
// alone says what it waits for; none of it while the board can't trust what
// it shows.
func TestTitle(t *testing.T) {
	lost := disconnectedMsg{err: "connection refused", at: testNow}
	fetched := func(n int) dataMsg {
		f := needingYou(t, n)
		return dataMsg{board: f.Board, status: f.Status, at: testNow}
	}
	desk := deskAgent(false)
	waiting := chiefOf(&desk, true)
	chief := func(n int) dataMsg {
		msg := fetched(n)
		msg.chief = &waiting
		return msg
	}
	failed := dataMsg{err: errors.New("connection refused"), at: testNow}
	tests := []struct {
		name string
		f    fixture
		msgs []tea.Msg
		want string
	}{
		{"several need you", needingYou(t, 5), nil, "attn · 5 need you"},
		{"one needs you", needingYou(t, 1), nil, "attn · 1 needs you"},
		{"none needs you", needingYou(t, 0), nil, "attn"},
		{"no agents at all", fixture{}, nil, "attn"},
		{"the daemon out of reach", needingYou(t, 5), []tea.Msg{lost}, "attn"},
		{"the daemon back, before its board", needingYou(t, 5), []tea.Msg{lost, connectedMsg{}}, "attn"},
		{"the daemon back, its board fetched", needingYou(t, 5), []tea.Msg{lost, connectedMsg{}, fetched(2)}, "attn · 2 need you"},
		{"the daemon back, its fetch failing", needingYou(t, 5), []tea.Msg{lost, connectedMsg{}, failed}, "attn"},
		{"a board fetched while it was lost", needingYou(t, 5), []tea.Msg{lost, fetched(2), connectedMsg{}}, "attn"},
		{"several and the chief", needingYou(t, 5), []tea.Msg{chief(3)}, "attn · 3 need you · chief"},
		{"one and the chief", needingYou(t, 5), []tea.Msg{chief(1)}, "attn · 1 needs you · chief"},
		{"the chief alone", needingYou(t, 5), []tea.Msg{chief(0)}, "attn · chief replied"},
		{"the chief, the daemon out of reach", needingYou(t, 5), []tea.Msg{chief(3), lost}, "attn"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := boardModel(t, tt.f, 120, 32)
			for _, msg := range tt.msgs {
				m = send(t, m, msg)
			}
			if m.title() != tt.want || m.titled != tt.want {
				t.Errorf("the title: %q, the terminal's %q; want %q", m.title(), m.titled, tt.want)
			}
		})
	}

	m := newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	if m.title() != "attn" || m.titled != "" {
		t.Errorf("before the first board: %q, the terminal's %q; want attn, none sent", m.title(), m.titled)
	}
}

// The board sends its title only when it changes: with the first board, as
// the count changes, as the chief's desk starts waiting and is read, and as
// the daemon goes away; never for a fetch that leaves it unchanged.
func TestTitleSentAsItChanges(t *testing.T) {
	m := newModel(t.Context(), &fakeAPI{}, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	data := func(n int) dataMsg {
		f := needingYou(t, n)
		return dataMsg{board: f.Board, status: f.Status, at: testNow}
	}
	unread, seen := deskAgent(false), deskAgent(true)
	waiting, read := chiefOf(&unread, true), chiefOf(&seen, true)
	withChief := func(n int, c model.Chief) dataMsg {
		msg := data(n)
		msg.chief = &c
		return msg
	}
	for _, step := range []struct {
		name string
		msg  tea.Msg
		want string
	}{
		{"the first board", data(3), titled(3)},
		{"the same count", data(3), ""},
		{"one fewer", data(2), titled(2)},
		{"one", data(1), titled(1)},
		{"none", data(0), titled(0)},
		{"one again", data(1), titled(1)},
		{"the chief waiting", withChief(1, waiting), "\x1b]0;attn · 1 needs you · chief\x07"},
		{"the chief waiting alone", withChief(0, waiting), "\x1b]0;attn · chief replied\x07"},
		{"the chief read", withChief(0, read), titled(0)},
		{"one again, after", data(1), titled(1)},
		{"the daemon out of reach", disconnectedMsg{err: "EOF", at: testNow}, titled(0)},
		{"out of reach still", disconnectedMsg{err: "EOF", at: testNow}, ""},
	} {
		next, cmd := m.Update(step.msg)
		m = next.(Model)
		if got := rawSent(t, cmd); got != step.want {
			t.Errorf("%s: sent %q, want %q", step.name, got, step.want)
		}
	}
}
