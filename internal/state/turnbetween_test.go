package state

import (
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// atTurn is r, its newest turn begun at at.
func atTurn(r node.Run, at time.Time) node.Run { r.TurnAt = at; return r }

// done is the hosted run at its prompt since ended, after the turn it began at began,
// zero for a node that doesn't say.
func done(began, ended time.Time) node.Run { return withHint(atTurn(atPromptRun(), began), ended) }

// A turn that began and ended between two looks is told as one that a look saw: in the
// events, as unread and by its time, to an agent you put away and to a reply bound to
// the turn before. What only looks like one isn't.
func TestATurnBetweenTwoLooks(t *testing.T) {
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	idle := done(at(-60), at(-50))
	unknown := run(replyRun, model.ActivityUnknown, "")
	for _, tt := range []struct {
		name  string
		looks []node.Run // 15 s apart, the first at t0
		want  []string
		since time.Time
	}{
		{"one", []node.Run{idle, done(at(5), at(6))}, []string{"running ", "needs_you turn_done"}, at(6)},
		{"one, that nothing says the end of", []node.Run{idle, done(at(5), time.Time{})}, []string{"running ", "needs_you turn_done"}, at(15)},
		{"one, told once", []node.Run{idle, done(at(5), at(6)), done(at(5), at(6)), done(at(5), at(7))}, []string{"running ", "needs_you turn_done"}, at(6)},
		{"one after another", []node.Run{idle, done(at(5), at(6)), done(at(20), at(21))}, []string{"running ", "needs_you turn_done", "running ", "needs_you turn_done"}, at(21)},
		{"the first", []node.Run{done(time.Time{}, at(-50)), done(at(5), at(6))}, []string{"running ", "needs_you turn_done"}, at(6)},
		{"one that failed", []node.Run{idle, withBecause(done(at(5), at(6)), model.BecauseError)}, []string{"running ", "needs_you error"}, at(6)},
		{"one a look saw", []node.Run{idle, atTurn(hosted(run(replyRun, model.ActivityRunning, ""), replyRunID), at(5)), done(at(5), at(16))}, []string{"running ", "needs_you turn_done"}, at(16)},
		{"one before a look that couldn't tell", []node.Run{idle, atTurn(hosted(unknown, replyRunID), at(5)), done(at(5), at(6))}, []string{"unknown ", "running ", "needs_you turn_done"}, at(30)},
		{"none", []node.Run{idle, idle}, []string{}, at(-50)},
		{"an old one, told of late", []node.Run{done(time.Time{}, at(-50)), idle}, []string{}, at(-50)},
		{"none, back in an older conversation", []node.Run{idle, done(at(-90), at(-80)), done(time.Time{}, at(-80)), idle}, []string{}, at(-50)},
		{"a harness that doesn't say", []node.Run{done(time.Time{}, at(-50)), done(time.Time{}, at(6))}, []string{}, at(-50)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			var turn string
			for i, r := range tt.looks {
				now := at(15 * i)
				f.Apply(withReplyHooks(snapshot(r)), now)
				if i > 0 {
					continue
				}
				turn = f.agent(replyRun).Turn
				f.act(replyRun, model.ActionPark, model.ActionRequest{}, at(1))
				f.act(replyRun, model.ActionSeen, model.ActionRequest{}, at(1))
			}
			a := f.agent(replyRun)
			if got, _ := f.activities(a.ID); !slices.Equal(got, tt.want) {
				t.Errorf("events %q, want %q", got, tt.want)
			}
			news, intent := len(tt.want) > 0, model.IntentPaused
			if news {
				intent = model.IntentActive
			}
			if a.Unread != news || a.Intent != intent {
				t.Errorf("unread %v and %s, want %v and %s", a.Unread, a.Intent, news, intent)
			}
			if since := f.agents[a.ID].since; !since.Equal(tt.since) {
				t.Errorf("since %v, want %v", since, tt.since)
			}
			if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "go on", Turn: turn}, nextKey(), at(60)); (err != nil) != news {
				t.Errorf("a reply bound to the turn before: %v; want it refused: %v", err, news)
			}
		})
	}
}

