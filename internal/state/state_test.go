package state

import (
	"reflect"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

func TestAgentID(t *testing.T) {
	id := AgentID("local", "pid:4276:1790801836123456")
	if !regexp.MustCompile(`^a-[0-9a-f]{12}$`).MatchString(id) {
		t.Errorf("id %q isn't a- plus 12 hex", id)
	}
	if again := AgentID("local", "pid:4276:1790801836123456"); again != id {
		t.Errorf("ids differ for the same run: %s, %s", id, again)
	}
	if other := AgentID("local", "pid:4276:1790801999000000"); other == id {
		t.Error("a reused pid with a new start time kept the id")
	}
	if other := AgentID("devbox", "pid:4276:1790801836123456"); other == id {
		t.Error("the same key on another node got the same id")
	}
}

func TestAttentionOrder(t *testing.T) {
	agent := func(id string, s model.State, b model.Because, sinceMin int) model.Agent {
		return model.Agent{ID: id, State: s, Because: b, Since: t0.Add(time.Duration(sinceMin) * time.Minute)}
	}
	agents := []model.Agent{
		agent("running-new", model.StateRunning, "", 5),
		agent("ended", model.StateEnded, "", -100),
		agent("paused", model.StatePaused, "", -200),
		agent("dropped", model.StateDropped, "", -300),
		agent("done", model.StateDone, "", -300),
		agent("waiting", model.StateWaiting, "", 9),
		agent("turn-old", model.StateNeedsYou, model.BecauseTurnDone, -50),
		agent("question", model.StateNeedsYou, model.BecauseQuestion, 3),
		agent("unknown", model.StateUnknown, "", -1),
		agent("error", model.StateNeedsYou, model.BecauseError, 1),
		agent("exited", model.StateNeedsYou, model.BecauseExited, 0),
		agent("approval-b", model.StateNeedsYou, model.BecauseApproval, 2),
		agent("approval-a", model.StateNeedsYou, model.BecauseApproval, 2), // ties approval-b: by id
		agent("dialog-old", model.StateNeedsYou, model.BecauseDialog, -10),
		agent("running-old", model.StateRunning, "", -5),
		agent("turn-new", model.StateNeedsYou, model.BecauseTurnDone, 0),
	}
	sortByAttention(agents)
	got := make([]string, 0, len(agents))
	for _, a := range agents {
		got = append(got, a.ID)
	}
	want := []string{
		"question", "approval-a", "approval-b", "dialog-old", // blocking, newest first
		"unknown",
		"error", "exited",
		"turn-new", "turn-old",
		"running-old", "running-new", // every other tier oldest first
		"waiting",
		"paused",
		"done", "dropped", "ended", // off the board
	}
	if !slices.Equal(got, want) {
		t.Errorf("order:\n got %v\nwant %v", got, want)
	}
}

func TestBoardGroupingAndCounts(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(
		run("a", model.ActivityRunning, ""),
		run("b", model.ActivityNeedsYou, model.BecauseApproval),
		run("c", model.ActivityUnknown, ""),
		run("d", model.ActivityNeedsYou, model.BecauseTurnDone),
		run("e", model.ActivityEnded, ""),
		run("f", model.ActivityRunning, ""),
		run("g", model.ActivityNeedsYou, model.BecauseTurnDone),
		run("h", model.ActivityRunning, ""),
		run("i", model.ActivityRunning, ""),
	), t0)
	f.act("f", model.ActionWait, model.ActionRequest{On: model.WaitingOnCI}, t0)
	f.act("g", model.ActionPark, model.ActionRequest{}, t0)
	f.act("i", model.ActionDone, model.ActionRequest{}, t0)

	b := f.Board("")
	if b.View != "board" || b.Seq != f.Seq() || !b.ObservedAt.Equal(t0) {
		t.Errorf("board header: view %q, seq %d, observed %s", b.View, b.Seq, b.ObservedAt)
	}
	if want := (model.Counts{NeedsYou: 2, Running: 2, Unknown: 1, Waiting: 1, Paused: 1, Total: 7}); b.Counts != want {
		t.Errorf("counts = %+v, want %+v", b.Counts, want)
	}
	wantColumns := []model.Column{
		{ID: model.ColumnNeedsYou, Label: "Needs you", Glyph: "◆", Token: model.TokenNeedsBlocking, Count: 3},
		{ID: model.ColumnRunning, Label: "Running", Glyph: "●", Token: model.TokenRunning, Count: 2},
		{ID: model.ColumnWaiting, Label: "Waiting", Glyph: "◌", Token: model.TokenWaiting, Count: 1},
		{ID: model.ColumnPaused, Label: "Parked", Glyph: "‖", Token: model.TokenPaused, Count: 1},
	}
	if len(b.Columns) != len(wantColumns) {
		t.Fatalf("%d columns", len(b.Columns))
	}
	for i, c := range b.Columns {
		c.Rows = nil
		if c.ID != wantColumns[i].ID || c.Label != wantColumns[i].Label || c.Glyph != wantColumns[i].Glyph ||
			c.Token != wantColumns[i].Token || c.Count != wantColumns[i].Count {
			t.Errorf("column %d = %+v, want %+v", i, c, wantColumns[i])
		}
	}

	// The columns read in order give the attention order, minus what's off the
	// board.
	var onBoard []string
	for _, c := range b.Columns {
		for _, a := range c.Rows {
			onBoard = append(onBoard, a.ID)
		}
	}
	var attention []string
	for _, a := range f.Agents().Agents {
		if a.State.OnBoard() {
			attention = append(attention, a.ID)
		}
	}
	if !slices.Equal(onBoard, attention) {
		t.Errorf("board order %v, attention order %v", onBoard, attention)
	}
	if n := len(f.Agents().Agents); n != 9 {
		t.Errorf("/v1/agents has %d agents, want 9: the done and the ended one too", n)
	}
}

