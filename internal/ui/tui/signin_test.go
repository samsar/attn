package tui

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// signInModel is Hosts at w×h holding someHosts, fresh's tmux new enough to
// start agents, so a sign-in is all its Claude needs, and fresh selected.
func signInModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	m, api := hostsModel(t, w, h, false)
	m = serve(t, m, api, func() { freshOf(api).Tmux = &model.HostTmux{Version: "3.5a", Starts: true} })
	return onHost(t, switchBy(t, m, "3"), "fresh"), api, openerOf(m)
}

// freshOf is fresh as api serves it, to be changed under its lock.
func freshOf(api *fakeAPI) *model.Host {
	api.hosts = slices.Clone(api.hosts)
	return &api.hosts[slices.IndexFunc(api.hosts, func(h model.Host) bool { return h.Name == "fresh" })]
}

// signed has fresh say Claude there is signed in, or isn't.
func signed(api *fakeAPI, in bool) {
	h := freshOf(api)
	h.Harnesses = slices.Clone(h.Harnesses)
	h.Harnesses[0].SignedIn = &in
}

// unsigned has fresh not say whether Claude there is signed in.
func unsigned(api *fakeAPI) {
	h := freshOf(api)
	h.Harnesses = slices.Clone(h.Harnesses)
	h.Harnesses[0].SignedIn = nil
}

// signsInBy is m after key, which hands its terminal to a sign-in on fresh.
func signsInBy(t *testing.T, m Model, here *fakeOpener, key string) Model {
	t.Helper()
	n := len(here.signIns)
	m, cmd := pressCmd(t, m, key)
	if len(here.signIns) != n+1 || here.opened[len(here.opened)-1] != "sign in fresh" || cmd == nil || m.opening == nil || m.opening.what != "Signing Claude in on fresh" {
		t.Fatalf("%s: opened %q, opening %+v, toasts %q", key, here.opened, m.opening, toastTexts(m))
	}
	return m
}

// signedBack is m once the sign-in for then ended with err and the hosts were
// read, each of meanwhile done on it as they were, with the command that goes
// on.
func signedBack(t *testing.T, m Model, then signInFor, err error, meanwhile ...func(Model) Model) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(signedInMsg{host: "fresh", harness: model.HarnessClaude, then: then, level: m.hostView.level, err: err})
	m = next.(Model)
	if cmd == nil || m.opening == nil || m.opening.what != "Seeing whether Claude is signed in on fresh" {
		t.Fatalf("back: opening %+v", m.opening)
	}
	for _, msg := range msgsOf(cmd) {
		read, ok := msg.(signInReadMsg)
		if !ok {
			continue
		}
		for _, do := range meanwhile {
			m = do(m)
		}
		next, cmd := m.Update(read)
		return next.(Model), cmd
	}
	t.Fatal("the hosts weren't read")
	return m, nil
}

// N on a host whose Claude isn't signed in hands the board's terminal to a
// sign-in there, as the palette's New agent does, and once the host says it
// is signed in the folder picker opens on it. Nothing else opens meanwhile.
func TestNewAgentSignsClaudeIn(t *testing.T) {
	m, api, here := signInModel(t, 120, 32)
	for _, at := range []Model{m, switchBy(t, m, "d"), switchBy(t, m, "enter")} {
		signsInBy(t, at, here, "N")
	}
	palette := typePalette(t, press(t, m, ":"), "new agent")
	signsInBy(t, palette, here, "enter")

	m = signsInBy(t, m, here, "N")
	if m.picker != nil || len(m.toasts) != 0 {
		t.Errorf("N: picker %+v, toasts %q", m.picker, toastTexts(m))
	}
	if again, cmd := pressCmd(t, m, "N"); cmd != nil || lastToast(again) != "Still signing Claude in on fresh: one at a time, so that did nothing" {
		t.Errorf("N again: %q", lastToast(again))
	}
	api.mu.Lock()
	signed(api, true)
	api.mu.Unlock()
	m, cmd := signedBack(t, m, signInToPick, nil)
	if m.picker == nil || m.picker.host != "fresh" || m.picker.home != "/home/me" || m.picker.signing || cmd == nil || m.opening != nil || len(m.toasts) != 0 {
		t.Fatalf("signed in: picker %+v, opening %+v, toasts %q", m.picker, m.opening, toastTexts(m))
	}
	if m.hostSelected().Name != "fresh" || !m.onHosts() {
		t.Errorf("signed in: in Hosts %v, on %s", m.onHosts(), m.hostSelected().Name)
	}
}

