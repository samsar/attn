package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// eventWords is the Events tab's text for agent id, oldest first.
func (f *fixture) eventWords(t *testing.T, id string) []string {
	t.Helper()
	page, err := f.srv.opts.State.Events(id, 0, state.MaxEvents)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range slices.Backward(page.Events) {
		out = append(out, e.Summary)
	}
	return out
}

// A lost agent comes back as its conversation allows: one that had begun is
// resumed from its transcript and can't be without it; one that never began
// (no message sent) is begun afresh without one, with claude --session-id
// and its run's arguments minus the prompt, as the same agent, its card
// saying it started again after a restart. With a transcript, which proves
// it began, it is resumed.
func TestRecoverAfresh(t *testing.T) {
	for _, tt := range []struct {
		name              string
		begun, transcript bool
		resume, begin     bool
		why               string
	}{
		{name: "begun, its transcript there", begun: true, transcript: true, resume: true},
		{name: "begun, its transcript gone", begun: true, why: "its conversation's transcript is gone"},
		{name: "never begun, a transcript there", transcript: true, resume: true},
		{name: "never begun, no transcript", begin: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, runs := hosting(t, sqlitetest.Open(t), tt.begun, "pid:1:1")
			r := runs["pid:1:1"]
			f.lose()
			if !tt.transcript {
				f.node.transcripts = nil
			}
			f.startResumed()
			f.srv.recover(t.Context())

			id, a := state.AgentID("local", "pid:1:1"), f.agentOf(t, "pid:1:1")
			opID := operationID(t, "restart:"+r.RunID)
			op, err := f.srv.opts.State.Operation(opID)
			if tt.why != "" {
				if len(f.node.Starts()) != 0 || a.Detail != "couldn't resume: "+tt.why || err != nil || op.State != model.OperationFailed || op.Detail != tt.why {
					t.Errorf("%d starts, the agent %q, its resume %+v, %v; want nothing started, saying why", len(f.node.Starts()), a.Detail, op, err)
				}
				return
			}
			want := node.RunSpec{Harness: "claude", ID: state.RunID("restart:" + r.RunID), Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}, Env: loginEnv}
			if tt.begin {
				want.Begin = r.Conversation.SessionID
			} else {
				want.Resume = r.Conversation.SessionID
			}
			if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) {
				t.Errorf("started %+v\nwant %+v", f.node.Starts(), want)
			}
			detail := "resumed after a restart"
			if tt.begin {
				detail = "started again after a restart"
			}
			if a.ID != id || a.RunID != want.ID || a.SessionID != r.Conversation.SessionID || a.Detail != detail || !a.Hosted() {
				t.Errorf("the agent: %s, run %s, its conversation the same %v, %q, hosted %v", a.ID, a.RunID, a.SessionID == r.Conversation.SessionID, a.Detail, a.Hosted())
			}
			if err != nil || op.State != model.OperationStarted || op.Fresh != tt.begin {
				t.Errorf("its resume: %+v, %v", op, err)
			}
			if !tt.begin {
				return
			}
			if n := len(f.srv.opts.State.Agents().Agents); n != 1 {
				t.Errorf("%d agents on the board, want the one", n)
			}
			d, err := f.srv.opts.State.Agent(id)
			if err != nil || d.Conversations != 1 {
				t.Errorf("its conversations: %+v, %v; want the one it never began", d, err)
			}
			words := f.eventWords(t, id)
			for _, w := range []string{"a new process: attn started its conversation afresh", "attn's tmux had stopped: attn started it again there; it had no conversation yet"} {
				if !slices.Contains(words, w) {
					t.Errorf("its events %q don't say %q", words, w)
				}
			}
		})
	}
}

// A resume a daemon left while starting its agent afresh (it stopped as the
// node started the run) is judged anew by the next daemon, which starts it
// again under its run id: afresh with claude --session-id while the
// transcript is still missing, or resumed once a transcript exists (a first
// message reached the Claude the last daemon started). Either way it is the
// same agent, its card saying how it came back.
func TestRecoverAfreshAfterACrash(t *testing.T) {
	for _, tt := range []struct {
		name       string
		transcript bool
		detail     string
	}{
		{"its transcript missing still", false, "started again after a restart"},
		{"a transcript there now", true, "resumed after a restart"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := sqlitetest.Open(t)
			f, runs := unbegunFixture(t, db, "pid:1:1")
			r := runs["pid:1:1"]
			f.lose()
			f.node.transcripts = nil
			stopping, stop := context.WithCancel(t.Context())
			f.node.start = func(context.Context, node.RunSpec) (node.Started, error) {
				stop()
				return node.Started{}, fmt.Errorf("start run: %w", context.Canceled)
			}
			f.srv.recover(stopping)
			opID := operationID(t, "restart:"+r.RunID)
			if op, err := f.srv.opts.State.Operation(opID); err != nil || op.State != model.OperationStarting || !op.Fresh {
				t.Fatalf("cut short: %+v, %v; want it starting still, fresh", op, err)
			}

			again := newFixture(t, func(o *Options) {
				o.State = newTestState(t, db, func(so *state.Options) { so.Hosts = true })
				o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
			})
			if tt.transcript {
				again.node.transcripts = present{}
			}
			again.startResumed()
			again.srv.resume(t.Context(), again.srv.opts.State.OpenResumes(testNow))

			want := node.RunSpec{Harness: "claude", ID: state.RunID("restart:" + r.RunID), Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}, Env: loginEnv}
			if tt.transcript {
				want.Resume = r.Conversation.SessionID
			} else {
				want.Begin = r.Conversation.SessionID
			}
			if !slices.EqualFunc(again.node.Starts(), []node.RunSpec{want}, sameSpec) {
				t.Errorf("started %+v\nwant %+v", again.node.Starts(), want)
			}
			if op, err := again.srv.opts.State.Operation(opID); err != nil || op.State != model.OperationStarted || op.Fresh == tt.transcript {
				t.Errorf("its resume: %+v, %v; want it started, fresh %v", op, err, !tt.transcript)
			}
			a := again.agentOf(t, "pid:1:1")
			if a.ID != state.AgentID("local", "pid:1:1") || a.RunID != want.ID || a.Detail != tt.detail {
				t.Errorf("the agent: %s, run %s, %q; want the same, %q", a.ID, a.RunID, a.Detail, tt.detail)
			}
			if n := len(again.srv.opts.State.Agents().Agents); n != 1 {
				t.Errorf("%d agents on the board, want the one", n)
			}
		})
	}
}