func TestEmptyBoardHasEmptyRows(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(), t0)
	for _, c := range f.Board("").Columns {
		if c.Rows == nil || len(c.Rows) != 0 {
			t.Errorf("column %s rows = %#v, want an empty list", c.ID, c.Rows)
		}
	}
	if f.Agents().Agents == nil {
		t.Error("agents is nil, want an empty list")
	}
}

func TestSince(t *testing.T) {
	hint := t0.Add(-2 * time.Hour)
	tests := []struct {
		name       string
		first      node.Run // applied at t0, absent when Key is empty
		second     node.Run // applied at t0+1m
		wantSecond time.Time
	}{
		{
			name:       "first sighting with a hint",
			second:     withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), hint),
			wantSecond: hint,
		},
		{
			name:       "first sighting without a hint",
			second:     run("a", model.ActivityNeedsYou, model.BecauseTurnDone),
			wantSecond: t0.Add(time.Minute),
		},
		{
			name:       "first sighting with a hint in the future",
			second:     withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(time.Hour)),
			wantSecond: t0.Add(time.Minute),
		},
		{
			name:       "unchanged keeps since",
			first:      run("a", model.ActivityRunning, ""),
			second:     run("a", model.ActivityRunning, ""),
			wantSecond: t0,
		},
		{
			name:       "a new detail or title alone keeps since",
			first:      run("a", model.ActivityRunning, ""),
			second:     withTitle(withDetail(run("a", model.ActivityRunning, ""), "other"), "renamed"),
			wantSecond: t0,
		},
		{
			name:       "a change takes a later hint",
			first:      run("a", model.ActivityRunning, ""),
			second:     withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(30*time.Second)),
			wantSecond: t0.Add(30 * time.Second),
		},
		{
			name:       "a change ignores a hint older than what was shown",
			first:      run("a", model.ActivityRunning, ""),
			second:     withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), t0.Add(-time.Minute)),
			wantSecond: t0.Add(time.Minute),
		},
		{
			name:       "a change of reason alone counts",
			first:      run("a", model.ActivityNeedsYou, model.BecauseApproval),
			second:     run("a", model.ActivityNeedsYou, model.BecauseQuestion),
			wantSecond: t0.Add(time.Minute),
		},
		{
			name:       "a change without a hint is now",
			first:      run("a", model.ActivityRunning, ""),
			second:     run("a", model.ActivityNeedsYou, model.BecauseTurnDone),
			wantSecond: t0.Add(time.Minute),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			if tt.first.Key != "" {
				f.Apply(snapshot(tt.first), t0)
			}
			f.Apply(snapshot(tt.second), t0.Add(time.Minute))
			if got := f.agent("a").Since; !got.Equal(tt.wantSecond) {
				t.Errorf("since = %s, want %s", got, tt.wantSecond)
			}
		})
	}
}

