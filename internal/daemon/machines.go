package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/version"
)

// watchEvery, where set, lists every provider that often while all is
// well, in place of the watcher's cadence: only a build with the attnfake
// tag sets it (watch_attnfake.go), so the end-to-end tests list every
// second.
var watchEvery time.Duration

// gate is the daemon's provider hosts: what their providers last said of
// each machine, the watcher that hears it, and each host's way in, decided
// at each dial. Only a machine its provider says is running is dialed, so
// no dial of attn's wakes one.
type gate struct {
	change   func(context.Context, string, bool) error
	set      *provider.Set
	machines *provider.Machines
	watcher  *provider.Watcher
	hosts    map[string]*machineHost
	// unread is why config.yaml's hosts: can't be read, while the hosts
	// attn.db knows are held as placeholders.
	unread error
	// changed is told once the machines no host holds change, set as Run
	// begins.
	changed func()

	mu sync.Mutex
	// kept is the machines this attn made that no host holds, by provider.
	kept map[string][]provider.Machine
}

// newGate is a gate for set's provider hosts, none held yet.
func newGate(set *provider.Set) *gate {
	return &gate{set: set, machines: provider.NewMachines(), hosts: map[string]*machineHost{}, changed: func() {}, kept: map[string][]provider.Machine{}}
}

// watch makes the gate's watcher, once every host is held. While
// config.yaml's hosts: can't be read, what they hold isn't known, so no
// machine is looked for beyond them.
func (g *gate) watch(h home.Home, log *slog.Logger) {
	o := provider.WatchOptions{Machines: g.machines, Connection: g.connection, Log: log, Every: watchEvery}
	if g.unread == nil {
		o.Marks, o.Kept = marks{home: h}, g.keep
	}
	g.watcher = g.set.Watcher(o)
}

// keep takes in a provider's machines that this attn made and no host
// holds.
func (g *gate) keep(name string, machines []provider.Machine) {
	g.mu.Lock()
	g.kept[name] = machines
	g.mu.Unlock()
	g.changed()
}

// Kept is the machines this attn made that no host holds, as their
// providers last listed them, by provider and id.
func (g *gate) Kept() []model.KeptMachine {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []model.KeptMachine
	for _, name := range slices.Sorted(maps.Keys(g.kept)) {
		for _, m := range g.kept[name] {
			out = append(out, model.KeptMachine{Provider: name, Machine: m.ID, Name: provider.MadeFor(m.ID), State: m.State, Location: m.Location, Kind: m.Kind})
		}
	}
	return out
}

// connection is host's connection, as its node answers.
func (g *gate) connection(host string) model.HostState {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h := g.hosts[host]; h != nil {
		return h.Remote.Status().State
	}
	return model.HostOffline
}

// Run lists the providers until ctx ends, telling changed of each change
// of the machines no host holds.
func (g *gate) Run(ctx context.Context, changed func()) {
	g.changed = changed
	g.watcher.Run(ctx)
}

// Reach is host's reach as the gate dials it: its ssh: override, else
// its provider's, while its machine runs.
func (g *gate) Reach(host string) (provider.Reach, error) {
	h, err := g.held(host)
	if err != nil {
		return provider.Reach{}, err
	}
	_, reach, err := h.conn.reach()
	if err != nil {
		return provider.Reach{}, &api.NoReachError{Why: err.Error()}
	}
	return reach, nil
}

// Look lists host's provider now.
func (g *gate) Look(host string) error {
	if _, err := g.held(host); err != nil {
		return err
	}
	g.watcher.Look(host)
	return nil
}

// held is host held through the gate, or why it isn't: an ssh: or exec:
// host, one of a provider this build lacks, a placeholder, or none.
func (g *gate) held(host string) (*machineHost, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h := g.hosts[host]; h != nil {
		return h, nil
	}
	if p, lacks := g.set.Lacking(host); lacks {
		return nil, &api.NoReachError{Why: "no provider " + p + " in this build"}
	}
	if _, known, _ := g.set.Known(host); known {
		return nil, fmt.Errorf("%w: %s is reached as config.yaml's ssh: or exec: says", api.ErrNotAMachine, host)
	}
	if g.unread != nil {
		return nil, &api.NoReachError{Why: g.unread.Error()}
	}
	return nil, fmt.Errorf("%w: attn holds no host %s", api.ErrNoHost, host)
}

