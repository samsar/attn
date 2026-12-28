package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// fakeObserver wraps Claude's adapter at /opt/test/claude. Each Observe
// returns the next queued failure, else runs (one idle run when unset).
// With gate set, every call waits for a value on it (or for ctx). With
// noClaude, no claude is found to start.
type fakeObserver struct {
	mu        sync.Mutex
	calls     int
	active    int
	maxActive int
	queue     []error
	runs      []node.Run
	gate      chan struct{}
	sawCancel bool
	rechecks  []string
	says      string // what Launch says for a card
	refresh   func(ctx context.Context) error
	refreshes int
	// auths are Auth's answers, one each, the last kept; authErr fails it.
	auths   []harness.Auth
	authErr error
	asked   int
	authEnv []string // what it was last asked in

	settings    string
	usageFile   string
	transcripts harness.Transcripts
	noClaude    bool
	adapter     *claude.Adapter
	due         time.Time // Observation.Due
}

// claudeAdapter builds the wrapped adapter lazily, after the test has set
// the fake up.
func (f *fakeObserver) claudeAdapter() *claude.Adapter {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.adapter == nil {
		cfg := claude.Config{ClaudeBin: "/opt/test/claude", Settings: f.settings, UsageFile: f.usageFile, Log: slog.New(slog.DiscardHandler)}
		if f.noClaude {
			cfg.ClaudeBin = ""
			cfg.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
		}
		f.adapter = claude.New(cfg)
	}
	return f.adapter
}

var idleRun = node.Run{
	Key:      "pid:1:1",
	PID:      1,
	Activity: model.ActivityNeedsYou,
	Because:  model.BecauseTurnDone,
	Detail:   "turn done",
	// ChangedAt is the registry's hint; staleness must clear it.
	ChangedAt: time.Date(2026, 10, 2, 9, 0, 0, 0, time.UTC),
}

func (f *fakeObserver) ID() string { return f.claudeAdapter().ID() }

func (f *fakeObserver) Auth(_ context.Context, env []string, _ harness.Reason) (harness.Auth, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	f.authEnv = env
	if f.authErr != nil {
		return harness.Auth{}, f.authErr
	}
	auth := f.auths[min(f.asked, len(f.auths))-1]
	return auth, nil
}

func (f *fakeObserver) Name() string { return f.claudeAdapter().Name() }

func (f *fakeObserver) Observe(ctx context.Context) (harness.Observation, error) {
	f.mu.Lock()
	f.calls++
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	var err error
	if len(f.queue) > 0 {
		err, f.queue = f.queue[0], f.queue[1:]
	}
	gate, runs, due := f.gate, f.runs, f.due
	f.mu.Unlock()
	if runs == nil {
		runs = []node.Run{idleRun}
	}
	defer func() {
		f.mu.Lock()
		f.active--
		f.mu.Unlock()
	}()

	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			f.mu.Lock()
			f.sawCancel = true
			f.mu.Unlock()
			return harness.Observation{}, ctx.Err()
		}
	}
	if err != nil {
		return harness.Observation{}, err
	}
	// Each run names its harness, as the adapter's do.
	runs = slices.Clone(runs)
	for i := range runs {
		runs[i].Harness = claude.ID
	}
	return harness.Observation{Runs: runs, Skipped: 2, Ignored: 1, Path: "/opt/test/claude", Due: due}, nil
}

func (f *fakeObserver) Launch(spec node.RunSpec) (harness.Command, error) {
	cmd, err := f.claudeAdapter().Launch(spec)
	cmd.Says = f.says
	return cmd, err
}

func (f *fakeObserver) Matches(argv []string) bool { return f.claudeAdapter().Matches(argv) }

func (f *fakeObserver) Interpret(e model.HookEvent) harness.Signal {
	return f.claudeAdapter().Interpret(e)
}

func (f *fakeObserver) HooksInstalled() bool { return f.claudeAdapter().HooksInstalled() }

