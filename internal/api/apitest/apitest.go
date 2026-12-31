// Package apitest serves the daemon's real API over a unix socket in a
// short temporary directory, for tests of the packages that talk to it
// (internal/client, cmd, internal/ui/tui), the way net/http/httptest runs
// servers. Node is a node the test drives by hand. It is test support
// only: depguard keeps production code from importing it.
package apitest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/executable"
	attnhome "github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/library"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store/sqlite"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
	"github.com/samsar/attn/internal/version"
)

// Server is a running API and what it serves.
type Server struct {
	// Home is a directory laid out like an attn home: the socket is
	// Home/attn.sock.
	Home   string
	Socket string
	Client *client.Client
	API    *api.Server
	State  *state.State
	Node   *Node
	// Keys are the keys the API serves, from Home/config.yaml.
	Keys *config.Keys

	apiOpts api.Options
	ln      net.Listener
	cancel  context.CancelFunc
	done    chan struct{}
}

// Options adjust what Start serves.
type Options struct {
	// Start is the daemon start time; its milliseconds begin the change
	// sequence. Zero means now.
	Start time.Time
	// Now is the API's clock.
	Now func() time.Time
	// API adjusts the API's options before it is built.
	API func(*api.Options)
	// Hosts makes the node start runs: resume on an agent whose process has
	// ended resumes it in the node's runtime.
	Hosts bool
	// Default is the harness runs start on when none is asked for; "" is Claude.
	Default string
	// Chief builds the chief of staff's desk the API serves, in the home it is
	// given; none when nil.
	Chief func(attnhome.Home) *chief.Desk
}

// Start serves the API over n until the test ends.
func Start(t testing.TB, n *Node, opts Options) *Server {
	t.Helper()
	// Darwin caps socket paths at 103 bytes, and t.TempDir() under
	// $TMPDIR with a long test name passes that.
	home, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Errorf("remove test home: %v", err)
		}
	})
	start := opts.Start
	if start.IsZero() {
		start = time.Now()
	}
	socket := filepath.Join(home, "attn.sock")
	// The daemon is this build, as for a daemon a command starts.
	exe, err := executable.Self()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := sqlite.Schema()
	if err != nil {
		t.Fatal(err)
	}
	health := model.Health{
		Status: "ok", PID: os.Getpid(), Home: home, Version: version.Version, StartedAt: start,
		Executable: &exe, Schema: schema,
	}
	var desk *chief.Desk
	if opts.Chief != nil {
		desk = opts.Chief(attnhome.Home{Path: home})
	}
	db := sqlitetest.Open(t)
	ks := config.Load(filepath.Join(home, "config.yaml"), keys.Defaults(state.Actions()), slog.New(slog.DiscardHandler), time.Now)
	st, err := state.New(state.Options{
		Start:   start,
		NodeID:  "local",
		HomeDir: "/Users/test",
		Daemon: model.DaemonInfo{
			PID: health.PID, Version: health.Version, StartedAt: start, Home: home, Socket: socket, Executable: &exe,
		},
		ClaudeConfigDir: "/Users/test/.claude",
		Hosts:           opts.Hosts,
		Harnesses:       n.Info().Harnesses,
		DefaultHarness:  cmp.Or(opts.Default, state.HarnessClaude),
		ChiefHome:       chiefHome(desk),
		ChiefSetting:    ks.Chief,
		Scrub:           chief.Scrub,
		Store:           db,
		Log:             slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	apiOpts := api.Options{Node: n, State: st, Keys: ks, Health: health, Now: opts.Now, Log: slog.New(slog.DiscardHandler), Chief: desk,
		Library: library.Open(attnhome.Home{Path: home}.Library(), time.Now)}
	if desk != nil {
		apiOpts.Memory = db
	}
	if opts.API != nil {
		opts.API(&apiOpts)
	}
	s := &Server{Home: home, Socket: socket, Client: client.New(socket), State: st, Node: n, Keys: ks, apiOpts: apiOpts}
	s.Restart(t)
	t.Cleanup(func() { s.Stop(t) })
	return s
}

// chiefHome is desk's home, "" for none.
func chiefHome(desk *chief.Desk) string {
	if desk == nil {
		return ""
	}
	return desk.Home()
}

// Restart serves a new API on the socket after Stop, as a restarted daemon
// would, over the same state. Start calls it first.
func (s *Server) Restart(t testing.TB) {
	t.Helper()
	s.API = api.New(s.apiOpts)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.ln, s.cancel, s.done = ln, cancel, make(chan struct{})
	s.API.Sync()
	go s.API.Follow(ctx)
	go s.API.RunTimers(ctx)
	go s.API.RunTasks(ctx)
	go func() {
		defer close(s.done)
		if err := s.API.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("serve: %v", err)
		}
	}()
}

