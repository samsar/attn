package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// Nothing offers to start an Antigravity, here or on a host whose node says it
// runs it: attn only watches it.
func TestNothingOffersToStartAntigravity(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "versions"}})
	m := boardModel(t, f, 120, 32)
	m.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected,
		Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}, {ID: model.HarnessAntigravity, Name: "Antigravity"}}}}
	if got := m.startHarnesses(model.HostLocal); !slices.Equal(got, []string{model.HarnessClaude, model.HarnessCodex}) {
		t.Errorf("here the picker offers %q", got)
	}
	if got := m.startHarnesses("box"); !slices.Equal(got, []string{model.HarnessClaude}) {
		t.Errorf("on box the picker offers %q", got)
	}
	for _, row := range paletteRows(press(t, m, ":")) {
		if strings.Contains(row, "ntigravity") {
			t.Errorf("the palette offers %q", row)
		}
	}
}

// N offers a harness that attn has on this Mac alone here, and on no host, also one
// whose node says it runs it.
func TestAHarnessOfThisMacAloneOfferedHere(t *testing.T) {
	known := model.Harnesses
	t.Cleanup(func() { model.Harnesses = known })
	model.Harnesses = append(slices.Clip(known), model.HarnessWords{ID: "third", Word: "Third", Facts: model.HarnessFacts{LocalOnly: true}})
	f := cardFixture(t)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: "third", Name: "Third"})
	m := boardModel(t, f, 120, 32)
	m.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected,
		Harnesses: []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code"}, {ID: "third", Name: "Third"}}}}
	here, onBox := m.startHarnesses(model.HostLocal), m.startHarnesses("box")
	if !slices.Contains(here, "third") || !slices.Equal(onBox, []string{model.HarnessClaude}) {
		t.Errorf("the picker offers %q here and %q on box", here, onBox)
	}
}
