package local

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// holder is a plugin whose hooks say which request each settles, and whose
// record says what each run does but for a request.
type holder struct{ *plugin }

func (holder) Rules() harness.Rules { return harness.Rules{RecordsTurns: true} }

func (h holder) Interpret(e model.HookEvent) harness.Signal {
	switch e.Event {
	case "ask":
		return harness.Signal{Held: true, Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve " + e.Wants,
			Pending: model.Pending{ID: e.ID, Kind: model.PendingApproval, Tool: e.Tool, Wants: e.Wants, Since: e.At}}
	case "ran":
		s := harness.Signal{Settles: harness.SettlesCall}
		if !e.Subagent {
			s.Activity, s.Detail = model.ActivityRunning, "busy"
		}
		return s
	case "on":
		return harness.Signal{Settles: harness.SettlesAsked}
	case "over":
		return harness.Signal{Settles: harness.SettlesThread, Event: harness.EventTurnEnd}
	case "stop":
		s := harness.Signal{Settles: harness.SettlesThread}
		if !e.Subagent {
			s.Event, s.Activity, s.Because, s.Detail = harness.EventTurnEnd, model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
		}
		return s
	}
	return h.plugin.Interpret(e)
}

// said is an event of session s1: after, in seconds; what it is; whose, "" for
// the conversation's own; and the command it is about.
type said struct {
	after              float64
	event, agent, what string
}

func (s said) in(t0 time.Time, session string) model.HookEvent {
	e := pluginEvent(s.event+s.agent+s.what+strconv.FormatFloat(s.after, 'f', -1, 64), s.event, session, t0.Add(time.Duration(s.after*float64(time.Second))))
	e.Agent, e.Subagent, e.Tool, e.Wants = s.agent, s.agent != "", "Bash", s.what
	return e
}

// Each request stands until an event of its own thread settles it, whatever
// comes of the others; the one that has waited longest is shown.
func TestHeldRequests(t *testing.T) {
	prompt := said{1, "started", "", ""}
	for _, tt := range []struct {
		name   string
		events []said
		want   string // the request shown, else what the run does
	}{
		{"asked", []said{prompt, {2, "ask", "", "ls"}}, "approve ls"},
		{"its call ran", []said{prompt, {2, "ask", "", "ls"}, {5, "ran", "", "ls"}}, "busy"},
		{"another call ran", []said{prompt, {2, "ask", "", "ls"}, {5, "ran", "", "pwd"}}, "approve ls"},
		{"its thread goes on", []said{prompt, {2, "ask", "", "ls"}, {5, "on", "", ""}}, "busy"},
		{"an event from before it, told late", []said{prompt, {5, "ask", "", "ls"}, {4, "on", "", ""}, {4, "ran", "", "ls"}, {4, "stop", "", ""}}, "approve ls"},
		{"an event of just before it, dated just after", []said{prompt, {5, "ask", "", "ls"}, {5.3, "on", "", ""}}, "approve ls"},
		{"the request told late", []said{prompt, {8, "on", "", ""}, {5, "ask", "", "ls"}}, "busy"},
		{"its turn ends at once", []said{prompt, {5, "ask", "", "ls"}, {5.3, "stop", "", ""}}, "turn done"},
		{"two, the first shown", []said{prompt, {2, "ask", "", "ls"}, {3, "ask", "", "pwd"}}, "approve ls"},
		{"two, the first settled", []said{prompt, {2, "ask", "", "ls"}, {3, "ask", "", "pwd"}, {5, "ran", "", "ls"}}, "approve pwd"},

		{"a subagent's, through all the root does", []said{
			prompt, {2, "ask", "a", "ls"}, {5, "ran", "", "ls"}, {6, "on", "", ""}, {7, "stop", "", ""}, {9, "started", "", ""}}, "approve ls"},
		{"a subagent's, until it goes on", []said{prompt, {2, "ask", "a", "ls"}, {5, "on", "", ""}, {6, "on", "a", ""}}, "busy"},
		{"a subagent's, until its call ran", []said{prompt, {2, "ask", "a", "ls"}, {6, "ran", "a", "ls"}}, "busy"},
		{"a subagent's, until it stops", []said{prompt, {2, "ask", "a", "ls"}, {5, "stop", "", ""}, {6, "stop", "a", ""}}, "turn done"},
		{"a subagent's, whatever another does", []said{prompt, {2, "ask", "a", "ls"}, {5, "on", "b", ""}, {6, "stop", "b", ""}}, "approve ls"},
		{"the root's, whatever a subagent does", []said{prompt, {2, "ask", "", "ls"}, {5, "on", "a", ""}, {6, "stop", "a", ""}}, "approve ls"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0)}}
				n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
				for _, e := range tt.events {
					n.Ingest(e.in(t0, "s1"))
				}
				r := runOf(t, n.Snapshot(), "plugin:s1")
				if r.Detail != tt.want {
					t.Errorf("%q (%s %s), want %q", r.Detail, r.Activity, r.Because, tt.want)
				}
				if asks := strings.HasPrefix(tt.want, "approve"); asks != (r.Pending != model.Pending{}) || asks != (r.Because == model.BecauseApproval) {
					t.Errorf("%s: pending %+v", r.Because, r.Pending)
				}
			})
		})
	}
}

