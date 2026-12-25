package local

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

var (
	newsWalks = flag.Int("news.walks", 60, "how many random walks TestNewsAtRandom makes")
	newsSeed  = flag.Uint64("news.seed", 1, "the seed of TestNewsAtRandom's walks")
	newsTrace = flag.String("news.trace", "", "a file TestNewsAtRandom writes each step of its walks to, to compare two versions of attn by")
)

// Random walks of one Claude agent through a real node, state and errand runner,
// with daemons that start anew on the same attn.db. After each step:
//
//   - the agent is unread exactly if what it does changed, as two looks of one
//     daemon show it, since you last looked: unknown counts as any other, so that
//     losing sight of it is news however it goes on;
//   - an errand begins for each piece of news that is due one, and as soon as it is
//     (errandDue), so none is missing; none begins earlier, nor twice for the same;
//   - the agent is in one of the board's two counts wherever attn knew it to wait
//     on you, or doesn't know what it did.
func TestNewsAtRandom(t *testing.T) {
	var trace strings.Builder
	met := map[string]int{}
	for seed := range *newsWalks {
		synctest.Test(t, func(t *testing.T) {
			w := newNewsWalk(t, uint64(seed), met)
			for range 45 {
				w.step()
				if t.Failed() {
					t.Fatalf("walk %d of seed %d:\n%s", seed, *newsSeed, strings.Join(w.trail[max(0, len(w.trail)-40):], "\n"))
				}
			}
			w.stop()
			fmt.Fprintf(&trace, "walk %d\n%s\n", seed, strings.Join(w.trail, "\n"))
		})
	}
	t.Logf("%d walks: %v", *newsWalks, met)
	for _, what := range []string{metUnknown, metFailing, metQuiet, metStart, metStartUnknown, metStartFailing, metErrand, metRead} {
		if met[what] == 0 {
			t.Errorf("no walk met: %s", what)
		}
	}
	if *newsTrace != "" {
		if err := os.WriteFile(*newsTrace, []byte(trace.String()), 0o600); err != nil {
			t.Error(err)
		}
	}
}

// A gap in what attn sees of an agent that waits on you brings one errand, once
// attn can tell again, and none while it can't, for however long. Nor do the first
// looks of a daemon that can't tell: they write no event, so that the agent is
// only counted, and is news as attn can tell again.
func TestAGapsErrand(t *testing.T) {
	for _, start := range []bool{false, true} {
		t.Run(fmt.Sprintf("a daemon's start %v", start), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newNewsWalk(t, 0, map[string]int{})
				w.passes(5 * time.Minute)
				w.reads()
				w.passes(15 * time.Minute) // past the time between two errands
				if w.errands != 1 {
					t.Fatalf("%d errands before the gap, want its turn's", w.errands)
				}
				w.listUnknown()
				if start {
					w.stop()
					w.starts()
				}
				w.passes(10 * time.Minute)
				if a, _ := w.agent(); a.State != model.StateUnknown || a.Unread == start || w.errands != 1 {
					t.Errorf("10 min on: %s, unread %v, %d errands; want unknown, unread %v, none more", a.State, a.Unread, w.errands, !start)
				}
				w.obs.setRuns(w.cur)
				w.passes(30 * time.Minute)
				if a, _ := w.agent(); a.State != model.StateNeedsYou || !a.Unread || w.errands != 2 {
					t.Errorf("told again: %s, unread %v, %d errands; want needs you, unread, one more", a.State, a.Unread, w.errands)
				}
				w.stop()
			})
		})
	}
}

// What the walks must meet.
const (
	metUnknown      = "listed as unknown"
	metFailing      = "looks failing for long"
	metQuiet        = "quiet hooks"
	metStart        = "a daemon's start"
	metStartUnknown = "a start whose first look can't tell"
	metStartFailing = "a start whose first looks fail"
	metErrand       = "errands"
	metRead         = "news read"
)

