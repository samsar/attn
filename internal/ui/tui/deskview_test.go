package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// deskOpen is the desk's page, d in the chief's view of m, once it is read.
func deskOpen(t *testing.T, m Model) Model {
	t.Helper()
	m, cmd := pressCmd(t, m, "d")
	return settle(t, m, cmd)
}

const deskWords = `Two things wait on you:

- find the importer's leak: which release the fix goes in. The fix is ready and its tests pass.
- rotate the deploy keys: it asks to run gh secret set DEPLOY_KEY.

Finished today: the linter upgrade, merged as #412. The flaky import test is in its second review.

Should the leak fix go out in this release, or wait for the next one?`

func factOf(s string, ago time.Duration) *model.Fact {
	return &model.Fact{Text: s, At: testNow.Add(-ago), From: model.FromTranscript}
}

// deskModel is the chief's view at w×h of a desk that replied an hour ago, with tasks,
// notes and earlier desks, one of them gone; setup changes what is served.
func deskModel(t *testing.T, w, h int, setup ...func(*fakeAPI)) (Model, *fakeAPI) {
	t.Helper()
	const day = 24 * time.Hour
	desk := deskAgent(true)
	desk.SessionID, desk.CreatedAt = "9b07d3f1-2c4e-4f5a-9d1e-0a1b2c3d4e5f", testNow.Add(-19*day)
	desk.Context = &model.Context{UsedTokens: 156_000, WindowTokens: 200_000, UsedPercent: 78}
	c := chiefOf(&desk, true)
	c.Lifecycle = &model.ChiefLifecycle{StartedAt: testNow.Add(-3 * time.Hour), Build: "v0.7.0", BuildCurrent: true, Claude: "2.1.304", Installed: "2.1.304", Context: desk.Context}
	c.Memory = &model.ChiefMemory{Notes: 37}
	past := func(id string, began, ended time.Duration, asked string) model.ChiefDeskPast {
		return model.ChiefDeskPast{Agent: "a-0000000000" + id, BeganAt: testNow.Add(-began), EndedAt: testNow.Add(-ended), Resumable: true, Asked: asked}
	}
	c.Desks = []model.ChiefDeskPast{
		past("d1", 34*day, 19*day, "which of the two cache designs did we say was simpler, and why"),
		past("d2", 34*day+time.Hour, 34*day, "summarize what the agents did over the weekend"),
		past("d3", 60*day, 34*day, "its transcript is gone"),
		past("d4", 61*day, 60*day, ""),
	}
	c.Desks[2].Resumable = false
	m, api, _ := chiefModel(t, c, w, h)
	api.tasks = tasksFixture()
	d := desk
	api.f.Board.Columns[0].Rows = append(api.f.Board.Columns[0].Rows, d)
	api.facts = map[string]model.Facts{desk.ID: {Agent: desk.ID, SessionID: desk.SessionID,
		Prompt: factOf("what did the agents finish today, and what is waiting on me?", 64*time.Minute), Words: factOf(deskWords, time.Hour)}}
	api.processes = map[string]model.Process{desk.ID: {PID: 41822, StartedAt: testNow.Add(-3 * time.Hour), CPUPercent: 2, MemoryBytes: 412 << 20, Processes: 3}}
	for _, s := range setup {
		s(api)
	}
	m, cmd := m.openChief()
	return settle(t, m, cmd), api
}

// deskEnds has the desk not running.
func deskEnds(api *fakeAPI) {
	d := *api.chief.Desk
	d.State, d.Activity, d.Because, d.Display = model.StateEnded, model.ActivityEnded, "", model.DisplayFor(model.StateEnded, "")
	api.chief.Desk, api.chief.Running, api.chief.Run, api.chief.Lifecycle = &d, false, nil, nil
}

