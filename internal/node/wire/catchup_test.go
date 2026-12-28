package wire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/node/wire"
)

const (
	mine   = "c-00000000000a"
	theirs = "c-00000000000b"
)

var (
	errDiskFull = errors.New("database or disk is full")
	looked      = node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: time.Unix(1791858000, 0)}}}
)

// counted is a node's log that counts acks. read, when set, sees each log
// read as it begins and may block it or change its query.
type counted struct {
	*nodelog.Log
	acks atomic.Int32
	read atomic.Pointer[func(context.Context, *node.LogQuery)]
}

func (c *counted) Ack(ctx context.Context, a node.Ack) error {
	c.acks.Add(1)
	return c.Log.Ack(ctx, a)
}

func (c *counted) ReadLog(ctx context.Context, q node.LogQuery) (node.Page, error) {
	if read := c.read.Load(); read != nil {
		(*read)(ctx, &q)
	}
	return c.Log.ReadLog(ctx, q)
}

// onRead sets f's log to call read as each log read begins.
func (f *logFixture) onRead(read func(context.Context, *node.LogQuery)) {
	f.log.read.Store(&read)
}

// logFixture is a served node with an on-disk log and runs the test sets,
// and a Remote reaching it for the control plane plane, logging to logs.
type logFixture struct {
	log   *counted
	l     *link
	plane *plane
	logs  lockedBuffer

	mu   sync.Mutex
	runs []node.Run
}

// newLogFixture serves a logged node to a Remote with attn id attn and
// control plane p. Dials fail until the test allows them.
func newLogFixture(t *testing.T, p *plane, attn string) *logFixture {
	t.Helper()
	f := &logFixture{plane: p}
	fake := newFakeNode()
	fake.snapshot = func() node.Snapshot {
		f.mu.Lock()
		defer f.mu.Unlock()
		return node.Snapshot{Runs: slices.Clone(f.runs), Health: looked}
	}
	logged, err := nodelog.Open(fake, nodelog.Options{Dir: t.TempDir(), Node: servedID, Log: discard})
	if err != nil {
		t.Fatal(err)
	}
	f.log = &counted{Log: logged}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		_ = logged.Run(ctx)
	}()
	f.l = serveWith(t, f.log, hello(fake), linkOptions{fail: errors.New("not yet"), attn: attn, positions: p,
		remoteLog: slog.New(slog.NewTextHandler(&f.logs, nil))})
	t.Cleanup(func() {
		cancel()
		<-ran
		logged.Close()
	})
	return f
}

// show sets the node's runs and signals its watch.
func (f *logFixture) show(runs ...node.Run) uint64 {
	f.mu.Lock()
	f.runs = runs
	f.mu.Unlock()
	seq := f.log.Snapshot().Log.Seq
	select {
	case f.log.Node.(*fakeNode).changed <- struct{}{}:
	default:
	}
	return seq
}

func logRun(key string, a model.Activity) node.Run {
	return node.Run{Key: key, Harness: "claude", Activity: a, Conversation: node.Conversation{SessionID: "session-" + key}}
}

// plane takes a Remote's records as the control plane does (api.Sync):
// it commits each and keeps its position as attn.db does, except that a
// base, or a record at or before the position (unless Rewound), is taken
// without commit, and refuse can fail one. A shown snapshot past the
// position is committed with it, and plane tells the Remote where it
// stands.
type plane struct {
	mu     sync.Mutex
	pos    node.Position
	known  bool
	taken  []node.HostRecord
	bases  int
	refuse func(node.HostRecord) error
}

func (p *plane) Position(context.Context, string) (node.Position, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pos, p.known, nil
}

func (p *plane) sync(r *wire.Remote) node.Host {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, rec := range r.Pending() {
		if p.refuse != nil {
			if err := p.refuse(rec); err != nil {
				r.Refused(rec.Position.Seq, err)
				break
			}
		}
		same := p.known && p.pos.Node == rec.Position.Node && p.pos.Epoch == rec.Position.Epoch
		switch {
		case rec.Base:
			p.bases++
		case same && rec.Position.Seq <= p.pos.Seq && !rec.Rewound:
		default:
			p.pos, p.known, p.taken = rec.Position, true, append(p.taken, rec)
		}
		r.Took(rec.Position.Seq)
	}
	h, _ := r.Shown()
	if h.Answering && h.Log.Node != "" && (!p.known || p.pos.Node != h.Log.Node || p.pos.Epoch != h.Log.Epoch || h.Log.Seq > p.pos.Seq) {
		p.pos, p.known = h.Log, true
	}
	if p.known {
		r.Committed(p.pos)
	}
	return h
}

