package local

import (
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Hooks and the poll combine into one view of a run. A hook says when
// something happened; the poll reads Claude's session registry, which
// Claude updates only after its hooks have run. So a hook stands until the
// poll shows something newer: a record written after the hook, or, for an
// undated poll, one begun at least the hook's lead later. Past its lead, an
// approval or question stands only while the poll shows the run waiting,
// since Claude opens no dialog for a request settled without you.
const (
	hookLead = 3 * time.Second
	// subagentLead is the lead of a subagent's permission request: a
	// background agent opens its dialog only after every PermissionRequest
	// hook has run.
	subagentLead = 10 * time.Second
	// hookDue is how long after the poll sees an unreported turn begin the
	// node waits for a hook before calling the run's hooks quiet.
	hookDue = 30 * time.Second
	// forgetHeardAfter is how long hook state of an ended run is kept.
	forgetHeardAfter = 10 * time.Minute
	// maxSeenEvents bounds the event ids remembered to dedupe a delivery
	// that also landed in the spool.
	maxSeenEvents = 1024
	// maxAncestry is how far up a hook's ancestry its Claude may be:
	// Claude runs a hook directly or through a shell. A Claude further up
	// ran something that runs Claude (e.g. a print session in a hook), whose
	// events aren't its own.
	maxAncestry = 2
	// maxPrompts is how many recent prompts are kept per session; a reply
	// is confirmed within seconds of being typed.
	maxPrompts = 8
)

// detailBackground is the detail of a session whose turn is over while
// background agents or workflows it started still run.
const detailBackground = "working in the background"

// detailTurnDone matches Claude's own wording.
const detailTurnDone = "turn done"

// heard is the state built from one process's hooks.
type heard struct {
	last time.Time
	// at is when activity began, by the hooks; lead is how long after that
	// a poll may not show it yet.
	at       time.Time
	lead     time.Duration
	activity model.Activity
	because  model.Because
	detail   string
	pending  model.Pending
	// followUp: activity came from a notification about an unnamed
	// dialog, so a poll that shows the dialog knows better.
	followUp bool
	// compacting: activity came from a PreCompact begun while no turn ran.
	// A compaction is not a turn: no Stop or idle prompt follows, and
	// Claude's record, rewritten as it ends, says what comes next. Any
	// later turn event overrides it.
	compacting bool
	// over is when a turn ended that didn't say what it left, zero once one was
	// heard to begin since: activity then stands only until that is recorded.
	over time.Time
	// backgroundSince is when the session's own turn ended leaving
	// background work, per its Stop; zero if none was left or a new turn
	// began. backgroundAt is the latest hook bearing on it: that Stop, a
	// later background agent's end, or a new turn or conversation.
	backgroundSince time.Time
	backgroundAt    time.Time
	// session is the conversation the newest SessionStart named.
	session   string
	sessionAt time.Time
	// exit is how its process is ending, as it said at exitAt.
	exit   model.Exit
	exitAt time.Time
	// next is what may be another run's, for a harness whose events name none:
	// its session's, resumed before a poll showed that this one had ended.
	next []unclaimed
	// expect is when a hook is due after the poll saw an unreported turn
	// begin.
	expect time.Time
	// prompts are the newest maxPrompts from the main thread's
	// UserPromptSubmit hooks, or its harness's record (guarded.go), oldest first.
	prompts []node.Prompt
	// terminalID is the terminal's tab id (iTerm2's session, Rex's pane)
	// from the newest hook that carried one.
	terminalID   string
	terminalIDAt time.Time
	// held are the open requests that only an event of their own thread ends
	// (harness.Signal, Held), oldest first, kept apart from what the run itself
	// does; settled is up to when each thread's have ended.
	held    []request
	settled map[thread]time.Time
}

// take folds e, interpreted as s, into g.
func (g *heard) take(e model.HookEvent, s harness.Signal) {
	if e.At.After(g.last) {
		g.last = e.At
	}
	g.expect = time.Time{}
	g.settle(e, s)
	switch {
	case s.Held:
		g.hold(e, s)
	case g.movedBy(e, s):
		g.at, g.lead, g.activity, g.because, g.detail, g.pending = e.At, leadOf(e), s.Activity, s.Because, s.Detail, s.Pending
		g.followUp, g.compacting = s.FollowUp, s.Event == harness.EventCompact
		if s.Event == harness.EventPrompt && e.At.After(g.over) || e.At.Sub(g.over) >= askedLead {
			g.over = time.Time{} // else it can be one of the turn's own, told late
		}
	case s.Event == harness.EventTurnEnd && s.Activity == "" && e.Background == nil:
		// It doesn't say what it left, so what g heard stands until the record
		// should: one from before that may show a wait you have ended since.
		if !e.Subagent && !e.At.Before(g.at) && e.At.After(g.over) {
			g.over = e.At
		}
	case s.Event == harness.EventTurnEnd && !e.Subagent && !e.At.Before(g.at) && !g.waitsOnYou():
		// The turn is over but its background work runs on: clear the
		// turn's state, or the record that follows would be dated from the
		// turn's start. A background agent's pending request is kept, since
		// it outlasts the turn; the poll ends that wait once you answer.
		g.at, g.lead, g.activity, g.because, g.detail, g.pending, g.followUp, g.compacting = e.At, leadOf(e), "", "", "", model.Pending{}, false, false
	}
	g.followBackground(e, s)
	if s.Conversation && !e.At.Before(g.sessionAt) {
		g.session, g.sessionAt = e.SessionID, e.At
	}
	if s.Exit != "" {
		g.exit = s.Exit
		if e.At.After(g.exitAt) {
			g.exitAt = e.At
		}
	}
	// Anyone can POST /v1/hooks, so an invalid terminal id is ignored.
	if model.ValidTerminalID(e.TerminalID) && !e.At.Before(g.terminalIDAt) {
		g.terminalID, g.terminalIDAt = e.TerminalID, e.At
	}
	if s.Event == harness.EventPrompt && !e.Subagent {
		g.addPrompt(node.Prompt{Hash: e.PromptHash, At: e.At})
	}
}

// addPrompt adds p, the newest, to the prompts kept.
func (g *heard) addPrompt(p node.Prompt) {
	g.prompts = append(g.prompts, p)
	if len(g.prompts) > maxPrompts {
		g.prompts = slices.Delete(g.prompts, 0, len(g.prompts)-maxPrompts)
	}
}

// takeForNext keeps e, heard for g's run, where it may be of the run its
// session goes on in: what comes from a beginning of the session on, or after
// the run said it ended.
func (g *heard) takeForNext(e model.HookEvent, s harness.Signal) {
	switch {
	case s.Exit != "":
		g.next = nil
	case s.Event == harness.EventBegin, len(g.next) > 0, !g.exitAt.IsZero() && e.At.After(g.exitAt):
		if len(g.next) >= maxHeld {
			g.next = slices.Delete(g.next, 0, 1)
		}
		g.next = append(g.next, unclaimed{event: e, signal: s})
	}
}

// shownAt notes that a poll begun at polled shows g's run: a session that began
// before then began in that run.
func (g *heard) shownAt(polled time.Time) {
	if len(g.next) > 0 && !g.next[0].event.At.After(polled) {
		g.next = nil
	}
}

// followBackground tracks the background work the last turn left. Only the
// session's own Stop ends a turn and lists what it left. A later background
// agent's end only says the work ran until then, whatever its list holds:
// the last one lists none while Claude's record still says busy. A new
// turn or conversation resets the tracking.
func (g *heard) followBackground(e model.HookEvent, s harness.Signal) {
	switch {
	case e.At.Before(g.backgroundAt):
		// Stale: says nothing of what runs now.
	case s.Event == harness.EventTurnEnd && !e.Subagent:
		g.backgroundSince, g.backgroundAt = time.Time{}, e.At
		if e.Background != nil && *e.Background > 0 {
			g.backgroundSince = e.At
		}
	case s.Event == harness.EventAgentEnd:
		if !g.backgroundSince.IsZero() {
			g.backgroundAt = e.At
		}
	case s.Event == harness.EventBegin, !e.Subagent && s.Activity == model.ActivityRunning:
		g.backgroundSince, g.backgroundAt = time.Time{}, e.At
	}
}

// leadOf is how long after e a poll may not yet show it. The only
// subagent events that carry activity are permission requests.
func leadOf(e model.HookEvent) time.Duration {
	if e.Subagent {
		return subagentLead
	}
	return hookLead
}

// movedBy reports whether e changes the run's activity: it carries one, is
// not older than g, and adds to it. A tool's end or a dialog follow-up
// doesn't end a wait for your approval or answer, since the tool may have
// run alongside the one the request is for; the poll ends that wait. After an
// end that said nothing, the same activity is another turn's.
func (g *heard) movedBy(e model.HookEvent, s harness.Signal) bool {
	another := !g.over.IsZero() && e.At.After(g.over)
	return s.Activity != "" && !e.At.Before(g.at) && (another || !g.sameAs(s)) &&
		(!s.AfterTool || !g.waitsOnYou()) && (!s.FollowUp || !g.waitsOnYou())
}

// sameAs reports whether s adds nothing to g (a permission prompt after
// its request, an idle prompt after the Stop, another tool in a running
// turn), so g keeps its time and detail. An idle-time compaction is always
// superseded: a later prompt or tool means a turn runs from then.
func (g *heard) sameAs(s harness.Signal) bool {
	return s.Activity == g.activity && s.Because == g.because && s.Pending == (model.Pending{}) && !g.compacting
}

func (g *heard) waitsOnYou() bool {
	return g.activity == model.ActivityNeedsYou && (g.because == model.BecauseApproval || g.because == model.BecauseQuestion)
}

// heardSince reports whether g heard any event the poll begun at prev may
// not have shown, i.e. from hookLead before it on. Any event counts: a
// prompt may be followed at once by a request that leaves the run needing
// you rather than running by the next poll.
func (g *heard) heardSince(prev time.Time) bool {
	return !g.last.Before(prev.Add(-hookLead))
}

// stands reports whether g's activity beats the poll begun at polled. A
// newer record wins, as does a poll showing the dialog a follow-up only
// hinted at. Within g's lead the hook wins. Past it, an undated poll wins
// and an older record loses, unless g waits on you and the poll shows no
// dialog: Claude's record always shows an open dialog, so the request was
// settled without you (a PermissionRequest hook, or a denied agent that
// can't ask).
//
// A record that shows both every wait and every turn (RecordsWaits and
// RecordsTurns) is believed on a wait whatever a hook says, however old the wait:
// a hook hides one only from a poll begun before it.
//
// For a harness whose record never shows waits (recordsWaits false, e.g.
// OpenCode), the hook stands until a newer record, since only a hook
// reports a request's reply. A record that says when a turn ended (RecordsTurns)
// also beats a hook heard just after, which can be one of that turn's told
// late, with none to follow it, or say less of how it ended. And once the end of
// a turn that didn't say what it left should be recorded, any poll wins, however
// old what it shows: no other hook would end what the hook said.
func (g *heard) stands(r node.Run, polled time.Time, rules harness.Rules) bool {
	dated := !r.ChangedAt.IsZero()
	switch {
	case !g.over.IsZero() && !polled.Before(g.over.Add(recordLag)):
		return false
	case dated && r.ChangedAt.After(g.at), g.followUp && showsWaiting(r):
		return false
	case rules.RecordsTurns && rules.RecordsWaits && showsWaiting(r):
		return polled.Before(g.at)
	case dated && rules.RecordsTurns && r.Activity == model.ActivityNeedsYou && g.at.Sub(r.ChangedAt) < askedLead:
		return false
	case polled.Before(g.at.Add(g.lead)), !rules.RecordsWaits:
		return true
	}
	return dated && (!g.waitsOnYou() || showsWaiting(r))
}

// showsWaiting reports whether the poll shows r waiting on you for an
// approval, an answer or another dialog (which may cover a permission
// prompt).
func showsWaiting(r node.Run) bool {
	return r.Activity == model.ActivityNeedsYou &&
		(r.Because == model.BecauseApproval || r.Because == model.BecauseQuestion || r.Because == model.BecauseDialog)
}

// Ingest applies one hook event to its run's view at once. An event for a
// session not yet polled waits for the poll that shows it; a new session's
// start triggers a poll soon.
func (n *Node) Ingest(e model.HookEvent) {
	if n.ingest(e, false) {
		signal(n.changed)
	}
}

// ingest applies e and reports whether it was news. Events of a harness
// the node doesn't run, or that is off, are dropped (e.g. attn's plugin left in a
// harness config.yaml no longer enables). A new session, a Stop leaving
// background work, or a background agent's end triggers a poll soon; a
// turn's end that doesn't say what it left, or whose record may say more
// (RecordsTurns), one once that is recorded; a session's exit, one at once,
// so its agent leaves the board with it. A harness's own reports (a TUI's
// tabs) are never news or counted: its plugins report on every beat, which
// would poll constantly with no board open and swamp the event count.
func (n *Node) ingest(e model.HookEvent, fromSpool bool) bool {
	w := n.watchOf(e.HarnessOf())
	if w == nil || n.off(w) {
		n.log.Debug("hook event of a harness the node doesn't run passed over", "harness", textutil.LogValue(e.HarnessOf()), "event", textutil.LogValue(e.Event))
		return false
	}
	if !w.rules.ByProcess {
		n.log.Debug("hook event", "harness", w.h.ID(), "event", textutil.LogValue(e.Event), "carries", carried(e))
	}
	e, forRun := w.takeIn(e)
	if !forRun {
		return false
	}
	s := w.interpret(e)
	n.mu.Lock()
	news := n.firstSeen(e.ID)
	var unknown bool
	if news {
		unknown = w.ingestLocked(e, s, fromSpool, time.Now())
	}
	n.mu.Unlock()
	switch {
	case !news || e.Subagent:
	case e.Queued != "":
		n.replies.hear(e, func(r *queuedReply) bool { return r.ID == e.Queued })
	case s.Event == harness.EventPrompt && !w.rules.NamesQueued:
		n.replies.hear(e, func(r *queuedReply) bool { return r.Hash == e.PromptHash })
	}
	switch {
	case unknown && s.Event == harness.EventBegin,
		news && s.Event == harness.EventAgentEnd,
		news && s.Event == harness.EventTurnEnd && e.Background != nil && *e.Background > 0:
		n.kickSoon()
	case news && !unknown && s.Event == harness.EventTurnEnd && !e.Subagent && (s.Activity == "" || w.rules.RecordsTurns):
		n.lookIn(recordLag)
	case news && !unknown && !fromSpool && s.Exit != "":
		// Only a poll ends a run, and the last one, however fresh, saw this
		// one alive: so the poll comes at once, after any in flight. Drained
		// from the spool, the exit is already followed by one.
		signal(n.kick)
	}
	return news
}

// carried lists the names of the fields e carries, never their values, so
// the debug log shows an event's shape without leaking titles, questions,
// folders or session ids.
func carried(e model.HookEvent) []string {
	var names []string
	for _, f := range []struct {
		name string
		has  bool
	}{
		{"session", e.SessionID != ""}, {"parent", e.Parent != ""}, {"kind", e.Kind != ""}, {"tool", e.Tool != ""},
		{"wants", e.Wants != ""}, {"tabs", len(e.Tabs) > 0}, {"screen", e.Screen != ""}, {"version", e.Version != ""},
		{"agent", e.Agent != ""}, {"terminal_id", e.TerminalID != ""}, {"ancestry", len(e.Ancestry) > 0}, {"pid", e.PID != 0},
		{"queued", e.Queued != ""}, {"replies", e.Replies},
	} {
		if f.has {
			names = append(names, f.name)
		}
	}
	return names
}

// takeIn passes e through the harness's Listens, if any, and reports
// whether it is a run's event. A harness's own report stays with the
// harness and is never deduped by id, since replaying it changes nothing.
func (w *watch) takeIn(e model.HookEvent) (model.HookEvent, bool) {
	if w.reported == nil {
		return e, true
	}
	return w.reported.Take(e)
}

// interpret reads e through the harness; a harness without hooks yields
// an empty Signal.
func (w *watch) interpret(e model.HookEvent) harness.Signal {
	if w.hooked == nil {
		return harness.Signal{}
	}
	return w.hooked.Interpret(e)
}

// ingestLocked counts e and routes it to its run (claimOf), or holds it for
// the poll, in which case unknown is true. An event for an ended run is
// counted as lost. Callers hold mu.
func (w *watch) ingestLocked(e model.HookEvent, s harness.Signal, fromSpool bool, now time.Time) (unknown bool) {
	h := &w.hooks
	h.Events++
	if fromSpool {
		h.FromSpool++
	}
	if e.At.After(h.LastEventAt) {
		h.LastEventAt = e.At
	}
	switch key, c := w.claimOf(e, s); c {
	case claimRun:
		w.hear(key, e, s)
	case claimPane:
		w.dropPane(e)
	case claimEnded:
		w.lose(e, lostAfterEnd, now)
	case claimNone:
		w.await(e, s, now)
		return true
	}
	return false
}

// dropPane ignores e from a session parked on a job: it would mislead the
// job's agent (the pane's SessionEnd is not the agent's exit), and isn't
// counted as lost. Callers hold mu.
func (w *watch) dropPane(e model.HookEvent) {
	w.log.Debug("hook event of a parked session passed over", "event", textutil.LogValue(e.Event), "ancestry", textutil.LogSlice(e.Ancestry))
}

// firstSeen reports whether the event id is new and remembers it; an
// empty id is always new. Callers hold mu.
func (n *Node) firstSeen(id string) bool {
	if id == "" {
		return true
	}
	if _, ok := n.seen[id]; ok {
		return false
	}
	if len(n.seenOrder) >= maxSeenEvents {
		delete(n.seen, n.seenOrder[0])
		n.seenOrder = n.seenOrder[1:]
	}
	n.seen[id] = struct{}{}
	n.seenOrder = append(n.seenOrder, id)
	return true
}

// kickSoon asks for an observation, unless one is in flight or has just
// ended.
func (n *Node) kickSoon() {
	n.mu.Lock()
	due := !n.inFlight && time.Since(n.lastEnd) >= freshFor
	n.mu.Unlock()
	if due {
		signal(n.kick)
	}
}

// lookIn has an observation begin once d has passed, however fresh the last.
func (n *Node) lookIn(d time.Duration) {
	n.mu.Lock()
	n.lookAt = time.Now().Add(d)
	n.mu.Unlock()
	signal(n.wake)
}

// drainSpool ingests events hooks spooled while the daemon was down or
// slow. Unreadable lines are counted against the first harness, whose hooks
// write lines that name no harness. Callers must not hold mu.
func (n *Node) drainSpool() {
	if n.spool.Path == "" {
		return
	}
	events, unreadable, err := n.spool.Drain()
	n.mu.Lock()
	n.watches[0].hooks.Unreadable += unreadable
	failing := n.spoolFailing
	n.spoolFailing = err != nil
	n.mu.Unlock()
	switch {
	case err != nil && !failing:
		n.log.Warn("reading the hook spool failed", "err", err)
	case err == nil && failing:
		n.log.Info("reading the hook spool works again")
	}
	for _, e := range events {
		n.ingest(e, true)
	}
}

// watchHooks records whether each harness has attn's hooks installed, or in it
// and waiting for you, or nobody knows what for. Callers must not hold mu.
func (n *Node) watchHooks() {
	installed, waiting, unsure := make([]bool, len(n.watches)), make([]string, len(n.watches)), make([]string, len(n.watches))
	for i, w := range n.watches {
		w.looked = n.looksAt(w)
		installed[i] = w.looked && w.hooked != nil && w.hooked.HooksInstalled()
		if approved, ok := w.h.(harness.Approved); ok && !installed[i] && w.looked {
			waiting[i], unsure[i] = approved.HooksWaiting(), approved.HooksUnsure()
		}
	}
	n.mu.Lock()
	for i, w := range n.watches {
		w.installed, w.waiting, w.unsure = installed[i], waiting[i], unsure[i]
	}
	n.mu.Unlock()
}

// expectHooks marks a hook due within hookDue for each run the poll saw
// begin a turn without any hook heard since, while attn's hooks are
// installed. Callers hold mu.
//
// Only a turn's start is checked: an interrupted turn reports no end, and
// Claude reports nothing between your answer to a prompt and the end of
// the tool it allowed.
func (w *watch) expectHooks(runs []node.Run, start, end time.Time) {
	polled := make(map[string]doing, len(runs))
	for _, r := range runs {
		polled[r.Key] = doing{r.Activity, r.Because}
		prev, ok := w.polled[r.Key]
		if !w.installed || !ok || !turnBegan(prev, r) {
			continue
		}
		key := processKey(r)
		g := w.heard[key]
		if g == nil {
			g = &heard{}
			w.heard[key] = g
		}
		if !g.heardSince(w.polledAt) {
			g.expect = end.Add(hookDue)
		}
	}
	w.polled, w.polledAt = polled, start
}

type doing struct {
	activity model.Activity
	because  model.Because
}

// turnBegan reports whether r went from turn done or error to running.
func turnBegan(prev doing, r node.Run) bool {
	return prev.activity == model.ActivityNeedsYou && (prev.because == model.BecauseTurnDone || prev.because == model.BecauseError) &&
		r.Activity == model.ActivityRunning
}

// forgetHeard drops hook state of ended runs once it is old. Callers hold
// mu.
func (w *watch) forgetHeard(now time.Time) {
	for key, g := range w.heard {
		if _, live := w.byProcess[key]; !live && now.Sub(g.last) > forgetHeardAfter && now.After(g.expect) {
			delete(w.heard, key)
		}
	}
	w.forgetEnded(now)
}

// supersede clears hook activity the poll begun at polled has overridden,
// so its time and detail don't come back if the run later does the same
// thing without a hook. Callers hold mu.
func (w *watch) supersede(runs []node.Run, polled time.Time) {
	for _, r := range runs {
		g := w.heard[processKey(r)]
		if g != nil && g.activity != "" && (r.Activity != g.activity || r.Because != g.because) && !g.stands(r, polled, w.rules) {
			g.activity, g.because, g.detail, g.pending, g.followUp, g.compacting = "", "", "", model.Pending{}, false, false
		}
	}
}

// recheckCompactions makes the next poll reread each run whose last hook
// is an idle-time compaction. Claude writes its record a moment after the
// compaction's SessionStart and shows busy throughout, so without a reread
// a poll between the two would miss the post-compaction record. Callers
// hold mu.
func (w *watch) recheckCompactions(runs []node.Run) {
	for _, r := range runs {
		if g := w.heard[processKey(r)]; g != nil && g.compacting {
			w.recheck(r.Key)
		}
	}
}

// recheck makes the next poll reread run key, for a harness with hooks.
// Callers may hold mu.
func (w *watch) recheck(key string) {
	if w.hooked != nil {
		w.hooked.Recheck(key)
	}
}

// processKey is the key r's hooks are filed under: its process key when
// pid and start time are known (as for a background job), else its run key.
func processKey(r node.Run) string {
	if r.PID > 0 && !r.StartedAt.IsZero() {
		return node.ProcessKey(r.PID, r.StartedAt)
	}
	return r.Key
}

// mergeHooks applies hook state to runs where it stands against the poll,
// and marks unknown the runs whose hooks went quiet, returning how many.
// A run with no hook state relies on Claude's record (shellLeftUnheard);
// a poll-reported ShellLeft holds while the hooks leave the turn done
// (keepWorkLeft). Callers hold mu.
func (w *watch) mergeHooks(runs []node.Run, now time.Time) (quiet int) {
	workLeft := make([]bool, len(runs))
	for i := range runs {
		workLeft[i] = runs[i].ShellLeft
	}
	defer func() {
		for i := range runs {
			if workLeft[i] {
				keepWorkLeft(&runs[i])
			}
		}
	}()
	for i := range runs {
		r := &runs[i]
		g := w.heard[processKey(*r)]
		if g == nil {
			w.shellLeftUnheard(r)
			continue
		}
		r.HeardAt = g.last
		recorded := r.ChangedAt
		if g.session != "" && g.session != r.Conversation.SessionID && w.polledAt.Before(g.sessionAt.Add(hookLead)) {
			r.Conversation = node.Conversation{SessionID: g.session}
		}
		silent := w.installed && !g.expect.IsZero() && now.After(g.expect)
		if silent {
			quiet++
		}
		if silent && !w.rules.RecordsTurns {
			r.Activity, r.Because, r.Pending, r.ChangedAt, r.Background = model.ActivityUnknown, "", model.Pending{}, g.expect, false
			r.Detail = "unknown: no hook events"
			if !g.last.IsZero() {
				r.Detail += " since " + g.last.Local().Format(time.TimeOnly)
			}
			continue
		}
		// The shell record is older than the hooks' activity (a new turn
		// or a need), so the hooks win.
		shellPassed := r.Background && g.activity != "" && g.at.After(recorded)
		// An idle-time compaction ended and the new record says shell: no
		// turn ran, so the run is back to turn done with the shell running,
		// dated by that record (only SessionStart, a moment earlier, marks
		// the compaction's end).
		compacted := r.Background && g.compacting && recorded.After(g.at)
		switch {
		case g.at.IsZero():
			// No activity heard since the daemon started (e.g. only a
			// SessionStart or a background agent's end).
			w.shellLeftUnheard(r)
		case g.activity == "":
		case compacted:
			r.Activity, r.Because, r.Detail, r.Pending, r.By = model.ActivityNeedsYou, model.BecauseTurnDone, detailTurnDone, model.Pending{}, node.ByHook
		case r.Activity == g.activity && r.Because == g.because && !shellPassed:
			r.Detail, r.Pending, r.By = g.detail, g.pending, node.ByHook
			if r.ChangedAt.IsZero() || g.at.Before(r.ChangedAt) {
				r.ChangedAt = g.at
			}
		case g.stands(*r, w.polledAt, w.rules):
			r.Activity, r.Because, r.Detail, r.Pending, r.ChangedAt, r.By = g.activity, g.because, g.detail, g.pending, g.at, node.ByHook
		}
		if shellPassed || r.Activity != model.ActivityRunning {
			r.Background = false
		}
		// A turn done heard after the shell record (usually the idle
		// prompt a minute later), or after a compaction, leaves the shell
		// running: Claude rewrites the record only once it ends.
		if (shellPassed || compacted) && r.Activity == model.ActivityNeedsYou && r.Because == model.BecauseTurnDone {
			wordShellLeft(r)
			r.ShellLeft = true
		}
		labelBackground(r, g, recorded)
		if q, ok := g.asking(*r, recorded); ok {
			r.Activity, r.Because, r.Detail, r.Pending, r.ChangedAt, r.By = q.said.Activity, q.said.Because, q.said.Detail, q.said.Pending, q.at, node.ByHook
			r.Background, r.ShellLeft = false, false
		}
	}
	return quiet
}

// labelBackground labels a running r as working in the background when its
// turn left background work and the hooks said so after Claude's record
// (dated recorded). Claude's record says busy throughout and changes only
// when the work stops, a dialog opens or a new turn starts; after that only
// a newer background agent's end keeps the label. It never changes whether
// r runs.
func labelBackground(r *node.Run, g *heard, recorded time.Time) {
	if r.Activity == model.ActivityRunning && !g.backgroundSince.IsZero() && (recorded.IsZero() || g.backgroundAt.After(recorded)) {
		r.Detail, r.Background, r.By, r.ChangedAt = detailBackground, true, node.ByHook, g.backgroundSince
	}
}

// prompts adds each run's heard prompts to out, by run key. Callers hold
// mu.
func (w *watch) prompts(runs []node.Run, out map[string][]node.Prompt) {
	for _, r := range runs {
		if g := w.heard[processKey(r)]; g != nil && len(g.prompts) > 0 {
			out[r.Key] = slices.Clone(g.prompts)
		}
	}
}

// placeTabs sets TerminalID for runs in iTerm2 or Rex from their hooks,
// only when hooks run in the agent's own process (Rules.ByProcess); a
// harness server's tab belongs to no run. An id naming another app's tab
// is ignored: it was inherited from a shell iTerm2 or Rex started (e.g.
// VS Code or tmux launched from one). Callers hold mu.
func (w *watch) placeTabs(runs []node.Run) {
	if !w.rules.ByProcess {
		return
	}
	for i := range runs {
		if g := w.heard[processKey(runs[i])]; g != nil && runs[i].Terminal.NamesTab(g.terminalID) {
			runs[i].TerminalID = g.terminalID
		}
	}
}

// exits adds to out, by run key, each exit the hooks reported (for a
// polled, held or ended run) and each exit the harness reported for runs
// it stopped showing. Callers hold mu.
func (w *watch) exits(out map[string]model.Exit) {
	for key, g := range w.heard {
		if g.exit == "" {
			continue
		}
		if run, ok := w.byProcess[key]; ok {
			key = run
		} else if gone, ok := w.ended[key]; ok && !gone.pane {
			key = gone.run
		}
		out[key] = g.exit
	}
	for key, said := range w.said {
		out[key] = said.exit
	}
}
