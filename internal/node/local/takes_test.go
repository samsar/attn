package local

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/terminal/locate"
)

// What the Mac takes of a node over Claude's fake and the plugin.
var (
	withPlugin    = []string{claude.ID, pluginID}
	withoutPlugin = []string{claude.ID}
)

// What the node's two logs say of a run that ended.
const (
	saysEnded = "a run attn hosts ended"
	saysGone  = `"Gone":[`
)

// takingNode is a host's node with its own log on disk, as attn node serve runs one.
type takingNode struct {
	*Node
	logged *nodelog.Log
	logs   *syncBuffer // what it logs, at every level
	dir    string      // its own log's
	stop   func()
}

// startTaking runs a host's node over obs and h, which no Mac has told anything yet.
func startTaking(t *testing.T, obs *fakeObserver, h harness.Harness, opts Options) takingNode {
	t.Helper()
	return startTakingIn(t, filepath.Join(t.TempDir(), "log"), obs, h, opts)
}

// startTakingIn is startTaking with the node's own log in dir, where an earlier node may
// have left it.
func startTakingIn(t *testing.T, dir string, obs *fakeObserver, h harness.Harness, opts Options) takingNode {
	t.Helper()
	n := takingNode{logs: &syncBuffer{}, dir: dir}
	log := slog.New(slog.NewTextHandler(n.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	opts.Host, opts.Log = "test-host", log
	obs.auths = []harness.Auth{{SignedIn: true}}
	if opts.Served == nil {
		opts.Served = served(nil)
	}
	n.Node = New(harness.NewRegistry(obs, h), opts)
	var err error
	if n.logged, err = nodelog.Open(n.Node, nodelog.Options{Dir: n.dir, Node: "n-1", Log: log}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.logged.Run(ctx)
	}()
	n.stop = sync.OnceFunc(func() {
		cancel()
		<-done
		_ = n.logged.Close()
	})
	t.Cleanup(n.stop)
	synctest.Wait()
	return n
}

// told has a Mac say what it takes, and waits for all that sets off.
func (n takingNode) told(ids []string) {
	n.SetTakes(ids)
	synctest.Wait()
}

// onDisk is all that the node's own log holds.
func (n takingNode) onDisk(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	if err := filepath.WalkDir(n.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		all.Write(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all.String()
}

// shows reports whether the node's snapshot has anything of harness id.
func (n takingNode) shows(id string) bool {
	s := n.logged.Snapshot()
	return !reflect.DeepEqual(s.Health.Harness(id), node.HarnessHealth{Harness: id}) || len(s.Prompts)+len(s.Exits) > 0 ||
		slices.ContainsFunc(s.Runs, func(r node.Run) bool { return r.Harness == id })
}

// holds names what the node holds in memory of harness id's sessions: the fields of its
// view that aren't as before the first look, but for those that never tell of any.
func (n takingNode) holds(id string) []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	w := n.watchOf(id)
	tellNothing := []string{
		"h", "hooked", "reported", "served", "versioned", "authed", "connected", "transcripts", "meter", "rules", "log",
		"signIn", "taken", "signInEnded", "cutCheck", "signInAsks", "polledAt", "health",
	}
	var held []string
	if !reflect.DeepEqual(w.health, node.HarnessHealth{Harness: id}) {
		held = append(held, "health")
	}
	for i, v := 0, reflect.ValueOf(w).Elem(); i < v.NumField(); i++ {
		f, name := v.Field(i), v.Type().Field(i).Name
		if !slices.Contains(tellNothing, name) && !f.IsZero() && (f.Kind() != reflect.Map || f.Len() > 0) {
			held = append(held, name)
		}
	}
	return held
}

const (
	ownKey   = "pid:800:1000000"
	shownKey = "plugin:s2"
)

// hostedPlugin is a plugin with two runs in attn's tmux, one a process of its own and
// one that a pane shows, and that tmux.
func hostedPlugin() (*plugin, *fakeRuntime) {
	began := time.Now().Add(-time.Hour)
	own, shown := pluginRun("s1", model.ActivityRunning, "", began), pluginRun("s2", model.ActivityRunning, "", began)
	own.Key, own.PID, own.StartedAt, own.Pane = ownKey, 800, time.UnixMicro(1000000), node.Pane{}
	shown.Pane.Screen = true
	own.Terminal, shown.Terminal = model.TerminalTmux, model.TerminalTmux
	own.Conversation.Title, shown.Conversation.Title = "a title of s1", "a title of s2"
	rt := &fakeRuntime{}
	rt.host(tmux.Session{ID: "r-1", PID: 800}, tmux.Session{ID: "r-2", PID: 900})
	return &plugin{installed: true, runs: []node.Run{own, shown}}, rt
}

func ofPlugin(f model.UsageFetch) bool { return f.Harness == pluginID }

// A host's node looks at Claude, and at another harness only once a Mac has said that it
// takes that one: it doesn't poll it, look for its hooks or read its usage. A list that
// names one the node doesn't know stands for no other. One taken is looked at at once,
// and on and on while no Mac says anything more.
func TestAHostsNodeLooksAtWhatTheMacTakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs, p := &fakeObserver{}, &fetcher{}
		p.installed = true
		p.set(pluginRun("s1", model.ActivityRunning, "", time.Now()))
		p.holds(fetchedNow())
		n := startTaking(t, obs, p, Options{})
		read := func() bool {
			p.usageMu.Lock()
			defer p.usageMu.Unlock()
			return !p.fresh
		}
		hooks := func(installed bool, waiting string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.installed, p.waiting = installed, waiting
		}
		for _, list := range [][]string{nil, {claude.ID, "unheard-of"}, {}} {
			if list != nil {
				n.told(list)
			}
			was := obs.callCount()
			time.Sleep(3 * idleInterval)
			hooks(false, "a command of yours")
			poll(t, n.Node)
			waits := n.Snapshot().Health.Unhooked()
			hooks(true, "")
			poll(t, n.Node)
			s := n.Snapshot()
			if p.callCount() != 0 || read() || len(waits) != 0 || slices.Contains(s.Health.HookedIn(), pluginID) {
				t.Errorf("told %q: %d polls, its usage read %t, its hooks %v, %+v", list, p.callCount(), read(), waits, s.Health.Harness(pluginID))
			}
			if stale := node.StaleIn(s.Health); !slices.Equal(stale, []string{pluginID}) || len(s.Runs) != 1 || obs.callCount() < was+5 {
				t.Errorf("told %q: nothing known of %q, %d runs, Claude polled %d times", list, stale, len(s.Runs), obs.callCount()-was)
			}
		}

		n.told(withPlugin)
		s := n.Snapshot()
		if p.callCount() != 1 || !read() || !slices.Contains(s.Health.HookedIn(), pluginID) || len(node.StaleIn(s.Health)) != 0 {
			t.Errorf("taken: %d polls, its usage read %t, %+v", p.callCount(), read(), s.Health.Harness(pluginID))
		}
		runOf(t, s, "plugin:s1")
		time.Sleep(time.Hour)
		synctest.Wait()
		if polls := p.callCount(); polls < int(time.Hour/idleInterval) || !n.shows(pluginID) {
			t.Errorf("an hour with no Mac: %d polls", polls)
		}
	})
}

