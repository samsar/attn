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

// carried drops what a resume doesn't need, and a harness that can't say
// keeps none; a state with no rule keeps what the row had.
func TestCarried(t *testing.T) {
	in := store.Hosted{Harness: "claude", Args: []string{"--model", "opus", "a prompt"}}
	st := &State{}
	if got := st.carried(in); !slices.Equal(got.Args, in.Args) {
		t.Errorf("no rule: %q, want %q", got.Args, in.Args)
	}
	st.opts.Carried = func(harness string, _ []string) ([]string, bool) {
		if harness != "claude" {
			return nil, false
		}
		return []string{"--model", "opus"}, true
	}
	if got := st.carried(in); !slices.Equal(got.Args, []string{"--model", "opus"}) {
		t.Errorf("carried: %q, want --model opus", got.Args)
	}
	if got := st.carried(store.Hosted{Harness: "other", Args: in.Args}); got.Args != nil {
		t.Errorf("a harness that can't say kept %q, want none", got.Args)
	}
}

// hosted returns r as a run attn hosts: the pane of run id's session in its
// tmux.
func hosted(r node.Run, id string) node.Run {
	r.TTY, r.Terminal, r.RunID = "/dev/ttys010", model.TerminalTmux, id
	return r
}

// An agent attn hosts is an ordinary agent adopted from its run that says what
// hosts it and its run id, also after a daemon restart finds its run again, and
// says neither once its run has ended.
func TestHostedAgent(t *testing.T) {
	f := newFixture(t)
	r := hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-0123456789ab")
	f.Apply(snapshot(r, run("pid:43:1", model.ActivityRunning, "")), t0)
	agents := f.Agents().Agents
	if len(agents) != 2 {
		t.Fatalf("%d agents, want 2", len(agents))
	}
	a := f.agent("pid:42:1")
	if a.Runtime != model.RuntimeTmux || a.RunID != "r-0123456789ab" || a.Terminal != model.TerminalTmux || !a.Hosted() {
		t.Errorf("hosted agent %+v", a)
	}
	if other := f.agent("pid:43:1"); other.Runtime != "" || other.RunID != "" || other.Hosted() {
		t.Errorf("adopted agent: runtime %q, run %q", other.Runtime, other.RunID)
	}
	if got, ok := f.AgentOfRun("pid:42:1"); !ok || got.ID != a.ID {
		t.Errorf("AgentOfRun = %+v, %v", got, ok)
	}
	if _, ok := f.AgentOfRun("pid:99:1"); ok {
		t.Error("AgentOfRun found an agent for a run attn doesn't follow")
	}

	f.restart()
	f.Apply(snapshot(r), t0.Add(time.Minute))
	if again := f.agent("pid:42:1"); again.ID != a.ID || again.RunID != "r-0123456789ab" {
		t.Errorf("after a restart: %+v", again)
	}

	f.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if ended := f.agent("pid:42:1"); ended.Activity != model.ActivityEnded || ended.Runtime != "" || ended.RunID != "" {
		t.Errorf("once its run ended: activity %s, runtime %q, run %q", ended.Activity, ended.Runtime, ended.RunID)
	}
}

// A hosted agent says whether and where a terminal shows its run, and each
// change moves the seq without changing the turn a reply is bound to.
func TestHostedAgentAttached(t *testing.T) {
	f := newFixture(t)
	r := hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-0123456789ab")
	f.Apply(snapshot(r), t0)
	before := f.agent("pid:42:1")
	if before.Attached || before.AttachedIn != "" {
		t.Fatalf("no terminal shows it: %+v", before)
	}
	f.Apply(snapshot(r), t0.Add(30*time.Second))
	seq := f.Seq()
	f.Apply(snapshot(r), t0.Add(40*time.Second))
	if f.Seq() != seq {
		t.Fatalf("a poll that changed nothing moved the seq from %d to %d", seq, f.Seq())
	}

	for i, place := range []model.Place{model.PlaceTab, model.PlaceSplit, model.PlaceBoard, ""} {
		r.Attached, r.AttachedIn = true, place
		f.Apply(snapshot(r), t0.Add(time.Duration(i+1)*time.Minute))
		shown := f.agent("pid:42:1")
		if !shown.Attached || shown.AttachedIn != place || shown.Turn != before.Turn || f.Seq() == seq {
			t.Errorf("a terminal shows it in a %s: attached %v in %q, turn %s (was %s), seq %d (was %d)",
				place, shown.Attached, shown.AttachedIn, shown.Turn, before.Turn, f.Seq(), seq)
		}
		seq = f.Seq()
	}

	r.Attached, r.AttachedIn = false, ""
	f.Apply(snapshot(r), t0.Add(5*time.Minute))
	if detached := f.agent("pid:42:1"); detached.Attached || detached.AttachedIn != "" || detached.Turn != before.Turn {
		t.Errorf("detached: attached %v in %q, turn %s (was %s)", detached.Attached, detached.AttachedIn, detached.Turn, before.Turn)
	}

	r.Attached, r.AttachedIn = true, model.PlaceTab
	f.Apply(snapshot(r), t0.Add(5*time.Minute))
	f.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(6*time.Minute))
	f.Apply(snapshot(), t0.Add(7*time.Minute))
	if ended := f.agent("pid:42:1"); ended.Attached || ended.AttachedIn != "" {
		t.Errorf("once its run ended: %+v", ended)
	}
}

// hostingFixture returns a fixture whose node starts runs, with one agent attn
// started (attn new) as run r-…01 with arguments, found by the poll, its server
// listed: the starting point of every recovery test.
func hostingFixture(t *testing.T) (*fixture, node.Run) {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000001", Harness: "claude", Dir: "/Users/test/projects/pid:42:1", Args: []string{"--model", "opus"}}, t0); err != nil {
		t.Fatal(err)
	}
	r := hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000001")
	f.Apply(snapshot(r), t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	return f, r
}

// The test's servers: the first, and one started after it died.
const (
	server1 = "4242@1791858682"
	server2 = "4300@1791869999"
)

// liveHosted returns attn.db's live hosted runs.
func (f *fixture) liveHosted() []store.Hosted {
	f.t.Helper()
	live, err := f.rec.LiveHosted(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return live
}

// A run attn starts is recorded first, with its folder and arguments; the poll
// finds its agent and a listing notes its server. A retried start is the same
// run. A hosted run attn.db has no record of gets one when the poll finds it.
func TestHostedRecord(t *testing.T) {
	f, r := hostingFixture(t)
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000001", Harness: "claude", Dir: "/elsewhere"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	live := f.liveHosted()
	want := store.Hosted{
		RunID: "r-000000000001", AgentID: AgentID("local", "pid:42:1"), Harness: "claude", Dir: "/Users/test/projects/pid:42:1",
		Args: []string{"--model", "opus"}, Server: server1, State: store.HostedLive, CreatedAt: t0,
	}
	if len(live) != 1 || !sameHosted(live[0], want) {
		t.Fatalf("live %+v\nwant %+v", live, want)
	}
	f.Apply(snapshot(hosted(withHint(run("pid:42:1", model.ActivityRunning, ""), t0), "r-000000000001")), t0.Add(time.Minute))
	if live := f.liveHosted(); !live[0].Turn {
		t.Errorf("its turn runs: %+v", live[0])
	}
	f.Apply(snapshot(r), t0.Add(2*time.Minute))
	if live := f.liveHosted(); live[0].Turn {
		t.Errorf("its turn ended: %+v", live[0])
	}

	select {
	case <-f.Hosting():
	default:
	}
	other := hosted(run("pid:43:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000002")
	f.Apply(snapshot(r, other), t0.Add(3*time.Minute))
	select {
	case <-f.Hosting():
	default:
		t.Error("a run attn.db didn't know left nothing to judge")
	}
	found := store.Hosted{
		RunID: "r-000000000002", AgentID: AgentID("local", "pid:43:1"), Harness: "claude", Dir: "/Users/test/projects/pid:43:1",
		State: store.HostedLive, CreatedAt: t0.Add(3 * time.Minute),
	}
	if live := f.liveHosted(); len(live) != 2 || !sameHosted(live[1], found) {
		t.Errorf("the run found: %+v\nwant %+v", live, found)
	}
}

func sameHosted(a, b store.Hosted) bool {
	return a.RunID == b.RunID && a.AgentID == b.AgentID && a.Harness == b.Harness && a.Dir == b.Dir && slices.Equal(a.Args, b.Args) &&
		a.Server == b.Server && a.State == b.State && a.Turn == b.Turn && a.CreatedAt.Equal(b.CreatedAt) && a.EndedAt.Equal(b.EndedAt)
}

// A run whose process exited while its server ran has ended and isn't resumed;
// one whose server went with it was lost, and its agent is resumed once,
// however often judged.
func TestJudgeHosting(t *testing.T) {
	t.Run("ended while its server ran", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(), t0.Add(time.Minute))
		j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
		if len(j.Resumes) != 0 || !j.Idle {
			t.Errorf("judged %+v; want nothing resumed, the server idle", j)
		}
		if live := f.liveHosted(); len(live) != 0 {
			t.Errorf("live %+v, want it ended", live)
		}
	})
	t.Run("never listed", func(t *testing.T) {
		f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
		f.restart()
		if err := f.BeginHosted(node.RunSpec{ID: "r-000000000009", Harness: "claude", Dir: "/p"}, t0); err != nil {
			t.Fatal(err)
		}
		if j := f.JudgeHosting(node.Hosting{}, t0.Add(time.Minute)); len(j.Resumes) != 0 || j.Idle {
			t.Errorf("judged %+v; want nothing resumed, no server to end", j)
		}
		if live := f.liveHosted(); len(live) != 0 {
			t.Errorf("live %+v, want it ended", live)
		}
	})
	for _, gone := range []node.Hosting{{}, {Server: server2, Runs: []string{"r-0000000000ff"}}} {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(), t0.Add(time.Minute))
		j := f.JudgeHosting(gone, t0.Add(2*time.Minute))
		if len(j.Resumes) != 1 || j.Idle {
			t.Fatalf("server %q: judged %+v; want one resume", gone.Server, j)
		}
		res := j.Resumes[0]
		key := "restart:r-000000000001"
		want := Resume{
			Op: model.Operation{
				ID: operationID(key), Kind: model.OperationResume, Agent: AgentID("local", "pid:42:1"), Run: RunID(key),
				State: model.OperationStarting, Detail: "resumed after a restart", CreatedAt: t0.Add(2 * time.Minute),
			},
			New: true, Dir: "/Users/test/projects/pid:42:1", Session: "session-pid:42:1", Args: []string{"--model", "opus"},
		}
		if res.Op != want.Op || !res.New || res.Dir != want.Dir || res.Session != want.Session || !slices.Equal(res.Args, want.Args) {
			t.Errorf("server %q: resume %+v\nwant %+v", gone.Server, res, want)
		}
		live := f.liveHosted()
		if len(live) != 1 || live[0].RunID != RunID(key) || live[0].Server != "" || !slices.Equal(live[0].Args, want.Args) {
			t.Errorf("server %q: live %+v, want the resume's run alone", gone.Server, live)
		}
		a := f.agent("pid:42:1")
		if a.Detail != "resuming it in attn's tmux" || !slices.Contains(a.Actions, model.ActionResume) {
			t.Errorf("server %q: while it resumes: %q, actions %v; want resume, which says so", gone.Server, a.Detail, a.Actions)
		}
		if again := f.JudgeHosting(gone, t0.Add(3*time.Minute)); len(again.Resumes) != 0 {
			t.Errorf("server %q: judged again: %+v", gone.Server, again)
		}
	}
}

