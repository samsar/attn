package state

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// begunOf reports whether attn.db marks as begun the conversation of the agent
// whose first run was key.
func (f *fixture) begunOf(key string) bool {
	f.t.Helper()
	rec, err := f.rec.Agent(f.t.Context(), AgentID("local", key))
	if err != nil {
		f.t.Fatal(err)
	}
	return rec.Begun
}

// untitled returns r before any message was sent in its conversation: Claude
// has titled nothing and no response named a model.
func untitled(r node.Run) node.Run {
	r.Conversation.Title, r.Conversation.Model = "", ""
	return r
}

// asking returns r waiting on you as its hooks said, for kind with tool: a
// tool's permission or a question; no tool for a dialog Claude names a
// permission prompt.
func asking(r node.Run, kind model.PendingKind, tool string) node.Run {
	r.Pending = model.Pending{ID: "r-0123456789ab", Kind: kind, Tool: tool, Since: t0}
	return r
}

// A conversation has begun once an observation shows a turn, a tool's
// permission request, or transcript-only data (AI title, model). An idle
// prompt, a pre-message dialog or an empty snapshot doesn't count; /clear
// starts an unbegun conversation.
func TestBegun(t *testing.T) {
	prompt := untitled(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone))
	approval := untitled(run("pid:42:1", model.ActivityNeedsYou, model.BecauseApproval))
	question := untitled(run("pid:42:1", model.ActivityNeedsYou, model.BecauseQuestion))
	for _, tt := range []struct {
		name  string
		snap  node.Snapshot
		begun bool
	}{
		{"at its prompt", snapshot(prompt), false},
		{"titled", snapshot(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone)), true},
		{"a response's model", snapshot(func() node.Run { r := prompt; r.Conversation.Model = "claude-opus-5-5"; return r }()), true},
		{"a turn", snapshot(untitled(run("pid:42:1", model.ActivityRunning, ""))), true},
		{"asking for a tool's approval", snapshot(asking(approval, model.PendingApproval, "Bash")), true},
		{"asking a question", snapshot(asking(question, model.PendingQuestion, "AskUserQuestion")), true},
		{"an approval, its response's model read", snapshot(func() node.Run { r := approval; r.Conversation.Model = "claude-opus-5-5"; return r }()), true},
		{"a permission prompt before any message", snapshot(approval), false},
		{"input needed before any message", snapshot(question), false},
		{"a pending request without a tool", snapshot(asking(approval, model.PendingApproval, "")), false},
		{"at a dialog", snapshot(untitled(run("pid:42:1", model.ActivityNeedsYou, model.BecauseDialog))), false},
		{"observing nothing", staleSnapshot(run("pid:42:1", model.ActivityRunning, "")), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(tt.snap, t0)
			if got := f.begunOf("pid:42:1"); got != tt.begun {
				t.Errorf("begun %v, want %v", got, tt.begun)
			}
		})
	}

	f := newFixture(t)
	f.Apply(snapshot(untitled(run("pid:42:1", model.ActivityRunning, ""))), t0)
	f.Apply(snapshot(prompt), t0.Add(time.Minute))
	if !f.begunOf("pid:42:1") {
		t.Error("its turn over: not begun, want it kept")
	}
	resumed := untitled(withSession(run("pid:43:1", model.ActivityNeedsYou, model.BecauseTurnDone), prompt.Conversation.SessionID))
	f.Apply(snapshot(resumed), t0.Add(2*time.Minute))
	if a := f.agent("pid:42:1"); a.ID != AgentID("local", "pid:42:1") || !f.begunOf("pid:42:1") {
		t.Errorf("its conversation in a new process: begun %v, want it kept", f.begunOf("pid:42:1"))
	}
	f.Apply(snapshot(withSession(resumed, "session-cleared")), t0.Add(3*time.Minute))
	if f.begunOf("pid:42:1") {
		t.Error("a new conversation in its run (/clear): begun, want not")
	}
}

