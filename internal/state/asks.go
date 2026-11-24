package state

import (
	"context"
	"time"

	"github.com/samsar/attn/internal/model"
)

// StarDue reports whether attn should ask for a star now: it keeps
// model.StarAgents agents or more, hosted or adopted, the chief's desks
// left out, and hasn't asked before. Whether you turned the ask off
// (config.yaml's ask_star:) is the caller's to weigh. It reads attn.db, at
// most two indexed reads, and never under mu.
func (s *State) StarDue(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()
	asked, err := s.store.Asked(ctx, model.AskStar)
	if err != nil || !asked.IsZero() {
		return false, err
	}
	n, err := s.store.CountAgents(ctx, s.opts.ChiefHome, model.StarAgents)
	return err == nil && n >= model.StarAgents, err
}

// AskedStar records that attn asked for a star at now, unless it did
// before, and returns the ask as first made.
func (s *State) AskedStar(now time.Time) (model.Ask, error) {
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	at, err := s.store.MarkAsked(ctx, model.AskStar, now)
	if err != nil {
		return model.Ask{}, err
	}
	return model.Ask{Name: model.AskStar, AskedAt: at}, nil
}
