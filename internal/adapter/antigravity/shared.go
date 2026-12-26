package antigravity

import (
	"cmp"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/samsar/attn/internal/node"
)

// Two agys can be on one conversation, at once or one after another, and its
// steps don't say whose each is. When an agy came to it says which are from before
// (stay). Of the rest none is told apart: once another has been there attn says
// nothing of what this one does, until it has replied after that one was there last
// (past). That another was there attn knows by a look that finds it there, by the logs
// (search.go), and by what it did to the steps (shown).

// stay is when an agy came to a conversation it is on: after after, and by by at the
// latest. A step from between the two may not be its own. look is the first look that
// found it there, 0 for none. back is since when a step dated before after may be its own
// all the same, as the clock was set back while it was there: zero for never.
type stay struct {
	after, by time.Time
	look      int
	back      time.Time
}

// openSlack is how far before an agy came a step may be and still be taken for
// one that may be its own. None was: the first came 6 to 37 ms after its agy's
// word that it opens the conversation, in each of four logs.
const openSlack = time.Second

// before reports whether at is from before the agy came.
func (s stay) before(at time.Time) bool {
	return at.Before(s.after.Add(-openSlack)) && (s.back.IsZero() || at.Before(s.back))
}

// maybeBefore reports whether at can be.
func (s stay) maybeBefore(at time.Time) bool { return at.Before(s.by) }

// stay is p's on conversation id: what its log says of when it opened it, first
// and last, else what the looks at its open files do.
func (p *agy) stay(id string) stay {
	s, ok := p.seen[id]
	if !ok {
		s.after = p.proc.Start
	}
	if log := p.held.log; log.whole && log.shows == id && !log.named[id].first.IsZero() && !log.named[id].last.IsZero() {
		s.after, s.by = log.named[id].first, log.named[id].last
		if !log.back.IsZero() { // it can have written steps before that line
			s.by, s.back = latest(s.after, s.by), log.back.Add(-lastSteps)
		}
	}
	return s
}

// see takes in what p is on, by the look called look, that ended at now. last is when
// the one before it that worked began, zero for none.
func (p *agy) see(last, now time.Time, look int) {
	seen := map[string]stay{}
	for _, id := range p.on() {
		s, was := p.seen[id]
		if !was {
			if s = (stay{after: last, by: now, look: look}); last.IsZero() {
				s.after = p.proc.Start
			}
		}
		seen[id] = s
	}
	p.seen = seen
}

// past is what attn knows of other agys on an agy's conversation since that came there.
type past struct {
	// came is when it did, by its log. It can leave and come back between two looks.
	came time.Time
	// until is when another was there last, or may have been, and over what that was
	// when the agent last replied after it, which settles all from before. words say
	// what attn knows of it, why how, and who is its pid, 0 where that isn't known.
	until, over time.Time
	words, why  string
	who         int
	// doubt is why its steps don't say what it does, "" where they do.
	doubt string
	// there are the others that the last look found there, true, or couldn't place, and
	// heard is the last look that knew all the logs.
	there map[*agy]bool
	heard int
	// read is when its steps were last read, spoke when it had last replied then, and
	// asks the step it waited at, nil for none. company says that since then there was
	// an agy that attn can't tell the conversation of.
	read, spoke time.Time
	asks        *step
	company     bool
	// signs are the unfinished steps that are over: marked canceled, or with a reply
	// after them, even once an agy has gone back over that; and those from before the
	// agent's first reply once any other was gone, which is past its own by that, and
	// the others' ended with them.
	signs map[sign]bool
}

// learns takes in that another was on the conversation until then.
func (h *past) learns(until time.Time, words, why string, who int) {
	if until.After(h.until) {
		h.until = until
	}
	if until.After(h.over) && (h.words == "" || words == unknownLeft && h.words != unknownLeft) {
		h.words, h.why, h.who = words, why, who
	}
}

// unsettled reports whether the agent isn't known to have replied since another was
// there, and holds that it won't be by a reply from before now.
func (h *past) unsettled() bool { return h.until.After(h.over) }