// unbegunLost returns hostingFixture's agent with its conversation never begun
// (nothing was said in it), its run lost with attn's tmux and judged, and its
// starting resume.
func unbegunLost(t *testing.T) (*fixture, Resume) {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000001", Harness: "claude", Dir: "/Users/test/projects/pid:42:1", Args: []string{"--model", "opus"}}, t0); err != nil {
		t.Fatal(err)
	}
	f.Apply(snapshot(untitled(hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000001"))), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	f.Apply(snapshot(), t0.Add(time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if len(j.Resumes) != 1 {
		t.Fatalf("judged %+v", j)
	}
	return f, j.Resumes[0]
}

// A resume whose conversation never began starts it afresh: its start, card and
// u's refusal say so from the moment it is taken, and ResumeAfresh keeps it
// fresh across a restart once no transcript is found. The run it starts on the
// same conversation is the same agent.
func TestResumeAfresh(t *testing.T) {
	f, res := unbegunLost(t)
	if res.Begun || res.Session != "session-pid:42:1" || !res.Op.Fresh {
		t.Fatalf("its resume %+v: want its conversation, not begun, taken fresh", res)
	}
	if a := f.agent("pid:42:1"); a.Detail != "starting it again in attn's tmux" {
		t.Errorf("as attn looks for its transcript: %q", a.Detail)
	}
	if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(2*time.Minute)); !errors.Is(err, ErrCantResume) ||
		err.Error() != "attn is starting it again already: it's on the board as it starts" {
		t.Errorf("u as attn looks for its transcript: %v", err)
	}
	f.ResumeAfresh(res.Op.ID, true, t0.Add(2*time.Minute))
	op, err := f.Operation(res.Op.ID)
	if err != nil || !op.Fresh || op.State != model.OperationStarting || op.Detail != "started again after a restart" {
		t.Errorf("made fresh: %+v, %v", op, err)
	}
	if !strings.Contains(f.logs.String(), `"msg":"starting an agent afresh: its conversation never began"`) {
		t.Errorf("the log doesn't say why it starts afresh:\n%s", f.logs.String())
	}
	f.restart()
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if a := f.agent("pid:42:1"); a.Detail != "starting it again in attn's tmux" {
		t.Errorf("after a restart, as attn starts it again: %q", a.Detail)
	}
	if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(3*time.Minute)); !errors.Is(err, ErrCantResume) ||
		err.Error() != "attn is starting it again already: it's on the board as it starts" {
		t.Errorf("u as attn starts it again: %v", err)
	}

	again := untitled(hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), res.Op.Run))
	f.Apply(snapshot(again), t0.Add(4*time.Minute))
	if op := f.ResumeStarted(res.Op.ID, t0.Add(4*time.Minute)); op.State != model.OperationStarted || !op.Fresh {
		t.Errorf("once listed: %+v", op)
	}
	a := f.agent("pid:42:1")
	if a.ID != AgentID("local", "pid:42:1") || a.RunID != res.Op.Run || a.Detail != "started again after a restart" || a.Intent != model.IntentActive {
		t.Errorf("once listed: %s, run %s, %q, %s; want the same agent, back", a.ID, a.RunID, a.Detail, a.Intent)
	}
	if n := len(f.Agents().Agents); n != 1 {
		t.Errorf("%d agents, want the one", n)
	}
	started := f.rec.eventsOf(a.ID, store.EventRunStarted)
	var p runPayload
	if len(started) != 1 || json.Unmarshal(started[0].Payload, &p) != nil || !p.Afresh || summary(started[0], model.HarnessClaude) != "a new process: attn started its conversation afresh" {
		t.Errorf("its new process: %+v", started)
	}
	resumed := f.rec.eventsOf(a.ID, store.EventResumed)
	if len(resumed) != 1 || summary(resumed[0], model.HarnessClaude) != "attn's tmux had stopped: attn started it again there; it had no conversation yet" {
		t.Errorf("its resume's event: %+v", resumed)
	}
	if !strings.Contains(f.logs.String(), `"msg":"resumed an agent in attn's tmux","agent":"`+a.ID+`","run":"`+res.Op.Run+`","fresh":true`) {
		t.Errorf("the log doesn't say it started afresh:\n%s", f.logs.String())
	}

	f.ResumeAfresh(res.Op.ID, false, t0.Add(5*time.Minute))
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarted || !op.Fresh {
		t.Errorf("set once ended: %+v, %v; want it as it ended", op, err)
	}
}

