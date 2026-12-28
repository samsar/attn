package chief

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// errandHarness runs errands as the test directs: each answers fine unless
// answer says otherwise; with hold set, each waits for release first.
type errandHarness struct {
	fakeHarness
	tooOld  string
	unnamed bool // ErrandModel names none
	mu      sync.Mutex
	specs   []harness.ErrandSpec
	answer  func(n int) (harness.ErrandResult, error)
	hold    bool
	release chan struct{}
}

func newErrandHarness() *errandHarness { return &errandHarness{release: make(chan struct{})} }

func (h *errandHarness) CanRunErrands() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tooOld != "" {
		return &harness.NoDesk{Reason: h.tooOld}
	}
	return nil
}

// becomeTooOld makes h a harness too old for errands, with why as the
// reason.
func (h *errandHarness) becomeTooOld(why string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tooOld = why
}

// ErrandModel names models as Claude's adapter does.
func (h *errandHarness) ErrandModel(size harness.ErrandSize) string {
	switch {
	case h.unnamed:
		return ""
	case size == harness.ErrandSmall:
		return "haiku"
	}
	return "sonnet"
}

func (h *errandHarness) Errand(ctx context.Context, spec harness.ErrandSpec) (harness.ErrandResult, error) {
	h.mu.Lock()
	h.specs = append(h.specs, spec)
	n, hold, answer := len(h.specs), h.hold, h.answer
	h.mu.Unlock()
	if hold {
		select {
		case <-h.release:
		case <-ctx.Done():
			return harness.ErrandResult{}, fmt.Errorf("claude -p was stopped: %w", context.Canceled)
		}
	}
	if answer != nil {
		return answer(n)
	}
	return answered(errandAnswer), nil
}

// errandAnswer is a card errand's answer that keeps to the schema.
const errandAnswer = `{"stands":"tests pass","next_step":"merge","needs":"a review","decisions":[],"goal":"",` +
	`"health":{"verdict":"fine","why":"steady"}}`

// answered is a successful result whose answer is out.
func answered(out string) harness.ErrandResult {
	return harness.ErrandResult{Subtype: "success", Turns: 1, CostUSD: 0.02, TokensIn: 8000, TokensOut: 400, TokensCached: 3000, Output: json.RawMessage(out)}
}

func (h *errandHarness) ran() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.specs)
}

// packetOf returns the n-th errand's packet, from 1.
func (h *errandHarness) packetOf(n int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return string(h.specs[n-1].Packet)
}

// fakeAgents is a test's agent state: cards and records, with every write
// and errand kept. refusal refuses every write; wentOn makes writes drop
// needs-from-you, as the state does once an agent stops needing the user;
// hung agents' transcripts never answer.
type fakeAgents struct {
	mu      sync.Mutex
	agents  []state.ErrandAgent
	cards   map[string]model.Card
	records map[string][]model.Record
	hung    map[string]bool
	usage   model.Usage
	last    []model.Errand
	errands map[string]model.Errand
	writes  []model.CardPatch
	refusal error
	wentOn  bool
	// desk and projects are what memory's errands read.
	desk     *DeskNow
	projects []string
}

func newFakeAgents() *fakeAgents {
	return &fakeAgents{cards: map[string]model.Card{}, records: map[string][]model.Record{}, hung: map[string]bool{}, errands: map[string]model.Errand{}}
}

// set replaces the agents.
func (f *fakeAgents) set(agents ...state.ErrandAgent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agents = agents
}

func (f *fakeAgents) Desk() (DeskNow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.desk == nil {
		return DeskNow{}, false
	}
	return *f.desk, true
}

func (f *fakeAgents) Projects() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.projects)
}

func (f *fakeAgents) ErrandAgents() []state.ErrandAgent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.agents)
}

func (f *fakeAgents) Card(id string) (model.Card, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.cards[id]
	c.Agent = id
	return c, nil
}

func (*fakeAgents) Events(string, int64) ([]model.AgentEvent, error) {
	return []model.AgentEvent{{Seq: 9, At: time.Now(), Source: "poll", Type: "activity", Summary: "needs you: turn done"}}, nil
}

func (*fakeAgents) Facts(context.Context, string, time.Time) (model.Facts, error) {
	return model.Facts{Prompt: &model.Fact{Text: "fix the sync"}}, nil
}

func (f *fakeAgents) Transcript(ctx context.Context, id string, _ model.TranscriptQuery) (model.Transcript, error) {
	f.mu.Lock()
	hung, records := f.hung[id], slices.Clone(f.records[id])
	f.mu.Unlock()
	if hung {
		<-ctx.Done()
		return model.Transcript{}, ctx.Err()
	}
	return model.Transcript{Agent: id, SessionID: "s-" + id, Records: records, End: "end"}, nil
}

func (f *fakeAgents) WriteCard(id string, version int64, p model.CardPatch, _ string, _ int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refusal != nil {
		return nil, f.refusal
	}
	if version != f.cards[id].Version {
		return nil, fmt.Errorf("%w: someone wrote it", state.ErrStale)
	}
	if f.wentOn {
		p.Needs = nil
	}
	f.writes = append(f.writes, p)
	c := f.cards[id]
	c.Version++
	f.cards[id] = c
	return patchFields(p), nil
}

