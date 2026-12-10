// Package providertest is test support for providers: Contract, the checks
// every provider passes, and Fake, a provider whose machines and faults a
// test sets. depguard keeps production code from importing it.
package providertest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
)

// Contract checks p as attn calls it, read-only: its Info names it and
// lists only lifecycle verbs, once each; each lifecycle verb outside them
// is answered unsupported without p being asked; its machines have ids,
// one each, and a reach each; Info, List and Reach return within
// Promptly once their ctx ends, cancelled before the call or at a deadline
// during it; and every answer crosses JSON as it was.
func Contract(t *testing.T, p provider.Provider) {
	t.Helper()
	asked := &recorder{p: p}
	calls := provider.NewCalls("contract", asked, slog.New(slog.DiscardHandler))
	// First, as every check after it waits on its calls.
	if !t.Run("ctx", func(t *testing.T) { promptly(t, calls) }) {
		t.Fatal("a read that doesn't return once its ctx ends would hang the checks after it")
	}
	ctx := t.Context()
	info, err := calls.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	t.Run("capabilities", func(t *testing.T) {
		for i, v := range info.Capabilities {
			if !slices.Contains(provider.Lifecycle(), v) || slices.Contains(info.Capabilities[:i], v) {
				t.Errorf("capabilities %q: each is a lifecycle verb, once", info.Capabilities)
			}
		}
	})
	t.Run("unsupported", func(t *testing.T) {
		for _, v := range provider.Lifecycle() {
			if slices.Contains(info.Capabilities, v) {
				continue
			}
			if err := lifecycle(ctx, calls, v); provider.TypeOf(err) != provider.Unsupported {
				t.Errorf("%s, not among its capabilities: %v, want unsupported", v, err)
			}
			if asked.has(v) {
				t.Errorf("%s, not among its capabilities, reached the provider", v)
			}
		}
	})
	machines, err := calls.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	reaches := make([]provider.Reach, 0, len(machines))
	t.Run("machines", func(t *testing.T) {
		for _, m := range machines {
			r, err := calls.Reach(ctx, "", m.ID)
			if err != nil {
				t.Errorf("Reach %s: %v", m.ID, err)
			}
			reaches = append(reaches, r)
		}
	})
	t.Run("json", func(t *testing.T) {
		crosses(t, info)
		crosses(t, provider.Spec{Name: "contract", Options: map[string]string{"size": "small"}})
		for _, m := range machines {
			crosses(t, m)
		}
		for _, r := range reaches {
			crosses(t, r)
		}
		inSeconds(t)
	})
}

// Promptly is how long a provider may take to return once its call's ctx
// ends. A provider that drives a CLI runs it by exec.CommandContext with a
// WaitDelay well within it, so a CLI that outlives its kill, or a pipe a
// child holds open, doesn't hold the call.
const Promptly = 5 * time.Second

// promptly checks Info, List, then Reach of the first machine List gives,
// each return within Promptly once their ctx ends, however it ends. Once
// List does, a List with the test's ctx is bounded by its time limit.
func promptly(t *testing.T, calls *provider.Calls) {
	t.Helper()
	check := func(verb provider.Verb, call func(context.Context) error) bool {
		ok := true
		for _, end := range ends {
			if err := returnsOnceDone(t.Context(), end.ctx, call, Promptly); err != nil {
				t.Errorf("%s with a ctx %s: %v", verb, end.name, err)
				ok = false
			}
		}
		return ok
	}
	check(provider.VerbInfo, func(ctx context.Context) error { _, err := calls.Info(ctx); return err })
	if !check(provider.VerbList, func(ctx context.Context) error { _, err := calls.List(ctx); return err }) {
		return
	}
	id := "contract-machine"
	if machines, err := calls.List(t.Context()); err == nil && len(machines) > 0 {
		id = machines[0].ID
	}
	check(provider.VerbReach, func(ctx context.Context) error { _, err := calls.Reach(ctx, "", id); return err })
}

// ends are how Contract ends a call's ctx: before the call, and at a
// deadline during it.
var ends = []struct {
	name string
	ctx  func(context.Context) (context.Context, context.CancelFunc)
}{
	{"cancelled before the call", func(parent context.Context) (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(parent)
		cancel()
		return ctx, cancel
	}},
	{"whose deadline passes during it", func(parent context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(parent, 50*time.Millisecond)
	}},
}