func (f *fakeObserver) Rules() harness.Rules { return f.claudeAdapter().Rules() }

func (f *fakeObserver) End() (syscall.Signal, time.Duration) { return f.claudeAdapter().End() }

func (f *fakeObserver) Carried(argv []string) []string { return f.claudeAdapter().Carried(argv) }

func (f *fakeObserver) CarriedArgs(argv []string) []string {
	return f.claudeAdapter().CarriedArgs(argv)
}

func (f *fakeObserver) Inherited(env []string) []string { return f.claudeAdapter().Inherited(env) }

func (f *fakeObserver) Refuses(argv []string) string { return f.claudeAdapter().Refuses(argv) }

func (*fakeObserver) ConfigDir() string { return "/Users/test/.claude" }

func (f *fakeObserver) UsageFile() string { return f.claudeAdapter().UsageFile() }

func (f *fakeObserver) ReadUsage() (harness.Usage, bool, error) { return f.claudeAdapter().ReadUsage() }

func (f *fakeObserver) RefetchesAfter() time.Duration { return f.claudeAdapter().RefetchesAfter() }

func (*fakeObserver) InstalledVersion(path string) string {
	if path == "/opt/test/claude" {
		return "2.1.301"
	}
	return ""
}

func (f *fakeObserver) reader() harness.Transcripts {
	if f.transcripts == nil {
		return noTranscripts{}
	}
	return f.transcripts
}

func (f *fakeObserver) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return f.reader().Read(ctx, q)
}

func (f *fakeObserver) Running(q node.WorkQuery) (model.WorkCounts, []string) {
	return f.reader().Running(q)
}

func (f *fakeObserver) KeepWork(n int) { f.reader().KeepWork(n) }

func (f *fakeObserver) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	return f.reader().Work(ctx, q)
}

func (f *fakeObserver) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	return f.reader().Facts(ctx, q)
}

func (f *fakeObserver) Recheck(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rechecks = append(f.rechecks, key)
}

func (f *fakeObserver) RefreshUsage(ctx context.Context) error {
	f.mu.Lock()
	f.refreshes++
	refresh := f.refresh
	f.mu.Unlock()
	if refresh == nil {
		return nil
	}
	return refresh(ctx)
}

func (f *fakeObserver) refreshCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refreshes
}

func (f *fakeObserver) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// hold makes every later call wait for a value on the returned gate.
func (f *fakeObserver) hold() chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = make(chan struct{})
	return f.gate
}

func (f *fakeObserver) fail(errs ...error) {
	f.mu.Lock()
	f.queue = append(f.queue, errs...)
	f.mu.Unlock()
}

func newNode(obs *fakeObserver, opts Options) *Node {
	return New(harness.NewRegistry(obs), opts)
}

// The node lends its harness's rule for the arguments a resume carries, so
// the API records only those in attn.db; a harness it doesn't run says
// false.
func TestNodeCarried(t *testing.T) {
	obs := &fakeObserver{}
	n := newNode(obs, Options{Log: slog.New(slog.DiscardHandler)})
	argv := []string{"--model", "opus", "a prompt"}
	want := obs.claudeAdapter().CarriedArgs(argv)
	if got, ok := n.Carried(claude.ID, argv); !ok || !slices.Equal(got, want) {
		t.Errorf("Carried(%q) = %q, %v; want %q", claude.ID, got, ok, want)
	}
	if got, ok := n.Carried(claude.ID, []string{"--model", "opus", "--", "a prompt"}); !ok || !slices.Equal(got, []string{"--model", "opus"}) {
		t.Errorf("Carried after -- = %q, %v; want --model opus", got, ok)
	}
	if _, ok := n.Carried("other", argv); ok {
		t.Error("a harness the node doesn't run said it carries arguments")
	}
}

// recalling is a harness that says what a run that is gone was on.
type recalling struct {
	*fakeObserver
	asked []node.LostRun
}