// An agent whose run attn's tmux lost is resumed, held ones too, unless you
// archived it or its conversation already runs; one without a conversation
// needs you.
func TestJudgeHostingDecides(t *testing.T) {
	lost := func(t *testing.T, f *fixture, at time.Time) Judged {
		t.Helper()
		return f.JudgeHosting(node.Hosting{}, at)
	}
	for _, tt := range []struct {
		name   string
		action string
		req    model.ActionRequest
		resume bool
	}{
		{"active", "", model.ActionRequest{}, true},
		{"paused", model.ActionPark, model.ActionRequest{}, true},
		{"waiting", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, true},
		{"done, left running", model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, false},
		{"dropped, left running", model.ActionDrop, model.ActionRequest{Process: model.ProcessKeep}, false},
		{"done, its Claude ended", model.ActionDone, model.ActionRequest{}, false},
		{"dropped, its Claude ended", model.ActionDrop, model.ActionRequest{}, false},
	} {
		f, _ := hostingFixture(t)
		if tt.action != "" {
			f.act("pid:42:1", tt.action, tt.req, t0.Add(time.Second))
		}
		f.Apply(snapshot(), t0.Add(time.Minute))
		if j := lost(t, f, t0.Add(2*time.Minute)); (len(j.Resumes) == 1) != tt.resume {
			t.Errorf("%s: judged %+v, want resumed %v", tt.name, j, tt.resume)
		}
	}

	t.Run("runs already", func(t *testing.T) {
		f, _ := hostingFixture(t)
		byHand := withSession(run("pid:50:1", model.ActivityNeedsYou, model.BecauseTurnDone), "session-pid:42:1")
		f.Apply(snapshot(byHand), t0.Add(time.Minute))
		if j := lost(t, f, t0.Add(2*time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("judged %+v, want nothing resumed", j)
		}
		if !strings.Contains(f.logs.String(), `"why":"its conversation runs already"`) {
			t.Errorf("the log doesn't say why: %s", f.logs.String())
		}
	})
	t.Run("still ending", func(t *testing.T) {
		f, r := hostingFixture(t)
		if j := lost(t, f, t0.Add(time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("judged while its process ends: %+v", j)
		}
		if live := f.liveHosted(); len(live) != 1 || live[0].State != store.HostedLive {
			t.Errorf("live %+v, want it judged later", live)
		}
		f.Apply(snapshot(), t0.Add(2*time.Minute))
		select {
		case <-f.Hosting():
		default:
			t.Error("its run ending left nothing to judge")
		}
		if j := lost(t, f, t0.Add(3*time.Minute)); len(j.Resumes) != 1 {
			t.Errorf("judged once it ended: %+v", j)
		}
		_ = r
	})
	t.Run("no conversation", func(t *testing.T) {
		f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
		f.restart()
		r := hosted(withSession(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), ""), "r-000000000001")
		f.Apply(snapshot(r), t0)
		f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
		f.Apply(snapshot(), t0.Add(time.Minute))
		if j := lost(t, f, t0.Add(2*time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("judged %+v, want nothing resumed", j)
		}
		a := f.agent("pid:42:1")
		if a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+claudes(whyNoConversation) || slices.Contains(a.Actions, model.ActionResume) {
			t.Errorf("the agent: %s, %q, actions %v", a.State, a.Detail, a.Actions)
		}
	})
	t.Run("never listed", func(t *testing.T) {
		f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
		f.restart()
		if err := f.BeginHosted(node.RunSpec{ID: "r-000000000009", Harness: "claude", Dir: "/p"}, t0); err != nil {
			t.Fatal(err)
		}
		f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000009"}}, t0)
		f.Apply(snapshot(), t0.Add(30*time.Second))
		if j := lost(t, f, t0.Add(time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("judged %+v, want nothing resumed", j)
		}
		if !strings.Contains(f.logs.String(), "Claude never listed it") {
			t.Errorf("the log doesn't say why: %s", f.logs.String())
		}
	})
	t.Run("mid-turn", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(hosted(withHint(run("pid:42:1", model.ActivityRunning, ""), t0), "r-000000000001")), t0.Add(time.Second))
		f.Apply(snapshot(), t0.Add(time.Minute))
		j := lost(t, f, t0.Add(2*time.Minute))
		if len(j.Resumes) != 1 || j.Resumes[0].Op.Detail != "its turn was cut short" {
			t.Errorf("judged %+v, want a resume whose card says its turn was cut short", j)
		}
	})
}

// unpolled is what a node shows when every poll so far has failed: nothing
// observed, as after a reboot whose first claude agents --json failed or timed
// out.
func unpolled() node.Snapshot {
	return node.Snapshot{Health: node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{{
		Harness: "claude", LastAttempt: t0, FailingSince: t0, ConsecutiveFailures: 1, LastError: "boom", Stale: true,
	}}}}
}

// After a restart no run is judged lost until the state has observed the
// agents: until then their runs are as the last daemon left them. The first
// observation judges the runs and resumes the lost run's agent.
func TestJudgeHostingWaitsForAnObservation(t *testing.T) {
	f, _ := hostingFixture(t)
	f.restart()
	f.Apply(unpolled(), t0.Add(time.Minute))
	drain(f.Hosting())
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(time.Minute)); len(j.Resumes) != 0 {
		t.Errorf("judged before an observation: %+v, want nothing resumed", j)
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].State != store.HostedLive {
		t.Errorf("live %+v, want it judged later", live)
	}
	if strings.Contains(f.logs.String(), "not resuming") {
		t.Errorf("the log says it isn't resumed: %s", f.logs.String())
	}
	f.Apply(snapshot(), t0.Add(2*time.Minute))
	select {
	case <-f.Hosting():
	default:
		t.Error("the first observation left nothing to judge")
	}
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute)); len(j.Resumes) != 1 {
		t.Errorf("judged once observed: %+v, want its agent resumed", j)
	}
}

// A hosted run whose Claude exited with its pane still open, or that Claude
// hasn't listed yet, is rejudged every poll until the runtime drops it, since
// nothing else signals a pane closing.
func TestRunJudgedUntilItsPaneCloses(t *testing.T) {
	f, _ := hostingFixture(t)
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000002", Harness: "claude", Dir: "/Users/test/projects/other"}, t0); err != nil {
		t.Fatal(err)
	}
	drain(f.Hosting())
	f.Apply(snapshot(), t0.Add(time.Minute))
	select {
	case <-f.Hosting():
	default:
		t.Error("its run's end left nothing to judge")
	}
	both := []string{"r-000000000001", "r-000000000002"}
	f.JudgeHosting(node.Hosting{Server: server1, Runs: both}, t0.Add(time.Minute))
	if live := f.liveHosted(); len(live) != 2 {
		t.Fatalf("live %+v, want both, their panes open", live)
	}
	for i, runs := range [][]string{both, {"r-000000000002"}, nil} {
		at := t0.Add(time.Duration(2+i) * time.Minute)
		f.Apply(snapshot(), at)
		select {
		case <-f.Hosting():
		default:
			t.Fatalf("poll %d left the runs unjudged while the runtime hosts %d with no process of its agent's", i, len(runs))
		}
		f.JudgeHosting(node.Hosting{Server: server1, Runs: runs}, at)
		if live := f.liveHosted(); len(live) != len(runs) {
			t.Errorf("after poll %d, live %+v, want %q", i, live, runs)
		}
	}
	f.Apply(snapshot(), t0.Add(10*time.Minute))
	select {
	case <-f.Hosting():
		t.Error("a poll had the runs judged with none to judge")
	default:
	}
}

// drain takes a pending signal off ch, if any.
func drain(ch <-chan struct{}) {
	select {
	case <-ch:
	default:
	}
}

// A resume whose run Claude hasn't listed yet stays starting, and every poll
// judges the runs: it has started once the poll shows its run, and failed once
// the runtime stops hosting it because its Claude exited first.
func TestResumeAwaitsClaude(t *testing.T) {
	f, res := lostAndJudged(t)
	if op := f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute)); op.State != model.OperationStarting {
		t.Errorf("started, not yet listed: %+v, want it starting", op)
	}
	if a := f.agent("pid:42:1"); a.Detail != "resuming it in attn's tmux" {
		t.Errorf("not yet listed: %q", a.Detail)
	}
	drain(f.Hosting())
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	select {
	case <-f.Hosting():
	default:
		t.Error("a poll left the runs unjudged while a resume awaits Claude")
	}
	if j := f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(4*time.Minute)); len(j.Resumes) != 0 || j.Idle {
		t.Errorf("judged while it awaits Claude: %+v", j)
	}
	resumed := hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), res.Op.Run)
	f.Apply(snapshot(resumed), t0.Add(5*time.Minute))
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarted || op.Detail != "resumed after a restart" {
		t.Errorf("once listed: %+v, %v", op, err)
	}
	if a := f.agent("pid:42:1"); a.RunID != res.Op.Run || a.Detail != "resumed after a restart" {
		t.Errorf("once listed: run %s, %q", a.RunID, a.Detail)
	}
	if events := f.rec.eventsOf(AgentID("local", "pid:42:1"), store.EventResumed); len(events) != 1 {
		t.Errorf("resumed events %+v, want one", events)
	}

	g, other := lostAndJudged(t)
	g.ResumeStarted(other.Op.ID, t0.Add(3*time.Minute))
	g.JudgeHosting(node.Hosting{Server: server2, Runs: []string{other.Op.Run}}, t0.Add(3*time.Minute))
	j := g.JudgeHosting(node.Hosting{Server: server2}, t0.Add(4*time.Minute))
	why := f.WhyExited(other.Harness, other.Dir, other.Session, false)
	if op, err := g.Operation(other.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != why {
		t.Errorf("its Claude exited first: %+v, %v", op, err)
	}
	if a := g.agent("pid:42:1"); a.State != model.StateNeedsYou || a.Detail != "couldn't resume: "+why {
		t.Errorf("its Claude exited first: %s, %q", a.State, a.Detail)
	}
	if !j.Idle || len(g.liveHosted()) != 0 {
		t.Errorf("judged %+v, live %+v; want the server idle, no run live", j, g.liveHosted())
	}
	if !strings.Contains(g.logs.String(), `"cause":"exited"`) {
		t.Errorf("the log doesn't name the cause: %s", g.logs.String())
	}
}