// A resume taken fresh whose transcript exists after all becomes a resume,
// including one a previous daemon left. If its Claude exits first, the reason
// shows --resume, which Claude takes for a transcript.
func TestResumeAfreshFindsATranscript(t *testing.T) {
	f, res := unbegunLost(t)
	f.ResumeAfresh(res.Op.ID, false, t0.Add(2*time.Minute))
	if op, err := f.Operation(res.Op.ID); err != nil || op.Fresh || op.State != model.OperationStarting || op.Detail != "resumed after a restart" {
		t.Errorf("its transcript there: %+v, %v; want it a resume", op, err)
	}
	if a := f.agent("pid:42:1"); a.Detail != "resuming it in attn's tmux" {
		t.Errorf("as attn resumes it: %q", a.Detail)
	}
	if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(2*time.Minute)); !errors.Is(err, ErrCantResume) ||
		err.Error() != "attn is resuming it already: it's on the board as it starts" {
		t.Errorf("u as attn resumes it: %v", err)
	}
	if !strings.Contains(f.logs.String(), `"msg":"resuming an agent attn never saw begin: its transcript is there"`) {
		t.Errorf("the log doesn't say why it resumes it:\n%s", f.logs.String())
	}

	g, left := unbegunLost(t)
	g.ResumeAfresh(left.Op.ID, true, t0.Add(2*time.Minute))
	g.restart()
	g.Apply(snapshot(), t0.Add(3*time.Minute))
	open := g.OpenResumes(t0.Add(3 * time.Minute))
	if len(open) != 1 || !open[0].Op.Fresh || open[0].Begun {
		t.Fatalf("left: %+v; want it, fresh, its conversation not begun", open)
	}
	g.ResumeAfresh(left.Op.ID, false, t0.Add(3*time.Minute))
	if op, err := g.Operation(left.Op.ID); err != nil || op.Fresh || op.Detail != "resumed after a restart" {
		t.Errorf("left, its transcript there now: %+v, %v; want it a resume", op, err)
	}
	g.ResumeStarted(left.Op.ID, t0.Add(4*time.Minute))
	g.JudgeHosting(node.Hosting{Server: server2, Runs: []string{left.Op.Run}}, t0.Add(4*time.Minute))
	g.JudgeHosting(node.Hosting{Server: server2}, t0.Add(5*time.Minute))
	why := "Claude exited as it resumed it; to see why, run this in a terminal: cd /Users/test/projects/pid:42:1 && claude --resume " + left.Session
	if a := g.agent("pid:42:1"); a.Detail != "couldn't resume: "+why {
		t.Errorf("its Claude exited first: %q", a.Detail)
	}
	failed := g.rec.eventsOf(AgentID("local", "pid:42:1"), store.EventResumeFailed)
	if len(failed) != 1 || summary(failed[0], model.HarnessClaude) != "attn couldn't resume its conversation: "+why {
		t.Errorf("its events: %+v", failed)
	}
}

// An agent you ask back whose conversation never began starts afresh too, and
// its card and failure reason say so.
func TestBeginResumeAfresh(t *testing.T) {
	f, res := unbegunLost(t)
	f.ResumeFailed(res.Op.ID, Reason{Cause: "folder_gone", Text: "its folder, /Users/test/projects/pid:42:1, is gone"}, t0.Add(3*time.Minute))
	u, ok, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(4*time.Minute))
	if err != nil || !ok || u.Begun || u.Session != res.Session || !u.Op.Fresh {
		t.Fatalf("u: %+v, %v, %v; want its conversation, not begun, taken fresh", u, ok, err)
	}
	if a := f.agent("pid:42:1"); a.Detail != "starting it again in attn's tmux" {
		t.Errorf("as attn looks for its transcript: %q", a.Detail)
	}
	f.ResumeAfresh(u.Op.ID, true, t0.Add(4*time.Minute))
	if a := f.agent("pid:42:1"); a.Detail != "starting it again in attn's tmux" {
		t.Errorf("as attn starts it again: %q", a.Detail)
	}
	if op, err := f.Operation(u.Op.ID); err != nil || !op.Fresh || op.Detail != "" {
		t.Errorf("made fresh: %+v, %v; want no note, as for any u", op, err)
	}
	f.ResumeStarted(u.Op.ID, t0.Add(5*time.Minute))
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{u.Op.Run}}, t0.Add(5*time.Minute))
	f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(6*time.Minute))
	why := "Claude exited as it started it again; to see why, run this in a terminal: cd /Users/test/projects/pid:42:1 && claude --session-id " + res.Session
	if a := f.agent("pid:42:1"); a.Detail != "couldn't resume: "+why {
		t.Errorf("its Claude exited first: %q", a.Detail)
	}
	failed := f.rec.eventsOf(AgentID("local", "pid:42:1"), store.EventResumeFailed)
	if len(failed) != 2 || summary(failed[0], model.HarnessClaude) != "attn couldn't start it again: its folder, /Users/test/projects/pid:42:1, is gone" ||
		!strings.HasPrefix(summary(failed[1], model.HarnessClaude), "attn couldn't start it again: Claude exited as it started it again") {
		t.Errorf("its events: %+v", failed)
	}
}

// A resume starting its agent afresh whose run attn's tmux loses before Claude
// lists it fails as a fresh start, and its agent is resumed again, its
// conversation still not begun.
func TestResumeAfreshLost(t *testing.T) {
	f, res := unbegunLost(t)
	f.ResumeAfresh(res.Op.ID, true, t0.Add(2*time.Minute))
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(3*time.Minute))
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(4*time.Minute))
	if len(j.Resumes) != 1 || j.Resumes[0].Begun {
		t.Fatalf("judged %+v, want its agent resumed again, not begun", j)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != "attn's tmux stopped as it started it again" {
		t.Errorf("the resume lost: %+v, %v", op, err)
	}
	failed := f.rec.eventsOf(AgentID("local", "pid:42:1"), store.EventResumeFailed)
	if len(failed) != 1 || summary(failed[0], model.HarnessClaude) != "attn couldn't start it again: attn's tmux stopped as it started it again" {
		t.Errorf("its events: %+v", failed)
	}
}