func (h *past) holds(now time.Time) {
	if h.unsettled() && now.After(h.until) {
		h.until = now
	}
}

// settles takes in whether the steps of the agy with pid say what it does, and logs
// why where that has changed, "" for it has replied.
func (h *past) settles(log *slog.Logger, pid int) {
	switch was := h.doubt; {
	case !h.unsettled():
		if h.doubt, h.words = "", ""; was != "" {
			log.Info("attn can tell again what an agy does", "pid", pid, "why", "it has replied since")
		}
	default:
		if h.doubt = h.words; was != "" {
			return
		}
		args := []any{"pid", pid, "why", h.why}
		if h.who != 0 {
			args = append(args, "other", h.who)
		}
		if h.words == unknownLeft {
			log.Info("another agy has been on an agy's conversation, so attn can't tell what that one does", args...)
			return
		}
		log.Info("another agy may have been on an agy's conversation, so attn can't tell what that one does", args...)
	}
}

// live is c without the open steps that are over.
func (h *past) live(c conversation) conversation {
	c.steps.open = slices.DeleteFunc(slices.Clone(c.steps.open), func(o step) bool { return h.signs[signOf(c.id, o)] })
	if last := c.steps.last; last != nil && last.unfinished() && h.signs[signOf(c.id, *last)] {
		c.steps.last = cmp.Or(c.steps.reply, last)
	}
	return c
}

// latest is c with the agent's newest step as its last, where that is another's from before
// the agent replied: the other's turn was longer, and ends in a later place. A step dated
// ahead of now is from before the clock was set back.
func (h *past) latest(c conversation, now time.Time) conversation {
	last, newest := c.steps.last, c.steps.newest
	if last != nil && newest != nil && !last.at.After(h.over) && newest.at.After(h.over) && !newest.at.After(now) {
		c.steps.last = newest
		// What still runs from before its last reply doesn't hold up its turn, as in live.
		c.steps.open = slices.DeleteFunc(slices.Clone(c.steps.open), func(o step) bool {
			return o.known() && !o.waits() && !o.at.IsZero() && o.at.Before(c.steps.spoke)
		})
	}
	return c
}

// sign is an unfinished step as it was read.
type sign struct {
	id     string
	idx    int64
	at     time.Time
	marked bool
}

func signOf(id string, o step) sign { return sign{id, o.idx, o.at, o.marked()} }

func (h *past) passes(it sign) {
	if h.signs == nil {
		h.signs = map[sign]bool{}
	}
	h.signs[it] = true
}

// unfinished are the steps of s that aren't, those marked canceled among them.
func (s steps) unfinished() []step {
	return append(slices.DeleteFunc(slices.Clone(s.canceled), func(o step) bool { return !o.marked() }), s.open...)
}

// spokeAfter reports whether an agy has replied since o got its status.
func (s steps) spokeAfter(o step) bool {
	return s.reply != nil && o.idx < s.reply.idx && !s.reply.at.Before(o.at)
}

// meet takes in where each agy is, and has been by the logs, and notes of each whether
// another was on its conversation, or on one of its subagents', since it came there. One in
// another home is on none of them. all says that follow took in every other agy there is.
func (a *Adapter) meet(all bool) {
	for _, p := range a.agys {
		if p.session() {
			a.meets(p, a.cfg.Now(), all)
		}
	}
}

