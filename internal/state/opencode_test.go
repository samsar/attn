package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// openCodeFixture returns a fixture whose node runs Claude and OpenCode and
// starts runs of both; attn moves, restarts and replies to Claude's alone.
func openCodeFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, hosts: true, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "restart", "move", "reply"}},
		{ID: model.HarnessOpenCode, Name: "OpenCode", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}},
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

// attn resumes OpenCode's agents, and refuses to move, restart or reply to
// one by its harness's capabilities, saying why in words naming it.
func TestWhatAttnDoesWithOpenCodeAgents(t *testing.T) {
	f := openCodeFixture(t)
	live := openCodeRun("ses_a", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(node.Snapshot{Runs: []node.Run{live}, Health: openCodeObserved}, t0)
	id := AgentID("local", live.Key)
	if _, _, err := f.BeginMove(id, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantMove) || err.Error() != "attn doesn't move OpenCode agents into its tmux yet" {
		t.Errorf("move: %v", err)
	}
	if _, _, err := f.BeginRestart(id, model.RestartRequest{NoSave: true}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrCantRestart) || err.Error() != "attn doesn't restart OpenCode agents onto a new version yet" {
		t.Errorf("restart: %v", err)
	}
	if _, err := f.BeginReply(id, model.ReplyRequest{Text: "go on"}, nextKey(), t0.Add(time.Second)); err == nil ||
		!strings.HasPrefix(err.Error(), "attn doesn't reply to OpenCode agents yet: OpenCode takes a reply only on its command line") {
		t.Errorf("reply: %v", err)
	}
	// Nor what would be a command to Claude, or keys: sending it any other way
	// would do no better.
	for _, text := range []string{"!ls", "/new", "a\x1bb"} {
		if _, err := f.BeginReply(id, model.ReplyRequest{Text: text}, nextKey(), t0.Add(time.Second)); !errors.Is(err, ErrInvalid) ||
			err.Error() != "attn doesn't reply to OpenCode agents yet: OpenCode takes a reply only on its command line, where other processes and its log would read it; reply in its own window" {
			t.Errorf("reply %q: %v", text, err)
		}
	}

	// Held, it stays on the board as its run ends, and resumes in attn's tmux.
	f.act(live.Key, model.ActionPark, model.ActionRequest{}, t0.Add(1500*time.Millisecond))
	f.Apply(node.Snapshot{Runs: nil, Health: openCodeObserved}, t0.Add(2*time.Second))
	a, ok := f.find(live.Key)
	if !ok || a.Activity != model.ActivityEnded || !slices.Contains(a.Actions, model.ActionResume) {
		t.Errorf("ended: %+v, %v; want resume offered", a, ok)
	}
	res, started, err := f.BeginResume(id, nextKey(), t0.Add(3*time.Second))
	if err != nil || !started || res.Harness != model.HarnessOpenCode || res.Session != "ses_a" {
		t.Errorf("resume: %+v, %v, %v", res, started, err)
	}
}

// Resumed again as it starts from Archived, an OpenCode agent is on the board
// once OpenCode shows it; where attn starts none, the refusal has OpenCode's
// own command.
func TestAnEndedOpenCodeAgentIsItsOwn(t *testing.T) {
	f := openCodeFixture(t)
	r := openCodeRun("ses_a", model.ActivityNeedsYou, model.BecauseTurnDone)
	id := AgentID("local", r.Key)
	resume := func(at time.Time) error {
		_, _, err := f.BeginResume(id, nextKey(), at)
		return err
	}
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.act(r.Key, model.ActionDone, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Health: openCodeObserved}, t0.Add(2*time.Second))
	if err := resume(t0.Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := resume(t0.Add(4 * time.Second)); !errors.Is(err, ErrCantResume) || err.Error() != "attn is resuming it already: it's on the board once OpenCode shows it" {
		t.Errorf("resumed twice: %v", err)
	}

	f = openCodeFixture(t)
	f.hosts = false
	f.restart()
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.act(r.Key, model.ActionPark, model.ActionRequest{}, t0.Add(time.Second))
	f.Apply(node.Snapshot{Health: openCodeObserved}, t0.Add(2*time.Second))
	const want = "its process has ended, and attn can't start OpenCode here; to pick it up, run this in a terminal: cd /Users/test/projects/ses_a && opencode --session ses_a"
	if err := resume(t0.Add(3 * time.Second)); !errors.Is(err, ErrEnded) || err.Error() != want {
		t.Errorf("resumed where attn starts none: %v\nwant %s", err, want)
	}

	const run1 = "r-000000000001"
	f = openCodeFixture(t)
	r.RunID, r.Terminal, r.Conversation.SessionID = run1, model.TerminalTmux, ""
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{run1}}, t0)
	f.Apply(node.Snapshot{Health: openCodeObserved}, t0.Add(time.Minute))
	f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if a := f.agent(r.Key); a.Detail != "couldn't resume: OpenCode never gave it a conversation to resume" {
		t.Errorf("lost with no conversation: %q", a.Detail)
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

// hostedOpenCode records run id hosting session in attn's tmux, its TUI
// showing it there with the activity given.
func hostedOpenCode(t *testing.T, f *fixture, id, session string, a model.Activity) node.Run {
	t.Helper()
	if err := f.BeginHosted(node.RunSpec{ID: id, Harness: model.HarnessOpenCode, Dir: "/Users/test/projects/" + session}, t0); err != nil {
		t.Fatal(err)
	}
	r := openCodeRun(session, a, "")
	r.Pane = node.Pane{Key: "pid:900:1", PID: 900, RunID: id, Screen: true}
	r.TTY, r.Terminal, r.RunID = "/dev/ttys010", model.TerminalTmux, id
	return r
}

// attn's tmux lost with a hosted OpenCode agent mid-turn: its session goes
// on in OpenCode's server, a run with no process or pane, and attn resumes
// it all the same, its card saying it resumed after a restart, never that
// its turn was cut short (OpenCode's next server resumes the turn). One
// whose session a pane of attn's tmux still shows isn't resumed.
func TestRecoveringAHostedOpenCodeAgent(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)

	bg := openCodeRun("ses_a", model.ActivityRunning, "")
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal = model.KindBackground, node.Pane{}, "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(time.Minute))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute))
	if len(j.Resumes) != 1 || j.Resumes[0].Session != "ses_a" || j.Resumes[0].Harness != model.HarnessOpenCode || j.Resumes[0].Op.Detail != noteRestarted {
		t.Fatalf("judged %+v; want ses_a resumed, after a restart", j)
	}

	g := openCodeFixture(t)
	shown := hostedOpenCode(t, g, "r-000000000002", "ses_b", model.ActivityRunning)
	g.Apply(node.Snapshot{Runs: []node.Run{shown}, Health: openCodeObserved}, t0)
	g.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000002"}}, t0)
	// The session shown by another pane of attn's tmux, as the first went.
	again := shown
	again.Pane.RunID, again.RunID = "r-000000000003", "r-000000000003"
	g.Apply(node.Snapshot{Runs: []node.Run{again}, Health: openCodeObserved}, t0.Add(time.Minute))
	if j := g.JudgeHosting(node.Hosting{}, t0.Add(2*time.Minute)); len(j.Resumes) != 0 {
		t.Errorf("judged %+v; want no resume of a session attn's tmux shows", j)
	}
}

