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

const (
	replyRun   = "pid:42:1"
	replyRunID = "r-0123456789ab"
)

// withReplyHooks returns snap as a node whose Claude runs attn's hooks sees it,
// with prompts, each submitted by the reply run at its time.
func withReplyHooks(snap node.Snapshot, prompts ...node.Prompt) node.Snapshot {
	snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	if len(prompts) > 0 {
		snap.Prompts = map[string][]node.Prompt{replyRun: prompts}
	}
	return snap
}

// atPromptRun returns the hosted run replies go to, its turn done.
func atPromptRun() node.Run {
	return hosted(run(replyRun, model.ActivityNeedsYou, model.BecauseTurnDone), replyRunID)
}

// replyFixture returns a fixture following the hosted run at its prompt, with
// attn's hooks installed, as of t0.
func replyFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.Apply(withReplyHooks(snapshot(atPromptRun())), t0)
	return f
}

// reply begins a reply of text to the hosted agent, for its current turn, under
// key, failing the test if refused.
func (f *fixture) reply(text, key string, now time.Time) Begun {
	f.t.Helper()
	a := f.agent(replyRun)
	b, err := f.BeginReply(a.ID, model.ReplyRequest{Text: text, Turn: a.Turn}, key, now)
	if err != nil {
		f.t.Fatalf("BeginReply: %v", err)
	}
	return b
}

// typedAt has the reply's typing succeed at now.
func (f *fixture) typedAt(b Begun, now time.Time) model.Operation {
	f.t.Helper()
	op, err := f.ReplyTyped(b.Op.ID, nil, now)
	if err != nil {
		f.t.Fatal(err)
	}
	return op
}

// replyEventsOf returns the hosted agent's reply events as the Events tab words
// them, oldest first.
func (f *fixture) replyEventsOf() []string {
	events := f.rec.eventsOf(f.agent(replyRun).ID, store.EventReplySent, store.EventReplyDelivered, store.EventReplyUnconfirmed, store.EventReplyFailed)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, string(e.Source)+" "+summary(e, model.HarnessClaude))
	}
	return out
}

// A reply is recorded as typing, then sent, then delivered by the run's
// matching UserPromptSubmit. The Events tab records each step, never the text.
func TestReplyDelivered(t *testing.T) {
	f := replyFixture(t)
	text := "yes, go ahead\r\nand push it"
	b := f.reply(text, "k-1", t0.Add(time.Second))
	if !b.New || b.Op.State != model.OperationTyping || b.Text != "yes, go ahead\nand push it" || b.Op.Run != replyRunID {
		t.Fatalf("begun %+v", b)
	}
	stored, err := f.rec.Operation(t.Context(), b.Op.ID)
	if err != nil || stored.State != model.OperationTyping || stored.PromptHash != model.PromptHash(text) {
		t.Fatalf("attn.db holds %+v (%v): want it typing, before anything is typed", stored, err)
	}

	waited := make(chan model.Operation)
	go func() {
		op, err := f.WaitOperation(t.Context(), b.Op.ID)
		if err != nil {
			t.Error(err)
		}
		waited <- op
	}()
	sent := f.typedAt(b, t0.Add(2*time.Second))
	if sent.State != model.OperationSent || !sent.Deadline.Equal(t0.Add(2*time.Second+ReplyWait)) {
		t.Errorf("typed: %+v", sent)
	}
	if next := f.NextTimer(); !next.Equal(sent.Deadline) {
		t.Errorf("NextTimer = %v, want the reply's deadline %v", next, sent.Deadline)
	}

	// A prompt from before typing began says nothing about the reply.
	early := node.Prompt{Hash: "another", At: t0}
	f.Apply(withReplyHooks(snapshot(atPromptRun()), early), t0.Add(3*time.Second))
	if op, _ := f.Operation(b.Op.ID); op.State != model.OperationSent {
		t.Fatalf("after an earlier prompt: %+v", op)
	}
	taken := node.Prompt{Hash: model.PromptHash("yes, go ahead\nand push it  "), At: t0.Add(2500 * time.Millisecond)}
	running := hosted(run(replyRun, model.ActivityRunning, ""), replyRunID)
	if !f.Apply(withReplyHooks(snapshot(running), early, taken), t0.Add(4*time.Second)) {
		t.Error("delivering it changed nothing a client shows")
	}
	if op := <-waited; op.State != model.OperationDelivered || !op.EndedAt.Equal(t0.Add(4*time.Second)) || op.Detail != "" {
		t.Errorf("waited for %+v", op)
	}
	if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationDelivered {
		t.Errorf("Operation = %+v, %v", op, err)
	}
	want := []string{"you you replied: attn typed it at its prompt, and waits for Claude to take it", "hook Claude took your reply"}
	if got := f.replyEventsOf(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events %q, want %q", got, want)
	}
	for _, e := range f.rec.eventsOf(f.agent(replyRun).ID) {
		if strings.Contains(string(e.Payload), "push") {
			t.Errorf("an event holds the reply's text: %s", e.Payload)
		}
	}
	if logs := f.logs.String(); strings.Contains(logs, "push") || !strings.Contains(logs, "Claude took a reply") {
		t.Errorf("the log: %s", logs)
	}
}

