package state

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's host is its run's: this Mac (NodeID) or a config.yaml host
// (internal/node/fleet). A host that doesn't answer ends nothing; its agents
// stay unknown until it answers with a view that stands.

// hostOf returns the host r is on.
func (s *State) hostOf(r node.Run) string {
	if r.Host != "" {
		return r.Host
	}
	return s.opts.NodeID
}

// keyOn returns key, a run key of host's node, as the state knows it: as is
// for this Mac, named for its host for any other.
func (s *State) keyOn(host, key string) string {
	if host == s.opts.NodeID {
		return key
	}
	return node.OnHost(host, key)
}

// reach is how a host's node reaches the state in a snapshot: whether it
// answers, whether what it shows counts as observed, and what the snapshot
// says of it.
type reach struct {
	answers  bool
	observed bool
	host     node.Host
}

// reachOf returns how host reaches the state in the last snapshot: answering,
// observed while its view is fresh, or gone from config.yaml, when its runs
// end. Callers hold mu.
func (s *State) reachOf(host string) reach {
	switch {
	case host == s.opts.NodeID:
		return reach{answers: true, observed: true}
	case s.taking != nil && host == s.taking.Name:
		return reach{answers: true, observed: true, host: *s.taking}
	}
	for _, h := range s.hosts {
		if h.Name == host {
			return reach{answers: h.Answering, observed: h.Answering && !h.Stale, host: h}
		}
	}
	return reach{answers: true, observed: s.observingAny()}
}

// observes reports whether the last snapshot observes rec's agent, so what it
// shows counts as a change: by harness on this Mac (observing), by host view
// elsewhere (reachOf). Callers hold mu.
func (s *State) observes(rec store.Agent) bool {
	if rec.Host == s.opts.NodeID {
		return s.observing(rec.Harness)
	}
	return s.reachOf(rec.Host).observed
}

// viewStale reports whether what the last snapshot shows of rec's agent's run
// stands for no change: its harness's view is stale on this Mac, or its
// host's view is stale or missing. Callers hold mu.
func (s *State) viewStale(rec store.Agent) bool {
	if rec.Host == s.opts.NodeID {
		return s.healthOf(rec.Harness).Stale
	}
	return !s.reachOf(rec.Host).observed
}

// runsHarness reports whether host's node runs harness per its handshake:
// this Mac's as its Info listed at daemon start (Options.Harnesses), a host's
// as the last snapshot says (node.Host's Harnesses). Callers hold mu.
func (s *State) runsHarness(host, harness string) bool {
	switch {
	case host == s.opts.NodeID:
		return slices.ContainsFunc(s.opts.Harnesses, func(h node.HarnessInfo) bool { return h.ID == harness })
	case s.taking != nil && host == s.taking.Name:
		return slices.Contains(s.taking.Harnesses, harness)
	}
	for _, h := range s.hosts {
		if h.Name == host {
			return slices.Contains(h.Harnesses, harness)
		}
	}
	return false
}

// hooked reports whether the harness of rec's agent runs attn's hooks on
// its host: on this Mac as its health says, on a host as its node last
// said. Callers hold mu.
func (s *State) hooked(rec store.Agent) bool {
	if rec.Host == s.opts.NodeID {
		return s.healthOf(rec.Harness).Hooks.Installed
	}
	return slices.Contains(s.reachOf(rec.Host).host.Hooked, rec.Harness)
}

// asUnknown returns a, an agent its host doesn't show, as shown meanwhile:
// its run open, its activity unknown with detail saying why, all else as
// last seen.
func asUnknown(a agent, detail string) agent {
	a.activity, a.because, a.background = model.ActivityUnknown, "", false
	a.detail = detail
	return a
}

// notAnswering returns the detail of an agent whose host h is offline: its
// stream down, or catching up on what its node logged meanwhile.
func notAnswering(h node.Host) string {
	d := fmt.Sprintf("unknown: %s offline since %s", h.Name, clock(h.Since))
	if h.Why != "" {
		d += " (" + h.Why + ")"
	}
	return textutil.Clean(d, 0)
}

// notLooked returns the detail of an agent whose host h answers but whose
// node hasn't looked at its sessions yet (it just started), or whose view is
// too old to stand for the present.
func notLooked(h node.Host) string {
	return textutil.Clean("unknown: "+h.Name+"'s node hasn't looked at its sessions lately", 0)
}

// sameHost reports whether agent id is on host: a conversation resumed on
// another host is a new agent there, never one of this host's. Callers hold
// mu.
func (s *State) sameHost(ctx context.Context, id, host string) (bool, error) {
	if a, ok := s.agents[id]; ok {
		return a.rec.Host == host, nil
	}
	rec, err := s.store.Agent(ctx, id)
	if err != nil {
		return false, fmt.Errorf("read agent %s: %w", id, err)
	}
	return rec.Host == host, nil
}

// HostOf returns the host agent id runs or last ran on, or ErrNotFound for an
// agent attn doesn't know.
func (s *State) HostOf(id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.followed(id)
	if err != nil {
		return "", err
	}
	return a.rec.Host, nil
}

func (s *State) remote(a agent) bool { return a.rec.Host != s.opts.NodeID }

// elsewhere says where a, an agent on another host, runs and what attn can't
// do there yet.
func elsewhere(a agent, cant string) string {
	return fmt.Sprintf("it runs on %s: %s on another host comes later", a.rec.Host, cant)
}

// remoteResume says why resume refuses a, whose process ended on a host
// that isn't answering or doesn't run its harness, and how to pick it up
// there yourself.
func remoteResume(a agent, v model.Agent) string {
	return fmt.Sprintf("it ran on %s, which isn't answering now; to pick it up, run this in a terminal on %s: %s",
		a.rec.Host, a.rec.Host, strings.Join(v.PickUp(), " && "))
}