// lostAndJudged returns hostingFixture's agent with its run lost with attn's
// tmux and judged, and its starting resume.
func lostAndJudged(t *testing.T) (*fixture, Resume) {
	t.Helper()
	f, _ := hostingFixture(t)
	f.Apply(snapshot(), t0.Add(time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if len(j.Resumes) != 1 {
		t.Fatalf("judged %+v", j)
	}
	return f, j.Resumes[0]
}

// columnOf returns the board column showing the agent whose first run was key,
// or "" when it is off the board.
func (f *fixture) columnOf(key string) model.ColumnID {
	f.t.Helper()
	id := AgentID("local", key)
	for _, c := range f.Board("").Columns {
		if slices.ContainsFunc(c.Rows, func(a model.Agent) bool { return a.ID == id }) {
			return c.ID
		}
	}
	return ""
}

// An agent attn is resuming sits in Needs you, saying so, with or without
// hooks: as recovery starts it, while it waits for Claude, across a daemon
// restart, and when u retries or brings it back. A held one stays put.
func TestResumingOnTheBoard(t *testing.T) {
	const resuming = "resuming it in attn's tmux"
	onBoard := func(t *testing.T, f *fixture, when string) {
		t.Helper()
		a := f.agent("pid:42:1")
		col := f.columnOf("pid:42:1")
		if col != model.ColumnNeedsYou || a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Detail != resuming || a.Left != nil {
			t.Errorf("%s: in %q, %s, %s, %q, left %+v; want it in Needs you, resuming", when, col, a.State, a.Because, a.Detail, a.Left)
		}
	}

	f, res := lostAndJudged(t)
	onBoard(t, f, "as a recovery starts it")
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	onBoard(t, f, "while it waits for Claude")
	f.restart()
	onBoard(t, f, "after a daemon restart")

	g, failed := lostAndJudged(t)
	g.ResumeFailed(failed.Op.ID, Reason{Cause: "folder_gone", Text: "its folder, /Users/test/projects/pid:42:1, is gone"}, t0.Add(3*time.Minute))
	if _, ok, err := g.BeginResume(AgentID("local", "pid:42:1"), "k-again", t0.Add(4*time.Minute)); !ok || err != nil {
		t.Fatalf("u on one whose resume failed: %v, %v", ok, err)
	}
	onBoard(t, g, "as u tries again")
	if _, _, err := g.BeginResume(AgentID("local", "pid:42:1"), "k-more", t0.Add(4*time.Minute)); !errors.Is(err, ErrCantResume) ||
		!strings.HasSuffix(err.Error(), "it's on the board as it starts") {
		t.Errorf("u while it resumes: %v, want ErrCantResume, saying where it is", err)
	}

	h, _ := hostingFixture(t)
	h.Apply(snapshot(), t0.Add(time.Minute))
	h.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
	if a := h.archivedAgent(AgentID("local", "pid:42:1")); a.State != model.StateEnded {
		t.Fatalf("its process ended: %s, want it ended, archived", a.State)
	}
	if _, ok, err := h.BeginResume(AgentID("local", "pid:42:1"), "k-back", t0.Add(2*time.Minute)); !ok || err != nil {
		t.Fatalf("u on one that had ended: %v, %v", ok, err)
	}
	onBoard(t, h, "as u brings back one that had ended")

	p, _ := hostingFixture(t)
	p.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	p.Apply(snapshot(), t0.Add(time.Minute))
	p.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if a, col := p.agent("pid:42:1"), p.columnOf("pid:42:1"); col != model.ColumnPaused || a.Detail != resuming {
		t.Errorf("one you hold: in %q, %q; want it in Paused, resuming", col, a.Detail)
	}
}

// A resume waiting for Claude whose server stops at that moment was lost with
// it, not exited: its agent is resumed again under a new resume. Its server is
// noted as soon as a listing hosts its run, before its start returns.
func TestResumeLostWithItsServer(t *testing.T) {
	f, res := lostAndJudged(t)
	f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(3*time.Minute))
	if live := f.liveHosted(); len(live) != 1 || live[0].Server != server2 {
		t.Fatalf("live %+v, want the resume's run on its server", live)
	}
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(4*time.Minute))
	key := restartKey(res.Op.Run)
	if len(j.Resumes) != 1 {
		t.Fatalf("judged %+v, want its agent resumed again", j)
	}
	again := j.Resumes[0]
	if again.Op.Run != RunID(key) || again.Op.Detail != "resumed after a restart" || again.Session != res.Session ||
		again.Dir != res.Dir || !slices.Equal(again.Args, res.Args) {
		t.Errorf("resumed again: %+v\nwant it as %+v, under run %s", again, res, RunID(key))
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != "attn's tmux stopped as it resumed it" {
		t.Errorf("the resume lost: %+v, %v", op, err)
	}
	a := f.agent("pid:42:1")
	if f.columnOf("pid:42:1") != model.ColumnNeedsYou || a.Detail != "resuming it in attn's tmux" {
		t.Errorf("resumed again: in %q, %q", f.columnOf("pid:42:1"), a.Detail)
	}
	failed := f.rec.eventsOf(a.ID, store.EventResumeFailed)
	if len(failed) != 1 || summary(failed[0], model.HarnessClaude) != "attn couldn't resume its conversation: attn's tmux stopped as it resumed it" {
		t.Errorf("events %+v", failed)
	}
	if !strings.Contains(f.logs.String(), `"cause":"lost"`) {
		t.Errorf("the log doesn't name the cause: %s", f.logs.String())
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].RunID != again.Op.Run {
		t.Errorf("live %+v, want the new resume's run alone", live)
	}

	back := hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), again.Op.Run)
	f.Apply(snapshot(back), t0.Add(5*time.Minute))
	if op := f.ResumeStarted(again.Op.ID, t0.Add(5*time.Minute)); op.State != model.OperationStarted {
		t.Errorf("resumed again, listed: %+v", op)
	}
	if a := f.agent("pid:42:1"); a.RunID != again.Op.Run || a.Because != model.BecauseTurnDone || a.Detail != "resumed after a restart" {
		t.Errorf("back: run %s, %s, %q", a.RunID, a.Because, a.Detail)
	}
}

// Done or drop on an agent attn is resuming skips the resume and stops its run
// once a listing hosts it; the agent stays archived and u is refused until
// then, across a daemon restart too.
func TestArchivingEndsAResume(t *testing.T) {
	for _, tt := range []struct {
		name, action string
		state        model.State
		started      bool // its start returned before you archived it
		restart      bool
	}{
		{"done as its start waits", model.ActionDone, model.StateDone, false, false},
		{"dropped as its start waits", model.ActionDrop, model.StateDropped, false, false},
		{"done as it waits for Claude", model.ActionDone, model.StateDone, true, false},
		{"dropped as it waits for Claude", model.ActionDrop, model.StateDropped, true, false},
		{"done, then a daemon restart", model.ActionDone, model.StateDone, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, res := lostAndJudged(t)
			id := AgentID("local", "pid:42:1")
			if tt.started {
				f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
			}
			drain(f.Hosting())
			f.act("pid:42:1", tt.action, model.ActionRequest{}, t0.Add(4*time.Minute))
			op, err := f.Operation(res.Op.ID)
			if err != nil || op.State != model.OperationSkipped || op.Detail != "you archived it as attn resumed it" {
				t.Errorf("its resume: %+v, %v; want it skipped, saying why", op, err)
			}
			if a := f.archivedAgent(id); a.State != tt.state || a.Detail != string(tt.state)+" · ended" {
				t.Errorf("the agent: %s, %q; want it archived, saying nothing of a resume", a.State, a.Detail)
			}
			select {
			case <-f.Hosting():
			default:
				t.Error("ending the resume left its run unjudged")
			}
			if _, open := f.Starting(res.Op.ID); open {
				t.Error("a start under way would start the run of a resume you ended")
			}
			if again := f.ResumeStarted(res.Op.ID, t0.Add(5*time.Minute)); again.State != model.OperationSkipped {
				t.Errorf("its start returning: %+v, want it skipped", again)
			}
			if _, _, err := f.BeginResume(id, "k-back", t0.Add(5*time.Minute)); !errors.Is(err, ErrCantResume) || err.Error() != whyStopping {
				t.Errorf("u while its run is stopped: %v, want ErrCantResume, saying so", err)
			}
			if tt.restart {
				f.restart()
			}

			hosting := node.Hosting{Server: server2, Runs: []string{res.Op.Run}}
			if j := f.JudgeHosting(hosting, t0.Add(5*time.Minute)); !slices.Equal(j.Stop, []string{res.Op.Run}) || len(j.Resumes) != 0 || j.Idle {
				t.Errorf("judged %+v; want its run stopped, nothing resumed", j)
			}
			listed := hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), res.Op.Run)
			f.Apply(snapshot(listed), t0.Add(6*time.Minute))
			a := f.agent("pid:42:1")
			if a.Intent != model.IntentDone && a.Intent != model.IntentDropped || a.RunID != res.Op.Run {
				t.Errorf("Claude listing its run before it is stopped: intent %s, run %s; want it archived", a.Intent, a.RunID)
			}
			if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, "k-live", t0.Add(6*time.Minute)); !errors.Is(err, ErrCantResume) {
				t.Errorf("u on it, listed, while its run is stopped: %v, want ErrCantResume", err)
			}
			if _, err := f.Act(id, tt.action, model.ActionRequest{Process: model.ProcessKeep}, "k-keep", t0.Add(6*time.Minute)); !errors.Is(err, ErrEnding) {
				t.Errorf("%s, keep, on it, listed, while its run is stopped: %v, want ErrEnding", tt.action, err)
			}
			if again := f.act("pid:42:1", tt.action, model.ActionRequest{}, t0.Add(6*time.Minute)); again.Ending != res.Op.Run || f.hosted[res.Op.Run].Ending {
				t.Errorf("%s again on it, listed, while its run is stopped: %+v; want it answered as stopping, nothing marked", tt.action, again)
			}
			if j := f.JudgeHosting(hosting, t0.Add(6*time.Minute)); !slices.Equal(j.Stop, []string{res.Op.Run}) {
				t.Errorf("judged again before it stopped: %+v; want it stopped again", j)
			}

			f.Apply(snapshot(), t0.Add(7*time.Minute))
			j := f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(7*time.Minute))
			if len(j.Stop) != 0 || len(j.Resumes) != 0 || !j.Idle || len(f.liveHosted()) != 0 {
				t.Errorf("once stopped: %+v, live %+v; want nothing to stop or resume, the server idle", j, f.liveHosted())
			}
			if a := f.archivedAgent(id); a.State != tt.state {
				t.Errorf("once stopped: %s, want %s", a.State, tt.state)
			}
			if intents := f.rec.eventsOf(id, store.EventIntent); len(intents) == 0 || intents[len(intents)-1].Source != store.SourceYou {
				t.Errorf("intent events %+v; want yours the last", intents)
			}
			if !strings.Contains(f.logs.String(), `"why":"you archived it as attn resumed it"`) {
				t.Errorf("the log doesn't say why: %s", f.logs.String())
			}
			if _, ok, err := f.BeginResume(id, "k-back", t0.Add(8*time.Minute)); !ok || err != nil {
				t.Errorf("u once its run stopped: %v, %v; want it resumed", ok, err)
			}
		})
	}
}

// u on an archived agent resumes it; a card change, a read, a pause or a wait
// leaves that resume going, and done or drop then ends it as any other.
func TestArchivingEndsAResumeYouAskedFor(t *testing.T) {
	f, _ := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
	res, ok, err := f.BeginResume(id, "k-u", t0.Add(2*time.Minute))
	if !ok || err != nil {
		t.Fatalf("u: %v, %v", ok, err)
	}
	goal := "ship it"
	f.act("pid:42:1", model.ActionEdit, model.ActionRequest{Goal: &goal}, t0.Add(3*time.Minute))
	f.act("pid:42:1", model.ActionSeen, model.ActionRequest{}, t0.Add(3*time.Minute))
	f.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Minute))
	f.act("pid:42:1", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0.Add(3*time.Minute))
	if op, open := f.Starting(res.Op.ID); !open || op.State != model.OperationStarting {
		t.Errorf("after its card changed, it was read, paused and set waiting: %+v, %v; want it resuming", op, open)
	}
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(4*time.Minute))
	if op, open := f.Starting(res.Op.ID); open || op.State != model.OperationSkipped {
		t.Errorf("done again: %+v, %v; want it skipped", op, open)
	}
}