// The record ends a request of the conversation's own once it is newer, and
// nothing recorded of the conversation ends a subagent's. What the harness says
// of a subagent that stopped does.
func TestTheRecordAndHeldRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		shown := func(want string) {
			t.Helper()
			if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Detail != want {
				t.Errorf("shows %q, want %q", r.Detail, want)
			}
		}
		n.Ingest(said{1, "ask", "", "ls"}.in(t0, "s1"))
		n.Ingest(said{2, "ask", "a", "pwd"}.in(t0, "s1"))
		poll(t, n)
		shown("approve ls")

		done := pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(3*time.Second))
		done.Detail = "recorded done"
		p.set(done)
		poll(t, n)
		shown("approve pwd")

		p.mu.Lock()
		p.stopped = map[string]time.Time{"b": t0.Add(time.Minute), "": t0.Add(time.Minute), "a": t0.Add(time.Second)}
		p.mu.Unlock()
		poll(t, n)
		shown("approve pwd") // another's, or its turn before
		p.mu.Lock()
		p.stopped["a"] = t0.Add(4 * time.Second)
		p.mu.Unlock()
		poll(t, n)
		shown("recorded done")
	})
}

// A request goes with the conversation that asked it: the run now shows
// another, or its thread was opened anew since.
func TestHeldRequestsOfAThreadGone(t *testing.T) {
	for _, tt := range []struct {
		name string
		now  func(r *node.Run, t0 time.Time)
	}{
		{"another conversation", func(r *node.Run, _ time.Time) { r.Conversation.SessionID = "s2" }},
		{"opened anew", func(r *node.Run, t0 time.Time) { r.StartedAt = t0.Add(3 * time.Second) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				r := pluginRun("s1", model.ActivityRunning, "", t0)
				r.Detail = "recorded"
				p := &plugin{runs: []node.Run{r}}
				n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
				n.Ingest(said{1, "ask", "a", "ls"}.in(t0, "s1"))
				if got := runOf(t, n.Snapshot(), r.Key); got.Detail != "approve ls" {
					t.Fatalf("asked: %+v", got)
				}
				tt.now(&r, t0)
				p.set(r)
				poll(t, n)
				if got := runOf(t, n.Snapshot(), r.Key); got.Detail != "recorded" || got.Pending != (model.Pending{}) {
					t.Errorf("the request stays: %+v", got)
				}
			})
		})
	}
}

// A harness that says nothing of holding or settling is merged as ever: what
// its hooks say next, or a newer record, ends a wait, and no request is kept.
func TestRequestsSettleAsBeforeByDefault(t *testing.T) {
	if s := (harness.Signal{}); s.Held || s.Settles != harness.SettlesNone {
		t.Fatalf("a signal that says nothing holds or settles: %+v", s)
	}
	at := time.Now()
	ask := pluginEvent("a1", "asked", "s1", at)
	ask.Subagent = true
	g := &heard{}
	g.take(ask, (&plugin{}).Interpret(ask))
	if !g.waitsOnYou() || g.pending.ID == "" || len(g.held)+len(g.settled) != 0 {
		t.Errorf("asked: %+v", g)
	}
	reply := pluginEvent("r1", "replied", "s1", at.Add(time.Millisecond))
	g.take(reply, (&plugin{}).Interpret(reply))
	if g.activity != model.ActivityRunning || g.pending != (model.Pending{}) || len(g.held)+len(g.settled) != 0 {
		t.Errorf("replied: %+v", g)
	}
}

