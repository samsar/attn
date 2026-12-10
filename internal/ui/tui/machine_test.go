package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// slept is when box's machine went to sleep in these tests.
var slept = testNow.Add(-20 * time.Minute)

// onBox is the card fixture with its agent asking for an approval on box
// instead, as the daemon serves it while box doesn't answer and its machine
// is as set leaves it, asleep unless set says otherwise.
func onBox(t *testing.T, set func(*model.Agent)) fixture {
	t.Helper()
	f := cardFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Host, race.Machine, race.MachineSince = "box", model.MachineAsleep, slept
	set(race)
	return f
}

// unknownOnBox has a show unknown, saying words, its machine machine. The
// row stays where it is: the daemon puts an unknown agent in Needs you,
// just below those that block on you, as this one does.
func unknownOnBox(machine model.MachineState, words string) func(*model.Agent) {
	return func(a *model.Agent) {
		a.State, a.Activity, a.Because, a.Pending, a.Detail = model.StateUnknown, model.ActivityUnknown, "", nil, words
		a.Display = model.DisplayFor(model.StateUnknown, "")
		a.Machine = machine
	}
}

// An agent on a host whose machine isn't running has its place say so,
// after the host's name ("box asleep"), on its card; its view's first line
// begins with the machine, where its own words don't say it already: an
// agent that needs you, kept as it was on an asleep machine, does; one
// shown unknown, frozen mid-turn or with its machine missing, doesn't.
func TestAnAgentOnASleepingHost(t *testing.T) {
	for _, c := range []struct {
		name, place, lead string
		set               func(*model.Agent)
	}{
		{"asleep", "box asleep", "with box, asleep since 11:40:00 · ◆ needs you · approval", func(*model.Agent) {}},
		{"frozen", "box asleep", "? unknown · frozen mid-turn on box since 11:40:00",
			unknownOnBox(model.MachineAsleep, "frozen mid-turn on box since 11:40:00")},
		{"missing", "box missing", "? unknown · exe lists no box since 11:40:00", unknownOnBox(model.MachineMissing, "exe lists no box since 11:40:00")},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := onBox(t, c.set)
			board := boardModel(t, f, 120, 32)
			if card := ansi.Strip(board.View().Content); !strings.Contains(card, c.place) || strings.Contains(card, "on box") {
				t.Errorf("the card's place isn't %q:\n%s", c.place, card)
			}
			golden(t, "card_box_"+c.name+"_120x32", board)
			m, _ := openModel(t, f, 120, 32, 0, 1)
			a, _ := m.openAgentNow()
			if first := ansi.Strip(m.agentHeader(a, 120)[0]); !strings.HasPrefix(first, c.lead) {
				t.Errorf("the view's first line: %q, want it to begin %q", first, c.lead)
			}
			golden(t, "agent_box_"+c.name+"_120x32", m)
		})
	}
}

// The board names the machine states it knows, and none it doesn't, nor a
// running machine's; a missing machine in the needs-you color, any other
// faint.
func TestMachineWord(t *testing.T) {
	for state, want := range map[model.MachineState]string{
		model.MachineAsleep: "asleep", model.MachineStopped: "stopped", model.MachineStarting: "starting", model.MachineMissing: "missing",
		model.MachineError: "in error", model.MachineRunning: "", model.MachineUnknown: "", "": "", "hibernating": "",
	} {
		if got := machineWord(state); got != want {
			t.Errorf("machineWord(%q) = %q, want %q", state, got, want)
		}
	}
	m := boardModel(t, cardFixture(t), 120, 32)
	if m.machineColor(model.Agent{Machine: model.MachineMissing}) != m.pal.needs || m.machineColor(model.Agent{Machine: model.MachineAsleep}) != m.pal.faint {
		t.Error("a missing machine isn't in the needs-you color, or an asleep one isn't faint")
	}
}

// Enter, o and b on an agent kept as it was while its host's machine sleeps
// open nothing, and say where it is; so on one marked with a machine state
// this board doesn't know (a newer daemon's, read as unknown), in words of
// its own.
func TestEnterOnASleepingHost(t *testing.T) {
	for machine, want := range map[model.MachineState]string{
		model.MachineAsleep:  "“token refresh, safely” is with box, asleep since 11:40:00",
		model.MachineUnknown: "“token refresh, safely” is with box, which isn't answering",
	} {
		for _, key := range []string{"enter", "o", "b"} {
			m, api, here, _ := remoteModel(t)
			a := &m.board.Columns[0].Rows[1]
			a.Machine, a.MachineSince = machine, slept
			m.rows[m.col] = 1
			m, cmd := pressCmd(t, m, key)
			if cmd != nil || len(here.opened) != 0 || len(api.acts) != 0 || len(m.toasts) != 1 || !strings.HasPrefix(m.toasts[0].text, want) {
				t.Errorf("%s, %s: cmd %v, opened %q, toasts %+v; want only %q", machine, key, cmd != nil, here.opened, m.toasts, want)
			}
		}
	}
}