// resumeNote never says a served harness's turn was cut short, and says it
// resumed after a restart only on recovery.
func TestResumeNote(t *testing.T) {
	for _, tt := range []struct {
		key                 string
		turn, fresh, served bool
		want                string
	}{
		{"k", true, false, false, noteCutShort},
		{restartKey("r-1"), true, false, false, noteCutShort},
		{"k", true, false, true, ""},
		{restartKey("r-1"), true, false, true, noteRestarted},
		{restartKey("r-1"), false, false, false, noteRestarted},
		{restartKey("r-1"), false, false, true, noteRestarted},
		{restartKey("r-1"), false, true, true, noteStartedAgain},
		{"k", false, false, true, ""},
	} {
		if got := resumeNote(tt.key, tt.turn, tt.fresh, tt.served); got != tt.want {
			t.Errorf("resumeNote(%+v) = %q, want %q", tt, got, tt.want)
		}
	}
}

// Done with process end on a working hosted OpenCode agent names its turn to
// stop; on an idle one, a Claude, without end, or for a request Act would
// answer from its key or refuse, none. Its event says what became of its
// OpenCode, and why its turn goes on where attn couldn't stop it.
func TestTurnToStop(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	id := AgentID("local", r.Key)
	end := model.ActionRequest{Process: model.ProcessEnd}
	spec, run, ok := f.TurnToStop(id, model.ActionDone, end, nextKey())
	if !ok || spec != (node.InterruptSpec{Harness: model.HarnessOpenCode, Session: "ses_a", Run: r.Key}) || run != "r-000000000001" {
		t.Errorf("working: %+v, %s, %v", spec, run, ok)
	}
	used := nextKey()
	if _, err := f.Act(id, model.ActionSeen, model.ActionRequest{}, used, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, action string
		req          model.ActionRequest
		key          string
	}{
		{"keep", model.ActionDone, model.ActionRequest{Process: model.ProcessKeep}, nextKey()},
		{"no process", model.ActionDone, model.ActionRequest{}, nextKey()},
		{"park", model.ActionPark, end, nextKey()},
		{"a key used for seen", model.ActionDone, end, used},
		{"params done doesn't take", model.ActionDone, model.ActionRequest{Process: model.ProcessEnd, Note: "x"}, nextKey()},
		{"no such agent", model.ActionDone, end, nextKey()},
	} {
		agent := id
		if tt.name == "no such agent" {
			agent = "a-000000000000"
		}
		if _, _, ok := f.TurnToStop(agent, tt.action, tt.req, tt.key); ok {
			t.Errorf("%s: a turn to stop", tt.name)
		}
	}
	const why = "its turn goes on in OpenCode's server: attn couldn't stop it (OpenCode's server isn't running)"
	done := nextKey()
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd, TurnGoesOn: why}, done, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	intents := f.rec.eventsOf(id, store.EventIntent)
	if len(intents) == 0 || !strings.HasSuffix(summary(intents[len(intents)-1], model.HarnessOpenCode), " · attn ended its OpenCode · "+why) {
		t.Errorf("events %+v", intents)
	}
	if _, _, ok := f.TurnToStop(id, model.ActionDone, end, done); ok {
		t.Error("done again under its key: a turn to stop")
	}

	idle := openCodeFixture(t)
	r = hostedOpenCode(t, idle, "r-000000000001", "ses_a", model.ActivityNeedsYou)
	r.Because = model.BecauseTurnDone
	idle.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	if _, _, ok := idle.TurnToStop(AgentID("local", r.Key), model.ActionDone, end, nextKey()); ok {
		t.Error("an idle agent: a turn to stop")
	}
}

