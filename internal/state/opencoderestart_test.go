package state

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// upgraded is openCodeObserved once OpenCode 2.2.0 is installed, its server still
// 2.1.0.
func upgraded() node.Health {
	h := node.Health{Interval: openCodeObserved.Interval, Harnesses: append([]node.HarnessHealth(nil), openCodeObserved.Harnesses...)}
	h.Harnesses[1].Version, h.Harnesses[1].ServerVersion = "2.2.0", "2.1.0"
	return h
}

// A restart of an OpenCode agent ends its TUI, not its run, which is its session's:
// the TUI's process is what it replaces, and another showing the session is what
// says it started, with the session gone from the board meanwhile or going on in
// its server. None of it is you ending it. Asked, it says that OpenCode's server
// restarts for every session.
func TestRestartingAnOpenCodeAgent(t *testing.T) {
	const id, old, next = "r-000000000001", "pid:900:1", "pid:950:2"
	for name, between := range map[string]func(r node.Run) node.Snapshot{
		"no TUI meanwhile": func(node.Run) node.Snapshot {
			return node.Snapshot{Exits: map[string]model.Exit{"opencode:ses_a": model.ExitOnPurpose}, Health: upgraded()}
		},
		"its server runs it": func(r node.Run) node.Snapshot {
			r.Kind, r.Pane, r.RunID, r.TTY, r.Terminal = model.KindBackground, node.Pane{}, "", "", ""
			return node.Snapshot{Runs: []node.Run{r}, Health: upgraded()}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := openCodeFixture(t)
			r := hostedOpenCode(t, f, id, "ses_a", model.ActivityNeedsYou)
			r.Because = model.BecauseTurnDone
			look := func(at time.Duration, runs ...node.Run) {
				f.Apply(node.Snapshot{Runs: runs, Health: upgraded()}, t0.Add(at))
			}
			look(0, r)
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{id}}, t0)
			op, _, err := f.BeginRestart(f.agent(r.Key).ID, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			const want = "on OpenCode 2.2.0, without saving: about to begin; it restarts OpenCode's server for every session too: turns there pick up again"
			if asked := f.agent(r.Key).Restart; asked == nil || asked.Words(model.HarnessOpenCode) != want {
				t.Errorf("asked: %+v\nwant %q", asked, want)
			}
			if step := f.step(); step.Replace != old || step.Start == nil || step.Start.Session != "ses_a" {
				t.Fatalf("the step: %+v; want it in place of %s", step, old)
			}
			if _, replace, ok := f.BeginStart(op.ID, t0.Add(2*time.Second)); !ok || replace != old {
				t.Fatalf("BeginStart = %q, %v", replace, ok)
			}
			look(3*time.Second, r)
			f.Apply(between(r), t0.Add(4*time.Second))
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{id}}, t0.Add(4*time.Second))
			if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarting {
				t.Fatalf("its TUI ended: %+v, %v; want it starting", got, err)
			}
			r.Pane.Key, r.Pane.PID, r.Version = next, 950, "2.2.0"
			look(5*time.Second, r)
			f.StartTaken(op.ID, nil, t0.Add(5*time.Second))
			if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted || got.Version != "2.2.0" {
				t.Errorf("shown again: %+v, %v; want it started", got, err)
			}
			if a := f.agent(r.Key); a.Intent != model.IntentActive || a.Restart != nil || a.RunID != id {
				t.Errorf("restarted: %+v", a)
			}
		})
	}
}

// A daemon that stopped as an OpenCode agent saved what it would keep takes the
// restart up: a session no look has shown yet isn't one in another process.
func TestARestartOfAnOpenCodeAgentLeftSaving(t *testing.T) {
	const id = "r-000000000001"
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, id, "ses_a", model.ActivityNeedsYou)
	r.Because = model.BecauseTurnDone
	r.ChangedAt = t0.Add(-time.Minute)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: upgraded()}, t0)
	op, _, err := f.BeginRestart(f.agent(r.Key).ID, model.RestartRequest{}, nextKey(), t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	save := f.step().Save
	if save == nil {
		t.Fatal("it isn't asked to save first")
	}
	f.SaveTyped(op.ID, nil, t0.Add(2*time.Second))
	f.restart()
	unread := upgraded()
	unread.Harnesses[1].LastSuccess = time.Time{}
	f.Apply(node.Snapshot{Health: unread}, t0.Add(3*time.Second))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationSaving {
		t.Fatalf("before a look: %+v, %v; want it saving still", got, err)
	}
	r.ChangedAt = t0.Add(5 * time.Second)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: upgraded(),
		Replies: map[string][]node.ReplyEnd{r.Key: {{ID: save.Op.ID, How: node.ReplyTaken, TakenAt: t0.Add(4 * time.Second)}}}}, t0.Add(6*time.Second))
	if step := f.step(); step.Start == nil || step.Replace != "pid:900:1" {
		t.Errorf("saved: %+v; want its TUI replaced", step)
	}
}
