package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/sshconn"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/safefile"
	"github.com/samsar/attn/internal/version"
)

const vmHash = "6abdffedcd664c1b0123456789abcdef0123456789abcdef0123456789abcdef"

// fakeSide is the ssh host vm as a test sets it: what its probe finds,
// each step's answer, and every step taken.
type fakeSide struct {
	reached   []string
	steps     []string
	probe     hostinstall.Probe
	refusal   error
	pushErr   error
	made      bool
	installed hostinstall.Installed
	install   error
	hello     wire.Hello
	helloErr  error
	removed   hostinstall.Removed
	// took and lingered are what Install was asked, hooks each Hooks call as
	// attn node hooks takes it, which answers hooked, else as asked, with
	// OpenCode's part where openCode has it there, or hooksErr.
	took, lingered bool
	hooks          []string
	doctorWith     []string
	hooked         hostinstall.HookedAll
	openCode       bool
	hooksErr       error
	diagnosis      hostinstall.Diagnosis
	// onInstall, onRemove, onHello and onProbe, where set, are what happens as
	// Install, Remove, Hello and Probe are asked.
	onInstall, onRemove, onHello, onProbe func()
	removeErr                             error
	// probeErr, where set, is the probe's failure. key is vm's host key,
	// which ssh doesn't know while unknown is set, the probe failing so,
	// until TrustKey is given its fingerprint; later, where set, is the key
	// every fetch after the first finds.
	probeErr error
	key      sshconn.HostKey
	unknown  bool
	later    *sshconn.HostKey
	fetches  int
	// old, where any, are the keys you trust for vm that it no longer has,
	// the probe failing so until ReplaceKey is given key's fingerprint.
	old []sshconn.HostKey
	// trusted, where set, is the key of vm's you trust, key being another it
	// has too; and unpruned why old copies of your known hosts file are left.
	trusted  *sshconn.HostKey
	unpruned error
	// loggedIn is attn's master running before the command; loginErr, where
	// set, is how a login ends, and logins is each one asked for.
	loggedIn bool
	loginErr error
	logins   []login
}

// unknownKey is ssh's failure for vm's host key, which it doesn't know.
type unknownKey struct{}

func (unknownKey) Error() string {
	return "needs you: ssh doesn't know dev@vm.example's host key (Host key verification failed.): run ssh dev@vm.example once by hand to check and accept it"
}

func (unknownKey) Unwrap() []error { return []error{wire.ErrNeedsYou, sshconn.ErrUnknownKey} }

func (f *fakeSide) HostKey(context.Context) (sshconn.HostKey, error) {
	f.steps = append(f.steps, "fetch key")
	f.fetches++
	if f.later != nil && f.fetches > 1 {
		return *f.later, nil
	}
	return f.key, nil
}

func (f *fakeSide) TrustKey(ctx context.Context, fingerprint string) (sshconn.Trusted, error) {
	key, _ := f.HostKey(ctx)
	f.steps[len(f.steps)-1] = "trust key"
	if key.Fingerprint != fingerprint {
		return sshconn.Trusted{Key: key}, &sshconn.OtherKeyError{Key: key, Want: fingerprint}
	}
	f.unknown = false
	return sshconn.Trusted{Key: key, File: "/Users/dev/.ssh/known_hosts", Shown: "~/.ssh/known_hosts"}, nil
}

// changedKey is ssh's failure for vm's host key, another than the one you
// trust.
type changedKey struct{}

func (changedKey) Error() string {
	return "needs you: dev@vm.example's host key has changed since ssh last saw it: find out why, then run ssh dev@vm.example once by hand"
}

func (changedKey) Unwrap() []error { return []error{wire.ErrNeedsYou, wire.ErrKeyChanged} }

func (f *fakeSide) ChangedKey(ctx context.Context) (sshconn.KeyChange, error) {
	if f.unknown {
		return sshconn.KeyChange{}, fmt.Errorf("%w: ssh knows no key for dev@vm.example yet%w", wire.ErrNeedsYou, silent{sshconn.ErrUnknownKey})
	}
	key, err := f.HostKey(ctx)
	change := sshconn.KeyChange{Now: key, Old: f.old}
	switch {
	case f.trusted != nil:
		change.Trusted = *f.trusted
	case len(f.old) == 0:
		change.Trusted = key
	}
	return change, err
}

// silent is an error that says nothing.
type silent struct{ error }

func (silent) Error() string   { return "" }
func (s silent) Unwrap() error { return s.error }

func (f *fakeSide) ReplaceKey(ctx context.Context, shown sshconn.KeyChange) (sshconn.Replaced, error) {
	change, err := f.ChangedKey(ctx)
	f.steps[len(f.steps)-1] = "replace key"
	switch {
	case err != nil || len(f.old) == 0:
		return sshconn.Replaced{KeyChange: change}, err
	case change.Now.Fingerprint != shown.Now.Fingerprint:
		return sshconn.Replaced{KeyChange: change}, &sshconn.OtherKeyError{Key: change.Now, Want: shown.Now.Fingerprint}
	}
	f.old = nil
	return sshconn.Replaced{KeyChange: change, Unpruned: f.unpruned, Shown: "~/.ssh/known_hosts", Kept: "~/.ssh/known_hosts.attn-20261222-120000.000"}, nil
}

