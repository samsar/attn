package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

var (
	testStart = time.Date(2026, 10, 2, 11, 0, 0, 0, time.UTC)
	testNow   = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
)

// fakeNode is a node.Node the tests drive: its snapshot is set by hand, and
// Refresh returns at once unless block is set, when it waits for its
// context.
type fakeNode struct {
	mu   sync.Mutex
	snap node.Snapshot
	// refuses answers Refuses, when set (refusing nothing otherwise);
	// interrupt answers Interrupt, when set (a harness that can't
	// otherwise), and interrupts is what Interrupt was asked.
	refuses    func(harness string, argv []string) string
	interrupt  func(node.InterruptSpec) (bool, error)
	interrupts []node.InterruptSpec
	// recall answers Recall, when set (it can't say otherwise), and recalls is
	// what Recall was asked.
	recall  func(node.LostRun) (node.Recalled, error)
	recalls []node.LostRun
	// harnesses is the harnesses the node's handshake lists; testHarnesses when
	// unset.
	harnesses []node.HarnessInfo
	refreshes int
	block     bool
	sees      []node.Run // what a Look finds, when set, unless lookErr fails it
	looked    func()     // called with mu held as a Look ends, when set
	// ready answers ReadyEnd and ReadyRestart, when set (ready otherwise).
	ready     func() error
	watched   []bool
	ingested  []model.HookEvent
	processes map[string]model.Process // by run key
	readErr   error                    // what Process fails with, when set
	changed   chan struct{}
	// transcripts reads transcripts, when set (missing otherwise), and
	// queries are what Transcript was asked.
	transcripts interface {
		Read(context.Context, node.TranscriptQuery) (model.Transcript, error)
	}
	queries []node.TranscriptQuery
	// searches is what Search was asked.
	searches []node.SearchQuery
	// works reads background work, when set (missing otherwise), and
	// workQueries are what Work was asked.
	works interface {
		Work(context.Context, node.WorkQuery) (model.Work, error)
	}
	workQueries []node.WorkQuery
	// facts reads what conversations say since a time, when set (missing
	// otherwise), and factQueries are what Facts was asked.
	facts interface {
		Facts(context.Context, node.FactsQuery) (model.Facts, error)
	}
	factQueries []node.FactsQuery
	// start answers Start, when set (the run unseen otherwise), and
	// starts is what Start was asked.
	start  func(context.Context, node.RunSpec) (node.Started, error)
	starts []node.RunSpec
	// restart answers Restart, when set (the run unseen otherwise), and
	// restarts is what Restart was asked.
	restart  func(context.Context, node.RestartSpec) (node.Started, error)
	restarts []node.RestartSpec
	// send answers Send, when set (typed otherwise), and sends is what
	// Send was asked, each run then its text.
	send  func(ctx context.Context, run string, r node.Reply) error
	sends []string
	// hosting is what Hosting answers (no server when unset) and hostingErr its
	// error; endIdles counts EndIdle calls, and idleEnds says whether one ends
	// the server.
	hosting    node.Hosting
	hostingErr error
	endIdles   int
	idleEnds   bool
	// running is the servers whose process runs, by name, which ServerGone says
	// aren't gone (every other is); stops is what Stop was asked, each run
	// leaving hosting unless stopErr fails it, or it quits in its own time.
	running map[string]bool
	gone    func(process string) (bool, error) // ServerGone, unless nil
	stops   []string
	stopErr error
	quits   bool
	// hinted is what Hint was told, call by call, unless hintErr fails it; lines
	// and views are what StatusLines was told, unless linesErr fails it.
	hinted   []map[string]string
	hintErr  error
	lines    []model.StatusLine
	views    []model.View
	linesErr error
	lookErr  error
	looks    int
	// leftBehind is what LeftBehind names for every run, unless leftBehindErr
	// fails it; ended is what End was asked, answered by end when set (else
	// ended at once).
	leftBehind    []string
	leftBehindErr error
	ended         []string
	end           func(ctx context.Context) error
}

func newFakeNode(runs ...node.Run) *fakeNode {
	return &fakeNode{
		snap:    node.Snapshot{Runs: runs, Health: nodeHealth(2*time.Second, node.HarnessHealth{LastAttempt: testNow, LastSuccess: testNow})},
		changed: make(chan struct{}, 1),
	}
}

// testHarnesses is the harnesses the fake node runs: Claude, with every part
// of the harness interface.
var testHarnesses = []node.HarnessInfo{{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "usage", "versions", "restart", "move", "reply"}}}

