package state

import (
	"context"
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
	// yoursRun is a Claude you started in an iTerm2 tab; movedRun is the
	// process a move starts in attn's tmux, carrying its conversation on.
	yoursRun = "pid:4242:1"
	movedRun = "pid:4300:2"
)

// yoursArgs is the arguments your Claude was started with, as the node read
// them, which a resume carries over.
var yoursArgs = []string{"--model", "opus"}

// yours returns your Claude, with activity a and reason b, its arguments read.
func yours(a model.Activity, b model.Because) node.Run {
	r := inITerm2(run(yoursRun, a, b))
	r.PID, r.Args, r.ArgsRead = 4242, yoursArgs, true
	return r
}

// moved returns the process a move started in attn's tmux, with run id runID,
// at its prompt.
func moved(runID string) node.Run {
	r := withSession(hosted(run(movedRun, model.ActivityNeedsYou, model.BecauseTurnDone), runID), "session-"+yoursRun)
	r.Cwd = "/Users/test/projects/" + yoursRun
	return r
}

// moveFixture follows your Claude at its prompt, as of t0, on a node that
// starts runs.
func moveFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.hosts = true
	f.restart()
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	return f
}

// beginMove moves your agent under a fresh key, failing the test if refused.
func (f *fixture) beginMove(now time.Time) model.Operation {
	f.t.Helper()
	op, taken, err := f.BeginMove(AgentID("local", yoursRun), nextKey(), now)
	if err != nil || !taken {
		f.t.Fatalf("BeginMove = %+v, %v, %v", op, taken, err)
	}
	return op
}

// moveStep returns the one due move step, failing the test otherwise.
func (f *fixture) moveStep() MoveStep {
	f.t.Helper()
	steps := f.MoveSteps()
	if len(steps) != 1 {
		f.t.Fatalf("%d move steps due, want one: %+v", len(steps), steps)
	}
	return steps[0]
}

// noMoveStep fails the test if a move step is due.
func (f *fixture) noMoveStep(why string) {
	f.t.Helper()
	if steps := f.MoveSteps(); len(steps) != 0 {
		f.t.Fatalf("%s: move steps due %+v, want none", why, steps)
	}
}

// ended returns your Claude gone, as a SIGTERM leaves it: its hooks say its
// terminal closed (SessionEnd other).
func ended() node.Snapshot {
	s := snapshot()
	s.Health = withClaude(s.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	s.Exits = map[string]model.Exit{yoursRun: model.ExitClosed}
	return s
}

// moveEventsOf returns your agent's move events and its runs' ends, as the
// Events tab words them, oldest first.
func (f *fixture) moveEventsOf() []string {
	events := f.rec.eventsOf(AgentID("local", yoursRun), store.EventMoveAsked, store.EventMoved, store.EventMoveFailed,
		store.EventMoveSkipped, store.EventRunEnded, store.EventResumed, store.EventResumeFailed)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, summary(e, model.HarnessClaude))
	}
	return out
}

