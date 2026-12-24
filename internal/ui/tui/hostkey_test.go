package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

const (
	wasKey = "SHA256:BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	// changedLab is lab refused for a key that changed, as the daemon says it;
	// bothOf what attn host key and attn host add say of one, of a
	// destination, without a terminal, and changedOf that less the command's
	// word on its flag; and replacedLab what it says of lab's, replaced.
	changedLab  = "needs you: ops@lab.example's host key has changed since ssh last saw it: attn host key lab shows both, and asks"
	changedOf   = "needs you: %s's host key changed: ED25519 " + wasKey + ", now ED25519 " + vmKey + ". A rebuilt machine has a new key; so does someone in between"
	replacedLab = "lab: ops@lab.example's host key replaced in ~/.ssh/known_hosts by ED25519 " + vmKey + "; the file as it was is ~/.ssh/known_hosts.attn-1"
	bothOf      = changedOf + "; if it is the host's, --replace-host-key " + vmKey + " replaces it"
)

// keyModel is Hosts at w×h holding someHosts, lab offline as its key changed,
// and selected, whose board runs attn's commands through the fake returned.
func keyModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeAttn) {
	t.Helper()
	m, api, attn := addModel(t, w, h)
	m = serve(t, m, api, func() { lab := labOf(api); lab.KeyChanged, lab.Why = true, changedLab })
	return onHost(t, m, "lab"), api, attn
}

// asksKey is m after key had attn host key look at lab's, which said both.
func asksKey(t *testing.T, m Model, attn *fakeAttn, key string) Model {
	t.Helper()
	m, cmd := acts(t, m, key, "lab")
	attn.last().sayErr(t, "attn: lab: "+fmt.Sprintf(bothOf, "ops@lab.example"))
	return endsAct(t, m, cmd, attn, errExit1)
}

// keyBox is the words of the form that asks to replace a key.
func keyBox(m Model) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(m.keyFormBox(*m.keyForm)), "▌", " ")), " ")
}

// A host whose key changed says so in its STATUS, whole in its details, with
// what replaces it, and the status bar says N does; where N has no key, the
// command is named.
func TestAChangedKeyIsSaid(t *testing.T) {
	m, api, _ := keyModel(t, 160, 40)
	if got := rowLine(t, m, "lab"); !strings.HasPrefix(got, "lab offline 1h 1 (◌ 1) linux/arm64 ops@lab.example host key changed") {
		t.Errorf("the row %q", got)
	}
	if screen := words(m); !strings.Contains(screen, " N replace its key ") || strings.Contains(screen, "new agent on") {
		t.Errorf("the status bar: %s", screen)
	}
	details := strings.ReplaceAll(words(press(t, m, "d")), " │ │ ", " ")
	for _, w := range []string{" N replace its key ", "why " + changedLab, "fix N shows both keys, and asks, as attn host key lab does"} {
		if !strings.Contains(details, w) {
			t.Errorf("its details lack %q: %s", w, details)
		}
	}
	none := serve(t, m, api, func() { api.f.Board.Columns[2].Rows[0].Host = "" })
	if screen := words(press(t, none, "enter")); !strings.Contains(screen, "no agents on lab: its host key changed: N shows both, and asks") {
		t.Errorf("its agents, none: %s", screen)
	}
	unbound := serve(t, m, api, func() { api.keys = yourKeys(map[string][]string{keys.New: {}}) })
	if screen := words(press(t, unbound, "d")); !strings.Contains(screen, "fix attn host key lab") {
		t.Errorf("without N: %s", screen)
	}
}