// A reply is taken only by a hosted agent waiting at its prompt with no dialog
// open, while attn's hooks can confirm it and no other reply is on its way, for
// the turn it answers; it must be text, and one beginning with ! or / must say
// it means it. Nothing is recorded for a refusal.
func TestReplyRefusals(t *testing.T) {
	adopted := inITerm2(run("pid:43:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	for _, tt := range []struct {
		name string
		run  node.Run
		set  func(*model.ReplyRequest)
		snap func(node.Snapshot) node.Snapshot
		kind error
		says string
	}{
		{name: "an adopted agent", run: adopted, kind: ErrCantReply, says: "it runs in iTerm2, which attn doesn't type into: attn replies only to the agents it started (attn new)"},
		{name: "working", run: hosted(run(replyRun, model.ActivityRunning, ""), replyRunID), kind: ErrCantReply, says: "it's working: reply once its turn has ended"},
		{name: "an approval", run: hosted(run(replyRun, model.ActivityNeedsYou, model.BecauseApproval), replyRunID), kind: ErrCantReply, says: "it waits for your approval in its session"},
		{name: "a question", run: hosted(run(replyRun, model.ActivityNeedsYou, model.BecauseQuestion), replyRunID), kind: ErrCantReply, says: "it asks you a question in its session"},
		{name: "a dialog", run: hosted(run(replyRun, model.ActivityNeedsYou, model.BecauseDialog), replyRunID), kind: ErrCantReply, says: "a dialog is open in its session"},
		{name: "a request pending", run: pendingRun(), kind: ErrCantReply, says: "a dialog is open in its session"},
		{name: "unknown", run: hosted(withDetail(run(replyRun, model.ActivityUnknown, ""), "unknown: no hook events"), replyRunID), kind: ErrCantReply, says: "attn can't tell what it's doing now (unknown: no hook events)"},
		{name: "no hooks", run: atPromptRun(), snap: func(s node.Snapshot) node.Snapshot {
			s.Health = withClaude(s.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = false })
			return s
		},
			kind: ErrCantReply, says: "attn's hooks aren't installed"},
		{name: "another turn", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Turn = "t-000000000000" }, kind: ErrMovedOn, says: "it moved on since you began the reply"},
		{name: "blank", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Text = " \n " }, kind: ErrInvalid, says: "there is nothing to send"},
		{name: "a control character", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Text = "a\x1b[201~b" }, kind: ErrInvalid, says: "control character"},
		{name: "too long", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Text = strings.Repeat("x", model.MaxReplyBytes+1) }, kind: ErrInvalid, says: "past the 8192 a reply takes"},
		{name: "a shell command", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Text = "!rm -rf build" }, kind: ErrInvalid, says: "it begins with ! or /"},
		{name: "a slash command", run: atPromptRun(), set: func(r *model.ReplyRequest) { r.Text = " /compact" }, kind: ErrInvalid, says: "send it as a command to mean it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			snap := withReplyHooks(snapshot(tt.run))
			if tt.snap != nil {
				snap = tt.snap(snap)
			}
			f.Apply(snap, t0)
			a := f.agent(tt.run.Key)
			req := model.ReplyRequest{Text: "yes", Turn: a.Turn}
			if tt.set != nil {
				tt.set(&req)
			}
			_, err := f.BeginReply(a.ID, req, "k-1", t0.Add(time.Second))
			if !errors.Is(err, tt.kind) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("BeginReply = %v, want %v saying %q", err, tt.kind, tt.says)
			}
			if _, err := f.rec.OperationByKey(t.Context(), "k-1"); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a refused reply was recorded: %v", err)
			}
		})
	}

	f := replyFixture(t)
	if _, err := f.BeginReply("a-ffffffffffff", model.ReplyRequest{Text: "yes"}, "k-1", t0); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such agent: %v", err)
	}
	// A command you mean is taken.
	a := f.agent(replyRun)
	if b, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "/compact", Turn: a.Turn, Command: true}, "k-2", t0); err != nil || !b.Op.Command {
		t.Errorf("a command meant: %+v, %v", b, err)
	}
	// One reply at a time: another is refused while one is on its way.
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "and this", Turn: a.Turn}, "k-3", t0); !errors.Is(err, ErrCantReply) ||
		!strings.Contains(err.Error(), "a reply to it is on its way already") {
		t.Errorf("a second reply: %v", err)
	}
	// An ended agent's process can't take one.
	f.Apply(withReplyHooks(snapshot()), t0.Add(time.Minute))
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, "k-4", t0.Add(time.Minute)); !errors.Is(err, ErrCantReply) {
		t.Errorf("an ended agent: %v", err)
	}
}