// meets is meet for p.
func (a *Adapter) meets(p *agy, now time.Time, all bool) {
	id := p.conversation()
	if len(p.held.locks) == 0 { // what is found of it while its home isn't told holds after that
		id = cmp.Or(p.held.log.shows, id)
	}
	on := p.on()
	if shows := p.held.log.shows; p.failed > 0 && shows != "" && shows != id {
		id, on = shows, []string{shows} // it has gone there since the last look at it that worked
	}
	h, came := &p.past, p.stay(id)
	first := p.held.log.named[id].first
	if back := id == p.pastOf && !h.came.IsZero() && !first.IsZero() && !first.Equal(h.came); back || id != p.pastOf {
		why := "it is on another conversation"
		if back {
			why = "it has been on another conversation"
		}
		if h.doubt != "" {
			a.cfg.Log.Info("attn can tell again what an agy does", "pid", p.proc.PID, "why", why)
		}
		p.pastOf, p.past = id, past{}
		if s, ok := p.seen[id]; ok {
			came.look, s.look = a.look, a.look
			p.seen[id] = s
		}
	}
	if !first.IsZero() {
		h.came = first
	}
	if came.look == 0 {
		came.look = a.look
	}
	now = latest(now, h.spoke) // what a look finds is from after that, though the clock was set back
	p.other = ""
	there, window, last := map[*agy]bool{}, "", ""
	for _, q := range a.agys {
		if q == p || q.away {
			continue
		}
		// One that can't be looked at has let go of a lock that p has now.
		log, here := q.held.log, common(on, q.on()) && (q.failed == 0 || !common(p.held.locks, q.held.locks))
		switch {
		case !q.gone && here && (q.failed == 0 || slices.Contains(on, log.shows)):
			there[q], p.other = true, unknownShared
			h.learns(now, unknownLeft, "a look found it there", q.proc.PID)
		case q.heldAt.IsZero() && slices.Contains(on, q.args.conversation):
			// It can have opened it since, and where it has gone attn won't know.
			if !q.gone {
				p.other = cmp.Or(p.other, unknownSecond)
				there[q] = false
			} else if !q.proc.Start.Before(came.by) {
				h.learns(now, unknownMaybe, "it was started with it, and no look at it worked", q.proc.PID)
			}
		case !q.gone && (here && log.shows == "" || a.unplaced(q, on)):
			if h.holds(now); q.args == (start{goesOn: true, home: q.args.home, noServer: q.args.noServer}) && a.begins(q) {
				last = unknownLast
			} else if !a.opening(q, on) {
				p.other = cmp.Or(p.other, unknownSecond)
				switch idle := !here && q.failed == 0 && now.Sub(q.proc.Start) >= opensWithin; {
				case idle && q.foreign:
					window = cmp.Or(window, unknownHome)
				case idle:
					window = unknownWindow
				}
			}
			// The last look at it that worked can have found it there when p's didn't work.
			there[q] = here || h.there[q]
			// Where no look at it has worked, the next that does finds its log, which
			// says where it has been.
			if a.unsearched == 0 && a.wasHidden(q) {
				h.learns(now, unknownMaybe, "attn can't tell where it has been", q.proc.PID)
			}
		case q.gone && q.heldAt.IsZero() && came.look < a.look && a.unplaced(q, on):
			h.learns(now, unknownMaybe, "it has gone, and no look at it worked", q.proc.PID)
		}
		if (q.gone || q.failed > 0) && a.hides(q) {
			h.holds(now)
		}
	}
	for q, found := range h.there {
		// It can have gone just now, which its log says, if it says such things at all.
		switch _, named := q.held.log.named[id]; {
		case found && (!named || there[q]):
			h.learns(now, unknownLeft, "a look found it there", q.proc.PID)
		case !found && a.mute(q.held.log):
			if h.holds(now); q.gone && a.wasHidden(q) { // before its log could be read
				h.learns(now, unknownMaybe, "it has gone, and attn can't tell where it has been", q.proc.PID)
			}
		default:
			continue
		}
		if q.gone && a.agys[q.key] == q { // one look can miss it
			there[q] = found
		}
	}
	h.there, h.company = there, h.company || a.accompanied(p)
	if !p.heldAt.IsZero() { // else its own log can't be told from the others
		a.wereThere(p, on, came)
	}
	if a.searched.IsZero() || a.unsearched > 1 || len(on) > 0 && a.unsaid(p) {
		p.other = cmp.Or(p.other, unknownMaybe)
	}
	if p.other == unknownSecond {
		p.other = cmp.Or(window, p.other)
	}
	p.other = cmp.Or(p.other, last)
	if p.other != "" || !all {
		h.holds(now)
	}
	if p.other == unknownShared && !p.gone {
		h.settles(a.cfg.Log, p.proc.PID)
	}
}

