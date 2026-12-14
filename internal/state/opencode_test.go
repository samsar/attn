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
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// openCodeFixture returns a fixture whose node runs Claude and OpenCode and
// starts runs; attn only observes OpenCode's.
func openCodeFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts"}},
		{ID: model.HarnessOpenCode, Name: "OpenCode", Capabilities: []string{"hooks", "transcripts", "versions"}},
		{ID: pi, Name: "Pi", Capabilities: []string{}},
	}}
	f.restart()
	return f
}

// openCodeObserved is the health of a node observing Claude and OpenCode at t0.
var openCodeObserved = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
	{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Version: "2.1.304"},
	{Harness: model.HarnessOpenCode, LastAttempt: t0, LastSuccess: t0, Version: "2.1.0", Hooks: model.Hooks{Installed: true}},
}}

// tuiPane is the OpenCode TUI that shows the sessions below.
var tuiPane = node.Pane{Key: "pid:901:1", PID: 901, StartedAt: time.UnixMicro(1)}

// openCodeRun returns OpenCode's session as shown by tuiPane, with activity a
// and reason b.
func openCodeRun(session string, a model.Activity, b model.Because) node.Run {
	return node.Run{
		Key: "opencode:" + session, Harness: model.HarnessOpenCode, Kind: model.KindInteractive, Cwd: "/Users/test/projects/" + session,
		Pane: tuiPane, TTY: "/dev/ttys001", Terminal: model.TerminalITerm2, Version: "2.1.0",
		Conversation: node.Conversation{SessionID: session, Title: "title " + session},
		Activity:     a, Because: b, Detail: string(a),
	}
}

// One TUI shows three OpenCode sessions: each is an OpenCode agent of its own,
// none parked on another's pane, each its own run in attn.db.
func TestOneTUIThreeAgents(t *testing.T) {
	f := openCodeFixture(t)
	runs := []node.Run{
		openCodeRun("ses_a", model.ActivityRunning, ""),
		openCodeRun("ses_b", model.ActivityNeedsYou, model.BecauseApproval),
		openCodeRun("ses_c", model.ActivityNeedsYou, model.BecauseTurnDone),
	}
	f.Apply(node.Snapshot{Runs: runs, Health: openCodeObserved}, t0)
	f.Apply(node.Snapshot{Runs: runs, Health: openCodeObserved}, t0.Add(time.Second))
	for _, r := range runs {
		a, ok := f.find(r.Key)
		if !ok || a.Harness != model.HarnessOpenCode || a.SessionID != r.Conversation.SessionID || a.Activity != r.Activity || a.Terminal != model.TerminalITerm2 {
			t.Errorf("%s: %+v, %v", r.Key, a, ok)
		}
		if a.Job != "" || a.ShownBy != nil {
			t.Errorf("%s reads as a parked job: %+v", r.Key, a)
		}
	}
	if n := len(f.Agents().Agents); n != 3 {
		t.Errorf("%d agents, want 3", n)
	}
	open, err := f.rec.OpenRuns(t.Context(), AgentID("local", "opencode:ses_a"))
	if err != nil || !slices.Equal(open, []string{"opencode:ses_a"}) {
		t.Errorf("open runs %v, %v; want its own alone, never the TUI's", open, err)
	}
}

// attn only observes OpenCode's agents: it offers no resume for one and refuses
// to resume, move, restart or reply to one, saying so.
func TestOpenCodeAgentsAreObservedOnly(t *testing.T) {
	f := openCodeFixture(t)
	live := openCodeRun("ses_a", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(node.Snapshot{Runs: []node.Run{live}, Health: openCodeObserved}, t0)
	id := AgentID("local", live.Key)
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) || err.Error() != "attn doesn't move OpenCode agents into its tmux yet" {
		t.Errorf("move: %v", err)
	}
	if _, _, err := f.BeginRestart(id, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != "attn doesn't restart OpenCode agents yet" {
		t.Errorf("restart: %v", err)
	}
	if _, err := f.BeginReply(id, model.ReplyRequest{Text: "go on"}, nextKey(), t0.Add(time.Second)); err == nil || err.Error() != "attn doesn't reply to OpenCode agents yet" {
		t.Errorf("reply: %v", err)
	}

	// Held, it stays on the board as its run ends.
	f.act(live.Key, model.ActionPark, model.ActionRequest{}, t0.Add(1500*time.Millisecond))
	f.Apply(node.Snapshot{Runs: nil, Health: openCodeObserved}, t0.Add(2*time.Second))
	a, ok := f.find(live.Key)
	if !ok || a.Activity != model.ActivityEnded || slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v, %v; want no resume offered", a, ok)
	}
	if _, _, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second)); !errors.Is(err, ErrEnded) || err.Error() != "attn doesn't resume OpenCode agents yet" {
		t.Errorf("resume: %v", err)
	}
}