// newFakeSide is vm: Ubuntu on x86_64 with nothing of attn's, systemd
// lingering; its install keeps the node by systemd, and its node answers
// of this build.
func newFakeSide() *fakeSide {
	return &fakeSide{
		probe: hostinstall.Probe{OS: "Linux", Arch: "x86_64", GOArch: "amd64", User: "dev", Home: "/home/dev", Shell: "/bin/bash",
			Attn: hostinstall.HomeAbsent, Sum: "sha256sum", Gzip: true, Linger: true, Manager: true, SystemdRun: true, FreeKiB: 1 << 22},
		made:      true,
		installed: hostinstall.Installed{Kept: model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"}, Linger: hostinstall.LingerTheirs},
		hello:     wire.Hello{Version: version.Version, Commit: version.Commit, Hash: vmHash},
		diagnosis: hostinstall.Diagnosis{Findings: []hostinstall.Finding{
			{Verdict: hostinstall.VerdictPass, Topic: "tmux", Text: "/usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included"},
			{Verdict: hostinstall.VerdictFail, Topic: "claude", Text: "claude 2.1.322 at /home/dev/.local/bin/claude, not signed in: attn host signin vm signs it in"},
		}},
	}
}

func (f *fakeSide) Hooks(_ context.Context, do hostinstall.HooksDo, harnesses []string) (hostinstall.HookedAll, error) {
	f.steps = append(f.steps, "hooks")
	asked, claude := []string{string(do)}, !slices.Contains(harnesses, "opencode")
	if claude {
		asked = append(asked, "--claude")
	}
	for _, id := range harnesses {
		if !slices.Contains(hostinstall.OwnFields, id) {
			asked = append(asked, "--with", id)
		}
	}
	f.hooks = append(f.hooks, strings.Join(asked, " "))
	if f.hooked.Hooks != "" {
		return f.hooked, f.hooksErr
	}
	stand := hostinstall.Hooked{Path: "/home/dev/.claude/settings.json", Hooks: hostinstall.HooksOff}
	if do == hostinstall.HooksInstall {
		stand.Changed, stand.Hooks = true, hostinstall.HooksAttn
	}
	hooked := hostinstall.HookedAll{Hooked: stand}
	if f.openCode && !claude {
		stand.Path = "/home/dev/.config/opencode/plugins/attn"
		hooked.OpenCode = &stand
	}
	return hooked, f.hooksErr
}

// Terminal is a terminal's ssh to vm running attn with args there.
func (*fakeSide) Terminal(args ...string) ([]string, error) {
	return append([]string{"/usr/bin/ssh", "-t", "--", "dev@vm.example", "attn"}, args...), nil
}

func (f *fakeSide) Doctor(_ context.Context, with []string) (hostinstall.Diagnosis, error) {
	f.doctorWith = with
	f.steps = append(f.steps, "doctor")
	return f.diagnosis, nil
}

func (f *fakeSide) Probe(context.Context) (hostinstall.Probe, error) {
	f.steps = append(f.steps, "probe")
	if f.onProbe != nil {
		f.onProbe()
	}
	switch {
	case f.probeErr != nil:
		return hostinstall.Probe{}, f.probeErr
	case f.unknown:
		return hostinstall.Probe{}, unknownKey{}
	case len(f.old) > 0:
		return hostinstall.Probe{}, changedKey{}
	}
	return f.probe, nil
}

func (f *fakeSide) Refusal(hostinstall.Probe, bool) error { return f.refusal }

func (*fakeSide) Build(arch string) (hostinstall.Build, error) {
	return hostinstall.Build{Arch: arch, Path: "/Users/test/bin/attn-linux-" + arch, Hash: vmHash, Size: 25_800_000}, nil
}

func (f *fakeSide) Push(context.Context, hostinstall.Probe, hostinstall.Build, func(int64)) (hostinstall.Pushed, error) {
	f.steps = append(f.steps, "push")
	return hostinstall.Pushed{Made: f.made, Sent: 9_800_000, Took: 3100 * time.Millisecond}, f.pushErr
}

func (f *fakeSide) Install(ctx context.Context, _ hostinstall.Build, take, linger bool) (hostinstall.Installed, error) {
	f.steps = append(f.steps, "install")
	f.took, f.lingered = take, linger
	if f.onInstall != nil {
		f.onInstall()
	}
	return f.installed, cmp.Or(f.install, ctx.Err())
}

func (f *fakeSide) Remove(context.Context) (hostinstall.Removed, error) {
	f.steps = append(f.steps, "remove")
	if f.onRemove != nil {
		f.onRemove()
	}
	return f.removed, f.removeErr
}

func (f *fakeSide) Hello(context.Context) (wire.Hello, error) {
	f.steps = append(f.steps, "hello")
	if f.onHello != nil {
		f.onHello()
	}
	return f.hello, f.helloErr
}

func (f *fakeSide) LogIn(_ context.Context, board, noKeys bool) error {
	f.logins = append(f.logins, login{board: board, noKeys: noKeys})
	return f.loginErr
}

func (f *fakeSide) LoggedIn(context.Context) bool { return f.loggedIn }

func (f *fakeSide) Close(context.Context) error {
	f.steps = append(f.steps, "close")
	return nil
}

// vmFleet is the daemon's hosts once vm is held: this Mac, vm (connected
// until a test sets it otherwise), and box, whose node is n-0123456789ab.
// dials counts those of vm asked for, each a failure of the daemon's while
// undialable is set.
type vmFleet struct {
	mu         sync.Mutex
	vm         model.HostState
	dials      atomic.Int32
	undialable atomic.Bool
}

func (f *vmFleet) For(host string) (node.Node, bool) {
	if host != "vm" {
		return nil, false
	}
	return dialedNode{fleet: f}, true
}

// dialedNode is a host's node a daemon can be asked to dial.
type dialedNode struct {
	node.Node
	fleet *vmFleet
}

func (n dialedNode) Redial() {
	if n.fleet.undialable.Load() {
		panic("vm can't be dialed")
	}
	n.fleet.dials.Add(1)
}

func (f *vmFleet) Hosts() []model.Host {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected},
		{Name: "vm", Kind: model.HostKindSSH, State: f.vm, SSH: "dev@vm.example"},
		{Name: "box", Kind: model.HostKindExec, State: model.HostConnected, Node: &model.HostNode{ID: "n-0123456789ab"}},
	}
}

func (f *vmFleet) set(state model.HostState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vm = state
}