// until syncs p with r until done holds for the shown host, failing
// after a minute.
func (p *plane) until(t *testing.T, r *wire.Remote, what string, done func(node.Host) bool) node.Host {
	t.Helper()
	for range 6000 {
		if h := p.sync(r); done(h) {
			return h
		}
		time.Sleep(10 * time.Millisecond)
	}
	h, _ := r.Shown()
	t.Fatalf("%s: not after a minute: %+v", what, h)
	return node.Host{}
}

// seqs returns the seqs p took, in order.
func (p *plane) seqs() []uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]uint64, 0, len(p.taken))
	for _, rec := range p.taken {
		out = append(out, rec.Position.Seq)
	}
	return out
}

// shownAt reports whether the host is shown at record seq.
func shownAt(seq uint64) func(node.Host) bool {
	return func(h node.Host) bool { return h.Answering && h.Log.Seq == seq }
}

// awaitPending waits for r to hold n records.
func awaitPending(t *testing.T, r *wire.Remote, n int) {
	t.Helper()
	for range 6000 {
		if len(r.Pending()) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("held %d records, not %d, after a minute", len(r.Pending()), n)
}

// A node new to this Mac is read from its present, with nothing replayed.
// After a reconnect the log is read after the committed position, and the
// host stays offline until the control plane has taken each record in
// order (base first); then it is shown at the last.
func TestACatchUpBeforeTheHostIsShown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		if h := p.until(t, f.l.remote, "first shown", shownAt(1)); len(p.seqs()) != 0 || p.bases != 0 || h.Since.IsZero() {
			t.Errorf("a node new to this machine: took %v, %d bases; want nothing replayed", p.seqs(), p.bases)
		}
		f.l.failDials(errors.New("no route to box"))
		f.l.drop()
		awaitState(t, f.l.remote, model.HostOffline)
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.show(logRun("pid:1:1", model.ActivityRunning), logRun("pid:2:2", model.ActivityRunning))
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		awaitPending(t, f.l.remote, 5)
		if h, snap := f.l.remote.Shown(); h.Answering || len(snap.Runs) != 0 || !strings.Contains(h.Why, "catching up") {
			t.Errorf("before its records are taken: %+v", h)
		}
		p.until(t, f.l.remote, "shown after the catch-up", shownAt(5))
		if got := p.seqs(); !slices.Equal(got, []uint64{2, 3, 4, 5}) || p.bases != 1 {
			t.Fatalf("took %v and %d bases; want 2 to 5, after the base", got, p.bases)
		}
		views := make([]string, 0, 4)
		for _, rec := range p.taken {
			words := make([]string, 0, len(rec.Runs))
			for _, r := range rec.Runs {
				words = append(words, r.Key+" "+string(r.Activity))
			}
			views = append(views, strings.Join(words, ", "))
		}
		want := []string{"pid:1:1 needs_you", "pid:1:1 running", "pid:1:1 running, pid:2:2 running", "pid:1:1 running"}
		if !slices.Equal(views, want) {
			t.Errorf("the views taken %q, want %q", views, want)
		}
	})
}

// A record the control plane can't commit holds back the host's newer
// snapshot. It is passed over as a gap after three failures, or at once if
// refused as invalid, and the host goes on.
func TestARecordThatCantBeCommitted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		p.mu.Lock()
		p.refuse = func(rec node.HostRecord) error {
			switch rec.Position.Seq {
			case 2:
				return errDiskFull
			case 4:
				return fmt.Errorf("%w: it names no node", node.ErrBadRecord)
			}
			return nil
		}
		p.mu.Unlock()
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		f.show(logRun("pid:1:1", model.ActivityRunning))
		awaitPending(t, f.l.remote, 2)
		for range 2 {
			if h := p.sync(f.l.remote); !h.Answering || h.Log.Seq != 1 || f.l.remote.Status().Gap != nil {
				t.Errorf("a record refused: the host %+v, want its last shown, at 1, and no gap yet", h)
			}
		}
		p.until(t, f.l.remote, "shown past it", shownAt(3))
		if gap := f.l.remote.Status().Gap; gap == nil || gap.Records != 1 || !strings.Contains(gap.Why, "couldn't commit: database or disk is full") {
			t.Errorf("the gap %+v", gap)
		}
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		p.until(t, f.l.remote, "shown past an invalid one", shownAt(4))
		if got := p.seqs(); !slices.Equal(got, []uint64{3}) {
			t.Errorf("took %v, want 3 alone", got)
		}
	})
}