// model.ObservedOnly is gone: callers gate on a harness's capabilities.
func TestNothingGatesOnAHarnessID(t *testing.T) {
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile(path)
		if err == nil && strings.Contains(string(b), "ObservedOnly") {
			t.Errorf("%s gates on ObservedOnly", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A hosted OpenCode agent you marked done, resumed: its run keeps its key
// (its session's), and the run attn resumed it in brings it back to active.
func TestResumingADoneOpenCodeAgent(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityNeedsYou)
	r.Because = model.BecauseTurnDone
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id := f.agent(r.Key).ID
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	f.Apply(node.Snapshot{Health: openCodeObserved}, t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second))
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("resume: %v, %v", ok, err)
	}
	again := r
	again.Pane.RunID, again.RunID = res.Op.Run, res.Op.Run
	f.Apply(node.Snapshot{Runs: []node.Run{again}, Health: openCodeObserved}, t0.Add(time.Minute+time.Second))
	if a := f.agent(r.Key); a.ID != id || a.Intent != model.IntentActive {
		t.Errorf("resumed: %s %s, want %s active", a.ID, a.Intent, id)
	}
}

// A hosted OpenCode TUI says it closed whether you quit it or attn's tmux
// ended. Until the run is judged it closed, its agent active; quit with
// attn's tmux still running, it is done as you ended its session, whether
// judging or the poll sees it first; lost with attn's tmux, it is resumed.
// Either way nothing is left waiting on judging.
func TestAHostedOpenCodeTUICloses(t *testing.T) {
	for _, tt := range []struct {
		name        string
		hosting     node.Hosting
		judgedFirst bool
		done        bool
	}{
		{"you quit it", node.Hosting{Server: server1}, false, true},
		{"you quit it, judged first", node.Hosting{Server: server1}, true, true},
		{"attn's tmux ended", node.Hosting{}, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := openCodeFixture(t)
			r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityNeedsYou)
			r.Because = model.BecauseTurnDone
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
			id := f.agent(r.Key).ID
			closed := node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitOnPurpose}, Health: openCodeObserved}
			var j Judged
			if tt.judgedFirst {
				j = f.JudgeHosting(tt.hosting, t0.Add(time.Second))
				f.Apply(closed, t0.Add(2*time.Second))
			} else {
				f.Apply(closed, t0.Add(time.Second))
				if a := f.agent(r.Key); a.Intent != model.IntentActive {
					t.Fatalf("closed, before judging: %s", a.Intent)
				}
				j = f.JudgeHosting(tt.hosting, t0.Add(2*time.Second))
			}
			d, err := f.Agent(id)
			if err != nil {
				t.Fatal(err)
			}
			if done := d.Agent.Intent == model.IntentDone; done != tt.done || (len(j.Resumes) == 1) == tt.done {
				t.Errorf("judged: %s, resumes %+v; want done %v", d.Agent.Intent, j.Resumes, tt.done)
			}
			if len(f.quit) != 0 {
				t.Errorf("still waiting on judging: %v", f.quit)
			}
		})
	}
}

// /new, or another session, in a hosted OpenCode TUI: the session it let go
// is done as you left it, whether the poll sees the new one in its pane at
// once or later, and the new one is the hosted agent.
func TestANewSessionInAHostedTUI(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("later %v", later), func(t *testing.T) {
			f := openCodeFixture(t)
			a := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityNeedsYou)
			a.Because = model.BecauseTurnDone
			f.Apply(node.Snapshot{Runs: []node.Run{a}, Health: openCodeObserved}, t0)
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
			left := map[string]model.Exit{a.Key: model.ExitOnPurpose}
			b := openCodeRun("ses_b", model.ActivityNeedsYou, model.BecauseTurnDone)
			b.Pane, b.TTY, b.Terminal, b.RunID = a.Pane, a.TTY, a.Terminal, a.RunID
			if later {
				f.Apply(node.Snapshot{Exits: left, Health: openCodeObserved}, t0.Add(time.Second))
				f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(time.Second))
				left = nil
			}
			f.Apply(node.Snapshot{Runs: []node.Run{b}, Exits: left, Health: openCodeObserved}, t0.Add(2*time.Second))
			d, err := f.Agent(AgentID("local", a.Key))
			if err != nil {
				t.Fatal(err)
			}
			if d.Agent.Intent != model.IntentDone {
				t.Errorf("the session it left: %s, want done", d.Agent.Intent)
			}
			if got := f.agent(b.Key); got.Intent != model.IntentActive || f.hosted["r-000000000001"].AgentID != got.ID {
				t.Errorf("the new session: %s, hosted %+v", got.Intent, f.hosted["r-000000000001"])
			}
			if len(f.quit) != 0 {
				t.Errorf("still waiting on judging: %v", f.quit)
			}
		})
	}
}

// attn's tmux lost mid-turn: the TUI says it closed, and its session's turn
// goes on in OpenCode's server, no longer in attn's tmux. That alone has the
// runs judged, which resumes it; the turn ending as the resume starts isn't
// you ending its session; once a TUI shows it again its card says it
// resumed after a restart.
func TestAttnsTmuxLostMidTurn(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	drain(f.Hosting())
	bg := openCodeRun("ses_a", model.ActivityRunning, "")
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal = model.KindBackground, node.Pane{}, "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(time.Second))
	if !judged(f.Hosting()) {
		t.Fatal("its run left attn's tmux, and the runs weren't judged")
	}
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Second))
	if len(j.Resumes) != 1 || j.Resumes[0].Session != "ses_a" {
		t.Fatalf("judged %+v; want ses_a resumed", j)
	}
	if _, live := f.hosted["r-000000000001"]; live {
		t.Error("the run attn's tmux lost is still live")
	}
	res := j.Resumes[0]
	id := AgentID("local", r.Key)
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, t0.Add(3*time.Second))
	if d, err := f.Agent(id); err != nil || d.Agent.Intent != model.IntentActive {
		t.Fatalf("its turn ended as attn resumed it: %+v, %v; want active", d.Agent.Intent, err)
	}
	f.ResumeStarted(res.Op.ID, t0.Add(4*time.Second))
	again := r
	again.Activity, again.Because, again.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, ""
	again.Pane.RunID, again.RunID = res.Op.Run, res.Op.Run
	f.Apply(node.Snapshot{Runs: []node.Run{again}, Health: openCodeObserved}, t0.Add(5*time.Second))
	if a := f.agent(r.Key); a.ID != id || a.Intent != model.IntentActive || a.Detail != noteRestarted {
		t.Errorf("resumed: %s %s %q; want %s active, %q", a.ID, a.Intent, a.Detail, id, noteRestarted)
	}
}

