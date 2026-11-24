package client_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The board's ask_star reaches the client; AskedStar records the ask, which
// the board then stops asking, and answers it as first made.
func TestAskedStar(t *testing.T) {
	runs := make([]node.Run, 0, model.StarAgents)
	for i := range model.StarAgents {
		r := idleRun()
		r.Key, r.Conversation.SessionID = fmt.Sprintf("pid:%d:%d", i+1, i+1), fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		runs = append(runs, r)
	}
	now := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Runs: runs}), apitest.Options{Now: func() time.Time { return now }})
	ctx := t.Context()
	if b, err := s.Client.Board(ctx, ""); err != nil || !b.AskStar {
		t.Fatalf("before the ask: ask_star %v, %v", b.AskStar, err)
	}
	for range 2 {
		if a, err := s.Client.AskedStar(ctx); err != nil || a.Name != model.AskStar || !a.AskedAt.Equal(now) {
			t.Errorf("asked: %+v, %v", a, err)
		}
	}
	if b, err := s.Client.Board(ctx, ""); err != nil || b.AskStar {
		t.Errorf("after the ask: ask_star %v, %v", b.AskStar, err)
	}
}