func (n *fakeNode) Info() node.Info {
	n.mu.Lock()
	defer n.mu.Unlock()
	harnesses := n.harnesses
	if harnesses == nil {
		harnesses = testHarnesses
	}
	return node.Info{ID: "local", Host: "test-mac", Harnesses: harnesses}
}
func (n *fakeNode) Snapshot() node.Snapshot {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.snap
}
func (n *fakeNode) Changed() <-chan struct{} { return n.changed }
func (n *fakeNode) SetWatched(w bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.watched = append(n.watched, w)
}
func (n *fakeNode) Refresh(ctx context.Context) error {
	n.mu.Lock()
	n.refreshes++
	block := n.block
	n.mu.Unlock()
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

// Look finds what sees says, which a Refresh, content with the last look,
// doesn't.
func (n *fakeNode) Look(context.Context, string) error {
	n.mu.Lock()
	n.looks++
	err, sees := n.lookErr, n.sees
	if n.looked != nil {
		n.looked()
	}
	n.mu.Unlock()
	if err == nil && sees != nil {
		n.set(sees...)
	}
	return err
}

func (n *fakeNode) ReadyEnd(context.Context, string) error {
	n.mu.Lock()
	ready := n.ready
	n.mu.Unlock()
	if ready == nil {
		return nil
	}
	return ready()
}

func (n *fakeNode) ReadyRestart(ctx context.Context, spec node.RestartSpec) (func(context.Context) (node.Started, error), error) {
	return func(ctx context.Context) (node.Started, error) { return n.Restart(ctx, spec) }, n.ReadyEnd(ctx, spec.Replace)
}

func (*fakeNode) Run(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (n *fakeNode) Ingest(e model.HookEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ingested = append(n.ingested, e)
}

func (n *fakeNode) Process(_ context.Context, run string) (model.Process, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.readErr != nil {
		return model.Process{}, n.readErr
	}
	p, ok := n.processes[run]
	if !ok {
		return model.Process{}, node.ErrNoProcess
	}
	return p, nil
}

// runs refuses a query of a harness the node doesn't run, as a node does.
func (n *fakeNode) runs(harness string) error {
	if !slices.ContainsFunc(n.Info().Harnesses, func(h node.HarnessInfo) bool { return h.ID == harness }) {
		return fmt.Errorf("%w: %q", node.ErrNoHarness, harness)
	}
	return nil
}

func (n *fakeNode) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	if err := n.runs(q.Harness); err != nil {
		return model.Transcript{}, err
	}
	n.mu.Lock()
	n.queries = append(n.queries, q)
	r := n.transcripts
	n.mu.Unlock()
	if r == nil {
		return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: true}, nil
	}
	return r.Read(ctx, q)
}

func (n *fakeNode) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	if err := n.runs(q.Harness); err != nil {
		return model.Matches{}, err
	}
	n.mu.Lock()
	n.searches = append(n.searches, q)
	r, ok := n.transcripts.(interface {
		Search(context.Context, node.SearchQuery) (model.Matches, error)
	})
	n.mu.Unlock()
	if !ok {
		return model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}, Missing: true}, nil
	}
	return r.Search(ctx, q)
}

func (n *fakeNode) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	if err := n.runs(q.Harness); err != nil {
		return model.Facts{}, err
	}
	n.mu.Lock()
	n.factQueries = append(n.factQueries, q)
	r := n.facts
	n.mu.Unlock()
	if r == nil {
		return model.Facts{SessionID: q.SessionID, Since: q.Since, Missing: true}, nil
	}
	return r.Facts(ctx, q)
}

func (n *fakeNode) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	if err := n.runs(q.Harness); err != nil {
		return model.Work{}, err
	}
	n.mu.Lock()
	n.workQueries = append(n.workQueries, q)
	r := n.works
	n.mu.Unlock()
	if r == nil {
		return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}, Missing: true}, nil
	}
	return r.Work(ctx, q)
}

func (n *fakeNode) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	n.mu.Lock()
	n.starts = append(n.starts, spec)
	start := n.start
	n.mu.Unlock()
	switch {
	case start != nil:
		return start(ctx, spec)
	case runHost(spec.ID) != model.HostLocal:
		return node.Started{ID: spec.ID, Server: server1}, nil // a host's node says at least where
	}
	return node.Started{ID: spec.ID}, nil
}

func (n *fakeNode) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	n.mu.Lock()
	n.restarts = append(n.restarts, spec)
	restart := n.restart
	n.mu.Unlock()
	if restart == nil {
		return node.Started{ID: spec.ID}, nil
	}
	return restart(ctx, spec)
}

func (n *fakeNode) End(ctx context.Context, run string) error {
	n.mu.Lock()
	n.ended = append(n.ended, run)
	end := n.end
	n.mu.Unlock()
	if end == nil {
		return nil
	}
	return end(ctx)
}