// A resume a daemon left starting whose conversation runs as another process is
// skipped, and its run, if that daemon started it, is stopped too, as a second
// Claude on the conversation.
func TestOpenResumesStopsASkippedRun(t *testing.T) {
	f, res := lostAndJudged(t)
	f.restart()
	f.Apply(snapshot(withSession(run("pid:88:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session)), t0.Add(4*time.Minute))
	if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
		t.Fatalf("open %+v, want none: it runs", open)
	}
	if j := f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(4*time.Minute)); !slices.Equal(j.Stop, []string{res.Op.Run}) {
		t.Errorf("judged %+v; want the run the last daemon started stopped", j)
	}
}

// A run whose server a listing doesn't name is lost only once that server no
// longer runs; until then it is judged again each poll.
func TestJudgeHostingConfirmsTheServerIsGone(t *testing.T) {
	unanswered := func(t *testing.T, f *fixture, server string, h node.Hosting, at time.Time) {
		t.Helper()
		f.running = map[string]bool{server: true}
		live := f.liveHosted()
		if j := f.JudgeHosting(h, at); len(j.Resumes) != 0 {
			t.Errorf("its server's process runs: judged %+v, want nothing resumed", j)
		}
		if again := f.liveHosted(); len(again) != len(live) || len(again) == 0 || again[0].State != store.HostedLive {
			t.Errorf("its server's process runs: live %+v, want %+v", again, live)
		}
		drain(f.Hosting())
		f.Apply(snapshot(), at.Add(time.Second))
		select {
		case <-f.Hosting():
		default:
			t.Error("a run left unjudged isn't judged at the next poll")
		}
		f.running = nil
	}
	resumedOnce := func(t *testing.T, f *fixture, h node.Hosting, at time.Time) Judged {
		t.Helper()
		j := f.JudgeHosting(h, at)
		if len(j.Resumes) != 1 {
			t.Errorf("its server gone: judged %+v, want its agent resumed", j)
		}
		if again := f.JudgeHosting(h, at.Add(time.Second)); len(again.Resumes) != 0 {
			t.Errorf("judged again: %+v, want nothing more", again)
		}
		return j
	}

	t.Run("a resume waiting for Claude", func(t *testing.T) {
		f, res := lostAndJudged(t)
		f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(3*time.Minute))
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		unanswered(t, f, server2, node.Hosting{}, t0.Add(4*time.Minute))
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
			t.Errorf("its server's process runs: %+v, %v; want it waiting still", op, err)
		}
		j := resumedOnce(t, f, node.Hosting{}, t0.Add(5*time.Minute))
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || len(j.Resumes) != 1 || j.Resumes[0].Op.Run != RunID(restartKey(res.Op.Run)) {
			t.Errorf("its server gone: %+v, %v, judged %+v; want it lost, its agent resumed again", op, err, j)
		}
	})
	t.Run("a lost run, the daemon running", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(), t0.Add(time.Minute))
		unanswered(t, f, server1, node.Hosting{}, t0.Add(2*time.Minute))
		resumedOnce(t, f, node.Hosting{}, t0.Add(3*time.Minute))
	})
	t.Run("a lost run, the daemon starting", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.restart()
		f.Apply(snapshot(), t0.Add(time.Minute))
		unanswered(t, f, server1, node.Hosting{}, t0.Add(2*time.Minute))
		resumedOnce(t, f, node.Hosting{}, t0.Add(3*time.Minute))
	})
	t.Run("another server named in its place", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(), t0.Add(time.Minute))
		other := node.Hosting{Server: server2}
		unanswered(t, f, server1, other, t0.Add(2*time.Minute))
		resumedOnce(t, f, other, t0.Add(3*time.Minute))
	})
	t.Run("a server attn can't look at", func(t *testing.T) {
		f, _ := hostingFixture(t)
		f.Apply(snapshot(), t0.Add(time.Minute))
		for i := range 2 {
			j := f.State.JudgeHosting("local", node.Hosting{}, func(string) (bool, error) {
				return false, errors.New("sysctl: operation not permitted")
			}, t0.Add(2*time.Minute+time.Duration(i)*time.Second))
			if len(j.Resumes) != 0 || len(f.liveHosted()) != 1 {
				t.Errorf("judged %+v, live %+v; want nothing resumed, the run live", j, f.liveHosted())
			}
		}
		if n := strings.Count(f.logs.String(), "can't tell whether attn's tmux server has stopped"); n != 1 {
			t.Errorf("the log says so %d times, want once: %s", n, f.logs.String())
		}
		resumedOnce(t, f, node.Hosting{}, t0.Add(3*time.Minute))
		if !strings.Contains(f.logs.String(), "can tell whether attn's tmux server has stopped again") {
			t.Errorf("the log doesn't say it can again: %s", f.logs.String())
		}
	})
}

// A resume waits for Claude while no answering listing says otherwise, and u is
// refused meanwhile. A server that answers without the run means its Claude
// exited; the start's server gone means it was lost with it.
func TestResumeWaitsOnAServerThatDoesntAnswer(t *testing.T) {
	id := AgentID("local", "pid:42:1")
	waiting := func(t *testing.T, f *fixture, res Resume, h node.Hosting, at time.Time) {
		t.Helper()
		for i := range 2 {
			if j := f.JudgeHosting(h, at.Add(time.Duration(i)*time.Second)); len(j.Resumes) != 0 || j.Idle {
				t.Errorf("judged %+v, want nothing resumed", j)
			}
		}
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
			t.Errorf("its resume: %+v, %v; want it waiting", op, err)
		}
		if a := f.agent("pid:42:1"); a.Detail != "resuming it in attn's tmux" {
			t.Errorf("its card says %q", a.Detail)
		}
		if _, _, err := f.BeginResume(id, "k-u", at.Add(time.Minute)); !errors.Is(err, ErrCantResume) {
			t.Errorf("u: %v, want ErrCantResume", err)
		}
	}

	t.Run("its server named as it started", func(t *testing.T) {
		f, res := lostAndJudged(t)
		f.StartedOn(res.Op.Run, server2, t0.Add(3*time.Minute))
		if live := f.liveHosted(); len(live) != 1 || live[0].Server != server2 {
			t.Fatalf("live %+v, want its run on the server its start named", live)
		}
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		f.running = map[string]bool{server2: true}
		waiting(t, f, res, node.Hosting{}, t0.Add(4*time.Minute))
		if n := strings.Count(f.logs.String(), `"msg":"attn's tmux server doesn't answer, but runs: judging its runs at every poll until it answers or stops","host":"local","server":"`+server2+`"`); n != 1 {
			t.Errorf("the log says %d times that its server doesn't answer, want once:\n%s", n, f.logs.String())
		}
		f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(5*time.Minute))
		if !strings.Contains(f.logs.String(), `"msg":"attn's tmux server answers again","host":"local","server":"`+server2+`"`) {
			t.Errorf("the log doesn't say it answers again:\n%s", f.logs.String())
		}
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
			t.Errorf("answering, hosting it: %+v, %v; want it waiting", op, err)
		}
	})
	t.Run("its server gone meanwhile", func(t *testing.T) {
		f, res := lostAndJudged(t)
		f.StartedOn(res.Op.Run, server2, t0.Add(3*time.Minute))
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		f.running = map[string]bool{server2: true}
		waiting(t, f, res, node.Hosting{}, t0.Add(4*time.Minute))
		f.running = nil
		if j := f.JudgeHosting(node.Hosting{}, t0.Add(5*time.Minute)); len(j.Resumes) != 1 {
			t.Errorf("its server gone: judged %+v, want its agent resumed again", j)
		}
		if !strings.Contains(f.logs.String(), `"msg":"attn's tmux server that didn't answer has stopped","host":"local","server":"`+server2+`"`) {
			t.Errorf("the log doesn't say it stopped:\n%s", f.logs.String())
		}
	})
	t.Run("its run ended otherwise", func(t *testing.T) {
		f, res := lostAndJudged(t)
		f.StartedOn(res.Op.Run, server2, t0.Add(3*time.Minute))
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		f.running = map[string]bool{server2: true}
		waiting(t, f, res, node.Hosting{}, t0.Add(4*time.Minute))
		f.ResumeFailed(res.Op.ID, Reason{Cause: "tmux_error", Text: "attn's tmux failed"}, t0.Add(5*time.Minute))
		for i := range 2 {
			f.JudgeHosting(node.Hosting{}, t0.Add(6*time.Minute+time.Duration(i)*time.Second))
		}
		if n := strings.Count(f.logs.String(), `"msg":"no longer waiting on attn's tmux server that didn't answer: no run of attn's is noted on it","host":"local","server":"`+server2+`"`); n != 1 {
			t.Errorf("the log says %d times that it no longer waits on its server, want once:\n%s", n, f.logs.String())
		}
	})
	t.Run("no server named", func(t *testing.T) {
		f, res := lostAndJudged(t)
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		waiting(t, f, res, node.Hosting{}, t0.Add(4*time.Minute))
		f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(5*time.Minute))
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != f.WhyExited(res.Harness, res.Dir, res.Session, false) {
			t.Errorf("a server answering without it: %+v, %v; want its Claude exited", op, err)
		}
	})
}

// StartedOn notes the server a live run started on, and does nothing for a run
// whose record has ended or a start that named no server.
func TestStartedOn(t *testing.T) {
	f, _ := hostingFixture(t)
	f.StartedOn("r-000000000001", server2, t0.Add(time.Minute))
	f.StartedOn("r-000000000001", "", t0.Add(time.Minute))
	f.StartedOn("r-0000000000ff", server2, t0.Add(time.Minute))
	if live := f.liveHosted(); len(live) != 1 || live[0].RunID != "r-000000000001" || live[0].Server != server2 {
		t.Errorf("live %+v, want the run on %s alone", live, server2)
	}
}