// machine is h, a provider host, held through the gate: its way in decided
// at each dial, its status saying its machine as its provider last did,
// and, reached by ssh, kept at this Mac's build as an ssh: host is, but
// never while its machine isn't running; reached by a command, its node
// taken as an exec: host's is.
func (r *remotes) machine(g *gate, h config.Host) *machineHost {
	conn := &machineConn{host: h, machines: g.machines, holds: func() bool { return g.watcher.Holds(h.Name) }, env: r.env,
		log: r.log.With("host", h.Name), ssh: func(dest string, newKey bool) *sshconn.Conn {
			return sshconn.New(sshconn.Options{
				Destination: dest, Shown: h.Provider + "'s " + h.Machine, AcceptNewKey: newKey, Login: logIn(h),
				ControlDir: r.opts.Home.SSHDir(), Config: os.Getenv(sshconn.ConfigEnv), Env: r.env, Log: r.log.With("host", h.Name),
			})
		}}
	builds := r.linuxBuilds()
	inst := &hostinstall.Host{
		Name: h.Name, Conn: conn, Builds: builds, Self: hostinstall.SelfRevision(),
		Attn: r.attn, Version: version.Version, Commit: version.Commit, Log: r.log,
	}
	o := r.base(h, model.HostKindNone, conn)
	upgrade := r.upgrade(h.Name, inst)
	o.Upgrade = func(ctx context.Context, step func(string)) error {
		err := upgrade(ctx, step)
		if errors.Is(err, wire.ErrNoAttn) {
			return notOn(h)
		}
		return err
	}
	o.Expect = expect(builds)
	o.PutsItself = func() bool { return conn.kind() == model.HostKindSSH }
	m := &machineHost{Remote: wire.NewRemote(o), conn: conn, machines: g.machines, left: func(host string) { g.watcher.Left(host) },
		changed: make(chan struct{}, 1)}
	g.hosts[h.Name] = m
	return m
}

// notOn is wire.ErrNoAttn for h, a provider host config.yaml holds, naming
// attn host add with h's name alone, which puts attn there through h's
// reach: given its provider and machine too, add finds h in config.yaml
// already and changes nothing.
func notOn(h config.Host) error {
	return noAttnOn(fmt.Sprintf("attn isn't on %s: attn host add %s puts it there", h.Name, h.Name))
}

// noAttnOn is wire.ErrNoAttn in a provider host's words, which name the
// command that puts attn there and never the machine's destination.
type noAttnOn string

func (e noAttnOn) Error() string { return string(e) }

func (noAttnOn) Is(target error) bool { return target == wire.ErrNoAttn }

// machineConn is a provider host's way in, decided at each dial by what
// its provider last said of its machine: a dial attn declines is a
// *wire.HeldError until that changes. Reached by ssh, it keeps one
// connection while the destination stays, closing its master once it
// changes, and takes the host key of a machine attn made on first sight;
// it is a hostinstall.Conn too, so the host is upgraded through it.
type machineConn struct {
	host     config.Host
	machines *provider.Machines
	holds    func() bool
	env      []string
	log      *slog.Logger
	ssh      func(dest string, newKey bool) *sshconn.Conn

	mu   sync.Mutex
	dest string
	conn *sshconn.Conn
	way  model.HostKind
	// left is when the host last left connected: a stream that dies may
	// be its machine pausing, which a list asked before can't say.
	left time.Time
}

// clock is how a machine's since reads in its why: 10:42.
const clock = "15:04"

// by is t to the minute, for what happens by then: rounded up, so it is
// never said to happen sooner than it does.
func by(t time.Time) string {
	return t.Add(time.Minute - time.Nanosecond).Truncate(time.Minute).Local().Format(clock)
}

// reach is the host's reach now, and the hold until it may change: its
// ssh: override, else its provider's, while its provider says its machine
// runs; else why it isn't dialed, a *wire.HeldError. A host that left
// connected waits for a list asked since, saying so, and, where the last
// failed, when attn asks again, before the provider's words, which the
// cut of a host's why may take; unless its provider fails, where
// heldWhy's rule holds instead.
func (c *machineConn) reach() (until <-chan struct{}, r provider.Reach, err error) {
	until, newer := c.machines.Changed(c.host.Name), c.machines.Heard(c.host.Name)
	seen, heard := c.machines.Get(c.host.Name)
	if why := c.heldWhy(seen, heard); why != "" {
		return until, provider.Reach{}, &wire.HeldError{Why: why, Until: until}
	}
	if seen.Failing == "" && seen.At.Before(c.leftAt()) {
		why := fmt.Sprintf("%s stopped answering: waiting for %s to say how its machine is", c.host.Name, c.host.Provider)
		if seen.ListFailed != "" {
			why += fmt.Sprintf("; attn asks %s again by %s, as the last list failed: %s", c.host.Provider, by(seen.NextList), seen.ListFailed)
		}
		return newer, provider.Reach{}, &wire.HeldError{Why: why, Until: newer}
	}
	switch {
	case c.host.SSH != "":
		return until, provider.Reach{SSH: &provider.SSHReach{Destination: c.host.SSH}}, nil
	case seen.Reach == nil:
		return until, provider.Reach{}, &wire.HeldError{Why: "waiting for " + c.host.Provider + " to say how attn reaches it", Until: until}
	}
	return until, *seen.Reach, nil
}