// returnsOnceDone runs call with a ctx made from parent by end, and says
// so where call is still running grace after that ctx ended. It never
// waits longer, so a provider that ignores its ctx fails the test rather
// than hanging it; its call is left running.
func returnsOnceDone(parent context.Context, end func(context.Context) (context.Context, context.CancelFunc), call func(context.Context) error,
	grace time.Duration) error {
	ctx, cancel := end(parent)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = call(ctx)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
	}
	select {
	case <-done:
		return nil
	case <-time.After(grace):
		return fmt.Errorf("still running %s after its ctx ended", grace)
	}
}

// inSeconds checks durations cross JSON as whole seconds, a field attn
// doesn't know is passed over, and a state it doesn't know reads unknown.
func inSeconds(t *testing.T) {
	t.Helper()
	m := provider.Machine{ID: "m1", State: model.MachineAsleep, For: 90 * time.Second, Left: 2 * time.Hour}
	facts := provider.Facts{PauseKeeps: "memory", SleepsAfter: 30 * time.Second, AwakeWhile: []string{"stream"}}
	for _, c := range []struct {
		v    any
		want string
	}{
		{m, `{"id":"m1","state":"asleep","for_s":90,"left_s":7200}`},
		{facts, `{"pause_keeps":"memory","sleeps_after_s":30,"awake_while":["stream"]}`},
	} {
		if got, err := json.Marshal(c.v); err != nil || string(got) != c.want {
			t.Errorf("%T as JSON: %s (%v), want %s", c.v, got, err, c.want)
		}
	}
	var newer provider.Machine
	if err := json.Unmarshal([]byte(`{"id":"m1","state":"hibernating","for_s":60,"region":"lon"}`), &newer); err != nil ||
		newer.State != model.MachineUnknown || newer.For != time.Minute {
		t.Errorf("a newer provider's machine read as %+v (%v), want unknown for a minute", newer, err)
	}
}

// lifecycle calls verb v on a machine of no host, through calls.
func lifecycle(ctx context.Context, calls *provider.Calls, v provider.Verb) error {
	const id = "contract-machine"
	verbs := map[provider.Verb]func() error{
		provider.VerbCreate: func() error {
			_, err := calls.Create(ctx, provider.Spec{Name: id})
			return err
		},
		provider.VerbStart:   func() error { return calls.Start(ctx, "", id) },
		provider.VerbPause:   func() error { return calls.Pause(ctx, "", id) },
		provider.VerbStop:    func() error { return calls.Stop(ctx, "", id) },
		provider.VerbDestroy: func() error { return calls.Destroy(ctx, "", id) },
		provider.VerbExtend:  func() error { return calls.Extend(ctx, "", id, time.Hour) },
	}
	return verbs[v]()
}

// crosses checks v, as JSON, reads back to the same JSON.
func crosses[T any](t *testing.T, v T) {
	t.Helper()
	first, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("%T to JSON: %v", v, err)
	}
	var back T
	if err := json.Unmarshal(first, &back); err != nil {
		t.Fatalf("%T from JSON %s: %v", v, first, err)
	}
	if again, err := json.Marshal(back); err != nil || !bytes.Equal(again, first) {
		t.Errorf("%T through JSON: %s, then %s (%v)", v, first, again, err)
	}
}

// recorder is a provider that records each verb it is asked.
type recorder struct {
	p     provider.Provider
	mu    sync.Mutex
	verbs []provider.Verb
}

func (r *recorder) ask(v provider.Verb) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.verbs = append(r.verbs, v)
}

func (r *recorder) has(v provider.Verb) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.verbs, v)
}

func (r *recorder) Info(ctx context.Context) (provider.Info, error) {
	r.ask(provider.VerbInfo)
	return r.p.Info(ctx)
}

func (r *recorder) List(ctx context.Context) ([]provider.Machine, error) {
	r.ask(provider.VerbList)
	return r.p.List(ctx)
}

func (r *recorder) Reach(ctx context.Context, id string) (provider.Reach, error) {
	r.ask(provider.VerbReach)
	return r.p.Reach(ctx, id)
}

func (r *recorder) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	r.ask(provider.VerbCreate)
	return r.p.Create(ctx, spec)
}

