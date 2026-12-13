package cmd

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/providertest"
)

// madeFake is a provider whose new machines are as state says, the first
// create calling onCreate, and whose reach is by a command where byCommand
// is set.
type madeFake struct {
	exeFake
	state     model.MachineState
	byCommand bool
	once      *sync.Once
	onCreate  func()
}

func newMadeFake(state model.MachineState, machines ...provider.Machine) madeFake {
	return madeFake{exeFake: newExeFake(machines...), state: state, once: &sync.Once{}, onCreate: func() {}}
}

func (f madeFake) Create(ctx context.Context, spec provider.Spec) (provider.Machine, error) {
	f.once.Do(f.onCreate)
	if err := ctx.Err(); err != nil {
		return provider.Machine{}, err
	}
	m, err := f.exeFake.Create(ctx, spec)
	if err == nil {
		f.become(m.ID, f.state)
		m.State = f.state
	}
	return m, err
}

func (f madeFake) Start(ctx context.Context, id string) error {
	f.become(id, model.MachineRunning)
	return f.Fake.Start(ctx, id)
}

func (f madeFake) Reach(ctx context.Context, id string) (provider.Reach, error) {
	if f.byCommand {
		return provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/opt/fx/dial", id}}}, nil
	}
	return f.exeFake.Reach(ctx, id)
}

// become moves machine id, or every one for "", to state.
func (f madeFake) become(id string, state model.MachineState) {
	listed, _ := f.List(context.Background())
	for i := range listed {
		if id == "" || listed[i].ID == id {
			listed[i].State = state
		}
	}
	f.Set(listed, nil)
}

func creates(f *providertest.Fake) int {
	n := 0
	for _, v := range f.Asked() {
		if v == provider.VerbCreate {
			n++
		}
	}
	return n
}

