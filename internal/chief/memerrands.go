package chief

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/store"
)

// Memory's errands, one at a time, within the day's errands and the
// pause: the compactor, which merges the summaries due on a small model
// (Haiku on Claude), and the handoff, which reads the desk's conversation from
// where the last one stopped, on a usual one (Sonnet), and writes what should
// outlast it as notes. Both are booked to the desk's agent. A handoff runs when
// the desk has been quiet errandQuiet after a turn, at most one per
// handoffEvery, and before a new desk begins (HandOff); so a shift change
// usually finds nothing left.

const (
	// memoryShare is memory's errands a day: card errands stop at the rest
	// while memory's are on, so cards never starve a handoff.
	memoryShare = 30
	// compactFull is the summaries due that start a compaction at once, and
	// the most one takes; compactWait how long after the first came due one
	// starts with fewer, for the first compactQuick of a day.
	compactFull  = 32
	compactWait  = 10 * time.Minute
	compactQuick = 10
	// compactRefused is how many answers in a row a summary may be refused
	// before attn merges it alone; compactBackoff and compactBackoffMost
	// space a failed compaction's next.
	compactRefused     = 3
	compactBackoff     = 10 * time.Minute
	compactBackoffMost = 2 * time.Hour
	compactSize        = harness.ErrandSmall
	compactMaxTurns    = 3
	compactBudgetUSD   = 0.05
	// handoffQuiet is how long the desk is at its prompt after a turn before
	// a handoff reads it, at most one per handoffEvery; handoffPacket is the
	// most characters of the conversation one handoff reads, and
	// handoffInARow the most handoffs in a row while more is left.
	handoffQuiet     = 10 * time.Minute
	handoffEvery     = 30 * time.Minute
	handoffPacket    = 48_000
	handoffInARow    = 4
	handoffWakeLines = 32
	// handoffPages bounds the transcript pages a handoff reads back.
	handoffPages     = 40
	handoffSize      = harness.ErrandUsual
	handoffMaxTurns  = 3
	handoffBudgetUSD = 0.30
)

// DeskNow is the newest desk's conversation as memory's errands read it:
// its row, its agent's view, and whether it runs.
type DeskNow struct {
	Row     store.ChiefDesk
	Agent   model.Agent
	Running bool
}

// Errors HandOff answers with when a handoff can't run now.
var (
	// ErrHandoffWaits: the pause, or memory's share of the day spent.
	ErrHandoffWaits = errors.New("memory's errands wait")
	// ErrHandoffBusy: another of memory's errands runs.
	ErrHandoffBusy = errors.New("another of memory's errands runs")
)

// memRun is memory's errand running: its kind, its cancel, and when the last
// handoff before it began.
type memRun struct {
	kind        model.ErrandKind
	cancel      context.CancelFunc
	lastHandoff time.Time
}

// memRoom reports whether memory's share of the day and the day's errands
// leave room for one more. Callers hold mu.
func (e *Errands) memRoom() bool { return e.memCount < memoryShare && e.count < errandsADay }

// atOnce is the errands running, of every kind. Callers hold mu.
func (e *Errands) atOnce() int {
	n := len(e.running)
	if e.mem != nil {
		n++
	}
	return n
}