func (r *recorder) Start(ctx context.Context, id string) error {
	r.ask(provider.VerbStart)
	return r.p.Start(ctx, id)
}

func (r *recorder) Pause(ctx context.Context, id string) error {
	r.ask(provider.VerbPause)
	return r.p.Pause(ctx, id)
}

func (r *recorder) Stop(ctx context.Context, id string) error {
	r.ask(provider.VerbStop)
	return r.p.Stop(ctx, id)
}

func (r *recorder) Destroy(ctx context.Context, id string) error {
	r.ask(provider.VerbDestroy)
	return r.p.Destroy(ctx, id)
}

func (r *recorder) Extend(ctx context.Context, id string, by time.Duration) error {
	r.ask(provider.VerbExtend)
	return r.p.Extend(ctx, id, by)
}

// Fake is a provider a test sets: what it says of itself, its machines and
// how each is reached (by machine id), and a fault for any verb. It records
// each verb it is asked. Set its fields before its first call; after it,
// change its machines and faults by Set alone.
type Fake struct {
	About    provider.Info
	Machines []provider.Machine
	Reaches  map[string]provider.Reach
	Faults   map[provider.Verb]Fault

	mu    sync.Mutex
	asked []provider.Verb
}

// Fault is how a verb fails: it hangs until its call's ctx ends, answers
// Err, or answers what attn can't use (Malformed): a nameless Info,
// machines of one id, a reach with no way in, or a machine with no id.
type Fault struct {
	Hang      bool
	Err       error
	Malformed bool
}

// Set changes what the fake lists and how each verb fails, under its lock,
// so a test can change them after the fake's first call. Its machines and
// faults are copied.
func (f *Fake) Set(machines []provider.Machine, faults map[provider.Verb]Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Machines, f.Faults = slices.Clone(machines), maps.Clone(faults)
}

// Asked is every verb the fake was asked, in order.
func (f *Fake) Asked() []provider.Verb {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// ask records v and returns its fault's error, after hanging for a hang.
func (f *Fake) ask(ctx context.Context, v provider.Verb) (Fault, error) {
	f.mu.Lock()
	f.asked = append(f.asked, v)
	fault := f.Faults[v]
	f.mu.Unlock()
	if fault.Hang {
		<-ctx.Done()
		return fault, ctx.Err()
	}
	return fault, fault.Err
}

func (f *Fake) Info(ctx context.Context) (provider.Info, error) {
	fault, err := f.ask(ctx, provider.VerbInfo)
	if err != nil || fault.Malformed {
		return provider.Info{}, err
	}
	return f.About, nil
}

func (f *Fake) List(ctx context.Context) ([]provider.Machine, error) {
	fault, err := f.ask(ctx, provider.VerbList)
	switch {
	case err != nil:
		return nil, err
	case fault.Malformed:
		return []provider.Machine{{ID: "m1"}, {ID: "m1"}}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.Machines), nil
}

func (f *Fake) Reach(ctx context.Context, id string) (provider.Reach, error) {
	fault, err := f.ask(ctx, provider.VerbReach)
	r, ok := f.Reaches[id]
	switch {
	case err != nil || fault.Malformed:
		return provider.Reach{}, err
	case !ok:
		return provider.Reach{}, &provider.Error{Type: provider.NotFound, Why: "the fake has no machine " + id}
	}
	return r, nil
}

func (f *Fake) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	fault, err := f.ask(ctx, provider.VerbCreate)
	if err != nil || fault.Malformed {
		return provider.Machine{}, err
	}
	return provider.Machine{ID: spec.Name, Name: spec.Name, State: model.MachineStarting, Ours: true}, nil
}

func (f *Fake) Start(ctx context.Context, _ string) error {
	_, err := f.ask(ctx, provider.VerbStart)
	return err
}

func (f *Fake) Pause(ctx context.Context, _ string) error {
	_, err := f.ask(ctx, provider.VerbPause)
	return err
}

func (f *Fake) Stop(ctx context.Context, _ string) error {
	_, err := f.ask(ctx, provider.VerbStop)
	return err
}

func (f *Fake) Destroy(ctx context.Context, _ string) error {
	_, err := f.ask(ctx, provider.VerbDestroy)
	return err
}

func (f *Fake) Extend(ctx context.Context, _ string, _ time.Duration) error {
	_, err := f.ask(ctx, provider.VerbExtend)
	return err
}
