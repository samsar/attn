package daemon

import (
	"cmp"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
)

// The dial tests spawn this test binary as attn node serve: with
// fakeNodeEnv set, TestMain runs runFakeNode, which is ServeNode over a
// test node, logging each start to nodeSpawnLog.
const (
	fakeNodeEnv  = "ATTN_FAKE_NODE"
	nodeSpawnLog = "nodes-spawned.log" // in the home: one line per node started
	nodeEnvFile  = "node-env.txt"      // in the home: the last node's PATH and CLAUDE_CONFIG_DIR, a line each
)

// loginPath is the PATH the tests' login shell sets: the test's own,
// so the fake node runs as it would, after a folder only a profile adds.
var loginPath = "/attn-test/profile/bin" + string(filepath.ListSeparator) + os.Getenv("PATH")

// loginClaudeHome is the Claude home the tests' login shell sets.
const loginClaudeHome = "/home/dev/.claude-work"

// testLogin is the tests' login shell, never the user's.
func testLogin(context.Context) ([]string, error) {
	return []string{"HOME=/home/dev", "PATH=" + loginPath, "CLAUDE_CONFIG_DIR=" + loginClaudeHome, "FROM_PROFILE=yes"}, nil
}

// noLogin is a login shell attn can't read.
func noLogin(context.Context) ([]string, error) {
	return nil, errors.New("your login shell, /bin/bash, didn't say its environment")
}

