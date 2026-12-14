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
// read, with the command that goes on.
func signedBack(t *testing.T, m Model, then signInFor, err error) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(signedInMsg{host: "fresh", then: then, err: err})
	m = next.(Model)
	if cmd == nil || m.opening == nil || m.opening.what != "Seeing whether Claude is signed in on fresh" {
		t.Fatalf("back: opening %+v", m.opening)
	}
	for _, msg := range msgsOf(cmd) {
		read, ok := msg.(signInReadMsg)
		if !ok {
			continue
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
	for _, c := range []struct {
		name    string
		err     error
		reading func(api *fakeAPI)
		kind    toastKind
		says    string
		waits   bool // until the wait runs out
	}{
		{"left", failed(""), nil, toastInfo, "Claude still isn't signed in on fresh", false},
		{"failed", failed("OAuth error: invalid code"), nil, toastErr, "Couldn't sign Claude in on fresh: OAuth error: invalid code", false},
		{"ended well, the host unmoved", nil, nil, toastErr,
			"Claude's sign-in ended well, but fresh still says it isn't signed in: attn doctor --host fresh says more", true},
		{"offline", nil, func(api *fakeAPI) {
			h := freshOf(api)
			h.State, h.Why, h.Harnesses = model.HostOffline, "ssh ended", nil
		}, toastErr, "attn can't tell whether Claude is signed in on fresh: fresh offline since 11:00:00 (ssh ended)", false},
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
				if took := time.Since(began); c.waits != (took >= signInSettles) || took > signInSettles+signInEvery {
					t.Errorf("read the hosts for %s", took)
				}
				if m.picker != nil || cmd != nil || m.opening != nil || !m.onHosts() || len(m.toasts) != 1 || m.toasts[0].kind != c.kind || lastToast(m) != c.says {
					t.Errorf("picker %+v, opening %+v, in Hosts %v, toasts %+v; want %q", m.picker, m.opening, m.onHosts(), m.toasts, c.says)
				}
			})
		})
	}
}

// The node asks Claude again as the sign-in ends, which takes a moment: the
// board goes on as soon as it says so, not by what it said before.
func TestSignInSettles(t *testing.T) {
	m, api, here := signInModel(t, 120, 32)
	m = signsInBy(t, m, here, "N")
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		time.AfterFunc(2*time.Second+100*time.Millisecond, func() {
			api.mu.Lock()
			defer api.mu.Unlock()
			signed(api, true)
		})
		m, _ = signedBack(t, m, signInToPick, nil)
		if took := time.Since(began); m.picker == nil || m.picker.host != "fresh" || took < 2*time.Second || took > 3*time.Second {
			t.Errorf("after %s, picker %+v, toasts %q", took, m.picker, toastTexts(m))
		}
	})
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
// by tab, and a folder of fresh's typed.
func pickerOnFresh(t *testing.T, m Model) Model {
	t.Helper()
	m = switchBy(t, press(t, m, "esc"), "N")
	for range len(m.hosts) + 1 {
		if m.picker.host == "fresh" {
			return typedIn(t, m, "~/keep")
		}
		m = press(t, m, "tab")
	}
	t.Fatalf("tab never came to fresh: %+v", m.picker.hosts)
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
		i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == signInRow })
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
// alone, never the link or the code.
func TestSignInSaysWhy(t *testing.T) {
	m, _, here := signInModel(t, 120, 32)
	here.signs = `printf 'https://claude.invalid/oauth/authorize?secret\r\n\r\nPaste code here if prompted > pasted-code\r\nOAuth error: invalid code\r\n'; exit 1`
	m = signsInBy(t, m, here, "N")
	var out bytes.Buffer
	here.signIns[0].SetStdout(&out)
	m, _ = signedBack(t, m, signInToPick, here.signIns[0].Run())
	if !strings.Contains(out.String(), "oauth/authorize?secret") || lastToast(m) != "Couldn't sign Claude in on fresh: OAuth error: invalid code" {
		t.Errorf("the terminal shows %q; the toast %q", out.String(), lastToast(m))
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

// An add's toast says what is next there: N signs Claude in, by the key as
// you bound it, or the command where it has none; or the tmux there, which
// starts no agents, promising none. What the toast says already isn't a
// thing left to look at.
func TestAddHostSaysWhatIsNext(t *testing.T) {
	const signedOut, tooOld = "✗ claude  claude 2.1.328 at /home/exedev/.local/bin/claude, not signed in: attn host signin sb3 signs it in",
		"✗ tmux    tmux 3.4 at /usr/bin/tmux is too old for attn to start agents (3.5 or later)"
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
			h := addedHost(model.HostConnected, "")
			h.Tmux, h.Harnesses = c.tmux, []model.HostHarness{{ID: model.HarnessClaude, Name: "Claude Code", SignedIn: c.in, Hooks: true}}
			api.mu.Lock()
			api.hosts = append(slices.Clone(api.hosts), h)
			api.mu.Unlock()
			attn.last().say(t, append([]string{"sb3: added to config.yaml; restarted the daemon; sb3 connected", "on sb3:"}, c.found...)...)
			if m = ends(t, m, cmd, attn, nil); lastToast(m) != c.toast || m.toasts[len(m.toasts)-1].kind != toastOK {
				t.Errorf("toasts %q, want %q", toastTexts(m), c.toast)
			}
		})
	}
}