// Done with end on a working hosted OpenCode agent whose turn attn couldn't
// stop: its TUI ends, and its session's turn goes on in OpenCode's server.
// Resume says so until the turn ends, and the log, past exitWait, says the
// turn goes on, never that a process hasn't exited; so for a session begun
// before attn hosted it (one resumed), whose run began when it did.
func TestATurnGoesOnAfterDone(t *testing.T) {
	for _, tt := range []struct {
		name    string
		started time.Time
	}{
		{"a session begun in attn's tmux", t0.Add(time.Second)},
		{"a session resumed", t0.Add(-time.Hour)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := openCodeFixture(t)
			r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
			r.StartedAt = tt.started
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(2*time.Second))
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(2*time.Second))
			id := AgentID("local", r.Key)
			const why = "its turn goes on in OpenCode's server: attn couldn't stop it (OpenCode's server isn't running)"
			if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd, TurnGoesOn: why}, nextKey(), t0.Add(3*time.Second)); err != nil {
				t.Fatal(err)
			}
			bg := r
			bg.Kind, bg.Pane, bg.TTY, bg.Terminal, bg.RunID = model.KindBackground, node.Pane{}, "", "", ""
			f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(4*time.Second))
			f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(4*time.Second))
			if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(5*time.Second)); err == nil ||
				err.Error() != "its turn goes on in OpenCode's server: try again once it ends" {
				t.Errorf("resume: %v", err)
			}
			if d, err := f.Agent(id); err != nil || d.Agent.Intent != model.IntentDone {
				t.Errorf("after resume: %+v, %v; want it done", d.Agent.Intent, err)
			}
			f.judgeThrough("local", node.Hosting{Server: server1}, t0.Add(4*time.Second), t0.Add(4*time.Second+exitWait))
			logs := f.logs.String()
			if !strings.Contains(logs, "ending the OpenCode of an agent you archived") ||
				!strings.Contains(logs, "the turn of an agent you archived goes on in its harness's server") || strings.Contains(logs, "hasn't exited") {
				t.Errorf("logs:\n%s", logs)
			}
			f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, t0.Add(2*exitWait))
			f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*exitWait))
			if logs := f.logs.String(); !strings.Contains(logs, "that went on in its harness's server has ended") {
				t.Errorf("the log once its turn ended:\n%s", logs)
			}
		})
	}
}

// An OpenCode agent whose TUI attn ended, its session still shown, no longer
// in attn's tmux: resume says its turn goes on only while that turn hasn't
// ended, running or waiting on you, that attn is ending it while attn can't
// tell, and otherwise goes.
func TestResumeOnceAttnEndedItsTUI(t *testing.T) {
	const goesOn = "its turn goes on in OpenCode's server: try again once it ends"
	ending := fmt.Sprintf(whyEnding, "OpenCode")
	for _, tt := range []struct {
		name     string
		activity model.Activity
		because  model.Because
		want     string
	}{
		{"its turn done", model.ActivityNeedsYou, model.BecauseTurnDone, ""},
		{"its turn failed", model.ActivityNeedsYou, model.BecauseError, ""},
		{"working", model.ActivityRunning, "", goesOn},
		{"waiting for your approval", model.ActivityNeedsYou, model.BecauseApproval, goesOn},
		{"asking you a question", model.ActivityNeedsYou, model.BecauseQuestion, goesOn},
		{"unknown", model.ActivityUnknown, "", ending},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := openCodeFixture(t)
			r := hostedOpenCode(t, f, "r-000000000001", "ses_a", tt.activity)
			r.Because = tt.because
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
			f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
			id := AgentID("local", r.Key)
			if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			r.Pane, r.TTY, r.Terminal, r.RunID = node.Pane{}, "", "", ""
			f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(2*time.Second))
			f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second))
			_, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(3*time.Second))
			if tt.want == "" {
				if err != nil {
					t.Errorf("resume: %v, want it to go", err)
				}
				return
			}
			if !errors.Is(err, ErrCantResume) || err.Error() != tt.want {
				t.Errorf("resume: %v, want %q", err, tt.want)
			}
		})
	}
}

// What the log says of the turn of an agent you archived, its TUI gone.
const (
	logTurnGoesOn = "the turn of an agent you archived goes on in its harness's server"
	logTurnEnded  = "that went on in its harness's server has ended"
	logTurnUnsure = "can't tell whether the turn of an agent you archived goes on"
)

// archivedInYourTUI is a hosted OpenCode agent you archived by action, which
// ended its TUI, its session open in a TUI of yours too, doing a for b since
// t0. The returned look polls that session at a time, doing as given since
// since, and judges the runs.
func archivedInYourTUI(t *testing.T, action string, a model.Activity, b model.Because) (f *fixture, id string, look func(a model.Activity, b model.Because, since, at time.Time)) {
	t.Helper()
	f = openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", a)
	r.Because, r.ChangedAt = b, t0
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id = AgentID("local", r.Key)
	if _, err := f.Act(id, action, model.ActionRequest{Process: model.ProcessEnd}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	return f, id, func(a model.Activity, b model.Because, since, at time.Time) {
		t.Helper()
		applyYours(f, a, b, since, at)
		if j := f.JudgeHosting(node.Hosting{Server: server1}, at); len(j.Resumes) != 0 {
			t.Errorf("judged %+v, want nothing resumed", j)
		}
	}
}

// applyYours polls ses_a at at, shown by a TUI of yours, doing a for b since
// since.
func applyYours(f *fixture, a model.Activity, b model.Because, since, at time.Time) {
	r := openCodeRun("ses_a", a, b)
	r.ChangedAt = since
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, at)
}