// The desk's page as the Overview draws an agent: one that replied, at each size; at
// work, told by attn of its agents, with a new desk asked for; not running; one attn
// can't start; chief: off; one whose last resume failed; and before the first.
func TestDeskPageGolden(t *testing.T) {
	none := func(*fakeAPI) {}
	for _, tt := range []struct {
		name  string
		w, h  int
		setup func(*fakeAPI)
	}{
		{"chief_desk_120x32", 120, 32, none},
		{"chief_desk_160x40", 160, 40, none},
		{"chief_desk_80x24", 80, 24, none},
		{"chief_desk_60x20", 60, 20, none},
		{"chief_desk_40x12", 40, 12, none},
		{"chief_desk_working_120x32", 120, 32, func(api *fakeAPI) {
			d := *api.chief.Desk
			d.State, d.Activity, d.Because, d.Detail, d.Since = model.StateRunning, model.ActivityRunning, "", "Read: the notes on the importer", testNow.Add(-2*time.Minute)
			d.Display = model.DisplayFor(model.StateRunning, "")
			api.chief.Desk = &d
			api.chief.Lifecycle.NewDesk = &model.ChiefNewDesk{AskedAt: testNow, Waits: "its turn to end"}
			api.facts[d.ID] = model.Facts{Agent: d.ID,
				Prompt: factOf(`attn: t-0123456789ab "find the importer's leak" (agent a-0123456789ab) ended its turn`, 2*time.Minute),
				Words:  factOf("I'm reading what the agent found.", time.Minute)}
			api.work = map[string]model.Work{d.ID: {Items: []model.WorkItem{{ID: "w1", Kind: model.WorkSubagent, Label: "read the profile", Status: model.WorkRunning, StartedAt: testNow.Add(-time.Minute)}}}}
		}},
		{"chief_desk_ended_120x32", 120, 32, deskEnds},
		{"chief_desk_cant_start_120x32", 120, 32, func(api *fakeAPI) {
			deskEnds(api)
			api.chief.CantStart = "Claude 2.1.200 is too old for the chief: it needs 2.1.304"
		}},
		{"chief_desk_off_120x32", 120, 32, func(api *fakeAPI) {
			deskEnds(api)
			api.chief.Off, api.chief.CantStart = true, "config.yaml says chief: off, so attn starts no chief until you take it out"
		}},
		{"chief_desk_unresumed_120x32", 120, 32, func(api *fakeAPI) {
			deskEnds(api)
			d := *api.chief.Desk
			d.State, d.Because, d.Detail = model.StateNeedsYou, model.BecauseExited, "couldn't resume: its conversation's transcript is gone"
			d.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
			api.chief.Desk, api.facts = &d, nil
		}},
		{"chief_desk_never_120x32", 120, 32, func(api *fakeAPI) { api.chief, api.tasks = chiefOf(nil, false), model.Tasks{} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, _ := deskModel(t, tt.w, tt.h, tt.setup)
			golden(t, tt.name, deskOpen(t, m))
		})
	}
}

