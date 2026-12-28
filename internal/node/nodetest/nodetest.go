// Package nodetest is the node contract's test suite: one suite over
// node.Node, run against a local node with fake harness, tmux and process
// table, reached either in process or served over the wire. Each case runs
// in a synctest bubble, so cadences, waits and long polls take no real time.
package nodetest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/node/nodelog"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// Wrap returns how a case reaches n: n itself, or n served and read back.
// It stops whatever it started with t.Cleanup.
type Wrap func(t *testing.T, n node.Node) node.Node

// InProcess reaches the node directly.
func InProcess(_ *testing.T, n node.Node) node.Node { return n }

// Run runs the suite, each case against its own node reached through wrap.
func Run(t *testing.T, wrap Wrap) {
	cases := []struct {
		name string
		run  func(*testing.T, Wrap)
	}{
		{"Handshake", handshake},
		{"SnapshotAfterRefresh", snapshotAfterRefresh},
		{"TwoHarnesses", twoHarnesses},
		{"ChangedAfterAnObservation", changedAfterAnObservation},
		{"SetWatchedSetsTheInterval", setWatchedSetsTheInterval},
		{"Process", process},
		{"ProcessOfARunShownByAPane", processOfAPane},
		{"ARunShownAmongItsPanesTabs", shownAmongTabs},
		{"Transcript", transcript},
		{"Search", search},
		{"WorkAndFacts", workAndFacts},
		{"Start", start},
		{"StartWithoutARuntime", startWithoutARuntime},
		{"StartThatExits", startThatExits},
		{"StartWhoseWaitEnds", startWhoseWaitEnds},
		{"StartOnAServedHarness", startServed},
		{"Interrupt", interrupt},
		{"Restart", restart},
		{"End", end},
		{"LeftBehind", leftBehind},
		{"Send", send},
		{"SendOntoAQueue", sendOntoAQueue},
		{"TheRuntime", theRuntime},
		{"LogAChangeAndTheSnapshotAtIt", logAChange},
		{"LogReadInPages", logPages},
		{"LogAcknowledged", logAcknowledged},
		{"LogReopened", logReopened},
		{"LogBegunAnew", logBegunAnew},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { c.run(t, wrap) })
		})
	}
}

// The fake harness's sessions.
const (
	session   = "00000000-0000-4000-8000-0000000000a1"
	unknown   = "00000000-0000-4000-8000-0000000000ff"
	listedPID = 1001
)

// listedStart is when the listed session's process began.
var listedStart = time.UnixMicro(1791858000123456)

// listed is the session the fake harness lists, needing you, with its
// spend.
func listed() node.Run {
	return node.Run{
		Key: node.ProcessKey(listedPID, listedStart), Harness: harnessID, PID: listedPID, StartedAt: listedStart,
		Kind: model.KindInteractive, Cwd: "/work/listed", Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone,
		Conversation: node.Conversation{SessionID: session, Title: "the listed one",
			Spent: &model.Spent{Input: 1200, Output: 340, Reasoning: 50, CacheRead: 300, CacheWrite: 10, CostUSD: 0.42}},
	}
}

// The pane that shows paned, and the server that runs it.
const (
	panePID   = 1101
	serverPID = 1201
)

// paned is a session with no process of its own, shown by its pane as the
// second of three tabs.
func paned() node.Run {
	return node.Run{
		Key: "fake:s2", Harness: harnessID, Kind: model.KindInteractive, Cwd: "/work/paned", Activity: model.ActivityRunning,
		Pane:         node.Pane{Key: node.ProcessKey(panePID, listedStart), PID: panePID, StartedAt: listedStart},
		Tab:          &model.Tab{N: 2, Of: 3},
		Conversation: node.Conversation{SessionID: "ses_fake0002"},
	}
}

// fixture is a local node with its fakes and the node a case reaches it
// as; for a logged node, its log in logDir; and stop, which stops the node.
type fixture struct {
	h      *fakeHarness
	served *servedHarness // the harness the node runs instead of h, when set
	queued *queuedHarness // another it may run so
	second *secondHarness // one the node runs beside it, when set
	rt     *fakeRuntime
	procs  *fakeProcesses
	local  *local.Node
	n      node.Node
	log    *nodelog.Log
	logDir string
	stop   func()
}

