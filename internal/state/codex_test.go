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

// codexFixture returns a fixture whose node runs Claude and Codex, which is
// served, but for the sessions attn hosts.
func codexFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessCodex, Name: "Codex", Capabilities: []string{"hooks", "transcripts", "versions", "tokens", "served", "arguments", "end", "quit", "hosts_alone", "restart", "move", "reply", "queue"}},
	}}
	f.restart()
	return f
}

var codexObserved = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
	{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
	{Harness: model.HarnessCodex, LastAttempt: t0, LastSuccess: t0, Version: "0.180.0", Hooks: model.Hooks{Installed: true}},
}}

const codexThread = "01a19caf-0000-7000-8000-000000000001"

// hostedCodex begins run id in attn's tmux and returns it as a node sees it:
// Codex running its thread in its own process.
func hostedCodex(t *testing.T, f *fixture, id string, a model.Activity) node.Run {
	t.Helper()
	if err := f.BeginHosted(node.RunSpec{ID: id, Harness: model.HarnessCodex, Dir: "/Users/test/projects/x"}, t0); err != nil {
		t.Fatal(err)
	}
	return node.Run{
		Key: "pid:900:1", Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", RunID: id,
		PID: 900, StartedAt: time.UnixMicro(1), TTY: "/dev/ttys010", Terminal: model.TerminalTmux, Version: "0.180.0",
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"}, Activity: a, Detail: string(a),
	}
}

// What attn hosts of Codex ends with its process, as Claude's does and
// OpenCode's doesn't: quitting it ends its session there and then, and attn's
// tmux lost mid-turn cuts the turn short.
func TestAHostedCodexEndsWithItsProcess(t *testing.T) {
	f := codexFixture(t)
	r := hostedCodex(t, f, "r-000000000001", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id := f.agent(r.Key).ID
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitOnPurpose}, Health: codexObserved}, t0.Add(time.Second))
	if d, err := f.Agent(id); err != nil || d.Agent.Intent != model.IntentDone || len(f.quit) != 0 || len(f.tuiEnds) != 0 {
		t.Errorf("you quit it: %s, %v, waiting on judging: %v, %v; want it done", d.Agent.Intent, err, f.quit, f.tuiEnds)
	}

	lost := codexFixture(t)
	r = hostedCodex(t, lost, "r-000000000002", model.ActivityRunning)
	lost.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	lost.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000002"}}, t0)
	lost.Apply(node.Snapshot{Health: codexObserved}, t0.Add(time.Second))
	j := lost.JudgeHosting(node.Hosting{}, t0.Add(2*time.Second))
	if len(j.Resumes) != 1 || j.Resumes[0].Session != codexThread || j.Resumes[0].Op.Detail != noteCutShort || len(lost.tuiEnds) != 0 {
		t.Errorf("attn's tmux lost mid-turn: %+v, %v; want it resumed, its turn cut short", j, lost.tuiEnds)
	}
}

// One attn ends that hasn't exited is a process still exiting, not a turn that
// goes on in a server.
func TestAHostedCodexStillExiting(t *testing.T) {
	f := codexFixture(t)
	r := hostedCodex(t, f, "r-000000000001", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id := f.agent(r.Key).ID
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.judgeThrough("local", node.Hosting{Server: server1}, t0.Add(2*time.Second), t0.Add(2*time.Second+exitWait))
	if logs := f.logs.String(); !strings.Contains(logs, "hasn't exited") || strings.Contains(logs, "goes on in its harness's server") {
		t.Errorf("logs:\n%s", logs)
	}
}

// One attn ends quits as it does for you, and says so; its conversation isn't
// one you ended for that. One you quit is.
func TestAHostedCodexAttnHasQuit(t *testing.T) {
	const run = "r-000000000001"
	for _, tt := range []struct {
		name string
		ends bool // attn does
		want model.ConversationEnd
	}{
		{"attn ends it", true, model.EndClosed},
		{"you quit it", false, model.EndExited},
	} {
		f := codexFixture(t)
		r := hostedCodex(t, f, run, model.ActivityNeedsYou)
		f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
		f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{run}}, t0)
		id := f.agent(r.Key).ID
		if tt.ends {
			if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
		f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitOnPurpose}, Health: codexObserved}, t0.Add(2*time.Second))
		f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second))
		convs, err := f.Conversations(id)
		if err != nil || len(convs.Conversations) != 1 || convs.Conversations[0].End != tt.want {
			t.Errorf("%s: %+v, %v; want its conversation ended as %q", tt.name, convs.Conversations, err, tt.want)
		}
		if d, err := f.Agent(id); err != nil || d.Agent.Intent != model.IntentDone || f.Stopping(run) {
			t.Errorf("%s: %s, %v, stopping %v; want it done and ended", tt.name, d.Agent.Intent, err, f.Stopping(run))
		}
	}
}