// While OpenCode's adapter waits for attn's plugins as the daemon starts, its
// agents not seen yet are no problem: the trust verdict is ok, saying so in
// words that don't change by the second, and counts as reporting only the
// agents that do; those restored of OpenCode's stay unknown on the board.
// Anything else wrong still shows, and so does OpenCode once it should have
// been seen.
func TestTrustWhileOpenCodeIsNotSeenYet(t *testing.T) {
	const why = "waiting for attn's plugins in OpenCode to report, as attn has just started"
	const notSeen = "opencode agents not seen yet: " + why
	claude := node.HarnessHealth{Harness: "claude", LastAttempt: t0, LastSuccess: t0}
	warming := node.HarnessHealth{Harness: model.HarnessOpenCode, LastAttempt: t0, LastError: why, Warming: true}
	late := warming
	late.Warming = false
	failing := claude
	failing.LastSuccess, failing.Stale, failing.ConsecutiveFailures, failing.FailingSince, failing.LastError = time.Time{}, true, 2, t0, "claude exited"
	working := run("pid:42:1", model.ActivityRunning, "")
	lost := run("pid:43:1", model.ActivityUnknown, "")
	lost.Detail = "unknown: no status"
	for _, c := range []struct {
		name      string
		harnesses []node.HarnessHealth
		runs      []node.Run
		restored  int // OpenCode agents the daemon before this one knew
		level     model.TrustLevel
		says      string
	}{
		{"no agents", []node.HarnessHealth{claude, warming}, nil, 0, model.TrustOK, notSeen},
		{"Claude's agents", []node.HarnessHealth{claude, warming}, []node.Run{working}, 0, model.TrustOK, "1 agent reporting; " + notSeen},
		{"and OpenCode's from before", []node.HarnessHealth{claude, warming}, []node.Run{working, run("pid:44:1", model.ActivityRunning, "")}, 2, model.TrustOK, "2 agents reporting; " + notSeen},
		{"OpenCode's from before alone", []node.HarnessHealth{claude, warming}, nil, 1, model.TrustOK, notSeen},
		{"one of Claude's unknown", []node.HarnessHealth{claude, warming}, []node.Run{working, lost}, 1, model.TrustDegraded, "1 of 3 agents unknown: no status"},
		{"Claude failing", []node.HarnessHealth{warming, failing}, nil, 0, model.TrustDegraded, "claude agents failing since " + clock(t0) + ": claude exited"},
		{"past its time", []node.HarnessHealth{claude, late}, []node.Run{working}, 0, model.TrustDegraded, notSeen},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := openCodeFixture(t)
			before := make([]node.Run, 0, c.restored)
			for i := range c.restored {
				before = append(before, openCodeRun(fmt.Sprintf("ses_%d", i), model.ActivityRunning, ""))
			}
			f.Apply(node.Snapshot{Runs: before, Health: openCodeObserved}, t0)
			f.restart()
			f.Apply(node.Snapshot{Runs: c.runs, Health: node.Health{Interval: 15 * time.Second, Harnesses: c.harnesses}}, t0.Add(time.Second))
			st := f.Status(t0.Add(time.Second))
			if st.Trust.Level != c.level || st.Trust.Summary != c.says {
				t.Errorf("trust %+v, want %s: %s", st.Trust, c.level, c.says)
			}
			if want := len(c.runs) + c.restored; st.Agents.Total != want || st.Agents.Unknown < c.restored {
				t.Errorf("agents %+v, want %d, OpenCode's %d unknown", st.Agents, want, c.restored)
			}
			for _, r := range before {
				if a, ok := f.find(r.Key); !ok || a.Activity != model.ActivityUnknown {
					t.Errorf("%s: %+v, %v; want it on the board, unknown", r.Key, a, ok)
				}
			}
		})
	}
}