// patchFields returns the fields p writes, in client display order, as the
// state answers a write.
func patchFields(p model.CardPatch) []string {
	var out []string
	for _, f := range []struct {
		name string
		set  bool
	}{
		{model.FieldGoal, p.Goal != nil}, {model.FieldStands, p.Stands != nil}, {model.FieldNextStep, p.NextStep != nil},
		{model.FieldNeeds, p.Needs != nil}, {model.FieldDecisions, p.Decisions != nil}, {model.FieldHealth, p.Health != nil},
	} {
		if f.set {
			out = append(out, f.name)
		}
	}
	return out
}

func (f *fakeAgents) RecordErrand(e model.Errand) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errands[e.ID] = e
	return nil
}

func (f *fakeAgents) FailRunningErrands() ([]model.Errand, error) { return f.last, nil }

func (f *fakeAgents) ErrandsSince(since time.Time) (model.ErrandsDay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var day model.ErrandsDay
	for _, e := range f.errands {
		if !e.StartedAt.Before(since) && !e.Unsent() {
			day.Count++
			day.TokensIn += e.TokensIn
		}
	}
	return day, nil
}

func (f *fakeAgents) Usage() model.Usage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.usage
}

// ended counts the errands that ended, by state.
func (f *fakeAgents) ended() map[model.ErrandState]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[model.ErrandState]int{}
	for _, e := range f.errands {
		if e.State != model.ErrandRunning {
			out[e.State]++
		}
	}
	return out
}

// only returns the one errand kept, failing the test otherwise.
func (f *fakeAgents) only(t *testing.T) model.Errand {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.errands) != 1 {
		t.Fatalf("%d errands kept, want 1: %+v", len(f.errands), f.errands)
	}
	for _, e := range f.errands {
		return e
	}
	return model.Errand{}
}

// agent returns an agent with id and activity a, at news.
func agent(id string, a model.Activity, news int64) state.ErrandAgent {
	return state.ErrandAgent{Agent: model.Agent{ID: id, Title: "title " + id, Activity: a, Since: time.Now(), Cwd: "/Users/test/p", SessionID: "s-" + id}, News: news}
}

// runner is a runner over agents and h, with its desk's setting off or on,
// running in the test's bubble until the test ends and logging to logs;
// watched is what it last told Watch.
type runner struct {
	*Errands
	agents  *fakeAgents
	h       *errandHarness
	desk    *Desk
	off     *atomic.Bool
	errands *atomic.Bool
	watched *atomic.Bool
	logs    *lockedBuffer
}

// lockedBuffer is a buffer the runner's goroutines log to while the test
// reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startRunner(t *testing.T, agents *fakeAgents, h *errandHarness) runner {
	t.Helper()
	var off, errands, watched atomic.Bool
	errands.Store(true)
	r := startRunnerWith(t, agents, h, &watched, func() model.ChiefSetting {
		return model.ChiefSetting{Off: off.Load(), Errands: model.ErrandKinds{Cards: errands.Load()}}
	})
	r.off, r.errands = &off, &errands
	return r
}

// startRunnerWith starts a runner whose desk reads setting, recording what
// it last told Watch in watched.
func startRunnerWith(t *testing.T, agents *fakeAgents, h *errandHarness, watched *atomic.Bool, setting func() model.ChiefSetting) runner {
	t.Helper()
	logs := &lockedBuffer{}
	d := New(Options{
		Home: homeIn(t), Attn: "/opt/attn/bin/attn",
		Harness: func(id string) (harness.Harness, bool) { return h, id == "claude" },
		Setting: setting,
	})
	e := NewErrands(ErrandsOptions{Desk: d, Agents: agents, Watch: watched.Store, Log: slog.New(slog.NewTextHandler(logs, nil))})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return runner{Errands: e, agents: agents, h: h, desk: d, watched: watched, logs: logs}
}

// after lets d pass, kicks the runner, and lets everything settle.
func after(r runner, d time.Duration) {
	time.Sleep(d)
	r.Kick()
	synctest.Wait()
}

// When an agent's turn ends, its errand runs once 90 s pass with no new
// event, recorded as it begins and ends, its answer written at the version
// its packet read; not before, and not again with nothing new.
func TestErrandAfterTheQuiet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.cards["a-1"] = model.Card{Version: 4}
		agents.set(agent("a-1", model.ActivityNeedsYou, 7))
		r := startRunner(t, agents, h)
		after(r, 89*time.Second)
		if h.ran() != 0 {
			t.Fatalf("%d errands ran before 90 s of quiet", h.ran())
		}
		after(r, time.Second)
		if h.ran() != 1 {
			t.Fatalf("%d errands ran after 90 s of quiet, want 1", h.ran())
		}
		e := agents.only(t)
		if e.State != model.ErrandDone || e.Why != model.ErrandAfterTurn || e.Version != 4 || e.Through != 7 || e.Model != "sonnet" ||
			e.TokensIn != 8000 || e.TokensOut != 400 || e.TokensCached != 3000 || e.Turns != 1 ||
			!slices.Equal(e.Wrote, []string{"stands", "next_step", "needs", "health"}) || e.Verdict != model.VerdictFine {
			t.Errorf("the errand: %+v", e)
		}
		if len(agents.writes) != 1 || *agents.writes[0].Stands != "tests pass" {
			t.Errorf("writes %+v", agents.writes)
		}
		spec := h.specs[0]
		if spec.Size != harness.ErrandUsual || spec.MaxTurns != 3 || spec.MaxBudgetUSD != 0.3 || spec.Timeout != 2*time.Minute ||
			string(spec.Schema) != cardSchema || !strings.HasSuffix(spec.Prompt, "card-errand.md") || !strings.HasSuffix(spec.Dir, "errand") {
			t.Errorf("spec %+v", spec)
		}
		after(r, time.Hour)
		if h.ran() != 1 {
			t.Errorf("%d errands with nothing new since, want 1", h.ran())
		}
	})
}

