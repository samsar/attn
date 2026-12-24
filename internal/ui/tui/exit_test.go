package tui

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// watches runs cmd and what it leads to, but for timers, and returns the looks
// at an exit it set, with the model after.
func watches(t *testing.T, m Model, cmd tea.Cmd) (Model, []timedMsg) {
	t.Helper()
	var looks []timedMsg
	for todo := []tea.Cmd{cmd}; len(todo) > 0; todo = todo[1:] {
		if todo[0] == nil {
			continue
		}
		switch msg := todo[0]().(type) {
		case tea.BatchMsg:
			todo = append(todo, msg...)
		case timedMsg:
			if _, ok := msg.msg.(exitLookMsg); ok {
				looks = append(looks, msg)
			}
		default:
			next, cmd := m.Update(msg)
			m, todo = next.(Model), append(todo, cmd)
		}
	}
	return m, looks
}

// archivedRace is the race agent as attn ends it, its process still running,
// saying n of it.
func archivedRace(race model.Agent, n *model.NotExited) model.Agent {
	race = done(race)
	race.Activity, race.Left = model.ActivityNeedsYou, &model.Left{How: model.LeftMarkedDone, At: testNow, NotExited: n}
	return race
}

// endedRace is the board after D ended the race agent's Claude, and the look
// it takes at that exit.
func endedRace(t *testing.T) (Model, *fakeAPI, model.Agent, timedMsg) {
	t.Helper()
	m, api := endingModel(t, 120, 32, "")
	race := m.board.Columns[0].Rows[1]
	api.result = model.ActionResult{Agent: done(race), Change: 9, Ending: race.RunID}
	m, cmd := pressCmd(t, m, "D")
	m, looks := watches(t, m, cmd)
	if len(looks) != 1 || looks[0].d != exitLookAfter {
		t.Fatalf("looks %+v, want one after %s", looks, exitLookAfter)
	}
	column := &api.f.Board.Columns[0]
	column.Rows = slices.DeleteFunc(slices.Clone(column.Rows), func(a model.Agent) bool { return a.ID == race.ID })
	m.toasts = nil
	return m, api, race, looks[0]
}

const notExitedToast = "“token refresh, safely”: its Claude hasn't exited; to end it, run this in a terminal: kill -9 4242"

// A Claude the board ended that hasn't exited is told of once, with the
// command that ends it, though done of it is asked again.
func TestAProcessThatDoesntExitIsToldOfOnce(t *testing.T) {
	m, api, race, look := endedRace(t)
	api.archived = []model.Agent{archivedRace(race, &model.NotExited{PID: 4242})}
	m, more := watches(t, m, func() tea.Msg { return look.msg })
	if texts := toastTexts(m); !slices.Equal(texts, []string{notExitedToast}) || len(more) != 0 {
		t.Fatalf("toasts %q, looks %+v; want it told and looked at no more", texts, more)
	}
	if shown := strings.Join(strings.Fields(ansi.Strip(m.View().Content)), " "); !strings.Contains(shown, "kill -9 4242") {
		t.Errorf("the board cuts the command:\n%s", shown)
	}

	m.toasts = nil
	m, more = watches(t, m, func() tea.Msg {
		return actedMsg{agent: race, action: model.Action{Name: model.ActionDone}, res: model.ActionResult{Agent: archivedRace(race, nil), Change: 10, Ending: race.RunID}}
	})
	if len(more) != 0 {
		t.Errorf("done again: looks %+v, want none", more)
	}
	if texts := toastTexts(m); slices.Contains(texts, notExitedToast) {
		t.Errorf("done again: toasts %q", texts)
	}
}

