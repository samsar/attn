package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/version"
)

const (
	// stderrKeep is how many trailing bytes of an exec host command's stderr
	// are kept, and stderrLines how many last lines explain why it ended.
	stderrKeep  = 4 << 10
	stderrLines = 3
	// execWaitDelay bounds the wait for a command's stderr to close after it
	// exits, since a process it left behind may hold it open.
	execWaitDelay = 2 * time.Second
)

// heldHosts is attn.db's view of the hosts the control plane holds: the
// agents it follows (store.Store's Followed) and its position in each
// host's log (HostLogs).
type heldHosts interface {
	Followed(ctx context.Context) ([]store.Followed, error)
	HostLogs(ctx context.Context) ([]store.HostLog, error)
}

// withHosts returns the node the daemon serves: n alone, or n in a fleet
// with each host config.yaml names (read at startup), plus the fleet the
// API lists hosts from. Each host's log is read from the position attn.db
// records, acknowledged as this attn (attnID). While hosts: can't be read,
// the hosts db already knows are held as placeholders that never answer,
// so their agents stay unknown instead of ending as they would for a host
// config.yaml no longer names.
func withHosts(ctx context.Context, n node.Node, opts Options, db heldHosts, started time.Time, log *slog.Logger) (node.Node, *fleet.Fleet, error) {
	f := fleet.New(n, localHost(n.Info(), opts.Executable.Path, started, log), log)
	conns := map[string]wire.Connection{}
	hosts, unread, _ := config.ReadHosts(opts.Home.Config())
	names := make([]string, 0, len(hosts))
	env := hostEnv(os.Environ())
	for _, h := range hosts {
		names, conns[h.Name] = append(names, h.Name), execConn{argv: h.Exec, env: env}
	}
	if unread != nil {
		var err error
		if names, err = heldBy(ctx, db); err != nil {
			return nil, nil, err
		}
		conn := unreadConn{why: fmt.Errorf("config.yaml's hosts: can't be read: %s", unread)}
		for _, name := range names {
			conns[name] = conn
		}
		log.Warn("config.yaml's hosts: can't be read; the hosts attn.db has agents on are held, not answering, until it can",
			"problem", unread.String(), "hosts", len(names))
	}
	if len(names) == 0 {
		return n, f, nil
	}
	id, err := attnID(opts.Home)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range names {
		f.Hold(wire.NewRemote(wire.RemoteOptions{
			Name: name, Kind: model.HostKindExec, Conn: conns[name],
			Version: version.Version, Commit: version.Commit, Claims: f, Attn: id, Positions: positions{db}, Log: log,
		}))
	}
	log.Info("holding hosts beside this Mac's node", "hosts", len(names), "attn", id)
	return f, f, nil
}

// heldBy returns, by name, every host but this Mac that db follows agents
// on or has a log position for.
func heldBy(ctx context.Context, db heldHosts) ([]string, error) {
	followed, err := db.Followed(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the agents attn follows: %w", err)
	}
	logs, err := db.HostLogs(ctx)
	if err != nil {
		return nil, fmt.Errorf("read where attn stands in its hosts' logs: %w", err)
	}
	var hosts []string
	for _, a := range followed {
		hosts = append(hosts, a.Agent.Host)
	}
	for _, l := range logs {
		hosts = append(hosts, l.Host)
	}
	hosts = slices.DeleteFunc(hosts, func(h string) bool { return h == model.HostLocal })
	slices.Sort(hosts)
	return slices.Compact(hosts), nil
}

// positions reads the control plane's position in each host's log from
// attn.db: where a host node's log is read from as its stream opens.
type positions struct{ db heldHosts }

func (p positions) Position(ctx context.Context, host string) (node.Position, bool, error) {
	logs, err := p.db.HostLogs(ctx)
	if err != nil {
		return node.Position{}, false, fmt.Errorf("read where attn stands in its hosts' logs: %w", err)
	}
	for _, l := range logs {
		if l.Host == host {
			return node.Position{Node: l.Node, Epoch: l.Epoch, Seq: l.Seq, At: l.At}, true, nil
		}
	}
	return node.Position{}, false, nil
}

// unreadConn stands in for a host while config.yaml's hosts: can't be
// read: it never connects, and says why.
type unreadConn struct{ why error }

func (c unreadConn) Dial(context.Context) (io.ReadWriteCloser, error) { return nil, c.why }

// localHost describes the daemon's own node for GET /v1/hosts: info's
// details, this build's, and the hash of its executable at exe.
func localHost(info node.Info, exe string, started time.Time, log *slog.Logger) model.Host {
	hash, err := wire.HashFile(exe)
	if err != nil {
		log.Warn("can't hash the daemon's binary; the hosts' list says no hash for it", "err", err)
	}
	return model.Host{
		Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Since: started,
		Node: &model.HostNode{
			ID: info.ID, Machine: info.Host, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Version: version.Version, Commit: version.Commit, Hash: hash,
		},
	}
}