// An errand's run is bounded by the real two minutes, unless the build
// set errandTimeoutAt (as the end-to-end test does) to a positive duration.
func TestRunTimeout(t *testing.T) {
	defer func(was string) { errandTimeoutAt = was }(errandTimeoutAt)
	for at, want := range map[string]time.Duration{
		"": 2 * time.Minute, "10s": 10 * time.Second, "ten seconds": 2 * time.Minute, "0s": 2 * time.Minute, "-1s": 2 * time.Minute,
	} {
		errandTimeoutAt = at
		if got := runTimeout(); got != want {
			t.Errorf("errandTimeoutAt %q: %v, want %v", at, got, want)
		}
	}
}

// When an agent stops needing the user while its errand runs, the state
// drops needs-from-you from the write, and the errand records the fields
// the state wrote, not those it asked for.
func TestErrandWroteWhatTheStateWrote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.wentOn = true
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if e := agents.only(t); e.State != model.ErrandDone || !slices.Equal(e.Wrote, []string{"stands", "next_step", "health"}) {
			t.Errorf("the errand: %+v", e)
		}
	})
}

// Events keep a turn's errand waiting until 90 s pass with none; at most
// one per agent per 10 minutes; and none for an agent whose news its last
// errand read.
func TestErrandTenMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.set(agent("a-1", model.ActivityNeedsYou, 7))
		r := startRunner(t, agents, h)
		after(r, 60*time.Second)
		agents.set(agent("a-1", model.ActivityNeedsYou, 8))
		after(r, 0) // the node's next observation syncs, and kicks it
		after(r, 60*time.Second)
		if h.ran() != 0 {
			t.Fatalf("%d errands ran 60 s after an event", h.ran())
		}
		after(r, 30*time.Second)
		if h.ran() != 1 {
			t.Fatalf("%d errands 90 s after the last event, want 1", h.ran())
		}
		agents.set(agent("a-1", model.ActivityNeedsYou, 9))
		after(r, 0)
		after(r, 5*time.Minute)
		if h.ran() != 1 {
			t.Fatalf("%d errands 5 minutes after the last, want 1", h.ran())
		}
		after(r, 5*time.Minute-time.Second)
		if h.ran() != 1 {
			t.Fatalf("%d errands a second short of 10 minutes after the last, want 1", h.ran())
		}
		after(r, time.Second)
		if h.ran() != 2 {
			t.Fatalf("%d errands 10 minutes after the last, want 2", h.ran())
		}
		if got := agents.ended(); got[model.ErrandDone] != 2 {
			t.Errorf("ended %v", got)
		}
	})
}

// One errand per agent at a time, two in all: the third agent's waits for
// a slot; the first agent's next news waits for its own errand to end.
func TestErrandsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.hold = true
		agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1), agent("a-3", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if h.ran() != 2 {
			t.Fatalf("%d errands at once, want 2", h.ran())
		}
		if !r.watched.Load() {
			t.Error("errands due, the node not told to watch")
		}
		h.release <- struct{}{}
		synctest.Wait()
		if h.ran() != 3 {
			t.Fatalf("%d errands once one ended, want 3", h.ran())
		}
		close(h.release)
		synctest.Wait()
		if got := agents.ended(); got[model.ErrandDone] != 3 {
			t.Errorf("ended %v", got)
		}
		if r.watched.Load() {
			t.Error("nothing due, the node still told to watch")
		}
	})
}

