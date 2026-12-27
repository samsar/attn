package provider

import (
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Seen is a provider host's machine as attn last heard of it.
type Seen struct {
	State    model.MachineState
	Since    time.Time // the Mac's clock: the first answer that gave State
	At       time.Time // the Mac's clock: when the list this comes from was asked
	Location string    // the provider's words: "box (lon)"
	Kind     string    // the provider's words: "standalone"
	Why      string    // the provider's words on its state, redacted
	Ours     bool
	Left     time.Duration // as of At; zero for no deadline
	Reach    *Reach        // nil until the provider said; never logged or served
	Failing  string        // the provider failing: why, redacted; "" while it answers
	// Unlisted is set while good lists lack a machine whose state attn
	// doesn't know: its name may be wrong, or it is gone from an account
	// where attn holds nothing else.
	Unlisted bool
	// ListFailed is why the provider's last list failed, redacted, while
	// its breaker is closed, and NextList when it is listed again: "" and
	// zero once a list answers. The rest is as the last good list said.
	ListFailed string
	NextList   time.Time
}

// Machines holds each provider host's Seen, by host name: the watcher
// puts, the dial gate, the hosts' status and the fleet read. Safe for
// concurrent use. Each Seen is copied in and out, its reach too, so no
// caller shares one with another.
type Machines struct {
	mu   sync.Mutex
	seen map[string]Seen
	// changed and heard are open while someone may wait on them.
	changed, heard map[string]chan struct{}
}

func NewMachines() *Machines {
	return &Machines{seen: map[string]Seen{}, changed: map[string]chan struct{}{}, heard: map[string]chan struct{}{}}
}

// forget discards the previous machine's state and reach on a move.
func (m *Machines) forget(host string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.seen, host)
	wake(m.heard, host)
	wake(m.changed, host)
}

// Put keeps Since while State stays, else sets it to s.At; it closes
// Heard(host), and Changed(host) unless only At changed. The Since given
// is not read.
func (m *Machines) Put(host string, s Seen) {
	s.Reach = s.Reach.clone()
	m.mu.Lock()
	defer m.mu.Unlock()
	was, ok := m.seen[host]
	s.Since = s.At
	if ok && was.State == s.State {
		s.Since = was.Since
	}
	m.seen[host] = s
	wake(m.heard, host)
	if !ok || !sameBeyondAt(was, s) {
		wake(m.changed, host)
	}
}

// Get is false until the first Put for host.
func (m *Machines) Get(host string) (Seen, bool) {
	m.mu.Lock()
	s, ok := m.seen[host]
	m.mu.Unlock()
	s.Reach = s.Reach.clone()
	return s, ok
}

// Changed closes at the next Put that changes host's Seen beyond At. A
// caller deciding by host's Seen takes Changed before Get, so a Put
// between the two is never missed.
func (m *Machines) Changed(host string) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return waiter(m.changed, host)
}

// Heard closes at the next Put for host, whatever it says: a list that
// says only what the last did is news to one waiting for a newer list.
// Taken before Get, as Changed is.
func (m *Machines) Heard(host string) <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	return waiter(m.heard, host)
}

// waiter is the channel waiting on host in waits, made where none is.
func waiter(waits map[string]chan struct{}, host string) chan struct{} {
	c, ok := waits[host]
	if !ok {
		c = make(chan struct{})
		waits[host] = c
	}
	return c
}

// wake closes the channel waiting on host in waits, if any.
func wake(waits map[string]chan struct{}, host string) {
	if c, ok := waits[host]; ok {
		close(c)
		delete(waits, host)
	}
}

// sameBeyondAt reports whether a and b differ in At and Since alone,
// which only time moves.
func sameBeyondAt(a, b Seen) bool {
	return a.State == b.State && a.Location == b.Location && a.Kind == b.Kind && a.Why == b.Why && a.Ours == b.Ours && a.Left == b.Left &&
		a.Failing == b.Failing && a.Unlisted == b.Unlisted && a.ListFailed == b.ListFailed && a.NextList.Equal(b.NextList) && a.Reach.same(b.Reach)
}

// same reports whether r and o reach a machine the same way, nil for none.
func (r *Reach) same(o *Reach) bool {
	switch {
	case r == nil || o == nil:
		return r == o
	case (r.SSH == nil) != (o.SSH == nil) || (r.Exec == nil) != (o.Exec == nil):
		return false
	case r.SSH != nil && (r.SSH.Destination != o.SSH.Destination || r.SSH.User != o.SSH.User || r.SSH.Port != o.SSH.Port ||
		!slices.Equal(r.SSH.Proxy, o.SSH.Proxy)):
		return false
	}
	return r.Exec == nil || slices.Equal(r.Exec.Dial, o.Exec.Dial)
}

// clone is a copy of r sharing nothing with it; nil for nil.
func (r *Reach) clone() *Reach {
	if r == nil {
		return nil
	}
	c := Reach{}
	if r.SSH != nil {
		ssh := *r.SSH
		ssh.Proxy = slices.Clone(ssh.Proxy)
		c.SSH = &ssh
	}
	if r.Exec != nil {
		c.Exec = &ExecReach{Dial: slices.Clone(r.Exec.Dial)}
	}
	return &c
}
