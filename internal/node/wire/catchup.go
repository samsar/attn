package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Catch-up on a node that keeps a log (node.Logged): on connect a Remote
// reads where the control plane stands in the log. Whenever a snapshot is
// past the records it holds, it reads the log up to that snapshot a page
// at a time, folds each record onto the view (the first page's view is the
// base) and queues it for the control plane (node.HostLogs), at most a
// page ahead. A snapshot is shown only once every record before it is
// taken, so the host's agents stay offline until its catch-up is
// committed. The control plane's commits are acked to the node.

const (
	// ackEvery is the minimum time between acks, except the one that ends
	// a catch-up.
	ackEvery = time.Second
	// maxRefusals is how many times the control plane may fail to commit
	// a record before it is passed over as a gap.
	maxRefusals = 3
)

// logs is a Remote's catch-up state for one connection.
type logs struct {
	// on: the node keeps a log, per its handshake. node is its id, epoch
	// the epoch being read.
	on          bool
	node, epoch string
	// view is the node's runs folded through record folded, the last read;
	// handled is the last record the control plane took or passed over.
	view            node.View
	folded, handled uint64
	// queue holds records read but not yet taken, oldest first; refusals
	// counts failed commits of the first. passedFrom..passedTo is the
	// latest run of passed-over records with none taken since, and passing
	// is the gap that reports it.
	queue                []node.HostRecord
	refusals             int
	passedFrom, passedTo uint64
	passing              *model.HostGap
	// needView: the next page must carry the view (the first page, or
	// after an unreadable record). base: that view is at the committed
	// position and becomes the control plane's base. fresh: the node is new
	// to this Mac, so its view is only a base to fold onto. handView: the
	// view is handed over as a record (after an unreadable one).
	needView, base, fresh, handView bool
	// rewound: the node's log is behind the committed position in its
	// epoch, so the next record handed replaces it (HostRecord.Rewound).
	rewound bool
	// shown is what the control plane sees of the host: the last snapshot
	// at the last record it took or, until there is one, the last shown,
	// moved to that record's view; shownRead is when that snapshot was
	// read. caughtUp: one has been shown on this connection; took counts
	// records taken before then, tookFrom to tookTo.
	shown            *node.Snapshot
	shownRead        time.Time
	caughtUp         bool
	took             int
	tookFrom, tookTo time.Time
	// ackWant is the record last committed, acked the last acknowledged
	// (at lastAck); ackNow sends the next ack at once.
	ackWant, acked uint64
	lastAck        time.Time
	ackNow         bool
}

// beginLog sets where to read hello's node's log from as the stream opens:
// after the committed record, in its epoch (a node in a new epoch answers
// from its start, with a gap). A node new to this Mac (no position, or
// another node's) is read from its present, adopting what runs now. A log
// behind the committed record in its epoch has lost records (say, a
// restored disk): it is read from its present as a gap, and its view
// replaces the committed position, which the control plane otherwise
// never moves back.
func (r *Remote) beginLog(ctx context.Context, hello Hello) error {
	var (
		ls  logs
		gap *node.Gap
	)
	if hello.Log != nil {
		ls = logs{on: true, node: hello.Info.ID, epoch: hello.Log.Epoch, needView: true}
		pos, known, err := r.position(ctx)
		if err != nil {
			return fmt.Errorf("read where attn stands in %s's log: %w", r.opts.Name, err)
		}
		switch {
		case !known || pos.Node != hello.Info.ID:
			if known {
				r.log.Info("the host's node has a new id: its log is read from its present", "was", pos.Node, "node", hello.Info.ID)
			}
			ls.folded, ls.handled, ls.fresh = hello.Log.Last, hello.Log.Last, true
		case pos.Epoch == hello.Log.Epoch && pos.Seq > hello.Log.Last:
			ls.folded, ls.handled, ls.fresh, ls.rewound = hello.Log.Last, hello.Log.Last, true, true
			gap = &node.Gap{From: pos.At, Why: fmt.Sprintf("the node's log went back from record %d to %d: it is read from its present", pos.Seq, hello.Log.Last)}
		default:
			ls.epoch, ls.folded, ls.handled, ls.base = pos.Epoch, pos.Seq, pos.Seq, pos.Epoch == hello.Log.Epoch
		}
	}
	r.mu.Lock()
	r.logs = ls
	if gap != nil {
		r.noteGap(*gap)
	}
	r.mu.Unlock()
	return nil
}