func TestHeldRequestsAreBounded(t *testing.T) {
	g := &heard{}
	at := time.Now()
	for i := range 3 * maxHeld {
		g.hold(model.HookEvent{ID: strconv.Itoa(i), SessionID: "s1", At: at.Add(time.Duration(i))}, harness.Signal{Held: true})
	}
	if len(g.held) != maxHeld || !g.held[maxHeld-1].at.Equal(at.Add(3*maxHeld-1)) {
		t.Errorf("%d held, the newest of %v", len(g.held), g.held[len(g.held)-1].at.Sub(at))
	}
}

// A run whose hooks went quiet goes by its harness's record, where that says
// when turns begin and end, and is counted.
func TestQuietHooksLeaveTheRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{installed: true, runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0)}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		p.set(pluginRun("s1", model.ActivityRunning, "", time.Now()))
		poll(t, n)
		time.Sleep(hookDue + time.Second)
		synctest.Wait()
		s := n.Snapshot()
		if r := runOf(t, s, "plugin:s1"); r.Activity != model.ActivityRunning || strings.Contains(cmp.Or(r.Detail, "busy"), "unknown") {
			t.Errorf("30 s on, no event heard: %+v", r)
		}
		if q := s.Health.Harness(pluginID).Hooks.Quiet; q != 1 {
			t.Errorf("quiet = %d, want 1", q)
		}
	})
}

// A wait the record shows stands over a hook where the record shows both every wait and
// every turn, however old it is, once a look that began after the event shows it. One
// from before can be of a wait you have ended since. Other harnesses' rules are as ever.
func TestAWaitTheRecordShowsOverAHook(t *testing.T) {
	asked := time.Now()
	r := node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, ChangedAt: asked}
	both := harness.Rules{RecordsWaits: true, RecordsTurns: true}
	for _, tt := range []struct {
		name   string
		ended  time.Duration // the hook's event, after the wait began
		polled time.Duration // the look, after the event
		rules  harness.Rules
		stands bool
	}{
		{"a look since", time.Minute, time.Millisecond, both, false},
		{"a look from before", time.Minute, -time.Millisecond, both, true},
		{"answered at once, a look from before", askedLead / 2, -time.Millisecond, both, true},
		{"Claude's", time.Minute, time.Minute, harness.Rules{RecordsWaits: true}, true},
		{"Codex's", time.Minute, time.Minute, harness.Rules{RecordsTurns: true}, true},
		{"OpenCode's", time.Minute, time.Minute, harness.Rules{}, true},
	} {
		g := &heard{at: asked.Add(tt.ended), lead: hookLead, activity: model.ActivityNeedsYou, because: model.BecauseTurnDone}
		if got := g.stands(r, g.at.Add(tt.polled), tt.rules); got != tt.stands {
			t.Errorf("%s: the hook stands %v, want %v", tt.name, got, tt.stands)
		}
	}
}

// Where the record says when a turn ended, a hook heard just after, one of that
// turn's told late, doesn't have it go on, nor hide how it ended; one heard
// later is of another turn.
func TestAHookToldJustAfterTheTurnsEnd(t *testing.T) {
	ended := time.Now()
	r := node.Run{Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, ChangedAt: ended}
	for _, tt := range []struct {
		after    time.Duration
		activity model.Activity
		rules    harness.Rules
		stands   bool
	}{
		{askedLead / 2, model.ActivityRunning, harness.Rules{RecordsTurns: true}, false},
		{askedLead / 2, model.ActivityNeedsYou, harness.Rules{RecordsTurns: true}, false},
		{2 * askedLead, model.ActivityRunning, harness.Rules{RecordsTurns: true}, true},
		{askedLead / 2, model.ActivityRunning, harness.Rules{}, true},
	} {
		g := &heard{at: ended.Add(tt.after), activity: tt.activity, because: model.BecauseTurnDone}
		if got := g.stands(r, ended.Add(time.Minute), tt.rules); got != tt.stands {
			t.Errorf("%s %v after, by %+v: stands %v", tt.activity, tt.after, tt.rules, got)
		}
	}
}