// Consecutive passed-over records form one gap, logged as the run begins
// and as it ends, not once per record.
func TestARunOfRecordsPassedOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		p.mu.Lock()
		p.refuse = func(rec node.HostRecord) error {
			if rec.Position.Seq <= 4 {
				return fmt.Errorf("%w: it names no node", node.ErrBadRecord)
			}
			return nil
		}
		p.mu.Unlock()
		for i := range 4 {
			f.show(logRun("pid:1:1", []model.Activity{model.ActivityNeedsYou, model.ActivityRunning}[i%2]))
		}
		p.until(t, f.l.remote, "shown past them", shownAt(5))
		if gap := f.l.remote.Status().Gap; gap == nil || gap.Records != 3 || !strings.Contains(gap.Why, "it names no node") {
			t.Errorf("the gap %+v, want the three records passed over", gap)
		}
		logs := f.logs.String()
		if strings.Count(logs, "couldn't commit") != 2 || !strings.Contains(logs, "records=3 from=2 to=4") {
			t.Errorf("the Remote's log, want the run said as it begins and as it ends:\n%s", logs)
		}
		if got := p.seqs(); !slices.Equal(got, []uint64{5}) {
			t.Errorf("took %v, want 5 alone", got)
		}
	})
}

// After a drop mid-catch-up the log is reread after the committed
// position, so every record is taken once.
func TestReadAgainAfterADropMidCatchUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		f.l.failDials(errors.New("no route to box"))
		f.l.drop()
		awaitState(t, f.l.remote, model.HostOffline)
		for i := range 3 {
			f.show(logRun("pid:1:1", []model.Activity{model.ActivityNeedsYou, model.ActivityRunning}[i%2]))
		}
		p.mu.Lock()
		p.refuse = func(rec node.HostRecord) error {
			if rec.Position.Seq > 2 {
				return errors.New("not yet")
			}
			return nil
		}
		p.mu.Unlock()
		f.l.failDials(nil)
		awaitPending(t, f.l.remote, 4)
		p.sync(f.l.remote)
		f.l.failDials(errors.New("no route to box"))
		f.l.drop()
		awaitState(t, f.l.remote, model.HostOffline)
		p.mu.Lock()
		p.refuse = nil
		p.mu.Unlock()
		f.l.failDials(nil)
		p.until(t, f.l.remote, "shown after the second catch-up", shownAt(4))
		if got := p.seqs(); !slices.Equal(got, []uint64{2, 3, 4}) || p.bases != 2 {
			t.Errorf("took %v and %d bases; want each record once, after a base each time", got, p.bases)
		}
	})
}

// Commits are acked at once when a catch-up ends, then at most once a
// second, and the node then follows this attn.
func TestAcknowledgements(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		synctest.Wait()
		if info := f.log.LogInfo(); f.log.acks.Load() != 1 || info.Acked != 1 || info.Follows != mine {
			t.Fatalf("as the catch-up ended: %d acknowledgements, %+v", f.log.acks.Load(), info)
		}
		for i := range 5 {
			seq := f.show(logRun("pid:1:1", []model.Activity{model.ActivityNeedsYou, model.ActivityRunning}[i%2]))
			p.until(t, f.l.remote, "shown", shownAt(seq))
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(2 * time.Second)
		if info := f.log.LogInfo(); f.log.acks.Load() != 2 || info.Acked != 6 {
			t.Errorf("five records in half a second: %d acknowledgements, %+v; want one more, of the last", f.log.acks.Load(), info)
		}
	})
}

