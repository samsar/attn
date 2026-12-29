package daemon

import (
	"log/slog"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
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

// What was said is indexed of the harness attn can read it of, and of none on a
// node that has none.
func TestNewSearch(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	h := home.Home{Path: t.TempDir()}
	ks := config.Load(h.Config(), nil, log, time.Now)
	read := registryNode{harnesses: harness.NewRegistry(claude.New(claude.Config{ConfigDir: t.TempDir(), Log: log}))}
	if newSearch(h, read, true, nil, &state.State{}, ks, nil, nil, nil, log) == nil {
		t.Error("no index of Claude's conversations")
	}
	both := registryNode{harnesses: harness.NewRegistry(
		claude.New(claude.Config{ConfigDir: t.TempDir(), Log: log}), antigravity.New(antigravity.Config{Bin: "/nowhere/agy", Home: t.TempDir(), OnHost: true, Log: log}),
	)}
	if ix := newSearch(h, both, true, nil, &state.State{}, ks, nil, nil, nil, log); ix == nil || !slices.Equal(ix.Status().Harnesses, []string{claude.ID, antigravity.ID}) {
		t.Error("no index of Claude's and Antigravity's")
	}
	mute := registryNode{harnesses: harness.NewRegistry(struct{ harness.Harness }{claude.New(claude.Config{ConfigDir: t.TempDir(), Log: log})})}
	if newSearch(h, mute, true, nil, &state.State{}, ks, nil, nil, nil, log) != nil {
		t.Error("an index of a harness that gives no conversations")
	}
}
