package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
	"github.com/samsar/attn/internal/version"
)

// The API's dial route reaches a provider host's Remote too.
var _ interface{ Redial() } = (*machineHost)(nil)

// counting is a connection that counts its dials.
type counting struct {
	wire.Connection
	dials atomic.Int32
}

func (c *counting) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	c.dials.Add(1)
	return c.Connection.Dial(ctx)
}

// gated is host sb, provider fake's machine m1, through the gate: its
// conn, dials counted, and a Remote over it; holds says whether a failing
// provider holds it.
type gated struct {
	machines *provider.Machines
	conn     *machineConn
	counted  *counting
	remote   *wire.Remote
	holds    atomic.Bool
}

func newGated(override string, ssh func(dest string, newKey bool) *sshconn.Conn) *gated {
	g := &gated{machines: provider.NewMachines()}
	g.holds.Store(true)
	g.conn = &machineConn{host: config.Host{Name: "sb", Provider: "fake", Machine: "m1", SSH: override}, machines: g.machines,
		holds: g.holds.Load, log: slog.New(slog.DiscardHandler), ssh: ssh}
	g.counted = &counting{Connection: g.conn}
	g.remote = wire.NewRemote(wire.RemoteOptions{Name: "sb", Kind: model.HostKindNone, Conn: g.counted, Provider: "fake", Machine: "m1",
		MachineState: model.MachineUnknown, Log: slog.New(slog.DiscardHandler)})
	return g
}

// run runs the Remote until the test's bubble ends.
func (g *gated) run(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = g.remote.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	synctest.Wait()
}

var noDial = &provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/nonexistent/attn-test-dial"}}}

// A provider host isn't dialed before its provider's first list says its
// machine runs: the Remote waits on what attn hears of the machine, not a
// timer, each state held in its words; running, it is dialed.
func TestOnlyRunningIsDialed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGated("", nil)
		g.run(t)
		st := g.remote.Status()
		if g.counted.dials.Load() != 1 || st.State != model.HostOffline || st.Why != "waiting for fake to say how attn reaches it" {
			t.Fatalf("before a list: %d dials, %+v", g.counted.dials.Load(), st)
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if g.counted.dials.Load() != 1 {
			t.Errorf("redialed on a timer before any list: %d dials", g.counted.dials.Load())
		}
		at := time.Now()
		since := at.Local().Format("15:04")
		for i, c := range []struct {
			seen provider.Seen
			why  string
		}{
			{provider.Seen{State: model.MachineAsleep, At: at, Reach: noDial}, "sb is asleep since " + since + ": attn host start sb wakes it"},
			{provider.Seen{State: model.MachineStopped, At: at, Reach: noDial}, "sb is stopped since " + since + ": attn host start sb starts it"},
			{provider.Seen{State: model.MachineStarting, At: at, Reach: noDial}, "sb is starting"},
			{provider.Seen{State: model.MachineMissing, At: at}, "fake lists no sb since " + since + ": attn host forget sb once it's gone"},
			{provider.Seen{State: model.MachineError, At: at, Why: "disk full"}, "fake says sb is in error: disk full"},
			{provider.Seen{State: model.MachineError, At: at}, "fake says sb is in error"},
			{provider.Seen{State: model.MachineUnknown, At: at, Why: "hibernating"}, "fake says sb is hibernating, which attn doesn't know; it isn't dialed"},
			{provider.Seen{State: model.MachineUnknown, At: at}, "fake doesn't say how sb is; it isn't dialed"},
			{provider.Seen{State: model.MachineUnknown, At: at, Unlisted: true},
				"fake lists no m1, sb's machine: check its name in config.yaml, or attn host remove sb --forget once it's gone"},
			{provider.Seen{State: model.MachineRunning, At: at}, "waiting for fake to say how attn reaches it"},
		} {
			g.machines.Put("sb", c.seen)
			synctest.Wait()
			if n, st := g.counted.dials.Load(), g.remote.Status(); n != int32(i+2) || st.State != model.HostOffline || st.Why != c.why {
				t.Errorf("%s: %d dials, %q; want %d, %q", c.seen.State, n, st.Why, i+2, c.why)
			}
			time.Sleep(10 * time.Minute)
			synctest.Wait()
			if n := g.counted.dials.Load(); n != int32(i+2) {
				t.Errorf("%s: redialed on a timer: %d dials", c.seen.State, n)
			}
		}
		g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: at, Reach: noDial})
		synctest.Wait()
		dials := g.counted.dials.Load()
		if st := g.remote.Status(); strings.Contains(st.Why, "isn't dialed") || !strings.Contains(st.Why, "attn-test-dial") || g.conn.kind() != model.HostKindExec {
			t.Errorf("running: %+v, kind %s", st, g.conn.kind())
		}
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if g.counted.dials.Load() <= dials {
			t.Error("a running machine whose dial fails isn't dialed again")
		}
	})
}

