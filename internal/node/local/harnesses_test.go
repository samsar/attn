package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// plugin is a harness shaped like OpenCode: its hooks are a plugin in its
// own processes, so events match by session alone (Rules all false), its
// record keeps no wait on you, and it reports how its runs ended. Observe
// returns runs, or the next queued error. Take keeps a "tabs" report and
// routes a subagent's events to its root per parents.
type plugin struct {
	mu        sync.Mutex
	runs      []node.Run
	queue     []error
	exits     map[string]model.Exit
	stopped   map[string]time.Time
	parents   map[string]string
	shown     map[string]bool
	server    tree
	installed bool
	waiting   string
	unsure    string
	unseen    bool
	reports   int
	calls     int
}

const pluginID = "plugin"

func (*plugin) ID() string   { return pluginID }
func (*plugin) Name() string { return "Plugin" }

func (p *plugin) Observe(context.Context) (harness.Observation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.queue) > 0 {
		err := p.queue[0]
		p.queue = p.queue[1:]
		return harness.Observation{}, err
	}
	runs := make([]node.Run, len(p.runs))
	for i, r := range p.runs {
		r.Harness = pluginID
		runs[i] = r
	}
	exits := p.exits
	p.exits = nil
	return harness.Observation{Runs: runs, Path: "/opt/test/plugin", Exits: exits, Stopped: p.stopped, Unseen: p.unseen}, nil
}

func (*plugin) Launch(node.RunSpec) (harness.Command, error) {
	return harness.Command{}, fmt.Errorf("%w: not yet", node.ErrCantStart)
}
func (*plugin) Matches([]string) bool { return false }

func (*plugin) Interpret(e model.HookEvent) harness.Signal {
	switch e.Event {
	case "started":
		return harness.Signal{Event: harness.EventPrompt, Activity: model.ActivityRunning, Detail: "busy"}
	case "succeeded":
		if e.Subagent {
			return harness.Signal{}
		}
		return harness.Signal{Event: harness.EventTurnEnd, Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	case "asked":
		return harness.Signal{
			Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "approve bash: ls",
			Pending: model.Pending{ID: "r-" + e.ID, Kind: model.PendingApproval, Tool: "bash", Wants: "ls", Since: e.At},
		}
	case "replied":
		return harness.Signal{Activity: model.ActivityRunning, Detail: "busy"}
	}
	return harness.Signal{}
}

func (p *plugin) HooksInstalled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.installed
}

func (p *plugin) HooksWaiting() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.waiting
}

func (p *plugin) HooksUnsure() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.unsure
}

func (*plugin) Recheck(string)       {}
func (*plugin) Rules() harness.Rules { return harness.Rules{} }

func (p *plugin) Take(e model.HookEvent) (model.HookEvent, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.Event == "tabs" {
		p.reports++
		return e, false
	}
	if root, ok := p.parents[e.SessionID]; ok {
		e.SessionID, e.Subagent = root, true
	}
	return e, true
}

func (p *plugin) Shows(session string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.shown[session] || slices.ContainsFunc(p.runs, func(r node.Run) bool { return r.Conversation.SessionID == session })
}

func (p *plugin) Reporting() model.Reporting {
	p.mu.Lock()
	defer p.mu.Unlock()
	return model.Reporting{Servers: 1, TUIs: p.reports}
}

func (p *plugin) set(runs ...node.Run) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = runs
}

func (p *plugin) fail(errs ...error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = append(p.queue, errs...)
}

func (p *plugin) ended(exits map[string]model.Exit) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.exits = exits
}

func (p *plugin) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *plugin) Server(string) (int, time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.server.pid, p.server.start, p.server.pid > 0
}

func (p *plugin) serve(server tree) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.server = server
}

var (
	_ harness.Hooked   = (*plugin)(nil)
	_ harness.Reported = (*plugin)(nil)
	_ harness.Served   = (*plugin)(nil)
)

