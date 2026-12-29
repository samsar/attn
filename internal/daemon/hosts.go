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
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/fleet"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/builtins"
	"github.com/samsar/attn/internal/search"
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

// withHosts always serves a fleet, so even its first remote can be
// added live. It also returns the fleet the API lists hosts from and the gate
// its provider hosts are held through, which also watches for the machines
// attn made that no host holds. Each host's log is read from the position
// attn.db records, acknowledged as this attn (attnID). While hosts: can't
// be read, the hosts db already knows are held as placeholders that never
// answer, so their agents stay unknown instead of ending as they would for
// a host config.yaml no longer names, and no machine is said to be held by
// none. A host of a provider this build lacks is held the same way, alone.
// No provider is asked anything as the daemon starts: a provider host is
// held offline until the gate's watcher, which the daemon starts once its
// hosts are held, hears its machine runs. An ssh host's node is
// kept at this Mac's Linux build, found beside the daemon's file as it
// starts.
func withHosts(ctx context.Context, n node.Node, opts Options, db heldHosts, started time.Time, log *slog.Logger) (node.Node, *fleet.Fleet, *gate, error) {
	return withProviders(ctx, n, opts, db, started, log, func(attn string) provider.Registry {
		return builtins.All(builtins.Options{Env: HostEnv(os.Environ()), Log: log, Attn: attn})
	})
}

// withProviders is withHosts with the providers built in, made for this
// attn's id.
func withProviders(ctx context.Context, n node.Node, opts Options, db heldHosts, started time.Time, log *slog.Logger,
	builtIn func(attn string) provider.Registry) (node.Node, *fleet.Fleet, *gate, error) {
	f := fleet.New(n, localHost(n.Info(), opts.Executable.Path, started, log), log)
	takes := opts.HostsTake
	if takes == nil {
		takes = n.Info().HarnessIDs()
	}
	followed, err := db.Followed(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read the agents attn follows: %w", err)
	}
	takes = withFollowed(takes, n.Info(), followed)
	f.Take(takes)
	read := config.ReadStartup(opts.Home.Config())
	hosts, unread := read.Hosts, read.Unread
	id, err := AttnID(opts.Home)
	if err != nil {
		return nil, nil, nil, err
	}
	set := provider.ForHosts(hosts, read.Providers, builtIn(id), log)
	g := newGate(set)
	log.Info("providers read", "hands_off", set.HandsOff(), "blocks", read.Providers.Blocks, "lacking", lacking(set, hosts))
	if unread != nil {
		names, err := heldBy(ctx, db)
		if err != nil {
			return nil, nil, nil, err
		}
		hosts = hosts[:0]
		for _, name := range names {
			hosts = append(hosts, config.Host{Name: name})
		}
		log.Warn("config.yaml's hosts: can't be read; the hosts attn.db has agents on are held, not answering, until it can",
			"problem", unread.String(), "hosts", len(names))
		g.unread = fmt.Errorf("config.yaml's hosts: can't be read: %s", unread)
	}
	if err := knownNodes(ctx, db, f); err != nil {
		return nil, nil, nil, err
	}
	r := remotes{opts: opts, attn: id, takes: takes, env: HostEnv(os.Environ()), claims: f, positions: positions{db}, log: log}
	for _, h := range hosts {
		_, lacks := set.Lacking(h.Name)
		switch {
		case unread != nil:
			f.Hold(r.offline(h, model.HostKindExec, g.unread))
		case h.Provider != "" && !lacks:
			f.Hold(r.machine(g, h))
		default:
			f.Hold(r.held(set, h))
		}
	}
	g.watch(opts.Home, log)
	// Serialize changes to a name, without waiting on another host's dial loop.
	changing := map[string]bool{}
	g.change = func(ctx context.Context, name string, hold bool) error {
		g.mu.Lock()
		if changing[name] {
			g.mu.Unlock()
			return fmt.Errorf("%s: already changing this host", name)
		}
		changing[name] = true
		g.mu.Unlock()
		defer func() { g.mu.Lock(); delete(changing, name); g.mu.Unlock() }()

		latest := config.ReadStartup(opts.Home.Config())
		i := slices.IndexFunc(latest.Hosts, func(h config.Host) bool { return h.Name == name })
		if latest.Unread != nil || !config.ValidHostName(name) || hold != (i >= 0) {
			return fmt.Errorf("%s: can't confirm host change in config.yaml", name)
		}
		if !hold {
			if err := f.Unhold(ctx, name); err != nil {
				return err
			}
			removed := config.Host{Name: name}
			g.watcher.Bind(removed)
			g.mu.Lock()
			g.set = g.set.WithHost(removed, log)
			delete(g.hosts, name)
			g.mu.Unlock()
			return nil
		}
		h := latest.Hosts[i]
		f.Replace(name, func() fleet.Member {
			g.watcher.Bind(h)
			g.mu.Lock()
			defer g.mu.Unlock()
			delete(g.hosts, name)
			g.set = g.set.WithHost(h, log)
			if _, lacks := g.set.Lacking(name); h.Provider != "" && !lacks {
				return r.machine(g, h)
			}
			return r.held(g.set, h)
		})
		return nil
	}
	log.Info("holding hosts beside this machine's node", "hosts", len(hosts), "attn", id)
	return f, f, g, nil
}