// A process that began while a skipped resume ran is that resume's run, even if
// Claude lists it only as attn stops it; one that began after is you resuming
// the agent.
func TestArchivingEndsAResumeListedAsItStops(t *testing.T) {
	f, res := lostAndJudged(t)
	id := AgentID("local", "pid:42:1")
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(4*time.Minute))
	if j := f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(5*time.Minute)); !slices.Equal(j.Stop, []string{res.Op.Run}) {
		t.Fatalf("judged %+v, want its run stopped", j)
	}
	f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(6*time.Minute))
	if live := f.liveHosted(); len(live) != 0 {
		t.Fatalf("live %+v, want its run ended", live)
	}

	dying := withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session)
	dying.StartedAt = t0.Add(3 * time.Minute)
	f.Apply(snapshot(dying), t0.Add(7*time.Minute))
	if a := f.agent("pid:42:1"); a.Intent != model.IntentDone {
		t.Errorf("its run listed as it stops: intent %s, want done", a.Intent)
	}

	yours := withSession(run("pid:78:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session)
	yours.StartedAt = t0.Add(8 * time.Minute)
	f.Apply(snapshot(yours), t0.Add(9*time.Minute))
	if a := f.agent("pid:42:1"); a.Intent != model.IntentActive {
		t.Errorf("resumed since: intent %s, want it back, active", a.Intent)
	}
	if intents := f.rec.eventsOf(id, store.EventIntent); len(intents) != 2 || intents[1].Source != store.SourcePoll {
		t.Errorf("intent events %+v; want yours, then the poll's bringing it back", intents)
	}
}

// A resume that started: its operation and event say so, the agent's card says
// why it is back until it runs a turn, and its record carries the resume's
// arguments.
func TestResumeStarted(t *testing.T) {
	f, res := lostAndJudged(t)
	resumed := hosted(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Op.Run)
	resumed.Conversation.SessionID = res.Session
	f.Apply(snapshot(resumed), t0.Add(3*time.Minute))
	if a := f.agent("pid:42:1"); a.Detail != "resumed after a restart" {
		t.Errorf("as the poll first sees its run, before the start returns: %q", a.Detail)
	}
	op := f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	if op.State != model.OperationStarted || op.Detail != "resumed after a restart" || !op.EndedAt.Equal(t0.Add(3*time.Minute)) {
		t.Errorf("operation %+v", op)
	}
	if got, err := f.Operation(res.Op.ID); err != nil || got != op {
		t.Errorf("Operation = %+v, %v", got, err)
	}
	a := f.agent("pid:42:1")
	if a.RunID != res.Op.Run || a.State != model.StateNeedsYou || a.Detail != "resumed after a restart" || !a.Unread {
		t.Errorf("the agent: run %s, %s, %q, unread %v", a.RunID, a.State, a.Detail, a.Unread)
	}
	events := f.rec.eventsOf(a.ID, store.EventResumed)
	if len(events) != 1 || summary(events[0], model.HarnessClaude) != "attn's tmux had stopped: attn resumed its conversation there" {
		t.Errorf("events %+v", events)
	}
	if live := f.liveHosted(); len(live) != 1 || live[0].RunID != res.Op.Run || live[0].AgentID != a.ID || !slices.Equal(live[0].Args, []string{"--model", "opus"}) {
		t.Errorf("live %+v", live)
	}

	f.Apply(snapshot(hosted(withHint(withSession(run("pid:77:1", model.ActivityRunning, ""), res.Session), t0.Add(4*time.Minute)), res.Op.Run)), t0.Add(4*time.Minute))
	f.Apply(snapshot(resumed), t0.Add(5*time.Minute))
	if a := f.agent("pid:42:1"); a.Detail != "needs_you" {
		t.Errorf("after a turn of its own: %q", a.Detail)
	}
}

// A resume that failed: its operation and an event say why, its run's record
// ends, and the agent needs you, saying why, with resume to retry and done and
// drop to archive it, until a live run of it shows or you change its status.
func TestResumeFailed(t *testing.T) {
	f, res := lostAndJudged(t)
	const why = "its folder, /Users/test/projects/pid:42:1, is gone"
	op := f.ResumeFailed(res.Op.ID, Reason{Cause: "folder_gone", Text: why}, t0.Add(3*time.Minute))
	if op.State != model.OperationFailed || op.Detail != why {
		t.Errorf("operation %+v", op)
	}
	a := f.agent("pid:42:1")
	if a.State != model.StateNeedsYou || a.Because != model.BecauseExited || a.Detail != "couldn't resume: "+why {
		t.Errorf("the agent: %s, %s, %q", a.State, a.Because, a.Detail)
	}
	for _, act := range []string{model.ActionResume, model.ActionDone, model.ActionDrop} {
		if !slices.Contains(a.Actions, act) {
			t.Errorf("actions %v lack %s", a.Actions, act)
		}
	}
	events := f.rec.eventsOf(a.ID, store.EventResumeFailed)
	if len(events) != 1 || summary(events[0], model.HarnessClaude) != "attn couldn't resume its conversation: "+why {
		t.Errorf("events %+v", events)
	}
	if live := f.liveHosted(); len(live) != 0 {
		t.Errorf("live %+v, want the resume's run ended", live)
	}
	f.restart()
	if again := f.agent("pid:42:1"); again.Detail != "couldn't resume: "+why {
		t.Errorf("after a restart: %q", again.Detail)
	}

	f.act("pid:42:1", model.ActionPark, model.ActionRequest{}, t0.Add(4*time.Minute))
	if a := f.agent("pid:42:1"); a.State != model.StatePaused {
		t.Errorf("parked: %s, %q", a.State, a.Detail)
	}
}

// A daemon that stops mid-resume leaves it starting, and the next restarts it
// under the same run id, unless its run already shows or its conversation runs
// as another process.
func TestOpenResumes(t *testing.T) {
	f, res := lostAndJudged(t)
	f.restart()
	if a := f.agent("pid:42:1"); a.Detail != "resuming it in attn's tmux" {
		t.Errorf("after a restart, while it resumes: %q", a.Detail)
	}
	f.Apply(unpolled(), t0.Add(3*time.Minute))
	if open := f.OpenResumes(t0.Add(3 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v before the poll observed the agents, want none", open)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
		t.Errorf("before the poll observed the agents: %+v, %v; want it starting still", op, err)
	}
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	open := f.OpenResumes(t0.Add(3 * time.Minute))
	if len(open) != 1 || open[0].Op.ID != res.Op.ID || open[0].Op.Run != res.Op.Run || open[0].Dir != res.Dir ||
		open[0].Session != res.Session || !slices.Equal(open[0].Args, res.Args) {
		t.Errorf("open %+v\nwant %+v", open, res)
	}
	if again := f.OpenResumes(t0.Add(3 * time.Minute)); len(again) != 0 {
		t.Errorf("open again %+v, want none: each is given once", again)
	}
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(3*time.Minute)); len(j.Resumes) != 0 {
		t.Errorf("judged %+v: a run being resumed is the resume's", j)
	}

	f.restart()
	started := hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), res.Op.Run)
	f.Apply(snapshot(started), t0.Add(4*time.Minute))
	if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v, want none: it started", open)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarted {
		t.Errorf("operation %+v, %v", op, err)
	}

	g, other := lostAndJudged(t)
	g.restart()
	g.Apply(snapshot(withSession(run("pid:88:1", model.ActivityNeedsYou, model.BecauseTurnDone), other.Session)), t0.Add(4*time.Minute))
	if open := g.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v, want none: it runs", open)
	}
	if op, err := g.Operation(other.Op.ID); err != nil || op.State != model.OperationSkipped || op.Detail != "its conversation runs already" {
		t.Errorf("operation %+v, %v", op, err)
	}
}

// A resume a daemon left, of an agent the next one can't read at first: it stays
// under way, asked for again at every poll, which the log says once, and starts
// nothing. Once the agent can be read it is handed out, once, and the agent is on the
// board as it starts, and the same one once it has.
func TestOpenResumesOnceTheAgentCanBeRead(t *testing.T) {
	for _, tt := range []struct {
		harness string
		lost    func(t *testing.T) (*fixture, string, Resume)
		seen    func(runs ...node.Run) node.Snapshot
	}{
		{model.HarnessClaude, func(t *testing.T) (*fixture, string, Resume) {
			f, res := lostAndJudged(t)
			return f, AgentID("local", "pid:42:1"), res
		}, snapshot},
		{model.HarnessAntigravity, func(t *testing.T) (*fixture, string, Resume) { return lostAgy(t, onX) }, func(runs ...node.Run) node.Snapshot {
			return node.Snapshot{Runs: runs, Health: agyObserved}
		}},
	} {
		t.Run(tt.harness, func(t *testing.T) {
			f, id, res := tt.lost(t)
			f.rec.failReads(id, errors.New("disk I/O error"))
			f.restart()
			poll := func(minutes int, runs ...node.Run) []Resume {
				t.Helper()
				at := t0.Add(time.Duration(minutes) * time.Minute)
				f.Apply(tt.seen(runs...), at)
				if len(runs) == 0 && !judged(f.Hosting()) {
					t.Errorf("minute %d: a poll left nothing to judge", minutes)
				}
				open := f.OpenResumes(at)
				if j := f.JudgeHosting(node.Hosting{}, at); len(j.Resumes) != 0 || j.Idle {
					t.Errorf("minute %d: judged %+v, want the run left to its resume", minutes, j)
				}
				return open
			}
			for minutes := 3; minutes < 6; minutes++ {
				if open := poll(minutes); len(open) != 0 {
					t.Errorf("minute %d: open %+v, want none", minutes, open)
				}
				if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
					t.Errorf("minute %d: %+v, %v; want it starting still", minutes, op, err)
				}
				if _, started, err := f.BeginResume(id, nextKey(), t0.Add(time.Duration(minutes)*time.Minute)); started || err == nil || !strings.Contains(err.Error(), "disk I/O error") {
					t.Errorf("minute %d: u: %v, %v; want why it can't be read", minutes, started, err)
				}
			}
			if n := strings.Count(f.logs.String(), "can't resume an agent a daemon was resuming, as attn can't read it"); n != 1 {
				t.Errorf("the log says %d times that it can't be read, want once:\n%s", n, f.logs.String())
			}

			f.rec.find(id)
			open := poll(6)
			if len(open) != 1 || open[0].Op.ID != res.Op.ID || open[0].Op.Run != res.Op.Run || open[0].Session != res.Session || !open[0].Begun || !slices.Equal(open[0].Args, res.Args) {
				t.Fatalf("once it can be read: open %+v\nwant %+v", open, res)
			}
			if a := f.byID(id); a.State != model.StateNeedsYou || a.Detail != "resuming it in attn's tmux" {
				t.Errorf("its card as it starts: %s, %q", a.State, a.Detail)
			}
			if again := f.OpenResumes(t0.Add(6 * time.Minute)); len(again) != 0 {
				t.Errorf("open again %+v, want none", again)
			}
			r := withSession(run("pid:950:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session)
			r.Harness = tt.harness
			f.ResumeStarted(res.Op.ID, t0.Add(6*time.Minute))
			poll(7, hosted(r, res.Op.Run))
			if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarted {
				t.Errorf("once its run shows: %+v, %v", op, err)
			}
			if a := f.byID(id); a.RunID != res.Op.Run {
				t.Errorf("back in %q, want %s", a.RunID, res.Op.Run)
			}
		})
	}
}

// One that is handed out once its agent can be read, and then can't start: the agent is
// on the board once, saying why, and u tries again.
func TestOpenResumesThatThenFail(t *testing.T) {
	f, res := lostAndJudged(t)
	id := AgentID("local", "pid:42:1")
	f.rec.failReads(id, errors.New("disk I/O error"))
	f.restart()
	f.Apply(snapshot(), t0.Add(3*time.Minute))
	if open := f.OpenResumes(t0.Add(3 * time.Minute)); len(open) != 0 {
		t.Fatalf("open %+v before it can be read", open)
	}
	f.rec.find(id)
	if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 1 {
		t.Fatalf("open %+v, want its resume", open)
	}
	f.ResumeFailed(res.Op.ID, Reason{Cause: "gone", Text: "its folder is gone"}, t0.Add(4*time.Minute))
	for minutes := 5; minutes < 8; minutes++ {
		agents := f.Agents().Agents
		on := make([]string, 0, len(agents))
		for _, a := range agents {
			on = append(on, a.ID+" "+string(a.State)+" "+a.Detail)
		}
		if want := []string{id + " needs_you couldn't resume: its folder is gone"}; !slices.Equal(on, want) {
			t.Errorf("before minute %d: on the board %q, want %q", minutes, on, want)
		}
		f.Apply(snapshot(), t0.Add(time.Duration(minutes)*time.Minute))
	}
	if again, started, err := f.BeginResume(id, nextKey(), t0.Add(8*time.Minute)); err != nil || !started || again.Op.ID == res.Op.ID {
		t.Errorf("u: %+v, %v, %v; want another resume", again, started, err)
	}
}

// One whose agent couldn't be read until now, and whose conversation another agent has
// gone over to by then, as with Claude's /resume, is skipped: starting it would put a
// second process on it.
func TestOpenResumesOfOneThatRunsAsAnother(t *testing.T) {
	f, res := lostAndJudged(t)
	id := AgentID("local", "pid:42:1")
	f.rec.failReads(id, errors.New("disk I/O error"))
	f.restart()
	other := run("pid:88:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(other), t0.Add(3*time.Minute))
	f.Apply(snapshot(withSession(other, res.Session)), t0.Add(4*time.Minute))
	if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
		t.Fatalf("open %+v before it can be read", open)
	}
	if a := f.agent("pid:88:1"); a.PID != other.PID {
		t.Fatalf("the other: %+v, want it running", a)
	}
	f.rec.find(id)
	if open := f.OpenResumes(t0.Add(5 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v, want none: its conversation runs", open)
	}
	if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationSkipped || op.Detail != "its conversation runs already" {
		t.Errorf("operation %+v, %v; want it skipped", op, err)
	}
}

// One of an agent you had archived, which u was bringing back as the daemon stopped,
// is handed out and stays off the board until its run shows, as with one daemon.
func TestOpenResumesOfAnArchivedAgent(t *testing.T) {
	f, _ := hostingFixture(t)
	id := AgentID("local", "pid:42:1")
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Apply(snapshot(), t0.Add(2*time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Minute))
	res, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Minute))
	if err != nil || !started {
		t.Fatalf("u: %v, %v", started, err)
	}
	f.rec.failReads(id, errors.New("disk I/O error"))
	f.restart()
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
		t.Errorf("open %+v before it can be read", open)
	}
	f.rec.find(id)
	open := f.OpenResumes(t0.Add(5 * time.Minute))
	if len(open) != 1 || open[0].Op.ID != res.Op.ID {
		t.Errorf("open %+v, want its resume", open)
	}
	if on := f.Agents().Agents; len(on) != 0 {
		t.Errorf("on the board as it starts: %+v, want nothing", on)
	}
	f.ResumeFailed(res.Op.ID, Reason{Cause: "gone", Text: "its folder is gone"}, t0.Add(5*time.Minute))
	f.Apply(snapshot(), t0.Add(6*time.Minute))
	if on := f.Agents().Agents; len(on) != 0 {
		t.Errorf("on the board once that failed: %+v, want nothing", on)
	}
}