// setUp runs a local node whose harness lists runs, with a runtime when
// hosts is true, and reaches it through wrap.
func setUp(t *testing.T, wrap Wrap, hosts bool, runs ...node.Run) *fixture {
	t.Helper()
	fx := &fixture{procs: newProcesses()}
	if hosts {
		fx.rt = newRuntime(fx.procs)
	}
	fx.h = newHarness(fx.rt, fx.procs)
	for _, r := range runs {
		fx.h.list(r)
	}
	fx.start(t, wrap)
	return fx
}

// setUpServed is setUp with a runtime, its harness served (servedHarness).
func setUpServed(t *testing.T, wrap Wrap) *fixture {
	t.Helper()
	fx := &fixture{procs: newProcesses()}
	fx.rt = newRuntime(fx.procs)
	fx.h = newHarness(fx.rt, fx.procs)
	fx.served = &servedHarness{fakeHarness: fx.h, sessions: map[string]string{}}
	fx.start(t, wrap)
	return fx
}

// setUpLogged is setUp without a runtime, with the node logged in its own
// directory, in segments small enough to hold a record or two each.
func setUpLogged(t *testing.T, wrap Wrap, runs ...node.Run) *fixture {
	t.Helper()
	fx := &fixture{procs: newProcesses(), logDir: t.TempDir()}
	fx.h = newHarness(nil, fx.procs)
	for _, r := range runs {
		fx.h.list(r)
	}
	fx.start(t, wrap)
	return fx
}

// start runs a local node over the fixture's fakes, logged when it has a
// log directory, and reaches it through wrap. Calling it again restarts the
// node.
func (fx *fixture) start(t *testing.T, wrap Wrap) {
	t.Helper()
	opts := local.Options{Host: "fake-host", Log: slog.New(slog.DiscardHandler), Processes: fx.procs}
	if fx.rt != nil {
		opts.Runtime = fx.rt
	}
	var h harness.Harness = fx.h
	if fx.served != nil {
		h = fx.served
	}
	if fx.queued != nil {
		h = fx.queued
	}
	harnesses := []harness.Harness{h}
	if fx.second != nil {
		harnesses = append(harnesses, fx.second)
	}
	fx.local = local.New(harness.NewRegistry(harnesses...), opts)
	var n node.Node = fx.local
	if fx.logDir != "" {
		logged, err := nodelog.Open(fx.local, nodelog.Options{Dir: fx.logDir, Node: logNode, Log: slog.New(slog.DiscardHandler), SegmentSize: 1 << 10})
		if err != nil {
			t.Fatal(err)
		}
		fx.log, n = logged, logged
	}
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		if err := n.Run(ctx); !errors.Is(err, context.Canceled) {
			t.Errorf("the local node stopped: %v", err)
		}
	}()
	logged := fx.log
	fx.stop = sync.OnceFunc(func() {
		cancel()
		<-ran
		if logged == nil {
			return
		}
		if err := logged.Close(); err != nil {
			t.Errorf("close the node's log: %v", err)
		}
	})
	t.Cleanup(fx.stop)
	synctest.Wait()
	fx.n = wrap(t, n)
}

// eventually waits in the bubble, at most a minute, for done to hold.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 600 {
		if done() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: not after a minute", what)
}

// runOf finds the run with key in snap.
func runOf(snap node.Snapshot, key string) (node.Run, bool) {
	i := slices.IndexFunc(snap.Runs, func(r node.Run) bool { return r.Key == key })
	if i < 0 {
		return node.Run{}, false
	}
	return snap.Runs[i], true
}

// wantErr fails t unless err is want.
func wantErr(t *testing.T, call string, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", call, err, want)
	}
}

func handshake(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	got, want := fx.n.Info(), fx.local.Info()
	if got.ID == "" || got.Host != want.Host || !reflect.DeepEqual(got.Harnesses, want.Harnesses) || !slices.Equal(got.Capabilities, want.Capabilities) {
		t.Errorf("Info = %+v, want %+v but its id", got, want)
	}
	if !slices.Contains(got.Capabilities, "start") || len(got.Harnesses) != 1 || got.Harnesses[0].ID != harnessID {
		t.Errorf("Info = %+v, want the fake harness, and start", got)
	}
}

