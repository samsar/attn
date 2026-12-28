package local

import (
	"cmp"
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// exitGrace is how long the node holds a run the poll stopped showing,
	// waiting for its SessionEnd. Claude drops a session from its list as
	// shutdown begins, but runs SessionEnd only after cleanup (up to 2 s)
	// and after the commands it kills exit (up to 1.5 s more).
	exitGrace = 5 * time.Second
	// claimWithin is how long an unclaimed hook event waits for its run: a
	// new session's first events arrive before the poll shows it.
	claimWithin  = 2 * idleInterval
	maxUnclaimed = maxSeenEvents
)

// ending is a run the poll stopped showing, held as it last was until its
// SessionEnd says how it ended.
type ending struct {
	run node.Run
	// alive is when the last poll that showed it began, and since when the
	// first that didn't.
	alive, since time.Time
}

// ended is a run that ended, by process key: an event for it now comes too
// late. A pane (a session parked on a job) spoke only for its own process,
// never for the job it showed.
type ended struct {
	run, session string
	// at is when a poll noticed it had ended, and alive the last it is known
	// to have run: by its own word, or by the last poll that showed it.
	at, alive time.Time
	pane      bool
}

// unclaimed is a hook event that no known run claimed when it arrived.
type unclaimed struct {
	event  model.HookEvent
	signal harness.Signal
	at     time.Time
	// heard: a run that has ended took it for its own (heard.next), so it is
	// no loss if no other claims it.
	heard bool
}

// settles reports whether u ends the request that v raised.
func (u unclaimed) settles(v unclaimed) bool {
	return v.signal.Held && settles(u.event, u.signal, requestOf(v.event, v.signal))
}

// claim is who a hook event is for.
type claim int

const (
	claimNone  claim = iota // no run the node knows, or knew
	claimRun                // a run the node knows: one the poll shows, or one it holds
	claimEnded              // a run that has ended
	claimPane               // a session parked on a job, showing it: its own word, not the job's
)

// claimOf is who e is for, and the process key of the run when it is a
// known run. The nearest ancestor of the hook that is a run (matched by
// knownAs) wins, since a session can live in two processes at once and only
// the process says which one ran the hook. If the hook's walk stopped short
// of maxAncestry (its Claude had exited, or the walk failed), e goes by its
// session. A full walk that names no run belongs to a Claude the poll
// hasn't shown yet, so its events wait. A pane's events are its own, never
// the job's. When hooks don't run in the runs' processes (OpenCode's run in
// its server), events go by session alone; under Rules.NeverBySession, by the
// walk alone. Callers hold mu.
func (w *watch) claimOf(e model.HookEvent, s harness.Signal) (string, claim) {
	if !w.rules.ByProcess {
		return w.claimOfSession(e, s)
	}
	for _, key := range e.Ancestry[:min(len(e.Ancestry), maxAncestry)] {
		key = w.knownAs(key)
		if _, ok := w.byProcess[key]; ok {
			return key, claimRun
		}
		if _, ok := w.panes[key]; ok {
			return "", claimPane
		}
		if g, ok := w.ended[key]; ok {
			return "", endedClaim(g)
		}
	}
	if len(e.Ancestry) >= maxAncestry || w.rules.NeverBySession {
		return "", claimNone
	}
	return w.claimOfSession(e, s)
}

// claimOfSession is who e, saying s, is for, by its session alone. A session
// that ended can have been resumed since, in a run no poll has shown yet, so
// an event from after its run was last known alive waits. The end of a run is
// always the ended one's own. Callers hold mu.
func (w *watch) claimOfSession(e model.HookEvent, s harness.Signal) (string, claim) {
	session := e.SessionID
	if session == "" {
		return "", claimNone
	}
	if key := w.bySession[session]; key != "" {
		return key, claimRun
	}
	for _, job := range w.panes {
		if job.Pane.SessionID == session {
			return "", claimPane
		}
	}
	for _, g := range w.ended {
		if g.session == session && (g.pane || s.Exit != "" || !e.At.After(g.alive)) {
			return "", endedClaim(g)
		}
	}
	return "", claimNone
}