type newsWalk struct {
	t     *testing.T
	rnd   *rand.Rand
	db    store.Store
	obs   *fakeObserver
	cur   node.Run // what Claude's record says of the agent
	hooks int
	met   map[string]int
	began time.Time
	trail []string
	// told is locked for a moment by the walk before it lets anything else run, and
	// by the errands' runner before it reads or changes what is here: a bubble puts
	// the two in order, but tells the race detector nothing of it.
	told sync.Mutex

	// The daemon running.
	n    *Node
	st   *state.State
	runs *chief.Errands
	stop func()

	// news is main's rule, as this test has it: last is what the last look that
	// this daemon took showed, and unread whether that changed since you looked.
	last   newsDoes
	looked bool
	unread bool
	tried  bool // it has looked, though that may have failed
	// logged is what the newest event says it does, and through the newest news an
	// errand read up to.
	logged  newsDoes
	through int64
	errands int
	// owed says that no errand has read the newest news, and opened that you opened
	// the agent since; heardAt is when this daemon's runner heard of that news, and
	// ranAt when the last errand began.
	owed, opened   bool
	heardAt, ranAt time.Time
	// lost is since when the agent is unknown, or this daemon's start if that is
	// later; known what this daemon last saw it do.
	lost        time.Time
	known       model.Activity
	quiet, fail bool
}

type newsDoes struct {
	activity   model.Activity
	because    model.Because
	background bool
}

// newNewsWalk is a walk whose daemon has begun, its agent's turn done.
func newNewsWalk(t *testing.T, seed uint64, met map[string]int) *newsWalk {
	t.Helper()
	w := &newsWalk{t: t, rnd: rand.New(rand.NewPCG(*newsSeed, seed)), db: sqlitetest.Open(t), met: met, began: time.Now()}
	w.obs = withHooks(t, &fakeObserver{runs: []node.Run{idleRunAt(time.Now())}})
	w.set(idleRunAt(time.Now()))
	w.starts()
	return w
}

func (w *newsWalk) say(f string, args ...any) {
	w.trail = append(w.trail, fmt.Sprintf("%7.1f ", time.Since(w.began).Seconds())+fmt.Sprintf(f, args...))
}

// starts starts a daemon: a node, the state on the attn.db there is, and the
// errands' runner.
func (w *newsWalk) starts() {
	w.t.Helper()
	ctx, cancel := context.WithCancel(w.t.Context())
	w.n = newNode(w.obs, Options{Host: "test-mac", Log: slog.New(slog.DiscardHandler)})
	st, err := state.New(state.Options{Start: time.Now(), NodeID: "local", Harnesses: w.n.Info().Harnesses, Store: w.db, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		w.t.Fatal(err)
	}
	w.st = st
	desk := chief.New(chief.Options{
		Home: home.Home{Path: w.t.TempDir()}, Attn: "/opt/attn/bin/attn",
		Harness: func(string) (harness.Harness, bool) { return newsHarness{w.obs.claudeAdapter()}, true },
		Setting: func() model.ChiefSetting { return model.ChiefSetting{Errands: model.ErrandKinds{Cards: true}} },
	})
	w.runs = chief.NewErrands(chief.ErrandsOptions{Desk: desk, Agents: newsAgents{w}, Log: slog.New(slog.DiscardHandler)})
	ran, errands := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ran)
		if err := w.n.Run(ctx); !errors.Is(err, context.Canceled) {
			w.t.Errorf("Run = %v", err)
		}
	}()
	go func() {
		defer close(errands)
		w.runs.Run(ctx)
	}()
	w.stop = func() {
		w.settle()
		cancel()
		<-ran
		<-errands
	}
	w.looked, w.tried, w.known, w.lost = false, false, "", time.Now()
	w.opened, w.heardAt = false, time.Now()
	w.sync()
}

// settle puts what the walk or the errands' runner did before it in order with what
// the other does after.
func (w *newsWalk) settle() {
	w.told.Lock()
	defer w.told.Unlock()
}

