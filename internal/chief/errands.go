package chief

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// Card errands are short headless runs on the chief's harness that read
// what's new for an agent and answer what its card should say, which attn
// writes as the chief, on the fields the user didn't write, with a health
// line on how the agent is going.
//
// An errand runs when an agent's turn ends or it starts needing the user
// and then errandQuiet passes with no new event; when the user opens an
// agent whose card is behind its events; or when a tripwire fires during
// a turn. It needs events since the agent's last errand (except for a
// tripwire, whose trip is the news). Limits: one per agent at a time, one
// per agent per errandEvery, errandsAtOnce in all, never for the chief,
// an archived agent, or one with no conversation (state.ErrandAgents).
// Budgets: errandsADay per local day, and a pause while the chief's
// account is past pauseFiveHour of its 5h window or pauseLonger of its 7d,
// or of one of another length. chief: off or errands: off stops them at once, killing those running.

const (
	errandQuiet   = 90 * time.Second
	errandEvery   = 10 * time.Minute
	errandsAtOnce = 2
	errandsADay   = 150
	pauseFiveHour = 80
	pauseLonger   = 90
	// The run: a usual model (Sonnet on Claude); one turn to answer plus two
	// for the harness to retry an answer that broke the schema; a budget a few
	// times an errand's estimate (under 10k tokens read, 1k written); its
	// process group killed past errandTimeout.
	errandSize      = harness.ErrandUsual
	errandMaxTurns  = 3
	errandBudgetUSD = 0.30
	errandTimeout   = 120 * time.Second
	// tripEvery is how often a running agent's turn is checked against the
	// tripwires, and tripPages the most transcript pages a check reads.
	tripEvery = 30 * time.Second
	tripPages = 4
	// readTimeout bounds an errand's read of its agent before it runs, and a
	// tripwire's read.
	readTimeout = 10 * time.Second
	// idleWait is the longest the runner waits with nothing due, for the day
	// to turn or a pause to lift.
	idleWait = time.Minute
	// maxLastErrands bounds Errands.last for departed agents.
	maxLastErrands = 512
	// maxTurnRecords bounds the records cached per running turn for tripwires.
	maxTurnRecords = tripPages * agenttext.PageRecords
)

// errandTimeoutAt, when set at link time to a Go duration ("10s"),
// replaces errandTimeout. Only the end-to-end test sets it, so its hanging
// errand stops in seconds rather than two minutes; unit tests use the real
// errandTimeout.
var errandTimeoutAt string

// runTimeout returns errandTimeoutAt if the build set a valid one, else
// errandTimeout.
func runTimeout() time.Duration {
	if d, err := time.ParseDuration(errandTimeoutAt); err == nil && d > 0 {
		return d
	}
	return errandTimeout
}

// whyDaemonStopped is the failure reason for an errand still running when
// the daemon stops, as the next daemon records it
// (state.FailRunningErrands).
const whyDaemonStopped = "the daemon stopped"

// Agents is what errands read from and write back to: the daemon's state,
// and its nodes for conversations (internal/api).
type Agents interface {
	// ErrandAgents returns every agent an errand may read now.
	ErrandAgents() []state.ErrandAgent
	// Card returns agent id's card.
	Card(id string) (model.Card, error)
	// Events returns agent id's events after seq after, newest first, a
	// packet's worth.
	Events(id string, after int64) ([]model.AgentEvent, error)
	// Facts returns what agent id's conversation says since since.
	Facts(ctx context.Context, id string, since time.Time) (model.Facts, error)
	// Transcript returns a page of agent id's current conversation, as
	// GET /v1/agents/{id}/transcript answers q.
	Transcript(ctx context.Context, id string, q model.TranscriptQuery) (model.Transcript, error)
	// WriteCard writes p to agent id's card as the chief, at version, for
	// errand, whose packet had scrubbed secrets removed, and returns the
	// fields written; needs-from-you is dropped once the agent no longer
	// needs the user. It returns state.ErrStale if someone wrote the card
	// since.
	WriteCard(id string, version int64, p model.CardPatch, errand string, scrubbed int) ([]string, error)
	// RecordErrand stores e's current state.
	RecordErrand(e model.Errand) error
	// FailRunningErrands fails the errands a previous daemon left running
	// and returns each agent's newest.
	FailRunningErrands() ([]model.Errand, error)
	// ErrandsSince summarizes the errands that began at or after since.
	ErrandsSince(since time.Time) (model.ErrandsDay, error)
	// Usage returns the usage windows of the chief's account.
	Usage() model.Usage
	// Desk returns the newest desk's conversation, for memory's errands; false
	// before any desk began.
	Desk() (DeskNow, bool)
	// Projects returns the folders of the projects of the agents attn keeps,
	// which a handoff's note may name.
	Projects() []string
}