// A sign-in left, or one that failed, leaves Hosts as it was, a toast saying
// so and why; one that ended well goes by what the host says of it, for ten
// seconds. A host that went meanwhile says how it stands.
func TestSignInLeft(t *testing.T) {
	failed := func(said string) error {
		return &terminal.HandoverError{Said: said, Err: errors.New("exit status 1")}
	}
	left := &terminal.HandoverError{Left: true, Err: errors.New("exit status 1")}
	offline := func(api *fakeAPI) {
		h := freshOf(api)
		h.State, h.Why, h.Harnesses = model.HostOffline, "ssh ended", nil
	}
	const isOffline = "attn can't tell whether Claude is signed in on fresh: fresh offline since 11:00:00 (ssh ended)"
	for _, c := range []struct {
		name    string
		err     error
		reading func(api *fakeAPI)
		kind    toastKind
		says    string
		waits   bool // until the wait runs out
	}{
		{"left", left, nil, toastInfo, "Claude still isn't signed in on fresh", false},
		{"left, the host unsure", left, unsigned, toastInfo, "Claude still isn't signed in on fresh", false},
		{"left, the host offline", left, offline, toastErr, isOffline, false},
		{"failed", failed("OAuth error: invalid code"), nil, toastErr, "Couldn't sign Claude in on fresh: OAuth error: invalid code", false},
		{"failed, the host unsure", failed("OAuth error: invalid code"), unsigned, toastErr, "Couldn't sign Claude in on fresh: OAuth error: invalid code", false},
		{"failed, the host offline", failed("ssh lost its connection to fresh"), offline, toastErr, "Couldn't sign Claude in on fresh: ssh lost its connection to fresh", false},
		{"the terminal not taken back", errors.New("take the board's terminal back: input/output error"), unsigned, toastErr,
			"Couldn't sign Claude in on fresh: take the board's terminal back: input/output error", false},
		{"ended well, the host unmoved", nil, nil, toastErr,
			"Claude's sign-in ended well, but fresh still says it isn't signed in: attn doctor --host fresh says more", true},
		{"offline", nil, offline, toastErr, isOffline, true},
		{"refused", nil, func(api *fakeAPI) { freshOf(api).State = model.HostRefused }, toastErr,
			"attn can't tell whether Claude is signed in on fresh: fresh refused", false},
		{"gone", nil, func(api *fakeAPI) { api.hosts = api.hosts[:1] }, toastErr, "attn holds no fresh any more", false},
		{"unreadable", nil, func(api *fakeAPI) { api.hostsErr = errors.New("the daemon is gone") }, toastErr,
			"attn can't tell whether Claude is signed in on fresh: the daemon is gone", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, here := signInModel(t, 120, 32)
			m = signsInBy(t, m, here, "N")
			if c.reading != nil {
				api.mu.Lock()
				c.reading(api)
				api.mu.Unlock()
			}
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				var cmd tea.Cmd
				m, cmd = signedBack(t, m, signInToPick, c.err)
				if took := time.Since(began); c.waits != (took >= hostSettles) || took > hostSettles+hostSettleEvery {
					t.Errorf("read the hosts for %s", took)
				}
				if m.picker != nil || cmd != nil || m.opening != nil || !m.onHosts() || len(m.toasts) != 1 || m.toasts[0].kind != c.kind || lastToast(m) != c.says {
					t.Errorf("picker %+v, opening %+v, in Hosts %v, toasts %+v; want %q", m.picker, m.opening, m.onHosts(), m.toasts, c.says)
				}
			})
		})
	}
}

// The node asks Claude again as the sign-in ends, which takes a moment, and
// a host whose connection dropped is connected again first: the board goes on
// as soon as it says Claude is signed in, not by what it said before, and
// after ten seconds where it can't say.
func TestSignInSettles(t *testing.T) {
	type change struct {
		at time.Duration
		do func(api *fakeAPI)
	}
	in := func(api *fakeAPI) { signed(api, true) }
	state := func(to model.HostState) func(api *fakeAPI) {
		return func(api *fakeAPI) {
			freshOf(api).State = to
			unsigned(api)
		}
	}
	for _, c := range []struct {
		name    string
		changes []change
		after   time.Duration
	}{
		{"still signed out", []change{{2100 * time.Millisecond, in}}, 2 * time.Second},
		{"reconnecting", []change{
			{0, state(model.HostOffline)}, {1100 * time.Millisecond, state(model.HostConnecting)},
			{2100 * time.Millisecond, state(model.HostUpgrading)}, {3100 * time.Millisecond, state(model.HostConnected)},
			{4100 * time.Millisecond, in},
		}, 4 * time.Second},
		{"away, signed in as it last said", []change{
			{0, func(api *fakeAPI) {
				signed(api, true)
				freshOf(api).State = model.HostOffline
			}},
			{2100 * time.Millisecond, func(api *fakeAPI) { freshOf(api).State = model.HostConnected }},
		}, 2 * time.Second},
		{"never sure", []change{{0, unsigned}}, hostSettles},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, here := signInModel(t, 120, 32)
			m = signsInBy(t, m, here, "N")
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				for _, ch := range c.changes {
					do := func() {
						api.mu.Lock()
						defer api.mu.Unlock()
						ch.do(api)
					}
					if ch.at == 0 {
						do()
						continue
					}
					time.AfterFunc(ch.at, do)
				}
				m, _ = signedBack(t, m, signInToPick, nil)
				if took := time.Since(began); m.picker == nil || m.picker.host != "fresh" || took < c.after || took > c.after+time.Second {
					t.Errorf("after %s, picker %+v, toasts %q; want it after %s", took, m.picker, toastTexts(m), c.after)
				}
			})
		})
	}
}

