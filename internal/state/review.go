package state

import (
	"fmt"
	"time"

	"github.com/samsar/attn/internal/textutil"
)

// What you typed in all your sessions is the chief's to learn from once a week: attn
// tells its desk that there is a week of it, where one runs, and never starts one for
// that. Whether there is enough to go through, the caller knows (OfferReview).

// reviewEvery is how long after the chief went through your sessions, or was told to,
// it is told again.
const reviewEvery = 7 * 24 * time.Hour

// reviewLine is what attn types at the desk's prompt then.
const reviewLine = wakePrefix + "there is a week of what the person typed in all their sessions to learn from: sessions_review has it"

// IsReviewLine reports whether asked, a prompt the desk took, is attn's line of the
// week, in whose turn you asked for nothing.
func IsReviewLine(asked string) bool { return textutil.Clean(asked, 0) == reviewLine }

// ReviewDue reports whether the running desk is to be told that a week of what you
// typed is there, and isn't about to be.
func (s *State) ReviewDue(now time.Time) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, running := s.runningDesk()
	return running && !s.hears.review && !stamp(now).Before(s.hears.reviewed.Add(reviewEvery))
}

// OfferReview has the desk be told that a week of what you typed is there, or not.
func (s *State) OfferReview(offer bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hears.review = offer
}

// reviewWaits reports whether the desk is to be told of the week. Callers hold mu.
func (s *State) reviewWaits() bool {
	_, running := s.runningDesk()
	return running && s.hears.review
}

// Reviewed takes in that the chief went through what you typed in all your sessions.
func (s *State) Reviewed(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now = stamp(now)
	b := newBatch()
	b.reviewed = &now
	if err := s.commit(b, now); err != nil {
		s.settle(false, now)
		return fmt.Errorf("record that the chief went through your sessions: %w", err)
	}
	s.settle(true, now)
	return nil
}
