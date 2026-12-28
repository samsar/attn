package tui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// fakeSetup is a setup over found: what it does goes well unless failing, by
// harness or kind, says why not.
type fakeSetup struct {
	mu      sync.Mutex
	glance  model.SetupGlance
	found   model.Setup
	failing map[string]string
	chose   []model.SetupChoice
	later   int
}

func (f *fakeSetup) Glance(context.Context) model.SetupGlance { return f.glance }
func (f *fakeSetup) Look(context.Context) model.Setup         { return f.found }

func (f *fakeSetup) Later(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.later++
	f.glance = model.SetupGlance{Off: true}
	return nil
}

func (f *fakeSetup) Do(_ context.Context, choice model.SetupChoice, said func(model.Setup)) model.Setup {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.chose = append(f.chose, choice)
	f.glance = model.SetupGlance{}
	now := f.found
	now.Steps = slices.Clone(now.Steps)
	for i := range now.Steps {
		s := &now.Steps[i]
		on := map[string]bool{model.SetupHooks: slices.Contains(choice.CLIs, s.CLI), model.SetupLogin: choice.Login, model.SetupDaily: choice.Daily}[s.Kind]
		switch why := f.failing[s.CLI+s.Kind]; {
		case s.State == model.SetupInPlace:
		case !on:
			s.State = model.SetupLeft
		case why != "":
			s.State, s.Why = model.SetupFailed, why
		default:
			s.State = model.SetupDone
		}
		said(now)
	}
	return now
}

func found() model.Setup {
	yes, no, three, one := true, false, 3, 1
	return model.Setup{
		CLIs: []model.SetupCLI{
			{ID: "claude", Name: "Claude Code", SignedIn: &yes, Open: &three},
			{ID: "codex", Name: "Codex", SignedIn: &yes, Open: &one},
			{ID: "opencode", Name: "OpenCode", SignedIn: &no},
			{ID: "antigravity", Name: "Antigravity", Early: true},
		},
		Steps: []model.SetupStep{
			{Kind: model.SetupHooks, CLI: "claude", State: model.SetupTodo, Files: []string{"/Users/test/.claude/settings.json"}, Writes: "/Users/test/.claude/settings.json: 11 hooks, each running /opt/attn hook <event>"},
			{Kind: model.SetupHooks, CLI: "codex", State: model.SetupTodo, Files: []string{"/Users/test/.codex/hooks.json"}, Writes: "/Users/test/.codex/hooks.json: 12 hooks, each running /opt/attn hook <event>"},
			{Kind: model.SetupHooks, CLI: "opencode", State: model.SetupInPlace, Files: []string{"/Users/test/.config/opencode/plugins/attn"}},
			{Kind: model.SetupHooks, CLI: "antigravity", State: model.SetupWaits, Why: "agy has never run here: run agy once"},
			{Kind: model.SetupLogin, State: model.SetupTodo, Writes: "/Users/test/Library/LaunchAgents/com.github.samsar.attn.daemon.plist: launchd runs /opt/attn daemon as you log in, and again if it fails"},
			{Kind: model.SetupDaily, State: model.SetupLeft, Writes: "nothing outside attn's folder: attn asks GitHub for attn's newest release once a day"},
		},
		NeedsHuman: []model.HumanTodo{{What: "open the board", Command: "attn"}},
	}
}

// setupModel is an empty board over s, before its first glance.
func setupModel(t *testing.T, s *fakeSetup, w, h int) (Model, *fakeAPI) {
	t.Helper()
	m, api := apiModel(t, empty(t), w, h)
	m.setup.of, m.homeDir = s, "/Users/test"
	return m, api
}

// A new home's first board opens setup by itself; what you leave ticked is
// done, each line marked, and the board then has the screen.
func TestSetupPanel(t *testing.T) {
	s := &fakeSetup{glance: model.SetupGlance{Ask: true, New: []model.SetupCLI{{ID: "claude", Name: "Claude Code"}}}, found: found()}
	m, api := setupModel(t, s, 120, 40)
	m = fetched(t, m, api)
	golden(t, "setup_120x40", m)
	small, smallAPI := setupModel(t, s, 80, 24)
	golden(t, "setup_80x24", fetched(t, small, smallAPI))
	golden(t, "setup_exact_120x40", pressAll(t, m, "v"))

	m = pressAll(t, m, "j", "space") // Codex, out
	if m = pressAll(t, m, "enter"); len(s.chose) != 0 {
		t.Fatal("an Enter meant for the board under it agreed to it")
	}
	m.clock = func() time.Time { return testNow.Add(readFirst) }
	m = pressAll(t, m, "enter")
	if len(s.chose) != 1 || !slices.Equal(s.chose[0].CLIs, []string{"claude"}) || !s.chose[0].Login || s.chose[0].Daily {
		t.Fatalf("chose %+v", s.chose)
	}
	if m.setup.panel == nil || !m.setup.panel.done {
		t.Fatalf("it isn't done:\n%s", ansi.Strip(m.View().Content))
	}
	golden(t, "setup_done_120x40", m)
	next, cmd := m.Update(setupShownMsg{})
	if m = settle(t, next.(Model), cmd); m.setup.panel != nil {
		t.Error("the panel stays")
	}
	if bar := ansi.Strip(m.statusBar()); strings.Contains(bar, "found") {
		t.Errorf("set up, the bar still says %q", bar)
	}
}

