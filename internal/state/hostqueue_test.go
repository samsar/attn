package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// codexBox is the box answering, its node running Claude and Codex, attn's hooks
// in both.
func codexBox() node.Host {
	both := []string{"claude", model.HarnessCodex}
	return node.Host{Answering: true, Harnesses: both, Hooked: both, Queues: []string{model.HarnessCodex}}
}

// codexOnBox is a Codex attn hosts on the box, its turn done.
func codexOnBox() node.Run {
	r := hosted(withSession(boxRun("pid:9:9", model.ActivityNeedsYou, model.BecauseTurnDone), codexThread), "box/r-000000000009")
	r.Harness, r.Terminal, r.TTY = model.HarnessCodex, "", ""
	return r
}

// claudeOnBox is a Claude attn hosts on the box, its turn done.
func claudeOnBox() node.Run {
	r := hosted(withSession(boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), "session-box"), "box/r-000000000007")
	r.Terminal, r.TTY = "", ""
	return r
}

// readAt is codexBox, its view read at at.
func readAt(at time.Time) node.Host {
	box := codexBox()
	box.ReadAt = at
	return box
}

// withBox is a snapshot of runs with the box as box says, in which the reply sent
// under id, if any, ended so, by the box's own clock at at.
func withBox(box node.Host, id string, how node.ReplyOutcome, at time.Time, runs ...node.Run) node.Snapshot {
	s := onBox(box, runs...)
	s.Health = codexObserved
	if id != "" {
		end := node.ReplyEnd{ID: id, How: how}
		if how == node.ReplyTaken {
			end.TakenAt = at
		}
		s.Replies = map[string][]node.ReplyEnd{codexOnBox().Key: {{ID: "o-0123456789ab", How: node.ReplyNotTaken}, end}}
	}
	return s
}

// boxWords are what a reply to an agent on the box says.
const boxWords = "the secret answer"

// replyOnBox begins a reply to the agent of the run key on the box.
func (f *fixture) replyOnBox(key string, now time.Time) (Begun, error) {
	f.t.Helper()
	a, ok := f.agentByID(AgentID("box", key))
	if !ok {
		f.t.Fatalf("no agent of %s", key)
	}
	return f.BeginReply(a.ID, model.ReplyRequest{Text: boxWords, Turn: a.Turn}, nextKey(), now)
}

// A Codex on a host takes a reply where one here does, and where it doesn't, says
// why in words that fit its host; Claude beside it goes by its own.
func TestWhereAHostsQueueTakesAReply(t *testing.T) {
	const how = " (they are how Codex says it took a reply)"
	asks := model.Pending{ID: "p-1", Kind: model.PendingQuestion, Tool: "ask", Since: t0, AfterTurn: true}
	unhooked := func(stand model.Hooks) func(*node.Run, *node.Host) {
		return func(_ *node.Run, box *node.Host) {
			box.Hooked = []string{"claude"}
			if stand != (model.Hooks{}) {
				box.Unhooked = map[string]model.Hooks{model.HarnessCodex: stand}
			}
		}
	}
	for _, tt := range []struct {
		name   string
		change func(*node.Run, *node.Host)
		why    string
	}{
		{"its turn done", nil, ""},
		{"a terminal showing it", func(r *node.Run, _ *node.Host) { r.Attached = true }, ""},
		{"a question its turn left", func(r *node.Run, _ *node.Host) { r.Because, r.Pending = model.BecauseQuestion, asks }, ""},
		{"working", func(r *node.Run, _ *node.Host) { r.Activity, r.Because = model.ActivityRunning, "" }, "it's working: reply once its turn has ended"},
		{"attn's hooks not in it", unhooked(model.Hooks{}),
			"attn's hooks aren't in Codex's hooks.json on box, and they are how Codex says it took a reply: attn host add box --hooks puts them there"},
		{"attn's hooks not trusted", unhooked(model.Hooks{Waiting: "trust them as a Codex agent opens there, or in its /hooks"}),
			"on box, attn's hooks in it wait for you: trust them as a Codex agent opens there, or in its /hooks" + how},
		{"attn's hooks not told of", unhooked(model.Hooks{Unsure: "there is no codex on the login PATH to ask whether it runs them"}),
			"on box, attn's hooks are in it, but there is no codex on the login PATH to ask whether it runs them" + how},
		{"an attn there that knows no queue", func(_ *node.Run, box *node.Host) { box.Queues = nil },
			"the attn on box is older than this machine's, and doesn't know Codex's queue: attn host add box again upgrades it"},
		{"on Codex's daemon there", func(r *node.Run, _ *node.Host) { r.Key, r.PID, r.RunID = "box/codex:"+codexThread, 0, "" },
			"Codex's daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux"},
		{"in a terminal of yours there", func(r *node.Run, _ *node.Host) { r.RunID = "" },
			"it runs in a terminal of yours, which attn doesn't type into: attn replies only to the agents it started (attn new)"},
	} {
		f, r, box := codexFixture(t), codexOnBox(), codexBox()
		if tt.change != nil {
			tt.change(&r, &box)
		}
		claude := claudeOnBox()
		f.Apply(withBox(box, "", "", t0, r, claude), t0)
		_, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if tt.why == "" && err != nil || tt.why != "" && (!errors.Is(err, ErrCantReply) || err.Error() != tt.why) {
			t.Errorf("%s: %v\nwant %q", tt.name, err, tt.why)
		}
		if _, err := f.replyOnBox(claude.Key, t0.Add(time.Second)); err != nil {
			t.Errorf("%s, Claude there: %v", tt.name, err)
		}
	}
}

