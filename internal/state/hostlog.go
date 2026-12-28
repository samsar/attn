package state

import (
	"fmt"
	"maps"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// A host's node logs the changes it observes (internal/node/nodelog), and the
// fleet replays them before the next snapshot (node.HostLogs), so what happened
// while a host was unreachable reaches the board once, in order. The log
// position commits with each record's events, so a record read twice writes
// once.

// ApplyHost takes in rec, a host log record, as an observation of that host's
// runs at the record's time. Records at or before the committed position are
// skipped unless the log went back (Rewound); invalid ones are
// node.ErrBadRecord.
func (s *State) ApplyHost(rec node.HostRecord, now time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	var (
		next map[string]agent
		b    *batch
		at   time.Time
	)
	for {
		was, known := s.positions[rec.Host]
		same := known && was.Node == rec.Position.Node && was.Epoch == rec.Position.Epoch
		switch {
		case rec.Base && (!same || rec.Position.Seq != was.Seq):
			return false, nil
		case !rec.Base && !rec.Rewound && same && rec.Position.Seq <= was.Seq:
			return false, nil
		}
		if err := validRecord(rec); err != nil {
			return false, err
		}
		at = recordTime(rec.Position.At, was.At, now)
		s.taking = &node.Host{Name: rec.Host, Answering: true, Harnesses: rec.Harnesses, Hooked: rec.Hooked, StaleIn: rec.StaleIn}
		var err error
		next, b, err = s.observe(node.Snapshot{Runs: s.placed(rec.Runs, rec.Host), Exits: rec.Exits}, rec.Host, at)
		if err != nil {
			s.taking = nil
			return false, err
		}
		if len(b.merges) == 0 || s.mergeBackedUp {
			break
		}
		s.taking = nil
		s.mu.Unlock()
		err = s.ensureMergeBackup(now)
		s.mu.Lock()
		if err != nil {
			s.stored(err, now)
			return false, err
		}
	}
	defer func() { s.taking = nil }()
	if !rec.Base {
		b.hostLogs = append(b.hostLogs, store.HostLog{Host: rec.Host, Node: rec.Position.Node, Epoch: rec.Position.Epoch, Seq: rec.Position.Seq, At: at})
	}
	if err := s.commitMerging(b, now); err != nil {
		return false, err
	}
	for id, r := range b.agents {
		if a, ok := next[id]; ok {
			a.rec = r
			next[id] = a
		}
	}
	s.fresh, s.observed = seenOn(rec.Host, s.fresh, next), seenOn(rec.Host, s.observed, next)
	return s.replace(next, false, now), nil
}

// validRecord fails with node.ErrBadRecord for a record the state can never
// take: one naming no host, node, epoch or time, or holding another host's
// run.
func validRecord(rec node.HostRecord) error {
	if rec.Host == "" || rec.Position.Node == "" || rec.Position.Epoch == "" || rec.Position.At.IsZero() {
		return fmt.Errorf("%w: it names no host, node, epoch or time", node.ErrBadRecord)
	}
	for _, r := range rec.Runs {
		if r.Host != rec.Host {
			return fmt.Errorf("%w: run %s of it isn't %s's", node.ErrBadRecord, r.Key, rec.Host)
		}
	}
	return nil
}

// recordTime dates a record: at, the node's clock less its skew, clamped
// between last (the host's last committed record) and now, so no change is
// dated out of order or in the future.
func recordTime(at, last, now time.Time) time.Time {
	at = stamp(at)
	if last = stamp(last); at.Before(last) {
		at = last
	}
	if at.After(now) {
		at = now
	}
	return at
}

// seenOn returns base, a view the state judges changes against, with host's
// agents taken from next and every other agent's from base.
func seenOn(host string, base, next map[string]agent) map[string]agent {
	out := make(map[string]agent, len(base))
	for id, a := range base {
		if a.rec.Host != host {
			out[id] = a
		}
	}
	for id, a := range next {
		if a.rec.Host == host {
			out[id] = a
		}
	}
	return out
}

// hostPositions has b record each host's log position as the snapshot shows it,
// dropping hosts removed from config.yaml. Callers hold mu.
func (s *State) hostPositions(b *batch, hosts []node.Host, now time.Time) {
	named := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		named[h.Name] = true
		if !h.Answering || h.Log.Node == "" || h.Log.Epoch == "" {
			continue
		}
		was, known := s.positions[h.Name]
		if known && was.Node == h.Log.Node && was.Epoch == h.Log.Epoch && h.Log.Seq <= was.Seq {
			continue
		}
		b.hostLogs = append(b.hostLogs, store.HostLog{Host: h.Name, Node: h.Log.Node, Epoch: h.Log.Epoch, Seq: h.Log.Seq, At: now})
	}
	if !s.observingAny() {
		return
	}
	for _, host := range sortedKeys(s.positions) {
		if !named[host] {
			b.forget = append(b.forget, host)
		}
	}
}

// Positions returns the state's position in each host's log, by host, as
// attn.db keeps it.
func (s *State) Positions() map[string]node.Position {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return maps.Clone(s.positions)
}