// A move at its agent's safe point ends your Claude and resumes its
// conversation in attn's tmux as the same hosted agent; the exit isn't counted
// as yours.
func TestMoveIntoAttn(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	if _, err := f.Act(id, model.ActionEdit, model.ActionRequest{Title: new("the fixer")}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	op := f.beginMove(t0.Add(2 * time.Second))
	want := &model.RunPlace{Host: "local", Runtime: model.RuntimeAdopted, Run: yoursRun}
	if op.Kind != model.OperationMove || op.State != model.OperationWaiting || op.Run == "" || op.From == nil || op.To == nil ||
		*op.From != *want || *op.To != (model.RunPlace{Host: "local", Runtime: model.RuntimeTmux, Run: op.Run}) {
		t.Fatalf("taken: %+v, from %+v, to %+v", op, op.From, op.To)
	}
	step := f.moveStep()
	if step.Run != yoursRun || step.Resume.Session != "session-"+yoursRun || step.Resume.Dir != "/Users/test/projects/"+yoursRun ||
		!slices.Equal(step.Resume.Args, yoursArgs) || !step.Resume.New {
		t.Fatalf("the step: %+v; want your Claude to end, then its conversation, folder and arguments", step)
	}
	f.noMoveStep("handed already")
	if a := f.agent(yoursRun); a.Move == nil || a.Move.State != model.OperationWaiting || a.Move.Waits != "" ||
		a.Detail != "needs_you · will move into attn" {
		t.Errorf("about to begin: move %+v, detail %q", a.Move, a.Detail)
	}
	ending, ok := f.BeginEnd(op.ID, t0.Add(3*time.Second))
	if !ok || ending != yoursRun {
		t.Fatalf("BeginEnd = %q, %v", ending, ok)
	}
	if a := f.agent(yoursRun); a.Move.State != model.OperationEnding || a.Detail != "needs_you · moving into attn" {
		t.Errorf("ending: move %+v, detail %q", a.Move, a.Detail)
	}

	// Your Claude ends, its hooks saying its terminal closed.
	f.Apply(ended(), t0.Add(4*time.Second))
	a := f.agent(yoursRun)
	if a.State != model.StateNeedsYou || a.Intent != model.IntentActive || a.Detail != noteMoving {
		t.Errorf("between its processes: %s (%s), %q; want it on the board, needing you, moving", a.State, a.Intent, a.Detail)
	}
	res, ok := f.MoveEnded(op.ID, nil, t0.Add(5*time.Second))
	if !ok || res.Op.State != model.OperationStarting || res.Op.Run != op.Run || !slices.Equal(res.Args, yoursArgs) ||
		res.Session != "session-"+yoursRun || res.Begun != f.begunOf(yoursRun) {
		t.Fatalf("MoveEnded = %+v, %v; want its resume, starting", res, ok)
	}
	live := f.liveHosted()
	if len(live) != 1 || live[0].RunID != op.Run || live[0].AgentID != id || !slices.Equal(live[0].Args, yoursArgs) {
		t.Errorf("hosted runs: %+v; want the one the move starts, with your arguments", live)
	}
	if a := f.agent(yoursRun); a.Move == nil || a.Move.State != model.OperationStarting || a.Detail != noteMoving {
		t.Errorf("starting: move %+v, detail %q", a.Move, a.Detail)
	}
	if got := f.ResumeStarted(op.ID, t0.Add(6*time.Second)); got.State != model.OperationStarting {
		t.Errorf("started, not seen yet: %+v", got)
	}

	// The poll shows its run in attn's tmux: the same agent, hosted.
	f.Apply(snapshot(moved(op.Run)), t0.Add(7*time.Second))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted || got.From == nil {
		t.Errorf("once Claude listed it: %+v, %v", got, err)
	}
	a = f.agent(yoursRun)
	if a.ID != id || a.Runtime != model.RuntimeTmux || a.RunID != op.Run || a.Move != nil || a.Title != "the fixer" || a.Detail != "needs_you" {
		t.Errorf("moved: %s, runtime %q, run %q, move %+v, title %q, detail %q", a.ID, a.Runtime, a.RunID, a.Move, a.Title, a.Detail)
	}
	events := []string{
		"you asked attn to move it into its tmux once it can",
		"its process ended: attn ended it to move it into its tmux",
		"attn moved it into its tmux: its Claude ended in your tab, its conversation resumed there",
	}
	if got := f.moveEventsOf(); strings.Join(got, "|") != strings.Join(events, "|") {
		t.Errorf("events\n %q\nwant\n %q", got, events)
	}
}

// A move is refused, recording nothing, for each case cantMove names; a retry
// under its key returns its operation, and a key reused for another agent is
// refused.
func TestMoveRefused(t *testing.T) {
	job := yours(model.ActivityRunning, "")
	job.Kind = model.KindBackground
	unread := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	unread.Args, unread.ArgsRead = nil, false
	for _, tt := range []struct {
		name string
		run  node.Run
		why  string
	}{
		{"hosted", hosted(yours(model.ActivityNeedsYou, model.BecauseTurnDone), "r-0123456789ab"), "attn hosts it already: it runs in attn's tmux"},
		{"a background job", job, "it runs as a background job of Claude's, in no terminal of yours"},
		{"no conversation", withSession(yours(model.ActivityNeedsYou, model.BecauseTurnDone), ""), "Claude hasn't given it a conversation to resume yet"},
		{"its arguments unread", unread, "attn couldn't read the arguments its Claude was started with, so moving it would lose them"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.hosts = true
			f.restart()
			f.Apply(snapshot(tt.run), t0)
			_, _, err := f.BeginMove(AgentID("local", yoursRun), nextKey(), t0.Add(time.Second))
			if !errors.Is(err, ErrCantMove) || err.Error() != tt.why {
				t.Errorf("BeginMove: %v; want %q", err, tt.why)
			}
			if _, _, err := f.MoveSource(AgentID("local", yoursRun)); !errors.Is(err, ErrCantMove) {
				t.Errorf("MoveSource: %v; want refused", err)
			}
		})
	}

	nowhere := newFixture(t)
	nowhere.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	if _, _, err := nowhere.BeginMove(AgentID("local", yoursRun), nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) {
		t.Errorf("where attn starts no runs: %v", err)
	}

	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	if run, harness, err := f.MoveSource(id); err != nil || run != yoursRun || harness != model.HarnessClaude {
		t.Errorf("MoveSource = %q of %q, %v; want your Claude", run, harness, err)
	}
	key := nextKey()
	op, taken, err := f.BeginMove(id, key, t0.Add(time.Second))
	if err != nil || !taken {
		t.Fatal(err)
	}
	if again, taken, err := f.BeginMove(id, key, t0.Add(2*time.Second)); err != nil || taken || again.ID != op.ID {
		t.Errorf("retried: %+v, %v, %v; want the move taken", again, taken, err)
	}
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantMove) || err.Error() != "attn is moving it already" {
		t.Errorf("a second move: %v", err)
	}
	if _, _, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Second)); err != nil {
		t.Errorf("u on it, its process live: %v", err)
	}
	f.Apply(snapshot(run("pid:9:9", model.ActivityRunning, "")), t0.Add(3*time.Second))
	if _, _, err := f.BeginMove(AgentID("local", "pid:9:9"), key, t0.Add(4*time.Second)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("its key for another agent: %v", err)
	}

	archived := moveFixture(t)
	archived.act(yoursRun, model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	if _, _, err := archived.BeginMove(id, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantMove) {
		t.Errorf("archived: %v", err)
	}
	gone := moveFixture(t)
	gone.Apply(snapshot(), t0.Add(time.Second))
	if _, _, err := gone.BeginMove(id, nextKey(), t0.Add(2*time.Second)); !errors.Is(err, ErrCantMove) && !errors.Is(err, ErrNotFound) {
		t.Errorf("its process ended: %v", err)
	}
	if got := f.rec.eventsOf(AgentID("local", "pid:9:9"), store.EventMoveAsked); len(got) != 0 {
		t.Errorf("refusals recorded %d moves", len(got))
	}
}