// A known node whose log restarted in a new epoch is read from that
// epoch's start, with a gap, and is acked in the new epoch.
func TestANewEpochFromItsStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{pos: node.Position{Node: servedID, Epoch: "ffffffff", Seq: 40, At: time.Unix(1791850000, 0)}, known: true}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.show(logRun("pid:1:1", model.ActivityRunning), logRun("pid:2:2", model.ActivityNeedsYou))
		f.l.failDials(nil)
		h := p.until(t, f.l.remote, "shown in its epoch", shownAt(2))
		if got := p.seqs(); !slices.Equal(got, []uint64{1, 2}) || p.taken[0].Position.Epoch != h.Log.Epoch || p.bases != 0 {
			t.Errorf("took %v (%d bases), want 1 and 2 of its epoch", got, p.bases)
		}
		if gap := f.l.remote.Status().Gap; gap == nil || !strings.Contains(gap.Why, "begun anew") {
			t.Errorf("the gap %+v", gap)
		}
		synctest.Wait()
		if info := f.log.LogInfo(); info.Follows != mine || info.Acked != 2 {
			t.Errorf("the node's log %+v, want it following this attn, acknowledged through 2", info)
		}
	})
}

// A position committed in an old epoch is never acked in the node's new
// one, however soon it is reported; once the first page is read, the new
// epoch is acked as records are taken.
func TestAcknowledgedInTheEpochRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{pos: node.Position{Node: servedID, Epoch: "ffffffff", Seq: 40, At: time.Unix(1791850000, 0)}, known: true}
		f := newLogFixture(t, p, mine)
		for i := range 5 {
			f.show(logRun("pid:1:1", []model.Activity{model.ActivityNeedsYou, model.ActivityRunning}[i%2]))
		}
		reading, release := make(chan struct{}), make(chan struct{})
		f.onRead(func(context.Context, *node.LogQuery) {
			close(reading)
			<-release
		})
		f.l.failDials(nil)
		<-reading
		f.onRead(func(context.Context, *node.LogQuery) {})
		p.sync(f.l.remote)
		close(release)
		p.until(t, f.l.remote, "shown in its epoch", shownAt(5))
		synctest.Wait()
		if info := f.log.LogInfo(); info.Follows != mine || info.Acked != 5 || f.log.acks.Load() != 1 {
			t.Errorf("the node's log %+v after %d acknowledgements, want it following this attn, acknowledged through 5 once",
				info, f.log.acks.Load())
		}
	})
}

// A log behind the committed position in its epoch (a restored disk) is
// read from its present with a gap, its view replacing that position; then
// it is read and acked as usual.
func TestALogThatWentBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		p.mu.Lock()
		p.pos, p.known = node.Position{Node: servedID, Epoch: f.log.LogInfo().Epoch, Seq: 40, At: time.Unix(1791850000, 0)}, true
		p.mu.Unlock()
		f.l.failDials(nil)
		// Its snapshot can show it there before the log's first page is read.
		p.until(t, f.l.remote, "shown at its present, its view taken", func(h node.Host) bool { return shownAt(2)(h) && len(p.seqs()) > 0 })
		if p.taken[0].Position.Seq != 2 || !p.taken[0].Rewound || len(p.taken[0].Runs) != 1 || p.taken[0].Runs[0].Activity != model.ActivityNeedsYou {
			t.Errorf("took %+v, want its view at 2, replacing the place committed", p.taken)
		}
		if gap := f.l.remote.Status().Gap; gap == nil || !strings.Contains(gap.Why, "went back from record 40 to 2") {
			t.Errorf("the gap %+v", gap)
		}
		f.show(logRun("pid:1:1", model.ActivityRunning))
		p.until(t, f.l.remote, "shown after", shownAt(3))
		time.Sleep(2 * time.Second)
		if got := p.seqs(); !slices.Equal(got, []uint64{2, 3}) {
			t.Errorf("took %v, want 2 and 3", got)
		}
		if info := f.log.LogInfo(); info.Follows != mine || info.Acked != 3 {
			t.Errorf("the node's log %+v, want it following this attn, acknowledged through 3", info)
		}
	})
}

// The host shown is never behind a record the control plane took: a
// record taken while the last snapshot is already past it shows the host
// at that record's view, not at the previously shown snapshot.
func TestNeverShownBehindARecordTaken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		awaitPending(t, f.l.remote, 1)
		f.show(logRun("pid:1:1", model.ActivityRunning), logRun("pid:2:2", model.ActivityRunning))
		synctest.Wait()
		if at := f.l.remote.Snapshot().Log.Seq; at != 3 {
			t.Fatalf("the snapshot read last is at %d, want 3", at)
		}
		h := p.sync(f.l.remote)
		_, snap := f.l.remote.Shown()
		if !h.Answering || h.Log.Seq != 2 || len(snap.Runs) != 1 || snap.Runs[0].Activity != model.ActivityNeedsYou {
			t.Errorf("with record 2 taken: %+v, its runs %+v; want it at 2, needing you", h, snap.Runs)
		}
		p.until(t, f.l.remote, "shown at the last", shownAt(3))
		if got := p.seqs(); !slices.Equal(got, []uint64{2, 3}) {
			t.Errorf("took %v, want 2 and 3", got)
		}
	})
}

