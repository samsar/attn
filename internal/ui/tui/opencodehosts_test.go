package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// openCodeThere is OpenCode on a host as its node says it: installed, with
// models to run, no account connected and attn's plugin not in it, each
// change made to it.
func openCodeThere(changes ...func(*model.HostHarness)) model.HostHarness {
	hh := model.HostHarness{ID: model.HarnessOpenCode, Name: "OpenCode", Version: "2.6.7", SignedIn: new(true), Accounts: &model.HostAccounts{}}
	for _, change := range changes {
		change(&hh)
	}
	return hh
}

func missing(hh *model.HostHarness) {
	*hh = model.HostHarness{ID: hh.ID, Name: hh.Name, Missing: true}
}
func plugged(hh *model.HostHarness) { hh.Hooks = true }
func noModel(hh *model.HostHarness) { hh.SignedIn = new(false) }

// boxPicker is the picker at w×h on box, whose node says also of its
// harnesses beside Claude, OpenCode on here, tab pressed once.
func boxPicker(t *testing.T, w, h int, also ...model.HostHarness) (Model, *fakeAPI) {
	t.Helper()
	f := withOpenCode(cardFixture(t), "2.5.1", "2.5.0")
	f.Board.Columns[0].Rows[0].Host, f.Board.Columns[0].Rows[0].Cwd = "box", "/home/dev/projects/keep"
	m, api := apiModel(t, f, w, h)
	api.mu.Lock()
	api.hosts = []model.Host{{Name: "box", Kind: model.HostKindSSH, State: model.HostConnected, SSH: "dev@box.example", Home: "/home/dev",
		Harnesses: append([]model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", SignedIn: new(true), Hooks: true}}, also...)}}
	api.mu.Unlock()
	m = run(t, m, m.fetchCmd())
	m.homeDir = pickerHome
	m, cmd := pressCmd(t, m, "N")
	return press(t, settle(t, m, cmd), "tab"), api
}

// On a host that has OpenCode, shift+tab picks it, the picker saying before
// you press Enter that attn's plugin goes in, where it isn't in it, and that
// its running server is replaced, as here; Enter starts it there, asking for
// the plugin only where it is lacking. A host that lacks it names it all the
// same, and Enter says how it gets there; one whose node runs Claude alone
// offers no other.
func TestNewAgentOpenCodeOnAHost(t *testing.T) {
	const puts = "puts attn's plugin in OpenCode on box, which attn host remove takes out"
	older := func(hh *model.HostHarness) { hh.ServerVersion = "2.6.6" }
	for _, c := range []struct {
		name     string
		hh       model.HostHarness
		says     []string
		never    string
		hooks    bool
		replaces bool
	}{
		{"no plugin yet", openCodeThere(), []string{puts}, "replaces", true, false},
		{"the plugin in it", openCodeThere(plugged), nil, puts, false, false},
		{"another version's server", openCodeThere(plugged, older), []string{"OpenCode 2.6.7 replaces its running server, 2.6.6, for every session"}, puts, false, true},
	} {
		m, api := boxPicker(t, 120, 32, c.hh)
		if m.picker.host != "box" || m.picker.harness != model.HarnessClaude || strings.Contains(ansi.Strip(m.View().Content), puts) {
			t.Fatalf("%s: on box, on %q:\n%s", c.name, m.picker.harness, ansi.Strip(m.View().Content))
		}
		m = press(t, m, "shift+tab")
		plain := ansi.Strip(m.View().Content)
		for _, says := range append(c.says, "New agent on box  OpenCode in attn's tmux, opened here") {
			if !strings.Contains(plain, says) {
				t.Errorf("%s: no %q in\n%s", c.name, says, plain)
			}
		}
		if strings.Contains(plain, c.never) {
			t.Errorf("%s: %q in\n%s", c.name, c.never, plain)
		}
		m, cmd := pressCmd(t, m, "enter")
		if m.picker != nil {
			t.Fatalf("%s: Enter left the picker open: %+v", c.name, m.picker)
		}
		run(t, m, cmd)
		if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessOpenCode || api.starts[0].Host != "box" || api.starts[0].Hooks != c.hooks {
			t.Errorf("%s: started %+v", c.name, api.starts)
		}
	}

	m, api := boxPicker(t, 120, 32, openCodeThere(missing))
	m, cmd := pressCmd(t, press(t, m, "shift+tab"), "enter")
	if cmd != nil || m.picker == nil || m.picker.note != "OpenCode isn't on box's login PATH: install it there (https://opencode.ai)" || len(api.starts) != 0 {
		t.Errorf("Enter where it is missing: %+v, started %+v", m.picker, api.starts)
	}
	if m = press(t, m, "shift+tab"); m.picker.note != "" || m.picker.harness != model.HarnessClaude {
		t.Errorf("shift+tab after: on %q, saying %q", m.picker.harness, m.picker.note)
	}
	// tab to a host that lacks the harness picked goes back to one it has.
	m = press(t, press(t, press(t, m, "tab"), "shift+tab"), "tab")
	if m.picker.host != "box" || m.picker.harness != model.HarnessClaude {
		t.Errorf("tab with OpenCode picked here: %q on %s", m.picker.harness, m.picker.host)
	}

	m, _ = boxPicker(t, 120, 32)
	if again := press(t, m, "shift+tab"); again.picker.harness != model.HarnessClaude || strings.Contains(ansi.Strip(m.View().Content), "shift+tab") {
		t.Errorf("a node that runs Claude alone: on %q\n%s", again.picker.harness, ansi.Strip(m.View().Content))
	}
}

// A harness that has attn's hooks but waits for you to approve them says so in
// the picker, with what you do, on a host and on this Mac; a start there puts
// no hooks in it first.
func TestNewAgentHooksWaitForYou(t *testing.T) {
	const says = "attn's plugin in it waits for you: turn it on in OpenCode"
	m, api := boxPicker(t, 120, 32, openCodeThere(func(hh *model.HostHarness) { hh.HooksWaiting = "turn it on in OpenCode" }))
	if strings.Contains(ansi.Strip(m.View().Content), says) {
		t.Errorf("on Claude:\n%s", ansi.Strip(m.View().Content))
	}
	m = press(t, m, "shift+tab")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, says) || strings.Contains(plain, "puts attn's plugin") {
		t.Errorf("on box:\n%s", plain)
	}
	m, cmd := pressCmd(t, m, "enter")
	if run(t, m, cmd); len(api.starts) != 1 || api.starts[0].Hooks {
		t.Errorf("started %+v", api.starts)
	}

	m, _ = boxPicker(t, 120, 32, openCodeThere(plugged))
	i := slices.IndexFunc(m.status.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessOpenCode })
	m.status.Harnesses[i].Hooks.Waiting = "turn it on in OpenCode"
	m = press(t, press(t, m, "shift+tab"), "tab")
	for m.picker.host != model.HostLocal {
		m = press(t, m, "tab")
	}
	if plain := ansi.Strip(m.View().Content); m.picker.harness != model.HarnessOpenCode || !strings.Contains(plain, says) {
		t.Errorf("on this machine, on %q:\n%s", m.picker.harness, plain)
	}
}

// The picker on a host with OpenCode, on one that lacks it, once Enter said
// so, and on one whose node runs Claude alone.
func TestNewAgentOpenCodeOnAHostGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		at := func(state string) string { return fmt.Sprintf("new_agent_host_%s_%dx%d", state, size[0], size[1]) }
		m, _ := boxPicker(t, size[0], size[1], openCodeThere())
		golden(t, at("opencode"), press(t, m, "shift+tab"))
		m, _ = boxPicker(t, size[0], size[1], openCodeThere(missing))
		golden(t, at("no_opencode"), press(t, press(t, m, "shift+tab"), "enter"))
		m, _ = boxPicker(t, size[0], size[1])
		golden(t, at("claude_alone"), m)
	}
}

