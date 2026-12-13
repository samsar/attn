package fakeprov_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/fakeprov"
	"github.com/samsar/attn/internal/provider/providertest"
)

// file is the provider's file: sb1 running, sb2 asleep, each reached by
// its dial argv.
const file = `{"machines":[{"id":"sb1","state":"running","dial":["/opt/test/dial","sb1"]},` +
	`{"id":"sb2","state":"asleep","dial":["/opt/test/dial","sb2"]}]}`

// machinesAt writes file to a new file and returns its path.
func machinesAt(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "machines.json")
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// calls is p as attn calls it.
func calls(p provider.Provider) *provider.Calls {
	return provider.NewCalls(fakeprov.Name, p, slog.New(slog.DiscardHandler))
}

func TestContract(t *testing.T) {
	providertest.Contract(t, fakeprov.New(machinesAt(t)))
}

// It lists the file's machines, as the file says them at each call, and
// reaches each by its dial argv; a machine the file doesn't have is not
// found.
func TestListAndReach(t *testing.T) {
	path := machinesAt(t)
	c := calls(fakeprov.FromEnv([]string{"HOME=/Users/test", fakeprov.Env + "=/elsewhere", fakeprov.Env + "=" + path}))
	ctx := t.Context()
	got, err := c.List(ctx)
	want := []provider.Machine{{ID: "sb1", Name: "sb1", State: model.MachineRunning}, {ID: "sb2", Name: "sb2", State: model.MachineAsleep}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("List = %+v, %v; want %+v", got, err, want)
	}
	r, err := c.Reach(ctx, "sb2", "sb2")
	if err != nil || r.Exec == nil || !slices.Equal(r.Exec.Dial, []string{"/opt/test/dial", "sb2"}) || r.SSH != nil {
		t.Errorf("Reach sb2 = %+v, %v", r, err)
	}
	if _, err := c.Reach(ctx, "sb3", "sb3"); provider.TypeOf(err) != provider.NotFound {
		t.Errorf("Reach of a machine it lacks: %v, want not-found", err)
	}
	if err := os.WriteFile(path, []byte(`{"machines":[{"id":"sb1","state":"stopped","dial":["true"]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := c.List(ctx); err != nil || len(got) != 1 || got[0].State != model.MachineStopped {
		t.Errorf("List after the file changed = %+v, %v; want sb1 stopped", got, err)
	}
}

// Start, pause and stop write the machine's new state into the file, the
// rest of it as it was, so the next List says it; one of a machine it lacks
// is not found, and writes nothing.
func TestTheLifecycleWritesTheFile(t *testing.T) {
	path := machinesAt(t)
	c := calls(fakeprov.New(path))
	ctx := t.Context()
	for _, step := range []struct {
		verb provider.Verb
		do   func() error
		want model.MachineState
	}{
		{provider.VerbPause, func() error { return c.Pause(ctx, "sb1", "sb1") }, model.MachineAsleep},
		{provider.VerbStart, func() error { return c.Start(ctx, "sb1", "sb1") }, model.MachineRunning},
		{provider.VerbStop, func() error { return c.Stop(ctx, "sb1", "sb1") }, model.MachineStopped},
	} {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.verb, err)
		}
		var on struct {
			Machines []struct {
				ID    string             `json:"id"`
				State model.MachineState `json:"state"`
				Dial  []string           `json:"dial"`
			} `json:"machines"`
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &on); err != nil {
			t.Fatalf("%s left %s: %v", step.verb, b, err)
		}
		if len(on.Machines) != 2 || on.Machines[0].State != step.want || on.Machines[1].State != model.MachineAsleep ||
			!slices.Equal(on.Machines[0].Dial, []string{"/opt/test/dial", "sb1"}) {
			t.Errorf("after %s the file says %s; want sb1 %s, the rest as it was", step.verb, b, step.want)
		}
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Pause(ctx, "sb3", "sb3"); provider.TypeOf(err) != provider.NotFound {
		t.Errorf("a pause of a machine it lacks: %v, want not-found", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != string(before) {
		t.Errorf("a pause of a machine it lacks wrote %s (%v)", after, err)
	}
}

// Create adds a machine as the file's new says, attn's, the rest of the
// file as it was; asked again by name it answers the one there, however it
// is by then, and refuses one attn didn't make, or any where the file has
// no new. Destroy takes one out; one gone is done.
func TestCreateAndDestroy(t *testing.T) {
	path := machinesAt(t)
	c := calls(fakeprov.New(path))
	ctx := t.Context()
	if _, err := c.Create(ctx, provider.Spec{Name: "sb3-3fa9c2"}); provider.TypeOf(err) != provider.Refused ||
		!strings.Contains(err.Error(), "the fake provider's file has no new: to make machines from") {
		t.Errorf("a create without new: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != file {
		t.Errorf("a refused create wrote %s (%v)", b, err)
	}
	withNew := strings.TrimSuffix(file, "}") + `,"new":{"state":"starting","dial":["/opt/test/dial","new"]}}`
	if err := os.WriteFile(path, []byte(withNew), 0o600); err != nil {
		t.Fatal(err)
	}
	want := provider.Machine{ID: "sb3-3fa9c2", Name: "sb3-3fa9c2", State: model.MachineStarting, Ours: true}
	if m, err := c.Create(ctx, provider.Spec{Name: "sb3-3fa9c2"}); err != nil || m != want {
		t.Errorf("Create = %+v, %v; want %+v", m, err, want)
	}
	if r, err := c.Reach(ctx, "", "sb3-3fa9c2"); err != nil || r.Exec == nil || !slices.Equal(r.Exec.Dial, []string{"/opt/test/dial", "new"}) {
		t.Errorf("its reach %+v, %v", r, err)
	}
	if err := c.Start(ctx, "", "sb3-3fa9c2"); err != nil {
		t.Fatal(err)
	}
	want.State = model.MachineRunning
	if m, err := c.Create(ctx, provider.Spec{Name: "sb3-3fa9c2"}); err != nil || m != want {
		t.Errorf("a create again = %+v, %v; want %+v", m, err, want)
	}
	if _, err := c.Create(ctx, provider.Spec{Name: "sb1"}); provider.TypeOf(err) != provider.Refused {
		t.Errorf("a create of a machine attn didn't make: %v, want refused", err)
	}
	if ms, err := c.List(ctx); err != nil || len(ms) != 3 || ms[0].Ours || ms[2] != want {
		t.Errorf("List = %+v, %v; want sb1, sb2 and the one made", ms, err)
	}
	for range 2 {
		if err := c.Destroy(ctx, "", "sb3-3fa9c2"); err != nil {
			t.Errorf("Destroy: %v", err)
		}
	}
	if ms, err := c.List(ctx); err != nil || len(ms) != 2 {
		t.Errorf("List after its destroy = %+v, %v", ms, err)
	}
}

// It says a pause keeps a machine's memory and a stop keeps nothing, and
// has no extend.
func TestInfo(t *testing.T) {
	c := calls(fakeprov.New(machinesAt(t)))
	info, err := c.Info(t.Context())
	if err != nil || info.Name != fakeprov.Name || info.Facts.PauseKeeps != "memory" || info.Facts.StopKeeps != "nothing" ||
		!slices.Equal(info.Capabilities, []provider.Verb{provider.VerbCreate, provider.VerbStart, provider.VerbPause, provider.VerbStop, provider.VerbDestroy}) {
		t.Errorf("Info = %+v, %v", info, err)
	}
	if err := c.Extend(t.Context(), "", "sb1", time.Hour); provider.TypeOf(err) != provider.Unsupported {
		t.Errorf("Extend: %v, want unsupported", err)
	}
}

// No file, one that isn't JSON, or none named, is the provider broken, for
// every call that reads or writes it; a start makes no file.
func TestNoFileIsBroken(t *testing.T) {
	missing, notJSON := filepath.Join(t.TempDir(), "machines.json"), filepath.Join(t.TempDir(), "machines.json")
	if err := os.WriteFile(notJSON, []byte("machines: [sb1]"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*fakeprov.Fake{
		"missing":    fakeprov.New(missing),
		"not JSON":   fakeprov.New(notJSON),
		"none named": fakeprov.FromEnv([]string{"HOME=/Users/test"}),
	} {
		c, ctx := calls(p), t.Context()
		if _, err := c.List(ctx); provider.TypeOf(err) != provider.Broken {
			t.Errorf("%s: List: %v, want broken", name, err)
		}
		if _, err := c.Reach(ctx, "sb1", "sb1"); provider.TypeOf(err) != provider.Broken {
			t.Errorf("%s: Reach: %v, want broken", name, err)
		}
		if err := c.Start(ctx, "sb1", "sb1"); provider.TypeOf(err) != provider.Broken {
			t.Errorf("%s: Start: %v, want broken", name, err)
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a start with no file made one: %v", err)
	}
}