// A move waits for its agent's safe point, as a restart does, saying what for,
// its card saying it will move; once there, its step is due. It never cuts a
// turn or a question short.
func TestMoveWaitsForItsSafePoint(t *testing.T) {
	for _, tt := range []struct {
		name  string
		run   node.Run
		waits string
	}{
		{"its turn", yours(model.ActivityRunning, ""), waitsTurn},
		{"a shell it left", withShellLeft(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), waitsWork},
		{"a question", yours(model.ActivityNeedsYou, model.BecauseQuestion), waitsYou},
		{"unknown", yours(model.ActivityUnknown, ""), waitsUnknown},
		{"not all of it seen", func() node.Run {
			r := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
			r.Unsure = true
			return r
		}(), waitsUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := moveFixture(t)
			f.Apply(snapshot(tt.run), t0.Add(time.Second))
			op := f.beginMove(t0.Add(2 * time.Second))
			f.noMoveStep("waiting")
			if a := f.agent(yoursRun); a.Move == nil || a.Move.Waits != tt.waits || !strings.HasSuffix(a.Detail, " · will move into attn") {
				t.Errorf("its view: move %+v, detail %q; want it waiting for %q", a.Move, a.Detail, tt.waits)
			}
			f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
			if f.moveStep().Op.ID != op.ID {
				t.Error("the step is another move's")
			}
		})
	}

	// Due, then at work again before it ends: BeginEnd says no, and the step
	// comes again at the next safe point.
	f := moveFixture(t)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(2*time.Second))
	if _, ok := f.BeginEnd(op.ID, t0.Add(3*time.Second)); ok {
		t.Error("BeginEnd at work: ok")
	}
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, t0.Add(time.Minute)); !ok {
		t.Error("BeginEnd at its next safe point refused")
	}
}

// seenAt is s, its harnesses last seen at at.
func seenAt(s node.Snapshot, at time.Time) node.Snapshot {
	s.Health.Harnesses = slices.Clone(s.Health.Harnesses)
	for i := range s.Health.Harnesses {
		s.Health.Harnesses[i].LastSuccess = at
	}
	return s
}

// A step whose caller couldn't look at the agent anew, or that attn.db didn't
// take, is due again once a later look has succeeded, and not before, or the
// caller would look again and again: a move's, and a restart's.
func TestAStepPutOff(t *testing.T) {
	idle := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	f := moveFixture(t)
	f.Apply(seenAt(snapshot(idle), t0), t0)
	op := f.beginMove(t0.Add(time.Second))
	putOff := func(at time.Time) { f.PutOff(op.ID, at) }
	failed := func(at time.Time) {
		t.Helper()
		f.rec.fail(errors.New("disk full"))
		if _, ok := f.BeginEnd(op.ID, at); ok {
			t.Error("BeginEnd with attn.db failing: ok")
		}
		f.rec.fail(nil)
	}
	at := t0
	for _, back := range []func(time.Time){putOff, failed, putOff} {
		f.moveStep()
		back(at.Add(2 * time.Second))
		for i := range 3 {
			f.Apply(seenAt(snapshot(idle), at), at.Add(time.Duration(3+i)*time.Second))
			f.noMoveStep("no look since")
		}
		if a := f.agent(yoursRun); a.Move == nil || a.Move.State != model.OperationWaiting || a.Move.Waits != waitsLook {
			t.Errorf("put off: %+v", a.Move)
		}
		at = at.Add(15 * time.Second)
		f.Apply(seenAt(snapshot(idle), at), at)
	}
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, at.Add(time.Second)); !ok {
		t.Error("BeginEnd after a look: refused")
	}

	g := restartFixture(t)
	resting := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	g.Apply(seenAt(restartSnap(nil, resting), t0), t0)
	op = g.beginRestart(false, t0.Add(time.Second))
	putOff = func(at time.Time) { g.PutOff(op.ID, at) }
	failed = func(at time.Time) {
		g.rec.fail(errors.New("disk full"))
		if _, _, ok := g.BeginStart(op.ID, at); ok {
			t.Error("BeginStart with attn.db failing: ok")
		}
		g.rec.fail(nil)
	}
	at = t0
	for _, back := range []func(time.Time){putOff, failed} {
		g.step()
		back(at.Add(2 * time.Second))
		for i := range 3 {
			g.Apply(seenAt(restartSnap(nil, resting), at), at.Add(time.Duration(3+i)*time.Second))
			g.noStep("no look since")
		}
		if a := g.agent(restartRun); a.Restart == nil || a.Restart.State != model.OperationWaiting || a.Restart.Waits != waitsLook {
			t.Errorf("put off: %+v", a.Restart)
		}
		at = at.Add(15 * time.Second)
		g.Apply(seenAt(restartSnap(nil, resting), at), at)
	}
	g.step()
	if _, _, ok := g.BeginStart(op.ID, at.Add(time.Second)); !ok {
		t.Error("BeginStart after a look: refused")
	}
}