// ErrandsOptions configure Errands.
type ErrandsOptions struct {
	Desk   *Desk
	Agents Agents
	// Memory is the chief's memory, which memory's errands merge and write.
	Memory *Memory
	// Notify reports that an errand began or ended, or that why errands
	// wait or don't run changed, so clients reread the chief.
	Notify func()
	// Watch reports whether errands are due. The node treats it like an
	// open board's watch and refreshes the account's usage, which the pause
	// reads, as often.
	Watch func(bool)
	Now   func() time.Time
	Log   *slog.Logger
}

// Errands runs the chief's card errands. Run owns the loop; Kick, Opened
// and the reads are safe from any goroutine.
type Errands struct {
	opts ErrandsOptions
	kick chan struct{} // cap 1

	mu     sync.Mutex
	loaded bool
	// last is each agent's last errand as it began: the newest event it
	// read up to, and when it began.
	last map[string]lastErrand
	// news is the news each agent was last seen at and when it was first
	// seen: as close to its last event's time as the runner can tell.
	news map[string]seenNews
	// opened is the agents the user opened whose cards were behind, until
	// their errands begin.
	opened map[string]bool
	// turns is the running agents' turns, as the tripwires watch them.
	turns map[string]*turnWatch
	// running is the running errands, by agent, each with its cancel.
	running map[string]context.CancelFunc
	// day is the local day being counted, count the errands begun in it,
	// memCount memory's among them and compactions the compactor's.
	day                          time.Time
	count, memCount, compactions int
	// mem is memory's errand running, one at a time; lastHandoff when the
	// last handoff began; quietRead the quiet stretch a handoff found nothing
	// left in; compactAfter when a failed compaction's next may start, and
	// compactStep the last wait; memWaits why memory's errands wait, and
	// memPending whether one is due.
	mem          *memRun
	lastHandoff  time.Time
	quietRead    quietMark
	compactAfter time.Time
	compactStep  time.Duration
	memWaits     string
	memPending   bool
	// paused and off say why errands wait or don't run; watching is what
	// Watch was last told, and cardsPending whether a card errand is due.
	paused, off  string
	watching     bool
	cardsPending bool
	// holds are what errands ran into that the others wait for, by harness, and
	// setting config.yaml's for the chief at the last look.
	holds   map[string]hold
	setting model.ChiefSetting
	// reading reports that the tripwires are reading the running turns.
	reading bool

	errands sync.WaitGroup
}

// lastErrand is an agent's last errand: the newest event it read up to,
// when it began, and the tripwire that started it, if any. It is zero for
// none (or one a daemon left running, or chief: off stopped, which re-arms
// its agent's trigger).
type lastErrand struct {
	through int64
	started time.Time
	trip    string
}

// seenNews is an agent's news as the runner saw it, and since when.
type seenNews struct {
	news int64
	at   time.Time
}

// turnWatch is a running agent's turn: when it began, how full its context
// was then, when the tripwires last read it, the rules it tripped (one
// errand per rule per turn), the trip awaiting an errand, and the incremental
// transcript cursor/window cached between checks.
type turnWatch struct {
	start   time.Time
	tokens  int64
	checked time.Time
	tripped map[string]bool
	trip    *Trip
	session string
	end     string
	records []model.Record
}

// NewErrands returns a runner for opts.
func NewErrands(opts ErrandsOptions) *Errands {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Errands{
		opts: opts, kick: make(chan struct{}, 1),
		last: map[string]lastErrand{}, news: map[string]seenNews{}, opened: map[string]bool{},
		turns: map[string]*turnWatch{}, running: map[string]context.CancelFunc{}, holds: map[string]hold{},
	}
}

// Kick makes the runner look again, after the agents or config.yaml
// changed.
func (e *Errands) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// Opened reports that the user opened agent id (its view, Enter, o, attn
// attach): an errand runs for it at once if its card is behind its
// events, or as soon as the limits allow.
func (e *Errands) Opened(id string) {
	e.mu.Lock()
	e.opened[id] = true
	e.mu.Unlock()
	e.Kick()
}

// Paused returns why errands wait, or "": the account past 80% of its 5h
// window ("5h at 83%") or 90% of its 7d or any other, or what an errand ran into
// (hold), or the day's budget spent ("150 errands today").
func (e *Errands) Paused() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.paused
}

// Off returns why no errand runs at all, or "": chief: off, the chief's
// errands off, or a harness without errands.
func (e *Errands) Off() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.off
}

// Today summarizes the day's errands against the daily limit, of every
// kind.
func (e *Errands) Today() (model.ErrandsDay, error) {
	day, err := e.opts.Agents.ErrandsSince(midnight(e.opts.Now()))
	day.Cap = errandsADay
	return day, err
}