// position returns where the control plane stands in the host's log, and
// whether it knows.
func (r *Remote) position(ctx context.Context) (node.Position, bool, error) {
	if r.opts.Positions == nil {
		return node.Position{}, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	return r.opts.Positions.Position(ctx, r.opts.Name)
}

// catchUp reads a log page when one is due: the first, which carries the
// view, then more while the last snapshot is past the records read and the
// queue is empty. It never reads past that snapshot, so the snapshot shown
// after the records is never behind them.
func (r *Remote) catchUp(ctx context.Context, conn *Conn) error {
	r.mu.Lock()
	ls := &r.logs
	at := r.snap.Log
	from := ls.folded
	if at.Epoch != ls.epoch {
		from = 0
	}
	if r.conn != conn || !ls.on || len(ls.queue) > 0 || (!ls.needView && from >= at.Seq) {
		r.mu.Unlock()
		return nil
	}
	q := node.LogQuery{Epoch: ls.epoch, After: ls.folded, View: ls.needView}
	if at.Seq > from {
		q.Limit = int(min(at.Seq-from, maxLogPage))
	}
	r.mu.Unlock()
	rctx, cancel := context.WithTimeout(ctx, callWait)
	page, _, err := conn.ReadLog(rctx, q)
	cancel()
	if err != nil {
		return err
	}
	r.mu.Lock()
	if r.conn != conn {
		r.mu.Unlock()
		return nil
	}
	if err := r.takePage(page, q.Limit); err != nil {
		r.mu.Unlock()
		return err
	}
	r.updateShown()
	r.mu.Unlock()
	signal(r.changed)
	return nil
}

// takePage folds page into the view and queues its records, preceded by
// the page's view when that must be handed over: as the base at the
// committed position, past that position, after a rewind, or after an
// unreadable record. An unreadable record is passed over at once as a gap,
// and the next page asks for the view after it. A page that names more
// than limit records, or more than maxRuns runs or exits in a view or
// record, is refused with ErrTooLarge before its runs are folded; one whose
// queued run and exit copies would pass maxQueuedRuns stops after the
// records that fit, and the next read resumes after the last one taken.
// Callers hold mu.
func (r *Remote) takePage(page node.Page, limit int) error {
	if len(page.Records) > limit {
		return fmt.Errorf("%w: its log page holds %d records, more than the %d asked for", ErrTooLarge, len(page.Records), limit)
	}
	if page.View != nil && (len(page.View.Runs) > maxRuns || len(page.View.Exits) > maxRuns) {
		return fmt.Errorf("%w: its log view names %d runs and %d exits, over %d", ErrTooLarge, len(page.View.Runs), len(page.View.Exits), maxRuns)
	}
	ls := &r.logs
	if page.Epoch != ls.epoch {
		ls.epoch, ls.view, ls.folded, ls.handled, ls.base = page.Epoch, node.View{}, 0, 0, false
		ls.ackWant, ls.acked = 0, 0
	}
	if page.Gap != nil {
		r.noteGap(*page.Gap)
	}
	queued := 0
	if v := page.View; v != nil {
		held := false
		switch {
		case ls.base && v.Seq == ls.folded:
			r.hold(r.hostRecord(*v, nil, true))
			held = true
		case ls.handView || ls.rewound || (v.Seq > ls.folded && !ls.fresh):
			r.hold(r.hostRecord(*v, nil, false))
			held = true
		case ls.fresh:
			ls.handled = v.Seq
		}
		if held {
			queued += len(v.Runs) + len(v.Exits)
		}
		ls.view, ls.folded = *v, v.Seq
	}
	ls.needView, ls.base, ls.fresh, ls.handView = false, false, false, false
	for _, raw := range page.Records {
		want := ls.folded + 1
		var rec node.Record
		if err := json.Unmarshal(raw, &rec); err != nil || rec.Seq != want {
			r.noteGap(node.Gap{Records: 1, Why: fmt.Sprintf("record %d of its log couldn't be read", want)})
			ls.folded, ls.needView, ls.handView = want, true, true
			return nil //nolint:nilerr // an unreadable record is a gap the next page asks past, not a failed call
		}
		if len(rec.Runs) > maxRuns || len(rec.Exits) > maxRuns {
			return fmt.Errorf("%w: a log record names %d runs and %d exits, over %d", ErrTooLarge, len(rec.Runs), len(rec.Exits), maxRuns)
		}
		if rec.Gap != nil {
			r.noteGap(*rec.Gap)
		}
		next := ls.view.Fold(rec)
		if len(next.Runs) > maxRuns || len(next.Exits) > maxRuns {
			return fmt.Errorf("%w: its log view names %d runs and %d exits, over %d", ErrTooLarge, len(next.Runs), len(next.Exits), maxRuns)
		}
		// Each queued record carries the whole view, so the page's memory is
		// its records times the view each one holds. A legitimate page that
		// would pass the cap stops here; the next read resumes after the last
		// record taken, rather than refusing the host for good.
		if queued+len(next.Runs)+len(next.Exits)+len(rec.Exits) > maxQueuedRuns {
			return nil
		}
		ls.view, ls.folded = next, rec.Seq
		queued += len(next.Runs) + len(next.Exits) + len(rec.Exits)
		r.hold(r.hostRecord(next, rec.Exits, false))
	}
	return nil
}

// hold queues rec; the first record after a rewind is marked to replace
// the committed position. Callers hold mu.
func (r *Remote) hold(rec node.HostRecord) {
	ls := &r.logs
	if ls.rewound && !rec.Base {
		rec.Rewound, ls.rewound = true, false
	}
	ls.queue = append(ls.queue, rec)
}

// hostRecord turns v, the view after a record, into a HostRecord with the
// exits of that record's runs, dated by the node's clock less the skew
// measured at the last snapshot. Callers hold mu.
func (r *Remote) hostRecord(v node.View, exits map[string]model.Exit, base bool) node.HostRecord {
	all := maps.Clone(v.Exits)
	if all == nil {
		all = map[string]model.Exit{}
	}
	maps.Copy(all, exits)
	return node.HostRecord{
		Position: node.Position{Node: r.logs.node, Epoch: r.logs.epoch, Seq: v.Seq, At: v.At.Add(-r.skew)},
		Base:     base, Runs: v.Runs, Exits: all, StaleIn: v.Unseen,
	}
}

// updateShown shows the last snapshot once it is at the last record taken
// and nothing is queued; the first time on a connection, the host has
// caught up. Callers hold mu.
func (r *Remote) updateShown() {
	ls := &r.logs
	if !ls.on || r.conn == nil || len(ls.queue) > 0 || r.snap.Log.Epoch != ls.epoch || r.snap.Log.Seq != ls.handled {
		return
	}
	snap := r.snap
	ls.shown, ls.shownRead = &snap, r.snapRead
	r.snapGen++
	if !ls.caughtUp {
		ls.caughtUp, ls.ackNow = true, true
		r.log.Info("host caught up", "records", ls.took, "from", ls.tookFrom, "to", ls.tookTo)
	}
}

// noteGap records g as the host's last gap and logs it. Callers hold mu.
func (r *Remote) noteGap(g node.Gap) {
	gap := model.HostGap{From: g.From, To: g.To, Records: g.Records, Why: textutil.Clean(g.Why, maxWhyRunes)}
	r.gap = &gap
	r.log.Warn("a gap in what attn read of the host's log: it takes the view after it", "records", gap.Records, "from", gap.From,
		"to", gap.To, "why", gap.Why)
}

// Shown returns the host as the control plane should see it and, while
// it answers, a snapshot whose earlier records the control plane has all
// taken (for a node with no log, the latest), with when it was read. While
// a reconnected stream catches up, the host reads as not answering.
func (r *Remote) Shown() (node.Host, node.Snapshot) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := node.Host{Name: r.opts.Name, Since: r.since, Why: r.why}
	var snap node.Snapshot
	switch {
	case r.conn == nil:
		return h, snap
	case !r.logs.on:
		snap, h.ReadAt = r.snap, r.snapRead
	case r.logs.shown == nil:
		h.Since, h.Why = r.heldSince, "catching up on what its node logged meanwhile"
		return h, snap
	default:
		snap, h.ReadAt = *r.logs.shown, r.logs.shownRead
		h.Log = snap.Log
	}
	h.Answering, h.Why = true, ""
	h.Stale, h.StaleIn = node.Stale(snap.Health), node.StaleIn(snap.Health)
	h.Harnesses, h.Queues, h.Replying = r.hello.Info.HarnessIDs(), r.hello.Info.Queues(), r.hello.Info.Replying()
	h.Hooked, h.Unhooked = r.snap.Health.HookedIn(), r.snap.Health.Unhooked()
	return h, copied(snap)
}