func (r *recalling) Recall(_ context.Context, run node.LostRun) (node.Recalled, error) {
	r.asked = append(r.asked, run)
	return node.Recalled{Session: "s", Prompted: true}, nil
}

// What a run that is gone was on is its harness's to say; a harness that has nothing
// to say of it, or that the node doesn't run, is an error, not a run that had none.
func TestNodeRecall(t *testing.T) {
	r := &recalling{fakeObserver: &fakeObserver{}}
	n := New(harness.NewRegistry(r), Options{Log: slog.New(slog.DiscardHandler)})
	run := node.LostRun{Harness: claude.ID, Key: "pid:1:1", Args: []string{"-i"}}
	if got, err := n.Recall(t.Context(), run); err != nil || got != (node.Recalled{Session: "s", Prompted: true}) || !reflect.DeepEqual(r.asked, []node.LostRun{run}) {
		t.Errorf("%+v, %v, asked %+v", got, err, r.asked)
	}
	other := newNode(&fakeObserver{}, Options{Log: slog.New(slog.DiscardHandler)})
	for _, id := range []string{claude.ID, "other"} {
		if got, err := other.Recall(t.Context(), node.LostRun{Harness: id}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("%s: %+v, %v", id, got, err)
		}
	}
}

// start runs a node over obs in the current synctest bubble until the
// test ends, and waits for its first attempt.
func start(t *testing.T, obs *fakeObserver) *Node {
	t.Helper()
	return startLogging(t, obs, io.Discard)
}

// startLogging is start with the node logging JSON lines to w.
func startLogging(t *testing.T, obs *fakeObserver, w io.Writer) *Node {
	t.Helper()
	n := newNode(obs, Options{Host: "test-mac", Log: slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := n.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v, want context.Canceled", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
	return n
}

func wantCalls(t *testing.T, obs *fakeObserver, want int, when string) {
	t.Helper()
	synctest.Wait()
	if got := obs.callCount(); got != want {
		t.Errorf("%s: %d attempts, want %d", when, got, want)
	}
}

// Info lists "focus" and "launchd" only on macOS.
func TestInfo(t *testing.T) {
	info := newNode(&fakeObserver{}, Options{Host: "test-mac", Log: slog.Default()}).Info()
	want := []node.HarnessInfo{{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "usage", "versions"}}}
	if info.ID != "local" || info.Host != "test-mac" || !reflect.DeepEqual(info.Harnesses, want) {
		t.Errorf("Info = %+v", info)
	}
	caps := []string{"runs", "conversations", "titles", "hooks", "usage", "processes", "transcripts"}
	if runtime.GOOS == "darwin" {
		caps = append(caps, "focus", "launchd")
	}
	if !slices.Equal(info.Capabilities, caps) {
		t.Errorf("capabilities %v, want %v", info.Capabilities, caps)
	}
}

func TestIdleCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		start(t, obs)
		wantCalls(t, obs, 1, "at start")
		time.Sleep(15*time.Second - time.Millisecond)
		wantCalls(t, obs, 1, "just before 15s")
		time.Sleep(time.Millisecond)
		wantCalls(t, obs, 2, "at 15s")
		time.Sleep(15 * time.Second)
		wantCalls(t, obs, 3, "at 30s")
	})
}

func TestWatchedCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		n.SetWatched(true) // the first attempt just ended: no extra one
		wantCalls(t, obs, 1, "watched right after an attempt")
		time.Sleep(2 * time.Second)
		wantCalls(t, obs, 2, "2s later")
		time.Sleep(2 * time.Second)
		wantCalls(t, obs, 3, "4s later")
		if got := n.Snapshot().Health.Interval; got != 2*time.Second {
			t.Errorf("interval = %s while watched", got)
		}

		n.SetWatched(false)
		time.Sleep(14 * time.Second)
		wantCalls(t, obs, 3, "unwatched, 14s after")
		time.Sleep(time.Second)
		wantCalls(t, obs, 4, "unwatched, 15s after")
	})
}

