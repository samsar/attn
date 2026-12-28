package state

import (
	"fmt"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

func BenchmarkStateApplyNoOp(b *testing.B) {
	for _, n := range []int{10, 50} {
		b.Run(fmt.Sprintf("agents=%d", n), func(b *testing.B) {
			f := newFixtureB(b)
			runs := make([]node.Run, n)
			for i := range n {
				r := run(fmt.Sprintf("agent-%02d", i), model.ActivityNeedsYou, model.BecauseTurnDone)
				r.Conversation.SessionID = fmt.Sprintf("sess-%02d", i)
				runs[i] = r
			}
			snap := snapshot(runs...)
			f.Apply(snap, t0)
			now := t0.Add(time.Minute)
			b.ResetTimer()
			for b.Loop() {
				now = now.Add(2 * time.Second)
				if f.Apply(snap, now) {
					b.Fatal("unexpected change on no-op Apply")
				}
			}
		})
	}
}

func newFixtureB(b *testing.B) *fixture {
	b.Helper()
	t := &testing.T{}
	// Use a temp sqlite store via newFixture-equivalent setup on b.
	st, err := New(Options{
		Start:          t0.Add(-time.Hour),
		NodeID:         "local",
		HomeDir:        "/Users/test",
		Harnesses:      []node.HarnessInfo{{ID: HarnessClaude, Name: "Claude Code"}},
		DefaultHarness: HarnessClaude,
		Store:          sqlitetest.Open(b),
	})
	if err != nil {
		b.Fatal(err)
	}
	return &fixture{t: t, State: st}
}
