package chief

import (
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

const (
	// limitWait is how long errands wait after one ran into a usage limit that
	// nothing says the reset of.
	limitWait = time.Hour
	// limitWaitLeast is the least they wait: a reset that is about to come, or
	// that passed while the errand ran, mustn't have them run into it in a row.
	limitWaitLeast = errandEvery
	// limitWaitMost is the most: long before a week's limit resets you may have
	// bought more or changed your plan, which nothing tells attn.
	limitWaitMost = 6 * time.Hour
	// limitFurthest is how far off a reset can be, a month's limit being the
	// longest there is: one beyond was misread, and counts as not known.
	limitFurthest = 31 * 24 * time.Hour
	// refusedWait is how long they wait after one was refused for how the
	// harness is set up or signed in, where nothing shows that it changed: a
	// keychain's sign-in, say, is in no file attn looks at. It may have been a
	// moment's trouble, so it is short at first, and twice as long each time the
	// one that tries after it is refused too, refusedWaitMost at most.
	refusedWait     = errandEvery
	refusedWaitMost = time.Hour
)

// hold is what has a harness's errands wait, as one of them ran into it: its
// account's usage limit, or, where refused has the words, how it is set up or
// signed in. It has the harness's name, when that was, when a limit resets as
// the harness said (zero for not known), and until when the errands wait. One
// tries again then, alone, and the hold is over once it answers.
type hold struct {
	harness           string
	refused           string
	at, resets, until time.Time
	// wait is how long they do after a refusal, 0 for a limit, and setUp the
	// harness as it was set up then (harness.Setups), "" where it doesn't say.
	wait  time.Duration
	setUp string
}

func (h hold) words() string {
	words := h.refused
	if words == "" {
		words = h.harness + "'s usage limit is reached"
	}
	if !h.resets.IsZero() {
		words += ", until " + model.FormatUntil(h.resets, h.at)
	}
	if !h.until.Equal(h.resets) {
		words += "; attn tries again at " + model.FormatUntil(h.until, h.at)
	}
	return words
}

// note takes what an errand on run that began at began came to, why it failed or
// "" for an answer. One that ran into its account's usage limit has the errands
// of its harness wait, and so does one refused for how that is set up; another
// harness's go on: neither is theirs. An answer after the wait ends it.
//
// While they wait none begins, so what one comes to then it met beside the one
// they wait for. That is no second try: a refusal adds nothing, and a limit that
// names no reset takes none away.
func (e *Errands) note(run harness.Errands, res harness.ErrandResult, began time.Time, why string) {
	h, ok := run.(harness.Harness)
	if !ok {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	id, now := h.ID(), e.now()
	was, held := e.holds[id], e.held(id)
	switch {
	case res.Limited:
		l := hold{harness: h.Name(), at: now, until: now.Add(limitWait)}
		if off := res.Resets.Sub(now); off > 0 && off <= limitFurthest {
			l.resets, l.until = res.Resets, now.Add(min(max(off, limitWaitLeast), limitWaitMost))
		}
		if !held || was.refused != "" || !l.resets.IsZero() {
			e.holds[id] = l
		}
	case res.Refused && held:
	case res.Refused:
		// As it is set up now: were it as the errand began, a file Codex wrote in
		// its run would end the wait at once, each time.
		r := hold{harness: h.Name(), refused: why, at: now, wait: refusedWait, setUp: setUpOf(h)}
		if e.stands(id) && !began.Before(was.at) {
			r.wait = min(max(2*was.wait, refusedWait), refusedWaitMost)
		}
		r.until = now.Add(r.wait)
		e.holds[id] = r
	case why == "" && !held:
		delete(e.holds, id)
	}
}

func setUpOf(h harness.Harness) string {
	if s, ok := h.(harness.Setups); ok {
		return s.SetUp()
	}
	return ""
}

// now is the wall clock's time alone: its monotonic reading stands still while
// the Mac sleeps, and a wait by it would last that much longer.
func (e *Errands) now() time.Time { return e.opts.Now().Round(0) }

// held reports whether the errands of harness id wait for what one of them ran
// into: not past its wait, nor before it, where the clock was set back and says
// nothing of how long that was, nor once it may be over (stands). Callers hold
// mu.
func (e *Errands) held(id string) bool {
	h, now := e.holds[id], e.now()
	return e.stands(id) && !now.Before(h.at) && now.Before(h.until)
}

// stands reports whether what held the errands of harness id may be as it was,
// waited out or not: you may have signed in to another account since, or, where
// that is what one was refused for, set the harness up otherwise. Callers hold
// mu.
func (e *Errands) stands(id string) bool {
	was, ok := e.holds[id]
	if !ok {
		return false
	}
	h, _ := e.opts.Desk.opts.Harness(id)
	if was.refused != "" && setUpOf(h) != was.setUp {
		return false
	}
	s, ok := h.(harness.SignIns)
	return !ok || !s.SignedInSince().After(was.at)
}

// heldNow is held for run's harness.
func (e *Errands) heldNow(run harness.Errands) bool {
	h, ok := run.(harness.Harness)
	if !ok {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.held(h.ID())
}

// Refused is why the last errand on the chief's harness was refused, where
// nothing shows that it changed since and none has answered: also once the wait
// is over, when the next one due tries again. "" for none.
func (e *Errands) Refused() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if id := e.opts.Desk.Harness(); e.off == "" && e.stands(id) {
		return e.holds[id].refused
	}
	return ""
}

// reset forgets what errands were refused for where config.yaml's setting for
// the chief changed since the last look: they try again as you turn them off and
// on, say. A usage limit stays as it is. Callers don't hold mu.
func (e *Errands) reset() {
	setting := e.opts.Desk.opts.Setting()
	e.mu.Lock()
	defer e.mu.Unlock()
	if setting == e.setting {
		return
	}
	e.setting = setting
	for id, h := range e.holds {
		if h.refused != "" {
			delete(e.holds, id)
		}
	}
}

// allowed is how many errands may run at once now: one alone after a hold, until
// one has answered. Callers hold mu.
func (e *Errands) allowed() int {
	if _, unsure := e.holds[e.opts.Desk.Harness()]; unsure {
		return 1
	}
	return errandsAtOnce
}

// refusing reports whether errands wait since one was refused, which fresh usage
// doesn't end. Callers hold mu.
func (e *Errands) refusing() bool {
	id := e.opts.Desk.Harness()
	return e.held(id) && e.holds[id].refused != ""
}

// uncount takes rec, whose packet was never sent, off the day's errands. Where
// held says that the others wait for that, a handoff is out of handoffEvery too:
// with no wait it would run again at once, and again. Callers don't hold mu.
func (e *Errands) uncount(rec model.Errand, held bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if held && rec.Kind == model.ErrandHandoff && e.mem != nil {
		e.lastHandoff = e.mem.lastHandoff
	}
	if !midnight(rec.StartedAt).Equal(e.day) {
		return // it was another day's
	}
	e.count--
	if rec.Kind != model.ErrandCard {
		e.memCount--
	}
	if rec.Kind == model.ErrandCompact {
		e.compactions--
	}
}