// startMemory starts memory's errand that is due, if any, within the
// limits, and returns how long until the next may come due.
func (e *Errands) startMemory(ctx context.Context, run harness.Errands, now time.Time) time.Duration {
	wait := idleWait
	e.mu.Lock()
	paused := e.paused
	room := e.memRoom()
	busy := e.mem != nil || e.atOnce() >= e.allowed()
	wasPending := e.memPending
	switch {
	case !room:
		e.memWaits = fmt.Sprintf("%d of memory's errands today, its share: it goes on tomorrow", memoryShare)
		e.memPending = false
		e.mu.Unlock()
		return wait
	case busy:
		if paused != "" {
			e.memWaits = "the chief's errands are paused: " + paused
		}
		e.mu.Unlock()
		return wait
	case paused != "" && wasPending:
		e.memWaits = "the chief's errands are paused: " + paused
		e.mu.Unlock()
		return wait
	}
	e.mu.Unlock()

	soon := func(at time.Time) { wait = min(wait, max(at.Sub(now), time.Second)) }
	compact, waits := e.compactDue(ctx, now, soon)
	var (
		desk    DeskNow
		hasDesk bool
		quiet   bool
	)
	if paused == "" || !compact {
		desk, hasDesk = e.opts.Agents.Desk()
		quiet = hasDesk && e.quietDue(ctx, desk, now, soon)
	}

	e.mu.Lock()
	switch {
	case e.paused != "":
		waits = "the chief's errands are paused: " + e.paused
	case !e.memRoom():
		waits = fmt.Sprintf("%d of memory's errands today, its share: it goes on tomorrow", memoryShare)
	}
	e.memWaits, e.memPending = waits, quiet || compact
	ready := e.mem == nil && e.atOnce() < e.allowed() && e.paused == "" && e.memRoom()
	var kind model.ErrandKind
	switch {
	case !ready || !hasDesk:
	case quiet:
		kind = model.ErrandHandoff
	case compact:
		kind = model.ErrandCompact
	}
	if kind == "" {
		e.mu.Unlock()
		return wait
	}
	ctx, cancel := context.WithCancel(ctx)
	e.mem = &memRun{kind: kind, cancel: cancel, lastHandoff: e.lastHandoff}
	if kind == model.ErrandHandoff {
		// One try per handoffEvery, however it goes, so a desk attn can't read
		// is never tried at every step.
		e.lastHandoff = now
	}
	e.mu.Unlock()

	e.errands.Go(func() {
		defer e.memEnded(cancel)
		if kind == model.ErrandHandoff {
			e.handOffAll(ctx, run, desk, model.ErrandQuiet)
			return
		}
		e.compact(ctx, run, desk.Agent.ID)
	})
	return wait
}

// memEnded records that memory's errand ended, and looks again.
func (e *Errands) memEnded(cancel context.CancelFunc) {
	cancel()
	e.mu.Lock()
	e.mem = nil
	e.mu.Unlock()
	e.Kick()
}

// MemoryWaits says why memory's errands wait, or are off, or "".
func (e *Errands) MemoryWaits() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.off != "" {
		return e.off
	}
	if !e.opts.Desk.Errands().Memory {
		return whyMemoryOff
	}
	return e.memWaits
}

// compactDue reports whether a compaction is due, and why the compactor
// waits where some are due but not yet.
func (e *Errands) compactDue(ctx context.Context, now time.Time, soon func(time.Time)) (bool, string) {
	st, err := e.opts.Memory.Stats(ctx)
	if err != nil {
		e.opts.Log.Debug("memory's compactor couldn't read what is due", "err", err)
		return false, ""
	}
	if st.Due == 0 {
		return false, ""
	}
	e.mu.Lock()
	after, quick := e.compactAfter, e.compactions < compactQuick
	e.mu.Unlock()
	switch at := st.OldestDue.Add(compactWait); {
	case now.Before(after):
		soon(after)
		return false, "the compactor failed, and tries again at " + after.Format("15:04")
	case st.Due >= compactFull:
	case !quick:
		return false, fmt.Sprintf("%d compactions today: it waits for %d summaries due", compactQuick, compactFull)
	case now.Before(at):
		soon(at)
		return false, "it merges at " + at.Format("15:04") + ", 10 minutes after the first came due"
	}
	return true, ""
}

// quietDue reports whether the desk has been quiet long enough after a
// turn for a handoff, one at most per handoffEvery, with something left to
// read: its transcript is read once a quiet stretch to tell. A desk that
// ended (an /exit, a crash) is quiet from its end, so its tail isn't lost.
func (e *Errands) quietDue(ctx context.Context, d DeskNow, now time.Time, soon func(time.Time)) bool {
	a := d.Agent
	if d.Running && (a.Activity != model.ActivityNeedsYou || a.Because != model.BecauseTurnDone) {
		return false
	}
	e.mu.Lock()
	next := a.Since.Add(handoffQuiet)
	if every := e.lastHandoff.Add(handoffEvery); every.After(next) {
		next = every
	}
	read := e.quietRead == quietMark{run: d.Row.Run, since: a.Since}
	e.mu.Unlock()
	if now.Before(next) {
		soon(next)
		return false
	}
	if read {
		return false
	}
	newest, err := e.newestRecord(ctx, a.ID)
	if err != nil {
		e.opts.Log.Debug("a handoff couldn't read the desk's newest record", "err", err)
		return false
	}
	left := newest.ID != "" && newest.ID != d.Row.HandedID && now.Sub(newest.At) >= handoffQuiet
	if !left {
		e.mu.Lock()
		e.quietRead = quietMark{run: d.Row.Run, since: a.Since}
		e.mu.Unlock()
	}
	return left
}