func snapshotAfterRefresh(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, listed())
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	snap := fx.n.Snapshot()
	want := listed()
	r, ok := runOf(snap, want.Key)
	if !ok || r.PID != want.PID || !r.StartedAt.Equal(want.StartedAt) || r.Kind != want.Kind || r.Cwd != want.Cwd ||
		r.Activity != want.Activity || r.Because != want.Because || r.Harness != harnessID ||
		r.Conversation.SessionID != want.Conversation.SessionID || r.Conversation.Title != want.Conversation.Title ||
		r.Conversation.Spent == nil || *r.Conversation.Spent != *want.Conversation.Spent {
		t.Errorf("the listed run = %+v (found %v), want %+v", r, ok, want)
	}
	if h := snap.Health.Harness(harnessID); h.Harness != harnessID || h.LastSuccess.IsZero() || h.Stale || h.Path != "/opt/fake/bin/fake" {
		t.Errorf("the fake's health = %+v", h)
	}
	if snap.Health.Interval != 15*time.Second {
		t.Errorf("interval %v, want the idle 15s", snap.Health.Interval)
	}
}

// A node of two harnesses names both, and each stands on its own: one that
// isn't installed is missing and has no runs, which is no failure; installed
// later, its runs show; failing, it alone goes stale, and a start of it says
// it isn't there.
func twoHarnesses(t *testing.T, wrap Wrap) {
	fx := &fixture{procs: newProcesses(), second: &secondHarness{}}
	fx.rt = newRuntime(fx.procs)
	fx.h = newHarness(fx.rt, fx.procs)
	fx.h.list(listed())
	fx.start(t, wrap)
	if got := fx.n.Info().HarnessIDs(); !slices.Equal(got, []string{harnessID, secondID}) {
		t.Fatalf("Info names %q", got)
	}
	look := func() node.Snapshot {
		t.Helper()
		time.Sleep(3 * time.Second) // past what Refresh takes for recent
		if err := fx.n.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		return fx.n.Snapshot()
	}
	shows := func(snap node.Snapshot, keys ...string) bool {
		if len(snap.Runs) != len(keys) {
			return false
		}
		return !slices.ContainsFunc(keys, func(k string) bool { _, ok := runOf(snap, k); return !ok })
	}

	snap := look()
	if h := snap.Health.Harness(secondID); !h.Missing() || h.ConsecutiveFailures != 0 || len(node.StaleIn(snap.Health)) != 0 || !shows(snap, listed().Key) {
		t.Errorf("not installed: %+v, runs %+v", h, snap.Runs)
	}
	other := spec()
	other.Harness = secondID
	_, err := fx.n.Start(t.Context(), other)
	wantErr(t, "Start of one not installed", err, node.ErrNotInstalled)

	its := node.Run{Key: "second:s1", Harness: secondID, Kind: model.KindInteractive, Cwd: "/work/second", Activity: model.ActivityRunning}
	fx.second.now(true, nil, its)
	snap = look()
	if h := snap.Health.Harness(secondID); h.Missing() || h.Path != "/opt/fake/bin/second" || !shows(snap, listed().Key, its.Key) {
		t.Errorf("installed since: %+v, runs %+v", h, snap.Runs)
	}

	fx.second.now(true, errors.New("its database is locked"))
	eventually(t, "the second goes stale", func() bool { snap = look(); return len(node.StaleIn(snap.Health)) > 0 })
	if got := node.StaleIn(snap.Health); !slices.Equal(got, []string{secondID}) || node.Stale(snap.Health) {
		t.Errorf("one failing: stale in %q", got)
	}
	if r, ok := runOf(snap, listed().Key); !ok || r.Activity != listed().Activity {
		t.Errorf("the other's run meanwhile: %+v (found %v)", r, ok)
	}
}

func changedAfterAnObservation(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, listed())
	synctest.Wait()
	for len(fx.n.Changed()) > 0 {
		<-fx.n.Changed()
	}
	// Of an observation that changed nothing, a node may tell or not: this Mac's
	// does, a host's log doesn't. One that changed something is always told of.
	updated := listed()
	updated.Detail = "changed"
	fx.h.list(updated)
	time.Sleep(3 * time.Second) // past what Refresh takes for recent
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fx.n.Changed():
	case <-time.After(5 * time.Second):
		t.Error("no Changed after an observation")
	}
}

