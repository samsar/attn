package state

import (
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// yourOpenCode is an OpenCode session that a TUI of yours shows, begun with --auto.
func yourOpenCode(a model.Activity, b model.Because) node.Run {
	r := openCodeRun("ses_a", a, b)
	r.Args, r.ArgsRead = []string{"--auto"}, true
	return r
}

// A move of an OpenCode agent ends nothing, so it is due at once, a turn running or
// not: its step only opens the session in attn's tmux, with the arguments of your TUI,
// and that has moved it once the board shows it there. Your TUI showing it all the
// while isn't another process taking its conversation on.
func TestMovingAnOpenCodeAgent(t *testing.T) {
	f := openCodeFixture(t)
	r := yourOpenCode(model.ActivityRunning, "")
	look := func(at time.Duration, r node.Run) {
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(at))
	}
	look(0, r)
	id := f.agent(r.Key).ID
	if run, harness, err := f.MoveSource(id); err != nil || run != r.Key || harness != model.HarnessOpenCode {
		t.Fatalf("MoveSource = %q of %q, %v", run, harness, err)
	}
	op, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	step := f.moveStep()
	if !step.Beside || step.Gone || step.Resume.Session != "ses_a" || !slices.Equal(step.Resume.Args, r.Args) {
		t.Fatalf("the step: %+v; want it to end nothing", step)
	}
	if end, ok := f.BeginEnd(op.ID, t0.Add(2*time.Second)); !ok || end != "" {
		t.Fatalf("BeginEnd = %q, %v; want nothing to end", end, ok)
	}
	res, ok := f.MoveEnded(op.ID, nil, t0.Add(2*time.Second))
	if !ok || res.Session != "ses_a" || !slices.Equal(res.Args, r.Args) {
		t.Fatalf("MoveEnded = %+v, %v; want its resume", res, ok)
	}
	look(3*time.Second, r)
	f.ResumeStarted(op.ID, t0.Add(3*time.Second))
	if a := f.agent(r.Key); a.Move == nil || a.Activity != model.ActivityRunning || a.Move.Words(a.Harness) != "into attn: opening it in attn's tmux" {
		t.Errorf("starting: %+v, move %+v", a, a.Move)
	}

	r.Pane = node.Pane{Key: "pid:950:2", PID: 950, Screen: true}
	r.TTY, r.Terminal, r.RunID = "/dev/ttys010", model.TerminalTmux, op.Run
	look(4*time.Second, r)
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted {
		t.Errorf("shown in attn's tmux: %+v, %v; want it started", got, err)
	}
	if a := f.agent(r.Key); a.ID != id || a.RunID != op.Run || a.Move != nil || a.Intent != model.IntentActive {
		t.Errorf("moved: %+v", a)
	}
	if n := len(f.Agents().Agents); n != 1 {
		t.Errorf("%d agents, want the one", n)
	}
	events := f.rec.eventsOf(id, store.EventMoveAsked, store.EventMoved, store.EventRunEnded)
	said := make([]string, 0, len(events))
	for _, e := range events {
		said = append(said, summary(e, model.HarnessOpenCode))
	}
	if want := []string{"you asked attn to move it into its tmux once it can", "attn opened it in its tmux; your OpenCode goes on showing it too"}; !slices.Equal(said, want) {
		t.Errorf("events %q\nwant %q", said, want)
	}

	// Its TUI in attn's tmux closed, yours still shows it: the same agent, yours again.
	look(5*time.Second, yourOpenCode(model.ActivityRunning, ""))
	if a := f.agent(r.Key); a.ID != id || a.RunID != "" || a.Intent != model.IntentActive || a.Activity != model.ActivityRunning {
		t.Errorf("shown by yours alone: %+v", a)
	}
}

// A move that a stopped daemon left goes on, ending nothing still, and one whose
// start fails leaves the session as it is in your tab.
func TestAMoveOfAnOpenCodeAgentLeft(t *testing.T) {
	f := openCodeFixture(t)
	r := yourOpenCode(model.ActivityNeedsYou, model.BecauseTurnDone)
	look := func(at time.Duration) {
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(at))
	}
	look(0)
	id := f.agent(r.Key).ID
	op, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	f.moveStep()
	if _, ok := f.BeginEnd(op.ID, t0.Add(2*time.Second)); !ok {
		t.Fatal("the step isn't taken")
	}
	f.restart()
	look(3 * time.Second)
	if step := f.moveStep(); step.Op.ID != op.ID || !step.Beside {
		t.Fatalf("taken up: %+v", step)
	}
	if _, ok := f.BeginEnd(op.ID, t0.Add(4*time.Second)); !ok {
		t.Fatal("the step isn't taken again")
	}
	if _, ok := f.MoveEnded(op.ID, nil, t0.Add(4*time.Second)); !ok {
		t.Fatal("nothing to resume")
	}
	f.ResumeFailed(op.ID, Reason{Cause: "start", Text: "no room"}, t0.Add(5*time.Second))
	look(6 * time.Second)
	if a := f.agent(r.Key); a.Move != nil || a.RunID != "" || a.Activity != model.ActivityNeedsYou || a.Terminal != model.TerminalITerm2 {
		t.Errorf("not started: %+v", a)
	}
}

// The arguments kept of a session are those of the TUI that shows it now, whatever
// one before it was begun with.
func TestAnOpenCodeSessionsArgumentsAreItsLastTUIs(t *testing.T) {
	f := openCodeFixture(t)
	r := yourOpenCode(model.ActivityNeedsYou, model.BecauseTurnDone)
	for i, args := range [][]string{{"--auto"}, {}, {"--auto"}} {
		r.Args = args
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(time.Duration(i)*time.Second))
		if kept, err := f.rec.RunArgs(t.Context(), r.Key); err != nil || !slices.Equal(kept.Args, args) {
			t.Errorf("kept %q, %v; want %q", kept.Args, err, args)
		}
	}
}