// quietMark is a quiet stretch of the desk's whose transcript a handoff
// read and found nothing left in.
type quietMark struct {
	run   string
	since time.Time
}

// newestRecord is agent id's newest transcript record.
func (e *Errands) newestRecord(ctx context.Context, id string) (model.Record, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	tr, err := e.opts.Agents.Transcript(ctx, id, model.TranscriptQuery{Limit: 1})
	if err != nil || len(tr.Records) == 0 {
		return model.Record{}, err
	}
	return tr.Records[len(tr.Records)-1], nil
}

// NothingLeft reports whether the newest desk's conversation is handed
// off to its last record, so a new desk may begin with no handoff to run.
func (e *Errands) NothingLeft(ctx context.Context) bool {
	d, ok := e.opts.Agents.Desk()
	if !ok {
		return true
	}
	newest, err := e.newestRecord(ctx, d.Agent.ID)
	return err == nil && (newest.ID == "" || newest.ID == d.Row.HandedID)
}

// HandOff hands the newest desk's conversation into memory before a new
// one begins, in the caller's goroutine: up to handoffInARow errands while
// more than a packet is left, a failure tried once more. It answers how it
// went, with attn's words where it didn't (for the new desk's prompt and
// the chief's view); ErrHandoffWaits during the pause or past memory's
// share, ErrHandoffBusy while another of memory's errands runs.
func (e *Errands) HandOff(ctx context.Context) (model.Handoff, string, error) {
	if !e.opts.Desk.Errands().Memory {
		return model.HandoffOff, "", nil
	}
	run, err := e.opts.Desk.errandsOf()
	if err != nil {
		return model.HandoffSkipped, firstLine(err), nil
	}
	desk, ok := e.opts.Agents.Desk()
	if !ok {
		return model.HandoffNone, "", nil
	}
	e.mu.Lock()
	switch waits := e.shiftWaits(); {
	case e.mem != nil, e.atOnce() >= e.allowed():
		e.mu.Unlock()
		return "", "", ErrHandoffBusy
	case waits != "":
		e.mu.Unlock()
		return "", waits, ErrHandoffWaits
	}
	ctx, cancel := context.WithCancel(ctx)
	e.mem = &memRun{kind: model.ErrandHandoff, cancel: cancel, lastHandoff: e.lastHandoff}
	e.mu.Unlock()
	defer e.memEnded(cancel)
	h, why := e.handOffAll(ctx, run, desk, model.ErrandShift)
	return h, why, nil
}

// ShiftWaits is why a shift change attn asked for waits now, the old desk
// going on: the pause, or memory's share of the day spent; "" for neither.
func (e *Errands) ShiftWaits() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.shiftWaits()
}

// shiftWaits is ShiftWaits. Callers hold mu.
func (e *Errands) shiftWaits() string {
	switch {
	case e.paused != "":
		return "the chief's errands are paused: " + e.paused
	case !e.memRoom():
		return fmt.Sprintf("%d of memory's errands today, its share", memoryShare)
	}
	return ""
}

// handOffAll runs handoffs on d until nothing is left, handoffInARow at
// most; for a shift change, a failure is tried once more. It returns how
// the last went: one cut short by ctx skipped the rest.
func (e *Errands) handOffAll(ctx context.Context, run harness.Errands, d DeskNow, why model.ErrandWhy) (model.Handoff, string) {
	retried := false
	for range handoffInARow {
		rec, more, handed := e.handoffOnce(ctx, run, d, why)
		switch {
		case ctx.Err() != nil && rec.State != model.ErrandDone:
			_, words := e.cutShort()
			return model.HandoffSkipped, words
		case rec.State == model.ErrandFailed && why == model.ErrandShift && !retried && !e.heldNow(run):
			retried = true
			continue
		case rec.State == model.ErrandFailed, rec.State == model.ErrandSkipped:
			return model.HandoffFailed, rec.Detail
		case !more:
			return model.HandoffDone, ""
		}
		d.Row.HandedAt, d.Row.HandedID = handed.At, handed.ID
		if !e.memRoomNow() {
			return model.HandoffSkipped, "memory's share of the day ran out with more left to read"
		}
	}
	return model.HandoffDone, ""
}

