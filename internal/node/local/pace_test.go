package local

import (
	"testing"
	"time"

	"github.com/samsar/attn/internal/awake"
	"github.com/samsar/attn/internal/model"
)

// Whoever counts by the node's looks allows for its slowest pace, no board open:
// awake.MaxGap for the time between two of them, and model.LostAfter for the two
// that a harness may take until it can tell again.
func TestTheSlowestPace(t *testing.T) {
	// longest is how long one observation may take: 5 s for the claude command, 2 s
	// for Codex's files, 1 s for OpenCode's database while it is locked, and
	// listTimeout for each of attn's tmux's two listings. That is 10 s. Antigravity,
	// off by default, may take 3 s more, so two looks end 28 s apart at most.
	const longest = 5*time.Second + 2*time.Second + time.Second + 2*listTimeout
	const antigravity = 3 * time.Second
	if awake.MaxGap < 3*idleInterval || awake.MaxGap < idleInterval+longest+antigravity {
		t.Errorf("awake.MaxGap is %s; want three looks' time at least, %s, and what the longest look takes, %s", awake.MaxGap, 3*idleInterval, idleInterval+longest+antigravity)
	}
	// Antigravity's time isn't in LostAfter: only if it and every other harness take
	// all of theirs is an agent said to be unknown some seconds early.
	if model.LostAfter < 2*idleInterval+longest {
		t.Errorf("model.LostAfter is %s; want two looks' time and a long look's, %s", model.LostAfter, 2*idleInterval+longest)
	}
}