// heldWhy is why the machine isn't dialed now, "" while it is: before its
// provider has said anything, while it fails and a dial might wake the
// machine, and in any state but running.
func (c *machineConn) heldWhy(seen provider.Seen, heard bool) string {
	switch {
	case !heard:
		return "waiting for " + c.host.Provider + " to say how attn reaches it"
	case seen.Failing != "" && (c.holds() || seen.State != model.MachineRunning):
		return fmt.Sprintf("%s isn't answering (%s); attn doesn't dial %s until it does", c.host.Provider, seen.Failing, c.host.Name)
	}
	return MachineWhy(c.host, seen)
}

// MachineWhy is why attn doesn't reach host's machine in the state seen
// says, its provider's last word, and since when where seen says, with
// what to do where it is up to you: "" while it runs.
func MachineWhy(host config.Host, seen provider.Seen) string {
	name, p := host.Name, host.Provider
	since := ""
	if !seen.Since.IsZero() {
		since = " since " + seen.Since.Local().Format(clock)
	}
	switch seen.State {
	case model.MachineRunning:
		return ""
	case model.MachineAsleep:
		return fmt.Sprintf("%s is asleep%s: attn host start %s wakes it", name, since, name)
	case model.MachineStopped:
		return fmt.Sprintf("%s is stopped%s: attn host start %s starts it", name, since, name)
	case model.MachineStarting:
		return name + " is starting"
	case model.MachineMissing:
		return fmt.Sprintf("%s lists no %s%s: attn host forget %s once it's gone", p, name, since, name)
	case model.MachineError:
		if seen.Why == "" {
			return fmt.Sprintf("%s says %s is in error", p, name)
		}
		return fmt.Sprintf("%s says %s is in error: %s", p, name, seen.Why)
	case model.MachineUnknown:
		if seen.Unlisted {
			return fmt.Sprintf("%s lists no %s, %s's machine: check its name in config.yaml, or attn host remove %s --forget once it's gone",
				p, host.Machine, name, name)
		}
	}
	if seen.Why == "" {
		return fmt.Sprintf("%s doesn't say how %s is; it isn't dialed", p, name)
	}
	return fmt.Sprintf("%s says %s is %s, which attn doesn't know; it isn't dialed", p, name, seen.Why)
}

// Dial dials the machine its reach's way, or declines with why.
func (c *machineConn) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	conn, err := c.current(ctx)
	if err != nil {
		return nil, err
	}
	return conn.Dial(ctx)
}

// Exec runs call on the machine by ssh, or declines as Dial does, so an
// upgrade never wakes a machine.
func (c *machineConn) Exec(ctx context.Context, call sshconn.Call) ([]byte, error) {
	conn, err := c.current(ctx)
	if err != nil {
		return nil, err
	}
	ssh, ok := conn.(*sshconn.Conn)
	if !ok {
		return nil, fmt.Errorf("%w: %s is reached by a command, which attn doesn't put itself on", wire.ErrRefused, c.host.Name)
	}
	return ssh.Exec(ctx, call)
}

// Destination is the ssh destination dialed last, "" before any.
func (c *machineConn) Destination() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dest
}

// leave notes that the host left connected at t.
func (c *machineConn) leave(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.left = t
}

// leftAt is when the host last left connected, zero before it did.
func (c *machineConn) leftAt() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.left
}

// kind is how the machine is reached now: ssh or exec, none before any.
func (c *machineConn) kind() model.HostKind {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.way == "" {
		return model.HostKindNone
	}
	return c.way
}