// A host's view says when it was read, by the wall clock: held however
// long while nothing newer is read, behind a record not yet taken too, as a
// view read before the Mac slept is until its stream drops; moved on by the
// view shown next.
func TestAViewSaysWhenItWasRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		h := p.until(t, f.l.remote, "first shown", shownAt(1))
		read := h.ReadAt
		if read.IsZero() || read.After(time.Now()) {
			t.Fatalf("first shown, read at %v; want a time by now", read)
		}
		time.Sleep(time.Hour)
		f.show(logRun("pid:1:1", model.ActivityNeedsYou))
		awaitPending(t, f.l.remote, 1)
		if h, _ := f.l.remote.Shown(); !h.Answering || h.Log.Seq != 1 || !h.ReadAt.Equal(read) {
			t.Errorf("an hour on, a newer view behind a record not yet taken: %+v; want shown at 1, read at %v", h, read)
		}
		if h := p.until(t, f.l.remote, "shown at the record", shownAt(2)); !h.ReadAt.After(read.Add(59 * time.Minute)) {
			t.Errorf("shown at the record, read at %v; want the newer view's time, an hour past %v", h.ReadAt, read)
		}
	})
}

// After a drop between two pages of a catch-up the log is reread after
// the committed position, so every record is taken once.
func TestADropBetweenPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		p.until(t, f.l.remote, "first shown", shownAt(1))
		f.l.failDials(errors.New("no route to box"))
		f.l.drop()
		awaitState(t, f.l.remote, model.HostOffline)
		for i := range 5 {
			f.show(logRun("pid:1:1", []model.Activity{model.ActivityNeedsYou, model.ActivityRunning}[i%2]))
		}
		var reads atomic.Int32
		second := make(chan struct{})
		f.onRead(func(ctx context.Context, q *node.LogQuery) {
			q.Limit = min(q.Limit, 2)
			if reads.Add(1) == 2 {
				close(second)
				<-ctx.Done()
			}
		})
		f.l.failDials(nil)
		awaitPending(t, f.l.remote, 3)
		p.sync(f.l.remote)
		<-second
		f.onRead(func(_ context.Context, q *node.LogQuery) { q.Limit = min(q.Limit, 2) })
		f.l.drop()
		p.until(t, f.l.remote, "shown after the catch-up", shownAt(6))
		if got := p.seqs(); !slices.Equal(got, []uint64{2, 3, 4, 5, 6}) || p.bases != 2 {
			t.Errorf("took %v and %d bases; want each record once, after a base each time", got, p.bases)
		}
	})
}

// A node whose log follows another attn is refused with how to release
// it, both at the handshake and when another attn wins an ack race.
func TestANodeAnotherAttnFollows(t *testing.T) {
	want := fmt.Sprintf("refused: box's node follows another attn (%s); to follow it from this machine, stop that node and remove node/log in its home", theirs)
	synctest.Test(t, func(t *testing.T) {
		f := newLogFixture(t, &plane{}, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		if err := f.log.Ack(t.Context(), node.Ack{By: theirs, Epoch: f.log.LogInfo().Epoch, Seq: 1}); err != nil {
			t.Fatal(err)
		}
		f.l.failDials(nil)
		if h := awaitState(t, f.l.remote, model.HostRefused); h.Why != want {
			t.Errorf("at its handshake: %q, want %q", h.Why, want)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		p := &plane{}
		f := newLogFixture(t, p, mine)
		f.show(logRun("pid:1:1", model.ActivityRunning))
		f.l.failDials(nil)
		awaitState(t, f.l.remote, model.HostConnected)
		if err := f.log.Ack(t.Context(), node.Ack{By: theirs, Epoch: f.log.LogInfo().Epoch, Seq: 1}); err != nil {
			t.Fatal(err)
		}
		p.sync(f.l.remote)
		if h := awaitState(t, f.l.remote, model.HostRefused); h.Why != want {
			t.Errorf("at an acknowledgement: %q, want %q", h.Why, want)
		}
	})
}
