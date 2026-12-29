// Package nodelog is a served node's log: a node.Node wrapping the node a
// home serves, which keeps on disk a record of each change it observes,
// numbered (node, epoch, seq). The control plane on the Mac reads after the
// last record it committed and acknowledges as it commits, so what a host's
// runs did while its stream was down reaches the board exactly once.
//
// It records views of runs, not hook events: the Mac derives every event
// from a view, and hooks are merged with polling on the node. A record is
// made when a run appears or goes, gains an exit, or changes in a field the
// Mac derives events or intents from (Changed); other changes wait for the
// next record or the snapshot. Only non-stale views are logged, each
// harness's alone (node.StaleIn), so a stale spell writes nothing and the
// change across it is logged once. A run from before the node began that its
// harness may only not have been able to see since (node.Snapshot's Unseen)
// isn't logged as gone.
//
// The daemon's own node keeps no log: it has no stream to drop.
package nodelog

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Defaults for Options, and page bounds.
const (
	// defaultSegmentSize is how large a segment grows before the next
	// begins; segments fold into the base whole.
	defaultSegmentSize = 1 << 20
	// defaultCap is how much unacknowledged log is kept; past it the oldest
	// segments are folded anyway and the base records the gap. That is
	// roughly ten thousand records, days of a busy host.
	defaultCap = 16 << 20
	// maxPage caps a page's records and maxPageBytes their size, small
	// enough to cross a slow link (an exec: running ssh) well within the
	// Mac's page timeout: about twenty whole views of a busy host.
	maxPage      = 500
	maxPageBytes = 256 << 10
	// maxWhyRunes caps a gap's reason text.
	maxWhyRunes = 200
)

var (
	// epochShape is an epoch: 8 hex characters, minted with a log.
	epochShape = regexp.MustCompile(`^[0-9a-f]{8}$`)
	// attnShape is an acknowledging attn's id: "c-" and 12 hex characters.
	attnShape = regexp.MustCompile(`^c-[0-9a-f]{12}$`)
)

func validEpoch(e string) bool { return epochShape.MatchString(e) }

// Options are where a Log keeps its records, and how much.
type Options struct {
	// Dir is the log's directory (<home>/node/log), created 0700; Node is
	// the logged node's id.
	Dir  string
	Node string
	Log  *slog.Logger
	// SegmentSize and Cap default to 1 MiB and 16 MiB.
	SegmentSize, Cap int64
}

// Log is a logged node: the wrapped node's methods plus node.Logged. It is
// the only reader of the wrapped node's Changed and signals its own once an
// observation is logged. Run runs both; every other method is safe for
// concurrent use.
type Log struct {
	node.Node
	opts    Options
	log     *slog.Logger
	changed chan struct{} // cap 1, signalled once an observation is logged

	// writeMu serializes writers, disk I/O (file, segs, writeJSON, os.Remove),
	// and follow/Snapshot/Ack/Close. mu guards the in-memory log state read by
	// LogInfo and ReadLog so readers never block on fsync or compaction.
	// Lock order is strictly writeMu -> mu.
	writeMu sync.Mutex
	mu      sync.RWMutex
	meta    Meta
	base    base
	segs    []segment
	entries []entry  // the records kept, after the base's, oldest first
	file    *os.File // the last segment, open to append
	// view is the runs as of the last record; acked is the last
	// acknowledged seq.
	view  node.View
	acked uint64
	// unshown is the runs of view, by key, from before the log was opened that
	// the node hasn't shown since.
	unshown map[string]bool
	// failing is set while writes fail: when the first failed, and why.
	failing *failure
	// lastSnap and signalledSeq track what follow last signalled on changed,
	// so follow stays silent only when neither the log sequence nor the
	// semantic snapshot changed.
	lastSnap     node.Snapshot
	hasSnap      bool
	signalledSeq uint64
}

type failure struct {
	since time.Time
	why   string
}