func setWatchedSetsTheInterval(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false)
	fx.n.SetWatched(true)
	eventually(t, "watched", func() bool { return fx.n.Snapshot().Health.Interval == 2*time.Second })
	fx.n.SetWatched(false)
	eventually(t, "unwatched", func() bool { return fx.n.Snapshot().Health.Interval == 15*time.Second })
}

func process(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, listed())
	p, err := fx.n.Process(t.Context(), listed().Key)
	if err != nil || p.PID != listedPID || !p.StartedAt.Equal(listedStart) || p.Processes != 1 || p.MemoryBytes != 64<<20 || p.ReadAt.IsZero() {
		t.Errorf("Process = %+v, %v", p, err)
	}
	_, err = fx.n.Process(t.Context(), node.ProcessKey(999, listedStart))
	wantErr(t, "Process of no live run", err, node.ErrNoProcess)
}

// A run with no process of its own is read in the pane that shows it, with
// how many runs that pane shows, and in its harness's server.
func processOfAPane(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, paned())
	fx.h.serve(serverPID, listedStart)
	p, err := fx.n.Process(t.Context(), paned().Key)
	if err != nil || p.PID != panePID || p.Shows != 1 || p.Processes != 1 || p.Server == nil || p.Server.PID != serverPID ||
		p.Server.Processes != 1 || p.Server.MemoryBytes != 64<<20 || p.Server.ReadAt.IsZero() {
		t.Errorf("Process = %+v, %v", p, err)
	}
}

// A run shown among its pane's tabs says which tab it is.
func shownAmongTabs(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, paned())
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := paned()
	r, ok := runOf(fx.n.Snapshot(), want.Key)
	if !ok || r.Pane.Key != want.Pane.Key || r.Tab == nil || *r.Tab != *want.Tab {
		t.Errorf("the run its pane shows = %+v, tab %+v (found %v), want tab %+v", r, r.Tab, ok, *want.Tab)
	}
}

func transcript(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false)
	for _, id := range []string{"r1", "r2", "r3"} {
		fx.h.write(session, model.Record{ID: id, Kind: model.RecordText, Text: "words of " + id})
	}
	read := func(q node.TranscriptQuery) model.Transcript {
		t.Helper()
		q.Harness = harnessID
		if q.SessionID == "" {
			q.SessionID = session
		}
		tr, err := fx.n.Transcript(t.Context(), q)
		if err != nil {
			t.Fatalf("Transcript %+v: %v", q, err)
		}
		return tr
	}
	ids := func(tr model.Transcript) []string {
		out := make([]string, 0, len(tr.Records))
		for _, r := range tr.Records {
			out = append(out, r.ID)
		}
		return out
	}
	if tr := read(node.TranscriptQuery{Limit: 2}); !slices.Equal(ids(tr), []string{"r2", "r3"}) || tr.Start != "c1" || tr.End != "c3" || tr.Records[1].Text != "words of r3" {
		t.Errorf("its end: %+v", tr)
	}
	if tr := read(node.TranscriptQuery{Before: "c1"}); !slices.Equal(ids(tr), []string{"r1"}) {
		t.Errorf("before c1: %+v", tr)
	}
	if tr := read(node.TranscriptQuery{After: "c1"}); !slices.Equal(ids(tr), []string{"r2", "r3"}) || tr.End != "c3" {
		t.Errorf("after c1: %+v", tr)
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		fx.h.write(session, model.Record{ID: "r4", Kind: model.RecordPrompt})
	}()
	if tr := read(node.TranscriptQuery{After: "c3", Wait: 5 * time.Second}); !slices.Equal(ids(tr), []string{"r4"}) || tr.End != "c4" {
		t.Errorf("a wait a new record answers: %+v", tr)
	}
	began := time.Now()
	if tr := read(node.TranscriptQuery{After: "c4", Wait: 2 * time.Second}); len(tr.Records) != 0 || tr.End != "c4" || time.Since(began) != 2*time.Second {
		t.Errorf("a wait its time ends: %+v after %v", tr, time.Since(began))
	}
	if tr := read(node.TranscriptQuery{SessionID: unknown}); !tr.Missing || len(tr.Records) != 0 {
		t.Errorf("a conversation without a transcript: %+v", tr)
	}
	_, err := fx.n.Transcript(t.Context(), node.TranscriptQuery{Harness: harnessID, SessionID: session, Before: "not one"})
	wantErr(t, "Transcript before a cursor the node didn't make", err, node.ErrBadCursor)
}

