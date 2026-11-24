package providertest

import (
	"context"
	"testing"
	"testing/synctest"
	"time"
)

// returnsOnceDone passes a call that returns at once, or once its ctx
// ends, and fails one still running past its grace, at that grace, rather
// than waiting on it: for each way Contract ends a ctx.
func TestReturnsOnceDone(t *testing.T) {
	const grace = time.Second
	for _, c := range []struct {
		name  string
		call  func(ctx context.Context, never <-chan struct{}) error
		fails bool
	}{
		{"at once", func(context.Context, <-chan struct{}) error { return nil }, false},
		{"once its ctx ends", func(ctx context.Context, _ <-chan struct{}) error { <-ctx.Done(); return ctx.Err() }, false},
		{"ignoring its ctx", func(_ context.Context, never <-chan struct{}) error { <-never; return nil }, true},
	} {
		for _, end := range ends {
			t.Run(c.name+", "+end.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					never := make(chan struct{})
					defer close(never)
					start := time.Now()
					err := returnsOnceDone(t.Context(), end.ctx, func(ctx context.Context) error { return c.call(ctx, never) }, grace)
					if (err != nil) != c.fails {
						t.Errorf("%v; want it to fail: %t", err, c.fails)
					}
					if took := time.Since(start); took > 50*time.Millisecond+grace {
						t.Errorf("took %s, past the ctx's end and its grace", took)
					}
				})
			})
		}
	}
}
