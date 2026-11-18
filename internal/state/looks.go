package state

import (
	"context"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// Your looks, which the chief's shift change is judged by: your acts
// through the API (anything attn records as yours, asking for the desk, and
// starting an agent or the desk), and a prompt you type to any agent, read
// from its hooks, attn's own replies left out by their hash. Never a poll's
// event, a daemon's restart, attn's own acts or a write of the chief's. The times are the wall clock's, so a
// Mac asleep counts toward away. They are kept in attn.db, so a restart
// loses neither the newest look nor an absence a shift change hasn't taken
// up yet.

// Away is how long without a look counts as being away, for the daily
// shift change.
const Away = 6 * time.Hour

// lookKept is how far a look moves past the one kept before it is written:
// away is measured in hours.
const lookKept = time.Minute

// loadLooks reads your looks as last kept. Callers own s.
func (s *State) loadLooks(ctx context.Context) error {
	l, err := s.store.Looks(ctx)
	if err != nil {
		return fmt.Errorf("load your looks: %w", err)
	}
	s.looks, s.looksKept = l, l
	return nil
}

// Looks returns your newest look, and when you last went away 6 hours or
// more where a shift change hasn't taken that absence up.
func (s *State) Looks() store.Looks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.looks
}

// Look takes in a look of yours at now that records nothing else: asking
// for the desk (~, attn chief) or starting an agent.
func (s *State) Look(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	b := newBatch()
	s.look(now, b)
	if err := s.commit(b, now); err != nil {
		// The next look keeps it; the trust verdict shows the failed write.
		s.settle(false, now)
	}
}

// look takes in a look of yours at at: one 6 hours or more after the last
// marks when you went away. b gets the looks to keep where they moved
// enough. Callers hold mu.
func (s *State) look(at time.Time, b *batch) {
	at = stamp(at)
	if !at.After(s.looks.At) {
		return
	}
	if !s.looks.At.IsZero() && at.Sub(s.looks.At) >= Away {
		s.looks.Away = s.looks.At
	}
	s.looks.At = at
	s.keepLooks(b)
}

// keepLooks adds the looks to b where they moved past lookKept, or away
// changed. Callers hold mu.
func (s *State) keepLooks(b *batch) {
	if s.looks.At.Sub(s.looksKept.At) < lookKept && s.looks.Away.Equal(s.looksKept.Away) {
		return
	}
	l := s.looks
	b.looks = &l
}

// looked notes that b, as committed, holds an act of yours. Callers hold
// mu.
func (s *State) looked(b *batch, now time.Time) {
	for _, e := range b.events {
		if e.Source == store.SourceYou {
			s.look(now, b)
			return
		}
	}
}

// lookAtPrompts takes in the prompts snap's hooks report that are new since
// the last look at their run, attn's replies left out: each is a look, and
// one typed in the desk takes up the absence a shift change waits on,
// unless its handoff has begun. Callers hold mu.
func (s *State) lookAtPrompts(snap node.Snapshot, b *batch) {
	desk, _ := s.runningDesk()
	for run := range s.promptSeen {
		if _, ok := snap.Prompts[run]; !ok {
			delete(s.promptSeen, run)
		}
	}
	for run, prompts := range snap.Prompts {
		for _, p := range prompts {
			if !p.At.After(s.promptSeen[run]) {
				continue
			}
			s.promptSeen[run] = p.At
			// One older than the newest look, such as a hook spooled before a
			// restart, says nothing new of where you are.
			if s.attnsReply(run, p.Hash) || !p.At.After(s.looks.At) {
				continue
			}
			s.look(p.At, b)
			if run == desk.run && run != "" {
				s.deskPrompted(p.At, b)
			}
		}
	}
}

// attnsReply reports whether a prompt with hash on run is a reply attn
// typed. Callers hold mu.
func (s *State) attnsReply(run, hash string) bool {
	for _, op := range s.replies {
		if op.RunKey == run && op.PromptHash != "" && op.PromptHash == hash {
			return true
		}
	}
	return false
}

// deskPrompted takes up the absence a shift change waits on, and calls off
// one asked for it that hasn't begun handing off: you are at the desk.
// Callers hold mu.
func (s *State) deskPrompted(at time.Time, b *batch) {
	nd := s.desk.newDesk
	if nd != nil && nd.auto && !nd.handing.IsZero() {
		return
	}
	if nd != nil && nd.auto && at.After(nd.asked) {
		s.desk.newDesk = nil
		s.log.Info("a prompt in the desk called off its shift change")
	}
	if !s.looks.Away.IsZero() {
		s.looks.Away = time.Time{}
		s.keepLooks(b)
	}
}
