package state

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

const (
	queueRun   = "pid:900:1"
	queueRunID = "r-000000000001"
	codexSaid  = "Codex's conversation goes on"
)

func codexs(why string) string { return fmt.Sprintf(why, "Codex") }

// queueFixture follows a Codex attn hosts, its turn done, as change has it.
func queueFixture(t *testing.T, change func(*node.Run)) (*fixture, node.Run) {
	t.Helper()
	f := codexFixture(t)
	r := hostedCodex(t, f, queueRunID, model.ActivityNeedsYou)
	r.Because, r.Conversation.Title = model.BecauseTurnDone, codexSaid
	if change != nil {
		change(&r)
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	return f, r
}

// onCodexsDaemon makes r a thread of Codex's daemon: it is keyed by the thread, with no
// process, pane or terminal of its own.
func onCodexsDaemon(r *node.Run) {
	r.Key, r.PID, r.RunID, r.TTY, r.Terminal = "codex:"+r.Conversation.SessionID, 0, "", "", ""
}

// endedOn is a snapshot of runs in which the reply sent under id ended so; one
// taken, at at.
func endedOn(id string, at time.Time, how node.ReplyOutcome, runs ...node.Run) node.Snapshot {
	end := node.ReplyEnd{ID: id, How: how}
	if how == node.ReplyTaken {
		end.TakenAt = at
	}
	return node.Snapshot{Runs: runs, Health: codexObserved, Replies: map[string][]node.ReplyEnd{queueRun: {end}}}
}

func (f *fixture) queueReply(text string, now time.Time) Begun {
	f.t.Helper()
	a := f.agent(queueRun)
	b, err := f.BeginReply(a.ID, model.ReplyRequest{Text: text, Turn: a.Turn}, nextKey(), now)
	if err != nil {
		f.t.Fatalf("BeginReply: %v", err)
	}
	return b
}

// eventsOfQueue is the agent's events of types, as the Events tab words them.
func (f *fixture) eventsOfQueue(types ...string) []string {
	events := f.rec.eventsOf(AgentID("local", queueRun), types...)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, summary(e, model.HarnessCodex))
	}
	return out
}

// A reply on a queue ends as the node says, in words that say where it is now.
func TestQueuedReplyEnds(t *testing.T) {
	for _, tt := range []struct {
		how   node.ReplyOutcome
		state model.OperationState
		why   string
		event string
	}{
		{node.ReplyTaken, model.OperationDelivered, "", "Codex took your reply"},
		{node.ReplyUnsent, model.OperationFailed, "attn couldn't put it on Codex's queue, so it was never sent: send it again",
			"your reply wasn't delivered: attn couldn't put it on Codex's queue, so it was never sent: send it again"},
		{node.ReplyNotTaken, model.OperationFailed, "Codex didn't take it within 30s, so attn took it back",
			"your reply wasn't delivered: Codex didn't take it within 30s, so attn took it back"},
		{node.ReplyPassed, model.OperationFailed, "Codex took another prompt first, so attn took it back",
			"your reply wasn't delivered: Codex took another prompt first, so attn took it back"},
		{node.ReplyUntold, model.OperationUnconfirmed, "it isn't on Codex's queue, but attn's hooks didn't say that Codex took it: look in its session before you send it again",
			"your reply isn't confirmed: it isn't on Codex's queue, but attn's hooks didn't say that Codex took it: look in its session before you send it again"},
		{node.ReplyStuck, model.OperationUnconfirmed,
			"Codex hasn't taken it, and attn couldn't take it back: it may still take it, so look in its session before you send it again",
			"your reply isn't confirmed: Codex hasn't taken it, and attn couldn't take it back: it may still take it, so look in its session before you send it again"},
		{"one from a newer node", model.OperationUnconfirmed, codexs(whyUnheard), "your reply isn't confirmed: " + codexs(whyUnheard)},
	} {
		f, r := queueFixture(t, nil)
		b := f.queueReply("yes", t0.Add(time.Second))
		sent, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second))
		if err != nil || sent.State != model.OperationSent || !sent.Deadline.After(t0.Add(node.QueueWait+time.Minute)) {
			t.Fatalf("queued: %+v, %v", sent, err)
		}
		// Another's end says nothing of it, whenever that was.
		f.Apply(endedOn("o-0123456789ab", t0.Add(3*time.Second), node.ReplyTaken, r), t0.Add(4*time.Second))
		if op, _ := f.Operation(b.Op.ID); op.State != model.OperationSent {
			t.Errorf("%s: after another's end: %+v", tt.how, op)
		}
		f.Apply(endedOn(b.Op.ID, t0.Add(2*time.Second), tt.how, r), t0.Add(40*time.Second))
		ended := t0.Add(40 * time.Second)
		if tt.how == node.ReplyTaken {
			ended = t0.Add(2 * time.Second)
		}
		if op, err := f.Operation(b.Op.ID); err != nil || op.State != tt.state || op.Detail != tt.why || !op.EndedAt.Equal(ended) {
			t.Errorf("%s: %+v, %v", tt.how, op, err)
		}
		want := []string{"you replied: attn put it on Codex's queue, and waits for Codex to take it", tt.event}
		if got := f.eventsOfQueue(store.EventReplySent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed); !slices.Equal(got, want) {
			t.Errorf("%s: events %q, want %q", tt.how, got, want)
		}
		if f.inFlight(AgentID("local", queueRun)) {
			t.Errorf("%s: another reply would have to wait for it", tt.how)
		}
	}
}