func (n *fakeNode) LeftBehind(context.Context, string, []string) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.leftBehindErr != nil {
		return nil, n.leftBehindErr
	}
	return slices.Clone(n.leftBehind), nil
}

// Restarts is every run Restart was asked to start again, in order.
func (n *fakeNode) Restarts() []node.RestartSpec {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.restarts)
}

func (n *fakeNode) Send(ctx context.Context, run string, r node.Reply) error {
	n.mu.Lock()
	n.sends = append(n.sends, run+" "+r.Text)
	send := n.send
	n.mu.Unlock()
	if send == nil {
		return nil
	}
	return send(ctx, run, r)
}

// Starts is every run Start was asked to start, in order.
func (n *fakeNode) Starts() []node.RunSpec {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.starts)
}

func (n *fakeNode) Hosting(context.Context) (node.Hosting, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	h := n.hosting
	h.Runs = slices.Clone(h.Runs)
	return h, n.hostingErr
}

func (n *fakeNode) Interrupt(_ context.Context, spec node.InterruptSpec) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.interrupts = append(n.interrupts, spec)
	if n.interrupt == nil {
		return false, node.ErrNoHarness
	}
	return n.interrupt(spec)
}

func (n *fakeNode) Refuses(harness string, argv []string) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.refuses == nil {
		return "", false
	}
	return n.refuses(harness, argv), true
}

func (*fakeNode) Carried(string, []string) ([]string, bool) { return nil, false }

func (n *fakeNode) Recall(_ context.Context, run node.LostRun) (node.Recalled, error) {
	n.mu.Lock()
	n.recalls = append(n.recalls, run)
	recall := n.recall
	n.mu.Unlock()
	if recall == nil {
		return node.Recalled{}, errors.ErrUnsupported
	}
	return recall(run)
}

func (n *fakeNode) Stop(_ context.Context, run string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.stops = append(n.stops, run)
	if n.stopErr != nil || n.quits {
		return n.stopErr
	}
	n.hosting.Runs = slices.DeleteFunc(n.hosting.Runs, func(id string) bool { return id == run })
	return nil
}

func (n *fakeNode) ServerGone(server string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.gone != nil {
		return n.gone(server)
	}
	return !n.running[server], nil
}

func (n *fakeNode) Hint(_ context.Context, hints map[string]string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hinted = append(n.hinted, maps.Clone(hints))
	return n.hintErr
}

// hints is what Hint was told, call by call.
func (n *fakeNode) hints() []map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.hinted)
}

func (n *fakeNode) StatusLines(_ context.Context, setting model.StatusLine, view model.View) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lines, n.views = append(n.lines, setting), append(n.views, view)
	return n.linesErr
}

// toldLines is what StatusLines was told, call by call.
func (n *fakeNode) toldLines() []model.StatusLine {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lines)
}

// toldViews is the views StatusLines was told, call by call.
func (n *fakeNode) toldViews() []model.View {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.views)
}

func (n *fakeNode) EndIdle(context.Context) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.endIdles++
	return n.idleEnds, nil
}

func (n *fakeNode) set(runs ...node.Run) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.snap.Runs = runs
}

func (n *fakeNode) watchedCalls() []bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]bool(nil), n.watched...)
}

func testRun(key string, a model.Activity, b model.Because) node.Run {
	return node.Run{
		Key: key, Harness: "claude", PID: 100, Kind: model.KindInteractive, Cwd: "/Users/test/projects/" + key,
		Conversation: node.Conversation{SessionID: "00000000-0000-4000-8000-000000000001", Title: "title " + key},
		Activity:     a, Because: b, Detail: "detail " + key,
	}
}

// fixture is a Server over a fakeNode, with its log captured and its keys
// read from config, a config.yaml of the test's.
type fixture struct {
	srv    *Server
	node   *fakeNode
	log    *bytes.Buffer
	config string
	clock  *testClock
}

// testClock is the clock a fixture's server reads, from any goroutine, which its
// test moves meanwhile.
type testClock struct{ now atomic.Pointer[time.Time] }

func (c *testClock) time() time.Time { return *c.now.Load() }

func (c *testClock) set(now time.Time) { c.now.Store(&now) }

// at has the server's clock say testNow and d.
func (f *fixture) at(d time.Duration) { f.clock.set(testNow.Add(d)) }

// nodeHealth is the health of a node observing Claude every interval.
func nodeHealth(interval time.Duration, h node.HarnessHealth) node.Health {
	h.Harness = "claude"
	return node.Health{Interval: interval, Harnesses: []node.HarnessHealth{h}}
}