// u on an agent whose conversation never began, done once its Claude ended,
// starts it afresh in attn's tmux as the same, active agent: the answer's
// resume is fresh and its events say attn started it again. Its Claude
// exiting at start says so, with the command that shows why. Once a message
// is sent the conversation has begun, and lost without a transcript it
// can't come back.
func TestResumeAfresh(t *testing.T) {
	f, runs := unbegunFixture(t, sqlitetest.Open(t), "pid:1:1")
	r := runs["pid:1:1"]
	id := state.AgentID("local", "pid:1:1")
	f.archiveEnding(t, "pid:1:1", model.ActionDone)
	f.node.transcripts = nil
	f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, node.ErrExited }

	rec := f.post(t, "pid:1:1", model.ActionResume, "k-exits", "")
	why := "Claude exited as it started it again; to see why, run this in a terminal: cd " + r.Cwd + " && claude --session-id " + r.Conversation.SessionID
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusConflict || p.Type != model.ProblemCantResume || p.Detail != why {
		t.Errorf("its Claude exiting: %d %+v", rec.Code, p)
	}
	if words := f.eventWords(t, id); !slices.Contains(words, "attn couldn't start it again: "+why) {
		t.Errorf("its events %q don't say it couldn't start it again", words)
	}

	f.startResumed()
	rec = f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
	res := decode[model.ActionResult](t, rec, "application/json")
	if rec.Code != http.StatusOK || res.Agent.ID != id || res.Agent.RunID != state.RunID("k-u") || res.Agent.Intent != model.IntentActive {
		t.Errorf("u: %d %+v", rec.Code, res.Agent)
	}
	if op := res.Operation; op == nil || op.State != model.OperationStarted || !op.Fresh {
		t.Errorf("its resume: %+v; want it started, fresh", op)
	}
	want := node.RunSpec{Harness: "claude", ID: state.RunID("k-u"), Dir: r.Cwd, Args: []string{"--model", "opus", "fix the parser"}, Env: loginEnv, Begin: r.Conversation.SessionID}
	if starts := f.node.Starts(); len(starts) != 2 || !sameSpec(starts[1], want) {
		t.Errorf("started %+v\nwant %+v last", starts, want)
	}
	words := f.eventWords(t, id)
	for _, w := range []string{"done → active · attn started it again", "you brought it back: attn started it again in attn's tmux; it had no conversation yet"} {
		if !slices.Contains(words, w) {
			t.Errorf("its events %q don't say %q", words, w)
		}
	}

	// A message is sent: its turn runs, and the conversation has begun.
	working := f.node.Snapshot().Runs[0]
	working.Activity, working.Because = model.ActivityRunning, ""
	f.node.set(working)
	f.srv.Sync()
	f.srv.recover(t.Context())
	f.lose()
	f.srv.recover(t.Context())
	if a := f.agentOf(t, "pid:1:1"); a.Detail != "couldn't resume: its conversation's transcript is gone" || len(f.node.Starts()) != 2 {
		t.Errorf("lost once begun, its transcript gone: %q, %d starts; want it not started, saying why", a.Detail, len(f.node.Starts()))
	}
}

// u on an agent you ran in your own tab, whose conversation never began,
// starts it afresh in attn's tmux, in its folder, with no arguments: the
// same agent, hosted from then on.
func TestResumeAfreshAnAgentOfYours(t *testing.T) {
	run := testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	run.Cwd, run.Conversation.Title = t.TempDir(), ""
	f := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts, so.Log = true, o.Log })
		o.LoginEnv = func(context.Context) ([]string, error) { return loginEnv, nil }
	}, run)
	f.node.set()
	f.srv.Sync()
	f.startResumed()

	rec := f.post(t, "pid:1:1", model.ActionResume, "k-u", "")
	res := decode[model.ActionResult](t, rec, "application/json")
	if rec.Code != http.StatusOK || res.Agent.ID != state.AgentID("local", "pid:1:1") || !res.Agent.Hosted() || res.Operation == nil || !res.Operation.Fresh {
		t.Errorf("u: %d %+v, %+v", rec.Code, res.Agent, res.Operation)
	}
	want := node.RunSpec{Harness: "claude", ID: state.RunID("k-u"), Dir: run.Cwd, Env: loginEnv, Begin: run.Conversation.SessionID}
	if !slices.EqualFunc(f.node.Starts(), []node.RunSpec{want}, sameSpec) {
		t.Errorf("started %+v\nwant %+v", f.node.Starts(), want)
	}
	if !strings.Contains(f.log.String(), `"msg":"resumed an agent in attn's tmux"`) {
		t.Errorf("the log doesn't say it's back:\n%s", f.log.String())
	}
}