// current is the connection to dial now, by the host's reach.
func (c *machineConn) current(ctx context.Context) (wire.Connection, error) {
	until, reach, err := c.reach()
	if err != nil {
		return nil, err
	}
	if reach.Exec != nil {
		c.mu.Lock()
		c.way = model.HostKindExec
		c.mu.Unlock()
		return execConn{argv: reach.Exec.Dial, env: c.env}, nil
	}
	dest, err := reach.SSH.Plain()
	if err != nil {
		return nil, &wire.HeldError{Why: err.Error(), Until: until}
	}
	return c.sshTo(ctx, dest), nil
}

// takesNewKey reports whether ssh takes the machine's host key on first
// sight: one attn made, which its provider's own login vouched for as it
// made it, reached as its provider says; never config.yaml's ssh:, a
// destination of yours.
func (c *machineConn) takesNewKey() bool {
	seen, _ := c.machines.Get(c.host.Name)
	return seen.Ours && c.host.SSH == ""
}

// sshTo is the connection to dest: the one kept while dest stays, else a
// new one, the old one's master closed. A new one that takes a host key
// on first sight says so, as a key taken is a trust attn decided.
func (c *machineConn) sshTo(ctx context.Context, dest string) *sshconn.Conn {
	newKey := c.takesNewKey()
	c.mu.Lock()
	old := c.conn
	if old != nil && c.dest == dest {
		c.mu.Unlock()
		return old
	}
	c.conn, c.dest, c.way = c.ssh(dest, newKey), dest, model.HostKindSSH
	conn := c.conn
	c.mu.Unlock()
	if old != nil {
		if err := old.Exit(ctx); err != nil {
			c.log.Warn("closing attn's ssh master for the machine's old destination failed", "err", err)
		}
		c.log.Info("the machine's destination changed; attn reaches it anew")
	}
	if newKey {
		c.log.Info("ssh takes the machine's host key on first sight, as attn made it")
	}
	return conn
}

// machineHost is a provider host's node as the fleet holds it: its
// Remote, its status filled from what its provider last said of its
// machine, and its changes the Remote's and the machine's. A host leaving
// connected has the watcher list its provider, and isn't dialed again
// until that list, or a later one, says how its machine is.
type machineHost struct {
	*wire.Remote
	conn     *machineConn
	machines *provider.Machines
	left     func(host string)
	changed  chan struct{}
}

func (m *machineHost) MachineInfo() (string, model.MachineState, time.Time) {
	prov, state, since := m.Remote.MachineInfo()
	if seen, ok := m.machines.Get(m.Name()); ok {
		return prov, seen.State, seen.Since
	}
	return prov, state, since
}

func (m *machineHost) Status() model.Host {
	st := m.Remote.Status()
	st.Kind = m.conn.kind()
	seen, ok := m.machines.Get(st.Name)
	if !ok {
		return st
	}
	st.MachineState, st.MachineSince = seen.State, seen.Since
	if seen.Left > 0 {
		st.LeftS = int64(max(seen.Left-time.Since(seen.At), 0) / time.Second)
	}
	st.Location, st.MachineKind, st.Ours, st.MachineWhy, st.ProviderFailing = seen.Location, seen.Kind, seen.Ours, seen.Why, seen.Failing
	st.MachineUnlisted = seen.Unlisted
	if st.MachineShown() {
		// What ssh wanted of you as it last ran, it can't be given now.
		st.NeedsLogin, st.TooManyKeys, st.KeyChanged = false, false, false
	}
	return st
}

func (m *machineHost) Changed() <-chan struct{} { return m.changed }

// Run keeps the host connected as its Remote does, until ctx ends,
// signalling Changed at each change of the Remote's or the machine's.
func (m *machineHost) Run(ctx context.Context) error {
	var forwarding sync.WaitGroup
	forwarding.Go(func() { m.forward(ctx) })
	err := m.Remote.Run(ctx)
	forwarding.Wait()
	return err
}

// forward signals Changed at each change of the Remote's or the
// machine's, and notes when the host leaves connected, for the gate and
// the watcher. The Remote redials no sooner than its backoff's first
// second after a drop, long after this notes it, but where you log in to
// the host in between.
func (m *machineHost) forward(ctx context.Context) {
	name := m.Name()
	connected := false
	for {
		heard := m.machines.Changed(name)
		select {
		case <-ctx.Done():
			return
		case <-heard:
		case <-m.Remote.Changed():
			now := m.Remote.Status().State == model.HostConnected
			if connected && !now {
				m.conn.leave(time.Now())
				m.left(name)
			}
			connected = now
		}
		select {
		case m.changed <- struct{}{}:
		default:
		}
	}
}