// hostsCLI is a CLI whose daemon holds a vmFleet, its config.yaml cfg,
// reaching side as vm.
func hostsCLI(t *testing.T, cfg string, side *fakeSide) (*testCLI, string) {
	t.Helper()
	fleet := &vmFleet{vm: model.HostConnected}
	n := apitest.NewNode(node.Snapshot{Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	path := s.Home + "/config.yaml"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return &testCLI{t: t, side: side, fleet: fleet}, path
}

func readConfigFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// With a daemon predating live updates, host add saves the host to
// config.yaml, closes its master and restarts the daemon, and waits for
// it connected. Run again it repairs, writing nothing, and restarts the
// daemon only where it doesn't hold the host connected; another
// destination for the name, an exec host of the name, or a node another
// host reaches is refused.
func TestHostAdd(t *testing.T) {
	side := newFakeSide()
	c, cfg := hostsCLI(t, "theme: dark\n", side)
	want := "vm: Linux x86_64 (bash); nothing of attn's there yet\n" +
		"vm: pushing attn dev (none) for linux/amd64\n" +
		"vm: pushing attn dev (none) for linux/amd64: 9.8 MB … 3.1 s\n" +
		"vm: checked (sha256 6abdffedcd664c1b…), in place at ~/.attn/builds/6abdffedcd664c1b\n" +
		"vm: kept by systemd (attn-node.service); lingering is on\n" +
		"vm: holding it: connecting the host\n" +
		"vm: added to config.yaml; restarted the daemon; vm connected\n" +
		"on vm:\n" +
		"✓ tmux    /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included\n" +
		"✗ claude  claude 2.1.322 at /home/dev/.local/bin/claude, not signed in: attn host signin vm signs it in\n"
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code != 0 || c.stdout.String() != want {
		t.Errorf("attn host add: exit %d\n%s\nwant\n%s\nstderr %s", code, c.stdout.String(), want, c.stderr.String())
	}
	if got := readConfigFile(t, cfg); got != "theme: dark\nhosts:\n  vm:\n    ssh: dev@vm.example\n" {
		t.Errorf("config.yaml:\n%s", got)
	}
	if !slices.Equal(side.steps, []string{"probe", "push", "install", "hooks", "hello", "close", "restart", "doctor"}) || side.took || side.lingered ||
		!slices.Equal(side.hooks, []string{"uninstall --claude"}) {
		t.Errorf("steps %q, take %v, linger %v, hooks %v", side.steps, side.took, side.lingered, side.hooks)
	}

	side.steps, side.probe.Attn, side.probe.Has = nil, hostinstall.HomeAttn, []string{"6abdffedcd664c1b"}
	c.run("host", "add", "vm", "ssh", "dev@vm.example")
	if !strings.Contains(c.stdout.String(), "vm: in config.yaml already; vm connected\non vm:\n") ||
		!slices.Equal(side.steps, []string{"probe", "install", "hooks", "hello", "close", "doctor"}) {
		t.Errorf("a repair: %s; steps %q", c.stdout.String(), side.steps)
	}
	side.steps = nil
	c.run("host", "add", "vm", "--hooks")
	if !strings.Contains(c.stdout.String(), "vm: in config.yaml already; vm connected\non vm:\n") ||
		!slices.Equal(side.steps, []string{"probe", "install", "hooks", "hello", "close", "doctor"}) || !slices.Equal(side.hooks, []string{"uninstall --claude", "uninstall --claude", "install --claude"}) {
		t.Errorf("a repair by the name alone: %s%s; steps %q, hooks %v", c.stdout.String(), c.stderr.String(), side.steps, side.hooks)
	}
	side.steps = nil
	c.fleet.set(model.HostOffline)
	c.run("host", "add", "vm", "ssh", "dev@vm.example")
	if !strings.Contains(c.stdout.String(), "vm: in config.yaml already; restarted the daemon; vm connected\non vm:\n") ||
		!slices.Equal(side.steps, []string{"probe", "install", "hooks", "hello", "close", "restart", "doctor"}) {
		t.Errorf("a repair of a host the daemon holds offline: %s; steps %q", c.stdout.String(), side.steps)
	}

	for _, r := range []struct {
		name, config string
		args         []string
		says         string
	}{
		{"another destination", "hosts:\n  vm: {ssh: dev@other}\n", []string{"vm", "ssh", "dev@vm.example"}, "vm is ssh dev@other in config.yaml: attn host remove vm first"},
		{"an exec host's name", "hosts:\n  vm: {exec: [ssh, vm]}\n", []string{"vm", "ssh", "dev@vm.example"}, "vm is an exec host in config.yaml"},
		{"an exec host", "", []string{"vm", "exec", "ssh"}, "attn host add takes ssh hosts"},
		{"a name config.yaml doesn't name", "", []string{"vm"}, "config.yaml names no vm: attn host add vm ssh <destination>"},
		{"two words", "", []string{"vm", "ssh"}, "attn host add takes ssh hosts"},
		{"a destination that is an option", "", []string{"vm", "ssh", "--", "-oProxyCommand=x"}, "isn't a destination attn passes to ssh"},
		{"local", "", []string{"local", "ssh", "dev@vm"}, "isn't a host's name"},
	} {
		c, cfg := hostsCLI(t, r.config, newFakeSide())
		if code := c.run(append([]string{"host", "add"}, r.args...)...); code == 0 || !strings.Contains(c.stderr.String(), r.says) || len(c.side.steps) != 0 {
			t.Errorf("%s: exit %d, %s; steps %q", r.name, code, c.stderr.String(), c.side.steps)
		}
		if got := readConfigFile(t, cfg); got != r.config {
			t.Errorf("%s: config.yaml changed:\n%s", r.name, got)
		}
	}

	second := newFakeSide()
	second.probe.Node = "n-0123456789ab"
	c, _ = hostsCLI(t, "", second)
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 || !strings.Contains(c.stderr.String(), "is the one box reaches already") ||
		!slices.Equal(second.steps, []string{"probe", "close"}) {
		t.Errorf("a second name: exit %d, %s; steps %q", code, c.stderr.String(), second.steps)
	}
}

// attn host add as the first command on a new home makes the home before
// it writes anything into it, so every command after it works there, and
// so does attn host remove.
func TestHostAddOnANewHome(t *testing.T) {
	side := newFakeSide()
	c, _ := hostsCLI(t, "", side)
	served := home.Home{Path: os.Getenv("ATTN_HOME")}
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	fresh := home.Home{Path: filepath.Join(dir, "h")}
	t.Setenv("ATTN_HOME", fresh.Path)
	// The daemon's start makes the home, as daemon.Ensure does; the test's
	// daemon answers on its socket.
	c.ensureHome = func(h home.Home) error {
		if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
			return err
		}
		if _, err := os.Lstat(h.Socket()); err == nil {
			return nil
		}
		return os.Symlink(served.Socket(), h.Socket())
	}
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code != 0 {
		t.Fatalf("attn host add: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	for _, args := range [][]string{{"host", "list"}, {"host", "remove", "vm", "--yes"}, {"host", "list"}} {
		if code := c.run(args...); code != 0 {
			t.Errorf("attn %s after it: exit %d\n%s", strings.Join(args, " "), code, c.stderr.String())
		}
	}
	if err := fresh.Check(); err != nil {
		t.Errorf("the home after it: %v", err)
	}
}

// While attn changes the host already (the daemon's upgrade, another
// command), attn host add says it waits, and waits until it is stopped,
// as ctrl+c stops it, which it says in a terminal alone.
func TestHostAddWaitsForTheLock(t *testing.T) {
	const waits = "vm: waiting while attn changes it already (an upgrade by the daemon, or another attn host command)"
	for term, want := range map[bool]string{true: waits + "; ctrl+c stops\n", false: waits + "\n"} {
		side := newFakeSide()
		c, _ := hostsCLI(t, "", side)
		c.term = term
		h := home.Home{Path: os.Getenv("ATTN_HOME")}
		lock, err := hostinstall.Lock(t.Context(), h.SSHDir(), "vm")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), lockQuiet+500*time.Millisecond)
		if code := c.runIn(ctx, "host", "add", "vm", "ssh", "dev@vm.example"); code != exitInterrupted || c.stdout.String() != want || len(side.steps) != 0 {
			t.Errorf("a terminal %v: exit %d\n%s%s; steps %q", term, code, c.stdout.String(), c.stderr.String(), side.steps)
		}
		cancel()
		lock.Release()
	}
}

// What a failed add made is removed within a minute, and within 4 s of the
// add being cut off, whenever that is.
func TestCleanupContext(t *testing.T) {
	const never = time.Hour
	for _, c := range []struct {
		name      string
		cut, ends time.Duration
	}{
		{"never cut off", never, time.Minute},
		{"cut off already", 0, 4 * time.Second},
		{"cut off during it", 10 * time.Second, 14 * time.Second},
		{"cut off at its end", 58 * time.Second, time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cut := context.WithCancel(t.Context())
				defer cut()
				if c.cut == 0 {
					cut()
				}
				timer := time.AfterFunc(c.cut, cut)
				defer timer.Stop()
				start := time.Now()
				cleanup, cancel := cleanupContext(ctx)
				defer cancel()
				<-cleanup.Done()
				if took := time.Since(start); took != c.ends {
					t.Errorf("it had %s, want %s", took, c.ends)
				}
			})
		})
	}
}

// Lingering off where systemd is, --linger turns it on; a terminal asks,
// and with no terminal the answer is no, the line naming sudo loginctl.
func TestHostAddLingering(t *testing.T) {
	for _, c := range []struct {
		name  string
		flag  bool
		term  bool
		stdin string
		want  bool
	}{
		{"--linger", true, false, "", true},
		{"asked, yes", false, true, "y\n", true},
		{"asked, no", false, true, "\n", false},
		{"no terminal", false, false, "", false},
	} {
		side := newFakeSide()
		side.probe.Linger = false
		side.installed = hostinstall.Installed{Kept: model.HostKept{By: model.KeptDetached}, Linger: hostinstall.LingerOff}
		cli, _ := hostsCLI(t, "", side)
		cli.term, cli.stdin = c.term, c.stdin
		args := []string{"host", "add", "vm", "ssh", "dev@vm.example"}
		if c.flag {
			args = append(args, "--linger")
		}
		if code := cli.run(args...); code != 0 || side.lingered != c.want {
			t.Errorf("%s: exit %d, linger %v\n%s%s", c.name, code, side.lingered, cli.stdout.String(), cli.stderr.String())
		}
		if !c.want && !strings.Contains(cli.stdout.String(), "vm: kept detached; lingering is off, so systemd can't keep it: sudo loginctl enable-linger dev there turns it on\n") {
			t.Errorf("%s:\n%s", c.name, cli.stdout.String())
		}
	}
}

// vmPrint is the fingerprint of vm's host key, and vmKey the key as a fetch
// finds it.
const vmPrint = "SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s"

var vmKey = sshconn.HostKey{Lines: []string{"vm.example ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOFw"}, Type: "ED25519",
	Fingerprint: vmPrint}

