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
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

const agyHere, agyThere = "r-000000000001", "box/r-000000000002"

// agyReplies is a state whose attn replies to agy, with none seen yet.
func agyReplies(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "arguments", "versions", "reply"}},
	}}
	f.restart()
	if err := f.BeginHosted(node.RunSpec{ID: agyHere, Harness: model.HarnessAntigravity, Dir: "/Users/test/projects/x"}, t0); err != nil {
		t.Fatal(err)
	}
	return f
}

func atRestAgy() node.Run {
	return agyRun(agyHere, 900, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
}

func withAgy(prompts []node.Prompt, runs ...node.Run) node.Snapshot {
	return node.Snapshot{Runs: runs, Health: agyObserved, Prompts: map[string][]node.Prompt{atRestAgy().Key: prompts}}
}

func (f *fixture) replyToAgy(key, text string, now time.Time) (Begun, error) {
	f.t.Helper()
	a := f.agent(key)
	return f.BeginReply(a.ID, model.ReplyRequest{Text: text, Turn: a.Turn}, nextKey(), now)
}

// A reply to a harness that attn looks at before Enter needs no hooks of attn's in it:
// its own record confirms it, by the same hash.
func TestAGuardedReplyDelivered(t *testing.T) {
	f := agyReplies(t)
	f.Apply(withAgy(nil, atRestAgy()), t0)
	b, err := f.replyToAgy(atRestAgy().Key, "the secret answer", t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	f.typedAt(b, t0.Add(2*time.Second))
	f.Apply(withAgy([]node.Prompt{{Hash: model.PromptHash("the secret answer"), At: t0.Add(3 * time.Second)}}, atRestAgy()), t0.Add(3*time.Second))
	if op, err := f.Operation(b.Op.ID); err != nil || op.State != model.OperationDelivered {
		t.Errorf("Operation = %+v, %v", op, err)
	}
	for _, e := range f.rec.eventsOf(f.agent(atRestAgy().Key).ID) {
		if strings.Contains(string(e.Payload), "secret") || e.Type == store.EventReplyDelivered && e.Source != store.SourcePoll {
			t.Errorf("event %+v", e)
		}
	}
}

// Where attn can't tell that nothing is asked of you, it refuses the reply, and says
// what to do.
func TestWhereAGuardedReplyIsRefused(t *testing.T) {
	const unseen = "attn couldn't see all that it's doing now: look in its session"
	for _, tt := range []struct {
		name   string
		change func(*node.Run)
		why    string
	}{
		{"its turn done", nil, ""},
		{"it asks for your approval", func(r *node.Run) { r.Because = model.BecauseApproval }, "it waits for your approval in its session"},
		{"it asks a question", func(r *node.Run) { r.Because = model.BecauseQuestion }, "it asks you a question in its session"},
		{"not known", func(r *node.Run) { r.Activity, r.Because = model.ActivityUnknown, "" }, "attn"},
		{"kept from an earlier look", func(r *node.Run) { r.Unsure = true }, unseen},
		{"a command it left runs", func(r *node.Run) { r.ShellLeft, r.Work = true, model.WorkCounts{Shells: 1} }, "a command its last turn left still runs"},
	} {
		f, r := agyReplies(t), atRestAgy()
		if tt.change != nil {
			tt.change(&r)
		}
		f.Apply(withAgy(nil, r), t0)
		_, err := f.replyToAgy(r.Key, "go on", t0.Add(time.Second))
		if tt.why == "" && err != nil || tt.why != "" && (!errors.Is(err, ErrCantReply) || !strings.Contains(err.Error(), tt.why)) {
			t.Errorf("%s: %v\nwant %q", tt.name, err, tt.why)
		}
	}

	// With why attn doesn't reply to it, it is off, whatever the node can.
	i := slices.IndexFunc(model.Harnesses, func(w model.HarnessWords) bool { return w.ID == model.HarnessAntigravity })
	was := model.Harnesses[i].NoReply
	t.Cleanup(func() { model.Harnesses[i].NoReply = was })
	model.Harnesses[i].NoReply = "its paste can answer"
	f := agyReplies(t)
	f.harnesses[1].Capabilities = f.harnesses[1].Capabilities[:4]
	f.restart()
	f.Apply(withAgy(nil, atRestAgy()), t0)
	if _, err := f.replyToAgy(atRestAgy().Key, "go on", t0.Add(time.Second)); !errors.Is(err, ErrCantReply) || !strings.Contains(err.Error(), "its paste can answer") {
		t.Errorf("turned off: %v", err)
	}
}

// How a reply that wasn't submitted is told of: whether its text may be at the prompt.
func TestAGuardedReplyNotSubmitted(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		says string
	}{
		"nothing typed":     {fmt.Errorf("%w: it asks", node.ErrNotReady), fmt.Sprintf(whyNotAtEase, "Antigravity")},
		"no Enter":          {fmt.Errorf("%w: %w", node.ErrNoEnter, node.ErrNotReady), fmt.Sprintf(whyNoEnter, "Antigravity")},
		"an earlier one is": {fmt.Errorf("%w: run r-1", node.ErrLeft), whyTextLeft},
	} {
		f := agyReplies(t)
		f.Apply(withAgy(nil, atRestAgy()), t0)
		b, err := f.replyToAgy(atRestAgy().Key, "go on", t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if op, err := f.ReplyTyped(b.Op.ID, tt.err, t0.Add(2*time.Second)); err != nil || op.State != model.OperationFailed || op.Detail != tt.says {
			t.Errorf("%s: %+v, %v; want failed, saying %q", name, op, err, tt.says)
		}
	}
}

// A host whose node looks before Enter takes replies as this Mac does, with none of
// attn's hooks in agy; one whose node is older, and wouldn't look, is refused.
func TestAGuardedReplyToAHost(t *testing.T) {
	for name, tt := range map[string]struct {
		replying []string
		why      string
	}{
		"a node that looks": {[]string{"claude", model.HarnessAntigravity}, ""},
		"an older node": {[]string{"claude"},
			"attn there is older: it would press Enter without looking whether Antigravity asks you something: attn host add box again upgrades it"},
	} {
		f := agyReplies(t)
		r := agyRun(agyThere, 901, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
		r.Key, r.Host, r.Terminal, r.TTY = node.OnHost("box", r.Key), "box", "", ""
		snap := onBox(node.Host{Answering: true, Harnesses: []string{"claude", model.HarnessAntigravity}, Replying: tt.replying}, r)
		snap.Health = agyObserved
		f.Apply(snap, t0)
		a, ok := f.agentByID(AgentID("box", r.Key))
		if !ok {
			t.Fatalf("%s: no agent of %s", name, r.Key)
		}
		_, err := f.BeginReply(a.ID, model.ReplyRequest{Text: "go on", Turn: a.Turn}, nextKey(), t0.Add(time.Second))
		if tt.why == "" && err != nil || tt.why != "" && (!errors.Is(err, ErrCantReply) || err.Error() != tt.why) {
			t.Errorf("%s: %v\nwant %q", name, err, tt.why)
		}
	}
}