// Open opens the log in opts.Dir for n, continuing its epoch and seq when
// the log is n's and readable (a crash-truncated last line is cut off).
// Otherwise it moves the log aside (log.broken-<time>, with a warning) and
// begins a new epoch. A read error (disk, permission) fails Open and leaves
// the log as it is, rather than lose unacknowledged records.
func Open(n node.Node, opts Options) (*Log, error) {
	if opts.SegmentSize == 0 {
		opts.SegmentSize = defaultSegmentSize
	}
	if opts.Cap == 0 {
		opts.Cap = defaultCap
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	l := &Log{Node: n, opts: opts, log: opts.Log, changed: make(chan struct{}, 1)}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("make the node's log: %w", err)
	}
	s, err := load(opts.Dir, opts.Node)
	if errors.Is(err, fs.ErrNotExist) {
		err = emptyOrBroken(opts.Dir)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		s, err = begin(opts.Dir, opts.Node)
	case errors.Is(err, errBroken):
		s, err = l.beginAnew(err)
	case err != nil:
		return nil, fmt.Errorf("open the node's log, kept as it is: %w", err)
	}
	if err != nil {
		return nil, err
	}
	l.meta, l.base, l.segs, l.entries, l.acked = s.meta, s.base, s.segs, s.entries, s.base.View.Seq
	l.view = s.base.View
	for _, e := range s.entries {
		l.view = l.view.Fold(e.rec)
	}
	l.unshown = make(map[string]bool, len(l.view.Runs))
	for _, r := range l.view.Runs {
		l.unshown[r.Key] = true
	}
	if err := l.openSegment(); err != nil {
		return nil, err
	}
	l.log.Info("the node's log is open", "epoch", l.meta.Epoch, "last", l.view.Seq, "kept", len(l.entries), "follows", l.meta.Follows)
	return l, nil
}

// emptyOrBroken is fs.ErrNotExist for an empty log directory, where a log
// may begin, and errBroken for one with files but no log.json.
func emptyOrBroken(dir string) error {
	names, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read the node's log: %w", err)
	}
	if len(names) > 0 {
		return fmt.Errorf("%w: it holds files but no %s", errBroken, metaFile)
	}
	return fs.ErrNotExist
}

// beginAnew moves the unreadable log aside, logging broken, and begins a
// new epoch in its place.
func (l *Log) beginAnew(broken error) (stored, error) {
	aside, err := moveAside(l.opts.Dir, time.Now())
	if err != nil {
		return stored{}, err
	}
	l.log.Warn("the node's log couldn't be read: moved aside, and a new epoch begun", "aside", filepath.Base(aside), "err", broken)
	if err := os.MkdirAll(l.opts.Dir, 0o700); err != nil {
		return stored{}, fmt.Errorf("make the node's log: %w", err)
	}
	return begin(l.opts.Dir, l.opts.Node)
}

// begin starts a new epoch at seq 1 in dir, an empty directory.
func begin(dir, nodeID string) (stored, error) {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return stored{}, fmt.Errorf("mint the log's epoch: %w", err)
	}
	m := Meta{Format: format, Node: nodeID, Epoch: hex.EncodeToString(raw), Began: time.Now().Round(0)}
	if err := writeJSON(filepath.Join(dir, metaFile), m); err != nil {
		return stored{}, fmt.Errorf("begin the node's log: %w", err)
	}
	return stored{meta: m}, nil
}

// Close closes the log's files. The log is unusable after.
func (l *Log) Close() error {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	return l.closeSegment()
}

// Changed is signalled once each of the node's observations is logged.
func (l *Log) Changed() <-chan struct{} { return l.changed }

// Run runs the node, logging each observation, until ctx ends or the node
// stops.
func (l *Log) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var following sync.WaitGroup
	following.Go(func() { l.follow(ctx) })
	err := l.Node.Run(ctx)
	stop()
	following.Wait()
	return err
}

// follow logs the node's view on each Changed signal and signals the log's own
// only when a record was written or the semantic snapshot changed, until ctx ends.
func (l *Log) follow(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.Node.Changed():
			l.writeMu.Lock()
			snap := l.Node.Snapshot()
			wrote := l.take(snap)
			l.mu.RLock()
			seq := l.view.Seq
			l.mu.RUnlock()
			notify := wrote || seq != l.signalledSeq || !l.hasSnap || !node.SameSnapshot(l.lastSnap, snap)
			if notify {
				l.lastSnap, l.hasSnap, l.signalledSeq = snap, true, seq
			}
			l.writeMu.Unlock()
			if notify {
				signal(l.changed)
			}
		}
	}
}

// Snapshot logs the node's view first, so the position it reports (Log)
// matches the view it returns and is never behind it.
func (l *Log) Snapshot() node.Snapshot {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	snap := l.Node.Snapshot()
	l.take(snap)
	l.mu.RLock()
	snap.Unseen = l.unseen(snap)
	snap.Log = node.Position{Node: l.opts.Node, Epoch: l.meta.Epoch, Seq: l.view.Seq, At: l.view.At}
	l.mu.RUnlock()
	return snap
}