// A move's step says when the Claude it ends is gone already, as its caller then
// needs no look first: a daemon left it ending, and it has exited since, also
// where a look had failed before that was seen.
func TestAMoveSaysItsClaudeIsGone(t *testing.T) {
	idle := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	f := moveFixture(t)
	f.Apply(seenAt(snapshot(idle), t0), t0)
	op := f.beginMove(t0.Add(time.Second))
	if step := f.moveStep(); step.Gone {
		t.Errorf("at its prompt: %+v; want it there", step)
	}
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	f.restart()
	f.Apply(seenAt(snapshot(idle), t0), t0.Add(3*time.Second))
	if step := f.moveStep(); step.Gone {
		t.Errorf("left ending, at its prompt: %+v; want it there", step)
	}
	f.PutOff(op.ID, t0.Add(4*time.Second))
	f.Apply(seenAt(snapshot(idle), t0), t0.Add(5*time.Second))
	f.noMoveStep("no look since")
	f.Apply(seenAt(ended(), t0), t0.Add(6*time.Second))
	if step := f.moveStep(); !step.Gone {
		t.Errorf("exited since: %+v; want it gone", step)
	}
}

// A session you resumed yourself before attn did, in a terminal of yours as no
// daemon ran, say, is never resumed beside that process: a move that a daemon
// left ending is over, whenever the new process shows.
func TestAMoveWhoseSessionYouResumed(t *testing.T) {
	idle := snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone))
	resumed := func(a model.Activity) node.Snapshot {
		r := withSession(inITerm2(run("pid:4250:3", a, model.BecauseTurnDone)), "session-"+yoursRun)
		r.PID, r.Cwd = 4250, "/Users/test/projects/"+yoursRun
		return snapshot(r)
	}
	for _, tt := range []struct {
		name string
		// take takes the move op up on the daemon that finds it ending, and
		// resumes nothing.
		take func(f *fixture, op string)
	}{
		{"as no daemon ran", func(f *fixture, _ string) {
			f.Apply(resumed(model.ActivityNeedsYou), t0.Add(time.Minute))
		}},
		{"as no daemon ran, and at work", func(f *fixture, _ string) {
			f.Apply(resumed(model.ActivityRunning), t0.Add(time.Minute))
		}},
		{"as its step is due", func(f *fixture, _ string) {
			f.Apply(idle, t0.Add(time.Minute))
			f.Apply(resumed(model.ActivityNeedsYou), t0.Add(2*time.Minute))
		}},
		{"right before attn ends the old one", func(f *fixture, op string) {
			f.Apply(ended(), t0.Add(time.Minute))
			f.moveStep()
			f.Apply(resumed(model.ActivityNeedsYou), t0.Add(2*time.Minute))
			if run, ok := f.BeginEnd(op, t0.Add(2*time.Minute)); ok {
				t.Errorf("BeginEnd = %q; want it refused", run)
			}
		}},
		{"as attn waited for the old one", func(f *fixture, op string) {
			f.Apply(idle, t0.Add(time.Minute))
			f.moveStep()
			f.BeginEnd(op, t0.Add(time.Minute))
			f.Apply(resumed(model.ActivityNeedsYou), t0.Add(2*time.Minute))
			if res, ok := f.MoveEnded(op, nil, t0.Add(2*time.Minute)); ok {
				t.Errorf("MoveEnded = %+v; want nothing resumed", res)
			}
		}},
		{"as the old one outlived attn's wait", func(f *fixture, op string) {
			f.Apply(idle, t0.Add(time.Minute))
			f.moveStep()
			f.BeginEnd(op, t0.Add(time.Minute))
			f.MoveEnded(op, node.ErrNotExited, t0.Add(2*time.Minute))
			f.Apply(resumed(model.ActivityNeedsYou), t0.Add(3*time.Minute))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := moveFixture(t)
			op := f.beginMove(t0.Add(time.Second))
			f.moveStep()
			f.BeginEnd(op.ID, t0.Add(2*time.Second))
			f.restart()
			tt.take(f, op.ID)
			f.noMoveStep("it runs in a process of yours")
			if got, _ := f.Operation(op.ID); got.State != model.OperationSkipped || got.Detail != whyMoveOtherRun {
				t.Errorf("the move: %+v; want it skipped, %q", got, whyMoveOtherRun)
			}
			if a := f.agent(yoursRun); a.PID != 4250 || a.Move != nil || strings.HasPrefix(a.Detail, "couldn't resume") {
				t.Errorf("the agent: %+v; want it in your process, no move open", a)
			}
		})
	}
}

