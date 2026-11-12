package opencode

import (
	"regexp"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// maxTitleRunes bounds a session title OpenCode's database holds; it is
// shown by the board and the CLI, which don't clean at render.
const maxTitleRunes = 200

// On disk an OpenCode session's state is two facts, not a status: the claim
// a running turn holds (time_suspended; one left by a server's shutdown is
// resumed by the next server) and how its last turn ended (time_idle,
// idle_outcome). A turn waiting on a permission holds its claim just as a
// running one does; only the plugin's events tell them apart.

// detailNoServer is a claimed session's detail while no server that could
// hold its claim runs.
const detailNoServer = "unknown: OpenCode's server isn't running; the turn resumes when it starts"

// doing is what a session is doing, timed by OpenCode's own clock.
type doing struct {
	activity model.Activity
	because  model.Because
	detail   string
	since    time.Time
}

// mapSession is what s says its session is doing; served reports whether
// a server that may hold its claim is running. It is pure, so the table
// test pins every rule.
func mapSession(s session, served bool) doing {
	switch {
	case !s.Suspended.IsZero() && !served:
		return doing{activity: model.ActivityUnknown, detail: detailNoServer}
	case !s.Suspended.IsZero() && !s.Compacting.IsZero():
		// OpenCode 2 never sets time_compacting; a session OpenCode 1
		// left compacting says so only while a turn claims it.
		return doing{activity: model.ActivityRunning, detail: detailCompacting, since: later(s.Suspended, s.Compacting)}
	case !s.Suspended.IsZero():
		return doing{activity: model.ActivityRunning, detail: detailBusy, since: s.Suspended}
	case s.Idle.IsZero():
		// Never prompted, or migrated from OpenCode 1 with no turn's end.
		return doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone, detail: detailTurnDone, since: s.Created}
	}
	d := doing{activity: model.ActivityNeedsYou, because: model.BecauseTurnDone, detail: detailTurnDone, since: s.Idle}
	switch s.Outcome {
	case "failed":
		d.because, d.detail = model.BecauseError, errorDetail(s.Failure)
	case "interrupted":
		d.detail = detailInterrupted
	}
	return d
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// fallbackTitle matches the placeholder title OpenCode gives an untitled
// session (util/src/session-title-fallback.ts); the card shows the folder
// instead.
var fallbackTitle = regexp.MustCompile(`^(New session|Child session) - \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)

// titleOf is s's own title; "" for none or OpenCode's placeholder.
func titleOf(s session) string {
	if fallbackTitle.MatchString(s.Title) {
		return ""
	}
	return textutil.Clean(s.Title, maxTitleRunes)
}