// needsLogin is a way in whose every dial needs all it can: a login that
// offers no key, and its host's key replaced.
type needsLogin struct{}

func (needsLogin) Dial(context.Context) (io.ReadWriteCloser, error) {
	return nil, fmt.Errorf("%w: %w: %w: %w", wire.ErrNeedsYou, wire.ErrLogin, wire.ErrTooManyKeys, wire.ErrKeyChanged)
}

// A machine that needed you for ssh as it was last dialed doesn't while it
// isn't running: nobody could log in to it, or fetch its key.
func TestAMachineNotRunningNeedsNoLogin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGated("", nil)
		g.counted.Connection = needsLogin{}
		host := &machineHost{Remote: g.remote, conn: g.conn, machines: g.machines}
		g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: time.Now(), Reach: noDial})
		g.run(t)
		if st := host.Status(); !st.NeedsLogin || !st.TooManyKeys || !st.KeyChanged {
			t.Errorf("running: %+v", st)
		}
		for _, state := range []model.MachineState{model.MachineAsleep, model.MachineStopped, model.MachineMissing} {
			g.machines.Put("sb", provider.Seen{State: state, At: time.Now()})
			synctest.Wait()
			if st := host.Status(); st.NeedsLogin || st.TooManyKeys || st.KeyChanged || st.MachineState != state {
				t.Errorf("%s: %+v", state, st)
			}
		}
	})
}

// While its provider fails, a host is held where a dial may wake its
// machine, or where its machine's last state wasn't running; else, its
// machine running and a dial waking nothing, it is dialed.
func TestFailingAndWakesOnDial(t *testing.T) {
	for _, c := range []struct {
		name  string
		holds bool
		state model.MachineState
		held  bool
	}{
		{"a dial may wake it", true, model.MachineRunning, true},
		{"it wasn't running", false, model.MachineAsleep, true},
		{"running, and a dial wakes nothing", false, model.MachineRunning, false},
	} {
		g := newGated("", nil)
		g.holds.Store(c.holds)
		g.machines.Put("sb", provider.Seen{State: c.state, At: time.Now(), Reach: noDial, Failing: "exe.dev unreachable"})
		_, err := g.conn.Dial(t.Context())
		held, isHeld := errors.AsType[*wire.HeldError](err)
		if isHeld != c.held || (c.held && held.Why != "fake isn't answering (exe.dev unreachable); attn doesn't dial sb until it does") {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// fakeSSH is an ssh that records each argv, one per line, answers -G
// with a control path in dir, and runs nothing.
func fakeSSH(t *testing.T, dir string) (path, argvs string) {
	t.Helper()
	bin := t.TempDir()
	path, argvs = filepath.Join(bin, "ssh"), filepath.Join(bin, "argvs")
	script := "#!/bin/sh\necho \"$*\" >> " + argvs + "\ncase \"$*\" in *-G*) echo \"controlpath " + dir + "/0123\";; esac\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, argvs
}

// sshDir is a control folder short enough for ssh's control sockets,
// which $TMPDIR on macOS is too long for.
func sshDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "attn-test-ssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// fakeSSHConns builds each connection over ssh, its failures shown as the
// gate shows them.
func fakeSSHConns(ssh, dir string) func(dest string, newKey bool) *sshconn.Conn {
	return func(dest string, newKey bool) *sshconn.Conn {
		return sshconn.New(sshconn.Options{Destination: dest, Shown: "fake's m1", AcceptNewKey: newKey, ControlDir: dir, SSH: ssh,
			Env: []string{"PATH=/usr/bin:/bin"}})
	}
}

// config.yaml's ssh: beside a provider wins over the provider's reach.
func TestTheOverrideWins(t *testing.T) {
	g := newGated("dev@box.example", nil)
	g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: time.Now(), Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: "vm+m1@vm.example"}}})
	_, reach, err := g.conn.reach()
	if err != nil || reach.SSH == nil || reach.SSH.Destination != "dev@box.example" {
		t.Fatalf("reach %+v, %v", reach, err)
	}
	dir := sshDir(t)
	ssh, _ := fakeSSH(t, dir)
	g.conn.ssh = fakeSSHConns(ssh, dir)
	conn, err := g.conn.current(t.Context())
	if c, ok := conn.(*sshconn.Conn); err != nil || !ok || c.Destination() != "dev@box.example" || g.conn.Destination() != "dev@box.example" ||
		g.conn.kind() != model.HostKindSSH {
		t.Errorf("dialed %v (%v), kind %s", conn, err, g.conn.kind())
	}
}