// Opening an agent whose card is behind its events runs its errand at once
// or when a slot frees; opening one that isn't behind runs none.
func TestErrandOpened(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.last = []model.Errand{{Agent: "a-2", Through: 5, StartedAt: time.Now().Add(-time.Hour), State: model.ErrandDone}}
		agents.set(agent("a-1", model.ActivityRunning, 3), agent("a-2", model.ActivityNeedsYou, 5))
		r := startRunner(t, agents, h)
		synctest.Wait()
		r.Opened("a-2")
		synctest.Wait()
		if h.ran() != 0 {
			t.Fatalf("opening an agent read up to its news ran %d errands", h.ran())
		}
		r.Opened("a-1")
		synctest.Wait()
		if e := agents.only(t); h.ran() != 1 || e.Agent != "a-1" || e.Why != model.ErrandOpened {
			t.Errorf("opening one behind: %d run, %+v", h.ran(), e)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.hold = true
		agents.set(agent("a-1", model.ActivityNeedsYou, 1), agent("a-2", model.ActivityNeedsYou, 1), agent("a-3", model.ActivityRunning, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		r.Opened("a-3")
		synctest.Wait()
		if h.ran() != 2 {
			t.Fatalf("%d run with both slots taken, want 2", h.ran())
		}
		h.release <- struct{}{}
		synctest.Wait()
		if h.ran() != 3 || !strings.Contains(h.packetOf(3), "a-3") {
			t.Errorf("once a slot freed: %d run, want the opened agent's", h.ran())
		}
		close(h.release)
		synctest.Wait()
	})
}

// A starting daemon reads each agent's last errand, keeping its 10 minutes
// and what it read; one a previous daemon left running doesn't count, and
// its agent's trigger is re-armed.
func TestErrandsLoaded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.last = []model.Errand{
			{Agent: "a-1", Through: 7, StartedAt: time.Now().Add(-5 * time.Minute), State: model.ErrandDone},
			{Agent: "a-2", Through: 7, StartedAt: time.Now().Add(-time.Minute), State: model.ErrandFailed, Detail: whyDaemonStopped},
		}
		agents.set(agent("a-1", model.ActivityNeedsYou, 8), agent("a-2", model.ActivityNeedsYou, 7))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if e := agents.only(t); e.Agent != "a-2" {
			t.Fatalf("after 2 minutes: %+v, want a-2's alone", e)
		}
		after(r, 3*time.Minute)
		if h.ran() != 2 {
			t.Errorf("%d errands once a-1's 10 minutes passed, want 2", h.ran())
		}
	})
}

// The daily cap: after 150 errands, none until midnight, the pause saying
// why; the next day they run again.
func TestErrandsADay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		for i := range errandsADay {
			id := fmt.Sprintf("e-%012d", i)
			agents.errands[id] = model.Errand{ID: id, State: model.ErrandDone, StartedAt: time.Now()}
		}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if h.ran() != 0 || r.Paused() != "150 errands today" || r.watched.Load() {
			t.Fatalf("past the cap: %d run, paused %q, watched %v: nothing lifts it before midnight", h.ran(), r.Paused(), r.watched.Load())
		}
		day, err := r.Today()
		if err != nil || day.Count != 150 || day.Cap != 150 {
			t.Errorf("today %+v, %v", day, err)
		}
		after(r, 24*time.Hour)
		if h.ran() != 1 || r.Paused() != "" {
			t.Errorf("the next day: %d run, paused %q", h.ran(), r.Paused())
		}
	})
}

// limits are an account's, its first limit's 5h and 7d windows used so much
// beside one that doesn't say and another limit, all of it full.
func limits(five, seven float64) []model.UsageLimit { return limitsWith(300, five, 10080, seven) }

// limitsWith is limits with windows of other lengths, in minutes.
func limitsWith(a int, usedA float64, b int, usedB float64) []model.UsageLimit {
	full := func(minutes int) model.LimitWindow {
		return model.LimitWindow{Slot: "other", Minutes: minutes, UsedPercent: new(100.0)}
	}
	return []model.UsageLimit{
		{ID: "main", Windows: []model.LimitWindow{
			{Slot: "a", Minutes: 300}, {Slot: "b", Minutes: a, UsedPercent: &usedA}, {Slot: "c", Minutes: b, UsedPercent: &usedB},
		}},
		{ID: "extra", Windows: []model.LimitWindow{full(300), full(10080), full(43200)}},
	}
}

// The pause: none while the chief's account is past 80% of its 5h window
// or 90% of its 7d, saying which; they run once it isn't, whatever another
// harness's account is at.
func TestErrandsPause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.usage = model.Usage{Accounts: []model.AccountUsage{
			{Harness: "claude", Limits: limits(83, 0)},
			{Harness: "opencode", Limits: limits(99, 0)},
		}}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if h.ran() != 0 || r.Paused() != "5h at 83%" || !r.watched.Load() {
			t.Fatalf("past 80%% of 5h: %d run, paused %q, watched %v", h.ran(), r.Paused(), r.watched.Load())
		}
		agents.mu.Lock()
		agents.usage.Accounts[0].Limits = limits(40, 91)
		agents.mu.Unlock()
		after(r, time.Second)
		if h.ran() != 0 || r.Paused() != "7d at 91%" {
			t.Fatalf("past 90%% of 7d: %d run, paused %q", h.ran(), r.Paused())
		}
		agents.mu.Lock()
		agents.usage.Accounts[0].Limits = limits(80, 90)
		agents.mu.Unlock()
		after(r, time.Second)
		if h.ran() != 1 || r.Paused() != "" {
			t.Errorf("under both: %d run, paused %q", h.ran(), r.Paused())
		}
	})
}

// A window of any other length than a 5h one pauses errands past 90%, a plan's
// only one included.
func TestErrandsPauseAtOtherWindows(t *testing.T) {
	for _, tt := range []struct {
		name string
		with []model.UsageLimit
		want string
	}{
		{"a month's", limitsWith(300, 10, 43200, 99), "30d at 99%"},
		{"a month's, before its mark", limitsWith(300, 10, 43200, 90), ""},
		{"an hour's", limitsWith(60, 91, 10080, 10), "1h at 91%"},
		{"an hour's, before its mark", limitsWith(60, 85, 10080, 10), ""},
		{"one whose length nothing says", limitsWith(0, 95, 10080, 10), "limit at 95%"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				agents.usage = model.Usage{Accounts: []model.AccountUsage{{Harness: "claude", Limits: tt.with}}}
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, 2*time.Minute)
				if got := r.Paused(); got != tt.want || (h.ran() == 0) != (tt.want != "") {
					t.Errorf("%d ran, paused %q; want paused %q", h.ran(), got, tt.want)
				}
			})
		})
	}
}

