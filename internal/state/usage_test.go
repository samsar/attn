package state

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

func withContext(r node.Run, tokens, window int64) node.Run {
	r.Conversation.Context = node.Context{Tokens: tokens, Window: window}
	return r
}

// An agent's context is how full its live conversation's window is, rounded
// as Claude rounds it; none while either number is unknown or once its run
// has ended. A change is one clients refetch for, and writes nothing.
func TestAgentContext(t *testing.T) {
	f := newFixture(t)
	f.Apply(snapshot(withContext(run("a", model.ActivityRunning, ""), 124_500, 200_000)), t0)
	if got := f.agent("a").Context; got == nil || *got != (model.Context{UsedTokens: 124_500, WindowTokens: 200_000, UsedPercent: 62}) {
		t.Fatalf("context %+v", got)
	}
	seq, events := f.Seq(), len(f.rec.eventsOf(AgentID("local", "a")))
	f.Apply(snapshot(withContext(run("a", model.ActivityRunning, ""), 150_000, 200_000)), t0.Add(time.Second))
	if got := f.agent("a").Context; got == nil || got.UsedPercent != 75 {
		t.Errorf("after the next response: %+v", got)
	}
	if f.Seq() == seq {
		t.Error("the context changed, and the sequence didn't")
	}
	if n := len(f.rec.eventsOf(AgentID("local", "a"))); n != events {
		t.Errorf("%d events written for a new context", n-events)
	}

	for _, r := range []node.Run{
		withContext(run("a", model.ActivityRunning, ""), 0, 200_000),       // compacted: no response since
		withContext(run("a", model.ActivityRunning, ""), 150_000, 0),       // a model attn can't size
		withContext(run("a", model.ActivityRunning, ""), 900_000, 200_000), // over: capped, as Claude caps it
	} {
		f.Apply(snapshot(r), t0.Add(2*time.Second))
		got := f.agent("a").Context
		switch c := r.Conversation.Context; {
		case c.Tokens == 0 || c.Window == 0:
			if got != nil {
				t.Errorf("%+v: context %+v, want none", c, got)
			}
		case got == nil || got.UsedPercent != 100:
			t.Errorf("%+v: context %+v, want 100%%", c, got)
		}
	}

	f.act("a", model.ActionPark, model.ActionRequest{}, t0.Add(3*time.Second))
	f.Apply(snapshot(), t0.Add(4*time.Second))
	if a := f.agent("a"); a.Activity != model.ActivityEnded || a.Context != nil {
		t.Errorf("after its run ended: %s, context %+v", a.Activity, a.Context)
	}
}

// claudeLimit is Claude's limit read at at, both its windows with a number.
func claudeLimit(at time.Time, five, seven float64) model.UsageLimit {
	return model.UsageLimit{ID: "claude", ReportedAt: at, Windows: []model.LimitWindow{
		{Slot: "five_hour", Minutes: 300, UsedPercent: &five, ResetsAt: t0.Add(2 * time.Hour)},
		{Slot: "seven_day", Minutes: 10080, UsedPercent: &seven, ResetsAt: t0.Add(90 * time.Hour)},
	}}
}