// The end of a turn has its record looked at once that can say that it left you a
// question, however fresh the last look and with no board open.
func TestATurnsEndThatLeftAQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		looks := p.callCount()
		n.Ingest(said{0, "stop", "", ""}.in(t0, "s1"))
		p.set(pluginRun("s1", model.ActivityNeedsYou, model.BecauseQuestion, t0.Add(recordLag/2)))
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseTurnDone {
			t.Errorf("at once: %+v", r)
		}
		time.Sleep(recordLag)
		synctest.Wait()
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseQuestion || p.callCount() != looks+1 {
			t.Errorf("once it is recorded: %+v, after %d looks", r, p.callCount()-looks)
		}
	})
}

// One that doesn't say what it left changes nothing by itself until then.
func TestATurnsEndThatSaysNothingOfWhatItLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseQuestion, t0)}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		looks := p.callCount()
		n.Ingest(said{0, "over", "", ""}.in(t0, "s1"))
		p.set(pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(recordLag/2)))
		time.Sleep(recordLag - time.Millisecond)
		synctest.Wait()
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseQuestion || p.callCount() != looks {
			t.Errorf("at once: %+v, after %d looks", r, p.callCount()-looks)
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseTurnDone || p.callCount() != looks+1 {
			t.Errorf("once it is recorded: %+v, after %d looks", r, p.callCount()-looks)
		}
		time.Sleep(idleInterval - time.Millisecond)
		synctest.Wait()
		if got := p.callCount() - looks; got != 1 {
			t.Errorf("%d looks, want the next at its own time", got)
		}

		// A look that something else asks for too early is no answer.
		time.Sleep(time.Millisecond)
		synctest.Wait()
		looks = p.callCount()
		n.Ingest(said{20, "over", "", ""}.in(t0, "s1"))
		time.Sleep(recordLag / 2)
		signal(n.kick)
		synctest.Wait()
		if got := p.callCount() - looks; got != 1 {
			t.Errorf("%d looks too early, want the one asked for", got)
		}
		time.Sleep(recordLag / 2)
		synctest.Wait()
		if got := p.callCount() - looks; got != 2 {
			t.Errorf("%d looks once it is recorded, want another", got)
		}
	})
}

// A look that a harness is due and the one that a turn's end asks for don't take
// each other's place, whichever was asked for first and whichever comes first.
func TestATurnsEndAsAHarnessIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{}
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startBeside(t, obs, holder{p}, Options{})
		looks := func(what string, after time.Duration, want int) {
			t.Helper()
			before := p.callCount()
			time.Sleep(after)
			synctest.Wait()
			if got := p.callCount() - before; got != want {
				t.Errorf("%s: %d looks, want %d", what, got, want)
			}
		}
		due := func(at time.Time) { // by a look now
			obs.mu.Lock()
			obs.due = at
			obs.mu.Unlock()
			signal(n.kick)
			synctest.Wait()
			obs.mu.Lock()
			obs.due = time.Time{}
			obs.mu.Unlock()
		}

		n.Ingest(said{0, "over", "", ""}.in(t0, "s1"))
		due(time.Now().Add(recordLag / 2))
		looks("as the harness is due", recordLag/2, 1)
		looks("once the turn's end is recorded", recordLag/2, 1)
		looks("until its own time", idleInterval-time.Millisecond, 0)

		due(time.Now().Add(recordLag / 2))
		n.Ingest(said{20, "over", "", ""}.in(t0, "s1"))
		looks("as the harness is due, a turn ended since", recordLag/2, 1)
		looks("once that turn's end is recorded", recordLag/2, 1)
	})
}

// Nor does it bring back a question the last look had, once a hook has told that
// the run goes on.
func TestATurnsEndAfterYouAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseQuestion, t0)}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		time.Sleep(5 * time.Second)
		n.Ingest(said{4, "ran", "", ""}.in(t0, "s1"))
		n.Ingest(said{5, "over", "", ""}.in(t0, "s1"))
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning {
			t.Errorf("not yet recorded: %+v", r)
		}
		p.set(pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(5*time.Second)))
		time.Sleep(recordLag)
		synctest.Wait()
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseTurnDone {
			t.Errorf("recorded: %+v", r)
		}
	})
}