// chief: off, or a harness that stops supporting errands, stops errands at
// once: the running one is killed and recorded skipped with the reason,
// none starts, and the chief's view says why.
func TestErrandsOff(t *testing.T) {
	const tooOld = "the chief needs Claude Code 2.1.304 or later"
	for _, tt := range []struct {
		name   string
		stop   func(runner)
		detail string
		off    string
	}{
		{name: "chief: off", stop: func(r runner) { r.off.Store(true) }, detail: "chief: off stopped it", off: "config.yaml says chief: off"},
		{name: "errands off", stop: func(r runner) { r.errands.Store(false) }, detail: "the chief's errands are off", off: errErrandsOff},
		{name: "its Claude too old", stop: func(r runner) { r.h.becomeTooOld(tooOld) }, detail: "attn stopped it: " + tooOld, off: tooOld},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.hold = true
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, 2*time.Minute)
				if h.ran() != 1 {
					t.Fatalf("%d errands, want 1 running", h.ran())
				}
				tt.stop(r)
				after(r, time.Second)
				if e := agents.only(t); e.State != model.ErrandSkipped || e.Detail != tt.detail {
					t.Errorf("the errand running: %+v", e)
				}
				agents.set(agent("a-1", model.ActivityNeedsYou, 2), agent("a-2", model.ActivityNeedsYou, 2))
				after(r, 20*time.Minute)
				if h.ran() != 1 || !strings.HasPrefix(r.Off(), tt.off) || r.watched.Load() {
					t.Errorf("stopped: %d run, off %q, watched %v", h.ran(), r.Off(), r.watched.Load())
				}
			})
		})
	}
}

// Errands are opt-in: a daemon started at the default runs none, watches
// nothing for them, and leaves the desk on.
func TestErrandsOffByDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		var watched atomic.Bool
		r := startRunnerWith(t, agents, h, &watched, func() model.ChiefSetting { return model.ChiefSetting{} })
		after(r, 20*time.Minute)
		if h.ran() != 0 || r.Off() != errErrandsOff || watched.Load() {
			t.Errorf("%d errands, off %q, watched %v; want none, %q, and no watch", h.ran(), r.Off(), watched.Load(), errErrandsOff)
		}
		if r.desk.Off() || r.desk.Errands() != (model.ErrandKinds{}) {
			t.Errorf("desk off %v, errands %+v; want the desk on and errands off", r.desk.Off(), r.desk.Errands())
		}
	})
}

// A harness too old for errands runs none, the chief's view says why, and
// the node isn't watched for them.
func TestErrandsTooOld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.tooOld = "the chief needs Claude Code 2.1.304 or later"
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 20*time.Minute)
		if h.ran() != 0 || r.Off() != h.tooOld || r.watched.Load() {
			t.Errorf("%d run, off %q, watched %v", h.ran(), r.Off(), r.watched.Load())
		}
	})
}

// A tripwire firing during a turn runs an errand at once, its packet
// naming the rule and the lines that tripped it; the same rule doesn't
// start another that turn, and the 10 minutes still apply.
func TestErrandTripwire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		a := agent("a-1", model.ActivityRunning, 3)
		failed := model.Record{Kind: model.RecordTool, At: time.Now(), Tool: &model.ToolCall{Name: "Bash", Input: "go test ./sync",
			Result: &model.ToolResult{Error: true, Lines: 1, Head: []string{"SECRET-OUTPUT --- FAIL"}}}}
		agents.records["a-1"] = []model.Record{failed, failed}
		agents.set(a)
		r := startRunner(t, agents, h)
		after(r, time.Second)
		if h.ran() != 0 {
			t.Fatalf("%d errands with two failures", h.ran())
		}
		agents.mu.Lock()
		agents.records["a-1"] = append(agents.records["a-1"], failed)
		agents.mu.Unlock()
		after(r, 30*time.Second)
		if h.ran() != 1 {
			t.Fatalf("%d errands after the third failure, want 1", h.ran())
		}
		e := agents.only(t)
		if e.Why != model.ErrandTripwire || e.Tripwire != model.TripRepeatedFailure {
			t.Errorf("the errand: %+v", e)
		}
		pkt := h.packetOf(1)
		for _, want := range []string{"A tripwire fired during its turn: the same tool call failed 3 times", "Bash: go test ./sync · failed ×3", "[tool] Bash: go test ./sync · failed"} {
			if !strings.Contains(pkt, want) {
				t.Errorf("the packet lacks %q:\n%s", want, pkt)
			}
		}
		if strings.Contains(pkt, "SECRET-OUTPUT") {
			t.Error("a tool's output reached the packet")
		}
		agents.mu.Lock()
		agents.records["a-1"] = append(agents.records["a-1"], failed, failed)
		agents.mu.Unlock()
		after(r, 15*time.Minute)
		if h.ran() != 1 {
			t.Errorf("%d errands for the same rule in the same turn, want 1", h.ran())
		}
	})
}