// kept is a plugin that keeps transcripts, and counts the reads of them.
type kept struct {
	*plugin
	reads atomic.Int32
}

func (k *kept) Read(context.Context, node.TranscriptQuery) (model.Transcript, error) {
	k.reads.Add(1)
	return model.Transcript{}, nil
}

func (*kept) Running(node.WorkQuery) (model.WorkCounts, []string) { return model.WorkCounts{}, nil }

func (*kept) KeepWork(int) {}

func (k *kept) Work(context.Context, node.WorkQuery) (model.Work, error) {
	k.reads.Add(1)
	return model.Work{}, nil
}

func (k *kept) Facts(context.Context, node.FactsQuery) (model.Facts, error) {
	k.reads.Add(1)
	return model.Facts{}, nil
}

func (k *kept) Search(context.Context, node.SearchQuery) (model.Matches, error) {
	k.reads.Add(1)
	return model.Matches{}, nil
}

// A host's node reads and searches no transcript of a harness that is off, for as long
// as it is: the harness isn't asked.
func TestNoTranscriptOfAHarnessTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		k := &kept{plugin: &plugin{installed: true}}
		n := startTaking(t, &fakeObserver{}, k, Options{})
		reads := map[string]func() error{
			"Transcript": func() error {
				_, err := n.Transcript(t.Context(), node.TranscriptQuery{Harness: pluginID, SessionID: "s1"})
				return err
			},
			"Work": func() error {
				_, err := n.Work(t.Context(), node.WorkQuery{Harness: pluginID, SessionID: "s1"})
				return err
			},
			"Facts": func() error {
				_, err := n.Facts(t.Context(), node.FactsQuery{Harness: pluginID, SessionID: "s1"})
				return err
			},
			"Search": func() error {
				_, err := n.Search(t.Context(), node.SearchQuery{Harness: pluginID, SessionID: "s1", Search: "words"})
				return err
			},
		}
		for _, list := range [][]string{withPlugin, withoutPlugin, withPlugin} {
			n.told(list)
			on := slices.Contains(list, pluginID)
			for name, read := range reads {
				was := k.reads.Load()
				err := read()
				if asked := k.reads.Load() > was; asked != on || errors.Is(err, node.ErrNoHarness) == on || on && err != nil {
					t.Errorf("told %q: %s: %v, the harness asked: %t", list, name, err, asked)
				}
			}
		}
	})
}

