package nodelog

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const (
	nodeID = "n-0123456789ab"
	mine   = "c-00000000000a"
	theirs = "c-00000000000b"
)

var (
	looked   = node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: time.Unix(1791858000, 0)}}}
	notYet   = node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude"}}}
	staleNow = node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: time.Unix(1791858000, 0), Stale: true}}}
)

// fakeNode is a node whose snapshot the test sets; any other method panics
// through the nil node it embeds.
type fakeNode struct {
	node.Node
	mu      sync.Mutex
	snap    node.Snapshot
	changed chan struct{}
}

func newFake() *fakeNode {
	return &fakeNode{changed: make(chan struct{}, 1), snap: node.Snapshot{Health: looked}}
}

func (f *fakeNode) Snapshot() node.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap
}

func (f *fakeNode) Changed() <-chan struct{} { return f.changed }

func (*fakeNode) Run(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// show sets the node's runs and exits, with non-stale health.
func (f *fakeNode) show(exits map[string]model.Exit, runs ...node.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap = node.Snapshot{Runs: runs, Exits: exits, Health: looked}
}

func (f *fakeNode) health(h node.Health) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.snap.Health = h
}

func run(key string, a model.Activity) node.Run {
	return node.Run{Key: key, Harness: "claude", Activity: a, Conversation: node.Conversation{SessionID: "session-" + key, Title: "a title"}}
}