// wereThere takes in, for p, which is on the conversations on and came there at came,
// what the logs say of others that were on one of them since and aren't any more.
func (a *Adapter) wereThere(p *agy, on []string, came stay) {
	h := &p.past
	for name, r := range a.logs {
		if name == p.held.log.name {
			continue
		}
		for _, id := range on {
			n, ok := r.named[id]
			if !ok || n.left.IsZero() && r.ended.IsZero() {
				continue
			}
			// What was written since a look that had found p there is from since then,
			// whatever the clock said.
			until, by := r.stayed(id)
			if n.left.IsZero() {
				n.after = max(n.after, r.after)
			}
			if n.after < came.look && (n.first.IsZero() || n.first.Before(came.after)) && !until.After(came.after) {
				continue
			}
			if h.heard > 0 && n.after >= h.heard {
				by = latest(by, h.spoke)
			}
			h.learns(by, unknownLeft, "its log says that it was there", 0)
		}
	}
	if a.listed == a.look {
		h.heard = a.look
	}
}

// unsaid reports whether this look, which couldn't read all the logs, left out what can
// say that another was where p is: one has grown that isn't of an agy with a lock of its
// own, which says where that is; or none could be read, and an agy without one is there,
// or has gone.
func (a *Adapter) unsaid(p *agy) bool {
	if a.unsearched == 0 {
		return false
	}
	placed := map[string]bool{p.held.log.name: true}
	for _, q := range a.agys {
		switch can := q.args.use != useServer && q.args.use != useOther; {
		case q == p:
		case !can, q.away, !q.gone && q.failed == 0 && !q.bare && len(q.held.locks) > 0:
			placed[q.held.log.name] = true
		case a.listed != a.look:
			return true
		}
	}
	for name, r := range a.logs {
		if !placed[name] && !r.whole && !r.lost && r.size > max(r.offset, r.skipped) {
			return true
		}
	}
	return false
}

// unplaced reports whether attn can't tell where q is, which can so be on one of ids: it
// is on a conversation without its lock, or on none, and its log doesn't say which.
func (a *Adapter) unplaced(q *agy, ids []string) bool {
	unseen := q.failed > 1 || q.failed == 0 && len(q.held.locks) == 0 && len(q.held.open) == 0
	elsewhere := q.args.use == usePrint && q.args.conversation != "" && !slices.Contains(ids, q.args.conversation)
	return unseen && !elsewhere && a.hides(q)
}

// opening reports whether q has only just begun, and was told to open one conversation, that
// is none of ids: it is taken to be on its way there.
func (a *Adapter) opening(q *agy, ids []string) bool {
	to := q.args.conversation
	return to != "" && q.args == start{conversation: to, names: 1, home: q.args.home, noServer: q.args.noServer} && !slices.Contains(ids, to) && a.begins(q)
}

// begins reports whether q has only just begun, and shows nothing yet of where it is.
func (a *Adapter) begins(q *agy) bool {
	return q.failed == 0 && q.held.log.name == "" && len(q.on()) == 0 && a.cfg.Now().Sub(q.proc.Start).Abs() < opensWithin
}

// asBefore is p as a run by got while nothing keeps attn from telling but unknownLast, and
// whether all of it is as at the last look, down to the step: an agy that has touched the
// conversation since would have marked what p waits at. What this takes in isn't kept.
func (a *Adapter) asBefore(p *agy, got told) (run node.Run, same bool) {
	if p.run == nil || a.blind(p) != unknownLast {
		return run, false
	}
	q, was := *p, *p.run
	q.other, q.run, q.past.signs = "", nil, maps.Clone(p.past.signs)
	run = a.runOf(&q, got)
	run.Unsure, was.Unsure = true, true
	return run, !run.ChangedAt.IsZero() && reflect.DeepEqual(run, was)
}

// hides reports whether q can come to a conversation that an earlier agy began, and its
// log not say so. One that has only just begun has no log yet, and nobody has told it to.
func (a *Adapter) hides(q *agy) bool {
	told := q.args.conversation != "" || q.args.goesOn
	switch {
	case q.away, q.args.use == useServer, q.args.use == useOther, !told && !q.session():
		return false
	case !told && a.cfg.Now().Sub(q.proc.Start) < opensWithin:
		return false
	}
	// In any words, one that said it shows none is on none, unless it was told to open
	// one, has held one since that its log didn't name, or can't be looked at now.
	log := q.held.log
	return a.mute(log) && (log.lost || log.streams || !log.none || told || q.unnamed || q.failed > 0)
}

