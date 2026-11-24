package provider

import (
	"context"
	"slices"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
)

// static is the provider of the hosts config.yaml reaches by ssh: or exec:,
// each its own machine by the host's name. It knows them as config.yaml
// gave them, so it does no I/O, reads no clock and takes no lock, and it
// has no lifecycle.
type static struct{ hosts []config.Host }

// NewStatic is the static provider of hosts' ssh: and exec: hosts; a host
// of another provider isn't its.
func NewStatic(hosts []config.Host) Provider { return newStatic(hosts) }

func newStatic(hosts []config.Host) static {
	var s static
	for _, h := range hosts {
		if h.Provider == "" {
			s.hosts = append(s.hosts, h)
		}
	}
	return s
}

func (static) Info(context.Context) (Info, error) { return Info{Name: config.StaticProvider}, nil }

// List is each host, as unknown: static never knows how a machine is.
func (s static) List(context.Context) ([]Machine, error) {
	out := make([]Machine, 0, len(s.hosts))
	for _, h := range s.hosts {
		out = append(out, Machine{ID: h.Name, Name: h.Name, State: model.MachineUnknown})
	}
	return out, nil
}

// Reach is host id's ssh: or exec:, exactly as config.yaml gives it.
func (s static) Reach(_ context.Context, id string) (Reach, error) { return s.reach(id) }

// reach is Reach without a ctx, as it needs none: the set resolves its
// hosts' reaches by it as it is built.
func (s static) reach(id string) (Reach, error) {
	i := slices.IndexFunc(s.hosts, func(h config.Host) bool { return h.Name == id })
	switch {
	case i < 0:
		return Reach{}, &Error{Type: NotFound, Why: "config.yaml names no ssh: or exec: host " + id}
	case s.hosts[i].SSH != "":
		return Reach{SSH: &SSHReach{Destination: s.hosts[i].SSH}}, nil
	}
	return Reach{Exec: &ExecReach{Dial: slices.Clone(s.hosts[i].Exec)}}, nil
}

func (static) Create(context.Context, Spec) (Machine, error) {
	return Machine{}, noLifecycle(VerbCreate)
}

func (static) Start(context.Context, string) error   { return noLifecycle(VerbStart) }
func (static) Pause(context.Context, string) error   { return noLifecycle(VerbPause) }
func (static) Stop(context.Context, string) error    { return noLifecycle(VerbStop) }
func (static) Destroy(context.Context, string) error { return noLifecycle(VerbDestroy) }

func (static) Extend(context.Context, string, time.Duration) error { return noLifecycle(VerbExtend) }

// noLifecycle answers a lifecycle verb, which ssh: and exec: hosts lack.
func noLifecycle(v Verb) error {
	return &Error{Type: Unsupported, Why: "an ssh: or exec: host has no " + string(v)}
}
