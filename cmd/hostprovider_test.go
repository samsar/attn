package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
	"github.com/samsar/attn/internal/state"
)

// machinesFleet is the daemon's hosts as a test sets them, by name: its
// provider hosts' reaches while their machines run, held offline but
// where unheld names one the gate dials though it isn't connected (as one
// with nothing of attn's there), a hook a look runs, as the watcher would
// list, and the machines attn made that none of them holds.
type machinesFleet struct {
	mu      sync.Mutex
	hosts   []model.Host
	reaches map[string]provider.Reach
	unheld  map[string]bool
	looked  func(host string)
	kept    []model.KeptMachine
}

func (*machinesFleet) For(string) (node.Node, bool) { return nil, false }

func (f *machinesFleet) Hosts() []model.Host {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]model.Host{{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected}}, f.hosts...)
}

// set puts h in place of the host of its name, or after the rest.
func (f *machinesFleet) set(h model.Host) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := slices.IndexFunc(f.hosts, func(x model.Host) bool { return x.Name == h.Name }); i >= 0 {
		f.hosts[i] = h
		return
	}
	f.hosts = append(f.hosts, h)
}

func (f *machinesFleet) Reach(host string) (provider.Reach, error) {
	for _, h := range f.Hosts() {
		switch {
		case h.Name != host:
		case h.Provider == "":
			return provider.Reach{}, fmt.Errorf("%w: %s", api.ErrNotAMachine, host)
		case h.MachineState != model.MachineRunning || h.State != model.HostConnected && !f.unheld[host] || h.ProviderFailing != "":
			return provider.Reach{}, &api.NoReachError{Why: h.Why}
		default:
			return f.reaches[host], nil
		}
	}
	return provider.Reach{}, fmt.Errorf("%w: %s", api.ErrNoHost, host)
}

func (f *machinesFleet) Kept() []model.KeptMachine { return f.kept }

func (f *machinesFleet) Look(host string) error {
	if f.looked != nil {
		f.looked(host)
	}
	return nil
}

// providerCLI is a CLI whose daemon holds fleet, its config.yaml config,
// its built-in provider exe the fake, reaching side as any host.
func providerCLI(t *testing.T, yaml string, fleet *machinesFleet, exe provider.Provider, side *fakeSide) (*testCLI, string) {
	t.Helper()
	return providerCLIOn(t, node.Snapshot{Health: healthy}, yaml, fleet, exe, side)
}

// providerCLIOn is providerCLI, its daemon's node showing snap.
func providerCLIOn(t *testing.T, snap node.Snapshot, yaml string, fleet *machinesFleet, exe provider.Provider, side *fakeSide) (*testCLI, string) {
	t.Helper()
	s := apitest.Start(t, apitest.NewNode(snap), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow },
		API: func(o *api.Options) { o.Hosts, o.Machines = fleet, fleet }})
	t.Setenv("ATTN_HOME", s.Home)
	path := filepath.Join(s.Home, "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return &testCLI{t: t, side: side, providers: provider.Registry{"exe": exe}}, path
}

// exeFake is exe as a test sets it: its machines, each reached by ssh at
// <machine>.exe.example unless dests names another, with the aliases
// aliases names, and one it makes running at once.
type exeFake struct {
	*providertest.Fake
	dests   map[string]string
	aliases map[string][]string
}

func newExeFake(machines ...provider.Machine) exeFake {
	f := exeFake{Fake: &providertest.Fake{
		About: provider.Info{Name: "exe", Capabilities: []provider.Verb{provider.VerbCreate, provider.VerbStart, provider.VerbPause, provider.VerbDestroy},
			Facts: provider.Facts{PauseKeeps: "memory", WakesOnDial: true}},
		Reaches: map[string]provider.Reach{},
	}}
	f.Set(machines, nil)
	return f
}

func (f exeFake) Reach(ctx context.Context, id string) (provider.Reach, error) {
	if _, err := f.Fake.Reach(ctx, id); err != nil && provider.TypeOf(err) != provider.NotFound {
		return provider.Reach{}, err
	}
	dest := f.dests[id]
	if dest == "" {
		dest = id + ".exe.example"
	}
	return provider.Reach{SSH: &provider.SSHReach{Destination: dest}}, nil
}

func (f exeFake) Aliases(id string) []string { return f.aliases[id] }

// CheckOptions refuses setup-script, as exe does.
func (exeFake) CheckOptions(options map[string]string) error {
	if _, ok := options["setup-script"]; ok {
		return &provider.Error{Type: provider.Refused, Why: "attn doesn't pass setup-script to exe"}
	}
	return nil
}

func (f exeFake) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	m, err := f.Fake.Create(ctx, spec)
	if err != nil {
		return m, err
	}
	m.State, m.Location = model.MachineRunning, spec.Name+" (lon)"
	listed, _ := f.List(ctx)
	f.Set(append(listed, m), nil)
	return m, nil
}

var (
	boxConnected = model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.exe.example", Node: &model.HostNode{ID: "n-0123456789ab"}}
	boxOnExe     = model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, Node: &model.HostNode{ID: "n-0123456789ab"},
		Provider: "exe", Machine: "box", MachineState: model.MachineRunning, Location: "box (lon)"}
	boxRunning = provider.Machine{ID: "box", Name: "box", State: model.MachineRunning, Location: "box (lon)", Kind: "dedicated"}
)