// pluginRun is a plugin session with no process of its own, shown in the
// TUI pane (pid 900).
func pluginRun(session string, activity model.Activity, because model.Because, changedAt time.Time) node.Run {
	return node.Run{
		Key: "plugin:" + session, Kind: model.KindInteractive, Cwd: "/Users/test/projects/proj-1",
		Pane:         node.Pane{Key: "pid:900:1000000", PID: 900, StartedAt: time.UnixMicro(1000000)},
		Conversation: node.Conversation{SessionID: session, Title: "proj-1 task"},
		Activity:     activity, Because: because, ChangedAt: changedAt,
	}
}

// pluginEvent is an event of session sent from the plugin's server, so
// its ancestry belongs to no run.
func pluginEvent(id, event, session string, at time.Time) model.HookEvent {
	return model.HookEvent{V: 1, ID: id, At: at, Event: event, SessionID: session, Harness: pluginID, Ancestry: []string{runKey, shellKey}}
}

// startTwo runs a node over Claude's fake and p, in that order.
func startTwo(t *testing.T, obs *fakeObserver, p *plugin, opts Options) *Node {
	t.Helper()
	return startBeside(t, obs, p, opts)
}

// startBeside runs a node over Claude's fake and h, in that order.
func startBeside(t *testing.T, obs *fakeObserver, h harness.Harness, opts Options) *Node {
	t.Helper()
	opts.Host = "test-mac"
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	n := New(harness.NewRegistry(obs, h), opts)
	if opts.Served != nil {
		n.SetTakes(n.Info().HarnessIDs())
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
	return n
}

func runOf(t *testing.T, s node.Snapshot, key string) node.Run {
	t.Helper()
	for _, r := range s.Runs {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no run %s in %+v", key, s.Runs)
	return node.Run{}
}

// A failing harness's runs go unknown and its view stale, leaving the
// other's runs and health as they are; Info lists both.
func TestTwoHarnessesEachWithItsOwnHealth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{idleRunAt(t0)}}
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0)}}
		n := startTwo(t, obs, p, Options{})
		if info := n.Info(); len(info.Harnesses) != 2 || info.Harnesses[0].ID != claude.ID || info.Harnesses[1].ID != pluginID ||
			strings.Join(info.Harnesses[1].Capabilities, ",") != "hooks,served" {
			t.Fatalf("Info = %+v", info.Harnesses)
		}

		p.fail(errors.New("opencode.db is locked"), errors.New("opencode.db is locked"), errors.New("opencode.db is locked"), errors.New("opencode.db is locked"))
		for range 4 {
			time.Sleep(idleInterval)
			synctest.Wait()
		}
		s := n.Snapshot()
		if h := s.Health.Harness(pluginID); !h.Stale || h.ConsecutiveFailures < 3 || h.LastError != "opencode.db is locked" {
			t.Errorf("the plugin's health: %+v", h)
		}
		if r := runOf(t, s, "plugin:s1"); r.Activity != model.ActivityUnknown || r.Detail != "unknown: opencode.db is locked" {
			t.Errorf("the plugin's run: %+v", r)
		}
		if h := s.Health.Harness(claude.ID); h.Stale || h.ConsecutiveFailures != 0 {
			t.Errorf("Claude's health: %+v", h)
		}
		if r := runOf(t, s, runKey); r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseTurnDone {
			t.Errorf("Claude's run, through the plugin's failures: %+v", r)
		}

		obs.fail(errors.New("boom"), errors.New("boom"), errors.New("boom"), errors.New("boom"))
		for range 4 {
			time.Sleep(idleInterval)
			synctest.Wait()
		}
		s = n.Snapshot()
		if r := runOf(t, s, runKey); r.Activity != model.ActivityUnknown {
			t.Errorf("Claude's run, its poll failing: %+v", r)
		}
		if r := runOf(t, s, "plugin:s1"); r.Activity != model.ActivityNeedsYou || s.Health.Harness(pluginID).Stale {
			t.Errorf("the plugin's run, Claude's poll failing: %+v", r)
		}
	})
}