// A move can be called off while it waits, never once attn is ending its
// Claude; with none open there is nothing to call off.
func TestCancelMove(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(time.Second))
	op := f.beginMove(t0.Add(2 * time.Second))
	got, err := f.CancelMove(id, t0.Add(3*time.Second))
	if err != nil || got.ID != op.ID || got.State != model.OperationSkipped || got.Detail != whyMoveCalledOff {
		t.Errorf("CancelMove = %+v, %v", got, err)
	}
	if a := f.agent(yoursRun); a.Move != nil || a.Detail != "running" {
		t.Errorf("called off: move %+v, detail %q", a.Move, a.Detail)
	}
	if _, err := f.CancelMove(id, t0.Add(4*time.Second)); !errors.Is(err, ErrCantMove) {
		t.Errorf("none open: %v", err)
	}
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	op = f.beginMove(t0.Add(time.Minute))
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, t0.Add(time.Minute)); !ok {
		t.Fatal("BeginEnd refused")
	}
	if _, err := f.CancelMove(id, t0.Add(time.Minute)); !errors.Is(err, ErrCantMove) || err.Error() != "attn is moving it now: it can't be called off" {
		t.Errorf("ending: %v", err)
	}
	if got := f.moveEventsOf(); !slices.Contains(got, "the move was called off: you called it off") {
		t.Errorf("events %q", got)
	}

	// Its Claude outlived End's wait: nothing will start, and the move can be
	// called off, leaving that Claude as is and yours again.
	f.MoveEnded(op.ID, fmt.Errorf("%w: pid 4242", node.ErrNotExited), t0.Add(2*time.Minute))
	if a := f.agent(yoursRun); a.Move == nil || !a.Move.NotExited || !a.Move.CanCallOff() {
		t.Errorf("outlived: move %+v, want it saying so", a.Move)
	}
	got, err = f.CancelMove(id, t0.Add(3*time.Minute))
	if err != nil || got.ID != op.ID || got.State != model.OperationSkipped {
		t.Errorf("CancelMove of an outlived move = %+v, %v", got, err)
	}
	if a := f.agent(yoursRun); a.Move != nil || a.Runtime != "" || a.Detail != "needs_you" {
		t.Errorf("called off: move %+v, runtime %q, detail %q; want it as it was", a.Move, a.Runtime, a.Detail)
	}
	f.Apply(ended(), t0.Add(4*time.Minute))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationSkipped {
		t.Errorf("once its Claude ended: %+v, %v; want it called off still", got, err)
	}
	if a, ok := f.find(yoursRun); ok && (a.Detail == noteMoving || strings.HasPrefix(a.Detail, "couldn't resume")) {
		t.Errorf("its Claude ending once called off: %q, want it yours", a.Detail)
	}
}

// What your Claude's hooks say as attn ends it, including your /exit at that
// moment, or nothing at all, isn't counted as yours: the agent stays active on
// the board as attn moves it, never done or exited.
func TestMoveEndIsNothingOfYours(t *testing.T) {
	for _, exit := range []model.Exit{model.ExitOnPurpose, model.ExitClosed, ""} {
		t.Run(string(exit), func(t *testing.T) {
			f := moveFixture(t)
			op := f.beginMove(t0.Add(time.Second))
			f.moveStep()
			f.BeginEnd(op.ID, t0.Add(2*time.Second))
			gone := ended()
			gone.Exits = map[string]model.Exit{yoursRun: exit}
			f.Apply(gone, t0.Add(3*time.Second))
			a := f.agent(yoursRun)
			if a.Intent != model.IntentActive || a.State != model.StateNeedsYou || a.Detail != noteMoving {
				t.Errorf("ended as attn moves it: %s (%s), %q", a.State, a.Intent, a.Detail)
			}
			rec, err := f.rec.Agent(t.Context(), a.ID)
			if err != nil || rec.Exit != "" || rec.Intent.Kind != model.IntentActive {
				t.Errorf("attn.db: exit %q, intent %s, %v; want nothing of yours", rec.Exit, rec.Intent.Kind, err)
			}
		})
	}
}

// Its Claude's end seen only once its resume has begun (the poll a beat behind
// End) isn't yours either, even as an on-purpose end, and its events say attn
// ended it to move it.
func TestMoveEndSeenAsItResumes(t *testing.T) {
	f := moveFixture(t)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	if _, ok := f.MoveEnded(op.ID, nil, t0.Add(3*time.Second)); !ok {
		t.Fatal("MoveEnded: no resume")
	}
	gone := ended()
	gone.Exits[yoursRun] = model.ExitOnPurpose
	f.Apply(gone, t0.Add(4*time.Second))
	if a := f.agent(yoursRun); a.Intent != model.IntentActive || a.State != model.StateNeedsYou || a.Detail != noteMoving {
		t.Errorf("its end seen as it resumes: %s (%s), %q", a.State, a.Intent, a.Detail)
	}
	if got := f.moveEventsOf(); !slices.Contains(got, "its process ended: attn ended it to move it into its tmux") {
		t.Errorf("events %q", got)
	}
}