// RefreshUsage has a harness that is off fetch nothing, and doesn't wait for it.
func TestNoRefreshOfAHarnessTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &fetcher{fetch: func(context.Context) error { return nil }}
		n := startTaking(t, &fakeObserver{}, p, Options{})
		n.told(withPlugin)
		if got := n.RefreshUsage(t.Context()); !slices.ContainsFunc(got, ofPlugin) || p.count() != 1 {
			t.Fatalf("on: %+v, %d fetches", got, p.count())
		}
		n.told(withoutPlugin)
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		began := time.Now()
		if got := n.RefreshUsage(ctx); slices.ContainsFunc(got, ofPlugin) || p.count() != 1 || time.Since(began) != 0 {
			t.Errorf("off: %+v after %s, %d fetches", got, time.Since(began), p.count())
		}
	})
}

// A harness the Mac takes no more is out of the node's snapshot at once, and out of its
// memory with the next look. Its agents that attn hosts are left alone, and no log says
// that they ended, or anything else of them. Taken again, they are the same runs.
func TestAHarnessTurnedOffAndOnAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, rt := hostedPlugin()
		obs := &fakeObserver{}
		n := startTaking(t, obs, p, Options{Runtime: rt})
		n.told(withPlugin)
		prompt := pluginEvent("e1", "started", "s1", time.Now())
		prompt.PromptHash = "a prompt of s1"
		n.Ingest(prompt)
		n.Ingest(pluginEvent("e2", "started", "one not shown yet", time.Now()))
		p.ended(map[string]model.Exit{"plugin:s0": model.ExitOnPurpose})
		poll(t, n.Node)
		on := n.logged.Snapshot()
		if runOf(t, on, ownKey).RunID != "r-1" || runOf(t, on, shownKey).RunID != "r-2" || len(on.Prompts) != 1 || len(on.Exits) != 1 {
			t.Fatalf("on: %+v", on)
		}
		logged, kept := len(n.logs.String()), len(n.onDisk(t))

		gate := obs.hold()
		n.told(withoutPlugin)
		if n.shows(pluginID) || len(n.holds(pluginID)) == 0 {
			t.Errorf("off, before the next look is done: shown %t, held %q", n.shows(pluginID), n.holds(pluginID))
		}
		close(gate)
		synctest.Wait()
		polls, quiet := p.callCount(), len(n.logs.String())
		p.set(p.runs[0], p.runs[1], pluginRun("s3", model.ActivityRunning, "", time.Now()))
		time.Sleep(10 * idleInterval)
		synctest.Wait()
		if out := n.logs.String()[quiet:]; strings.Contains(out, "harness="+pluginID) || strings.Contains(out, "level=INFO") {
			t.Errorf("off: logged as it goes on looking at Claude:\n%s", out)
		}
		if held := n.holds(pluginID); p.callCount() != polls || n.shows(pluginID) || len(held) != 0 {
			t.Errorf("off: %d more polls, shown %t, held %q", p.callCount()-polls, n.shows(pluginID), held)
		}
		if since := n.onDisk(t)[kept:]; since != "" {
			t.Errorf("off: its own log goes on:\n%s", since)
		}

		n.told(withPlugin)
		again := n.logged.Snapshot()
		for key, id := range map[string]string{ownKey: "r-1", shownKey: "r-2"} {
			if r := runOf(t, again, key); r.RunID != id || r.Activity != model.ActivityRunning {
				t.Errorf("on again: %s is %q, %s; want %s, running", key, r.RunID, r.Activity, id)
			}
		}
		if len(rt.killed)+len(rt.created) != 0 {
			t.Errorf("hung up %q, started %v", rt.killed, rt.created)
		}
		if out := n.logs.String()[logged:]; strings.Contains(out, saysEnded) || strings.Contains(out, "a title") || strings.Contains(out, "a prompt") {
			t.Errorf("logged since:\n%s", out)
		}
		if disk := n.onDisk(t); strings.Contains(disk, saysGone) {
			t.Errorf("its own log has a run gone:\n%s", disk)
		}

		// One that ends while its harness is on is said to have.
		rt.host(tmux.Session{ID: "r-2", PID: 900})
		p.set(p.runs[1])
		poll(t, n.Node)
		if !strings.Contains(n.logs.String(), saysEnded) || !strings.Contains(n.onDisk(t), saysGone) {
			t.Errorf("on: no word of a run that ended:\n%s\n%s", n.logs.String(), n.onDisk(t))
		}
	})
}