// An event goes to the harness it names, matched by session alone when
// its hooks don't run in its runs' processes, whatever the ancestry says.
// An event naming no harness is Claude's. Each harness counts its own.
func TestEventsGoToTheirHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{runs: []node.Run{busyRun(t0)}}
		p := &plugin{runs: []node.Run{pluginRun("p1", model.ActivityRunning, "", t0)}}
		n := startTwo(t, obs, p, Options{})

		n.Ingest(pluginEvent("e1", "asked", "p1", t0.Add(time.Second)))
		n.Ingest(hookEvent("e2", claude.HookStop, t0.Add(time.Second)))
		s := n.Snapshot()
		if r := runOf(t, s, "plugin:p1"); r.Because != model.BecauseApproval || r.Pending.Wants != "ls" || r.By != node.ByHook {
			t.Errorf("the plugin's run: %+v", r)
		}
		if r := runOf(t, s, runKey); r.Because != model.BecauseTurnDone {
			t.Errorf("Claude's run: %+v", r)
		}
		if c, pl := s.Health.Harness(claude.ID).Hooks, s.Health.Harness(pluginID).Hooks; c.Events != 1 || pl.Events != 1 {
			t.Errorf("events counted: Claude's %d, the plugin's %d", c.Events, pl.Events)
		}

		// An unknown harness: counted nowhere.
		n.Ingest(model.HookEvent{V: 1, ID: "e3", At: t0, Event: "asked", SessionID: "p1", Harness: "codex"})
		if c, pl := n.Snapshot().Health.Harness(claude.ID).Hooks, n.Snapshot().Health.Harness(pluginID).Hooks; c.Events != 1 || pl.Events != 1 {
			t.Errorf("an event of a harness the node doesn't run was counted: %+v, %+v", c, pl)
		}
	})
}

// Spool lines from older hooks, which named no harness, are Claude's.
func TestASpoolLineNamingNoHarnessIsClaudes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		spool := filepath.Join(t.TempDir(), "hooks.jsonl")
		if err := (hook.Spool{Path: spool}).Append(hookEvent("e1", claude.HookStop, t0.Add(time.Second))); err != nil {
			t.Fatal(err)
		}
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startTwo(t, &fakeObserver{runs: []node.Run{busyRun(t0)}}, p, Options{Spool: spool})
		s := n.Snapshot()
		if r := runOf(t, s, runKey); r.Because != model.BecauseTurnDone {
			t.Errorf("Claude's run: %+v", r)
		}
		if h := s.Health.Harness(claude.ID).Hooks; h.Events != 1 || h.FromSpool != 1 {
			t.Errorf("Claude's hooks: %+v", h)
		}
	})
}

// For a harness whose record keeps no wait on you, an ask stands however
// long the poll shows its turn running. Claude's 3 s rule doesn't apply.
func TestAnAskStandsUntilItsReplyTheTurnsEndOrANewerRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		key := "plugin:s1"
		ask := func(id string) {
			t.Helper()
			n.Ingest(pluginEvent(id, "asked", "s1", time.Now()))
			for range 3 {
				time.Sleep(idleInterval)
				synctest.Wait()
			}
			if r := runOf(t, n.Snapshot(), key); r.Because != model.BecauseApproval {
				t.Fatalf("45 s after the ask, the turn's record unchanged: %+v", r)
			}
		}

		ask("a1")
		n.Ingest(pluginEvent("r1", "replied", "s1", time.Now()))
		if r := runOf(t, n.Snapshot(), key); r.Activity != model.ActivityRunning {
			t.Errorf("after its reply: %+v", r)
		}

		ask("a2")
		n.Ingest(pluginEvent("t1", "succeeded", "s1", time.Now()))
		if r := runOf(t, n.Snapshot(), key); r.Because != model.BecauseTurnDone {
			t.Errorf("after the turn's end: %+v", r)
		}

		p.set(pluginRun("s1", model.ActivityRunning, "", time.Now()))
		poll(t, n)
		ask("a3")
		p.set(pluginRun("s1", model.ActivityNeedsYou, model.BecauseError, time.Now()))
		poll(t, n)
		if r := runOf(t, n.Snapshot(), key); r.Because != model.BecauseError {
			t.Errorf("after a newer record: %+v", r)
		}
	})
}