// A harness says when it should be looked at next, and is, before its turn.
func TestObservedWhenDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{due: time.Now().Add(5 * time.Second)}
		start(t, obs)
		obs.mu.Lock()
		obs.due = time.Time{}
		obs.mu.Unlock()
		time.Sleep(5*time.Second - time.Millisecond)
		wantCalls(t, obs, 1, "before it is due")
		time.Sleep(time.Millisecond)
		wantCalls(t, obs, 2, "as it is due")
		time.Sleep(14 * time.Second)
		wantCalls(t, obs, 2, "14s later")
		time.Sleep(time.Second)
		wantCalls(t, obs, 3, "15s later")
	})
}

func TestSetWatchedAfterIdlingObservesAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		time.Sleep(5 * time.Second)
		n.SetWatched(true)
		wantCalls(t, obs, 2, "watching after 5s idle")
	})
}

func TestRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)

		time.Sleep(time.Second)
		if err := n.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		wantCalls(t, obs, 1, "Refresh 1s after an attempt")

		time.Sleep(time.Second)
		gate := obs.hold()
		refreshed := make(chan error, 1)
		go func() { refreshed <- n.Refresh(t.Context()) }()
		synctest.Wait()
		select {
		case err := <-refreshed:
			t.Fatalf("Refresh returned %v before the attempt completed", err)
		default:
		}
		wantCalls(t, obs, 2, "Refresh 2s after an attempt")
		gate <- struct{}{}
		if err := <-refreshed; err != nil {
			t.Fatal(err)
		}
	})
}

// Look is content with no look that began before it: neither one just made nor
// the one under way, whose reading may be older. It says why its harness couldn't
// be observed.
func TestLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		time.Sleep(freshFor / 4)
		if err := n.Look(t.Context(), claude.ID); err != nil {
			t.Fatal(err)
		}
		wantCalls(t, obs, 2, "a Look half a second after an attempt")

		gate := obs.hold()
		go func() { _ = n.Look(t.Context(), claude.ID) }()
		synctest.Wait()
		wantCalls(t, obs, 3, "one under way")
		looked := make(chan error, 1)
		go func() { looked <- n.Look(t.Context(), claude.ID) }()
		synctest.Wait()
		obs.mu.Lock()
		obs.queue = []error{errors.New("not now")}
		obs.mu.Unlock()
		gate <- struct{}{}
		synctest.Wait()
		select {
		case err := <-looked:
			t.Fatalf("Look returned %v as the attempt before it ended", err)
		default:
		}
		wantCalls(t, obs, 4, "a Look as another was under way")
		gate <- struct{}{}
		if err := <-looked; err == nil || !strings.Contains(err.Error(), "not now") {
			t.Errorf("Look of a harness that can't be observed = %v, want why", err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := n.Look(ctx, claude.ID); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Look at one that doesn't answer = %v, want its deadline", err)
		}
		if err := n.Look(t.Context(), "other"); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Look at a harness the node doesn't run = %v", err)
		}
		close(gate)
	})
}

func TestRefreshGivesUpWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		gate := obs.hold()
		time.Sleep(3 * time.Second)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := n.Refresh(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Refresh = %v, want its deadline", err)
		}
		close(gate)
	})
}

// However often it is kicked, a blocked observer is never called twice
// at once.
func TestAttemptsNeverOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{gate: make(chan struct{})}
		n := newNode(obs, Options{Host: "test-mac", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() { _ = n.Run(ctx) }()
		synctest.Wait()

		for range 3 {
			go func() { _ = n.Refresh(ctx) }()
			n.SetWatched(true)
			n.SetWatched(false)
			time.Sleep(20 * time.Second)
		}
		synctest.Wait()
		obs.mu.Lock()
		calls, maxActive := obs.calls, obs.maxActive
		obs.mu.Unlock()
		if calls != 1 || maxActive != 1 {
			t.Errorf("%d calls, %d at once; want 1 blocked call", calls, maxActive)
		}
		close(obs.gate)
	})
}

func TestStalenessAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		ok := n.Snapshot()
		if len(ok.Runs) != 1 || ok.Runs[0].Activity != model.ActivityNeedsYou || ok.Runs[0].ChangedAt.IsZero() {
			t.Fatalf("after a success: %+v", ok.Runs)
		}

		// Idle cadence: stale after 45s without a success.
		obs.fail(errors.New("claude agents --json: exit status 1: boom\nmore"), errors.New("again"), errors.New("again"))
		time.Sleep(30 * time.Second) // two failed attempts
		synctest.Wait()
		if r := n.Snapshot().Runs[0]; r.Activity != model.ActivityNeedsYou {
			t.Errorf("before the threshold the run is %s", r.Activity)
		}
		time.Sleep(15*time.Second + time.Millisecond) // a third failure, 45s after the success
		synctest.Wait()
		s := n.Snapshot()
		r := s.Runs[0]
		if !s.Health.Harness("claude").Stale || r.Activity != model.ActivityUnknown || r.Because != "" || !r.ChangedAt.IsZero() || r.Detail != "unknown: again" {
			t.Errorf("past the threshold: stale %t, %+v", s.Health.Harness("claude").Stale, r)
		}

		time.Sleep(15 * time.Second) // the queue is empty: a success
		synctest.Wait()
		s = n.Snapshot()
		if r := s.Runs[0]; s.Health.Harness("claude").Stale || r.Activity != model.ActivityNeedsYou || r.Detail != "turn done" {
			t.Errorf("after recovering: stale %t, %+v", s.Health.Harness("claude").Stale, r)
		}
	})
}

// Watching starts 12s after an idle observation, past the watched
// threshold (10s). Until an attempt at the new pace completes, the
// observation is judged by the idle pace it was made at; after that, the
// watched threshold applies.
func TestWatchingAfterIdleKeepsTheView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		st, err := state.New(state.Options{Start: time.Now(), NodeID: "local", Harnesses: n.Info().Harnesses, Store: sqlitetest.Open(t), Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		st.Apply(n.Snapshot(), time.Now())
		before := st.Agents().Agents[0]
		seq := st.Seq()

		time.Sleep(12 * time.Second)
		// The watched attempt will fail once let through.
		obs.fail(errors.New("boom"))
		gate := obs.hold()
		n.SetWatched(true)
		synctest.Wait() // the attempt SetWatched asked for is held
		wantCalls(t, obs, 2, "watching after 12s idle")
		snap := n.Snapshot()
		if snap.Health.Harness("claude").Stale || snap.Runs[0].Activity != model.ActivityNeedsYou {
			t.Fatalf("before the watched attempt: stale %t, %s", snap.Health.Harness("claude").Stale, snap.Runs[0].Activity)
		}
		if st.Apply(snap, time.Now()) || st.Seq() != seq {
			t.Errorf("the cadence change alone changed the state: seq %d, was %d", st.Seq(), seq)
		}
		if a := st.Agents().Agents[0]; a.Activity != before.Activity || !a.Since.Equal(before.Since) {
			t.Errorf("agent %s since %s, was %s since %s", a.Activity, a.Since, before.Activity, before.Since)
		}
		if trust := st.Status(time.Now()).Trust; trust.Level != model.TrustOK {
			t.Errorf("trust %s %q", trust.Level, trust.Summary)
		}

		// Once an attempt at the watched pace has failed, the 12s-old
		// success is judged by that pace.
		close(gate)
		synctest.Wait()
		if s := n.Snapshot(); !s.Health.Harness("claude").Stale || s.Runs[0].Activity != model.ActivityUnknown {
			t.Errorf("after a failed watched attempt: stale %t, %s", s.Health.Harness("claude").Stale, s.Runs[0].Activity)
		}
	})
}