// freshWith is Hosts at w×h on fresh, whose Claude is signed in as claude says
// and whose OpenCode is hh.
func freshWith(t *testing.T, w, h int, claude *bool, hh model.HostHarness) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	m, api, here := signInModel(t, w, h)
	m = serve(t, m, api, func() {
		on := freshOf(api)
		on.Harnesses = slices.Clone(on.Harnesses)
		on.Harnesses[0].SignedIn = claude
		on.Harnesses = append(on.Harnesses, hh)
	})
	return m, api, here
}

// connected has fresh say its OpenCode has accounts connected.
func connected(api *fakeAPI, to ...string) {
	on := freshOf(api)
	on.Harnesses = slices.Clone(on.Harnesses)
	on.Harnesses[1].SignedIn, on.Harnesses[1].Accounts = new(true), &model.HostAccounts{Count: len(to), To: to}
}

// connectedBack is m once OpenCode's sign-in on fresh, for then, ended with
// err and the hosts were read.
func connectedBack(t *testing.T, m Model, then signInFor, had *model.HostAccounts, err error) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(signedInMsg{host: "fresh", harness: model.HarnessOpenCode, had: had, then: then, level: m.hostView.level, err: err})
	for _, msg := range msgsOf(cmd) {
		if read, ok := msg.(signInReadMsg); ok {
			next, cmd = next.Update(read)
			return next.(Model), cmd
		}
	}
	t.Fatal("the hosts weren't read")
	return m, nil
}