// N on it has attn host key fetch the key it has now, its row saying so, then
// asks: both keys whole, and the host typed as you reach it. Enter on
// anything else does nothing, and neither does a paste by itself. Then attn
// host key replaces it, naming the key shown, and the board says whether the
// host connected.
func TestReplaceAHostKey(t *testing.T) {
	m, api, attn := keyModel(t, 160, 40)
	checking, cmd := acts(t, m, "N", "lab")
	if got := strings.Join(attn.last().args, " "); got != "host key lab" {
		t.Errorf("N ran attn %s", got)
	}
	if got := rowLine(t, checking, "lab"); !strings.HasPrefix(got, "lab checking 0s ") || !strings.Contains(got, "fetching the key it has now") {
		t.Errorf("the row, looking: %q", got)
	}
	if at := press(t, checking, "A"); lastToast(at) != "Still checking lab's key: one host at a time" {
		t.Errorf("A meanwhile: %q", lastToast(at))
	}
	attn.last().sayErr(t, "attn: lab: "+fmt.Sprintf(bothOf, "ops@lab.example"))
	m = endsAct(t, checking, cmd, attn, errExit1)
	const asks = "Replace lab's host key ops@lab.example's host key changed since ssh last saw it. was ED25519 " + wasKey + " now ED25519 " + vmKey +
		" A rebuilt machine has a new key; so does someone in between. Check the new one against the host's own before you trust it. Type lab.example to trust the new key:"
	if m.keyForm == nil || len(m.toasts) != 0 || keyBox(m) != asks+" esc cancel" {
		t.Fatalf("asked %+v, toasts %q\n%s\nwant\n%s", m.keyForm, toastTexts(m), keyBox(m), asks)
	}

	for _, typed := range []string{"", "y", "lab", "ops@lab.example", "LAB.example", "lab.example2"} {
		wrong := typedIn(t, m, typed)
		if at, cmd := pressCmd(t, wrong, "enter"); at.keyForm == nil || at.act != nil || cmd != nil || len(attn.ran) != 1 {
			t.Errorf("Enter on %q replaced the key", typed)
		}
	}
	pasted := run(t, m, func() tea.Msg { return tea.PasteMsg{Content: "lab.example\n"} })
	if pasted.keyForm == nil || len(attn.ran) != 1 || keyBox(pasted) != asks+" lab.example enter replace it esc cancel" {
		t.Errorf("pasted: %s, %d commands ran", keyBox(pasted), len(attn.ran))
	}
	if at := press(t, typedIn(t, m, "lab.example"), "esc"); at.keyForm != nil || len(attn.ran) != 1 || !at.onHosts() {
		t.Errorf("Esc: asking %+v, %d commands ran", at.keyForm, len(attn.ran))
	}

	m, cmd = acts(t, pasted, "enter", "lab")
	if got := strings.Join(attn.last().args, " "); got != "host key lab --replace-host-key "+vmKey || m.keyForm != nil {
		t.Errorf("Enter ran attn %s, asking %+v", got, m.keyForm)
	}
	if got := rowLine(t, m, "lab"); !strings.HasPrefix(got, "lab replacing 0s ") {
		t.Errorf("the row, replacing: %q", got)
	}
	attn.last().say(t, replacedLab)
	api.mu.Lock()
	lab := labOf(api)
	lab.State, lab.Why, lab.KeyChanged = model.HostConnected, "", false
	api.mu.Unlock()
	m = endsAct(t, m, cmd, attn, nil)
	if m.opening != nil || m.act != nil || !slices.Equal(toastTexts(m), []string{"lab connected: N starts an agent there"}) {
		t.Errorf("replaced: opening %+v, doing %+v, toasts %q", m.opening, m.act, toastTexts(m))
	}
}

// Enter replaces a key only on a screen that shows both whole: each on a line
// of its own, or its fingerprint under its type. One that can't hold the form
// says it needs a larger one, and Enter there does nothing.
func TestTheKeyFormFits(t *testing.T) {
	m, _, attn := keyModel(t, 160, 40)
	asked := typedIn(t, asksKey(t, m, attn, "N"), "lab.example")
	for _, c := range []struct {
		w, h  int
		shows bool
	}{
		{160, 40, true}, {80, 24, true}, {69, 24, true}, {68, 24, true}, {60, 24, true}, {50, 24, true}, {minWidth, 30, true},
		{80, 16, true}, {80, 15, false}, {80, 10, false}, {50, 12, false}, {minWidth, minHeight, false}, {minWidth - 1, 40, false},
	} {
		at := asked
		at.w, at.h = c.w, c.h
		screen := ansi.Strip(at.render())
		if n := lipgloss.Height(screen); n > c.h {
			t.Fatalf("%d×%d: %d lines", c.w, c.h, n)
		}
		// The box's own cells, its lines joined, so a wrapped fingerprint is whole.
		var joined strings.Builder
		for line := range strings.Lines(screen) {
			if _, in, ok := strings.Cut(line, "▌"); ok {
				in, _, _ = strings.Cut(in, "│")
				joined.WriteString(strings.TrimSpace(in))
			}
		}
		both := strings.Contains(joined.String(), wasKey) && strings.Contains(joined.String(), vmKey) &&
			strings.Contains(screen, "replace it") && strings.Contains(joined.String(), "Type lab.example to trust")
		ran := len(attn.ran)
		after := press(t, at, "enter")
		if replaced := len(attn.ran) > ran; both != c.shows || replaced != c.shows || (after.keyForm == nil) != c.shows {
			t.Errorf("%d×%d: both keys shown %v, replaced %v, want %v\n%s", c.w, c.h, both, replaced, c.shows, screen)
		}
		if small := strings.Contains(screen, "Both keys don't fit"); small != (!c.shows && !at.tooSmall()) {
			t.Errorf("%d×%d: it says it needs a larger window: %v\n%s", c.w, c.h, small, screen)
		}
	}
}