// Pending returns the records read but not yet taken, oldest first, with
// runs named as the node names them.
func (r *Remote) Pending() []node.HostRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.logs.queue)
}

// Took reports that the control plane committed record seq, or passed it
// over as one it had. The next page is read once the queue is empty.
func (r *Remote) Took(seq uint64) {
	r.mu.Lock()
	ls := &r.logs
	if len(ls.queue) == 0 || ls.queue[0].Position.Seq != seq {
		r.mu.Unlock()
		return
	}
	if rec := ls.queue[0]; !rec.Base && !ls.caughtUp {
		if ls.took == 0 {
			ls.tookFrom = rec.Position.At
		}
		ls.took, ls.tookTo = ls.took+1, rec.Position.At
	}
	r.pop()
	r.endPassed()
	empty := len(ls.queue) == 0
	r.mu.Unlock()
	if empty {
		signal(r.catch)
	}
}

// Refused reports that the control plane couldn't commit record seq. A
// record refused as invalid (node.ErrBadRecord) is passed over as a gap at
// once, any other after maxRefusals failures, and the catch-up goes on.
func (r *Remote) Refused(seq uint64, err error) {
	r.mu.Lock()
	ls := &r.logs
	if len(ls.queue) == 0 || ls.queue[0].Position.Seq != seq {
		r.mu.Unlock()
		return
	}
	ls.refusals++
	if refusals := ls.refusals; !errors.Is(err, node.ErrBadRecord) && refusals < maxRefusals {
		r.mu.Unlock()
		r.log.Debug("attn couldn't commit a record of the host's: it tries again at the next snapshot", "seq", seq, "refusals", refusals, "err", err)
		return
	}
	r.passOver(r.pop(), err)
	r.mu.Unlock()
	signal(r.changed)
	signal(r.catch)
}