// Out of reach, its host is what a reply is refused for, by its machine's words
// where that sleeps.
func TestAReplyToAHostOutOfReach(t *testing.T) {
	dropped := t0.Add(time.Minute)
	asleep := boxMachine(model.MachineAsleep, dropped)
	asleep.Why = "exe says box is asleep: attn host wake box"
	for name, tt := range map[string]struct {
		box node.Host
		why string
	}{
		"offline": {notAnsweringSince(dropped), "box isn't answering, so attn can't reach its Codex: reply once it does (offline since " +
			dropped.Local().Format(time.TimeOnly) + " (docker exited (exit status 1): no such container))"},
		"asleep": {asleep, asleep.Why},
	} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		f.Apply(withBox(tt.box, "", "", t0), dropped)
		if _, err := f.replyOnBox(r.Key, dropped.Add(time.Second)); !errors.Is(err, ErrCantReply) || err.Error() != tt.why {
			t.Errorf("%s: %v\nwant %q", name, err, tt.why)
		}
	}
}

// How a reply on a host ended is known by its id, and dated by this Mac's clock,
// whatever the host's says; another with its words, sent before, is no part of it.
func TestAHostsReplyEndsWhateverItsClock(t *testing.T) {
	for _, skew := range []time.Duration{-10 * time.Minute, -time.Second, 0, 10 * time.Minute} {
		f, r := codexFixture(t), codexOnBox()
		r.ChangedAt = t0.Add(skew - time.Minute)
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		hows := []node.ReplyOutcome{node.ReplyTaken, node.ReplyNotTaken, node.ReplyTaken}
		ids := make([]string, 0, len(hows))
		for i, how := range hows {
			at := t0.Add(time.Duration(i) * time.Minute)
			b, err := f.replyOnBox(r.Key, at.Add(time.Second))
			if err != nil {
				t.Fatalf("%v, reply %d: %v", skew, i, err)
			}
			if op, err := f.ReplyTyped(b.Op.ID, nil, at.Add(2*time.Second)); err != nil || op.State != model.OperationSent {
				t.Fatalf("%v, reply %d: %+v, %v", skew, i, op, err)
			}
			// The ends of those before it are still told.
			look := withBox(codexBox(), "", "", t0, r)
			look.Replies = map[string][]node.ReplyEnd{r.Key: nil}
			for _, id := range ids {
				look.Replies[r.Key] = append(look.Replies[r.Key], node.ReplyEnd{ID: id, How: node.ReplyTaken, TakenAt: at.Add(skew)})
			}
			f.Apply(look, at.Add(3*time.Second))
			if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationSent {
				t.Errorf("%v, reply %d, before its end: %+v, %v", skew, i, op, err)
			}
			f.Apply(withBox(codexBox(), b.Op.ID, how, at.Add(skew+10*time.Second), r), at.Add(11*time.Second))
			want := model.OperationDelivered
			if how != node.ReplyTaken {
				want = model.OperationFailed
			}
			if op, err := f.Operation(b.Op.ID); err != nil || op.State != want || !op.EndedAt.Equal(at.Add(11*time.Second)) {
				t.Errorf("%v, reply %d: %+v, %v; want it %s", skew, i, op, err, want)
			}
			ids = append(ids, b.Op.ID)
		}
	}
}