// What any session of a Codex does ends with it, so done and drop ask first, and a
// move and a restart wait, saying what for, though the one its card shows is done.
func TestACodexThatRunsMore(t *testing.T) {
	for _, tt := range []struct {
		work        model.WorkCounts
		unsure      bool
		busy, waits string
	}{
		{model.WorkCounts{Sessions: 1}, false, "has 1 other session running", "the other sessions in its Codex to end their turns"},
		{model.WorkCounts{Shells: 1}, false, "has 1 shell running", waitsWork},
		{model.WorkCounts{Subagents: 2, Sessions: 2}, false, "has 2 subagents · 2 other sessions running", "the other sessions in its Codex to end their turns"},
		{model.WorkCounts{}, true, "may be working", waitsUnknown},
		{model.WorkCounts{Shells: 1}, true, "has 1 shell running", waitsUnknown},
	} {
		f := codexFixture(t)
		hosted := hostedCodex(t, f, "r-000000000001", model.ActivityNeedsYou)
		hosted.Because, hosted.Version, hosted.Work, hosted.ShellLeft, hosted.Unsure = model.BecauseTurnDone, "0.179.0", tt.work, tt.work.Any(), tt.unsure
		yours := yourCodex()
		yours.Unsure = tt.unsure
		yours.Work, yours.ShellLeft, yours.Conversation.SessionID = tt.work, tt.work.Any(), codexThread[:len(codexThread)-1]+"2"
		f.Apply(node.Snapshot{Runs: []node.Run{hosted, yours}, Health: codexObserved}, t0)
		a := f.agent(hosted.Key)
		if a.Busy != tt.busy {
			t.Errorf("busy %q, want %q", a.Busy, tt.busy)
		}
		for _, action := range []string{model.ActionDone, model.ActionDrop} {
			var refusal *Refusal
			if _, err := f.Act(a.ID, action, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); !errors.As(err, &refusal) || !errors.Is(err, ErrWorking) ||
				refusal.Reason != "“a thread” "+tt.busy {
				t.Errorf("%s: %v; want it refused, as it %s", action, err, tt.busy)
			}
		}
		if _, _, err := f.BeginRestart(a.ID, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := f.BeginMove(f.agent(yours.Key).ID, nextKey(), t0.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		f.noStep("another session at work")
		f.noMoveStep("another session at work")
		if r, m := f.agent(hosted.Key).Restart, f.agent(yours.Key).Move; r == nil || r.Waits != tt.waits || m == nil || m.Waits != tt.waits {
			t.Errorf("the restart %+v, the move %+v; want both waiting for %q", r, m, tt.waits)
		}
	}
}

// A daemon that stopped as it restarted a Codex may have had it quit, so the next
// one doesn't say that nothing changed.
func TestARestartOfACodexLeft(t *testing.T) {
	f := codexFixture(t)
	r := hostedCodex(t, f, "r-000000000001", model.ActivityNeedsYou)
	r.Because, r.Version = model.BecauseTurnDone, "0.179.0"
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	op, _, err := f.BeginRestart(f.agent(r.Key).ID, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	f.step()
	if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
		t.Fatal("BeginStart refused")
	}
	f.restart()
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0.Add(time.Minute))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationFailed || got.Detail != fmt.Sprintf(whyLeftQuitting, "Codex") {
		t.Errorf("left: %+v, %v", got, err)
	}
	if !strings.Contains(f.logs.String(), `"msg":"couldn't restart an agent's Codex","operation":"`+op.ID+`","agent":"`+f.agent(r.Key).ID+`","run":"r-000000000001","cause":"daemon_stopped"}`) {
		t.Errorf("the log doesn't say what ended it:\n%s", f.logs.String())
	}
}

// A restart whose hangup attn's tmux didn't answer isn't over: the old Codex can
// be hung up yet, as tmux goes on. Then the new one starts, or, having given up,
// leaves the agent for attn to bring back, which waits until the old one has gone.
// One that is never hung up fails, and its agent goes on as it was.
func TestARestartHungUpLate(t *testing.T) {
	const id = "r-000000000001"
	hosted, idle := node.Hosting{Server: server1, Runs: []string{id}}, node.Hosting{Server: server1}
	for _, how := range []string{"the new one gave up", "the new one starts", "never"} {
		f := codexFixture(t)
		r := hostedCodex(t, f, id, model.ActivityNeedsYou)
		r.Because, r.Version = model.BecauseTurnDone, "0.179.0"
		look := func(at time.Time, runs ...node.Run) {
			t.Helper()
			snap := node.Snapshot{Runs: runs, Health: codexObserved}
			if len(runs) == 0 {
				snap.Exits = map[string]model.Exit{r.Key: model.ExitOnPurpose} // as Codex says of any end
			}
			f.Apply(snap, at)
		}
		look(t0, r)
		f.JudgeHosting(hosted, t0)
		was := f.agent(r.Key)
		op, _, err := f.BeginRestart(was.ID, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		f.step()
		if _, _, ok := f.BeginStart(op.ID, t0.Add(time.Second)); !ok {
			t.Fatal("BeginStart refused")
		}
		f.StartTaken(op.ID, fmt.Errorf("%w: timed out after 5s", node.ErrMaybeHungUp), t0.Add(16*time.Second))
		starting := func(when string) {
			t.Helper()
			if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarting {
				t.Errorf("%s, %s: %+v, %v; want it starting still", how, when, got, err)
			}
			if a := f.agent(r.Key); a.Detail != "attn's tmux didn't answer as attn hung up its Codex: it restarts once that ends" {
				t.Errorf("%s, %s: its card says %q", how, when, a.Detail)
			}
		}
		look(t0.Add(5*time.Minute), r)
		starting("no answer yet")

		thaw := t0.Add(6 * time.Minute)
		switch how {
		case "the new one gave up":
			if j := f.JudgeHosting(idle, thaw); len(j.Resumes) != 0 || j.Idle || len(f.liveHosted()) != 1 {
				t.Errorf("hung up, still exiting: judged %+v, live %+v; want both left as they are", j, f.liveHosted())
			}
			starting("still exiting")
			look(thaw.Add(time.Second))
			j := f.JudgeHosting(idle, thaw.Add(time.Second))
			if len(j.Resumes) != 1 || j.Resumes[0].Session != codexThread || j.Resumes[0].Op.Agent != was.ID || j.Resumes[0].Op.Run == id {
				t.Fatalf("once it had gone: judged %+v; want its agent resumed, in a run of its own", j)
			}
			if a := f.agent(r.Key); a.State == model.StateEnded || a.Intent != model.IntentActive || a.Detail != noteResuming {
				t.Errorf("as attn brings it back: %s (%s), %q", a.State, a.Intent, a.Detail)
			}
			res := j.Resumes[0]
			f.ResumeStarted(res.Op.ID, thaw.Add(2*time.Second))
			next := r
			next.Key, next.PID, next.RunID, next.Version = "pid:901:1", 901, res.Op.Run, "0.180.0"
			look(thaw.Add(3*time.Second), next)
			if a := f.agent(r.Key); a.ID != was.ID || a.PID != 901 || a.State != model.StateNeedsYou || a.Restart != nil {
				t.Errorf("brought back: %+v", a)
			}
		case "the new one starts":
			f.JudgeHosting(hosted, thaw)
			next := r
			next.Key, next.PID, next.Version = "pid:901:1", 901, "0.180.0"
			look(thaw.Add(time.Second), next)
			if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted {
				t.Errorf("once it showed: %+v, %v", got, err)
			}
			continue
		case "never":
			f.JudgeHosting(hosted, thaw)
			look(thaw.Add(exitWait-time.Second), r)
			starting("tmux answers")
			look(thaw.Add(exitWait), r)
			if a := f.agent(r.Key); a.State != was.State || a.Detail != was.Detail || a.PID != was.PID || a.Restart != nil {
				t.Errorf("never hung up: %+v; want it as it was", a)
			}
		}
		why := whyCameLate
		if how == "never" {
			why = whyNeverCame
		}
		if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationFailed || got.Detail != codexs(why) {
			t.Errorf("%s: %+v, %v; want it failed, saying %q", how, got, err, codexs(why))
		}
		if out := f.logs.String(); !strings.Contains(out, `"cause":"no_answer"`) || strings.Count(out, "attn's tmux didn't answer as a restart hung up its Codex") != 1 {
			t.Errorf("%s: the log:\n%s", how, out)
		}
	}
}

// One attn ends that takes its time to quit is stopped until it is gone from
// attn's tmux, and only from then on may it be said not to have exited.
func TestAHostedCodexSlowToQuit(t *testing.T) {
	f := codexFixture(t)
	const id = "r-000000000001"
	r := hostedCodex(t, f, id, model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	listed := node.Hosting{Server: server1, Runs: []string{id}}
	f.JudgeHosting(listed, t0)
	if _, err := f.Act(f.agent(r.Key).ID, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	const quitting = 4 * time.Second
	for at := time.Second; at <= quitting; at += time.Second {
		if j := f.JudgeHosting(listed, t0.Add(at)); !slices.Equal(j.Stop, []string{id}) || j.Idle {
			t.Errorf("%s on, quitting: %+v; want it stopped, and the server kept", at, j)
		}
	}
	gone := t0.Add(quitting + time.Second)
	f.judgeThrough("local", node.Hosting{Server: server1}, gone, gone.Add(exitWait-time.Second))
	if strings.Contains(f.logs.String(), "hasn't exited") {
		t.Errorf("before %s were out since it left attn's tmux:\n%s", exitWait, f.logs.String())
	}
	f.JudgeHosting(node.Hosting{Server: server1}, gone.Add(exitWait))
	if !strings.Contains(f.logs.String(), "hasn't exited") {
		t.Errorf("%s after it left attn's tmux:\n%s", exitWait, f.logs.String())
	}
}

// One attn ended whose thread you then opened on Codex's shared daemon has
// ended: that thread's turn is no part of what attn hosted.
func TestAHostedCodexTakenUpByItsDaemon(t *testing.T) {
	f := codexFixture(t)
	r := hostedCodex(t, f, "r-000000000001", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id := f.agent(r.Key).ID
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	r.Key, r.PID, r.StartedAt, r.TTY, r.Terminal, r.RunID = "codex:"+codexThread, 0, t0.Add(2*time.Second), "", "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0.Add(3*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(3*time.Second))
	if a := f.agents[id]; a.run != r.Key || !f.servedOnly(a) {
		t.Fatalf("another agent, or not one the daemon runs: %+v", a)
	}
	if _, live := f.hosted["r-000000000001"]; live || len(f.exits) != 0 || len(f.stopping) != 0 {
		t.Errorf("what attn hosted is live: %v, %d waiting to exit, %d to stop; want it ended", live, len(f.exits), len(f.stopping))
	}
}

// A thread on Codex's shared daemon has no process of its own: it is one that
// goes on in a server, and ends as its harness says.
func TestACodexThreadOnItsDaemon(t *testing.T) {
	f := codexFixture(t)
	r := node.Run{
		Key: "codex:" + codexThread, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", Version: "0.180.0",
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"}, Activity: model.ActivityRunning, Detail: "busy",
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	a := f.agent(r.Key)
	if !f.servedOnly(f.agents[a.ID]) || a.PID != 0 || a.TTY != "" {
		t.Errorf("not one its server runs: %+v", a)
	}
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitOnPurpose}, Health: codexObserved}, t0.Add(time.Minute))
	if d, err := f.Agent(a.ID); err != nil || d.Agent.Intent != model.IntentDone {
		t.Errorf("let go: %s, %v; want it done", d.Agent.Intent, err)
	}
}

// A run from before attn started ends only once Codex could be looked at whole:
// until then it may be one of those that can't be seen.
func TestACodexNotSeenSinceAttnStarted(t *testing.T) {
	f := codexFixture(t)
	run := func(n string) node.Run {
		return node.Run{
			Key: "codex:" + codexThread + n, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", Version: "0.180.0",
			Conversation: node.Conversation{SessionID: codexThread + n, Title: "a thread"}, Activity: model.ActivityRunning, Detail: "busy", ChangedAt: t0,
		}
	}
	one, two, three := run("1"), run("2"), run("3")
	f.Apply(node.Snapshot{Runs: []node.Run{one, two, three}, Health: codexObserved}, t0)
	id, events := f.agent(one.Key).ID, len(f.rec.eventsOf(f.agent(one.Key).ID, store.EventActivity))
	f.restart()

	unseen := codexObserved
	unseen.Harnesses = slices.Clone(unseen.Harnesses)
	unseen.Harnesses[1].Unseen = true
	for i := range 3 {
		f.Apply(node.Snapshot{Runs: []node.Run{two}, Exits: map[string]model.Exit{three.Key: model.ExitOnPurpose}, Health: unseen}, t0.Add(time.Duration(i+1)*time.Minute))
		a := f.agent(one.Key)
		if a.ID != id || a.Activity != model.ActivityUnknown || a.Detail != detailNotSeen || a.State != model.StateUnknown {
			t.Errorf("look %d: %+v; want it unknown", i+1, a)
		}
		if _, ok := f.find(three.Key); ok {
			t.Errorf("look %d: one its harness says has ended stays", i+1)
		}
	}
	// One seen since ends as ever.
	f.Apply(node.Snapshot{Health: unseen}, t0.Add(5*time.Minute))
	if _, ok := f.find(two.Key); ok {
		t.Error("one seen since attn started, then gone, stays")
	}
	f.Apply(node.Snapshot{Runs: []node.Run{one}, Health: codexObserved}, t0.Add(6*time.Minute))
	if a := f.agent(one.Key); a.ID != id || a.Activity != model.ActivityRunning || !a.Since.Equal(t0) || len(f.rec.eventsOf(id, store.EventActivity)) != events {
		t.Errorf("seen again: %+v, %d events, want %d", a, len(f.rec.eventsOf(id, store.EventActivity)), events)
	}
	f.restart()
	f.Apply(node.Snapshot{Health: codexObserved}, t0.Add(7*time.Minute))
	if _, ok := f.find(one.Key); ok {
		t.Error("gone, and nothing unseen: it stays")
	}
}

// A thread of yours that ended is resumed in attn's tmux, as the same agent, in
// a process of its own: by u, and with nothing you started it with where attn
// never read that.
func TestResumeACodexThreadOfYours(t *testing.T) {
	f := codexFixture(t)
	r := node.Run{
		Key: "codex:" + codexThread, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", StartedAt: t0,
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"}, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	id := f.agent(r.Key).ID
	f.act(r.Key, model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitClosed}, Health: codexObserved}, t0.Add(2*time.Second))
	if a := f.agent(r.Key); a.Activity != model.ActivityEnded || !slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v; want a resume offered", a)
	}
	res, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second))
	if err != nil || !started || res.Harness != model.HarnessCodex || res.Session != codexThread || res.Dir != r.Cwd || len(res.Args) != 0 || !res.Begun {
		t.Fatalf("resume: %+v, %v, %v", res, started, err)
	}
	f.ResumeStarted(res.Op.ID, t0.Add(4*time.Second))
	back := codexRun(res.Op.Run, 900, codexThread, model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(node.Snapshot{Runs: []node.Run{back}, Health: codexObserved}, t0.Add(5*time.Second))
	if a := f.byID(id); a.RunID != res.Op.Run || a.Intent != model.IntentActive || len(f.Agents().Agents) != 1 {
		t.Errorf("resumed: %+v, of %d agents; want the same, active", a, len(f.Agents().Agents))
	}
}