// How a look at a key, or its replacing, ends otherwise.
func TestReplaceAHostKeyOtherwise(t *testing.T) {
	const trusted = "ops@lab.example's host key is one you trust, ED25519 " + vmKey + ": there is nothing to replace"
	t.Run("one you trust", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		m, cmd := acts(t, m, "N", "lab")
		attn.last().say(t, "lab: "+trusted)
		if m = endsAct(t, m, cmd, attn, nil); m.keyForm != nil || lastToast(m) != "lab: "+trusted {
			t.Errorf("asked %+v, toast %q", m.keyForm, lastToast(m))
		}
	})
	t.Run("not fetched", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		m, cmd := acts(t, m, "N", "lab")
		attn.last().sayErr(t, "attn: lab: ssh couldn't fetch ops@lab.example's host key: Connection refused")
		if m = endsAct(t, m, cmd, attn, errExit1); m.keyForm != nil || lastToast(m) != "Couldn't check lab's key: ssh couldn't fetch ops@lab.example's host key: Connection refused" {
			t.Errorf("asked %+v, toast %q", m.keyForm, lastToast(m))
		}
	})
	t.Run("not started", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		attn.err = errors.New("no attn")
		if m = press(t, m, "N"); m.act != nil || lastToast(m) != "Couldn't check lab's key: no attn" {
			t.Errorf("doing %+v, toast %q", m.act, lastToast(m))
		}
	})
	t.Run("you went elsewhere", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		m, cmd := acts(t, m, "N", "lab")
		m = press(t, m, "g")
		attn.last().sayErr(t, "attn: lab: "+fmt.Sprintf(bothOf, "ops@lab.example"))
		if m = endsAct(t, m, cmd, attn, errExit1); m.keyForm != nil || lastToast(m) != "lab's key changed: N on it in Hosts shows both" {
			t.Errorf("asked %+v, toast %q", m.keyForm, lastToast(m))
		}
	})
	t.Run("another by then", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		m = typedIn(t, asksKey(t, m, attn, "N"), "lab.example")
		m, cmd := acts(t, m, "enter", "lab")
		why := strings.Replace(fmt.Sprintf(changedOf, "ops@lab.example"), vmKey+".", "SHA256:"+strings.Repeat("C", 43)+", not "+vmKey+", which you said to trust.", 1)
		attn.last().sayErr(t, "attn: lab: "+why+"; if it is the host's, --replace-host-key SHA256:"+strings.Repeat("C", 43)+" replaces it")
		if m = endsAct(t, m, cmd, attn, errExit1); m.keyForm != nil || m.opening != nil || lastToast(m) != "Couldn't replace lab's key: "+why {
			t.Errorf("asked %+v, toast %q", m.keyForm, lastToast(m))
		}
	})
	t.Run("trusted by then", func(t *testing.T) {
		m, _, attn := keyModel(t, 160, 40)
		m, cmd := acts(t, typedIn(t, asksKey(t, m, attn, "N"), "lab.example"), "enter", "lab")
		attn.last().say(t, "lab: "+trusted)
		if m = endsAct(t, m, cmd, attn, nil); m.opening != nil || lastToast(m) != "lab: "+trusted {
			t.Errorf("opening %+v, toast %q", m.opening, lastToast(m))
		}
	})
	t.Run("replaced, a login next", func(t *testing.T) {
		m, api, attn := keyModel(t, 160, 40)
		m, cmd := acts(t, typedIn(t, asksKey(t, m, attn, "N"), "lab.example"), "enter", "lab")
		api.mu.Lock()
		lab := labOf(api)
		lab.KeyChanged, lab.NeedsLogin, lab.Why = false, true, deniedLab
		api.mu.Unlock()
		attn.last().say(t, replacedLab)
		if m = endsAct(t, m, cmd, attn, nil); lastToast(m) != "Replaced lab's key: N logs in there" {
			t.Errorf("toast %q", lastToast(m))
		}
	})
}