// Once a turn's end is recorded, or should be, what a look has of its run counts,
// however little that is and whatever came late of the turn: nothing else would
// end what the hooks last said.
func TestATurnsEndOfARunThatCantBeRead(t *testing.T) {
	for _, tt := range []struct {
		name   string
		shown  node.Run // by the looks
		events []said
	}{
		{"unknown", pluginRun("s1", model.ActivityUnknown, "", time.Time{}), []said{{4, "ran", "", ""}, {5, "over", "", ""}}},
		{"as before the turn", pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, time.Time{}), []said{{4, "ran", "", ""}, {5, "over", "", ""}}},
		{"unknown, a call of the turn told late", pluginRun("s1", model.ActivityUnknown, "", time.Time{}), []said{{5, "over", "", ""}, {4, "ran", "", ""}}},
		{"unknown, one told as from just after", pluginRun("s1", model.ActivityUnknown, "", time.Time{}), []said{{4, "ran", "", ""}, {5, "over", "", ""}, {5.4, "ran", "", ""}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				tt.shown.ChangedAt = t0
				p := &plugin{runs: []node.Run{tt.shown}}
				n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
				time.Sleep(5 * time.Second)
				for _, e := range tt.events {
					n.Ingest(e.in(t0, "s1"))
				}
				time.Sleep(recordLag / 2)
				signal(n.kick)
				synctest.Wait()
				if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning {
					t.Errorf("by a look too early: %+v", r)
				}
				time.Sleep(recordLag / 2)
				synctest.Wait()
				if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != tt.shown.Activity {
					t.Errorf("once it should be recorded: %+v", r)
				}
				n.Ingest(said{4.5, "ran", "", ""}.in(t0, "s1"))
				if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != tt.shown.Activity {
					t.Errorf("a call of the turn told later still: %+v", r)
				}
				n.Ingest(said{6.5, "ran", "", ""}.in(t0, "s1"))
				time.Sleep(time.Hour)
				synctest.Wait()
				if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning {
					t.Errorf("another turn, an hour on: %+v", r)
				}
			})
		})
	}
}

// What you type right after such an end begins another turn: a look that was out
// then brings back no question that the end had left. Nor does the end, told late.
func TestAPromptRightAfterATurnsEnd(t *testing.T) {
	left := pluginRun("s1", model.ActivityNeedsYou, model.BecauseQuestion, time.Time{})
	ran, over, prompt := said{4, "ran", "", ""}, said{5, "over", "", ""}, said{6.2, "started", "", ""}
	for _, tt := range []struct {
		events []said
		then   node.Run // by the look that is out
	}{
		{[]said{ran, over, prompt}, left},
		{[]said{prompt, over}, left},
		{[]said{ran, over, {5.4, "started", "", ""}}, pluginRun("s1", model.ActivityUnknown, "", time.Time{})},
	} {
		synctest.Test(t, func(t *testing.T) {
			t0 := time.Now()
			p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseQuestion, t0)}}
			n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
			time.Sleep(5 * time.Second)
			for _, e := range tt.events {
				n.Ingest(e.in(t0, "s1"))
			}
			tt.then.ChangedAt = t0.Add(5 * time.Second)
			p.set(tt.then)
			for range 2 {
				time.Sleep(recordLag)
				synctest.Wait()
				if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning {
					t.Errorf("%v: %+v", tt.events, r)
				}
				time.Sleep(time.Minute)
			}
		})
	}
}

// ownRun is a run of session s1 in a process of its own.
func ownRun(pid int, started time.Time) node.Run {
	r := pluginRun("s1", model.ActivityRunning, "", started)
	r.PID, r.StartedAt, r.Pane = pid, started, node.Pane{}
	r.Key, r.Detail = node.ProcessKey(pid, started), "recorded"
	return r
}

// beginner is a holder whose hooks say when a session begins and ends.
type beginner struct{ holder }

func (b beginner) Interpret(e model.HookEvent) harness.Signal {
	switch e.Event {
	case "begin":
		return harness.Signal{Event: harness.EventBegin, Conversation: true}
	case "end":
		return harness.Signal{Exit: model.ExitOnPurpose}
	}
	return b.holder.Interpret(e)
}

