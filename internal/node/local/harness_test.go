package local

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// bare is a harness with only the core interface: no hooks, transcripts,
// ending, arguments, usage or versions.
type bare struct {
	id  string
	obs *fakeObserver
}

func (b bare) ID() string   { return b.id }
func (b bare) Name() string { return "Bare " + b.id }
func (b bare) Observe(ctx context.Context) (harness.Observation, error) {
	return b.obs.Observe(ctx)
}
func (b bare) Launch(spec node.RunSpec) (harness.Command, error) { return b.obs.Launch(spec) }
func (bare) Matches([]string) bool                               { return false }

// runBare runs a node over b in the current synctest bubble until the test
// ends, and waits for its first observation.
func runBare(t *testing.T, b bare, opts Options) *Node {
	t.Helper()
	opts.Log = slog.New(slog.DiscardHandler)
	n := New(harness.NewRegistry(b), opts)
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

// The node does without each optional part a harness lacks: hooks,
// arguments (so a move is refused), ending, inherited variables, usage
// and transcripts.
func TestAHarnessWithTheCoreAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.UnixMicro(1_700_000_000_000_000)
		yourRun := yours(4242, began)
		procs := &fakeProcesses{
			procs: []platform.Proc{{PID: 4242, Start: began}},
			args:  map[int][]string{4242: {"claude", "--model", "opus"}},
			env:   map[int][]string{4242: {"CLAUDECODE=1", "CLAUDE_PID=9"}},
		}
		b := bare{id: "bare", obs: &fakeObserver{runs: []node.Run{yourRun}}}
		n := runBare(t, b, Options{Processes: procs})

		if info := n.Info(); len(info.Harnesses) != 1 || info.Harnesses[0].ID != "bare" || info.Harnesses[0].Capabilities != nil {
			t.Errorf("Info = %+v", info.Harnesses)
		}
		n.Ingest(model.HookEvent{V: 1, ID: "e1", At: time.Now(), Event: claude.HookUserPromptSubmit, Ancestry: []string{yourRun.Key}})
		s := n.Snapshot()
		if r := s.Runs[0]; r.Activity != model.ActivityNeedsYou || r.By == node.ByHook || r.ArgsRead {
			t.Errorf("its run: %+v", r)
		}
		if h := s.Health.Harness("bare"); len(s.Usage) != 0 || h.Usage != (model.UsageSource{}) || h.Version != "" || h.Hooks.Installed {
			t.Errorf("usage %+v, health %+v", s.Usage, h)
		}
		if err := n.End(t.Context(), yourRun.Key); !errors.Is(err, errors.ErrUnsupported) || len(procs.signals()) != 0 {
			t.Errorf("End = %v, sent %v; want ErrUnsupported, nothing sent", err, procs.signals())
		}
		if got, err := n.LeftBehind(t.Context(), yourRun.Key, nil); err != nil || !slices.Equal(got, []string{"CLAUDECODE", "CLAUDE_PID"}) {
			t.Errorf("LeftBehind = %q, %v; want every variable, none passed over as another run's", got, err)
		}
		tr, err := n.Transcript(t.Context(), node.TranscriptQuery{Harness: "bare", SessionID: "s1"})
		if err != nil || !tr.Missing {
			t.Errorf("Transcript = %+v, %v; want it missing", tr, err)
		}
		if _, err := n.Search(t.Context(), node.SearchQuery{Harness: "bare", SessionID: "s1", Search: "zebra"}); !errors.Is(err, node.ErrNotSearched) {
			t.Errorf("Search = %v, want ErrNotSearched", err)
		}
		w, err := n.Work(t.Context(), node.WorkQuery{Harness: "bare", SessionID: "s1"})
		if err != nil || !w.Missing {
			t.Errorf("Work = %+v, %v; want it missing", w, err)
		}
		facts, err := n.Facts(t.Context(), node.FactsQuery{Harness: "bare", SessionID: "s1"})
		if err != nil || !facts.Missing {
			t.Errorf("Facts = %+v, %v; want it missing", facts, err)
		}
	})
}

// A spec or query naming a harness the node doesn't run starts and reads
// nothing.
func TestAHarnessTheNodeDoesntRun(t *testing.T) {
	rt := &fakeRuntime{}
	n := newNode(&fakeObserver{}, Options{Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	for _, id := range []string{"", "codex"} {
		if _, err := n.Start(t.Context(), node.RunSpec{ID: "r-1", Harness: id, Dir: "/tmp"}); !errors.Is(err, node.ErrCantStart) || !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Start of %q = %v, want ErrCantStart wrapping ErrNoHarness", id, err)
		}
		restart := node.RestartSpec{ID: "r-1", Harness: id, Dir: "/tmp", Replace: node.ProcessKey(4242, time.UnixMicro(1))}
		if _, err := n.Restart(t.Context(), restart); !errors.Is(err, node.ErrCantStart) || !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Restart of %q = %v, want ErrCantStart wrapping ErrNoHarness", id, err)
		}
		if _, err := n.Transcript(t.Context(), node.TranscriptQuery{Harness: id, SessionID: "s1"}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Transcript of %q = %v, want ErrNoHarness", id, err)
		}
		if _, err := n.Search(t.Context(), node.SearchQuery{Harness: id, SessionID: "s1", Search: "zebra"}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Search of %q = %v, want ErrNoHarness", id, err)
		}
		if _, err := n.Work(t.Context(), node.WorkQuery{Harness: id, SessionID: "s1"}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Work of %q = %v, want ErrNoHarness", id, err)
		}
		if _, err := n.Facts(t.Context(), node.FactsQuery{Harness: id, SessionID: "s1"}); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("Facts of %q = %v, want ErrNoHarness", id, err)
		}
	}
	if len(rt.created) != 0 || len(rt.respawned) != 0 {
		t.Errorf("started %v, %v; want nothing", rt.created, rt.respawned)
	}
}