// However long the agent's title, and however small the window, the command is
// shown whole on one line, by the toast and as u is refused: the title gives way.
// Where even that has no room, the toast says where to find it, and no part of a
// pid.
func TestTheCommandIsNeverCut(t *testing.T) {
	refusal := func(a model.Agent) error {
		return &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemCantResume, Detail: a.NotExitedRefusal(*a.Left.NotExited)}}
	}
	sizes := []struct {
		w, h  int
		whole bool
	}{{200, 50, true}, {80, 24, true}, {60, 20, true}, {minWidth, 24, true}, {minWidth, 9, false}, {minWidth, minHeight, false}}
	long := strings.Repeat("a long title, ", 14) + "at last"
	for _, title := range []string{"short", long, strings.Repeat("長い題名", 50), "“quoted” " + long, strings.Repeat("x", 200)} {
		for _, host := range []string{model.HostLocal, strings.Repeat("h", 32)} {
			for _, size := range sizes {
				for _, u := range []bool{false, true} {
					m, _ := endingModel(t, size.w, size.h, "")
					a := archivedRace(m.board.Columns[0].Rows[1], &model.NotExited{PID: 4242424})
					a.Title, a.Host = title, host
					if u {
						next, _ := m.onActed(actedMsg{agent: a, action: model.Action{Name: model.ActionResume, Label: "Resume"}, err: refusal(a)})
						m = next.(Model)
					} else {
						m.exits = map[string]string{a.ID: a.RunID}
						next, _ := m.onExitSeen(exitSeenMsg{watch: exitWatch{agent: a.ID, run: a.RunID}, agent: a})
						m = next.(Model)
					}
					shown := ansi.Strip(m.View().Content)
					name := fmt.Sprintf("%dx%d, u %v, on %.3s, titled %.12s", size.w, size.h, u, host, title)
					command := strings.Contains(shown, "kill -9 4242424")
					if size.whole && !command {
						t.Errorf("%s: the command isn't whole on a line:\n%s", name, shown)
					}
					if !command && (strings.Contains(shown, "kill") || strings.Contains(shown, "424")) {
						t.Errorf("%s: part of the command:\n%s", name, shown)
					}
					if words := strings.Join(strings.Fields(strings.ReplaceAll(shown, "▌", " ")), " "); !command && !strings.Contains(words, "Archived, in a larger window, says how") {
						t.Errorf("%s: nothing says where the command is:\n%s", name, shown)
					}
				}
			}
		}
	}
	for _, size := range [][2]int{{80, 24}, {minWidth, minHeight}} {
		m, _ := endingModel(t, size[0], size[1], "")
		detail := "attn chief --new begins another; this one can't be resumed: " +
			model.Agent{Harness: model.HarnessClaude, Host: model.HostLocal}.NotExitedRefusal(model.NotExited{PID: 4242424})
		next, _ := m.onChiefStarted(chiefStartedMsg{err: &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemCantResume, Detail: detail}}})
		shown := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(next.View().Content), "▌", " ")), " ")
		if whole := size[1] == 24; strings.Contains(shown, "kill -9 4242424") != whole || !whole && !strings.Contains(shown, "attn chief, in a terminal, says how to end it") {
			t.Errorf("the chief, %dx%d: want the command whole or where it is:\n%s", size[0], size[1], shown)
		}
	}
	if got := endIt.FindString(model.EndIt(4242424)); got != model.EndIt(4242424) {
		t.Errorf("endIt matches %q of the command", got)
	}
}

// One that exits, or whose agent is back on the board or gone, is never told
// of. One the daemon can't tell of yet is looked at again, and told of once it
// can, for about five minutes.
func TestAProcessThatExitsIsntToldOf(t *testing.T) {
	m, api, race, look := endedRace(t)
	exited := archivedRace(race, nil)
	exited.Activity = model.ActivityEnded
	back := race
	for name, archived := range map[string][]model.Agent{"exited": {exited}, "back on the board": {back}, "gone": nil} {
		api.archived = archived
		after, more := watches(t, m, func() tea.Msg { return look.msg })
		if len(more) != 0 || len(after.toasts) != 0 || len(after.exits) != 0 {
			t.Errorf("%s: looks %+v, toasts %q, watched %v; want none", name, more, toastTexts(after), after.exits)
		}
	}

	for name, n := range map[string]*model.NotExited{"its wait not up": nil, "its host silent": {Unsure: model.UnsureHost}} {
		api.archived = []model.Agent{archivedRace(race, n)}
		after, next, looks := m, look, 0
		for {
			var more []timedMsg
			after, more = watches(t, after, func() tea.Msg { return next.msg })
			looks++
			if len(more) == 0 {
				break
			}
			if next = more[0]; next.d != exitLookAgain {
				t.Fatalf("%s: looks again in %s, want %s", name, next.d, exitLookAgain)
			}
		}
		if looks != exitLooks || len(after.toasts) != 0 {
			t.Errorf("%s: %d looks, toasts %q; want %d, none", name, looks, toastTexts(after), exitLooks)
		}
	}
	after, more := watches(t, m, func() tea.Msg { return look.msg })
	api.archived = []model.Agent{archivedRace(race, &model.NotExited{PID: 4242})}
	if after, _ = watches(t, after, func() tea.Msg { return more[0].msg }); !slices.Equal(toastTexts(after), []string{notExitedToast}) {
		t.Errorf("told apart later: toasts %q, want it told", toastTexts(after))
	}

	failed, more := watches(t, m, func() tea.Msg {
		return exitSeenMsg{watch: look.msg.(exitLookMsg).watch, err: client.ErrDaemonUnreachable}
	})
	if len(more) != 1 || len(failed.toasts) != 0 {
		t.Errorf("the daemon out of reach: looks %+v, toasts %q; want one more, none", more, toastTexts(failed))
	}
}

// Accepting the chief's proposal to be done with an agent watches its Claude
// exit as D does.
func TestAnAcceptedDoneWatchesTheExit(t *testing.T) {
	m, _ := endingModel(t, 120, 32, "")
	race := m.board.Columns[0].Rows[1]
	p := model.Proposal{ID: "p-00000000000d", Agent: race.ID, Title: race.Title, Kind: model.ProposalStatus, Status: &model.StatusChange{Action: model.ActionDone}}
	_, looks := watches(t, m, func() tea.Msg {
		return proposalAnsweredMsg{p: p, accepted: true, answer: model.ProposalAnswer{Action: &model.ActionResult{Agent: done(race), Change: 9, Ending: race.RunID}}}
	})
	if len(looks) != 1 || looks[0].msg != (exitLookMsg{watch: exitWatch{agent: race.ID, run: race.RunID}}) {
		t.Errorf("looks %+v, want one at its run", looks)
	}
}