// passOver records rec, passed over because of err, in the host's gap. A
// record right after the last one passed over extends that gap, so a
// catch-up while attn.db fails logs twice (as the run begins, and as it
// ends in endPassed), not once per record. Callers hold mu.
func (r *Remote) passOver(rec node.HostRecord, err error) {
	ls, seq := &r.logs, rec.Position.Seq
	if ls.passing != nil && ls.passing == r.gap && seq == ls.passedTo+1 {
		ls.passedTo, r.gap.To, r.gap.Records = seq, rec.Position.At, r.gap.Records+1
		return
	}
	r.endPassed()
	r.noteGap(node.Gap{From: rec.Position.At, To: rec.Position.At, Records: 1, Why: "a record attn couldn't commit: " + err.Error()})
	ls.passedFrom, ls.passedTo, ls.passing = seq, seq, r.gap
}

// endPassed logs how many records the latest passed-over run held, as it
// ends with a record taken or the stream dropped. Callers hold mu.
func (r *Remote) endPassed() {
	ls := &r.logs
	if ls.passing == nil {
		return
	}
	if ls.passedTo > ls.passedFrom {
		r.log.Warn("attn passed over records of the host's log it couldn't commit", "records", ls.passedTo-ls.passedFrom+1,
			"from", ls.passedFrom, "to", ls.passedTo)
	}
	ls.passedFrom, ls.passedTo, ls.passing = 0, 0, nil
}