// The picker opens by itself only where you asked for it and did nothing
// else since: over anything else it would take the keys meant for that, and
// its Enter starts an agent. A toast then says Claude is signed in.
func TestSignInPicksOnlyWhereAsked(t *testing.T) {
	does := func(pressed ...string) func(t *testing.T, m Model) Model {
		return func(t *testing.T, m Model) Model {
			for _, key := range pressed {
				m = press(t, m, key)
			}
			return m
		}
	}
	for _, c := range []struct {
		name  string
		from  []string // where N is pressed
		since func(t *testing.T, m Model) Model
		picks bool
	}{
		{"nothing", nil, does(), true},
		{"nothing, in its agents", []string{"enter"}, does(), true},
		{"nothing, in its details", []string{"d"}, does(), true},
		{"away and back", nil, does("k", "j"), true},
		{"another host selected", nil, does("k"), false},
		{"this machine selected, where an agent can start", nil, does("g"), false},
		{"its agents, shown since", nil, does("enter"), false},
		{"its details, shown since", nil, does("d"), false},
		{"back from its agents", []string{"enter"}, does("esc"), false},
		{"a search being typed", []string{"enter"}, does("/", "f"), false},
		{"the board", nil, does("esc"), false},
		{"the palette", nil, does(":"), false},
		{"the keys", nil, does("?"), false},
		{"a host being added", nil, does("A"), false},
		{"the host paused since", nil, func(_ *testing.T, m Model) Model {
			m.setAct(hostAct{host: "fresh", verb: pauseVerb})
			return m
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, here := signInModel(t, 120, 32)
			for _, key := range c.from {
				m = switchBy(t, m, key)
			}
			m = signsInBy(t, m, here, "N")
			api.mu.Lock()
			signed(api, true)
			api.mu.Unlock()
			var before Model
			m, cmd := signedBack(t, m, signInToPick, nil, func(m Model) Model {
				before = c.since(t, m)
				return before
			})
			if picks := m.picker != nil && m.picker.host == "fresh"; picks != c.picks || picks != (cmd != nil) {
				t.Fatalf("picker %+v, toasts %q; want it: %v", m.picker, toastTexts(m), c.picks)
			}
			if c.picks {
				return
			}
			if lastToast(m) != "Claude is signed in on fresh" {
				t.Errorf("toasts %q", toastTexts(m))
			}
			_, was, _, typing := before.typing()
			if s, is, _, still := m.typing(); still != typing || is != was || typing && s.box.value() != "f" {
				t.Errorf("a search being typed: %v (%q), was %v", still, s.box.value(), typing)
			}
		})
	}
}

// No one is walked through a sign-in to be refused after it: where the tmux
// there starts no agents, N and the picker say that, and sign nothing in;
// so do a host attn reaches by its command alone, the daemon out of reach,
// and a board that can't hand its terminal over, which say what does it.
func TestSignInRefused(t *testing.T) {
	const tooOld = "tmux 3.4 there is too old for attn to start agents (3.5 or later)"
	for _, c := range []struct {
		name   string
		change func(m *Model, api *fakeAPI)
		says   string
	}{
		{"tmux too old", func(_ *Model, api *fakeAPI) {
			freshOf(api).Tmux = &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}
		}, "No agent can start on fresh: " + tooOld},
		{"no tmux", func(_ *Model, api *fakeAPI) {
			freshOf(api).Tmux = &model.HostTmux{Why: "not installed: attn starts agents in tmux 3.5 or later"}
		}, "No agent can start on fresh: tmux there: not installed: attn starts agents in tmux 3.5 or later"},
		{"an exec host", func(_ *Model, api *fakeAPI) { h := freshOf(api); h.Kind, h.SSH = model.HostKindExec, "" },
			"No agent can start on fresh: Claude Code on fresh isn't signed in: run claude auth login there, as attn reaches fresh by its command alone"},
		{"the daemon out of reach", func(m *Model, _ *fakeAPI) { m.disconnectedAt = testNow }, "The daemon is out of reach: N works once it's back"},
		{"in attn's own tmux", func(m *Model, _ *fakeAPI) { openerOf(*m).inAttnTmux = true },
			"attn host signin fresh signs Claude in there: run it in another terminal, as the board can't hand over this one"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, here := signInModel(t, 120, 32)
			m = serve(t, m, api, func() { c.change(&m, api) })
			if c.name == "the daemon out of reach" {
				m.disconnectedAt = testNow // reading the hosts brought it back
			}
			at, cmd := pressCmd(t, m, "N")
			if at.picker != nil || cmd != nil || at.opening != nil || len(here.signIns) != 0 || lastToast(at) != c.says {
				t.Errorf("N: %q, want %q; picker %v, %d sign-ins", lastToast(at), c.says, at.picker != nil, len(here.signIns))
			}
			p := pickerOnFresh(t, m)
			at, cmd = pressCmd(t, p, "enter")
			if at.picker == nil || at.picker.signing || at.picker.note != c.says || cmd != nil || at.opening != nil || len(here.signIns) != 0 || len(api.starts) != 0 {
				t.Errorf("Enter in the picker: %+v, want it to say %q; %d sign-ins, %d starts", at.picker, c.says, len(here.signIns), len(api.starts))
			}
		})
	}
}

// pickerOnFresh is m's board with the picker opened there, switched to fresh
// on its where, and a folder of fresh's typed.
func pickerOnFresh(t *testing.T, m Model) Model {
	t.Helper()
	m = switchBy(t, press(t, m, "esc"), "N")
	for range len(m.hosts) + 1 {
		if m.picker.host == "fresh" {
			return typedIn(t, m, "~/keep")
		}
		m = nextHost(t, m)
	}
	t.Fatalf("the picker never came to fresh: %+v", m.picker.hosts)
	return m
}