// A host key ssh doesn't know is fetched and shown: in a terminal attn
// asks whether to trust it, --host-key trusts that key alone, and with
// neither it needs you, naming the key and the flag; --yes trusts none.
// Trusted, its line is added and the add goes on; a key other than the one
// shown, at the fetch or as it is trusted, is refused, nothing written.
func TestHostAddTrustsANewHostKey(t *testing.T) {
	const (
		newKey  = "vm: dev@vm.example's host key is new to ssh: ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s\n"
		asks    = "vm: trust it and go on, as ssh's own yes would? [y/N] "
		trusted = "vm: dev@vm.example's ED25519 key trusted: its line added to ~/.ssh/known_hosts\n"
		other   = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		refused = "attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s; " +
			"if it is the host's, --host-key " + vmPrint + " trusts it\n"
	)
	otherKey := sshconn.HostKey{Lines: []string{"vm.example ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBad"}, Type: "ED25519", Fingerprint: other}
	trusts := []string{"probe", "fetch key", "trust key", "probe", "push"}
	for _, c := range []struct {
		name   string
		args   []string
		term   bool
		answer string
		later  *sshconn.HostKey
		steps  []string
		said   string // the start of what it says on stdout
		err    string // on stderr, "" for an add that goes on
	}{
		{"asked, yes", nil, true, "y\n", nil, trusts, newKey + asks + trusted + "vm: Linux x86_64", ""},
		{"asked, no", nil, true, "\n", nil, []string{"probe", "fetch key"}, newKey + asks, "attn: nothing changed\n"},
		{"no terminal", nil, false, "", nil, []string{"probe", "fetch key"}, "", refused},
		{"--host-key", []string{"--host-key", vmKey.Fingerprint}, false, "", nil, trusts, trusted + "vm: Linux x86_64", ""},
		{"--host-key, in a terminal", []string{"--host-key", vmKey.Fingerprint}, true, "", nil, trusts, trusted + "vm: Linux x86_64", ""},
		{"--host-key of another key", []string{"--host-key", other}, false, "", nil, []string{"probe", "fetch key"}, "",
			"attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s, not " + other +
				", which you said to trust; if it is the host's, --host-key " + vmPrint + " trusts it\n"},
		{"another key as it is trusted", nil, true, "y\n", &otherKey, []string{"probe", "fetch key", "trust key"}, newKey + asks,
			"attn: vm: needs you: dev@vm.example's host key is new to ssh: ED25519 " + other + ", not SHA256:uNiVztksCsDhcc0u9e8BujQXVUpKZIDTMczCvj3tD2s" +
				", which you said to trust; if it is the host's, --host-key " + other + " trusts it\n"},
		{"one you trust for another host", nil, false, "", nil, []string{"probe", "fetch key"}, "",
			strings.Replace(refused, "; if", ", the key you trust for old.example; if", 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			side.key, side.unknown, side.later = vmKey, true, c.later
			if strings.Contains(c.err, "old.example") {
				side.key.Also = sshconn.Elsewhere{Names: []string{"old.example"}}
			}
			cli, config := hostsCLI(t, "", side)
			cli.term, cli.stdin = c.term, c.answer
			code := cli.run(append([]string{"host", "add", "vm", "ssh", "dev@vm.example"}, c.args...)...)
			if (code == 0) != (c.err == "") || cli.stderr.String() != c.err || !strings.HasPrefix(cli.stdout.String(), c.said) ||
				!slices.Equal(side.steps[:min(len(side.steps), len(c.steps))], c.steps) || side.unknown != (c.err != "") {
				t.Errorf("exit %d, steps %q\n%s%s", code, side.steps, cli.stdout.String(), cli.stderr.String())
			}
			if c.err != "" && (readConfigFile(t, config) != "" || !slices.Equal(side.steps, append(c.steps, "close"))) {
				t.Errorf("refused: config.yaml %q, steps %q", readConfigFile(t, config), side.steps)
			}
		})
	}

	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"take --yes", []string{"host", "take", "vm", "ssh", "dev@vm.example", "--yes"}, refused},
		{"a fingerprint that isn't one", []string{"host", "add", "vm", "ssh", "dev@vm.example", "--host-key", "uNiVztks"},
			`attn: --host-key takes a key's fingerprint as ssh-keygen -l prints it, SHA256: and 43 characters, not "uNiVztks"` + "\n"},
		{"a provider's machine", []string{"host", "add", "vm", "exe", "vm-3fa9c2", "--host-key", vmKey.Fingerprint},
			"attn: --host-key trusts the key of a host you reach by ssh: attn host add vm ssh <destination> --host-key " + vmKey.Fingerprint + "\n"},
	} {
		side := newFakeSide()
		side.key, side.unknown = vmKey, true
		cli, _ := hostsCLI(t, "", side)
		if code := cli.run(c.args...); code == 0 || cli.stderr.String() != c.says || slices.Contains(side.steps, "trust key") || side.took {
			t.Errorf("%s: exit %d, steps %q\n%s%s", c.name, code, side.steps, cli.stdout.String(), cli.stderr.String())
		}
	}
	side := newFakeSide()
	side.key, side.unknown = vmKey, true
	side.probe.Attn, side.probe.Follows, side.probe.Has = hostinstall.HomeAttn, "c-ba9876543210", []string{"6abdffedcd664c1b"}
	cli, _ := hostsCLI(t, "", side)
	if code := cli.run("host", "take", "vm", "ssh", "dev@vm.example", "--yes", "--host-key", vmKey.Fingerprint); code != 0 || !side.took ||
		!slices.Equal(side.steps[:4], []string{"probe", "fetch key", "trust key", "probe"}) {
		t.Errorf("take --yes --host-key: exit %d, steps %q\n%s%s", code, side.steps, cli.stdout.String(), cli.stderr.String())
	}
}

// A failed add takes away the ~/.attn it made there, writes nothing on this
// Mac, and closes the ssh master it began, which the next would take for a
// login of yours; one you logged in for first stays, for the next to ride.
func TestHostAddFailing(t *testing.T) {
	for _, before := range []bool{false, true} {
		side := newFakeSide()
		side.install, side.loggedIn = errors.New("exit status 1: attn node install refused"), before
		c, cfg := hostsCLI(t, "", side)
		if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 ||
			!strings.Contains(c.stderr.String(), "vm: installing it there: exit status 1: attn node install refused; it took away the ~/.attn it made there") {
			t.Errorf("logged in before %v: exit %d: %s", before, code, c.stderr.String())
		}
		steps := []string{"probe", "push", "install", "remove"}
		if !before {
			steps = append(steps, "close")
		}
		if !slices.Equal(side.steps, steps) || readConfigFile(t, cfg) != "" {
			t.Errorf("logged in before %v: steps %q, want %q; config.yaml %q", before, side.steps, steps, readConfigFile(t, cfg))
		}
	}
}

// Once the host is held, its master is the daemon's: an add that fails then
// leaves it.
func TestHostAddFailingOnceHeld(t *testing.T) {
	side := newFakeSide()
	c, _ := hostsCLI(t, "", side)
	c.onRestart = func() { c.fleet.set(model.HostOffline) }
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 || strings.Count(strings.Join(side.steps, " "), "close") != 1 {
		t.Errorf("exit %d, steps %q", code, side.steps)
	}
}

// Cut off while it installs, attn host add takes away the ~/.attn it made
// and says nothing; where it can't, it says what is left, as its error
// isn't printed then.
func TestHostAddCutOff(t *testing.T) {
	const left = "vm: cut off; the ~/.attn it made there is left: the same attn host add again goes on with it\n"
	for _, c := range []struct {
		name   string
		remove error
		left   bool
	}{
		{"taken away", nil, false},
		{"not taken away", context.DeadlineExceeded, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			cli, cfg := hostsCLI(t, "", side)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			side.onInstall, side.removeErr = cancel, c.remove
			code := cli.runIn(ctx, "host", "add", "vm", "ssh", "dev@vm.example")
			if said := cli.stdout.String(); code != exitInterrupted || strings.HasSuffix(said, left) != c.left || cli.stderr.String() != "" ||
				!slices.Contains(side.steps, "remove") || readConfigFile(t, cfg) != "" {
				t.Errorf("exit %d\n%s\nstderr %q; steps %q", code, said, cli.stderr.String(), side.steps)
			}
		})
	}
}