// sync has the daemon take the node's snapshot, as it does at each change, and
// checks what it makes of it.
func (w *newsWalk) sync() {
	w.t.Helper()
	w.settle()
	synctest.Wait()
	now, snap := time.Now(), w.n.Snapshot()
	w.st.Apply(snap, now)
	w.st.Expire(now)
	w.expect(snap)
	w.check()
	w.settle()
	w.runs.Kick()
	synctest.Wait()
	if a, _ := w.agent(); w.errandDue(a) {
		w.t.Errorf("no errand began, though one was due: news heard at %s, the last errand at %s", w.heardAt.Format(time.TimeOnly), w.ranAt.Format(time.TimeOnly))
	}
}

// errandDue reports whether an errand is due for a, by main's rule: there is news
// that none has read, and either you opened a since, or a needs you and nothing new
// has come for 90 s; and 10 min have passed since the last one began.
func (w *newsWalk) errandDue(a model.Agent) bool {
	const quiet, every = 90 * time.Second, 10 * time.Minute
	now := time.Now()
	turn := a.State == model.StateNeedsYou && now.Sub(w.heardAt) >= quiet
	return w.owed && (w.opened || turn) && (w.ranAt.IsZero() || now.Sub(w.ranAt) >= every)
}

// expect notes what snap shows by main's rule.
func (w *newsWalk) expect(snap node.Snapshot) {
	h := snap.Health.Harness("claude")
	w.tried = w.tried || h.Stale || !h.LastSuccess.IsZero()
	if h.Stale || h.LastSuccess.IsZero() {
		w.count(metFailing, &w.fail, h.Stale)
		return
	}
	w.fail = false
	if len(snap.Runs) != 1 {
		w.t.Fatalf("%d runs, want 1", len(snap.Runs))
	}
	r := snap.Runs[0]
	w.count(metQuiet, &w.quiet, strings.HasPrefix(r.Detail, "unknown: no hook events"))
	does := newsDoes{r.Activity, r.Because, r.Background}
	isNew := w.logged.activity == ""
	switch {
	case isNew, w.looked && does != w.last:
		w.unread, w.logged = true, does
		w.owed, w.heardAt = true, time.Now()
	case !w.looked && does.activity == model.ActivityUnknown:
		w.met[metStartUnknown]++
	}
	w.last, w.looked = does, true
}

// count counts what once, as is comes to be true.
func (w *newsWalk) count(what string, was *bool, is bool) {
	if is && !*was {
		w.met[what]++
	}
	*was = is
}

func (w *newsWalk) agent() (model.Agent, bool) {
	w.t.Helper()
	d, err := w.st.Agent(state.AgentID("local", runKey))
	return d.Agent, err == nil
}

func (w *newsWalk) check() {
	w.t.Helper()
	a, ok := w.agent()
	if !ok {
		return // no look has shown it yet
	}
	w.say("%s, %s, unread %v", a.State, a.Because, a.Unread)
	if a.Unread != w.unread {
		w.t.Errorf("unread %v, want %v", a.Unread, w.unread)
	}
	w.checkCounts(a)
}

// checkCounts checks the board's two counts, of which the agent is the only one.
func (w *newsWalk) checkCounts(a model.Agent) {
	w.t.Helper()
	var want model.Attention
	if a.State != model.StateUnknown {
		w.known, w.lost = a.Activity, time.Time{}
		if a.State == model.StateNeedsYou {
			want.NeedsYou = 1
		}
	} else {
		if w.lost.IsZero() {
			w.lost = time.Now()
		}
		long := time.Since(w.lost) >= model.LostAfter
		waits := w.known == model.ActivityNeedsYou || w.known == "" && w.logged.activity == model.ActivityNeedsYou
		works := w.known == model.ActivityRunning || w.known == "" && w.logged.activity == model.ActivityRunning && !w.tried
		switch {
		case long || !waits && !works:
			want.Unknown = 1
		case waits:
			want.NeedsYou = 1
		}
	}
	if got := w.st.Board("").Attends(); got != want {
		w.t.Errorf("counted as %+v, want %+v", got, want)
	}
}