// attn host add box exe box moves box, an ssh: host, onto exe: checked,
// touching nothing, that exe lists the machine running and that box's
// ssh: reaches it; config.yaml kept as it was; box written in place, its
// ssh: kept; the older daemon restarted; and box connected with its node as
// before. A node not the same puts config.yaml back. attn host add box
// ssh <its ssh:> puts it back.
func TestHostAddExe(t *testing.T) {
	const sshHost = "theme: dark\nhosts:\n  box:\n    ssh: dev@box.exe.example   # mine\n"
	fleet := &machinesFleet{hosts: []model.Host{boxConnected}}
	c, path := providerCLI(t, sshHost, fleet, newExeFake(boxRunning), newFakeSide())
	c.resolved = map[string][2]string{"dev@box.exe.example": {"dev", "box.exe.example"}, "box.exe.example": {"me", "box.exe.example"}}
	c.onRestart = func() { fleet.set(boxOnExe) }
	if code := c.run("host", "add", "box", "exe", "box"); code != 0 ||
		c.stdout.String() != "box: moved onto exe (box (lon)); node n-0123456789ab as before; 0 agents; to put it back: attn host add box ssh dev@box.exe.example\n" {
		t.Fatalf("the move: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	moved := "theme: dark\nhosts:\n  box:\n    provider: exe\n    machine: box\n    ssh: dev@box.exe.example\n"
	if got := readConfigFile(t, path); got != moved || c.restarts != 1 || !slices.Equal(c.side.steps, []string{"restart"}) {
		t.Errorf("config.yaml:\n%s; %d restarts, steps %q", got, c.restarts, c.side.steps)
	}
	if kept := readConfigFile(t, config.BeforeProvider(path)); kept != sshHost || fileModeOf(t, config.BeforeProvider(path)) != 0o600 {
		t.Errorf("kept:\n%s", kept)
	}
	if code := c.run("host", "add", "box", "exe", "box"); code != 0 || c.stdout.String() != "box: exe's machine box in config.yaml already; nothing to change\n" {
		t.Errorf("again: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}

	c.onRestart = func() { fleet.set(boxConnected) }
	if code := c.run("host", "add", "box", "ssh", "dev@box.exe.example"); code != 0 || c.stdout.String() != "box: back to ssh: dev@box.exe.example; node n-0123456789ab as before\n" {
		t.Errorf("the way back: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if got := readConfigFile(t, path); got != "theme: dark\nhosts:\n  box:\n    ssh: dev@box.exe.example\n" || c.restarts != 2 {
		t.Errorf("config.yaml back:\n%s", got)
	}
	if kept := readConfigFile(t, config.BeforeProvider(path)); kept != sshHost {
		t.Errorf("the backup is overwritten:\n%s", kept)
	}

	if err := os.WriteFile(path, []byte(sshHost), 0o600); err != nil {
		t.Fatal(err)
	}
	c.onRestart = func() {
		fleet.set(model.Host{Name: "box", State: model.HostConnected, Node: &model.HostNode{ID: "n-ffffffffffff"}, Provider: "exe"})
	}
	if code := c.run("host", "add", "box", "exe", "box"); code == 0 || !strings.Contains(c.stderr.String(), "box's node isn't n-0123456789ab; config.yaml is as it was") ||
		readConfigFile(t, path) != sshHost || c.restarts != 4 {
		t.Errorf("another node: exit %d, %s; %d restarts\n%s", code, c.stderr.String(), c.restarts, readConfigFile(t, path))
	}

	asleep := boxRunning
	asleep.State = model.MachineAsleep
	for _, r := range []struct {
		name     string
		machines []provider.Machine
		args     []string
		resolved [2]string
		says     string
	}{
		{"a machine exe doesn't list", nil, []string{"box", "exe", "box"}, [2]string{"me", "box.exe.example"}, "box: exe lists no box"},
		{"one that isn't running", []provider.Machine{asleep}, []string{"box", "exe", "box"}, [2]string{"me", "box.exe.example"},
			"exe's machine box is asleep: attn moves a host onto a machine that runs"},
		{"ssh: reaching another", []provider.Machine{boxRunning}, []string{"box", "exe", "box"}, [2]string{"me", "other.exe.example"},
			"box: its ssh: doesn't reach exe's machine box as ssh resolves them: check the machine's name (--force moves it all the same)"},
		{"a provider this build lacks", []provider.Machine{boxRunning}, []string{"box", "nosuch", "box"}, [2]string{"me", "box.exe.example"},
			"this build has no provider nosuch"},
	} {
		fleet := &machinesFleet{hosts: []model.Host{boxConnected}}
		c, path := providerCLI(t, sshHost, fleet, newExeFake(r.machines...), newFakeSide())
		c.resolved = map[string][2]string{"dev@box.exe.example": {"dev", "box.exe.example"}, "box.exe.example": r.resolved}
		if code := c.run(append([]string{"host", "add"}, r.args...)...); code == 0 || !strings.Contains(c.stderr.String(), r.says) ||
			readConfigFile(t, path) != sshHost || c.restarts != 0 {
			t.Errorf("%s: exit %d, %s", r.name, code, c.stderr.String())
		}
		if _, err := os.Stat(config.BeforeProvider(path)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: kept config.yaml: %v", r.name, err)
		}
	}
	forced := &machinesFleet{hosts: []model.Host{boxConnected}}
	c, path = providerCLI(t, sshHost, forced, newExeFake(boxRunning), newFakeSide())
	c.onRestart = func() { forced.set(boxOnExe) }
	if code := c.run("host", "add", "box", "exe", "box", "--force"); code != 0 || readConfigFile(t, path) != moved {
		t.Errorf("--force: exit %d, %s", code, c.stderr.String())
	}
}

// The move's check takes the kept ssh: as the machine's where it resolves
// to the host of exe's destination for it or of one of its aliases, and
// to the user of one that names a user: box's own name host against a
// routing host's vm+box, and back; never another machine's vm+ user.
func TestHostAddExeAliases(t *testing.T) {
	resolved := map[string][2]string{
		"dev@box.exe.example":     {"dev", "box.exe.example"},
		"box.exe.example":         {"me", "box.exe.example"},
		"vm+box@vm.exe.example":   {"vm+box", "vm.exe.example"},
		"vm+other@vm.exe.example": {"vm+other", "vm.exe.example"},
	}
	aliases := map[string][]string{"box": {"vm+box@vm.exe.example", "box.exe.example"}}
	for _, r := range []struct {
		name, kept, dest string
		moves            bool
	}{
		{"its name host, exe's destination a routing host's", "dev@box.exe.example", "vm+box@vm.exe.example", true},
		{"a routing host's vm+box, exe's destination its name host", "vm+box@vm.exe.example", "box.exe.example", true},
		{"another machine's vm+ user", "vm+other@vm.exe.example", "vm+box@vm.exe.example", false},
	} {
		yaml := "hosts:\n  box:\n    ssh: " + r.kept + "\n"
		fleet := &machinesFleet{hosts: []model.Host{boxConnected}}
		exe := newExeFake(boxRunning)
		exe.dests, exe.aliases = map[string]string{"box": r.dest}, aliases
		c, path := providerCLI(t, yaml, fleet, exe, newFakeSide())
		c.resolved = resolved
		c.onRestart = func() { fleet.set(boxOnExe) }
		code := c.run("host", "add", "box", "exe", "box")
		_, file, err := configIn(home.Home{Path: filepath.Dir(path)})
		if err != nil {
			t.Fatal(err)
		}
		switch got, box := readConfigFile(t, path), file.Hosts[0]; {
		case r.moves && (code != 0 || box.Provider != "exe" || box.Machine != "box" || box.SSH != r.kept):
			t.Errorf("%s: exit %d, %s\n%s", r.name, code, c.stderr.String(), got)
		case !r.moves && (code == 0 || got != yaml || c.restarts != 0 ||
			!strings.Contains(c.stderr.String(), "box: its ssh: doesn't reach exe's machine box as ssh resolves them")):
			t.Errorf("%s: exit %d, %s\n%s", r.name, code, c.stderr.String(), got)
		}
	}
}

// attn host add box ssh <its ssh:> over box held, its machine asleep or
// its provider failing, puts it back without waiting for a node that
// can't answer, and keeps it put back whether it connects or not, saying
// which.
func TestHostWayBackHeld(t *testing.T) {
	const onExe = "hosts:\n  box:\n    provider: exe\n    machine: box\n    ssh: dev@box.exe.example\n"
	asleep := boxOnExe
	asleep.State, asleep.Node, asleep.MachineState, asleep.Why = model.HostOffline, nil, model.MachineAsleep, "box is asleep: attn host start box wakes it"
	failing := boxOnExe
	failing.State, failing.Node, failing.ProviderFailing = model.HostOffline, nil, "exe.dev unreachable"
	refused := model.Host{Name: "box", Kind: model.HostKindSSH, State: model.HostOffline, Why: "ssh: connect to host box.exe.example port 22: Connection refused"}
	for _, r := range []struct {
		name  string
		held  model.Host
		after model.Host
		code  int
		says  string
	}{
		{"asleep, not connected after", asleep, refused, 1,
			"box: back to ssh: dev@box.exe.example; box isn't connected after 1m30s: ssh: connect to host box.exe.example port 22: Connection refused\n"},
		{"its provider failing, connected after", failing, boxConnected, 0, "box: back to ssh: dev@box.exe.example; connected\n"},
	} {
		fleet := &machinesFleet{hosts: []model.Host{r.held}}
		c, path := providerCLI(t, onExe, fleet, newExeFake(boxRunning), newFakeSide())
		c.onRestart = func() { fleet.set(r.after) }
		code := c.run("host", "add", "box", "ssh", "dev@box.exe.example")
		var paused time.Duration
		for _, p := range c.paused {
			paused += p
		}
		if code != r.code || c.stdout.String() != r.says || readConfigFile(t, path) != "hosts:\n  box:\n    ssh: dev@box.exe.example\n" || c.restarts != 1 {
			t.Errorf("%s: exit %d\n%s%s\n%s", r.name, code, c.stdout.String(), c.stderr.String(), readConfigFile(t, path))
		}
		if paused > moveWait {
			t.Errorf("%s: waited %s, for a node before as well as after", r.name, paused)
		}
	}
}

func fileModeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// attn host new makes a machine named <name>-<6 hex>, tagged as this
// attn's, puts attn there as add does, ssh taking its host key on first
// sight, and holds it as the provider's; it goes on with a machine an
// earlier new made and was cut off from; it refuses past three machines
// attn made, and an option its provider refuses before asking it
// anything; and a put that fails after the machine is made says both ways
// on.
func TestHostNew(t *testing.T) {
	fleet := &machinesFleet{}
	exe := newExeFake()
	c, path := providerCLI(t, "theme: dark\n", fleet, exe, newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "new", "sb1", "exe", "--option", "standalone=true"); code != 0 {
		t.Fatalf("new: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	_, file, err := configIn(home.Home{Path: filepath.Dir(path)})
	if err != nil || len(file.Hosts) != 1 || file.Hosts[0].Provider != "exe" || !strings.HasPrefix(file.Hosts[0].Machine, "sb1-") || len(file.Hosts[0].Machine) != 10 {
		t.Fatalf("config.yaml: %+v, %v", file.Hosts, err)
	}
	machine := file.Hosts[0].Machine
	if !strings.HasPrefix(c.stdout.String(), "sb1: asking exe for a machine, "+machine+"\nsb1: exe made "+machine+" (lon), attn's\nsb1: Linux x86_64 (bash)") ||
		!strings.Contains(c.stdout.String(), "\nsb1: pushing attn dev (none) for linux/amd64\n") ||
		!strings.Contains(c.stdout.String(), "\nsb1: holding it: connecting the host\nsb1: added to config.yaml; restarted the daemon; sb1 connected\n") {
		t.Errorf("said:\n%s", c.stdout.String())
	}
	if !slices.Equal(c.side.reached, []string{"sb1 " + machine + ".exe.example (a new key taken)"}) || slices.Contains(c.made, "") {
		t.Errorf("reached %q; made for %q", c.side.reached, c.made)
	}

	ours := func(id string) provider.Machine {
		return provider.Machine{ID: id, Name: id, State: model.MachineRunning, Location: id, Ours: true}
	}
	leftFleet := &machinesFleet{}
	left, leftPath := providerCLI(t, "theme: dark\n", leftFleet, newExeFake(ours("sb1-0a1b2c")), newFakeSide())
	left.onRestart = holdAsConfigured(t, leftFleet, leftPath)
	if code := left.run("host", "new", "sb1", "exe"); !strings.Contains(left.stdout.String(), "sb1: exe's machine sb1-0a1b2c, which attn made before and didn't put attn on, goes on\n") ||
		!slices.Equal(left.side.reached, []string{"sb1 sb1-0a1b2c.exe.example (a new key taken)"}) {
		t.Errorf("a machine cut off: exit %d\n%s%s; reached %q", code, left.stdout.String(), left.stderr.String(), left.side.reached)
	}

	const held = "hosts:\n  a:\n    provider: exe\n    machine: a-0a1b2c\n  b:\n    provider: exe\n    machine: b-0a1b2c\n"
	for yaml, says := range map[string]string{
		held + "  c:\n    provider: exe\n    machine: c-0a1b2c\n": "attn: exe has 3 machines attn made: attn host destroy one first\n",
		held: "attn: exe has 3 machines attn made: attn host destroy one first, or remove one no host holds, which attn host list names within a minute\n",
	} {
		full, fullPath := providerCLI(t, yaml, &machinesFleet{}, newExeFake(ours("a-0a1b2c"), ours("b-0a1b2c"), ours("c-0a1b2c")), newFakeSide())
		if code := full.run("host", "new", "sb1", "exe"); code == 0 || full.stderr.String() != says || len(full.side.reached) != 0 {
			t.Errorf("past three: exit %d, %s, want %s", code, full.stderr.String(), says)
		}
		// The daemon lists a provider no host names only where it is marked.
		if _, err := os.Stat(home.Home{Path: filepath.Dir(fullPath)}.Made("exe")); (err == nil) != (yaml == held) {
			t.Errorf("past three, one no host holds %t: its mark: %v", yaml == held, err)
		}
	}

	broken := newFakeSide()
	broken.refusal = errors.New("its home isn't attn's")
	cut, cutPath := providerCLI(t, "", &machinesFleet{}, newExeFake(), broken)
	if code := cut.run("host", "new", "sb1", "exe"); code == 0 || !strings.Contains(cut.stderr.String(), "is kept, attn's: attn host new sb1 exe again goes on with it, or ssh exe.dev rm sb1-") ||
		readConfigFile(t, cutPath) != "" {
		t.Errorf("cut off after the machine: exit %d, %s", code, cut.stderr.String())
	}

	down := newExeFake()
	down.Set(nil, map[provider.Verb]providertest.Fault{provider.VerbList: {Err: &provider.Error{Type: provider.Transient, Why: "exe.dev unreachable"}}})
	refused, _ := providerCLI(t, "", &machinesFleet{}, down, newFakeSide())
	if code := refused.run("host", "new", "sb1", "exe", "--option", "setup-script=x"); code == 0 ||
		refused.stderr.String() != "attn: sb1: attn doesn't pass setup-script to exe\n" || len(down.Asked()) != 0 {
		t.Errorf("an option exe refuses: exit %d, %q; asked %q", code, refused.stderr.String(), down.Asked())
	}

	for _, r := range []struct {
		args []string
		says string
	}{
		{[]string{"sb1", "exe", "--option", "standalone"}, "--option takes key=value"},
		{[]string{"sb1", "exe", "--option", "cpu=2", "--option", "cpu=4"}, "--option cpu is given twice"},
		{[]string{"box", "exe"}, "config.yaml names box already"},
		{[]string{"sb1", "nosuch"}, "sb1: no provider nosuch in this build"},
	} {
		c, _ := providerCLI(t, "hosts:\n  box:\n    ssh: box\n", &machinesFleet{}, newExeFake(), newFakeSide())
		if code := c.run(append([]string{"host", "new"}, r.args...)...); code == 0 || !strings.Contains(c.stderr.String(), r.says) {
			t.Errorf("%q: exit %d, %s", r.args, code, c.stderr.String())
		}
	}
}

// attn host new that failed once its machine was made, run again, goes on
// with that machine, as its failure says, and makes no other: one no host
// holds, its put cut off before config.yaml took the host, and one
// config.yaml holds as the host already, its put failing after. A host by
// that name on another machine is refused, as is a machine exe made but
// doesn't list as attn's, which a new run again couldn't find.
func TestHostNewAgain(t *testing.T) {
	fleet := &machinesFleet{}
	exe := newExeFake()
	broken := newFakeSide()
	broken.refusal = errors.New("its home isn't attn's")
	c, path := providerCLI(t, "theme: dark\n", fleet, exe, broken)
	c.onRestart = holdAsConfigured(t, fleet, path)
	code := c.run("host", "new", "sb1", "exe")
	_, promise, _ := strings.Cut(c.stderr.String(), "is kept, attn's: ")
	if code == 0 || !strings.HasPrefix(promise, "attn host new sb1 exe again goes on with it, or ssh exe.dev rm sb1-") || readConfigFile(t, path) != "theme: dark\n" {
		t.Fatalf("the first, cut off: exit %d\n%s", code, c.stderr.String())
	}
	listed, err := exe.List(t.Context())
	if err != nil || len(listed) != 1 {
		t.Fatalf("exe lists %+v, %v", listed, err)
	}
	machine := listed[0].ID
	c.side = newFakeSide()
	if code := c.run("host", "new", "sb1", "exe"); code != 0 ||
		!strings.Contains(c.stdout.String(), "sb1: exe's machine "+machine+", which attn made before and didn't put attn on, goes on\n") ||
		!slices.Equal(c.side.reached, []string{"sb1 " + machine + ".exe.example (a new key taken)"}) {
		t.Errorf("again: exit %d\n%s%s; reached %q", code, c.stdout.String(), c.stderr.String(), c.side.reached)
	}
	made := 0
	for _, v := range exe.Asked() {
		if v == provider.VerbCreate {
			made++
		}
	}
	if made != 1 {
		t.Errorf("exe made %d machines", made)
	}
	if got := readConfigFile(t, path); got != "theme: dark\nhosts:\n  sb1:\n    provider: exe\n    machine: "+machine+"\n" {
		t.Errorf("config.yaml:\n%s", got)
	}

	held := "hosts:\n  sb1:\n    provider: exe\n    machine: sb1-0a1b2c\n"
	attns := newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineRunning, Ours: true},
		provider.Machine{ID: "sb1-3fa9c2", Name: "sb1-3fa9c2", State: model.MachineRunning, Ours: true})
	fleet = &machinesFleet{hosts: []model.Host{sb1Host(model.HostOffline, model.MachineRunning, "attn isn't on sb1: attn host add sb1 puts it there")}}
	c, path = providerCLI(t, held, fleet, attns, newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "new", "sb1", "exe"); code != 0 ||
		!strings.Contains(c.stdout.String(), "sb1: exe's machine sb1-0a1b2c, which attn made before and didn't put attn on, goes on\n") ||
		!strings.Contains(c.stdout.String(), "sb1: in config.yaml already; restarted the daemon; sb1 connected\n") ||
		!slices.Equal(c.side.reached, []string{"sb1 sb1-0a1b2c.exe.example (a new key taken)"}) || readConfigFile(t, path) != held ||
		slices.Contains(attns.Asked(), provider.VerbCreate) {
		t.Errorf("config.yaml holding it: exit %d\n%s%s; reached %q\n%s", code, c.stdout.String(), c.stderr.String(), c.side.reached, readConfigFile(t, path))
	}

	for _, r := range []struct {
		name, yaml string
		held       []model.Host
		exe        *providertest.Fake
		says       string
	}{
		{"a host by that name on a machine attn didn't make", held, nil,
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineRunning}).Fake, "config.yaml names sb1 already"},
		{"an ssh: host by that name", "hosts:\n  sb1:\n    ssh: dev@sb1\n", nil, newExeFake().Fake, "config.yaml names sb1 already"},
		{"attn's machine, reached through an ssh: of yours", "hosts:\n  sb1:\n    provider: exe\n    machine: sb1-0a1b2c\n    ssh: dev@sb1\n", nil,
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}).Fake, "config.yaml names sb1 already"},
		{"attn's machine, held connected", held, []model.Host{sb1Host(model.HostConnected, model.MachineRunning, "")},
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}).Fake,
			"config.yaml names sb1 already, connected: attn host new makes a host by a new name; attn host add sb1 puts this one right"},
		{"attn's machine, asleep", held, []model.Host{sb1Host(model.HostOffline, model.MachineAsleep, "")},
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineAsleep, Ours: true}).Fake,
			"config.yaml holds sb1, whose machine is asleep: attn host start sb1 wakes it"},
		{"attn's machine, stopped", held, []model.Host{sb1Host(model.HostOffline, model.MachineStopped, "")},
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineStopped, Ours: true}).Fake,
			"config.yaml holds sb1, whose machine is stopped: attn host start sb1 starts it"},
		{"attn's machine, missing", held, []model.Host{sb1Host(model.HostOffline, model.MachineMissing, "")}, newExeFake().Fake,
			"config.yaml holds sb1, whose machine is missing: attn host forget sb1 once it's gone"},
		{"attn's machine, in error", held, []model.Host{sb1Host(model.HostOffline, model.MachineError, "")},
			newExeFake(provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineError, Ours: true}).Fake,
			"config.yaml holds sb1, whose machine is in error: attn doctor --host sb1 says more"},
	} {
		c, path := providerCLI(t, r.yaml, &machinesFleet{hosts: r.held}, exeFake{Fake: r.exe}, newFakeSide())
		if code := c.run("host", "new", "sb1", "exe"); code == 0 || !strings.Contains(c.stderr.String(), r.says) || len(c.side.reached) != 0 ||
			readConfigFile(t, path) != r.yaml || slices.Contains(r.exe.Asked(), provider.VerbCreate) || len(c.paused) != 0 {
			t.Errorf("%s: exit %d, %s; paused %v", r.name, code, c.stderr.String(), c.paused)
		}
	}
	c, path = providerCLI(t, "", &machinesFleet{}, untagged{newExeFake()}, newFakeSide())
	if code := c.run("host", "new", "sb1", "exe"); code == 0 || len(c.side.reached) != 0 || readConfigFile(t, path) != "" ||
		!strings.Contains(c.stderr.String(), "doesn't list it as attn's, so attn host new wouldn't know it again: it stops here, and ssh exe.dev rm sb1-") {
		t.Errorf("a machine exe doesn't list as attn's: exit %d, %s", code, c.stderr.String())
	}
}