// exiting is a plugin whose runs report their end after they are gone.
type exiting struct{ *plugin }

func (exiting) Rules() harness.Rules { return harness.Rules{ExitsAfter: true} }

// Off, a node also forgets the runs that have ended, and one whose end it waits to hear of.
func TestTheEndedRunsOfAHarnessTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := pluginRun("s1", model.ActivityRunning, "", time.Now()), pluginRun("s2", model.ActivityRunning, "", time.Now())
		p := &plugin{installed: true, runs: []node.Run{first, second}}
		n := startTaking(t, &fakeObserver{}, exiting{p}, Options{})
		n.told(withPlugin)
		p.set(second)
		poll(t, n.Node)
		time.Sleep(exitGrace)
		p.set()
		poll(t, n.Node)
		if held := n.holds(pluginID); !slices.Contains(held, "ended") || !slices.Contains(held, "ending") {
			t.Fatalf("on: held %q", held)
		}
		n.told(withoutPlugin)
		if held := n.holds(pluginID); len(held) != 0 {
			t.Errorf("off: held %q", held)
		}
	})
}

// gated is a plugin whose looks wait for gate, where that is set.
type gated struct {
	*plugin
	gate chan struct{}
}

func (g *gated) Observe(ctx context.Context) (harness.Observation, error) {
	g.mu.Lock()
	gate := g.gate
	g.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return g.plugin.Observe(ctx)
}

// What a look brings in of a harness turned off while it was under way comes in
// nowhere, and a run it found hasn't ended either.
func TestALookUnderWayAsItsHarnessIsTurnedOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, rt := hostedPlugin()
		runs := p.runs
		p.set()
		obs, g := &fakeObserver{}, &gated{plugin: p}
		n := startTaking(t, obs, g, Options{Runtime: rt})
		n.told(withPlugin)
		p.set(runs...)
		gate := make(chan struct{})
		g.mu.Lock()
		g.gate = gate
		g.mu.Unlock()
		time.Sleep(idleInterval)
		synctest.Wait() // its look is under way

		polls, next := p.callCount(), obs.hold()
		n.told(withoutPlugin)
		close(gate)
		synctest.Wait() // it is done, and the next waits on Claude
		if p.callCount() != polls+1 || n.shows(pluginID) {
			t.Errorf("its look done: %d polls, shown %t", p.callCount()-polls, n.shows(pluginID))
		}
		close(next)
		synctest.Wait()
		if held := n.holds(pluginID); n.shows(pluginID) || len(held) != 0 {
			t.Errorf("shown %t, held %q", n.shows(pluginID), held)
		}
		if disk := n.onDisk(t); strings.Contains(disk, "a title") || strings.Contains(disk, ownKey) {
			t.Errorf("in its own log:\n%s", disk)
		}
		if out := n.logs.String(); strings.Contains(out, saysEnded) || strings.Contains(out, "a title") {
			t.Errorf("logged:\n%s", out)
		}
	})
}