// lacking is the providers hosts name that set lacks, each once.
func lacking(set *provider.Set, hosts []config.Host) []string {
	var names []string
	for _, h := range hosts {
		if name, lacks := set.Lacking(h.Name); lacks && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// remotes builds the daemon's hosts.
type remotes struct {
	opts      Options
	attn      string
	takes     []string
	env       []string
	claims    wire.Claims
	positions wire.Positions
	log       *slog.Logger
	// builds are this Mac's Linux builds, found as the first ssh host is
	// held.
	builds *hostinstall.Builds
}

// base is h's options, reached by kind through conn. A provider host shows
// its provider and machine, the machine's state unknown until its provider
// says.
func (r *remotes) base(h config.Host, kind model.HostKind, conn wire.Connection) wire.RemoteOptions {
	o := wire.RemoteOptions{
		Name: h.Name, Kind: kind, Conn: conn,
		Version: version.Version, Commit: version.Commit, Claims: r.claims, Attn: r.attn, Takes: r.takes, Positions: r.positions, Log: r.log,
	}
	if h.Provider != "" {
		o.Provider, o.Machine, o.MachineState = h.Provider, h.Machine, model.MachineUnknown
	}
	return o
}

// held is h, a static host or one of a provider this build lacks, as the
// daemon holds it as it starts, from what set resolved as it was built,
// never a call: a static host by its reach; the other offline as kind
// none, never dialed, saying why.
func (r *remotes) held(set *provider.Set, h config.Host) *wire.Remote {
	name, lacks := set.Lacking(h.Name)
	reach, _, err := set.Known(h.Name)
	switch {
	case lacks:
		return r.offline(h, model.HostKindNone, fmt.Errorf("no provider %s in this build", name))
	case err != nil:
		return r.offline(h, model.HostKindNone, err)
	}
	return r.reached(h, reach)
}

// reached is h reached by reach.
func (r *remotes) reached(h config.Host, reach provider.Reach) *wire.Remote {
	if reach.Exec != nil {
		return r.exec(h, *reach.Exec)
	}
	dest, err := reach.SSH.Plain()
	if err != nil {
		return r.offline(h, model.HostKindNone, err)
	}
	return r.ssh(h, dest)
}

func (r *remotes) exec(h config.Host, reach provider.ExecReach) *wire.Remote {
	return wire.NewRemote(r.base(h, model.HostKindExec, execConn{argv: reach.Dial, env: r.env}))
}

// offline is h held offline, never dialed, saying why, as kind.
func (r *remotes) offline(h config.Host, kind model.HostKind, why error) *wire.Remote {
	return wire.NewRemote(r.base(h, kind, unreadConn{why: why}))
}

// ssh is an ssh: host reached at dest, upgraded to this Mac's Linux build
// for its node's architecture whenever its node is of another, under the
// host's lock.
func (r *remotes) ssh(h config.Host, dest string) *wire.Remote {
	conn := sshconn.New(sshconn.Options{
		Destination: dest, Login: logIn(h), HostKey: "attn host key " + h.Name, ControlDir: r.opts.Home.SSHDir(), Config: os.Getenv(sshconn.ConfigEnv), Env: r.env,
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
	o := r.base(h, model.HostKindSSH, conn)
	o.SSH = dest
	o.Upgrade = r.upgrade(h.Name, inst)
	o.Expect = expect(builds)
	return wire.NewRemote(o)
}

// logIn is the command that has ssh ask you for a login to h it can't do by
// itself.
func logIn(h config.Host) string { return "attn host login " + h.Name }

// working counts what is under way that a restart of the daemon would cut short.
type working struct{ n atomic.Int64 }

func (w *working) begin() (done func()) {
	w.n.Add(1)
	return func() { w.n.Add(-1) }
}

func (w *working) any() bool { return w.n.Load() > 0 }

// upgrade puts this Mac's build on host by inst, under the host's lock.
func (r *remotes) upgrade(host string, inst *hostinstall.Host) func(ctx context.Context, step func(string)) error {
	return func(ctx context.Context, step func(string)) error {
		lockCtx, cancel := context.WithTimeout(ctx, time.Second)
		lock, err := hostinstall.Lock(lockCtx, r.opts.Home.SSHDir(), host)
		cancel()
		if err != nil {
			return err
		}
		defer lock.Release()
		if r.opts.upgrades != nil {
			done := r.opts.upgrades.begin()
			defer done()
		}
		return restartTakesIt(inst.Upgrade(ctx, step))
	}
}

// expect is this Mac's Linux build for a node's system and architecture,
// from builds.
func expect(builds hostinstall.Builds) func(goos, arch string) (string, string, bool) {
	return func(goos, arch string) (string, string, bool) {
		b, ok := builds.By[arch]
		return b.Hash, b.Path, ok && goos == "linux"
	}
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

// withFollowed is takes with each harness this Mac's node runs that db follows an
// agent of on a host: this Mac lacking it, as while it updates itself, must not
// lose sight of them.
func withFollowed(takes []string, here node.Info, followed []store.Followed) []string {
	return slices.DeleteFunc(here.HarnessIDs(), func(id string) bool {
		return !slices.Contains(takes, id) && !slices.ContainsFunc(followed, func(a store.Followed) bool {
			return a.Agent.Host != model.HostLocal && a.Agent.Harness == id
		})
	})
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

// unreadConn stands in for a host attn can't reach: while config.yaml's
// hosts: can't be read, or of a provider this build lacks. It never
// connects, and says why; its redial costs nothing.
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
// process to a harness's session, so a node it starts never takes the
// daemon's home or a session's identity by mistake.
func HostEnv(environ []string) []string {
	env := adapter.Kinds.Scrub(environ)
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

// saidOnHosts gives the search index f's hosts, each with its node while attn is
// connected to it, and whether they are all: not while config.yaml's hosts: can't be
// read (g), when only those attn has agents on are held.
func saidOnHosts(f *fleet.Fleet, g *gate) func() ([]search.Host, bool) {
	return func() ([]search.Host, bool) {
		held := f.Hosts()[1:] // the first is this machine
		hosts := make([]search.Host, 0, len(held))
		for _, h := range held {
			out := search.Host{Name: h.Name}
			if n, ok := f.For(h.Name); ok && h.State == model.HostConnected {
				speaks, ok := n.(node.Speaks)
				out.Node, out.Older = speaks, !ok || !slices.Contains(n.Info().Capabilities, model.CapSaid)
			}
			for _, harness := range h.Harnesses {
				out.Harnesses = append(out.Harnesses, harness.ID)
			}
			hosts = append(hosts, out)
		}
		return hosts, g.unread == nil
	}
}
