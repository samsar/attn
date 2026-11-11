package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/home"
)

// ErrNodeStartFailed means attn node dial-stdio started the home's node
// and it didn't come up. The error carries why: its exit and log tail, or
// the timeout.
var ErrNodeStartFailed = errors.New("attn node failed to start")

// nodeStartTimeout bounds the wait for a node dial-stdio started.
const nodeStartTimeout = 10 * time.Second

// DialOptions configure DialStdio.
type DialOptions struct {
	Home home.Home
	// Executable is this attn, run as attn node serve when no node
	// answers.
	Executable string
	// Stdin and Stdout carry the stream; nothing else is written to Stdout.
	Stdin  io.Reader
	Stdout io.Writer
	// Log reports, on stderr, failures before the stream begins.
	Log *slog.Logger

	// StartTimeout bounds the wait for a started node; zero means 10s.
	StartTimeout time.Duration
}

// DialStdio connects to the home's node, starting one detached if none
// answers, then relays bytes between Stdin/Stdout and the node's socket
// until either side closes or ctx ends. It holds no state, and the node
// outlives it: no connection ends a node.
func DialStdio(ctx context.Context, opts DialOptions) error {
	conn, err := dialNode(ctx, opts.Home)
	if err != nil {
		if conn, err = startNode(ctx, opts); err != nil {
			return err
		}
	}
	relay(ctx, conn, opts.Stdin, opts.Stdout)
	return nil
}

func dialNode(ctx context.Context, h home.Home) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "unix", h.NodeSocket())
}

// startNode starts h's node, one start among concurrent dials
// (node.start.lock), and connects once it answers.
func startNode(ctx context.Context, opts DialOptions) (net.Conn, error) {
	h := opts.Home
	if err := h.Ensure(opts.Log); err != nil {
		return nil, err
	}
	if err := home.ValidateSocketPath(h.NodeSocket()); err != nil {
		return nil, err
	}
	startLock, err := lockStart(ctx, h.NodeStartLockFile())
	if err != nil {
		return nil, err
	}
	defer startLock.Close()
	// Another dial may have started it meanwhile.
	if conn, err := dialNode(ctx, h); err == nil {
		return conn, nil
	}
	exited, err := spawnNode(h, opts.Executable)
	if err != nil {
		return nil, err
	}
	return awaitNode(ctx, h, exited, cmp.Or(opts.StartTimeout, nodeStartTimeout))
}

// spawnNode starts attn node serve for h detached, in its own session
// with spawnEnv's environment, appending its output (including any crash
// message) to node.log, and reaps it in the background.
func spawnNode(h home.Home, exe string) (<-chan error, error) {
	if err := rotateLog(h.NodeLog()); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(h.NodeLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the node's log: %w", err)
	}
	defer logFile.Close() // the child has its own descriptor once started

	// Not CommandContext: the node outlives this dial.
	cmd := exec.Command(exe, "node", "serve") //nolint:noctx // it must outlive ctx
	cmd.Env = spawnEnv(os.Environ(), h.Path)
	cmd.Dir = h.Path
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s node serve: %w", exe, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return exited, nil
}

// awaitNode connects to h's node once it answers within timeout, or says
// why not: the node exited (it lost the home to another, which then
// answers, or it refused) or took too long.
func awaitNode(ctx context.Context, h home.Home, exited <-chan error, timeout time.Duration) (net.Conn, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(startProbeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err := <-exited:
			if conn, derr := dialNode(ctx, h); derr == nil {
				return conn, nil
			}
			if err == nil {
				err = errors.New("it exited")
			}
			return nil, nodeFailed(h, err)
		case <-deadline.C:
			return nil, nodeFailed(h, fmt.Errorf("no answer on %s within %s", h.NodeSocket(), timeout))
		case <-tick.C:
			if conn, err := dialNode(ctx, h); err == nil {
				return conn, nil
			}
		}
	}
}

// nodeFailed builds the error for a node that didn't come up, quoting its
// log tail.
func nodeFailed(h home.Home, cause error) error {
	tail, err := logTail(h.NodeLog())
	if err != nil {
		return fmt.Errorf("%w: %w (log %s unreadable: %w)", ErrNodeStartFailed, cause, h.NodeLog(), err)
	}
	return fmt.Errorf("%w: %w\nlast lines of %s:\n%s", ErrNodeStartFailed, cause, h.NodeLog(), tail)
}

// relay copies bytes both ways between conn and the stream until either
// side closes or ctx ends, then closes conn.
func relay(ctx context.Context, conn net.Conn, stdin io.Reader, stdout io.Writer) {
	done := make(chan struct{}, 3)
	stop := context.AfterFunc(ctx, func() { done <- struct{}{} })
	defer stop()
	go func() {
		_, _ = io.Copy(conn, stdin) // either side ending ends the stream; neither is an error
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(stdout, conn)
		done <- struct{}{}
	}()
	<-done
	_ = conn.Close() // the stream ended already
}