// Errands that fail, are stale or answer nothing record why in attn's
// words and write nothing.
func TestErrandOutcomes(t *testing.T) {
	for _, tt := range []struct {
		name    string
		answer  func(int) (harness.ErrandResult, error)
		refusal error
		state   model.ErrandState
		detail  string
	}{
		{name: "its turns spent", answer: func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{Subtype: "error_max_turns", Failed: true, Turns: 3, TokensIn: 30000}, nil
		}, state: model.ErrandFailed, detail: "its turns ran out before it answered"},
		{name: "its budget spent", answer: func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{Subtype: "error_max_budget_usd", Failed: true}, nil
		}, state: model.ErrandFailed, detail: "its budget ran out before it answered"},
		{name: "a broken schema", answer: func(int) (harness.ErrandResult, error) {
			return answered(`{"stands":"x"}`), nil
		}, state: model.ErrandFailed, detail: "its answer broke the card's schema"},
		{name: "no answer", answer: func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{Subtype: "success"}, nil
		}, state: model.ErrandFailed, detail: "it gave no answer"},
		{name: "a run that failed", answer: func(int) (harness.ErrandResult, error) {
			return harness.ErrandResult{}, errors.New("claude -p exited with status 3")
		}, state: model.ErrandFailed, detail: "claude -p exited with status 3"},
		{name: "written since", refusal: fmt.Errorf("%w: someone wrote it", state.ErrStale), state: model.ErrandStale,
			detail: "its card was written after its packet read it"},
		{name: "you wrote a field since", refusal: fmt.Errorf("%w: yours", state.ErrYours), state: model.ErrandStale,
			detail: "you wrote its card after its packet read it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				h.answer, agents.refusal = tt.answer, tt.refusal
				agents.set(agent("a-1", model.ActivityNeedsYou, 1))
				r := startRunner(t, agents, h)
				after(r, 2*time.Minute)
				e := agents.only(t)
				if e.State != tt.state || !strings.HasPrefix(e.Detail, tt.detail) || len(e.Wrote) != 0 || len(agents.writes) != 0 {
					t.Errorf("the errand: %+v, writes %+v", e, agents.writes)
				}
			})
		})
	}
}

// An errand of an agent you open just after attn lost sight of it is told what the
// agent did, and its answer taken by the same: what it needs of you is written
// while it counts as waiting.
func TestErrandOfAnAgentLostSightOf(t *testing.T) {
	for _, tt := range []struct {
		name string
		lost model.Lost
		says string
		want *string
	}{
		{"waiting on you a moment ago", model.Lost{Was: model.StateNeedsYou, Because: model.BecauseApproval}, "- it needs the person now", new("a review")},
		{"running a moment ago", model.Lost{Was: model.StateRunning}, "- it doesn't need the person now", new("")},
		{"for long", model.Lost{Was: model.StateNeedsYou, Because: model.BecauseApproval, Long: true}, "- attn can't tell whether it needs the person now", nil},
		{"never seen", model.Lost{}, "- attn can't tell whether it needs the person now", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				a := agent("a-1", model.ActivityUnknown, 1)
				a.Agent.State, a.Agent.Lost = model.StateUnknown, &tt.lost
				agents.cards["a-1"] = model.Card{Needs: field("an answer", model.AuthorChief)}
				agents.set(a)
				r := startRunner(t, agents, h)
				synctest.Wait()
				r.Opened("a-1")
				synctest.Wait()
				if e := agents.only(t); e.State != model.ErrandDone || len(agents.writes) != 1 {
					t.Fatalf("the errand: %+v, writes %+v", e, agents.writes)
				}
				if pkt := h.packetOf(1); !strings.Contains(pkt, tt.says) {
					t.Errorf("the packet doesn't say %q:\n%s", tt.says, pkt)
				}
				if got := agents.writes[0].Needs; !reflect.DeepEqual(got, tt.want) {
					t.Errorf("needs from you written as %v, want %v", got, tt.want)
				}
			})
		})
	}
}

// An answer that breaks the schema leaves none of its words in the
// errand's record or attn's log, since the validator quotes what it
// refuses.
func TestErrandBrokenAnswerKeepsNoText(t *testing.T) {
	const planted = "ZQXPLANTEDZQX"
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.answer = func(int) (harness.ErrandResult, error) {
			return answered(`{"stands":"` + planted + strings.Repeat("y", 250) + `","next_step":"","needs":"","decisions":[],"goal":"",` +
				`"health":{"verdict":"fine","why":""}}`), nil
		}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		e := agents.only(t)
		if e.State != model.ErrandFailed || e.Detail != "its answer broke the card's schema: where it stands doesn't keep to it" {
			t.Errorf("the errand: %+v", e)
		}
		if logs := r.logs.String(); !strings.Contains(logs, "an errand failed") || strings.Contains(logs, planted) {
			t.Errorf("the log holds the answer's words, or not the failure:\n%s", logs)
		}
	})
}