// A move whose Claude ended by itself before attn began ending it is skipped,
// the end counted as yours as usual; one whose conversation another process
// carries on is skipped too.
func TestMoveClaudeEndedFirst(t *testing.T) {
	f := moveFixture(t)
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(time.Second))
	op := f.beginMove(t0.Add(2 * time.Second))
	gone := ended()
	gone.Exits[yoursRun] = model.ExitOnPurpose
	f.Apply(gone, t0.Add(3*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationSkipped || got.Detail != claudes(whyMoveEnded) {
		t.Errorf("its Claude ended first: %+v", got)
	}
	if a, ok := f.find(yoursRun); ok {
		t.Errorf("you ended it: still on the board, %s %q", a.State, a.Detail)
	}
}

// A Claude that outlives End's wait leaves the move ending, its card saying so
// and nothing started; once the poll has seen it end, the move fails, the agent
// needs you, and u resumes it in attn's tmux with its arguments.
func TestMoveOutlived(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	if _, ok := f.MoveEnded(op.ID, fmt.Errorf("%w: pid 4242", node.ErrNotExited), t0.Add(80*time.Second)); ok {
		t.Fatal("MoveEnded on a Claude that hasn't exited: a resume to start")
	}
	if a := f.agent(yoursRun); a.Detail != "the Claude attn ended to move it hasn't exited (pid 4242)" {
		t.Errorf("outlived: %q", a.Detail)
	}
	f.noMoveStep("outlived")
	f.Apply(ended(), t0.Add(90*time.Second))
	got, _ := f.Operation(op.ID)
	if got.State != model.OperationFailed || got.Detail != claudes(whyMoveOutlived) {
		t.Errorf("once it ended: %+v", got)
	}
	a := f.agent(yoursRun)
	if a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+claudes(whyMoveOutlived) {
		t.Errorf("after: %s, %q", a.State, a.Detail)
	}
	if !strings.Contains(f.logs.String(), `"cause":"not_exited"`) {
		t.Errorf("the log: %s", f.logs.String())
	}
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Minute))
	if err != nil || !ok || !slices.Equal(res.Args, yoursArgs) || res.Dir != "/Users/test/projects/"+yoursRun {
		t.Errorf("u: %+v, %v, %v; want its conversation with its arguments", res, ok, err)
	}
}

// A move that can't end its Claude (its process unreadable, a signal refused),
// or finds no login shell, folder or transcript first, fails, leaving its
// Claude as it is.
func TestMoveFailsBeforeItEnds(t *testing.T) {
	f := moveFixture(t)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	if _, ok := f.MoveEnded(op.ID, errors.New("signal process 4242: operation not permitted"), t0.Add(3*time.Second)); ok {
		t.Fatal("MoveEnded on a refused signal: a resume to start")
	}
	if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || !strings.HasPrefix(got.Detail, "attn couldn't end its Claude") {
		t.Errorf("can't end: %+v", got)
	}
	if a := f.agent(yoursRun); a.Runtime != "" || a.Detail != "needs_you" || a.Move != nil {
		t.Errorf("after: runtime %q, detail %q, move %+v; want it as it was", a.Runtime, a.Detail, a.Move)
	}

	op = f.beginMove(t0.Add(time.Minute))
	f.moveStep()
	got := f.MoveFailed(op.ID, Reason{Cause: "folder_gone", Text: "its folder, /x, is gone"}, t0.Add(time.Minute))
	if got.State != model.OperationFailed || got.Detail != "its folder, /x, is gone" {
		t.Errorf("MoveFailed = %+v", got)
	}
	if a := f.agent(yoursRun); a.Detail != "needs_you" {
		t.Errorf("after: %q", a.Detail)
	}
}

// Its resume failing after its Claude ended follows recovery's path: its run
// ended before Claude listed it, the move failed, the agent needs you saying
// why, and u resumes it.
func TestMoveResumeFails(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	f.Apply(ended(), t0.Add(3*time.Second))
	f.MoveEnded(op.ID, nil, t0.Add(4*time.Second))
	f.ResumeStarted(op.ID, t0.Add(5*time.Second))
	f.JudgeHosting(node.Hosting{Server: "7@1"}, t0.Add(6*time.Second))
	if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || !strings.HasPrefix(got.Detail, "Claude exited as it resumed it") {
		t.Errorf("its run ended first: %+v", got)
	}
	a := f.agent(yoursRun)
	if a.State != model.StateNeedsYou || !strings.HasPrefix(a.Detail, "couldn't resume: Claude exited") {
		t.Errorf("after: %s, %q", a.State, a.Detail)
	}
	if got := f.moveEventsOf(); !strings.HasPrefix(got[len(got)-1], "attn didn't move it: Claude exited") {
		t.Errorf("events %q", got)
	}
	if _, ok, err := f.BeginResume(id, nextKey(), t0.Add(time.Minute)); err != nil || !ok {
		t.Errorf("u: %v, %v", ok, err)
	}
}