// One whose agent can't be found ends, once: tried again it would keep its claim for
// ever. The next daemon finds nothing under way, as attn.db still has the agent here:
// without it, it takes no change of the operation, and each daemon ends it for itself.
func TestOpenResumesOfNoAgent(t *testing.T) {
	f, res := lostAndJudged(t)
	f.rec.lose(AgentID("local", "pid:42:1"))
	f.restart()
	ended := func(when string, at time.Time) {
		t.Helper()
		f.Apply(snapshot(), at)
		if open := f.OpenResumes(at); len(open) != 0 {
			t.Errorf("%s: open %+v, want none", when, open)
		}
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != "attn has no record of its agent any more" {
			t.Errorf("%s: %+v, %v; want it failed", when, op, err)
		}
		if live := f.liveOn("local"); len(live) != 0 {
			t.Errorf("%s: its run is live still: %+v", when, live)
		}
		drain(f.Hosting())
		f.Apply(snapshot(), at.Add(time.Second))
		if judged(f.Hosting()) {
			t.Errorf("%s: a poll has it judged again", when)
		}
	}
	ended("at first", t0.Add(3*time.Minute))
	f.restart()
	ended("another daemon later", t0.Add(4*time.Minute))
}

// One whose agent can't be read, but whose start noted a server: its run may be up, so
// nothing starts it again, and it waits as any such does.
func TestOpenResumesUnreadWithAServer(t *testing.T) {
	for name, err := range map[string]error{"unread": errors.New("disk I/O error"), "gone": store.ErrNotFound} {
		t.Run(name, func(t *testing.T) {
			f, res := lostAndJudged(t)
			f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(2*time.Minute))
			f.rec.failReads(AgentID("local", "pid:42:1"), err)
			f.restart()
			f.Apply(snapshot(), t0.Add(3*time.Minute))
			if open := f.OpenResumes(t0.Add(3 * time.Minute)); len(open) != 0 {
				t.Errorf("open %+v, want none", open)
			}
			if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
				t.Errorf("its resume: %+v, %v; want it waiting", op, err)
			}
			if live := f.liveOn("local"); len(live) != 1 {
				t.Errorf("live %+v, want its run", live)
			}
		})
	}
}

// A resume a daemon left whose start noted a server isn't started again; it
// waits for Claude and judging settles it.
func TestOpenResumesWaitsForARunItStarted(t *testing.T) {
	left := func(t *testing.T) (*fixture, Resume) {
		t.Helper()
		f, res := lostAndJudged(t)
		f.StartedOn(res.Op.Run, server2, t0.Add(3*time.Minute))
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		f.restart()
		f.Apply(snapshot(), t0.Add(4*time.Minute))
		if open := f.OpenResumes(t0.Add(4 * time.Minute)); len(open) != 0 {
			t.Errorf("open %+v, want none: its run started", open)
		}
		if !strings.Contains(f.logs.String(), `"msg":"waiting for Claude to list the run of a resume a daemon left","agent":"`+AgentID("local", "pid:42:1")+`","run":"`+res.Op.Run+`"`) {
			t.Errorf("the log doesn't say it waits:\n%s", f.logs.String())
		}
		f.running = map[string]bool{server2: true}
		if j := f.JudgeHosting(node.Hosting{}, t0.Add(5*time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("its server runs, not answering: judged %+v, want nothing resumed", j)
		}
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarting {
			t.Errorf("its server runs, not answering: %+v, %v; want it waiting", op, err)
		}
		if a := f.agent("pid:42:1"); a.Detail != "resuming it in attn's tmux" {
			t.Errorf("its card says %q", a.Detail)
		}
		if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-u", t0.Add(5*time.Minute)); !errors.Is(err, ErrCantResume) {
			t.Errorf("u: %v, want ErrCantResume", err)
		}
		return f, res
	}

	t.Run("Claude lists it", func(t *testing.T) {
		f, res := left(t)
		f.JudgeHosting(node.Hosting{Server: server2, Runs: []string{res.Op.Run}}, t0.Add(6*time.Minute))
		f.Apply(snapshot(hosted(withSession(run("pid:77:1", model.ActivityNeedsYou, model.BecauseTurnDone), res.Session), res.Op.Run)), t0.Add(7*time.Minute))
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationStarted {
			t.Errorf("listed: %+v, %v; want it started", op, err)
		}
	})
	t.Run("its server answers without it", func(t *testing.T) {
		f, res := left(t)
		f.JudgeHosting(node.Hosting{Server: server2}, t0.Add(6*time.Minute))
		if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != f.WhyExited(res.Harness, res.Dir, res.Session, false) {
			t.Errorf("its server answering without it: %+v, %v; want its Claude exited", op, err)
		}
	})
	t.Run("its server gone", func(t *testing.T) {
		f, res := left(t)
		f.running = nil
		j := f.JudgeHosting(node.Hosting{}, t0.Add(6*time.Minute))
		if len(j.Resumes) != 1 || j.Resumes[0].Op.Run != RunID(restartKey(res.Op.Run)) {
			t.Errorf("its server gone: judged %+v, want its agent resumed again", j)
		}
		if again := f.JudgeHosting(node.Hosting{}, t0.Add(7*time.Minute)); len(again.Resumes) != 0 {
			t.Errorf("judged again: %+v, want nothing more", again)
		}
	})
}

// resume on an agent whose process ended resumes its conversation in its last
// hosted folder with its arguments. A retry under its key returns the
// operation.
func TestBeginResume(t *testing.T) {
	f, _ := hostingFixture(t)
	adopted := run("pid:50:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(hosted(run("pid:42:1", model.ActivityNeedsYou, model.BecauseTurnDone), "r-000000000001"), adopted), t0.Add(time.Second))
	if _, ok, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-live", t0.Add(time.Second)); ok || err != nil {
		t.Errorf("a live agent: %v, %v; want Act's", ok, err)
	}
	f.act("pid:42:1", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Second))
	f.act("pid:50:1", model.ActionDone, model.ActionRequest{}, t0.Add(2*time.Second))
	f.Apply(snapshot(), t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))

	res, ok, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-1", t0.Add(2*time.Minute))
	if err != nil || !ok || !res.New || res.Op.Run != RunID("k-1") || res.Op.Detail != "" || res.Dir != "/Users/test/projects/pid:42:1" ||
		res.Session != "session-pid:42:1" || !slices.Equal(res.Args, []string{"--model", "opus"}) {
		t.Errorf("the hosted agent: %+v, %v, %v", res, ok, err)
	}
	if again, ok, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-1", t0.Add(3*time.Minute)); err != nil || !ok || again.New || again.Op != res.Op {
		t.Errorf("again under its key: %+v, %v, %v", again, ok, err)
	}
	if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-2", t0.Add(3*time.Minute)); !errors.Is(err, ErrCantResume) ||
		!strings.HasSuffix(err.Error(), "it's on the board once Claude lists it") {
		t.Errorf("while it resumes: %v, want ErrCantResume, saying where it is", err)
	}
	if _, _, err := f.BeginResume(AgentID("local", "pid:50:1"), "k-1", t0.Add(3*time.Minute)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("its key for another agent: %v, want ErrKeyReused", err)
	}
	if a := f.archivedAgent(AgentID("local", "pid:42:1")); a.State != model.StateDone || a.Detail != "resuming it in attn's tmux" {
		t.Errorf("an archived agent resuming stays archived, saying so: %s, %q", a.State, a.Detail)
	}

	res, ok, err = f.BeginResume(AgentID("local", "pid:50:1"), "k-3", t0.Add(3*time.Minute))
	if err != nil || !ok || res.Dir != "/Users/test/projects/pid:50:1" || res.Args != nil || res.Session != "session-pid:50:1" {
		t.Errorf("an agent attn never hosted: %+v, %v, %v", res, ok, err)
	}

	f.hosts = false
	f.restart()
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	if _, _, err := f.BeginResume(AgentID("local", "pid:42:1"), "k-4", t0.Add(4*time.Minute)); !errors.Is(err, ErrEnded) {
		t.Errorf("where the node starts no runs: %v, want ErrEnded", err)
	}
}

// resume on a held agent whose process ended brings it back to work, as for one
// whose process lives: active, by you, on the board as attn resumes it.
func TestBeginResumeHeld(t *testing.T) {
	for _, action := range []string{model.ActionPark, model.ActionWait} {
		f, _ := hostingFixture(t)
		req := model.ActionRequest{}
		if action == model.ActionWait {
			req.On = model.WaitingOnCI
		}
		f.act("pid:42:1", action, req, t0.Add(time.Second))
		f.Apply(snapshot(), t0.Add(time.Minute))
		f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(time.Minute))
		id := AgentID("local", "pid:42:1")
		if _, ok, err := f.BeginResume(id, "k-1", t0.Add(2*time.Minute)); !ok || err != nil {
			t.Fatalf("%s: %v, %v", action, ok, err)
		}
		a := f.agent("pid:42:1")
		if a.Intent != model.IntentActive || a.Detail != "resuming it in attn's tmux" {
			t.Errorf("%s: intent %s, %q; want active, resuming", action, a.Intent, a.Detail)
		}
		events := f.rec.eventsOf(id, store.EventIntent)
		if last := events[len(events)-1]; last.Source != store.SourceYou {
			t.Errorf("%s: the intent set by %s, want you", action, last.Source)
		}
	}
}

// archivedAgent returns agent id as the Archived view has it.
func (f *fixture) archivedAgent(id string) model.Agent {
	f.t.Helper()
	v, err := f.Archived("", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, a := range v.Agents {
		if a.ID == id {
			return a
		}
	}
	f.t.Fatalf("%s isn't archived", id)
	return model.Agent{}
}

// An agent merged into another (a job attn made an agent of before it knew a
// session had parked it) takes its hosted runs, its resume in flight and a
// skipped resume's run to stop, as attn.db's merge does.
func TestMoveHosted(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true}
	f.restart()
	f.hosted["r-000000000001"] = store.Hosted{RunID: "r-000000000001", AgentID: "a-from", State: store.HostedLive}
	f.hosted["r-000000000002"] = store.Hosted{RunID: "r-000000000002", AgentID: "a-other", State: store.HostedLive}
	f.resuming["a-from"] = store.Operation{ID: "o-1", AgentID: "a-from", Kind: model.OperationResume}
	f.notes["a-from"] = resumedNote{run: "r-000000000001", text: noteRestarted}
	f.stopping["r-000000000003"] = "a-from"
	f.skippedRuns["a-from"] = span{from: t0}
	f.mu.Lock()
	f.moveHosted("a-from", "a-into")
	f.mu.Unlock()
	if f.hosted["r-000000000001"].AgentID != "a-into" || f.hosted["r-000000000002"].AgentID != "a-other" {
		t.Errorf("hosted %+v", f.hosted)
	}
	if op, ok := f.resuming["a-into"]; !ok || op.AgentID != "a-into" || len(f.resuming) != 1 {
		t.Errorf("resuming %+v", f.resuming)
	}
	if sp, ok := f.skippedRuns["a-into"]; f.stopping["r-000000000003"] != "a-into" || !ok || !sp.from.Equal(t0) || len(f.skippedRuns) != 1 {
		t.Errorf("stopping %+v, skipped runs %+v", f.stopping, f.skippedRuns)
	}
	if len(f.notes) != 0 {
		t.Errorf("notes %+v", f.notes)
	}
}

