package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/version"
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
// config.yaml no longer names. An ssh host's node is kept at this Mac's
// Linux build, found beside the daemon's file as it starts.
func withHosts(ctx context.Context, n node.Node, opts Options, db heldHosts, started time.Time, log *slog.Logger) (node.Node, *fleet.Fleet, error) {
	f := fleet.New(n, localHost(n.Info(), opts.Executable.Path, started, log), log)
	hosts, unread, _ := config.ReadHosts(opts.Home.Config())
	if unread != nil {
		names, err := heldBy(ctx, db)
		if err != nil {
			return nil, nil, err
		}
		hosts = hosts[:0]
		for _, name := range names {
			hosts = append(hosts, config.Host{Name: name})
		}
		log.Warn("config.yaml's hosts: can't be read; the hosts attn.db has agents on are held, not answering, until it can",
			"problem", unread.String(), "hosts", len(names))
	}
	if len(hosts) == 0 {
		return n, f, nil
	}
	id, err := AttnID(opts.Home)
	if err != nil {
		return nil, nil, err
	}
	if err := knownNodes(ctx, db, f); err != nil {
		return nil, nil, err
	}
	r := remotes{opts: opts, attn: id, env: HostEnv(os.Environ()), claims: f, positions: positions{db}, log: log}
	for _, h := range hosts {
		switch {
		case unread != nil:
			f.Hold(r.unread(h.Name, fmt.Errorf("config.yaml's hosts: can't be read: %s", unread)))
		case h.SSH != "":
			f.Hold(r.ssh(h))
		default:
			f.Hold(r.exec(h))
		}
	}
	log.Info("holding hosts beside this Mac's node", "hosts", len(hosts), "attn", id)
	return f, f, nil
}

// remotes builds the daemon's hosts.
type remotes struct {
	opts      Options
	attn      string
	env       []string
	claims    wire.Claims
	positions wire.Positions
	log       *slog.Logger
	// builds are this Mac's Linux builds, found as the first ssh host is
	// held.
	builds *hostinstall.Builds
}

func (r *remotes) base(name string, kind model.HostKind, conn wire.Connection) wire.RemoteOptions {
	return wire.RemoteOptions{
		Name: name, Kind: kind, Conn: conn,
		Version: version.Version, Commit: version.Commit, Claims: r.claims, Attn: r.attn, Positions: r.positions, Log: r.log,
	}
}

func (r *remotes) exec(h config.Host) *wire.Remote {
	return wire.NewRemote(r.base(h.Name, model.HostKindExec, execConn{argv: h.Exec, env: r.env}))
}

func (r *remotes) unread(name string, why error) *wire.Remote {
	return wire.NewRemote(r.base(name, model.HostKindExec, unreadConn{why: why}))
}

// ssh is an ssh host, upgraded to this Mac's Linux build for its node's
// architecture whenever its node is of another, under the host's lock.
func (r *remotes) ssh(h config.Host) *wire.Remote {
	conn := sshconn.New(sshconn.Options{
		Destination: h.SSH, ControlDir: r.opts.Home.SSHDir(), Config: os.Getenv(sshconn.ConfigEnv), Env: r.env,
		Log: r.log.With("host", h.Name),
	})
	if ok, why := conn.Multiplexed(); !ok {
		r.log.Warn("no ssh multiplexing", "host", h.Name, "why", why)
	}
	builds := r.linuxBuilds()
	inst := &hostinstall.Host{
		Name: h.Name, Conn: conn, Builds: builds, Self: hostinstall.SelfRevision(),
		Attn: r.attn, Version: version.Version, Commit: version.Commit, Log: r.log,
	}
	o := r.base(h.Name, model.HostKindSSH, conn)
	o.SSH = h.SSH
	o.Upgrade = func(ctx context.Context, step func(string)) error {
		lockCtx, cancel := context.WithTimeout(ctx, time.Second)
		lock, err := hostinstall.Lock(lockCtx, r.opts.Home.SSHDir(), h.Name)
		cancel()
		if err != nil {
			return err
		}
		defer lock.Release()
		return restartTakesIt(inst.Upgrade(ctx, step))
	}
	o.Expect = func(goos, arch string) (string, string, bool) {
		b, ok := builds.By[arch]
		return b.Hash, b.Path, ok && goos == "linux"
	}
	return wire.NewRemote(o)
}

// restartTakesIt says, of a Linux build that changed since the daemon found
// it, that attn daemon restart takes the new one, before the build's name:
// the host's why is cut short, and a path is long.
func restartTakesIt(err error) error {
	if changed, ok := errors.AsType[*hostinstall.BuildChangedError](err); ok {
		return fmt.Errorf("%w; attn daemon restart takes the new one: %s", hostinstall.ErrBuildChanged, filepath.Base(changed.Path))
	}
	return err
}

// linuxBuilds finds this Mac's Linux builds beside the daemon's file, once.
func (r *remotes) linuxBuilds() hostinstall.Builds {
	if r.builds == nil {
		b, err := hostinstall.FindBuilds(r.opts.Executable.Path)
		if err != nil {
			r.log.Warn("can't find the Linux builds beside the daemon; ssh hosts aren't upgraded", "err", err)
		}
		r.log.Info("Linux builds found", "dir", b.Dir, "builds", len(b.By))
		r.builds = &b
	}
	return *r.builds
}

// knownNodes tells f which host attn.db reads each node's log through:
// of two hosts reaching one node, that host keeps it.
func knownNodes(ctx context.Context, db heldHosts, f *fleet.Fleet) error {
	logs, err := db.HostLogs(ctx)
	if err != nil {
		return fmt.Errorf("read where attn stands in its hosts' logs: %w", err)
	}
	for _, l := range logs {
		f.Know(l.Host, l.Node)
	}
	return nil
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

// HostEnv is the environment of the commands that reach a host (ssh, an
// exec host's command): environ minus ATTN_HOME and the variables tying a
// process to a Claude session, so a node it starts never takes the
// daemon's home or a session's identity by mistake.
func HostEnv(environ []string) []string {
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

// lineWait bounds the wait for attn's line on an exec host's stream.
const lineWait = 30 * time.Second

// Dial runs the command and returns the stream from just after attn's
// line, which ctx bounds the wait for. The command then lives as long as
// the stream, not ctx.
func (c execConn) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	s, err := procutil.StartStream(c.argv, c.env)
	if err != nil {
		return nil, err
	}
	stream, _, err := wire.AfterLine(ctx, s, lineWait)
	return stream, err
}
