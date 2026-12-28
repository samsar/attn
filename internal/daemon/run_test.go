package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store/sqlite"
)

// The autostart tests spawn this test binary as the daemon: with
// fakeDaemonEnv set, TestMain runs runFakeDaemon instead of the tests. The
// fake speaks the real lock protocol and serves /v1/healthz on the home's
// socket, naming its build as the real daemon does: version "fake", the
// file it runs, and this attn's schema. In mode "old" it is an old daemon
// that names neither file nor schema.
const (
	fakeDaemonEnv = "ATTN_FAKE_DAEMON"
	spawnLog      = "spawned.log" // in the home: one line per fake started
	envDump       = "env.txt"     // in the home: the serving fake's environment
	fakeVersion   = "fake"
	// fakeSchemaEnv, when set, is the attn.db schema the fake reports.
	fakeSchemaEnv = "ATTN_FAKE_SCHEMA"
	// fakePIDEnv, when set, is the pid the fake reports.
	fakePIDEnv = "ATTN_FAKE_PID"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(fakeLaunchctlEnv); dir != "" && !slices.Equal(os.Args[1:], []string{"daemon"}) {
		os.Exit(runFakeLaunchctl(dir))
	}
	if mode := os.Getenv(fakeDaemonEnv); mode != "" {
		os.Exit(runFakeDaemon(mode))
	}
	if os.Getenv(fakeNodeEnv) != "" {
		os.Exit(runFakeNode())
	}
	if len(os.Args) > 1 && os.Args[1] == "node" {
		// It would run the tests again, and each run start the next. No failure, or
		// systemd would start it anew.
		fmt.Fprintln(os.Stderr, "the tests, started as a node without "+fakeNodeEnv+": not running them again")
		os.Exit(0)
	}
	// Every harness's things are in a home of the tests' own.
	dir, err := os.MkdirTemp("", "attn-daemon")
	if err != nil {
		panic(err)
	}
	if err := adaptertest.Elsewhere(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func runFakeDaemon(mode string) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "fake daemon:", err)
		return 1
	}
	if len(os.Args) != 2 || os.Args[1] != "daemon" {
		return fail(fmt.Errorf("argv %q, want [daemon]", os.Args[1:]))
	}
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := appendLine(filepath.Join(h.Path, spawnLog), strconv.Itoa(os.Getpid())); err != nil {
		return fail(err)
	}
	switch mode {
	case "fail":
		fmt.Fprintln(os.Stderr, "fake daemon: boom, the config is broken")
		return 1
	case "refuse":
		fmt.Fprintln(os.Stderr, "fake daemon: refuses to start, attn.db is from a newer attn")
		return 0
	}
	// Before the lock: a test takes the lock as the sign the fake runs, and
	// may signal it at once.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	lock, err := acquireLock(h.PIDFile(), 0)
	if errors.Is(err, ErrAlreadyRunning) {
		return 0
	}
	if err != nil {
		return fail(err)
	}
	defer lock.Release()
	if err := os.WriteFile(filepath.Join(h.Path, envDump), []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
		return fail(err)
	}
	health, err := fakeHealth(mode, h)
	if err != nil {
		return fail(err)
	}
	body, err := json.Marshal(health)
	if err != nil {
		return fail(err)
	}
	ln, err := listen(context.Background(), h.Socket())
	if err != nil {
		return fail(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	})}
	go srv.Serve(ln)
	defer srv.Close()

	select {
	case <-stop:
	case <-time.After(30 * time.Second): // never outlive the test run
	}
	return 0
}

// fakeHealth is the fake daemon's healthz answer in mode, serving h.
func fakeHealth(mode string, h home.Home) (model.Health, error) {
	health := model.Health{Status: "ok", PID: os.Getpid(), Home: h.Path, Version: fakeVersion, StartedAt: time.Now()}
	if v := os.Getenv(fakePIDEnv); v != "" {
		pid, err := strconv.Atoi(v)
		if err != nil {
			return model.Health{}, err
		}
		health.PID = pid
	}
	if mode == "old" {
		health.Version = "old"
		return health, nil
	}
	exe, err := executable.Self()
	if err != nil {
		return model.Health{}, err
	}
	if health.Schema, err = sqlite.Schema(); err != nil {
		return model.Health{}, err
	}
	if v := os.Getenv(fakeSchemaEnv); v != "" {
		if health.Schema, err = strconv.ParseInt(v, 10, 64); err != nil {
			return model.Health{}, err
		}
	}
	health.Executable = &exe
	return health, nil
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(line + "\n")
	return err
}