// open opens a log in dir for n, closed when the test ends.
func open(t *testing.T, n node.Node, dir string, opts Options) *Log {
	t.Helper()
	opts.Dir, opts.Node = dir, nodeID
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	l, err := Open(n, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// records reads every record after after, page by page.
func records(t *testing.T, l *Log, after uint64) []node.Record {
	t.Helper()
	page, err := l.ReadLog(t.Context(), node.LogQuery{Epoch: l.LogInfo().Epoch, After: after, Limit: maxPage})
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, page)
}

func decode(t *testing.T, page node.Page) []node.Record {
	t.Helper()
	out := make([]node.Record, 0, len(page.Records))
	for _, raw := range page.Records {
		var r node.Record
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func keys(runs []node.Run) []string {
	out := make([]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Key)
	}
	return out
}

// A record is made when a run appears or goes, gains an exit, or changes in
// a field the control plane derives events from, and holds the run whole; a
// change to any other node.Run field makes none.
func TestARecordForEachChangeInTheList(t *testing.T) {
	logged := map[string]bool{
		"Activity": true, "Because": true, "Background": true, "TurnAt": true, "Conversation.SessionID": true, "Pane.Key": true, "StartedBy": true,
	}
	base := run("pid:1:1", model.ActivityRunning)
	for _, field := range runFields(reflect.TypeFor[node.Run](), "") {
		if field == "Key" {
			continue // another key is another run
		}
		t.Run(field, func(t *testing.T) {
			n := newFake()
			l := open(t, n, t.TempDir(), Options{})
			n.show(nil, base)
			first := l.Snapshot().Log.Seq
			changed := base
			setField(reflect.ValueOf(&changed).Elem(), field)
			n.show(nil, changed)
			got := l.Snapshot().Log.Seq
			if want := logged[field]; (got > first) != want {
				t.Errorf("a change of %s: seq %d after %d; want a record %v", field, got, first, want)
			}
			if Changed(base, changed) != logged[field] {
				t.Errorf("Changed for %s = %v", field, !logged[field])
			}
		})
	}
	n := newFake()
	l := open(t, n, t.TempDir(), Options{})
	n.show(nil, base)
	n.show(map[string]model.Exit{base.Key: model.ExitOnPurpose}, base)
	l.Snapshot()
	n.show(nil)
	l.Snapshot()
	recs := records(t, l, 0)
	if len(recs) != 2 || !slices.Equal(keys(recs[0].Runs), []string{base.Key}) || recs[0].Exits[base.Key] != model.ExitOnPurpose ||
		!slices.Equal(recs[1].Gone, []string{base.Key}) || len(recs[1].Runs) != 0 {
		t.Errorf("an exit gained, then the run gone: %+v", recs)
	}
}

// runFields lists the path of every leaf field of struct typ under prefix.
func runFields(typ reflect.Type, prefix string) []string {
	var out []string
	for f := range typ.Fields() {
		path := prefix + f.Name
		if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Time]() {
			out = append(out, runFields(f.Type, path+".")...)
			continue
		}
		out = append(out, path)
	}
	return out
}

// setField changes the field at path in v to a different value.
func setField(v reflect.Value, path string) {
	name, rest, nested := strings.Cut(path, ".")
	f := v.FieldByName(name)
	if nested {
		setField(f, rest)
		return
	}
	switch k := f.Kind(); {
	case k == reflect.String:
		f.SetString(f.String() + "-changed")
	case k == reflect.Bool:
		f.SetBool(!f.Bool())
	case k == reflect.Int || k == reflect.Int64:
		f.SetInt(f.Int() + 7)
	case k == reflect.Pointer && f.IsNil():
		f.Set(reflect.New(f.Type().Elem()))
	case k == reflect.Slice:
		f.Set(reflect.Append(f, reflect.New(f.Type().Elem()).Elem()))
	case f.Type() == reflect.TypeFor[time.Time]():
		f.Set(reflect.ValueOf(time.Unix(1791858123, 0)))
	default:
		panic("a field of a kind setField doesn't change: " + path)
	}
}

// Nothing is logged before the first observation or while the view is
// stale; the change across a stale spell is one record.
func TestOnlyAViewThatStands(t *testing.T) {
	n := newFake()
	n.health(notYet)
	l := open(t, n, t.TempDir(), Options{})
	if pos := l.Snapshot().Log; pos.Seq != 0 || pos.Epoch == "" || pos.Node != nodeID {
		t.Errorf("before the first look: %+v", pos)
	}
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	l.Snapshot()
	n.health(staleNow)
	n.show(nil, run("pid:1:1", model.ActivityNeedsYou))
	n.health(staleNow)
	l.Snapshot()
	n.show(nil, run("pid:1:1", model.ActivityRunning), run("pid:2:2", model.ActivityRunning))
	n.health(staleNow)
	l.Snapshot()
	n.show(nil, run("pid:2:2", model.ActivityNeedsYou))
	l.Snapshot()
	recs := records(t, l, 0)
	if len(recs) != 2 || !slices.Equal(keys(recs[1].Runs), []string{"pid:2:2"}) || !slices.Equal(recs[1].Gone, []string{"pid:1:1"}) ||
		recs[1].Runs[0].Activity != model.ActivityNeedsYou {
		t.Errorf("across a stale spell: %+v", recs)
	}
}

// While one harness's view is stale, its runs are logged as they last were,
// neither changed nor gone, and the other's changes as they come. Once it
// stands again, what changed meanwhile is one record.
func TestAHarnessWhoseViewDoesntStand(t *testing.T) {
	oc := func(a model.Activity) node.Run {
		r := run("opencode:ses_a", a)
		r.Harness = model.HarnessOpenCode
		return r
	}
	health := func(opencode node.HarnessHealth) node.Health {
		opencode.Harness = model.HarnessOpenCode
		return node.Health{Harnesses: []node.HarnessHealth{looked.Harnesses[0], opencode}}
	}
	at := time.Unix(1791858000, 0)
	n := newFake()
	l := open(t, n, t.TempDir(), Options{})
	for _, step := range []struct {
		opencode node.HarnessHealth
		runs     []node.Run
	}{
		{node.HarnessHealth{}, []node.Run{run("pid:1:1", model.ActivityRunning)}}, // not looked yet
		{node.HarnessHealth{LastSuccess: at}, []node.Run{run("pid:1:1", model.ActivityRunning), oc(model.ActivityRunning)}},
		{node.HarnessHealth{LastSuccess: at, Stale: true}, []node.Run{run("pid:1:1", model.ActivityNeedsYou), oc(model.ActivityUnknown)}},
		{node.HarnessHealth{LastSuccess: at, Stale: true}, []node.Run{run("pid:1:1", model.ActivityNeedsYou)}},
		{node.HarnessHealth{LastSuccess: at}, []node.Run{run("pid:1:1", model.ActivityNeedsYou), oc(model.ActivityNeedsYou)}},
	} {
		n.show(nil, step.runs...)
		n.health(health(step.opencode))
		l.Snapshot()
	}
	recs := records(t, l, 0)
	want := [][]string{{"pid:1:1"}, {"opencode:ses_a"}, {"pid:1:1"}, {"opencode:ses_a"}}
	if len(recs) != len(want) {
		t.Fatalf("%d records, want %d: %+v", len(recs), len(want), recs)
	}
	for i, rec := range recs {
		if unseen := i == 0; slices.Contains(rec.Unseen, model.HarnessOpenCode) != unseen {
			t.Errorf("record %d: unseen %q; want OpenCode there %v", i, rec.Unseen, unseen)
		}
		if !slices.Equal(keys(rec.Runs), want[i]) || len(rec.Gone) != 0 {
			t.Errorf("record %d: %q, gone %q; want %q", i, keys(rec.Runs), rec.Gone, want[i])
		}
	}
	if len(recs) == 4 && recs[3].Runs[0].Activity != model.ActivityNeedsYou {
		t.Errorf("once it stands: %+v", recs[3].Runs[0])
	}
}

// A harness a log has no view of yet is named in its records and its view
// until it is first read, which is a record even where nothing of it runs:
// its runs' absence from the ones before says nothing.
func TestAHarnessALogHasntSeen(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	health := func(opencode node.HarnessHealth) node.Health {
		opencode.Harness = model.HarnessOpenCode
		return node.Health{Harnesses: []node.HarnessHealth{looked.Harnesses[0], opencode}}
	}
	l := open(t, n, dir, Options{})
	unread, read := health(node.HarnessHealth{}), health(node.HarnessHealth{LastSuccess: time.Unix(1791858000, 0)})
	for _, step := range []struct {
		health node.Health
		doing  model.Activity
	}{{unread, model.ActivityRunning}, {unread, model.ActivityNeedsYou}, {read, model.ActivityNeedsYou}, {unread, model.ActivityRunning}} {
		n.show(nil, run("pid:1:1", step.doing))
		n.health(step.health)
		l.Snapshot()
	}
	recs := records(t, l, 0)
	unseen := make([][]string, 0, len(recs))
	for _, rec := range recs {
		unseen = append(unseen, rec.Unseen)
	}
	if want := [][]string{{model.HarnessOpenCode}, {model.HarnessOpenCode}, nil, nil}; !reflect.DeepEqual(unseen, want) {
		t.Errorf("unseen in each record: %q, want %q", unseen, want)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if again := open(t, n, dir, Options{}); len(again.view.Unseen) != 0 || again.view.Seq != 4 {
		t.Errorf("opened again: %+v", again.view)
	}
}

// A record holds its runs whole except the permission request, which never
// reaches disk, neither in Pending nor in the detail that repeats it (as the
// claude adapter words it). A record is on disk once a snapshot reports it.
func TestTheRunWholeLessWhatItWants(t *testing.T) {
	approval := model.Pending{ID: "p1", Kind: model.PendingApproval, Tool: "Bash", Wants: "TOKEN=s3cret curl"}
	question := model.Pending{ID: "p1", Kind: model.PendingQuestion, Tool: "AskUserQuestion", Wants: "Is s3cret: the password?"}
	plan := model.Pending{ID: "p1", Kind: model.PendingApproval, Tool: "ExitPlanMode", Wants: "s3cret plan"}
	tests := []struct {
		name, detail string
		pending      model.Pending
		want         string
	}{
		{"an approval", "approve Bash: TOKEN=s3cret curl", approval, "approve Bash"},
		{"a question", "question: Is s3cret: the password?", question, "question"},
		{"the plan", "approve the plan", plan, "approve the plan"},
		{"a tool that says nothing more", "approve Bash", model.Pending{ID: "p1", Kind: model.PendingApproval, Tool: "Bash"}, "approve Bash"},
		{"no request", "unknown: status \"s3cret: odd\"", model.Pending{}, "unknown: status \"s3cret: odd\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, dir := newFake(), t.TempDir()
			l := open(t, n, dir, Options{})
			r := run("pid:1:1", model.ActivityNeedsYou)
			r.Detail, r.Pending = tt.detail, tt.pending
			n.show(nil, r)
			pos := l.Snapshot().Log
			b, err := os.ReadFile(filepath.Join(dir, "1.jsonl"))
			if err != nil || pos.Seq != 1 {
				t.Fatalf("segment %v, position %+v", err, pos)
			}
			if (tt.pending.Wants != "" && strings.Contains(string(b), "s3cret")) || !strings.HasSuffix(string(b), "\n") {
				t.Errorf("on disk: %s", b)
			}
			got := records(t, l, 0)[0].Runs[0]
			r.Detail, r.Pending.Wants = tt.want, ""
			if !reflect.DeepEqual(got, r) {
				t.Errorf("the run logged = %+v, want %+v", got, r)
			}
		})
	}
}

// A reopened log continues its epoch and seq, and compares its first view
// with the last logged: a run gone meanwhile goes then, with its exit.
func TestReopened(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{})
	n.show(nil, run("pid:1:1", model.ActivityRunning), run("pid:2:2", model.ActivityRunning))
	before := l.Snapshot().Log
	l.Close()
	n.show(map[string]model.Exit{"pid:2:2": model.ExitOnPurpose}, run("pid:1:1", model.ActivityRunning))
	again := open(t, n, dir, Options{})
	after := again.Snapshot().Log
	recs := records(t, again, before.Seq)
	if after.Epoch != before.Epoch || after.Seq != before.Seq+1 || len(recs) != 1 || !slices.Equal(recs[0].Gone, []string{"pid:2:2"}) ||
		recs[0].Exits["pid:2:2"] != model.ExitOnPurpose {
		t.Errorf("reopened: %+v after %+v, records %+v", after, before, recs)
	}
}