func search(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false)
	fx.h.write(session, model.Record{ID: "r1", Kind: model.RecordPrompt, Text: "fix the token refresh"})
	fx.h.write(session, model.Record{ID: "r2", Kind: model.RecordText, Text: "it is the parser"})
	fx.h.write(session, model.Record{ID: "r3", Kind: model.RecordTool, Tool: &model.ToolCall{
		Name: "Bash", Input: "go test", Result: &model.ToolResult{Lines: 1, Head: []string{"Refreshed 2 tokens"}},
	}})
	find := func(q node.SearchQuery) model.Matches {
		t.Helper()
		q.Harness, q.SessionID = harnessID, cmp.Or(q.SessionID, session)
		m, err := fx.n.Search(t.Context(), q)
		if err != nil {
			t.Fatalf("Search %+v: %v", q, err)
		}
		return m
	}
	if m := find(node.SearchQuery{Search: "refresh TOKEN"}); m.SessionID != session || m.Total != 2 || m.InTools != 1 || m.End != "c3" || len(m.Matches) != 2 ||
		m.Matches[0].Record != "r1" || m.Matches[0].Tool || m.Matches[1].Record != "r3" || !m.Matches[1].Tool {
		t.Errorf("found %+v", m)
	}
	if m := find(node.SearchQuery{Search: "refresh", After: "c1"}); m.Total != 1 || m.Matches[0].Record != "r3" {
		t.Errorf("found after c1: %+v", m)
	}
	if m := find(node.SearchQuery{Search: "zebra"}); m.Total != 0 || m.Missing {
		t.Errorf("found of a word it doesn't hold: %+v", m)
	}
	if m := find(node.SearchQuery{Search: "refresh", SessionID: unknown}); !m.Missing || m.Total != 0 {
		t.Errorf("found in a conversation without a transcript: %+v", m)
	}
	_, err := fx.n.Search(t.Context(), node.SearchQuery{Harness: harnessID, SessionID: session, Search: "refresh", After: "not one"})
	wantErr(t, "Search after a cursor the node didn't make", err, node.ErrBadCursor)

	// A few go on at once; one more is refused, until one of them ends.
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	ended := make(chan error)
	slow := node.SearchQuery{Harness: harnessID, SessionID: session, Search: slowWord}
	for range 4 {
		go func() {
			_, err := fx.n.Search(ctx, slow)
			ended <- err
		}()
	}
	synctest.Wait()
	_, err = fx.n.Search(t.Context(), node.SearchQuery{Harness: harnessID, SessionID: session, Search: "refresh"})
	wantErr(t, "a fifth Search at once", err, node.ErrBusy)
	giveUp()
	for range 4 {
		if err := <-ended; err == nil {
			t.Error("a search given up on answered")
		}
	}
	synctest.Wait()
	if m := find(node.SearchQuery{Search: "refresh"}); m.Total != 2 {
		t.Errorf("found once they ended: %+v", m)
	}
}

func workAndFacts(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false)
	fx.h.write(session, model.Record{ID: "r1", Kind: model.RecordPrompt})
	since := time.UnixMilli(1791858000000)
	w, err := fx.n.Work(t.Context(), node.WorkQuery{Harness: harnessID, SessionID: session, Cwd: "/work"})
	if err != nil || len(w.Items) != 1 || w.Items[0].ID != "agent-1" || w.Running.Subagents != 1 || w.Missing {
		t.Errorf("Work = %+v, %v", w, err)
	}
	if w, err := fx.n.Work(t.Context(), node.WorkQuery{Harness: harnessID, SessionID: unknown}); err != nil || !w.Missing {
		t.Errorf("Work of a conversation without a transcript = %+v, %v", w, err)
	}
	f, err := fx.n.Facts(t.Context(), node.FactsQuery{Harness: harnessID, SessionID: session, Since: since})
	if err != nil || f.Prompt == nil || f.Prompt.Text != "fix the build" || f.ToolCalls.Count != 3 || !f.Since.Equal(since) || f.Missing ||
		f.Recap == nil || f.Recap.Text != "the build is fixed" || f.Recap.From != model.FromRecap {
		t.Errorf("Facts = %+v, %v", f, err)
	}
	if f, err := fx.n.Facts(t.Context(), node.FactsQuery{Harness: harnessID, SessionID: unknown}); err != nil || !f.Missing {
		t.Errorf("Facts of a conversation without a transcript = %+v, %v", f, err)
	}
}