// take logs snap's view as a record when it isn't stale and differs in a
// field records are made for. The runs of a harness whose own view is stale
// stay as last logged. A failed write is warned about once and
// retried at the next change while the node keeps serving; the record that
// finally lands carries the gap. Callers hold writeMu.
func (l *Log) take(snap node.Snapshot) bool {
	for _, r := range snap.Runs {
		delete(l.unshown, r.Key)
	}
	if node.Stale(snap.Health) {
		return false
	}
	l.mu.RLock()
	rec, changed := diff(l.view, snap, node.StaleIn(snap.Health), l.unseen(snap))
	nextSeq := l.view.Seq + 1
	l.mu.RUnlock()
	if !changed {
		return false
	}
	now := time.Now().Round(0)
	rec.Seq, rec.At = nextSeq, now
	if l.failing != nil {
		rec.Gap = &node.Gap{From: l.failing.since, To: now, Why: "the node couldn't write its log: " + l.failing.why}
	}
	raw, err := l.write(rec)
	if err != nil {
		if l.failing == nil {
			l.failing = &failure{since: now, why: textutil.Clean(err.Error(), maxWhyRunes)}
			l.log.Warn("the node couldn't write its log: it serves on, and tries again at its next change", "err", err)
		}
		return false
	}
	if l.failing != nil {
		l.log.Info("the node's log is written again", "since", l.failing.since)
		l.failing = nil
	}
	l.mu.Lock()
	l.entries = append(l.entries, entry{rec: rec, raw: raw})
	l.view = l.view.Fold(rec)
	l.mu.Unlock()
	l.retain()
	return true
}

// unseen is the runs, by key, that snap lacks and that haven't ended by that
// (node.Snapshot's Unseen): the node has yet to show them, their harness has
// some it can't see, no exit is known of them, and none goes on as another run.
// Callers hold mu.
func (l *Log) unseen(snap node.Snapshot) []string {
	var keys []string
	for _, r := range l.view.Runs {
		if l.unshown[r.Key] && snap.Health.Harness(r.Harness).Unseen && cmp.Or(snap.Exits[r.Key], l.view.Exits[r.Key]) == "" &&
			!slices.ContainsFunc(snap.Runs, func(now node.Run) bool { return goesOnAs(r, now) }) {
			keys = append(keys, r.Key)
		}
	}
	return keys
}

// goesOnAs reports whether was goes on as now: its conversation, or its place
// in attn's tmux, is now's.
func goesOnAs(was, now node.Run) bool {
	session, id := was.Conversation.SessionID, was.RunID
	return session != "" && session == now.Conversation.SessionID || id != "" && id == now.RunID
}

// diff is the record that takes view to snap's: each run that appeared,
// changed (Changed) or gained an exit, whole but without its permission
// request (lessWants); each run that went; and their exits. The runs of the
// harnesses in stale neither changed nor went, and one stale ever since the
// log began is unseen, until a record says it no longer is; nor did the runs in
// held (Log.unseen) go. changed is false when there is nothing to record.
func diff(view node.View, snap node.Snapshot, stale, held []string) (rec node.Record, changed bool) {
	was := make(map[string]node.Run, len(view.Runs))
	for _, r := range view.Runs {
		was[r.Key] = r
	}
	exits := map[string]model.Exit{}
	live := make(map[string]bool, len(snap.Runs))
	for _, r := range snap.Runs {
		live[r.Key] = true
		if slices.Contains(stale, r.Harness) {
			continue
		}
		r = lessWants(r)
		exit := snap.Exits[r.Key]
		old, known := was[r.Key]
		if known && !Changed(old, r) && (exit == "" || exit == view.Exits[r.Key]) {
			continue
		}
		rec.Runs = append(rec.Runs, r)
		if exit != "" {
			exits[r.Key] = exit
		}
	}
	for _, r := range view.Runs {
		if live[r.Key] || slices.Contains(stale, r.Harness) || slices.Contains(held, r.Key) {
			continue
		}
		rec.Gone = append(rec.Gone, r.Key)
		// A restarted node may have lost the exit its hooks reported; the
		// log kept it.
		if exit := cmp.Or(snap.Exits[r.Key], view.Exits[r.Key]); exit != "" {
			exits[r.Key] = exit
		}
	}
	slices.SortFunc(rec.Runs, func(a, b node.Run) int { return strings.Compare(a.Key, b.Key) })
	if len(exits) > 0 {
		rec.Exits = exits
	}
	rec.Unseen = stale
	if view.Seq > 0 {
		rec.Unseen = slices.DeleteFunc(slices.Clone(view.Unseen), func(id string) bool { return !slices.Contains(stale, id) })
	}
	return rec, len(rec.Runs) > 0 || len(rec.Gone) > 0 || len(rec.Unseen) < len(view.Unseen)
}