// This Mac's OpenCode waiting to be seen says nothing of one on a host that
// doesn't answer: its agent's unknown still shows.
func TestTrustWhileOpenCodeIsNotSeenYetHere(t *testing.T) {
	f := openCodeFixture(t)
	there := openCodeRun("ses_box", model.ActivityRunning, "")
	there.Key, there.Host = node.OnHost("box", there.Key), "box"
	f.Apply(onBox(node.Host{Answering: true, Harnesses: []string{"claude", model.HarnessOpenCode}}, there), t0)
	away := onBox(notAnsweringSince(t0))
	away.Health = node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastAttempt: t0, LastSuccess: t0},
		{Harness: model.HarnessOpenCode, LastAttempt: t0, LastError: "waiting", Warming: true}}}
	f.Apply(away, t0.Add(time.Second))
	if st := f.Status(t0.Add(time.Second)); st.Trust.Level != model.TrustDegraded || !strings.HasPrefix(st.Trust.Summary, "1 of 1 agents unknown: box offline since") {
		t.Errorf("trust %+v", st.Trust)
	}
}

// An OpenCode session a TUI shows again after its run ended (TUIs reopen their
// tabs) is the same run, live again. Its agent returns if only the run's end
// put it away, but one you marked done or dropped yourself stays so.
func TestAnOpenCodeSessionShownAgain(t *testing.T) {
	tests := []struct {
		name   string
		action string // what you did while its TUI showed it
		exit   model.Exit
		want   model.Intent
	}{
		{"ended on purpose", "", model.ExitOnPurpose, model.IntentActive},
		{"its TUI gone without a word", "", model.ExitVanished, model.IntentActive},
		{"set done by you", model.ActionDone, model.ExitOnPurpose, model.IntentDone},
		{"set done by you, its TUI gone without a word", model.ActionDone, model.ExitVanished, model.IntentDone},
		{"dropped by you", model.ActionDrop, model.ExitOnPurpose, model.IntentDropped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := openCodeFixture(t)
			live := openCodeRun("ses_a", model.ActivityNeedsYou, model.BecauseTurnDone)
			id := AgentID("local", live.Key)
			f.Apply(node.Snapshot{Runs: []node.Run{live}, Health: openCodeObserved}, t0)
			if tt.action != "" {
				f.act(live.Key, tt.action, model.ActionRequest{}, t0.Add(time.Second))
			}
			f.Apply(node.Snapshot{Exits: map[string]model.Exit{live.Key: tt.exit}, Health: openCodeObserved}, t0.Add(2*time.Second))
			f.Apply(node.Snapshot{Runs: []node.Run{live}, Health: openCodeObserved}, t0.Add(3*time.Second))

			rec, err := f.rec.Agent(t.Context(), id)
			if err != nil || rec.Intent.Kind != tt.want {
				t.Fatalf("shown again: %s, %v; want %s", rec.Intent.Kind, err, tt.want)
			}
			if a, ok := f.find(live.Key); tt.want == model.IntentActive && (!ok || a.Activity != model.ActivityNeedsYou) {
				t.Errorf("shown again: %+v, %v; want it on the board, needing you", a, ok)
			}
			page, err := f.Events(id, 0, 2)
			if err != nil {
				t.Fatal(err)
			}
			said := make([]string, 0, len(page.Events))
			for _, e := range page.Events {
				said = append(said, e.Summary)
			}
			if !slices.Contains(said, "its session is open again") {
				t.Errorf("its newest events say %q; want that its session is open again", said)
			}
			if back := slices.Contains(said, "done → active · its run is live again"); back != (tt.want == model.IntentActive && tt.exit == model.ExitOnPurpose) {
				t.Errorf("its newest events say %q", said)
			}
		})
	}
}

// An errand reads the agents of every harness whose transcripts the node reads,
// OpenCode's beside Claude's, and none of a harness whose it doesn't, since an
// errand's packet and the tripwires read the agent's transcript.
func TestErrandAgentsByCapability(t *testing.T) {
	f := openCodeFixture(t)
	runs := []node.Run{
		run("a", model.ActivityNeedsYou, model.BecauseTurnDone),
		openCodeRun("ses_a", model.ActivityNeedsYou, model.BecauseTurnDone),
		openCodeRun("ses_b", model.ActivityRunning, ""),
		ofPi(run("p", model.ActivityNeedsYou, model.BecauseTurnDone)),
	}
	health := openCodeObserved
	health.Harnesses = append(slices.Clone(health.Harnesses), node.HarnessHealth{Harness: pi, LastAttempt: t0, LastSuccess: t0})
	f.Apply(node.Snapshot{Runs: runs, Health: health}, t0)
	f.Apply(node.Snapshot{Runs: runs, Health: health}, t0.Add(time.Second))
	for _, key := range []string{"opencode:ses_a", "opencode:ses_b", "p"} {
		if rec, err := f.rec.Agent(t.Context(), AgentID("local", key)); err != nil || !rec.Begun {
			t.Fatalf("the fixture: %s's conversation hasn't begun: %+v, %v", key, rec, err)
		}
	}
	got := f.ErrandAgents()
	ids := make([]string, 0, len(got))
	for _, a := range got {
		ids = append(ids, a.Agent.ID)
	}
	want := []string{AgentID("local", "a"), AgentID("local", "opencode:ses_a"), AgentID("local", "opencode:ses_b")}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("errand agents %v, want %v: Claude's and OpenCode's, not pi's", ids, want)
	}
}