// A stale node shows every run as unknown without anything observed to change.
// Once it recovers, since is judged against what was shown before the gap, so
// an agent that did nothing keeps its since, and one that changed takes a later
// hint or the recovery time.
func TestSinceAcrossStaleness(t *testing.T) {
	hint := t0.Add(-2 * time.Hour)
	turnDone := withHint(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), hint)
	tests := []struct {
		name      string
		recovered node.Run
		want      time.Time
	}{
		{"unchanged keeps the since from before", turnDone, hint},
		{"a change takes a later hint", withHint(run("a", model.ActivityRunning, ""), t0.Add(30*time.Second)), t0.Add(30 * time.Second)},
		{"a change without a hint is the recovery", run("a", model.ActivityRunning, ""), t0.Add(2 * time.Minute)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(snapshot(turnDone), t0)
			f.Apply(staleSnapshot(turnDone), t0.Add(time.Minute))
			if a := f.agent("a"); a.Activity != model.ActivityUnknown || !a.Since.Equal(t0.Add(time.Minute)) {
				t.Fatalf("while stale: %s since %s, want unknown since the interlude began", a.Activity, a.Since)
			}
			f.Apply(snapshot(tt.recovered), t0.Add(2*time.Minute))
			if got := f.agent("a").Since; !got.Equal(tt.want) {
				t.Errorf("since = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestAgentFields(t *testing.T) {
	f := newFixture(t)
	r := inITerm2(run("a", model.ActivityNeedsYou, model.BecauseApproval))
	r.PID, r.Detail, r.Conversation.Model = 4276, "permission prompt", "claude-opus-5-5"
	r.TerminalID = "0D5F2A6E-1111-4222-8333-944455556666"
	f.Apply(snapshot(r), t0)
	got := f.agent("a")
	want := model.Agent{
		ID: AgentID("local", "a"), Title: "title a", TitleSource: model.TitleFromAITitle,
		Folder: "a", Cwd: "/Users/test/projects/a", Host: "local", Harness: "claude",
		Kind: model.KindInteractive, PID: 4276, TTY: "/dev/ttys003", Terminal: model.TerminalITerm2,
		TerminalID: "0D5F2A6E-1111-4222-8333-944455556666", SessionID: "session-a",
		State: model.StateNeedsYou, Intent: model.IntentActive,
		Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "permission prompt",
		Display: model.DisplayFor(model.StateNeedsYou, model.BecauseApproval), Since: t0, CreatedAt: t0,
		Unread: true, Model: "claude-opus-5-5",
		Actions: []string{"park", "wait", "done", "drop", "seen", "edit"},
	}
	if !agentsEqual(got, want) {
		t.Errorf("agent:\n got %+v\nwant %+v", got, want)
	}
}

// An agent carries the tab its run is in, as the run's hooks name it, and
// clients learn of any change (the board's seq moves): a run naming another
// tab, then none. Once its run has ended it is in no tab.
func TestAgentTerminalID(t *testing.T) {
	f := newFixture(t)
	r := inITerm2(run("a", model.ActivityNeedsYou, model.BecauseTurnDone))
	f.Apply(snapshot(r), t0)
	for i, id := range []string{"0D5F2A6E-1111-4222-8333-944455556666", "7F1A9C2E-0B44-4D0B-9E55-0C1D2E3F4A5B", ""} {
		seq := f.Seq()
		r.TerminalID = id
		f.Apply(snapshot(r), t0.Add(time.Duration(i+1)*time.Minute))
		if a := f.agent("a"); a.TerminalID != id || f.Seq() == seq {
			t.Errorf("the run's hooks say %q: %q, seq %d (was %d)", id, a.TerminalID, f.Seq(), seq)
		}
	}
	r.TerminalID = "0D5F2A6E-1111-4222-8333-944455556666"
	f.Apply(snapshot(r), t0.Add(5*time.Minute))
	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(6*time.Minute))
	f.Apply(snapshot(), t0.Add(7*time.Minute))
	if ended := f.agent("a"); ended.Activity != model.ActivityEnded || ended.TerminalID != "" {
		t.Errorf("once its run ended: %s, %q", ended.Activity, ended.TerminalID)
	}
}

// agentsEqual compares agents, with their times compared as instants.
func agentsEqual(a, b model.Agent) bool {
	times := a.Since.Equal(b.Since) && a.Until.Equal(b.Until) && a.CreatedAt.Equal(b.CreatedAt)
	a.Since, a.Until, b.Since, b.Until = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	a.CreatedAt, b.CreatedAt = time.Time{}, time.Time{}
	return times && reflect.DeepEqual(a, b)
}

func TestTitleAndFolder(t *testing.T) {
	tests := []struct {
		title, name, cwd string
		want             string
		source           model.TitleSource
		folder           string
	}{
		{"AI title", "name", "/Users/test/p", "AI title", model.TitleFromAITitle, "p"},
		{"", "derived-name", "/Users/test/p", "derived-name", model.TitleFromName, "p"},
		{"", "", "/Users/test/p", "p", model.TitleFromFolder, "p"},
		{"", "", "/Users/test", "~", model.TitleFromFolder, "~"},
		{"", "", "/Users/test/", "~", model.TitleFromFolder, "~"},
		{"", "", "", "?", model.TitleFromFolder, "?"},
	}
	for _, tt := range tests {
		f := newFixture(t)
		r := run("a", model.ActivityRunning, "")
		r.Conversation.Title, r.Name, r.Cwd = tt.title, tt.name, tt.cwd
		f.Apply(snapshot(r), t0)
		a := f.agent("a")
		if a.Title != tt.want || a.TitleSource != tt.source || a.Folder != tt.folder {
			t.Errorf("title %q, name %q, cwd %q: got (%q, %s, %q), want (%q, %s, %q)",
				tt.title, tt.name, tt.cwd, a.Title, a.TitleSource, a.Folder, tt.want, tt.source, tt.folder)
		}
	}
}

// /clear starts a new conversation in the same process: same agent, new session
// id and title, same since, and the conversation is recorded.
func TestClearKeepsTheAgent(t *testing.T) {
	f := newFixture(t)
	r := run("pid:1:1", model.ActivityNeedsYou, model.BecauseTurnDone)
	f.Apply(snapshot(r), t0)
	before := f.agent("pid:1:1")

	r = withTitle(withSession(r, "session-new"), "fresh start")
	if !f.Apply(snapshot(r), t0.Add(time.Minute)) {
		t.Fatal("a new conversation isn't a change")
	}
	after := f.agent("pid:1:1")
	if after.ID != before.ID || after.SessionID != "session-new" || after.Title != "fresh start" || !after.Since.Equal(before.Since) {
		t.Errorf("after /clear: %+v (before %+v)", after, before)
	}
	if n := len(f.rec.eventsOf(after.ID, store.EventConversationStarted)); n != 1 {
		t.Errorf("%d conversation events, want 1", n)
	}
	if id, err := f.rec.AgentForSession(t.Context(), "session-new"); err != nil || id != after.ID {
		t.Errorf("the new conversation belongs to %q, %v", id, err)
	}
}

func TestPIDReuseIsANewAgent(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withSession(run("pid:7:1000", model.ActivityRunning, ""), "s-1")), t0)
	f.Apply(snapshot(withSession(run("pid:7:2000", model.ActivityRunning, ""), "s-2")), t0.Add(time.Minute))
	agents := f.Agents().Agents
	if len(agents) != 1 || agents[0].ID != AgentID("local", "pid:7:2000") || !agents[0].Since.Equal(t0.Add(time.Minute)) {
		t.Errorf("agents = %+v", agents)
	}
}

