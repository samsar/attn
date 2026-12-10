// Package fakeprov is a provider for end-to-end tests: its machines are what
// a JSON file says, read at each call, so a test moves a machine between
// states by writing the file:
//
//	{"machines":[{"id":"sb1","state":"running","dial":["ssh","sb1","attn","node","dial-stdio"]}]}
//
// attn reaches each machine by running its dial argv, as it does an exec:
// host. Start, pause and stop write the machine's new state into the file,
// so attn host pause works against it; the provider runs no process and
// keeps nothing in memory. Only a build with the attnfake tag has it, as
// the built-in provider named fake (internal/provider/builtins).
package fakeprov

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/safefile"
)

// Env is the variable that names the file, in the environment the provider
// is made with.
const Env = "ATTN_FAKE_PROVIDER"

// Name is the provider's name, as config.yaml's provider: gives it.
const Name = "fake"

// info is what the provider says of itself: a pause keeps a machine's
// memory, as exe.dev's does, and a stop keeps nothing.
var info = provider.Info{
	Name:         Name,
	Capabilities: []provider.Verb{provider.VerbStart, provider.VerbPause, provider.VerbStop},
	Facts:        provider.Facts{PauseKeeps: "memory", StopKeeps: "nothing"},
}

// Fake is the provider whose machines the file at its path holds.
type Fake struct{ path string }

// New is the provider whose machines the file at path holds.
func New(path string) *Fake { return &Fake{path: path} }

// FromEnv is the provider whose file env names (Env), the last setting
// winning as it does for a process; a provider of no file, if none does,
// whose every call fails.
func FromEnv(env []string) *Fake {
	var path string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, Env+"="); ok {
			path = v
		}
	}
	return New(path)
}

// machines is the file.
type machines struct {
	Machines []machine `json:"machines"`
}

// machine is one machine in the file: its id, its state, and the argv that
// reaches attn node dial-stdio on it.
type machine struct {
	ID    string             `json:"id"`
	State model.MachineState `json:"state"`
	Dial  []string           `json:"dial"`
}

func (*Fake) Info(context.Context) (provider.Info, error) { return info, nil }

// List is the file's machines, each named by its id.
func (f *Fake) List(context.Context) ([]provider.Machine, error) {
	ms, err := f.read()
	if err != nil {
		return nil, err
	}
	out := make([]provider.Machine, 0, len(ms.Machines))
	for _, m := range ms.Machines {
		out = append(out, provider.Machine{ID: m.ID, Name: m.ID, State: m.State})
	}
	return out, nil
}

// Reach is machine id's dial argv, as an exec: host's.
func (f *Fake) Reach(_ context.Context, id string) (provider.Reach, error) {
	ms, err := f.read()
	if err != nil {
		return provider.Reach{}, err
	}
	i, err := ms.find(id)
	if err != nil {
		return provider.Reach{}, err
	}
	return provider.Reach{Exec: &provider.ExecReach{Dial: slices.Clone(ms.Machines[i].Dial)}}, nil
}

func (f *Fake) Start(_ context.Context, id string) error { return f.set(id, model.MachineRunning) }
func (f *Fake) Pause(_ context.Context, id string) error { return f.set(id, model.MachineAsleep) }
func (f *Fake) Stop(_ context.Context, id string) error  { return f.set(id, model.MachineStopped) }

// Create, Destroy and Extend aren't among its capabilities, so attn never
// asks them (provider.Calls).
func (*Fake) Create(context.Context, provider.Spec) (provider.Machine, error) {
	return provider.Machine{}, unsupported(provider.VerbCreate)
}

func (*Fake) Destroy(context.Context, string) error { return unsupported(provider.VerbDestroy) }

func (*Fake) Extend(context.Context, string, time.Duration) error {
	return unsupported(provider.VerbExtend)
}

// read is the file as it is now. No file, or one unreadable or not of its
// shape, is the provider broken.
func (f *Fake) read() (machines, error) {
	if f.path == "" {
		return machines{}, noFile()
	}
	file, err := safefile.Read(f.path, 0)
	if err != nil {
		return machines{}, &provider.Error{Type: provider.Broken, Why: "can't read its machines: " + err.Error()}
	}
	return f.parse(file)
}

// set writes state as machine id's into the file, atomically and only over
// the file it read, so a test's write meanwhile is never lost.
func (f *Fake) set(id string, state model.MachineState) error {
	if f.path == "" {
		return noFile()
	}
	_, err := safefile.Edit(f.path, 0o600, func(file safefile.File) ([]byte, error) {
		ms, err := f.parse(file)
		if err != nil {
			return nil, err
		}
		i, err := ms.find(id)
		if err != nil {
			return nil, err
		}
		ms.Machines[i].State = state
		return json.Marshal(ms)
	}, nil)
	return err
}

// parse reads file as the provider's machines.
func (f *Fake) parse(file safefile.File) (machines, error) {
	if !file.Exists {
		return machines{}, &provider.Error{Type: provider.Broken, Why: "no file of its machines at " + f.path}
	}
	var ms machines
	if err := json.Unmarshal(file.Data, &ms); err != nil {
		return machines{}, &provider.Error{Type: provider.Broken, Why: "its machines aren't JSON it reads: " + err.Error()}
	}
	return ms, nil
}

// find is the index of machine id, or not-found.
func (ms machines) find(id string) (int, error) {
	i := slices.IndexFunc(ms.Machines, func(m machine) bool { return m.ID == id })
	if i < 0 {
		return 0, &provider.Error{Type: provider.NotFound, Why: fmt.Sprintf("the fake provider has no machine %q", id)}
	}
	return i, nil
}

// noFile is every call's answer from a provider of no file.
func noFile() error { return &provider.Error{Type: provider.Broken, Why: Env + " names no file"} }

func unsupported(v provider.Verb) error {
	return &provider.Error{Type: provider.Unsupported, Why: "the fake provider has no " + string(v)}
}
