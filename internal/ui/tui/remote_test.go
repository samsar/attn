package tui

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// remoteModel is the hosted fixture's board with its hosted agent on box
// (its run named after it), box held at dev@box.example, selected, in an
// iTerm2 whose screen draws in synchronized updates.
func remoteModel(t *testing.T) (Model, *fakeAPI, *fakeOpener, model.Agent) {
	t.Helper()
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Host, race.RunID = "box", "box/r-0123456789ab"
	m, api := apiModel(t, f, 120, 32)
	api.mu.Lock()
	api.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev"}}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	openerOf(m).app = model.TerminalITerm2
	m.syncs, m.out = true, newScreen(os.Stdout)
	m = press(t, m, "j")
	return m, api, openerOf(m), m.board.Columns[0].Rows[1]
}

// Enter on an agent attn started on another host hands the board's
// terminal over to attn attach on it, holding the frame as for an agent
// here (the update's sequences cross ssh), and never looks for a tab here, which can't tell which
// shows it; o opens it in a tab and b beside the board. Its card names its
// host before its place, short where narrow.
func TestEnterOnAnAgentOnAnotherHost(t *testing.T) {
	m, _, here, race := remoteModel(t)
	if card := ansi.Strip(m.View().Content); !strings.Contains(card, "box · detached") {
		t.Errorf("the card names no host:\n%s", card)
	}
	m, cmd := pressCmd(t, m, "enter")
	if cmd == nil || m.opening == nil || m.opening.what != "Opening “token refresh, safely” here" ||
		!slices.Equal(here.opened, []string{"here " + race.ID}) || len(here.synced) != 1 || !here.synced[0] {
		t.Fatalf("Enter: cmd %v, opening %+v, opened %q, held %v", cmd != nil, m.opening, here.opened, here.synced)
	}
	for key, want := range map[string]string{"o": "enter " + race.ID, "b": "split " + race.ID} {
		m, _, here, _ := remoteModel(t)
		run(t, m, cmdOf(t, m, key))
		if !slices.Equal(here.opened, []string{want}) {
			t.Errorf("%s: opened %q, want %q", key, here.opened, want)
		}
	}
}

// What Enter, o and b can't open on another host only toast why: an agent
// its host can't show now, one in a terminal there. s names the ssh that
// opens a shell there; restart and a move into attn say why not.
func TestAnAgentOnAnotherHostThatDoesntOpen(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(*model.Agent)
		keys []string
		want string
	}{
		{"its host offline", func(a *model.Agent) { a.Activity, a.Detail = model.ActivityUnknown, "unknown: box offline since 14:02" }, []string{"enter", "o", "b"},
			"“token refresh, safely” is unknown: box offline since 14:02"},
		{"in a terminal there", func(a *model.Agent) { a.Runtime, a.RunID = "", "" }, []string{"enter", "o", "b"},
			"“token refresh, safely” runs on box in a terminal there, which attn can't enter: Enter opens the agents attn starts there"},
		{"a shell", func(*model.Agent) {}, []string{"s"},
			"“token refresh, safely” runs on box, in " + "/Users/test/projects/atlas" + ": ssh dev@box.example opens a shell there"},
	} {
		for _, key := range c.keys {
			m, api, here, _ := remoteModel(t)
			c.set(&m.board.Columns[0].Rows[1])
			m.rows[m.col] = 1
			m, cmd := pressCmd(t, m, key)
			if cmd != nil || len(here.opened) != 0 || len(api.acts) != 0 || len(m.toasts) != 1 || !strings.HasPrefix(m.toasts[0].text, c.want) {
				t.Errorf("%s, %s: cmd %v, opened %q, toasts %+v\nwant %q", c.name, key, cmd != nil, here.opened, m.toasts, c.want)
			}
		}
	}
	a := model.Agent{Host: "box", Runtime: model.RuntimeTmux, RunID: "box/r-0123456789ab", Activity: model.ActivityRunning, Version: "2.1.300"}
	if why := cantRestart(a, "2.1.322"); why != "it runs on box: restarting an agent onto a new version on another host comes later" {
		t.Errorf("restart: %q", why)
	}
	if why := cantMove(a); why != "it runs on box: moving an agent into attn's tmux on another host comes later" {
		t.Errorf("move: %q", why)
	}
}

// u on an agent that ended on another host resumes it there and, before
// Claude lists the run, shows the run beside the board on that host, as b
// shows an agent there, never in this Mac's tmux, which doesn't run it.
func TestResumeOnAnotherHostBeside(t *testing.T) {
	m, api, here, race := remoteModel(t)
	a := resumable(race)
	m.board.Columns[0].Rows[1] = a
	const run = "box/r-00000000beef"
	api.result = model.ActionResult{Agent: a, Operation: &model.Operation{ID: "o-0123456789ab", Kind: model.OperationResume, Agent: a.ID, Run: run,
		State: model.OperationStarting, CreatedAt: testNow}}
	m = settle(t, m, cmdOf(t, m, "u"))
	if len(api.acts) != 1 || api.acts[0].action != model.ActionResume {
		t.Fatalf("acts %+v", api.acts)
	}
	if !slices.Equal(here.asked(), []string{"split " + run}) || !slices.Equal(here.hosts, []string{"box"}) {
		t.Errorf("opened %q on %q, want its run's split on box", here.asked(), here.hosts)
	}
	if want := "“" + a.Title + "” is resuming on box, beside the board: Claude is starting"; len(m.toasts) != 1 || m.toasts[0].text != want {
		t.Errorf("toasts %+v, want %q", m.toasts, want)
	}
}

// The pick-up panel of an agent that ended on another host says to run its
// command in a terminal there.
func TestPickUpOnAnotherHost(t *testing.T) {
	_, _, _, race := remoteModel(t)
	race.Activity = model.ActivityEnded
	if got, want := pickUpText(race, "Claude", testNow), "Its process has ended. attn can't start Claude on box: run this in a terminal on box, and the same agent goes on"; !strings.HasPrefix(got, want) {
		t.Errorf("the panel says %q, want %q", got, want)
	}
}

// The toast on an agent that ended on another host promises u where the daemon offers
// it, and nowhere else, whether or not the agent has a conversation.
func TestAnAgentThatEndedOnAnotherHost(t *testing.T) {
	const ended = "“token refresh, safely” on box has ended"
	for _, c := range []struct {
		name, session string
		offered       bool
		want          string
	}{
		{"offered", "session-7", true, ended + ": u resumes it there"},
		{"offered, no conversation named", "", true, ended + ": u resumes it there"},
		{"not offered", "session-7", false, ended},
		{"not offered, no conversation", "", false, ended},
	} {
		for _, key := range []string{"enter", "o", "b"} {
			m, api, here, race := remoteModel(t)
			race = resumable(race)
			race.State, race.SessionID = model.StateEnded, c.session
			if !c.offered {
				race.Actions = slices.DeleteFunc(slices.Clone(race.Actions), func(s string) bool { return s == model.ActionResume })
			}
			m.board.Columns[0].Rows[1] = race
			m, cmd := pressCmd(t, m, key)
			if cmd != nil || len(here.opened) != 0 || len(api.acts) != 0 || len(m.toasts) != 1 || m.toasts[0].text != c.want {
				t.Errorf("%s, %s: cmd %v, opened %q, toasts %+v; want %q", c.name, key, cmd != nil, here.opened, m.toasts, c.want)
			}
		}
	}
}