func TestBackgroundJobKeepsItsIDAcrossPIDs(t *testing.T) {
	f := newFixture(t)
	r := run("bg:a1b2c3d4", model.ActivityRunning, "")
	r.Kind, r.PID = model.KindBackground, 100
	f.Apply(snapshot(r), t0)
	id := f.agent("bg:a1b2c3d4").ID
	r.PID = 200
	f.Apply(snapshot(r), t0.Add(time.Minute))
	a := f.agent("bg:a1b2c3d4")
	if a.ID != id || a.PID != 200 || !a.Since.Equal(t0) {
		t.Errorf("after a respawn: %+v", a)
	}
}

func TestSeq(t *testing.T) {
	f := newFixture(t)
	start := uint64(t0.Add(-time.Hour).UnixMilli())
	if f.Seq() != start {
		t.Fatalf("seq starts at %d, want the start time in ms %d", f.Seq(), start)
	}
	a, b := run("a", model.ActivityRunning, ""), run("b", model.ActivityRunning, "")
	if !f.Apply(snapshot(a, b), t0) || f.Seq() != start+1 {
		t.Fatalf("first apply: seq %d", f.Seq())
	}
	if f.Apply(snapshot(b, a), t0.Add(time.Second)) || f.Seq() != start+1 {
		t.Errorf("a no-op apply changed seq to %d", f.Seq())
	}
	if !f.Apply(snapshot(a), t0.Add(2*time.Second)) || f.Seq() != start+2 {
		t.Errorf("a vanished run: seq %d", f.Seq())
	}
	if len(f.Agents().Agents) != 1 {
		t.Errorf("the ended agent is still listed")
	}
}