// A tripwire due during a turn while a limit holds errands back starts
// nothing until the limit lifts, then starts in the same turn.
func TestErrandTripwireWithinTheCaps(t *testing.T) {
	failed := model.Record{Kind: model.RecordTool, At: time.Now(), Tool: &model.ToolCall{Name: "Bash", Input: "go test ./sync",
		Result: &model.ToolResult{Error: true, Lines: 1}}}
	for _, tt := range []struct {
		name string
		// set makes the limit hold before the runner starts, hold once it
		// runs; lift lifts it.
		set  func(*fakeAgents, *errandHarness)
		hold func(runner)
		lift func(runner)
	}{
		{
			name: "two errands running",
			set: func(agents *fakeAgents, h *errandHarness) {
				h.hold = true
				agents.agents = append(agents.agents, agent("b-1", model.ActivityNeedsYou, 1), agent("b-2", model.ActivityNeedsYou, 1))
			},
			hold: func(r runner) { after(r, 2*time.Minute) },
			lift: func(r runner) {
				r.h.release <- struct{}{}
				synctest.Wait()
			},
		},
		{
			name: "the pause",
			set: func(agents *fakeAgents, _ *errandHarness) {
				agents.usage = model.Usage{Accounts: []model.AccountUsage{{Harness: "claude", Limits: limits(83, 0)}}}
			},
			lift: func(r runner) {
				r.agents.mu.Lock()
				r.agents.usage.Accounts[0].Limits = limits(40, 0)
				r.agents.mu.Unlock()
				after(r, time.Second)
			},
		},
		{
			name: "the day's errands spent",
			set: func(agents *fakeAgents, _ *errandHarness) {
				for i := range errandsADay {
					id := fmt.Sprintf("e-%012d", i)
					agents.errands[id] = model.Errand{ID: id, State: model.ErrandDone, StartedAt: time.Now()}
				}
			},
			lift: func(r runner) { after(r, 24*time.Hour) },
		},
		{
			name: "its last errand, another rule's, within 10 minutes",
			set: func(agents *fakeAgents, _ *errandHarness) {
				agents.last = []model.Errand{{Agent: "a-1", Through: 3, StartedAt: time.Now(), State: model.ErrandDone,
					Why: model.ErrandTripwire, Tripwire: model.TripLongTurn}}
			},
			lift: func(r runner) { after(r, 10*time.Minute) },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				agents.records["a-1"] = []model.Record{failed, failed}
				agents.agents = []state.ErrandAgent{agent("a-1", model.ActivityRunning, 3)}
				tt.set(agents, h)
				r := startRunner(t, agents, h)
				if tt.hold != nil {
					tt.hold(r)
				}
				agents.mu.Lock()
				agents.records["a-1"] = append(agents.records["a-1"], failed)
				agents.mu.Unlock()
				after(r, 30*time.Second)
				if n := tripErrands(agents, "a-1"); n != 0 {
					t.Fatalf("%d tripwire errands while the cap holds, want none", n)
				}
				tt.lift(r)
				if n := tripErrands(agents, "a-1"); n != 1 {
					t.Errorf("%d tripwire errands once the cap lifted, want 1", n)
				}
				if h.hold {
					close(h.release)
					synctest.Wait()
				}
			})
		})
	}
}

// tripErrands counts the errands a tripwire started for agent id.
func tripErrands(agents *fakeAgents, id string) int {
	agents.mu.Lock()
	defer agents.mu.Unlock()
	n := 0
	for _, e := range agents.errands {
		if e.Agent == id && e.Why == model.ErrandTripwire && e.Tripwire == model.TripRepeatedFailure {
			n++
		}
	}
	return n
}

// The rule an errand judged in a turn stays tripped across a daemon
// restart; one judged in the agent's previous turn trips again.
func TestErrandTripwireAfterARestart(t *testing.T) {
	failed := model.Record{Kind: model.RecordTool, At: time.Now(), Tool: &model.ToolCall{Name: "Bash", Input: "go test ./sync",
		Result: &model.ToolResult{Error: true, Lines: 1}}}
	for _, tt := range []struct {
		name    string
		judged  time.Duration // when its last errand began, from the turn's start
		errands int
	}{
		{"judged in this turn", time.Minute, 0},
		{"judged in the turn before", -time.Minute, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				agents, h := newFakeAgents(), newErrandHarness()
				a := agent("a-1", model.ActivityRunning, 3)
				a.Agent.Since = time.Now().Add(-30 * time.Minute)
				agents.last = []model.Errand{{Agent: "a-1", Through: 3, StartedAt: a.Agent.Since.Add(tt.judged), State: model.ErrandDone,
					Why: model.ErrandTripwire, Tripwire: model.TripRepeatedFailure}}
				agents.records["a-1"] = []model.Record{failed, failed, failed}
				agents.set(a)
				r := startRunner(t, agents, h)
				after(r, time.Second)
				if n := tripErrands(agents, "a-1"); n != tt.errands {
					t.Errorf("%d tripwire errands, want %d", n, tt.errands)
				}
			})
		})
	}
}

// The tripwires read off the runner's goroutine: an agent whose transcript
// doesn't answer holds up no errand, and an opened agent's starts at once.
func TestErrandTripwiresHoldNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.hung["a-1"] = true
		agents.set(agent("a-1", model.ActivityRunning, 3), agent("a-2", model.ActivityRunning, 5))
		r := startRunner(t, agents, h)
		synctest.Wait()
		r.Opened("a-2")
		synctest.Wait()
		if e := agents.only(t); h.ran() != 1 || e.Agent != "a-2" || e.Why != model.ErrandOpened {
			t.Errorf("an opened agent while a transcript hangs: %d run, %+v", h.ran(), e)
		}
	})
}

