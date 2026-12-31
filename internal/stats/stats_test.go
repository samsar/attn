package stats

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// now is the tests' clock: the third day after day0, at noon.
var now = at(3, 12, 0)

// fixture is a store of agents with events over the days before now: api
// (a worktree of the api repository), web, and desk, the chief's desk in
// /tmp/attn/chief; each with conversations and tokens.
type fixture struct {
	db *sqlite.DB
	s  *Service
}

func agentRow(id, cwd, title string) store.Agent {
	return store.Agent{
		ID: id, Host: model.HostLocal, Harness: "claude", CreatedAt: day0, Kind: model.KindInteractive, Cwd: cwd, Title: title,
		TitleSource: model.TitleFromAITitle, SessionID: "s-" + id, Intent: store.Intent{Kind: model.IntentActive, At: day0},
	}
}

func newFixture(t *testing.T, events ...store.Event) fixture {
	t.Helper()
	db := sqlitetest.Open(t)
	ctx := t.Context()
	err := db.Write(ctx, func(tx store.Tx) error {
		for _, a := range []store.Agent{
			agentRow("a-api", "/Users/test/projects/api/.claude/worktrees/fix", "fix the api"),
			agentRow("a-web", "/Users/test/projects/web", "the web"),
			agentRow("a-desk", "/tmp/attn/chief", "chief"),
		} {
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			if err := tx.PutConversation("s-"+a.ID, a.ID, day0); err != nil {
				return err
			}
		}
		if err := tx.PutCardField("a-web", store.CardField{Name: model.FieldTitle, Value: "your web", By: model.AuthorYou, At: day0, Version: 1}); err != nil {
			return err
		}
		if err := tx.PutHosted(store.Hosted{RunID: "r-desk", AgentID: "a-desk", Harness: "claude", Dir: "/tmp/attn/chief", State: store.HostedLive, CreatedAt: day0}); err != nil {
			return err
		}
		for _, e := range events {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{db: db, s: New(Options{Store: db, ChiefHome: "/tmp/attn/chief", HomeDir: "/Users/test", Now: func() time.Time { return now }, Loc: time.Local})}
}

// dayEvents: api waits on you an hour on each of three days, web runs two
// hours on the last; the desk runs too, which no answer counts.
func dayEvents() []store.Event {
	events := make([]store.Event, 0, 13)
	events = append(events,
		adopted("a-api", at(0, 9, 0), model.ActivityRunning, ""),
		adopted("a-web", at(2, 9, 0), model.ActivityRunning, ""),
		ev("a-web", at(2, 11, 0), store.SourcePoll, store.EventRunEnded, `{"run":"pid:2:2"}`),
		adopted("a-desk", at(0, 8, 0), model.ActivityRunning, ""),
	)
	for d := range 3 {
		events = append(events,
			activity("a-api", at(d, 10, 0), model.ActivityNeedsYou, model.BecauseTurnDone),
			ev("a-api", at(d, 11, 0), store.SourceYou, store.EventSeen, ""),
			activity("a-api", at(d, 11, 0), model.ActivityRunning, ""),
		)
	}
	slices.SortStableFunc(events, func(a, b store.Event) int { return a.At.Compare(b.At) })
	return events
}

func q(from, to string, by ...string) model.StatsQuery {
	return model.StatsQuery{From: from, To: to, By: by}
}

// stats_waits by project counts a worktree as its repository's and leaves out
// the desk; by day and agent, titles are yours where you wrote them.
func TestWaits(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	board := model.Board{Columns: []model.Column{{ID: model.ColumnNeedsYou, Rows: []model.Agent{
		{ID: "a-api", Title: "fix the api", Cwd: "/Users/test/projects/api/.claude/worktrees/fix", State: model.StateNeedsYou, Because: model.BecauseApproval, Since: now.Add(-time.Hour)},
		{ID: "a-web", Title: "your web", Cwd: "/Users/test/projects/web", State: model.StateNeedsYou, Because: model.BecauseQuestion, Since: now.Add(-2 * time.Hour)},
	}}}}
	got, err := f.s.Waits(ctx, q("2026-10-05", "2026-10-08"), board)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 || got.Rows[0].Project != "/Users/test/projects/api" || got.Rows[0].Waits != 3 || got.Rows[0].WaitS != 3*hour ||
		got.Rows[0].From1To4h != 3 || got.Rows[0].NeedsTurnDone != 3 || got.Rows[0].Longest == nil || got.Rows[0].Longest.Agent != "a-api" {
		t.Errorf("by project: %+v", got.Rows)
	}
	if !slices.Equal(got.By, []string{"project"}) || got.From != "2026-10-05" || got.To != "2026-10-08" || !slices.Equal(got.MissingDays, []string{}) {
		t.Errorf("the head: %+v", got.StatsHead)
	}
	if len(got.Open) != 2 || got.Open[0].Agent != "a-web" || got.Open[0].WaitedS != 2*hour || got.Open[1].Project != "/Users/test/projects/api" {
		t.Errorf("open: %+v", got.Open)
	}
	byDay, err := f.s.Waits(ctx, q("2026-10-05", "2026-10-08", "day", "agent"), board)
	if err != nil {
		t.Fatal(err)
	}
	days := make([]string, 0, len(byDay.Rows))
	for _, r := range byDay.Rows {
		days = append(days, r.Day+" "+r.Agent+" "+r.Title)
	}
	if want := []string{"2026-10-05 a-api fix the api", "2026-10-06 a-api fix the api", "2026-10-07 a-api fix the api"}; !slices.Equal(days, want) {
		t.Errorf("by day and agent: %q, want %q", days, want)
	}
	web, err := f.s.Waits(ctx, model.StatsQuery{Agent: "a-web"}, board)
	if err != nil {
		t.Fatal(err)
	}
	if len(web.Rows) != 0 || len(web.Open) != 1 || web.Open[0].Agent != "a-web" {
		t.Errorf("narrowed to web: %+v, open %+v", web.Rows, web.Open)
	}
}

// stats_time and stats_agents, narrowed to a project by its worktree's folder
// or ~, with the days before attn's first event missing.
func TestTimeAndAgents(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	got, err := f.s.Time(ctx, model.StatsQuery{From: "2026-10-03", To: "2026-10-05", Project: "~/projects/api/.claude/worktrees/fix"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 || got.Rows[0].RunningS != 14*hour || got.Rows[0].NeedsTurnDoneS != hour || got.Rows[0].Turns != 2 {
		t.Errorf("time on day0, api: %+v", got.Rows)
	}
	if !slices.Equal(got.MissingDays, []string{"2026-10-03", "2026-10-04"}) {
		t.Errorf("missing days %v; want the two before the first event", got.MissingDays)
	}
	if !slices.ContainsFunc(got.Notes, func(n string) bool { return strings.Contains(n, "while its daemon runs") }) {
		t.Errorf("notes %q", got.Notes)
	}
	agents, err := f.s.Agents(ctx, q("2026-10-05", "2026-10-07"))
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]string, 0, len(agents.Rows))
	for _, r := range agents.Rows {
		rows = append(rows, fmt.Sprintf("%s begun %d seen %d ended %d", r.Day, r.Begun, r.Seen, r.LeftEnded))
	}
	if want := []string{"2026-10-05 begun 1 seen 1 ended 0", "2026-10-06 begun 0 seen 1 ended 0", "2026-10-07 begun 1 seen 1 ended 1"}; !slices.Equal(rows, want) {
		t.Errorf("agents by day: %q, want %q", rows, want)
	}
}

// An OpenCode agent counts under its own harness, as attn.db names it.
func TestByHarness(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	oc := agentRow("a-oc", "/Users/test/projects/oc", "an opencode session")
	oc.Harness = model.HarnessOpenCode
	err := f.db.Write(ctx, func(tx store.Tx) error {
		if err := tx.PutAgent(oc); err != nil {
			return err
		}
		for _, e := range []store.Event{
			adopted("a-oc", at(3, 9, 0), model.ActivityRunning, ""),
			activity("a-oc", at(3, 10, 0), model.ActivityNeedsYou, model.BecauseApproval),
		} {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Time(ctx, q("2026-10-08", "2026-10-08", model.ByHarness))
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]string, 0, len(got.Rows))
	for _, r := range got.Rows {
		rows = append(rows, fmt.Sprintf("%s running %d approval %d", r.Harness, r.RunningS, r.NeedsApprovalS))
	}
	if !slices.Contains(rows, fmt.Sprintf("opencode running %d approval %d", hour, 2*hour)) || len(rows) != 2 {
		t.Errorf("time by harness %q; want claude's and opencode's, opencode running an hour and waiting on an approval two", rows)
	}
}

// A range or a key an answer doesn't take is refused, saying which; a "to"
// after today is today.
func TestQueries(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	for _, tt := range []struct {
		name string
		q    model.StatsQuery
		want string
	}{
		{"from after to", q("2026-10-08", "2026-10-07"), "is after"},
		{"past 400 days", q("2025-01-01", "2026-10-08"), "400 at most"},
		{"not a date", q("last week", ""), "not a date"},
		{"three keys", q("", "", "day", "project", "agent"), "up to 2"},
		{"model, of tokens alone", q("", "", "model"), `by is "model"`},
		{"a key twice", q("", "", "day", "day"), "twice"},
		{"project and agent", model.StatsQuery{Project: "/p", Agent: "a-1"}, "not both"},
	} {
		_, err := f.s.Time(ctx, tt.q)
		if bad, ok := errors.AsType[*BadQuery](err); !ok || !strings.Contains(bad.Words, tt.want) {
			t.Errorf("%s: %v; want a bad query saying %q", tt.name, err, tt.want)
		}
	}
	if _, err := f.s.Usage(ctx, q("", "", "day")); err == nil {
		t.Error("stats_usage took a key")
	}
	got, err := f.s.Time(ctx, q("", "2027-01-01"))
	if err != nil || got.To != "2026-10-08" || got.From != "2026-10-02" || len(got.MissingDays) != 7 {
		t.Errorf("to after today: %+v, %v; want the 7 days ending today, each missing", got.StatsHead, err)
	}
	if got.Zone == "" || got.By[0] != model.ByProject {
		t.Errorf("zone %q, by %v", got.Zone, got.By)
	}
}

// Past 500 rows, the top rows are kept and the rest counted.
func TestRowsCapped(t *testing.T) {
	var events []store.Event
	f := newFixture(t)
	err := f.db.Write(t.Context(), func(tx store.Tx) error {
		for i := range 520 {
			id := fmt.Sprintf("a-%03d", i)
			if err := tx.PutAgent(agentRow(id, "/Users/test/p", id)); err != nil {
				return err
			}
			events = append(events, adopted(id, at(0, 1, 0), model.ActivityRunning, ""),
				ev(id, at(0, 1, 0).Add(time.Duration(i+1)*time.Second), store.SourcePoll, store.EventRunEnded, `{}`))
		}
		slices.SortStableFunc(events, func(a, b store.Event) int { return a.At.Compare(b.At) })
		for _, e := range events {
			if _, err := tx.Append(e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Time(t.Context(), q("2026-10-05", "2026-10-05", "agent"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 500 || got.More != 20 || got.Rows[0].Agent != "a-519" || got.Rows[0].RunningS != 520 {
		t.Errorf("%d rows, %d more, first %+v; want 500, 20, the longest running first", len(got.Rows), got.More, got.Rows[0])
	}
}

// The roll-up writes each closed day attn holds whole exactly once, one write
// per day, never the day before the first event nor today. A day's numbers
// survive its events being pruned when the clock moves past 30 days.
func TestRollUp(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	before, err := f.s.Waits(ctx, q("2026-10-05", "2026-10-07", "day"), model.Board{})
	if err != nil {
		t.Fatal(err)
	}
	days, err := f.s.RollUp(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"2026-10-05", "2026-10-06", "2026-10-07"}; !slices.Equal(days, want) {
		t.Errorf("rolled up %v; want %v", days, want)
	}
	if again, err := f.s.RollUp(ctx); err != nil || len(again) != 0 {
		t.Errorf("rolled up again: %v, %v; want none", again, err)
	}
	later := now.Add(31 * 24 * time.Hour)
	if err := f.db.Prune(ctx, later, ""); err != nil {
		t.Fatal(err)
	}
	f.s.o.Now = func() time.Time { return later }
	after, err := f.s.Waits(ctx, q("2026-10-05", "2026-10-07", "day"), model.Board{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Rows, before.Rows) || len(after.MissingDays) != 0 || len(after.Rows) != 3 {
		t.Errorf("after the prune: %+v, missing %v; want %+v", after.Rows, after.MissingDays, before.Rows)
	}
	if events, err := f.db.EventsSince(ctx, time.Time{}); err != nil || len(events) != 0 {
		t.Errorf("events after the prune: %d, %v; want none", len(events), err)
	}
}

// A day attn doesn't hold whole is missing, before the roll-up, after it, and
// after the prune: before attn's first event, with no events (daemon off all
// day), and the oldest, partly pruned day.
func TestMissingDays(t *testing.T) {
	quiet := []store.Event{
		adopted("a-api", at(0, 9, 0), model.ActivityRunning, ""),
		activity("a-api", at(2, 10, 0), model.ActivityNeedsYou, model.BecauseTurnDone),
		ev("a-api", at(2, 11, 0), store.SourceYou, store.EventSeen, ""),
	}
	for _, tt := range []struct {
		name          string
		events        []store.Event
		now           time.Time
		from, to      string
		missing, rows []string
	}{
		{
			"before the first event", dayEvents(), now, "2026-09-20", "2026-10-07",
			daysBefore(day0, 15), []string{"2026-10-05", "2026-10-06", "2026-10-07"},
		},
		{
			"a day with no event", quiet, now, "2026-10-05", "2026-10-07",
			[]string{"2026-10-06"}, []string{"2026-10-05", "2026-10-07"},
		},
		{
			"the oldest day, partly pruned", dayEvents(), at(30, 12, 0), "2026-10-05", "2026-10-07",
			[]string{"2026-10-05"}, []string{"2026-10-06", "2026-10-07"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, tt.events...)
			f.s.o.Now = func() time.Time { return tt.now }
			ctx := t.Context()
			check := func(when string) {
				t.Helper()
				got, err := f.s.Time(ctx, q(tt.from, tt.to, "day"))
				if err != nil {
					t.Fatal(err)
				}
				days := make([]string, 0, len(got.Rows))
				for _, r := range got.Rows {
					days = append(days, r.Day)
				}
				if !slices.Equal(got.MissingDays, tt.missing) || !slices.Equal(days, tt.rows) {
					t.Errorf("%s: missing %v, rows of %v; want %v and %v", when, got.MissingDays, days, tt.missing, tt.rows)
				}
			}
			check("before the roll-up")
			if _, err := f.s.RollUp(ctx); err != nil {
				t.Fatal(err)
			}
			check("after it")
			later := tt.now.Add(31 * 24 * time.Hour)
			if err := f.db.Prune(ctx, later, ""); err != nil {
				t.Fatal(err)
			}
			f.s.o.Now = func() time.Time { return later }
			check("after the prune")
		})
	}
}

// A day rolled up beside numbers no answer reads, as an earlier attn kept, is
// read as any other: its agents' other numbers, and no row for an agent with
// none.
func TestADayRolledUpWithOtherNumbers(t *testing.T) {
	f := newFixture(t)
	const day = "2026-10-05"
	if err := f.db.RollUp(t.Context(), day, []store.AgentDay{
		{Day: day, AgentID: "a-api", Metric: MetricRunningS, Value: hour},
		{Day: day, AgentID: "a-api", Metric: "errands", Value: 3},
		{Day: day, AgentID: "a-web", Metric: "errand_cost_micro_usd", Value: 12500},
	}, now); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Time(t.Context(), q(day, day, "agent"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.MissingDays) != 0 || len(got.Rows) != 1 || got.Rows[0].Agent != "a-api" || got.Rows[0].RunningS != hour {
		t.Errorf("the day: %+v, missing %v; want a-api's hour alone", got.Rows, got.MissingDays)
	}
}

// daysBefore is the n local dates before d's, the oldest first.
func daysBefore(d time.Time, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = d.AddDate(0, 0, i-n).Format(time.DateOnly)
	}
	return out
}

// stats_tokens: tokens by project without the desk's, the subagents' share,
// Claude's own totals, and which conversations attn read, including those
// whose files are gone.
func TestTokens(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	ctx := t.Context()
	err := f.db.Write(ctx, func(tx store.Tx) error {
		for _, tk := range []store.Tokens{
			{SessionID: "s-a-api", Day: "2026-10-05", Model: "claude-opus-5-5", Responses: 10, Input: 1, CacheWrite: 2, CacheRead: 300, Output: 40},
			{SessionID: "s-a-api", Day: "2026-10-06", Model: "claude-haiku-4-5", Subagents: true, Responses: 5, Output: 7},
			{SessionID: "s-a-desk", Day: "2026-10-06", Model: "claude-opus-5-5", Responses: 99, Output: 999},
			{SessionID: "s-a-web", Day: "2026-10-01", Model: "claude-opus-5-5", Responses: 1},
		} {
			if err := tx.AddTokens(tk); err != nil {
				return err
			}
		}
		for _, c := range []store.ClaudeTotal{
			{SessionID: "s-a-api", Process: 1, CostUSD: 2.5, Input: 100, Output: 50, LinesAdded: 10, ReadAt: now},
			{SessionID: "s-a-api", Process: 2, CostUSD: 0.5, Input: 1, Output: 2, ReadAt: now},
			{SessionID: "s-a-desk", Process: 1, CostUSD: 9, ReadAt: now},
		} {
			if err := tx.PutClaudeTotal(c); err != nil {
				return err
			}
		}
		if err := tx.PutConversation("s-a-api-2", "a-api", day0); err != nil {
			return err
		}
		return tx.PutTranscriptRead(store.TranscriptRead{Path: "/t/s-a-api.jsonl", SessionID: "s-a-api"})
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Tokens(ctx, q("2026-10-05", "2026-10-08"))
	if err != nil {
		t.Fatal(err)
	}
	want := model.TokenRow{
		Project: "/Users/test/projects/api", Responses: 15, Input: 1, CacheWrite: 2, CacheRead: 300, Output: 47,
		SubResponses: 5, SubOutput: 7,
	}
	if len(got.Rows) != 1 || got.Rows[0] != want {
		t.Errorf("rows %+v, want %+v", got.Rows, want)
	}
	if len(got.Claude) != 1 || got.Claude[0].Conversations != 1 || got.Claude[0].CostUSD != 3 || got.Claude[0].Input != 101 || got.Claude[0].Project != "/Users/test/projects/api" {
		t.Errorf("Claude's totals %+v", got.Claude)
	}
	if got.Covers != (model.TokenCovers{Read: 2, NoTranscript: 1}) {
		t.Errorf("covers %+v; want api's first read, web's read (its tokens kept, its file gone), api's second not found", got.Covers)
	}
	if !slices.Equal(got.MissingDays, []string{"2026-10-07", "2026-10-08"}) {
		t.Errorf("missing days %v", got.MissingDays)
	}
	byModel, err := f.s.Tokens(ctx, q("2026-10-05", "2026-10-08", "agent", "model"))
	if err != nil {
		t.Fatal(err)
	}
	if len(byModel.Rows) != 2 || byModel.Rows[0].Model != "claude-opus-5-5" || byModel.Rows[0].Title != "fix the api" || len(byModel.Claude) != 1 || byModel.Claude[0].Agent != "a-api" {
		t.Errorf("by agent and model: %+v, Claude's %+v", byModel.Rows, byModel.Claude)
	}
	chief, err := f.s.Chief(ctx, q("2026-10-05", "2026-10-08"))
	if err != nil {
		t.Fatal(err)
	}
	if len(chief.Desk) != 1 || chief.Desk[0] != (model.DeskDay{Day: "2026-10-06", Responses: 99, Output: 999}) || chief.Proposals == nil {
		t.Errorf("the chief: desk %+v, proposals %+v", chief.Desk, chief.Proposals)
	}
}

// stats_chief: the chief's proposals made in the range, by kind and how each
// was answered. It counts nothing by agent or project.
func TestChief(t *testing.T) {
	f := newFixture(t, dayEvents()...)
	err := f.db.Write(t.Context(), func(tx store.Tx) error {
		// Proposals: two of a field's, one of them answered, and a status
		// one; one made before the range is left out.
		for i, p := range []struct {
			kind  model.ProposalKind
			state model.ProposalState
			at    time.Time
		}{
			{model.ProposalField, model.ProposalAccepted, at(1, 10, 0)},
			{model.ProposalField, model.ProposalOpen, at(2, 10, 0)},
			{model.ProposalStatus, model.ProposalDeclined, at(2, 11, 0)},
			{model.ProposalStatus, model.ProposalExpired, at(-5, 11, 0)},
		} {
			row := store.Proposal{ID: fmt.Sprintf("p-%012d", i), AgentID: "a-api", Kind: p.kind, Payload: "{}", Hash: "h", Why: "y", By: model.AuthorChief,
				Against: "x", State: p.state, MadeAt: p.at, ExpiresAt: p.at.Add(24 * time.Hour)}
			if p.state != model.ProposalOpen {
				row.EndedAt = p.at.Add(time.Hour)
			}
			if err := tx.PutProposal(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Chief(t.Context(), q("2026-10-05", "2026-10-08"))
	if err != nil {
		t.Fatal(err)
	}
	proposals := []model.ProposalRow{
		{Kind: model.ProposalField, Made: 2, Accepted: 1, Open: 1},
		{Kind: model.ProposalStatus, Made: 1, Declined: 1},
	}
	if fmt.Sprint(got.Proposals) != fmt.Sprint(proposals) {
		t.Errorf("proposals %+v\nwant %+v", got.Proposals, proposals)
	}
	for _, q := range []model.StatsQuery{q("2026-10-05", "2026-10-08", "agent"), {From: "2026-10-05", Project: "/Users/test/projects/api"}, {From: "2026-10-05", Agent: "a-api"}} {
		var bad *BadQuery
		if _, err := f.s.Chief(t.Context(), q); !errors.As(err, &bad) {
			t.Errorf("%+v: %v, want it refused", q, err)
		}
	}
}

// stats_usage: each window's peak and last value per day, the windows that
// reset in the range with their peaks (resets matched to the minute), and
// the raw samples for ranges of 2 days or less.
func TestUsage(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	reset := at(1, 15, 0)
	err := f.db.Write(ctx, func(tx store.Tx) error {
		for _, s := range []store.UsageSample{
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: at(1, 11, 0), UsedPercent: 30, ResetsAt: reset.Add(-950 * time.Millisecond)},
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: at(1, 14, 0), UsedPercent: 80, ResetsAt: reset.Add(-940 * time.Millisecond)},
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: at(1, 16, 0), UsedPercent: 5, ResetsAt: at(1, 20, 0)},
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "seven_day", Minutes: 10080, ReportedAt: at(1, 16, 0), UsedPercent: 41, ResetsAt: at(5, 0, 0)},
			{Host: "local", Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: "five_hour", Minutes: 300, ReportedAt: at(3, 9, 0), UsedPercent: 12, ResetsAt: at(3, 13, 0)},
		} {
			if err := tx.PutUsageSample(s); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Usage(ctx, q("2026-10-05", "2026-10-08"))
	if err != nil {
		t.Fatal(err)
	}
	claude := func(window string, minutes int) model.UsageKeys {
		return model.UsageKeys{Harness: "claude", ConfigDir: "/c", Limit: "claude", Window: window, Minutes: minutes}
	}
	want := []model.UsageDay{
		{Day: "2026-10-06", UsageKeys: claude("five_hour", 300), Peak: 80, Last: 5, Samples: 3},
		{Day: "2026-10-06", UsageKeys: claude("seven_day", 10080), Peak: 41, Last: 41, Samples: 1},
		{Day: "2026-10-08", UsageKeys: claude("five_hour", 300), Peak: 12, Last: 12, Samples: 1},
	}
	if !slices.Equal(got.Rows, want) {
		t.Errorf("rows %+v\nwant %+v", got.Rows, want)
	}
	if len(got.Resets) != 2 || !got.Resets[0].ResetsAt.Equal(reset) || got.Resets[0].Peak != 80 || got.Resets[0].Samples != 2 || !got.Resets[1].ResetsAt.Equal(at(1, 20, 0)) {
		t.Errorf("resets %+v", got.Resets)
	}
	if len(got.Samples) != 0 || !slices.Equal(got.MissingDays, []string{"2026-10-05", "2026-10-07"}) || got.By == nil {
		t.Errorf("samples %+v, missing %v", got.Samples, got.MissingDays)
	}
	if len(got.Notes) != 2 || !strings.Contains(got.Notes[1], "the Claude config directory") {
		t.Errorf("notes %q, want Claude's own", got.Notes)
	}
	two, err := f.s.Usage(ctx, q("2026-10-06", "2026-10-07"))
	if err != nil || len(two.Samples) != 4 {
		t.Errorf("2 days: %d samples, %v; want each of the 4", len(two.Samples), err)
	}
}

// Every window of every account is its own series: of two harnesses naming
// theirs alike, of two homes of one harness, on a host, in another limit and
// of one length in one limit. One whose length changes begins another, within
// a day and back again too; a sample that doesn't say how long it is carries
// on. A window that says no reset has none.
func TestUsageSeries(t *testing.T) {
	f := newFixture(t)
	ctx := t.Context()
	put := func(s store.UsageSample) {
		t.Helper()
		s.Host, s.Limit = cmp.Or(s.Host, model.HostLocal), cmp.Or(s.Limit, "main")
		if err := f.db.Write(ctx, func(tx store.Tx) error { return tx.PutUsageSample(s) }); err != nil {
			t.Fatal(err)
		}
	}
	for i, minutes := range []int{0, 300, 0, 10080, 0, 300} {
		put(store.UsageSample{Harness: "a", ConfigDir: "/a", Window: "primary", Minutes: minutes, ReportedAt: at(1, 9+i, 0), UsedPercent: float64(10 * (i + 1))})
	}
	reset := at(1, 12, 0)
	put(store.UsageSample{Harness: "a", ConfigDir: "/a", Window: "secondary", Minutes: 10080, ReportedAt: at(1, 9, 0), UsedPercent: 1, ResetsAt: reset})
	put(store.UsageSample{Harness: "a", ConfigDir: "/a", Window: "tertiary", Minutes: 10080, ReportedAt: at(1, 9, 0), UsedPercent: 2, ResetsAt: reset})
	put(store.UsageSample{Harness: "a", ConfigDir: "/a", Limit: "other", Window: "primary", ReportedAt: at(1, 9, 0), UsedPercent: 3})
	put(store.UsageSample{Harness: "a", ConfigDir: "/a2", Window: "primary", Minutes: 300, ReportedAt: at(1, 9, 0), UsedPercent: 4})
	put(store.UsageSample{Harness: "b", ConfigDir: "/a", Window: "primary", Minutes: 300, ReportedAt: at(1, 9, 0), UsedPercent: 5})
	put(store.UsageSample{Host: "box", Harness: "a", ConfigDir: "/a", Window: "primary", Minutes: 300, ReportedAt: at(1, 9, 0), UsedPercent: 104.5})

	got, err := f.s.Usage(ctx, q("2026-10-06", "2026-10-06"))
	if err != nil {
		t.Fatal(err)
	}
	words := func(k model.UsageKeys) string {
		return fmt.Sprintf("%s|%s|%s|%s|%s|%d", k.Host, k.Harness, k.ConfigDir, k.Limit, k.Window, k.Minutes)
	}
	rows := make([]string, 0, len(got.Rows))
	for _, r := range got.Rows {
		rows = append(rows, fmt.Sprintf("%s: %v %v %d", words(r.UsageKeys), r.Peak, r.Last, r.Samples))
	}
	want := []string{
		"|a|/a|main|primary|300: 30 30 3",
		"|a|/a|main|primary|10080: 50 50 2",
		"|a|/a|main|primary|300: 60 60 1",
		"|a|/a|main|secondary|10080: 1 1 1",
		"|a|/a|main|tertiary|10080: 2 2 1",
		"|a|/a|other|primary|0: 3 3 1",
		"|a|/a2|main|primary|300: 4 4 1",
		"|b|/a|main|primary|300: 5 5 1",
		"box|a|/a|main|primary|300: 104.5 104.5 1",
	}
	if !slices.Equal(rows, want) {
		t.Errorf("rows\n%s\nwant\n%s", strings.Join(rows, "\n"), strings.Join(want, "\n"))
	}
	resets := make([]string, 0, len(got.Resets))
	for _, r := range got.Resets {
		resets = append(resets, fmt.Sprintf("%s: %v %d %v", words(r.UsageKeys), r.Peak, r.Samples, r.ResetsAt.Equal(reset)))
	}
	if want := []string{"|a|/a|main|secondary|10080: 1 1 true", "|a|/a|main|tertiary|10080: 2 1 true"}; !slices.Equal(resets, want) {
		t.Errorf("resets %q, want %q", resets, want)
	}
	if len(got.Samples) != 12 {
		t.Fatalf("%d samples, want 12", len(got.Samples))
	}
	i := slices.IndexFunc(got.Samples, func(s model.UsageSample) bool {
		return s.Host == "" && s.Harness == "a" && s.ConfigDir == "/a" && s.Limit == "main" && s.Window == "primary"
	})
	b, err := json.Marshal(got.Samples[i])
	if want := `,"harness":"a","config_dir":"/a","limit":"main","window":"primary","minutes":300,"used_percent":10}`; err != nil || !strings.HasSuffix(string(b), want) {
		t.Errorf("a sample that says no reset: %s, %v\nwant …%s", b, err, want)
	}
	if strings.Contains(strings.Join(got.Notes, " "), "Claude") {
		t.Errorf("notes of other harnesses' accounts name Claude: %q", got.Notes)
	}
}

// An answer lists maxListed samples and resets at most, and a note says how
// many older ones it doesn't; the rows count every sample. A harness sampled
// often takes none of another's place.
func TestUsageCapped(t *testing.T) {
	f := newFixture(t)
	const quiet = 5
	err := f.db.Write(t.Context(), func(tx store.Tx) error {
		put := func(harness string, i int) error {
			return tx.PutUsageSample(store.UsageSample{
				Host: "local", Harness: harness, ConfigDir: "/c", Limit: "main", Window: "five_hour", Minutes: 300,
				ReportedAt: at(1, 9, 0).Add(time.Duration(i) * time.Second), UsedPercent: float64(i), ResetsAt: at(0, 0, 0).Add(time.Duration(i) * time.Minute),
			})
		}
		for i := range maxListed {
			if err := put("busy", i); err != nil {
				return err
			}
			if i < quiet {
				if err := put("claude", i); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Usage(t.Context(), q("2026-10-05", "2026-10-06"))
	if err != nil {
		t.Fatal(err)
	}
	samples, resets := map[string][]float64{}, map[string][]float64{}
	for _, sm := range got.Samples {
		samples[sm.Harness] = append(samples[sm.Harness], sm.UsedPercent)
	}
	for _, r := range got.Resets {
		resets[r.Harness] = append(resets[r.Harness], r.Peak)
	}
	for what, by := range map[string]map[string][]float64{"samples": samples, "resets": resets} {
		if c, b := by["claude"], by["busy"]; len(c) != quiet || len(b) != maxListed-quiet || b[0] != quiet || b[len(b)-1] != maxListed-1 {
			t.Errorf("%s: %d of Claude's and %d of the busy harness's, from %g on", what, len(c), len(b), b[0])
		}
	}
	if got.Rows[0].Samples != maxListed || got.Rows[1].Samples != quiet {
		t.Errorf("rows %+v", got.Rows)
	}
	want := append(slices.Clone(anyUsageNotes), "resets holds each window's newest 1995: the 5 before them are left out.",
		"samples holds each window's newest 1995: the 5 before them are in the rows' numbers alone.")
	if !slices.Equal(got.Notes, want) {
		t.Errorf("notes %q\nwant %q", got.Notes, want)
	}
	if again, err := f.s.Usage(t.Context(), q("2026-10-07", "2026-10-07")); err != nil || !slices.Equal(again.Notes, anyUsageNotes) {
		t.Errorf("the next answer's notes %q, %v", again.Notes, err)
	}
}

// Windows with few leave their share to those with many, which share it
// evenly; one whose length changed is one window.
func TestNewest(t *testing.T) {
	for _, tt := range []struct {
		name        string
		have, keeps []int // by window
		each        int
	}{
		{"all there is room for", []int{maxListed - 1, 1}, []int{maxListed - 1, 1}, maxListed},
		{"one too many", []int{maxListed + 1}, []int{maxListed}, maxListed},
		{"two with many and two with few", []int{5000, 3, 4000, 0, 17}, []int{990, 3, 990, 0, 17}, 990},
		{"all with many", []int{3000, 3000, 3000}, []int{666, 666, 666}, 666},
	} {
		var list []model.UsageKeys
		left := slices.Clone(tt.have)
		for more := true; more; {
			more = false
			for w := range left {
				if left[w] > 0 {
					left[w]--
					more = true
					list = append(list, model.UsageKeys{Window: strconv.Itoa(w), Minutes: 1 + left[w]%2})
				}
			}
		}
		kept, each, older := newest(list, func(k model.UsageKeys) model.UsageKeys { return k })
		got := make([]int, len(tt.have))
		for _, k := range kept {
			w, err := strconv.Atoi(k.Window)
			if err != nil {
				t.Fatal(err)
			}
			got[w]++
		}
		if !slices.Equal(got, tt.keeps) || each != tt.each || older != len(list)-len(kept) {
			t.Errorf("%s: kept %v, %d each, %d left out; want %v, %d each", tt.name, got, each, older, tt.keeps, tt.each)
		}
	}
}

// The notes are a harness's own where one account of its is the only one, and
// any harness's where it has none, for several accounts, and for no sample.
func TestUsageNotes(t *testing.T) {
	sample := func(harness, dir string) store.UsageSample {
		return store.UsageSample{Harness: harness, ConfigDir: dir}
	}
	for _, tt := range []struct {
		name    string
		samples []store.UsageSample
		says    string // in the second note
	}{
		{"none", nil, anyUsageNotes[1]},
		{"Claude's", []store.UsageSample{sample("claude", "/c"), sample("claude", "/c")}, "One account: the Claude config directory attn follows."},
		{"a third harness's", []store.UsageSample{sample(modeltest.Meridian, "/m"), sample(modeltest.Meridian, "/m")}, "One account: Meridian's own."},
		{"one with no notes of its own", []store.UsageSample{sample("other", "/o")}, anyUsageNotes[1]},
		{"Claude's and a third's", []store.UsageSample{sample("claude", "/c"), sample(modeltest.Meridian, "/m")}, anyUsageNotes[1]},
		{"two of Claude's", []store.UsageSample{sample("claude", "/c"), sample("claude", "/c2")}, anyUsageNotes[1]},
	} {
		if got := notesFor(usageSeriesOf(tt.samples)); len(got) != 2 || got[1] != tt.says {
			t.Errorf("%s: notes %q, want the second %q", tt.name, got, tt.says)
		}
	}
}

// Project counts a worktree, or a folder in one, as its repository's.
func TestProject(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/test/projects/api":                           "/Users/test/projects/api",
		"/Users/test/projects/api/.claude/worktrees/fix":     "/Users/test/projects/api",
		"/Users/test/projects/api/.claude/worktrees/fix/cmd": "/Users/test/projects/api",
		"/Users/test/projects/api/.claude/worktrees":         "/Users/test/projects/api/.claude/worktrees",
		"/Users/test/projects/api/.claude/worktreesque/x":    "/Users/test/projects/api/.claude/worktreesque/x",
		"/a/.claude/worktrees/b/.claude/worktrees/c":         "/a",
	} {
		if got := Project(in); got != want {
			t.Errorf("Project(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every metric name is listed once.
func TestMetrics(t *testing.T) {
	names := Metrics()
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Errorf("%s listed twice", n)
		}
		seen[n] = true
	}
	for _, n := range []string{MetricRunningS, "needs_turn_done_s", "needs_exited", MetricLeftEnded} {
		if !seen[n] {
			t.Errorf("%s isn't listed", n)
		}
	}
}