// hostEnv is an exec host command's environment: the daemon's minus
// ATTN_HOME and the variables tying a process to a Claude session, so a
// node it starts never takes the daemon's home or a session's identity by
// mistake.
func hostEnv(environ []string) []string {
	env := claude.ScrubEnv(environ)
	out := env[:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "ATTN_HOME=") {
			out = append(out, kv)
		}
	}
	return out
}

// execConn connects to an exec host by running argv exactly as given in
// env, its stdin and stdout the stream to attn node dial-stdio at the far
// end.
type execConn struct {
	argv, env []string
}

// Dial runs the command, which lives as long as the stream, not ctx.
func (c execConn) Dial(context.Context) (io.ReadWriteCloser, error) {
	return startExec(c.argv, c.env)
}

// execStream is a running exec host command: its stdin and stdout are the
// stream, and its stderr's last lines say why it ended. Closing the stream
// kills it and its process group.
type execStream struct {
	name   string // the command, as a person reads it
	cmd    *exec.Cmd
	stdin  *os.File
	stdout *os.File
	stderr *tail
	exited chan struct{} // closed once Wait returns, waitErr its error
	// waitErr is the command's exit, read once exited is closed.
	waitErr error

	closeOnce sync.Once
	// killed reports that Close sent SIGKILL, which ended the command
	// unless it had already exited, as its exit status shows.
	killed atomic.Bool
}

// startExec starts argv in its own process group, so the stream's end
// kills whatever it started too. Its pipes are the stream itself, so no
// exec goroutine sits between them and HTTP/2.
func startExec(argv, env []string) (*execStream, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("make the command's stdin: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("make the command's stdout: %w", err), inR.Close(), inW.Close())
	}
	s := &execStream{name: filepath.Base(argv[0]), stdin: inW, stdout: outR, stderr: &tail{max: stderrKeep}, exited: make(chan struct{})}
	// Not CommandContext: the command lives as long as the stream, whatever
	// dialed it.
	s.cmd = exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // G204: config.yaml's argv, run whole as the person wrote it
	s.cmd.Env = env
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = inR, outW, s.stderr
	s.cmd.WaitDelay = execWaitDelay
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	startErr := s.cmd.Start()
	// The command holds its own pipe ends now, or never will.
	closeErr := errors.Join(inR.Close(), outW.Close())
	if startErr != nil {
		return nil, errors.Join(fmt.Errorf("run %s: %w", argv[0], startErr), inW.Close(), outR.Close(), closeErr)
	}
	go func() {
		s.waitErr = s.cmd.Wait()
		close(s.exited)
	}()
	return s, nil
}

func (s *execStream) Read(p []byte) (int, error)  { return s.stdout.Read(p) }
func (s *execStream) Write(p []byte) (int, error) { return s.stdin.Write(p) }

// Close kills the command and its group, unless it already exited, and
// waits for it.
func (s *execStream) Close() error {
	s.closeOnce.Do(func() {
		select {
		case <-s.exited:
		default:
			s.killed.Store(true)
			// It may exit as it is killed; either way it is gone.
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
		}
		_, _ = s.stdin.Close(), s.stdout.Close()
		<-s.exited
	})
	return nil
}

// EndedBecause returns why the command ended, once the stream is closed:
// its last stderr lines, after its exit status if it exited by itself; nil
// when it was killed or exited 0 without saying anything.
func (s *execStream) EndedBecause() error {
	<-s.exited
	words, killed := s.stderr.lastLines(stderrLines), s.killed.Load() && signalled(s.waitErr, syscall.SIGKILL)
	switch {
	case words == "" && (killed || s.waitErr == nil):
		return nil
	case words == "":
		return fmt.Errorf("%s exited: %w", s.name, s.waitErr)
	case killed || s.waitErr == nil:
		return fmt.Errorf("%s said: %s", s.name, words)
	}
	return fmt.Errorf("%s exited (%w): %s", s.name, s.waitErr, words)
}

// signalled reports whether exit error err says sig ended the command.
func signalled(err error, sig syscall.Signal) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok {
		return false
	}
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == sig
}

// tail keeps the last max bytes written to it.
type tail struct {
	max int
	mu  sync.Mutex
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// lastLines returns its last n non-blank lines, joined on one line.
func (t *tail) lastLines(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var lines []string
	for line := range strings.SplitSeq(string(t.b), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return strings.Join(lines[max(0, len(lines)-n):], " · ")
}
