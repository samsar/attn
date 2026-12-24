package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// thirdOn has fresh say whether each harness there is signed in, the third
// harness among them: in, out, or nil where its node can't tell.
func thirdOn(claude, third *bool) func(api *fakeAPI) {
	return func(api *fakeAPI) {
		freshOf(api).Harnesses = []model.HostHarness{
			{ID: model.HarnessClaude, Name: "Claude Code", Version: "2.1.328", SignedIn: claude, Missing: claude == nil},
			{ID: adaptertest.ID, Name: "Third", Version: "1.1", SignedIn: third, Hooks: true},
		}
	}
}

// thirdModel is Hosts on fresh, its harnesses as says has them, and here,
// which the board hands its terminal to.
func thirdModel(t *testing.T, says func(*fakeAPI)) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	adaptertest.Add(t)
	m, api, here := signInModel(t, 120, 32)
	return serve(t, m, api, func() { says(api) }), api, here
}

// signsThirdIn checks that the board handed its terminal to the third
// harness's sign-in on fresh, by cmd.
func signsThirdIn(t *testing.T, m Model, cmd tea.Cmd, here *fakeOpener) {
	t.Helper()
	if cmd == nil || len(here.signIns) != 1 || here.opened[len(here.opened)-1] != "sign in fresh third" || m.opening == nil || m.opening.what != "Signing third in on fresh" ||
		!strings.Contains(ansi.Strip(here.signIns[0].Before), adaptertest.Facts.SignInHow) {
		t.Fatalf("opened %q, opening %+v, toasts %q", here.opened, m.opening, toastTexts(m))
	}
}

// thirdBack is m once that sign-in ended with err and the hosts were read,
// its host saying says by then.
func thirdBack(t *testing.T, m Model, api *fakeAPI, then signInFor, err error, says func(*fakeAPI)) (Model, tea.Cmd) {
	t.Helper()
	api.mu.Lock()
	says(api)
	api.mu.Unlock()
	next, cmd := m.Update(signedInMsg{host: "fresh", harness: adaptertest.ID, then: then, level: m.hostView.level, err: err})
	for _, msg := range msgsOf(cmd) {
		if read, ok := msg.(signInReadMsg); ok {
			next, cmd = next.Update(read)
			return next.(Model), cmd
		}
	}
	t.Fatal("the hosts weren't read")
	return m, nil
}