// attn host remove asks first, or takes --yes, and refuses with neither;
// it takes attn off the host, the host out of config.yaml, closes the
// master and restarts the daemon. --forget leaves the host alone; an exec
// host only leaves config.yaml; attn's tmux holding a session refuses it.
func TestHostRemove(t *testing.T) {
	const both = "hosts:\n  vm:\n    ssh: dev@vm.example\n  lab: {exec: [ssh, lab]}\n"
	side := newFakeSide()
	side.probe.Attn, side.probe.SizeKiB = hostinstall.HomeAttn, 25_000
	side.removed = hostinstall.Removed{Gone: true, Stopped: true}
	c, cfg := hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm", "--yes", "--ssh=dev@elsewhere"); code == 0 || !strings.Contains(c.stderr.String(), "destination changed") || readConfigFile(t, cfg) != both || slices.Contains(side.steps, "remove") {
		t.Fatal("removed a different host")
	}
	if code := c.run("host", "remove", "vm"); code == 0 || !strings.Contains(c.stderr.String(), "attn host remove asks first: run it in a terminal, or pass --yes") ||
		readConfigFile(t, cfg) != both || slices.Contains(side.steps, "remove") {
		t.Errorf("no terminal: exit %d, %s, steps %q", code, c.stderr.String(), side.steps)
	}
	c.term, c.stdin = true, "\n"
	if code := c.run("host", "remove", "vm"); code == 0 || !strings.Contains(c.stdout.String(), "takes off vm: its node; ~/.attn (25.6 MB: the builds, the node's log). Claude's and OpenCode's files there stay") ||
		readConfigFile(t, cfg) != both {
		t.Errorf("declined: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	c.term = false
	if code := c.run("host", "remove", "vm", "--yes"); code != 0 ||
		c.stdout.String() != "vm: out of config.yaml; restarted the daemon; stopped its node; nothing of attn's left there\n" ||
		readConfigFile(t, cfg) != "hosts:\n  lab: {exec: [ssh, lab]}\n" || !slices.Equal(side.steps[len(side.steps)-4:], []string{"probe", "remove", "restart", "close"}) {
		t.Errorf("--yes: exit %d\n%s%s; steps %q", code, c.stdout.String(), c.stderr.String(), side.steps)
	}
	lock := filepath.Join(os.Getenv("ATTN_HOME"), "ssh", "vm.lock")
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vm's lock after the remove: %v", err)
	}
	if code := c.run("host", "remove", "lab", "--yes"); code != 0 || c.stdout.String() != "lab: out of config.yaml; restarted the daemon\n" ||
		readConfigFile(t, cfg) != "" {
		t.Errorf("an exec host: exit %d\n%s%s\n%s", code, c.stdout.String(), c.stderr.String(), readConfigFile(t, cfg))
	}

	side = newFakeSide()
	c, cfg = hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm", "--forget", "--yes"); code != 0 || !strings.Contains(c.stdout.String(), "anything of attn's there stays (~/.attn, its node)") ||
		!slices.Equal(side.steps, []string{"restart", "close"}) || readConfigFile(t, cfg) != "hosts:\n  lab: {exec: [ssh, lab]}\n" {
		t.Errorf("--forget: exit %d\n%s%s; steps %q", code, c.stdout.String(), c.stderr.String(), side.steps)
	}

	for n, says := range map[int]string{1: "attn's tmux on vm holds 1 session:", 2: "attn's tmux on vm holds 2 sessions:"} {
		side = newFakeSide()
		side.probe.Sessions = n
		c, cfg = hostsCLI(t, both, side)
		if code := c.run("host", "remove", "vm", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), says) || readConfigFile(t, cfg) != both {
			t.Errorf("sessions there: exit %d, %s", code, c.stderr.String())
		}
	}
	side = newFakeSide()
	side.probe.Unlisted = true
	c, cfg = hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), "attn's tmux on vm runs, but the tmux there won't list its sessions") ||
		readConfigFile(t, cfg) != both || slices.Contains(side.steps, "remove") {
		t.Errorf("a server that won't list its sessions: exit %d, %s; steps %q", code, c.stderr.String(), side.steps)
	}
}

// attn host take asks first, then installs taking the node, and waits for
// the daemon to follow it.
func TestHostTake(t *testing.T) {
	side := newFakeSide()
	side.probe.Attn, side.probe.Follows, side.probe.Has = hostinstall.HomeAttn, "c-ba9876543210", []string{"6abdffedcd664c1b"}
	c, _ := hostsCLI(t, "hosts:\n  vm: {ssh: dev@vm.example}\n", side)
	if code := c.run("host", "take", "vm"); code == 0 || !strings.Contains(c.stderr.String(), "attn host take asks first") || slices.Contains(side.steps, "install") {
		t.Errorf("no terminal: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "take", "vm", "--yes"); code != 0 || !side.took || !strings.Contains(c.stdout.String(), "vm: in config.yaml already; vm connected\non vm:\n") {
		t.Errorf("--yes: exit %d, take %v\n%s%s", code, side.took, c.stdout.String(), c.stderr.String())
	}
}

// attn host add asks before putting attn's hooks in Claude's settings
// there, and its plugin in OpenCode where that is there and on here: on a
// terminal, one yes puts both in, as --hooks does; with no terminal, or no,
// they stay out, recorded off. Hooks of attn's there already, as the record
// says, are put right without asking, each alone. A failure leaves the add
// done, saying how to try again.
func TestHostAddAsksAboutHooks(t *testing.T) {
	const (
		put      = "vm: attn's hooks put in /home/dev/.claude/settings.json, which attn backed up first\n"
		plugin   = "vm: attn's plugin put in OpenCode, at /home/dev/.config/opencode/plugins/attn\n"
		openCode = "harnesses:\n  opencode:\n    enabled: true\n"
		claude   = "vm: put attn's hooks in Claude's settings there, so each agent's turn"
		both     = "vm: put attn's hooks in Claude's settings there, and its plugin in OpenCode, so each agent's turn"
	)
	attns, theirs, off := hostinstall.Record{Hooks: hostinstall.HooksAttn}, hostinstall.Record{Hooks: hostinstall.HooksTheirs}, hostinstall.Record{Hooks: hostinstall.HooksOff}
	pluginToo := hostinstall.Record{Hooks: hostinstall.HooksAttn, Plugin: hostinstall.HooksAttn, PluginIn: "/home/dev/.config/opencode"}
	for _, c := range []struct {
		name         string
		args         []string
		term         bool
		answer       string
		record       *hostinstall.Record
		config       string
		there        bool // OpenCode, on the host
		err          error
		want         []string
		asks, says   string
		plugin, none bool
	}{
		{name: "--hooks", args: []string{"--hooks"}, want: []string{"install --claude"}, says: put},
		{name: "yes", term: true, answer: "y\n", want: []string{"install --claude"}, asks: claude, says: put},
		{name: "no", term: true, answer: "\n", want: []string{"uninstall --claude"}, asks: claude, none: true},
		{name: "no terminal", want: []string{"uninstall --claude"}, none: true},
		{name: "attn's already", record: &attns, want: []string{"install --claude"}, says: put},
		{name: "theirs", record: &theirs, want: []string{"install --claude"}, says: put},
		{name: "off, asked again", term: true, answer: "y\n", record: &off, want: []string{"install --claude"}, asks: claude, says: put},
		{name: "failing", args: []string{"--hooks"}, err: errors.New("attn node hooks refused: an install runs here"), want: []string{"install --claude"},
			says: "vm: attn's hooks didn't all go in there: attn node hooks refused: an install runs here; attn host add vm again puts them there\n"},

		{name: "OpenCode there, off here", args: []string{"--hooks"}, there: true, want: []string{"install --claude"}, says: put},
		{name: "both, --hooks", args: []string{"--hooks"}, config: openCode, there: true, want: []string{"install"}, says: put, plugin: true},
		{name: "both, yes", term: true, answer: "y\n", config: openCode, there: true, want: []string{"status", "install"}, asks: both, says: put, plugin: true},
		{name: "both, no", term: true, answer: "n\n", config: openCode, there: true, want: []string{"status", "uninstall --claude"}, asks: both, none: true},
		{name: "OpenCode on here, not there", term: true, answer: "y\n", config: openCode, want: []string{"status", "install --claude"}, asks: claude, says: put},
		{name: "OpenCode there since a yes to Claude's", record: &attns, config: openCode, there: true, want: []string{"install --claude"}, says: put},
		{name: "both already", record: &pluginToo, config: openCode, there: true, want: []string{"install"}, says: put, plugin: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			side := newFakeSide()
			side.hooksErr, side.openCode = c.err, c.there
			if c.record != nil {
				rec := *c.record
				rec.Build, rec.By, rec.Linger = vmHash, "c-0123456789ab", hostinstall.LingerTheirs
				side.probe.Attn, side.probe.Has, side.probe.Record = hostinstall.HomeAttn, []string{"6abdffedcd664c1b"}, &rec
			}
			cli, _ := hostsCLI(t, c.config, side)
			cli.term, cli.stdin = c.term, c.answer
			code := cli.run(append([]string{"host", "add", "vm", "ssh", "dev@vm.example"}, c.args...)...)
			out := cli.stdout.String()
			if code != 0 || !slices.Equal(side.hooks, c.want) || !strings.Contains(out, c.says) || c.none && strings.Contains(out, "hooks put") ||
				strings.Contains(out, plugin) != c.plugin || !strings.Contains(out, c.asks) || c.asks == "" && strings.Contains(out, "[y/N]") {
				t.Errorf("exit %d, hooks %q\n%s%s", code, side.hooks, out, cli.stderr.String())
			}
		})
	}
}