// shortHome is a fresh home path short enough for a socket: darwin caps
// socket paths at 103 bytes, and t.TempDir() can exceed that.
func shortHome(t *testing.T) home.Home {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return home.Home{Path: filepath.Join(dir, "h")}
}

func contextWithTimeout(t *testing.T, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(t.Context(), d)
}

// testLogger is the daemon's JSON logger at debug, writing to w.
func testLogger(t *testing.T, w io.Writer) *slog.Logger {
	t.Helper()
	log, err := NewLogger(w, "debug")
	if err != nil {
		t.Fatal(err)
	}
	return log
}

// lockedBuffer is a log sink safe for the daemon's goroutines.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// gatedNode is a node whose first observation completes when the test
// opens its gate, and whose snapshot holds runs. polling closes when the
// daemon first waits on it.
type gatedNode struct {
	gate    chan struct{}
	changed chan struct{}
	polling chan struct{}
	once    sync.Once
	runs    []node.Run
}

func newGatedNode(runs ...node.Run) *gatedNode {
	return &gatedNode{gate: make(chan struct{}), changed: make(chan struct{}, 1), polling: make(chan struct{}), runs: runs}
}

func (*gatedNode) Info() node.Info {
	return node.Info{ID: "local", Harnesses: []node.HarnessInfo{{ID: "claude", Name: "Claude Code"}}}
}
func (n *gatedNode) Snapshot() node.Snapshot {
	return node.Snapshot{Runs: n.runs, Health: node.Health{Interval: 15 * time.Second, Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: time.Now(), Path: "/opt/test/claude"}}}}
}
func (n *gatedNode) Changed() <-chan struct{} { return n.changed }
func (*gatedNode) SetWatched(bool)            {}
func (*gatedNode) Ingest(model.HookEvent)     {}
func (n *gatedNode) Refresh(ctx context.Context) error {
	n.once.Do(func() { close(n.polling) })
	select {
	case <-n.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (*gatedNode) Run(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
func (*gatedNode) Process(context.Context, string) (model.Process, error) {
	return model.Process{}, node.ErrNoProcess
}
func (*gatedNode) Transcript(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return model.Transcript{SessionID: q.SessionID, Missing: true}, nil
}

func (*gatedNode) Search(_ context.Context, q node.SearchQuery) (model.Matches, error) {
	return model.Matches{SessionID: q.SessionID, Missing: true}, nil
}

func (*gatedNode) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	return model.Work{SessionID: q.SessionID, Missing: true}, nil
}

func (*gatedNode) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	return model.Facts{SessionID: q.SessionID, Missing: true}, nil
}

func (*gatedNode) Start(context.Context, node.RunSpec) (node.Started, error) {
	return node.Started{}, node.ErrCantStart
}

func (*gatedNode) Restart(context.Context, node.RestartSpec) (node.Started, error) {
	return node.Started{}, node.ErrCantStart
}

func (*gatedNode) End(context.Context, string) error { return node.ErrNoRun }

func (*gatedNode) LeftBehind(context.Context, string, []string) ([]string, error) {
	return nil, node.ErrNoProcess
}

func (*gatedNode) Send(context.Context, string, node.Reply) error { return node.ErrNoRun }

func (*gatedNode) Stop(context.Context, string) error { return nil }

func (*gatedNode) Interrupt(context.Context, node.InterruptSpec) (bool, error) {
	return false, node.ErrNoHarness
}

func (*gatedNode) Hosting(context.Context) (node.Hosting, error) {
	return node.Hosting{}, node.ErrCantStart
}

func (*gatedNode) ServerGone(string) (bool, error) { return true, nil }

func (*gatedNode) EndIdle(context.Context) (bool, error) { return false, nil }

func (*gatedNode) Hint(context.Context, map[string]string) error { return nil }

func (*gatedNode) StatusLines(context.Context, model.StatusLine, model.View) error { return nil }

// daemonRun is Run running in the background. done closes when Run
// returns, with its result in err.
type daemonRun struct {
	h      home.Home
	node   *gatedNode
	log    *lockedBuffer
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// errSIGTERM is what main's context ends with on SIGTERM, as a client's
// stop sends; test daemons are stopped with it.
var errSIGTERM = errors.New("terminated signal received")

func startDaemon(t *testing.T, h home.Home) *daemonRun {
	t.Helper()
	return startDaemonWith(t, h, newGatedNode())
}

func startDaemonWith(t *testing.T, h home.Home, n *gatedNode) *daemonRun {
	t.Helper()
	return startDaemonServing(t, h, n, n)
}

// startDaemonServing starts a daemon serving served, which is or contains
// n, the node the test gates.
func startDaemonServing(t *testing.T, h home.Home, n *gatedNode, served node.Node) *daemonRun {
	t.Helper()
	t.Chdir(t.TempDir()) // Run moves into the home; put the test back after
	ctx, cancel := context.WithCancelCause(t.Context())
	sigterm := func() { cancel(errSIGTERM) }
	d := &daemonRun{h: h, node: n, log: &lockedBuffer{}, cancel: sigterm, done: make(chan struct{})}
	go func() {
		defer close(d.done)
		d.err = Run(ctx, Options{
			Home: h, Version: "test", Log: testLogger(t, d.log),
			NewNode:  func(*slog.Logger) node.Node { return served },
			UserHome: "/Users/test", ClaudeConfigDir: "/Users/test/.claude",
			Executable: testExecutable,
		})
	}()
	t.Cleanup(func() {
		sigterm()
		select {
		case <-d.done:
		case <-time.After(10 * time.Second):
			t.Error("Run didn't return after cancel")
		}
	})
	return d
}

// The sql tool's copy of attn.db is removed when the daemon stops, so a
// clean exit leaves no readable copy of the board behind.
func TestRunRemovesTheSQLCopy(t *testing.T) {
	h := shortHome(t)
	d := startDaemon(t, h)
	d.waitForFirstPoll(t)
	if _, err := client.New(h.Socket()).SQL(t.Context(), "SELECT 1 AS n"); err != nil {
		t.Fatalf("sql: %v", err)
	}
	path := filepath.Join(h.Stats(), "stats.db")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("no copy after a query: %v", err)
	}
	d.cancel()
	<-d.done
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the copy remains after a clean stop: %v", err)
	}
}