// Run runs errands until ctx ends, then waits for those running and for
// the tripwires' read, which ctx's end stops.
func (e *Errands) Run(ctx context.Context) {
	defer e.errands.Wait()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.kick:
		case <-timer.C:
		}
		timer.Reset(e.step(ctx))
	}
}

// due is an errand to start: its agent, why, the trip that started it,
// when it came due, and the agent's previous errand.
type due struct {
	agent state.ErrandAgent
	why   model.ErrandWhy
	trip  *Trip
	at    time.Time
	prev  lastErrand
}

// step looks at the agents once, starts the errands due within the limits,
// reads running turns for the tripwires, and returns how long until it
// should look again.
func (e *Errands) step(ctx context.Context) time.Duration {
	now := e.opts.Now()
	if !e.load(now) {
		return idleWait
	}
	e.reset()
	run, refused := e.opts.Desk.errandsOf()
	if refused != nil {
		e.stopAll(firstLine(refused))
		return idleWait
	}
	kinds := e.opts.Desk.Errands()
	kinds.Memory = kinds.Memory && e.opts.Memory != nil
	e.stopKinds(kinds)
	var agents []state.ErrandAgent
	if kinds.Cards {
		agents = e.opts.Agents.ErrandAgents()
		e.track(agents, now)
	}
	wait := e.startDue(ctx, run, agents, kinds, now)
	if kinds.Memory {
		wait = min(wait, e.startMemory(ctx, run, now))
	}
	e.mu.Lock()
	// Fresh usage can lift the pause, but not the daily cap, before midnight, nor
	// a refusal: then only running errands keep the node watching.
	due := (e.cardsPending && e.cardRoom(kinds)) || (e.memPending && e.memRoom())
	e.watch(due && !e.refusing() || e.atOnce() > 0)
	e.mu.Unlock()
	if kinds.Cards {
		e.readTurns(ctx, agents, now)
	}
	return wait
}

// cardRoom reports whether the day leaves room for a card errand: its 150,
// less memory's share while memory's errands are on. Callers hold mu.
func (e *Errands) cardRoom(kinds model.ErrandKinds) bool {
	if kinds.Memory {
		return e.count-e.memCount < errandsADay-memoryShare && e.count < errandsADay
	}
	return e.count < errandsADay
}

// startDue starts the card errands due at now within the limits and
// returns how long until the next comes due.
func (e *Errands) startDue(ctx context.Context, run harness.Errands, agents []state.ErrandAgent, kinds model.ErrandKinds,
	now time.Time) time.Duration {
	e.mu.Lock()
	changed := e.off != ""
	e.off = ""
	if d := midnight(now); !d.Equal(e.day) {
		e.day, e.count, e.memCount, e.compactions = d, 0, 0, 0
	}
	paused := e.pauseOf()
	changed = changed || paused != e.paused
	e.paused = paused
	ready, pending, wait := e.dueAt(agents, now)
	e.cardsPending = pending
	var start []due
	for _, d := range ready {
		if paused != "" || e.atOnce() >= e.allowed() || !e.cardRoom(kinds) {
			break
		}
		start = append(start, d)
		e.begin(d, now)
	}
	e.mu.Unlock()

	for _, d := range start {
		e.startErrand(ctx, run, d)
	}
	if changed {
		e.notify()
	}
	return wait
}

// stopKinds stops the running errands of each kind config.yaml turned off.
func (e *Errands) stopKinds(kinds model.ErrandKinds) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !kinds.Cards {
		for _, cancel := range e.running {
			cancel()
		}
	}
	if !kinds.Memory && e.mem != nil {
		e.mem.cancel()
	}
}

// load reads what the previous daemon left: the errands it left running
// (failed now), each agent's last errand, and how many began today. It
// reports whether loading succeeded; a failure is retried at the next
// step.
func (e *Errands) load(now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loaded {
		return true
	}
	last, err := e.opts.Agents.FailRunningErrands()
	if err == nil {
		var day model.ErrandsDay
		day, err = e.opts.Agents.ErrandsSince(midnight(now))
		e.day, e.count, e.memCount, e.compactions = midnight(now), day.Count, day.Memory, day.Compactions
	}
	if err != nil {
		e.opts.Log.Warn("the chief's errands wait: attn couldn't read the last ones", "err", err)
		return false
	}
	for _, l := range last {
		switch {
		case l.Kind == model.ErrandHandoff:
			e.lastHandoff = l.StartedAt
		case l.Kind == model.ErrandCompact:
		case l.State == model.ErrandSkipped || (l.State == model.ErrandFailed && l.Detail == whyDaemonStopped):
			// its agent's trigger is re-armed
		default:
			e.last[l.Agent] = lastErrand{through: l.Through, started: l.StartedAt, trip: l.Tripwire}
		}
	}
	e.loaded = true
	return true
}