// The form closes, saying so, once its host leaves the hosts, is reached
// elsewhere, its key is refused no more, or it can't be reached at all, which
// says nothing of its key; a read that changes none of
// those leaves it, and what was typed.
func TestTheKeyFormGoesStale(t *testing.T) {
	m, api, attn := keyModel(t, 160, 40)
	asked := typedIn(t, asksKey(t, m, attn, "N"), "lab.ex")
	if same := serve(t, asked, api, func() {}); same.keyForm == nil || same.keyForm.typed.value() != "lab.ex" {
		t.Errorf("a read closed the form: %+v", same.keyForm)
	}
	was := api.hosts
	outOfReach := *labOf(api)
	outOfReach.KeyChanged, outOfReach.Why = false, "ssh: connection timed out"
	for name, c := range map[string]struct {
		change func()
		says   string
	}{
		"gone":           {func() { api.hosts = api.hosts[:1] }, "attn holds no lab any more"},
		"elsewhere":      {func() { labOf(api).SSH = "ops@other" }, "lab is reached elsewhere now: nothing is replaced"},
		"trusted by now": {func() { lab := labOf(api); lab.KeyChanged, lab.State = false, model.HostConnected }, "ssh no longer refuses lab's key: nothing is replaced"},
		"a login next":   {func() { lab := labOf(api); lab.KeyChanged, lab.NeedsLogin = false, true }, "ssh no longer refuses lab's key: nothing is replaced"},
		"out of reach": {func() { *labOf(api) = outOfReach },
			Model{}.cantStartOn(outOfReach) + ": nothing is replaced"},
	} {
		if at := serve(t, asked, api, c.change); at.keyForm != nil || lastToast(at) != c.says {
			t.Errorf("%s: asking %+v, toast %q", name, at.keyForm, lastToast(at))
		}
		api.hosts = was
	}
}

// failedKeyAdd is m with an add of vm by ssh that failed for a key that
// changed.
func failedKeyAdd(t *testing.T, m Model, attn *fakeAttn) Model {
	t.Helper()
	m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	attn.last().sayErr(t, "attn: vm: "+fmt.Sprintf(bothOf, "dev@vm.example"))
	return ends(t, m, cmd, attn, errExit1)
}

// An add that failed for a key that changed shows both in its why, less the
// command's word on its flag. A on it asks at once, and once the host is
// typed the same add runs again, trusting that key alone.
func TestAddHostReplacesAKey(t *testing.T) {
	m, _, attn := sshModel(t, 160, 40)
	failed := failedKeyAdd(t, m, attn)
	why := fmt.Sprintf(changedOf, "dev@vm.example")
	if a := failed.adds; len(a) != 1 || a[0].failed != why || a[0].changed == nil || a[0].newKey != "" || a[0].needsLogin || lastToast(failed) != "Couldn't add vm: "+why {
		t.Fatalf("adds %+v, toast %q", a, lastToast(failed))
	}
	if foot := words(failed); !strings.Contains(foot, " A replace its key ") {
		t.Errorf("the status bar: %s", foot)
	}
	details := press(t, failed, "d")
	if screen := strings.ReplaceAll(words(details), " │ │ ", " "); !strings.Contains(screen, "fix A, with vm selected, asks whether to trust the new key, and tries again") || strings.Contains(screen, "--replace") {
		t.Errorf("its details: %s", screen)
	}
	for at, sel := range map[string]Model{"the hosts": failed, "its details": details} {
		ran := len(attn.ran)
		asked := press(t, sel, "A")
		if asked.keyForm == nil || len(attn.ran) != ran || !strings.Contains(keyBox(asked), "Type vm.example to trust the new key:") {
			t.Fatalf("A in %s: asking %+v, %d commands ran", at, asked.keyForm, len(attn.ran)-ran)
		}
		if left := press(t, asked, "esc"); left.keyForm != nil || len(attn.ran) != ran || left.adds[0].failed != why {
			t.Errorf("Esc in %s: asking %+v, adds %+v", at, left.keyForm, left.adds)
		}
		again, _ := adds(t, typedIn(t, asked, "vm.example"), "vm")
		if got := strings.Join(attn.last().args, " "); got != "host add vm ssh dev@vm.example --hooks --replace-host-key "+vmKey || again.keyForm != nil {
			t.Errorf("Enter in %s: ran %q, asking %+v", at, got, again.keyForm)
		}
	}
}