// Enter in the picker, on a host whose Claude isn't signed in, signs it in
// with the picker kept as it is, then starts the agent in the folder
// picked; where it isn't signed in after all, the picker says why. Only Esc
// acts meanwhile, and an agent no picker asks for any more isn't started.
func TestPickerSignsClaudeIn(t *testing.T) {
	m, api, here := signInModel(t, 120, 32)
	picking := signsInBy(t, pickerOnFresh(t, m), here, "enter")
	if p := picking.picker; p == nil || !p.signing || p.text.value() != "~/keep" || len(api.starts) != 0 {
		t.Fatalf("Enter: picker %+v, started %+v", picking.picker, api.starts)
	}
	golden(t, "signin_picker_120x32", picking)
	for _, key := range []string{"x", "enter", "tab"} {
		if at, cmd := pressCmd(t, picking, key); cmd != nil || at.picker.text.value() != "~/keep" || at.picker.host != "fresh" {
			t.Errorf("%s while signing in: %+v", key, at.picker)
		}
	}
	if at := send(t, picking, tea.PasteMsg{Content: "/etc"}); at.picker.text.value() != "~/keep" {
		t.Errorf("a paste while signing in: %q", at.picker.text.value())
	}

	left, cmd := signedBack(t, picking, signInToStart, &terminal.HandoverError{Said: "OAuth error: invalid code", Err: errors.New("exit status 1")})
	if p := left.picker; p == nil || p.signing || p.note != "Couldn't sign Claude in on fresh: OAuth error: invalid code" || p.text.value() != "~/keep" ||
		cmd != nil || len(left.toasts) != 0 || len(api.starts) != 0 {
		t.Errorf("failed: picker %+v, toasts %q, started %+v", left.picker, toastTexts(left), api.starts)
	}
	golden(t, "signin_picker_failed_120x32", left)

	api.mu.Lock()
	signed(api, true)
	api.mu.Unlock()
	closed, cmd := signedBack(t, press(t, picking, "esc"), signInToStart, nil)
	if closed.picker != nil || cmd != nil || lastToast(closed) != "Claude is signed in on fresh" || len(api.starts) != 0 {
		t.Errorf("the picker closed meanwhile: %+v, toasts %q, started %+v", closed.picker, toastTexts(closed), api.starts)
	}
	m, cmd = signedBack(t, picking, signInToStart, nil)
	if m.picker != nil || m.opening == nil || m.opening.what != "Starting an agent in ~/keep on fresh" {
		t.Fatalf("signed in: picker %+v, opening %+v", m.picker, m.opening)
	}
	run(t, m, cmd)
	if len(api.starts) != 1 || api.starts[0].Host != "fresh" || api.starts[0].Dir != "/home/me/keep" {
		t.Errorf("started %+v", api.starts)
	}
}

// A sign-in on the way to an agent is asked for only if it is needed: where the
// harness there says it isn't, none begins, and the board says so and goes on; the
// palette's, which goes on to nothing, is asked for whatever it says. A host that
// goes on saying that it is signed out has no agent asked for again and again.
func TestSignInNotNeeded(t *testing.T) {
	ends := &terminal.HandoverError{NotNeeded: true, Err: errors.New("exit status 5")}
	const says = "Claude on fresh says it needs no sign-in now"
	m, api, here := signInModel(t, 120, 32)
	alone := typePalette(t, press(t, m, ":"), "sign in claude")
	if signsInBy(t, alone, here, "enter"); here.ifNeeded {
		t.Error("the palette's sign-in is asked for only if it's needed")
	}
	picking := signsInBy(t, pickerOnFresh(t, m), here, "enter")
	if !here.ifNeeded {
		t.Error("the picker's is asked for whether or not it's needed")
	}
	synctest.Test(t, func(t *testing.T) {
		at, cmd := signedBack(t, picking, signInToStart, ends)
		const why = "Claude there says it needs no sign-in, but fresh still says it isn't signed in: attn doctor --host fresh says more"
		if p := at.picker; p == nil || p.signing || p.note != why || cmd != nil || len(at.toasts) != 0 {
			t.Errorf("the host still says it isn't: picker %+v, toasts %q", at.picker, toastTexts(at))
		}
	})
	here.ifNeeded = false
	m = signsInBy(t, m, here, "N")
	if !here.ifNeeded {
		t.Error("N's is asked for whether or not it's needed")
	}
	api.mu.Lock()
	signed(api, true)
	api.mu.Unlock()
	if at, _ := signedBack(t, m, signInToPick, ends); at.picker == nil || at.picker.host != "fresh" || lastToast(at) != says {
		t.Errorf("N: picker %+v, toasts %q", at.picker, toastTexts(at))
	}
	if at, cmd := signedBack(t, picking, signInToStart, ends); at.picker != nil || lastToast(at) != says || at.opening == nil || at.opening.what != "Starting an agent in ~/keep on fresh" {
		t.Errorf("the picker: %+v, opening %+v, toasts %q", at.picker, at.opening, toastTexts(at))
	} else if run(t, at, cmd); len(api.starts) != 1 {
		t.Errorf("started %+v", api.starts)
	}
	if at, _ := signedBack(t, m, signInAdded, ends); len(at.toasts) != 1 || !strings.HasPrefix(lastToast(at), "fresh connected, Claude signed in: ") {
		t.Errorf("after an add: toasts %q", toastTexts(at))
	}
}

