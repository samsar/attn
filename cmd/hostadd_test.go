package cmd

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/node/wire"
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
	removed   hostinstall.Removed
	// took and lingered are what Install was asked, hooks each Hooks call's
	// install, which answers hooked or hooksErr.
	took, lingered bool
	hooks          []bool
	hooked         hostinstall.Hooked
	hooksErr       error
	diagnosis      hostinstall.Diagnosis
	// onInstall and onRemove, where set, are what happens as Install and
	// Remove are asked.
	onInstall, onRemove func()
	removeErr           error
}

// newFakeSide is vm: Ubuntu on x86_64 with nothing of attn's, systemd
// lingering, tmux 3.4; its install keeps the node by systemd, and its
// node answers of this build.
func newFakeSide() *fakeSide {
	return &fakeSide{
		probe: hostinstall.Probe{OS: "Linux", Arch: "x86_64", GOArch: "amd64", User: "dev", Home: "/home/dev", Shell: "/bin/bash",
			Attn: hostinstall.HomeAbsent, Sum: "sha256sum", Gzip: true, Linger: true, Manager: true, SystemdRun: true, FreeKiB: 1 << 22},
		made: true,
		installed: hostinstall.Installed{Kept: model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"}, Linger: hostinstall.LingerTheirs,
			Tmux: model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}},
		hello: wire.Hello{Version: version.Version, Commit: version.Commit, Hash: vmHash},
		diagnosis: hostinstall.Diagnosis{Findings: []hostinstall.Finding{
			{Verdict: hostinstall.VerdictPass, Topic: "tmux", Text: "/usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included"},
			{Verdict: hostinstall.VerdictFail, Topic: "claude", Text: "claude 2.1.322 at /home/dev/.local/bin/claude, not signed in: attn host signin vm signs it in"},
		}},
	}
}

func (f *fakeSide) Hooks(_ context.Context, install bool) (hostinstall.Hooked, error) {
	f.steps = append(f.steps, "hooks")
	f.hooks = append(f.hooks, install)
	hooked := f.hooked
	if hooked.Hooks == "" {
		hooked = hostinstall.Hooked{Path: "/home/dev/.claude/settings.json", Hooks: hostinstall.HooksOff}
		if install {
			hooked.Changed, hooked.Hooks = true, hostinstall.HooksAttn
		}
	}
	return hooked, f.hooksErr
}

// Terminal is a terminal's ssh to vm running attn with args there.
func (*fakeSide) Terminal(args ...string) ([]string, error) {
	return append([]string{"/usr/bin/ssh", "-t", "--", "dev@vm.example", "attn"}, args...), nil
}

func (f *fakeSide) Doctor(context.Context) (hostinstall.Diagnosis, error) {
	f.steps = append(f.steps, "doctor")
	return f.diagnosis, nil
}

func (f *fakeSide) Probe(context.Context) (hostinstall.Probe, error) {
	f.steps = append(f.steps, "probe")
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
	return f.hello, nil
}

func (f *fakeSide) Close(context.Context) error {
	f.steps = append(f.steps, "close")
	return nil
}

// vmFleet is the daemon's hosts once vm is held: this Mac, vm (connected
// until a test sets it otherwise), and box, whose node is n-0123456789ab.
type vmFleet struct {
	mu sync.Mutex
	vm model.HostState
}

func (*vmFleet) For(string) (node.Node, bool) { return nil, false }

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

