package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// N, and the palette, offer to start an Antigravity here, and on no host, also one
// whose node says it runs it.
func TestAntigravityOfferedHere(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "versions"}})
	m := boardModel(t, f, 120, 32)
	m.hosts = boxWith(model.HostHarness{ID: model.HarnessAntigravity, Name: "Antigravity"})
	if got := m.startHarnesses(model.HostLocal); !slices.Equal(got, []string{model.HarnessClaude, model.HarnessCodex, model.HarnessAntigravity}) {
		t.Errorf("here the picker offers %q", got)
	}
	if got := m.startHarnesses("box"); !slices.Equal(got, []string{model.HarnessClaude}) {
		t.Errorf("on box the picker offers %q", got)
	}
}

// boxWith is a host called box that runs Claude Code and more.
func boxWith(more ...model.HostHarness) []model.Host {
	return []model.Host{{
		Name: "box", Kind: model.HostKindSSH, State: model.HostConnected,
		Harnesses: append([]model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}}, more...),
	}}
}

// Nothing offers to start an agent of a harness attn only watches, here or on a
// host whose node says it runs it.
func TestNothingOffersToStartAWatchedHarness(t *testing.T) {
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = append(slices.Clip(known), model.HarnessWords{ID: "third", Word: "Third", Facts: model.HarnessFacts{Watched: true}})
	f := cardFixture(t)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: "third", Name: "Third"})
	m := boardModel(t, f, 120, 32)
	m.hosts = boxWith(model.HostHarness{ID: "third", Name: "Third"})
	for _, host := range []string{model.HostLocal, "box"} {
		if got := m.startHarnesses(host); slices.Contains(got, "third") {
			t.Errorf("on %s the picker offers %q", host, got)
		}
	}
	for _, row := range paletteRows(press(t, m, ":")) {
		if strings.Contains(row, "Third") || strings.Contains(row, "third") {
			t.Errorf("the palette offers %q", row)
		}
	}
}
