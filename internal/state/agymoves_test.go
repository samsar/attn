package state

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

const hostedAgy = "r-000000000001"

// agyMoves is a state whose node moves and restarts agys, and sees runs, those of attn's
// tmux as attn started them.
func agyMoves(t *testing.T, runs ...node.Run) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "end", "restart", "move", "reply"}},
		{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "tokens", "restart", "move"}},
	}}
	f.restart()
	for _, r := range runs {
		if r.RunID == "" {
			continue
		}
		if err := f.BeginHosted(node.RunSpec{ID: r.RunID, Harness: r.Harness, Dir: r.Cwd, Args: []string{"--sandbox"}}, t0.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	f.seen(t0, runs...)
	return f
}

// seen is a look that sees runs, and sawPrompts one that sees prompts of the first too.
func (f *fixture) seen(now time.Time, runs ...node.Run) { f.sawPrompts(now, nil, runs...) }

func (f *fixture) sawPrompts(now time.Time, prompts []node.Prompt, runs ...node.Run) {
	h := agyObserved
	h.Harnesses = slices.Clone(h.Harnesses)
	for i := range h.Harnesses {
		h.Harnesses[i].LastAttempt, h.Harnesses[i].LastSuccess = now, now
	}
	snap := node.Snapshot{Runs: runs, Health: h}
	if len(prompts) > 0 {
		snap.Prompts = map[string][]node.Prompt{runs[0].Key: prompts}
	}
	f.Apply(snap, now)
}

// repliesToAgy starts f again, whose attn replies to agy from then on, seeing runs.
func (f *fixture) repliesToAgy(runs ...node.Run) {
	f.harnesses[1].Capabilities = append(f.harnesses[1].Capabilities, "reply")
	f.restart()
	f.seen(t0, runs...)
}

// yourAgy is an agy of yours on conversation session at its prompt, and oldAgy one attn
// started, of a version before the one installed.
func yourAgy(pid int, session string) node.Run {
	r := agyRun("", pid, session, model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Name, r.Terminal, r.TTY, r.Args, r.ArgsRead = "yours", model.TerminalGhostty, "/dev/ttys007", []string{"--sandbox"}, true
	return r
}

func oldAgy(session string) node.Run {
	r := agyRun(hostedAgy, 900, session, model.ActivityNeedsYou, model.BecauseTurnDone)
	r.Name, r.Version = "old", "1.6.3"
	return r
}

// An agy of yours is ended and resumed in attn's tmux as the same agent, with its options,
// never begun afresh, though attn saw no turn of it.
func TestMoveAnAgyIntoAttn(t *testing.T) {
	r := yourAgy(700, onX)
	f := agyMoves(t, r)
	id := f.agent(r.Key).ID
	op, taken, err := f.BeginMove(id, nextKey(), t0.Add(time.Second))
	if err != nil || !taken {
		t.Fatalf("BeginMove: %v, %v", taken, err)
	}
	f.moveStep()
	if run, ok := f.BeginEnd(op.ID, t0.Add(2*time.Second)); !ok || run != r.Key {
		t.Fatalf("BeginEnd = %q, %v", run, ok)
	}
	f.seen(t0.Add(3 * time.Second))
	res, ok := f.MoveEnded(op.ID, nil, t0.Add(4*time.Second))
	if !ok || res.Session != onX || !res.Begun || res.Op.Fresh || res.Dir != r.Cwd || !slices.Equal(res.Args, r.Args) {
		t.Fatalf("MoveEnded = %+v, %v; want its conversation resumed, with its folder and options", res, ok)
	}
	f.ResumeStarted(op.ID, t0.Add(5*time.Second))
	now := agyRun(op.Run, 950, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
	f.seen(t0.Add(6*time.Second), now)
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted {
		t.Errorf("the move: %+v, %v", got, err)
	}
	if a := f.byID(id); a.PID != 950 || a.Runtime != model.RuntimeTmux || a.RunID != op.Run || a.SessionID != onX {
		t.Errorf("moved: %+v; want the same agent, hosted", a)
	}
}

// An agy attn started is restarted onto the one installed with nothing asked of it first
// where attn doesn't reply to agy (NoReply), and its card says what the new one couldn't be
// given, whether or not it showed before that was known.
func TestRestartAnAgy(t *testing.T) {
	for _, first := range []bool{false, true} {
		r := oldAgy(onX)
		f := agyMoves(t, r)
		id := f.agent(r.Key).ID
		op, taken, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
		if err != nil || !taken || op.Save || op.State != model.OperationWaiting {
			t.Fatalf("BeginRestart = %+v, %v, %v; want it taken, asking for no save", op, taken, err)
		}
		if step := f.step(); step.Start == nil || step.Save != nil {
			t.Fatalf("the step: %+v; want its start", step)
		}
		res, replace, ok := f.BeginStart(op.ID, t0.Add(2*time.Second))
		if !ok || replace != r.Key || res.Session != onX || !res.Begun || !slices.Equal(res.Args, []string{"--sandbox"}) {
			t.Fatalf("BeginStart = %+v, %q, %v", res, replace, ok)
		}
		now := agyRun(hostedAgy, 950, onX, model.ActivityNeedsYou, model.BecauseTurnDone)
		now.Version = "1.6.4"
		says := func() { f.RestartSays(op.ID, "check its model", t0.Add(3*time.Second)) }
		if !first {
			says()
		}
		f.StartTaken(op.ID, nil, t0.Add(3*time.Second))
		f.seen(t0.Add(4*time.Second), now)
		if first {
			says()
		}
		if a := f.byID(id); a.PID != 950 || a.RunID != hostedAgy || a.Restart != nil || a.Detail != "restarted on Antigravity 1.6.4; check its model" {
			t.Errorf("shown first %t: %+v, %q", first, a, a.Detail)
		}
	}
}

// Where attn replies to agy, a restart asks it to save first, with none of attn's hooks
// in it, and ends it only once a look is sure that the save's turn is over.
func TestRestartAnAgySavingFirst(t *testing.T) {
	r := oldAgy(onX)
	f := agyMoves(t, r)
	f.repliesToAgy(r)
	ops, err := f.RestartAll(model.RestartRequest{}, nextKey(), t0.Add(time.Second))
	if err != nil || len(ops) != 1 || !ops[0].Save || ops[0].State != model.OperationSaving {
		t.Fatalf("RestartAll = %+v, %v; want it saving", ops, err)
	}
	save := f.step().Save
	if save == nil || save.Op.Run != hostedAgy {
		t.Fatalf("the step: %+v; want the save prompt", save)
	}
	f.SaveTyped(ops[0].ID, nil, t0.Add(2*time.Second))
	f.noStep("it hasn't taken it")
	took := []node.Prompt{{Hash: model.PromptHash(save.Text), At: t0.Add(2500 * time.Millisecond)}}
	ended := func(run node.Run, sec int, unsure bool) node.Run {
		run.ChangedAt, run.Unsure = t0.Add(time.Duration(sec)*time.Second), unsure
		return run
	}
	works := r
	works.Activity, works.Because = model.ActivityRunning, ""
	for _, look := range []struct {
		name string
		run  node.Run
	}{{"its record has it, the look is from before", r}, {"it saves", works}, {"it may go on", ended(r, 9, true)}} {
		f.sawPrompts(t0.Add(3*time.Second), took, look.run)
		f.noStep(look.name)
	}
	f.sawPrompts(t0.Add(10*time.Second), took, ended(r, 9, false))
	if step := f.step(); step.Start == nil {
		t.Fatalf("once saved: %+v; want its start", step)
	}
	if _, replace, ok := f.BeginStart(ops[0].ID, t0.Add(11*time.Second)); !ok || replace != r.Key {
		t.Errorf("BeginStart = %q, %v", replace, ok)
	}
}

// A save prompt that attn didn't submit, or that agy's record doesn't have, ends nothing.
func TestAnAgyThatDidntSaveGoesOn(t *testing.T) {
	for _, tt := range []struct {
		name  string
		typed error
		want  string
	}{
		{"nothing typed", fmt.Errorf("%w: it asks", node.ErrNotReady), "attn didn't submit the save prompt (" + fmt.Sprintf(whyNotAtEase, "Antigravity") + "), so it didn't restart it"},
		{"no Enter", fmt.Errorf("%w: %w", node.ErrNoEnter, node.ErrNotReady), "attn didn't submit the save prompt (" + fmt.Sprintf(whyNoEnter, "Antigravity") + "), so it didn't restart it"},
		{"not in its record", nil, "Antigravity didn't say it took the save prompt (" + fmt.Sprintf(whyTimedOut, "Antigravity") + "), so attn didn't restart it"},
	} {
		r := oldAgy(onX)
		f := agyMoves(t, r)
		f.repliesToAgy(r)
		id := f.agent(r.Key).ID
		op, _, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		f.step()
		f.SaveTyped(op.ID, tt.typed, t0.Add(2*time.Second))
		f.Expire(t0.Add(2*time.Second + ReplyWait))
		f.seen(t0.Add(20*time.Second), r)
		f.noStep(tt.name)
		if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationFailed || got.Detail != tt.want {
			t.Errorf("%s: %+v, %v; want %q", tt.name, got, err, tt.want)
		}
		if a := f.byID(id); a.PID != 900 || a.Restart != nil {
			t.Errorf("%s: %+v; want it as it was", tt.name, a)
		}
	}
}

// Neither is taken of an agy with no conversation yet, nor of one whose conversation
// another agent is on.
func TestMoveOrRestartAnAgyRefused(t *testing.T) {
	const none = "Antigravity hasn't given it a conversation to resume yet"
	other := yourAgy(800, onX)
	other.Name = "the other"
	cant := yourAgy(700, onX)
	cant.CantMove = "it was started with --server, which attn starts no Antigravity with, so moving it would lose that"
	for _, tt := range []struct {
		name   string
		runs   []node.Run // the first is asked for
		moves  bool
		reason string
	}{
		{"a move with no conversation", []node.Run{yourAgy(700, "")}, true, none},
		{"a restart with none", []node.Run{oldAgy("")}, false, none},
		{"a move of an option it would lose", []node.Run{cant}, true, cant.CantMove},
		{"a move, another on its conversation", []node.Run{yourAgy(700, onX), other}, true, "its conversation runs already, as another agent: “the other”"},
		{"a restart, another on its conversation", []node.Run{oldAgy(onX), other}, false, "its conversation runs already, as another agent: “the other”"},
	} {
		f := agyMoves(t, tt.runs...)
		id := f.agent(tt.runs[0].Key).ID
		refused := ErrCantRestart
		_, taken, err := f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
		if tt.moves {
			refused = ErrCantMove
			_, taken, err = f.BeginMove(id, nextKey(), t0.Add(time.Second))
		}
		if taken || !errors.Is(err, refused) || err.Error() != tt.reason {
			t.Errorf("%s: %v, %v; want %q", tt.name, taken, err, tt.reason)
		}
	}
}

// Neither ends an agy that works, waits for you or left something running, nor one that
// the last look isn't sure of. It is due once a look is sure that nothing runs.
func TestAnAgyIsEndedOnceItIsIdle(t *testing.T) {
	for _, tt := range []struct {
		name  string
		does  func(r *node.Run)
		waits string
	}{
		{"works", func(r *node.Run) { r.Activity, r.Because = model.ActivityRunning, "" }, waitsTurn},
		{"asks", func(r *node.Run) { r.Because = model.BecauseApproval }, waitsYou},
		{"runs a subagent", func(r *node.Run) {
			r.Activity, r.Because, r.Background, r.Work.Subagents = model.ActivityRunning, "", true, 1
		}, waitsWork},
		{"left a command", func(r *node.Run) { r.ShellLeft = true }, waitsWork},
		{"was seen at an earlier look", func(r *node.Run) { r.Unsure = true }, waitsUnknown},
		{"can't be told", func(r *node.Run) { r.Activity, r.Because = model.ActivityUnknown, "" }, waitsUnknown},
	} {
		mine, old := yourAgy(700, onX), oldAgy("00000000-0000-4000-8000-0000000000a8")
		f := agyMoves(t, mine, old)
		busyMine, busyOld := mine, old
		tt.does(&busyMine)
		tt.does(&busyOld)
		f.seen(t0.Add(time.Second), busyMine, busyOld)
		move, _, err := f.BeginMove(f.agent(mine.Key).ID, nextKey(), t0.Add(2*time.Second))
		if err != nil {
			t.Fatalf("one that %s: BeginMove: %v", tt.name, err)
		}
		restart, _, err := f.BeginRestart(f.agent(old.Key).ID, model.RestartRequest{}, nextKey(), t0.Add(2*time.Second))
		if err != nil {
			t.Fatalf("one that %s: BeginRestart: %v", tt.name, err)
		}
		f.noMoveStep(tt.name)
		f.noStep(tt.name)
		if m, r := f.agent(mine.Key).Move, f.agent(old.Key).Restart; m == nil || r == nil || m.Waits != tt.waits || r.Waits != tt.waits {
			t.Errorf("one that %s: the move %+v, the restart %+v; want both waiting for %s", tt.name, m, r, tt.waits)
		}
		f.seen(t0.Add(3*time.Second), mine, old)
		if step := f.moveStep(); step.Op.ID != move.ID {
			t.Errorf("one that %s, once idle: %+v", tt.name, step)
		}
		if step := f.step(); step.Op.ID != restart.ID {
			t.Errorf("one that %s, once idle: %+v", tt.name, step)
		}
		// So again right before the end.
		f.seen(t0.Add(4*time.Second), busyMine, busyOld)
		if run, ok := f.BeginEnd(move.ID, t0.Add(5*time.Second)); ok {
			t.Errorf("one that %s as the move goes to end it: BeginEnd = %q, true", tt.name, run)
		}
		if _, run, ok := f.BeginStart(restart.ID, t0.Add(5*time.Second)); ok {
			t.Errorf("one that %s as the restart goes to end it: BeginStart = %q, true", tt.name, run)
		}
	}
}

// One whose conversation another agent came to since it was asked for ends nothing, and
// says so.
func TestAnAgyTakenBeforeItEnds(t *testing.T) {
	const why = "its conversation runs already, as another agent: “the other”"
	other := yourAgy(800, onX)
	other.Name = "the other"
	for _, moves := range []bool{true, false} {
		r := oldAgy(onX)
		if moves {
			r = yourAgy(700, onX)
		}
		f := agyMoves(t, r)
		id := f.agent(r.Key).ID
		var op model.Operation
		var err error
		if moves {
			op, _, err = f.BeginMove(id, nextKey(), t0.Add(time.Second))
		} else {
			op, _, err = f.BeginRestart(id, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
		}
		if err != nil {
			t.Fatal(err)
		}
		var begun bool
		if moves {
			f.moveStep()
			f.seen(t0.Add(2*time.Second), r, other)
			_, begun = f.BeginEnd(op.ID, t0.Add(3*time.Second))
		} else {
			f.step()
			f.seen(t0.Add(2*time.Second), r, other)
			_, _, begun = f.BeginStart(op.ID, t0.Add(3*time.Second))
		}
		if got, err := f.Operation(op.ID); begun || err != nil || got.State != model.OperationFailed || got.Detail != why {
			t.Errorf("a move %t: begun %t, %+v, %v; want it failed, nothing ended", moves, begun, got, err)
		}
		if a := f.byID(id); a.PID != r.PID || a.Move != nil || a.Restart != nil {
			t.Errorf("a move %t: %+v; want its agent as it was", moves, a)
		}
	}
}
