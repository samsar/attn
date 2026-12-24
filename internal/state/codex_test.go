package state

import (
	"errors"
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
		{ID: model.HarnessCodex, Name: "Codex", Capabilities: []string{"hooks", "transcripts", "versions", "tokens", "served", "hosts_alone"}},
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
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second+exitWait))
	if logs := f.logs.String(); !strings.Contains(logs, "hasn't exited") || strings.Contains(logs, "goes on in its harness's server") {
		t.Errorf("logs:\n%s", logs)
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

// attn starts no Codex, so one that ended is yours to pick up, and nothing is
// recorded of a resume it refuses.
func TestACodexThreadIsYoursToPickUp(t *testing.T) {
	f := codexFixture(t)
	r := node.Run{
		Key: "codex:" + codexThread, Harness: model.HarnessCodex, Kind: model.KindInteractive, Cwd: "/Users/test/projects/x", StartedAt: t0,
		Conversation: node.Conversation{SessionID: codexThread, Title: "a thread"}, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: codexObserved}, t0)
	id := AgentID("local", r.Key)
	f.act(r.Key, model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitClosed}, Health: codexObserved}, t0.Add(2*time.Second))
	a, ok := f.find(r.Key)
	if !ok || a.Activity != model.ActivityEnded || slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v, %v; want no resume offered", a, ok)
	}
	const want = "its process has ended, and attn can't start Codex here; to pick it up, run this in a terminal: " +
		"cd /Users/test/projects/x && codex resume " + codexThread
	if _, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second)); started || !errors.Is(err, ErrEnded) || err.Error() != want {
		t.Errorf("resume: %v, %v\nwant %s", started, err, want)
	}
	if a := f.agent(r.Key); a.Intent != model.IntentPaused {
		t.Errorf("a refused resume left it %s", a.Intent)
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