func runFakeNode() int {
	if len(os.Args) != 3 || os.Args[1] != "node" || os.Args[2] != "serve" {
		fmt.Fprintf(os.Stderr, "fake node: argv %q, want [node serve]\n", os.Args[1:])
		return 1
	}
	h := home.Home{Path: os.Getenv("ATTN_HOME")}
	if err := appendLine(filepath.Join(h.Path, nodeSpawnLog), strconv.Itoa(os.Getpid())); err != nil {
		fmt.Fprintln(os.Stderr, "fake node:", err)
		return 1
	}
	if err := os.WriteFile(filepath.Join(h.Path, nodeEnvFile), []byte(os.Getenv("PATH")+"\n"+os.Getenv("CLAUDE_CONFIG_DIR")), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "fake node:", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // never outlive the test run
	defer cancel()
	n := newGatedNode()
	close(n.gate)
	err := ServeNode(ctx, NodeOptions{
		Home: h, Log: slog.New(slog.NewJSONHandler(os.Stderr, nil)), Executable: os.Args[0],
		NewNode: func(*slog.Logger, model.HostKept) node.Node { return n },
	})
	switch {
	case errors.Is(err, ErrNodeRunning):
		return 0
	case err != nil:
		slog.New(slog.NewJSONHandler(os.Stderr, nil)).Error("node failed", "err", err)
		return 1
	}
	return 0
}

// nodeRun is ServeNode running in the background.
type nodeRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

// serveNode runs ServeNode for h until the test ends or stop is called.
func serveNode(t *testing.T, h home.Home) *nodeRun {
	t.Helper()
	t.Chdir(t.TempDir()) // ServeNode moves into the home; put the test back after
	ctx, cancel := context.WithCancel(t.Context())
	r := &nodeRun{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.err = ServeNode(ctx, NodeOptions{
			Home: h, Log: testLogger(t, &lockedBuffer{}), Executable: os.Args[0], LockWait: 100 * time.Millisecond,
			NewNode: func(*slog.Logger, model.HostKept) node.Node { return newGatedNode() },
			Tmux:    func(context.Context) model.HostTmux { return testTmux },
		})
	}()
	t.Cleanup(r.stop)
	return r
}

func (r *nodeRun) stop() {
	r.cancel()
	<-r.done
}

// helloOn returns the handshake of the node on socket, over HTTP/1.1,
// once it answers.
func helloOn(t *testing.T, socket string) wire.Hello {
	t.Helper()
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}}
	deadline := time.Now().Add(10 * time.Second)
	for {
		h, err := askHello(t, c)
		if err == nil {
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// askHello asks c for the node's handshake once.
func askHello(t *testing.T, c *http.Client) (wire.Hello, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return wire.Hello{}, err
	}
	defer resp.Body.Close()
	var h wire.Hello
	return h, json.NewDecoder(resp.Body).Decode(&h)
}

var nodeIDShape = regexp.MustCompile(`^n-[0-9a-f]{12}$`)

// A node serves its home on node.sock (0600) under its own id, minted on
// first serve and kept in node/id (0600), logging to node/log (0700, files
// 0600), as its handshake reports. Only one serves a home; once stopped
// its socket is gone; serving again keeps its id and its log's epoch.
func TestServeNode(t *testing.T) {
	h := shortHome(t)
	r := serveNode(t, h)
	hello := helloOn(t, h.NodeSocket())
	if !nodeIDShape.MatchString(hello.Info.ID) || hello.Proto != wire.Proto || hello.Hash == "" || hello.Log == nil || hello.Log.Epoch == "" {
		t.Errorf("handshake %+v", hello)
	}
	if b, err := os.ReadFile(h.NodeIDFile()); err != nil || strings.TrimSpace(string(b)) != hello.Info.ID {
		t.Errorf("node/id = %q, %v; want %s", b, err, hello.Info.ID)
	}
	for _, path := range []string{h.NodeSocket(), h.NodeIDFile(), filepath.Join(h.NodeLogDir(), "log.json")} {
		if mode := fileMode(t, path); mode != 0o600 {
			t.Errorf("%s mode %o, want 0600", path, mode)
		}
	}
	if mode := fileMode(t, h.NodeLogDir()); mode != 0o700 {
		t.Errorf("node/log mode %o, want 0700", mode)
	}
	err := ServeNode(t.Context(), NodeOptions{Home: h, Log: testLogger(t, &lockedBuffer{}), LockWait: 100 * time.Millisecond,
		NewNode: func(*slog.Logger, model.HostKept) node.Node { return newGatedNode() }})
	if !errors.Is(err, ErrNodeRunning) || err.Error() != fmt.Sprintf("attn node already serves this home (pid %d)", os.Getpid()) {
		t.Errorf("a second node: %v", err)
	}
	r.stop()
	if r.err != nil {
		t.Errorf("ServeNode = %v", r.err)
	}
	if _, err := os.Lstat(h.NodeSocket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket after the node stopped: %v", err)
	}
	serveNode(t, h)
	if again := helloOn(t, h.NodeSocket()); again.Info.ID != hello.Info.ID || again.Log == nil || again.Log.Epoch != hello.Log.Epoch {
		t.Errorf("served again as %s, log %+v; was %s, %+v", again.Info.ID, again.Log, hello.Info.ID, hello.Log)
	}
}

// A daemon and a node never serve one home: each refuses a home the other
// serves, saying so.
func TestADaemonAndANodeNeverShareAHome(t *testing.T) {
	h := shortHome(t)
	serveNode(t, h)
	helloOn(t, h.NodeSocket())
	err := Run(t.Context(), Options{Home: h, Log: testLogger(t, &lockedBuffer{}), NewNode: func(*slog.Logger) node.Node { return newGatedNode() }})
	if _, refused := errors.AsType[*Refusal](err); !refused || !errors.Is(err, ErrNodeServes) {
		t.Errorf("a daemon in a node's home: %v, want a refusal", err)
	}

	other := shortHome(t)
	d := startDaemon(t, other)
	d.waitForFirstPoll(t)
	err = ServeNode(t.Context(), NodeOptions{Home: other, Log: testLogger(t, &lockedBuffer{}), NewNode: func(*slog.Logger, model.HostKept) node.Node { return newGatedNode() }})
	if _, refused := errors.AsType[*Refusal](err); !refused || !errors.Is(err, ErrDaemonServes) || !strings.Contains(err.Error(), "each would take half the hooks its spool holds") {
		t.Errorf("a node in a daemon's home: %v, want a refusal", err)
	}
	if _, err := os.Lstat(other.NodeSocket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a node refused bound its socket: %v", err)
	}
}

// pipeStream is the far end of attn node dial-stdio's stdin and stdout,
// as the Mac's connection holds them.
type pipeStream struct {
	io.Reader
	io.WriteCloser
}

// dialPiped runs DialStdio with opts, this test binary the node it starts, over the
// stream it returns. The user manager is opts', else one that keeps nothing: never
// this machine's, which would keep a copy of the tests. Once the dial is over,
// whoever still talks to it gets its error too.
func dialPiped(t *testing.T, opts DialOptions) (pipeStream, <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	opts.Executable, opts.Stdin, opts.Stdout, opts.Log = os.Args[0], inR, outW, slog.New(slog.DiscardHandler)
	opts.systemd = cmp.Or(opts.systemd, &systemd{})
	done := make(chan error, 1)
	go func() {
		err := DialStdio(t.Context(), opts)
		done <- err
		outW.CloseWithError(err)
		inR.CloseWithError(err)
	}()
	return pipeStream{Reader: outR, WriteCloser: inW}, done
}

// dial runs DialStdio for h, starting this test binary as its node if none
// answers, until the returned stream is closed. The stream begins just
// after attn's line, which must come first.
func dial(t *testing.T, h home.Home) (io.ReadWriteCloser, <-chan error) {
	t.Helper()
	return dialLogin(t, h, testLogin)
}

// dialLogin is dial with login as the user's login shell.
func dialLogin(t *testing.T, h home.Home, login func(context.Context) ([]string, error)) (io.ReadWriteCloser, <-chan error) {
	t.Helper()
	piped, done := dialPiped(t, DialOptions{Home: h, loginEnv: login})
	stream, skipped, err := wire.AfterLine(t.Context(), piped, 10*time.Second)
	if err != nil || skipped != 0 {
		t.Errorf("attn's line: skipped %d, %v", skipped, err)
	}
	return stream, done
}

// stopNodeAtEnd stops the node holding h's node lock, if the test left
// one.
func stopNodeAtEnd(t *testing.T, h home.Home) {
	t.Cleanup(func() {
		held, pid, err := ProbeLock(h.NodePIDFile())
		if err != nil || !held || pid <= 0 {
			return
		}
		_ = syscall.Kill(pid, syscall.SIGTERM)
		for range 100 {
			if held, _, _ := ProbeLock(h.NodePIDFile()); !held {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		_ = syscall.Kill(pid, syscall.SIGKILL)
	})
}

// A dial with no node answering starts one, detached, and two concurrent
// dials start just one; each carries the node's contract over stdin and
// stdout, which carry nothing else, until its stream closes; the node
// outlives them.
func TestDialStdio(t *testing.T) {
	t.Setenv(fakeNodeEnv, "1")
	h := shortHome(t)
	stopNodeAtEnd(t, h)
	var dials sync.WaitGroup
	ids := make([]string, 2)
	for i := range ids {
		dials.Go(func() {
			stream, done := dial(t, h)
			conn, err := wire.Connect(t.Context(), stream)
			if err != nil {
				t.Errorf("connect: %v", err)
				return
			}
			hello, err := conn.Hello(t.Context())
			if err != nil {
				t.Errorf("hello over the stream: %v", err)
			}
			ids[i] = hello.Info.ID
			conn.Close()
			if err := <-done; err != nil {
				t.Errorf("DialStdio = %v", err)
			}
		})
	}
	dials.Wait()
	if ids[0] == "" || ids[0] != ids[1] {
		t.Errorf("the dials reached %q", ids)
	}
	b, err := os.ReadFile(filepath.Join(h.Path, nodeSpawnLog))
	if err != nil || len(strings.Fields(string(b))) != 1 {
		t.Errorf("nodes started: %q, %v; want one", b, err)
	}
	if held, _, _ := ProbeLock(h.NodePIDFile()); !held {
		t.Error("the node didn't outlive the dials")
	}
	if b, err := os.ReadFile(filepath.Join(h.Path, nodeEnvFile)); err != nil || string(b) != loginPath+"\n"+loginClaudeHome {
		t.Errorf("the node's PATH and Claude home: %q, %v; want the login shell's, %q and %q", b, err, loginPath, loginClaudeHome)
	}
}

// A node starts in the login shell's PATH and Claude home alone, not its
// whole environment; where the shell can't be read, in the dial's, said in
// node.log without the PATH.
func TestDialStdioStartsTheNodeInTheLoginShellsPATH(t *testing.T) {
	t.Setenv(fakeNodeEnv, "1")
	t.Setenv("CLAUDE_CONFIG_DIR", "/home/dev/.claude-dial")
	for _, c := range []struct {
		name  string
		login func(context.Context) ([]string, error)
		env   string
		says  string
	}{
		{"read", testLogin, loginPath + "\n" + loginClaudeHome, ""},
		{"unreadable", noLogin, os.Getenv("PATH") + "\n/home/dev/.claude-dial", "your login shell, /bin/bash, didn't say its environment"},
		{"setting no PATH", func(context.Context) ([]string, error) { return []string{"HOME=/home/dev"}, nil }, os.Getenv("PATH") + "\n/home/dev/.claude-dial", "it sets no PATH"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := shortHome(t)
			stopNodeAtEnd(t, h)
			stream, done := dialLogin(t, h, c.login)
			conn, err := wire.Connect(t.Context(), stream)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			if _, err := conn.Hello(t.Context()); err != nil {
				t.Errorf("hello: %v", err)
			}
			conn.Close()
			if err := <-done; err != nil {
				t.Errorf("DialStdio = %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(h.Path, nodeEnvFile)); err != nil || string(b) != c.env {
				t.Errorf("the node's PATH and Claude home: %q, %v; want %q", b, err, c.env)
			}
			b, err := os.ReadFile(h.NodeLog())
			if err != nil {
				t.Fatal(err)
			}
			said := strings.Contains(string(b), "can't read the login shell's PATH; the node starts in the ssh session's")
			if said != (c.says != "") || !strings.Contains(string(b), c.says) || strings.Contains(string(b), "PATH=") || strings.Contains(string(b), "FROM_PROFILE") {
				t.Errorf("node.log:\n%s", b)
			}
		})
	}
}

// A node that doesn't come up fails the dial, quoting the last lines of
// its log.
func TestDialStdioSaysWhyTheNodeDidntStart(t *testing.T) {
	t.Setenv(fakeNodeEnv, "1")
	h := shortHome(t)
	stopNodeAtEnd(t, h)
	d := startDaemon(t, h)
	d.waitForFirstPoll(t)
	_, done := dial(t, h)
	err := <-done
	if !errors.Is(err, ErrNodeStartFailed) || !strings.Contains(err.Error(), "last lines of "+h.NodeLog()) || !strings.Contains(err.Error(), "an attn daemon serves this home") {
		t.Errorf("DialStdio = %v", err)
	}
}

// A node's log says which tmux its agents start in and why it is attn's
// own, or why none will do: once, however many handshakes ask, and again
// where that changes. The user's home is written ~, and a handshake that
// went away before the answer was had says nothing.
func TestTheNodeLogsItsTmux(t *testing.T) {
	h := shortHome(t)
	const user = "/home/dev"
	t.Setenv("HOME", user)
	t.Chdir(t.TempDir())
	own := model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"}
	var now atomic.Pointer[model.HostTmux]
	var log lockedBuffer
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	survey := func(context.Context) model.HostTmux { return *now.Load() }
	now.Store(&own)
	go func() {
		served <- ServeNode(ctx, NodeOptions{Home: h, Log: testLogger(t, &log), Executable: os.Args[0], Tmux: survey,
			NewNode: func(*slog.Logger, model.HostKept) node.Node { return newGatedNode() }})
	}()
	for _, at := range []model.HostTmux{
		own,
		{Version: "3.4", Why: "too old for attn to start agents (3.5 or later); attn's own, 3.8a, can't be unpacked: no space left on device (write " + user + "/.attn/tmux/own)"},
		{Why: "not installed: attn starts agents in tmux 3.5 or later"},
		{Version: "3.6", Starts: true},
		own,
	} {
		now.Store(&at)
		for range 3 {
			if got := helloOn(t, h.NodeSocket()); got.Tmux == nil || *got.Tmux != at {
				t.Errorf("the handshake says %+v, want %+v", got.Tmux, at)
			}
		}
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	var got []string
	for line := range strings.Lines(log.String()) {
		var l struct{ Level, Msg, Tmux, Why string }
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(l.Msg, "agents") {
			got = append(got, strings.Join([]string{l.Level, l.Msg, l.Tmux, l.Why}, "|"))
		}
	}
	const mine = "INFO|agents start in attn's own tmux|3.8a|the system's 3.4 is too old"
	if want := []string{
		mine,
		"WARN|no tmux here will do for agents|3.4|too old for attn to start agents (3.5 or later); attn's own, 3.8a, can't be unpacked: no space left on device (write ~/.attn/tmux/own)",
		"WARN|no tmux here will do for agents||not installed: attn starts agents in tmux 3.5 or later",
		"INFO|agents start in the system's tmux|3.6|",
		mine,
	}; !slices.Equal(got, want) {
		t.Errorf("the log says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	var after lockedBuffer
	gone, leave := context.WithCancel(t.Context())
	leave()
	tell := tellTmux(func(context.Context) model.HostTmux { return model.HostTmux{Why: "interrupted: context canceled"} }, testLogger(t, &after), user)
	if tell(gone); after.String() != "" {
		t.Errorf("a handshake that went away: %s", after.String())
	}
}
