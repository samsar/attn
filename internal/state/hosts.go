package state

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's host is its run's: this Mac (NodeID) or a config.yaml host
// (internal/node/fleet). A host that doesn't answer ends nothing; its agents
// stay unknown until it answers with a view that stands, except on a
// machine asleep with its memory kept soon after the host last answered,
// where nothing can change, so they show as they were (away).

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

// reach is how a host's node reaches the state in a snapshot, for one of its
// harnesses: whether it answers, whether what it shows of that harness's
// runs counts as observed, and what the snapshot says of the host.
type reach struct {
	answers  bool
	observed bool
	host     node.Host
}

// reachOf returns how host reaches the state for harness in the last
// snapshot: answering, observed while its node runs harness and its view of
// it is fresh, or gone from config.yaml, when its runs end. Callers hold mu.
func (s *State) reachOf(host, harness string) reach {
	switch {
	case host == s.opts.NodeID:
		return reach{answers: true, observed: true}
	case s.taking != nil && host == s.taking.Name:
		return reach{answers: true, observed: !s.taking.StaleFor(harness) && slices.Contains(s.taking.Harnesses, harness), host: *s.taking}
	}
	for _, h := range s.hosts {
		if h.Name == host {
			return reach{answers: h.Answering, observed: h.Answering && !h.StaleFor(harness) && slices.Contains(h.Harnesses, harness), host: h}
		}
	}
	return reach{answers: true, observed: s.observingAny()}
}

// observes reports whether the last snapshot observes rec's agent, so what it
// shows counts as a change: its harness's view on this Mac (observing) or its
// host (reachOf) is fresh. Callers hold mu.
func (s *State) observes(rec store.Agent) bool {
	if rec.Host == s.opts.NodeID {
		return s.observing(rec.Harness)
	}
	return s.reachOf(rec.Host, rec.Harness).observed
}

// viewStale reports whether what the last snapshot shows of rec's agent's run
// stands for no change: its harness's view is stale, or its host's is
// missing. Callers hold mu.
func (s *State) viewStale(rec store.Agent) bool {
	if rec.Host == s.opts.NodeID {
		return s.healthOf(rec.Harness).Stale
	}
	return !s.reachOf(rec.Host, rec.Harness).observed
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
	return slices.Contains(s.reachOf(rec.Host, rec.Harness).host.Hooked, rec.Harness)
}

// asUnknown returns a, an agent its host doesn't show, as shown meanwhile:
// its run open, its activity unknown with detail saying why, all else as
// last seen.
func asUnknown(a agent, detail string) agent {
	a.activity, a.because, a.background = model.ActivityUnknown, "", false
	a.detail = detail
	return a
}

// away returns a, whose run is open on host h, which doesn't answer and
// whose last view that stands was read at answered, as shown meanwhile. It
// keeps how a was last shown while h answered. Where h's machine isn't
// running, a is marked with it and says what that means for it: on an
// asleep one, as it was (asleep); on one stopped, starting, missing or in
// error, unknown, saying so. On any other host, unknown, offline. None of it
// is an observation, so nothing is recorded.
func away(a agent, h node.Host, answered time.Time) agent {
	if a.inSight() {
		a.lastLive = liveView{doing: a.doing(), detail: a.detail, since: a.since}
	}
	a.machine, a.machineSince = h.Machine, stamp(h.MachineSince)
	switch h.Machine {
	case model.MachineAsleep:
		return asleep(a, h, answered)
	case model.MachineStopped:
		// Its processes ended, and how it was shown with them.
		a.lastLive = liveView{}
		return asUnknown(a, withHost(h, "stopped since "+clock(h.MachineSince)))
	case model.MachineStarting:
		return asUnknown(a, withHost(h, "starting"))
	case model.MachineMissing:
		return asUnknown(a, textutil.Clean(cmp.Or(h.Provider, "its provider")+" lists no "+h.Name+" since "+clock(h.MachineSince), 0))
	case model.MachineError:
		// The host's why says it, in its provider's words on the error.
		return asUnknown(a, cmp.Or(textutil.Clean(h.Why, 0), withHost(h, "in error")))
	case model.MachineRunning, model.MachineUnknown:
	}
	a.machine, a.machineSince = "", time.Time{}
	return asUnknown(a, notAnswering(h))
}