// The usage is every account of the node's snapshot, as the node has it. A
// change to any of it is one clients refetch for.
func TestUsage(t *testing.T) {
	f := newFixture(t)
	if got := f.Usage(); got.Accounts == nil || len(got.Accounts) != 0 {
		t.Fatalf("before the node was heard: %+v", got)
	}
	account := func(edit func(*model.AccountUsage)) node.Snapshot {
		a := model.AccountUsage{Harness: "claude", ConfigDir: "/c", Limits: []model.UsageLimit{claudeLimit(t0, 61.4, 30)}}
		if edit != nil {
			edit(&a)
		}
		snap := snapshot()
		snap.Usage = []model.AccountUsage{a.At(t0), {Harness: "other", ConfigDir: "/o", Limits: []model.UsageLimit{}}}
		return snap
	}
	noNumber := func(a *model.AccountUsage) { a.Limits[0].Windows[0].UsedPercent = nil }
	at := t0
	for _, tt := range []struct {
		name     string
		was, now func(*model.AccountUsage)
		is       bool
	}{
		{"the same again", nil, nil, false},
		{"the same numbers read anew, which the board ages by", nil, func(a *model.AccountUsage) { a.Limits[0].ReportedAt = t0.Add(time.Minute) }, true},
		{"another number", nil, func(a *model.AccountUsage) { *a.Limits[0].Windows[1].UsedPercent = 31 }, true},
		{"no number", nil, noNumber, true},
		{"no number again", noNumber, noNumber, false},
		{"0% where there was none", noNumber, func(a *model.AccountUsage) { *a.Limits[0].Windows[0].UsedPercent = 0 }, true},
		{"another reset", nil, func(a *model.AccountUsage) { a.Limits[0].Windows[0].ResetsAt = t0.Add(time.Hour) }, true},
		{"another length", nil, func(a *model.AccountUsage) { a.Limits[0].Windows[0].Minutes = 60 }, true},
		{"another slot", nil, func(a *model.AccountUsage) { a.Limits[0].Windows[0].Slot = "primary" }, true},
		{"a window gone", nil, func(a *model.AccountUsage) { a.Limits[0].Windows = a.Limits[0].Windows[:1] }, true},
		{"a second limit", nil, func(a *model.AccountUsage) { a.Limits = append(a.Limits, model.UsageLimit{ID: "extra"}) }, true},
		{"another limit", nil, func(a *model.AccountUsage) { a.Limits[0].ID = "extra" }, true},
		{"the limit named", nil, func(a *model.AccountUsage) { a.Limits[0].Name = "Models" }, true},
		{"another host's", nil, func(a *model.AccountUsage) { a.Host = "box" }, true},
		{"another harness's", nil, func(a *model.AccountUsage) { a.Harness = "third" }, true},
		{"another account", nil, func(a *model.AccountUsage) { a.ConfigDir = "/d" }, true},
	} {
		at = at.Add(time.Second)
		f.Apply(account(tt.was), at)
		seq := f.Seq()
		if changed := f.Apply(account(tt.now), at); changed != tt.is || (f.Seq() != seq) != tt.is {
			t.Errorf("%s: a change %v, want %v", tt.name, changed, tt.is)
		}
	}
	got := f.Usage().Accounts
	if len(got) != 2 || got[0].ConfigDir != "/d" || got[0].FiveHour == nil || got[0].FiveHour.UsedPercent != 61.4 || got[1].Harness != "other" {
		t.Errorf("usage %+v", got)
	}
}

// A window read anew is a sample kept in the observation's write: one per
// window and reading, none when the same numbers are seen again. A failed
// write keeps them for the next one that works, and a restarted daemon's
// first look at the same numbers doesn't keep them twice.
func TestUsageSamples(t *testing.T) {
	f := newFixture(t)
	at := func(read time.Time, used float64) node.Snapshot {
		snap := snapshot()
		snap.Usage = []model.AccountUsage{{Harness: "claude", ConfigDir: "/Users/test/.claude", Limits: []model.UsageLimit{claudeLimit(read, used, 30)}}}
		return snap
	}
	f.Apply(at(t0, 40), t0)
	f.Apply(at(t0, 40), t0.Add(time.Second))
	f.rec.fail(errors.New("disk full"))
	f.Apply(at(t0.Add(10*time.Minute), 42), t0.Add(10*time.Minute))
	f.rec.fail(nil)
	f.Apply(at(t0.Add(10*time.Minute), 42), t0.Add(11*time.Minute))
	f.restart()
	f.Apply(at(t0.Add(10*time.Minute), 42), t0.Add(12*time.Minute))
	want := []string{
		"local claude /Users/test/.claude claude five_hour 300 0s 40 2h0m0s", "local claude /Users/test/.claude claude seven_day 10080 0s 30 90h0m0s",
		"local claude /Users/test/.claude claude five_hour 300 10m0s 42 2h0m0s", "local claude /Users/test/.claude claude seven_day 10080 10m0s 30 90h0m0s",
	}
	if got := f.samples(); !slices.Equal(got, want) {
		t.Errorf("samples\n%q, want\n%q", got, want)
	}
}