func (e *Errands) memRoomNow() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.memRoom()
}

// handoffOnce runs one handoff errand on d: its packet, the run, the
// policy, then its notes and the desk's new place in one write. It
// returns the errand as it ended, whether more is left, and where it read
// to.
func (e *Errands) handoffOnce(ctx context.Context, run harness.Errands, d DeskNow, why model.ErrandWhy) (model.Errand, bool, store.Handed) {
	unread, err := e.readUnread(ctx, d)
	switch {
	case err != nil && ctx.Err() != nil:
		return model.Errand{State: model.ErrandSkipped, Detail: whyDaemonStopped}, false, store.Handed{}
	case err != nil:
		// attn's words alone: a transcript's error can name its file, and so
		// its session.
		return model.Errand{State: model.ErrandFailed, Detail: "attn couldn't read the desk's conversation"}, false, store.Handed{}
	case len(unread.records) == 0:
		return model.Errand{State: model.ErrandDone}, false, store.Handed{}
	}
	pkt, last, more := e.handoffPacket(ctx, unread)
	handed := store.Handed{Run: d.Row.Run, At: last.at, ID: last.id}
	rec := e.beginMemory(d.Agent.ID, model.ErrandHandoff, why, run.ErrandModel(handoffSize), handed.At.UnixMilli())
	if rec.ID == "" {
		return model.Errand{State: model.ErrandFailed, Detail: "attn couldn't record it"}, false, store.Handed{}
	}
	defer e.endMemory(run, &rec)
	text, scrubbed := Scrub(pkt)
	rec.Scrubbed = scrubbed
	dir, prompt, err := e.opts.Desk.prepareErrand(handoffPromptFile, handoffPrompt)
	if err != nil {
		rec.State, rec.Detail = model.ErrandFailed, "attn couldn't write its prompt: "+firstLine(err)
		return rec, false, store.Handed{}
	}
	res, err := run.Errand(ctx, harness.ErrandSpec{
		Dir: dir, Prompt: prompt, Schema: []byte(handoffSchema), Packet: []byte(text),
		Size: handoffSize, MaxTurns: handoffMaxTurns, MaxBudgetUSD: handoffBudgetUSD, Timeout: runTimeout(),
	})
	if !e.took(ctx, run, &rec, res, err) {
		return rec, false, store.Handed{}
	}
	notes, err := handoffPolicy(res.Output, unread.folders)
	if err != nil {
		rec.State, rec.Detail = model.ErrandFailed, firstLine(err)
		return rec, false, store.Handed{}
	}
	ref := d.Agent.SessionID + "#" + last.id
	news := make([]store.NewNote, 0, len(notes))
	for _, n := range notes {
		news = append(news, store.NewNote{Scope: n.scope, At: e.opts.Now(), Text: n.text, Source: memory.SourceHandoff, Ref: ref})
	}
	made, err := e.opts.Memory.AddHandoff(ctx, news, handed)
	if err != nil {
		rec.State, rec.Detail = model.ErrandFailed, "attn couldn't keep its notes: "+firstLine(err)
		return rec, false, store.Handed{}
	}
	rec.State, rec.Made = model.ErrandDone, made
	if unread.skipped {
		rec.Detail = "the oldest of the conversation was skipped: more was left than " + strconv.Itoa(handoffInARow) + " handoffs read"
	}
	return rec, more, handed
}

// took fills rec in from an errand's run, and reports whether its answer
// is there to take; otherwise rec says why not, or stays running where ctx
// ended first. What it ran into that the others would too is noted, for them to
// wait, and one whose packet was never sent isn't counted.
func (e *Errands) took(ctx context.Context, run harness.Errands, rec *model.Errand, res harness.ErrandResult, err error) bool {
	why := ""
	switch {
	case err != nil:
		why = firstLine(err)
	case res.Failed:
		why = ended(res.Subtype)
	case len(res.Output) == 0:
		why = "it gave no answer"
	}
	e.note(run, res, rec.StartedAt, why)
	rec.TokensIn, rec.TokensOut, rec.TokensCached, rec.CostUSD, rec.Turns = res.TokensIn, res.TokensOut, res.TokensCached, res.CostUSD, res.Turns
	rec.Model = cmp.Or(res.Model, rec.Model)
	switch {
	case ctx.Err() != nil:
		return false
	case why == "":
		return true
	case res.Refused && res.Unsent:
		rec.State, rec.Model, rec.Detail = model.ErrandSkipped, "", why
		e.uncount(*rec, e.heldNow(run))
	default:
		rec.State, rec.Detail = model.ErrandFailed, why
	}
	return false
}