// Only the node says how a reply on a queue ended: neither a prompt of the
// run's, nor its process ending, since the queue outlives both. A node that says
// nothing leaves it unconfirmed.
func TestQueuedReplyWaitsForTheNode(t *testing.T) {
	f, r := queueFixture(t, nil)
	b := f.queueReply("yes", t0.Add(time.Second))
	if _, err := f.ReplyTyped(b.Op.ID, nil, t0.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	prompts := map[string][]node.Prompt{queueRun: {{Hash: model.PromptHash("yes"), At: t0.Add(3 * time.Second)}, {Hash: "another", At: t0.Add(4 * time.Second)}}}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved, Prompts: prompts}, t0.Add(5*time.Second))
	gone := codexObserved
	gone.Harnesses = slices.Clone(gone.Harnesses)
	gone.Harnesses[1].LastSuccess = t0.Add(6 * time.Second)
	f.Apply(node.Snapshot{Health: gone}, t0.Add(6*time.Second))
	op, err := f.Operation(b.Op.ID)
	if err != nil || op.State != model.OperationSent {
		t.Fatalf("before the node says: %+v, %v", op, err)
	}
	if f.Expire(op.Deadline.Add(-time.Millisecond)) || !f.Expire(op.Deadline) {
		t.Errorf("not given up on at its deadline, %v", op.Deadline)
	}
	if op, _ = f.Operation(b.Op.ID); op.State != model.OperationUnconfirmed || op.Detail != codexs(whyUnheard) {
		t.Errorf("a node that never says: %+v", op)
	}
}

// What the node refuses fails, saying why; what may be on the queue is waited for
// as what is.
func TestQueuedReplyRefusedByTheNode(t *testing.T) {
	for _, tt := range []struct {
		err   error
		state model.OperationState
		why   string
	}{
		{node.ErrHeld, model.OperationFailed, "you interrupted its last turn, and Codex takes nothing from its queue after that until you prompt it in its session"},
		{node.ErrNotBegun, model.OperationFailed, "its conversation hasn't begun, and Codex's queue takes nothing until it has: give it its first prompt in its session"},
		{node.ErrNoRun, model.OperationFailed, whyNoRun},
		{errors.New("codex app-server refused (code -32600)"), model.OperationFailed, "attn couldn't put it on Codex's queue: codex app-server refused (code -32600)"},
		{fmt.Errorf("%w: no answer", node.ErrMaybeTyped), model.OperationSent, ""},
	} {
		f, _ := queueFixture(t, nil)
		op, err := f.ReplyTyped(f.queueReply("yes", t0.Add(time.Second)).Op.ID, tt.err, t0.Add(2*time.Second))
		if err != nil || op.State != tt.state || op.Detail != tt.why {
			t.Errorf("%v: %+v, %v", tt.err, op, err)
		}
	}
}

// Another daemon takes up the replies the last one left, never putting one on the
// queue again: what the node says of each ends it, however late.
func TestQueuedReplyAcrossARestart(t *testing.T) {
	f, r := queueFixture(t, nil)
	b := f.queueReply("yes", t0.Add(time.Second)) // the daemon stops as it puts it there
	for _, later := range []time.Duration{time.Hour, 2 * time.Hour} {
		f.began = t0.Add(later)
		f.restart()
		op, err := f.Operation(b.Op.ID)
		if err != nil || op.State != model.OperationSent || !op.Deadline.After(f.began.Add(time.Minute)) {
			t.Fatalf("taken up %v on: %+v, %v", later, op, err)
		}
	}
	f.Apply(endedOn(b.Op.ID, t0.Add(2*time.Second), node.ReplyTaken, r), f.began)
	if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationDelivered {
		t.Errorf("%+v, %v; want it delivered", op, err)
	}
}