// The page reads the desk as it opens, again as its state changes and, while it runs,
// every factsEvery, one read at a time; once the page is left it reads no more. What
// fails to be read leaves what was read before.
func TestDeskPageReads(t *testing.T) {
	m, api := deskModel(t, 120, 32)
	if len(api.factReads) != 0 {
		t.Fatalf("the chief's view read the desk %d times", len(api.factReads))
	}
	m, cmd := pressCmd(t, m, "d")
	if screen := ansi.Strip(m.View().Content); !strings.Contains(screen, "reading its transcript…") {
		t.Errorf("before it is read:\n%s", screen)
	}
	if again := m.readDesk(); again != nil {
		t.Error("a second read while one is in flight")
	}
	m, timers := settleTimers(t, m, cmd)
	due, ok := timerOf[deskDueMsg](timers)
	if !ok || due.d != factsEvery || len(api.factReads) != 1 {
		t.Fatalf("timers %+v, %d reads", timers, len(api.factReads))
	}
	// The board read again with the desk as it was reads it no sooner.
	if m = settle(t, m, m.fetchCmd()); len(api.factReads) != 1 {
		t.Errorf("a refetch read the desk: %d reads", len(api.factReads))
	}
	next, cmd := m.Update(due.msg)
	m, timers = settleTimers(t, next.(Model), cmd)
	if _, ok := timerOf[deskDueMsg](timers); !ok || len(api.factReads) != 2 {
		t.Errorf("once due: timers %+v, %d reads", timers, len(api.factReads))
	}

	d := *api.chief.Desk
	d.Since = testNow
	api.chief.Desk = &d
	api.facts[d.ID] = model.Facts{Prompt: factOf("and tomorrow?", 0), Words: factOf("Nothing yet.", 0)}
	m = settle(t, m, m.fetchCmd())
	if screen := ansi.Strip(m.View().Content); len(api.factReads) != 3 || !strings.Contains(screen, "and tomorrow?") {
		t.Errorf("as the desk moved on: %d reads:\n%s", len(api.factReads), screen)
	}
	failed := deskReadMsg{gen: m.deskRead.gen, of: m.deskRead.of, detailErr: errors.New("busy"), factsErr: errors.New("busy"), processErr: errors.New("busy")}
	next, _ = m.Update(failed)
	if screen := ansi.Strip(next.(Model).View().Content); !strings.Contains(screen, "and tomorrow?") {
		t.Errorf("a read that failed:\n%s", screen)
	}

	left := press(t, m, "esc")
	next, cmd = left.Update(due.msg)
	if cmd != nil {
		t.Error("the page left, it read the desk")
	}
	back := deskOpen(t, next.(Model))
	reads := len(api.factReads)
	if next, cmd = back.Update(due.msg); cmd != nil || len(api.factReads) != reads {
		t.Error("a timer of an earlier opening read the desk")
	}

	// Another desk in its place has nothing of the one before.
	fresh := deskAgent(true)
	fresh.ID, fresh.SessionID = "a-00000000c42e", ""
	api.chief.Desk = &fresh
	m = settle(t, next.(Model), next.(Model).fetchCmd())
	if screen := ansi.Strip(m.View().Content); strings.Contains(screen, "and tomorrow?") || !strings.Contains(screen, "nothing yet · ~ opens the desk, for your first prompt") {
		t.Errorf("a new desk:\n%s", screen)
	}
	deskEnds(api)
	m, timers = settleTimers(t, m, m.fetchCmd())
	if _, ok := timerOf[deskDueMsg](timers); ok || m.deskRead.view.process != nil {
		t.Errorf("a desk that ended: timers %+v, process %+v", timers, m.deskRead.view.process)
	}
}

// The page fits every size, with every state of the desk, and at its end shows the
// earlier desk selected.
func TestDeskPageFits(t *testing.T) {
	for _, setup := range []func(*fakeAPI){func(*fakeAPI) {}, deskEnds, func(api *fakeAPI) { api.chief = chiefOf(nil, false) }} {
		for w := 40; w <= 170; w += 13 {
			for _, h := range []int{10, 12, 16, 20, 24, 32, 50} {
				m, _ := deskModel(t, w, h, setup)
				m = deskOpen(t, m)
				for _, k := range []string{"", "G", "k", "home"} {
					if k != "" {
						m = press(t, m, k)
					}
					lines := strings.Split(m.View().Content, "\n")
					if len(lines) != h || slices.ContainsFunc(lines, func(l string) bool { return ansi.StringWidth(l) > w }) {
						t.Fatalf("%dx%d after %q:\n%s", w, h, k, ansi.Strip(m.View().Content))
					}
					if n := len(m.chief.Desks); k == "G" && n > 0 {
						last := m.pastDeskRow(m.chief.Desks[n-1], 200, false)
						if words := strings.Fields(ansi.Strip(last)); !strings.Contains(ansi.Strip(m.View().Content), words[0]+" "+words[1]) || m.desk.row != n-1 {
							t.Errorf("%dx%d: its last desk doesn't show at the end:\n%s", w, h, ansi.Strip(m.View().Content))
						}
					}
				}
			}
		}
	}
}