// waitForFirstPoll waits until the daemon has bound its socket and begun
// its first poll.
func (d *daemonRun) waitForFirstPoll(t *testing.T) {
	t.Helper()
	select {
	case <-d.node.polling:
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon never began its first poll")
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// The socket is bound before the first poll, but healthz answers only
// after it.
func TestRunServesAfterTheFirstPoll(t *testing.T) {
	h := shortHome(t)
	d := startDaemon(t, h)
	d.waitForFirstPoll(t)
	if m := fileMode(t, h.Socket()); m != 0o600 {
		t.Errorf("socket mode %v, want 0600", m)
	}
	if m := fileMode(t, h.Path); m != 0o700 {
		t.Errorf("home mode %v, want 0700", m)
	}

	c := client.New(h.Socket())
	ctx, cancel := contextWithTimeout(t, 300*time.Millisecond)
	defer cancel()
	if _, err := c.Healthz(ctx); err == nil {
		t.Fatal("healthz answered before the first poll finished")
	}

	close(d.node.gate)
	health := waitHealthy(t, c)
	if health.Home != h.Path || health.PID != os.Getpid() || health.Version != "test" {
		t.Errorf("health = %+v", health)
	}
	// It names its build: the file it runs, and attn.db's schema, migrated
	// to this attn's.
	schema, err := sqlite.Schema()
	if err != nil {
		t.Fatal(err)
	}
	if health.Executable == nil || *health.Executable != testExecutable || health.Schema != schema {
		t.Errorf("health names executable %+v, schema %d; want %+v, %d", health.Executable, health.Schema, testExecutable, schema)
	}
	st, err := c.Status(t.Context())
	if err != nil || st.Daemon.Executable == nil || *st.Daemon.Executable != testExecutable {
		t.Errorf("status names executable %+v (%v); want %+v", st.Daemon.Executable, err, testExecutable)
	}
	if !strings.Contains(d.log.String(), `"msg":"daemon ready"`) || !strings.Contains(d.log.String(), `"binary":"/opt/test/attn"`) {
		t.Errorf("no ready line naming the binary: %s", d.log)
	}
}

// The chief runs on config.yaml's chief: harness:, else on the daemon's
// default harness (harnesses: default:, as read at startup).
func TestTheChiefRunsOnTheDefaultHarness(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	load := func() *config.Keys {
		return config.Load(h.Config(), nil, slog.New(slog.DiscardHandler), time.Now)
	}
	if got := newChief(Options{Home: h, DefaultHarness: "other"}, newGatedNode(), load()).Harness(); got != "other" {
		t.Errorf("without chief: harness:, the chief runs on %q; want the default, other", got)
	}
	if err := os.WriteFile(h.Config(), []byte("chief:\n  harness: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := newChief(Options{Home: h, DefaultHarness: "other"}, newGatedNode(), load()).Harness(); got != "claude" {
		t.Errorf("with chief: harness: claude, the chief runs on %q", got)
	}
}

// deskless is a harness with Claude's id that hosts no chief, so the
// chief's refusal names it, which only a chief using this Mac's node's
// harnesses can say.
type deskless struct{}

func (deskless) ID() string   { return "claude" }
func (deskless) Name() string { return "Deskless" }
func (deskless) Observe(context.Context) (harness.Observation, error) {
	return harness.Observation{}, nil
}
func (deskless) Launch(node.RunSpec) (harness.Command, error) { return harness.Command{}, nil }
func (deskless) Matches([]string) bool                        { return false }

// harnessedNode is a gated node that reaches agents through harnesses,
// as the local node does (local.Node's Harnesses).
type harnessedNode struct {
	*gatedNode
	reg *harness.Registry
}

func (n harnessedNode) Harnesses() *harness.Registry { return n.reg }

// The chief's desk runs on this Mac's node and its harnesses even when
// the daemon holds a host beside it in a fleet, which has no harness of
// its own: GET /v1/chief reports this Mac's harness's verdict, never that
// attn runs no harness.
func TestTheChiefIsThisMacsBesideAHost(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte("hosts:\n  box:\n    exec: [/bin/false]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gated := newGatedNode()
	d := startDaemonServing(t, h, gated, harnessedNode{gatedNode: gated, reg: harness.NewRegistry(deskless{})})
	d.waitForFirstPoll(t)
	close(gated.gate)
	c := client.New(h.Socket())
	waitHealthy(t, c)
	if hosts, err := c.Hosts(t.Context()); err != nil || len(hosts.Hosts) != 2 || hosts.Hosts[1].Name != "box" {
		t.Fatalf("hosts %+v, %v; want local and box, held in a fleet", hosts, err)
	}
	desk, err := c.Chief(t.Context())
	if err != nil || desk.Harness != "claude" || !strings.HasPrefix(desk.CantStart, "Deskless can't host the chief") {
		t.Errorf("GET /v1/chief: %+v, %v; want this machine's harness's refusal", desk, err)
	}
}

// testExecutable is the file the daemons in these tests report running.
var testExecutable = model.Executable{Path: "/opt/test/attn", Device: 16777230, Inode: 101835941}

func waitHealthy(t *testing.T, c *client.Client) model.Health {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h, err := c.Healthz(t.Context())
		if err == nil {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("healthz never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunShutsDownGracefully(t *testing.T) {
	h := shortHome(t)
	d := startDaemon(t, h)
	close(d.node.gate)
	waitHealthy(t, client.New(h.Socket()))

	stream, err := client.New(h.Socket()).Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if ev, err := stream.Next(); err != nil || ev.Type != client.EventReset {
		t.Fatalf("first event %+v, %v", ev, err)
	}

	start := time.Now()
	d.cancel()
	select {
	case <-d.done:
		if d.err != nil {
			t.Fatalf("Run = %v", d.err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("Run didn't return within 6s")
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("shutdown took %s", d)
	}
	if ev, err := stream.Next(); err != nil || ev.Type != client.EventShutdown {
		t.Errorf("the open stream got %+v, %v; want a shutdown event", ev, err)
	}
	if _, err := os.Lstat(h.Socket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket still there: %v", err)
	}
	if b, err := os.ReadFile(h.PIDFile()); err != nil || len(b) != 0 {
		t.Errorf("daemon.pid = %q, %v; want it kept and empty", b, err)
	}
	if !strings.Contains(d.log.String(), `"msg":"daemon stopping","cause":"terminated signal received"`) || !strings.Contains(d.log.String(), `"msg":"daemon stopped"`) {
		t.Errorf("no stopping line naming the signal, or no stopped line: %s", d.log)
	}
}

func TestRunRefusesAHeldHome(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireLock(h.PIDFile(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	t.Chdir(t.TempDir())
	logs := &lockedBuffer{}
	err = Run(t.Context(), Options{
		Home: h, Log: testLogger(t, logs), LockWait: 100 * time.Millisecond,
		NewNode: func(*slog.Logger) node.Node { return newGatedNode() },
	})
	if !errors.Is(err, ErrAlreadyRunning) || err.Error() != fmt.Sprintf("attn daemon already running (pid %d)", os.Getpid()) {
		t.Errorf("err = %v", err)
	}
	// Logged once, as JSON: a starting client's and launchd's logs are JSON
	// lines only.
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 || !json.Valid([]byte(lines[0])) || !strings.Contains(lines[0], `"msg":"another daemon serves this home"`) {
		t.Errorf("log = %q", lines)
	}
}

func TestRunReplacesAStaleSocket(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", h.Socket())
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // a dead daemon's socket file stays behind

	d := startDaemon(t, h)
	close(d.node.gate)
	waitHealthy(t, client.New(h.Socket()))
}

func TestRunRefusesANonSocketAtTheSocketPath(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Socket(), []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	err := Run(t.Context(), Options{Home: h, Log: testLogger(t, &lockedBuffer{}), NewNode: func(*slog.Logger) node.Node { return newGatedNode() }})
	if _, ok := errors.AsType[*Refusal](err); !ok || !strings.Contains(err.Error(), "isn't a socket") {
		t.Errorf("err = %v, want a refusal", err)
	}
	if b, _ := os.ReadFile(h.Socket()); string(b) != "not a socket" {
		t.Error("the file at the socket path was touched")
	}
}

func TestRunSocketPathTooLong(t *testing.T) {
	h := shortHome(t)
	h.Path = filepath.Join(h.Path, strings.Repeat("x", 100))
	t.Chdir(t.TempDir())
	logs := &lockedBuffer{}
	err := Run(t.Context(), Options{Home: h, Log: testLogger(t, logs), NewNode: func(*slog.Logger) node.Node { return newGatedNode() }})
	if _, ok := errors.AsType[*Refusal](err); !ok || !errors.Is(err, home.ErrSocketPathTooLong) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if _, err := os.Stat(h.PIDFile()); err == nil {
		t.Error("the lock was taken for a home that can't be served")
	}
	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"daemon refuses to start, and stays down until the cause is fixed"`) {
		t.Errorf("no ERROR line saying it refuses: %s", logs)
	}
}

func TestRunRefusesAForeignHome(t *testing.T) {
	h := shortHome(t)
	if err := os.MkdirAll(h.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.Path, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	err := Run(t.Context(), Options{Home: h, Log: testLogger(t, &lockedBuffer{}), NewNode: func(*slog.Logger) node.Node { return newGatedNode() }})
	if _, ok := errors.AsType[*Refusal](err); !ok || !errors.Is(err, home.ErrForeignHome) {
		t.Errorf("err = %v, want a refusal", err)
	}
}

// Only causes a restart can't clear are refusals.
func TestRefusal(t *testing.T) {
	kind := errors.New("kind")
	if _, ok := errors.AsType[*Refusal](refusal(fmt.Errorf("x: %w", kind), kind)); !ok {
		t.Error("an error of the kind isn't a refusal")
	}
	if _, ok := errors.AsType[*Refusal](refusal(errors.New("disk I/O error"), kind)); ok {
		t.Error("another error is a refusal")
	}
}

func TestNewLogger(t *testing.T) {
	var buf bytes.Buffer
	log, err := NewLogger(&buf, "warn")
	if err != nil {
		t.Fatal(err)
	}
	log.Info("hidden")
	log.Warn("shown", "pid", 7)
	sc := bufio.NewScanner(&buf)
	var lines []string
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) != 1 || !strings.Contains(lines[0], `"msg":"shown"`) || !strings.HasPrefix(lines[0], "{") {
		t.Errorf("log = %q", lines)
	}
	if _, err := NewLogger(&buf, "loud"); err == nil {
		t.Error("an unknown level was accepted")
	}
}

// User state survives a daemon restart: a status set through the API is
// on the next daemon's board, and the database and its daily backup are
// readable only by the user.
func TestRunKeepsStatusesAcrossRestarts(t *testing.T) {
	h := shortHome(t)
	r := node.Run{
		Key: "pid:1:1", Harness: "claude", PID: 1, Kind: model.KindInteractive, Cwd: "/Users/test/p",
		Conversation: node.Conversation{SessionID: "00000000-0000-4000-8000-000000000001"},
		Activity:     model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done",
	}
	d := startDaemonWith(t, h, newGatedNode(r))
	close(d.node.gate)
	c := client.New(h.Socket())
	waitHealthy(t, c)
	b, err := c.Board(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	id := b.Columns[0].Rows[0].ID
	until := time.Now().Add(time.Hour)
	if _, err := c.Act(t.Context(), id, model.ActionWait, model.ActionRequest{On: model.WaitingOnTime, Until: until}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(backups(t, h)) == 1 })
	if m := fileMode(t, h.DB()); m != 0o600 {
		t.Errorf("attn.db mode %v, want 0600", m)
	}
	if m := fileMode(t, backups(t, h)[0]); m != 0o600 {
		t.Errorf("backup mode %v, want 0600", m)
	}
	d.cancel()
	<-d.done

	d = startDaemonWith(t, h, newGatedNode(r))
	close(d.node.gate)
	waitHealthy(t, c)
	b, err = c.Board(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	waiting := b.Columns[slices.IndexFunc(b.Columns, func(c model.Column) bool { return c.ID == model.ColumnWaiting })].Rows
	if len(waiting) != 1 || waiting[0].ID != id || !waiting[0].Until.Equal(until.Truncate(time.Millisecond)) {
		t.Errorf("after the restart, waiting = %+v", waiting)
	}
	if n := len(backups(t, h)); n != 1 {
		t.Errorf("%d backups after a restart within the day, want 1", n)
	}
}

func backups(t *testing.T, h home.Home) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(h.BackupsDir(), "attn-*-daily.db"))
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The daemon serves the home's config.yaml keys, and a save's once it has
// held still, without a restart; a bad save keeps the old keys, saying
// why.
func TestRunServesYourKeys(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte("keys:\n  archived: A\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := startDaemon(t, h)
	close(d.node.gate)
	c := client.New(h.Socket())
	waitHealthy(t, c)
	archived := func() (string, model.ConfigFile) {
		km, err := c.Keys(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		b, _ := km.Binding("archived")
		return strings.Join(b.Keys, " "), km.Config
	}
	if keys, file := archived(); keys != "A" || file.Path != h.Config() || file.Yours != 1 {
		t.Fatalf("archived %q, file %+v", keys, file)
	}

	waitFor := func(what string, done func(string, model.ConfigFile) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for keys, file := archived(); !done(keys, file); keys, file = archived() {
			if time.Now().After(deadline) {
				t.Fatalf("%s: archived %q, file %+v", what, keys, file)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if err := os.WriteFile(h.Config(), []byte("keys:\n  archived: O\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("a save", func(keys string, _ model.ConfigFile) bool { return keys == "O" })
	if err := os.WriteFile(h.Config(), []byte("keys:\n  archived: alt+o\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor("a bad save", func(keys string, file model.ConfigFile) bool { return keys == "O" && len(file.Problems) == 1 })
	if !strings.Contains(d.log.String(), `"msg":"config.yaml has problems; keeping the settings in use"`) {
		t.Errorf("the bad save isn't logged: %s", d.log)
	}
}

func TestRemoveHostKeepsDaemon(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.Default()); err != nil {
		t.Fatal(err)
	}
	const other = "hosts:\n  other:\n    exec: [/bin/false]\n"
	write := func(data string) {
		if err := os.WriteFile(h.Config(), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(other + "  box:\n    exec: [/bin/false]\n")
	d := startDaemon(t, h)
	select {
	case <-d.node.polling:
	case <-d.done:
		t.Fatal(d.err)
	case <-time.After(5 * time.Second):
		t.Fatal(d.log.String())
	}
	close(d.node.gate)
	c := client.New(h.Socket())
	waitHealthy(t, c)
	if err := c.Unhold(t.Context(), "box"); err == nil {
		t.Fatal("released a configured host")
	}
	write("hosts: [")
	if err := c.Unhold(t.Context(), "box"); err == nil {
		t.Fatal("released a host on malformed config")
	}
	write(other)
	for range 2 {
		if err := c.Unhold(t.Context(), "box"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := c.Hosts(t.Context()); err != nil || len(got.Hosts) != 2 || got.Hosts[1].Name != "other" {
		t.Fatalf("remaining: %+v %v", got, err)
	}
}

func TestLiveHostChangesFromEmptyFleet(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.Default()); err != nil {
		t.Fatal(err)
	}
	write := func(data string) {
		if err := os.WriteFile(h.Config(), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := startDaemon(t, h)
	select {
	case <-d.node.polling:
	case <-d.done:
		t.Fatal(d.err)
	case <-time.After(5 * time.Second):
		t.Fatal(d.log.String())
	}
	close(d.node.gate)
	c := client.New(h.Socket())
	before := waitHealthy(t, c)
	ctx := t.Context()
	for _, data := range []string{"hosts: [", "theme: dark\n"} {
		write(data)
		if err := c.HoldHost(ctx, "box"); err == nil {
			t.Fatal("accepted absent host")
		}
	}
	const other = "hosts:\n  other:\n    exec: [/bin/false]\n"
	const box = "  box:\n    exec: [/bin/false]\n"
	write(other + box)
	var wg sync.WaitGroup
	for _, name := range []string{"box", "other"} {
		wg.Go(func() {
			if err := c.HoldHost(ctx, name); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	check := func(provider string) {
		t.Helper()
		got, err := c.Hosts(ctx)
		if err != nil || len(got.Hosts) != 3 || !slices.ContainsFunc(got.Hosts, func(h model.Host) bool { return h.Name == "box" && h.Provider == provider }) || !slices.ContainsFunc(got.Hosts, func(h model.Host) bool { return h.Name == "other" && h.Kind == model.HostKindExec }) {
			t.Fatalf("live hosts: %+v %v", got, err)
		}
	}
	check("")
	write(other + "  box:\n    provider: nosuch\n    machine: m1\n")
	if err := c.HoldHost(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	check("nosuch")
	write(other + box)
	if err := c.HoldHost(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	check("")
	if after := waitHealthy(t, c); after.PID != before.PID || !after.StartedAt.Equal(before.StartedAt) {
		t.Fatal("daemon restarted")
	}
}