// track records each agent's news as it changes, and the turns of running
// agents as they begin, forgetting ended ones.
func (e *Errands) track(agents []state.ErrandAgent, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	live := map[string]bool{}
	for _, a := range agents {
		id := a.Agent.ID
		live[id] = true
		if n, ok := e.news[id]; !ok || n.news != a.News {
			e.news[id] = seenNews{news: a.News, at: now}
		}
		if a.Agent.Activity != model.ActivityRunning {
			delete(e.turns, id)
			continue
		}
		if t, ok := e.turns[id]; !ok || !t.start.Equal(a.Agent.Since) {
			t = &turnWatch{start: a.Agent.Since, tokens: contextTokens(a.Agent), tripped: map[string]bool{}}
			// The rule whose errand began this turn stays tripped, even across a
			// daemon restart.
			if l := e.last[id]; l.trip != "" && !l.started.Before(t.start) {
				t.tripped[l.trip] = true
			}
			e.turns[id] = t
		}
	}
	for id := range e.news {
		if !live[id] {
			delete(e.news, id)
			delete(e.turns, id)
			delete(e.opened, id)
		}
	}
	for id := range e.opened {
		if !live[id] {
			delete(e.opened, id)
		}
	}
	if len(e.last) > maxLastErrands {
		e.pruneLast(live)
	}
}

// pruneLast removes departed agents from e.last, oldest first, until at most
// maxLastErrands remain. Callers hold mu.
func (e *Errands) pruneLast(live map[string]bool) {
	var stale []string
	for id := range e.last {
		if !live[id] {
			stale = append(stale, id)
		}
	}
	if len(stale) == 0 {
		return
	}
	slices.SortFunc(stale, func(a, b string) int {
		return cmp.Or(e.last[a].started.Compare(e.last[b].started), cmp.Compare(a, b))
	})
	drop := min(len(stale), len(e.last)-maxLastErrands)
	for _, id := range stale[:drop] {
		delete(e.last, id)
	}
}

// turnRead is a running turn for the tripwires to read: its agent, when
// the turn began, how full its context was then, and its cached cursor/window.
type turnRead struct {
	agent   model.Agent
	start   time.Time
	tokens  int64
	session string
	end     string
	records []model.Record
}

// readTurns has the tripwires read the running turns due a check, every
// tripEvery, off the runner's goroutine, which a slow host would otherwise
// stall with every errand due; one read at a time. A trip kicks the
// runner to start its errand at once.
func (e *Errands) readTurns(ctx context.Context, agents []state.ErrandAgent, now time.Time) {
	e.mu.Lock()
	var turns []turnRead
	if !e.reading {
		turns = e.turnsToRead(agents, now)
		e.reading = len(turns) > 0
	}
	e.mu.Unlock()
	if len(turns) == 0 {
		return
	}
	e.errands.Go(func() {
		fired := e.checkTripwires(ctx, turns, now)
		e.mu.Lock()
		e.reading = false
		e.mu.Unlock()
		if fired {
			e.Kick()
		}
	})
}

// turnsToRead returns the running turns due a check at now, marking each
// checked, skipping those awaiting or running an errand. Callers hold mu.
func (e *Errands) turnsToRead(agents []state.ErrandAgent, now time.Time) []turnRead {
	var out []turnRead
	for _, a := range agents {
		t, ok := e.turns[a.Agent.ID]
		if !ok || t.trip != nil || e.running[a.Agent.ID] != nil || now.Sub(t.checked) < tripEvery {
			continue
		}
		t.checked = now
		out = append(out, turnRead{
			agent: a.Agent, start: t.start, tokens: t.tokens,
			session: t.session, end: t.end, records: t.records,
		})
	}
	return out
}

// checkTripwires reads turns and records, for an errand to judge, the
// first rule each trips that it hasn't tripped this turn. It reports
// whether any tripped.
func (e *Errands) checkTripwires(ctx context.Context, turns []turnRead, now time.Time) bool {
	fired := false
	for _, r := range turns {
		id := r.agent.ID
		from := now.Add(-compactionWindow)
		if r.start.Before(from) {
			from = r.start
		}
		recent, session, end, err := e.turnRecords(ctx, r, from)
		if err != nil {
			e.opts.Log.Debug("a tripwire couldn't read its agent's turn", "agent", id, "err", err)
			continue
		}
		cur := turn{start: r.start, now: now, records: since(recent, r.start), recent: recent, grown: max(contextTokens(r.agent)-r.tokens, 0),
			tools: toolsOf(r.agent.Harness)}
		if r.agent.Context != nil {
			cur.context = r.agent.Context.UsedPercent
		}
		trips := tripwires(cur)
		e.mu.Lock()
		if t, ok := e.turns[id]; ok && t.start.Equal(r.start) {
			t.session, t.end, t.records = session, end, recent
			for _, trip := range trips {
				if !t.tripped[trip.Rule] {
					t.trip, fired = &trip, true
					e.opts.Log.Info("a tripwire fired", "agent", id, "tripwire", trip.Rule)
					break
				}
			}
		}
		e.mu.Unlock()
	}
	return fired
}