// spec is a run for the fake to start.
func spec() node.RunSpec {
	return node.RunSpec{ID: "r-000000000001", Harness: harnessID, Dir: "/work/started", Args: []string{"--fake"}}
}

func start(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	first, err := fx.n.Start(t.Context(), spec())
	if err != nil || first.ID != spec().ID || first.Key == "" || first.Server != fmt.Sprintf("%d@%d", fakeServer.PID, fakeServer.Started.Unix()) {
		t.Fatalf("Start = %+v, %v", first, err)
	}
	again, err := fx.n.Start(t.Context(), spec())
	if err != nil || again != first {
		t.Errorf("Start again = %+v, %v; want %+v", again, err, first)
	}
	if hosted := fx.rt.hosted(); len(hosted) != 1 {
		t.Errorf("the runtime hosts %+v, want the run once", hosted)
	}
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, ok := runOf(fx.n.Snapshot(), first.Key); !ok || r.RunID != spec().ID {
		t.Errorf("the run started: %+v (found %v)", r, ok)
	}
}

func startWithoutARuntime(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false)
	_, err := fx.n.Start(t.Context(), spec())
	wantErr(t, "Start on a node without a runtime", err, node.ErrCantStart)
}

func startThatExits(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	fx.rt.exits = true
	_, err := fx.n.Start(t.Context(), spec())
	wantErr(t, "Start of a run that exits as it starts", err, node.ErrExited)
}

// startWhoseWaitEnds: a start whose ctx ends before its run shows returns
// the run without its key, saying nothing of whether it started.
func startWhoseWaitEnds(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	fx.h.mu.Lock()
	fx.h.slow = true
	fx.h.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if s, err := fx.n.Start(ctx, spec()); err != nil || s.ID != spec().ID || s.Key != "" {
		t.Errorf("Start = %+v, %v; want the run without its key", s, err)
	}
}

// startServed: a start on a harness whose sessions live in its server
// mints the session, gets the harness ready, and answers with the run its
// pane shows on screen, never one among its tabs. A resume mints nothing.
func startServed(t *testing.T, wrap Wrap) {
	fx := setUpServed(t, wrap)
	s, err := fx.n.Start(t.Context(), spec())
	if err != nil || s.Key != "fake:ses_minted1" {
		t.Fatalf("Start = %+v, %v; want the minted session's run", s, err)
	}
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	snap := fx.n.Snapshot()
	r, ok := runOf(snap, "fake:ses_minted1")
	if !ok || r.RunID != spec().ID || r.PID != 0 || !r.Pane.Screen || r.Pane.RunID != spec().ID {
		t.Errorf("the run on its pane's screen: %+v (found %v)", r, ok)
	}
	if tab, ok := runOf(snap, "fake:tab-ses_minted1"); !ok || tab.RunID != "" || tab.Pane.Screen || tab.Pane.RunID != spec().ID {
		t.Errorf("the run among its pane's tabs: %+v (found %v)", tab, ok)
	}
	resume := spec()
	resume.ID, resume.Resume = "r-000000000002", "ses_given"
	if s, err := fx.n.Start(t.Context(), resume); err != nil || s.Key != "fake:ses_given" {
		t.Errorf("a resume = %+v, %v", s, err)
	}
	fx.served.mu.Lock()
	defer fx.served.mu.Unlock()
	if fx.served.minted != 1 || !slices.Equal(fx.served.readied, []string{spec().ID, resume.ID}) {
		t.Errorf("minted %d, readied %v", fx.served.minted, fx.served.readied)
	}
}