// byID returns agent id, on the board.
func (f *fixture) byID(id string) model.Agent {
	f.t.Helper()
	for _, a := range f.Agents().Agents {
		if a.ID == id {
			return a
		}
	}
	f.t.Fatalf("no agent %s on the board", id)
	return model.Agent{}
}

// codexRun is a Codex attn hosts as run id, running session in process pid.
func codexRun(id string, pid int, session string, a model.Activity, b model.Because) node.Run {
	r := run(fmt.Sprintf("pid:%d:1", pid), a, b)
	r.Harness, r.RunID, r.PID, r.Terminal, r.Cwd = model.HarnessCodex, id, pid, model.TerminalTmux, "/Users/test/projects/x"
	r.Name, r.Conversation = "", node.Conversation{SessionID: session}
	return r
}

// openingCodex is codexRun as Codex asks something before it opens a thread.
func openingCodex(id string, pid int) node.Run {
	r := codexRun(id, pid, "", model.ActivityNeedsYou, model.BecauseDialog)
	r.Opening, r.Detail = true, "Codex asks something before it opens: answer it there"
	return r
}

// A Codex attn hosts is one agent whatever its thread: as it asks something
// before it opens one, once it has one, at another (/new), and started again
// where the thread it had was never prompted, so that Codex kept none of it.
func TestAHostedCodexIsOneAgent(t *testing.T) {
	const second, third = codexThread + "2", codexThread + "3"
	f := codexFixture(t)
	first := "r-000000000001"
	if err := f.BeginHosted(node.RunSpec{ID: first, Harness: model.HarnessCodex, Dir: "/Users/test/projects/x", Args: []string{"-s", "read-only"}}, t0); err != nil {
		t.Fatal(err)
	}
	apply := func(after time.Duration, runs ...node.Run) {
		t.Helper()
		f.Apply(node.Snapshot{Runs: runs, Health: codexObserved}, t0.Add(after))
		if n := len(f.Agents().Agents); n != len(runs) {
			t.Fatalf("%s: %d agents, want %d", after, n, len(runs))
		}
	}
	r := openingCodex(first, 900)
	apply(time.Second, r)
	id := f.agent(r.Key).ID
	if a := f.byID(id); a.State != model.StateNeedsYou || a.Because != model.BecauseDialog || a.Title != "x" || a.SessionID != "" || a.RunID != first {
		t.Errorf("as it asks: %+v", a)
	}
	for i, session := range []string{codexThread, second} {
		r = codexRun(first, 900, session, model.ActivityNeedsYou, model.BecauseTurnDone)
		apply(time.Duration(i+2)*time.Second, r)
		if a := f.byID(id); a.SessionID != session || a.State != model.StateNeedsYou {
			t.Errorf("thread %d: %+v", i+1, a)
		}
	}
	said := make([]string, 0, 2)
	for _, e := range f.rec.eventsOf(id, store.EventConversationStarted) {
		said = append(said, summary(e, model.HarnessCodex))
	}
	if want := []string{"it opened its conversation", "a new conversation in its process: /clear or /resume"}; !slices.Equal(said, want) {
		t.Errorf("its events say %q, want %q", said, want)
	}
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{first}}, t0.Add(4*time.Second))

	apply(5 * time.Second)
	j := f.JudgeHosting(node.Hosting{}, t0.Add(6*time.Second))
	if len(j.Resumes) != 1 || j.Resumes[0].Begun || j.Resumes[0].Session != second || !slices.Equal(j.Resumes[0].Args, []string{"-s", "read-only"}) {
		t.Fatalf("lost: %+v; want it started again, as it was started", j)
	}
	op := j.Resumes[0].Op
	f.ResumeAfresh(op.ID, true, t0.Add(6*time.Second))
	f.ResumeStarted(op.ID, t0.Add(6*time.Second))
	r = codexRun(op.Run, 901, third, model.ActivityNeedsYou, model.BecauseTurnDone)
	apply(7*time.Second, r)
	if a := f.byID(id); a.SessionID != third || a.RunID != op.Run || a.Detail != noteStartedAgain {
		t.Errorf("started again: %+v", a)
	}
}