// samples are the usage samples stored, in words: whose, of what, read when
// after t0, and resetting when after it.
func (f *fixture) samples() []string {
	f.t.Helper()
	got, err := f.rec.UsageSamples(f.t.Context(), t0.Add(-time.Hour), t0.Add(time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	out := make([]string, 0, len(got))
	for _, s := range got {
		resets := "never"
		if !s.ResetsAt.IsZero() {
			resets = s.ResetsAt.Sub(t0).String()
		}
		out = append(out, fmt.Sprintf("%s %s %s %s %s %d %s %g %s", s.Host, s.Harness, s.ConfigDir, s.Limit, s.Window, s.Minutes, s.ReportedAt.Sub(t0), s.UsedPercent, resets))
	}
	return out
}

// Samples of several accounts are each their own, though their windows have
// one name. A window without a number is no sample, one that says neither
// how long it is nor when it resets is, and nothing odd in one keeps the
// others, or what was observed with them, from being written.
func TestUsageSamplesOfAnyHarness(t *testing.T) {
	f := newFixture(t)
	snap := snapshot(run("a", model.ActivityRunning, ""))
	snap.Usage = []model.AccountUsage{
		{Harness: "claude", ConfigDir: "/c", Limits: []model.UsageLimit{claudeLimit(t0, 40, 30)}},
		{Harness: "other", ConfigDir: "/o", Limits: []model.UsageLimit{
			{ID: "main", ReportedAt: t0, Windows: []model.LimitWindow{
				{Slot: "five_hour", Minutes: 300, UsedPercent: new(104.5), ResetsAt: t0.Add(time.Hour)},
				{Slot: "bare", UsedPercent: new(0.0)},
				{Slot: "same length", Minutes: 300, UsedPercent: new(7.0)},
				{Slot: "negative length", Minutes: -1, UsedPercent: new(1.0)},
				{Slot: "no number", Minutes: 300},
				{Slot: "nan", UsedPercent: new(math.NaN())},
				{Slot: "infinite", UsedPercent: new(math.Inf(1))},
				{Slot: "negative", UsedPercent: new(-1.0)},
			}},
			{ID: "undated", Windows: []model.LimitWindow{{Slot: "five_hour", UsedPercent: new(5.0)}}},
		}},
		{Host: "box", Harness: "other", ConfigDir: "/o", Limits: []model.UsageLimit{
			{ID: "main", ReportedAt: t0, Windows: []model.LimitWindow{{Slot: "bare", UsedPercent: new(9.0)}}},
		}},
	}
	f.Apply(snap, t0)
	want := []string{
		"box other /o main bare 0 0s 9 never", "local claude /c claude five_hour 300 0s 40 2h0m0s", "local claude /c claude seven_day 10080 0s 30 90h0m0s",
		"local other /o main bare 0 0s 0 never", "local other /o main five_hour 300 0s 104.5 1h0m0s", "local other /o main negative length 0 0s 1 never",
		"local other /o main same length 300 0s 7 never",
	}
	got := f.samples()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("samples\n%q, want\n%q", got, want)
	}
	if _, err := f.rec.Agent(t.Context(), AgentID("local", "a")); err != nil {
		t.Errorf("the agent observed with them wasn't written: %v", err)
	}

	// One account's numbers read anew are samples of its own alone.
	snap.Usage = slices.Clone(snap.Usage)
	snap.Usage[0].Limits = []model.UsageLimit{claudeLimit(t0.Add(time.Minute), 41, 30)}
	f.Apply(snap, t0.Add(time.Minute))
	if n := len(f.samples()); n != len(want)+2 {
		t.Errorf("%d samples once Claude's two windows were read anew, want %d", n, len(want)+2)
	}
}

// An account's reading is new or not by its own last one alone: accounts that
// differ only in their host, or only in their config directory, each keep a
// sample of a reading older than the other's.
func TestUsageSamplesOfLikeAccounts(t *testing.T) {
	for _, tt := range []struct {
		name string
		a, b model.AccountUsage
	}{
		{"by host", model.AccountUsage{Harness: "other", ConfigDir: "/o"}, model.AccountUsage{Host: "box", Harness: "other", ConfigDir: "/o"}},
		{"by config directory", model.AccountUsage{Harness: "other", ConfigDir: "/o"}, model.AccountUsage{Harness: "other", ConfigDir: "/p"}},
		{"by harness", model.AccountUsage{Harness: "other", ConfigDir: "/o"}, model.AccountUsage{Harness: "third", ConfigDir: "/o"}},
	} {
		f := newFixture(t)
		read := func(a model.AccountUsage, at time.Duration, used float64) model.AccountUsage {
			a.Limits = []model.UsageLimit{{ID: "main", ReportedAt: t0.Add(at), Windows: []model.LimitWindow{{Slot: "primary", Minutes: 300, UsedPercent: &used}}}}
			return a
		}
		for i, usage := range [][]model.AccountUsage{
			{read(tt.a, 30*time.Minute, 40), read(tt.b, 0, 10)},
			{read(tt.a, 30*time.Minute, 40), read(tt.b, 10*time.Minute, 11)},
			{read(tt.a, 40*time.Minute, 41), read(tt.b, 10*time.Minute, 11)},
		} {
			snap := snapshot()
			snap.Usage = usage
			f.Apply(snap, t0.Add(time.Hour+time.Duration(i)*time.Second))
			if got := f.samples(); len(got) != i+2 {
				t.Errorf("%s: %d samples after reading %d, want %d: %q", tt.name, len(got), i+1, i+2, got)
			}
		}
	}
}

// A harness whose reading is new at every look adds a sample a minute while
// its numbers barely move, and at once when one does. A reading dated before
// the last, a clock put right, adds none, nor stops the ones after it.
// Another limit with a window of the same name, read once, is sampled once.
func TestUsageSamplesSpaced(t *testing.T) {
	f := newFixture(t)
	const second, minute = time.Second, time.Minute
	reset := t0.Add(2 * time.Hour)
	for i, tt := range []struct {
		name    string
		read    time.Duration
		minutes int
		used    float64
		resets  time.Time
		added   int
	}{
		{"the first, and the other limit's", 0, 300, 40, reset, 2},
		{"the same reading, another number", 0, 300, 55, reset, 0},
		{"a look on", 2 * second, 300, 40.4, reset.Add(300 * time.Millisecond), 0},
		{"a point on", 4 * second, 300, 41, reset, 1},
		{"no more than that since", 6 * second, 300, 41.9, reset, 0},
		{"another length", 8 * second, 10080, 41, reset, 1},
		{"another reset", 10 * second, 10080, 41, reset.Add(minute), 1},
		{"no reset", 12 * second, 10080, 41, time.Time{}, 1},
		{"none again", 14 * second, 10080, 41, time.Time{}, 0},
		{"short of a minute on", 12*second + minute - time.Millisecond, 10080, 41, time.Time{}, 0},
		{"a minute on", 12*second + minute, 10080, 41, time.Time{}, 1},
		{"dated a day ahead", 24 * time.Hour, 10080, 41, time.Time{}, 1},
		{"and put right", 2 * minute, 10080, 41, time.Time{}, 0},
		{"a minute after that", 3 * minute, 10080, 41, time.Time{}, 1},
	} {
		had := f.sampleCount()
		snap := snapshot()
		snap.Usage = []model.AccountUsage{{Harness: "other", ConfigDir: "/o", Limits: []model.UsageLimit{
			{ID: "main", ReportedAt: t0.Add(tt.read), Windows: []model.LimitWindow{{Slot: "primary", Minutes: tt.minutes, UsedPercent: &tt.used, ResetsAt: tt.resets}}},
			{ID: "extra", ReportedAt: t0.Add(-30 * minute), Windows: []model.LimitWindow{{Slot: "primary", Minutes: 300, UsedPercent: new(7.0)}}},
		}}}
		f.Apply(snap, t0.Add(time.Duration(i)*second))
		if got := f.sampleCount() - had; got != tt.added {
			t.Errorf("%s: %d samples added, want %d", tt.name, got, tt.added)
		}
	}
}

func (f *fixture) sampleCount() int {
	f.t.Helper()
	got, err := f.rec.UsageSamples(f.t.Context(), t0.Add(-time.Hour), t0.Add(48*time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	return len(got)
}

// An account of no config directory is shown and never sampled, since its
// key would be any such account's; the log says so once, over several
// readings and beside another account sampled as ever.
func TestUsageOfNoConfigDirectory(t *testing.T) {
	f := newFixture(t)
	for i := range 3 {
		at := t0.Add(time.Duration(i) * time.Minute)
		snap := snapshot()
		snap.Usage = []model.AccountUsage{
			{Harness: "homeless", Limits: []model.UsageLimit{claudeLimit(at, float64(50+i), 30)}},
			{Harness: "claude", ConfigDir: "/c", Limits: []model.UsageLimit{claudeLimit(at, 40, 30)}},
		}
		f.Apply(snap, at)
	}
	got := f.samples()
	if len(got) != 6 || slices.ContainsFunc(got, func(s string) bool { return !strings.HasPrefix(s, "local claude /c ") }) {
		t.Errorf("samples %q, want Claude's 6 alone", got)
	}
	if n := strings.Count(f.logs.String(), "names no config directory"); n != 1 || !strings.Contains(f.logs.String(), "homeless") {
		t.Errorf("%d log lines over 3 readings, want 1:\n%s", n, f.logs.String())
	}
	if u := f.Usage().Accounts; len(u) != 2 || u[0].Harness != "homeless" || *u[0].Limits[0].Windows[0].UsedPercent != 52 {
		t.Errorf("usage %+v, want the last reading shown", u)
	}
}

// The status says where each harness's usage numbers come from: Claude's in
// its own field, any other harness's that meters its use in its entry.
func TestStatusUsagePerHarness(t *testing.T) {
	f := &fixture{t: t, rec: &recorder{Store: sqlitetest.Open(t)}, harnesses: []node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"usage"}},
		{ID: "metered", Name: "Metered", Capabilities: []string{"hooks", "usage"}},
		{ID: "other", Name: "Other", Capabilities: []string{"hooks"}},
	}}
	f.restart()
	claudes := model.UsageSource{File: "/Users/test/.claude.json", Cache: model.UsageCached, FetchedAt: t0}
	metered := model.UsageSource{Cache: model.UsageNotCached, RefreshedAt: t0, RefreshError: "offline"}
	snap := snapshot()
	snap.Health = node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{
		{Harness: "claude", LastAttempt: t0, LastSuccess: t0, Usage: claudes},
		{Harness: "metered", LastAttempt: t0, LastSuccess: t0, Usage: metered},
		{Harness: "other", LastAttempt: t0, LastSuccess: t0},
	}}
	f.Apply(snap, t0)
	st := f.Status(t0)
	if st.Usage != claudes || st.Harnesses[0].Usage != nil {
		t.Errorf("Claude's: %+v, and in its entry %+v; want the status's own alone", st.Usage, st.Harnesses[0].Usage)
	}
	if got := st.Harnesses[1].Usage; got == nil || *got != metered {
		t.Errorf("the metered harness's: %+v, want %+v", got, metered)
	}
	if got := st.Harnesses[2].Usage; got != nil {
		t.Errorf("a harness that meters nothing: %+v", got)
	}
}