// Two runs of one agent lost at once (a record a crashed daemon left live
// beside the run that followed it) resume it once, and an agent attn is already
// resuming isn't resumed again for another of its runs.
func TestJudgeHostingResumesAnAgentOnce(t *testing.T) {
	f, _ := hostingFixture(t)
	if err := f.BeginHosted(node.RunSpec{ID: "r-000000000002", Harness: "claude", Dir: "/Users/test/projects/pid:42:1"}, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	r := f.hosted["r-000000000002"]
	r.AgentID, r.Server = AgentID("local", "pid:42:1"), server1
	f.hosted["r-000000000002"] = r
	f.mu.Unlock()
	f.Apply(snapshot(), t0.Add(time.Minute))
	if j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute)); len(j.Resumes) != 1 {
		t.Errorf("judged %+v, want one resume", j)
	}
	if !strings.Contains(f.logs.String(), `"why":"attn resumes it already"`) {
		t.Errorf("the log doesn't say why the second wasn't: %s", f.logs.String())
	}
}

// boxHosted is a run attn hosts on the box, at its prompt, with a
// conversation to resume.
func boxHosted(key, id string) node.Run {
	r := withSession(boxRun(key, model.ActivityNeedsYou, model.BecauseTurnDone), "session-"+key)
	r.RunID = id
	return r
}

// sleptServer is the server of attn's tmux on the box as it went to sleep.
const sleptServer = "20@2"

// hostingOnBox is a fixture whose nodes start runs, the box answering with
// runs, which attn hosts, judged once so each notes its server.
func hostingOnBox(t *testing.T, runs ...node.Run) *fixture {
	t.Helper()
	f := newFixture(t)
	f.hosts = true
	f.restart()
	f.Apply(onBox(answering, runs...), t0)
	ids := make([]string, 0, len(runs))
	for _, r := range runs {
		ids = append(ids, r.RunID)
	}
	f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: ids}, t0.Add(time.Second))
	return f
}

// lostAs reports whether agent id's card and its resume-failed event say
// its run was lost as want says.
func (f *fixture) lostAs(id, want string) bool {
	a, _ := f.agentByID(id)
	failed := f.rec.eventsOf(id, store.EventResumeFailed)
	return a.State == model.StateNeedsYou && a.Detail == want && slices.Contains(a.Actions, model.ActionResume) &&
		len(failed) == 1 && strings.Contains(string(failed[0].Payload), `"why":"`+want+`"`)
}

// A run attn hosts on a host whose machine stopped is lost with attn's tmux
// there, judged once the host answers again: its card says when the machine
// stopped, by day and time, since attn.db keeps the words for good, and that
// u resumes it there; the log says it once. Judged before the poll has seen
// its run end, it waits, its words with it.
func TestLostAfterAStop(t *testing.T) {
	f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"))
	stopped := t0.Add(time.Minute)
	f.Apply(onBox(boxMachine(model.MachineStopped, stopped)), t0.Add(2*time.Minute))
	// A new node answers, attn's tmux gone with what it ran.
	f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(3*time.Minute))
	if live := f.liveOn("box"); len(live) != 1 {
		t.Errorf("judged before the poll saw its run end: live %+v", live)
	}
	f.Apply(onBox(answering), t0.Add(3*time.Minute))
	f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(4*time.Minute))
	if want := "lost with attn's tmux on box when its machine stopped on " + stopped.Local().Format("Jan 2 15:04") + ": u resumes it there"; !f.lostAs(boxed("pid:7:7"), want) {
		a, _ := f.agentByID(boxed("pid:7:7"))
		t.Errorf("after the stop: %s, %q, %v; events %+v; want %q", a.State, a.Detail, a.Actions, f.rec.eventsOf(a.ID, store.EventResumeFailed), want)
	}
	const said = `"level":"INFO","msg":"a host came back from a stop without attn's tmux: a stop ends it","host":"box"}`
	if n := strings.Count(f.logs.String(), said); n != 1 {
		t.Errorf("said %d times, want once:\n%s", n, f.logs.String())
	}
}

// After a pause that kept its memory, the host's node answers with attn's
// tmux and its runs as they were: nothing is lost or recorded, and a run
// its tmux loses later, the machine running, is worded as any.
func TestNothingLostAfterAPause(t *testing.T) {
	r := boxHosted("pid:7:7", "box/r-000000000007")
	f := hostingOnBox(t, r)
	id := boxed("pid:7:7")
	events := len(f.rec.eventsOf(id))
	f.Apply(onBox(boxMachine(model.MachineAsleep, t0.Add(time.Minute))), t0.Add(2*time.Minute))
	f.Apply(onBox(answering, r), t0.Add(3*time.Minute))
	if j := f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{r.RunID}}, t0.Add(3*time.Minute)); len(j.Resumes) != 0 || len(f.liveOn("box")) != 1 {
		t.Errorf("after the pause: %+v, live %+v", j, f.liveOn("box"))
	}
	if got := len(f.rec.eventsOf(id)); got != events {
		t.Errorf("%d events written across the pause: %+v", got-events, f.rec.eventsOf(id)[events:])
	}
	f.Apply(onBox(answering), t0.Add(4*time.Minute))
	f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(5*time.Minute))
	if want := "lost with attn's tmux on box: u resumes it there"; !f.lostAs(id, want) {
		a, _ := f.agentByID(id)
		t.Errorf("lost later: %s, %q; want %q", a.State, a.Detail, want)
	}
}

// A resume on a host whose tmux there goes before its run shows: nothing brings the
// agent back on this Mac, its card says what any run lost there says, its events say it
// once, and u resumes it there, once. One you had archived stays so.
func TestAResumeLostOnItsHost(t *testing.T) {
	const want = "lost with attn's tmux on box: u resumes it there"
	for _, before := range []string{model.ActionPark, model.ActionDone} {
		t.Run(before, func(t *testing.T) {
			f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"))
			id := boxed("pid:7:7")
			if _, err := f.Act(id, before, model.ActionRequest{}, nextKey(), t0.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			f.Apply(onBox(answering), t0.Add(2*time.Minute))
			f.JudgeOn("box", node.Hosting{Server: sleptServer}, t0.Add(2*time.Minute))
			u := func(at time.Time) Resume {
				t.Helper()
				res, started, err := f.BeginResume(id, nextKey(), at)
				if err != nil || !started || res.Host != "box" || res.Session != "session-pid:7:7" {
					t.Fatalf("u: %+v, %v, %v; want it resumed on box", res, started, err)
				}
				f.ResumeStarted(res.Op.ID, at)
				if j := f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{res.Op.Run}}, at); len(j.Resumes) != 0 {
					t.Errorf("as it starts: %+v", j)
				}
				return res
			}
			res := u(t0.Add(3 * time.Minute))

			f.Apply(onBox(answering), t0.Add(4*time.Minute))
			if j := f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(4*time.Minute)); len(j.Resumes) != 0 {
				t.Errorf("its tmux gone: resumes %+v, want none", j.Resumes)
			}
			if op, err := f.Operation(res.Op.ID); err != nil || op.State != model.OperationFailed || op.Detail != want {
				t.Errorf("the resume: %+v, %v; want it failed, %q", op, err, want)
			}
			if failed := f.rec.eventsOf(id, store.EventResumeFailed); len(failed) != 1 || !strings.Contains(string(failed[0].Payload), `"why":"`+want+`"`) {
				t.Errorf("its events: %+v, want one that says %q", failed, want)
			}
			if a, _ := f.agentByID(id); before == model.ActionPark && !f.lostAs(id, want) || before == model.ActionDone && a.ID != "" {
				t.Errorf("its card: %+v", a)
			}

			again := u(t0.Add(5 * time.Minute))
			back := boxHosted("pid:8:8", again.Op.Run)
			back.Conversation.SessionID = again.Session
			f.Apply(onBox(answering, back), t0.Add(6*time.Minute))
			if j := f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{again.Op.Run}}, t0.Add(6*time.Minute)); len(j.Resumes) != 0 {
				t.Errorf("back: resumes %+v, want none", j.Resumes)
			}
			if a, _ := f.agentByID(id); a.RunID != again.Op.Run || a.Host != "box" {
				t.Errorf("back: %+v, want the same agent in %s", a, again.Op.Run)
			}
		})
	}
}

// The card of an agent whose run a host lost promises u only where u brings it back. One
// whose harness gives a conversation its id only with a first prompt, or an answer, can
// have none: its card says so and what you can do instead, as u's refusal does. Claude's
// has an id from its start, and one that never began is started again under it. An
// Antigravity's own resume, lost, isn't another agent that has its conversation.
func TestLostOnItsHostWithNoConversation(t *testing.T) {
	const (
		promised = "lost with attn's tmux on box: u resumes it there"
		none     = "lost with attn's tmux on box, with no conversation attn can resume: N starts another there"
	)
	opening := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseDialog)
	opening.Harness, opening.Opening, opening.Conversation = model.HarnessCodex, true, node.Conversation{}
	unprompted := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone)
	unprompted.Harness, unprompted.Conversation = model.HarnessAntigravity, node.Conversation{}
	claude := unprompted
	claude.Harness, claude.Conversation = model.HarnessClaude, node.Conversation{SessionID: "session-7"}
	prompted := unprompted
	prompted.Conversation = claude.Conversation
	for _, tt := range []struct {
		name string
		run  node.Run
		want string
	}{
		{"Codex at its opening question", opening, none},
		{"Antigravity before its first prompt", unprompted, none},
		{"Antigravity with a conversation", prompted, promised},
		{"Claude before its first prompt", claude, promised},
	} {
		for _, during := range []string{"its run", "a resume of it"} {
			t.Run(tt.name+", "+during, func(t *testing.T) {
				box, id := answering, boxed("pid:7:7")
				box.Harnesses = []string{tt.run.Harness}
				f := newFixture(t)
				f.hosts = true
				f.restart()
				first := tt.run
				if during == "its run" {
					first.RunID = "box/r-000000000007"
				}
				f.seenOnBox(box, 0, sleptServer, first)
				if during != "its run" {
					// attn begins none there of an agent with no conversation: its words are to
					// hold all the same.
					f.seenOnBox(box, 1, sleptServer)
					f.resumesOnBox(id, tt.run.Harness, t0.Add(2*time.Minute))
				}
				f.seenOnBox(box, 3, "30@3")

				a, _ := f.agentByID(id)
				failed := f.rec.eventsOf(id, store.EventResumeFailed)
				if a.State != model.StateNeedsYou || a.Detail != tt.want || len(failed) != 1 || !strings.Contains(string(failed[0].Payload), `"why":"`+tt.want+`"`) {
					t.Errorf("its card: %s, %q; events %+v; want %q", a.State, a.Detail, failed, tt.want)
				}
				res, started, err := f.BeginResume(id, nextKey(), t0.Add(4*time.Minute))
				if offered := slices.Contains(a.Actions, model.ActionResume); offered != (tt.want == promised) || started != offered {
					t.Errorf("u offered %v, and taken %v (%v); its card says %q", offered, started, err, a.Detail)
				}
				begun := tt.run.Harness == model.HarnessAntigravity // whose id says that it has a conversation
				if tt.want == promised && (res.Host != "box" || res.Session != "session-7" || res.Begun != begun) {
					t.Errorf("u: %+v, want it back on box, its conversation begun %v", res, begun)
				}
				if tt.want == none && (!errors.Is(err, ErrEnded) || !strings.Contains(err.Error(), "it has no session attn can resume")) {
					t.Errorf("u: %v, want it refused for want of a session", err)
				}
			})
		}
	}
}