func (f *fixture) intentOf(id string) model.Intent {
	f.t.Helper()
	d, err := f.Agent(id)
	if err != nil {
		f.t.Fatal(err)
	}
	return d.Agent.Intent
}

// An OpenCode agent you archived, its session idle in a TUI of yours: its run
// has ended at the first judging, with nothing said of a turn. It stays
// archived while the session sits there, until a prompt of yours; resumed,
// it is done once you quit that TUI, which is you ending its session.
func TestAnArchivedSessionIdleInYourTUI(t *testing.T) {
	for action, archived := range map[string]model.Intent{model.ActionDone: model.IntentDone, model.ActionDrop: model.IntentDropped} {
		t.Run(action, func(t *testing.T) {
			f, id, look := archivedInYourTUI(t, action, model.ActivityNeedsYou, model.BecauseTurnDone)
			for _, after := range []time.Duration{2 * time.Second, exitWait, 3 * exitWait} {
				look(model.ActivityNeedsYou, model.BecauseTurnDone, t0, t0.Add(after))
				if live := f.liveHosted(); len(live) != 0 || f.Stopping("r-000000000001") {
					t.Fatalf("%s on: live %+v, want its run ended", after, live)
				}
				if got := f.intentOf(id); got != archived {
					t.Fatalf("%s on: %s, want it %s", after, got, archived)
				}
			}
			if logs := f.logs.String(); strings.Contains(logs, "the turn of an agent") || strings.Contains(logs, "exited") {
				t.Errorf("the log:\n%s", logs)
			}
			at := t0.Add(4 * exitWait)
			if action == model.ActionDrop {
				look(model.ActivityRunning, "", at, at)
				if got := f.intentOf(id); got != model.IntentActive {
					t.Errorf("prompted in your TUI: %s, want it active", got)
				}
				return
			}
			if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err != nil {
				t.Fatalf("resume: %v", err)
			}
			if got := f.intentOf(id); got != model.IntentActive {
				t.Errorf("resumed: %s", got)
			}
			f.Apply(node.Snapshot{Exits: map[string]model.Exit{"opencode:ses_a": model.ExitOnPurpose}, Health: openCodeObserved}, at.Add(time.Second))
			if got := f.intentOf(id); got != model.IntentDone {
				t.Errorf("you quit your TUI: %s, want it done", got)
			}
		})
	}
}

// An OpenCode agent you archived whose turn goes on, running or waiting on
// you, in a TUI of yours: resume is refused in those words, and the log says
// so once, until the turn ends, which doesn't bring the agent back.
func TestAnArchivedTurnGoesOnInYourTUI(t *testing.T) {
	for _, tt := range []struct {
		name     string
		activity model.Activity
		because  model.Because
	}{
		{"running", model.ActivityRunning, ""},
		{"waiting for your approval", model.ActivityNeedsYou, model.BecauseApproval},
		{"asking you a question", model.ActivityNeedsYou, model.BecauseQuestion},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, id, look := archivedInYourTUI(t, model.ActionDone, tt.activity, tt.because)
			start := t0.Add(2 * time.Second)
			for _, after := range []time.Duration{0, exitWait, 2 * exitWait} {
				look(tt.activity, tt.because, t0, start.Add(after))
				f.judgeThrough("local", node.Hosting{Server: server1}, start.Add(after), start.Add(after+exitWait))
				_, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), start.Add(after))
				if !errors.Is(err, ErrCantResume) || err.Error() != fmt.Sprintf(whyTurnGoesOn, "OpenCode") {
					t.Errorf("%s on, resume: %v", after, err)
				}
			}
			end := start.Add(3 * exitWait)
			look(model.ActivityNeedsYou, model.BecauseTurnDone, end, end)
			look(model.ActivityNeedsYou, model.BecauseTurnDone, end, end.Add(time.Minute))
			if got := f.intentOf(id); got != model.IntentDone || len(f.liveHosted()) != 0 {
				t.Errorf("its turn ended: %s, live %+v; want it done, its run ended", got, f.liveHosted())
			}
			if logs := f.logs.String(); strings.Count(logs, logTurnGoesOn) != 1 || strings.Count(logs, logTurnEnded) != 1 || strings.Contains(logs, "exited") {
				t.Errorf("the log, want it saying once that its turn goes on, and once that it ended:\n%s", logs)
			}
			if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), end.Add(time.Minute)); err != nil {
				t.Errorf("resume once its turn ended: %v", err)
			}
		})
	}
}