// turnRecords returns the agent's records written at or after from, oldest
// first, reading incrementally from r.end when the conversation is unchanged
// and falling back to recordsSince on the first check, a reset, or a session
// change.
func (e *Errands) turnRecords(ctx context.Context, r turnRead, from time.Time) (records []model.Record, session, end string, err error) {
	id := r.agent.ID
	if r.end != "" && (r.agent.SessionID == "" || r.session == r.agent.SessionID) {
		recent, sess, nextEnd, ok, err := e.recordsAfter(ctx, id, r.session, r.end, r.records, from)
		if err != nil {
			return nil, "", "", err
		}
		if ok {
			return recent, sess, nextEnd, nil
		}
	}
	return e.recordsSince(ctx, id, from)
}

// recordsAfter advances cached records past after using incremental After
// queries. ok is false when the caller should fall back to a full recordsSince
// scan (reset, missing transcript, or session changed).
func (e *Errands) recordsAfter(ctx context.Context, id, session, after string, cached []model.Record, from time.Time) ([]model.Record, string, string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	out := slices.Clone(cached)
	byID := make(map[string]int, len(out))
	for i, rec := range out {
		if rec.ID != "" {
			byID[rec.ID] = i
		}
	}
	cur := after
	for range tripPages {
		tr, err := e.opts.Agents.Transcript(ctx, id, model.TranscriptQuery{After: cur, Limit: agenttext.PageRecords})
		if err != nil {
			return nil, "", "", false, err
		}
		if tr.Reset || tr.Missing || (session != "" && tr.SessionID != "" && tr.SessionID != session) {
			return nil, "", "", false, nil
		}
		if tr.SessionID != "" {
			session = tr.SessionID
		}
		// Handle fakes/adapters that ignore After and return the full window with an unchanged cursor.
		if tr.End == cur && len(tr.Records) > 0 && len(tr.Updates) == 0 && !tr.More {
			out = filterRecordsSince(tr.Records, from)
			return out, session, tr.End, true, nil
		}
		for _, upd := range tr.Updates {
			if upd.ID != "" {
				if idx, ok := byID[upd.ID]; ok {
					out[idx] = upd
				}
			}
		}
		for _, rec := range tr.Records {
			if rec.ID != "" {
				if idx, ok := byID[rec.ID]; ok {
					out[idx] = rec
					continue
				}
				byID[rec.ID] = len(out)
			}
			out = append(out, rec)
		}
		if tr.End != "" {
			cur = tr.End
		}
		if !tr.More || len(tr.Records) == 0 {
			break
		}
	}
	out = filterRecordsSince(out, from)
	return out, session, cur, true, nil
}

// filterRecordsSince trims leading records older than from and bounds the
// window to maxTurnRecords.
func filterRecordsSince(records []model.Record, from time.Time) []model.Record {
	drop := 0
	for drop < len(records) && !records[drop].At.IsZero() && records[drop].At.Before(from) {
		drop++
	}
	if drop > 0 {
		records = slices.Clone(records[drop:])
	}
	if len(records) > maxTurnRecords {
		records = slices.Clone(records[len(records)-maxTurnRecords:])
	}
	return records
}

// recordsSince returns agent id's records written at or after at, oldest
// first, reading back up to tripPages pages, along with the newest session and
// End cursor.
func (e *Errands) recordsSince(ctx context.Context, id string, at time.Time) ([]model.Record, string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var out []model.Record // newest first
	var session, end string
	before := ""
	for page := range tripPages {
		tr, err := e.opts.Agents.Transcript(ctx, id, model.TranscriptQuery{Before: before, Limit: agenttext.PageRecords})
		if err != nil {
			return nil, "", "", err
		}
		if page == 0 {
			session, end = tr.SessionID, tr.End
		}
		for _, r := range slices.Backward(tr.Records) {
			if !r.At.IsZero() && r.At.Before(at) {
				slices.Reverse(out)
				return out, session, end, nil
			}
			out = append(out, r)
		}
		if tr.Start == "" || tr.Missing {
			break
		}
		before = tr.Start
	}
	slices.Reverse(out)
	return out, session, end, nil
}

// since returns the records written at or after at, or with no time, in
// order.
func since(records []model.Record, at time.Time) []model.Record {
	i := slices.IndexFunc(records, func(r model.Record) bool { return r.At.IsZero() || !r.At.Before(at) })
	if i < 0 {
		return nil
	}
	return records[i:]
}