// A resumed Codex that asks something first keeps the conversation it is to go
// on with, so that one lost as it asks is resumed again.
func TestAResumedCodexThatAsksFirst(t *testing.T) {
	f := codexFixture(t)
	r := hostedCodex(t, f, "r-000000000001", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	id := f.agent(r.Key).ID
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	f.Apply(node.Snapshot{Health: codexObserved}, t0.Add(time.Second))
	op := f.JudgeHosting(node.Hosting{}, t0.Add(time.Second)).Resumes[0].Op
	f.ResumeStarted(op.ID, t0.Add(time.Second))

	asks := openingCodex(op.Run, 901)
	f.Apply(node.Snapshot{Runs: []node.Run{asks}, Health: codexObserved}, t0.Add(2*time.Second))
	a := f.byID(id)
	if a.SessionID != codexThread || a.Title != "a thread" || a.Because != model.BecauseDialog || a.Detail != asks.Detail || f.resumingNow(id) {
		t.Errorf("as it asks: %+v, still resuming %t", a, f.resumingNow(id))
	}
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{op.Run}}, t0.Add(2*time.Second))
	f.Apply(node.Snapshot{Health: codexObserved}, t0.Add(3*time.Second))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Second))
	if len(j.Resumes) != 1 || j.Resumes[0].Session != codexThread || !j.Resumes[0].Begun {
		t.Errorf("lost as it asks: %+v; want its conversation resumed", j)
	}
	if n := len(f.rec.eventsOf(id, store.EventConversationStarted)); n != 0 {
		t.Errorf("%d conversations started, want none but its own", n)
	}
}