// wasHidden reports whether q, which a look at its files found, can have been anywhere
// before this attn began.
func (a *Adapter) wasHidden(q *agy) bool { return !q.heldAt.IsZero() && q.proc.Start.Before(a.began) }

// accompanied reports whether there was an agy but p at the last look that can have been
// on its conversation without a word of it in a log.
func (a *Adapter) accompanied(p *agy) bool {
	if a.company {
		return true
	}
	for _, q := range a.agys {
		if q != p && !q.gone && a.hides(q) {
			return true
		}
	}
	return false
}

func latest(times ...time.Time) time.Time { return slices.MaxFunc(times, time.Time.Compare) }

func common(a, b []string) bool {
	return slices.ContainsFunc(a, func(id string) bool { return slices.Contains(b, id) })
}

// takeIn takes in what was read of p's conversation id and its subagents'.
func (a *Adapter) takeIn(p *agy, id string, got told) {
	h, came := &p.past, p.stay(id)
	s, under := got.steps[id].steps, got.family.under(id)
	now := latest(a.cfg.Now(), h.spoke, s.spoke) // as in meets
	// What a subagent left unfinished from before can be either's, and wait still.
	left := func(child summary) bool {
		return slices.ContainsFunc(got.steps[child.id].steps.unfinished(), func(o step) bool { return !came.before(o.at) && !o.at.After(h.until) })
	}
	// By a reply since the logs were read one can have been there that they don't show.
	if h.unsettled() && s.spoke.After(h.until) && !s.spoke.After(a.searched) &&
		got.err == nil && !got.family.more && got.failed(id) == nil && !slices.ContainsFunc(under, left) {
		h.over = h.until
		for _, o := range s.open {
			// One dated ahead of now is from before the clock was set back.
			if !o.at.IsZero() && (!o.at.After(h.over) || o.at.After(now) && s.reply != nil && o.idx < s.reply.idx) {
				h.passes(signOf(id, o))
			}
		}
	}
	a.shown(p, got.steps[id], came, now)
	for _, child := range under {
		a.shown(p, got.steps[child.id], came, now)
	}
	if got.steps[id].err == nil {
		if h.asks != nil && s.lost && h.company {
			h.learns(now, unknownMaybe, "the step it waited at is gone", 0)
		}
		h.read, h.company, h.asks = now, a.accompanied(p), nil
		h.spoke = latest(h.spoke, s.spoke)
		for _, o := range s.open {
			if o.waits() && !came.maybeBefore(o.at) && !h.unsettled() {
				h.asks = &o
			}
		}
	}
	h.settles(a.cfg.Log, p.proc.PID)
}

// shown takes in what the unfinished steps of c show of another agy there: one is
// marked canceled, as an agy marks them when it opens a conversation; or one that
// waits has a reply after it, as no agy replies while a step of its own waits. Each
// counts once, and not where another is known to have been there since.
func (a *Adapter) shown(p *agy, c conversation, came stay, now time.Time) {
	h := &p.past
	for _, o := range c.steps.unfinished() {
		it := signOf(c.id, o)
		if h.signs[it] || !it.marked && !c.steps.spokeAfter(o) {
			continue
		}
		h.passes(it)
		since, words := o.at, unknownLeft
		if h.read.After(since) {
			since = h.read
		}
		if came.maybeBefore(o.at) {
			words = unknownWhose
		}
		switch {
		case came.before(o.at), !h.until.Before(since):
		case it.marked && o.said == statusRunning && a.mute(p.held.log) && !h.company:
			// It left the conversation, and came back to its own command.
		case it.marked:
			h.learns(now, words, "a step of its is marked canceled", 0)
		case o.waits() && o.at.After(h.over):
			h.learns(now, words, "there is a reply after a step that waits", 0)
		}
	}
}
