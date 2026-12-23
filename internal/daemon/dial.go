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
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node/wire"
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
	// Stdin and Stdout carry the stream; nothing else is written to Stdout
	// but attn's line before it (wire.Line).
	Stdin  io.Reader
	Stdout io.Writer
	// Log reports, on stderr, failures before the stream begins.
	Log *slog.Logger

	// StartTimeout bounds the wait for a started node; zero means 10s.
	StartTimeout time.Duration
	// systemd reaches the user's systemd manager; nil means this
	// machine's, on Linux, and none elsewhere.
	systemd *systemd
	// loginEnv reads the user's login shell environment; nil means
	// loginEnv, this machine's.
	loginEnv func(context.Context) ([]string, error)
}

// DialStdio writes attn's line (wire.Line), then connects to the home's
// node, starting one if none answers, and relays bytes between
// Stdin/Stdout and the node's socket until either side closes or ctx ends.
// A node is kept by a transient systemd user unit where the user's manager
// keeps one, else detached. DialStdio holds no state, and the node
// outlives it: no connection ends a node.
func DialStdio(ctx context.Context, opts DialOptions) error {
	if _, err := io.WriteString(opts.Stdout, wire.Line); err != nil {
		return fmt.Errorf("write attn's line: %w", err)
	}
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
	if err := ensureHome(h, opts.Executable, opts.Log); err != nil {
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
	login := opts.loginEnv
	if login == nil {
		login = loginEnv
	}
	env := nodeEnv(ctx, h, login)
	sd := opts.systemd
	if sd == nil {
		sd = thisSystemd()
	}
	if sd.keeps() {
		err := sd.startNode(ctx, h, opts.Executable, env)
		if err == nil {
			return awaitNode(ctx, h, nil, cmp.Or(opts.StartTimeout, nodeStartTimeout))
		}
		logToNode(h, "can't start the node by systemd; starting it detached", err)
	}
	exited, err := spawnNode(h, opts.Executable, env)
	if err != nil {
		return nil, err
	}
	return awaitNode(ctx, h, exited, cmp.Or(opts.StartTimeout, nodeStartTimeout))
}

// nodeVars are what a node takes of the environment it starts in: PATH,
// which finds tmux and each harness, and, where set, CLAUDE_CONFIG_DIR, the
// Claude home whose sign-in and sessions it reads, and what says where
// OpenCode keeps its database and config.
var nodeVars = append([]string{"PATH", config.ClaudeHomeEnv}, opencode.PlaceEnv...)

// nodeEnv is what a node starts with of the user's login shell's
// environment (nodeVars), as a terminal tab's, which agents on a Mac start
// in too. An ssh session misses what ~/.bashrc sets after it returns early
// for a shell that isn't interactive, as Ubuntu's does: a tmux the user
// put first on PATH, or a Claude home of theirs. nil means the shell
// couldn't be read, said in node.log: the node then starts in the dial's.
func nodeEnv(ctx context.Context, h home.Home, login func(context.Context) ([]string, error)) []string {
	env, err := login(ctx)
	if err == nil {
		if lookupEnv(env, "PATH") != "" {
			return pick(env, nodeVars)
		}
		err = errors.New("it sets no PATH")
	}
	logToNode(h, "can't read the login shell's PATH; the node starts in the ssh session's", err)
	return nil
}

// pick is each of names that env sets, as name=value.
func pick(env, names []string) []string {
	var out []string
	for _, name := range names {
		if v := lookupEnv(env, name); v != "" {
			out = append(out, name+"="+v)
		}
	}
	return out
}

// lookupEnv is the value of the last of env's variables named key, "" for
// none.
func lookupEnv(env []string, key string) string {
	for _, kv := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v
		}
	}
	return ""
}

// logToNode writes a warning to h's node.log, which the node's own lines
// share.
func logToNode(h home.Home, msg string, err error) {
	f, ferr := os.OpenFile(h.NodeLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if ferr != nil {
		return // nowhere to say it; the node starts detached all the same
	}
	defer f.Close()
	slog.New(slog.NewJSONHandler(f, nil)).Warn(msg, "err", err)
}

// spawnNode starts attn node serve for h detached, in its own session
// with spawnEnv's environment, env's variables set over it, appending its
// output (including any crash message) to node.log, and reaps it in the
// background.
func spawnNode(h home.Home, exe string, env []string) (<-chan error, error) {
	if err := rotateLog(h.NodeLog()); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(h.NodeLog(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open the node's log: %w", err)
	}
	defer logFile.Close() // the child has its own descriptor once started

	// Not CommandContext: the node outlives this dial.
	cmd := exec.Command(exe, "node", "serve") //nolint:noctx,gosec // it must outlive ctx; G702: exe is this attn's own file
	cmd.Env = spawnEnv(os.Environ(), h.Path)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		cmd.Env = append(slices.DeleteFunc(cmd.Env, func(have string) bool { return strings.HasPrefix(have, name+"=") }), kv)
	}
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
// answers, or it refused) or took too long. A nil exited is a node
// systemd runs, which never exits from here.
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