// Stop shuts the API down, closing its watch streams; closing the
// listener removes the socket.
func (s *Server) Stop(t testing.TB) {
	t.Helper()
	if s.ln == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.API.Shutdown(ctx); err != nil {
		t.Errorf("shutdown: %v", err)
	}
	s.cancel()
	<-s.done
	s.ln = nil
}

// Node is a node.Node whose snapshot the test sets. Refresh returns at
// once, as for a node that has just observed.
type Node struct {
	mu        sync.Mutex
	snap      node.Snapshot
	watched   []bool // every SetWatched call, in order
	refreshes int
	ingested  []model.HookEvent
	processes map[string]model.Process // by run key
	readErr   error                    // what Process fails with, when set
	changed   chan struct{}
	// transcripts reads conversations' transcripts, when set; queries
	// are what Transcript was asked, in order.
	transcripts Transcripts
	queries     []node.TranscriptQuery
	// works reads conversations' background work, and facts what they
	// say since a time, when set.
	works Works
	facts Facts
	// start answers Start, when set; starts is what Start was asked.
	start  func(context.Context, node.RunSpec) (node.Started, error)
	starts []node.RunSpec
	// send answers Send, when set; sent is what Send was asked.
	send func(ctx context.Context, run, text string) error
	sent []Sent
	// restart answers Restart, when set; restarts is what Restart was
	// asked.
	restart  func(context.Context, node.RestartSpec) (node.Started, error)
	restarts []node.RestartSpec
	// end answers End, when set; ended is what End was asked. leftBehind
	// answers LeftBehind, when set; envs is the environments it was
	// asked to compare.
	end        func(ctx context.Context, run string) error
	ended      []string
	leftBehind func(run string, env []string) ([]string, error)
	envs       [][]string
	// hosting answers Hosting, when set; endIdles counts EndIdle calls.
	hosting  func(context.Context) (node.Hosting, error)
	endIdles int
	// hinted is what Hint was told, call by call; hintErr what it fails
	// with, when set.
	hinted  []map[string]string
	hintErr error
	// lines and views are every setting and view StatusLines was told.
	lines []model.StatusLine
	views []model.View
	// interrupt answers Interrupt, when set; interrupts is what Interrupt
	// was asked. refuses answers Refuses, when set.
	interrupt  func(context.Context, node.InterruptSpec) (bool, error)
	interrupts []node.InterruptSpec
	refuses    func(harness string, argv []string) string
	// others are the harnesses the node runs beside Claude.
	others []node.HarnessInfo
}

// Sent is what Send was asked: the run, by its id, and the text.
type Sent struct {
	Run, Text string
}

// Transcripts reads transcripts: the Claude adapter's reader over a
// test's config dir, say.
type Transcripts interface {
	Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error)
}

// Searcher is a Transcripts that searches them too, as an adapter does.
type Searcher interface {
	Search(ctx context.Context, q node.SearchQuery) (model.Matches, error)
}

// Works reads conversations' background work: the Claude adapter's
// transcript reader over a test's config dir, say.
type Works interface {
	Work(ctx context.Context, q node.WorkQuery) (model.Work, error)
}