// lessWants strips r's permission request before it goes to disk, since a
// command can carry a token. Detail repeats it after the first ": "
// (`approve Bash: <command>`, `question: <question>`), so only the part
// before is kept. The snapshot still carries it whole.
func lessWants(r node.Run) node.Run {
	if r.Pending.Wants != "" {
		r.Pending.Wants = ""
		r.Detail, _, _ = strings.Cut(r.Detail, ": ")
	}
	return r
}

// Changed reports whether now differs from was in a field the control plane
// derives events or intents from: activity, reason, Background, newest turn,
// session, pane, or StartedBy. Other changes (title, context, detail, work, model)
// wait for the next record or the snapshot.
func Changed(was, now node.Run) bool {
	return was.Activity != now.Activity || was.Because != now.Because || was.Background != now.Background || !was.TurnAt.Equal(now.TurnAt) ||
		was.Conversation.SessionID != now.Conversation.SessionID || was.Pane.Key != now.Pane.Key || was.StartedBy != now.StartedBy
}

// retain folds fully acknowledged segments (never the last) into the base,
// and, while unacknowledged size exceeds the cap, the oldest anyway,
// recording the gap. A failed fold is warned about and retried at the next
// record. Callers hold writeMu.
func (l *Log) retain() {
	for len(l.segs) > 1 {
		seg := l.segs[0]
		l.mu.RLock()
		acked := l.acked
		l.mu.RUnlock()
		lost := seg.last > acked
		if lost && l.unacked(acked) <= l.opts.Cap {
			return
		}
		if err := l.fold(seg, lost, acked); err != nil {
			l.log.Warn("the node couldn't fold its log's oldest records into its base; it tries again at its next record", "err", err)
			return
		}
	}
}

// unacked is the size of segments holding unacknowledged records. Callers
// hold writeMu.
func (l *Log) unacked(acked uint64) int64 {
	var n int64
	for _, s := range l.segs {
		if s.last > acked {
			n += s.size
		}
	}
	return n
}

// fold folds seg, the oldest segment, into the base and removes it; lost
// says it holds unacknowledged records. Disk writes and removals happen
// outside mu so readers never block on fsync. Callers hold writeMu.
func (l *Log) fold(seg segment, lost bool, acked uint64) error {
	l.mu.RLock()
	count := slices.IndexFunc(l.entries, func(e entry) bool { return e.rec.Seq > seg.last })
	if count < 0 {
		count = len(l.entries)
	}
	folded := slices.Clone(l.entries[:count])
	next := base{View: l.base.View, Lost: l.base.Lost}
	l.mu.RUnlock()

	for _, e := range folded {
		next.View = next.View.Fold(e.rec)
	}
	if lost {
		gone := slices.DeleteFunc(folded, func(e entry) bool { return e.rec.Seq <= acked })
		gap := node.Gap{From: gone[0].rec.At, Why: fmt.Sprintf("the node's log passed its %d MiB cap with no attn acknowledging it", l.opts.Cap>>20)}
		if next.Lost != nil {
			gap = *next.Lost
		}
		gap.To, gap.Records = gone[len(gone)-1].rec.At, gap.Records+len(gone)
		next.Lost = &gap
		l.log.Warn("the node's log passed its cap: records no attn acknowledged were folded into its base", "records", len(gone),
			"from", gone[0].rec.Seq, "to", seg.last)
	}
	if err := writeJSON(filepath.Join(l.opts.Dir, baseFile), next); err != nil {
		return err
	}
	l.mu.Lock()
	clear(l.entries[:count])
	remaining := l.entries[count:]
	if cap(l.entries) > 2*len(remaining)+64 {
		remaining = slices.Clone(remaining)
	}
	l.base, l.entries = next, remaining
	l.mu.Unlock()

	l.segs = l.segs[1:]
	if cap(l.segs) > 2*len(l.segs)+16 {
		l.segs = slices.Clone(l.segs)
	}
	// The base holds its records now; if removal fails, the next Open
	// removes the segment.
	if err := os.Remove(filepath.Join(l.opts.Dir, seg.name())); err != nil {
		return fmt.Errorf("remove a folded segment: %w", err)
	}
	return nil
}

// LogInfo is where the log stands.
func (l *Log) LogInfo() node.LogInfo {
	l.mu.RLock()
	defer l.mu.RUnlock()
	info := node.LogInfo{Epoch: l.meta.Epoch, Last: l.view.Seq, Acked: l.acked, Follows: l.meta.Follows}
	if len(l.entries) > 0 {
		info.First = l.entries[0].rec.Seq
	}
	return info
}