// A success under the watched cadence counts for the idle threshold once
// nobody watches, so slowing down never makes a view stale early.
func TestUnwatchingKeepsTheView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		n.SetWatched(true)
		time.Sleep(2 * time.Second) // a watched success
		synctest.Wait()
		n.SetWatched(false)
		time.Sleep(12 * time.Second) // past the watched threshold, before the next idle attempt
		synctest.Wait()
		if s := n.Snapshot(); s.Health.Harness("claude").Stale || s.Runs[0].Activity != model.ActivityNeedsYou {
			t.Errorf("12s after the last watched success: stale %t, %s", s.Health.Harness("claude").Stale, s.Runs[0].Activity)
		}
	})
}

// Staleness leaves an ended run ended rather than marking it unknown.
func TestStalenessLeavesEndedRunsEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ended := node.Run{Key: "bg:a1b2c3d4", Harness: claude.ID, Kind: model.KindBackground, Activity: model.ActivityEnded, Detail: "stopped"}
		obs := &fakeObserver{runs: []node.Run{idleRun, ended}}
		n := start(t, obs)
		obs.fail(errors.New("boom"), errors.New("boom"), errors.New("boom"))
		time.Sleep(45*time.Second + time.Millisecond)
		synctest.Wait()
		s := n.Snapshot()
		if !s.Health.Harness("claude").Stale || s.Runs[0].Activity != model.ActivityUnknown || !reflect.DeepEqual(s.Runs[1], ended) {
			t.Errorf("stale %t, runs %+v", s.Health.Harness("claude").Stale, s.Runs)
		}
	})
}

// With no success yet, a failure leaves nothing to show and says so.
func TestFailureBeforeAnySuccess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		obs.fail(errors.New("claude not found on PATH"))
		n := start(t, obs)
		s := n.Snapshot()
		if len(s.Runs) != 0 || !s.Health.Harness("claude").Stale || s.Health.Harness("claude").ConsecutiveFailures != 1 || !s.Health.Harness("claude").LastSuccess.IsZero() {
			t.Errorf("snapshot = %+v", s)
		}
	})
}

// The failing, recovered and per-attempt debug lines all name the harness.
func TestPollLogsNameTheHarness(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		obs.fail(errors.New("boom"))
		var logs syncBuffer
		startLogging(t, obs, &logs)
		time.Sleep(30 * time.Second) // the queue is empty: a success, then another
		synctest.Wait()
		for _, want := range []string{
			`"msg":"poll failing","harness":"claude","err":"boom"`,
			`"msg":"poll recovered","harness":"claude"`,
			`"msg":"observed","harness":"claude","runs":1`,
		} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("no %s in:\n%s", want, logs.String())
			}
		}
	})
}

// A poll's exit error names the status, never the child's stderr, which can
// quote settings or prompts; the log and the served health say the same.
func TestPollErrorKeepsStderrOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		obs.fail(fmt.Errorf("claude agents --json: %w", &procutil.ExitError{Code: 1, Stderr: "SECRET-SETTINGS"}))
		var logs syncBuffer
		n := startLogging(t, obs, &logs)
		h := n.Snapshot().Health.Harness("claude")
		if h.LastError != "exit status 1" || strings.Contains(logs.String(), "SECRET-SETTINGS") {
			t.Errorf("health %q, log:\n%s\nwant exit status 1 and no stderr", h.LastError, logs.String())
		}
	})
}

