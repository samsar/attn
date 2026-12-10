package providertest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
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

// Set changes what a fake lists and how its verbs fail after its first
// call, safely while it is being asked, and keeps its own copies.
func TestFakeSet(t *testing.T) {
	ctx := t.Context()
	f := &Fake{About: provider.Info{Name: "fake"}, Machines: []provider.Machine{{ID: "m1", State: model.MachineRunning}}}
	if ms, err := f.List(ctx); err != nil || len(ms) != 1 || ms[0].State != model.MachineRunning {
		t.Fatalf("before Set: %+v, %v", ms, err)
	}
	asleep := []provider.Machine{{ID: "m1", State: model.MachineAsleep}}
	down := &provider.Error{Type: provider.Transient, Why: "exe.dev isn't answering"}
	faults := map[provider.Verb]Fault{provider.VerbList: {Err: down}}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				_, _ = f.List(ctx)
			}
		})
	}
	wg.Go(func() {
		for range 100 {
			f.Set(asleep, faults)
		}
	})
	wg.Wait()
	asleep[0].State, faults[provider.VerbList] = model.MachineError, Fault{}
	if _, err := f.List(ctx); !errors.Is(err, down) {
		t.Errorf("with a fault set: %v, want it", err)
	}
	mine := []provider.Machine{{ID: "m1", State: model.MachineAsleep}}
	f.Set(mine, nil)
	mine[0].State = model.MachineError
	if ms, err := f.List(ctx); err != nil || len(ms) != 1 || ms[0].State != model.MachineAsleep {
		t.Errorf("after Set to asleep, no fault: %+v, %v", ms, err)
	}
}