// A run whose exit was reported before the node restarted goes with that
// exit, which the restarted node lost but the log kept.
func TestAnExitAcrossARestart(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{})
	n.show(nil, run("pid:1:1", model.ActivityRunning), run("pid:2:2", model.ActivityRunning))
	n.show(map[string]model.Exit{"pid:2:2": model.ExitOnPurpose}, run("pid:1:1", model.ActivityRunning), run("pid:2:2", model.ActivityRunning))
	before := l.Snapshot().Log
	l.Close()
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	again := open(t, n, dir, Options{})
	again.Snapshot()
	recs := records(t, again, before.Seq)
	if len(recs) != 1 || !slices.Equal(recs[0].Gone, []string{"pid:2:2"}) || recs[0].Exits["pid:2:2"] != model.ExitOnPurpose {
		t.Errorf("the run gone after the restart: %+v, want it gone on purpose", recs)
	}
}

// A crash-truncated last line is cut off; anything else unreadable moves
// the log aside and a new epoch begins at 1.
func TestALogAfterACrash(t *testing.T) {
	n, dir := newFake(), filepath.Join(t.TempDir(), "log")
	l := open(t, n, dir, Options{})
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	first := l.Snapshot().Log
	l.Close()
	seg := filepath.Join(dir, "1.jsonl")
	appendTo(t, seg, `{"Seq":2,"At":"2026-10-`)
	again := open(t, n, dir, Options{})
	if pos := again.Snapshot().Log; pos.Epoch != first.Epoch || pos.Seq != 1 {
		t.Errorf("after a line cut short: %+v, want %+v", pos, first)
	}
	if b, err := os.ReadFile(seg); err != nil || strings.Contains(string(b), `"Seq":2`) {
		t.Errorf("the line cut short is still there: %s, %v", b, err)
	}
	again.Close()

	appendTo(t, seg, "not a record\n")
	var logs strings.Builder
	anew := open(t, n, dir, Options{Log: slog.New(slog.NewTextHandler(&logs, nil))})
	n.show(nil, run("pid:9:9", model.ActivityRunning))
	pos := anew.Snapshot().Log
	if pos.Epoch == first.Epoch || pos.Seq != 1 || !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("a broken log: %+v, was %+v; log:\n%s", pos, first, logs.String())
	}
	aside, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "log.broken-*"))
	if err != nil || len(aside) != 1 {
		t.Errorf("moved aside: %v, %v", aside, err)
	}
	if recs := records(t, anew, 0); len(recs) != 1 || !slices.Equal(keys(recs[0].Runs), []string{"pid:9:9"}) {
		t.Errorf("the new epoch's records: %+v", recs)
	}
}