// attn host new says each long step as it starts: the asking, the wait for
// the machine to run, only while it doesn't, the push and the restart. It
// marks that it makes a machine before it asks for one, and where it can't
// it asks for none.
func TestHostNewSaysEachStep(t *testing.T) {
	fleet := &machinesFleet{}
	exe := newMadeFake(model.MachineStarting)
	c, path := providerCLI(t, "", fleet, exe, newFakeSide())
	h := home.Home{Path: filepath.Dir(path)}
	var marked error
	exe.onCreate = func() { _, marked = os.Stat(h.Made("exe")) }
	c.providers = provider.Registry{"exe": exe}
	c.onRestart = holdAsConfigured(t, fleet, path)
	c.onPause = func() { exe.become("", model.MachineRunning) }
	if code := c.run("host", "new", "sb1", "exe"); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}
	said := regexp.MustCompile(`sb1-[0-9a-f]{6}`).ReplaceAllString(c.stdout.String(), "sb1-<hex>")
	if !strings.HasPrefix(said, "sb1: asking exe for a machine, sb1-<hex>\n"+
		"sb1: exe made sb1-<hex> (lon), attn's\n"+
		"sb1: waiting for sb1-<hex> to run\n"+
		"sb1: Linux x86_64 (bash); nothing of attn's there yet\n"+
		"sb1: pushing attn dev (none) for linux/amd64\n") ||
		!strings.Contains(said, "\nsb1: holding it: restarting the daemon\nsb1: added to config.yaml; restarted the daemon; sb1 connected\n") {
		t.Errorf("said:\n%s", said)
	}
	if marked != nil {
		t.Errorf("no mark as it asked exe: %v", marked)
	}

	unmarked := newMadeFake(model.MachineRunning)
	c, path = providerCLI(t, "", &machinesFleet{}, unmarked, newFakeSide())
	if err := os.WriteFile(home.Home{Path: filepath.Dir(path)}.MadeDir(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := c.run("host", "new", "sb1", "exe"); code == 0 || creates(unmarked.Fake) != 0 ||
		!strings.HasPrefix(c.stderr.String(), "attn: sb1: nothing is made, as attn couldn't note it would be, to find it again: ") {
		t.Errorf("where it can't be marked: exit %d, %s; asked %q", code, c.stderr.String(), unmarked.Asked())
	}
}

// Cut off by ctrl+c, attn host new says on stdout what it leaves, and how
// to go on, and exits 130: once its machine is made, that it is kept; while
// it is being made, that it may be. It says so once, and before it takes
// away what it made there, which a stalled connection holds up.
func TestHostNewCutOff(t *testing.T) {
	const kept = "sb1: cut off; exe's machine sb1-<hex> is kept, attn's: attn host new sb1 exe again goes on with it, or ssh exe.dev rm sb1-<hex> removes it\n"
	hex := regexp.MustCompile(`sb1-[0-9a-f]{6}`)
	var atRemoval string
	for _, r := range []struct {
		name string
		cut  func(c *testCLI, exe *madeFake, cancel func())
		says string
	}{
		{"after the create", func(c *testCLI, _ *madeFake, cancel func()) { c.onPause = cancel },
			"sb1: waiting for sb1-<hex> to run\n" + kept},
		{"during the install", func(c *testCLI, exe *madeFake, cancel func()) {
			exe.state = model.MachineRunning
			c.side.onInstall, c.side.onRemove = cancel, func() { atRemoval = hex.ReplaceAllString(c.stdout.String(), "sb1-<hex>") }
		}, "sb1: checked (sha256 " + vmHash[:16] + "…), in place at ~/.attn/builds/" + vmHash[:16] + "\n" + kept},
		{"during the create", func(_ *testCLI, exe *madeFake, cancel func()) { exe.onCreate = cancel },
			"sb1: asking exe for a machine, sb1-<hex>\n" +
				"sb1: cut off while exe made sb1-<hex>: if it was made, it is attn's, and attn host new sb1 exe again goes on with it\n"},
	} {
		exe := newMadeFake(model.MachineStarting)
		c, path := providerCLI(t, "", &machinesFleet{}, exe, newFakeSide())
		ctx, cancel := context.WithCancel(t.Context())
		r.cut(c, &exe, cancel)
		c.providers = provider.Registry{"exe": exe}
		code := c.runIn(ctx, "host", "new", "sb1", "exe")
		cancel()
		said := hex.ReplaceAllString(c.stdout.String(), "sb1-<hex>")
		if code != 130 || !strings.HasSuffix(said, r.says) || c.stderr.String() != "" || readConfigFile(t, path) != "" {
			t.Errorf("%s: exit %d\n%s\nstderr %q", r.name, code, said, c.stderr.String())
		}
	}
	if !strings.HasSuffix(atRemoval, kept) {
		t.Errorf("as it began taking away what it made there, it had said:\n%s", atRemoval)
	}
}

// attn host new --machine goes on with that machine, of two made for the
// name too, and makes none where it is gone or another host's: it has the
// daemon look again, and names what makes one.
func TestHostNewGoesOnWithAMachine(t *testing.T) {
	made := func(id string) provider.Machine {
		return provider.Machine{ID: id, Name: id, State: model.MachineRunning, Ours: true}
	}
	fleet := &machinesFleet{}
	two := newMadeFake(model.MachineRunning, made("sb1-0a1b2c"), made("sb1-3d4e5f"))
	c, path := providerCLI(t, "", fleet, two, newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "new", "sb1", "exe", "--machine", "sb1-3d4e5f"); code != 0 || creates(two.Fake) != 0 || !strings.Contains(readConfigFile(t, path), "machine: sb1-3d4e5f\n") {
		t.Errorf("exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}

	const others = "hosts:\n  old:\n    provider: exe\n    machine: sb1-0a1b2c\n"
	for name, yaml := range map[string]string{"gone": "", "another host's": others} {
		exe := newMadeFake(model.MachineRunning)
		if yaml != "" {
			exe = newMadeFake(model.MachineRunning, made("sb1-0a1b2c"))
		}
		c, path := providerCLI(t, yaml, &machinesFleet{}, exe, newFakeSide())
		code := c.run("host", "new", "sb1", "exe", "--machine", "sb1-0a1b2c")
		if code != 1 || creates(exe.Fake) != 0 || readConfigFile(t, path) != yaml ||
			c.stderr.String() != "attn: sb1: exe's machine sb1-0a1b2c is gone, or another host's, so nothing is made: attn host new sb1 exe makes a new one\n" {
			t.Errorf("%s: exit %d, %s; asked %q", name, code, c.stderr.String(), exe.Asked())
		}
		if _, err := os.Stat(home.Home{Path: filepath.Dir(path)}.Made("exe")); err != nil {
			t.Errorf("%s: no mark for the daemon to look again: %v", name, err)
		}
	}

	if code := c.run("host", "new", "sb1", "exe", "--machine", "sb1-0a1b2c", "--option", "standalone=true"); code != exitUsage {
		t.Errorf("with an option: exit %d, %s", code, c.stderr.String())
	}
}

// Two attn host new at once count and make under the provider's lock: with
// two machines made, one makes the third while the other says it waits,
// and is then refused.
func TestHostNewsAtOnce(t *testing.T) {
	ours := func(id string) provider.Machine {
		return provider.Machine{ID: id, Name: id, State: model.MachineRunning, Ours: true}
	}
	fleet := &machinesFleet{}
	exe := newMadeFake(model.MachineRunning, ours("a-0a1b2c"), ours("b-0a1b2c"))
	asked, goOn := make(chan struct{}), make(chan struct{})
	exe.onCreate = func() { close(asked); <-goOn }
	first, path := providerCLI(t, "", fleet, exe, newFakeSide())
	first.onRestart = holdAsConfigured(t, fleet, path)
	second := &testCLI{t: t, side: newFakeSide(), providers: first.providers}
	done := make(chan int, 1)
	go func() { done <- first.run("host", "new", "sb1", "exe") }()
	<-asked
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	said := &firstWrite{wrote: make(chan struct{})}
	refused := make(chan int, 1)
	go func() {
		d := second.deps()
		d.stdout = said
		refused <- run(ctx, newRootCmd(d), []string{"host", "new", "sb2", "exe"}, said, &second.stderr)
	}()
	<-said.wrote
	close(goOn)
	if code := <-done; code != 0 {
		t.Errorf("the first: exit %d\n%s%s", code, first.stdout.String(), first.stderr.String())
	}
	if code := <-refused; code != 1 || said.String() != "sb2: waiting while attn makes another machine at exe\n" ||
		second.stderr.String() != "attn: exe has 3 machines attn made: attn host destroy one first, or remove one no host holds, which attn host list names within a minute\n" {
		t.Errorf("the second: exit %d, said %q, %s", code, said, second.stderr.String())
	}
	if n := creates(exe.Fake); n != 1 {
		t.Errorf("exe was asked for %d machines", n)
	}
}

// firstWrite keeps what is written to it, closing wrote at the first.
type firstWrite struct {
	mu    sync.Mutex
	b     strings.Builder
	once  sync.Once
	wrote chan struct{}
}

func (w *firstWrite) Write(p []byte) (int, error) {
	defer w.once.Do(func() { close(w.wrote) })
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *firstWrite) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// A machine its provider reaches by a command is held as it is, with
// nothing put there: no probe, push, hooks or doctor; --hooks says who
// puts them in. attn host add of such a machine does the same.
func TestHostNewReachedByACommand(t *testing.T) {
	for _, args := range [][]string{{"host", "new", "sb1", "exe", "--hooks"}, {"host", "add", "sb1", "exe", "sb1-0a1b2c", "--hooks"}} {
		fleet := &machinesFleet{}
		exe := newMadeFake(model.MachineRunning)
		if args[1] == "add" {
			exe = newMadeFake(model.MachineRunning, provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineRunning, Ours: true})
		}
		exe.byCommand = true
		c, path := providerCLI(t, "", fleet, exe, newFakeSide())
		c.onRestart = holdAsConfigured(t, fleet, path)
		code := c.run(args...)
		_, file, err := configIn(home.Home{Path: filepath.Dir(path)})
		if err != nil || len(file.Hosts) != 1 || file.Hosts[0].Provider != "exe" {
			t.Fatalf("%q: exit %d, config.yaml %+v, %v\n%s", args, code, file.Hosts, err, c.stderr.String())
		}
		want := "sb1: exe reaches " + file.Hosts[0].Machine + " by a command, which runs attn's node there: attn puts nothing there\n" +
			"sb1: attn puts no hooks on a machine it reaches by a command: attn install hooks there\n" +
			"sb1: holding it: restarting the daemon\n" +
			"sb1: added to config.yaml; restarted the daemon; sb1 connected\n"
		if code != 0 || !strings.HasSuffix(c.stdout.String(), want) || len(c.side.reached) != 0 || !slices.Equal(c.side.steps, []string{"restart"}) {
			t.Errorf("%q: exit %d\n%s%s; reached %q, steps %q", args, code, c.stdout.String(), c.stderr.String(), c.side.reached, c.side.steps)
		}
	}
}

// A machine made before that went to sleep since is started as it is gone
// on with; one its provider won't start is kept, saying so.
func TestHostNewWakesWhatItGoesOnWith(t *testing.T) {
	asleep := provider.Machine{ID: "sb1-0a1b2c", Name: "sb1-0a1b2c", State: model.MachineAsleep, Ours: true}
	fleet := &machinesFleet{}
	exe := newMadeFake(model.MachineRunning, asleep)
	c, path := providerCLI(t, "", fleet, exe, newFakeSide())
	c.onRestart = holdAsConfigured(t, fleet, path)
	if code := c.run("host", "new", "sb1", "exe"); code != 0 || creates(exe.Fake) != 0 ||
		!strings.HasPrefix(c.stdout.String(), "sb1: exe's machine sb1-0a1b2c, which attn made before and didn't put attn on, goes on\n"+
			"sb1: sb1-0a1b2c is asleep: starting it\nsb1: Linux x86_64 (bash)") {
		t.Errorf("exit %d\n%s%s", code, c.stdout.String(), c.stderr.String())
	}

	stuck := newExeFake()
	stuck.Set([]provider.Machine{asleep}, map[provider.Verb]providertest.Fault{provider.VerbStart: {Err: &provider.Error{Type: provider.Limit, Why: "your plan runs two"}}})
	c, path = providerCLI(t, "", &machinesFleet{}, stuck, newFakeSide())
	if code := c.run("host", "new", "sb1", "exe"); code == 0 || readConfigFile(t, path) != "" ||
		!strings.Contains(c.stderr.String(), "sb1: exe didn't start sb1-0a1b2c: your plan runs two; exe's machine sb1-0a1b2c is kept, attn's: ") {
		t.Errorf("one exe won't start: exit %d, %s", code, c.stderr.String())
	}
}