// The palette signs Claude in on the host selected as it opened, where its
// Claude says it needs it, tmux or not, and goes on to nothing; elsewhere it
// has no such row. Once the selection moves, or Claude is signed in, the row
// says so and does nothing.
func TestPaletteSignsClaudeIn(t *testing.T) {
	m, api, here := signInModel(t, 120, 32)
	old, _ := hostsModel(t, 120, 32, false)
	old = onHost(t, switchBy(t, old, "3"), "fresh")
	signsInBy(t, typePalette(t, press(t, old, ":"), "sign in"), openerOf(old), "enter")

	row := func(m Model) (paletteItem, bool) {
		i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == signInRow+model.HarnessClaude })
		if i < 0 {
			return paletteItem{}, false
		}
		return m.command.items[i], true
	}
	for _, host := range []string{model.HostLocal, "box", "lab", "ci", "vm"} {
		if it, ok := row(press(t, onHost(t, press(t, m, "g"), host), ":")); ok {
			t.Errorf("the palette on %s offers %q", host, it.label)
		}
	}
	if it, ok := row(press(t, press(t, m, "esc"), ":")); ok {
		t.Errorf("the palette on the board offers %q", it.label)
	}
	open := typePalette(t, press(t, m, ":"), "sign in")
	if it, ok := open.command.selected(); !ok || it.label != "Sign in Claude on fresh" || it.key != "" || it.why != "" {
		t.Fatalf("selected %+v", it)
	}
	golden(t, "signin_palette_120x32", open)
	for _, c := range []struct {
		name, why string
		change    func()
	}{
		{"signed in since", "Claude no longer says it needs it", func() { signed(api, true) }},
		{"offline since", "it is offline since 11:00:00", func() { freshOf(api).State = model.HostOffline }},
		{"gone since", "it is no longer selected", func() { api.hosts = api.hosts[:4] }},
	} {
		api.mu.Lock()
		was := api.hosts
		api.mu.Unlock()
		at := serve(t, open, api, c.change)
		if it, _ := row(at); it.why != c.why {
			t.Errorf("%s: %q, want %q", c.name, it.why, c.why)
		}
		if ran, cmd := pressCmd(t, at, "enter"); cmd != nil || ran.opening != nil || len(here.signIns) != 0 {
			t.Errorf("%s: the row ran", c.name)
		}
		api.mu.Lock()
		api.hosts = was
		api.mu.Unlock()
	}

	// The hosts changed, the rows still as they were drawn.
	moved := open
	moved.hosts = slices.DeleteFunc(slices.Clone(open.hosts), func(h model.Host) bool { return h.Name == "fresh" })
	if ran, cmd := pressCmd(t, moved, "enter"); cmd != nil || ran.opening != nil || len(here.signIns) != 0 {
		t.Error("the row ran on a host no longer selected")
	}
	busy := open
	busy.opening = &opening{what: "Going to “token refresh”"}
	if ran, cmd := pressCmd(t, busy, "enter"); cmd != nil || len(here.signIns) != 0 || lastToast(ran) != "Still going to “token refresh”: one at a time, so that did nothing" {
		t.Errorf("the row with another opening: %q, %d sign-ins", lastToast(ran), len(here.signIns))
	}

	m = signsInBy(t, open, here, "enter")
	api.mu.Lock()
	signed(api, true)
	api.mu.Unlock()
	m, cmd := signedBack(t, m, signInAlone, nil)
	if m.picker != nil || cmd != nil || m.command.open || !slices.Equal(toastTexts(m), []string{"Claude is signed in on fresh"}) {
		t.Errorf("signed in: picker %+v, toasts %q", m.picker, toastTexts(m))
	}
}

// The board lends its terminal as it does to attn attach, its own modes off
// meanwhile and back after with its title; the sign-in has the alternate
// screen, so none of it stays in the scrollback, with a line saying where
// you are. With synchronized updates the board's frame is held until that
// line ends the update, and the board drawn back after.
func TestSignInScreen(t *testing.T) {
	const heading = "Signing Claude in on fresh"
	for _, synced := range []bool{false, true} {
		m, _, here := signInModel(t, 120, 32)
		m.scroll = altScroll{had: ansi.ModeReset, sent: ansi.ModeSet}
		m.syncs = synced
		if synced {
			m.out = newScreen(os.Stdout)
		}
		m = signsInBy(t, m, here, "N")
		h := here.signIns[0]
		before, after := noticesOff+ansi.ResetMode(modeAltScroll)+ansi.SetModeAltScreenSaveCursor, ansi.SetMode(modeAltScroll)+noticesOn
		ends := ""
		if synced {
			ends = ansi.ResetModeSynchronizedOutput
		} else {
			after = ansi.ResetModeAltScreenSaveCursor + after
		}
		if !strings.HasPrefix(h.Before, before) || !strings.Contains(ansi.Strip(h.Before), heading) || !strings.Contains(h.Before, "ctrl+c goes back to the board") ||
			!strings.HasSuffix(h.Before, "\r\n\r\n"+ends) || !strings.HasPrefix(h.After, after) {
			t.Errorf("synced %v: around the sign-in %q, then %q", synced, h.Before, h.After)
		}
		if (h.Back.Seq != "") != synced || m.out != nil && !m.out.held {
			t.Errorf("synced %v: draws the board back with %d bytes", synced, len(h.Back.Seq))
		}
	}
}