// withClaude is h with its Claude health changed by change, on a copy of
// its harnesses' health so h's stays unchanged.
func withClaude(h node.Health, change func(*node.HarnessHealth)) node.Health {
	h.Harnesses = slices.Clone(h.Harnesses)
	for i := range h.Harnesses {
		if h.Harnesses[i].Harness == "claude" {
			change(&h.Harnesses[i])
		}
	}
	return h
}

func newFixture(t *testing.T, edit func(*Options), runs ...node.Run) *fixture {
	t.Helper()
	n := newFakeNode(runs...)
	var logBuf bytes.Buffer
	clock := new(testClock)
	clock.set(testNow)
	path := filepath.Join(t.TempDir(), "config.yaml")
	opts := Options{
		Node:    n,
		State:   newTestState(t, sqlitetest.Open(t)),
		Keys:    config.Load(path, keys.Defaults(state.Actions()), slog.New(slog.DiscardHandler), func() time.Time { return testNow }),
		Health:  testHealth,
		Log:     slog.New(slog.NewJSONHandler(&logBuf, nil)),
		Now:     clock.time,
		Library: library.Open(filepath.Join(t.TempDir(), "library"), func() time.Time { return testNow }),
	}
	if edit != nil {
		edit(&opts)
	}
	srv := New(opts)
	srv.Sync()
	return &fixture{srv: srv, node: n, log: &logBuf, config: path, clock: clock}
}

// newTestState is the state the fixture serves, over db.
func newTestState(t *testing.T, db store.Store, edit ...func(*state.Options)) *state.State {
	t.Helper()
	opts := state.Options{
		Start: testStart, NodeID: "local", HomeDir: "/Users/test",
		Daemon:          model.DaemonInfo{PID: 42, Version: "test", StartedAt: testStart, Home: "/tmp/attn", Socket: "/tmp/attn/attn.sock", Executable: &testExecutable},
		ClaudeConfigDir: "/Users/test/.claude",
		Harnesses:       testHarnesses,
		DefaultHarness:  "claude",
		Store:           db,
		Log:             slog.New(slog.DiscardHandler),
	}
	for _, e := range edit {
		e(&opts)
	}
	st, err := state.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (f *fixture) do(t *testing.T, method, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, method, path, header, "")
}

func (f *fixture) send(t *testing.T, method, path string, header http.Header, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	maps.Copy(req.Header, header)
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// post takes action on run key's agent under idempotency key idemKey, with
// body as its JSON params.
func (f *fixture) post(t *testing.T, key, action, idemKey, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := http.Header{"Idempotency-Key": {idemKey}}
	if body != "" {
		h.Set("Content-Type", "application/json")
	}
	return f.send(t, http.MethodPost, "/v1/agents/"+state.AgentID("local", key)+"/actions/"+action, h, body)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder, contentType string) T {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != contentType {
		t.Fatalf("Content-Type = %q, want %q (body %s)", got, contentType, rec.Body)
	}
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return v
}

func TestHealthz(t *testing.T) {
	f := newFixture(t, nil)
	rec := f.do(t, http.MethodGet, "/v1/healthz", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	h := decode[model.Health](t, rec, "application/json")
	if h.Executable == nil || *h.Executable != testExecutable {
		t.Errorf("health names executable %+v, want %+v", h.Executable, testExecutable)
	}
	h.Executable = testHealth.Executable
	if h != testHealth {
		t.Errorf("health = %+v, want %+v", h, testHealth)
	}
}

// testExecutable is the file the fixture's daemon says it runs.
var testExecutable = model.Executable{Path: "/opt/test/attn", Device: 16777230, Inode: 101835941}

// testHealth is the fixture daemon's identity and build.
var testHealth = model.Health{
	Status: "ok", PID: 42, Home: "/tmp/attn", Version: "test", StartedAt: testStart,
	Executable: &testExecutable, Schema: 3,
}

func TestStatusHandler(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityRunning, ""))
	// A run the state hasn't seen: status refreshes first, as the board does.
	f.node.set(testRun("a", model.ActivityRunning, ""), testRun("b", model.ActivityRunning, ""))
	rec := f.do(t, http.MethodGet, "/v1/status", nil)
	st := decode[model.Status](t, rec, "application/json")
	if st.Trust.Level != model.TrustOK || st.Trust.Summary != "all 2 agents reporting" || st.Watchers != 0 || st.Daemon.PID != 42 {
		t.Errorf("status = %+v", st)
	}
	if f.node.refreshes != 1 {
		t.Errorf("%d refreshes, want 1 before the read", f.node.refreshes)
	}
}