// An errand chief: off stopped didn't count: once the chief is back on,
// its agent's errand runs again without a new event, and a starting daemon
// treats one it finds the same way as one a daemon left running.
func TestErrandSkippedStandsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		h.hold = true
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		r.off.Store(true)
		after(r, time.Second)
		if e := agents.only(t); e.State != model.ErrandSkipped {
			t.Fatalf("the errand chief: off stopped: %+v", e)
		}
		r.off.Store(false)
		after(r, time.Second)
		if h.ran() != 2 {
			t.Errorf("%d errands once the chief was back on, want 2", h.ran())
		}
		close(h.release)
		synctest.Wait()
	})
	synctest.Test(t, func(t *testing.T) {
		agents, h := newFakeAgents(), newErrandHarness()
		agents.last = []model.Errand{{Agent: "a-1", Through: 1, StartedAt: time.Now().Add(-time.Minute), State: model.ErrandSkipped}}
		agents.set(agent("a-1", model.ActivityNeedsYou, 1))
		r := startRunner(t, agents, h)
		after(r, 2*time.Minute)
		if h.ran() != 1 {
			t.Errorf("%d errands after a skipped one, want 1", h.ran())
		}
	})
}

// homeIn returns an attn home in a test folder.
func homeIn(t *testing.T) home.Home { return home.Home{Path: t.TempDir()} }

type cursorAgents struct {
	*fakeAgents
	mu      sync.Mutex
	queries []model.TranscriptQuery
	pages   []model.Transcript
}

func (c *cursorAgents) Transcript(_ context.Context, _ string, q model.TranscriptQuery) (model.Transcript, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, q)
	if len(c.pages) == 0 {
		return model.Transcript{}, nil
	}
	p := c.pages[0]
	c.pages = c.pages[1:]
	return p, nil
}

func TestCheckTripwiresIncrementalCursor(t *testing.T) {
	t0 := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	fa := &fakeAgents{cards: map[string]model.Card{}, records: map[string][]model.Record{}, hung: map[string]bool{}}
	ca := &cursorAgents{
		fakeAgents: fa,
		pages: []model.Transcript{
			// First check: initial page returns 2 failed Bash calls with End cursor "c2".
			{
				Agent: "a-1", SessionID: "s-1", End: "c2",
				Records: []model.Record{
					{ID: "r1", At: t0.Add(1 * time.Second), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./...", Result: &model.ToolResult{Error: true}}},
					{ID: "r2", At: t0.Add(2 * time.Second), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./...", Result: &model.ToolResult{Error: true}}},
				},
			},
			// Second check: incremental After="c2" returns 1 pending Bash call at "c3".
			{
				Agent: "a-1", SessionID: "s-1", End: "c3",
				Records: []model.Record{
					{ID: "r3", At: t0.Add(35 * time.Second), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./..."}},
				},
			},
			// Third check: incremental After="c3" updates r3 with Error=true -> trips repeatedFailure!
			{
				Agent: "a-1", SessionID: "s-1", End: "c3",
				Updates: []model.Record{
					{ID: "r3", At: t0.Add(35 * time.Second), Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./...", Result: &model.ToolResult{Error: true}}},
				},
			},
		},
	}
	e := NewErrands(ErrandsOptions{Agents: ca, Now: func() time.Time { return t0 }})
	agent := state.ErrandAgent{Agent: model.Agent{ID: "a-1", Harness: model.HarnessClaude, SessionID: "s-1", Activity: model.ActivityRunning, Since: t0}}
	e.track([]state.ErrandAgent{agent}, t0)

	// Check 1: full read (After == "")
	e.mu.Lock()
	turns := e.turnsToRead([]state.ErrandAgent{agent}, t0.Add(tripEvery))
	e.mu.Unlock()
	if e.checkTripwires(t.Context(), turns, t0.Add(tripEvery)) {
		t.Fatal("tripped on 2 failures, want 3")
	}
	// Check 2: incremental After="c2"
	e.mu.Lock()
	turns = e.turnsToRead([]state.ErrandAgent{agent}, t0.Add(2*tripEvery))
	e.mu.Unlock()
	if e.checkTripwires(t.Context(), turns, t0.Add(2*tripEvery)) {
		t.Fatal("tripped before r3 failed")
	}
	// Check 3: incremental After="c3" applies Update to r3 and fires tripwire
	e.mu.Lock()
	turns = e.turnsToRead([]state.ErrandAgent{agent}, t0.Add(3*tripEvery))
	e.mu.Unlock()
	if !e.checkTripwires(t.Context(), turns, t0.Add(3*tripEvery)) {
		t.Fatal("expected repeatedFailure tripwire to fire after incremental update")
	}
	if len(ca.queries) != 3 || ca.queries[0].After != "" || ca.queries[1].After != "c2" || ca.queries[2].After != "c3" {
		t.Errorf("queries = %+v, want After '', 'c2', 'c3'", ca.queries)
	}
}
