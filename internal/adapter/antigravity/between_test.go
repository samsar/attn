package antigravity

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// board is a daemon's state over n, as attn.db has it.
type board struct {
	w  *world
	n  *local.Node
	db store.Store
	*state.State
}

func (w *world) board(n *local.Node, db store.Store) *board {
	w.t.Helper()
	st, err := state.New(state.Options{Start: w.now, NodeID: "local", Harnesses: n.Info().Harnesses, Store: db, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		w.t.Fatal(err)
	}
	b := &board{w: w, n: n, db: db, State: st}
	b.Apply(n.Snapshot(), w.now)
	return b
}

// waits lets d pass, the board taking in what its node shows as it comes.
func (b *board) waits(d time.Duration) {
	for ; d > 0; d -= 100 * time.Millisecond {
		b.w.wait(100 * time.Millisecond)
		b.Apply(b.n.Snapshot(), b.w.now)
	}
}

// told is what the board has told of its one agent since the last call, which marks it seen.
func (b *board) told() []string {
	b.w.t.Helper()
	agents := b.Agents().Agents
	if len(agents) != 1 {
		b.w.t.Fatalf("%d agents, want 1", len(agents))
	}
	events, err := b.db.Events(b.w.t.Context(), agents[0].ID, 0, 100)
	if err != nil {
		b.w.t.Fatal(err)
	}
	var out []string
	for _, e := range slices.Backward(events) { // newest first
		var p struct{ Activity, Because string }
		if e.Type == store.EventSeen {
			out = nil
		} else if e.Type != store.EventActivity {
			out = append(out, e.Type)
		} else if err := json.Unmarshal(e.Payload, &p); err != nil {
			b.w.t.Fatal(err)
		} else {
			out = append(out, p.Activity+" "+p.Because)
		}
	}
	if agents[0].Unread != (len(out) > 0) {
		b.w.t.Errorf("unread %v after %q", agents[0].Unread, out)
	}
	if agents[0].Unread {
		if _, err := b.Act(agents[0].ID, model.ActionSeen, model.ActionRequest{}, b.w.now.String(), b.w.now); err != nil {
			b.w.t.Fatal(err)
		}
	}
	return out
}

// A turn over within a second, of which agy's hook tells the end alone, is news once: with
// that hook, without it, with one told late or twice, and across a new daemon and another agy.
func TestATurnNoLookSaw(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		var steps []written
		// turn is one of agy's: a prompt, and its reply 1.2 s later.
		turn := func() {
			began := w.now
			w.wait(1200 * time.Millisecond)
			steps = append(steps, at(began, len(steps), stepPrompt, statusDone), at(w.now, len(steps)+1, stepReply, statusDone))
			w.steps(convA, steps...)
			w.summary(convA, row{title: "Fix the tests"})
		}
		stop := func(n *local.Node, pid int) { w.hook(n, pid, HookStop, payloadOf(convA, convA, `"fullyIdle":true`)) }
		ran := []string{"running ", "needs_you turn_done"}
		is := func(b *board, when string, want ...string) {
			t.Helper()
			if got := b.told(); !slices.Equal(got, want) {
				t.Errorf("%s: %q, want %q", when, got, want)
			}
		}

		p := w.agy(100)
		n := w.onNode(false)
		b := w.board(n, sqlitetest.Open(t))
		is(b, "at its start screen", store.EventAdopted)
		b.waits(20 * time.Second)
		is(b, "still there")

		p.holds(convA)
		turn()
		stop(n, 100)
		b.waits(2 * time.Second) // the next look but for the hook is 15 s off
		is(b, "its first turn", append([]string{store.EventConversationStarted}, ran...)...)
		b.waits(time.Minute)
		is(b, "at rest")

		late := w.now
		turn()
		stop(n, 100)
		b.waits(2 * time.Second)
		is(b, "another", ran...)
		stop(n, 100)
		e, _ := ReadHook(HookStop, []byte(payloadOf(convA, convA, `"fullyIdle":true`)))
		e.At, e.Ancestry = late, []string{"pid:1:1", n.Snapshot().Runs[0].Key}
		n.Ingest(e)
		b.waits(time.Minute)
		is(b, "its end told again, and one of before")

		turn()
		b.waits(20 * time.Second)
		is(b, "one no hook tells of", ran...)

		w.restart()
		n = w.onNode(false)
		b = w.board(n, b.db)
		b.waits(time.Minute)
		is(b, "a new daemon")
		turn()
		stop(n, 100)
		b.waits(2 * time.Second)
		is(b, "a turn after it", ran...)

		w.end(100)
		b.waits(time.Minute)
		w.agy(101, "--conversation", convA).holds(convA)
		b.waits(time.Minute)
		is(b, "another agy goes on with it", store.EventRunEnded, store.EventRunStarted)
		turn()
		stop(n, 101)
		b.waits(2 * time.Second)
		is(b, "a turn there", ran...)
	})
}

// A turn that a look saw is told once, though its end comes from the hook before the steps
// are read again.
func TestATurnTheHookEnds(t *testing.T) {
	inNodesWorld(t, func(t *testing.T, w *world) {
		w.agy(100).holds(convA)
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone))
		w.summary(convA, row{})
		n := w.onNode(true)
		b := w.board(n, sqlitetest.Open(t))
		b.waits(time.Minute)
		b.told()
		began := w.now
		w.steps(convA, at(began, 2, stepPrompt, statusDone), at(began, 3, stepReply, statusGenerating))
		w.summary(convA, row{status: summaryRunning, busy: true})
		b.waits(3 * time.Second)
		w.steps(convA, at(began, 2, stepPrompt, statusDone), at(w.now, 3, stepReply, statusDone))
		w.summary(convA, row{})
		w.hook(n, 100, HookStop, payloadOf(convA, convA, `"fullyIdle":true`))
		b.waits(time.Minute)
		if got, want := b.told(), []string{"running ", "needs_you turn_done"}; !slices.Equal(got, want) {
			t.Errorf("%q, want %q", got, want)
		}
	})
}