func TestBoardHandler(t *testing.T) {
	f := newFixture(t, nil)
	// A run the state hasn't seen: the read itself syncs.
	f.node.set(testRun("a", model.ActivityNeedsYou, model.BecauseApproval), testRun("b", model.ActivityRunning, ""))
	rec := f.do(t, http.MethodGet, "/v1/views/board", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	b := decode[model.Board](t, rec, "application/json")
	if b.Counts.Total != 2 || len(b.Columns) != 4 || b.Columns[0].Count != 1 || b.Columns[1].Count != 1 {
		t.Errorf("board = %+v", b)
	}
	if f.node.refreshes != 1 {
		t.Errorf("%d refreshes, want 1 before the read", f.node.refreshes)
	}
}

// The board's search narrows each column to the agents it matches, which
// each column counts beside its total; the counts stay the board's. Without
// a search every agent is there and each column matches them all.
func TestBoardSearchHandler(t *testing.T) {
	f := newFixture(t, nil)
	f.node.set(testRun("a", model.ActivityNeedsYou, model.BecauseApproval), testRun("b", model.ActivityNeedsYou, model.BecauseTurnDone), testRun("c", model.ActivityRunning, ""))
	b := decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board?search=PROJECTS%2Fb", nil), "application/json")
	if b.Search != "PROJECTS/b" || b.Counts.Total != 3 || b.Columns[0].Count != 2 || b.Columns[0].Matching != 1 || len(b.Columns[0].Rows) != 1 ||
		b.Columns[0].Rows[0].ID != state.AgentID("local", "b") || b.Columns[1].Count != 1 || b.Columns[1].Matching != 0 || len(b.Columns[1].Rows) != 0 {
		t.Errorf("searched board = %+v", b)
	}
	b = decode[model.Board](t, f.do(t, http.MethodGet, "/v1/views/board", nil), "application/json")
	if b.Search != "" || b.Columns[0].Matching != 2 || len(b.Columns[0].Rows) != 2 || b.Columns[1].Matching != 1 {
		t.Errorf("board = %+v", b)
	}
}

// A poll slower than the refresh timeout isn't an error: the read gets
// the last state.
func TestBoardRefreshTimeout(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.RefreshTimeout = 50 * time.Millisecond }, testRun("a", model.ActivityRunning, ""))
	f.node.block = true
	start := time.Now()
	rec := f.do(t, http.MethodGet, "/v1/views/board", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the read waited %s", d)
	}
	if b := decode[model.Board](t, rec, "application/json"); b.Counts.Total != 1 {
		t.Errorf("board = %+v", b)
	}
}

// The Archived view: the agents off the board, refreshed first as the board
// is, narrowed by the search parameter.
func TestArchivedHandler(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityNeedsYou, model.BecauseTurnDone), testRun("b", model.ActivityNeedsYou, model.BecauseTurnDone))
	for _, key := range []string{"a", "b"} {
		if rec := f.post(t, key, "done", "k-"+key, ""); rec.Code != http.StatusOK {
			t.Fatalf("done %s: %d %s", key, rec.Code, rec.Body)
		}
	}
	rec := f.do(t, http.MethodGet, "/v1/views/archived?search=projects%2Fa", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	v := decode[model.Archived](t, rec, "application/json")
	if v.View != "archived" || v.Search != "projects/a" || v.Total != 2 || v.Matching != 1 || len(v.Agents) != 1 ||
		v.Agents[0].ID != state.AgentID("local", "a") || v.Agents[0].Left == nil || v.Agents[0].Left.How != model.LeftMarkedDone {
		t.Errorf("archived = %+v", v)
	}
	if f.node.refreshes == 0 {
		t.Error("no refresh before the read")
	}
}

func TestAgentsHandler(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityEnded, ""), testRun("b", model.ActivityRunning, ""))
	rec := f.do(t, http.MethodGet, "/v1/agents", nil)
	l := decode[model.AgentList](t, rec, "application/json")
	if len(l.Agents) != 2 || l.Agents[1].Activity != model.ActivityEnded || l.Seq != f.srv.opts.State.Seq() {
		t.Errorf("agents = %+v", l)
	}
	if f.node.refreshes != 1 {
		t.Errorf("%d refreshes", f.node.refreshes)
	}
}