// ReadLog returns the records after q.After, oldest first, at most q.Limit,
// maxPage and maxPageBytes (but always at least one), and with q.View the
// view at q.After (nil at the epoch's start). An empty epoch means the log's
// own. For another epoch it answers from its own epoch's start, and for a
// seq the base has passed, from the base's view, each with a gap.
func (l *Log) ReadLog(_ context.Context, q node.LogQuery) (node.Page, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	page := node.Page{Epoch: l.meta.Epoch}
	after := q.After
	switch {
	case q.Epoch != "" && q.Epoch != l.meta.Epoch:
		page.Gap = &node.Gap{To: l.meta.Began, Why: "the node's log was begun anew: what the one before held past attn's place is lost"}
		after = 0
	case after > l.view.Seq:
		return node.Page{}, fmt.Errorf("%w: record %d is past the log's last, %d", node.ErrBadPosition, after, l.view.Seq)
	}
	switch {
	case after < l.base.View.Seq:
		if page.Gap == nil {
			page.Gap = l.passed(after)
		}
		page.View, after = cloneView(l.base.View), l.base.View.Seq
	case after > 0 && (q.View || page.Gap != nil):
		page.View = cloneView(l.viewAt(after))
	}
	limit := min(max(q.Limit, 0), maxPage)
	i, size := int(after-l.base.View.Seq), 0
	for ; i < len(l.entries) && len(page.Records) < limit; i++ {
		raw := l.entries[i].raw
		if len(page.Records) > 0 && size+len(raw) > maxPageBytes {
			break
		}
		page.Records, size = append(page.Records, raw), size+len(raw)
	}
	page.More = i < len(l.entries)
	return page, nil
}

// passed is the gap for a reader at a seq the base has passed. Callers hold
// mu.
func (l *Log) passed(after uint64) *node.Gap {
	records := int(l.base.View.Seq - after) //nolint:gosec // G115: a log's seqs count its records, far fewer than an int holds
	gap := node.Gap{To: l.base.View.At, Records: records, Why: "the node folded them into its base"}
	if lost := l.base.Lost; lost != nil {
		gap.From, gap.Why = lost.From, lost.Why
	}
	return &gap
}

// viewAt is the view through record seq, which must be kept or the last.
// Callers hold mu.
func (l *Log) viewAt(seq uint64) node.View {
	if seq == l.view.Seq {
		return l.view
	}
	v := l.base.View
	for _, e := range l.entries[:seq-l.base.View.Seq] {
		v = v.Fold(e.rec)
	}
	return v
}

// cloneView returns a copy of v that shares no slices or maps.
func cloneView(v node.View) *node.View {
	v.Runs = slices.Clone(v.Runs)
	v.Exits = maps.Clone(v.Exits)
	return &v
}

// Ack acknowledges the log through a.Seq for attn a.By. The first attn to
// acknowledge becomes the one the log follows (kept in log.json); any
// other's ack is refused with node.ErrFollowed. Acknowledged records fold
// into the base as segments fill.
func (l *Log) Ack(_ context.Context, a node.Ack) error {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	l.mu.RLock()
	meta, lastSeq, prevAcked := l.meta, l.view.Seq, l.acked
	l.mu.RUnlock()
	switch {
	case !attnShape.MatchString(a.By):
		return fmt.Errorf("%w: an acknowledgement names no attn (%q)", node.ErrBadPosition, textutil.Clean(a.By, maxWhyRunes))
	case meta.Follows != "" && a.By != meta.Follows:
		return fmt.Errorf("%w (%s)", node.ErrFollowed, meta.Follows)
	case a.Epoch != meta.Epoch:
		return fmt.Errorf("%w: epoch %q isn't the log's", node.ErrBadPosition, textutil.Clean(a.Epoch, maxWhyRunes))
	case a.Seq > lastSeq:
		return fmt.Errorf("%w: record %d is past the log's last, %d", node.ErrBadPosition, a.Seq, lastSeq)
	}
	if meta.Follows == "" {
		m := meta
		m.Follows = a.By
		if err := writeJSON(filepath.Join(l.opts.Dir, metaFile), m); err != nil {
			return fmt.Errorf("follow %s: %w", a.By, err)
		}
		l.mu.Lock()
		l.meta = m
		l.mu.Unlock()
		l.log.Info("the node follows an attn", "attn", a.By)
	}
	if a.Seq > prevAcked {
		l.mu.Lock()
		l.acked = a.Seq
		l.mu.Unlock()
		l.retain()
	}
	return nil
}

// signal wakes a waiter on ch without blocking.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

var _ node.Logged = (*Log)(nil)