// seenOnBox has box seen with runs so many minutes in, and those of attn's judged against
// server, its tmux there, which brings nothing back by itself.
func (f *fixture) seenOnBox(box node.Host, minutes int, server string, runs ...node.Run) {
	f.t.Helper()
	at, ids := t0.Add(time.Duration(minutes)*time.Minute), make([]string, 0, len(runs))
	for _, r := range runs {
		if r.RunID != "" {
			ids = append(ids, r.RunID)
		}
	}
	f.Apply(onBox(box, runs...), at)
	if j := f.JudgeOn("box", node.Hosting{Server: server, Runs: ids}, at); len(j.Resumes) != 0 {
		f.t.Errorf("%d minutes in: resumes %+v, want none by itself", minutes, j.Resumes)
	}
}

// An agent that its host lost while another agent there has its conversation. An agy's card
// names that one, as u's refusal does, and promises no u, which brings it back once the
// other has ended. Claude's and Codex's say nothing: their conversation goes on.
func TestLostOnItsHostWhileItsConversationRuns(t *testing.T) {
	const (
		taken = "its conversation runs already, as another agent: “yours”"
		lost  = "lost with attn's tmux on box, and " + taken
	)
	for _, tt := range []struct{ harness, during, want, refusal string }{
		{model.HarnessAntigravity, "its run", lost, taken},
		{model.HarnessAntigravity, "a resume of it", lost, taken},
		{model.HarnessClaude, "its run", "", whyTaken},
		{model.HarnessCodex, "its run", "", whyTaken},
	} {
		t.Run(tt.harness+", "+tt.during, func(t *testing.T) {
			hosted, yours := boxRun("pid:7:7", model.ActivityNeedsYou, model.BecauseTurnDone), boxRun("pid:8:8", model.ActivityNeedsYou, model.BecauseTurnDone)
			hosted.RunID, yours.Name = "box/r-000000000007", "yours"
			for _, r := range []*node.Run{&hosted, &yours} {
				r.Harness, r.Conversation = tt.harness, node.Conversation{SessionID: onX}
			}
			box, id := answering, boxed("pid:7:7")
			box.Harnesses = []string{tt.harness}
			f := newFixture(t)
			f.hosts = true
			f.restart()
			f.seenOnBox(box, 0, sleptServer, hosted, yours)
			if tt.during != "its run" {
				f.seenOnBox(box, 1, sleptServer, yours)
				f.resumesOnBox(id, tt.harness, t0.Add(2*time.Minute))
			}
			f.seenOnBox(box, 3, "30@3", yours)

			failed := f.rec.eventsOf(id, store.EventResumeFailed)
			if tt.want != "" && !f.lostAs(id, tt.want) || tt.want == "" && len(failed) != 0 {
				a, _ := f.agentByID(id)
				t.Errorf("its card: %s, %q; events %+v; want %q", a.State, a.Detail, failed, tt.want)
			}
			if _, started, err := f.BeginResume(id, nextKey(), t0.Add(4*time.Minute)); started || !errors.Is(err, ErrCantResume) || err.Error() != tt.refusal {
				t.Errorf("u: %v, %v; want it refused: %s", started, err, tt.refusal)
			}
			f.seenOnBox(box, 5, "30@3")
			if res, started, err := f.BeginResume(id, nextKey(), t0.Add(6*time.Minute)); err != nil || !started || res.Host != "box" || res.Session != onX {
				t.Errorf("u once the other has ended: %+v, %v, %v; want it resumed on box", res, started, err)
			}
		})
	}
}

// resumesOnBox has a resume of agent id under way on box since at, started and noted on
// attn's tmux there, whether or not attn would have begun it.
func (f *fixture) resumesOnBox(id, harness string, at time.Time) {
	f.t.Helper()
	const run = "box/r-00000000beef"
	f.mu.Lock()
	b := newBatch()
	op := takeResume(b, id, nextKey(), run, store.Hosted{Harness: harness, Dir: "/home/dev/keep"}, "", true, false, at)
	err := f.commit(b, at)
	f.takeResumed(op)
	f.followResumed(id, at)
	f.settle(true, at)
	f.mu.Unlock()
	if err != nil {
		f.t.Fatal(err)
	}
	f.ResumeStarted(op.ID, at)
	f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{run}}, at)
}

// What became of an agent before its resume on a host was lost stands: one you archived
// meanwhile stays archived, its resume skipped, and one that you started there by hand
// is shown running, and leaves the board as you end it.
func TestAResumeLostOnItsHostMeanwhile(t *testing.T) {
	resuming := func(t *testing.T) (*fixture, string, Resume) {
		f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"))
		id := boxed("pid:7:7")
		if _, err := f.Act(id, model.ActionPark, model.ActionRequest{}, nextKey(), t0.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		f.Apply(onBox(answering), t0.Add(2*time.Minute))
		f.JudgeOn("box", node.Hosting{Server: sleptServer}, t0.Add(2*time.Minute))
		res, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Minute))
		if err != nil || !started {
			t.Fatalf("u: %v, %v", started, err)
		}
		f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
		f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{res.Op.Run}}, t0.Add(3*time.Minute))
		return f, id, res
	}

	t.Run("archived", func(t *testing.T) {
		f, id, res := resuming(t)
		if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(4*time.Minute)); err != nil {
			t.Fatal(err)
		}
		f.Apply(onBox(answering), t0.Add(5*time.Minute))
		if j := f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(5*time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("its tmux gone: resumes %+v, want none", j.Resumes)
		}
		op, err := f.Operation(res.Op.ID)
		if _, shown := f.agentByID(id); shown || err != nil || op.State != model.OperationSkipped || len(f.rec.eventsOf(id, store.EventResumeFailed)) != 0 || len(f.liveOn("box")) != 0 {
			t.Errorf("on the board %v; its resume %+v, %v; its events %+v; live %+v", shown, op, err, f.rec.eventsOf(id), f.liveOn("box"))
		}
	})

	t.Run("running", func(t *testing.T) {
		f, id, _ := resuming(t)
		byHand := withSession(boxRun("pid:9:9", model.ActivityNeedsYou, model.BecauseTurnDone), "session-pid:7:7")
		f.Apply(onBox(answering, byHand), t0.Add(4*time.Minute))
		if j := f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(4*time.Minute)); len(j.Resumes) != 0 {
			t.Errorf("its tmux gone: resumes %+v, want none", j.Resumes)
		}
		if a, _ := f.agentByID(id); a.Activity != model.ActivityNeedsYou || strings.Contains(a.Detail, "lost with") {
			t.Errorf("run by hand: %s, %q", a.Activity, a.Detail)
		}
		f.Apply(onBox(answering, byHand), t0.Add(5*time.Minute))
		f.Apply(onBox(answering), t0.Add(6*time.Minute))
		if a, shown := f.agentByID(id); shown {
			t.Errorf("once you ended it: %s, %q; want it off the board", a.State, a.Detail)
		}
	})
}

// A machine that stops takes a run and a resume with it: both cards say when, each
// agent's events once, and the log once for the host.
func TestARunAndAResumeLostAtOnce(t *testing.T) {
	runs := boxHosted("pid:8:8", "box/r-000000000008")
	f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"), runs)
	id := boxed("pid:7:7")
	if _, err := f.Act(id, model.ActionPark, model.ActionRequest{}, nextKey(), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.Apply(onBox(answering, runs), t0.Add(2*time.Minute))
	f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{runs.RunID}}, t0.Add(2*time.Minute))
	res, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Minute))
	if err != nil || !started {
		t.Fatalf("u: %v, %v", started, err)
	}
	f.ResumeStarted(res.Op.ID, t0.Add(3*time.Minute))
	f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{runs.RunID, res.Op.Run}}, t0.Add(3*time.Minute))
	stopped := t0.Add(4 * time.Minute)
	f.Apply(onBox(boxMachine(model.MachineStopped, stopped)), t0.Add(5*time.Minute))
	f.Apply(onBox(answering), t0.Add(6*time.Minute))
	if j := f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(6*time.Minute)); len(j.Resumes) != 0 {
		t.Errorf("resumes %+v, want none", j.Resumes)
	}
	want := "lost with attn's tmux on box when its machine stopped on " + stopped.Local().Format("Jan 2 15:04") + ": u resumes it there"
	for _, lost := range []string{id, boxed("pid:8:8")} {
		if a, _ := f.agentByID(lost); !f.lostAs(lost, want) {
			t.Errorf("%s: %s, %q; events %+v; want %q, once", lost, a.State, a.Detail, f.rec.eventsOf(lost, store.EventResumeFailed), want)
		}
	}
	if n := strings.Count(f.logs.String(), "a host came back from a stop without attn's tmux"); n != 1 {
		t.Errorf("the log says %d times how the host lost them, want once:\n%s", n, f.logs.String())
	}
}

// A host that comes back from asleep without attn's tmux lost what a pause
// that keeps memory should have kept: each run is recorded lost while it
// was asleep, and the log warns once for the host.
func TestLostWhileAsleep(t *testing.T) {
	f := hostingOnBox(t, boxHosted("pid:7:7", "box/r-000000000007"), boxHosted("pid:8:8", "box/r-000000000008"))
	f.Apply(onBox(boxMachine(model.MachineAsleep, t0.Add(time.Minute))), t0.Add(2*time.Minute))
	f.Apply(onBox(answering), t0.Add(3*time.Minute))
	f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(3*time.Minute))
	for _, key := range []string{"pid:7:7", "pid:8:8"} {
		if want := "lost with attn's tmux on box while its machine was asleep: u resumes it there"; !f.lostAs(boxed(key), want) {
			a, _ := f.agentByID(boxed(key))
			t.Errorf("%s: %s, %q; want %q", key, a.State, a.Detail, want)
		}
	}
	const warning = `"level":"WARN","msg":"a host came back from asleep without attn's tmux: its provider's pause didn't keep its memory","host":"box"}`
	if n := strings.Count(f.logs.String(), warning); n != 1 {
		t.Errorf("warned %d times, want once:\n%s", n, f.logs.String())
	}
}

// A host's note of how its machine slept is forgotten once nothing of
// attn's there is left to judge lost: once its lost runs are judged, or as
// it answers with every run attn hosts there, shown by its node or listed by
// its tmux. Until then it is kept.
func TestTheNoteIsForgotten(t *testing.T) {
	noted := func(f *fixture) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, ok := f.slept["box"]
		return ok
	}
	r := boxHosted("pid:7:7", "box/r-000000000007")
	slept := onBox(boxMachine(model.MachineAsleep, t0.Add(time.Minute)))

	f := hostingOnBox(t, r)
	f.Apply(onBox(boxMachine(model.MachineStopped, t0.Add(time.Minute))), t0.Add(time.Minute))
	f.Apply(onBox(answering), t0.Add(2*time.Minute))
	if !noted(f) {
		t.Error("forgotten before its lost run was judged")
	}
	f.JudgeOn("box", node.Hosting{Server: "30@3"}, t0.Add(3*time.Minute))
	if noted(f) {
		t.Error("kept once its lost run was judged")
	}

	f = hostingOnBox(t, r)
	f.Apply(slept, t0.Add(time.Minute))
	f.Apply(onBox(answering, r), t0.Add(2*time.Minute))
	if noted(f) {
		t.Error("kept once its node showed every run")
	}

	f = hostingOnBox(t, r)
	f.Apply(slept, t0.Add(time.Minute))
	f.Apply(onBox(node.Host{Answering: true, Stale: true}), t0.Add(2*time.Minute))
	if !noted(f) {
		t.Error("forgotten as its node answered without having looked")
	}
	f.JudgeOn("box", node.Hosting{Server: sleptServer, Runs: []string{r.RunID}}, t0.Add(3*time.Minute))
	if noted(f) {
		t.Error("kept once its tmux listed every run")
	}
}