func TestTrustSummaries(t *testing.T) {
	failingSince := t0.Add(-time.Minute)
	stale := nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: t0.Add(-time.Hour), Stale: true})
	tests := []struct {
		name   string
		health node.Health
		runs   []node.Run
		level  model.TrustLevel
		want   string
	}{
		{"no agents", healthy, nil, model.TrustOK, "no agents running"},
		{"one agent", healthy, []node.Run{run("a", model.ActivityRunning, "")}, model.TrustOK, "1 agent reporting"},
		{
			"every agent", healthy,
			[]node.Run{run("a", model.ActivityRunning, ""), run("b", model.ActivityNeedsYou, model.BecauseTurnDone), run("c", model.ActivityEnded, "")},
			model.TrustOK, "all 2 agents reporting",
		},
		{
			"failing with no success yet",
			nodeHealth(15*time.Second, node.HarnessHealth{ConsecutiveFailures: 3, FailingSince: failingSince, LastError: "claude not found on PATH"}),
			nil, model.TrustDegraded, "claude agents failing since " + clock(failingSince) + ": claude not found on PATH",
		},
		{
			"failing past the threshold",
			nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: t0.Add(-46 * time.Second), ConsecutiveFailures: 3, FailingSince: failingSince, LastError: "boom", Stale: true}),
			[]node.Run{run("a", model.ActivityUnknown, "")},
			model.TrustDegraded, "claude agents failing since " + clock(failingSince) + ": boom",
		},
		{
			"failing within the threshold",
			nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: t0.Add(-20 * time.Second), ConsecutiveFailures: 1, FailingSince: failingSince, LastError: "boom"}),
			[]node.Run{run("a", model.ActivityRunning, "")},
			model.TrustOK, "1 agent reporting",
		},
		{"no result for too long", stale, nil, model.TrustDegraded, "no poll result since " + clock(t0.Add(-time.Hour))},
		{
			// The node judges staleness: a 12s-old success it still stands by
			// is trusted, whatever the interval says.
			"an old success the node stands by",
			nodeHealth(2*time.Second, node.HarnessHealth{LastSuccess: t0.Add(-12 * time.Second)}),
			[]node.Run{run("a", model.ActivityRunning, "")},
			model.TrustOK, "1 agent reporting",
		},
		{"no attempt yet", nodeHealth(15*time.Second, node.HarnessHealth{}), nil, model.TrustDegraded, "no poll result since " + clock(t0.Add(-time.Hour))},
		{
			"some agents unknown", healthy,
			[]node.Run{
				run("a", model.ActivityRunning, ""),
				// The longest unknown names the reason, though the newest comes
				// first.
				withHint(withDetail(run("b", model.ActivityUnknown, ""), `unknown: status "thinking"`), t0.Add(-time.Minute)),
				withDetail(run("c", model.ActivityUnknown, ""), "unknown: no status"),
			},
			model.TrustDegraded, `2 of 3 agents unknown: status "thinking"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			f.Apply(node.Snapshot{Runs: tt.runs, Health: tt.health}, t0)
			trust := f.Status(t0).Trust
			if trust.Level != tt.level || trust.Summary != tt.want {
				t.Errorf("trust = %s %q, want %s %q", trust.Level, trust.Summary, tt.level, tt.want)
			}
		})
	}
}

// Held agents count when their runs are live, and agents off the board don't
// count at all.
func TestTrustCountsTheBoardsLiveAgents(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityRunning, ""), run("b", model.ActivityNeedsYou, model.BecauseTurnDone), run("c", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionPark, model.ActionRequest{}, t0)
	f.act("c", model.ActionDone, model.ActionRequest{}, t0)
	f.Apply(snapshot(run("b", model.ActivityNeedsYou, model.BecauseTurnDone), run("c", model.ActivityRunning, "")), t0.Add(time.Minute))
	st := f.Status(t0.Add(time.Minute))
	if st.Trust.Summary != "1 agent reporting" || st.Agents != (model.AgentCounts{Total: 1, Reporting: 1}) {
		t.Errorf("trust %q, agents %+v; want b alone: a's run ended and c is done", st.Trust.Summary, st.Agents)
	}
}

func TestTrustSinceAndSeq(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(), t0)
	if trust := f.Status(t0).Trust; trust.Level != model.TrustOK || !trust.Since.Equal(t0) {
		t.Fatalf("trust = %+v", trust)
	}
	seq := f.Seq()
	failing := node.Snapshot{Health: nodeHealth(15*time.Second, node.HarnessHealth{LastSuccess: t0, ConsecutiveFailures: 1, FailingSince: t0.Add(time.Minute), LastError: "boom", Stale: true})}
	if !f.Apply(failing, t0.Add(time.Minute)) || f.Seq() != seq+1 {
		t.Fatalf("degrading trust isn't a change: seq %d", f.Seq())
	}
	if trust := f.Status(t0.Add(time.Minute)).Trust; trust.Level != model.TrustDegraded || !trust.Since.Equal(t0.Add(time.Minute)) {
		t.Errorf("trust = %+v", trust)
	}
	// The same verdict later is no change, and keeps its since.
	if f.Apply(failing, t0.Add(2*time.Minute)) {
		t.Error("an unchanged degraded verdict is a change")
	}
	if trust := f.Status(t0.Add(2 * time.Minute)).Trust; !trust.Since.Equal(t0.Add(time.Minute)) {
		t.Errorf("trust since moved to %s", trust.Since)
	}
}

func TestStatus(t *testing.T) {
	f := newFixture(t)
	h := withClaude(healthy, func(c *node.HarnessHealth) { c.LastDuration, c.Skipped, c.Ignored = 105*time.Millisecond, 2, 1 })
	f.Apply(node.Snapshot{Runs: []node.Run{run("a", model.ActivityRunning, ""), run("b", model.ActivityUnknown, "")}, Health: h}, t0)
	st := f.Status(t0.Add(1500 * time.Millisecond))
	if st.Agents != (model.AgentCounts{Total: 2, Reporting: 1, Unknown: 1}) {
		t.Errorf("agents = %+v", st.Agents)
	}
	p := st.Poll
	if p.IntervalMS != 15000 || !p.LastAttemptAt.Equal(t0) || !p.LastSuccessAt.Equal(t0) || p.AgeMS == nil || *p.AgeMS != 1500 ||
		p.DurationMS != 105 || p.SkippedEntries != 2 || p.IgnoredEntries != 1 || p.ConsecutiveFailures != 0 || p.LastError != "" {
		t.Errorf("poll = %+v", p)
	}
	if st.Daemon.PID != 42 || st.Claude != (model.ClaudeInfo{Path: "/opt/test/claude", ConfigDir: "/Users/test/.claude"}) {
		t.Errorf("daemon %+v, claude %+v", st.Daemon, st.Claude)
	}

	if age := newFixture(t).Status(t0).Poll.AgeMS; age != nil {
		t.Errorf("age %d without a success", *age)
	}
}
