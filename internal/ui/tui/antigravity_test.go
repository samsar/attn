package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// N, and the palette, offer to start an Antigravity here, and on a host whose node says
// it runs it: one from before attn knew it there doesn't.
func TestAntigravityOffered(t *testing.T) {
	f := cardFixture(t)
	codexStatus(&f)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessAntigravity, Name: "Antigravity", Capabilities: []string{"hooks", "versions"}})
	m := boardModel(t, f, 120, 32)
	m.hosts = boxWith(model.HostHarness{ID: model.HarnessAntigravity, Name: "Antigravity"})
	if got := m.startHarnesses(model.HostLocal); !slices.Equal(got, []string{model.HarnessClaude, model.HarnessCodex, model.HarnessAntigravity}) {
		t.Errorf("here the picker offers %q", got)
	}
	if got := m.startHarnesses("box"); !slices.Equal(got, []string{model.HarnessClaude, model.HarnessAntigravity}) {
		t.Errorf("on box the picker offers %q", got)
	}
	m.hosts = boxWith()
	if got := m.startHarnesses("box"); !slices.Equal(got, []string{model.HarnessClaude}) {
		t.Errorf("on an older box the picker offers %q", got)
	}
}

// On a host, N starts an Antigravity as it does here, putting attn's plugin in it first
// where it isn't, and saying so. One that is missing says where to get it.
func TestNewAgentOfAntigravityOnAHost(t *testing.T) {
	there := model.HostHarness{ID: model.HarnessAntigravity, Name: "Antigravity", Version: "1.1.10", SignedIn: new(true)}
	m, api := boxPicker(t, 120, 32, there)
	m = press(t, m, "shift+tab")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "New agent on box  Antigravity in attn's tmux, opened here") ||
		!strings.Contains(plain, "puts attn's plugin in Antigravity on box, which attn host remove takes") {
		t.Errorf("the picker\n%s", plain)
	}
	m, cmd := pressCmd(t, m, "enter")
	run(t, m, cmd)
	if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessAntigravity || api.starts[0].Host != "box" || !api.starts[0].Hooks {
		t.Errorf("started %+v", api.starts)
	}
	there.Missing, there.SignedIn = true, nil
	m, api = boxPicker(t, 120, 32, there)
	m, _ = pressCmd(t, press(t, m, "shift+tab"), "enter")
	if m.picker == nil || !strings.HasPrefix(m.picker.note, "Antigravity isn't on box's login PATH: install it there (https://") || len(api.starts) != 0 {
		t.Errorf("Enter where it is missing: %+v, started %+v", m.picker, api.starts)
	}
}

// An Antigravity signed out where nothing else can run: N signs it in, by a code you paste
// back, and leaves it to the host to ask first about a sign-in that may end.
func TestSignsAntigravityIn(t *testing.T) {
	m, api, here := signInModel(t, 120, 32)
	m = serve(t, m, api, func() {
		freshOf(api).Harnesses = []model.HostHarness{
			{ID: model.HarnessClaude, Name: "Claude Code", Missing: true},
			{ID: model.HarnessAntigravity, Name: "Antigravity", Version: "1.1.10", SignedIn: new(false)},
		}
	})
	if fixes := m.hostFixes(m.hostSelected()); !slices.Equal(fixes, []string{"N signs it in, as attn host signin fresh --harness antigravity does"}) {
		t.Errorf("fixes %q", fixes)
	}
	m, cmd := pressCmd(t, m, "N")
	if cmd == nil || len(here.signIns) != 1 || here.opened[len(here.opened)-1] != "sign in fresh antigravity" || m.opening == nil || m.opening.what != "Signing Antigravity in on fresh" ||
		!strings.Contains(ansi.Strip(here.signIns[0].Before), "then paste the code it gives you here. ctrl+c goes back to the board.") {
		t.Fatalf("opened %q, opening %+v, toasts %q", here.opened, m.opening, toastTexts(m))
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
