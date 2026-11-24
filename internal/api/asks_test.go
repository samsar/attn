package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// yourRun is the nth agent of yours, each in its own conversation.
func yourRun(n int) node.Run {
	r := testRun(fmt.Sprintf("pid:%d:%d", n, n), model.ActivityRunning, "")
	r.Conversation.SessionID = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
	return r
}

// yourRuns are your first n agents.
func yourRuns(n int) []node.Run {
	runs := make([]node.Run, 0, n)
	for i := range n {
		runs = append(runs, yourRun(i+1))
	}
	return runs
}

// asksStar is whether the board, read now, asks for a star.
func (f *fixture) asksStar(t *testing.T) bool {
	t.Helper()
	return decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board", nil), "application/json").AskStar
}

// askedStar posts that a client asked for a star, and answers the ask.
func (f *fixture) askedStar(t *testing.T) model.Ask {
	t.Helper()
	return decode[model.Ask](t, f.send(t, http.MethodPost, "/v1/asks/star", nil, ""), "application/json")
}

// The board asks for a star once attn keeps five agents, counting every one
// it has known, on the board or not; asked once, it never asks again, and
// asking again answers the first ask. The watch streams hear of the ask.
func TestAskStar(t *testing.T) {
	f := newFixture(t, nil, yourRuns(4)...)
	if f.asksStar(t) {
		t.Fatal("four agents ask")
	}
	f.node.set(yourRuns(5)...)
	f.srv.Sync()
	if !f.asksStar(t) {
		t.Fatal("five agents don't ask")
	}
	// The fifth's process ends: attn keeps it, so it counts.
	f.node.set(yourRuns(4)...)
	f.srv.Sync()
	if !f.asksStar(t) {
		t.Error("an agent whose process ended isn't counted")
	}
	seq := f.srv.opts.State.Seq()
	if ask := f.askedStar(t); ask.Name != model.AskStar || !ask.AskedAt.Equal(testNow) {
		t.Errorf("asked: %+v", ask)
	}
	if f.srv.opts.State.Seq() <= seq {
		t.Error("the watch streams weren't told")
	}
	f.node.set(yourRuns(8)...)
	f.srv.Sync()
	if f.asksStar(t) {
		t.Error("asked, it asks again")
	}
	f.srv.opts.Now = func() time.Time { return testNow.Add(time.Hour) }
	if ask := f.askedStar(t); !ask.AskedAt.Equal(testNow) {
		t.Errorf("asked again: %+v, want the first ask", ask)
	}
}

// ask_star: false in config.yaml turns the ask off, on the board and in a
// run's answer, as its save is read.
func TestAskStarTurnedOff(t *testing.T) {
	f := newFixture(t, nil, yourRuns(6)...)
	if !f.asksStar(t) {
		t.Fatal("six agents don't ask")
	}
	if err := os.WriteFile(f.config, []byte("ask_star: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.opts.Keys.(*config.Keys).Reload()
	if f.asksStar(t) {
		t.Error("turned off, the board asks")
	}
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		return node.Started{ID: spec.ID}, nil
	}
	if res := decode[model.RunResult](t, f.startRun(t, "k-1", runBody(t, model.RunRequest{Dir: t.TempDir()})), "application/json"); res.AskStar {
		t.Error("turned off, a run's answer asks")
	}
}

// A run's answer says what the board would: the run that makes the fifth
// agent asks.
func TestStartRunAsksForAStar(t *testing.T) {
	f := newFixture(t, nil, yourRuns(4)...)
	fifth := yourRun(5)
	f.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		fifth.Terminal, fifth.RunID = model.TerminalTmux, spec.ID
		f.node.set(append(yourRuns(4), fifth)...)
		return node.Started{ID: spec.ID, Key: fifth.Key}, nil
	}
	rec := f.startRun(t, "k-1", runBody(t, model.RunRequest{Dir: t.TempDir()}))
	if res := decode[model.RunResult](t, rec, "application/json"); res.Agent == nil || !res.AskStar {
		t.Errorf("the fifth agent's run: %+v", res)
	}
}

// The chief's desks aren't agents of yours: four of yours and a desk don't
// ask, a fifth of yours does.
func TestAskStarLeavesTheChiefOut(t *testing.T) {
	c := newChiefFixture(t, yourRuns(4)...)
	if code, _, why := c.ask(t, "k-chief-1", ""); code != http.StatusCreated {
		t.Fatalf("start the desk: %d %s", code, why)
	}
	if c.asksStar(t) {
		t.Fatal("four agents and the desk ask")
	}
	c.node.mu.Lock()
	runs := append(slices.Clone(c.node.snap.Runs), yourRun(5))
	c.node.mu.Unlock()
	c.node.set(runs...)
	c.srv.Sync()
	if !c.asksStar(t) {
		t.Error("five agents and the desk don't ask")
	}
}
