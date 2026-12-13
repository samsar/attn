// Package fakeprov is a provider for end-to-end tests: its machines are what
// a JSON file says, read at each call, so a test moves a machine between
// states by writing the file:
//
//	{"machines":[{"id":"sb1","state":"running","dial":["ssh","sb1","attn","node","dial-stdio"],"ours":true}],
//	 "new":{"state":"starting","dial":["ssh","new","attn","node","dial-stdio"]}}
//
// attn reaches each machine by running its dial argv, as it does an exec:
// host. Start, pause and stop write the machine's new state into the file,
// create adds one as new says, where the file has it, and destroy takes one
// out, so attn host pause and attn host new work against it; the provider
// runs no process and keeps nothing in memory. Only a build with the
// attnfake tag has it, as the built-in provider named fake
// (internal/provider/builtins).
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
	Capabilities: []provider.Verb{provider.VerbCreate, provider.VerbStart, provider.VerbPause, provider.VerbStop, provider.VerbDestroy},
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

// machines is the file. New is what a machine it makes is like; without it,
// it makes none.
type machines struct {
	Machines []machine `json:"machines"`
	New      *made     `json:"new,omitempty"`
}

// machine is one machine in the file: its id, its state, the argv that
// reaches attn node dial-stdio on it, and whether this attn made it.
type machine struct {
	ID    string             `json:"id"`
	State model.MachineState `json:"state"`
	Dial  []string           `json:"dial"`
	Ours  bool               `json:"ours,omitempty"`
}

// made is a new machine's state and dial argv.
type made struct {
	State model.MachineState `json:"state"`
	Dial  []string           `json:"dial"`
}

// said is m as the provider answers it, named by its id.
func (m machine) said() provider.Machine {
	return provider.Machine{ID: m.ID, Name: m.ID, State: m.State, Ours: m.Ours}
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
		out = append(out, m.said())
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

// Create adds a machine named spec.Name as the file's new says, and returns
// one of that name this attn made already as it is.
func (f *Fake) Create(_ context.Context, spec provider.Spec) (provider.Machine, error) {
	var out provider.Machine
	err := f.edit(func(ms *machines) error {
		if i, err := ms.find(spec.Name); err == nil {
			if out = ms.Machines[i].said(); !out.Ours {
				return &provider.Error{Type: provider.Refused, Why: "the fake provider has a machine " + spec.Name + " that attn didn't make"}
			}
			return nil
		}
		if ms.New == nil {
			return &provider.Error{Type: provider.Refused, Why: "the fake provider's file has no new: to make machines from"}
		}
		m := machine{ID: spec.Name, State: ms.New.State, Dial: ms.New.Dial, Ours: true}
		ms.Machines, out = append(ms.Machines, m), m.said()
		return nil
	})
	return out, err
}

// Destroy takes machine id out of the file; one it lacks is done.
func (f *Fake) Destroy(_ context.Context, id string) error {
	return f.edit(func(ms *machines) error {
		ms.Machines = slices.DeleteFunc(ms.Machines, func(m machine) bool { return m.ID == id })
		return nil
	})
}

// Extend isn't among its capabilities, so attn never asks it
// (provider.Calls).
func (*Fake) Extend(context.Context, string, time.Duration) error {
	return &provider.Error{Type: provider.Unsupported, Why: "the fake provider has no " + string(provider.VerbExtend)}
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

// set writes state as machine id's into the file.
func (f *Fake) set(id string, state model.MachineState) error {
	return f.edit(func(ms *machines) error {
		i, err := ms.find(id)
		if err != nil {
			return err
		}
		ms.Machines[i].State = state
		return nil
	})
}

// edit writes change's change into the file, atomically and only over the
// file it read, so a test's write meanwhile is never lost.
func (f *Fake) edit(change func(*machines) error) error {
	if f.path == "" {
		return noFile()
	}
	_, err := safefile.Edit(f.path, 0o600, func(file safefile.File) ([]byte, error) {
		ms, err := f.parse(file)
		if err != nil {
			return nil, err
		}
		if err := change(&ms); err != nil {
			return nil, err
		}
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
