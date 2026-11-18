package chief

import (
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
)

// The shift change: attn hands the desk's conversation into memory and
// begins a new desk on it, so nobody rolls the desk over by hand. daily
// (the default) is due once you have been away 6 hours, when the desk's
// conversation began before you went away and has a prompt of yours;
// context when its context passes 60% and it has been quiet 30 minutes,
// which is daily's backstop too; never only when you ask. It is worked out
// again at each look from your looks and the desk, never from a flag a
// restart loses.

const (
	// AwayFor is how long without a look is being away.
	AwayFor = state.Away
	// shiftContext and shiftQuiet are context's rule: the context's percent
	// used, and how long the desk has been at its prompt.
	shiftContext = 60
	shiftQuiet   = 30 * time.Minute
)

// ShiftNow is what a shift change is judged by: the rule, your looks, when
// the desk's conversation began and whether it has a prompt of yours, its
// context, and since when it has been at its prompt (zero while not).
type ShiftNow struct {
	Rule     model.Rotate
	Looks    store.Looks
	Began    time.Time
	Prompted bool
	Context  float64
	Quiet    time.Time
	Now      time.Time
}

// ShiftDue returns why a shift change is due, daily or context, "" for
// none; for daily, when the absence it is for began.
func ShiftDue(n ShiftNow) (model.BeganWhy, time.Time) {
	if n.Rule == model.RotateNever {
		return "", time.Time{}
	}
	away := n.Looks.Away
	if !n.Looks.At.IsZero() && n.Now.Sub(n.Looks.At) >= AwayFor {
		away = n.Looks.At
	}
	if n.Rule == model.RotateDaily && !away.IsZero() && n.Prompted && n.Began.Before(away) {
		return model.BeganDaily, away
	}
	if n.Context >= shiftContext && !n.Quiet.IsZero() && n.Now.Sub(n.Quiet) >= shiftQuiet {
		return model.BeganContext, time.Time{}
	}
	return "", time.Time{}
}

// ShiftNote is the line written on a new desk's pane before Claude draws,
// for a shift change attn began; "" for one you asked for.
func ShiftNote(why model.BeganWhy) string {
	switch why {
	case model.BeganDaily:
		return "attn began a new desk: you were away 6 hours; the last desk's handoff is in its memory"
	case model.BeganContext:
		return "attn began a new desk: the last one's context passed 60%; its handoff is in this one's memory"
	case model.BeganFirst, model.BeganAsked:
	}
	return ""
}