// A reply whose host stops answering waits on, saying so, whichever daemon asks,
// and ends as the host's node says once it answers; one that never says, a host
// away for a day, and one that config.yaml no longer names, leave it unconfirmed.
// None of it is so for one typed.
func TestAReplyWaitsForItsHost(t *testing.T) {
	const waits = "box stopped answering: its attn takes the reply back if Codex doesn't take it in 30s, and says which once box answers"
	unheard := codexs(whyUnheard)
	for _, tt := range []struct {
		name    string
		restart bool
		// away is how long the box doesn't answer; then is what it says once it
		// does, "" for nothing.
		away  time.Duration
		then  node.ReplyOutcome
		state model.OperationState
		why   string
	}{
		{"taken meanwhile", false, time.Hour, node.ReplyTaken, model.OperationDelivered, ""},
		{"taken back meanwhile", false, time.Hour, node.ReplyNotTaken, model.OperationFailed, codexs(whyNotTaken)},
		{"another daemon since", true, time.Hour, node.ReplyTaken, model.OperationDelivered, ""},
		{"never told of", false, time.Hour, "", model.OperationUnconfirmed, unheard},
	} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.ReplyTyped(b.Op.ID, fmt.Errorf("%w: its answer was lost", node.ErrMaybeTyped), t0.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		now := t0.Add(5 * time.Second)
		if tt.restart {
			f.began = now
			f.restart()
		}
		for end := now.Add(tt.away); now.Before(end); now = now.Add(queuedWait / 2) {
			f.Apply(withBox(notAnsweringSince(t0.Add(5*time.Second)), "", "", t0), now)
			f.Expire(now)
			if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationSent || op.Detail != waits {
				t.Fatalf("%s, %v away: %+v, %v", tt.name, now.Sub(t0), op, err)
			}
		}
		id := b.Op.ID
		if tt.then == "" {
			id = ""
		}
		f.Apply(withBox(codexBox(), id, tt.then, t0.Add(8*time.Second), r), now)
		op, err := f.Operation(b.Op.ID)
		if tt.then == "" {
			if err != nil || op.State != model.OperationSent || op.Detail != "" || f.Expire(now.Add(queuedWait/2-time.Second)) {
				t.Errorf("%s, as it answers: %+v, %v", tt.name, op, err)
			}
			f.Expire(op.Deadline)
			op, err = f.Operation(b.Op.ID)
		}
		if err != nil || op.State != tt.state || op.Detail != tt.why {
			t.Errorf("%s: %+v, %v; want it %s, %q", tt.name, op, err, tt.state, tt.why)
		}
		events := f.rec.eventsOf(op.Agent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed)
		if len(events) != 1 || f.inFlight(op.Agent) {
			t.Errorf("%s: %d events of its end, in flight %v", tt.name, len(events), f.inFlight(op.Agent))
		}
	}

	for name, box := range map[string]*node.Host{"a day on": new(notAnsweringSince(t0)), "no longer in config.yaml": nil} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		now := t0.Add(awayWait + time.Minute)
		look := withBox(node.Host{}, "", "", t0)
		if look.Hosts = nil; box != nil {
			look = withBox(*box, "", "", t0)
		} else {
			now = t0.Add(queuedWait + time.Minute)
		}
		f.Apply(look, now)
		f.Expire(now)
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationUnconfirmed || op.Detail != unheard {
			t.Errorf("%s: %+v, %v", name, op, err)
		}
	}

	// One typed to Claude waits for no host: nothing there takes it back, so it
	// ends in its own time and words.
	for _, tt := range []struct {
		name    string
		text    string
		command bool
		restart bool
		why     string
	}{
		{"typed, the connection dropped", boxWords, false, false, claudes(whyTimedOut)},
		{"typed, another daemon since", boxWords, false, true, claudes(whyTimedOut)},
		{"a command, the connection dropped", "/compact", true, false, claudes(whyCommand)},
		{"a command, another daemon since", "/compact", true, true, claudes(whyCommand)},
	} {
		f, r := codexFixture(t), claudeOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		a, _ := f.agentByID(boxed("pid:7:7"))
		b, err := f.BeginReply(a.ID, model.ReplyRequest{Text: tt.text, Turn: a.Turn, Command: tt.command}, nextKey(), t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		sent, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second))
		if err != nil || !sent.Deadline.Equal(t0.Add(2*time.Second+ReplyWait)) {
			t.Fatalf("%s: %+v, %v", tt.name, sent, err)
		}
		if tt.restart {
			f.began = t0.Add(5 * time.Second)
			f.restart()
		}
		gone := withBox(notAnsweringSince(t0.Add(5*time.Second)), "", "", t0)
		f.Apply(gone, t0.Add(6*time.Second))
		f.Expire(sent.Deadline.Add(-time.Second))
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationSent || op.Detail != "" || !op.Deadline.Equal(sent.Deadline) {
			t.Errorf("%s, in its time: %+v, %v", tt.name, op, err)
		}
		f.Expire(sent.Deadline)
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationUnconfirmed || op.Detail != tt.why || f.inFlight(a.ID) {
			t.Errorf("%s: %+v, %v; want it unconfirmed, %q", tt.name, op, err, tt.why)
		}
	}
}