// pop drops the first queued record, taken or passed over. A host already
// shown is then shown at that record's view until a snapshot at the last
// record taken arrives: the last snapshot may be past it (the node logged
// again), and the one shown before would undo what the control plane just
// took. Callers hold mu.
func (r *Remote) pop() node.HostRecord {
	ls := &r.logs
	rec := ls.queue[0]
	ls.queue[0] = node.HostRecord{}
	ls.queue, ls.refusals = ls.queue[1:], 0
	if len(ls.queue) == 0 {
		ls.queue = nil
	}
	ls.handled = max(ls.handled, rec.Position.Seq)
	if ls.shown != nil && !rec.Base && rec.Position.Seq > ls.shown.Log.Seq {
		snap := *ls.shown
		snap.Runs, snap.Exits, snap.Log = rec.Runs, rec.Exits, rec.Position
		ls.shown = &snap
		r.snapGen++
	}
	r.updateShown()
	return rec
}

// Committed reports where the control plane stands in the host's log, to
// be acked to the node at most once per ackEvery. Only a position this
// connection has handled is acked: before the first page the epoch may
// still be the committed one, which the node may have since restarted;
// and a rewound log is acked only once its present replaces the position.
func (r *Remote) Committed(pos node.Position) {
	r.mu.Lock()
	ls := &r.logs
	due := ls.on && !ls.needView && r.conn != nil && pos.Node == ls.node && pos.Epoch == ls.epoch && pos.Seq > ls.ackWant &&
		pos.Seq <= ls.handled
	if due {
		ls.ackWant = pos.Seq
	}
	r.mu.Unlock()
	if due {
		signal(r.ackDue)
	}
}

// acknowledge acks what the control plane committed, or, if the last ack
// was under ackEvery ago, resets timer for when it is due. If the node
// refuses because it follows another attn, the stream ends with an error
// saying how to release the node.
func (r *Remote) acknowledge(ctx context.Context, conn *Conn, timer *time.Timer) error {
	r.mu.Lock()
	ls := r.logs
	if r.conn != conn || !ls.on || ls.ackWant <= ls.acked {
		r.mu.Unlock()
		return nil
	}
	if wait := ackEvery - time.Since(ls.lastAck); !ls.ackNow && wait > 0 {
		r.mu.Unlock()
		timer.Reset(wait)
		return nil
	}
	a := node.Ack{By: r.opts.Attn, Epoch: ls.epoch, Seq: ls.ackWant}
	r.mu.Unlock()
	actx, cancel := context.WithTimeout(ctx, callWait)
	err := conn.Ack(actx, a)
	cancel()
	switch {
	case errors.Is(err, node.ErrFollowed):
		return r.followed(ctx, conn)
	case errors.Is(err, node.ErrBadPosition):
		r.log.Warn("the host's node refused an acknowledgement of its log", "seq", a.Seq, "err", err)
		return nil
	case err != nil:
		return err
	}
	r.mu.Lock()
	if r.conn == conn {
		r.logs.acked, r.logs.lastAck, r.logs.ackNow = a.Seq, time.Now(), false
	}
	r.mu.Unlock()
	return nil
}

// followed returns the error for a node whose log follows another attn,
// named by the node's current handshake.
func (r *Remote) followed(ctx context.Context, conn *Conn) error {
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	attn := "another"
	if h, err := conn.Hello(ctx); err == nil && h.Log != nil {
		attn = h.Log.Follows
	}
	return r.followedBy(attn)
}

// LogInfo returns where the node's log stands per its current handshake,
// or its last one when the host doesn't answer. A Remote forwards the log
// of the node it reaches (node.Logged).
func (r *Remote) LogInfo() node.LogInfo {
	r.mu.Lock()
	conn, hello := r.conn, r.hello
	r.mu.Unlock()
	if conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), callWait)
		defer cancel()
		if h, err := conn.Hello(ctx); err == nil && h.Log != nil {
			return *cleaned(h).Log
		}
	}
	if hello == nil || hello.Log == nil {
		return node.LogInfo{}
	}
	return *hello.Log
}

func (r *Remote) ReadLog(ctx context.Context, q node.LogQuery) (node.Page, error) {
	conn, err := r.current()
	if err != nil {
		return node.Page{}, err
	}
	page, _, err := conn.ReadLog(ctx, q)
	return page, err
}

func (r *Remote) Ack(ctx context.Context, a node.Ack) error {
	conn, err := r.current()
	if err != nil {
		return err
	}
	return conn.Ack(ctx, a)
}

var _ node.Logged = (*Remote)(nil)