// pauseOf returns why errands wait now, or "": a window of the chief's
// account's main limit past its mark, else what an errand ran into, else the
// daily budget spent. Callers hold mu.
func (e *Errands) pauseOf() string {
	for _, a := range e.opts.Agents.Usage().Accounts {
		if a.Harness != e.opts.Desk.Harness() || len(a.Limits) == 0 {
			continue
		}
		for _, w := range a.Limits[0].Windows {
			if pct, ok := w.Percent(); ok && pastMark(w) {
				return fmt.Sprintf("%s at %d%%", w.Label(), pct)
			}
		}
	}
	if id := e.opts.Desk.Harness(); e.held(id) {
		return e.holds[id].words()
	}
	if e.count >= errandsADay {
		return fmt.Sprintf("%d errands today", errandsADay)
	}
	return ""
}

// pastMark reports whether w is past the mark errands pause at: a plan can have
// a month's window alone, and an account can go on past any, on credits.
func pastMark(w model.LimitWindow) bool {
	mark := pauseLonger
	if w.Minutes == model.FiveHourMinutes {
		mark = pauseFiveHour
	}
	used, ok := w.Used()
	return ok && used > float64(mark)
}

// dueAt returns the errands due now, in start order (tripwires, then
// agents the user opened, then by whose quiet came first); whether any is
// due now or later, once its quiet or the agent's last errand is far
// enough behind; and how long until the next comes due or the tripwires
// look again. Callers hold mu.
func (e *Errands) dueAt(agents []state.ErrandAgent, now time.Time) (ready []due, pending bool, wait time.Duration) {
	wait = idleWait
	soon := func(at time.Time) { wait = min(wait, max(at.Sub(now), time.Second)) }
	for _, a := range agents {
		id := a.Agent.ID
		if _, ok := e.running[id]; ok {
			continue
		}
		last := e.last[id]
		behind := a.News > last.through
		t := e.turns[id]
		var d due
		switch {
		case t != nil && t.trip != nil:
			d = due{agent: a, why: model.ErrandTripwire, trip: t.trip, at: now}
		case e.opened[id] && behind:
			d = due{agent: a, why: model.ErrandOpened, at: now}
		case behind && a.Agent.Activity == model.ActivityNeedsYou:
			d = due{agent: a, why: model.ErrandAfterTurn, at: e.news[id].at.Add(errandQuiet)}
		default:
			// Opening an agent whose card isn't behind has nothing to update.
			delete(e.opened, id)
			if t != nil {
				soon(t.checked.Add(tripEvery))
			}
			continue
		}
		d.prev, pending = last, true
		switch next := last.started.Add(errandEvery); {
		case d.at.After(now):
			soon(d.at)
		case !last.started.IsZero() && next.After(now):
			soon(next)
		default:
			ready = append(ready, d)
		}
	}
	rank := map[model.ErrandWhy]int{model.ErrandTripwire: 0, model.ErrandOpened: 1, model.ErrandAfterTurn: 2}
	slices.SortStableFunc(ready, func(x, y due) int {
		return cmp.Or(cmp.Compare(rank[x.why], rank[y.why]), x.at.Compare(y.at), cmp.Compare(x.agent.Agent.ID, y.agent.Agent.ID))
	})
	return ready, pending, wait
}

// begin records d's errand as begun at now: its agent's last, counted
// today, its trip marked. Callers hold mu.
func (e *Errands) begin(d due, now time.Time) {
	id := d.agent.Agent.ID
	l := lastErrand{through: d.agent.News, started: now}
	if d.trip != nil {
		l.trip = d.trip.Rule
	}
	e.last[id] = l
	delete(e.opened, id)
	e.count++
	e.running[id] = func() {}
	if t := e.turns[id]; t != nil && d.trip != nil {
		t.tripped[d.trip.Rule], t.trip = true, nil
	}
}

// unbegin puts d's agent back to before d, which chief: off stopped or which
// ran into what the others now wait for, so that what started it does so once
// more when the chief is back on or they run again, as for one a daemon left
// running: its news, your opening it, or the tripwire, if its turn hasn't ended.
// d still counts as running, so none of the agent's began since; and a trip is
// the first thing its next one is for, so none comes between.
func (e *Errands) unbegin(d due) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := d.agent.Agent.ID
	e.last[id] = d.prev
	if d.why == model.ErrandOpened {
		e.opened[id] = true
	}
	if t := e.turns[id]; d.trip != nil && t != nil && t.start.Equal(d.agent.Agent.Since) {
		delete(t.tripped, d.trip.Rule)
		t.trip = d.trip
	}
}

// startErrand runs d's errand on run until it ends or is stopped.
func (e *Errands) startErrand(ctx context.Context, run harness.Errands, d due) {
	id := d.agent.Agent.ID
	ctx, cancel := context.WithCancel(ctx)
	e.mu.Lock()
	e.running[id] = cancel
	e.mu.Unlock()
	e.errands.Go(func() {
		defer e.ended(id, cancel)
		e.runErrand(ctx, run, d)
	})
}