// Turned off and on again while a look of it is under way, a harness is as it was: that
// look's runs are shown, whether the node let go of the last ones first or not, and none
// is taken for one that ended.
func TestAHarnessOffAndOnAgainDuringALook(t *testing.T) {
	for _, letGo := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			p, rt := hostedPlugin()
			obs, g := &fakeObserver{}, &gated{plugin: p}
			n := startTaking(t, obs, g, Options{Runtime: rt})
			n.told(withPlugin)
			if letGo {
				n.told(withoutPlugin)
				if held := n.holds(pluginID); len(held) != 0 {
					t.Fatalf("off: held %q", held)
				}
			}
			polls, gate := p.callCount(), make(chan struct{})
			g.mu.Lock()
			g.gate = gate
			g.mu.Unlock()
			if letGo {
				n.told(withPlugin) // which has it looked at at once
			} else {
				time.Sleep(idleInterval)
				synctest.Wait()
			}
			n.told(withoutPlugin)
			if n.shows(pluginID) {
				t.Error("off, a look under way: shown")
			}
			n.told(withPlugin)
			close(gate)
			synctest.Wait()
			s := n.logged.Snapshot()
			for key, id := range map[string]string{ownKey: "r-1", shownKey: "r-2"} {
				if r := runOf(t, s, key); r.RunID != id {
					t.Errorf("on again: %s is run %q, want %s", key, r.RunID, id)
				}
			}
			if p.callCount() == polls || len(rt.killed)+len(rt.created) != 0 {
				t.Errorf("%d looks done, hung up %q, started %v", p.callCount()-polls, rt.killed, rt.created)
			}
			if out, disk := n.logs.String(), n.onDisk(t); strings.Contains(out, saysEnded) || strings.Contains(disk, saysGone) {
				t.Errorf("logged:\n%s\nin its own log:\n%s", out, disk)
			}
		})
	}
}

// Taken again while the node, which had it off, still looks at Claude, a harness keeps
// what it has reported since, and none of its runs is taken for one that ended.
func TestAHarnessTakenAgainAsClaudeIsLookedAt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, rt := hostedPlugin()
		obs := &fakeObserver{}
		n := startTaking(t, obs, p, Options{Runtime: rt})
		n.told(withPlugin)
		gate := obs.hold()
		n.told(withoutPlugin) // a look begins, which leaves it out
		n.told(withPlugin)
		asked := pluginEvent("e1", "asked", "s1", time.Now())
		asked.Ancestry = []string{ownKey}
		n.Ingest(asked)
		close(gate)
		synctest.Wait()
		s := n.logged.Snapshot()
		if r := runOf(t, s, ownKey); r.RunID != "r-1" || r.Because != model.BecauseApproval {
			t.Errorf("%s is run %q, %s, %q; want r-1, waiting for an approval", ownKey, r.RunID, r.Activity, r.Because)
		}
		if r := runOf(t, s, shownKey); r.RunID != "r-2" {
			t.Errorf("%s is run %q, want r-2", shownKey, r.RunID)
		}
		if out, disk := n.logs.String(), n.onDisk(t); strings.Contains(out, saysEnded) || strings.Contains(disk, saysGone) {
			t.Errorf("logged:\n%s\nin its own log:\n%s", out, disk)
		}
	})
}

// slowHooks is a plugin whose hooks, where gate is set, take until that closes to be
// looked for.
type slowHooks struct {
	*plugin
	gate atomic.Pointer[chan struct{}]
}

func (h *slowHooks) HooksInstalled() bool {
	if gate := h.gate.Load(); gate != nil {
		<-*gate
	}
	return h.plugin.HooksInstalled()
}

// A harness that a Mac takes while the node looks at Claude waits for the next look: it is
// never shown as looked at with attn's hooks not in it, as none had looked for them.
func TestAHarnessTakenAsClaudeIsLookedAt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, _ := hostedPlugin()
		obs, h := &fakeObserver{}, &slowHooks{plugin: p}
		look := obs.hold()
		n := startTaking(t, obs, h, Options{})
		n.told(withPlugin)
		hooks := make(chan struct{})
		h.gate.Store(&hooks)
		close(look)
		synctest.Wait() // the first look is done, and the next looks for the hooks
		if s := n.logged.Snapshot(); len(s.Runs) != 1 || !slices.Equal(node.StaleIn(s.Health), []string{pluginID}) || p.callCount() != 0 {
			t.Errorf("taken during a look: %d runs, %+v", len(s.Runs), s.Health.Harness(pluginID))
		}
		close(hooks)
		synctest.Wait()
		if s := n.logged.Snapshot(); len(s.Runs) != 3 || !slices.Contains(s.Health.HookedIn(), pluginID) {
			t.Errorf("at the next look: %d runs, %+v", len(s.Runs), s.Health.Harness(pluginID))
		}
	})
}