// A daemon that stops leaves its moves to the next: waiting goes on; ending is
// due again once its Claude is at its safe point or gone, never while it works;
// starting is a resume restarted under the same run id.
func TestMoveAcrossADaemonRestart(t *testing.T) {
	f := moveFixture(t)
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(time.Second))
	op := f.beginMove(t0.Add(2 * time.Second))
	f.restart()
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(3*time.Second))
	f.noMoveStep("waiting, after a restart")
	if a := f.agent(yoursRun); a.Move == nil || a.Move.State != model.OperationWaiting {
		t.Errorf("after a restart: %+v", a.Move)
	}
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(time.Minute))

	// Stopped while ending: the next daemon asks it to end again.
	f.restart()
	f.Apply(snapshot(yours(model.ActivityRunning, "")), t0.Add(2*time.Minute))
	f.noMoveStep("ending, but at work")
	if a := f.agent(yoursRun); a.Move == nil || a.Move.State != model.OperationEnding || a.Move.Waits != waitsTurn {
		t.Errorf("ending, after a restart, at work: %+v; want it waiting for its turn to end", a.Move)
	}
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Minute))
	if step := f.moveStep(); step.Op.State != model.OperationEnding || step.Run != yoursRun {
		t.Fatalf("ending, after a restart: %+v", step)
	}
	if ending, ok := f.BeginEnd(op.ID, t0.Add(3*time.Minute)); !ok || ending != yoursRun {
		t.Fatalf("BeginEnd = %q, %v", ending, ok)
	}
	f.MoveEnded(op.ID, context.Canceled, t0.Add(3*time.Minute))

	// Its Claude gone by the next daemon's first poll: due again at once.
	f.restart()
	f.Apply(ended(), t0.Add(4*time.Minute))
	if a := f.agent(yoursRun); a.Intent != model.IntentActive || a.Detail != noteMoving {
		t.Errorf("its Claude gone: %s, %q", a.Intent, a.Detail)
	}
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(4*time.Minute))
	if _, ok := f.MoveEnded(op.ID, nil, t0.Add(4*time.Minute)); !ok {
		t.Fatal("MoveEnded: no resume")
	}

	// Stopped while starting: the next daemon starts it again.
	f.restart()
	f.Apply(snapshot(), t0.Add(5*time.Minute))
	again := f.OpenResumes(t0.Add(5 * time.Minute))
	if len(again) != 1 || again[0].Op.ID != op.ID || again[0].Op.Run != op.Run || !slices.Equal(again[0].Args, yoursArgs) {
		t.Fatalf("OpenResumes = %+v; want the move's resume", again)
	}
	f.ResumeStarted(op.ID, t0.Add(5*time.Minute))
	f.Apply(snapshot(moved(op.Run)), t0.Add(6*time.Minute))
	if got, _ := f.Operation(op.ID); got.State != model.OperationStarted {
		t.Errorf("once seen: %+v", got)
	}
	if a := f.agent(yoursRun); a.Runtime != model.RuntimeTmux {
		t.Errorf("moved: %+v", a)
	}
}

// A move a daemon left ending asks its Claude to end once more, since the next
// daemon can't tell whether the last SIGTERM was sent, and never again after.
func TestMoveTakenUpEndsItsClaudeOnce(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	op := f.beginMove(t0.Add(time.Second))
	f.moveStep()
	f.BeginEnd(op.ID, t0.Add(2*time.Second))
	f.restart()
	f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Minute))
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, t0.Add(time.Minute)); !ok {
		t.Fatal("BeginEnd of a move taken up: refused")
	}
	if _, err := f.CancelMove(id, t0.Add(time.Minute)); !errors.Is(err, ErrCantMove) {
		t.Errorf("CancelMove as End waits: %v; want it refused", err)
	}
	if a := f.agent(yoursRun); a.Move == nil || a.Move.NotExited || a.Move.CanCallOff() {
		t.Errorf("as End waits: move %+v; want it ending, not to be called off", a.Move)
	}
	f.MoveEnded(op.ID, fmt.Errorf("%w: pid 4242", node.ErrNotExited), t0.Add(2*time.Minute+20*time.Second))
	for i := range 3 {
		f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(time.Duration(3+i)*time.Minute))
		f.noMoveStep("outlived End's wait, at its safe point")
	}
	a := f.agent(yoursRun)
	if a.Detail != "the Claude attn ended to move it hasn't exited (pid 4242)" || a.Move == nil || !a.Move.NotExited || !a.Move.CanCallOff() {
		t.Errorf("outlived: %q, move %+v; want it saying so, to be called off", a.Detail, a.Move)
	}
	if n := strings.Count(f.logs.String(), "the Claude a move asked to end hasn't exited"); n != 1 {
		t.Errorf("the log says it hasn't exited %d times, want once: %s", n, f.logs.String())
	}
	got, err := f.CancelMove(id, t0.Add(6*time.Minute))
	if err != nil || got.ID != op.ID || got.State != model.OperationSkipped {
		t.Errorf("CancelMove once outlived = %+v, %v", got, err)
	}
}

