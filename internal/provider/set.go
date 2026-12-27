package provider

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	"github.com/samsar/attn/internal/config"
)

// Registry is providers by the name config.yaml gives them. The ones
// built into attn are builtins.All's.
type Registry map[string]Provider

// Set is config.yaml's hosts, each bound to its provider and machine: an
// ssh: or exec: host to static, its machine the host's name, and a
// provider: host to the provider builtins has by that name, or to none
// where this build lacks it. It is built once and never changed, and one
// provider's calls never wait on another's.
type Set struct {
	hosts    map[string]binding
	builtIn  map[string]*Calls
	handsOff bool
}

// binding is a host's provider, by name, and the provider's id for its
// machine; calls is nil where this build lacks the provider. A static
// host's reach is resolved as the set is built: known, or why attn can't
// use it.
type binding struct {
	provider, machine string
	calls             *Calls
	known             Reach
	why               error
}

// ForHosts binds hosts to their providers, each provider's calls logged to
// log, and resolves each static host's reach, which costs no call: no I/O,
// no ctx. providers says whether attn is hands-off.
func ForHosts(hosts []config.Host, providers config.Providers, builtins Registry, log *slog.Logger) *Set {
	s := &Set{hosts: make(map[string]binding, len(hosts)), builtIn: make(map[string]*Calls, len(builtins)), handsOff: providers.HandsOff}
	for name, p := range builtins {
		s.builtIn[name] = NewCalls(name, p, log)
	}
	s.bind(hosts, log)
	return s
}

// WithHost returns a set with only h rebound, preserving the provider
// clients and every other binding. A name alone releases that host.
func (s *Set) WithHost(h config.Host, log *slog.Logger) *Set {
	next := *s
	next.hosts = maps.Clone(s.hosts)
	if h.Provider == "" && h.SSH == "" && len(h.Exec) == 0 {
		delete(next.hosts, h.Name)
	} else {
		next.bind([]config.Host{h}, log)
	}
	return &next
}

func (s *Set) bind(hosts []config.Host, log *slog.Logger) {
	st := newStatic(hosts)
	static := NewCalls(config.StaticProvider, st, log)
	for _, h := range hosts {
		b := binding{provider: config.StaticProvider, machine: h.Name, calls: static}
		if h.Provider != "" {
			b = binding{provider: h.Provider, machine: h.Machine, calls: s.builtIn[h.Provider]}
		}
		if b.provider == config.StaticProvider {
			b.known, b.why = st.reach(b.machine)
			if b.why == nil {
				b.why = b.known.check()
			}
			if b.why != nil {
				b.known, b.why = Reach{}, typed(b.why)
			}
		}
		s.hosts[h.Name] = b
	}
}

// Known is host's reach where the set resolved it as it was built, with
// no call to any provider: a static host's, as config.yaml gives it, or
// why attn can't use it. known is false for any other host: a provider's
// machine, whose reach only its provider can say, or a host the set
// doesn't hold. The daemon's start reaches its hosts by it alone.
func (s *Set) Known(host string) (reach Reach, known bool, err error) {
	b, ok := s.hosts[host]
	if !ok || b.provider != config.StaticProvider {
		return Reach{}, false, nil
	}
	return b.known, true, b.why
}

// Reach is how attn reaches host's machine, as its provider says. A host
// the set doesn't hold is not-found, and one whose provider this build
// lacks unsupported.
func (s *Set) Reach(ctx context.Context, host string) (Reach, error) {
	b, ok := s.hosts[host]
	switch {
	case !ok:
		return Reach{}, &Error{Type: NotFound, Why: "config.yaml names no host " + host}
	case b.calls == nil:
		return Reach{}, &Error{Type: Unsupported, Why: "no provider " + b.provider + " in this build"}
	}
	return b.calls.Reach(ctx, host, b.machine)
}

// Lacking returns host's provider and true where this build lacks it.
func (s *Set) Lacking(host string) (provider string, lacking bool) {
	b, ok := s.hosts[host]
	return b.provider, ok && b.calls == nil
}

// BuiltIn is the providers built into attn, by name, whether or not a host
// names them.
func (s *Set) BuiltIn() []*Calls {
	out := make([]*Calls, 0, len(s.builtIn))
	for _, name := range slices.Sorted(maps.Keys(s.builtIn)) {
		out = append(out, s.builtIn[name])
	}
	return out
}

// HandsOff reports whether attn may act on no machine by itself.
func (s *Set) HandsOff() bool { return s.handsOff }