// Another harness config.yaml turns on is asked about beside Claude and
// OpenCode, by name, where it is there; its hooks go in with theirs, and come
// out with them.
func TestHostsAskOfAThirdHarness(t *testing.T) {
	adaptertest.Add(t)
	const settings, plugin, third = "/home/dev/.claude/settings.json", "/home/dev/.config/opencode/plugins/attn", "/home/dev/.third/hooks.json"
	stand := func(hooks string) hostinstall.HookedAll {
		return hostinstall.HookedAll{Changed: true, Path: settings, Hooks: hooks, OpenCode: &hostinstall.Hooked{Changed: true, Path: plugin, Hooks: hooks},
			Harnesses: map[string]hostinstall.Hooked{adaptertest.ID: {Changed: true, Path: third, Hooks: hooks}}}
	}
	side := newFakeSide()
	side.hooked = stand(hostinstall.HooksAttn)
	cli, _ := hostsCLI(t, "harnesses:\n  opencode:\n    enabled: true\n  third:\n    enabled: true\n", side)
	cli.term, cli.stdin = true, "y\n"
	code := cli.run("host", "add", "vm", "ssh", "dev@vm.example")
	for _, says := range []string{
		"vm: put attn's hooks in Claude's settings there, and its plugin in OpenCode and its hooks in third, so each agent's turn",
		"vm: attn's plugin put in OpenCode, at " + plugin + "\n",
		"vm: attn's hooks put in third, at " + third + "\n",
	} {
		if !strings.Contains(cli.stdout.String(), says) {
			t.Errorf("exit %d, no %q in\n%s%s", code, says, cli.stdout.String(), cli.stderr.String())
		}
	}
	if !slices.Equal(side.hooks, []string{"status --with third", "install --with third"}) {
		t.Errorf("asked %q", side.hooks)
	}

	side = newFakeSide()
	side.probe.Attn = hostinstall.HomeAttn
	side.probe.Record = &hostinstall.Record{Build: vmHash, By: "c-0123456789ab", Linger: hostinstall.LingerTheirs,
		Harnesses: map[string]hostinstall.HooksRecord{adaptertest.ID: {Hooks: hostinstall.HooksAttn, In: third}}}
	side.hooked, side.removed = stand(hostinstall.HooksOff), hostinstall.Removed{Gone: true}
	cli, _ = hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
	cli.term, cli.stdin = true, "\n"
	if code := cli.run("host", "remove", "vm"); code == 0 || !strings.Contains(cli.stdout.String(), "attn's hooks in "+third+". Claude's, OpenCode's and third's files there stay, and") {
		t.Errorf("asked to remove: exit %d\n%s%s", code, cli.stdout.String(), cli.stderr.String())
	}
	cli.term = false
	if code := cli.run("host", "remove", "vm", "--yes"); code != 0 || !slices.Equal(side.hooks, []string{"uninstall --with third"}) || !strings.Contains(cli.stdout.String(), "vm: attn's hooks taken out of third ("+third+")\n") {
		t.Errorf("remove: exit %d, asked %q\n%s%s", code, side.hooks, cli.stdout.String(), cli.stderr.String())
	}
}