// What the terminal shows of a sign-in comes to the board as why it failed
// alone, never the link or the code, nor how ssh reaches a provider's
// machine, which ssh's own line names; one that failed is never told as one
// you left.
func TestSignInSaysWhy(t *testing.T) {
	const dest = "k3y-s3cret@vm-0a1b2c.example.invalid"
	for _, c := range []struct{ name, signs, says string }{
		{"a wrong code", `printf 'https://claude.invalid/oauth/authorize?secret\r\n\r\nPaste code here if prompted > pasted-code\r\nOAuth error: invalid code\r\n'; exit 1`,
			"Couldn't sign Claude in on fresh: OAuth error: invalid code"},
		{"ssh refused", `printf '` + dest + `: Permission denied (publickey).\r\n' >&2; exit 255`, "Couldn't sign Claude in on fresh: ssh can't log in to fresh by itself: attn host login fresh asks you"},
		{"ssh lost", `printf 'ssh: connect to host vm-0a1b2c.example.invalid port 22: Operation timed out\r\n' >&2; exit 255`,
			"Couldn't sign Claude in on fresh: ssh couldn't reach fresh: it didn't answer in time"},
		{"not found", `exit 127`, "Couldn't sign Claude in on fresh: it ended with exit status 127: attn host signin fresh in a terminal shows more"},
		{"killed", `kill -KILL $$`, "Couldn't sign Claude in on fresh: it was ended by a signal (killed): attn host signin fresh in a terminal shows more"},
		{"an attn without --board", `printf "attn: unknown flag: --board\nRun 'attn host signin --help' for usage.\n" >&2; exit 2`, "Couldn't sign Claude in on fresh: unknown flag: --board"},
		{"left", `exit 130`, "Claude still isn't signed in on fresh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, here := signInModel(t, 120, 32)
			here.signs = c.signs
			m = signsInBy(t, m, here, "N")
			var out bytes.Buffer
			here.signIns[0].SetStdout(&out)
			here.signIns[0].SetStderr(&out)
			m, _ = signedBack(t, m, signInToPick, here.signIns[0].Run())
			if !slices.Equal(toastTexts(m), []string{c.says}) {
				t.Errorf("toasts %q, want %q; the terminal shows %q", toastTexts(m), c.says, out.String())
			}
		})
	}
}

// A host's agents, with none, say N signs Claude in where that is next, and
// its details that N does it, by the key as you bound it, as the command
// does; a tmux that starts no agents leaves the command alone.
func TestSignInWords(t *testing.T) {
	m, api, _ := signInModel(t, 120, 32)
	has := func(m Model, key, want string) {
		t.Helper()
		if screen := ansi.Strip(switchBy(t, m, key).View().Content); !strings.Contains(screen, want) {
			t.Errorf("no %q in\n%s", want, screen)
		}
	}
	has(m, "enter", "no agents on fresh yet: N signs Claude in there")
	has(m, "d", "fix       N signs it in, as attn host signin fresh does")
	rebound := serve(t, m, api, func() { api.keys = yourKeys(map[string][]string{keys.New: {"n"}}) })
	has(rebound, "enter", "no agents on fresh yet: n signs Claude in there")
	unbound := serve(t, m, api, func() { api.keys = yourKeys(map[string][]string{keys.New: {}}) })
	has(unbound, "d", "fix       attn host signin fresh")
	provider := serve(t, m, api, func() {
		api.keys = nil
		h := freshOf(api)
		h.SSH, h.Provider, h.Machine, h.MachineState = "", "exe", "fresh-3fa9c2", model.MachineRunning
	})
	has(provider, "d", "fix       N signs it in, as attn host signin fresh does")
}

// What a host's doctor says of one whose Claude isn't signed in, and whose
// tmux is too old.
const (
	foundSignedOut = "✗ claude  claude 2.1.328 at /home/exedev/.local/bin/claude, not signed in: attn host signin sb3 signs it in"
	foundTooOld    = "✗ tmux    tmux 3.4 at /usr/bin/tmux is too old for attn to start agents (3.5 or later)"
)

// addedWith has the daemon hold sb3, with tmux and its Claude signed in as in
// says, and the add under way say it ended well, its doctor finding found.
func addedWith(t *testing.T, api *fakeAPI, attn *fakeAttn, tmux *model.HostTmux, in *bool, found ...string) {
	t.Helper()
	h := addedHost(model.HostConnected, "")
	h.Tmux, h.Harnesses = tmux, []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", SignedIn: in, Hooks: true}}
	api.mu.Lock()
	api.hosts = append(slices.Clone(api.hosts), h)
	api.mu.Unlock()
	attn.last().say(t, append([]string{"sb3: added to config.yaml; restarted the daemon; sb3 connected", "on sb3:"}, found...)...)
}