func TestASubagentsAskLandsOnItsRoot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("root", model.ActivityRunning, "", t0)}, parents: map[string]string{"child": "root"}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		n.Ingest(pluginEvent("e1", "asked", "child", t0.Add(time.Second)))
		if r := runOf(t, n.Snapshot(), "plugin:root"); r.Because != model.BecauseApproval {
			t.Errorf("the root's run: %+v", r)
		}
		// The subagent's turn ending doesn't end its root's.
		n.Ingest(pluginEvent("e2", "succeeded", "child", t0.Add(2*time.Second)))
		if r := runOf(t, n.Snapshot(), "plugin:root"); r.Because != model.BecauseApproval {
			t.Errorf("after the subagent's turn: %+v", r)
		}
	})
}

// With the plugin installed, a run the poll shows starting a turn goes
// unknown after 30 s with no plugin event, as with Claude's quiet hooks.
func TestQuietPluginsMakeAClaimedRunUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{installed: true, runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0)}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		p.set(pluginRun("s1", model.ActivityRunning, "", time.Now()))
		poll(t, n)
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning {
			t.Fatalf("as the turn began: %+v", r)
		}
		time.Sleep(hookDue + time.Second)
		synctest.Wait()
		s := n.Snapshot()
		if r := runOf(t, s, "plugin:s1"); r.Activity != model.ActivityUnknown || !strings.HasPrefix(r.Detail, "unknown: no hook events") {
			t.Errorf("30 s on, no event heard: %+v", r)
		}
		if q := s.Health.Harness(pluginID).Hooks.Quiet; q != 1 {
			t.Errorf("quiet = %d, want 1", q)
		}
	})
}

// A harness that has attn's hooks but waits for you to approve them says so in
// the node's health, which calls them installed only once it runs them.
func TestHooksWaitingForYou(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plugin{waiting: "approve them in plugin"}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		if h := n.Snapshot().Health.Harness(pluginID).Hooks; h.Installed || h.Waiting != "approve them in plugin" {
			t.Errorf("waiting: %+v", h)
		}
		p.mu.Lock()
		p.waiting, p.unsure = "", "plugin didn't say"
		p.mu.Unlock()
		poll(t, n)
		if h := n.Snapshot().Health.Harness(pluginID).Hooks; h.Installed || h.Waiting != "" || h.Unsure != "plugin didn't say" {
			t.Errorf("unsure: %+v", h)
		}
		p.mu.Lock()
		p.installed = true
		p.mu.Unlock()
		poll(t, n)
		if h := n.Snapshot().Health.Harness(pluginID).Hooks; !h.Installed || h.Waiting != "" || h.Unsure != "" {
			t.Errorf("approved: %+v", h)
		}
	})
}

// One TUI shows three sessions: each is its own run, none parked on the
// others, each taking its own events.
func TestOnePaneForThreeRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{
			pluginRun("a", model.ActivityRunning, "", t0),
			pluginRun("b", model.ActivityRunning, "", t0),
			pluginRun("c", model.ActivityNeedsYou, model.BecauseTurnDone, t0),
		}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		n.Ingest(pluginEvent("e1", "asked", "b", t0.Add(time.Second)))
		s := n.Snapshot()
		want := map[string]model.Because{"plugin:a": "", "plugin:b": model.BecauseApproval, "plugin:c": model.BecauseTurnDone}
		got := map[string]model.Because{}
		for _, r := range s.Runs {
			if r.Harness == pluginID {
				got[r.Key] = r.Because
				if r.Parked() {
					t.Errorf("%s reads as parked", r.Key)
				}
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("runs = %v, want %v", got, want)
		}
	})
}

// A harness.NotYet observation leaves no runs and nothing stale until
// one succeeds.
func TestNotYetIsNeitherSuccessNorFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", time.Now())}}
		p.fail(&harness.NotYet{Why: "waiting: not yet"}, fmt.Errorf("its plugins: %w", &harness.NotYet{Why: "waiting: not yet"}))
		n := startTwo(t, &fakeObserver{}, p, Options{})
		time.Sleep(idleInterval)
		synctest.Wait()
		s := n.Snapshot()
		h := s.Health.Harness(pluginID)
		if h.LastAttempt.IsZero() || !h.LastSuccess.IsZero() || h.ConsecutiveFailures != 0 || h.Stale || h.LastError != "waiting: not yet" {
			t.Errorf("health while not yet: %+v; want its reason, no failure", h)
		}
		for _, r := range s.Runs {
			if r.Harness == pluginID {
				t.Errorf("a run while not yet: %+v", r)
			}
		}
		time.Sleep(idleInterval)
		synctest.Wait()
		s = n.Snapshot()
		if r := runOf(t, s, "plugin:s1"); r.Activity != model.ActivityRunning || s.Health.Harness(pluginID).LastError != "" {
			t.Errorf("once it succeeds: %+v, %+v", r, s.Health.Harness(pluginID))
		}
		if got := p.callCount(); got != 3 {
			t.Errorf("%d observations, want 3", got)
		}
	})
}