// The chief keeps the card of a Codex agent you started, whose transcript attn
// reads, and its work left running shows on it.
func TestACodexAgentIsRead(t *testing.T) {
	f := codexFixture(t)
	r := node.Run{
		Key: "codex:" + codexThread, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", StartedAt: t0, Version: "0.180.0",
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread", Context: node.Context{Tokens: 64_600, Window: 258_400}, Spent: &model.Spent{Input: 40, Output: 12}},
		Activity:     model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
		Work: model.WorkCounts{Shells: 1}, ShellLeft: true,
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	got := f.ErrandAgents()
	if len(got) != 1 || got[0].Agent.Harness != model.HarnessCodex || got[0].News == 0 {
		t.Fatalf("errand agents %+v, want it", got)
	}
	if a := got[0].Agent; a.Context == nil || a.Context.UsedPercent != 25 || a.Spent == nil || a.Spent.Input != 40 {
		t.Errorf("its context %+v and tokens %+v", a.Context, a.Spent)
	}
}

// yourCodex is a Codex of yours that runs its own thread, at its prompt, as a
// node sees it.
func yourCodex() node.Run {
	return node.Run{
		Key: "pid:700:1", Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x",
		PID: 700, StartedAt: time.UnixMicro(1), TTY: "/dev/ttys007", Terminal: model.TerminalGhostty, Version: "0.180.0",
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"},
		Activity:     model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
		Args: []string{"-c", "a=1", "-s", "read-only"}, ArgsRead: true,
	}
}

// A Codex of yours that runs its own thread is ended and resumed in attn's tmux
// as the same agent, though nothing says how it ended.
func TestMoveACodexIntoAttn(t *testing.T) {
	f := codexFixture(t)
	r := yourCodex()
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	id := f.agent(r.Key).ID
	op, taken, err := f.BeginMove(id, nextKey(), t0.Add(time.Second))
	if err != nil || !taken {
		t.Fatalf("BeginMove: %v, %v", taken, err)
	}
	f.moveStep()
	if run, ok := f.BeginEnd(op.ID, t0.Add(2*time.Second)); !ok || run != r.Key {
		t.Fatalf("BeginEnd = %q, %v", run, ok)
	}
	f.Apply(node.Snapshot{Health: codexObserved}, t0.Add(3*time.Second))
	res, ok := f.MoveEnded(op.ID, nil, t0.Add(4*time.Second))
	if !ok || res.Harness != model.HarnessCodex || res.Session != codexThread || res.Dir != r.Cwd || !slices.Equal(res.Args, r.Args) {
		t.Fatalf("MoveEnded = %+v, %v; want its thread, folder and options", res, ok)
	}
	f.ResumeStarted(op.ID, t0.Add(5*time.Second))
	now := r
	now.Key, now.PID, now.StartedAt, now.RunID, now.Terminal, now.Args, now.ArgsRead = "pid:900:2", 900, time.UnixMicro(2), op.Run, model.TerminalTmux, nil, false
	f.Apply(node.Snapshot{Runs: []node.Run{now}, Health: codexObserved}, t0.Add(6*time.Second))
	if got, err := f.Operation(op.ID); err != nil || got.State != model.OperationStarted {
		t.Errorf("the move: %+v, %v", got, err)
	}
	if a := f.agent(r.Key); a.ID != id || a.PID != now.PID || a.Runtime != model.RuntimeTmux || a.RunID != op.Run || a.State != model.StateNeedsYou {
		t.Errorf("moved: %+v; want the same agent, hosted", a)
	}
}

// One that Codex's daemon runs isn't moved, whether a terminal is known to show
// it or not, nor one that was started with what a resume would lose.
func TestMoveACodexRefused(t *testing.T) {
	const why = "it was started with --worktree, which attn starts no Codex with, so moving it would lose that"
	daemons := yourCodex()
	daemons.Key, daemons.PID, daemons.TTY, daemons.Terminal, daemons.Args, daemons.ArgsRead = "codex:"+codexThread, 0, "", "", nil, false
	shown := daemons
	shown.Pane, shown.TTY, shown.Terminal = node.Pane{Key: "pid:700:1", PID: 700, Screen: true}, "/dev/ttys007", model.TerminalGhostty
	loses := yourCodex()
	loses.CantMove = why
	for name, tt := range map[string]struct {
		run  node.Run
		want string
	}{
		"its daemon's":                 {daemons, model.HarnessWordsOf(model.HarnessCodex).InDaemon()},
		"its daemon's, in a terminal":  {shown, model.HarnessWordsOf(model.HarnessCodex).InDaemon()},
		"with an option it would lose": {loses, why},
	} {
		f := codexFixture(t)
		f.Apply(node.Snapshot{Runs: []node.Run{tt.run}, Health: codexObserved}, t0)
		id := f.agent(tt.run.Key).ID
		if _, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) || err.Error() != tt.want {
			t.Errorf("%s: BeginMove: %v; want %q", name, err, tt.want)
		}
		if _, _, err := f.MoveSource(id); !errors.Is(err, ErrCantMove) || err.Error() != tt.want {
			t.Errorf("%s: MoveSource: %v; want %q", name, err, tt.want)
		}
	}
}