// A wait for a reply to end that runs out says what the reply waits for by then,
// not what it did as the wait began: the box lost meanwhile, or back.
func TestAWaitSaysWhatAReplyWaitsForNow(t *testing.T) {
	f, r := codexFixture(t), codexOnBox()
	answers := withBox(codexBox(), "", "", t0, r)
	f.Apply(answers, t0)
	b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		looks node.Snapshot
		want  string
	}{
		{withBox(notAnsweringSince(t0.Add(3*time.Second)), "", "", t0), fmt.Sprintf(waitsHost, "box", "Codex")},
		{answers, ""},
	} {
		ctx := &endsAsAsked{Context: t.Context(), meanwhile: func() { f.Apply(tt.looks, t0.Add(4*time.Second)) }}
		if op, err := f.WaitOperation(ctx, b.Op.ID); err != nil || op.State != model.OperationSent || op.Detail != tt.want {
			t.Errorf("%+v, %v; want it to wait, saying %q", op, err, tt.want)
		}
	}
}

// endsAsAsked is a context that ends as one waits for it to, meanwhile having
// happened by then.
type endsAsAsked struct {
	context.Context
	meanwhile func()
}

func (c *endsAsAsked) Done() <-chan struct{} {
	c.meanwhile()
	done := make(chan struct{})
	close(done)
	return done
}