// Only a whole key of the host asked for is read from what a command says.
func TestKeyChangeOf(t *testing.T) {
	const dest = "dev@vm.example"
	why := fmt.Sprintf(bothOf, dest)
	two := strings.Replace(why, ", now ", ", RSA "+vmKey+", now ", 1)
	for _, c := range []struct {
		name, why, dest string
		old             int
	}{
		{"one old", why, dest, 1},
		{"two old", two, dest, 2},
		{"another host's", why, "dev@vm", 0},
		{"no destination", why, "", 0},
		{"cut off", why[:120], dest, 0},
		{"no new one", strings.Replace(why, "now ED25519 SHA256:", "now ED25519 ", 1), dest, 0},
		{"the daemon's words", changedLab, "ops@lab.example", 0},
	} {
		got, shown, ok := keyChangeOf(c.why, c.dest)
		if ok != (c.old > 0) || len(got.old) != c.old || ok && (got.fingerprint() != vmKey || strings.Contains(shown, "--replace")) || !ok && shown != c.why {
			t.Errorf("%s: %+v, %q, %v", c.name, got, shown, ok)
		}
	}
}

// The palette replaces the key of the host selected as it opened, as N does;
// elsewhere it has no such row, and once that is no longer so the row says
// why and does nothing.
func TestPaletteReplacesAKey(t *testing.T) {
	m, api, attn := keyModel(t, 120, 32)
	row := func(m Model) (paletteItem, bool) {
		i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == replaceKeyRow })
		if i < 0 {
			return paletteItem{}, false
		}
		return m.command.items[i], true
	}
	if it, ok := row(press(t, onHost(t, press(t, m, "g"), "box"), ":")); ok {
		t.Errorf("the palette on box offers %q", it.label)
	}
	open := typePalette(t, press(t, m, ":"), "host key")
	if it, ok := open.command.selected(); !ok || it.label != "Replace lab's host key" || it.detail != "once you have seen both, as attn host key lab" || it.why != "" {
		t.Fatalf("selected %+v", it)
	}
	golden(t, "hostkey_palette_120x32", open)
	was := api.hosts
	for why, change := range map[string]func(){
		"ssh no longer refuses it":                func() { lab := labOf(api); lab.KeyChanged, lab.State = false, model.HostConnected },
		"it isn't connected, and not for its key": func() { labOf(api).KeyChanged = false },
		"it is no longer selected":                func() { api.hosts = api.hosts[:1] },
	} {
		at := serve(t, open, api, change)
		if it, _ := row(at); it.why != why {
			t.Errorf("%q, want %q", it.why, why)
		}
		if ran := press(t, at, "enter"); ran.act != nil || len(attn.ran) != 0 {
			t.Errorf("%s: the row ran", why)
		}
		api.hosts = was
	}
	if acts(t, open, "enter", "lab"); strings.Join(attn.last().args, " ") != "host key lab" {
		t.Errorf("ran %q", attn.last().args)
	}
}

// Quitting cuts a look at a key off at once, as it changes nothing, and lets
// a replacement end.
func TestHostKeyCutOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, _, attn := keyModel(t, 120, 32)
		var said []string
		say := func(words string) { said = append(said, words) }
		looking, _ := acts(t, m, "N", "lab")
		attn.last().interrupted = func() { attn.last().ended <- errExit1 }
		start := time.Now()
		if err := looking.runs.cutOff(say); err != nil || time.Since(start) != 0 || !slices.Equal(said, []string{"lab's key was being checked: nothing changed"}) {
			t.Errorf("looking: said %q after %s, %v", said, time.Since(start), err)
		}

		said = nil
		m, _ = acts(t, typedIn(t, asksKey(t, m, attn, "N"), "lab.example"), "enter", "lab")
		child := attn.last()
		child.say(t, replacedLab)
		time.AfterFunc(2*time.Second, func() { child.ended <- nil })
		if err := m.runs.cutOff(say); err != nil || len(child.signals) != 0 ||
			!slices.Equal(said, []string{"replacing lab's key, which may take 10s", "lab's key was replaced"}) {
			t.Errorf("replacing: said %q after %q, %v", said, child.signals, err)
		}
	})
}

// A host whose key changed, its details, the form and the form with the host
// typed; and an add that failed for one, its details and its form; at 120×32
// and 80×24.
func TestHostKeyGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		w, h := size[0], size[1]
		at := func(name string) string { return fmt.Sprintf("hostkey_%s_%dx%d", name, w, h) }
		m, _, attn := keyModel(t, w, h)
		golden(t, at("host"), m)
		golden(t, at("host_details"), press(t, m, "d"))
		asked := asksKey(t, m, attn, "N")
		golden(t, at("asks"), asked)
		golden(t, at("typed"), typedIn(t, asked, "lab.example"))

		m, _, attn = sshModel(t, w, h)
		failed := failedKeyAdd(t, m, attn)
		golden(t, at("add"), failed)
		failed.toasts = nil
		golden(t, at("add_details"), press(t, failed, "d"))
		golden(t, at("add_asks"), press(t, failed, "A"))
	}
}