// A log file that fails to read isn't a broken log: Open fails and the log
// is kept as it is for a later Open.
func TestALogThatFailsToRead(t *testing.T) {
	for _, name := range []string{metaFile, "1.jsonl"} {
		t.Run(name, func(t *testing.T) {
			n, dir := newFake(), filepath.Join(t.TempDir(), "log")
			l := open(t, n, dir, Options{})
			n.show(nil, run("pid:1:1", model.ActivityRunning))
			first := l.Snapshot().Log
			l.Close()
			path := filepath.Join(dir, name)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := Open(n, Options{Dir: dir, Node: nodeID, Log: slog.New(slog.DiscardHandler)}); err == nil || errors.Is(err, errBroken) {
				t.Errorf("Open = %v, want it to fail as a file that fails to read", err)
			}
			if aside, err := filepath.Glob(filepath.Join(filepath.Dir(dir), "log.broken-*")); err != nil || len(aside) != 0 {
				t.Errorf("moved aside: %v, %v", aside, err)
			}
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if pos := open(t, n, dir, Options{}).Snapshot().Log; pos.Epoch != first.Epoch || pos.Seq != first.Seq {
				t.Errorf("read again: %+v, want %+v", pos, first)
			}
		})
	}
}

func appendTo(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// fill logs count records, flipping run pid:1:1 between running and needs
// you, and returns the last record's seq.
func fill(t *testing.T, n *fakeNode, l *Log, count int) uint64 {
	t.Helper()
	var seq uint64
	for i := range count {
		a := model.ActivityRunning
		if i%2 == 1 {
			a = model.ActivityNeedsYou
		}
		r := run("pid:1:1", a)
		r.Detail = strings.Repeat("x", 200)
		n.show(nil, r)
		seq = l.Snapshot().Log.Seq
	}
	return seq
}

// Fully acknowledged segments except the last fold into the base and are
// removed; a read after the base continues; pages hold at most their limit,
// with More set when others follow.
func TestAcknowledgedSegmentsAreFolded(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{SegmentSize: 8 << 10})
	last := fill(t, n, l, 40)
	segs, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(segs) < 3 {
		t.Fatalf("%d segments, want several", len(segs))
	}
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: l.LogInfo().Epoch, Seq: last}); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.jsonl")); len(left) != 1 {
		t.Errorf("segments left %v, want the last alone", left)
	}
	info := l.LogInfo()
	if info.Last != last || info.Acked != last || info.First == 0 || info.Follows != mine {
		t.Errorf("info %+v", info)
	}
	if page, err := l.ReadLog(t.Context(), node.LogQuery{Epoch: info.Epoch, After: info.First - 1, Limit: 2, View: true}); err != nil ||
		len(page.Records) != 2 || !page.More || page.View == nil || page.View.Seq != info.First-1 || page.Gap != nil {
		t.Errorf("a page after the base: %+v, %v", page, err)
	}
	if _, err := l.ReadLog(t.Context(), node.LogQuery{Epoch: info.Epoch, After: last + 1}); !errors.Is(err, node.ErrBadPosition) {
		t.Errorf("a read past the last record: %v", err)
	}
}