// The turn of an agent you archived ends, and another starts before the runs
// are judged: its run goes on as it was, archived, until the new one ends.
func TestAnArchivedTurnStartsAgainBeforeJudging(t *testing.T) {
	f, id, look := archivedInYourTUI(t, model.ActionDone, model.ActivityRunning, "")
	look(model.ActivityRunning, "", t0, t0.Add(2*time.Second))
	applyYours(f, model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(3*time.Second), t0.Add(3*time.Second))
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(3*time.Second)); err == nil || err.Error() != fmt.Sprintf(whyEnding, "OpenCode") {
		t.Errorf("resume before judging: %v", err)
	}
	look(model.ActivityRunning, "", t0.Add(4*time.Second), t0.Add(4*time.Second))
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(5*time.Second)); err == nil || err.Error() != fmt.Sprintf(whyTurnGoesOn, "OpenCode") {
		t.Errorf("resume as it runs again: %v", err)
	}
	if got := f.intentOf(id); got != model.IntentDone || len(f.liveHosted()) != 1 {
		t.Errorf("running again: %s, live %+v; want it done, its run as it was", got, f.liveHosted())
	}
	look(model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(6*time.Second), t0.Add(6*time.Second))
	if got := f.intentOf(id); got != model.IntentDone || len(f.liveHosted()) != 0 {
		t.Errorf("ended again: %s, live %+v; want it done, its run ended", got, f.liveHosted())
	}
	if events := f.rec.eventsOf(id, store.EventIntent); len(events) != 1 {
		t.Errorf("intents %+v, want your done alone", events)
	}
}

// attn can't tell whether the turn of an agent you archived goes on (OpenCode's
// server isn't running, or attn just started): resume waits, for exitWait of
// not knowing at most, the time this Mac slept left out, however long the turn
// was known to go on before.
func TestAnArchivedTurnAttnCantSee(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted %v", restarted), func(t *testing.T) {
			f, id, look := archivedInYourTUI(t, model.ActionDone, model.ActivityRunning, "")
			look(model.ActivityRunning, "", t0, t0.Add(2*time.Second))
			look(model.ActivityRunning, "", t0, t0.Add(2*exitWait))
			if restarted {
				f.restart()
			}
			unknown := func(from, at time.Time) {
				t.Helper()
				look(model.ActivityUnknown, "", time.Time{}, from)
				f.judgeThrough("local", node.Hosting{Server: server1}, from, at)
			}
			refused := func(from, at time.Time) {
				t.Helper()
				unknown(from, at)
				if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err == nil || err.Error() != fmt.Sprintf(whyEnding, "OpenCode") {
					t.Errorf("resume: %v", err)
				}
			}
			start := t0.Add(3 * exitWait)
			refused(start, start.Add(exitWait-time.Second))
			// Seen running, it is waited for afresh.
			look(model.ActivityRunning, "", t0, start.Add(exitWait))
			start = start.Add(exitWait + time.Second)
			refused(start, start)
			start = start.Add(time.Hour) // asleep
			refused(start, start.Add(exitWait-time.Second))
			unknown(start.Add(exitWait-time.Second), start.Add(exitWait))
			if got := f.intentOf(id); got != model.IntentDone || len(f.liveHosted()) != 0 {
				t.Errorf("exitWait on: %s, live %+v; want it done, its run ended", got, f.liveHosted())
			}
			if logs := f.logs.String(); strings.Count(logs, logTurnUnsure) != 1 || strings.Contains(logs, logTurnEnded) || strings.Contains(logs, "exited") {
				t.Errorf("the log, want it saying once that attn can't tell:\n%s", logs)
			}
			if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), start.Add(exitWait+time.Second)); err != nil {
				t.Errorf("resume: %v", err)
			}
		})
	}
}

// A turn attn lost sight of isn't said to go on, however long ago attn ended
// its TUI; seen again, it is.
func TestTheLogOfATurnAttnCantSee(t *testing.T) {
	f, _, look := archivedInYourTUI(t, model.ActionDone, model.ActivityRunning, "")
	start := t0.Add(2 * time.Second)
	look(model.ActivityRunning, "", t0, start)
	look(model.ActivityUnknown, "", time.Time{}, start.Add(exitWait/2))
	look(model.ActivityUnknown, "", time.Time{}, start.Add(exitWait))
	if logs := f.logs.String(); strings.Contains(logs, logTurnGoesOn) || strings.Contains(logs, "exited") {
		t.Errorf("the log while attn can't see it:\n%s", logs)
	}
	look(model.ActivityRunning, "", t0, start.Add(exitWait+time.Second))
	if logs := f.logs.String(); strings.Count(logs, logTurnGoesOn) != 1 {
		t.Errorf("the log once attn sees it run:\n%s", logs)
	}
}

// An idle OpenCode agent archived while attn's tmux runs but doesn't answer,
// so its TUI isn't stopped, and attn restarted: that TUI, in no pane attn can
// place, isn't taken for yours. It is stopped once attn's tmux answers, and
// has ended once that tmux has stopped.
func TestArchivedWhileAttnsTmuxDoesntAnswer(t *testing.T) {
	for _, answers := range []bool{true, false} {
		t.Run(fmt.Sprintf("answers %v", answers), func(t *testing.T) {
			f, id, look := archivedInYourTUI(t, model.ActionDone, model.ActivityNeedsYou, model.BecauseTurnDone)
			f.running = map[string]bool{server1: true}
			f.restart()
			for _, h := range []node.Hosting{{}, {}, {Server: server2}} {
				at := t0.Add(3 * exitWait)
				applyYours(f, model.ActivityNeedsYou, model.BecauseTurnDone, t0, at)
				if j := f.JudgeHosting(h, at); len(j.Stop) != 0 || len(j.Resumes) != 0 || len(f.liveHosted()) != 1 || !f.Stopping("r-000000000001") {
					t.Fatalf("not answering, listing %+v: %+v, live %+v; want its run still to stop", h, j, f.liveHosted())
				}
				if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err == nil || err.Error() != fmt.Sprintf(whyEnding, "OpenCode") {
					t.Errorf("resume meanwhile: %v", err)
				}
			}
			at := t0.Add(4 * exitWait)
			if answers {
				if j := f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, at); !slices.Equal(j.Stop, []string{"r-000000000001"}) {
					t.Errorf("attn's tmux answers: %+v, want its TUI stopped", j)
				}
				look(model.ActivityNeedsYou, model.BecauseTurnDone, t0, at.Add(time.Second))
			} else {
				f.running = nil
				f.JudgeHosting(node.Hosting{}, at)
			}
			if live := f.liveHosted(); len(live) != 0 || f.intentOf(id) != model.IntentDone {
				t.Errorf("then live %+v, %s; want its run ended, it done", live, f.intentOf(id))
			}
		})
	}
}