// A reach that changes gets a new connection, the old one's master
// closed; one that stays keeps its connection.
func TestAReachThatChanges(t *testing.T) {
	dir := sshDir(t)
	ssh, argvs := fakeSSH(t, dir)
	g := newGated("", fakeSSHConns(ssh, dir))
	put := func(dest string) {
		g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: time.Now(), Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: dest}}})
	}
	put("vm+m1@vm.example")
	first, err := g.conn.current(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	again, _ := g.conn.current(t.Context())
	if again != first {
		t.Error("the same reach got a new connection")
	}
	put("vm+m1@vm2.example")
	second, err := g.conn.current(t.Context())
	if err != nil || second == first || second.(*sshconn.Conn).Destination() != "vm+m1@vm2.example" {
		t.Errorf("a new reach: %v, %v", second, err)
	}
	ran, err := os.ReadFile(argvs)
	if err != nil || !strings.Contains(string(ran), "-O exit") || !strings.Contains(string(ran), "-- vm+m1@vm.example") {
		t.Errorf("the old master wasn't closed:\n%s", ran)
	}
}

// A machine attn made has ssh take its host key on first sight, reached as
// its provider says, which the log says once a connection, never naming
// the destination; one attn didn't make, or one reached through
// config.yaml's ssh:, has ssh refuse a key it doesn't know.
func TestAMachineAttnMadeTakesANewKey(t *testing.T) {
	dir := sshDir(t)
	ssh, _ := fakeSSH(t, dir)
	for _, c := range []struct {
		name, override string
		ours, takes    bool
	}{
		{"attn's", "", true, true},
		{"not attn's", "", false, false},
		{"attn's, through ssh:", "dev@box.example", true, false},
	} {
		g := newGated(c.override, fakeSSHConns(ssh, dir))
		var logs strings.Builder
		g.conn.log = slog.New(slog.NewTextHandler(&logs, nil))
		g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: time.Now(), Ours: c.ours,
			Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: "vm+m1@vm.example"}}})
		for range 2 {
			conn, err := g.conn.current(t.Context())
			dialed, ok := conn.(*sshconn.Conn)
			if err != nil || !ok {
				t.Fatalf("%s: %v, %v", c.name, conn, err)
			}
			if takes := slices.Contains(dialed.Argv(""), "StrictHostKeyChecking=accept-new"); takes != c.takes {
				t.Errorf("%s: a new key taken %t, want %t", c.name, takes, c.takes)
			}
		}
		want := 0
		if c.takes {
			want = 1
		}
		if said := strings.Count(logs.String(), "host key on first sight"); said != want || strings.Contains(logs.String(), "example") {
			t.Errorf("%s: logged %q", c.name, logs.String())
		}
	}
}

// A provider host reached by ssh is upgraded through the gate, as an ssh:
// host is, under its lock; while its machine isn't running, the upgrade's
// own calls are held, so an upgrade never wakes a machine, and a machine
// with nothing of attn's says the command that puts attn there, never its
// destination.
func TestAProviderSSHHostIsUpgraded(t *testing.T) {
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	g := newGate(provider.ForHosts(nil, config.Providers{}, nil, slog.New(slog.DiscardHandler)))
	g.watch(h, slog.New(slog.DiscardHandler))
	r := &remotes{opts: Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, attn: "c-0123456789ab", log: slog.New(slog.DiscardHandler)}
	host := config.Host{Name: "box", Provider: "exe", Machine: "box"}
	m := r.machine(g, host)
	if g.hosts["box"] != m || m.Remote.Status().Kind != model.HostKindNone {
		t.Fatalf("held %v", g.hosts)
	}
	var _ hostinstall.Conn = m.conn
	g.machines.Put("box", provider.Seen{State: model.MachineAsleep, At: time.Now(), Reach: &provider.Reach{SSH: &provider.SSHReach{Destination: "vm+box@vm.exe.xyz"}}})
	inst := &hostinstall.Host{Name: "box", Conn: m.conn, Builds: r.linuxBuilds(), Attn: r.attn}
	err := r.upgrade("box", inst)(t.Context(), func(string) {})
	if _, held := errors.AsType[*wire.HeldError](err); !held {
		t.Errorf("an upgrade while asleep: %v, want held", err)
	}
	if words := notOn(host); !errors.Is(words, wire.ErrNoAttn) || words.Error() != "attn isn't on box: attn host add box puts it there" {
		t.Errorf("a provider host's no-attn: %v", words)
	}
}