// A host lost while this Mac slept reads as answering, by a view as old as the
// sleep, until its dead stream is noticed: a reply on its queue doesn't end for
// what that view never said. One whose host is read again, and says nothing of it,
// ends.
func TestAReplyWaitsForAViewReadSince(t *testing.T) {
	const slept = time.Hour
	for _, tt := range []struct {
		name string
		// then is what the host shows once the Mac woke at now.
		then  func(f *fixture, op string, now time.Time)
		state model.OperationState
		why   string
	}{
		{"its stream found dead, then taken", func(f *fixture, op string, now time.Time) {
			f.Apply(withBox(notAnsweringSince(now.Add(20*time.Second)), "", "", t0), now.Add(20*time.Second))
			f.Expire(now.Add(time.Minute))
			f.Apply(withBox(readAt(now.Add(2*time.Minute)), op, node.ReplyTaken, t0.Add(20*time.Second), codexOnBox()), now.Add(2*time.Minute))
		}, model.OperationDelivered, ""},
		{"noticed late, then taken back", func(f *fixture, op string, now time.Time) {
			f.Expire(now.Add(unreadWait))
			f.Apply(withBox(readAt(now.Add(40*time.Second)), op, node.ReplyNotTaken, t0, codexOnBox()), now.Add(40*time.Second))
		}, model.OperationFailed, codexs(whyNotTaken)},
		{"read again, and never told of", func(f *fixture, _ string, now time.Time) {
			f.Apply(withBox(readAt(now.Add(10*time.Second)), "", "", t0, codexOnBox()), now.Add(10*time.Second))
			f.Expire(now.Add(unreadWait))
		}, model.OperationUnconfirmed, codexs(whyUnheard)},
	} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(readAt(t0), "", "", t0, r), t0)
		b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
		f.Apply(withBox(readAt(t0.Add(15*time.Second)), "", "", t0, r), t0.Add(15*time.Second))
		now := t0.Add(slept)
		f.Expire(now)
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationSent || op.Detail != "" || !op.Deadline.After(now) {
			t.Errorf("%s, as the Mac wakes: %+v, %v", tt.name, op, err)
		}
		tt.then(f, b.Op.ID, now)
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != tt.state || op.Detail != tt.why || f.inFlight(op.Agent) {
			t.Errorf("%s: %+v, %v; want it %s, %q", tt.name, op, err, tt.state, tt.why)
		}
	}

	// Awake, a host read as often as one is leaves its reply no longer than its
	// deadline.
	f, r := codexFixture(t), codexOnBox()
	f.Apply(withBox(readAt(t0), "", "", t0, r), t0)
	b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	last := sent.Deadline.Add(-20 * time.Second)
	f.Apply(withBox(readAt(last), "", "", t0, r), last)
	f.Expire(sent.Deadline)
	if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationUnconfirmed || op.Detail != codexs(whyUnheard) {
		t.Errorf("awake: %+v, %v", op, err)
	}
}

// What a host's node refuses fails, nothing sent, in words that name the host.
func TestAReplyRefusedByAHostsNode(t *testing.T) {
	for _, tt := range []struct {
		err error
		why string
	}{
		{node.ErrSignedOut, "Codex on box isn't signed in: attn host signin box --harness codex signs it in, then send it again"},
		{fmt.Errorf("%w: box offline since 14:02:33 (it stopped answering)", node.ErrNotAnswering),
			"nothing was sent: " + node.ErrNotAnswering.Error() + ": box offline since 14:02:33 (it stopped answering)"},
		{errors.New("there is no codex on the login PATH"), "attn couldn't put it on Codex's queue on box: there is no codex on the login PATH"},
		{node.ErrHeld, codexs(whyHeld)},
	} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if op, err := f.ReplyTyped(b.Op.ID, tt.err, t0.Add(2*time.Second)); err != nil || op.State != model.OperationFailed || op.Detail != tt.why {
			t.Errorf("%v: %+v, %v\nwant %q", tt.err, op, err, tt.why)
		}
		if strings.Contains(f.logs.String(), boxWords) {
			t.Errorf("%v: the log holds the reply's words:\n%s", tt.err, f.logs.String())
		}
	}
}

// The node's word that it never sent a reply waits for the answer that says why;
// with that answer lost, it is what you are told.
func TestAReplyNeverSentByAHostsNode(t *testing.T) {
	for _, tt := range []struct {
		err error
		why string
	}{
		{node.ErrHeld, codexs(whyHeld)},
		{fmt.Errorf("%w: its answer was lost", node.ErrMaybeTyped), codexs(whyUnsent)},
	} {
		f, r := codexFixture(t), codexOnBox()
		f.Apply(withBox(codexBox(), "", "", t0, r), t0)
		b, err := f.replyOnBox(r.Key, t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		unsent := withBox(codexBox(), b.Op.ID, node.ReplyUnsent, t0, r)
		f.Apply(unsent, t0.Add(2*time.Second))
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationTyping {
			t.Errorf("%v, before the answer: %+v, %v", tt.err, op, err)
		}
		if _, err := f.ReplyTyped(b.Op.ID, tt.err, t0.Add(3*time.Second)); err != nil {
			t.Fatal(err)
		}
		f.Apply(unsent, t0.Add(4*time.Second))
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != tt.why {
			t.Errorf("%v: %+v, %v\nwant %q", tt.err, op, err, tt.why)
		}
	}
}