// An add that ends well goes straight to signing Claude in on its host, as N
// there would, then stops there, on the host, a toast saying what starts an agent; left, you are back in Hosts too. What
// else its doctor found is said once the terminal is back. The daemon
// answered, so a board that hasn't reconnected since the add restarted it
// goes on all the same.
func TestAddHostSignsClaudeIn(t *testing.T) {
	newTmux, out := &model.HostTmux{Version: "3.5a", Starts: true}, false
	for _, c := range []struct {
		name  string
		level string // the key pressed in Hosts before A
		in    *bool
		found []string
		left  []string // the toasts of a sign-in left
	}{
		{"signed out", "", &out, []string{foundSignedOut}, []string{"Claude still isn't signed in on sb3"}},
		{"by its doctor alone yet", "", nil, []string{foundSignedOut}, []string{"Claude still isn't signed in on sb3"}},
		{"by its node alone", "", &out, nil, []string{"Claude still isn't signed in on sb3"}},
		{"from a host's details", "d", &out, []string{foundSignedOut}, []string{"Claude still isn't signed in on sb3"}},
		{"and more to look at", "", &out, []string{foundSignedOut, "! git  none"},
			[]string{"sb3 added: connected; attn doctor --host sb3 has 1 thing to look at", "Claude still isn't signed in on sb3"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, attn := addModel(t, 160, 40)
			if c.level != "" {
				m = press(t, m, c.level)
			}
			m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
			addedWith(t, api, attn, newTmux, c.in, c.found...)
			m.disconnectedAt = testNow
			run, here := m.runs.add["sb3"], openerOf(m)
			m = ends(t, m, cmd, attn, nil)
			if len(here.signIns) != 1 || here.opened[len(here.opened)-1] != "sign in sb3" || m.opening == nil || m.opening.what != "Signing Claude in on sb3" || len(m.toasts) != 0 {
				t.Fatalf("opened %q, opening %+v, toasts %q", here.opened, m.opening, toastTexts(m))
			}
			lent := m
			lent.opening = nil
			s, _ := lent.signInAfter(run)
			ended := func(m Model, err error) Model {
				next, cmd := m.Update(signedInMsg{signIn: s, err: err})
				for _, msg := range msgsOf(cmd) {
					if _, ok := msg.(signInReadMsg); ok {
						next, _ = next.Update(msg)
					}
				}
				return next.(Model)
			}
			left := ended(m, &terminal.HandoverError{Left: true, Err: errors.New("exit status 1")})
			if left.picker != nil || !left.onHosts() || left.hostSelected().Name != "sb3" || !slices.Equal(toastTexts(left), c.left) {
				t.Errorf("left: picker %v, in Hosts %v, on %s, toasts %q, want %q", left.picker != nil, left.onHosts(), left.hostSelected().Name, toastTexts(left), c.left)
			}
			api.mu.Lock()
			in, h := true, &api.hosts[len(api.hosts)-1]
			h.Harnesses = []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", SignedIn: &in, Hooks: true}}
			api.mu.Unlock()
			said := append(slices.Clone(c.left[:len(c.left)-1]), "sb3 connected, Claude signed in: N starts an agent there")
			if in := ended(m, nil); in.picker != nil || !in.onHosts() || in.hostSelected().Name != "sb3" || !slices.Equal(toastTexts(in), said) {
				t.Errorf("signed in: picker %+v, in Hosts %v, on %s, toasts %q", in.picker, in.onHosts(), in.hostSelected().Name, toastTexts(in))
			}
		})
	}
}

// A node asks Claude once the daemon follows it, so its answer may come after
// the host connects: the add waits for it, for a while.
func TestAddHostSaysLate(t *testing.T) {
	out := false
	for _, c := range []struct {
		name  string
		says  bool // that Claude is signed out, 2 s after
		after time.Duration
		toast string
	}{
		{"signed out", true, 2 * time.Second, ""},
		{"never sure", false, hostSettles, "sb3 added: connected"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, attn := addModel(t, 160, 40)
			m, _ = adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
			addedWith(t, api, attn, &model.HostTmux{Version: "3.5a", Starts: true}, nil)
			run := m.runs.add["sb3"]
			attn.last().ended <- nil
			<-run.ended
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				if c.says {
					time.AfterFunc(2*time.Second, func() {
						api.mu.Lock()
						defer api.mu.Unlock()
						api.hosts[len(api.hosts)-1].Harnesses = []model.HostHarness{{ID: model.HarnessClaude, SignedIn: &out, Hooks: true}}
					})
				}
				_, read := m.onAddEnded(addEndedMsg{run})
				next, _ := m.Update(read())
				took := time.Since(began)
				if signs := len(openerOf(next.(Model)).signIns) == 1; signs != c.says || lastToast(next.(Model)) != c.toast || took < c.after || took > c.after+time.Second {
					t.Errorf("after %s, signs in %v, toasts %q; want it after %s", took, signs, toastTexts(next.(Model)), c.after)
				}
			})
		})
	}
}