// interrupt reaches the harness, while its server runs; a harness that
// can't stop a turn apart from its client is ErrNoHarness.
func interrupt(t *testing.T, wrap Wrap) {
	plain := setUp(t, wrap, false)
	_, err := plain.n.Interrupt(t.Context(), node.InterruptSpec{Harness: harnessID, Session: "ses_fake0002"})
	wantErr(t, "Interrupt on a harness that can't", err, node.ErrNoHarness)

	fx := setUpServed(t, wrap)
	_, err = fx.n.Interrupt(t.Context(), node.InterruptSpec{Harness: harnessID, Session: "ses_fake0002"})
	wantErr(t, "Interrupt with no server", err, node.ErrNoProcess)
	fx.h.serve(serverPID, listedStart)
	for session, want := range map[string]bool{"ses_fake0002": true, "ses_idle": false} {
		if got, err := fx.n.Interrupt(t.Context(), node.InterruptSpec{Harness: harnessID, Session: session}); got != want || err != nil {
			t.Errorf("Interrupt %s = %v, %v; want %v", session, got, err, want)
		}
	}
}

func restart(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true, listed())
	_, err := fx.n.Restart(t.Context(), node.RestartSpec{RunSpec: spec(), Replace: listed().Key})
	wantErr(t, "Restart of a run the runtime doesn't hold", err, node.ErrNoRun)
}

func end(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, listed())
	wantErr(t, "End of a key that names no process", fx.n.End(t.Context(), "bg:job1"), node.ErrNoRun)
	if err := fx.n.End(t.Context(), node.ProcessKey(4242, listedStart)); err != nil {
		t.Errorf("End of a process that had ended: %v", err)
	}
	if err := fx.n.End(t.Context(), listed().Key); err != nil {
		t.Errorf("End of a live process: %v", err)
	}
	if _, err := fx.procs.Start(listedPID); err == nil {
		t.Error("the process End ended still runs")
	}
}

func leftBehind(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, false, listed())
	_, err := fx.n.LeftBehind(t.Context(), node.ProcessKey(999, listedStart), nil)
	wantErr(t, "LeftBehind of no process", err, node.ErrNoProcess)
	_, err = fx.n.LeftBehind(t.Context(), listed().Key, nil)
	wantErr(t, "LeftBehind of a process without an environment to read", err, node.ErrNoEnv)
	fx.procs.mu.Lock()
	fx.procs.env[listedPID] = []string{"EDITOR=vi", "GOFLAGS=-mod=mod", "SECRET=kept"}
	fx.procs.mu.Unlock()
	names, err := fx.n.LeftBehind(t.Context(), listed().Key, []string{"EDITOR=vi", "SECRET=other"})
	if err != nil || !slices.Equal(names, []string{"GOFLAGS", "SECRET"}) {
		t.Errorf("LeftBehind = %q, %v", names, err)
	}
}