// Each OpenCode agent carries its session's tab in the TUI that shows it, as
// its run says, and follows it as tabs close: one left alone in its TUI carries
// none, nor one whose run ended. Agents compare it as a value, so the same tabs
// reported again change nothing a client shows.
func TestOpenCodeTabsOnAgents(t *testing.T) {
	f := openCodeFixture(t)
	tabbed := func(session string, n, of int) node.Run {
		r := openCodeRun(session, model.ActivityNeedsYou, model.BecauseTurnDone)
		if of > 0 {
			r.Tab = &model.Tab{N: n, Of: of}
		}
		return r
	}
	three := func() []node.Run {
		return []node.Run{tabbed("ses_a", 1, 3), tabbed("ses_b", 2, 3), tabbed("ses_c", 3, 3)}
	}
	tabs := func(when string, want map[string]*model.Tab) {
		t.Helper()
		for key, tab := range want {
			a, ok := f.find(key)
			if !ok || (tab == nil) != (a.Tab == nil) || (tab != nil && *a.Tab != *tab) {
				t.Errorf("%s: %s's tab %+v (found %v), want %+v", when, key, a.Tab, ok, tab)
			}
		}
	}
	f.Apply(node.Snapshot{Runs: three(), Health: openCodeObserved}, t0)
	f.Apply(node.Snapshot{Runs: three(), Health: openCodeObserved}, t0.Add(time.Second))
	tabs("three tabs", map[string]*model.Tab{"opencode:ses_a": {N: 1, Of: 3}, "opencode:ses_b": {N: 2, Of: 3}, "opencode:ses_c": {N: 3, Of: 3}})
	seq := f.Agents().Seq
	f.Apply(node.Snapshot{Runs: three(), Health: openCodeObserved}, t0.Add(2*time.Second))
	if got := f.Agents().Seq; got != seq {
		t.Errorf("the same tabs said afresh moved the sequence from %d to %d", seq, got)
	}
	// What a session spent, reported each poll as a new value, is no change
	// either.
	spending := func() []node.Run {
		runs := three()
		for i := range runs {
			runs[i].Conversation.Spent = &model.Spent{Input: 1200, Output: 340, CostUSD: 0.42}
		}
		return runs
	}
	f.Apply(node.Snapshot{Runs: spending(), Health: openCodeObserved}, t0.Add(2500*time.Millisecond))
	seq = f.Agents().Seq
	f.Apply(node.Snapshot{Runs: spending(), Health: openCodeObserved}, t0.Add(2600*time.Millisecond))
	if got := f.Agents().Seq; got != seq {
		t.Errorf("the same spend said afresh moved the sequence from %d to %d", seq, got)
	}
	if a, _ := f.find("opencode:ses_a"); a.Spent == nil || a.Spent.Input != 1200 {
		t.Errorf("ses_a's spend: %+v", a.Spent)
	}

	// The second tab closed, its agent held: it ends with no tab.
	f.act("opencode:ses_b", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Second))
	f.Apply(node.Snapshot{Runs: []node.Run{tabbed("ses_a", 1, 2), tabbed("ses_c", 2, 2)}, Exits: map[string]model.Exit{"opencode:ses_b": model.ExitOnPurpose},
		Health: openCodeObserved}, t0.Add(4*time.Second))
	tabs("the second tab closed", map[string]*model.Tab{"opencode:ses_a": {N: 1, Of: 2}, "opencode:ses_c": {N: 2, Of: 2}, "opencode:ses_b": nil})
	if b, ok := f.find("opencode:ses_b"); !ok || b.Activity != model.ActivityEnded {
		t.Errorf("the closed tab's agent: %+v, %v; want it held, ended", b, ok)
	}

	// The first closed too: the one left alone in its TUI carries none.
	f.Apply(node.Snapshot{Runs: []node.Run{tabbed("ses_c", 0, 0)}, Exits: map[string]model.Exit{"opencode:ses_a": model.ExitOnPurpose},
		Health: openCodeObserved}, t0.Add(5*time.Second))
	tabs("one tab left", map[string]*model.Tab{"opencode:ses_c": nil})
}