// What an agent whose harness keeps a queue takes a reply in, and what it doesn't.
func TestWhereAQueueTakesAReply(t *testing.T) {
	pending := func(kind model.PendingKind, tool string, after bool) model.Pending {
		return model.Pending{ID: "p-1", Kind: kind, Tool: tool, Since: t0, AfterTurn: after}
	}
	for _, tt := range []struct {
		name string
		run  func(*node.Run)
		why  string
	}{
		{"its turn done", nil, ""},
		{"a terminal showing it", func(r *node.Run) { r.Attached = true }, ""},
		{"a plan it proposed", func(r *node.Run) {
			r.Because, r.Pending = model.BecauseApproval, pending(model.PendingApproval, "Plan", true)
		}, ""},
		{"a question its turn left", func(r *node.Run) {
			r.Because, r.Pending = model.BecauseQuestion, pending(model.PendingQuestion, "ask", true)
		}, ""},
		{"a command to approve", func(r *node.Run) {
			r.Because, r.Pending = model.BecauseApproval, pending(model.PendingApproval, "exec", false)
		}, "it waits for your approval in its session, which attn doesn't answer: answer it there"},
		{"working since", func(r *node.Run) {
			r.Activity, r.Because, r.Pending = model.ActivityRunning, "", pending(model.PendingQuestion, "ask", true)
		}, "it's working: reply once its turn has ended"},
		{"a question before it opens", func(r *node.Run) { r.Because, r.Conversation = model.BecauseDialog, node.Conversation{} },
			"a dialog is open in its session, which attn doesn't answer: answer it there"},
		{"on Codex's daemon", onCodexsDaemon,
			"Codex's daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux"},
		{"in a terminal of yours", func(r *node.Run) { r.RunID, r.Terminal = "", model.TerminalITerm2 },
			"it runs in iTerm2, which attn doesn't type into: attn replies only to the agents it started (attn new)"},
	} {
		f, r := queueFixture(t, tt.run)
		a := f.agent(r.Key)
		_, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, nextKey(), t0.Add(time.Second))
		if tt.why == "" && err != nil || tt.why != "" && (!errors.Is(err, ErrCantReply) || err.Error() != tt.why) {
			t.Errorf("%s: %v\nwant %q", tt.name, err, tt.why)
		}
	}
}

// A queue takes words alone, sent as a command or not.
func TestAQueueTakesNoCommands(t *testing.T) {
	f, _ := queueFixture(t, nil)
	a := f.agent(queueRun)
	for text, want := range map[string]string{
		"/compact": "it begins with ! or /, and Codex's queue takes words, not commands: give it the command in its session",
		"\n!ls":    "it begins with ! or /, and Codex's queue takes words, not commands: give it the command in its session",
		"a\x1b[Ab": "it holds a control character, which attn puts on no queue",
	} {
		for _, command := range []bool{false, true} {
			if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: text, Turn: a.Turn, Command: command}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrInvalid) || err.Error() != want {
				t.Errorf("%q, as a command %t: %v", text, command, err)
			}
		}
	}
}

// Where Codex doesn't run attn's hooks, a reply and a restart that saves say
// what to do about it; a restart that doesn't save needs none.
func TestHooksThatWaitForYou(t *testing.T) {
	for _, tt := range []struct {
		name           string
		hooks          model.Hooks
		reply, restart string
	}{
		{"not installed", model.Hooks{},
			"attn's hooks aren't installed, and they are how Codex says it took a reply: run attn install hooks",
			"attn's hooks aren't installed, and they are how Codex says it took the save prompt: run attn install hooks, or restart it without saving"},
		{"waiting for your trust", model.Hooks{Waiting: "run codex, then /hooks, and trust attn's"},
			"attn's hooks in it wait for you: run codex, then /hooks, and trust attn's (they are how Codex says it took a reply)",
			"attn's hooks in it wait for you: run codex, then /hooks, and trust attn's (they are how Codex says it took the save prompt); a restart without saving needs none of them"},
		{"not told of", model.Hooks{Unsure: "attn has yet to hear from Codex whether it runs them"},
			"attn's hooks are in it, but attn has yet to hear from Codex whether it runs them (they are how Codex says it took a reply)",
			"attn's hooks are in it, but attn has yet to hear from Codex whether it runs them (they are how Codex says it took the save prompt); a restart without saving needs none of them"},
	} {
		f, r := queueFixture(t, nil)
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: newerCodex(tt.hooks)}, t0.Add(time.Second))
		a := f.agent(queueRun)
		if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantReply) || err.Error() != tt.reply {
			t.Errorf("%s, a reply: %v\nwant %q", tt.name, err, tt.reply)
		}
		if _, _, err := f.BeginRestart(a.ID, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != tt.restart {
			t.Errorf("%s, a restart: %v\nwant %q", tt.name, err, tt.restart)
		}
		if _, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != tt.restart {
			t.Errorf("%s, all of them: %v", tt.name, err)
		}
		if op, taken, err := f.BeginRestart(a.ID, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(2*time.Second)); err != nil || !taken || op.Save {
			t.Errorf("%s, without saving: %+v, %v", tt.name, op, err)
		}
	}
}