// OpenCode with no account runs its own models: Enter starts it at once. With
// no model at all Enter first lends the terminal to its sign-in there, then
// starts the agent once an account is connected; where none was, the picker
// says so.
func TestPickerConnectsAnAccount(t *testing.T) {
	m, _, here := freshWith(t, 120, 32, new(true), openCodeThere())
	picker := func(m Model) Model { return press(t, pickerOnFresh(t, m), "shift+tab") }
	if starting, cmd := pressCmd(t, picker(m), "enter"); starting.picker != nil || cmd == nil || len(here.signIns) != 0 {
		t.Fatalf("no account: picker %+v, %d sign-ins", starting.picker, len(here.signIns))
	}

	m, api, here := freshWith(t, 120, 32, new(true), openCodeThere(noModel))
	picking, cmd := pressCmd(t, picker(m), "enter")
	if cmd == nil || picking.picker == nil || !picking.picker.signing || picking.opening == nil || len(here.signIns) != 1 ||
		here.opened[len(here.opened)-1] != "sign in fresh opencode" || picking.opening.what != "Connecting an account in OpenCode on fresh" ||
		!strings.Contains(ansi.Strip(here.signIns[0].Before), "OpenCode asks which account to connect, then how.") {
		t.Fatalf("no model: picker %+v, opened %q, opening %+v", picking.picker, here.opened, picking.opening)
	}
	golden(t, "signin_opencode_picker_120x32", picking)

	left, cmd := connectedBack(t, picking, signInToStart, &model.HostAccounts{}, &terminal.HandoverError{Left: true, Err: errors.New("exit status 130")})
	if p := left.picker; cmd != nil || p == nil || p.signing || p.note != "No account was connected in OpenCode on fresh" || len(api.starts) != 0 {
		t.Errorf("left: picker %+v, started %+v", left.picker, api.starts)
	}
	api.mu.Lock()
	connected(api, "anthropic")
	api.mu.Unlock()
	m, cmd = connectedBack(t, picking, signInToStart, &model.HostAccounts{}, nil)
	if m.picker != nil || m.opening == nil {
		t.Fatalf("connected: picker %+v, opening %+v", m.picker, m.opening)
	}
	run(t, m, cmd)
	if len(api.starts) != 1 || api.starts[0].Harness != model.HarnessOpenCode || api.starts[0].Host != "fresh" || !api.starts[0].Hooks {
		t.Errorf("started %+v", api.starts)
	}
}

// N on a host signs Claude in first only where no harness there can run
// without: with OpenCode there it opens the picker, whose Enter signs in what
// you pick. With neither able to run, Claude's comes first; with Claude not
// there, OpenCode's.
func TestNewAgentSignsInWhatItMust(t *testing.T) {
	m, _, here := freshWith(t, 120, 32, new(false), openCodeThere())
	picking, _ := pressCmd(t, m, "N")
	if picking.picker == nil || picking.picker.host != "fresh" || len(here.signIns) != 0 {
		t.Errorf("OpenCode can run: picker %+v, %d sign-ins", picking.picker, len(here.signIns))
	}
	m, _, here = freshWith(t, 120, 32, new(false), openCodeThere(noModel))
	signsInBy(t, m, here, "N")

	m, api, here := freshWith(t, 120, 32, new(true), openCodeThere(noModel))
	m = serve(t, m, api, func() {
		on := freshOf(api)
		on.Harnesses = slices.Clone(on.Harnesses)
		on.Harnesses[0] = model.HostHarness{ID: model.HarnessClaude, Name: "Claude Code", Missing: true}
	})
	if m, cmd := pressCmd(t, m, "N"); cmd == nil || m.opening == nil || m.opening.what != "Connecting an account in OpenCode on fresh" {
		t.Errorf("Claude not there: opening %+v, opened %q", m.opening, here.opened)
	}
}

