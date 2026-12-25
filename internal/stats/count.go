package stats

import (
	"encoding/json"
	"math"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Count replays each agent's events from the oldest attn keeps, crediting
// each stretch between two events to the status the board showed, split at
// midnight. The roll-up keeps a closed day's numbers before its events are
// pruned; the stats tools count the days not rolled up the same way.

// DayAgent is the key of a day's numbers: a local date, and an agent.
type DayAgent struct {
	Day   string
	Agent string
}

// Span is what Count counts: the local days of [From, Until) in Loc. An
// agent whose earlier events are gone takes its intent from Intents (its
// row's, now) until an event says otherwise.
type Span struct {
	Loc     *time.Location
	From    time.Time
	Until   time.Time
	Intents map[string]model.Intent
}

// Count is each agent's numbers for each local day of span, from events
// (oldest first) and the chief's card errands (counted on the day each
// began). An agent's status before its first kept event is unknown and
// counts nothing. A daemon stop writes no event, so a stretch across one
// counts as the status before it.
func Count(events []store.Event, errands []model.Errand, span Span) map[DayAgent]Numbers {
	c := counter{span: span, out: map[DayAgent]Numbers{}, agents: map[string]*replay{}, before: firstIntents(events)}
	for _, e := range events {
		c.take(e)
	}
	for id, r := range c.agents {
		c.credit(id, r, span.Until)
	}
	for _, e := range errands {
		c.errand(e)
	}
	for k, n := range c.out {
		toSeconds(n)
		if len(n) == 0 {
			delete(c.out, k)
		}
	}
	return c.out
}

// counter is a Count in progress. before is the intent each agent's first
// intent event changed, which an agent whose earlier events were pruned had.
type counter struct {
	span   Span
	out    map[DayAgent]Numbers
	agents map[string]*replay
	before map[string]model.Intent
}

// replay is an agent as its events so far say. exited is true when its
// process ended without you ending it, or attn couldn't resume it; waitFrom
// is the start of the open wait on you, zero for none.
type replay struct {
	intent   model.Intent
	activity model.Activity
	because  model.Because
	exited   bool
	since    time.Time
	waitFrom time.Time
}

// status is the status the board shows for r, and why it needs you.
func (r *replay) status() (model.State, model.Because) {
	if r.intent == model.IntentActive && r.exited {
		return model.StateNeedsYou, model.BecauseExited
	}
	st := model.StateOf(r.intent, r.activity)
	if st != model.StateNeedsYou {
		return st, ""
	}
	return st, r.because
}

// payload is the part of an event's payload Count reads.
type payload struct {
	Activity model.Activity `json:"activity"`
	Because  model.Because  `json:"because"`
	Exit     model.Exit     `json:"exit"`
	Pane     bool           `json:"pane"`
	Restart  bool           `json:"restart"`
	Move     bool           `json:"move"`
	From     struct {
		Intent model.Intent `json:"intent"`
	} `json:"from"`
	To struct {
		Intent model.Intent `json:"intent"`
	} `json:"to"`
}

// firstIntents is, for each agent, the intent its first intent event of
// events changed.
func firstIntents(events []store.Event) map[string]model.Intent {
	out := map[string]model.Intent{}
	for _, e := range events {
		if _, seen := out[e.AgentID]; seen || e.Type != store.EventIntent {
			continue
		}
		var p payload
		if json.Unmarshal(e.Payload, &p) == nil && p.From.Intent != "" {
			out[e.AgentID] = p.From.Intent
		}
	}
	return out
}

// take credits the stretch before e to its agent's status, then applies e.
func (c *counter) take(e store.Event) {
	r := c.agents[e.AgentID]
	if r == nil {
		r = c.begin(e)
		c.agents[e.AgentID] = r
	} else {
		c.credit(e.AgentID, r, e.At)
	}
	was, wasWhy := r.status()
	c.apply(e, r)
	now, why := r.status()
	c.changed(e, r, was, wasWhy, now, why)
	r.since = e.At
}

// begin is an agent's replay as of its first event. Adopted is active; any
// other starts as it was before that event, its intent from its first intent
// event (else its row), its activity unknown until an event says.
func (c *counter) begin(e store.Event) *replay {
	r := &replay{intent: model.IntentActive, activity: model.ActivityUnknown, since: e.At}
	if e.Type == store.EventAdopted {
		return r
	}
	if i, ok := c.before[e.AgentID]; ok {
		r.intent = i
	} else if i, ok := c.span.Intents[e.AgentID]; ok {
		r.intent = i
	}
	return r
}

func (c *counter) apply(e store.Event, r *replay) {
	var p payload
	switch e.Type {
	case store.EventAdopted, store.EventActivity, store.EventRunStarted, store.EventRunEnded, store.EventIntent:
		if json.Unmarshal(e.Payload, &p) != nil {
			return
		}
	}
	switch e.Type {
	case store.EventAdopted:
		r.intent, r.activity, r.because, r.exited = model.IntentActive, p.Activity, p.Because, false
		c.count(e, MetricBegun)
	case store.EventActivity, store.EventRunStarted:
		// A run attn found again says what it is doing in its run_started
		// event; an older event without one leaves the activity unknown.
		r.activity, r.because, r.exited = p.Activity, p.Because, false
		if r.activity == "" {
			r.activity = model.ActivityUnknown
		}
	case store.EventRunEnded:
		c.ended(e, r, p)
	case store.EventIntent:
		c.intent(e, r, p)
	case store.EventResumeFailed:
		r.exited = r.intent == model.IntentActive
		c.count(e, MetricResumeFailed)
	case store.EventSeen:
		if e.Source == store.SourceYou {
			c.count(e, MetricSeen)
			c.endWait(e.AgentID, r, e.At)
		}
	case store.EventCard:
		switch e.Source {
		case store.SourceYou:
			c.count(e, MetricCardWritesYou)
		case store.SourceChief:
			c.count(e, MetricCardWritesChief)
		case store.SourcePoll, store.SourceHook, store.SourceTimer, store.SourceAttn:
		}
	case store.EventReplySent:
		c.count(e, MetricReplies)
	case store.EventResumed:
		c.count(e, MetricResumes)
	case store.EventRestarted:
		c.count(e, MetricRestarts)
	case store.EventMoved:
		c.count(e, MetricMoves)
	}
}

// ended applies the end of r's run. A pane that showed a job ends (the agent
// goes on in the job); a restart's or a move's run is followed by another;
// a process end leaves an active agent needing you if you didn't end it,
// and takes it off the board otherwise.
func (c *counter) ended(e store.Event, r *replay, p payload) {
	switch {
	case p.Pane:
	case p.Restart, p.Move:
		r.activity = model.ActivityUnknown
	default:
		r.activity, r.because = model.ActivityEnded, ""
		if r.intent != model.IntentActive {
			return
		}
		if p.Exit != model.ExitOnPurpose {
			c.count(e, MetricLeftEnded)
		}
		r.exited = p.Exit == model.ExitClosed || p.Exit == model.ExitVanished
	}
}

// intent applies r's intent change. An active agent whose time came while
// its process had ended needs you; any other change clears the process's
// exit.
func (c *counter) intent(e store.Event, r *replay, p payload) {
	from := r.intent
	r.intent, r.exited = p.To.Intent, false
	if e.Source == store.SourceTimer && r.intent == model.IntentActive && r.activity == model.ActivityEnded {
		r.exited = true
	}
	if e.Source == store.SourceYou {
		c.count(e, MetricIntents)
	}
	switch r.intent {
	case from:
	case model.IntentDone:
		c.count(e, MetricLeftDone)
	case model.IntentDropped:
		c.count(e, MetricLeftDropped)
	case model.IntentActive, model.IntentWaiting, model.IntentPaused:
	}
}

// changed counts what began or ended when r's status went from was to now:
// a turn when it started running; a need and a wait when it came to need
// you, or needs you for another reason with no wait open; the open wait's
// end when it no longer needs you.
func (c *counter) changed(e store.Event, r *replay, was model.State, wasWhy model.Because, now model.State, why model.Because) {
	switch {
	case now == model.StateRunning && was != model.StateRunning:
		c.count(e, MetricTurns)
	case now == model.StateNeedsYou && (was != model.StateNeedsYou || r.waitFrom.IsZero() && why != wasWhy):
		r.waitFrom = e.At
		if why != "" {
			c.count(e, needs(why))
		}
	}
	if was == model.StateNeedsYou && now != model.StateNeedsYou {
		c.endWait(e.AgentID, r, e.At)
	}
}

// endWait ends the wait open on r at at, counting it on at's day.
func (c *counter) endWait(id string, r *replay, at time.Time) {
	if r.waitFrom.IsZero() {
		return
	}
	waited := at.Sub(r.waitFrom)
	r.waitFrom = time.Time{}
	n := c.numbers(id, at)
	if n == nil {
		return
	}
	n[MetricWaits]++
	n[MetricWaitS] += waited.Milliseconds()
	if s := waited.Milliseconds(); s > n[MetricWaitLongestS] {
		n[MetricWaitLongestS], n[MetricWaitLongestAt] = s, at.UnixMilli()
	}
	n[band(waited)]++
}

// band is the metric of the band a wait of d falls in.
func band(d time.Duration) string {
	switch {
	case d < time.Minute:
		return MetricWaitsUnder1m
	case d < 5*time.Minute:
		return MetricWaits1To5m
	case d < 15*time.Minute:
		return MetricWaits5To15m
	case d < time.Hour:
		return MetricWaits15To60m
	case d < 4*time.Hour:
		return MetricWaits1To4h
	}
	return MetricWaitsOver4h
}

// credit credits r's stretch from its since to until, clipped to span, to
// its status, a day at a time.
func (c *counter) credit(id string, r *replay, until time.Time) {
	st, why := r.status()
	metric := statusMetric(st)
	if metric == "" {
		return
	}
	from := maxTime(r.since, c.span.From)
	until = minTime(until, c.span.Until)
	for from.Before(until) {
		y, m, d := from.In(c.span.Loc).Date()
		midnight := time.Date(y, m, d+1, 0, 0, 0, 0, c.span.Loc)
		end := minTime(midnight, until)
		n := c.numbers(id, from)
		ms := end.Sub(from).Milliseconds()
		n[metric] += ms
		if st == model.StateNeedsYou && why != "" {
			n[needsS(why)] += ms
		}
		from = end
	}
}

// statusMetric is the metric of the seconds in st; "" for a status off
// the board, which counts none.
func statusMetric(st model.State) string {
	switch st {
	case model.StateRunning:
		return MetricRunningS
	case model.StateNeedsYou:
		return MetricNeedsYouS
	case model.StateWaiting:
		return MetricWaitingS
	case model.StatePaused:
		return MetricPausedS
	case model.StateUnknown:
		return MetricUnknownS
	case model.StateDone, model.StateDropped, model.StateEnded:
	}
	return ""
}

// count counts one of metric on e's agent's day.
func (c *counter) count(e store.Event, metric string) {
	if n := c.numbers(e.AgentID, e.At); n != nil {
		n[metric]++
	}
}

// numbers is agent id's numbers for at's day; nil when at is outside span.
func (c *counter) numbers(id string, at time.Time) Numbers {
	if at.Before(c.span.From) || !at.Before(c.span.Until) {
		return nil
	}
	k := DayAgent{Day: at.In(c.span.Loc).Format(time.DateOnly), Agent: id}
	n := c.out[k]
	if n == nil {
		n = Numbers{}
		c.out[k] = n
	}
	return n
}

func (c *counter) errand(e model.Errand) {
	if e.Unsent() {
		return // it sent nothing, and the day doesn't count it either
	}
	n := c.numbers(e.Agent, e.StartedAt)
	if n == nil {
		return
	}
	n[MetricErrands]++
	switch e.State {
	case model.ErrandDone:
		n[MetricErrandsDone]++
	case model.ErrandFailed:
		n[MetricErrandsFailed]++
	case model.ErrandStale:
		n[MetricErrandsStale]++
	case model.ErrandSkipped:
		n[MetricErrandsSkipped]++
	case model.ErrandRunning:
		// An errand still running is counted only among the errands.
	}
	switch e.Why {
	case model.ErrandAfterTurn:
		n[MetricErrandsTurn]++
	case model.ErrandOpened:
		n[MetricErrandsOpened]++
	case model.ErrandTripwire:
		n[MetricErrandsTripwire]++
	case model.ErrandDue, model.ErrandQuiet, model.ErrandShift:
	}
	n[MetricErrandTokensIn] += e.TokensIn
	n[MetricErrandTokensOut] += e.TokensOut
	n[MetricErrandTokensCached] += e.TokensCached
	n[MetricErrandCostMicroUSD] += int64(math.Round(e.CostUSD * 1e6))
	n[MetricErrandFieldsWritten] += int64(len(e.Wrote))
	n[MetricErrandFieldsYours] += int64(len(e.Yours))
	switch e.Kind {
	case model.ErrandCompact:
		n[MetricErrandsCompact]++
		n[MetricCompactTokensIn] += e.TokensIn
		n[MetricCompactTokensOut] += e.TokensOut
		n[MetricMemoryMade] += int64(e.Made)
	case model.ErrandHandoff:
		n[MetricErrandsHandoff]++
		n[MetricHandoffTokensIn] += e.TokensIn
		n[MetricHandoffTokensOut] += e.TokensOut
		n[MetricMemoryMade] += int64(e.Made)
	case model.ErrandCard:
	}
}

// toSeconds converts n's millisecond times to seconds and drops zeros. The
// per-reason needs seconds are each rounded and then summed, so the parts
// add up to the whole.
func toSeconds(n Numbers) {
	noWhy := n[MetricNeedsYouS]
	for _, w := range whys {
		noWhy -= n[needsS(w)]
	}
	for k, v := range n {
		if isSeconds(k) {
			n[k] = (v + 500) / 1000
		}
	}
	n[MetricNeedsYouS] = (noWhy + 500) / 1000
	for _, w := range whys {
		n[MetricNeedsYouS] += n[needsS(w)]
	}
	for k, v := range n {
		if v == 0 {
			delete(n, k)
		}
	}
	if n[MetricWaitLongestS] == 0 {
		delete(n, MetricWaitLongestS)
		delete(n, MetricWaitLongestAt)
	}
}

func isSeconds(metric string) bool {
	return len(metric) > 2 && metric[len(metric)-2:] == "_s"
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
