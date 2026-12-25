package antigravity

import (
	"cmp"
	"log/slog"
	"maps"
	"slices"
	"time"
)

// Two agys can be on one conversation, at once or one after another, and its
// steps don't say whose each is. When an agy came to it says which are from before
// (stay). Of the rest none is told apart: once another has been there attn says
// nothing of what this one does, until it has replied by itself (past).

// stay is when an agy came to a conversation it is on: after after, and by by
// at the latest. A step from between the two may not be its own.
type stay struct{ after, by time.Time }

// openSlack is how far before an agy came a step may be and still be taken for
// one that may be its own. None was: the first came 6 to 37 ms after its agy's
// word that it opens the conversation, in each of four logs.
const openSlack = time.Second

// before reports whether at is from before the agy came.
func (s stay) before(at time.Time) bool { return at.Before(s.after.Add(-openSlack)) }

// maybeBefore reports whether at can be.
func (s stay) maybeBefore(at time.Time) bool { return at.Before(s.by) }

// stay is p's on conversation id: what its log says of when it opened it, first
// and last, else what the looks at its open files do.
func (p *agy) stay(id string) stay {
	if log := p.held.log; log.whole && log.shows == id && !log.named[id].first.IsZero() && !log.named[id].last.IsZero() {
		n := log.named[id]
		return stay{n.first, n.last}
	}
	if s, ok := p.seen[id]; ok {
		return s
	}
	return stay{after: p.proc.Start}
}

// see takes in what p is on, by a look that ended at now. last is when the one
// before it that worked began, zero for none.
func (p *agy) see(last, now time.Time) {
	seen := map[string]stay{}
	for _, id := range p.on() {
		s, was := p.seen[id]
		if !was {
			if s = (stay{after: last, by: now}); last.IsZero() {
				s.after = p.proc.Start
			}
		}
		seen[id] = s
	}
	p.seen = seen
}

// past is what the looks and reads so far say of whether an agy has its
// conversation to itself.
type past struct {
	// doubt is why its steps don't say what it does, "" where they do: another has
	// been there, or may have, and it isn't known to have replied since.
	doubt string
	// heard is when it was last told of the visits there were.
	heard time.Time
	// signs are the unfinished steps that were marked canceled, or had a reply after
	// them: those are over, even once an agy has gone back over that reply.
	signs map[sign]bool
	// alone says the last look found every agy there is, and no other on it, and
	// based that the read before was as alone, and every look since.
	alone, based bool
	// next is the step after the last of that read, until the time of its newest,
	// turn when its turn began, and aged that the read before had that turn too.
	next        int64
	until, turn time.Time
	aged        bool
}

// sign is an unfinished step as it was read.
type sign struct {
	id     string
	idx    int64
	at     time.Time
	marked bool
}

func signOf(id string, o step) sign { return sign{id, o.idx, o.at, o.marked()} }

// live is c without the open steps that are over.
func (h past) live(c conversation) conversation {
	c.steps.open = slices.DeleteFunc(slices.Clone(c.steps.open), func(o step) bool { return h.signs[signOf(c.id, o)] })
	return c
}

// replied reports whether the agy on got.steps[id] since came is known to have
// replied since the last read. The reply is its own if no other can have been there,
// and nothing it doesn't show to be over is left from before it: that can be either's.
func (h past) replied(id string, got told, came stay) bool {
	s := got.steps[id].steps
	if !h.alone || !h.based || s.reply == nil || s.reply.idx < h.next && !s.reply.at.After(h.until) {
		return false
	}
	// One that came and went unseen can have replied while a step waits, but not in a
	// turn that was there two reads ago.
	itsTurn := h.aged && s.turn != nil && s.turn.at.Equal(h.turn)
	left := func(o step) bool { return !came.before(o.at) && (o.marked() || o.at.Before(s.reply.at)) }
	return !slices.ContainsFunc(s.unfinished(), func(o step) bool {
		return left(o) && !s.spokeAfter(o) || !itsTurn && !came.before(o.at) && o.waits()
	}) && !slices.ContainsFunc(got.family.under(id), func(child summary) bool {
		return slices.ContainsFunc(got.steps[child.id].steps.unfinished(), left)
	})
}

// unfinished are the steps of s that aren't, those marked canceled among them.
func (s steps) unfinished() []step {
	return append(slices.DeleteFunc(slices.Clone(s.canceled), func(o step) bool { return !o.marked() }), s.open...)
}

// spokeAfter reports whether an agy has replied since o got its status.
func (s steps) spokeAfter(o step) bool {
	return s.reply != nil && o.idx < s.reply.idx && !s.reply.at.Before(o.at)
}

// visit is an agy on a conversation.
type visit struct {
	id string
	by *agy
}

// visited is when a visit was last known to be, and told when attn learned so: one
// it learns of late is as new as one it sees.
type visited struct{ at, told time.Time }

func (a *Adapter) visit(id string, by *agy, at, now time.Time) {
	if v := (visit{id, by}); !a.visits[v].at.Equal(at) {
		a.visits[v] = visited{at, now}
	}
}

// visitsFor is how long a visit is kept that no look finds any more, for an agy that
// was there then and whose looks fail.
const visitsFor = time.Hour

