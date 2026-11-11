package harness

import (
	"context"
	"reflect"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/node"
)

// core implements only the core interface.
type core struct{ id string }

func (c core) ID() string   { return c.id }
func (c core) Name() string { return "Core " + c.id }
func (core) Observe(context.Context) (Observation, error) {
	return Observation{}, nil
}
func (core) Launch(node.RunSpec) (Command, error) { return Command{}, nil }
func (core) Matches([]string) bool                { return false }

// ending implements only Ending.
type ending struct{ core }

func (ending) End() (syscall.Signal, time.Duration) { return syscall.SIGTERM, time.Second }

func TestRegistry(t *testing.T) {
	a, b := core{"a"}, ending{core{"b"}}
	r := NewRegistry(a, b)
	if got := r.All(); len(got) != 2 || got[0] != a || got[1] != b {
		t.Errorf("All = %v", got)
	}
	if h, ok := r.Get("b"); !ok || h != b {
		t.Errorf("Get(b) = %v, %v", h, ok)
	}
	if h, ok := r.Get("c"); ok || h != nil {
		t.Errorf("Get(c) = %v, %v; want none", h, ok)
	}
	want := []node.HarnessInfo{{ID: "a", Name: "Core a"}, {ID: "b", Name: "Core b", Capabilities: []string{"end"}}}
	if got := r.Info(); !reflect.DeepEqual(got, want) {
		t.Errorf("Info = %+v, want %+v", got, want)
	}
	// The slice All returns is the caller's to change.
	r.All()[0] = core{"z"}
	if _, ok := r.Get("a"); !ok {
		t.Error("changing what All returned changed the registry")
	}
}

func TestRegistryRefusesWiringMistakes(t *testing.T) {
	for name, hs := range map[string][]Harness{
		"none":       nil,
		"one id two": {core{"a"}, ending{core{"a"}}},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			NewRegistry(hs...)
		})
	}
}