// newerCodex is the health of a node whose installed Codex is newer than those
// that run, with hooks.
func newerCodex(hooks model.Hooks) node.Health {
	h := codexObserved
	h.Harnesses = slices.Clone(h.Harnesses)
	h.Harnesses[1].Version, h.Harnesses[1].Hooks = "0.181.0", hooks
	return h
}

// behindCodex follows a hosted Codex older than the one installed, begun, its
// turn done and a terminal showing it.
func behindCodex(t *testing.T) (*fixture, node.Run) {
	t.Helper()
	f, r := queueFixture(t, func(r *node.Run) { r.Attached = true })
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: newerCodex(model.Hooks{Installed: true})}, t0.Add(time.Second))
	return f, r
}

// A restart that saves first asks through the queue, a terminal showing the
// agent or not, and goes on once that turn has ended.
func TestRestartSavesThroughTheQueue(t *testing.T) {
	f, r := behindCodex(t)
	id, health := f.agent(queueRun).ID, newerCodex(model.Hooks{Installed: true})
	op, _, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second))
	if err != nil || op.State != model.OperationSaving || !op.Save {
		t.Fatalf("BeginRestart = %+v, %v; want it saving at once", op, err)
	}
	save := f.step()
	if save.Save == nil || save.Save.Text != SavePrompt("Codex", "Codex") {
		t.Fatalf("the step: %+v", save)
	}
	f.SaveTyped(op.ID, nil, t0.Add(3*time.Second))
	f.noStep("nobody took it yet")

	taken := endedOn(save.Save.Op.ID, t0.Add(3*time.Second), node.ReplyTaken)
	taken.Health = health
	r.Activity, r.Because = model.ActivityRunning, ""
	taken.Runs = []node.Run{r}
	f.Apply(taken, t0.Add(10*time.Second))
	f.noStep("it saves")
	r.Activity, r.Because = model.ActivityNeedsYou, model.BecauseTurnDone
	taken.Runs = []node.Run{r}
	f.Apply(taken, t0.Add(20*time.Second))
	if start := f.step(); start.Start == nil || start.Start.Session != codexThread {
		t.Errorf("once saved: %+v; want its start", start)
	}
}

// Codex can take the save prompt just after the turn before ended, and a snapshot
// still show that turn as done: only one that ended since it was taken is the
// save's, whichever daemon looks.
func TestRestartWaitsForTheSavesOwnTurn(t *testing.T) {
	ms := func(n int) time.Time { return t0.Add(10*time.Second + time.Duration(n)*time.Millisecond) }
	for _, tt := range []struct {
		name    string
		restart bool
		then    func(*node.Run) // what the snapshot has changed since the turn before
	}{
		{"a stale look", false, nil},
		{"another daemon", true, nil},
		{"its end told otherwise", false, func(r *node.Run) { r.Because = model.BecauseError }},
	} {
		f, r := behindCodex(t)
		r.Activity, r.Because, r.ChangedAt = model.ActivityRunning, "", t0.Add(2*time.Second)
		look := func(now time.Time, ends map[string][]node.ReplyEnd) {
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: newerCodex(model.Hooks{Installed: true}), Replies: ends}, now)
		}
		look(t0.Add(3*time.Second), nil)
		op, _, err := f.BeginRestart(f.agent(queueRun).ID, model.RestartRequest{}, nextKey(), t0.Add(4*time.Second))
		if err != nil || op.State != model.OperationWaiting {
			t.Fatalf("%s: BeginRestart = %+v, %v; want it waiting", tt.name, op, err)
		}
		// attn's hook tells of the turn's end, and Codex writes it down after.
		r.Activity, r.Because, r.ChangedAt = model.ActivityNeedsYou, model.BecauseTurnDone, ms(0)
		look(ms(1), nil)
		save := f.step().Save.Op.ID
		f.SaveTyped(op.ID, nil, ms(300))
		r.ChangedAt = ms(5)
		if tt.then != nil {
			tt.then(&r)
		}
		taken := map[string][]node.ReplyEnd{queueRun: {{ID: save, How: node.ReplyTaken, TakenAt: ms(800)}}}
		look(ms(810), taken)
		f.noStep(tt.name + ": the save's turn has just begun")
		if a := f.agent(queueRun); a.Restart == nil || a.Restart.Waits != waitsSaved {
			t.Errorf("%s: %+v; want it waiting for the save", tt.name, a.Restart)
		}
		if tt.restart {
			f.began = ms(900)
			f.restart()
			look(ms(910), taken)
			f.noStep(tt.name + ": the save's turn runs")
		}
		r.Because, r.ChangedAt = model.BecauseTurnDone, ms(5000)
		look(ms(5010), taken)
		if start := f.step(); start.Start == nil {
			t.Errorf("%s: once saved: %+v; want its start", tt.name, start)
		} else if _, _, ok := f.BeginStart(op.ID, ms(5020)); !ok {
			t.Errorf("%s: it didn't start", tt.name)
		}
	}
}