// A Codex of a host's that attn ends is told from any other process of its
// agent's by the process itself, not by when it began: that is by the host's
// clock, which may be minutes off this Mac's. So it is waited for though the
// node there restarted as it quit, which can no longer place it in attn's tmux,
// and one that you resume in a terminal there meanwhile isn't taken for it.
func TestAHostsCodexSlowToQuit(t *testing.T) {
	for _, off := range []time.Duration{-10 * time.Minute, 0, 10 * time.Minute} {
		f, id, r, look := codexQuitsOnBox(t, off)
		look(2*time.Second, r)
		if _, refused := f.said(id, archivedAt.Add(3*time.Second)); !f.Stopping(quits) || refused != stillEnding {
			t.Errorf("clock %s off, its session gone and it still exiting: stopping %v, u refused %q; want it waited for", off, f.Stopping(quits), refused)
		}
		yours := r
		yours.Key, yours.PID, yours.StartedAt = node.OnHost("box", "pid:950:1"), 950, archivedAt.Add(-5*time.Minute)
		look(4*time.Second, yours)
		if f.Stopping(quits) {
			t.Errorf("clock %s off: one that you began is taken for the one attn ended", off)
		}
	}
}

// A host's clock set as a Codex there quits gives that another start, and so
// another key, once its node begins again. It is waited for all the same, and is
// known to have ended as you had it; a process given its pid since isn't it.
func TestAHostsClockSetAsItsCodexQuits(t *testing.T) {
	for _, set := range []time.Duration{-3 * time.Second, 3 * time.Second} {
		f, id, r, look := codexQuitsOnBox(t, 0)
		at := func(start time.Time) node.Run {
			now := r
			now.Key, now.StartedAt = node.OnHost("box", node.ProcessKey(r.PID, start)), start
			return now
		}
		look(2*time.Second, at(r.StartedAt.Add(set)))
		if _, refused := f.said(id, archivedAt.Add(3*time.Second)); !f.Stopping(quits) || refused != stillEnding {
			t.Errorf("set by %s, and it still exiting: stopping %v, u refused %q; want it waited for", set, f.Stopping(quits), refused)
		}
		look(4*time.Second, at(archivedAt.Add(4*time.Second)))
		if f.Stopping(quits) {
			t.Errorf("set by %s: another process, with its pid, is taken for it", set)
		}

		f, id, r, look = codexQuitsOnBox(t, 0)
		look(2*time.Second, at(r.StartedAt.Add(set)))
		look(4 * time.Second)
		if d, err := f.Agent(id); err != nil || f.Stopping(quits) || d.Agent.LeftWords() != "you marked it done" {
			t.Errorf("set by %s, and it gone: stopping %v, %q, %v", set, f.Stopping(quits), d.Agent.LeftWords(), err)
		}
	}
}