func send(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	fx.rt.mu.Lock()
	fx.rt.sendErr["r-gone"] = tmux.ErrNoSession
	fx.rt.sendErr["r-shown"] = tmux.ErrAttached
	fx.rt.sendErr["r-working"] = tmux.ErrNotReady
	fx.rt.sendErr["r-half"] = fmt.Errorf("pasted half: %w", tmux.ErrMaybeTyped)
	fx.rt.mu.Unlock()
	for run, want := range map[string]error{
		"r-gone": node.ErrNoRun, "r-shown": node.ErrAttached, "r-working": node.ErrNotReady, "r-half": node.ErrMaybeTyped,
	} {
		wantErr(t, "Send to "+run, fx.n.Send(t.Context(), run, node.Reply{ID: "o-1", Text: "hello"}), want)
	}
	if err := fx.n.Send(t.Context(), "r-ready", node.Reply{ID: "o-2", Text: "carry on"}); err != nil {
		t.Errorf("Send: %v", err)
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if !slices.Equal(fx.rt.sent, []string{"r-ready carry on"}) {
		t.Errorf("typed %q", fx.rt.sent)
	}
}

// sendOntoAQueue: a reply for a harness that keeps a queue goes there, is taken
// back when it isn't taken, and the snapshot says so.
func sendOntoAQueue(t *testing.T, wrap Wrap) {
	fx := &fixture{procs: newProcesses()}
	fx.rt = newRuntime(fx.procs)
	fx.h = newHarness(fx.rt, fx.procs)
	fx.queued = &queuedHarness{fakeHarness: fx.h}
	fx.start(t, wrap)
	run, err := fx.n.Start(t.Context(), spec())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []error{node.ErrNotBegun, node.ErrHeld} {
		fx.queued.refuse(want)
		wantErr(t, "Send of what the harness refuses", fx.n.Send(t.Context(), run.ID, node.Reply{ID: "o-1", Text: "hello"}), want)
	}
	fx.queued.refuse(nil)
	if err := fx.n.Send(t.Context(), run.ID, node.Reply{ID: "o-2", Text: "carry on"}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := fx.queued.on(); !slices.Equal(got, []string{session + " carry on"}) || len(fx.rt.sent) != 0 {
		t.Errorf("on the queue %q, typed %q", got, fx.rt.sent)
	}
	time.Sleep(2 * node.QueueWait)
	if err := fx.n.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	ends := fx.n.Snapshot().Replies[run.Key]
	unsent := node.ReplyEnd{ID: "o-1", How: node.ReplyUnsent}
	if !slices.Equal(ends, []node.ReplyEnd{unsent, unsent, {ID: "o-2", How: node.ReplyNotTaken}}) {
		t.Errorf("replies %+v, want two unsent, then one not taken", ends)
	}
	if got := fx.queued.on(); len(got) != 0 {
		t.Errorf("left on the queue: %q", got)
	}
}

// theRuntime: Hosting, Hint, StatusLines, Stop, EndIdle and ServerGone.
func theRuntime(t *testing.T, wrap Wrap) {
	fx := setUp(t, wrap, true)
	if _, err := fx.rt.Create(t.Context(), tmux.Spec{ID: "r-1"}); err != nil {
		t.Fatal(err)
	}
	server := fmt.Sprintf("%d@%d", fakeServer.PID, fakeServer.Started.Unix())
	if h, err := fx.n.Hosting(t.Context()); err != nil || h.Server != server || !slices.Equal(h.Runs, []string{"r-1"}) {
		t.Errorf("Hosting = %+v, %v", h, err)
	}
	hints := map[string]string{"r-1": "2 others need you"}
	if err := fx.n.Hint(t.Context(), hints); err != nil {
		t.Errorf("Hint: %v", err)
	}
	if err := fx.n.StatusLines(t.Context(), model.StatusLineBoard, model.ViewFull); err != nil {
		t.Errorf("StatusLines: %v", err)
	}
	if ended, err := fx.n.EndIdle(t.Context()); err != nil || ended {
		t.Errorf("EndIdle while it hosts a run = %v, %v", ended, err)
	}
	if err := fx.n.Stop(t.Context(), "r-1"); err != nil {
		t.Errorf("Stop: %v", err)
	}
	// One whose harness quits on ctrl+c ends so, on its own once asked.
	if _, err := fx.rt.Create(t.Context(), tmux.Spec{ID: "r-2", Quits: true}); err != nil {
		t.Fatal(err)
	}
	if err := fx.n.Stop(t.Context(), "r-2"); err != nil {
		t.Errorf("Stop of one that quits: %v", err)
	}
	eventually(t, "the run to quit", func() bool {
		h, err := fx.n.Hosting(t.Context())
		return err == nil && len(h.Runs) == 0
	})
	if ended, err := fx.n.EndIdle(t.Context()); err != nil || !ended {
		t.Errorf("EndIdle once it hosts nothing = %v, %v", ended, err)
	}
	if gone, err := fx.n.ServerGone(server); err != nil || gone {
		t.Errorf("ServerGone of the server = %v, %v", gone, err)
	}
	if gone, err := fx.n.ServerGone(fmt.Sprintf("%d@%d", fakeServer.PID+1, fakeServer.Started.Unix())); err != nil || !gone {
		t.Errorf("ServerGone of another = %v, %v", gone, err)
	}
	fx.rt.mu.Lock()
	defer fx.rt.mu.Unlock()
	if !reflect.DeepEqual(fx.rt.hinted, hints) || !slices.Equal(fx.rt.lines, []model.StatusLine{model.StatusLineBoard}) ||
		!slices.Equal(fx.rt.views, []model.View{model.ViewFull}) || len(fx.rt.sessions) != 0 || !slices.Equal(fx.rt.killed, []string{"r-1"}) {
		t.Errorf("the runtime was told hints %v, lines %v in %v, hosts %v and hung up %v", fx.rt.hinted, fx.rt.lines, fx.rt.views, fx.rt.sessions, fx.rt.killed)
	}
}
