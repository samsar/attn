// Package awake measures how long something has gone on while what it goes on
// on was awake. A process told to exit gets no nearer to it while its machine
// sleeps, so a wait measured by the wall clock is over too soon.
package awake

import "time"

// MaxGap is how far apart two looks may be for the time between them to count:
// three at attn's slowest pace, 15 s. Past it the machine may have slept, or
// nothing was heard of it.
const MaxGap = 45 * time.Second

// Span is the time awake since a moment, which its looks add up, as no one
// clock tells it. The zero Span has yet to begin. A Span compares with ==. It has
// no lock: whoever shares one guards it.
type Span struct {
	looked time.Time // the latest look; zero before the first
	lost   bool      // Lost came since
	awake  time.Duration
}

// Since takes in a look at now, by whoever watches what goes on, and returns
// the time awake from the first look until this one: call it first with the
// moment to measure from (a hangup), then at each look, wherever the thing goes
// on, on this machine or another. The time between two looks counts unless it
// is longer than MaxGap, or Lost came between them. So looks that are always
// further apart than MaxGap never add up to anything: look more often. A look
// dated before the latest, as by two callers out of turn, changes nothing.
//
// It takes that time from the looks' monotonic readings, which stand still while
// this machine sleeps, so pass now as time.Now returned it. Where either look
// lacks its reading (a time read from a file or a message, or through Round(0),
// UTC or time.UnixMilli) it goes by the wall clock: a sleep longer than MaxGap
// still doesn't count, a shorter one does. Neither reading tells of another
// machine's sleep, which only MaxGap and Lost leave out. By the wall clock, one
// set back counts nothing until it is past the latest look again. A Span isn't
// kept across processes: a later one begins another, so what it waits for gets
// its whole time again.
func (s *Span) Since(now time.Time) time.Duration {
	if !s.looked.IsZero() {
		d := now.Sub(s.looked)
		if d < 0 {
			return s.awake
		}
		if !s.lost && d <= MaxGap {
			s.awake += d
		}
	}
	s.looked, s.lost = now, false
	return s.awake
}

// Lost says that nothing is heard now of the machine the thing goes on on: the
// time from the latest look to the next one doesn't count.
func (s *Span) Lost() { s.lost = true }