// Facts reads what conversations say since a time: the Claude adapter's
// transcript reader over a test's config dir, say.
type Facts interface {
	Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error)
}

// NewNode returns a node whose snapshot is snap.
func NewNode(snap node.Snapshot) *Node {
	return &Node{snap: snap, changed: make(chan struct{}, 1)}
}

// Set replaces the snapshot and signals a change, as an observation would.
func (n *Node) Set(snap node.Snapshot) {
	n.mu.Lock()
	n.snap = snap
	n.mu.Unlock()
	select {
	case n.changed <- struct{}{}:
	default:
	}
}

// Watched is every value SetWatched was called with, in order.
func (n *Node) Watched() []bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]bool(nil), n.watched...)
}

// Refreshes counts Refresh calls.
func (n *Node) Refreshes() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.refreshes
}

// Info is the node's handshake: Claude Code its one harness (others beside it
// after WithHarness), with the parts of the harness interface
// each adapter has that the node serves (including transcripts, by which a
// client reads the harness's sessions, as the daemon's status lists them).
func (n *Node) Info() node.Info {
	n.mu.Lock()
	defer n.mu.Unlock()
	harnesses := slices.Concat([]node.HarnessInfo{{ID: "claude", Name: "Claude Code",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "usage", "versions", "restart", "move", "reply"}}}, n.others)
	return node.Info{ID: "local", Host: "test", Harnesses: harnesses, Capabilities: []string{"runs", "conversations", "titles"}}
}

// WithOpenCode has the node run OpenCode beside Claude. Call it before
// Start, which reads the handshake.
func (n *Node) WithOpenCode() {
	n.WithHarness(node.HarnessInfo{ID: "opencode", Name: "OpenCode",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt", "restart", "move", "reply", "queue"}})
}

// WithHarness has the node run h beside Claude. Call it before Start, which
// reads the handshake.
func (n *Node) WithHarness(h node.HarnessInfo) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.others = append(n.others, h)
}

func (n *Node) Snapshot() node.Snapshot {
	n.mu.Lock()
	defer n.mu.Unlock()
	snap := n.snap
	snap.Runs = append([]node.Run(nil), n.snap.Runs...)
	return snap
}

func (n *Node) Changed() <-chan struct{} { return n.changed }

func (n *Node) SetWatched(watched bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.watched = append(n.watched, watched)
}

func (n *Node) Refresh(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refreshes++
	return nil
}

func (*Node) Run(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// Ingest keeps e, for Ingested.
func (n *Node) Ingest(e model.HookEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ingested = append(n.ingested, e)
}

// SetProcess has Process answer p for run.
func (n *Node) SetProcess(run string, p model.Process) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.processes == nil {
		n.processes = map[string]model.Process{}
	}
	n.processes[run] = p
}

// FailProcesses has Process fail with err, for every run; nil undoes it.
func (n *Node) FailProcesses(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.readErr = err
}

// Process is what SetProcess set for run, or node.ErrNoProcess, unless
// FailProcesses set an error.
func (n *Node) Process(_ context.Context, run string) (model.Process, error) {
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

// SetTranscripts has Transcript read through r, and Search where r is a
// Searcher.
func (n *Node) SetTranscripts(r Transcripts) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.transcripts = r
}

// Transcript reads through what SetTranscripts set; without it, every
// conversation is missing.
func (n *Node) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	n.mu.Lock()
	n.queries = append(n.queries, q)
	r := n.transcripts
	n.mu.Unlock()
	if r == nil {
		return model.Transcript{SessionID: q.SessionID, Records: []model.Record{}, Missing: true}, nil
	}
	return r.Read(ctx, q)
}

// Search searches through what SetTranscripts set; without a Searcher, every
// conversation is missing.
func (n *Node) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	n.mu.Lock()
	r, ok := n.transcripts.(Searcher)
	n.mu.Unlock()
	if !ok {
		return model.Matches{SessionID: q.SessionID, Matches: []model.Match{}, Missing: true}, nil
	}
	return r.Search(ctx, q)
}