// Codex, on here and there, gets attn's hooks with Claude's, its add saying that
// you trust them there; one that never ran there has no home for them yet. With
// Codex off, neither an add nor a removal says anything of it.
func TestHostsAskOfCodex(t *testing.T) {
	const settings, hooks, on = "/home/dev/.claude/settings.json", "/home/dev/.codex/hooks.json", "harnesses:\n  codex:\n    enabled: true\n"
	stand := func(one hostinstall.Hooked) hostinstall.HookedAll {
		return hostinstall.HookedAll{Changed: true, Path: settings, Hooks: hostinstall.HooksAttn, Harnesses: map[string]hostinstall.Hooked{"codex": one}}
	}
	for _, c := range []struct {
		name string
		one  hostinstall.Hooked
		says string
	}{
		{"put in", hostinstall.Hooked{Changed: true, Path: hooks, Hooks: hostinstall.HooksAttn},
			"vm: attn's hooks put in Codex, at " + hooks + "; it runs them once you trust them, which an agent asks as it opens there\n"},
		{"in already", hostinstall.Hooked{Path: hooks, Hooks: hostinstall.HooksAttn}, ""},
		{"never ran", hostinstall.Hooked{Path: hooks, Hooks: hostinstall.HooksOff}, "vm: Codex has no home there yet: attn's hooks go in as an agent starts\n"},
	} {
		side := newFakeSide()
		side.hooked = stand(c.one)
		cli, _ := hostsCLI(t, on, side)
		code := cli.run("host", "add", "vm", "ssh", "dev@vm.example", "--hooks")
		out := cli.stdout.String()
		if code != 0 || !strings.Contains(out, c.says) || c.says == "" && strings.Contains(out, "Codex") || !slices.Equal(side.hooks, []string{"install --claude --with codex"}) || !slices.Equal(side.doctorWith, []string{"codex"}) {
			t.Errorf("%s: exit %d, asked %q, its doctor of %q\n%s%s", c.name, code, side.hooks, side.doctorWith, out, cli.stderr.String())
		}
	}

	for cfg, whose := range map[string]string{"": "Claude's and OpenCode's files", on: "Claude's, OpenCode's and Codex's files"} {
		side := newFakeSide()
		side.probe.Attn = hostinstall.HomeAttn
		cli, _ := hostsCLI(t, cfg+"hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
		cli.term, cli.stdin = true, "\n"
		if code := cli.run("host", "remove", "vm"); code == 0 || !strings.Contains(cli.stdout.String(), whose+" there stay") {
			t.Errorf("asked to remove, %q on: exit %d\n%s%s", cfg, code, cli.stdout.String(), cli.stderr.String())
		}
	}
	side := newFakeSide()
	cli, _ := hostsCLI(t, "", side)
	if code := cli.run("host", "add", "vm", "ssh", "dev@vm.example", "--hooks"); code != 0 || strings.Contains(cli.stdout.String(), "Codex") || len(side.doctorWith) != 0 {
		t.Errorf("Codex off: exit %d, its doctor asked of %q\n%s%s", code, side.doctorWith, cli.stdout.String(), cli.stderr.String())
	}
}

// A harness the attn there doesn't know, which a newer one put hooks in, keeps
// no other's in: attn host remove says which came out and what may stay.
func TestHostRemoveWithAHarnessAttnThereDoesntKnow(t *testing.T) {
	const settings = "/home/dev/.claude/settings.json"
	side := newFakeSide()
	side.probe.Attn = hostinstall.HomeAttn
	side.probe.Record = &hostinstall.Record{Build: vmHash, By: "c-0123456789ab", Linger: hostinstall.LingerTheirs, Hooks: hostinstall.HooksAttn, Settings: settings,
		Harnesses: map[string]hostinstall.HooksRecord{"fourth": {Hooks: hostinstall.HooksAttn, In: "/home/dev/.fourth/hooks.json"}, "fifth": {Hooks: hostinstall.HooksOff, In: "/home/dev/.fifth"}}}
	side.hooked, side.removed = hostinstall.HookedAll{Changed: true, Path: settings, Hooks: hostinstall.HooksOff}, hostinstall.Removed{Gone: true}
	cli, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
	code := cli.run("host", "remove", "vm", "--yes")
	want := "vm: attn's hooks taken out of " + settings + "\n" +
		"vm: attn's hooks may stay in /home/dev/.fourth/hooks.json (attn there doesn't know fourth); without attn each does nothing: take them out there by hand\n"
	if out := cli.stdout.String(); code != 0 || !strings.HasPrefix(out, want) || strings.Contains(out, "fifth") || !slices.Equal(side.hooks, []string{"uninstall --with fifth --with fourth"}) {
		t.Errorf("exit %d, asked %q\n%s%s", code, side.hooks, out, cli.stderr.String())
	}
}

// A plugin folder in OpenCode there that this attn didn't write is left
// alone, and the add says so.
func TestHostAddLeavesAnothersPlugin(t *testing.T) {
	side := newFakeSide()
	side.hooked = hostinstall.HookedAll{Path: "/home/dev/.claude/settings.json", Hooks: hostinstall.HooksAttn,
		OpenCode: &hostinstall.Hooked{Path: "/home/dev/.config/opencode/plugins/attn", Hooks: hostinstall.HooksTheirs}}
	cli, _ := hostsCLI(t, "harnesses:\n  opencode:\n    enabled: true\n", side)
	const says = "vm: /home/dev/.config/opencode/plugins/attn holds a plugin this attn didn't write, which attn left alone\n"
	if code := cli.run("host", "add", "vm", "ssh", "dev@vm.example", "--hooks"); code != 0 || !strings.Contains(cli.stdout.String(), says) {
		t.Errorf("exit %d\n%s%s", code, cli.stdout.String(), cli.stderr.String())
	}
}

// attn host remove takes out the hooks attn put there before the rest,
// Claude's and OpenCode's, naming each, and leaves others' alone; hooks that
// won't come out are named as staying, and the removal goes on.
func TestHostRemoveTakesTheHooksOut(t *testing.T) {
	const settings, opencodeDir = "/home/dev/.claude/settings.json", "/home/dev/.config/opencode"
	gone := hostinstall.Hooked{Changed: true, Path: settings, Hooks: hostinstall.HooksOff}
	goneToo := &hostinstall.Hooked{Changed: true, Path: opencodeDir + "/plugins/attn", Hooks: hostinstall.HooksOff}
	for _, c := range []struct {
		name          string
		hooks, plugin string
		hooked        hostinstall.HookedAll
		err           error
		want          []string
		says          string
	}{
		{"attn's", hostinstall.HooksAttn, "", hostinstall.HookedAll{Hooked: gone}, nil, []string{"uninstall"}, "vm: attn's hooks taken out of " + settings + "\n"},
		{"theirs", hostinstall.HooksTheirs, hostinstall.HooksTheirs, hostinstall.HookedAll{}, nil, nil, ""},
		{"off", hostinstall.HooksOff, "", hostinstall.HookedAll{}, nil, nil, ""},
		{"both", hostinstall.HooksAttn, hostinstall.HooksAttn, hostinstall.HookedAll{Hooked: gone, OpenCode: goneToo}, nil, []string{"uninstall"},
			"vm: attn's hooks taken out of " + settings + "\nvm: attn's plugin taken out of OpenCode (" + opencodeDir + "/plugins/attn)\n"},
		{"OpenCode's alone", hostinstall.HooksOff, hostinstall.HooksAttn, hostinstall.HookedAll{Path: settings, Hooks: hostinstall.HooksOff, OpenCode: goneToo},
			nil, []string{"uninstall"}, "vm: attn's plugin taken out of OpenCode (" + opencodeDir + "/plugins/attn)\n"},
		{"failing", hostinstall.HooksAttn, hostinstall.HooksAttn, hostinstall.HookedAll{}, errors.New("exit status 4"), []string{"uninstall"},
			"vm: attn's hooks may stay in " + settings + " and " + opencodeDir + "/plugins/attn (exit status 4); without attn each does nothing: take them out there by hand\n"},
	} {
		side := newFakeSide()
		side.probe.Attn = hostinstall.HomeAttn
		side.probe.Record = &hostinstall.Record{Build: vmHash, By: "c-0123456789ab", Linger: hostinstall.LingerTheirs, Hooks: c.hooks, Settings: settings, Plugin: c.plugin, PluginIn: opencodeDir}
		side.hooked, side.hooksErr = c.hooked, c.err
		side.removed = hostinstall.Removed{Gone: true}
		cli, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
		code := cli.run("host", "remove", "vm", "--yes")
		out := cli.stdout.String()
		if code != 0 || !slices.Equal(side.hooks, c.want) || !strings.HasPrefix(out, c.says) || c.says == "" && strings.Contains(out, "taken out") || !slices.Contains(side.steps, "remove") {
			t.Errorf("%s: exit %d, hooks %q, steps %q\n%s%s", c.name, code, side.hooks, side.steps, out, cli.stderr.String())
		}
	}
}

// attn doctor --host says how this Mac reaches the host, then what the
// host has for agents, as its doctor says there, in one table, exiting 1
// on a ✗; an exec host has no doctor this Mac can run.
func TestDoctorOfAHost(t *testing.T) {
	side := newFakeSide()
	c, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n  box: {exec: [docker, exec, -i, box]}\n", side)
	want := "✓ connection  vm connected (ssh dev@vm.example)\n" +
		"on vm:\n" +
		"✓ tmux        /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included\n" +
		"✗ claude      claude 2.1.322 at /home/dev/.local/bin/claude, not signed in: attn host signin vm signs it in\n"
	if code := c.run("doctor", "--host", "vm"); code != exitFailure || c.stdout.String() != want {
		t.Errorf("attn doctor --host vm: exit %d\n%s\nwant\n%s%s", code, c.stdout.String(), want, c.stderr.String())
	}
	if code := c.run("doctor", "--host", "box"); code != 0 || !strings.Contains(c.stdout.String(), "! doctor") || !strings.Contains(c.stdout.String(), "attn node doctor, run in its home") {
		t.Errorf("an exec host: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("doctor", "--host", "nowhere"); code == 0 || !strings.Contains(c.stderr.String(), "config.yaml names no host nowhere") {
		t.Errorf("no such host: exit %d\n%s", code, c.stderr.String())
	}
	if len(side.doctorWith) != 0 {
		t.Errorf("asked of %q, with no other harness on", side.doctorWith)
	}

	adaptertest.Add(t)
	side = newFakeSide()
	c, _ = hostsCLI(t, "harnesses: {opencode: {enabled: true}, third: {enabled: true}}\nhosts:\n  vm:\n    ssh: dev@vm.example\n", side)
	if c.run("doctor", "--host", "vm"); !slices.Equal(side.doctorWith, []string{adaptertest.ID}) {
		t.Errorf("with a third harness on, asked of %q\n%s", side.doctorWith, c.stderr.String())
	}
}

// attn host signin becomes ssh -t to the host, running attn node sign-in
// claude there, or another harness (--harness), in a terminal alone, which
// for the board (--board) is stdin: it shows what the sign-in prints itself.
// An exec host, a host config.yaml doesn't name, or another harness is
// refused; so is a harness that attn there is too old to know, saying what
// updates it.
func TestHostSignIn(t *testing.T) {
	c, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n  box: {exec: [docker, exec, -i, box]}\n", newFakeSide())
	if code := c.run("host", "signin", "vm"); code == 0 || !strings.Contains(c.stderr.String(), "run it in a terminal") || len(c.execs) != 0 {
		t.Errorf("no terminal: exit %d, %s, ran %+v", code, c.stderr.String(), c.execs)
	}
	if code := c.run("host", "signin", "--board", "vm"); code == 0 || len(c.execs) != 0 {
		t.Errorf("--board, no terminal: exit %d, ran %+v", code, c.execs)
	}
	ssh := []string{"/usr/bin/ssh", "-t", "--", "dev@vm.example", "attn", "node", "sign-in", "claude"}
	c.stdinTerm = true
	if code := c.run("host", "signin", "vm"); code == 0 || len(c.execs) != 0 {
		t.Errorf("a terminal for stdin alone: exit %d, ran %+v", code, c.execs)
	}
	if code := c.run("host", "signin", "--board", "--", "vm"); code != 0 || len(c.execs) != 1 || !slices.Equal(c.execs[0].argv, ssh) {
		t.Errorf("--board: exit %d, ran %+v\n%s", code, c.execs, c.stderr.String())
	}
	c.term, c.execs = true, nil
	if code := c.run("host", "signin", "vm"); code != 0 || len(c.execs) != 1 || c.execs[0].path != ssh[0] || !slices.Equal(c.execs[0].argv, ssh) {
		t.Errorf("exit %d, ran %+v\n%s", code, c.execs, c.stderr.String())
	}
	c.execs = nil
	if code := c.run("host", "signin", "vm", "--harness", "opencode"); code != 0 || len(c.execs) != 1 || !slices.Equal(c.execs[0].argv, append(ssh[:len(ssh)-1:len(ssh)-1], "opencode")) {
		t.Errorf("OpenCode's: exit %d, ran %+v\n%s", code, c.execs, c.stderr.String())
	}
	if code := c.run("host", "signin", "vm", "--harness", "pi"); code == 0 || !strings.Contains(c.stderr.String(), `--harness takes claude, opencode, codex or antigravity, not "pi"`) {
		t.Errorf("another's: exit %d, %s", code, c.stderr.String())
	}

	// One not every build of attn knows is asked of the node there first.
	adaptertest.Add(t)
	side := newFakeSide()
	c, _ = hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
	c.term = true
	for id, word := range map[string]string{"third": "third", model.HarnessAntigravity: "Antigravity"} {
		another := "attn: attn there is another build, which knows nothing of " + word + ": attn host add vm again puts this machine's there\n"
		if code := c.run("host", "signin", "vm", "--harness", id); code == 0 || c.stderr.String() != another || len(c.execs) != 0 {
			t.Errorf("from before %s: exit %d, %q, ran %+v", word, code, c.stderr.String(), c.execs)
		}
	}
	knows, silent := func() { side.hello.Info.Harnesses = []node.HarnessInfo{{ID: adaptertest.ID}} }, func() { side.hello.Info.Harnesses, side.helloErr = nil, errors.New("ssh ended") }
	for name, set := range map[string]func(){"one that knows it": knows, "a node that doesn't answer": silent} {
		set()
		c.execs = nil
		if code := c.run("host", "signin", "vm", "--harness", "third"); code != 0 || len(c.execs) != 1 || !slices.Equal(c.execs[0].argv, append(ssh[:len(ssh)-1:len(ssh)-1], "third")) {
			t.Errorf("%s: exit %d, ran %+v\n%s", name, code, c.execs, c.stderr.String())
		}
	}
	// Only an attn there of this very build is told that a sign-in may not be
	// needed: any other, or one that doesn't say, signs in as it does without.
	for _, tt := range []struct {
		name, version string
		err           error
		told          bool
	}{{"of this build", version.Version, nil, true}, {"of another", "0.1.0", nil, false}, {"a node that doesn't answer", version.Version, errors.New("ssh ended"), false}} {
		for _, id := range []string{"claude", "opencode", "third"} {
			side.hello, side.helloErr, c.execs = wire.Hello{Version: tt.version, Commit: version.Commit}, tt.err, nil
			side.hello.Info.Harnesses = []node.HarnessInfo{{ID: adaptertest.ID}}
			want := slices.Clone(ssh[:len(ssh)-1])
			if tt.told {
				want = append(want, "--if-needed")
			}
			want = append(want, id)
			if code := c.run("host", "signin", "vm", "--if-needed", "--harness", id); code != 0 || len(c.execs) != 1 || !slices.Equal(c.execs[0].argv, want) {
				t.Errorf("if needed, %s, %s: exit %d, ran %+v, want %q\n%s", tt.name, id, code, c.execs, want, c.stderr.String())
			}
		}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	side.helloErr = nil
	side.onHello, c.execs = cancel, nil
	if code := c.runIn(ctx, "host", "signin", "vm", "--harness", "third"); code != exitInterrupted || c.stderr.String() != "" || len(c.execs) != 0 {
		t.Errorf("left as the node was asked: exit %d, %q, ran %+v", code, c.stderr.String(), c.execs)
	}
	c, _ = hostsCLI(t, "hosts:\n  box: {exec: [docker, exec, -i, box]}\n", newFakeSide())
	c.term = true
	for host, says := range map[string]string{"box": "box is an exec host", "nowhere": "config.yaml names no host nowhere"} {
		if code := c.run("host", "signin", host); code == 0 || !strings.Contains(c.stderr.String(), says) {
			t.Errorf("%s: exit %d, %s", host, code, c.stderr.String())
		}
	}
}

func TestLiveHostAdd(t *testing.T) {
	fleet := &vmFleet{vm: model.HostOffline}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Health: healthy}), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) {
		o.Hosts = fleet
		o.Hold = func(_ context.Context, name string) error {
			if name != "vm" {
				return errors.New("wrong host")
			}
			fleet.set(model.HostConnected)
			return nil
		}
	}})
	t.Setenv("ATTN_HOME", s.Home)
	c := &testCLI{t: t, side: newFakeSide(), fleet: fleet}
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code != 0 || c.restarts != 0 || !strings.Contains(c.stdout.String(), "added to config.yaml; updated the host; vm connected") {
		t.Fatalf("add: %d, %s%s, restarts %d", code, c.stdout.String(), c.stderr.String(), c.restarts)
	}
}

func TestConcurrentHostConfigEdits(t *testing.T) {
	h := home.Home{Path: t.TempDir()}
	var wg sync.WaitGroup
	for _, name := range []string{"one", "two", "three"} {
		wg.Go(func() {
			_, err := editHostConfig(t.Context(), h, func(f safefile.File) ([]byte, error) {
				return config.EditHosts(f.Data, name, &config.Host{Name: name, SSH: name})
			}, nil)
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := config.ReadStartup(h.Config()); got.Unread != nil || len(got.Hosts) != 3 {
		t.Fatalf("concurrent edits: %+v", got)
	}
}