// A harness attn knows by its tables alone is signed in on a host as Claude
// is: N does it first where no harness there can run without, then opens the
// picker on it; the picker's Enter does it for the one you picked, then starts
// the agent; and the palette has a row for it beside Claude's.
func TestSignsAThirdHarnessIn(t *testing.T) {
	in, out := new(true), new(false)

	t.Run("N", func(t *testing.T) {
		m, api, here := thirdModel(t, thirdOn(nil, out))
		if words := m.hostProblems(m.hostSelected()); len(words) != 1 || words[0].short != "third not signed in" || words[0].long != "third isn't signed in there" {
			t.Errorf("wrong there: %+v", words)
		}
		if screen := ansi.Strip(switchBy(t, m, "enter").View().Content); !strings.Contains(screen, "no agents on fresh yet: N signs third in there") {
			t.Errorf("its agents say\n%s", screen)
		}
		if fixes := m.hostFixes(m.hostSelected()); !slices.Equal(fixes, []string{"N signs it in, as attn host signin fresh --harness third does"}) {
			t.Errorf("fixes %q", fixes)
		}
		m, cmd := pressCmd(t, m, "N")
		signsThirdIn(t, m, cmd, here)
		left, _ := thirdBack(t, m, api, signInToPick, &terminal.HandoverError{Left: true, Err: errors.New("exit status 130")}, thirdOn(nil, out))
		if left.picker != nil || !slices.Equal(toastTexts(left), []string{"third still isn't signed in on fresh"}) {
			t.Errorf("left: picker %+v, toasts %q", left.picker, toastTexts(left))
		}
		m, cmd = thirdBack(t, m, api, signInToPick, nil, thirdOn(nil, in))
		if m.picker == nil || m.picker.host != "fresh" || m.picker.harness != adaptertest.ID || cmd == nil || len(m.toasts) != 0 {
			t.Errorf("signed in: picker %+v, toasts %q", m.picker, toastTexts(m))
		}
		if problems := m.hostProblems(m.hostSelected()); len(problems) != 0 {
			t.Errorf("signed in, wrong there: %+v", problems)
		}
	})

	t.Run("the picker", func(t *testing.T) {
		m, api, here := thirdModel(t, thirdOn(in, out))
		m = press(t, pickerOnFresh(t, m), "shift+tab")
		if m.picker.harness != adaptertest.ID {
			t.Fatalf("picks %s", m.picker.harness)
		}
		m, cmd := pressCmd(t, m, "enter")
		signsThirdIn(t, m, cmd, here)
		m, cmd = thirdBack(t, m, api, signInToStart, nil, thirdOn(in, in))
		if m.picker != nil || m.opening == nil || cmd == nil {
			t.Fatalf("signed in: picker %+v, opening %+v", m.picker, m.opening)
		}
		if run(t, m, cmd); len(api.starts) != 1 || api.starts[0].Harness != adaptertest.ID || api.starts[0].Host != "fresh" {
			t.Errorf("started %+v", api.starts)
		}
	})

	t.Run("the palette", func(t *testing.T) {
		m, api, here := thirdModel(t, thirdOn(out, out))
		open := press(t, m, ":")
		var rows []string
		for _, it := range open.command.items {
			if _, ok := signInOf(it.name); ok {
				rows = append(rows, it.label)
			}
		}
		if !slices.Equal(rows, []string{"Sign in Claude on fresh", "Sign in third on fresh"}) {
			t.Errorf("offers %q", rows)
		}
		open = typePalette(t, open, "sign in third")
		if it, ok := open.command.selected(); !ok || it.label != "Sign in third on fresh" || it.detail != "here, as attn host signin fresh --harness third" {
			t.Fatalf("selected %+v", it)
		}
		moved := open
		moved.hosts = slices.Clone(open.hosts)
		moved.hosts[slices.IndexFunc(moved.hosts, func(h model.Host) bool { return h.Name == "fresh" })].Harnesses = nil
		if ran, cmd := pressCmd(t, moved, "enter"); cmd != nil || ran.opening != nil {
			t.Error("the row ran where it is needed no more")
		}
		m, cmd := pressCmd(t, open, "enter")
		signsThirdIn(t, m, cmd, here)
		m, _ = thirdBack(t, m, api, signInAlone, nil, thirdOn(out, in))
		if !slices.Equal(toastTexts(m), []string{"third is signed in on fresh"}) {
			t.Errorf("toasts %q", toastTexts(m))
		}
	})
}

// Where a host can't tell whether a harness is signed in after its sign-in
// ended well, the board says so: not that it is signed in, nor to sign in
// again, and an agent of it may start.
func TestASignInNoOneCanTellOf(t *testing.T) {
	const unsure = "third's sign-in on fresh ended well, but attn can't tell whether it is signed in"
	m, api, here := thirdModel(t, thirdOn(nil, new(false)))
	m, cmd := pressCmd(t, m, "N")
	signsThirdIn(t, m, cmd, here)
	back := func(then signInFor) (back Model) {
		synctest.Test(t, func(t *testing.T) { back, _ = thirdBack(t, m, api, then, nil, thirdOn(nil, nil)) })
		return back
	}
	for then, says := range map[signInFor]string{
		signInAlone: unsure,
		signInAdded: "fresh connected. " + unsure + ": N starts an agent there",
	} {
		if back := back(then); back.picker != nil || !slices.Equal(toastTexts(back), []string{says}) {
			t.Errorf("toasts %q, want %q", toastTexts(back), says)
		}
	}
	picking := back(signInToPick)
	if picking.picker == nil || len(picking.toasts) != 0 {
		t.Errorf("picker %+v, toasts %q", picking.picker, toastTexts(picking))
	}
	m = press(t, picking, "esc")
	if h := m.hostSelected(); m.toSignIn(h) != "" || len(m.hostProblems(h)) != 0 || len(m.hostFixes(h)) != 0 {
		t.Errorf("asks for a sign-in again: %q, %+v, %q", m.toSignIn(h), m.hostProblems(h), m.hostFixes(h))
	}
	if screen := ansi.Strip(switchBy(t, m, "d").View().Content); !strings.Contains(screen, "1.1 · attn can't tell whether it is signed in · attn's hooks in it") {
		t.Errorf("its details say\n%s", screen)
	}
}