// A harness that can't be observed yet, as it has just started, is warming
// until the time it gives, and the observation after it, which may come an
// interval later. One still not observed past that isn't, nor one whose
// observation failed, nor one that doesn't say how long it waits.
func TestWarming(t *testing.T) {
	const wait = 12 * time.Second
	for _, c := range []struct {
		name  string
		fails func(until time.Time) []error
		warm  []bool // after each observation, an interval apart
	}{
		{"then observed", func(until time.Time) []error { return []error{&harness.NotYet{Why: "waiting", Until: until}} }, []bool{true, false}},
		{"then not yet still", func(until time.Time) []error {
			notYet := &harness.NotYet{Why: "waiting", Until: until}
			return []error{notYet, notYet}
		}, []bool{true, false}},
		{"then failing", func(until time.Time) []error {
			return []error{&harness.NotYet{Why: "waiting", Until: until.Add(time.Hour)}, errors.New("no database")}
		}, []bool{true, false}},
		{"waiting for who knows how long", func(time.Time) []error { return []error{&harness.NotYet{Why: "waiting"}} }, []bool{false, false}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := &plugin{}
				p.fail(c.fails(time.Now().Add(wait))...)
				n := startTwo(t, &fakeObserver{}, p, Options{})
				for i, want := range c.warm {
					synctest.Wait()
					if h := n.Snapshot().Health.Harness(pluginID); h.Warming != want {
						t.Errorf("observation %d: %+v, want warming %v", i+1, h, want)
					}
					time.Sleep(idleInterval - time.Second)
					synctest.Wait()
					if h := n.Snapshot().Health.Harness(pluginID); h.Warming != want {
						t.Errorf("just before observation %d: %+v, want warming %v", i+2, h, want)
					}
					time.Sleep(time.Second)
				}
			})
		})
	}
}

// Where no observation ends, what a harness waited for at its last says
// nothing for long.
func TestWarmingWhileNoObservationEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const wait = 12 * time.Second
		p, obs := &plugin{}, &fakeObserver{}
		p.fail(&harness.NotYet{Why: "waiting", Until: time.Now().Add(wait)})
		n := startTwo(t, obs, p, Options{})
		synctest.Wait()
		obs.hold()
		for _, c := range []struct {
			after time.Duration
			want  bool
		}{{wait + staleAfter(idleInterval) - time.Second, true}, {time.Second, false}} {
			time.Sleep(c.after)
			if h := n.Snapshot().Health.Harness(pluginID); h.Warming != c.want {
				t.Errorf("%+v, want warming %v", h, c.want)
			}
		}
	})
}

// When the harness says how a run ended, the run ends at once as it says,
// whatever its hooks, with no hold for an exit to come.
func TestTheHarnessSaysHowItsRunsEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{installed: true, runs: []node.Run{pluginRun("s1", model.ActivityNeedsYou, model.BecauseTurnDone, t0)}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		n.Ingest(pluginEvent("e1", "succeeded", "s1", t0.Add(time.Second)))
		p.set()
		p.ended(map[string]model.Exit{"plugin:s1": model.ExitOnPurpose})
		poll(t, n)
		s := n.Snapshot()
		for _, r := range s.Runs {
			if r.Key == "plugin:s1" {
				t.Errorf("held: %+v", r)
			}
		}
		if got := s.Exits["plugin:s1"]; got != model.ExitOnPurpose {
			t.Errorf("exit = %q, want on_purpose", got)
		}
		// An event of it that comes late is counted lost: at once from while it
		// was still shown, and from since only once no run of its session came.
		n.Ingest(pluginEvent("e2", "replied", "s1", t0))
		if u := n.Snapshot().Health.Harness(pluginID).Hooks.Unmatched; u.AfterEnd != 1 {
			t.Errorf("unmatched = %+v", u)
		}
		n.Ingest(pluginEvent("e3", "replied", "s1", time.Now()))
		if u := n.Snapshot().Health.Harness(pluginID).Hooks.Unmatched; u.AfterEnd != 1 {
			t.Errorf("unmatched, one waiting = %+v", u)
		}
		time.Sleep(claimWithin)
		poll(t, n)
		if u := n.Snapshot().Health.Harness(pluginID).Hooks.Unmatched; u != (model.UnmatchedHooks{AfterEnd: 2}) {
			t.Errorf("unmatched in the end = %+v", u)
		}
	})
}