// Past the cap, unacknowledged records fold anyway, oldest first, and the
// base keeps the gap; a read at a seq the base passed gets the base's view
// and the gap.
func TestPastTheCap(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{SegmentSize: 2 << 10, Cap: 4 << 10})
	last := fill(t, n, l, 60)
	info := l.LogInfo()
	if info.First <= 1 || info.Last != last {
		t.Fatalf("info %+v: nothing was folded", info)
	}
	page, err := l.ReadLog(t.Context(), node.LogQuery{Epoch: info.Epoch, After: 3, Limit: maxPage, View: true})
	if err != nil || page.View == nil || page.View.Seq != info.First-1 || page.Gap == nil ||
		page.Gap.Records != int(info.First-1-3) || !strings.Contains(page.Gap.Why, "cap") {
		t.Fatalf("a read the base passed: %+v, %v", page, err)
	}
	if recs := decode(t, page); len(recs) == 0 || recs[0].Seq != info.First {
		t.Errorf("its records begin at %+v, want %d", recs, info.First)
	}
	l.Close()
	again := open(t, n, dir, Options{SegmentSize: 2 << 10, Cap: 4 << 10})
	if got := again.LogInfo(); got.First != info.First || got.Last != last || got.Epoch != info.Epoch {
		t.Errorf("reopened: %+v, was %+v", got, info)
	}
}

