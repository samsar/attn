package daemon

import (
	"log/slog"
	"maps"
	"slices"
	"testing"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
)

// registryNode is a local node as tokenHarnesses sees it: its harnesses.
type registryNode struct {
	node.Node
	harnesses *harness.Registry
}

func (n registryNode) Harnesses() *harness.Registry { return n.harnesses }

// The token reader reads only harnesses that record tokens: Claude's,
// never OpenCode's, whose sessions aren't Claude transcripts.
func TestTokenHarnesses(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	n := registryNode{harnesses: harness.NewRegistry(
		claude.New(claude.Config{ConfigDir: t.TempDir(), Log: log}),
		opencode.New(opencode.Config{Log: log}),
	)}
	if got := slices.Sorted(maps.Keys(tokenHarnesses(n))); !slices.Equal(got, []string{"claude"}) {
		t.Errorf("the token reader's harnesses %v, want Claude's alone", got)
	}
}