// knownAs maps key, a process a hook's walk named, to the key the node
// knows for the same pid with a start within platform.StartSlack. The hook
// reads the start time itself, so it can differ slightly from the daemon's
// (on Linux the boot time rounds, and the wall clock can be stepped).
// Callers hold mu.
func (w *watch) knownAs(key string) string {
	_, run := w.byProcess[key]
	_, pane := w.panes[key]
	_, gone := w.ended[key]
	pid, start, ok := node.ParseProcessKey(key)
	if run || pane || gone || !ok {
		return key
	}
	same := func(k string) bool {
		p, s, ok := node.ParseProcessKey(k)
		return ok && p == pid && s.Sub(start).Abs() <= platform.StartSlack
	}
	for k := range w.byProcess {
		if same(k) {
			return k
		}
	}
	for k := range w.panes {
		if same(k) {
			return k
		}
	}
	for k := range w.ended {
		if same(k) {
			return k
		}
	}
	return key
}

func endedClaim(g ended) claim {
	if g.pane {
		return claimPane
	}
	return claimEnded
}

// hear records e for the run with process key key, and has the next poll
// look at that run afresh. Callers hold mu.
func (w *watch) hear(key string, e model.HookEvent, s harness.Signal) {
	g := w.heard[key]
	if g == nil {
		g = &heard{}
		w.heard[key] = g
	}
	g.take(e, s)
	if !w.rules.ByProcess {
		g.takeForNext(e, s)
	}
	w.recheck(w.byProcess[key])
}

// await keeps an unclaimed e until a poll shows its run. An event naming
// nothing it could be claimed by, neither a process nor a session that counts
// (Rules.NeverBySession), is lost, as is the oldest waiting one when the queue
// is full. Callers hold mu.
func (w *watch) await(e model.HookEvent, s harness.Signal, now time.Time) {
	switch {
	case len(e.Ancestry) > 0:
	case e.SessionID == "":
		w.lose(e, lostNoSession, now)
		return
	case w.rules.NeverBySession:
		w.lose(e, lostNoProcess, now)
		return
	}
	w.queue(unclaimed{event: e, signal: s, at: now}, now)
}

// queue adds u to the waiting events, giving up on the oldest of a full
// queue. A request that another of them settles waits no longer, whichever came
// first: what settled it can be given up on before it. Callers hold mu.
func (w *watch) queue(u unclaimed, now time.Time) {
	if u.signal.Held && slices.ContainsFunc(w.unclaimed, func(v unclaimed) bool { return v.settles(u) }) {
		return
	}
	w.unclaimed = slices.DeleteFunc(w.unclaimed, u.settles)
	if len(w.unclaimed) >= maxUnclaimed {
		w.expire(w.unclaimed[0], now)
		w.unclaimed = w.unclaimed[1:]
	}
	w.unclaimed = append(w.unclaimed, u)
}

// settle hands waiting events to the runs now known, oldest first. Events
// for a run that has since ended, or unclaimed for claimWithin, are lost, but
// for a request that stays open until it is settled, which waits for as long as
// the harness can't see all of its runs. Callers hold mu.
func (w *watch) settle(now time.Time) {
	kept := w.unclaimed[:0]
	for _, u := range w.unclaimed {
		switch key, c := w.claimOf(u.event, u.signal); {
		case c == claimRun:
			w.hear(key, u.event, u.signal)
		case c == claimPane:
			w.dropPane(u.event)
		case c == claimEnded:
			if !u.heard {
				w.lose(u.event, lostAfterEnd, now)
			}
		case now.Sub(u.at) < claimWithin, u.signal.Held && w.health.Unseen:
			kept = append(kept, u)
		default:
			w.expire(u, now)
		}
	}
	clear(w.unclaimed[len(kept):])
	w.unclaimed = kept
}