// One agent as its view shows it, refreshed first as the board is, with the
// machine it runs on.
func TestAgentHandler(t *testing.T) {
	f := newFixture(t, nil)
	f.node.set(testRun("a", model.ActivityRunning, ""))
	rec := f.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "a"), nil)
	d := decode[model.AgentDetail](t, rec, "application/json")
	if d.Agent.Title != "title a" || d.Conversations != 1 || d.Conversation != 1 || d.HostName != "test-mac" {
		t.Errorf("detail = %+v", d)
	}
	if f.node.refreshes != 1 {
		t.Errorf("%d refreshes, want 1 before the read", f.node.refreshes)
	}
	rec = f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff", nil)
	if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusNotFound || p.Detail != "no agent a-ffffffffffff" {
		t.Errorf("an unknown agent: %d %+v", rec.Code, p)
	}
}

// An agent's process usage is the node's read of its live run; an agent
// without one has none, and a failed read is a server error.
func TestProcessHandler(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityRunning, ""), testRun("b", model.ActivityRunning, ""))
	read := model.Process{PID: 100, Processes: 3, CPUPercent: 12.5, MemoryBytes: 412 << 20, ReadAt: testNow}
	f.node.mu.Lock()
	f.node.processes = map[string]model.Process{"a": read}
	f.node.mu.Unlock()
	rec := f.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "a")+"/process", nil)
	if p := decode[model.Process](t, rec, "application/json"); p.PID != 100 || p.Processes != 3 || p.CPUPercent != 12.5 {
		t.Errorf("process = %+v", p)
	}
	b := state.AgentID("local", "b")
	for path, want := range map[string]string{
		"/v1/agents/" + b + "/process":      b + " has no live process",
		"/v1/agents/a-ffffffffffff/process": "no agent a-ffffffffffff",
	} {
		rec := f.do(t, http.MethodGet, path, nil)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != http.StatusNotFound || p.Detail != want {
			t.Errorf("%s: %d %+v", path, rec.Code, p)
		}
	}
	f.node.mu.Lock()
	f.node.readErr = errors.New("list the processes: operation not permitted")
	f.node.mu.Unlock()
	if rec := f.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "a")+"/process", nil); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failed read: %d %s", rec.Code, rec.Body)
	}
}

// An agent attn can't look up is a server failure, not "no process": the
// view would stop reading, saying its process ended.
func TestProcessOfAnAgentThatCantBeRead(t *testing.T) {
	db := &failingStore{Store: sqlitetest.Open(t)}
	f := newFixture(t, func(o *Options) { o.State = newTestState(t, db) })
	unreadable := errors.New("disk I/O error")
	db.failing.Store(&unreadable)
	if rec := f.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff/process", nil); rec.Code != http.StatusInternalServerError {
		t.Errorf("status %d: %s", rec.Code, rec.Body)
	}
}

// A client that leaves while its processes are read (a first read takes a
// second) gets nothing, and the log has no error: nothing failed.
func TestProcessReadAbandoned(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityRunning, ""))
	f.node.mu.Lock()
	f.node.readErr = context.Canceled
	f.node.mu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/agents/"+state.AgentID("local", "a")+"/process", nil)
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	if rec.Body.Len() != 0 || strings.Contains(f.log.String(), `"level":"ERROR"`) {
		t.Errorf("answered %d %s; log:\n%s", rec.Code, rec.Body, f.log)
	}
}

func TestProblems(t *testing.T) {
	f := newFixture(t, nil)
	tests := []struct {
		method, path string
		status       int
		typ, detail  string
		allow        string
	}{
		{http.MethodGet, "/v1/views/inbox", 404, problemNotFound, `view "inbox" not found`, ""},
		{http.MethodGet, "/v1/nope", 404, problemNotFound, "no route for /v1/nope", ""},
		{http.MethodPost, "/v1/healthz", 405, problemMethodNotAllowed, "POST /v1/healthz is not allowed; use GET, HEAD", "GET, HEAD"},
		{http.MethodDelete, "/v1/views/board", 405, problemMethodNotAllowed, "DELETE /v1/views/board is not allowed; use GET, HEAD", "GET, HEAD"},
		{http.MethodGet, "/v1/watch?since=abc", 400, problemBadRequest, `since must be a sequence number, not "abc"`, ""},
		{http.MethodGet, "/v1/hosts/local/reach", 400, problemNotAMachine, "local is this machine, not a provider's machine", ""},
		{http.MethodPost, "/v1/hosts/local/look", 400, problemNotAMachine, "local is this machine, not a provider's machine", ""},
	}
	for _, tt := range tests {
		rec := f.do(t, tt.method, tt.path, nil)
		if rec.Code != tt.status {
			t.Errorf("%s %s: status %d, want %d", tt.method, tt.path, rec.Code, tt.status)
			continue
		}
		p := decode[model.Problem](t, rec, "application/problem+json")
		path, _, _ := strings.Cut(tt.path, "?")
		if p.Type != tt.typ || p.Status != tt.status || p.Detail != tt.detail || p.Instance != path || p.Title != problemTitles[tt.typ] {
			t.Errorf("%s %s: problem %+v", tt.method, tt.path, p)
		}
		if p.RequestID == "" || p.RequestID != rec.Header().Get("X-Request-Id") {
			t.Errorf("%s %s: request id %q, header %q", tt.method, tt.path, p.RequestID, rec.Header().Get("X-Request-Id"))
		}
		if got := rec.Header().Get("Allow"); got != tt.allow {
			t.Errorf("%s %s: Allow %q, want %q", tt.method, tt.path, got, tt.allow)
		}
	}
}