// A stale poll's run detail derives from the sanitized LastError, so a
// child's stderr never reaches a run's detail (or the node record log).
func TestStaleDetailKeepsStderrOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		var logs syncBuffer
		n := startLogging(t, obs, &logs)
		err := fmt.Errorf("claude agents --json: %w", &procutil.ExitError{Code: 1, Stderr: "SECRET-SETTINGS"})
		obs.fail(err, err, err, err, err)
		time.Sleep(3*idleInterval + 20*time.Second)
		synctest.Wait()
		s := n.Snapshot()
		if len(s.Runs) == 0 {
			t.Fatal("no runs after a success")
		}
		if d := s.Runs[0].Detail; strings.Contains(d, "SECRET-SETTINGS") || !strings.Contains(d, "exit status 1") {
			t.Errorf("detail %q, want exit status 1 and no stderr", d)
		}
	})
}

func TestHealth(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now()
		obs := &fakeObserver{}
		n := start(t, obs)
		got := n.Snapshot().Health
		want := node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{{
			Harness: "claude", LastAttempt: t0, LastSuccess: t0,
			Skipped: 2, Ignored: 1, Path: "/opt/test/claude", Version: "2.1.301",
			Usage: model.UsageSource{Error: "no such file or directory"}, // the fake has no global config
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("after a success:\n got %+v\nwant %+v", got, want)
		}

		obs.fail(errors.New("first line\nsecond line"), errors.New("still failing"))
		time.Sleep(15 * time.Second)
		synctest.Wait()
		h := n.Snapshot().Health.Harness("claude")
		t1 := t0.Add(15 * time.Second)
		if h.ConsecutiveFailures != 1 || !h.FailingSince.Equal(t1) || h.LastError != "first line" || !h.LastSuccess.Equal(t0) {
			t.Errorf("after a failure: %+v", h)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		h = n.Snapshot().Health.Harness("claude")
		if h.ConsecutiveFailures != 2 || !h.FailingSince.Equal(t1) || h.LastError != "still failing" {
			t.Errorf("after a second failure: %+v", h)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		h = n.Snapshot().Health.Harness("claude")
		if h.ConsecutiveFailures != 0 || !h.FailingSince.IsZero() || h.LastError != "" || !h.LastSuccess.Equal(t0.Add(45*time.Second)) {
			t.Errorf("after recovering: %+v", h)
		}
	})
}

func TestSetWatchedSignalsChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := start(t, &fakeObserver{})
		<-n.Changed() // the first attempt's
		n.SetWatched(true)
		select {
		case <-n.Changed():
		default:
			t.Fatal("a cadence change isn't signalled")
		}
		if got := n.Snapshot().Health.Interval; got != 2*time.Second {
			t.Errorf("interval %s after SetWatched(true)", got)
		}
	})
}

func TestChangedIsSignalledAndCoalesces(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{}
		n := start(t, obs)
		time.Sleep(45 * time.Second) // three more attempts, nobody reading
		synctest.Wait()
		select {
		case <-n.Changed():
		default:
			t.Fatal("no change signalled")
		}
		select {
		case <-n.Changed():
			t.Error("a backlog of change signals")
		default:
		}
	})
}

func TestRunStopsOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		obs := &fakeObserver{gate: make(chan struct{})}
		n := newNode(obs, Options{Host: "test-mac", Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- n.Run(ctx) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run = %v", err)
			}
		default:
			t.Fatal("Run still running after cancel")
		}
		obs.mu.Lock()
		defer obs.mu.Unlock()
		if !obs.sawCancel {
			t.Error("the attempt in flight never saw the cancellation")
		}
	})
}

// The control plane looks at what time alone changes, such as the chief's desk, as
// it hears of a poll, so one that changed nothing is told of too.
func TestAnIdlePollSignalsChanged(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := start(t, &fakeObserver{runs: []node.Run{idleRun}})
		n.SetWatched(true)
		time.Sleep(2 * time.Second) // for the first polls, and what they refresh
		synctest.Wait()
		for i := range 3 {
			for len(n.Changed()) > 0 {
				<-n.Changed()
			}
			time.Sleep(2 * time.Second)
			synctest.Wait()
			if len(n.Changed()) == 0 {
				t.Fatalf("unchanged poll %d didn't signal", i+1)
			}
		}
	})
}