// While the node doesn't look at a harness, a Claude launched in the terminal of a run of
// its looks to be that run. Once it looks, the harness's own agent has the run alone, so
// what is sent to the run goes the way of that harness.
func TestAClaudeLaunchedInARunOfAHarnessNotLookedAt(t *testing.T) {
	const within = "pid:52:1"
	for _, before := range []string{"told", "off"} {
		for key, pid := range map[string]int{ownKey: 800, shownKey: 900} {
			t.Run(before+" "+key, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					p, rt := hostedPlugin()
					id := map[string]string{ownKey: "r-1", shownKey: "r-2"}[key]
					procs := &fakeProcesses{procs: []platform.Proc{{PID: pid, PPID: 7}, {PID: 51, PPID: pid}, {PID: 52, PPID: 51}}}
					obs := &fakeObserver{runs: []node.Run{inTmux(within, 52)}}
					n := startTaking(t, obs, p, Options{Runtime: rt, Processes: procs})
					if before == "off" {
						n.told(withoutPlugin)
					}
					if got := runIDs(n.Node)[within]; got != id {
						t.Fatalf("not looked at: the Claude is run %q, want %s", got, id)
					}
					n.told(withPlugin)
					want := map[string]string{ownKey: "r-1", shownKey: "r-2", within: ""}
					if got := runIDs(n.Node); !maps.Equal(got, want) {
						t.Errorf("looked at: %v, want %v", got, want)
					}
					if r, ok := n.runOf(id); !ok || r.Harness != pluginID {
						t.Errorf("run %s is %+v (found %v), want the plugin's", id, r, ok)
					}
					time.Sleep(time.Minute)
					synctest.Wait()
					if got := runIDs(n.Node); !maps.Equal(got, want) {
						t.Errorf("a minute on: %v, want %v", got, want)
					}
				})
			})
		}
	}
}

// What a plugin or hooks left in a harness report by themselves is dropped as it comes
// in where the Mac doesn't take that harness. A node that starts holds it, unsaid, until
// a Mac tells: a request spooled before can still be open, in one that the Mac takes.
func TestReportsOfAHarnessTheMacDoesntTake(t *testing.T) {
	const session = "a session of its"
	for _, taken := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			p := &plugin{runs: []node.Run{pluginRun(session, model.ActivityRunning, "", time.Now().Add(-time.Minute))}}
			spool := filepath.Join(t.TempDir(), "hooks.jsonl")
			if err := (hook.Spool{Path: spool}).Append(pluginEvent("e1", "asked", session, time.Now())); err != nil {
				t.Fatal(err)
			}
			n := startTaking(t, &fakeObserver{}, p, Options{Spool: spool})
			n.Ingest(pluginEvent("e2", "started", "another session", time.Now()))
			time.Sleep(time.Hour)
			synctest.Wait()
			if s := n.logged.Snapshot(); len(s.Runs) != 1 || len(s.Prompts) != 0 || !slices.Contains(n.holds(pluginID), "unclaimed") {
				t.Errorf("before a Mac tells: %d runs, prompts %v, held %q", len(s.Runs), s.Prompts, n.holds(pluginID))
			}

			if taken {
				n.told(withPlugin)
				if r := runOf(t, n.logged.Snapshot(), "plugin:"+session); r.Because != model.BecauseApproval {
					t.Errorf("taken: %s, %q; want it waiting for an approval", r.Activity, r.Because)
				}
				return
			}
			n.told(withoutPlugin)
			if held := n.holds(pluginID); n.shows(pluginID) || len(held) != 0 {
				t.Errorf("not taken: shown %t, held %q", n.shows(pluginID), held)
			}
			later := pluginEvent("e3", "asked", session, time.Now())
			if err := (hook.Spool{Path: spool}).Append(later); err != nil {
				t.Fatal(err)
			}
			n.drainSpool()
			n.Ingest(pluginEvent("e4", "started", session, time.Now()))
			n.Ingest(pluginEvent("e5", "tabs", session, time.Now()))
			if held := n.holds(pluginID); n.shows(pluginID) || len(held) != 0 || p.reports != 0 {
				t.Errorf("reported since: shown %t, held %q, %d taken in by its adapter", n.shows(pluginID), held, p.reports)
			}
			if out := n.logs.String() + n.onDisk(t); strings.Contains(out, "session of its") || strings.Contains(out, "another session") {
				t.Errorf("logged:\n%s", out)
			}
		})
	}
}