// passes lets d pass, the daemon taking what the node has every second.
func (w *newsWalk) passes(d time.Duration) {
	w.t.Helper()
	for ; d > 0 && !w.t.Failed(); d -= time.Second {
		w.settle()
		time.Sleep(min(d, time.Second))
		w.sync()
	}
}

// set has Claude record r, at times without saying since when.
func (w *newsWalk) set(r node.Run) {
	if w.rnd.IntN(6) == 0 {
		r.ChangedAt = time.Time{}
	}
	w.cur = r
	w.obs.setRuns(r)
}

// hook has a hook of Claude's come, or be lost, as at times.
func (w *newsWalk) hook(event string, comes float64, subagent bool) {
	if w.rnd.Float64() > comes {
		w.say("its %s hook is lost", event)
		return
	}
	w.hooks++
	e := hookEvent(fmt.Sprintf("%08x", 0x10000000+w.hooks*7919), event, time.Now())
	e.Tool, e.Subagent = "Bash", subagent
	if event == claude.HookPermissionRequest {
		e.Wants = fmt.Sprint("command ", w.hooks)
	}
	w.n.Ingest(e)
}

func (w *newsWalk) step() {
	w.t.Helper()
	either := func() bool { return w.rnd.IntN(2) == 0 }
	switch k := w.rnd.IntN(21); {
	case k < 4:
		w.say("you prompt it")
		w.set(busyRun(time.Now()))
		w.hook(claude.HookUserPromptSubmit, 0.5, false)
	case k < 6:
		w.say("it asks")
		w.set(waitingRun(time.Now(), model.BecauseApproval, "permission prompt"))
		w.hook(claude.HookPermissionRequest, 0.95, either())
	case k < 8:
		w.say("it asks, and no hook tells")
		w.set(waitingRun(time.Now(), model.BecauseApproval, "sandbox request"))
	case k < 10:
		w.say("its tool ran")
		w.hook(claude.HookPostToolUse, 0.8, either())
		if either() {
			w.set(busyRun(time.Now()))
		}
	case k < 12:
		w.say("its turn ends")
		w.set(idleRunAt(time.Now()))
		w.hook(claude.HookStop, 0.6, false)
	case k < 14:
		w.say("listed as unknown")
		w.met[metUnknown]++
		w.listUnknown()
		w.passes(time.Duration(1+w.rnd.IntN(60)) * time.Second)
		w.obs.setRuns(w.cur)
	case k < 16:
		failing := 1 + w.rnd.IntN(5)
		w.say("%d looks fail", failing)
		w.failing(failing)
	case k < 18:
		w.say("the daemon starts anew")
		w.met[metStart]++
		w.stop()
		if either() {
			w.set([]node.Run{busyRun(time.Now()), idleRunAt(time.Now()), waitingRun(time.Now(), model.BecauseApproval, "permission prompt")}[w.rnd.IntN(3)])
			w.say("%s, %s meanwhile", w.cur.Activity, w.cur.Because)
		}
		switch w.rnd.IntN(4) {
		case 0:
			w.listUnknown()
		case 1:
			w.met[metStartFailing]++
			w.failing(1 + w.rnd.IntN(4))
		}
		w.starts()
		w.passes(time.Duration(w.rnd.IntN(20)) * time.Second)
		w.obs.setRuns(w.cur)
	case k < 20:
		if a, ok := w.agent(); ok && a.Unread {
			w.reads()
		}
	default:
		w.say("you prompt it, and its hooks go quiet")
		w.set(idleRunAt(time.Now()))
		w.passes(20 * time.Second)
		w.set(busyRun(time.Now()))
		w.passes(time.Duration(w.rnd.IntN(70)) * time.Second)
	}
	w.passes(time.Duration(w.rnd.IntN(8)) * time.Second)
	if w.rnd.IntN(4) == 0 {
		w.passes(time.Duration(w.rnd.IntN(150)) * time.Second)
	}
}

