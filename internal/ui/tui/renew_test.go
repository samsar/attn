package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// upgradedModel is a board over the mixed fixture whose file was upgraded, and
// where it says it is to open again.
func upgradedModel(t *testing.T) (Model, *Place) {
	t.Helper()
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	again := &Place{}
	m.renews.again = again
	m = fetched(t, m, api)
	m.oldBuild = true
	return m, again
}

// ticked is m after a tick d from now, without what the tick brings about.
func tickedBy(t *testing.T, m Model, d time.Duration) Model {
	t.Helper()
	next, _ := m.Update(tickMsg(m.now.Add(d)))
	return next.(Model)
}

// An upgraded board opens again where it stands, once you have left it alone.
func TestBoardOpensAgain(t *testing.T) {
	m, again := upgradedModel(t)
	m = pressAll(t, m, "l", "2")
	if m = tickedBy(t, m, time.Second); *again != (Place{}) {
		t.Fatalf("a second after a key it opens again at %+v", *again)
	}
	want := m.selID
	if a, ok := m.current(); ok {
		want = a.ID
	}
	if m = tickedBy(t, m, reopenAfter); *again != (Place{View: viewAgents, Agent: want}) || !m.termBg.quitting {
		t.Errorf("it opens again at %+v, want %q in agents; quitting %v", *again, want, m.termBg.quitting)
	}
}

// It stays while you are in the middle of something, and where it wasn't
// upgraded.
func TestBoardStays(t *testing.T) {
	for name, keys := range map[string][]string{"typing a search": {"/", "a"}, "in the palette": {":"}, "in an agent's view": {"d"}, "in the keys": {"?"}} {
		m, again := upgradedModel(t)
		if tickedBy(t, pressAll(t, m, keys...), time.Minute); *again != (Place{}) {
			t.Errorf("%s: it opens again at %+v", name, *again)
		}
	}
	m, again := upgradedModel(t)
	m.oldBuild = false
	if tickedBy(t, m, time.Minute); *again != (Place{}) {
		t.Errorf("not upgraded: it opens again at %+v", *again)
	}
}

// The next board stands where the one before it did.
func TestBoardStandsAgain(t *testing.T) {
	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	last := func() string {
		for _, col := range slices.Backward(loadFixture(t, "mixed").Board.Columns) {
			if n := len(col.Rows); n > 0 {
				return col.Rows[n-1].ID
			}
		}
		return ""
	}()
	m.renews.at = Place{View: viewAgents, Agent: last}
	m = fetched(t, m, api)
	if a, ok := m.current(); m.topViewShown() != viewAgents || !ok || a.ID != last {
		t.Errorf("in %q on %q, want agents on %q", m.topViewShown(), a.ID, last)
	}
}

func TestNewsPanel(t *testing.T) {
	m, _ := setupModel(t, &fakeSetup{}, 120, 32)
	m = fetched(t, m, m.api.(*fakeAPI))
	m = typePalette(t, pressAll(t, m, ":"), "what's new")
	m = pressAll(t, m, "enter")
	golden(t, "news_120x32", m)
	small, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	if got := strings.Count(small.(Model).View().Content, "\n"); got != 15 {
		t.Errorf("%d lines on 16 rows", got+1)
	}
	if m = pressAll(t, m, "esc"); m.renews.news != nil {
		t.Error("esc leaves it open")
	}
}

// What is new is said once, in a toast, and a newer attn quietly in the status
// bar.
func TestGlanceTells(t *testing.T) {
	s := &fakeSetup{glance: model.SetupGlance{Notes: []string{"attn is now v0.5.0"}, Newest: "v0.6.0"}, found: found()}
	m, api := setupModel(t, s, 120, 32)
	m = fetched(t, m, api)
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "attn is now v0.5.0") || !strings.Contains(plain, "attn v0.6.0 is out: attn upgrade") {
		t.Errorf("it says neither:\n%s", plain)
	}
	m.status.Daemon.UpgradeRefused = "it exited 1"
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "the new attn can't start: attn doctor says why") {
		t.Errorf("a new attn that can't start isn't said:\n%s", plain)
	}
}
