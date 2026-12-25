package state

import (
	"fmt"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// A step ends its agent's process only on the conversation it was checked for:
// found on another, it is due again once the agent is next seen, with that one to
// check, whether it waited, saved first, was left ending by a daemon, or reloads
// the chief's desk.
func TestAStepIsDueAgainForAnotherConversation(t *testing.T) {
	const next = "session-next"
	due := func(f *fixture) (string, bool) {
		if steps := f.RestartSteps(); len(steps) == 1 && steps[0].Start != nil {
			return steps[0].Start.Session, true
		}
		if steps := f.MoveSteps(); len(steps) == 1 {
			return steps[0].Resume.Session, true
		}
		return "", false
	}
	restarts := func(f *fixture, op string, now time.Time) bool {
		_, _, ok := f.BeginStart(op, now)
		return ok
	}
	moves := func(f *fixture, op string, now time.Time) bool {
		run, ok := f.BeginEnd(op, now)
		return ok && run == yoursRun
	}
	idle := behind(model.ActivityNeedsYou, model.BecauseTurnDone)
	for _, tt := range []struct {
		name string
		// opens opens the step, and returns its operation and what shows its agent in
		// a session.
		opens  func(t *testing.T) (*fixture, string, func(session string) node.Snapshot)
		begins func(f *fixture, op string, now time.Time) bool
	}{
		{"a restart", func(t *testing.T) (*fixture, string, func(string) node.Snapshot) {
			f := restartFixture(t)
			op := f.beginRestart(false, t0.Add(time.Second))
			return f, op.ID, func(session string) node.Snapshot { return restartSnap(nil, withSession(idle, session)) }
		}, restarts},
		{"a restart that saved", func(t *testing.T) (*fixture, string, func(string) node.Snapshot) {
			f := restartFixture(t)
			op := f.beginRestart(true, t0.Add(time.Second))
			f.step()
			f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
			took := node.Prompt{Hash: model.PromptHash(claudesPrompt), At: t0.Add(2500 * time.Millisecond)}
			saved := withHint(idle, t0.Add(20*time.Second))
			f.Apply(restartSnap([]node.Prompt{took}, saved), t0.Add(21*time.Second))
			return f, op.ID, func(session string) node.Snapshot { return restartSnap(nil, withSession(saved, session)) }
		}, restarts},
		{"a move", func(t *testing.T) (*fixture, string, func(string) node.Snapshot) {
			f := moveFixture(t)
			op := f.beginMove(t0.Add(time.Second))
			return f, op.ID, func(session string) node.Snapshot {
				return snapshot(withSession(yours(model.ActivityNeedsYou, model.BecauseTurnDone), session))
			}
		}, moves},
		{"a move left ending", func(t *testing.T) (*fixture, string, func(string) node.Snapshot) {
			f := moveFixture(t)
			op := f.beginMove(t0.Add(time.Second))
			f.moveStep()
			f.BeginEnd(op.ID, t0.Add(2*time.Second))
			f.restart()
			f.Apply(snapshot(yours(model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Second))
			return f, op.ID, func(session string) node.Snapshot {
				return snapshot(withSession(yours(model.ActivityNeedsYou, model.BecauseTurnDone), session))
			}
		}, moves},
		{"the desk's reload", func(t *testing.T) (*fixture, string, func(string) node.Snapshot) {
			f, desk := chiefFixture(t)
			f.Apply(deskSnap(desk, "2.1.200"), t0.Add(time.Second))
			f.ReloadDesk([]model.ReloadCause{model.ReloadBuild}, "v2", t0.Add(2*time.Second))
			op, ok := f.restarts[deskID]
			if !ok {
				t.Fatal("no reload open")
			}
			return f, op.op.ID, func(session string) node.Snapshot { return deskSnap(withSession(desk, session), "2.1.200") }
		}, restarts},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, op, in := tt.opens(t)
			if session, ok := due(f); !ok || session == next {
				t.Fatalf("due %v, in %q; want its step", ok, session)
			}
			at := t0.Add(time.Minute)
			f.Apply(in(next), at)
			was, _ := f.Operation(op)
			if tt.begins(f, op, at) {
				t.Fatal("it ends a process on another conversation than it was checked for")
			}
			if got, _ := f.Operation(op); got.State != was.State {
				t.Errorf("put back: %+v; want it %s still", got, was.State)
			}
			if _, ok := due(f); ok {
				t.Error("due again before its agent was seen again")
			}
			f.Apply(in(next), at.Add(2*time.Second))
			if session, ok := due(f); !ok || session != next {
				t.Fatalf("seen again: due %v, in %q; want its step, in %q", ok, session, next)
			}
			if !tt.begins(f, op, at.Add(2*time.Second)) {
				t.Error("checked for the one it is on, it doesn't end its process")
			}
		})
	}
}