// SetWork has Work read through r.
func (n *Node) SetWork(r Works) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.works = r
}

// Work reads through what SetWork set; without it, every conversation is
// missing.
func (n *Node) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	n.mu.Lock()
	r := n.works
	n.mu.Unlock()
	if r == nil {
		return model.Work{SessionID: q.SessionID, Items: []model.WorkItem{}, Missing: true}, nil
	}
	return r.Work(ctx, q)
}

// SetFacts has Facts read through r.
func (n *Node) SetFacts(r Facts) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.facts = r
}

// Facts reads through what SetFacts set; without it, every conversation
// is missing.
func (n *Node) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	n.mu.Lock()
	r := n.facts
	n.mu.Unlock()
	if r == nil {
		return model.Facts{SessionID: q.SessionID, Since: q.Since, Missing: true}, nil
	}
	return r.Facts(ctx, q)
}

// TranscriptQueries is every query Transcript was asked, in order.
func (n *Node) TranscriptQueries() []node.TranscriptQuery {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]node.TranscriptQuery(nil), n.queries...)
}

// Ingested is every hook event the node took in, in order.
func (n *Node) Ingested() []model.HookEvent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]model.HookEvent(nil), n.ingested...)
}

// SetStart has Start answer through start.
func (n *Node) SetStart(start func(context.Context, node.RunSpec) (node.Started, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.start = start
}

// Start answers through what SetStart set; without it, the run starts
// and isn't seen.
func (n *Node) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	n.mu.Lock()
	n.starts = append(n.starts, spec)
	start := n.start
	n.mu.Unlock()
	if start == nil {
		return node.Started{ID: spec.ID, Server: "4242@1792400000"}, nil
	}
	return start(ctx, spec)
}

// Starts is every run Start was asked to start, in order.
func (n *Node) Starts() []node.RunSpec {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]node.RunSpec(nil), n.starts...)
}

// SetRestart has Restart answer through restart.
func (n *Node) SetRestart(restart func(context.Context, node.RestartSpec) (node.Started, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.restart = restart
}

// Restart answers through what SetRestart set; without it, the run
// starts again and isn't seen.
func (n *Node) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	n.mu.Lock()
	n.restarts = append(n.restarts, spec)
	restart := n.restart
	n.mu.Unlock()
	if restart == nil {
		return node.Started{ID: spec.ID}, nil
	}
	return restart(ctx, spec)
}

// Restarts is every run Restart was asked to start again, in order.
func (n *Node) Restarts() []node.RestartSpec {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.restarts)
}

// SetEnd has End answer through end.
func (n *Node) SetEnd(end func(ctx context.Context, run string) error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.end = end
}

// End answers through what SetEnd set; without it, the run ends at once.
func (n *Node) End(ctx context.Context, run string) error {
	n.mu.Lock()
	n.ended = append(n.ended, run)
	end := n.end
	n.mu.Unlock()
	if end == nil {
		return nil
	}
	return end(ctx, run)
}

// Ended is every run End was asked to end, by its key, in order.
func (n *Node) Ended() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.ended)
}

// SetInterrupt has Interrupt answer through interrupt.
func (n *Node) SetInterrupt(interrupt func(context.Context, node.InterruptSpec) (bool, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.interrupt = interrupt
}

// Interrupt answers through what SetInterrupt set; without it, as a
// harness that can't interrupt.
func (n *Node) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	n.mu.Lock()
	n.interrupts = append(n.interrupts, spec)
	interrupt := n.interrupt
	n.mu.Unlock()
	if interrupt == nil {
		return false, fmt.Errorf("%w: %s", node.ErrNoHarness, spec.Harness)
	}
	return interrupt(ctx, spec)
}

// Interrupts is every turn Interrupt was asked to stop, in order.
func (n *Node) Interrupts() []node.InterruptSpec {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.interrupts)
}