// hostsCLI is a CLI whose daemon holds a vmFleet, its config.yaml config,
// reaching side as vm.
func hostsCLI(t *testing.T, config string, side *fakeSide) (*testCLI, string) {
	t.Helper()
	fleet := &vmFleet{vm: model.HostConnected}
	n := apitest.NewNode(node.Snapshot{Health: healthy})
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts = fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	path := s.Home + "/config.yaml"
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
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

// attn host add puts attn on the host and says each step, then adds it to
// config.yaml, closes its master and restarts the daemon, and waits for
// it connected. Run again it repairs, writing nothing, and restarts the
// daemon only where it doesn't hold the host connected; another
// destination for the name, an exec host of the name, or a node another
// host reaches is refused.
func TestHostAdd(t *testing.T) {
	side := newFakeSide()
	c, config := hostsCLI(t, "theme: dark\n", side)
	want := "vm: Linux x86_64 (bash); nothing of attn's there yet\n" +
		"vm: pushing attn dev (none) for linux/amd64\n" +
		"vm: pushing attn dev (none) for linux/amd64: 9.8 MB … 3.1 s\n" +
		"vm: checked (sha256 6abdffedcd664c1b…), in place at ~/.attn/builds/6abdffedcd664c1b\n" +
		"vm: kept by systemd (attn-node.service); lingering is on\n" +
		"vm: holding it: restarting the daemon\n" +
		"vm: added to config.yaml; restarted the daemon; vm connected\n" +
		"on vm:\n" +
		"✓ tmux    /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included\n" +
		"✗ claude  claude 2.1.322 at /home/dev/.local/bin/claude, not signed in: attn host signin vm signs it in\n"
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code != 0 || c.stdout.String() != want {
		t.Errorf("attn host add: exit %d\n%s\nwant\n%s\nstderr %s", code, c.stdout.String(), want, c.stderr.String())
	}
	if got := readConfigFile(t, config); got != "theme: dark\nhosts:\n  vm:\n    ssh: dev@vm.example\n" {
		t.Errorf("config.yaml:\n%s", got)
	}
	if !slices.Equal(side.steps, []string{"probe", "push", "install", "hooks", "hello", "close", "restart", "doctor"}) || side.took || side.lingered ||
		!slices.Equal(side.hooks, []bool{false}) {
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
		!slices.Equal(side.steps, []string{"probe", "install", "hooks", "hello", "close", "doctor"}) || !slices.Equal(side.hooks, []bool{false, false, true}) {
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
		c, config := hostsCLI(t, r.config, newFakeSide())
		if code := c.run(append([]string{"host", "add"}, r.args...)...); code == 0 || !strings.Contains(c.stderr.String(), r.says) || len(c.side.steps) != 0 {
			t.Errorf("%s: exit %d, %s; steps %q", r.name, code, c.stderr.String(), c.side.steps)
		}
		if got := readConfigFile(t, config); got != r.config {
			t.Errorf("%s: config.yaml changed:\n%s", r.name, got)
		}
	}

	second := newFakeSide()
	second.probe.Node = "n-0123456789ab"
	c, _ = hostsCLI(t, "", second)
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 || !strings.Contains(c.stderr.String(), "is the one box reaches already") ||
		!slices.Equal(second.steps, []string{"probe"}) {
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

// A failed add takes away the ~/.attn it made there, and writes nothing
// on this Mac.
func TestHostAddFailing(t *testing.T) {
	side := newFakeSide()
	side.install = errors.New("exit status 1: attn node install refused")
	c, config := hostsCLI(t, "", side)
	if code := c.run("host", "add", "vm", "ssh", "dev@vm.example"); code == 0 ||
		!strings.Contains(c.stderr.String(), "vm: installing it there: exit status 1: attn node install refused; it took away the ~/.attn it made there") {
		t.Errorf("exit %d: %s", code, c.stderr.String())
	}
	if !slices.Equal(side.steps, []string{"probe", "push", "install", "remove"}) || readConfigFile(t, config) != "" {
		t.Errorf("steps %q, config.yaml %q", side.steps, readConfigFile(t, config))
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
			cli, config := hostsCLI(t, "", side)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			side.onInstall, side.removeErr = cancel, c.remove
			code := cli.runIn(ctx, "host", "add", "vm", "ssh", "dev@vm.example")
			if said := cli.stdout.String(); code != exitInterrupted || strings.HasSuffix(said, left) != c.left || cli.stderr.String() != "" ||
				!slices.Contains(side.steps, "remove") || readConfigFile(t, config) != "" {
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
	c, config := hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm"); code == 0 || !strings.Contains(c.stderr.String(), "attn host remove asks first: run it in a terminal, or pass --yes") ||
		readConfigFile(t, config) != both || slices.Contains(side.steps, "remove") {
		t.Errorf("no terminal: exit %d, %s, steps %q", code, c.stderr.String(), side.steps)
	}
	c.term, c.stdin = true, "\n"
	if code := c.run("host", "remove", "vm"); code == 0 || !strings.Contains(c.stdout.String(), "takes off vm: its node; ~/.attn (25.6 MB: the builds, the node's log). Claude's files there stay") ||
		readConfigFile(t, config) != both {
		t.Errorf("declined: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	c.term = false
	if code := c.run("host", "remove", "vm", "--yes"); code != 0 ||
		c.stdout.String() != "vm: out of config.yaml; restarted the daemon; stopped its node; nothing of attn's left there\n" ||
		readConfigFile(t, config) != "hosts:\n  lab: {exec: [ssh, lab]}\n" || !slices.Equal(side.steps[len(side.steps)-4:], []string{"probe", "remove", "restart", "close"}) {
		t.Errorf("--yes: exit %d\n%s%s; steps %q", code, c.stdout.String(), c.stderr.String(), side.steps)
	}
	lock := filepath.Join(os.Getenv("ATTN_HOME"), "ssh", "vm.lock")
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("vm's lock after the remove: %v", err)
	}
	if code := c.run("host", "remove", "lab", "--yes"); code != 0 || c.stdout.String() != "lab: out of config.yaml; restarted the daemon\n" ||
		readConfigFile(t, config) != "" {
		t.Errorf("an exec host: exit %d\n%s%s\n%s", code, c.stdout.String(), c.stderr.String(), readConfigFile(t, config))
	}

	side = newFakeSide()
	c, config = hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm", "--forget", "--yes"); code != 0 || !strings.Contains(c.stdout.String(), "anything of attn's there stays (~/.attn, its node)") ||
		!slices.Equal(side.steps, []string{"restart", "close"}) || readConfigFile(t, config) != "hosts:\n  lab: {exec: [ssh, lab]}\n" {
		t.Errorf("--forget: exit %d\n%s%s; steps %q", code, c.stdout.String(), c.stderr.String(), side.steps)
	}

	for n, says := range map[int]string{1: "attn's tmux on vm holds 1 session:", 2: "attn's tmux on vm holds 2 sessions:"} {
		side = newFakeSide()
		side.probe.Sessions = n
		c, config = hostsCLI(t, both, side)
		if code := c.run("host", "remove", "vm", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), says) || readConfigFile(t, config) != both {
			t.Errorf("sessions there: exit %d, %s", code, c.stderr.String())
		}
	}
	side = newFakeSide()
	side.probe.Unlisted = true
	c, config = hostsCLI(t, both, side)
	if code := c.run("host", "remove", "vm", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), "attn's tmux on vm runs, but the tmux there won't list its sessions") ||
		readConfigFile(t, config) != both || slices.Contains(side.steps, "remove") {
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
// there: on a terminal, yes puts them in, as --hooks does; with no
// terminal, or no, they stay out, recorded off. Hooks of attn's there
// already, as the record says, are put right without asking. A failure
// leaves the add done, saying how to try again.
func TestHostAddAsksAboutHooks(t *testing.T) {
	const put = "vm: attn's hooks put in /home/dev/.claude/settings.json, which attn backed up first\n"
	for _, c := range []struct {
		name   string
		args   []string
		term   bool
		answer string
		record string
		err    error
		want   []bool
		says   string
	}{
		{"--hooks", []string{"--hooks"}, false, "", "", nil, []bool{true}, put},
		{"yes", nil, true, "y\n", "", nil, []bool{true}, put},
		{"no", nil, true, "\n", "", nil, []bool{false}, ""},
		{"no terminal", nil, false, "", "", nil, []bool{false}, ""},
		{"attn's already", nil, false, "", hostinstall.HooksAttn, nil, []bool{true}, put},
		{"theirs", nil, false, "", hostinstall.HooksTheirs, nil, []bool{true}, put},
		{"off, asked again", nil, true, "y\n", hostinstall.HooksOff, nil, []bool{true}, put},
		{"failing", []string{"--hooks"}, false, "", "", errors.New("attn node hooks refused: an install runs here"), []bool{true},
			"vm: attn's hooks aren't in Claude's settings there: attn node hooks refused: an install runs here; attn host add vm again puts them there\n"},
	} {
		side := newFakeSide()
		side.hooksErr = c.err
		if c.record != "" {
			side.probe.Attn, side.probe.Has = hostinstall.HomeAttn, []string{"6abdffedcd664c1b"}
			side.probe.Record = &hostinstall.Record{Build: vmHash, By: "c-0123456789ab", Linger: hostinstall.LingerTheirs, Hooks: c.record}
		}
		cli, _ := hostsCLI(t, "", side)
		cli.term, cli.stdin = c.term, c.answer
		code := cli.run(append([]string{"host", "add", "vm", "ssh", "dev@vm.example"}, c.args...)...)
		out := cli.stdout.String()
		if code != 0 || !slices.Equal(side.hooks, c.want) || (c.says != "" && !strings.Contains(out, c.says)) || (c.says == "" && strings.Contains(out, "hooks put")) {
			t.Errorf("%s: exit %d, hooks %v\n%s%s", c.name, code, side.hooks, out, cli.stderr.String())
		}
	}
}

// attn host remove takes out the hooks attn put there before the rest,
// saying so, and leaves others' alone; hooks that won't come out are named
// as staying, and the removal goes on.
func TestHostRemoveTakesTheHooksOut(t *testing.T) {
	for _, c := range []struct {
		name, record string
		err          error
		want         []bool
		says         string
	}{
		{"attn's", hostinstall.HooksAttn, nil, []bool{false}, "vm: attn's hooks taken out of /home/dev/.claude/settings.json\n"},
		{"theirs", hostinstall.HooksTheirs, nil, nil, ""},
		{"off", hostinstall.HooksOff, nil, nil, ""},
		{"failing", hostinstall.HooksAttn, errors.New("exit status 4"), []bool{false},
			"vm: attn's hooks stay in /home/dev/.claude/settings.json (exit status 4); without attn each exits 0 and prints nothing: edit them out there by hand\n"},
	} {
		side := newFakeSide()
		side.probe.Attn = hostinstall.HomeAttn
		side.probe.Record = &hostinstall.Record{Build: vmHash, By: "c-0123456789ab", Linger: hostinstall.LingerTheirs, Hooks: c.record, Settings: "/home/dev/.claude/settings.json"}
		side.hooked = hostinstall.Hooked{Changed: true, Path: "/home/dev/.claude/settings.json", Hooks: hostinstall.HooksOff}
		side.hooksErr = c.err
		side.removed = hostinstall.Removed{Gone: true}
		cli, _ := hostsCLI(t, "hosts:\n  vm:\n    ssh: dev@vm.example\n", side)
		code := cli.run("host", "remove", "vm", "--yes")
		out := cli.stdout.String()
		if code != 0 || !slices.Equal(side.hooks, c.want) || !strings.HasPrefix(out, c.says) || !slices.Contains(side.steps, "remove") {
			t.Errorf("%s: exit %d, hooks %v, steps %q\n%s%s", c.name, code, side.hooks, side.steps, out, cli.stderr.String())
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
}

// attn host signin becomes ssh -t to the host, running attn node sign-in
// claude there, in a terminal alone, which for the board (--board) is stdin:
// it shows what the sign-in prints itself. An exec host, or a host
// config.yaml doesn't name, is refused.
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
	for host, says := range map[string]string{"box": "box is an exec host", "nowhere": "config.yaml names no host nowhere"} {
		if code := c.run("host", "signin", host); code == 0 || !strings.Contains(c.stderr.String(), says) {
			t.Errorf("%s: exit %d, %s", host, code, c.stderr.String())
		}
	}
}