// ended records that agent id's errand ended, and looks again, since
// another may be due.
func (e *Errands) ended(id string, cancel context.CancelFunc) {
	cancel()
	e.mu.Lock()
	delete(e.running, id)
	e.mu.Unlock()
	e.Kick()
}

// stopAll stops every running errand, records why none run, and stops
// watching. Callers don't hold mu.
func (e *Errands) stopAll(why string) {
	e.mu.Lock()
	changed := e.off != why || e.paused != ""
	e.off, e.paused = why, ""
	for _, cancel := range e.running {
		cancel()
	}
	if e.mem != nil {
		e.mem.cancel()
	}
	e.watch(false)
	e.mu.Unlock()
	if changed {
		e.notify()
	}
}

// watch tells Watch whether errands are due, when that changed. Callers
// hold mu.
func (e *Errands) watch(due bool) {
	if due == e.watching || e.opts.Watch == nil {
		return
	}
	e.watching = due
	e.opts.Watch(due)
}

func (e *Errands) notify() {
	if e.opts.Notify != nil {
		e.opts.Notify()
	}
}

// runErrand runs one errand, recorded before it starts and as it ends: its
// packet read, its run, attn's policy on its answer, then the card write.
func (e *Errands) runErrand(ctx context.Context, run harness.Errands, d due) {
	a := d.agent.Agent
	rec := model.Errand{
		ID: newErrandID(), Agent: a.ID, Kind: model.ErrandCard, Why: d.why, Through: d.agent.News, Model: run.ErrandModel(errandSize),
		State: model.ErrandRunning, StartedAt: e.opts.Now(),
	}
	if d.trip != nil {
		rec.Tripwire = d.trip.Rule
	}
	card, err := e.opts.Agents.Card(a.ID)
	if err == nil {
		rec.Version = card.Version
		err = e.opts.Agents.RecordErrand(rec)
	}
	if err != nil {
		e.opts.Log.Warn("an errand didn't start: attn couldn't read or record it", "agent", a.ID, "err", err)
		return
	}
	e.notify()
	e.answer(ctx, run, d, card, &rec)
	switch off := e.Off(); {
	case (rec.State == model.ErrandFailed || rec.Unsent()) && e.heldNow(run):
		// Its agent's errand runs once the others do.
		e.unbegin(d)
	case rec.State != model.ErrandRunning:
	case off != "" || !e.opts.Desk.Errands().Cards:
		rec.State, rec.Detail = model.ErrandSkipped, e.stoppedBy(off)
		e.unbegin(d)
	default:
		rec.State, rec.Detail = model.ErrandFailed, whyDaemonStopped
	}
	rec.EndedAt = e.opts.Now()
	if err := e.opts.Agents.RecordErrand(rec); err != nil {
		e.opts.Log.Warn("attn couldn't record how an errand ended", "errand", rec.ID, "agent", a.ID, "err", err)
	}
	e.logEnd(run, rec)
	e.notify()
}

// stoppedBy returns why an errand was stopped when errands turned off
// (off's reason): chief: off, the chief's errands off, or its harness
// having none.
func (e *Errands) stoppedBy(off string) string {
	switch kinds := e.opts.Desk.Errands(); {
	case e.opts.Desk.Off():
		return "chief: off stopped it"
	case kinds == model.ErrandKinds{}:
		return "the chief's errands are off"
	case !kinds.Cards:
		return "the chief's card errands are off"
	}
	return "attn stopped it: " + off
}

// answer runs rec's errand and takes its answer, as runErrand describes,
// filling rec in; it leaves rec running if ctx ended first.
func (e *Errands) answer(ctx context.Context, run harness.Errands, d due, card model.Card, rec *model.Errand) {
	fail := func(format string, args ...any) {
		rec.State, rec.Detail = model.ErrandFailed, fmt.Sprintf(format, args...)
	}
	pkt, scrubbed, err := e.read(ctx, d, card)
	if err != nil {
		if ctx.Err() == nil {
			fail("attn couldn't read its agent: %s", firstLine(err))
		}
		return
	}
	rec.Scrubbed = scrubbed
	dir, prompt, err := e.opts.Desk.prepareErrand(errandPromptFile, errandPrompt)
	if err != nil {
		fail("attn couldn't write its prompt: %s", firstLine(err))
		return
	}
	res, err := run.Errand(ctx, harness.ErrandSpec{
		Dir: dir, Prompt: prompt, Schema: []byte(cardSchema), Packet: []byte(pkt),
		Size: errandSize, MaxTurns: errandMaxTurns, MaxBudgetUSD: errandBudgetUSD, Timeout: runTimeout(),
	})
	if !e.took(ctx, run, rec, res, err) {
		return
	}
	t, err := policy(res.Output, card, does(d.agent.Agent))
	if err != nil {
		fail("%s", firstLine(err))
		return
	}
	rec.Yours, rec.Verdict = t.yours, t.verdict
	var wrote []string
	if t.patch.Writes() {
		wrote, err = e.opts.Agents.WriteCard(d.agent.Agent.ID, card.Version, t.patch, rec.ID, rec.Scrubbed)
		switch {
		case errors.Is(err, state.ErrYours):
			rec.State, rec.Detail = model.ErrandStale, "you wrote its card after its packet read it"
			return
		case errors.Is(err, state.ErrStale):
			// The user's, or the chief's own cleared as its agent moved on.
			rec.State, rec.Detail = model.ErrandStale, "its card was written after its packet read it"
			return
		case err != nil:
			fail("attn couldn't write its card: %s", firstLine(err))
			return
		}
	}
	rec.State, rec.Wrote = model.ErrandDone, wrote
}