// A harness-level report (a TUI's tabs) isn't counted among events, is
// never lost, and triggers no poll: plugins report every beat, which would
// poll that often with no board open and swamp the event counts.
func TestAReportIsTheHarnesss(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plugin{}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		calls := p.callCount()
		time.Sleep(freshFor)
		n.Ingest(model.HookEvent{V: 1, ID: "t1", At: time.Now(), Event: "tabs", Harness: pluginID, Ancestry: []string{"pid:900:1000000"}})
		synctest.Wait()
		h := n.Snapshot().Health.Harness(pluginID).Hooks
		if h.Events != 0 || !h.LastEventAt.IsZero() || h.Unmatched.Total() != 0 || h.Reporting == nil || h.Reporting.TUIs != 1 {
			t.Errorf("the plugin's hooks: %+v", h)
		}
		if got := p.callCount(); got != calls {
			t.Errorf("%d observations after the report, want %d", got, calls)
		}
	})
}

// A session a TUI shows again after its run ended is a run again under
// the same key, forgetting what its hooks said: an ask answered while no
// TUI showed it doesn't come back.
func TestASessionShownAgainStartsAfresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", t0)}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		n.Ingest(pluginEvent("e1", "asked", "s1", t0.Add(time.Second)))
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Because != model.BecauseApproval {
			t.Fatalf("asked: %+v", r)
		}
		p.set()
		poll(t, n)
		p.set(pluginRun("s1", model.ActivityRunning, "", t0))
		poll(t, n)
		if r := runOf(t, n.Snapshot(), "plugin:s1"); r.Activity != model.ActivityRunning || r.Pending != (model.Pending{}) || r.By == node.ByHook {
			t.Errorf("shown again: %+v", r)
		}
	})
}

// While one harness's poll fails, its last runs keep their placing: a
// hosted run isn't taken for ended, nor found again on recovery, and a
// session's arguments aren't read again.
func TestAFailingPollKeepsItsRunsPlaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		mine, hosted := yours(4242, began), yours(4300, began)
		hosted.Terminal = model.TerminalTmux
		procs := &fakeProcesses{
			procs: []platform.Proc{{PID: 4242, Start: began}, {PID: 4300, Start: began}},
			args:  map[int][]string{4242: {"claude", "--model", "opus"}, 4300: {"claude"}},
		}
		rt := &fakeRuntime{}
		rt.host(tmux.Session{ID: "r-1", PID: 4300})
		var log syncBuffer
		obs := &fakeObserver{runs: []node.Run{mine, hosted}}
		p := &plugin{runs: []node.Run{pluginRun("s1", model.ActivityRunning, "", began)}}
		n := startTwo(t, obs, p, Options{Processes: procs, Runtime: rt, Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.SetWatched(true)

		obs.fail(errors.New("boom"), errors.New("boom"))
		for range 4 {
			time.Sleep(2 * time.Second)
			synctest.Wait()
		}
		if got := runIDs(n); got[hosted.Key] != "r-1" {
			t.Errorf("run ids %v; want the hosted run's kept", got)
		}
		if args, read := runArgsOf(t, n, mine.Key); !read || !slices.Equal(args, []string{"--model", "opus"}) {
			t.Errorf("your session's arguments: %q, read %t", args, read)
		}
		if got := procs.readPIDs(); !slices.Equal(got, []int{4242}) {
			t.Errorf("read the arguments of %v, want 4242's once", got)
		}
		if text := log.String(); strings.Contains(text, "a run attn hosts ended") || strings.Count(text, "found a run attn hosts") != 1 {
			t.Errorf("want the hosted run found once and never ended:\n%s", text)
		}
	})
}