// GET /v1/hosts serves a provider host's machine as its provider last
// said, its kind the reach in use, but never its reach or its ssh:
// override; a token planted in either is in neither the answer nor the
// log. The gate answers a host's reach while its machine runs, and why
// not otherwise.
func TestHostsServeTheMachine(t *testing.T) {
	const planted = "0123456789abcdef0123456789abcdef01234567" // a credential, made up
	h := shortHome(t)
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	yaml := "hosts:\n  sb:\n    provider: fake\n    machine: m1\n    ssh: " + planted + "@box.example\n" +
		"  sb2:\n    provider: fake\n    machine: m2\n  sb3:\n    provider: fake\n    machine: m3\n  lab:\n    exec: [/usr/bin/false]\n" +
		"  ghost:\n    provider: nosuch\n    machine: g1\n"
	if err := os.WriteFile(h.Config(), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &providertest.Fake{
		About: provider.Info{Name: "fake", Facts: provider.Facts{WakesOnDial: true}},
		Machines: []provider.Machine{
			{ID: "m1", State: model.MachineAsleep, Location: "m1 (lon)", Kind: "standalone", Ours: true},
			{ID: "m2", State: model.MachineRunning, Location: "m2 (ams)", Kind: "dedicated"},
		},
		Reaches: map[string]provider.Reach{
			"m1": {SSH: &provider.SSHReach{Destination: "vm+" + planted + "@vm.example"}},
			"m2": {Exec: &provider.ExecReach{Dial: []string{"/nonexistent/attn-test-dial"}}},
		},
	}
	synctest.Test(t, func(t *testing.T) {
		logs := &lockedBuffer{}
		served, hosts, g, err := withProviders(t.Context(), newGatedNode(), Options{Home: h, Executable: model.Executable{Path: os.Args[0]}}, followed(nil),
			time.Now(), testLogger(t, logs), func(string) provider.Registry { return provider.Registry{"fake": fake} })
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ran := make(chan struct{}, 2)
		go func() { _ = served.Run(ctx); ran <- struct{}{} }()
		go func() { g.Run(ctx, func() {}); ran <- struct{}{} }()
		synctest.Wait()
		list := hosts.Hosts()
		byName := map[string]model.Host{}
		for _, x := range list {
			byName[x.Name] = x
		}
		sb, sb2 := byName["sb"], byName["sb2"]
		if sb.Kind != model.HostKindNone || sb.MachineState != model.MachineAsleep || sb.Location != "m1 (lon)" || sb.MachineKind != "standalone" || !sb.Ours ||
			sb.SSH != "" || !strings.HasPrefix(sb.Why, "sb is asleep since ") || sb.MachineSince.IsZero() {
			t.Errorf("sb %+v", sb)
		}
		if sb2.Kind != model.HostKindExec || sb2.MachineState != model.MachineRunning || sb2.Location != "m2 (ams)" || sb2.Ours {
			t.Errorf("sb2 %+v", sb2)
		}
		if sb3 := byName["sb3"]; sb3.MachineState != model.MachineUnknown || !sb3.MachineUnlisted || sb.MachineUnlisted || sb2.MachineUnlisted {
			t.Errorf("sb3, which no list names: %+v", sb3)
		}
		if lab := byName["lab"]; lab.Kind != model.HostKindExec || lab.Provider != "" || lab.MachineState != "" {
			t.Errorf("lab %+v", lab)
		}
		answer, err := json.Marshal(model.Hosts{Hosts: list})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(answer), planted) || strings.Contains(logs.String(), planted) || strings.Contains(string(answer), "box.example") {
			t.Errorf("a reach or override is served or logged:\n%s\n%s", answer, logs)
		}
		if reach, err := g.Reach("sb2"); err != nil || reach.Exec == nil {
			t.Errorf("sb2's reach: %+v, %v", reach, err)
		}
		for host, want := range map[string]string{"sb": "no-reach", "lab": "not-a-machine", "ghost": "no-reach", "nosuch": "no-host"} {
			_, err := g.Reach(host)
			noReach, isNoReach := errors.AsType[*api.NoReachError](err)
			got := map[bool]string{true: "no-reach"}[isNoReach]
			switch {
			case errors.Is(err, api.ErrNotAMachine):
				got = "not-a-machine"
			case errors.Is(err, api.ErrNoHost):
				got = "no-host"
			}
			if got != want || (host == "sb" && !strings.HasPrefix(noReach.Why, "sb is asleep")) {
				t.Errorf("%s's reach: %v, want %s", host, err, want)
			}
		}
		if err := g.Look("sb"); err != nil || g.Look("lab") == nil {
			t.Error("look answers for an ssh: host, or not for a provider host")
		}
		cancel()
		<-ran
		<-ran
	})
}