// pendingRun returns the hosted run with a permission request pending, as its
// hooks said, though Claude's record shows its turn done.
func pendingRun() node.Run {
	r := atPromptRun()
	r.Pending = model.Pending{ID: "r-1", Kind: model.PendingApproval, Tool: "Bash", Since: t0}
	return r
}

// A request retried under its key returns its operation as it is now and
// nothing is typed again; the key reused for another request is refused.
func TestReplyIdempotency(t *testing.T) {
	f := replyFixture(t)
	b := f.reply("yes", "k-1", t0.Add(time.Second))
	again := f.reply("yes", "k-1", t0.Add(2*time.Second))
	if again.New || again.Text != "" || again.Op.ID != b.Op.ID || again.Op.State != model.OperationTyping {
		t.Errorf("retried while typing: %+v", again)
	}
	f.typedAt(b, t0.Add(2*time.Second))
	if again := f.reply("yes", "k-1", t0.Add(3*time.Second)); again.New || again.Op.State != model.OperationSent {
		t.Errorf("retried once sent: %+v", again)
	}
	a := f.agent(replyRun)
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "no", Turn: a.Turn}, "k-1", t0.Add(4*time.Second)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("the key for another reply: %v", err)
	}
}

// Typing that was refused typed nothing, so the reply failed, saying why;
// typing that failed partway may have typed it, so it is unconfirmed. Neither
// is ever typed again.
func TestReplyTypedFailing(t *testing.T) {
	for _, tt := range []struct {
		name  string
		err   error
		state model.OperationState
		says  string
	}{
		{"attached", fmt.Errorf("%w: run r-1", node.ErrAttached), model.OperationFailed, whyAttached},
		{"not taking a paste", fmt.Errorf("%w: run r-1", node.ErrNotReady), model.OperationFailed, whyNotReady},
		{"gone", fmt.Errorf("%w: no server", node.ErrNoRun), model.OperationFailed, whyNoRun},
		{"tmux failing", errors.New("look at run r-1: exit status 1: lost server"), model.OperationFailed, "attn's tmux failed: look at run r-1: exit status 1: lost server"},
		{"partway", fmt.Errorf("%w: paste: timed out", node.ErrMaybeTyped), model.OperationUnconfirmed, whyMaybeTyped},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := replyFixture(t)
			b := f.reply("yes", "k-1", t0.Add(time.Second))
			op, err := f.ReplyTyped(b.Op.ID, tt.err, t0.Add(2*time.Second))
			if err != nil || op.State != tt.state || op.Detail != tt.says || !op.EndedAt.Equal(t0.Add(2*time.Second)) {
				t.Errorf("ReplyTyped = %+v, %v; want %s saying %q", op, err, tt.state, tt.says)
			}
			if again := f.reply("yes", "k-1", t0.Add(3*time.Second)); again.New || again.Op.State != tt.state {
				t.Errorf("retried: %+v", again)
			}
			// It is no longer on its way, so another reply is taken.
			f.reply("again", "k-2", t0.Add(4*time.Second))
		})
	}
}