// beginMemory records memory's errand of kind as it begins, booked to
// agent, reading through, and counts it; an empty ID means it couldn't be
// recorded.
func (e *Errands) beginMemory(agent string, kind model.ErrandKind, why model.ErrandWhy, mdl string, through int64) model.Errand {
	rec := model.Errand{ID: newErrandID(), Agent: agent, Kind: kind, Why: why, Through: through, Model: mdl, State: model.ErrandRunning,
		StartedAt: e.opts.Now()}
	if err := e.opts.Agents.RecordErrand(rec); err != nil {
		e.opts.Log.Warn("one of memory's errands didn't start: attn couldn't record it", "kind", kind, "err", err)
		return model.Errand{}
	}
	e.mu.Lock()
	e.count++
	e.memCount++
	switch kind {
	case model.ErrandCompact:
		e.compactions++
	case model.ErrandHandoff:
		e.lastHandoff = rec.StartedAt
	case model.ErrandCard:
	}
	e.mu.Unlock()
	e.notify()
	return rec
}

// endMemory records how memory's errand, run on run, ended: still running means
// it was cut short (cutShort).
func (e *Errands) endMemory(run harness.Errands, rec *model.Errand) {
	if rec.State == model.ErrandRunning {
		rec.State, rec.Detail = e.cutShort()
	}
	rec.EndedAt = e.opts.Now()
	if err := e.opts.Agents.RecordErrand(*rec); err != nil {
		e.opts.Log.Warn("attn couldn't record how one of memory's errands ended", "errand", rec.ID, "err", err)
	}
	attrs := []any{"errand", rec.ID, "kind", rec.Kind, "why", rec.Why, "state", rec.State, "harness", idOf(run), "model", rec.Model, "turns", rec.Turns,
		"tokens_in", rec.TokensIn, "tokens_out", rec.TokensOut, "tokens_cached", rec.TokensCached, "cost_usd", rec.CostUSD,
		"made", rec.Made, "scrubbed", rec.Scrubbed, "took", rec.EndedAt.Sub(rec.StartedAt).Round(time.Millisecond)}
	switch {
	case rec.State == model.ErrandFailed:
		e.opts.Log.Warn("one of memory's errands failed", append(attrs, "detail", rec.Detail)...)
	case rec.Unsent():
		e.opts.Log.Warn("one of memory's errands wasn't sent", append(attrs, "detail", rec.Detail)...)
	default:
		e.opts.Log.Info("one of memory's errands ended", attrs...)
	}
	e.notify()
}

// cutShort is how memory's errand still running as its context ended
// ended: skipped where memory's errands were turned off, else failed as the
// daemon stopped.
func (e *Errands) cutShort() (model.ErrandState, string) {
	if !e.opts.Desk.Errands().Memory {
		return model.ErrandSkipped, "memory's errands were turned off"
	}
	return model.ErrandFailed, whyDaemonStopped
}

// unread is what a handoff reads: the desk's records since the last
// handoff, oldest first, each with its text where a model reads it;
// whether older ones were skipped past the most it reads; and the folders
// a note may name.
type unread struct {
	records []unreadRecord
	skipped bool
	folders []string
	agent   string
}

type unreadRecord struct {
	id   string
	at   time.Time
	text agenttext.Record
	ok   bool
}

