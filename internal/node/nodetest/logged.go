package nodetest

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The log's part of the contract (node.Logged): run against a local node
// logged as a home's node is, in process and served over the wire.

const (
	// logNode is the logged node's id, as a home's node/id holds it.
	logNode = "n-00000000000c"
	// mine and theirs are two attns that acknowledge the log.
	mine   = "c-00000000000a"
	theirs = "c-00000000000b"
)

// logged is the fixture's node as node.Logged; it fails the test when the
// node keeps no log.
func (fx *fixture) logged(t *testing.T) node.Logged {
	t.Helper()
	l, ok := fx.n.(node.Logged)
	if !ok {
		t.Fatalf("%T keeps no log", fx.n)
	}
	return l
}

// observe makes the node observe again and returns its snapshot, whose view
// is logged.
func (fx *fixture) observe(t *testing.T) node.Snapshot {
	t.Helper()
	time.Sleep(3 * time.Second) // past what Refresh takes for recent
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	return fx.n.Snapshot()
}

// doing sets the fake's first listed session to activity a.
func (h *fakeHarness) doing(a model.Activity) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.runs[0].Activity, h.runs[0].Because = a, ""
}

// flip changes the listed session's activity count times, observing after
// each, and returns the last record's seq.
func (fx *fixture) flip(t *testing.T, count int) uint64 {
	t.Helper()
	var seq uint64
	for i := range count {
		fx.h.doing([]model.Activity{model.ActivityRunning, model.ActivityNeedsYou}[i%2])
		seq = fx.observe(t).Log.Seq
	}
	return seq
}

// read returns a page of l's log and its decoded records, failing the test
// on any error.
func read(t *testing.T, l node.Logged, q node.LogQuery) (node.Page, []node.Record) {
	t.Helper()
	page, err := l.ReadLog(t.Context(), q)
	if err != nil {
		t.Fatalf("ReadLog(%+v): %v", q, err)
	}
	recs := make([]node.Record, 0, len(page.Records))
	for _, raw := range page.Records {
		var r node.Record
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("a record of the page: %v", err)
		}
		recs = append(recs, r)
	}
	return page, recs
}

// activityOf is the activity of run key in runs, "" when absent.
func activityOf(runs []node.Run, key string) model.Activity {
	i := slices.IndexFunc(runs, func(r node.Run) bool { return r.Key == key })
	if i < 0 {
		return ""
	}
	return runs[i].Activity
}

// logAChange: the first record is the whole view, each change adds one
// record, and the snapshot carries the latest position.
func logAChange(t *testing.T, wrap Wrap) {
	fx := setUpLogged(t, wrap, listed())
	l, key := fx.logged(t), listed().Key
	snap := fx.observe(t)
	if snap.Log.Seq != 1 || snap.Log.Epoch == "" || snap.Log.Node != logNode {
		t.Fatalf("the first view logged: %+v", snap.Log)
	}
	if _, recs := read(t, l, node.LogQuery{Epoch: snap.Log.Epoch, Limit: 10}); len(recs) != 1 || activityOf(recs[0].Runs, key) != model.ActivityNeedsYou {
		t.Errorf("its first record %+v, want the listed session needing you", recs)
	}
	fx.h.doing(model.ActivityRunning)
	if next := fx.observe(t); next.Log.Seq != 2 || next.Log.Epoch != snap.Log.Epoch || activityOf(next.Runs, key) != model.ActivityRunning {
		t.Fatalf("after a change: %+v, runs %+v", next.Log, next.Runs)
	}
	if _, recs := read(t, l, node.LogQuery{Epoch: snap.Log.Epoch, After: 1, Limit: 10}); len(recs) != 1 || recs[0].Seq != 2 ||
		activityOf(recs[0].Runs, key) != model.ActivityRunning {
		t.Errorf("the record of the change %+v", recs)
	}
}

// logPages: the log reads after a position in pages of at most Limit, More
// says others follow, and View is the view at that position.
func logPages(t *testing.T, wrap Wrap) {
	fx := setUpLogged(t, wrap, listed())
	l := fx.logged(t)
	last := fx.flip(t, 3)
	page, recs := read(t, l, node.LogQuery{Epoch: l.LogInfo().Epoch, After: 1, Limit: 2, View: true})
	if len(recs) != 2 || recs[0].Seq != 2 || recs[1].Seq != 3 || !page.More || last != 4 {
		t.Errorf("a page of 2 after 1: %+v, more %v (last %d)", recs, page.More, last)
	}
	if v := page.View; v == nil || v.Seq != 1 || activityOf(v.Runs, listed().Key) != model.ActivityNeedsYou {
		t.Errorf("the view at 1: %+v", page.View)
	}
}

// logAcknowledged: an ack drops what it covers and the log follows that
// attn; another attn's ack is refused, and another epoch's is a bad position.
func logAcknowledged(t *testing.T, wrap Wrap) {
	fx := setUpLogged(t, wrap, listed())
	l := fx.logged(t)
	last := fx.flip(t, 3)
	epoch := l.LogInfo().Epoch
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: epoch, Seq: last}); err != nil {
		t.Fatal(err)
	}
	if info := l.LogInfo(); info.Acked != last || info.Follows != mine || info.First <= 1 || info.Last != last {
		t.Errorf("acknowledged through %d: %+v, want what it covers dropped", last, info)
	}
	if err := l.Ack(t.Context(), node.Ack{By: theirs, Epoch: epoch, Seq: last}); !errors.Is(err, node.ErrFollowed) {
		t.Errorf("another attn's acknowledgement: %v", err)
	}
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: "ffffffff", Seq: 1}); !errors.Is(err, node.ErrBadPosition) {
		t.Errorf("another epoch's: %v", err)
	}
}

// logReopened: a restarted node keeps its epoch and seq, and logs a change
// made while it was down on its first observation.
func logReopened(t *testing.T, wrap Wrap) {
	fx := setUpLogged(t, wrap, listed())
	before := fx.observe(t).Log
	fx.stop()
	fx.h.doing(model.ActivityRunning)
	fx.start(t, wrap)
	after := fx.observe(t)
	if after.Log.Epoch != before.Epoch || after.Log.Seq != before.Seq+1 || activityOf(after.Runs, listed().Key) != model.ActivityRunning {
		t.Errorf("reopened: %+v, was %+v", after.Log, before)
	}
}

// logBegunAnew: a node whose log was lost begins a new epoch at 1; a read of
// the old epoch answers from the new one's start, with a gap.
func logBegunAnew(t *testing.T, wrap Wrap) {
	fx := setUpLogged(t, wrap, listed())
	before := fx.observe(t).Log
	fx.stop()
	if err := os.RemoveAll(fx.logDir); err != nil {
		t.Fatal(err)
	}
	fx.start(t, wrap)
	after := fx.observe(t).Log
	if after.Epoch == before.Epoch || after.Seq != 1 {
		t.Fatalf("begun anew: %+v, was %+v", after, before)
	}
	page, recs := read(t, fx.logged(t), node.LogQuery{Epoch: before.Epoch, After: before.Seq, Limit: 10, View: true})
	if page.Epoch != after.Epoch || page.Gap == nil || page.View != nil || len(recs) != 1 || recs[0].Seq != 1 {
		t.Errorf("a read of the old epoch: %+v, records %+v", page, recs)
	}
}