func TestRequestID(t *testing.T) {
	f := newFixture(t, nil)
	rec := f.do(t, http.MethodGet, "/v1/healthz", http.Header{"X-Request-Id": {"cli-1.2_3"}})
	if got := rec.Header().Get("X-Request-Id"); got != "cli-1.2_3" {
		t.Errorf("request id %q, want the client's", got)
	}
	for _, bad := range []string{"", "has space", strings.Repeat("x", 65), "évil"} {
		rec := f.do(t, http.MethodGet, "/v1/healthz", http.Header{"X-Request-Id": {bad}})
		if got := rec.Header().Get("X-Request-Id"); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(got) {
			t.Errorf("for %q the request id is %q, want 16 random hex", bad, got)
		}
	}
}

// HEAD answers like GET without a body, on the real server (a recorder
// would keep the body net/http drops).
func TestHead(t *testing.T) {
	f := newFixture(t, nil)
	c := f.serveSocket(t)
	for _, path := range []string{"/v1/healthz", "/v1/status", "/v1/views/board", "/v1/agents"} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodHead, "http://attn"+path, nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAll(t, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || body != "" || resp.Header.Get("Content-Type") != "application/json" {
			t.Errorf("HEAD %s: status %d, %q, body %q", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
	}
}

func TestPanicIsAProblem(t *testing.T) {
	f := newFixture(t, nil)
	h := withRequestID(f.srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/status", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	p := decode[model.Problem](t, rec, "application/problem+json")
	if p.Type != problemInternal {
		t.Errorf("problem %+v", p)
	}
	logs := f.log.String()
	if strings.Count(logs, `"level":"ERROR"`) != 1 || !strings.Contains(logs, `"panic":"boom"`) || !strings.Contains(logs, "goroutine") || !strings.Contains(logs, p.RequestID) {
		t.Errorf("want one ERROR line with the panic, the stack and the request id: %s", logs)
	}

	abort := f.srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler { //nolint:errorlint // comparing the recovered sentinel
			t.Errorf("recovered %v, want http.ErrAbortHandler passed on", v)
		}
	}()
	abort.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
}

func TestEncodeFailureIsALogged500(t *testing.T) {
	f := newFixture(t, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
	f.srv.writeJSON(rec, req, math.Inf(1))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d", rec.Code)
	}
	if p := decode[model.Problem](t, rec, "application/problem+json"); p.Type != problemInternal || !strings.Contains(p.Detail, "encode response") {
		t.Errorf("problem %+v", p)
	}
	if n := strings.Count(f.log.String(), `"level":"ERROR"`); n != 1 {
		t.Errorf("%d ERROR lines, want 1: %s", n, f.log)
	}
}

// serveSocket serves the fixture's API on a unix socket in a short temp
// dir (darwin caps socket paths at 103 bytes) and returns an HTTP client
// that dials it.
func (f *fixture) serveSocket(t *testing.T) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "attn.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- f.srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.srv.Shutdown(ctx)
		if err := <-served; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHookIsTakenIn(t *testing.T) {
	f := newFixture(t, nil)
	body := `{"v":1,"id":"e1","at":"2026-10-02T12:00:00Z","event":"Stop","session_id":"s1","ancestry":["pid:1:1"],"newer_field":true}`
	rec := f.send(t, http.MethodPost, "/v1/hooks", nil, body)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	f.node.mu.Lock()
	defer f.node.mu.Unlock()
	want := model.HookEvent{V: 1, ID: "e1", At: testNow, Event: "Stop", SessionID: "s1", Ancestry: []string{"pid:1:1"}}
	if len(f.node.ingested) != 1 || !reflect.DeepEqual(f.node.ingested[0], want) {
		t.Errorf("ingested %+v", f.node.ingested)
	}
}

func TestHookRefusals(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":      "{",
		"a newer shape": `{"v":2,"event":"Stop"}`,
		"no event":      `{"v":1}`,
		"too large":     `{"v":1,"event":"Stop","wants":"` + strings.Repeat("x", maxHookBody) + `"}`,
	} {
		f := newFixture(t, nil)
		rec := f.send(t, http.MethodPost, "/v1/hooks", nil, body)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
		if len(f.node.ingested) != 0 {
			t.Errorf("%s: taken in", name)
		}
	}
}

// claudeUsage is Claude's account at testNow, its 5-hour window used so much.
func claudeUsage(five float64) model.AccountUsage {
	return model.AccountUsage{Harness: "claude", ConfigDir: "/Users/test/.claude", Limits: []model.UsageLimit{{
		ID: "claude", ReportedAt: testNow, Windows: []model.LimitWindow{
			{Slot: "five_hour", Minutes: 300, UsedPercent: &five, ResetsAt: testNow.Add(2 * time.Hour)},
			{Slot: "seven_day", Minutes: 10080, UsedPercent: new(34.0), ResetsAt: testNow.Add(100 * time.Hour)},
		},
	}}}.At(testNow)
}

// The usage is the node's latest, applied as the request comes in: every
// account as the node has it, none before it has any.
func TestUsageServesTheLatest(t *testing.T) {
	f := newFixture(t, nil)
	usage := func() string { return f.do(t, http.MethodGet, "/v1/usage", nil).Body.String() }
	if got := strings.TrimSpace(usage()); got != `{"accounts":[]}` {
		t.Errorf("before the node has any usage: %s", got)
	}
	f.node.mu.Lock()
	f.node.snap.Usage = []model.AccountUsage{claudeUsage(61.4), {Harness: "other", ConfigDir: "/o", Limits: []model.UsageLimit{{ID: "main", Windows: []model.LimitWindow{{Slot: "primary"}}}}}}
	f.node.mu.Unlock()
	const want = `{"accounts":[{"harness":"claude","config_dir":"/Users/test/.claude",` +
		`"limits":[{"id":"claude","reported_at":"2026-10-02T12:00:00Z","windows":[` +
		`{"slot":"five_hour","minutes":300,"used_percent":61.4,"resets_at":"2026-10-02T14:00:00Z"},` +
		`{"slot":"seven_day","minutes":10080,"used_percent":34,"resets_at":"2026-10-06T16:00:00Z"}]}],` +
		`"five_hour":{"used_percent":61.4,"resets_at":"2026-10-02T14:00:00Z","reported_at":"2026-10-02T12:00:00Z"},` +
		`"seven_day":{"used_percent":34,"resets_at":"2026-10-06T16:00:00Z","reported_at":"2026-10-02T12:00:00Z"}},` +
		`{"harness":"other","config_dir":"/o","limits":[{"id":"main","windows":[{"slot":"primary"}]}]}]}`
	if got := strings.TrimSpace(usage()); got != want {
		t.Errorf("usage\n%s\nwant\n%s", got, want)
	}
}

// refresher answers a refresh of the usage with what fetch says.
type refresher func(ctx context.Context) []model.UsageFetch

func (r refresher) RefreshUsage(ctx context.Context) []model.UsageFetch { return r(ctx) }

// What came of a refresh is answered as the node has it, once it has; a daemon
// that stops meanwhile doesn't wait for it.
func TestRefreshUsage(t *testing.T) {
	const path = "/v1/usage/refresh"
	fetches := []model.UsageFetch{{Harness: "claude", Fetched: true}, {Harness: "fake", Error: "no answer"}}
	f := newFixture(t, func(o *Options) { o.Usage = refresher(func(context.Context) []model.UsageFetch { return fetches }) })
	if got := decode[model.UsageRefresh](t, f.send(t, http.MethodPost, path, nil, ""), "application/json"); !reflect.DeepEqual(got.Harnesses, fetches) {
		t.Errorf("answered %+v", got)
	}
	f = newFixture(t, nil)
	if got := f.send(t, http.MethodPost, path, nil, "").Body.String(); strings.TrimSpace(got) != `{"harnesses":[]}` {
		t.Errorf("with none to refresh: %s", got)
	}
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, func(o *Options) {
			o.Usage = refresher(func(ctx context.Context) []model.UsageFetch {
				<-ctx.Done()
				return []model.UsageFetch{{Harness: "claude", Error: ctx.Err().Error()}}
			})
		})
		answered := make(chan model.UsageRefresh, 1)
		go func() {
			answered <- decode[model.UsageRefresh](t, f.send(t, http.MethodPost, path, nil, ""), "application/json")
		}()
		synctest.Wait()
		if err := f.srv.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
		if got := <-answered; got.Harnesses[0].Error != "context canceled" {
			t.Errorf("as the daemon stops: %+v", got)
		}
	})
}
