package state

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// archived returns the Archived view for search, failing the test on error.
func (f *fixture) archived(search string) model.Archived {
	f.t.Helper()
	v, err := f.Archived(search, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// archivedRow is how the Archived view shows an agent: id, state, how and
// when it left, and whether its process lives.
type archivedRow struct {
	id   string
	st   model.State
	how  model.LeftHow
	at   time.Time
	live bool
}

func archivedRows(v model.Archived) []archivedRow {
	out := make([]archivedRow, 0, len(v.Agents))
	for _, a := range v.Agents {
		r := archivedRow{id: a.ID, st: a.State, live: a.Activity != model.ActivityEnded}
		if a.Left != nil {
			r.how, r.at = a.Left.How, a.Left.At
		}
		out = append(out, r)
	}
	return out
}

// The Archived view lists every agent off the board, most recent to leave
// first, each with how and when it left; a held agent that ended stays on the
// board. A restarted daemon shows the same.
func TestArchived(t *testing.T) {
	f := newFixture(t)
	idle := func(key string) node.Run { return run(key, model.ActivityNeedsYou, model.BecauseTurnDone) }
	hooked := snapshot(idle("done"), idle("exit"), idle("drop"), idle("gone"), idle("held"))
	hooked.Health = withClaude(hooked.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	f.Apply(hooked, t0)
	f.act("done", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.act("drop", model.ActionDrop, model.ActionRequest{}, t0.Add(2*time.Minute))
	f.act("held", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Minute))
	gone := snapshot(idle("done"), idle("exit"))
	gone.Health = withClaude(gone.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	f.Apply(gone, t0.Add(4*time.Minute))
	ended := snapshot(idle("done"))
	ended.Health = withClaude(ended.Health, func(c *node.HarnessHealth) { c.Hooks.Installed = true })
	ended.Exits = map[string]model.Exit{"exit": model.ExitOnPurpose}
	f.Apply(ended, t0.Add(5*time.Minute))

	want := []archivedRow{
		{AgentID("local", "exit"), model.StateDone, model.LeftEndedSession, t0.Add(5 * time.Minute), false},
		{AgentID("local", "gone"), model.StateEnded, model.LeftProcessEnded, t0.Add(4 * time.Minute), false},
		{AgentID("local", "drop"), model.StateDropped, model.LeftDropped, t0.Add(2 * time.Minute), false},
		{AgentID("local", "done"), model.StateDone, model.LeftMarkedDone, t0.Add(time.Minute), true},
	}
	check := func(when string) {
		t.Helper()
		v := f.archived("")
		if got := archivedRows(v); !slices.Equal(got, want) {
			t.Errorf("%s: archived\n %+v\nwant\n %+v", when, got, want)
		}
		if v.View != "archived" || v.Total != 4 || v.Matching != 4 || v.Search != "" {
			t.Errorf("%s: %+v", when, v)
		}
		// Resume applies only to the one whose process lives; the others come
		// back by resuming their conversation.
		for _, a := range v.Agents {
			if live := a.Activity != model.ActivityEnded; slices.Contains(a.Actions, model.ActionResume) != live {
				t.Errorf("%s: %s (live %v) has actions %v", when, a.ID, live, a.Actions)
			}
		}
	}
	check("as it happened")
	f.restart()
	f.Apply(ended, t0.Add(6*time.Minute))
	check("after a restart")

	// Its detail, read from the store, agrees.
	d, err := f.Agent(AgentID("local", "gone"))
	if err != nil || d.Agent.Left == nil || *d.Agent.Left != (model.Left{How: model.LeftProcessEnded, At: t0.Add(4 * time.Minute)}) ||
		!d.Agent.Since.Equal(t0.Add(4*time.Minute)) {
		t.Errorf("the ended agent's view: %+v, %v", d.Agent, err)
	}
	if a := f.agent("held"); a.Left != nil {
		t.Errorf("an agent on the board left: %+v", a.Left)
	}
}

// Bringing an agent back takes it off the Archived view, whether resumed
// live or its conversation resumed in a new process.
func TestArchivedComesBack(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("live", model.ActivityNeedsYou, model.BecauseTurnDone), run("gone", model.ActivityRunning, "")), t0)
	f.act("live", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.Apply(snapshot(run("live", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
	if v := f.archived(""); v.Total != 2 {
		t.Fatalf("archived: %+v", archivedRows(v))
	}
	f.act("live", model.ActionResume, model.ActionRequest{}, t0.Add(3*time.Minute))
	resumed := run("pid:9:9", model.ActivityRunning, "")
	resumed.Conversation.SessionID = "session-gone"
	f.Apply(snapshot(run("live", model.ActivityNeedsYou, model.BecauseTurnDone), resumed), t0.Add(4*time.Minute))
	if v := f.archived(""); v.Total != 0 || len(v.Agents) != 0 {
		t.Errorf("still archived: %+v", archivedRows(v))
	}
	if got := f.column(model.ColumnRunning); !slices.Equal(got, ids("gone")) {
		t.Errorf("running %v", got)
	}
}

// A search typed key by key reads the store's archived agents once: only a
// write changes them, and the first view after one reads them again.
func TestArchivedReadsTheStoreAfterAWrite(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0)
	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.Apply(snapshot(run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(2*time.Minute))
	reads := f.rec.archivedReadCount()
	for _, search := range []string{"t", "ti", "title", "title a"} {
		if v := f.archived(search); v.Total != 1 || v.Matching != 1 {
			t.Errorf("%q: %+v", search, archivedRows(v))
		}
	}
	if n := f.rec.archivedReadCount() - reads; n != 1 {
		t.Errorf("a search of four keys read the store %d times, want once", n)
	}
	f.act("b", model.ActionDrop, model.ActionRequest{}, t0.Add(3*time.Minute))
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	want := []archivedRow{
		{AgentID("local", "b"), model.StateDropped, model.LeftDropped, t0.Add(3 * time.Minute), false},
		{AgentID("local", "a"), model.StateDone, model.LeftMarkedDone, t0.Add(time.Minute), false},
	}
	if got := archivedRows(f.archived("")); !slices.Equal(got, want) {
		t.Errorf("after the writes:\n %+v\nwant\n %+v", got, want)
	}
	if n := f.rec.archivedReadCount() - reads; n != 2 {
		t.Errorf("the store was read %d times, want twice", n)
	}
}

// A search matches agents whose title, Claude's title, full folder, goal or
// done-when holds each word, in any case; the counts give matches out of all
// archived. Goal and done-when come with each agent, from the store once its
// process has ended.
func TestArchivedSearch(t *testing.T) {
	f := newFixture(t)
	runs := []node.Run{
		withTitle(run("alpha", model.ActivityNeedsYou, model.BecauseTurnDone), "Fix the token refresh race"),
		withTitle(run("beta", model.ActivityNeedsYou, model.BecauseTurnDone), "nightly import"),
		withTitle(run("gamma", model.ActivityNeedsYou, model.BecauseTurnDone), "bump protos"),
	}
	f.Apply(snapshot(runs...), t0)
	title, goal, doneWhen := "your words for it", "stop the 401s\nan hour in", "a week without a retry"
	f.act("gamma", model.ActionEdit, model.ActionRequest{Title: &title}, t0)
	f.act("alpha", model.ActionEdit, model.ActionRequest{Goal: &goal}, t0)
	f.act("beta", model.ActionEdit, model.ActionRequest{DoneWhen: &doneWhen}, t0)
	for i, key := range []string{"alpha", "beta", "gamma"} {
		f.act(key, model.ActionDone, model.ActionRequest{}, t0.Add(time.Duration(i+1)*time.Minute))
	}
	tests := []struct {
		search string
		want   []string
	}{
		{"", []string{"gamma", "beta", "alpha"}},
		{"TOKEN", []string{"alpha"}},
		{"token race", []string{"alpha"}},
		{"race nightly", nil},
		{"projects/beta", []string{"beta"}}, // the folder in full
		{"your words", []string{"gamma"}},   // your title
		{"protos", []string{"gamma"}},       // and Claude's, which yours replaces
		{"  import \t ", []string{"beta"}},  // only its words
		{"users", []string{"gamma", "beta", "alpha"}},
		{"401S", []string{"alpha"}},       // your goal
		{"retry", []string{"beta"}},       // your done-when
		{"token 401s", []string{"alpha"}}, // a word of the title, one of the goal
		{"401s retry", nil},
	}
	check := func(when string) {
		t.Helper()
		for _, tt := range tests {
			v := f.archived(tt.search)
			got := make([]string, 0, len(v.Agents))
			for _, a := range v.Agents {
				got = append(got, a.ID)
			}
			if want := ids(tt.want...); !slices.Equal(got, want) || v.Matching != len(want) || v.Total != 3 {
				t.Errorf("%s, %q: %v (%d of %d), want %v", when, tt.search, got, v.Matching, v.Total, want)
			}
		}
		cards := map[string][2]string{}
		for _, a := range f.archived("").Agents {
			cards[a.ID] = [2]string{a.Goal, a.DoneWhen}
		}
		want := map[string][2]string{
			AgentID("local", "alpha"): {"stop the 401s an hour in", ""},
			AgentID("local", "beta"):  {"", doneWhen},
			AgentID("local", "gamma"): {"", ""},
		}
		if !maps.Equal(cards, want) {
			t.Errorf("%s: goals and done-whens %q, want %q", when, cards, want)
		}
	}
	check("live")
	f.Apply(snapshot(), t0.Add(4*time.Minute))
	f.restart()
	if v := f.archived(""); slices.ContainsFunc(v.Agents, func(a model.Agent) bool { return a.Activity != model.ActivityEnded }) {
		t.Fatalf("a process lives: %+v", archivedRows(v))
	}
	check("ended, from the store")
	if v := f.archived("token\x1b[31m"); v.Search != "token[31m" {
		t.Errorf("the search echoed %q", v.Search)
	}
}

// The board's search matches as Archived's does except for goal and
// done-when, which a card doesn't show. Each column holds its matching agents
// in attention order with a count beside its total; the board's counts stay
// whole, and an agent off the board never matches.
func TestBoardSearch(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(
		withTitle(run("alpha", model.ActivityNeedsYou, model.BecauseApproval), "Fix the token refresh race"),
		withTitle(run("beta", model.ActivityNeedsYou, model.BecauseTurnDone), "token docs"),
		withTitle(run("gamma", model.ActivityRunning, ""), "bump protos"),
		withTitle(run("delta", model.ActivityNeedsYou, model.BecauseTurnDone), "token, archived"),
	), t0)
	title, goal, doneWhen := "your words for it", "stop the 401s", "a week without a retry"
	f.act("gamma", model.ActionEdit, model.ActionRequest{Title: &title, Goal: &goal, DoneWhen: &doneWhen}, t0)
	f.act("delta", model.ActionDone, model.ActionRequest{}, t0)
	tests := []struct {
		search   string
		needsYou []string
		running  []string
	}{
		{"", []string{"alpha", "beta"}, []string{"gamma"}},
		{"TOKEN", []string{"alpha", "beta"}, nil},
		{"token race", []string{"alpha"}, nil},
		{"race docs", nil, nil},
		{"projects/beta", []string{"beta"}, nil}, // the folder in full
		{"your words", nil, []string{"gamma"}},   // your title
		{"protos", nil, []string{"gamma"}},       // and Claude's, which yours replaces
		{"  docs \t ", []string{"beta"}, nil},    // only its words
		{"archived", nil, nil},                   // off the board
		{"401s", nil, nil},                       // not the goal
		{"retry", nil, nil},                      // nor the done-when
		{"users", []string{"alpha", "beta"}, []string{"gamma"}},
	}
	for _, tt := range tests {
		b := f.Board(tt.search)
		for i, want := range [][]string{ids(tt.needsYou...), ids(tt.running...)} {
			c := b.Columns[i]
			got := make([]string, 0, len(c.Rows))
			for _, a := range c.Rows {
				got = append(got, a.ID)
			}
			if !slices.Equal(got, want) || c.Matching != len(want) || c.Count != []int{2, 1}[i] {
				t.Errorf("%q, %s: %v (%d of %d), want %v", tt.search, c.ID, got, c.Matching, c.Count, want)
			}
		}
		if b.Counts != (model.Counts{NeedsYou: 2, Running: 1, Total: 3}) {
			t.Errorf("%q: counts %+v", tt.search, b.Counts)
		}
	}
	if b := f.Board("token\x1b[31m  "); b.Search != "token[31m" {
		t.Errorf("the search echoed %q", b.Search)
	}
}

// A search is read as its first 200 runes, cleaned, without the … a cut title
// ends in, so its cut last word still matches as a prefix.
func TestCleanSearch(t *testing.T) {
	tests := []struct{ name, search, want string }{
		{"short", "  token race ", "token race"},
		{"cleaned", "token\x1b[31m\nrace", "token[31m race"},
		{"exactly the limit", strings.Repeat("x", maxSearchRunes), strings.Repeat("x", maxSearchRunes)},
		{"past it, cut without …", strings.Repeat("x", 3000), strings.Repeat("x", maxSearchRunes)},
		{"cut in a word", strings.Repeat("token ", 40), strings.Repeat("token ", 33) + "to"},
		{"cut after a space", strings.Repeat("abcd ", 40) + "zz", strings.TrimSpace(strings.Repeat("abcd ", 40))},
		{"runes, not bytes", strings.Repeat("é", 250), strings.Repeat("é", maxSearchRunes)},
	}
	for _, tt := range tests {
		if got := CleanSearch(tt.search); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}

	f := newFixture(t)
	f.Apply(snapshot(withTitle(run("alpha", model.ActivityNeedsYou, model.BecauseApproval), "Fix the token refresh race")), t0)
	f.act("alpha", model.ActionDone, model.ActionRequest{}, t0)
	f.Apply(snapshot(withTitle(run("beta", model.ActivityNeedsYou, model.BecauseTurnDone), "token docs")), t0)
	long := strings.Repeat("token ", 40)
	if b := f.Board(long); b.Columns[0].Matching != 1 || strings.HasSuffix(b.Search, "…") {
		t.Errorf("the board for a long search: %d match, search %q", b.Columns[0].Matching, b.Search)
	}
	if v := f.archived(long); v.Matching != 1 || strings.HasSuffix(v.Search, "…") {
		t.Errorf("Archived for a long search: %d match, search %q", v.Matching, v.Search)
	}
}

// The view holds the most recent matches up to its limit and counts them
// all, so hundreds of archived agents stay one quick read.
func TestArchivedHoldsTheMostRecent(t *testing.T) {
	f := newFixture(t)
	const n = maxArchivedRows + 50
	err := f.rec.Write(t.Context(), func(tx store.Tx) error {
		errs := make([]error, 0, 3*n)
		for i := range n {
			rec := store.Agent{
				ID: fmt.Sprintf("a-%012x", i), Host: "local", Harness: "claude", CreatedAt: t0, Kind: model.KindInteractive, Cwd: fmt.Sprintf("/Users/test/p%d", i),
				Title: fmt.Sprintf("agent %d", i), TitleSource: model.TitleFromAITitle, SessionID: fmt.Sprintf("s-%d", i),
				Intent: store.Intent{Kind: model.IntentDone, At: t0.Add(time.Duration(i) * time.Minute), By: store.SourceYou},
			}
			errs = append(errs, tx.PutAgent(rec), tx.PutRun(store.Run{Key: fmt.Sprintf("pid:%d:1", i+1), AgentID: rec.ID, PID: i + 1, StartedAt: t0}),
				tx.EndRun(fmt.Sprintf("pid:%d:1", i+1), t0.Add(time.Duration(i)*time.Minute)))
		}
		return errors.Join(errs...)
	})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	v := f.archived("")
	took := time.Since(began)
	if len(v.Agents) != maxArchivedRows || v.Matching != n || v.Total != n || v.Agents[0].ID != fmt.Sprintf("a-%012x", n-1) {
		t.Errorf("%d agents of %d matching, %d in all, first %s", len(v.Agents), v.Matching, v.Total, v.Agents[0].ID)
	}
	if took > time.Second {
		t.Errorf("reading %d archived took %s", n, took)
	}
	// Matches folders p17 and p170 to p179.
	if v := f.archived("test/p17"); v.Matching != 11 || len(v.Agents) != 11 || v.Agents[0].Title != "agent 179" {
		t.Errorf("matching %d, first %q", v.Matching, v.Agents[0].Title)
	}
}

// What was said finds an agent by any of its conversations, over them all, with
// the best line of those its card doesn't match, one row each and in Archived's
// order.
func TestArchivedFindsWhatWasSaid(t *testing.T) {
	f := newFixture(t)
	runs := func(names ...string) []node.Run {
		out := make([]node.Run, len(names))
		for i, n := range names {
			out[i] = run(n, model.ActivityNeedsYou, model.BecauseTurnDone)
		}
		return out
	}
	f.Apply(snapshot(runs("a", "b", "c", "d")...), t0)
	cleared := run("a", model.ActivityNeedsYou, model.BecauseTurnDone)
	cleared.Conversation.SessionID = "session-a-2"
	f.Apply(snapshot(append(runs("b", "c", "d"), cleared)...), t0.Add(time.Minute))
	for i, n := range []string{"a", "b", "c"} {
		f.act(n, model.ActionDone, model.ActionRequest{}, t0.Add(time.Duration(i+2)*time.Minute))
	}
	said := func(session string, score float64) (string, Said) {
		return session, Said{Score: score, Line: func() model.SaidLine { return model.SaidLine{Session: session, Line: "said in " + session} }}
	}
	hits := map[store.ConversationKey]Said{}
	for session, score := range map[string]float64{"session-a": -3, "session-a-2": -1, "session-b": -2, "session-d": -9, "nobody's": -9} {
		s, h := said(session, score)
		hits[store.ConversationKey{Session: s}] = h
	}
	// The same session on another machine is another agent's.
	_, elsewhere := said("session-c", -9)
	hits[store.ConversationKey{Host: "devbox", Session: "session-c"}] = elsewhere
	v, err := f.Archived("title b", hits)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(v.Agents))
	for _, a := range v.Agents {
		got = append(got, a.ID)
	}
	if want := ids("b", "a"); !slices.Equal(got, want) || v.Matching != 2 || v.Total != 3 {
		t.Errorf("found %v, %d of %d; want %v", got, v.Matching, v.Total, want)
	}
	if want := (map[string]model.SaidLine{AgentID("local", "a"): {Session: "session-a", Line: "said in session-a"}}); !reflect.DeepEqual(v.Said, want) {
		t.Errorf("said %+v, want %+v", v.Said, want)
	}
	if v := f.archived(""); v.Said != nil || v.Matching != 3 {
		t.Errorf("without a search: %+v", v)
	}
	// Of equals the last said, each time; and a line is made with the state
	// free, as a long message's takes a while.
	equal := map[store.ConversationKey]Said{}
	for i, session := range []string{"session-a", "session-a-2"} {
		equal[store.ConversationKey{Session: session}] = Said{Score: -1, At: t0.Add(time.Duration(i) * time.Minute), Line: func() model.SaidLine {
			f.archived("")
			return model.SaidLine{Session: session}
		}}
	}
	for range 20 {
		v, err := f.Archived("nothing titled so", equal)
		if err != nil || v.Said[AgentID("local", "a")].Session != "session-a-2" {
			t.Fatalf("of two equals: %+v, %v", v.Said, err)
		}
	}
}

func TestArchivedCacheSurvivesLiveActivityWrite(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(run("a", model.ActivityNeedsYou, model.BecauseTurnDone), run("b", model.ActivityRunning, "")), t0)
	f.act("a", model.ActionDone, model.ActionRequest{}, t0.Add(time.Minute))
	f.Apply(snapshot(run("b", model.ActivityRunning, "")), t0.Add(2*time.Minute))
	reads := f.rec.archivedReadCount()
	if v := f.archived(""); v.Total != 1 {
		t.Fatalf("archived total = %d, want 1", v.Total)
	}
	if n := f.rec.archivedReadCount() - reads; n != 1 {
		t.Fatalf("initial archived read count = %d, want 1", n)
	}
	// Live on-board agent b changing activity must not invalidate s.archivedRead.
	f.Apply(snapshot(run("b", model.ActivityNeedsYou, model.BecauseTurnDone)), t0.Add(3*time.Minute))
	f.Apply(snapshot(run("b", model.ActivityRunning, "")), t0.Add(4*time.Minute))
	if v := f.archived(""); v.Total != 1 {
		t.Fatalf("archived total after live writes = %d, want 1", v.Total)
	}
	if n := f.rec.archivedReadCount() - reads; n != 1 {
		t.Fatalf("live agent writes invalidated archived cache: %d reads, want 1", n)
	}
}