// untagged is exe whose list doesn't say a machine it makes is attn's.
type untagged struct{ exeFake }

func (f untagged) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	m, err := f.exeFake.Create(ctx, spec)
	m.Ours = false
	return m, err
}

// attn host add <name> exe <machine>, for a name config.yaml doesn't hold,
// puts attn on the machine through exe's reach, ssh taking its host key on
// first sight where attn made it, and refusing a key it doesn't know where
// attn didn't.
func TestHostAddAMachineByName(t *testing.T) {
	for _, r := range []struct {
		name    string
		ours    bool
		reached string
	}{
		{"attn's", true, "sb2 sb2-0a1b2c.exe.example (a new key taken)"},
		{"not attn's", false, "sb2 sb2-0a1b2c.exe.example"},
	} {
		fleet := &machinesFleet{}
		m := provider.Machine{ID: "sb2-0a1b2c", Name: "sb2-0a1b2c", State: model.MachineRunning, Location: "sb2-0a1b2c (lon)", Ours: r.ours}
		c, path := providerCLI(t, "", fleet, newExeFake(m), newFakeSide())
		c.onRestart = holdAsConfigured(t, fleet, path)
		if code := c.run("host", "add", "sb2", "exe", "sb2-0a1b2c"); code != 0 || !slices.Equal(c.side.reached, []string{r.reached}) || slices.Contains(c.made, "") {
			t.Errorf("%s: exit %d\n%s%s; reached %q, made for %q", r.name, code, c.stdout.String(), c.stderr.String(), c.side.reached, c.made)
		}
		if got := readConfigFile(t, path); got != "hosts:\n  sb2:\n    provider: exe\n    machine: sb2-0a1b2c\n" {
			t.Errorf("%s: config.yaml:\n%s", r.name, got)
		}
	}
}