// meet takes in where each agy is, and notes of each whether another has been on its
// conversation, or on one of its subagents', since it came there. One that had left by
// then is none, nor is one in another home. all says that follow took in every other
// agy there is.
func (a *Adapter) meet(all bool) {
	now := a.cfg.Now()
	maps.DeleteFunc(a.visits, func(_ visit, was visited) bool { return now.Sub(was.at) > visitsFor })
	for _, q := range a.agys {
		switch {
		case q.away:
		case q.heldAt.IsZero() && !q.listed:
			// It has gone, and no look has said that it wasn't there.
			a.visit(q.args.conversation, q, q.proc.Start, now)
		case q.failed == 0 && !q.gone:
			for _, id := range q.on() {
				a.visit(id, q, now, now)
			}
		}
	}
	for _, p := range a.agys {
		switch {
		case p.gone:
			p.past.based = false
		case p.session():
			a.meets(p, now, all)
		}
	}
}

// meets is meet for p.
func (a *Adapter) meets(p *agy, now time.Time, all bool) {
	id := p.conversation()
	if id != p.pastOf {
		p.trusts(a.cfg.Log, "it is on another conversation")
		p.pastOf, p.past = id, past{}
	}
	on, came := p.on(), p.stay(id).by
	p.other, p.past.alone = "", all && p.failed == 0
	for _, q := range a.agys {
		if q == p || q.away || q.failed == 0 && !q.gone {
			continue
		}
		p.past.alone = false
		where := q.on()
		if len(where) == 0 && !q.held.log.quits {
			where = []string{q.args.conversation} // which it can have opened since
		}
		// One whose lock p has now let go of it.
		if q.listed && common(on, where) && !common(p.held.locks, q.held.locks) {
			p.other = unknownSecond
		}
	}
	for v, was := range a.visits {
		switch {
		case v.by == p, !slices.Contains(on, v.id), was.at.Before(came):
			continue
		case !was.told.After(p.past.heard):
		case p.failed > 0: // it can have gone elsewhere before that, which the next look says
			p.other = cmp.Or(p.other, p.past.doubt, unknownMaybe)
		case v.by.heldAt.IsZero():
			p.doubts(a.cfg.Log, unknownMaybe, "it was started with it, and no look at it worked", "other", v.by.proc.PID)
		default:
			p.doubts(a.cfg.Log, unknownLeft, "a look found it there", "other", v.by.proc.PID)
		}
		if !v.by.gone && v.by.failed == 0 && slices.Contains(v.by.on(), v.id) {
			p.other = unknownShared
		}
	}
	p.past.based = p.past.based && p.past.alone
	if p.failed == 0 {
		p.past.heard = now
	}
}

func common(a, b []string) bool {
	return slices.ContainsFunc(a, func(id string) bool { return slices.Contains(b, id) })
}

// takeIn takes in what was read of p's conversation id and its subagents'.
func (p *agy) takeIn(id string, got told, log *slog.Logger) {
	came, h := p.stay(id), &p.past
	p.shown(got.steps[id], came, log)
	for _, child := range got.family.under(id) {
		p.shown(got.steps[child.id], came, log)
	}
	if h.doubt == "" || got.err != nil || got.family.more || got.failed(id) != nil {
		return
	}
	if h.replied(id, got, came) {
		p.trusts(log, "it has replied since")
		return
	}
	s, was := got.steps[id].steps, h.turn
	h.based, h.aged, h.next, h.until, h.turn = h.alone, false, 0, time.Time{}, time.Time{}
	if s.last != nil {
		h.next, h.until = s.last.idx+1, s.last.at
	}
	if s.reply != nil && s.reply.at.After(h.until) {
		h.until = s.reply.at
	}
	if s.turn != nil {
		h.aged, h.turn = s.turn.at.Equal(was), s.turn.at
	}
}

// shown takes in what the unfinished steps of c show of another agy there: one is
// marked canceled, as an agy marks them when it opens a conversation; or one that
// waits has a reply after it, as no agy replies while a step of its own waits.
func (p *agy) shown(c conversation, came stay, log *slog.Logger) {
	for _, o := range c.steps.unfinished() {
		it := signOf(c.id, o)
		if p.past.signs[it] || !it.marked && !c.steps.spokeAfter(o) {
			continue
		}
		if p.past.signs == nil {
			p.past.signs = map[sign]bool{}
		}
		p.past.signs[it] = true
		words := unknownLeft
		if came.maybeBefore(o.at) {
			words = unknownWhose
		}
		switch {
		case came.before(o.at):
		case it.marked:
			p.doubts(log, words, "a step of its is marked canceled")
		case o.waits() && p.past.doubt == "": // in doubt the reply can be its own (replied)
			p.doubts(log, words, "there is a reply after a step that waits")
		}
	}
}

// doubts puts p in doubt in words, and logs why. That another has been there says
// more than that one may have.
func (p *agy) doubts(log *slog.Logger, words, why string, args ...any) {
	p.past.alone, p.past.based = false, false // it can be there still
	args = append([]any{"pid", p.proc.PID, "why", why}, args...)
	switch {
	case p.past.doubt != "":
	case words == unknownLeft:
		log.Info("another agy has been on an agy's conversation, so attn can't tell what that one does", args...)
	default:
		log.Info("another agy may have been on an agy's conversation, so attn can't tell what that one does", args...)
	}
	if p.past.doubt == "" || words == unknownLeft {
		p.past.doubt = words
	}
}

// trusts ends the doubt p is in, if it is.
func (p *agy) trusts(log *slog.Logger, why string) {
	if p.past.doubt != "" {
		log.Info("attn can tell again what an agy does", "pid", p.proc.PID, "why", why)
	}
	p.past.doubt = ""
}
