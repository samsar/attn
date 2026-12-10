package provider

import (
	"context"
	"errors"
	"sync"
)

// ErrNoSlot is a call that got no slot within its time: a provider wraps
// Take's error in it. It is no failure of the provider's, so Calls answers
// it as it is, of no type.
var ErrNoSlot = errors.New("no slot for a provider process within its time")

// Slots caps how many provider processes run at once in this attn
// process, across every provider that shares them. Safe for concurrent
// use.
type Slots struct{ taken chan struct{} }

// NewSlots is n slots.
func NewSlots(n int) *Slots { return &Slots{taken: make(chan struct{}, n)} }

// Take waits for a slot until ctx ends, and returns the func that gives
// it back; calls after the first do nothing. It returns ctx's error where
// ctx ended first, never a slot, so a call that got no slot can be told
// from one that failed.
func (s *Slots) Take(ctx context.Context) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case s.taken <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() { once.Do(func() { <-s.taken }) }, nil
}
