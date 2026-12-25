// Package statetest checks what the board makes of a harness's looks, for the
// harnesses' own tests.
package statetest

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// betweenLooks is how long a node waits from one look to the next with no board
// open, its slowest pace.
const betweenLooks = 15 * time.Second

// Node is a test's node, a *local.Node.
type Node interface {
	Run(context.Context) error
	Info() node.Info
	Snapshot() node.Snapshot
}

// Harness is a harness with one agent, at work.
type Harness struct {
	// Node is a new daemon's node over it, yet to run, its adapter without memory.
	Node func() Node
	// First is what passes from a node's start to the end of its first look; nil
	// for no time.
	First func()
	// Lose has it not tell what the agent does, and Back tell again.
	Lose, Back func()
}

// AcrossAStart checks, in a synctest bubble, how h's agent is counted as the daemon
// starts anew. If its first look can tell, the agent is at work at once. While it
// can't, the agent is unknown, in the count and no more: not unread, and not taken
// for one at work, which the event log alone says. The second look that can tell
// ends that at the latest.
func AcrossAStart(t *testing.T, h Harness) {
	t.Helper()
	var (
		db   = sqlitetest.Open(t)
		n    Node
		stop = func() {}
	)
	defer func() { stop() }()
	starts := func() func() model.Agent {
		stop()
		n = h.Node()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = n.Run(ctx)
		}()
		stop = func() {
			cancel()
			<-done
		}
		if h.First != nil {
			h.First()
		}
		synctest.Wait()
		st, err := state.New(state.Options{Start: time.Now(), NodeID: "local", Harnesses: n.Info().Harnesses, Store: db, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		return func() model.Agent {
			t.Helper()
			synctest.Wait()
			st.Apply(n.Snapshot(), time.Now())
			st.Expire(time.Now())
			agents := st.Agents().Agents
			if len(agents) != 1 {
				t.Fatalf("%d agents, want 1", len(agents))
			}
			a, want := agents[0], model.Attention{}
			if a.State == model.StateUnknown {
				want.Unknown = 1
			}
			if got := st.Board("").Attends(); got != want {
				t.Errorf("%s, counted as %+v, want %+v", a.State, got, want)
			}
			if a.Unread {
				if _, err := st.Act(a.ID, model.ActionSeen, model.ActionRequest{}, time.Now().String(), time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			return a
		}
	}
	if a := starts()(); a.State != model.StateRunning {
		t.Fatalf("before: %s, %s; want it at work", a.State, a.Detail)
	}
	if a := starts()(); a.State != model.StateRunning || a.Unread {
		t.Errorf("a first look that can tell: %s, %s, unread %v; want it at work, read", a.State, a.Detail, a.Unread)
	}
	stop()
	h.Lose()
	look := starts()
	for i := range 3 {
		if a := look(); a.State != model.StateUnknown || a.Unread {
			t.Errorf("look %d, which can't: %s, %s, unread %v; want it unknown, read", i+1, a.State, a.Detail, a.Unread)
		}
		time.Sleep(betweenLooks)
	}
	synctest.Wait()
	h.Back()
	n.Snapshot() // takes the node's lock, as its next look does, so that the race detector has the two in order
	time.Sleep(betweenLooks)
	a := look()
	if a.State == model.StateUnknown {
		time.Sleep(betweenLooks)
		a = look()
	}
	if a.State != model.StateRunning {
		t.Errorf("two looks that can: %s, %s; want it at work", a.State, a.Detail)
	}
}