// expire gives up on u. It counts as lost unless a run heard it, or the
// harness says no process shows its session, which is by design (OpenCode's
// `opencode run`). One that its session alone can't link (Rules.NeverBySession)
// is lost for the process it came from: its session can be on the board.
// Callers hold mu.
func (w *watch) expire(u unclaimed, now time.Time) {
	e := u.event
	switch {
	case u.heard:
	case w.hasEnded(e):
		w.lose(e, lostAfterEnd, now)
	case w.reported != nil && !w.reported.Shows(e.SessionID):
		w.log.Debug("hook event of a session no process shows passed over", "harness", w.h.ID(), "event", e.Event)
	case w.rules.NeverBySession:
		w.lose(e, lostNoProcess, now)
	default:
		w.lose(e, lostUnknownSession, now)
	}
}

// hasEnded reports whether e, which only its session can link to a run, is of
// one that ended, and that no run has shown again. Callers hold mu.
func (w *watch) hasEnded(e model.HookEvent) bool {
	if w.rules.ByProcess && len(e.Ancestry) >= maxAncestry {
		return false
	}
	for _, g := range w.ended {
		if g.session == e.SessionID && !g.pane {
			return true
		}
	}
	return false
}

// lostWhy is why a hook event was lost: the causes model.UnmatchedHooks
// counts.
type lostWhy string

const (
	lostAfterEnd       lostWhy = "after its session ended"
	lostUnknownSession lostWhy = "from a session attn doesn't show"
	lostNoSession      lostWhy = "naming no session"
	lostNoProcess      lostWhy = "not from a session's own process"
)

// lose counts e as lost and logs its harness, its kind, the cause, its delay
// and the process keys its hook named. It never logs the session id or
// anything else the event says. Callers hold mu.
func (w *watch) lose(e model.HookEvent, why lostWhy, now time.Time) {
	u := &w.hooks.Unmatched
	switch why {
	case lostAfterEnd:
		u.AfterEnd++
	case lostUnknownSession:
		u.UnknownSession++
	case lostNoSession:
		u.NoSession++
	case lostNoProcess:
		u.NoProcess++
	}
	w.log.Info("hook event lost", "harness", w.h.ID(), "event", textutil.LogValue(e.Event), "why", string(why), "after", now.Sub(e.At).Round(time.Millisecond).String(), "ancestry", textutil.LogSlice(e.Ancestry))
}

// follow takes in the runs a successful poll begun at polled shows. A run
// no longer shown ends, except that for a harness with Rules.ExitsAfter and
// hooks installed, it is held up to exitGrace for its SessionEnd. A held run
// shown again never ended; one whose session another run now carries was
// resumed there and ends at once; one a shown job names as its pane was
// parked, not ended. Callers hold mu.
func (w *watch) follow(runs []node.Run, polled time.Time) {
	shown := make(map[string]bool, len(runs))
	carried := make(map[string]bool, len(runs))
	parked := map[string]bool{}
	for _, r := range runs {
		shown[r.Key] = true
		if s := r.Conversation.SessionID; s != "" {
			carried[s] = true
		}
		if r.Parked() {
			parked[r.Pane.Key] = true
		}
	}
	for key, e := range w.ending {
		switch {
		case shown[key], parked[key]:
			delete(w.ending, key)
		case w.exited(e.run), carried[e.run.Conversation.SessionID], polled.Sub(e.since) >= exitGrace:
			w.end(e.run, e.alive, polled)
		}
	}
	for _, r := range w.runs {
		_, held := w.ending[r.Key]
		switch {
		case shown[r.Key], held, parked[r.Key]:
		case w.rules.ExitsAfter && w.installed && !w.exited(r) && !carried[r.Conversation.SessionID] && !w.quiet(r, polled):
			w.ending[r.Key] = ending{run: r, alive: w.polledAt, since: polled}
		default:
			w.end(r, w.polledAt, polled)
		}
	}
	for _, r := range runs {
		if g := w.heard[processKey(r)]; g != nil {
			g.shownAt(polled)
		}
	}
	panes := w.panes
	w.runs = runs
	w.index()
	w.closePanes(panes, polled)
	w.settle(polled)
}