// A prompt other than the reply, since typing began, means it wasn't taken as
// typed. One reported by an older attn's hook, or whose input the hook couldn't
// read, says only that Claude took a prompt, and why it can't say which. Each
// is unconfirmed at once.
func TestReplyAnotherPrompt(t *testing.T) {
	for _, tt := range []struct {
		name string
		hash string
		says string
	}{
		{"another prompt", model.PromptHash("left typed yes"), claudes(whyAnother)},
		{"no hash", "", claudes(whyOldHook)},
		{"unreadable", model.PromptUnreadable, claudes(whyUnreadable)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := replyFixture(t)
			b := f.reply("yes", "k-1", t0.Add(time.Second))
			f.typedAt(b, t0.Add(2*time.Second))
			f.Apply(withReplyHooks(snapshot(atPromptRun()), node.Prompt{Hash: tt.hash, At: t0.Add(2 * time.Second)}), t0.Add(3*time.Second))
			if op, _ := f.Operation(b.Op.ID); op.State != model.OperationUnconfirmed || op.Detail != tt.says {
				t.Errorf("%+v, want unconfirmed saying %q", op, tt.says)
			}
		})
	}
}

// Claude may report taking the reply before attn hears typing ended: it is
// delivered and stays so.
func TestReplyDeliveredWhileTyping(t *testing.T) {
	f := replyFixture(t)
	b := f.reply("yes", "k-1", t0.Add(time.Second))
	f.Apply(withReplyHooks(snapshot(atPromptRun()), node.Prompt{Hash: model.PromptHash("yes"), At: t0.Add(1100 * time.Millisecond)}), t0.Add(1200*time.Millisecond))
	if op := f.typedAt(b, t0.Add(1300*time.Millisecond)); op.State != model.OperationDelivered {
		t.Errorf("typed after Claude took it: %+v", op)
	}
}