// attn host new, and attn host add <name> exe <machine>, as the first
// command on a new home, make the home before attn's id goes into it.
func TestHostOnAMachineOnANewHome(t *testing.T) {
	for _, args := range [][]string{{"host", "new", "sb1", "exe"}, {"host", "add", "sb2", "exe", "sb2-0a1b2c"}} {
		fleet := &machinesFleet{}
		m := provider.Machine{ID: "sb2-0a1b2c", Name: "sb2-0a1b2c", State: model.MachineRunning, Ours: true}
		c, _ := providerCLI(t, "", fleet, newExeFake(m), newFakeSide())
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
		c.onRestart = holdAsConfigured(t, fleet, fresh.Config())
		if code := c.run(args...); code != 0 {
			t.Errorf("%q: exit %d\n%s%s", args, code, c.stdout.String(), c.stderr.String())
		}
		if err := fresh.Check(); err != nil {
			t.Errorf("%q: the home after it: %v", args, err)
		}
	}
}

// A provider host config.yaml holds, with nothing of attn's there, has
// attn put back by its name alone, as the daemon's why says, through the
// daemon's reach, config.yaml as it was; given its provider and machine
// too, add changes nothing.
func TestHostAddPutsAttnBackOnAMachine(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostOffline, model.MachineRunning, "attn isn't on sb1: attn host add sb1 puts it there")},
		reaches: map[string]provider.Reach{"sb1": {SSH: &provider.SSHReach{Destination: "vm+sb1-0a1b2c@vm.exe.example"}}}, unheld: map[string]bool{"sb1": true}}
	c, path := providerCLI(t, sb1Config, fleet, newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}), newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "add", "sb1", "exe", "sb1-0a1b2c"); code != 0 || c.stdout.String() != "sb1: exe's machine sb1-0a1b2c in config.yaml already; nothing to change\n" ||
		len(c.side.reached) != 0 {
		t.Errorf("by its provider and machine: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("host", "add", "sb1"); code != 0 || !slices.Equal(c.side.reached, []string{"sb1 vm+sb1-0a1b2c@vm.exe.example"}) ||
		!strings.Contains(c.stdout.String(), "sb1: in config.yaml already; restarted the daemon; sb1 connected\n") || readConfigFile(t, path) != sb1Config {
		t.Errorf("by its name: exit %d\n%s%s; reached %q", code, c.stdout.String(), c.stderr.String(), c.side.reached)
	}
}

// flakyList is exe whose lists fail as fails says, by each list's number
// from 1.
type flakyList struct {
	exeFake
	mu    sync.Mutex
	n     int
	fails map[int]error
}

func (f *flakyList) List(ctx context.Context) ([]provider.Machine, error) {
	f.mu.Lock()
	f.n++
	err := f.fails[f.n]
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.exeFake.List(ctx)
}

// attn host new's wait for its machine to run asks again after a rate
// limit, at its retry-after, and after a failure worth asking again, the
// wait doubling; any other failure ends it, the machine kept.
func TestHostNewWaitsOutALimit(t *testing.T) {
	limit := &provider.Error{Type: provider.Limit, Why: "429 too many", RetryAfter: 30 * time.Second}
	transient := &provider.Error{Type: provider.Transient, Why: "exe.dev unreachable"}
	fleet := &machinesFleet{}
	exe := &flakyList{exeFake: newExeFake(), fails: map[int]error{2: limit, 3: transient}}
	c, path := providerCLI(t, "", fleet, exe, newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "new", "sb1", "exe"); code != 0 || !slices.Contains(c.paused, 30*time.Second) || !slices.Contains(c.paused, time.Minute) {
		t.Errorf("a limit, then a transient failure: exit %d, paused %v\n%s%s", code, c.paused, c.stdout.String(), c.stderr.String())
	}

	exe = &flakyList{exeFake: newExeFake(), fails: map[int]error{2: &provider.Error{Type: provider.NeedsYou, Why: "ssh exe.dev refuses attn's login"}}}
	c, path = providerCLI(t, "", &machinesFleet{}, exe, newFakeSide())
	if code := c.run("host", "new", "sb1", "exe"); code == 0 || !strings.Contains(c.stderr.String(), "ssh exe.dev refuses attn's login; exe's machine sb1-") ||
		len(c.paused) != 0 || readConfigFile(t, path) != "" {
		t.Errorf("one that needs you: exit %d, paused %v, %s", code, c.paused, c.stderr.String())
	}
}

// holdAsConfigured is a restart of a daemon that holds every host
// config.yaml at path names, each connected, its machine running.
func holdAsConfigured(t *testing.T, fleet *machinesFleet, path string) func() {
	return func() {
		_, file, err := configIn(home.Home{Path: filepath.Dir(path)})
		if err != nil {
			t.Error(err)
		}
		for _, h := range file.Hosts {
			fleet.set(model.Host{Name: h.Name, Kind: model.HostKindSSH, State: model.HostConnected, Provider: h.Provider, Machine: h.Machine,
				MachineState: model.MachineRunning})
		}
	}
}

// sb1Config is config.yaml holding sb1, exe's machine sb1-0a1b2c.
const sb1Config = "hosts:\n  sb1:\n    provider: exe\n    machine: sb1-0a1b2c\n  box:\n    ssh: dev@box\n"

// sb1Host is sb1 as the daemon holds it, conn its connection, its machine
// in machine.
func sb1Host(conn model.HostState, machine model.MachineState, why string) model.Host {
	return model.Host{Name: "sb1", Kind: model.HostKindSSH, State: conn, Since: cliNow, Why: why, Provider: "exe", Machine: "sb1-0a1b2c",
		MachineState: machine, MachineSince: cliNow, Location: "sb1-0a1b2c (lon)", Ours: true}
}

// attn host start and pause call exe under the host's lock, have the
// daemon list it and wait for the host to stand as asked, saying where it
// stands; a pause says so once its provider took it; stop, which exe lacks, is refused in its words; an ssh: host is no
// provider's.
func TestHostLifecycle(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostConnected, model.MachineRunning, "")}}
	exe := newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true})
	c, _ := providerCLI(t, sb1Config, fleet, exe, newFakeSide())
	fleet.looked = func(string) {
		fleet.set(sb1Host(model.HostOffline, model.MachineAsleep, "sb1 is asleep since 12:00: attn host start sb1 wakes it"))
	}
	since := cliNow.Local().Format("15:04")
	if code := c.run("host", "pause", "sb1"); code != 0 ||
		c.stdout.String() != "sb1: paused; attn host start sb1 goes on with it\nsb1: asleep since "+since+", as exe says\n" {
		t.Errorf("pause: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	fleet.looked = func(string) { fleet.set(sb1Host(model.HostConnected, model.MachineRunning, "")) }
	if code := c.run("host", "start", "sb1"); code != 0 ||
		c.stdout.String() != "sb1: starting; attn connects once it runs\nsb1: running; connected\n" {
		t.Errorf("start: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if asked := exe.Asked(); !slices.Contains(asked, provider.VerbPause) || !slices.Contains(asked, provider.VerbStart) {
		t.Errorf("asked %q", asked)
	}
	if code := c.run("host", "stop", "sb1"); code == 0 || c.stderr.String() != "attn: exe can't stop a machine: attn host pause keeps its memory\n" {
		t.Errorf("stop: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("host", "start", "box"); code == 0 || !strings.Contains(c.stderr.String(), "box is reached as config.yaml's ssh: or exec: says, not a provider's machine") {
		t.Errorf("an ssh: host: exit %d, %s", code, c.stderr.String())
	}
	exe.Set([]provider.Machine{{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}},
		map[provider.Verb]providertest.Fault{provider.VerbPause: {Err: &provider.Error{Type: provider.Transient, Why: "exe.dev unreachable"}}})
	if code := c.run("host", "pause", "sb1"); code == 0 || c.stdout.String() != "" ||
		c.stderr.String() != "attn: sb1: exe didn't pause its machine sb1-0a1b2c: exe.dev unreachable\n" {
		t.Errorf("a pause that fails: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	exe.Set([]provider.Machine{{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}}, nil)

	fleet.looked = nil
	fleet.set(sb1Host(model.HostOffline, model.MachineStarting, "sb1 is starting"))
	paused := len(c.paused)
	if code := c.run("host", "start", "sb1"); code != 1 ||
		c.stdout.String() != "sb1: starting; attn connects once it runs\nsb1: starting since "+since+", as exe says\n" || len(c.paused) <= paused {
		t.Errorf("a start that doesn't stand: exit %d, %s%s", code, c.stdout.String(), c.stderr.String())
	}

	h, err := home.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := hostinstall.Lock(t.Context(), h.SSHDir(), "sb1")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	before := len(exe.Asked())
	if code := c.runIn(ctx, "host", "start", "sb1"); code == 0 || !strings.Contains(c.stdout.String(), "sb1: waiting while attn changes it already") ||
		slices.Contains(exe.Asked()[before:], provider.VerbStart) {
		t.Errorf("under another's lock: exit %d, %s%s; asked %q", code, c.stdout.String(), c.stderr.String(), exe.Asked()[before:])
	}
}

// A pause says how many agents it froze mid-turn on the host, none where
// none was, and that it may have where the agents can't be read.
func TestPausedWords(t *testing.T) {
	agents := []model.Agent{{Host: "sb1", State: model.StateRunning}, {Host: "sb1", State: model.StateRunning}, {Host: "sb1", State: model.StateWaiting},
		{Host: "box", State: model.StateRunning}}
	for _, r := range []struct {
		host  string
		known bool
		says  string
	}{
		{"sb1", true, "paused, freezing 2 agents mid-turn; attn host start sb1 goes on with them"},
		{"sb2", true, "paused; attn host start sb2 goes on with it"},
		{"sb1", false, "paused, freezing its agents mid-turn; attn host start sb1 goes on with them"},
	} {
		if got := pausedWords(r.host, agents, r.known); got != r.says {
			t.Errorf("%s, known %v: %q, want %q", r.host, r.known, got, r.says)
		}
	}
}

// attn host destroy asks first, refuses a machine attn didn't make unless
// --force, then destroys it, takes the host out of config.yaml and
// restarts the daemon; one cut off before that restart does it when run
// again, its machine gone. Only agents attn started, still running, are
// ended first.
func TestHostDestroy(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostConnected, model.MachineRunning, "")}}
	exe := newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true})
	c, path := providerCLI(t, sb1Config, fleet, exe, newFakeSide())
	if code := c.run("host", "destroy", "sb1"); code == 0 || !strings.Contains(c.stderr.String(), "attn host destroy asks first") ||
		slices.Contains(exe.Asked(), provider.VerbDestroy) {
		t.Errorf("no terminal: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "destroy", "sb1", "--yes"); code != 0 || !slices.Contains(exe.Asked(), provider.VerbDestroy) || c.made[len(c.made)-1] == "" ||
		readConfigFile(t, path) != "hosts:\n  box:\n    ssh: dev@box\n" || c.restarts != 1 ||
		c.stdout.String() != "sb1: out of config.yaml; restarted the daemon; exe's machine sb1-0a1b2c destroyed\n" {
		t.Errorf("destroy: exit %d\n%s%s\n%s", code, c.stdout.String(), c.stderr.String(), readConfigFile(t, path))
	}
	// The daemon still holds the host, config.yaml no more. With the machine
	// listed all the same, it was taken out by hand and nothing is destroyed;
	// with it gone, a destroy was cut off there, and is finished.
	asked := len(exe.Asked())
	if code := c.run("host", "destroy", "sb1", "--yes", "--end", "--force"); code == 0 || c.restarts != 1 || slices.Contains(exe.Asked()[asked:], provider.VerbDestroy) ||
		c.stderr.String() != "attn: config.yaml names no host sb1, so exe's machine sb1-0a1b2c isn't destroyed: "+
			"attn daemon restart takes sb1 off attn, and ssh exe.dev rm sb1-0a1b2c removes it\n" {
		t.Errorf("out of config.yaml, its machine there: exit %d, %d restarts\n%s%s", code, c.restarts, c.stdout.String(), c.stderr.String())
	}
	exe.Set(nil, nil)
	if code := c.run("host", "destroy", "sb1", "--yes", "--machine", "sb1-ffffff"); code == 0 || c.restarts != 1 ||
		c.stderr.String() != "attn: sb1 is exe's machine sb1-0a1b2c, not sb1-ffffff: nothing is destroyed\n" {
		t.Errorf("out of config.yaml, another machine asked about: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "destroy", "sb1", "--yes"); code != 0 || c.restarts != 2 || c.stdout.String() != "sb1: out of config.yaml already; restarted the daemon; exe lists no sb1-0a1b2c, gone already or another account's\n" {
		t.Errorf("one cut off, again: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	for _, verb := range []string{"destroy", "remove"} {
		if code := c.run("host", verb, "local", "--yes"); code == 0 || c.restarts != 2 || c.stderr.String() != "attn: local is this machine, which attn always holds\n" {
			t.Errorf("%s local: exit %d, %d restarts, %q", verb, code, c.restarts, c.stderr.String())
		}
	}
	c, _ = providerCLI(t, "hosts:\n  box:\n    ssh: dev@box\n", &machinesFleet{}, exe, newFakeSide())
	if code := c.run("host", "destroy", "sb1", "--yes"); code == 0 || c.stderr.String() != "attn: attn holds no host sb1\n" || c.restarts != 0 {
		t.Errorf("a host attn doesn't hold: exit %d, %q", code, c.stderr.String())
	}

	// --machine destroys that machine or none; a machine gone already is said
	// to be.
	exe = newExeFake()
	c, path = providerCLI(t, sb1Config, fleet, exe, newFakeSide())
	if code := c.run("host", "destroy", "sb1", "--yes", "--machine", "sb1-ffffff"); code == 0 || len(exe.Asked()) != 0 || readConfigFile(t, path) != sb1Config ||
		c.stderr.String() != "attn: sb1 is exe's machine sb1-0a1b2c, not sb1-ffffff: nothing is destroyed\n" {
		t.Errorf("another machine asked about: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "destroy", "sb1", "--yes", "--machine", "sb1-0a1b2c"); code != 0 ||
		c.stdout.String() != "sb1: out of config.yaml; restarted the daemon; exe lists no sb1-0a1b2c, gone already or another account's\n" {
		t.Errorf("a machine gone already: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}

	notOurs := newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning})
	c, path = providerCLI(t, sb1Config, fleet, notOurs, newFakeSide())
	if code := c.run("host", "destroy", "sb1", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), "exe's machine sb1-0a1b2c isn't one attn made") ||
		readConfigFile(t, path) != sb1Config {
		t.Errorf("not attn's: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "destroy", "sb1", "--yes", "--force"); code != 0 || !slices.Contains(notOurs.Asked(), provider.VerbDestroy) {
		t.Errorf("--force: exit %d, %s", code, c.stderr.String())
	}

	agents := model.AgentList{Agents: []model.Agent{
		{ID: "a-1", Host: "sb1", RunID: "sb1/r-000000000001", Activity: model.ActivityRunning},
		{ID: "a-2", Host: "sb1", Activity: model.ActivityRunning},
		{ID: "a-3", Host: "sb1", RunID: "sb1/r-000000000003", Activity: model.ActivityEnded},
		{ID: "a-4", Host: "box", RunID: "box/r-000000000004", Activity: model.ActivityNeedsYou},
	}}
	if live := liveOn(agents, "sb1"); len(live) != 1 || live[0].ID != "a-1" {
		t.Errorf("live on sb1: %+v", live)
	}
}

// daemonOf is the daemon of the test's home.
func daemonOf(t *testing.T) *client.Client {
	t.Helper()
	h, err := home.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	return client.New(h.Socket())
}

// destroyWatch is exe whose Destroy first runs before.
type destroyWatch struct {
	exeFake
	before func()
}

func (d destroyWatch) Destroy(ctx context.Context, id string) error {
	d.before()
	return d.exeFake.Destroy(ctx, id)
}

// listWatch is exe whose List runs after once it has answered.
type listWatch struct {
	exeFake
	after func()
}

func (l listWatch) List(ctx context.Context) ([]provider.Machine, error) {
	defer l.after()
	return l.exeFake.List(ctx)
}

// A host moved to another machine as attn host destroy looked is left
// alone, both its machines too: nobody was asked about the new one.
func TestHostDestroyMovedMeanwhile(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostConnected, model.MachineRunning, "")}}
	moved := strings.Replace(sb1Config, "sb1-0a1b2c", "sb1-ffffff", 1)
	var path string
	exe := listWatch{exeFake: newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}), after: func() {
		if err := os.WriteFile(path, []byte(moved), 0o600); err != nil {
			t.Error(err)
		}
	}}
	c, at := providerCLI(t, sb1Config, fleet, exe, newFakeSide())
	path = at
	if code := c.run("host", "destroy", "sb1", "--yes"); code == 0 || slices.Contains(exe.Asked(), provider.VerbDestroy) || readConfigFile(t, path) != moved || c.restarts != 0 ||
		c.stderr.String() != "attn: sb1 is no longer exe's machine sb1-0a1b2c in config.yaml: nothing is destroyed\n" {
		t.Errorf("moved meanwhile: exit %d, %q; asked %q", code, c.stderr.String(), exe.Asked())
	}
}

// attn host destroy refuses while an agent attn started runs on the host,
// asking nothing of the provider and leaving config.yaml; with --end it
// drops each, ending its Claude, before the machine is destroyed; and an
// end that fails stops it there, the machine and config.yaml kept.
func TestHostDestroyWithAgents(t *testing.T) {
	r := node.Run{Key: node.OnHost("sb1", "pid:7:7"), Host: "sb1", RunID: "sb1/r-000000000007", Terminal: model.TerminalTmux, Harness: "claude", PID: 7,
		Kind: model.KindInteractive, Cwd: "/home/dev/proj", Name: "proj", Activity: model.ActivityRunning, ChangedAt: cliNow.Add(-time.Minute),
		Conversation: node.Conversation{SessionID: "00000000-0000-4000-8000-0000000000b1", Title: "build it"}}
	snap := node.Snapshot{Runs: []node.Run{r}, Health: healthy, Hosts: []node.Host{{Name: "sb1", Answering: true, Harnesses: []string{"claude"}}}}
	id := state.AgentID("sb1", r.Key)
	sb1 := provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning, Ours: true}
	fleet := func() *machinesFleet {
		return &machinesFleet{hosts: []model.Host{sb1Host(model.HostConnected, model.MachineRunning, "")}}
	}

	exe := newExeFake(sb1)
	c, path := providerCLIOn(t, snap, sb1Config, fleet(), exe, newFakeSide())
	if code := c.run("host", "destroy", "sb1", "--yes"); code == 0 || slices.Contains(exe.Asked(), provider.VerbDestroy) || readConfigFile(t, path) != sb1Config ||
		c.stderr.String() != "attn: sb1 runs 1 agent attn started: attn host destroy sb1 --end ends them first, and their transcripts go with the machine\n" {
		t.Errorf("without --end: exit %d, %q; asked %q", code, c.stderr.String(), exe.Asked())
	}

	var at model.Agent
	watched := destroyWatch{exeFake: newExeFake(sb1)}
	watched.before = func() {
		list, err := daemonOf(t).Agents(t.Context())
		if i := slices.IndexFunc(list.Agents, func(a model.Agent) bool { return a.ID == id }); err == nil && i >= 0 {
			at = list.Agents[i]
		}
	}
	c, path = providerCLIOn(t, snap, sb1Config, fleet(), watched, newFakeSide())
	if code := c.run("host", "destroy", "sb1", "--yes", "--end"); code != 0 || !slices.Contains(watched.Asked(), provider.VerbDestroy) ||
		readConfigFile(t, path) != "hosts:\n  box:\n    ssh: dev@box\n" {
		t.Errorf("--end: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if at.State != model.StateDropped {
		t.Errorf("as its machine was destroyed, the agent was %+v", at)
	}

	exe = newExeFake(sb1)
	c, path = providerCLIOn(t, snap, sb1Config, fleet(), exe, newFakeSide())
	// Another action under the key destroy's end takes fails that end.
	if _, err := daemonOf(t).Act(t.Context(), id, model.ActionSeen, model.ActionRequest{}, "destroy:sb1:"+id); err != nil {
		t.Fatal(err)
	}
	if code := c.run("host", "destroy", "sb1", "--yes", "--end"); code == 0 || !strings.Contains(c.stderr.String(), "sb1: ending "+id+":") ||
		slices.Contains(exe.Asked(), provider.VerbDestroy) || readConfigFile(t, path) != sb1Config {
		t.Errorf("an end that fails: exit %d, %q; asked %q", code, c.stderr.String(), exe.Asked())
	}
}

// attn host forget takes only a host whose machine the daemon shows
// missing: its agents end as gone, and it leaves config.yaml.
func TestHostForget(t *testing.T) {
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostOffline, model.MachineAsleep, "")}}
	c, path := providerCLI(t, sb1Config, fleet, newExeFake(), newFakeSide())
	if code := c.run("host", "forget", "sb1", "--yes"); code == 0 || !strings.Contains(c.stderr.String(), "sb1's machine is asleep, not missing") ||
		readConfigFile(t, path) != sb1Config {
		t.Errorf("asleep: exit %d, %s", code, c.stderr.String())
	}
	fleet.set(sb1Host(model.HostOffline, model.MachineMissing, "exe lists no sb1 since 12:00: attn host forget sb1 once it's gone"))
	if code := c.run("host", "forget", "sb1"); code == 0 || !strings.Contains(c.stderr.String(), "attn host forget asks first") {
		t.Errorf("no terminal: exit %d, %s", code, c.stderr.String())
	}
	if code := c.run("host", "forget", "sb1", "--yes"); code != 0 || readConfigFile(t, path) != "hosts:\n  box:\n    ssh: dev@box\n" ||
		c.stdout.String() != "sb1: out of config.yaml; restarted the daemon; ended 0 agents as gone\n" {
		t.Errorf("missing: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
}

// No ssh of the CLI's reaches a provider host whose machine isn't
// running: Enter, attn host signin, attn shell, attn doctor --host and
// attn host remove each refuse it with its why, as the daemon gives it,
// or, the daemon down, as its provider's own list does; remove --forget
// takes it off this Mac alone.
func TestNoSSHToASleepingMachine(t *testing.T) {
	why := "sb1 is asleep since 12:00: attn host start sb1 wakes it"
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostOffline, model.MachineAsleep, why)}}
	side := newFakeSide()
	c, _ := providerCLI(t, sb1Config, fleet, newExeFake(), side)
	c.term = true
	for _, cmd := range []struct {
		args []string
		says string
	}{
		{[]string{"attach", "sb1/r-0123456789ab"}, "attn: r-0123456789ab runs on sb1: " + why + "\n"},
		{[]string{"host", "signin", "sb1"}, "attn: sb1: " + why + "\n"},
		{[]string{"host", "login", "sb1"}, "attn: sb1: " + why + "\n"},
	} {
		if code := c.run(cmd.args...); code == 0 || c.stderr.String() != cmd.says {
			t.Errorf("attn %q: exit %d, %q; want %q", cmd.args, code, c.stderr.String(), cmd.says)
		}
	}
	if err := c.deps().remoteShell(t.Context(), model.Agent{ID: "a-0123456789ab", Host: "sb1", Cwd: "/home/dev/proj"}); err == nil ||
		err.Error() != "a-0123456789ab runs on sb1, in /home/dev/proj: "+why {
		t.Errorf("attn shell: %v", err)
	}
	if code := c.run("doctor", "--host", "sb1"); code != exitFailure || !strings.Contains(c.stdout.String(), "! provider    exe's machine sb1-0a1b2c, asleep since") ||
		!strings.Contains(c.stdout.String(), "attn doesn't reach sb1 to ask its doctor: "+why) {
		t.Errorf("attn doctor --host sb1: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("host", "remove", "sb1", "--yes"); code == 0 || c.stderr.String() != "attn: sb1: "+why+": attn host remove sb1 --forget takes it out of config.yaml alone\n" {
		t.Errorf("attn host remove: exit %d, %q", code, c.stderr.String())
	}
	if len(c.execs) != 0 || len(side.reached) != 0 {
		t.Errorf("ran %+v, reached %q", c.execs, side.reached)
	}
	if code := c.run("host", "remove", "sb1", "--forget", "--yes"); code != 0 ||
		c.stdout.String() != "sb1: out of config.yaml; restarted the daemon; whatever attn put on its machine stays\n" || len(side.reached) != 0 {
		t.Errorf("attn host remove --forget: exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}

	down := &testCLI{t: t, providers: provider.Registry{"exe": newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineAsleep})}}
	h := home.Home{Path: t.TempDir()}
	if err := os.WriteFile(h.Config(), []byte(sb1Config), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := down.deps().hostReach(t.Context(), h, "sb1")
	if asleep, ok := errors.AsType[*notRunningError](err); !ok || asleep.why != "sb1 is asleep: attn host start sb1 wakes it" {
		t.Errorf("the daemon down, asleep: %v", err)
	}
}

// A provider host's reach is the daemon's, its ssh: beside provider:
// included, while the daemon would dial it: an override is refused while
// its provider fails, as the daemon holds it then. The daemon down, it is
// its provider's own.
func TestHostReachOfAProvider(t *testing.T) {
	yaml := "hosts:\n  sb1:\n    provider: exe\n    machine: sb1-0a1b2c\n  box:\n    provider: exe\n    machine: box\n    ssh: dev@box.exe.example\n"
	box := model.Host{Name: "box", State: model.HostConnected, Provider: "exe", Machine: "box", MachineState: model.MachineRunning}
	fleet := &machinesFleet{hosts: []model.Host{sb1Host(model.HostConnected, model.MachineRunning, ""), box},
		reaches: map[string]provider.Reach{"sb1": {SSH: &provider.SSHReach{Destination: "vm+sb1-0a1b2c@vm.exe.example"}},
			"box": {SSH: &provider.SSHReach{Destination: "dev@box.exe.example"}}}}
	c, _ := providerCLI(t, yaml, fleet, newExeFake(), newFakeSide())
	h, err := home.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{"sb1": "vm+sb1-0a1b2c@vm.exe.example", "box": "dev@box.exe.example"} {
		r, err := c.deps().hostReach(t.Context(), h, host)
		if dest, derr := r.destination(); err != nil || derr != nil || dest != want || r.provider != "exe" || r.shown() != "exe's "+r.host.Machine {
			t.Errorf("%s: %+v, %v; want %s", host, r, err, want)
		}
	}
	failing := "exe isn't answering (exe.dev unreachable); attn doesn't dial box until it does"
	box.State, box.Why, box.ProviderFailing = model.HostOffline, failing, "exe.dev unreachable"
	fleet.set(box)
	if _, err := c.deps().hostReach(t.Context(), h, "box"); err == nil || err.Error() != "box: "+failing {
		t.Errorf("an override while its provider fails: %v", err)
	}

	down := &testCLI{t: t, providers: provider.Registry{"exe": newExeFake(provider.Machine{ID: "sb1-0a1b2c", State: model.MachineRunning})}}
	alone := home.Home{Path: t.TempDir()}
	if err := os.WriteFile(alone.Config(), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := down.deps().hostReach(t.Context(), alone, "sb1")
	if dest, derr := r.destination(); err != nil || derr != nil || dest != "sb1-0a1b2c.exe.example" {
		t.Errorf("the daemon down: %+v, %v", r, err)
	}
	if _, err := down.deps().hostReach(t.Context(), alone, "box"); err == nil || !strings.Contains(err.Error(), "exe lists no box") {
		t.Errorf("the daemon down, unlisted: %v", err)
	}
}

// The second host is added while the first waits on a node check. A bad
// node must restore just box, with its original comment, using the same
// daemon for both changes.
func TestLiveHostMoveRollback(t *testing.T) {
	const original = "hosts:\n  box:\n    ssh: dev@box.exe.example  # mine\n"
	const other = "  other:\n    ssh: other.example\n"
	fleet := &machinesFleet{hosts: []model.Host{boxConnected}}
	s := apitest.Start(t, apitest.NewNode(node.Snapshot{Health: healthy}), apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, API: func(o *api.Options) {
		o.Hosts, o.Machines = fleet, fleet
		o.Hold = func(_ context.Context, name string) error {
			if name != "box" {
				return errors.New("wrong host")
			}
			path := filepath.Join(os.Getenv("ATTN_HOME"), "config.yaml")
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(data), "provider: exe") {
				wrong := boxOnExe
				wrong.Node = &model.HostNode{ID: "n-ffffffffffff"}
				fleet.set(wrong)
				return os.WriteFile(path, append(data, other...), 0o600)
			}
			fleet.set(boxConnected)
			return nil
		}
	}})
	t.Setenv("ATTN_HOME", s.Home)
	path := filepath.Join(s.Home, "config.yaml")
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &testCLI{t: t, side: newFakeSide(), providers: provider.Registry{"exe": newExeFake(boxRunning)}}
	if code := c.run("host", "add", "box", "exe", "box", "--force"); code == 0 || !strings.Contains(c.stderr.String(), "box's node isn't") || c.restarts != 0 || fleet.Hosts()[1].Provider != "" {
		t.Fatalf("move: %d, %s, restarts %d", code, c.stderr.String(), c.restarts)
	}
	if got := readConfigFile(t, path); got != original+other {
		t.Fatalf("rollback: %s", got)
	}
}