// The palette connects an account in OpenCode on the host selected, wherever
// OpenCode is there and attn reaches it by ssh, whether it needs one or not,
// and says what it has connected after; where OpenCode isn't, it has no such
// row.
func TestPaletteConnectsAnAccount(t *testing.T) {
	const label = "Connect an account in OpenCode on fresh"
	row := func(m Model) (paletteItem, bool) {
		i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == signInRow+model.HarnessOpenCode })
		if i < 0 {
			return paletteItem{}, false
		}
		return m.command.items[i], true
	}
	for _, c := range []struct {
		name string
		hh   model.HostHarness
		want bool
	}{{"an account already", openCodeThere(func(hh *model.HostHarness) { hh.Accounts.Count = 1 }), true}, {"not there", openCodeThere(missing), false}} {
		m, _, _ := freshWith(t, 120, 32, new(true), c.hh)
		if it, ok := row(press(t, m, ":")); ok != c.want || ok && it.label != label {
			t.Errorf("%s: offers %q, %v", c.name, it.label, ok)
		}
	}
	m, api, here := freshWith(t, 120, 32, new(true), openCodeThere())
	open := typePalette(t, press(t, m, ":"), "connect")
	if it, ok := open.command.selected(); !ok || it.label != label || it.detail != "here, as attn host signin fresh --harness opencode" {
		t.Fatalf("selected %+v", it)
	}
	golden(t, "signin_opencode_palette_120x32", open)
	m, cmd := pressCmd(t, open, "enter")
	if cmd == nil || len(here.signIns) != 1 || m.opening == nil {
		t.Fatalf("Enter: %d sign-ins, opening %+v", len(here.signIns), m.opening)
	}
	api.mu.Lock()
	connected(api, "anthropic")
	api.mu.Unlock()
	if m, _ = connectedBack(t, m, signInAlone, &model.HostAccounts{}, nil); lastToast(m) != "OpenCode on fresh: 1 account connected (anthropic)" {
		t.Errorf("connected: %q", toastTexts(m))
	}
	gone := serve(t, open, api, func() {
		on := freshOf(api)
		on.Harnesses = on.Harnesses[:1]
	})
	if it, _ := row(gone); it.why != "it no longer has OpenCode" {
		t.Errorf("OpenCode gone since: %q", it.why)
	}
}

// A host's details say its OpenCode: its version, what it has connected and
// attn's plugin. None of it is wrong there, so the table says nothing of it.
func TestHostsOpenCode(t *testing.T) {
	for _, c := range []struct {
		hh   model.HostHarness
		want string
	}{
		{openCodeThere(), "2.6.7 · no account connected · attn's plugin goes in as an agent starts"},
		{openCodeThere(plugged, func(hh *model.HostHarness) { hh.Accounts = &model.HostAccounts{Count: 1, To: []string{"anthropic"}} }), "2.6.7 · 1 account connected (anthropic) · attn's plugin in it"},
		{openCodeThere(plugged, noModel), "2.6.7 · no account connected · no model to run · attn's plugin in it"},
		{openCodeThere(missing), "not on its login PATH"},
	} {
		if got := otherWords(model.Host{Name: "fresh", Kind: model.HostKindSSH}, c.hh); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
		m, _, _ := freshWith(t, 120, 32, new(true), c.hh)
		if problems := m.hostProblems(m.hostSelected()); (len(problems) != 0) != c.hh.NoModel() || len(problems) > 0 && problems[0].short != "opencode no model" {
			t.Errorf("%s: %+v", c.want, problems)
		}
	}
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		m, _, _ := freshWith(t, size[0], size[1], new(true), openCodeThere())
		golden(t, fmt.Sprintf("hosts_opencode_details_%dx%d", size[0], size[1]), switchBy(t, m, "d"))
	}
}

// The add's hooks row names attn's plugin or hooks in each harness this Mac has on,
// as its yes puts those in too.
func TestAddHostNamesEachHarnesssHooks(t *testing.T) {
	for _, tt := range []struct {
		on   []string
		want string
	}{
		{nil, "attn's hooks in Claude's settings there, so each turn"},
		{[]string{model.HarnessOpenCode}, "attn's hooks in Claude's settings there, and its plugin in OpenCode, so each turn"},
		{[]string{model.HarnessCodex}, "attn's hooks in Claude's settings there, and its hooks in Codex, so each turn"},
		{[]string{model.HarnessOpenCode, model.HarnessCodex}, "attn's hooks in Claude's settings there, and its plugin in OpenCode and its hooks in Codex, so each turn"},
		{[]string{model.HarnessAntigravity}, "attn's hooks in Claude's settings there, and its plugin in Antigravity, so each turn"},
	} {
		m, _, _ := addModel(t, 80, 24)
		m.status.Harnesses = []model.HarnessStatus{{ID: model.HarnessClaude}}
		for _, id := range tt.on {
			m.status.Harnesses = append(m.status.Harnesses, model.HarnessStatus{ID: id})
		}
		m, _ = pressCmd(t, m, "A")
		if !strings.Contains(formWords(m), tt.want) {
			t.Errorf("with %q on, no %q in:\n%s", tt.on, tt.want, formWords(m))
		}
	}
}