// pipeNode is a listener for a node served over in-memory pipes: each
// Dial is a stream to it, the last one kept so a test can drop it.
type pipeNode struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	last   net.Conn
}

func newPipeNode() *pipeNode {
	return &pipeNode{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (p *pipeNode) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipeNode) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (*pipeNode) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

func (p *pipeNode) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	client, server := net.Pipe()
	select {
	case p.conns <- server:
	case <-p.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p.mu.Lock()
	p.last = client
	p.mu.Unlock()
	return client, nil
}

// drop ends the last stream, as a machine pausing does.
func (p *pipeNode) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	_ = p.last.Close()
}

// throughTheGate dials node wherever the gate's conn would dial its
// machine, counting each dial that goes out; a held one doesn't.
type throughTheGate struct {
	conn  *machineConn
	node  *pipeNode
	dials atomic.Int32
}

func (g *throughTheGate) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	if _, _, err := g.conn.reach(); err != nil {
		return nil, err
	}
	g.dials.Add(1)
	return g.node.Dial(ctx)
}

// A host that left connected isn't dialed again until a list asked since
// says how its machine is: paused outside attn within a minute of an
// earlier drop, whose list it waits up to that minute for, it is never
// dialed, before that list or after it.
func TestADropWaitsForANewerList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		discard := slog.New(slog.DiscardHandler)
		fake := &providertest.Fake{About: provider.Info{Name: "fake"}, Machines: []provider.Machine{{ID: "m1", State: model.MachineRunning}},
			Reaches: map[string]provider.Reach{"m1": *noDial}}
		host := config.Host{Name: "sb", Provider: "fake", Machine: "m1"}
		g := newGate(provider.ForHosts([]config.Host{host}, config.Providers{HandsOff: true}, provider.Registry{"fake": fake}, discard))
		g.watcher = g.set.Watcher(provider.WatchOptions{Machines: g.machines, Connection: g.connection, Log: discard,
			Jitter: func(d time.Duration) time.Duration { return d }})
		conn := &machineConn{host: host, machines: g.machines, holds: func() bool { return g.watcher.Holds("sb") }, log: discard}
		served := newPipeNode()
		dialed := &throughTheGate{conn: conn, node: served}
		m := &machineHost{conn: conn, machines: g.machines, left: g.watcher.Left, changed: make(chan struct{}, 1),
			Remote: wire.NewRemote(wire.RemoteOptions{Name: "sb", Kind: model.HostKindNone, Conn: dialed, Provider: "fake", Machine: "m1",
				MachineState: model.MachineUnknown, Version: version.Version, Commit: version.Commit, Log: discard})}
		g.hosts["sb"] = m
		srv := wire.NewServer(newGatedNode(), wire.Self(node.Info{ID: "n-0123456789ab", Host: "sb-machine"}, "0123abcd"), discard)
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		running.Go(func() { _ = srv.Serve(ctx, served) })
		running.Go(func() { g.Run(ctx, func() {}) })
		running.Go(func() { _ = m.Run(ctx) })
		defer func() {
			cancel()
			running.Wait()
		}()
		connected := func(what string, dials int32) {
			t.Helper()
			synctest.Wait()
			if st := m.Status(); st.State != model.HostConnected || dialed.dials.Load() != dials {
				t.Fatalf("%s: %s (%s), %d dials; want connected, %d", what, st.State, st.Why, dialed.dials.Load(), dials)
			}
		}
		held := func(what, why string) {
			t.Helper()
			synctest.Wait()
			if st := m.Status(); st.State != model.HostOffline || st.Why != why || dialed.dials.Load() != 2 {
				t.Errorf("%s: %s (%s), %d dials; want offline (%s), never dialed again", what, st.State, st.Why, dialed.dials.Load(), why)
			}
		}
		connected("the first list", 1)

		// The first drop lists at once, which says it runs: dialed again.
		time.Sleep(10 * time.Second)
		served.drop()
		time.Sleep(time.Second)
		connected("after the first drop's list", 2)

		// Paused outside attn 30 s on: the drop waits for a list.
		time.Sleep(29 * time.Second)
		fake.Set([]provider.Machine{{ID: "m1", State: model.MachineAsleep}}, nil)
		served.drop()
		time.Sleep(5 * time.Second)
		held("before a list", "sb stopped answering: waiting for fake to say how its machine is")
		time.Sleep(24 * time.Second)
		held("a second before the minute", "sb stopped answering: waiting for fake to say how its machine is")
		time.Sleep(time.Second)
		held("the minute's list", "sb is asleep since "+time.Now().Local().Format(clock)+": attn host start sb wakes it")
		time.Sleep(10 * time.Minute)
		held("ten minutes on", "sb is asleep since "+time.Now().Add(-10*time.Minute).Local().Format(clock)+": attn host start sb wakes it")
	})
}