// A session you quit and resume at once goes on in another run, whose requests
// are its own: whether a poll noticed the end before they came, after, or never
// until then, and whether or not the first run said it ended.
func TestARequestOfASessionResumedAtOnce(t *testing.T) {
	for _, tt := range []struct {
		name        string
		said, polls bool // it said it ended; a poll ran between the end and the resume
	}{
		{"it said so, and a poll noticed", true, true},
		{"a poll noticed", false, true},
		{"it said so", true, false},
		{"neither", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				t0 := time.Now()
				p := &plugin{runs: []node.Run{ownRun(100, t0)}}
				n := startBeside(t, &fakeObserver{}, beginner{holder{p}}, Options{})
				event := func(name string) {
					e := pluginEvent(name, name, "s1", time.Now())
					e.Tool, e.Wants = "Bash", "ls"
					n.Ingest(e)
				}
				time.Sleep(time.Second)
				if tt.said {
					event("end")
					synctest.Wait() // the look it has made still finds the run
				}
				p.set()
				if tt.polls {
					poll(t, n)
				}
				time.Sleep(time.Second)
				next := ownRun(200, time.Now())
				time.Sleep(time.Second)
				event("begin")
				time.Sleep(time.Second)
				event("ask")
				p.set(next)
				for range 3 {
					poll(t, n)
					if r := runOf(t, n.Snapshot(), next.Key); r.Detail != "approve ls" || r.Because != model.BecauseApproval {
						t.Errorf("resumed: %+v", r)
					}
				}
				if s := n.Snapshot(); slices.ContainsFunc(s.Runs, func(r node.Run) bool { return r.PID == 100 }) || s.Exits[next.Key] != "" || s.Health.Harness(pluginID).Hooks.Unmatched != (model.UnmatchedHooks{}) {
					t.Errorf("runs %+v, exits %v, unmatched %+v", s.Runs, s.Exits, s.Health.Harness(pluginID).Hooks.Unmatched)
				}
			})
		})
	}
}

// What a run heard is no loss when it ends, whether or not its session goes on;
// what comes late from before it ended is, and never reaches the next run.
func TestLateEventsOfASessionResumed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{ownRun(100, t0)}}
		n := startBeside(t, &fakeObserver{}, beginner{holder{p}}, Options{})
		unmatched := func(when string, want model.UnmatchedHooks) {
			t.Helper()
			if u := n.Snapshot().Health.Harness(pluginID).Hooks.Unmatched; u != want {
				t.Errorf("%s: unmatched %+v, want %+v", when, u, want)
			}
		}
		time.Sleep(time.Second)
		n.Ingest(pluginEvent("b1", "begin", "s1", time.Now()))
		n.Ingest(pluginEvent("a1", "ask", "s1", time.Now()))
		p.set()
		poll(t, n)
		time.Sleep(claimWithin)
		poll(t, n)
		unmatched("killed after its first request", model.UnmatchedHooks{})

		n.Ingest(pluginEvent("a2", "ask", "s1", t0))
		n.Ingest(pluginEvent("x1", "end", "s1", time.Now()))
		unmatched("late ones", model.UnmatchedHooks{AfterEnd: 2})
		next := ownRun(200, time.Now())
		p.set(next)
		poll(t, n)
		if s := n.Snapshot(); runOf(t, s, next.Key).Detail != "recorded" || s.Exits[next.Key] != "" {
			t.Errorf("the next run took them: %+v, exits %v", s.Runs, s.Exits)
		}
	})
}

// Claude's events go by session only where the hook's walk stopped short; then
// one of a session resumed since waits for its run too.
func TestAShortWalksEventOfAClaudeResumedAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		n := startWith(t, obs, Options{})
		obs.setRuns()
		poll(t, n)
		time.Sleep(time.Second)
		ask := hookEvent("e1", claude.HookPermissionRequest, time.Now())
		ask.Tool, ask.Ancestry = "Bash", []string{orphanKey}
		n.Ingest(ask)
		late := hookEvent("e2", claude.HookStop, t0)
		late.Ancestry = nil
		n.Ingest(late)
		if u := unmatched(n); u != (model.UnmatchedHooks{AfterEnd: 1}) {
			t.Errorf("unmatched %+v", u)
		}
		resumed := busyRun(t0)
		resumed.Key, resumed.PID, resumed.StartedAt = "pid:4343:5000000", 4343, time.UnixMicro(5000000)
		obs.setRuns(resumed)
		poll(t, n)
		if r := only(t, n); r.Pending.Tool != "Bash" || unmatched(n) != (model.UnmatchedHooks{AfterEnd: 1}) {
			t.Errorf("resumed: %+v, unmatched %+v", r, unmatched(n))
		}
	})
}

