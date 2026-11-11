package harness

import (
	"fmt"
	"slices"

	"github.com/samsar/attn/internal/node"
)

// Registry holds a node's harnesses by id.
type Registry struct {
	harnesses []Harness
}

// NewRegistry returns a registry of hs, in order. It panics when hs is
// empty or repeats an id: registries are wired in code, so either is a bug.
func NewRegistry(hs ...Harness) *Registry {
	if len(hs) == 0 {
		panic("harness: a registry without a harness")
	}
	for i, h := range hs {
		if slices.ContainsFunc(hs[:i], func(o Harness) bool { return o.ID() == h.ID() }) {
			panic(fmt.Sprintf("harness: two harnesses named %q", h.ID()))
		}
	}
	return &Registry{harnesses: slices.Clone(hs)}
}

// All returns the harnesses in order, as a copy.
func (r *Registry) All() []Harness { return slices.Clone(r.harnesses) }

func (r *Registry) Get(id string) (Harness, bool) {
	i := slices.IndexFunc(r.harnesses, func(h Harness) bool { return h.ID() == id })
	if i < 0 {
		return nil, false
	}
	return r.harnesses[i], true
}

// Info lists the harnesses as a node's handshake does.
func (r *Registry) Info() []node.HarnessInfo {
	out := make([]node.HarnessInfo, 0, len(r.harnesses))
	for _, h := range r.harnesses {
		out = append(out, node.HarnessInfo{ID: h.ID(), Name: h.Name(), Capabilities: Capabilities(h)})
	}
	return out
}