// keptWithin is how soon after its host's last view that stands was read a
// machine must be seen asleep for its agents to show as they were then:
// past it, the machine may have run unseen long enough for them to move on.
// It covers noticing a drop and its provider's next list or two.
const keptWithin = 5 * time.Minute

// asleep returns a, whose host h doesn't answer, its machine asleep with
// its memory kept: as a was last shown while h answered, since nothing
// there can change, but a running one frozen, never running. It says only
// where it is where nothing it showed stands: its machine slept more than
// keptWithin after h's last view that stands was read (answered), or it
// wasn't shown live since the daemon started, which keeps no run's
// activity.
func asleep(a agent, h node.Host, answered time.Time) agent {
	last := a.lastLive
	if answered.IsZero() || h.MachineSince.Sub(answered) > keptWithin {
		last = liveView{}
	}
	switch {
	case last == (liveView{}):
		return asUnknown(a, withHost(h, "asleep since "+clock(h.MachineSince)))
	case last.activity == model.ActivityRunning && last.background:
		return asUnknown(a, textutil.Clean("frozen with work running on "+h.Name+" since "+clock(h.MachineSince), 0))
	case last.activity == model.ActivityRunning:
		return asUnknown(a, textutil.Clean("frozen mid-turn on "+h.Name+" since "+clock(h.MachineSince), 0))
	default:
		a.activity, a.because, a.background, a.detail, a.since = last.activity, last.because, last.background, last.detail, last.since
		return a
	}
}

// noteAnswers notes when the view each host of snap answers with, one that
// stands, was read, else now: not when it is taken in, since a view read
// before the Mac slept reads as answering after it wakes, until its stream
// drops. Callers hold mu.
func (s *State) noteAnswers(snap node.Snapshot, now time.Time) {
	var seen map[string]struct{}
	if len(s.answeredAt) > len(snap.Hosts) {
		seen = make(map[string]struct{}, len(snap.Hosts))
	}
	for _, h := range snap.Hosts {
		if seen != nil {
			seen[h.Name] = struct{}{}
		}
		switch {
		case !h.Answering:
			s.loseExits(h.Name)
			continue
		case h.Stale:
			// Its view doesn't stand, but its machine is awake: the time its
			// processes take to exit goes on.
			continue
		}
		at := now
		if read := stamp(h.ReadAt); !read.IsZero() && read.Before(now) {
			at = read
		}
		s.answeredAt[h.Name] = at
	}
	if seen != nil {
		for host := range s.answeredAt {
			if _, ok := seen[host]; !ok && !s.hasAgentOnHost(host) {
				delete(s.answeredAt, host)
			}
		}
	}
}

func (s *State) hasAgentOnHost(host string) bool {
	for _, a := range s.agents {
		if a.rec.Host == host {
			return true
		}
	}
	return false
}

// back returns a, whose host answers, without what was kept while it
// didn't: its node's view replaces all of it.
func (a agent) back() agent {
	a.lastLive, a.machine, a.machineSince = liveView{}, "", time.Time{}
	return a
}

// withHost is the detail of an agent whose host h's machine isn't running:
// with sb1, then words.
func withHost(h node.Host, words string) string {
	return textutil.Clean("with "+h.Name+", "+words, 0)
}

// notAnswering returns the detail of an agent whose host h is offline: its
// stream down, or catching up on what its node logged meanwhile.
func notAnswering(h node.Host) string { return "unknown: " + h.Name + " " + offline(h) }

// offline says since when h hasn't answered, and why.
func offline(h node.Host) string {
	d := "offline since " + clock(h.Since)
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

// notSeen is the detail of an agent whose run host h's node (zero for this
// Mac's) hasn't been able to look for since it began.
func notSeen(h node.Host) string {
	if h.Name == "" {
		return detailNotSeen
	}
	return textutil.Clean("unknown: "+h.Name+"'s node hasn't been able to see it since it started", 0)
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
	return "it ran on " + a.rec.Host + ", which isn't answering now" + v.PickUpWords(" on "+a.rec.Host)
}