// An event of a session no harness process shows (opencode run's) waits
// for a run, then is dropped silently, uncounted. An event of a shown
// session that no run claims is counted lost.
func TestAnEventOfASessionNoProcessShows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log syncBuffer
		p := &plugin{shown: map[string]bool{"shown": true}}
		n := startTwo(t, &fakeObserver{}, p, Options{Log: slog.New(slog.NewTextHandler(&log, nil))})
		n.Ingest(pluginEvent("e1", "started", "unshown", time.Now()))
		n.Ingest(pluginEvent("e2", "started", "shown", time.Now()))
		for range 3 {
			time.Sleep(idleInterval)
			synctest.Wait()
		}
		h := n.Snapshot().Health.Harness(pluginID).Hooks
		if h.Events != 2 || h.Unmatched != (model.UnmatchedHooks{UnknownSession: 1}) {
			t.Errorf("the plugin's hooks: %+v", h)
		}
		if got := strings.Count(log.String(), "hook event lost"); got != 1 {
			t.Errorf("%d lines of an event lost, want 1:\n%s", got, log.String())
		}
	})
}

// While a harness's poll fails, its runs' CPU samples are kept, so the
// next read measures from the last.
func TestAFailingPollKeepsItsRunsSamples(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startTwo(t, obs, &plugin{}, Options{Processes: sessionTree()})
		if _, err := n.Process(t.Context(), runKey); err != nil {
			t.Fatal(err)
		}
		obs.fail(errors.New("boom"))
		poll(t, n)
		if h := n.Snapshot().Health.Harness(claude.ID); h.ConsecutiveFailures != 1 {
			t.Fatalf("Claude's health: %+v", h)
		}
		before := time.Now()
		if _, err := n.Process(t.Context(), runKey); err != nil || time.Since(before) != 0 {
			t.Errorf("read after a failing poll: %v, after %s; want it at once", err, time.Since(before))
		}
	})
}

// The debug line for a plugin event names the fields it carried, never
// their values.
func TestCarried(t *testing.T) {
	e := model.HookEvent{Event: "tabs", Kind: "closing", Version: "2.1.0", PID: 901, Ancestry: []string{"pid:901:1"}, Agent: "a-1"}
	if got := carried(e); !slices.Equal(got, []string{"kind", "version", "agent", "ancestry", "pid"}) {
		t.Errorf("carried %v", got)
	}
}

// paneAndServer is a TUI (900, under iTerm2) with one command under it,
// the plugin's server (800) with two shells, one running a command, and a
// process under neither.
func paneAndServer() *fakeProcesses {
	return &fakeProcesses{
		procs: []platform.Proc{
			{PID: 1, PPID: 0, Comm: "launchd"},
			{PID: 900, PPID: 600, Comm: "opencode", Start: time.UnixMicro(1000000)},
			{PID: 901, PPID: 900, Comm: "gopls"},
			{PID: 800, PPID: 1, Comm: "opencode", Start: time.UnixMicro(500000)},
			{PID: 801, PPID: 800, Comm: "zsh"},
			{PID: 802, PPID: 800, Comm: "zsh"},
			{PID: 803, PPID: 801, Comm: "go"},
			{PID: 6000, PPID: 1, Comm: "zsh"},
		},
		usage: map[int]platform.Usage{
			900: {Memory: 200 << 20}, 901: {Memory: 50 << 20},
			800: {Memory: 300 << 20}, 801: {Memory: 2 << 20}, 802: {Memory: 2 << 20}, 803: {Memory: 100 << 20},
			6000: {Memory: 1 << 30},
		},
		errs: map[int]error{},
	}
}