// quits is the run of codexQuitsOnBox, archivedAt when its agent was archived, and
// stillEnding why u refuses it while it exits.
const (
	quits       = "box/r-000000000001"
	stillEnding = "attn is ending its Codex, as you archived it: try again in a moment"
)

var archivedAt = t0.Add(20 * time.Minute)

// codexQuitsOnBox is a Codex that attn hosts on box, that host's clock off by off
// from this Mac's, and ends as you mark it done. look has box's node, which began
// again and can't place it in attn's tmux, whose session of it is gone, list runs,
// in after archivedAt; r is that Codex as it lists it.
func codexQuitsOnBox(t *testing.T, off time.Duration) (f *fixture, id string, r node.Run, look func(in time.Duration, runs ...node.Run)) {
	t.Helper()
	box := answering
	box.Name, box.Harnesses = "box", []string{model.HarnessCodex}
	f = codexFixture(t)
	r = hostedCodex(t, f, quits, model.ActivityNeedsYou)
	r.StartedAt = t0.Add(time.Minute + off)
	r.Host, r.Key = "box", node.OnHost("box", node.ProcessKey(r.PID, r.StartedAt))
	sees := func(at time.Time, listed []string, runs ...node.Run) Judged {
		f.Apply(node.Snapshot{Runs: runs, Health: codexObserved, Hosts: []node.Host{box}}, at)
		return f.JudgeOn("box", node.Hosting{Server: server1, Runs: listed}, at)
	}
	sees(t0.Add(2*time.Minute), []string{quits}, r)
	id = AgentID("box", r.Key)
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), archivedAt); err != nil {
		t.Fatal(err)
	}
	if j := sees(archivedAt.Add(time.Second), []string{quits}, r); !slices.Equal(j.Stop, []string{quits}) {
		t.Errorf("clock %s off: %+v; want it stopped", off, j)
	}
	r.RunID = ""
	return f, id, r, func(in time.Duration, runs ...node.Run) { sees(archivedAt.Add(in), nil, runs...) }
}