// readUnread reads d's records since the last one a handoff read, from the
// end back, handoffInARow packets at most (one for a conversation from
// before memory, its first time), the older skipped.
func (e *Errands) readUnread(ctx context.Context, d DeskNow) (unread, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	most := handoffInARow * handoffPacket
	if d.Row.BeforeMemory && d.Row.HandedID == "" {
		most = handoffPacket
	}
	out := unread{folders: e.opts.Agents.Projects(), agent: d.Agent.ID}
	var newestFirst []unreadRecord
	chars := 0
	before := ""
	for range handoffPages {
		tr, err := e.opts.Agents.Transcript(ctx, d.Agent.ID, model.TranscriptQuery{Before: before, Limit: agenttext.PageRecords})
		if err != nil {
			return unread{}, err
		}
		if tr.Missing {
			break
		}
		for _, r := range slices.Backward(tr.Records) {
			if r.ID == d.Row.HandedID || (d.Row.HandedID == "" && !d.Row.HandedAt.IsZero() && !r.At.After(d.Row.HandedAt)) {
				slices.Reverse(newestFirst)
				out.records = newestFirst
				return out, nil
			}
			text, ok := agenttext.Of(r)
			if ok && chars+len(text.Text) > most && len(newestFirst) > 0 {
				out.skipped = true
				slices.Reverse(newestFirst)
				out.records = newestFirst
				return out, nil
			}
			chars += len(text.Text)
			newestFirst = append(newestFirst, unreadRecord{id: r.ID, at: r.At, text: text, ok: ok})
		}
		if tr.Start == "" {
			break
		}
		before = tr.Start
	}
	slices.Reverse(newestFirst)
	out.records = newestFirst
	return out, nil
}

// handoffPacket is the packet for u's oldest handoffPacket characters: the
// newest lines of your memory, the folders a note may name, then that part
// of the conversation. It returns the last record it reaches, and whether
// more is left after it.
func (e *Errands) handoffPacket(ctx context.Context, u unread) (string, unreadRecord, bool) {
	var b strings.Builder
	b.WriteString("# Your memory's newest lines\n\n")
	if w, err := e.opts.Memory.Wake(ctx, "", memory.Lines, -1); err != nil || len(w.Lines) == 0 {
		b.WriteString("(none)\n")
	} else {
		lines := w.Lines[max(len(w.Lines)-handoffWakeLines, 0):]
		b.WriteString(memory.RenderAll(memory.You, lines))
	}
	b.WriteString("\n# Project folders a note may name\n\n")
	if len(u.folders) == 0 {
		b.WriteString("(none: every note is you)\n")
	}
	for _, f := range u.folders {
		b.WriteString(f + "\n")
	}
	b.WriteString("\n# The conversation since the last handoff, oldest first\n\n")
	if u.skipped {
		b.WriteString("(an older part was skipped: more was left than attn hands off at once)\n")
	}
	left := handoffPacket
	last := u.records[0]
	for i, r := range u.records {
		if r.ok {
			n := len(r.text.Text)
			if n > left && i > 0 {
				return b.String(), last, true
			}
			label := map[string]string{agenttext.KindPrompt: "[person]", agenttext.KindReply: "[you]", agenttext.KindTool: "[tool]"}[r.text.Kind]
			text := memory.Cut(r.text.Text, left)
			b.WriteString(label + " " + strings.ReplaceAll(text, "\n", "\n  ") + "\n")
			left -= min(n, left)
		}
		last = r
	}
	return b.String(), last, false
}

// compact runs one compaction booked to agent: up to compactFull summaries
// due, bottom-up, each parent after its halves; its answer checked line by
// line and written where each summary's generation still holds. A summary
// refused compactRefused times is merged by attn alone.
func (e *Errands) compact(ctx context.Context, run harness.Errands, agent string) {
	nodes, err := e.opts.Memory.opts.Store.DueNodes(ctx, compactFull)
	if err != nil {
		e.opts.Log.Warn("memory's compactor couldn't read the summaries due", "err", err)
		e.backOff(false)
		return
	}
	batch, alone := mergeable(nodes)
	if len(batch)+len(alone) == 0 {
		e.backOff(false)
		return
	}
	rec := e.beginMemory(agent, model.ErrandCompact, model.ErrandDue, run.ErrandModel(compactSize), int64(len(batch)+len(alone)))
	if rec.ID == "" {
		e.backOff(false)
		return
	}
	defer e.endMemory(run, &rec)
	now := e.opts.Now()
	var merges []store.Merge
	for _, n := range alone {
		merges = append(merges, store.Merge{Scope: n.Scope, Node: n.Node, Gen: n.Gen, Text: mergeAlone(n), At: now})
	}
	var refused []store.Merge
	if len(batch) > 0 {
		var ok bool
		ok, merges, refused = e.compactRun(ctx, run, batch, merges, &rec)
		if !ok {
			if !e.heldNow(run) {
				// Else it waits as every errand does, and goes on as they do.
				e.backOff(false)
			}
			if len(merges) == 0 {
				return
			}
		}
	}
	landed, err := e.opts.Memory.opts.Store.Merge(ctx, merges, refused)
	if err != nil {
		rec.State, rec.Detail = model.ErrandFailed, "attn couldn't write its summaries: "+firstLine(err)
		e.backOff(false)
		return
	}
	if rec.State == model.ErrandRunning {
		rec.State = model.ErrandDone
		e.backOff(true)
	}
	rec.Made = landed
	if len(refused) > 0 {
		rec.Detail = fmt.Sprintf("%d of its lines were refused, their summaries left due", len(refused))
	}
}

