package local

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// guard is a plugin whose replies need looks: AtPrompt answers with spots, one a
// look, or an error where there are none left or the run isn't at its prompt, and
// PromptsSince with record.
type guard struct {
	*plugin
	spots  []harness.Spot
	record []string
	asked  int // PromptsSince
}

func (*guard) Replies() {}

func (g *guard) AtPrompt(_ context.Context, run node.Run) (harness.Spot, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.spots) == 0 || run.Activity != model.ActivityNeedsYou {
		return harness.Spot{}, errors.New("it asks something")
	}
	spot := g.spots[0]
	g.spots = g.spots[1:]
	return spot, nil
}

func (g *guard) PromptsSince(_ context.Context, _ node.Run, from harness.Spot) ([]string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked++
	return g.record[min(int(from.Size), len(g.record)):], nil
}

// takes has the harness record text as a prompt.
func (g *guard) takes(text string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record = append(g.record, model.PromptHash(text))
}

// guardedRun is the run r-1 as the harness has it, doing a.
func guardedRun(a model.Activity, b model.Because) node.Run {
	run := pluginRun(queuedSession, a, b, time.Now())
	run.Key, run.PID, run.StartedAt, run.Pane = queuedRunKey, 4343, time.UnixMicro(1000000), node.Pane{}
	run.Terminal = model.TerminalTmux
	return run
}

func newGuarded(t *testing.T, spots ...harness.Spot) (*guard, *fakeRuntime, *Node) {
	t.Helper()
	g := &guard{plugin: &plugin{installed: true}, spots: spots, record: []string{"earlier"}}
	rt := &fakeRuntime{sessions: []tmux.Session{{ID: "r-1", PID: 4343}}}
	g.set(guardedRun(model.ActivityNeedsYou, model.BecauseTurnDone))
	n := New(harness.NewRegistry(g), Options{Host: "test-mac", Runtime: rt, Log: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = n.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
	return g, rt, n
}

// A reply between two looks that agree is typed, and the harness's own record confirms
// it, once: not what was there before, and not where the hooks said so first.
func TestGuardedReply(t *testing.T) {
	for _, hookFirst := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			at := harness.Spot{Step: 7, Size: 1}
			g, rt, n := newGuarded(t, at, at)
			if err := n.Send(t.Context(), "r-1", node.Reply{ID: "o-1", Text: "go on\nthen \n"}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rt.sent, []string{"r-1 go on\nthen"}) {
				t.Errorf("typed %q", rt.sent)
			}
			wait(time.Second)
			if got := n.Snapshot().Prompts[queuedRunKey]; len(got) != 0 || len(rt.took) != 0 {
				t.Errorf("before the harness took it: %+v, and the runtime was told so of %q", got, rt.took)
			}
			if hookFirst {
				e := pluginEvent("h-1", "started", queuedSession, time.Now())
				e.PromptHash = model.PromptHash("go on\nthen")
				n.Ingest(e)
			}
			g.takes("go on\nthen")
			wait(recordFor)
			got := n.Snapshot().Prompts[queuedRunKey]
			if len(got) != 1 || got[0].Hash != model.PromptHash("go on\nthen") {
				t.Errorf("confirmed by %+v", got)
			}
			if !slices.Equal(rt.took, []string{"r-1"}) {
				t.Errorf("the runtime was told that %q took theirs", rt.took)
			}
			asked := g.asked
			if wait(recordFor); g.asked != asked {
				t.Error("its record is still read")
			}
		})
	}
}

// The node's last look can be from before the turn's end that a hook told of: the look
// before the paste waits a moment for a newer one, of the same run.
func TestGuardedReplyJustAfterATurn(t *testing.T) {
	at := harness.Spot{Step: 7, Size: 1}
	done := guardedRun(model.ActivityNeedsYou, model.BecauseTurnDone)
	other, elsewhere := done, done
	other.StartedAt = other.StartedAt.Add(time.Hour)
	elsewhere.Conversation.SessionID = "q2"
	for _, tt := range []struct {
		name string
		then *node.Run // after a second; nil for no change
		want error
		in   time.Duration // the most it may take
	}{
		{"its turn is over", &done, nil, 2500 * time.Millisecond},
		{"it goes on", nil, node.ErrNotReady, promptFor},
		{"another process", &other, node.ErrNotReady, 2500 * time.Millisecond},
		{"another conversation", &elsewhere, node.ErrNotReady, 2500 * time.Millisecond},
	} {
		synctest.Test(t, func(t *testing.T) {
			g, rt, n := newGuarded(t, at, at)
			g.set(guardedRun(model.ActivityRunning, ""))
			poll(t, n)
			if tt.then != nil {
				time.AfterFunc(time.Second, func() { g.set(*tt.then) })
			}
			began := time.Now()
			err := n.Send(t.Context(), "r-1", node.Reply{ID: "o-1", Text: "go on"})
			if took := time.Since(began); !errors.Is(err, tt.want) || took > tt.in {
				t.Errorf("%s: Send = %v after %v, want %v within %v", tt.name, err, took, tt.want, tt.in)
			}
			var want []string
			if tt.want == nil {
				want = []string{"r-1 go on"}
			}
			if !slices.Equal(rt.sent, want) {
				t.Errorf("%s: typed %q, want %q", tt.name, rt.sent, want)
			}
		})
	}
}

// Nothing is submitted unless both looks agree that it waits at its prompt.
func TestGuardedReplyRefused(t *testing.T) {
	at := harness.Spot{Step: 7}
	for _, tt := range []struct {
		name  string
		spots []harness.Spot
		want  error
	}{
		{"it asks at the first look", nil, node.ErrNotReady},
		{"it asks at the second", []harness.Spot{at}, node.ErrNoEnter},
		{"it moved on between them", []harness.Spot{at, {Step: 8}}, node.ErrNoEnter},
	} {
		synctest.Test(t, func(t *testing.T) {
			g, rt, n := newGuarded(t, tt.spots...)
			if err := n.Send(t.Context(), "r-1", node.Reply{ID: "o-1", Text: "go on"}); !errors.Is(err, tt.want) {
				t.Errorf("%s: Send = %v, want %v", tt.name, err, tt.want)
			}
			if wait(recordFor); len(rt.sent) != 0 || g.asked != 0 {
				t.Errorf("%s: submitted %q, and its record was read %d times", tt.name, rt.sent, g.asked)
			}
			g.set()
			poll(t, n)
			if err := n.Send(t.Context(), "r-1", node.Reply{ID: "o-2", Text: "go on"}); !errors.Is(err, node.ErrNoRun) || len(rt.sent) != 0 {
				t.Errorf("%s: a run not seen: %v, typed %q", tt.name, err, rt.sent)
			}
		})
	}
}