// closePanes marks as ended each pane in before that is now neither a pane
// nor a run; one listed again as its own session was unparked. Callers
// hold mu.
func (w *watch) closePanes(before map[string]node.Run, at time.Time) {
	for key, job := range before {
		_, pane := w.panes[key]
		_, run := w.byProcess[key]
		if !pane && !run {
			w.ended[key] = ended{run: job.Key, session: job.Pane.SessionID, at: at, pane: true}
		}
	}
}

// end notes that r, last shown by the poll begun at alive, ended at at. A run
// keyed by session rather than process (OpenCode's) can come back under the
// same key, so what its hooks said is dropped, but for what may be its
// session's next run's. Callers hold mu.
func (w *watch) end(r node.Run, alive, at time.Time) {
	delete(w.ending, r.Key)
	key := processKey(r)
	g := w.heard[key]
	if g != nil && g.exitAt.After(alive) {
		alive = g.exitAt
	}
	w.ended[key] = ended{run: r.Key, session: r.Conversation.SessionID, at: at, alive: alive}
	if w.rules.ByProcess || g == nil {
		return
	}
	delete(w.heard, key)
	for _, u := range g.next {
		u.at, u.heard = at, true
		w.queue(u, at)
	}
}

// quiet reports whether r's hooks are known not to report as of at: the
// poll saw a turn begin and no hook spoke in time (hooks turned off, or
// attn not on that session's PATH). Its SessionEnd won't come, so its end
// isn't held. Callers hold mu.
func (w *watch) quiet(r node.Run, at time.Time) bool {
	g := w.heard[processKey(r)]
	return g != nil && !g.expect.IsZero() && at.After(g.expect)
}

// exited reports whether r's hooks said how its process ended. Callers
// hold mu.
func (w *watch) exited(r node.Run) bool {
	g := w.heard[processKey(r)]
	return g != nil && g.exit != ""
}

// index rebuilds the lookups of known runs (shown and held) by process
// key and session, and their panes. A session two runs carry maps to
// neither. Callers hold mu.
func (w *watch) index() {
	w.byProcess = make(map[string]string, len(w.runs)+len(w.ending))
	w.bySession = make(map[string]string, len(w.runs)+len(w.ending))
	w.panes = map[string]node.Run{}
	add := func(r node.Run) {
		key := processKey(r)
		w.byProcess[key] = r.Key
		if r.Parked() {
			w.panes[r.Pane.Key] = r
		}
		s := r.Conversation.SessionID
		if s == "" {
			return
		}
		if _, carried := w.bySession[s]; carried {
			key = ""
		}
		w.bySession[s] = key
	}
	for _, r := range w.runs {
		add(r)
	}
	for _, e := range w.ending {
		add(e.run)
	}
}

// held is the held runs whose exit no hook has reported yet, in key order.
// Callers hold mu.
func (w *watch) held() []node.Run {
	out := make([]node.Run, 0, len(w.ending))
	for _, e := range w.ending {
		if !w.exited(e.run) {
			out = append(out, e.run)
		}
	}
	slices.SortFunc(out, func(a, b node.Run) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// forgetEnded drops runs that ended over forgetHeardAfter ago, and what
// the harness said of them; a late event for one is no likelier than one
// from an unknown session. Callers hold mu.
func (w *watch) forgetEnded(now time.Time) {
	for key, g := range w.ended {
		if now.Sub(g.at) > forgetHeardAfter {
			delete(w.ended, key)
		}
	}
	for key, said := range w.said {
		if now.Sub(said.at) > forgetHeardAfter {
			delete(w.said, key)
		}
	}
}