// compactRun runs the compactor on batch and takes its answer: the lines
// accepted joined to merges, those refused. It reports false, rec saying
// why, where the run gave no answer to take.
func (e *Errands) compactRun(ctx context.Context, run harness.Errands, batch []store.DueNode, merges []store.Merge,
	rec *model.Errand) (bool, []store.Merge, []store.Merge) {
	pkt, scrubbed := compactPacket(batch)
	rec.Scrubbed = scrubbed
	dir, prompt, err := e.opts.Desk.prepareErrand(compactPromptFile, compactPrompt)
	if err != nil {
		rec.State, rec.Detail = model.ErrandFailed, "attn couldn't write its prompt: "+firstLine(err)
		return false, merges, nil
	}
	res, err := run.Errand(ctx, harness.ErrandSpec{
		Dir: dir, Prompt: prompt, Schema: []byte(compactSchema), Packet: []byte(pkt),
		Size: compactSize, MaxTurns: compactMaxTurns, MaxBudgetUSD: compactBudgetUSD, Timeout: runTimeout(),
	})
	if !e.took(ctx, run, rec, res, err) {
		return false, merges, nil
	}
	lines, err := compactPolicy(res.Output, batch)
	if err != nil {
		// An answer refused whole writes nothing, nor counts against its
		// summaries: only a line refused in an answer taken does.
		rec.State, rec.Detail = model.ErrandFailed, firstLine(err)
		return false, merges, nil
	}
	var refused []store.Merge
	now := e.opts.Now()
	// A summary with no model counts as merged by attn alone.
	by := cmp.Or(rec.Model, e.opts.Desk.Harness())
	for i, n := range batch {
		text, ok := lines[i]
		if !ok {
			refused = append(refused, store.Merge{Scope: n.Scope, Node: n.Node, Gen: n.Gen})
			continue
		}
		merges = append(merges, store.Merge{Scope: n.Scope, Node: n.Node, Gen: n.Gen, Text: text, Model: by, At: now})
	}
	return true, merges, refused
}

// backOff spaces the next compaction after a failure, doubling to
// compactBackoffMost; a success resets it.
func (e *Errands) backOff(ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ok {
		e.compactStep, e.compactAfter = 0, time.Time{}
		return
	}
	e.compactStep = min(cmp.Or(e.compactStep*2, compactBackoff), compactBackoffMost)
	e.compactAfter = e.opts.Now().Add(e.compactStep)
}

// mergeable splits nodes due into those the compactor merges in one
// answer (each parent after its halves, a half due only where it is in the
// same answer) and those attn merges alone: refused compactRefused times,
// or over two forgotten halves.
func mergeable(nodes []store.DueNode) (batch, alone []store.DueNode) {
	in := map[string]bool{}
	key := func(s memory.Scope, n memory.Node) string { return string(s) + " " + n.String() }
	for _, n := range nodes {
		a, b := n.Children[0], n.Children[1]
		switch {
		case a.Forgotten && b.Forgotten, n.Refused >= compactRefused && a.Merged && b.Merged:
			// Written beside the answer, so a parent over it waits for the next.
			alone = append(alone, n)
		case (a.Merged || in[key(n.Scope, a.Node)]) && (b.Merged || in[key(n.Scope, b.Node)]):
			batch = append(batch, n)
			in[key(n.Scope, n.Node)] = true
		}
	}
	return batch, alone
}

// mergeAlone is attn's own line for n: (forgotten) over two forgotten
// halves, else each half's line cut to fit, joined by " · ".
func mergeAlone(n store.DueNode) string {
	a, b := n.Children[0], n.Children[1]
	if a.Forgotten && b.Forgotten {
		return memory.Forgotten
	}
	half := (memory.MaxText - len(" · ")) / 2
	return memory.Cut(memory.Cut(a.Text, half)+" · "+memory.Cut(b.Text, half), memory.MaxText)
}