// A run with no process of its own is read from its pane's tree (noting
// how many runs share the pane) and its server's. A background run, or one
// whose pane went, is read from its server alone; one with neither has no
// process. A parked background job has none either.
func TestProcessOfARunWithNoProcessOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		bg := pluginRun("c", model.ActivityRunning, "", t0)
		bg.Kind, bg.Pane = model.KindBackground, node.Pane{}
		p := &plugin{runs: []node.Run{
			pluginRun("a", model.ActivityRunning, "", t0),
			pluginRun("b", model.ActivityNeedsYou, model.BecauseTurnDone, t0),
			bg,
		}, server: tree{pid: 800, start: time.UnixMicro(500000)}}
		parked := idleRunAt(t0)
		parked.Key, parked.PID, parked.Kind = "bg:7c0ffee1", 0, model.KindBackground
		parked.Pane = node.Pane{Key: "pid:900:1000000", PID: 900, StartedAt: time.UnixMicro(1000000)}
		procs := paneAndServer()
		n := startTwo(t, &fakeObserver{runs: []node.Run{parked}}, p, Options{Processes: procs})

		got, err := n.Process(t.Context(), "plugin:a")
		if err != nil {
			t.Fatal(err)
		}
		if got.PID != 900 || got.Processes != 2 || got.MemoryBytes != 250<<20 || got.Shows != 2 || got.Server == nil {
			t.Fatalf("a run its TUI shows: %+v", got)
		}
		if s := got.Server; s.PID != 800 || s.Processes != 4 || s.MemoryBytes != 404<<20 || s.Shows != 0 ||
			!slices.Equal(s.Under, []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "go", Count: 1}}) {
			t.Errorf("its server: %+v", s)
		}
		if got, err := n.Process(t.Context(), "plugin:c"); err != nil || got.PID != 0 || got.Shows != 0 || got.Server == nil || got.Server.PID != 800 {
			t.Errorf("a background run: %+v, %v", got, err)
		}
		if _, err := n.Process(t.Context(), parked.Key); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("a parked job: %v, want no process", err)
		}

		procs.exit(900)
		time.Sleep(sampleFor)
		if got, err := n.Process(t.Context(), "plugin:b"); err != nil || got.PID != 0 || got.Server == nil {
			t.Errorf("its TUI gone: %+v, %v", got, err)
		}
		p.serve(tree{})
		time.Sleep(sampleFor)
		if _, err := n.Process(t.Context(), "plugin:b"); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("neither running: %v, want no process", err)
		}
	})
}

// Background work the harness's observation counted stands; transcripts
// (none, for the plugin) aren't read over it.
func TestTheWorkAnObservationCountedIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := pluginRun("a", model.ActivityRunning, "", time.Now())
		r.Work = model.WorkCounts{Subagents: 2}
		n := startTwo(t, &fakeObserver{}, &plugin{runs: []node.Run{r}}, Options{})
		if got := runOf(t, n.Snapshot(), "plugin:a"); got.Work != (model.WorkCounts{Subagents: 2}) {
			t.Errorf("work %+v, want the observation's", got.Work)
		}
	})
}

// A run whose turn is done while its subagent runs on shows so in Needs
// you, whether or not hooks reported the turn done; a new turn or an ask
// reported by hooks ends that.
func TestATurnDoneWithASubagentRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		r := pluginRun("a", model.ActivityNeedsYou, model.BecauseTurnDone, t0)
		r.Detail, r.ShellLeft, r.Work = "turn done", true, model.WorkCounts{Subagents: 1}
		p := &plugin{runs: []node.Run{r}}
		n := startTwo(t, &fakeObserver{}, p, Options{})
		check := func(when string, wantLeft bool, want string) {
			t.Helper()
			got := runOf(t, n.Snapshot(), "plugin:a")
			if got.ShellLeft != wantLeft || got.Detail != want {
				t.Errorf("%s: left %v, detail %q; want %v, %q", when, got.ShellLeft, got.Detail, wantLeft, want)
			}
		}
		check("nothing heard", true, "turn done · 1 subagent running")
		n.Ingest(pluginEvent("e1", "succeeded", "a", t0.Add(time.Second)))
		check("its turn's end heard", true, "turn done · 1 subagent running")
		n.Ingest(pluginEvent("e2", "asked", "a", t0.Add(2*time.Second)))
		check("an ask", false, "approve bash: ls")
		n.Ingest(pluginEvent("e3", "replied", "a", t0.Add(3*time.Second)))
		check("a turn of its own", false, "busy")
	})
}