// When attn asks a provider again is said to the minute, never earlier than
// it does.
func TestBy(t *testing.T) {
	at := func(s int, ns int) time.Time { return time.Date(2026, 12, 12, 18, 3, s, ns, time.Local) }
	for _, c := range []struct {
		t    time.Time
		says string
	}{{at(0, 0), "18:03"}, {at(0, 1), "18:04"}, {at(59, 0), "18:04"}, {at(60, 0), "18:04"}} {
		if got := by(c.t); got != c.says {
			t.Errorf("by %s: %s, want %s", c.t.Format(time.RFC3339Nano), got, c.says)
		}
	}
}

// A host that left connected waits for a list asked since, not one
// asked before and answered after; while its provider fails, it is held
// where a dial may wake its machine, else dialed on its last running.
func TestADropAndTheListsAround(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGated("", nil)
		before := time.Now()
		time.Sleep(time.Second)
		g.conn.leave(time.Now())
		for _, c := range []struct {
			name  string
			seen  provider.Seen
			holds bool
			why   string
		}{
			{"a list asked before", provider.Seen{State: model.MachineRunning, At: before, Reach: noDial}, true,
				"sb stopped answering: waiting for fake to say how its machine is"},
			{"a list since that failed", provider.Seen{State: model.MachineRunning, At: before, Reach: noDial, ListFailed: "exe.dev unreachable",
				NextList: time.Now().Add(2 * time.Minute)}, true,
				"sb stopped answering: waiting for fake to say how its machine is; attn asks fake again by " +
					by(time.Now().Add(2*time.Minute)) + ", as the last list failed: exe.dev unreachable"},
			{"failing, a dial may wake it", provider.Seen{State: model.MachineRunning, At: before, Reach: noDial, Failing: "exe.dev unreachable"}, true,
				"fake isn't answering (exe.dev unreachable); attn doesn't dial sb until it does"},
			{"failing, a dial wakes nothing", provider.Seen{State: model.MachineRunning, At: before, Reach: noDial, Failing: "exe.dev unreachable"}, false, ""},
			{"a list asked as it left", provider.Seen{State: model.MachineRunning, At: time.Now(), Reach: noDial}, true, ""},
		} {
			g.holds.Store(c.holds)
			g.machines.Put("sb", c.seen)
			_, _, err := g.conn.reach()
			held, isHeld := errors.AsType[*wire.HeldError](err)
			switch {
			case c.why == "" && err != nil:
				t.Errorf("%s: %v, want dialed", c.name, err)
			case c.why != "" && (!isHeld || held.Why != c.why):
				t.Errorf("%s: %v, want held: %s", c.name, err, c.why)
			}
		}

		// A provider's long words, as ssh's with the network down, are cut
		// from what the host serves, never when attn asks again.
		next := time.Now().Add(4 * time.Minute)
		g.machines.Put("sb", provider.Seen{State: model.MachineRunning, At: before, Reach: noDial, NextList: next,
			ListFailed: "ssh: Could not resolve hostname exe.dev: nodename nor servname provided, or not known; " + strings.Repeat("and more words ", 6)})
		g.run(t)
		if why := g.remote.Status().Why; !strings.HasSuffix(why, "…") ||
			!strings.Contains(why, "; attn asks fake again by "+by(next)+", as the last list failed: ssh: Could not resolve") {
			t.Errorf("a long failure, served: %q", why)
		}
	})
}