// commands records those that an adapter runs, and fails each.
type commands struct {
	mu  sync.Mutex
	ran []string
}

func (c *commands) run(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ran = append(c.ran, filepath.Base(cmd.Path)+" "+strings.Join(cmd.Args, " "))
	return nil, errors.New("not asked here")
}

func (c *commands) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.ran)
}

// A host's node runs no command of an OpenCode or an Antigravity there that the Mac
// doesn't take, --version included, though it is on the login PATH.
func TestNothingRunsOfAHarnessTheMacDoesntTake(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"opencode", "agy"} {
		if err := os.WriteFile(filepath.Join(bin, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		id string
		of func(home string, c *commands) harness.Harness
	}{
		{opencode.ID, func(home string, c *commands) harness.Harness {
			return opencode.New(opencode.Config{
				Bin: filepath.Join(bin, "opencode"), OnHost: true, UserHome: home, WorkDir: home,
				Database: filepath.Join(home, "opencode.db"), ConfigDir: home, Run: c.run,
			})
		}},
		{antigravity.ID, func(home string, c *commands) harness.Harness {
			return antigravity.New(antigravity.Config{
				Bin: filepath.Join(bin, "agy"), OS: "linux", OnHost: true, WorkDir: home, Home: filepath.Join(home, ".gemini"),
				Processes: func() ([]platform.Proc, error) { return nil, nil }, Run: c.run,
			})
		}},
	} {
		t.Run(tt.id, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home, c := t.TempDir(), &commands{}
				env := []string{"HOME=" + home, "PATH=" + bin}
				n := startTaking(t, &fakeObserver{}, tt.of(home, c), Options{
					Served: &Served{LoginEnv: func(context.Context) ([]string, error) { return env, nil }},
				})
				for _, list := range [][]string{nil, {claude.ID}} {
					if list != nil {
						n.told(list)
					}
					time.Sleep(time.Hour)
					synctest.Wait()
					if ran := c.all(); len(ran) != 0 {
						t.Errorf("told %q, it ran %q", list, ran)
					}
				}
				n.told([]string{claude.ID, tt.id})
				time.Sleep(time.Minute)
				synctest.Wait()
				if ran := c.all(); !slices.ContainsFunc(ran, func(cmd string) bool { return strings.HasSuffix(cmd, " --version") }) {
					t.Errorf("taken, it ran %q; want its version asked", ran)
				}
			})
		})
	}
}