// A node that stops leaves the requests still open for the next, by tool alone,
// which shows them until their own thread goes on; those settled are left out,
// and a harness that holds none leaves nothing.
func TestRequestsOutliveTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		spool := filepath.Join(t.TempDir(), "hooks.jsonl")
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		begin := func(h harness.Harness) (*Node, func()) {
			n := New(harness.NewRegistry(&fakeObserver{}, h), Options{Spool: spool, Log: slog.New(slog.DiscardHandler)})
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = n.Run(ctx)
			}()
			synctest.Wait()
			return n, func() { cancel(); <-done }
		}
		shows := func(n *Node, want string) {
			t.Helper()
			if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Detail != want {
				t.Errorf("shows %q, want %q", r.Detail, want)
			}
		}
		n, stop := begin(holder{p})
		n.Ingest(said{1, "ask", "", "git push"}.in(t0, "s1"))
		n.Ingest(said{2, "ask", "a", "make"}.in(t0, "s1"))
		n.Ingest(said{3, "ask", "b", "ls"}.in(t0, "s1"))
		n.Ingest(said{4, "ran", "b", "ls"}.in(t0, "s1"))
		n.Ingest(said{5, "ask", "", "of no run yet"}.in(t0, "s2"))
		n.Ingest(said{5, "ask", "", "and settled"}.in(t0, "s3"))
		n.Ingest(said{6, "ran", "", "and settled"}.in(t0, "s3"))
		n.Ingest(said{9, "stop", "", ""}.in(t0, "s4"))
		n.Ingest(said{8, "ask", "", "and told late"}.in(t0, "s4"))
		shows(n, "approve git push")
		asked := runOf(t, n.Snapshot(), "plugin:s1").Pending
		stop()
		if b, err := os.ReadFile(spool); err != nil || strings.Count(string(b), "\n") != 3 || strings.Contains(string(b), `"wants"`) {
			t.Fatalf("left %q, %v", b, err)
		}

		n, stop = begin(holder{p})
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseApproval || r.Pending.Tool != "Bash" || r.Pending.ID != asked.ID || asked.ID == "" || !r.Pending.Since.Equal(asked.Since) {
			t.Errorf("after a restart: %+v; want %s, asked at %s", r, asked.ID, asked.Since)
		}
		n.Ingest(said{6, "ran", "", "git push"}.in(t0, "s1"))
		n.Ingest(said{7, "on", "", ""}.in(t0, "s1"))
		n.Ingest(said{8, "on", "b", ""}.in(t0, "s1"))
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseApproval {
			t.Errorf("the subagent's, once the root went on: %+v", r)
		}
		n.Ingest(said{9, "on", "a", ""}.in(t0, "s1"))
		shows(n, "busy")
		stop()

		n, stop = begin(p)
		n.Ingest(pluginEvent("q1", "asked", "s1", time.Now()))
		stop()
		if _, err := os.Stat(spool); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a harness that holds none left some: %v", err)
		}
	})
}

// A request waits for its run for as long as the harness can't see all of its,
// unless an event of its thread's, which waits for less, has settled it.
func TestARequestWaitsForARunUnseen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{unseen: true, shown: map[string]bool{"s1": true, "s2": true}}
		n := startBeside(t, &fakeObserver{}, holder{p}, Options{})
		n.Ingest(said{0, "started", "", ""}.in(t0, "s1"))
		n.Ingest(said{1, "ask", "", "ls"}.in(t0, "s1"))
		n.Ingest(said{1, "ask", "", "pwd"}.in(t0, "s2"))
		n.Ingest(said{2, "ask", "a", "make"}.in(t0, "s2"))
		n.Ingest(said{5, "on", "", ""}.in(t0, "s2"))
		time.Sleep(4 * claimWithin)
		poll(t, n)
		if h := n.Snapshot().Health.Harness(pluginID); !h.Unseen || h.Hooks.Unmatched != (model.UnmatchedHooks{UnknownSession: 2}) {
			t.Errorf("health %+v", h)
		}
		p.mu.Lock()
		p.unseen = false
		p.mu.Unlock()
		p.set(pluginRun("s1", model.ActivityRunning, "", t0), pluginRun("s2", model.ActivityRunning, "", t0))
		poll(t, n)
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Detail != "approve ls" {
			t.Errorf("seen: %+v", r)
		}
		if r := runOf(t, n.Snapshot(), "plugin:s2"); r.Detail != "approve make" {
			t.Errorf("seen, the root's settled and its subagent's not: %+v", r)
		}
	})
}
