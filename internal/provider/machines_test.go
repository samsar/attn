package provider_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
)

// closed reports whether c is closed, without waiting.
func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// Machines keeps each host's Seen: nothing before the first Put; Since the
// At of the first answer that gave its state, kept while the state stays;
// Changed closed by a Put that changes anything but At, and by no other;
// Heard by every Put, and by no other host's.
func TestMachines(t *testing.T) {
	m := provider.NewMachines()
	if _, ok := m.Get("sb1"); ok {
		t.Fatal("a host never put is known")
	}
	t0 := time.Unix(1791858000, 0)
	first := m.Changed("sb1")
	if again := m.Changed("sb1"); again != first {
		t.Error("two waits before a Put wait on two changes")
	}
	m.Put("sb1", provider.Seen{State: model.MachineRunning, Since: t0.Add(-time.Hour), At: t0, Location: "sb1 (lon)"})
	if s, ok := m.Get("sb1"); !ok || !s.Since.Equal(t0) || !s.At.Equal(t0) || s.State != model.MachineRunning || s.Location != "sb1 (lon)" {
		t.Errorf("after the first Put: %+v, %t; want running since its At", s, ok)
	}
	if !closed(first) {
		t.Error("the first Put didn't close Changed")
	}

	steps := []struct {
		name    string
		seen    provider.Seen
		changed bool
		since   time.Time
	}{
		{"only At", provider.Seen{State: model.MachineRunning, At: t0.Add(time.Minute), Location: "sb1 (lon)"}, false, t0},
		{"its why", provider.Seen{State: model.MachineRunning, At: t0.Add(2 * time.Minute), Location: "sb1 (lon)", Why: "busy"}, true, t0},
		{"asleep", provider.Seen{State: model.MachineAsleep, At: t0.Add(3 * time.Minute), Location: "sb1 (lon)"}, true, t0.Add(3 * time.Minute)},
		{"asleep, later", provider.Seen{State: model.MachineAsleep, At: t0.Add(4 * time.Minute), Location: "sb1 (lon)"}, false, t0.Add(3 * time.Minute)},
		{"its location", provider.Seen{State: model.MachineAsleep, At: t0.Add(5 * time.Minute), Location: "sb1 (ams)"}, true, t0.Add(3 * time.Minute)},
		{"ours", provider.Seen{State: model.MachineAsleep, At: t0.Add(6 * time.Minute), Location: "sb1 (ams)", Ours: true}, true, t0.Add(3 * time.Minute)},
		{"left", provider.Seen{State: model.MachineAsleep, At: t0.Add(7 * time.Minute), Location: "sb1 (ams)", Ours: true, Left: time.Hour}, true,
			t0.Add(3 * time.Minute)},
		{"failing", provider.Seen{State: model.MachineAsleep, At: t0.Add(8 * time.Minute), Location: "sb1 (ams)", Ours: true, Left: time.Hour,
			Failing: "exe isn't answering"}, true, t0.Add(3 * time.Minute)},
		{"a reach", provider.Seen{State: model.MachineAsleep, At: t0.Add(9 * time.Minute), Location: "sb1 (ams)", Ours: true, Left: time.Hour,
			Failing: "exe isn't answering", Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: "vm+sb1@vm.exe.xyz"}}}, true, t0.Add(3 * time.Minute)},
		{"the same reach", provider.Seen{State: model.MachineAsleep, At: t0.Add(10 * time.Minute), Location: "sb1 (ams)", Ours: true, Left: time.Hour,
			Failing: "exe isn't answering", Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: "vm+sb1@vm.exe.xyz"}}}, false, t0.Add(3 * time.Minute)},
		{"another reach", provider.Seen{State: model.MachineAsleep, At: t0.Add(11 * time.Minute), Location: "sb1 (ams)", Ours: true, Left: time.Hour,
			Failing: "exe isn't answering", Reach: &provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/usr/bin/true"}}}}, true, t0.Add(3 * time.Minute)},
		{"running again", provider.Seen{State: model.MachineRunning, At: t0.Add(12 * time.Minute)}, true, t0.Add(12 * time.Minute)},
	}
	for _, step := range steps {
		c, heard := m.Changed("sb1"), m.Heard("sb1")
		m.Put("sb1", step.seen)
		if !closed(heard) {
			t.Errorf("%s: Heard isn't closed", step.name)
		}
		s, _ := m.Get("sb1")
		if closed(c) != step.changed || !s.Since.Equal(step.since) || !s.At.Equal(step.seen.At) || s.State != step.seen.State || s.Why != step.seen.Why ||
			s.Location != step.seen.Location || s.Failing != step.seen.Failing || s.Left != step.seen.Left || s.Ours != step.seen.Ours ||
			(s.Reach == nil) != (step.seen.Reach == nil) {
			t.Errorf("%s: changed %t, %+v; want changed %t, since %s", step.name, closed(c), s, step.changed, step.since)
		}
	}
	if s, _ := m.Get("other"); s.State != "" {
		t.Errorf("another host: %+v", s)
	}
	other := m.Heard("other")
	m.Put("sb1", provider.Seen{State: model.MachineRunning, At: t0.Add(13 * time.Minute)})
	if closed(other) {
		t.Error("a Put for sb1 closed another host's Heard")
	}
}

