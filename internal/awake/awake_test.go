package awake_test

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/awake"
	"github.com/samsar/attn/internal/awake/awaketest"
)

// steps are looks after a first one: each the time passed awake since the look
// before it, that slept, and whether nothing was heard in between.
type step struct {
	awake, slept time.Duration
	lost         bool
}

// Only the time awake counts: sleep never does with monotonic readings, and
// without them, or on another machine, one longer than MaxGap doesn't.
func TestSince(t *testing.T) {
	const s = time.Second
	tests := []struct {
		name  string
		steps []step
		want  time.Duration
		// wall is the time by the wall clock alone, want where zero.
		wall time.Duration
	}{
		{"the first look alone", nil, 0, 0},
		{"looks 15 s apart", []step{{awake: 15 * s}, {awake: 15 * s}, {awake: 15 * s}}, 45 * s, 0},
		{"looks as far apart as counts", []step{{awake: awake.MaxGap}}, awake.MaxGap, 0},
		{"looks further apart", []step{{awake: 5 * s}, {awake: awake.MaxGap + 1}, {awake: 5 * s}}, 10 * s, 0},
		{"a night's sleep", []step{{awake: 5 * s}, {awake: 10 * s, slept: 8 * time.Hour}, {awake: 5 * s}}, 20 * s, 10 * s},
		{"a nap shorter than MaxGap", []step{{awake: 5 * s}, {awake: 10 * s, slept: 30 * s}, {awake: 5 * s}}, 20 * s, 50 * s},
		{"a gap in what is heard", []step{{awake: 5 * s}, {awake: 20 * s, lost: true}, {awake: 5 * s}}, 10 * s, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var span, wall awake.Span
			now := time.Now()
			got, gotWall := span.Since(now), wall.Since(now.Round(0))
			for _, st := range tt.steps {
				if st.lost {
					span.Lost()
					wall.Lost()
				}
				now = awaketest.Slept(now.Add(st.awake), st.slept)
				got, gotWall = span.Since(now), wall.Since(now.Round(0))
			}
			if got != tt.want {
				t.Errorf("%s awake, want %s", got, tt.want)
			}
			if tt.wall == 0 {
				tt.wall = tt.want
			}
			if gotWall != tt.wall {
				t.Errorf("without monotonic readings %s awake, want %s", gotWall, tt.wall)
			}
		})
	}
}

// A look dated before the latest, as by two callers out of turn, neither counts
// nor has time counted twice from it.
func TestSinceOutOfOrder(t *testing.T) {
	start := time.Now()
	var span awake.Span
	for i, look := range []struct {
		at   time.Duration
		lost bool
		want time.Duration
	}{
		{0, false, 0},
		{40 * time.Second, false, 40 * time.Second},
		{0, false, 40 * time.Second},
		{40 * time.Second, false, 40 * time.Second},
		{0, true, 40 * time.Second},
		{40 * time.Second, false, 40 * time.Second},
		{60 * time.Second, false, 60 * time.Second},
	} {
		if look.lost {
			span.Lost()
		}
		if got := span.Since(start.Add(look.at)); got != look.want {
			t.Errorf("look %d, at %s: %s awake, want %s", i, look.at, got, look.want)
		}
	}
}

// One look without its monotonic reading is enough to go by the wall clock, and
// a clock set back counts nothing.
func TestSinceByTheWallClock(t *testing.T) {
	start := time.Now()
	after := awaketest.Slept(start.Add(10*time.Second), 20*time.Second)
	for name, looks := range map[string][2]time.Time{"the first without": {start.Round(0), after}, "the second without": {start, after.Round(0)}} {
		var span awake.Span
		span.Since(looks[0])
		if got := span.Since(looks[1]); got != 30*time.Second {
			t.Errorf("%s: %s, want 30s", name, got)
		}
	}
	var span awake.Span
	span.Since(start)
	span.Since(start.Add(10 * time.Second))
	if got := span.Since(start.Add(time.Second)); got != 10*time.Second {
		t.Errorf("the clock set back: %s, want 10s", got)
	}
}