// A step that finds its agent at work, on another conversation too, only waits:
// however often you go on in a new one just before the end, it never gives up on
// that account.
func TestAStepThatFindsWorkNeverGivesUp(t *testing.T) {
	moving, restarting := moveFixture(t), restartFixture(t)
	for _, tt := range []struct {
		name string
		f    *fixture
		op   model.Operation
		in   func(session string, a model.Activity) node.Snapshot
		due  func() string
		ends func(op string, now time.Time) bool
	}{
		{"a move", moving, moving.beginMove(t0.Add(time.Second)),
			func(session string, a model.Activity) node.Snapshot {
				return snapshot(withSession(yours(a, model.BecauseTurnDone), session))
			},
			func() string { return moving.moveStep().Resume.Session },
			func(op string, now time.Time) bool { _, ok := moving.BeginEnd(op, now); return ok }},
		{"a restart", restarting, restarting.beginRestart(false, t0.Add(time.Second)),
			func(session string, a model.Activity) node.Snapshot {
				return restartSnap(nil, withSession(behind(a, model.BecauseTurnDone), session))
			},
			func() string { return restarting.step().Start.Session },
			func(op string, now time.Time) bool { _, _, ok := restarting.BeginStart(op, now); return ok }},
	} {
		at := t0.Add(time.Minute)
		for i := range maxChanges + 1 {
			tt.due()
			session := fmt.Sprintf("session-%d", i)
			tt.f.Apply(tt.in(session, model.ActivityRunning), at)
			if tt.ends(tt.op.ID, at) {
				t.Fatalf("%s: it ends a turn", tt.name)
			}
			tt.f.Apply(tt.in(session, model.ActivityNeedsYou), at.Add(time.Second))
			at = at.Add(time.Minute)
		}
		if session := tt.due(); session != fmt.Sprintf("session-%d", maxChanges) || !tt.ends(tt.op.ID, at) {
			t.Errorf("%s, at its prompt at last: due in %q; want it to end that one", tt.name, session)
		}
	}
}

// A restart that a daemon takes up from the one before hangs its agent's process
// up as any other. Where that one takes its time to exit, or attn's tmux didn't
// answer, it stays open until it is known how that went, and never says that
// nothing changed.
func TestARestartTakenUpThatMayHaveHungUp(t *testing.T) {
	hosting := node.Hosting{Server: "7@1", Runs: []string{restartRunID}}
	for _, tt := range []struct {
		name string
		err  error
		// why is what it says once the process has gone, and resumes how many
		// agents attn brings back then.
		why     string
		resumes int
	}{
		{"it hasn't exited", node.ErrNotExited, whyRestartOutlived, 0},
		{"attn's tmux didn't answer", node.ErrMaybeHungUp, whyCameLate, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := restartFixture(t)
			f.hosts = true
			f.restart()
			f.Apply(restartSnap(nil, behind(model.ActivityRunning, "")), t0)
			f.JudgeHosting(hosting, t0)
			op := f.beginRestart(false, t0.Add(time.Second))

			f.restart()
			idle := restartSnap(nil, behind(model.ActivityNeedsYou, model.BecauseTurnDone))
			f.Apply(idle, t0.Add(time.Minute))
			f.JudgeHosting(hosting, t0.Add(time.Minute))
			f.step()
			if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Minute)); !ok {
				t.Fatal("BeginStart refused")
			}
			f.StartTaken(op.ID, fmt.Errorf("%w: pid 100", tt.err), t0.Add(2*time.Minute))
			f.Apply(idle, t0.Add(2*time.Minute+time.Second))
			if got, _ := f.Operation(op.ID); got.State != model.OperationStarting {
				t.Errorf("its process runs on: %s, %q; want it starting still", got.State, got.Detail)
			}

			gone := restartSnap(nil)
			gone.Exits = map[string]model.Exit{restartRun: model.ExitClosed}
			f.Apply(gone, t0.Add(3*time.Minute))
			if judged := f.JudgeHosting(node.Hosting{Server: "7@1"}, t0.Add(3*time.Minute)); len(judged.Resumes) != tt.resumes {
				t.Errorf("once it ended: %d resumes; want %d", len(judged.Resumes), tt.resumes)
			}
			if got, _ := f.Operation(op.ID); got.State != model.OperationFailed || got.Detail != claudes(tt.why) {
				t.Errorf("once it ended: %s, %q; want it failed, %q", got.State, got.Detail, claudes(tt.why))
			}
		})
	}
}