// A move whose Claude outlived End's wait stays so across a daemon restart:
// nothing more is asked, and it can be called off or fails once that Claude
// exits.
func TestMoveOutlivedAcrossADaemonRestart(t *testing.T) {
	for _, then := range []string{"called off", "its Claude exits"} {
		t.Run(then, func(t *testing.T) {
			f := moveFixture(t)
			id := AgentID("local", yoursRun)
			op := f.beginMove(t0.Add(time.Second))
			f.moveStep()
			f.BeginEnd(op.ID, t0.Add(2*time.Second))
			f.MoveEnded(op.ID, fmt.Errorf("%w: pid 4242", node.ErrNotExited), t0.Add(80*time.Second))
			f.restart()
			f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
			f.noMoveStep("outlived, after a restart")
			if got, _ := f.Operation(op.ID); got.State != model.OperationEnding || got.Detail != claudes(moveNotExited) {
				t.Errorf("outlived, after a restart: %+v; want it ending, saying so", got)
			}
			a := f.agent(yoursRun)
			if a.Detail != "the Claude attn ended to move it hasn't exited (pid 4242)" || a.Move == nil || !a.Move.NotExited || !a.Move.CanCallOff() {
				t.Errorf("outlived, after a restart: %q, move %+v; want it saying so, to be called off", a.Detail, a.Move)
			}
			if then == "called off" {
				if got, err := f.CancelMove(id, t0.Add(3*time.Minute)); err != nil || got.State != model.OperationSkipped {
					t.Errorf("CancelMove = %+v, %v", got, err)
				}
				return
			}
			f.Apply(ended(), t0.Add(3*time.Minute))
			if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || got.Detail != claudes(whyMoveOutlived) {
				t.Errorf("once it exited: %+v", got)
			}
		})
	}
}

// Done or drop calls a move off in the same write, its event after the
// intent's: waiting, its Claude is left as is; ending, nothing starts in its
// Claude's place; starting, its run is stopped.
func TestArchiveCallsTheMoveOff(t *testing.T) {
	for _, at := range []model.OperationState{model.OperationWaiting, model.OperationEnding, model.OperationStarting} {
		t.Run(string(at), func(t *testing.T) {
			f := moveFixture(t)
			id := AgentID("local", yoursRun)
			op := f.beginMove(t0.Add(time.Second))
			if at != model.OperationWaiting {
				f.moveStep()
				f.BeginEnd(op.ID, t0.Add(2*time.Second))
			}
			if at == model.OperationStarting {
				f.Apply(ended(), t0.Add(3*time.Second))
				f.MoveEnded(op.ID, nil, t0.Add(3*time.Second))
			}
			res := f.act(yoursRun, model.ActionDone, model.ActionRequest{}, t0.Add(4*time.Second))
			if got, _ := f.Operation(op.ID); got.State != model.OperationSkipped {
				t.Errorf("archived: %+v", got)
			}
			events := f.rec.eventsOf(id, store.EventIntent, store.EventMoveSkipped)
			if len(events) != 2 || events[0].Type != store.EventIntent || events[0].Seq != res.Change || summary(events[1], model.HarnessClaude) != "the move was called off: you archived it" {
				t.Errorf("events: %+v, the change %d", events, res.Change)
			}
			if at == model.OperationStarting && !f.Stopping(op.Run) {
				t.Errorf("its run isn't stopped")
			}
		})
	}
}

// What a daemon read your Claude's arguments to be stays on record where a later one
// can't read them: a move goes by that.
func TestMoveGoesByTheArgumentsOnRecord(t *testing.T) {
	f := moveFixture(t)
	f.restart()
	unread := yours(model.ActivityNeedsYou, model.BecauseTurnDone)
	unread.Args, unread.ArgsRead = nil, false
	f.Apply(snapshot(unread), t0.Add(time.Minute))
	f.beginMove(t0.Add(2 * time.Minute))
	if step := f.moveStep(); !slices.Equal(step.Resume.Args, yoursArgs) {
		t.Errorf("resumed with %q, want %q", step.Resume.Args, yoursArgs)
	}
}

// A session you started that ended keeps what it was started with, so u resumes
// its conversation in attn's tmux with the arguments its last run carried:
// yours, or those of the run attn hosted after it.
func TestResumeCarriesYourArgs(t *testing.T) {
	f := moveFixture(t)
	id := AgentID("local", yoursRun)
	f.Apply(ended(), t0.Add(time.Second))
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(2*time.Second))
	if err != nil || !ok || !slices.Equal(res.Args, yoursArgs) || res.Dir != "/Users/test/projects/"+yoursRun {
		t.Fatalf("u: %+v, %v, %v; want your arguments", res, ok, err)
	}
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Second))
	again := moved(res.Op.Run)
	f.Apply(snapshot(again), t0.Add(4*time.Second))
	if got := f.liveHosted(); len(got) != 1 || !slices.Equal(got[0].Args, yoursArgs) {
		t.Errorf("hosted: %+v", got)
	}
}
