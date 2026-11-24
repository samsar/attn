package store

import (
	"context"
	"time"
)

// Asks keeps the asks attn makes of you once, ever, by name, and counts
// the agents that earn one.
type Asks interface {
	// Asked returns when ask name was first made, zero if never.
	Asked(ctx context.Context, name string) (time.Time, error)
	// MarkAsked records ask name as made at at, and returns when it was
	// first made: a second mark keeps the first time.
	MarkAsked(ctx context.Context, name string, at time.Time) (time.Time, error)
	// CountAgents counts the agents attn keeps, hosted or adopted, but those
	// it hosted in dir (the chief's home), up to most: a count that only
	// needs to reach a number stops there.
	CountAgents(ctx context.Context, dir string, most int) (int, error)
}