// What a host's details say of a harness with one sign-in, and what stops one
// where attn has no terminal to sign it in.
func TestAThirdHarnessOnAHost(t *testing.T) {
	adaptertest.Add(t)
	third := model.HostHarness{ID: adaptertest.ID, Name: "Third", Version: "1.1", Hooks: true}
	ssh, local := model.Host{Name: "box", Kind: model.HostKindSSH}, model.Host{Name: model.HostLocal, Kind: model.HostKindLocal}
	with := func(in *bool, method string) model.HostHarness {
		hh := third
		hh.SignedIn, hh.Method = in, method
		return hh
	}
	for _, c := range []struct {
		on   model.Host
		hh   model.HostHarness
		want string
	}{
		{ssh, with(new(true), "device"), "1.1 · signed in (device) · attn's hooks in it"},
		{ssh, with(new(true), ""), "1.1 · signed in · attn's hooks in it"},
		{ssh, with(new(false), ""), "1.1 · not signed in · attn's hooks in it"},
		{ssh, third, "1.1 · attn can't tell whether it is signed in · attn's hooks in it"},
		{local, third, "1.1 · attn's hooks in it"},
	} {
		if got := otherWords(c.on, c.hh); got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
	lab := model.Host{Name: "lab", Kind: model.HostKindExec, State: model.HostConnected, Harnesses: []model.HostHarness{with(new(false), "")}}
	const want = "Third on lab isn't signed in: run third-cli login --device there, as attn reaches lab by its command alone"
	if got := (Model{}).cantStartOn(lab); got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// A host just added whose harnesses with one sign-in are signed out goes on to
// sign in the one its new agents use, by its node or its doctor alone; one
// that hasn't said yet is waited for.
func TestAddHostSignsTheThirdIn(t *testing.T) {
	m, _, _ := thirdModel(t, thirdOn(new(true), new(false)))
	fresh := m.hostSelected()
	found := heard{toLook: []string{"✗ third  at /usr/bin/third-cli · not signed in: attn host signin sb3 --harness third · attn's hooks in it"}}
	for _, c := range []struct {
		name string
		h    model.Host
		said heard
		def  string
		want string
	}{
		{"by its node", fresh, heard{}, "", adaptertest.ID},
		{"by its doctor alone yet", model.Host{Name: "sb3"}, found, "", adaptertest.ID},
		{"both, the first of them", withClaude(fresh, new(false)), found, "", model.HarnessClaude},
		{"both, new agents using the third", withClaude(fresh, new(false)), found, adaptertest.ID, adaptertest.ID},
		{"neither", model.Host{Name: "sb3", Harnesses: []model.HostHarness{{ID: adaptertest.ID, SignedIn: new(true)}}}, found, "", ""},
	} {
		m.status.Harnesses = []model.HarnessStatus{{ID: c.def, Default: true}}
		if got := m.needsSignIn(c.h, c.said); got != c.want {
			t.Errorf("%s: signs in %q, want %q", c.name, got, c.want)
		}
	}
	unsaid := fresh
	unsaid.Harnesses = []model.HostHarness{fresh.Harnesses[0], {ID: adaptertest.ID}}
	if !signInUnsaid([]model.Host{unsaid}, "fresh") || signInUnsaid([]model.Host{fresh}, "fresh") {
		t.Error("a harness that hasn't said whether it is signed in is waited for, and no other")
	}
}

func withClaude(h model.Host, in *bool) model.Host {
	h.Harnesses = slices.Clone(h.Harnesses)
	h.Harnesses[0].SignedIn = in
	return h
}