// A reply Claude doesn't confirm within ReplyWait becomes unconfirmed by the
// timer and is never typed again; for a command, the reason says Claude doesn't
// confirm commands.
func TestReplyTimesOut(t *testing.T) {
	for _, tt := range []struct {
		text    string
		command bool
		says    string
	}{{"yes", false, claudes(whyTimedOut)}, {"/compact", true, claudes(whyCommand)}} {
		t.Run(tt.text, func(t *testing.T) {
			f := replyFixture(t)
			a := f.agent(replyRun)
			b, err := f.BeginReply(a.ID, model.ReplyRequest{Text: tt.text, Turn: a.Turn, Command: tt.command}, "k-1", t0.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			sent := f.typedAt(b, t0.Add(2*time.Second))
			if f.Expire(sent.Deadline.Add(-time.Millisecond)) {
				t.Error("expired before its deadline")
			}
			if !f.Expire(sent.Deadline) {
				t.Error("Expire at its deadline changed nothing")
			}
			if op, _ := f.Operation(b.Op.ID); op.State != model.OperationUnconfirmed || op.Detail != tt.says {
				t.Errorf("%+v, want unconfirmed saying %q", op, tt.says)
			}
			if got := f.replyEventsOf(); len(got) != 2 || !strings.HasPrefix(got[1], "timer ") {
				t.Errorf("events %q", got)
			}
			if !f.NextTimer().IsZero() {
				t.Errorf("NextTimer = %v after it ended", f.NextTimer())
			}
		})
	}
}

// A reply whose run a later poll showed ended is unconfirmed.
func TestReplyRunEnded(t *testing.T) {
	f := replyFixture(t)
	b := f.reply("yes", "k-1", t0.Add(time.Second))
	f.typedAt(b, t0.Add(2*time.Second))
	snap := withReplyHooks(snapshot())
	snap.Health = withClaude(snap.Health, func(c *node.HarnessHealth) { c.LastSuccess = t0.Add(3 * time.Second) })
	f.Apply(snap, t0.Add(3*time.Second))
	if op, _ := f.Operation(b.Op.ID); op.State != model.OperationUnconfirmed || op.Detail != claudes(whyEnded) {
		t.Errorf("%+v, want unconfirmed saying %q", op, claudes(whyEnded))
	}
}

// A daemon restarted midway takes up its replies: one being typed becomes
// unconfirmed and is never retyped; a sent one waits for hooks spooled
// meanwhile, read at the first poll, before timing out.
func TestReplyAcrossARestart(t *testing.T) {
	f := replyFixture(t)
	a := f.agent(replyRun)
	first := model.ReplyRequest{Text: "first", Turn: a.Turn}
	typing, err := f.BeginReply(a.ID, first, "k-1", t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	f.restart()
	if op, err := f.Operation(typing.Op.ID); err != nil || op.State != model.OperationUnconfirmed || op.Detail != whyRestarted {
		t.Errorf("typing as the daemon stopped: %+v, %v", op, err)
	}
	if again, err := f.BeginReply(a.ID, first, "k-1", t0.Add(2*time.Second)); err != nil || again.New {
		t.Errorf("a retry after the restart: %+v, %v; want its operation, nothing typed", again, err)
	}

	f.Apply(withReplyHooks(snapshot(atPromptRun())), t0.Add(2*time.Second))
	sent := f.typedAt(f.reply("second", "k-2", t0.Add(3*time.Second)), t0.Add(4*time.Second))
	f.restart()
	if op, _ := f.Operation(sent.ID); op.State != model.OperationSent {
		t.Fatalf("sent as the daemon stopped: %+v", op)
	}
	f.Apply(withReplyHooks(snapshot(atPromptRun()), node.Prompt{Hash: model.PromptHash("second"), At: t0.Add(5 * time.Second)}), t0.Add(30*time.Second))
	if op, _ := f.Operation(sent.ID); op.State != model.OperationDelivered {
		t.Errorf("confirmed by what was spooled: %+v", op)
	}

	late := f.typedAt(f.reply("third", "k-3", t0.Add(40*time.Second)), t0.Add(41*time.Second))
	f.restart()
	f.Expire(late.Deadline.Add(time.Minute))
	if op, _ := f.Operation(late.ID); op.State != model.OperationSent {
		t.Errorf("before the first poll: %+v; want it sent still", op)
	}
	f.Apply(withReplyHooks(snapshot(atPromptRun())), late.Deadline.Add(time.Minute))
	if !f.Expire(late.Deadline.Add(time.Minute)) {
		t.Error("not expired after the first poll")
	}
	if op, _ := f.Operation(late.ID); op.State != model.OperationUnconfirmed || op.Detail != claudes(whyTimedOut) {
		t.Errorf("past its wait: %+v", op)
	}
}

// A reply that can't be recorded isn't taken, so there is nothing to type.
func TestReplyUnrecorded(t *testing.T) {
	f := replyFixture(t)
	f.rec.fail(errors.New("disk full"))
	a := f.agent(replyRun)
	if _, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "yes", Turn: a.Turn}, "k-1", t0.Add(time.Second)); err == nil {
		t.Error("a reply attn.db couldn't keep was taken")
	}
}