// The terminal is never taken from what you went on to since: only where you
// are still on the host you added, as you were, nothing open, typed or begun
// since. Elsewhere, and where no sign-in helps, a toast says what is next.
func TestAddHostSignsInOnlyWhereAsked(t *testing.T) {
	newTmux, oldTmux := &model.HostTmux{Version: "3.5a", Starts: true}, &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}
	const next = "sb3 connected: N signs Claude in there"
	in, out := true, false
	does := func(pressed ...string) func(t *testing.T, m Model) Model {
		return func(t *testing.T, m Model) Model {
			for _, key := range pressed {
				m = press(t, m, key)
			}
			return m
		}
	}
	for _, c := range []struct {
		name  string
		since func(t *testing.T, m Model) Model
		tmux  *model.HostTmux
		in    *bool
		toast string // "" where Claude is signed in there
		found []string
	}{
		{"nothing", does(), newTmux, &out, "", nil},
		{"away and back", does("k", "j"), newTmux, &out, "", nil},
		{"another host selected", does("k"), newTmux, &out, next, nil},
		{"its details, shown since", does("d"), newTmux, &out, next, nil},
		{"its details and back", does("d", "esc"), newTmux, &out, "", nil},
		{"its agents, a search being typed", does("enter", "/", "f"), newTmux, &out, next, nil},
		{"the board", does("esc"), newTmux, &out, next, nil},
		{"the palette", does(":"), newTmux, &out, next, nil},
		{"the keys", does("?"), newTmux, &out, next, nil},
		{"an agent being opened", func(_ *testing.T, m Model) Model {
			m.opening = &opening{what: "Going to “token refresh”"}
			return m
		}, newTmux, &out, next, nil},
		{"a board in attn's own tmux", func(_ *testing.T, m Model) Model {
			openerOf(m).inAttnTmux = true
			return m
		}, newTmux, &out, next, nil},
		{"signed in already", does(), newTmux, &in, "sb3 added: connected", nil},
		{"a tmux that starts none", does(), oldTmux, &out, "sb3 connected: tmux 3.4 there is too old for attn to start agents (3.5 or later)", nil},
		{"a tmux that starts none, its Claude signed out by its doctor alone yet", does(), oldTmux, nil,
			"sb3 connected: tmux 3.4 there is too old for attn to start agents (3.5 or later); attn doctor --host sb3 has 1 thing to look at", []string{foundSignedOut}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, attn := addModel(t, 160, 40)
			m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
			m = c.since(t, m)
			addedWith(t, api, attn, c.tmux, c.in, c.found...)
			_, _, _, typing := m.typing()
			was := m.opening
			m = ends(t, m, cmd, attn, nil)
			if signs := len(openerOf(m).signIns) == 1; signs != (c.toast == "") || lastToast(m) != c.toast {
				t.Errorf("signs in %v, toasts %q, want %q", signs, toastTexts(m), c.toast)
			}
			if _, _, _, still := m.typing(); still != typing || c.toast != "" && m.opening != was {
				t.Errorf("a search being typed %v, was %v; opening %+v", still, typing, m.opening)
			}
		})
	}
}

// The hosts as they were read before the daemon went don't say how Claude
// stands on the host added: the toast says what its doctor did.
func TestAddHostDaemonGone(t *testing.T) {
	out := false
	m, api, attn := addModel(t, 160, 40)
	m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
	addedWith(t, api, attn, &model.HostTmux{Version: "3.5a", Starts: true}, &out, foundSignedOut)
	m = serve(t, m, api, func() {})
	api.mu.Lock()
	api.hostsErr = errors.New("the daemon is gone")
	api.mu.Unlock()
	if m = ends(t, m, cmd, attn, nil); len(openerOf(m).signIns) != 0 || lastToast(m) != "sb3 connected: N signs Claude in there" {
		t.Errorf("%d sign-ins, toasts %q", len(openerOf(m).signIns), toastTexts(m))
	}
}

// Where you went on to something else, an add's toast says what is next
// there: N signs Claude in, by the key as you bound it, or the command where
// it has none; or the tmux there, which starts no agents, promising none.
// What the toast says already isn't a thing left to look at.
func TestAddHostSaysWhatIsNext(t *testing.T) {
	const signedOut, tooOld = foundSignedOut, foundTooOld
	newTmux, oldTmux := &model.HostTmux{Version: "3.5a", Starts: true}, &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"}
	in, out := true, false
	for _, c := range []struct {
		name  string
		tmux  *model.HostTmux
		in    *bool
		found []string
		keys  map[string][]string
		toast string
	}{
		{"signed in", newTmux, &in, nil, nil, "sb3 added: connected"},
		{"signed out", newTmux, &out, []string{signedOut}, nil, "sb3 connected: N signs Claude in there"},
		{"signed out, by its doctor alone yet", newTmux, nil, []string{signedOut}, nil, "sb3 connected: N signs Claude in there"},
		{"signed out, and more", newTmux, &out, []string{signedOut, "! git  none"}, nil, "sb3 connected: N signs Claude in there; attn doctor --host sb3 has 1 thing to look at"},
		{"another key", newTmux, &out, []string{signedOut}, map[string][]string{keys.New: {"n"}}, "sb3 connected: n signs Claude in there"},
		{"no key", newTmux, &out, []string{signedOut}, map[string][]string{keys.New: {}}, "sb3 connected: attn host signin sb3 signs Claude in there"},
		{"tmux too old", oldTmux, &in, []string{tooOld}, nil, "sb3 connected: tmux 3.4 there is too old for attn to start agents (3.5 or later)"},
		{"tmux too old, signed out", oldTmux, &out, []string{tooOld, signedOut}, nil,
			"sb3 connected: tmux 3.4 there is too old for attn to start agents (3.5 or later); attn doctor --host sb3 has 1 thing to look at"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, attn := addModel(t, 160, 40)
			if c.keys != nil {
				m = serve(t, m, api, func() { api.keys = yourKeys(c.keys) })
			}
			m, cmd := adds(t, typedIn(t, switchBy(t, m, "A"), "sb3"), "sb3")
			m = press(t, m, "k")
			addedWith(t, api, attn, c.tmux, c.in, c.found...)
			if m = ends(t, m, cmd, attn, nil); lastToast(m) != c.toast || m.toasts[len(m.toasts)-1].kind != toastOK {
				t.Errorf("toasts %q, want %q", toastTexts(m), c.toast)
			}
		})
	}
}