func withBecause(r node.Run, b model.Because) node.Run { r.Because = b; return r }

// A turn from before you put its agent away leaves it there, though attn hears of it after.
func TestATurnFromBeforeYouParked(t *testing.T) {
	f := newFixture(t)
	f.Apply(withReplyHooks(snapshot(done(t0.Add(-time.Minute), t0.Add(-50*time.Second)))), t0)
	f.act(replyRun, model.ActionPark, model.ActionRequest{}, t0.Add(10*time.Second))
	f.Apply(withReplyHooks(snapshot(done(t0.Add(5*time.Second), t0.Add(6*time.Second)))), t0.Add(15*time.Second))
	if a := f.agent(replyRun); a.Intent != model.IntentPaused || !a.Unread {
		t.Errorf("%s, unread %v; want it parked, and unread", a.Intent, a.Unread)
	}
}

// A daemon that starts, and a conversation resumed in another process, know of no turn
// before, so what the first look says of the newest is no news; the next turn is.
func TestTheTurnOfAFirstLook(t *testing.T) {
	was := done(t0.Add(-time.Minute), t0.Add(-50*time.Second))
	other := withHint(hosted(withSession(run("pid:200:1", model.ActivityNeedsYou, model.BecauseTurnDone), was.Conversation.SessionID), replyRunID), was.ChangedAt)
	for _, tt := range []struct {
		name    string
		restart bool
		first   node.Run
	}{
		{"the daemon starts anew", true, was},
		{"it starts anew, and its first look can't tell", true, hosted(run(replyRun, model.ActivityUnknown, ""), replyRunID)},
		{"resumed", false, other},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(withReplyHooks(snapshot(was)), t0)
			if tt.restart {
				f.restartAt(t0.Add(time.Second))
			}
			ran := func() (n int) {
				doing, _ := f.activities(AgentID("local", replyRun))
				for _, d := range doing {
					if d == "running " {
						n++
					}
				}
				return n
			}
			f.Apply(withReplyHooks(snapshot(tt.first)), t0.Add(15*time.Second))
			again := tt.first
			again.Activity, again.Because, again.Detail, again.ChangedAt, again.TurnAt = was.Activity, was.Because, was.Detail, was.ChangedAt, was.TurnAt
			f.Apply(withReplyHooks(snapshot(again)), t0.Add(30*time.Second))
			if n := ran(); n != 0 {
				t.Errorf("%d turns told, want none", n)
			}
			f.Apply(withReplyHooks(snapshot(withHint(atTurn(again, t0.Add(40*time.Second)), t0.Add(41*time.Second)))), t0.Add(45*time.Second))
			if n := ran(); n != 1 {
				t.Errorf("%d turns told after the next, want 1", n)
			}
			if started := f.rec.eventsOf(AgentID("local", replyRun), store.EventRunStarted); (len(started) == 1) != !tt.restart {
				t.Errorf("runs started: %+v", started)
			}
		})
	}
}

// On a host it is told once: by the host's log, and not again by what the host shows next. A
// node that says for the first time when a turn began, as after an upgrade, tells of none.
func TestATurnBetweenTwoLooksOnAHost(t *testing.T) {
	f := newFixture(t)
	idle := func(began, ended time.Duration) node.Run {
		r := withHint(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(ended))
		if began != 0 {
			r.TurnAt = t0.Add(began)
		}
		return r
	}
	f.Apply(onBoxAt(1, idle(0, -50*time.Second)), t0)
	f.take(boxRecord(2, t0.Add(10*time.Second), idle(-time.Minute, -50*time.Second)), t0.Add(10*time.Second))
	f.take(boxRecord(3, t0.Add(21*time.Second), idle(20*time.Second, 21*time.Second)), t0.Add(30*time.Second))
	f.Apply(onBoxAt(3, idle(20*time.Second, 21*time.Second)), t0.Add(31*time.Second))
	if got, _ := f.activities(boxed("pid:7:7")); !slices.Equal(got, []string{"running ", "needs_you turn_done"}) {
		t.Errorf("%q, want one turn", got)
	}
}