// listUnknown has Claude list the agent with a status attn doesn't know.
func (w *newsWalk) listUnknown() {
	r := w.cur
	r.Activity, r.Because, r.Detail = model.ActivityUnknown, "", "unknown: state x"
	w.obs.setRuns(r)
}

func (w *newsWalk) failing(looks int) {
	for range looks {
		w.obs.fail(errors.New("claude agents: exit status 1"))
	}
}

// reads has you read the agent, or open it first, for which an errand may run.
func (w *newsWalk) reads() {
	w.t.Helper()
	id := state.AgentID("local", runKey)
	if w.rnd.IntN(4) == 0 {
		w.say("you open it")
		w.opened = w.owed
		w.settle()
		w.runs.Opened(id)
		synctest.Wait() // an errand may begin at once
	}
	w.say("you read it")
	w.met[metRead]++
	w.hooks++
	if _, err := w.st.Act(id, model.ActionSeen, model.ActionRequest{}, fmt.Sprint("read-", w.hooks), time.Now()); err != nil {
		w.t.Fatal(err)
	}
	w.unread = false
}

// newsHarness is Claude, whose errands answer without running.
type newsHarness struct{ *claude.Adapter }

func (newsHarness) CanRunErrands() error { return nil }

func (newsHarness) Errand(context.Context, harness.ErrandSpec) (harness.ErrandResult, error) {
	return harness.ErrandResult{Subtype: "success", Turns: 1, Output: json.RawMessage(
		`{"stands":"tests pass","next_step":"","needs":"","decisions":[],"goal":"","health":{"verdict":"fine","why":""}}`)}, nil
}

// newsAgents is the walk's daemon as the errands' runner sees it: they write no
// card, so that the events are the agent's own.
type newsAgents struct{ w *newsWalk }

func (a newsAgents) ErrandAgents() []state.ErrandAgent              { return a.w.st.ErrandAgents() }
func (newsAgents) Card(string) (model.Card, error)                  { return model.Card{}, nil }
func (newsAgents) Events(string, int64) ([]model.AgentEvent, error) { return nil, nil }

func (newsAgents) Facts(context.Context, string, time.Time) (model.Facts, error) {
	return model.Facts{}, nil
}

func (newsAgents) Transcript(context.Context, string, model.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{}, nil
}

func (newsAgents) WriteCard(string, int64, model.CardPatch, string, int) ([]string, error) {
	return nil, nil
}

func (a newsAgents) RecordErrand(e model.Errand) error {
	a.w.settle()
	if e.State == model.ErrandRunning {
		w := a.w
		shown, _ := w.agent()
		w.say("an errand, %s, through %d", e.Why, e.Through)
		w.met[metErrand]++
		w.errands++
		if !w.errandDue(shown) {
			w.t.Errorf("an errand, %s, that isn't due, while the agent is %s", e.Why, shown.State)
		}
		if e.Through <= w.through {
			w.t.Errorf("an errand through %d, where one read through %d", e.Through, w.through)
		}
		w.through, w.owed, w.opened, w.ranAt = e.Through, false, false, time.Now()
	}
	return a.w.st.RecordErrand(e, time.Now())
}

func (a newsAgents) FailRunningErrands() ([]model.Errand, error) {
	return a.w.st.FailRunningErrands(time.Now())
}

func (a newsAgents) ErrandsSince(since time.Time) (model.ErrandsDay, error) {
	return a.w.st.ErrandsSince(since)
}

func (newsAgents) Usage() model.Usage          { return model.Usage{} }
func (newsAgents) Desk() (chief.DeskNow, bool) { return chief.DeskNow{}, false }
func (newsAgents) Projects() []string          { return nil }