// A Seen's reach is copied in and out: neither the caller that put it nor
// one that got it can change what Machines holds.
func TestMachinesCopyTheReach(t *testing.T) {
	m := provider.NewMachines()
	reach := &provider.Reach{SSH: &provider.SSHReach{Destination: "dev@sb1.example", Proxy: []string{"/usr/bin/ssh", "-W", "%h:%p", "jump"}}}
	m.Put("sb1", provider.Seen{State: model.MachineRunning, Reach: reach})
	reach.SSH.Destination, reach.SSH.Proxy[3] = "dev@elsewhere", "elsewhere"
	got, _ := m.Get("sb1")
	if got.Reach == reach || got.Reach.SSH.Destination != "dev@sb1.example" || got.Reach.SSH.Proxy[3] != "jump" {
		t.Errorf("the reach put was changed after: %+v", got.Reach.SSH)
	}
	got.Reach.SSH.Proxy[3] = "elsewhere"
	m.Put("sb2", provider.Seen{State: model.MachineRunning, Reach: &provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/usr/bin/true"}}}})
	other, _ := m.Get("sb2")
	other.Reach.Exec.Dial[0] = "/usr/bin/false"
	if again, _ := m.Get("sb1"); again.Reach.SSH.Proxy[3] != "jump" {
		t.Errorf("a reach got was changed after: %+v", again.Reach.SSH)
	}
	if again, _ := m.Get("sb2"); again.Reach.Exec.Dial[0] != "/usr/bin/true" {
		t.Errorf("a reach got was changed after: %+v", again.Reach.Exec)
	}
}

// Under writers and readers at once, a reader that takes Changed before
// Get never misses a change: each reaches every host's last Seen.
func TestMachinesConcurrently(t *testing.T) {
	m := provider.NewMachines()
	hosts := []string{"sb1", "sb2", "sb3"}
	states := []model.MachineState{model.MachineRunning, model.MachineAsleep, model.MachineStarting, model.MachineStopped}
	const puts = 200
	t0 := time.Unix(1791858000, 0)
	last := func(h int) provider.Seen {
		return provider.Seen{State: model.MachineError, At: t0.Add(puts * time.Second), Why: fmt.Sprint("last of ", hosts[h])}
	}
	var wg sync.WaitGroup
	for h, host := range hosts {
		wg.Go(func() {
			for i := range puts {
				m.Put(host, provider.Seen{State: states[i%len(states)], At: t0.Add(time.Duration(i) * time.Second),
					Reach: &provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/usr/bin/true", strconv.Itoa(i)}}}})
			}
			m.Put(host, last(h))
		})
		for range 4 {
			wg.Go(func() {
				for {
					c := m.Changed(host)
					s, ok := m.Get(host)
					if ok && s.Why == last(h).Why {
						return
					}
					if ok && (s.Since.After(s.At) || s.Reach == nil) {
						t.Errorf("%s: %+v", host, s)
						return
					}
					<-c
				}
			})
		}
	}
	wg.Wait()
	for h, host := range hosts {
		if s, _ := m.Get(host); s.State != model.MachineError || !s.Since.Equal(last(h).At) || s.Reach != nil {
			t.Errorf("%s at last: %+v", host, s)
		}
	}
}

// Slots lets n take one at once; the next waits for a release, or answers
// its ctx's error once its ctx ends, or at once where it ended before. A
// release given twice frees one slot.
func TestSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := provider.NewSlots(2)
		one, err := s.Take(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Take(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		start := time.Now()
		if release, err := s.Take(ctx); release != nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != time.Minute {
			t.Errorf("a third with none free: %v after %s, want its ctx's end", err, time.Since(start))
		}
		ended, end := context.WithCancel(t.Context())
		end()
		if _, err := s.Take(ended); !errors.Is(err, context.Canceled) {
			t.Errorf("a ctx ended before: %v", err)
		}
		var took atomic.Int32
		finish := make(chan struct{})
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				release, err := s.Take(t.Context())
				if err != nil {
					t.Error(err)
					return
				}
				took.Add(1)
				<-finish
				release()
			})
		}
		synctest.Wait()
		if took.Load() != 0 {
			t.Fatalf("%d took a slot with none free", took.Load())
		}
		one()
		one()
		synctest.Wait()
		if took.Load() != 1 {
			t.Errorf("after one release given twice, %d took a slot; want one", took.Load())
		}
		close(finish)
		wg.Wait()
		if took.Load() != 2 {
			t.Errorf("%d took a slot, want both in turn", took.Load())
		}
	})
}