// read returns d's scrubbed packet and how many secrets the scrubber
// removed: card as the errand read it, plus what came since the agent's
// last errand.
func (e *Errands) read(ctx context.Context, d due, card model.Card) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	id, prev := d.agent.Agent.ID, d.prev
	events, err := e.opts.Agents.Events(id, prev.through)
	if err != nil {
		return "", 0, fmt.Errorf("its events: %w", err)
	}
	p := parts{agent: d.agent.Agent, harness: e.opts.Desk.HarnessName(d.agent.Agent.Harness), card: card, events: events, trip: d.trip,
		since: prev.started, now: e.opts.Now()}
	if f, err := e.opts.Agents.Facts(ctx, id, prev.started); err == nil {
		p.facts = &f
	}
	head := p.head()
	fetch := func(ctx context.Context, session, before string) (model.Transcript, error) {
		return e.opts.Agents.Transcript(ctx, id, model.TranscriptQuery{Session: session, Before: before, Limit: agenttext.PageRecords})
	}
	text, err := agenttext.Read(ctx, fetch, agenttext.Cursor{}, transcriptBudget(head), prev.started)
	if err != nil {
		return "", 0, fmt.Errorf("its transcript: %w", err)
	}
	pkt, scrubbed := packet(head, text, prev.started)
	return pkt, scrubbed, nil
}

// ended translates the harness's failure subtype into attn's words.
func ended(subtype string) string {
	switch subtype {
	case "error_max_turns":
		return "its turns ran out before it answered"
	case "error_max_budget_usd":
		return "its budget ran out before it answered"
	case "error_max_structured_output_retries":
		return "it gave no answer that kept to the card's schema"
	}
	return fmt.Sprintf("its run failed (%s)", cmp.Or(subtype, "no reason given"))
}

// logEnd logs how rec, run on run, ended: its numbers and attn's words, never
// its agent's title or words, nor what it wrote.
func (e *Errands) logEnd(run harness.Errands, rec model.Errand) {
	attrs := []any{"errand", rec.ID, "agent", rec.Agent, "why", rec.Why, "state", rec.State, "harness", idOf(run), "model", rec.Model, "turns", rec.Turns,
		"tokens_in", rec.TokensIn, "tokens_out", rec.TokensOut, "tokens_cached", rec.TokensCached, "cost_usd", rec.CostUSD,
		"wrote", len(rec.Wrote), "yours", len(rec.Yours), "scrubbed", rec.Scrubbed, "verdict", rec.Verdict,
		"took", rec.EndedAt.Sub(rec.StartedAt).Round(time.Millisecond)}
	if rec.Tripwire != "" {
		attrs = append(attrs, "tripwire", rec.Tripwire)
	}
	switch {
	case rec.State == model.ErrandFailed:
		e.opts.Log.Warn("an errand failed", append(attrs, "detail", rec.Detail)...)
	case rec.Unsent():
		e.opts.Log.Warn("an errand wasn't sent", append(attrs, "detail", rec.Detail)...)
	default:
		e.opts.Log.Info("an errand ended", attrs...)
	}
}

// idOf is the id of run's harness, "" for one that has none.
func idOf(run harness.Errands) string {
	if h, ok := run.(harness.Harness); ok {
		return h.ID()
	}
	return ""
}

// contextTokens returns how many tokens a's context holds, 0 if unknown.
func contextTokens(a model.Agent) int64 {
	if a.Context == nil {
		return 0
	}
	return a.Context.UsedTokens
}

// midnight returns the start of t's local day.
func midnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, t.Location())
}

// newErrandID returns a new errand id: e- and 12 hex digits.
func newErrandID() string {
	var b [6]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return "e-" + hex.EncodeToString(b[:])
}