// An agent's turn names what its live run does now: the same while it does it,
// another once it moves on, none once its run has ended.
func TestTurn(t *testing.T) {
	f := replyFixture(t)
	turn := f.agent(replyRun).Turn
	f.Apply(withReplyHooks(snapshot(withDetail(atPromptRun(), "a new detail"))), t0.Add(time.Second))
	if again := f.agent(replyRun).Turn; turn == "" || again != turn {
		t.Errorf("turn %q, then %q while it waits at its prompt", turn, again)
	}
	f.Apply(withReplyHooks(snapshot(hosted(run(replyRun, model.ActivityRunning, ""), replyRunID))), t0.Add(2*time.Second))
	f.Apply(withReplyHooks(snapshot(atPromptRun())), t0.Add(3*time.Second))
	if moved := f.agent(replyRun).Turn; moved == turn {
		t.Error("the turn stayed the same across another turn")
	}
	f.act(replyRun, model.ActionPark, model.ActionRequest{}, t0.Add(4*time.Second))
	f.Apply(withReplyHooks(snapshot()), t0.Add(5*time.Second))
	if ended := f.agent(replyRun).Turn; ended != "" {
		t.Errorf("ended: turn %q", ended)
	}
}

// WaitOperation returns the operation as it is when its context ends first, and
// refuses an unknown one.
func TestWaitOperation(t *testing.T) {
	f := replyFixture(t)
	b := f.reply("yes", "k-1", t0.Add(time.Second))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if op, err := f.WaitOperation(ctx, b.Op.ID); err != nil || op.State != model.OperationTyping {
		t.Errorf("WaitOperation = %+v, %v", op, err)
	}
	if _, err := f.WaitOperation(t.Context(), "o-ffffffffffff"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such operation: %v", err)
	}
}

// A reply waiting for Claude when its agent merges into another moves with it,
// in memory and in attn.db: another reply to the merged-into agent waits for
// it, and Claude taking it ends it there.
func TestReplyAcrossAMerge(t *testing.T) {
	f := newFixture(t)
	atPrompt := func(r node.Run) node.Run {
		r.Activity, r.Because, r.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
		return hosted(r, replyRunID)
	}
	f.Apply(withHooks(nil, hooked(session(), t0)), t0)
	f.Apply(withHooks(nil), t0.Add(time.Minute))
	f.Apply(withHooks(nil, atPrompt(paneless(parkedJob()))), t0.Add(time.Minute))
	id, dup := AgentID("local", paneKey), AgentID("local", jobKey)
	b, err := f.BeginReply(dup, model.ReplyRequest{Text: "yes", Turn: f.agent(jobKey).Turn}, "k-1", t0.Add(61*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	f.typedAt(b, t0.Add(62*time.Second))

	f.Apply(withHooks(nil, atPrompt(parkedJob())), t0.Add(2*time.Minute))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != id {
		t.Fatalf("agents %+v; want the session's alone", agents)
	}
	if op, err := f.Operation(b.Op.ID); err != nil || op.Agent != id || op.State != model.OperationSent {
		t.Errorf("merged: %+v, %v; want it the session's, waiting", op, err)
	}
	if _, err := f.BeginReply(id, model.ReplyRequest{Text: "no", Turn: agents[0].Turn}, "k-2", t0.Add(2*time.Minute)); !errors.Is(err, ErrCantReply) {
		t.Errorf("another reply to the merged agent: %v, want one on its way already", err)
	}

	taken := withHooks(nil, atPrompt(parkedJob()))
	taken.Prompts = map[string][]node.Prompt{jobKey: {{Hash: model.PromptHash("yes"), At: t0.Add(62 * time.Second)}}}
	f.Apply(taken, t0.Add(2*time.Minute+time.Second))
	if op, err := f.Operation(b.Op.ID); err != nil || op.Agent != id || op.State != model.OperationDelivered {
		t.Errorf("taken: %+v, %v", op, err)
	}
	if stored, err := f.rec.Operation(t.Context(), b.Op.ID); err != nil || stored.AgentID != id || stored.State != model.OperationDelivered {
		t.Errorf("attn.db holds %+v (%v)", stored, err)
	}
	if got := f.rec.eventsOf(id, store.EventReplyDelivered); len(got) != 1 {
		t.Errorf("%d delivered events on the agent it merged into", len(got))
	}
}