// The log follows the first attn to acknowledge it and refuses others,
// naming the one it follows; another epoch or a seq past the last is a bad
// position.
func TestOneAttnFollows(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{})
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	pos := l.Snapshot().Log
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: pos.Epoch, Seq: 1}); err != nil {
		t.Fatal(err)
	}
	if err := l.Ack(t.Context(), node.Ack{By: theirs, Epoch: pos.Epoch, Seq: 1}); !errors.Is(err, node.ErrFollowed) || !strings.Contains(err.Error(), mine) {
		t.Errorf("another attn's: %v", err)
	}
	for _, a := range []node.Ack{{By: mine, Epoch: "ffffffff", Seq: 1}, {By: mine, Epoch: pos.Epoch, Seq: 2}, {By: "", Epoch: pos.Epoch, Seq: 1}} {
		if err := l.Ack(t.Context(), a); !errors.Is(err, node.ErrBadPosition) {
			t.Errorf("Ack(%+v) = %v, want a bad place", a, err)
		}
	}
	l.Close()
	if got := open(t, n, dir, Options{}).LogInfo(); got.Follows != mine {
		t.Errorf("reopened, it follows %q", got.Follows)
	}
}

// A read of another epoch answers from the log's own epoch start, with a
// gap and no view (nothing was logged before it). A read naming no epoch
// reads the log's own.
func TestAReadOfAnotherEpoch(t *testing.T) {
	n := newFake()
	l := open(t, n, t.TempDir(), Options{})
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	l.Snapshot()
	page, err := l.ReadLog(t.Context(), node.LogQuery{Epoch: "ffffffff", After: 40, Limit: maxPage, View: true})
	if err != nil || page.Epoch != l.LogInfo().Epoch || page.View != nil || page.Gap == nil || len(page.Records) != 1 {
		t.Errorf("another epoch's read: %+v, %v", page, err)
	}
	if page, err := l.ReadLog(t.Context(), node.LogQuery{After: 1, Limit: maxPage, View: true}); err != nil || page.Gap != nil ||
		page.View == nil || page.View.Seq != 1 || len(page.Records) != 0 {
		t.Errorf("a read naming no epoch: %+v, %v", page, err)
	}
}