// A save prompt that Codex doesn't take fails the restart, which leaves the
// agent as it is.
func TestRestartWhoseSaveCodexDoesntTake(t *testing.T) {
	for _, tt := range []struct {
		name  string
		typed error
		how   node.ReplyOutcome
		want  string
	}{
		{"held", node.ErrHeld, "", "Codex didn't take the save prompt (you interrupted its last turn, and Codex takes nothing from its queue after that until you prompt it in its session), so attn didn't restart it"},
		{"taken back", nil, node.ReplyNotTaken, "Codex didn't take the save prompt (Codex didn't take it within 30s, so attn took it back), so attn didn't restart it"},
		{"untold", nil, node.ReplyUntold, "Codex didn't say it took the save prompt (" + fmt.Sprintf(whyUntold, "Codex") + "), so attn didn't restart it"},
	} {
		f, r := behindCodex(t)
		op, _, err := f.BeginRestart(f.agent(queueRun).ID, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		save := f.step().Save.Op.ID
		f.SaveTyped(op.ID, tt.typed, t0.Add(3*time.Second))
		if tt.how != "" {
			s := endedOn(save, t0.Add(3*time.Second), tt.how, r)
			s.Health = newerCodex(model.Hooks{Installed: true})
			f.Apply(s, t0.Add(40*time.Second))
		}
		if op, err = f.Operation(op.ID); err != nil || op.State != model.OperationFailed || op.Detail != tt.want {
			t.Errorf("%s: %+v, %v\nwant %q", tt.name, op, err, tt.want)
		}
		if a := f.agent(queueRun); a.Restart != nil || a.State != model.StateNeedsYou {
			t.Errorf("%s: left %s, %+v", tt.name, a.State, a.Restart)
		}
	}
}

// A conversation not begun has nothing to save, and no queue to ask through: it
// is restarted without.
func TestRestartOfAConversationNotBegun(t *testing.T) {
	for _, all := range []bool{false, true} {
		f, r := queueFixture(t, func(r *node.Run) { r.Conversation.Title = "" })
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: newerCodex(model.Hooks{})}, t0.Add(time.Second))
		var op model.Operation
		var err error
		if all {
			var ops []model.Operation
			if ops, err = f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(2*time.Second)); len(ops) == 1 {
				op = ops[0]
			}
		} else {
			op, _, err = f.BeginRestart(f.agent(queueRun).ID, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second))
		}
		if err != nil || op.Save {
			t.Fatalf("all %t: %+v, %v", all, op, err)
		}
		if start := f.step(); start.Start == nil || start.Start.Begun {
			t.Errorf("all %t: %+v; want its start, afresh", all, start)
		}
	}
}

// What Codex's daemon runs isn't attn's to restart, whichever Codex it is on.
func TestRestartOfWhatCodexsDaemonRuns(t *testing.T) {
	f, r := queueFixture(t, onCodexsDaemon)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: newerCodex(model.Hooks{Installed: true})}, t0.Add(time.Second))
	_, _, err := f.BeginRestart(f.agent(r.Key).ID, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second))
	if !errors.Is(err, ErrCantRestart) || !strings.HasPrefix(err.Error(), "Codex's daemon runs it: quit it there") {
		t.Errorf("BeginRestart: %v", err)
	}
}