// Whether attn's tmux that didn't answer has stopped, a round trip on a host,
// is asked for an archived session that sits idle, not at each judging while
// its turn goes on, which is waited for either way.
func TestAttnsTmuxAskedAfterOnlyOnceIdle(t *testing.T) {
	f, _, _ := archivedInYourTUI(t, model.ActionDone, model.ActivityRunning, "")
	asked := 0
	gone := func(string) (bool, error) { asked++; return false, nil }
	judge := func(a model.Activity, b model.Because, at time.Time) {
		t.Helper()
		applyYours(f, a, b, t0, at)
		f.State.JudgeHosting("local", node.Hosting{}, gone, at)
		if len(f.liveHosted()) != 1 {
			t.Fatalf("%s: its run was judged ended", a)
		}
	}
	judge(model.ActivityRunning, "", t0.Add(2*time.Second))
	judge(model.ActivityNeedsYou, model.BecauseApproval, t0.Add(3*time.Second))
	if asked != 0 {
		t.Errorf("asked %d times while its turn goes on, want none", asked)
	}
	judge(model.ActivityNeedsYou, model.BecauseTurnDone, t0.Add(4*time.Second))
	if asked != 1 {
		t.Errorf("asked %d times once idle, want once", asked)
	}
}

// The turn attn stopped waiting for, no TUI showing it, ends after you resumed
// its agent: its end carries the closing report of the TUI attn ended, which
// isn't you ending its session. Shown in a TUI of yours since, it ends as you
// quit that one, which is.
func TestATurnAttnStoppedWaitingForEnds(t *testing.T) {
	for _, shown := range []bool{false, true} {
		t.Run(fmt.Sprintf("shown since %v", shown), func(t *testing.T) { turnGivenUpOnEnds(t, shown) })
	}
}

func turnGivenUpOnEnds(t *testing.T, shown bool) {
	t.Helper()
	f, id, _ := archivedInYourTUI(t, model.ActionDone, model.ActivityRunning, "")
	bg := openCodeRun("ses_a", model.ActivityUnknown, "")
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal = model.KindBackground, node.Pane{}, "", ""
	lost := t0.Add(2 * time.Second)
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, lost)
	f.judgeThrough("local", node.Hosting{Server: server1}, lost, lost.Add(exitWait))
	at := t0.Add(2 * exitWait)
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), at); err != nil {
		t.Fatalf("resume: %v", err)
	}
	want := model.IntentActive
	if shown {
		applyYours(f, model.ActivityNeedsYou, model.BecauseTurnDone, at, at.Add(time.Second))
		want = model.IntentDone
	}
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, at.Add(2*time.Second))
	if got := f.intentOf(id); got != want {
		t.Errorf("its session ended: %s, want it %s", got, want)
	}
}

// A hosted OpenCode TUI attn ended at its prompt that hasn't exited after
// exitWait: no turn goes on, so the log says it hasn't exited, then that it
// has, never that its turn went on in OpenCode's server.
func TestAnOpenCodeTUISlowToExit(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityNeedsYou)
	r.Because = model.BecauseTurnDone
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	id := AgentID("local", r.Key)
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{}, nextKey(), t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	stopped := t0.Add(2 * time.Second)
	f.judgeThrough("local", node.Hosting{Server: server1}, stopped, stopped.Add(exitWait))
	const late = "the OpenCode attn ended as you archived its agent hasn't exited"
	if logs := f.logs.String(); strings.Count(logs, late) != 1 || !strings.Contains(logs, `"pid":900`) {
		t.Errorf("the log, want it saying once that its TUI hasn't exited, with the TUI's pid:\n%s", logs)
	}
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{r.Key: model.ExitOnPurpose}, Health: openCodeObserved}, stopped.Add(2*exitWait))
	f.JudgeHosting(node.Hosting{Server: server1}, stopped.Add(2*exitWait))
	if logs := f.logs.String(); !strings.Contains(logs, "the OpenCode attn ended that hadn't exited has") || strings.Contains(logs, "in its harness's server") {
		t.Errorf("the log once it exited:\n%s", logs)
	}
}

// attn's tmux lost mid-turn, and the resume that judging started failed:
// the turn ending after isn't you ending its session, whatever its TUI
// said as it closed. The agent stays active, its card saying why it wasn't
// resumed, and its run ended closed.
func TestAResumeFailedAfterAttnsTmuxWasLostMidTurn(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	bg := openCodeRun("ses_a", model.ActivityRunning, "")
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal = model.KindBackground, node.Pane{}, "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(time.Second))
	j := f.JudgeHosting(node.Hosting{}, t0.Add(2*time.Second))
	if len(j.Resumes) != 1 {
		t.Fatalf("judged %+v; want ses_a resumed", j)
	}
	// Seen once more, in no TUI: how its last one went still stands.
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(3*time.Second))
	f.ResumeFailed(j.Resumes[0].Op.ID, Reason{Cause: "tmux_error", Text: "attn's tmux failed"}, t0.Add(3*time.Second))
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, t0.Add(4*time.Second))
	id := AgentID("local", r.Key)
	d, err := f.Agent(id)
	if err != nil {
		t.Fatal(err)
	}
	if d.Agent.Intent != model.IntentActive || d.Agent.Detail != "couldn't resume: attn's tmux failed" {
		t.Errorf("its turn ended: %s %q; want active, saying why it wasn't resumed", d.Agent.Intent, d.Agent.Detail)
	}
	ended := f.rec.eventsOf(id, store.EventRunEnded)
	if len(ended) == 0 || summary(ended[len(ended)-1], model.HarnessOpenCode) != "its process ended: its terminal closed, or it was stopped" {
		t.Errorf("run ended: %+v", ended)
	}
	for _, e := range f.rec.eventsOf(id, store.EventIntent) {
		if strings.Contains(summary(e, model.HarnessOpenCode), "you ended its session") {
			t.Errorf("intent: %s", summary(e, model.HarnessOpenCode))
		}
	}
	if len(f.tuiEnds) != 0 {
		t.Errorf("still kept: %v", f.tuiEnds)
	}
}