// A failed write is warned about once and retried at the next change; the
// record that lands carries the gap.
func TestAFailedWriteIsTriedAgain(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	var logs strings.Builder
	l := open(t, n, dir, Options{SegmentSize: 512, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	if pos := l.Snapshot().Log; pos.Seq != 0 {
		t.Errorf("a write that failed is at %+v", pos)
	}
	l.Snapshot()
	if strings.Count(logs.String(), "level=WARN") != 1 {
		t.Errorf("the failure said %d times:\n%s", strings.Count(logs.String(), "level=WARN"), logs.String())
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	n.show(nil, run("pid:1:1", model.ActivityNeedsYou))
	l.Snapshot()
	recs := records(t, l, 0)
	if len(recs) != 1 || recs[0].Gap == nil || !strings.Contains(recs[0].Gap.Why, "couldn't write its log") || recs[0].Runs[0].Activity != model.ActivityNeedsYou {
		t.Errorf("the record that landed: %+v", recs)
	}
}

// Run logs each observation as it happens, then signals.
func TestRunLogsEachObservation(t *testing.T) {
	n := newFake()
	l := open(t, n, t.TempDir(), Options{})
	ctx, cancel := context.WithCancel(t.Context())
	ran := make(chan error, 1)
	go func() { ran <- l.Run(ctx) }()
	n.show(nil, run("pid:1:1", model.ActivityRunning))
	n.changed <- struct{}{}
	<-l.Changed()
	if info := l.LogInfo(); info.Last != 1 {
		t.Errorf("after an observation: %+v", info)
	}
	cancel()
	if err := <-ran; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v", err)
	}
}

// A served node logs OpenCode runs as it does Claude's: a session keyed
// opencode:… (no pid) shown by a TUI pane appears in a record; a title change
// makes none; a different TUI pane makes one; it goes with OpenCode's exit,
// kept in the log; and live again under its key, it reappears whole.
func TestOpenCodeRuns(t *testing.T) {
	tui := func(key string, pid int) node.Pane {
		return node.Pane{Key: key, PID: pid, StartedAt: time.Unix(1791858000, 0).UTC()}
	}
	oc := node.Run{
		Key: "opencode:ses_a", Harness: model.HarnessOpenCode, Kind: model.KindInteractive, Activity: model.ActivityRunning,
		Pane: tui("pid:901:1791858000000000", 901), Conversation: node.Conversation{SessionID: "ses_a", Title: "a title"},
	}
	n := newFake()
	l := open(t, n, t.TempDir(), Options{})
	retitled := oc
	retitled.Conversation.Title = "another title"
	moved := retitled
	moved.Pane = tui("pid:902:1791858000000000", 902)
	for _, step := range []struct {
		exits map[string]model.Exit
		runs  []node.Run
	}{
		{nil, []node.Run{oc}},
		{nil, []node.Run{retitled}},
		{nil, []node.Run{moved}},
		{map[string]model.Exit{oc.Key: model.ExitOnPurpose}, nil},
		{nil, []node.Run{moved}},
	} {
		n.show(step.exits, step.runs...)
		l.Snapshot()
	}
	recs := records(t, l, 0)
	if len(recs) != 4 {
		t.Fatalf("%d records, want 4 (it appears, another TUI shows it, it goes, it is live again): %+v", len(recs), recs)
	}
	for i, want := range []node.Pane{oc.Pane, moved.Pane} {
		if len(recs[i].Runs) != 1 || recs[i].Runs[0].Key != oc.Key || recs[i].Runs[0].PID != 0 || recs[i].Runs[0].Pane != want {
			t.Errorf("record %d: %+v; want the run shown by %s", i, recs[i].Runs, want.Key)
		}
	}
	if !slices.Equal(recs[2].Gone, []string{oc.Key}) || recs[2].Exits[oc.Key] != model.ExitOnPurpose {
		t.Errorf("its end: %+v; want it gone, on purpose", recs[2])
	}
	if len(recs[3].Runs) != 1 || !reflect.DeepEqual(recs[3].Runs[0], moved) || len(recs[3].Gone) != 0 {
		t.Errorf("live again: %+v; want the run whole", recs[3])
	}
}

// A node that began again, whose harness has runs it can't see yet, logs none of
// those from before as gone, and names them in its snapshot: until each is
// shown, has an exit, goes on as another run, or the harness is seen whole. One
// shown since is gone as soon as it is.
func TestRunsNotSeenSinceTheNodeBegan(t *testing.T) {
	its := func(key, session, id string) node.Run {
		return node.Run{Key: key, Harness: model.HarnessCodex, RunID: id, Activity: model.ActivityNeedsYou, Conversation: node.Conversation{SessionID: session}}
	}
	asks, own, thread, other := its("pid:9:9", "", "r-000000000009"), its("pid:8:8", "s8", ""), its("codex:s7", "s7", ""), run("pid:1:1", model.ActivityRunning)
	health := func(unseen bool) node.Health {
		return node.Health{Harnesses: []node.HarnessHealth{looked.Harnesses[0], {Harness: model.HarnessCodex, LastSuccess: time.Unix(1791858000, 0), Unseen: unseen}}}
	}
	again := its("pid:10:10", "", asks.RunID)
	type step struct {
		what   string
		runs   []node.Run
		exits  map[string]model.Exit
		seen   bool
		unseen []string // as the snapshot has them
		gone   []string // logged at the step
	}
	for _, tt := range []struct {
		name  string
		steps []step
	}{
		{"shown again, then gone", []step{
			{"none seen", nil, nil, false, []string{"codex:s7", "pid:8:8", "pid:9:9"}, []string{"pid:1:1"}},
			{"one shown", []node.Run{asks}, nil, false, []string{"codex:s7", "pid:8:8"}, nil},
			{"it is gone", nil, nil, false, []string{"codex:s7", "pid:8:8"}, []string{"pid:9:9"}},
			{"all seen", nil, nil, true, nil, []string{"codex:s7", "pid:8:8"}},
		}},
		{"an exit", []step{
			{"one is known to have ended", []node.Run{other}, map[string]model.Exit{own.Key: model.ExitOnPurpose}, false, []string{"codex:s7", "pid:9:9"}, []string{"pid:8:8"}},
		}},
		{"another run", []step{
			{"a thread the server runs now, and a new process in attn's tmux", []node.Run{other, its("codex:s8", "s8", ""), again}, nil, false, []string{"codex:s7"}, []string{"pid:8:8", "pid:9:9"}},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, dir := newFake(), t.TempDir()
			l := open(t, n, dir, Options{})
			n.show(nil, asks, own, thread, other)
			n.health(health(false))
			if snap := l.Snapshot(); len(snap.Unseen) != 0 || len(records(t, l, 0)) != 1 {
				t.Fatalf("before: unseen %q", snap.Unseen)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			n.show(nil)
			n.health(node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude"}, {Harness: model.HarnessCodex}}})
			l = open(t, n, dir, Options{})
			if snap := l.Snapshot(); len(snap.Unseen) != 0 || snap.Log.Seq != 1 {
				t.Fatalf("not looked yet: unseen %q at %d", snap.Unseen, snap.Log.Seq)
			}
			for _, s := range tt.steps {
				n.show(s.exits, s.runs...)
				n.health(health(!s.seen))
				after := l.LogInfo().Last
				snap := l.Snapshot()
				var gone []string
				for _, rec := range records(t, l, after) {
					gone = append(gone, rec.Gone...)
				}
				if !slices.Equal(snap.Unseen, s.unseen) || !slices.Equal(gone, s.gone) {
					t.Errorf("%s: unseen %q, gone %q; want %q and %q", s.what, snap.Unseen, gone, s.unseen, s.gone)
				}
			}
		})
	}
}

func TestFoldClearsAndCompactsEntries(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{SegmentSize: 1 << 10})
	last := fill(t, n, l, 80)
	l.mu.RLock()
	capBefore := cap(l.entries)
	l.mu.RUnlock()
	if capBefore < 80 {
		t.Fatalf("cap before fold = %d, want >= 80", capBefore)
	}
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: l.LogInfo().Epoch, Seq: last}); err != nil {
		t.Fatal(err)
	}
	l.mu.RLock()
	capAfter, lenAfter := cap(l.entries), len(l.entries)
	l.mu.RUnlock()
	if capAfter >= capBefore {
		t.Errorf("entries slice not compacted after fold: len=%d cap=%d (was %d)", lenAfter, capAfter, capBefore)
	}
}

func TestConcurrentReadLogAndWrites(t *testing.T) {
	n, dir := newFake(), t.TempDir()
	l := open(t, n, dir, Options{SegmentSize: 2 << 10})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					info := l.LogInfo()
					_, _ = l.ReadLog(t.Context(), node.LogQuery{Epoch: info.Epoch, After: 0, Limit: 10})
				}
			}
		})
	}
	last := fill(t, n, l, 40)
	if err := l.Ack(t.Context(), node.Ack{By: mine, Epoch: l.LogInfo().Epoch, Seq: last}); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
}