// An agy that attn hosts is left as it is while Antigravity is off, and is the same run
// once that is on again. Its conversation is refused to another agy all along: who has
// it is asked of the processes, not of what the node's looks found.
func TestAnAgyWhoseHarnessIsTurnedOffAndOnAgain(t *testing.T) {
	const conversation, pid = "0000000a-0000-4000-8000-00000000000a", 4242
	synctest.Test(t, func(t *testing.T) {
		home, work := t.TempDir(), t.TempDir()
		folder := filepath.Join(home, ".gemini", "antigravity-cli")
		bin, lock := filepath.Join(home, "bin", "agy"), filepath.Join(folder, "presence", conversation+".lock")
		for _, file := range []string{bin, lock, filepath.Join(folder, "conversations", conversation+".db")} {
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		proc := platform.Proc{PID: pid, PPID: 1, Comm: "agy", TTY: "/dev/ttys001", Start: time.Now().Add(-time.Hour)}
		only := func(asked int) error {
			if asked != pid {
				return platform.ErrNoProcess
			}
			return nil
		}
		agy := antigravity.New(antigravity.Config{
			Bin: bin, OS: "linux", OnHost: true, WorkDir: work, Home: filepath.Join(home, ".gemini"),
			Processes: func() ([]platform.Proc, error) { return []platform.Proc{proc}, nil },
			ProcInfo:  func(asked int) (platform.Proc, error) { return proc, only(asked) },
			ProcArgs: func(asked int) ([]string, error) {
				return []string{bin, "--conversation", conversation}, only(asked)
			},
			ProcExe: func(asked int) (string, error) { return bin, only(asked) },
			ProcDir: func(asked int) (string, error) { return work, only(asked) },
			OpenFiles: func(asked int) ([]platform.OpenFile, error) {
				return []platform.OpenFile{{Path: lock, Write: true}}, only(asked)
			},
			Locate: func(asked int) (locate.Place, error) {
				return locate.Place{TTY: proc.TTY, App: model.TerminalTmux}, only(asked)
			},
			Run: func(context.Context, procutil.Cmd) ([]byte, error) { return []byte("1.6.4\n"), nil },
		})
		rt, obs := &fakeRuntime{}, &fakeObserver{}
		rt.host(tmux.Session{ID: "r-1", PID: pid})
		opts := Options{Runtime: rt, Served: &Served{LoginEnv: func(context.Context) ([]string, error) { return []string{"HOME=" + home}, nil }}}
		n := startTaking(t, obs, agy, opts)
		// refuses has another agy be started on its conversation.
		refuses := func(when string) {
			t.Helper()
			_, err := n.Start(t.Context(), node.RunSpec{ID: "r-2", Harness: antigravity.ID, Dir: work, Resume: conversation})
			if !errors.Is(err, node.ErrInUse) || len(rt.created) != 0 {
				t.Errorf("%s, another agy on its conversation: %v, %d started; want it refused", when, err, len(rt.created))
			}
		}
		itsRun := func(when string) node.Run {
			t.Helper()
			runs := slices.DeleteFunc(n.logged.Snapshot().Runs, func(r node.Run) bool { return r.Harness != antigravity.ID })
			if len(runs) != 1 || runs[0].RunID != "r-1" || runs[0].PID != pid || runs[0].Conversation.SessionID != conversation {
				t.Fatalf("%s: %+v; want one, r-1, on its conversation", when, runs)
			}
			return runs[0]
		}
		refuses("before a Mac tells")
		n.told([]string{claude.ID, antigravity.ID})
		was := itsRun("on")
		n.told([]string{claude.ID})
		time.Sleep(time.Hour)
		synctest.Wait()
		if held := n.holds(antigravity.ID); n.shows(antigravity.ID) || len(held) != 0 {
			t.Errorf("off: shown %t, held %q", n.shows(antigravity.ID), held)
		}
		refuses("off")
		n.told([]string{claude.ID, antigravity.ID})
		if now := itsRun("on again"); now.Key != was.Key {
			t.Errorf("on again it is %s, was %s", now.Key, was.Key)
		}

		// The next node, over the same log: between the Mac's word and its first look at
		// Antigravity, it says that it hasn't looked, and refuses as before.
		first := n
		first.stop()
		n = startTakingIn(t, first.dir, obs, agy, opts)
		gate := obs.hold()
		n.told([]string{claude.ID, antigravity.ID})
		s := n.logged.Snapshot()
		if stale := node.StaleIn(s.Health); !slices.Equal(stale, []string{antigravity.ID}) || slices.ContainsFunc(s.Runs, func(r node.Run) bool { return r.Harness == antigravity.ID }) {
			t.Errorf("not looked yet: nothing known of %q, runs %+v", stale, s.Runs)
		}
		refuses("not looked yet")
		close(gate)
		synctest.Wait()
		if now := itsRun("a new node"); now.Key != was.Key {
			t.Errorf("to a new node it is %s, was %s", now.Key, was.Key)
		}
		if out := first.logs.String(); strings.Contains(out, saysEnded) {
			t.Errorf("the first node logged:\n%s", out)
		}
		if out, disk := n.logs.String(), n.onDisk(t); len(rt.killed) != 0 || strings.Contains(out, saysEnded) || strings.Contains(disk, saysGone) {
			t.Errorf("hung up %q; logged:\n%s\nin its own log:\n%s", rt.killed, out, disk)
		}
	})
}