// Done with end on a working hosted OpenCode agent whose turn attn couldn't
// stop, and u while that turn goes on: u is refused, and the turn's end
// isn't you ending its session, though its TUI said it was closing as attn
// ended it. Once it has ended, u resumes it, and it stays active.
func TestTheTurnOfAnAgentYouArchivedEnds(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	r.StartedAt = t0.Add(-time.Hour)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0.Add(2*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0.Add(2*time.Second))
	id := AgentID("local", r.Key)
	const why = "its turn goes on in OpenCode's server: attn couldn't stop it (attn's test)"
	if _, err := f.Act(id, model.ActionDone, model.ActionRequest{Process: model.ProcessEnd, TurnGoesOn: why}, nextKey(), t0.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	bg := r
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal, bg.RunID = model.KindBackground, node.Pane{}, "", "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(4*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(4*time.Second))
	if _, err := f.Act(id, model.ActionResume, model.ActionRequest{}, nextKey(), t0.Add(7*time.Second)); err == nil {
		t.Error("u while its turn goes on: not refused")
	}
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, t0.Add(8*time.Second))
	f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(8*time.Second))
	ended := f.rec.eventsOf(id, store.EventRunEnded)
	if len(ended) == 0 || summary(ended[len(ended)-1], model.HarnessOpenCode) != "its process ended: its terminal closed, or it was stopped" {
		t.Errorf("run ended: %+v", ended)
	}
	for _, e := range f.rec.eventsOf(id, store.EventIntent) {
		if strings.Contains(summary(e, model.HarnessOpenCode), "you ended its session") {
			t.Errorf("intent: %s", summary(e, model.HarnessOpenCode))
		}
	}
	if _, live := f.hosted["r-000000000001"]; live {
		t.Error("the run attn ended is still live")
	}
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(9*time.Second))
	if err != nil || !ok {
		t.Fatalf("resume once its turn ended: %v, %v", ok, err)
	}
	again := r
	again.Activity, again.Because, again.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, ""
	again.Pane.RunID, again.RunID = res.Op.Run, res.Op.Run
	f.Apply(node.Snapshot{Runs: []node.Run{again}, Health: openCodeObserved}, t0.Add(10*time.Second))
	if a := f.agent(r.Key); a.Intent != model.IntentActive {
		t.Errorf("resumed: %s, want active", a.Intent)
	}
}

// A hosted OpenCode TUI you quit mid-turn: its turn goes on in OpenCode's
// server and, once it ends, the agent is done as you ended its session. u
// then resumes it saying nothing of that turn: nothing restarted, and the
// turn had ended.
func TestResumingAfterYouQuitMidTurn(t *testing.T) {
	f := openCodeFixture(t)
	r := hostedOpenCode(t, f, "r-000000000001", "ses_a", model.ActivityRunning)
	f.Apply(node.Snapshot{Runs: []node.Run{r}, Health: openCodeObserved}, t0)
	f.JudgeHosting(node.Hosting{Server: server1, Runs: []string{"r-000000000001"}}, t0)
	bg := r
	bg.Kind, bg.Pane, bg.TTY, bg.Terminal, bg.RunID = model.KindBackground, node.Pane{}, "", "", ""
	f.Apply(node.Snapshot{Runs: []node.Run{bg}, Health: openCodeObserved}, t0.Add(time.Second))
	if j := f.JudgeHosting(node.Hosting{Server: server1}, t0.Add(2*time.Second)); len(j.Resumes) != 0 {
		t.Fatalf("judged %+v; want nothing resumed", j)
	}
	f.Apply(node.Snapshot{Exits: map[string]model.Exit{bg.Key: model.ExitOnPurpose}, Health: openCodeObserved}, t0.Add(3*time.Second))
	id := AgentID("local", r.Key)
	d, err := f.Agent(id)
	if err != nil || d.Agent.Intent != model.IntentDone {
		t.Fatalf("its turn ended: %+v, %v; want done", d.Agent.Intent, err)
	}
	if intents := f.rec.eventsOf(id, store.EventIntent); len(intents) == 0 || !strings.HasSuffix(summary(intents[len(intents)-1], model.HarnessOpenCode), "you ended its session") {
		t.Errorf("intents %+v", intents)
	}
	res, ok, err := f.BeginResume(id, nextKey(), t0.Add(time.Minute))
	if err != nil || !ok || res.Op.Detail != "" {
		t.Fatalf("resume: %+v, %v, %v; want no note", res.Op, ok, err)
	}
	again := r
	again.Activity, again.Because, again.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, ""
	again.Pane.RunID, again.RunID = res.Op.Run, res.Op.Run
	f.Apply(node.Snapshot{Runs: []node.Run{again}, Health: openCodeObserved}, t0.Add(time.Minute+time.Second))
	if a := f.agent(r.Key); a.Intent != model.IntentActive || strings.Contains(a.Detail, noteRestarted) {
		t.Errorf("resumed: %s %q; want active, saying nothing of a restart", a.Intent, a.Detail)
	}
}