// SetRefuses has Refuses answer through refuses.
func (n *Node) SetRefuses(refuses func(harness string, argv []string) string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.refuses = refuses
}

// Refuses answers through what SetRefuses set; without it, it refuses
// nothing.
func (n *Node) Refuses(harness string, argv []string) (string, bool) {
	n.mu.Lock()
	refuses := n.refuses
	n.mu.Unlock()
	if refuses == nil {
		return "", false
	}
	return refuses(harness, argv), true
}

// Carried knows no harness's arguments: the state records them whole.
func (*Node) Carried(string, []string) ([]string, bool) { return nil, false }

// SetLeftBehind has LeftBehind answer through leftBehind.
func (n *Node) SetLeftBehind(leftBehind func(run string, env []string) ([]string, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.leftBehind = leftBehind
}

// LeftBehind answers through what SetLeftBehind set; without it, nothing
// is left behind.
func (n *Node) LeftBehind(_ context.Context, run string, env []string) ([]string, error) {
	n.mu.Lock()
	n.envs = append(n.envs, slices.Clone(env))
	leftBehind := n.leftBehind
	n.mu.Unlock()
	if leftBehind == nil {
		return nil, nil
	}
	return leftBehind(run, env)
}

// Envs is every environment LeftBehind was asked to compare with, in
// order.
func (n *Node) Envs() [][]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.envs)
}

// SetSend has Send answer through send.
func (n *Node) SetSend(send func(ctx context.Context, run, text string) error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.send = send
}

// Send answers through what SetSend set; without it, the text is typed.
func (n *Node) Send(ctx context.Context, run string, r node.Reply) error {
	n.mu.Lock()
	n.sent = append(n.sent, Sent{Run: run, Text: r.Text})
	send := n.send
	n.mu.Unlock()
	if send == nil {
		return nil
	}
	return send(ctx, run, r.Text)
}

// Sends is every text Send was asked to type, in order.
func (n *Node) Sends() []Sent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Sent(nil), n.sent...)
}

// SetHosting has Hosting answer through hosting.
func (n *Node) SetHosting(hosting func(context.Context) (node.Hosting, error)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hosting = hosting
}

// Hosting answers through what SetHosting set; without it, no server
// runs.
func (n *Node) Hosting(ctx context.Context) (node.Hosting, error) {
	n.mu.Lock()
	hosting := n.hosting
	n.mu.Unlock()
	if hosting == nil {
		return node.Hosting{}, nil
	}
	return hosting(ctx)
}

// Stop stops nothing: Hosting answers as SetHosting has it.
func (*Node) Stop(context.Context, string) error { return nil }

// ServerGone says every server Hosting no longer names is gone.
func (*Node) ServerGone(string) (bool, error) { return true, nil }

// EndIdle counts the calls, and ends nothing.
func (n *Node) EndIdle(context.Context) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.endIdles++
	return false, nil
}

// Hint keeps what it was told, and fails as FailHints has it.
func (n *Node) Hint(_ context.Context, hints map[string]string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hinted = append(n.hinted, maps.Clone(hints))
	return n.hintErr
}

// StatusLines keeps the setting and the view it was told.
func (n *Node) StatusLines(_ context.Context, setting model.StatusLine, view model.View) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lines = append(n.lines, setting)
	n.views = append(n.views, view)
	return nil
}

// Lines is every setting StatusLines was told, call by call.
func (n *Node) Lines() []model.StatusLine {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.lines)
}

// Views is every view StatusLines was told, call by call.
func (n *Node) Views() []model.View {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.views)
}

// FailHints has Hint fail with err from now on; nil, take what it is
// told again.
func (n *Node) FailHints(err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hintErr = err
}

// Hinted is what Hint was told, call by call.
func (n *Node) Hinted() []map[string]string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.hinted)
}

// EndIdles counts EndIdle calls.
func (n *Node) EndIdles() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.endIdles
}