// What failed says why and stays until you've read it, with what is left for
// you to do.
func TestSetupPanelFails(t *testing.T) {
	s := &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found(), failing: map[string]string{"claudehooks": "/Users/test/.claude/settings.json isn't JSON"}}
	s.found.NeedsHuman = append([]model.HumanTodo{{What: "trust attn's hooks in Codex: in codex, type /hooks and trust attn's", Command: "codex"}}, s.found.NeedsHuman...)
	m, api := setupModel(t, s, 120, 40)
	m = fetched(t, m, api)
	m.clock = func() time.Time { return testNow.Add(readFirst) }
	m = pressAll(t, m, "enter")
	golden(t, "setup_failed_120x40", m)
	if m = pressAll(t, m, "enter"); m.setup.panel != nil {
		t.Error("enter leaves it open")
	}
}

// Esc puts setup off: the board says so quietly, and its key opens it again.
func TestSetupLater(t *testing.T) {
	s := &fakeSetup{glance: model.SetupGlance{Ask: true}, found: found()}
	m, api := setupModel(t, s, 120, 40)
	m = pressAll(t, fetched(t, m, api), "esc")
	if s.later != 1 || m.setup.panel != nil || !strings.Contains(ansi.Strip(m.statusBar()), "hooks off") {
		t.Fatalf("put off %d times, bar %q", s.later, ansi.Strip(m.statusBar()))
	}
	if m = pressAll(t, m, "S"); m.setup.panel == nil {
		t.Error("S doesn't open setup")
	}
}

// Esc while attn still looks counts too, or setup would open again by itself.
func TestSetupLaterWhileItLooks(t *testing.T) {
	s := &fakeSetup{found: found()}
	m, api := setupModel(t, s, 120, 40)
	m = fetched(t, m, api)
	next, _ := m.openSetup()
	if m = pressAll(t, next.(Model), "esc"); s.later != 1 || m.setup.panel != nil {
		t.Errorf("put off %d times, open %v", s.later, m.setup.panel != nil)
	}
}

// Where attn starts at login already, and stops as you sign out, that alone is
// left to tick.
func TestSetupLingerAlone(t *testing.T) {
	f := model.Setup{Steps: []model.SetupStep{{Kind: model.SetupLogin, State: model.SetupInPlace}, {Kind: model.SetupLinger, State: model.SetupTodo}}}
	p := newSetupPanel(f)
	if !slices.Equal(p.rows(), []string{rowLogin}) || p.nothing() || !p.choice().Login {
		t.Errorf("rows %q, choice %+v", p.rows(), p.choice())
	}
	s := &fakeSetup{found: f}
	m, api := setupModel(t, s, 120, 40)
	m = pressAll(t, fetched(t, m, api), "S")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "› [x] run while you're signed out") || !strings.Contains(plain, " ✓  start at login") {
		t.Errorf("the panel:\n%s", plain)
	}
}

// The board offers a coding agent found since, and one key puts back hooks
// that left.
func TestSetupNotes(t *testing.T) {
	s := &fakeSetup{glance: model.SetupGlance{New: []model.SetupCLI{{ID: "codex", Name: "Codex"}}}, found: found()}
	m, api := setupModel(t, s, 120, 40)
	m = fetched(t, m, api)
	if bar := ansi.Strip(m.statusBar()); m.setup.panel != nil || !strings.Contains(bar, "found Codex") {
		t.Errorf("bar %q", bar)
	}
	s.glance = model.SetupGlance{Broken: []model.SetupCLI{{ID: "claude", Name: "Claude Code"}}}
	next, cmd := m.lookAgain()
	m = settle(t, next.(Model), cmd)
	if bar := ansi.Strip(m.statusBar()); !strings.Contains(bar, "attn's hooks left Claude Code") {
		t.Errorf("bar %q", bar)
	}
	m = pressAll(t, m, "S")
	if len(s.chose) != 1 || !slices.Equal(s.chose[0].CLIs, []string{"claude"}) || s.chose[0].Login || m.setup.panel != nil {
		t.Errorf("chose %+v", s.chose)
	}
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "attn's hooks are back in Claude Code") || strings.Contains(plain, "hooks left") {
		t.Errorf("after:\n%s", plain)
	}
}

// attn setup opens the board on the panel, whatever a glance says.
func TestSetupOpens(t *testing.T) {
	m, api := setupModel(t, &fakeSetup{found: found()}, 120, 40)
	m.setup.open = true
	if m = fetched(t, m, api); m.setup.panel == nil {
		t.Error("the panel isn't open")
	}
}
