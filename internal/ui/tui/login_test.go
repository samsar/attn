package tui

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

const (
	// tooManyLab is lab cutting ssh off as it offered it one key after another,
	// as the daemon says it, and tooManyVM an add of vm that failed so, as attn
	// host add does.
	tooManyLab = "needs you: ssh offers ops@lab.example more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config, " +
		"or attn host login lab --no-keys asks you"
	tooManyVM = "needs you: ssh offers dev@vm.example more keys than it allows: set IdentitiesOnly yes (and the key to use, if any) for it in your ssh config"
	// deniedLab is lab needing a login, as the daemon says it, and deniedVM an
	// add of vm by ssh that failed for one, as attn host add does.
	deniedLab = "needs you: ssh can't log in to ops@lab.example by itself (ops@lab.example: Permission denied (publickey,password).): attn host login lab asks you"
	deniedVM  = "needs you: ssh can't log in to dev@vm.example by itself (dev@vm.example: Permission denied (publickey,password).)"
)

// labOf is lab as api serves it, to be changed under its lock.
func labOf(api *fakeAPI) *model.Host {
	api.hosts = slices.Clone(api.hosts)
	return &api.hosts[slices.IndexFunc(api.hosts, func(h model.Host) bool { return h.Name == "lab" })]
}

// logInModel is Hosts at w×h holding someHosts, lab offline as it needs a
// login, and selected.
func logInModel(t *testing.T, w, h int) (Model, *fakeAPI, *fakeOpener) {
	t.Helper()
	m, api := hostsModel(t, w, h, false)
	m = serve(t, m, api, func() { lab := labOf(api); lab.NeedsLogin, lab.Why = true, deniedLab })
	return onHost(t, switchBy(t, m, "3"), "lab"), api, openerOf(m)
}

// logsInBy is m after key, which hands its terminal to a login, asked for as
// asked.
func logsInBy(t *testing.T, m Model, key, asked, host string) Model {
	t.Helper()
	here := openerOf(m)
	n := len(here.logIns)
	m, cmd := pressCmd(t, m, key)
	if len(here.logIns) != n+1 || here.opened[len(here.opened)-1] != asked || cmd == nil || m.opening == nil || m.opening.what != "Logging in to "+host {
		t.Fatalf("%s: opened %q, opening %+v, toasts %q", key, here.opened, m.opening, toastTexts(m))
	}
	return m
}

// runsLogin is how a login of m's failed add ends where its command is
// script.
func (m Model) runsLogin(t *testing.T, script string) error {
	t.Helper()
	h := terminal.NewLogin(t.Context(), logIn{host: m.adds[0].name, add: &m.adds[0].hostToAdd}.login(), []string{"/bin/sh", "-c", script})
	h.SetStdout(io.Discard)
	h.SetStderr(io.Discard)
	return h.Run()
}

// logBack is m once its login of l ended well and the hosts were read.
func logBack(t *testing.T, m Model, l logIn) Model {
	t.Helper()
	next, cmd := m.Update(loggedInMsg{logIn: l})
	for _, msg := range msgsOf(cmd) {
		if read, ok := msg.(settledMsg); ok {
			next, _ = next.(Model).Update(read)
			return next.(Model)
		}
	}
	t.Fatal("the hosts weren't read")
	return m
}

// A host that needs a login says so in its STATUS, whole in its details, with
// what does it; N there, at every level, hands the board's terminal to it, as
// the palette's row does, and the status bar says so. Once the host is
// connected, the board says it is, still on it.
func TestHostLogsIn(t *testing.T) {
	m, api, here := logInModel(t, 160, 40)
	if got := rowLine(t, m, "lab"); !strings.HasPrefix(got, "lab offline 1h 1 (◌ 1) linux/arm64 ops@lab.example needs a login") || strings.Contains(got, "ssh can't") {
		t.Errorf("the row %q", got)
	}
	for key, want := range map[string][]string{
		"":      {" N log in "},
		"enter": nil, // its agents' own keys fill the bar
		"d": {" N log in ", "why needs you: ssh can't log in to ops@lab.example by itself (ops@lab.example: Permission denied (publickey,password).): attn host login lab asks you",
			"fix N logs in, as attn host login lab does"},
	} {
		at := m
		if key != "" {
			at = switchBy(t, m, key)
		}
		screen := strings.ReplaceAll(words(at), " │ │ ", " ")
		for _, w := range want {
			if !strings.Contains(screen, w) {
				t.Errorf("after %q, no %q: %s", key, w, screen)
			}
		}
		if strings.Contains(screen, "new agent on") || strings.Contains(screen, "attn doctor") {
			t.Errorf("after %q, more than the login: %s", key, screen)
		}
		logsInBy(t, at, "N", "login lab", "lab")
	}
	none := serve(t, m, api, func() { api.f.Board.Columns[2].Rows[0].Host = "" })
	if screen := words(switchBy(t, none, "enter")); !strings.Contains(screen, "no agents on lab: it needs a login: N logs in there") || !strings.Contains(screen, " N log in ") {
		t.Errorf("its agents, none: %s", screen)
	}
	unbound := serve(t, m, api, func() { api.keys = yourKeys(map[string][]string{keys.New: {}}) })
	if screen := words(switchBy(t, unbound, "d")); !strings.Contains(screen, "fix attn host login lab") {
		t.Errorf("without N: %s", screen)
	}

	m = logsInBy(t, m, "N", "login lab", "lab")
	if again, cmd := pressCmd(t, m, "N"); cmd != nil || lastToast(again) != "Still logging in to lab: one at a time, so that did nothing" || len(here.logIns) != 4 {
		t.Errorf("N again: %q, %d logins", lastToast(again), len(here.logIns))
	}
	api.mu.Lock()
	lab := labOf(api)
	lab.State, lab.Why, lab.NeedsLogin = model.HostConnected, "", false
	api.mu.Unlock()
	m = logBack(t, m, logIn{host: "lab"})
	if m.picker != nil || m.opening != nil || !m.onHosts() || m.hostSelected().Name != "lab" ||
		!slices.Equal(toastTexts(m), []string{"lab connected: N starts an agent there"}) || m.toasts[0].kind != toastOK {
		t.Errorf("logged in: on %s, picker %+v, opening %+v, toasts %q", m.hostSelected().Name, m.picker, m.opening, toastTexts(m))
	}
}

// A host that ssh offers more keys than it allows says so, whole in its
// details, your ssh config's remedy first; N there, the palette's row, and A
// on an add that failed so, log in offering it none.
func TestLogInWithoutKeys(t *testing.T) {
	m, api, here := logInModel(t, 160, 40)
	m = serve(t, m, api, func() { lab := labOf(api); lab.TooManyKeys, lab.Why = true, tooManyLab })
	if screen := strings.ReplaceAll(words(switchBy(t, m, "d")), " │ │ ", " "); !strings.Contains(screen, "why "+tooManyLab) ||
		!strings.Contains(screen, "fix N logs in, as attn host login lab --no-keys does") {
		t.Errorf("its details: %s", screen)
	}
	logsInBy(t, m, "N", "login lab --no-keys", "lab")
	open := typePalette(t, press(t, m, ":"), "log in")
	if it, _ := open.command.selected(); it.detail != "here, as attn host login lab --no-keys" {
		t.Errorf("the palette's row: %+v", it)
	}
	logsInBy(t, open, "enter", "login lab --no-keys", "lab")
	changed := serve(t, open, api, func() { labOf(api).TooManyKeys = false })
	if ran, cmd := pressCmd(t, changed, "enter"); cmd != nil || ran.opening != nil || len(here.logIns) != 2 {
		t.Error("the row ran, the login it named no longer the one needed")
	}

	m, _, attn := sshModel(t, 160, 40)
	m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	attn.last().sayErr(t, "attn: vm: "+tooManyVM+", or attn host login vm --ssh dev@vm.example --no-keys asks you")
	failed := ends(t, m, cmd, attn, errExit1)
	if a := failed.adds; len(a) != 1 || a[0].failed != tooManyVM || !a[0].needsLogin || !a[0].noKeys {
		t.Errorf("adds %+v", a)
	}
	if screen := strings.ReplaceAll(words(press(t, failed, "d")), " │ │ ", " "); !strings.Contains(screen, "fix A, with vm selected, logs in, offering it none of your keys, and tries again") {
		t.Errorf("its details: %s", screen)
	}
	logsInBy(t, failed, "A", "login vm --ssh dev@vm.example --no-keys", "vm")
}

// The daemon dials the host as the login ends, which takes a moment: the
// board waits until it no longer needs a login, ten seconds at most, and says
// how it stands then.
func TestLogInSettles(t *testing.T) {
	to := func(state model.HostState, why string) func(api *fakeAPI) {
		return func(api *fakeAPI) { lab := labOf(api); lab.State, lab.Why, lab.NeedsLogin = state, why, false }
	}
	for _, c := range []struct {
		name  string
		do    func(api *fakeAPI)
		kind  toastKind
		says  string
		after time.Duration
	}{
		{"connected", to(model.HostConnected, ""), toastOK, "lab connected: N starts an agent there", 2 * time.Second},
		{"connected, Claude not signed in", func(api *fakeAPI) {
			to(model.HostConnected, "")(api)
			labOf(api).Harnesses = []model.HostHarness{{ID: model.HarnessClaude, SignedIn: new(false)}}
		}, toastOK, "lab connected: N signs Claude in there", 2 * time.Second},
		{"connected, no tmux", func(api *fakeAPI) {
			to(model.HostConnected, "")(api)
			labOf(api).Tmux = &model.HostTmux{Why: "not installed"}
		}, toastOK, "lab connected", 2 * time.Second},
		{"upgrading", to(model.HostUpgrading, "upgrading attn there"), toastInfo, "Logged in to lab: it isn't connected yet", 2 * time.Second},
		{"something else wrong", to(model.HostOffline, "ssh couldn't reach ops@lab.example: Connection refused"), toastErr,
			"Logged in to lab, but lab offline since 10:42:07 (ssh couldn't reach ops@lab.example: Connection refused)", 2 * time.Second},
		{"gone", func(api *fakeAPI) { api.hosts = api.hosts[:1] }, toastErr, "attn holds no lab any more", 2 * time.Second},
		{"still needing one", func(*fakeAPI) {}, toastInfo, "Logged in to lab: it isn't connected yet", hostSettles},
		{"unreadable", func(api *fakeAPI) { api.hostsErr = errors.New("the daemon is gone") }, toastErr,
			"Logged in to lab, but attn can't tell whether it is connected: the daemon is gone", hostSettles},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, api, _ := logInModel(t, 120, 32)
			m = logsInBy(t, m, "N", "login lab", "lab")
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				at := 2100 * time.Millisecond
				if c.name == "unreadable" {
					at = 0
				}
				time.AfterFunc(at, func() {
					api.mu.Lock()
					defer api.mu.Unlock()
					c.do(api)
				})
				synctest.Wait()
				m = logBack(t, m, logIn{host: "lab"})
				if took := time.Since(began); took < c.after || took > c.after+time.Second {
					t.Errorf("read the hosts for %s, want %s", took, c.after)
				}
				if m.opening != nil || !m.onHosts() || len(m.toasts) != 1 || m.toasts[0].kind != c.kind || lastToast(m) != c.says {
					t.Errorf("opening %+v, toasts %+v; want %q", m.opening, m.toasts, c.says)
				}
			})
		})
	}
}

// loginFailedAdd is m with an add of vm by ssh that failed as ssh couldn't
// log in there by itself.
func loginFailedAdd(t *testing.T, m Model, attn *fakeAttn) Model {
	t.Helper()
	m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
	attn.last().sayErr(t, "attn: vm: "+deniedVM+": attn host login vm --ssh dev@vm.example asks you")
	return ends(t, m, cmd, attn, errExit1)
}

// An add by ssh that failed for want of a login is a failed row whose why is
// that, less the command's word on attn host login: its details say that A
// logs in, as the status bar does, and A on it, in Hosts, hands the terminal
// to a login of its destination. That one ended well, the same add runs again
// at once; left or failed, the row stays as it was, a toast saying so.
func TestAddHostLogsIn(t *testing.T) {
	m, _, attn := sshModel(t, 160, 40)
	failed := loginFailedAdd(t, m, attn)
	if a := failed.adds; len(a) != 1 || a[0].failed != deniedVM || !a[0].needsLogin || a[0].newKey != "" {
		t.Errorf("adds %+v", a)
	}
	if toast := lastToast(failed); toast != "Couldn't add vm: "+deniedVM {
		t.Errorf("the toast %q", toast)
	}
	if foot := words(failed); !strings.Contains(foot, " A log in ") || strings.Contains(foot, "add a host") {
		t.Errorf("the status bar: %s", foot)
	}
	failed.toasts = nil
	details := press(t, failed, "d")
	screen := strings.ReplaceAll(words(details), " │ │ ", " ")
	if want := "why " + deniedVM + " fix A, with vm selected, logs in and tries again X clears this row"; !strings.Contains(screen, want) || strings.Contains(screen, "attn host login") {
		t.Errorf("its details lack %q: %s", want, screen)
	}
	ran := len(attn.ran)
	for _, at := range []Model{failed, details} {
		at = logsInBy(t, at, "A", "login vm --ssh dev@vm.example", "vm")
		if at.hostForm != nil || len(attn.ran) != ran {
			t.Errorf("A: form %+v, ran %q", at.hostForm, attn.last().args)
		}
		for _, c := range []struct {
			err  error
			kind toastKind
			says string
		}{
			{&terminal.HandoverError{Left: true, Err: errors.New("exit status 130")}, toastInfo, "vm still needs a login"},
			{at.runsLogin(t, "exit 255"), toastErr, "ssh didn't log in: a wrong password or code, or it couldn't reach vm; " +
				"A tries again, and attn host login vm --ssh dev@vm.example in a terminal shows what ssh says"},
			{errors.New("take the board's terminal back: input/output error"), toastErr, "Couldn't log in to vm: take the board's terminal back: input/output error"},
		} {
			next, _ := at.Update(loggedInMsg{host: "vm", add: &at.adds[0].hostToAdd, err: c.err})
			if back := next.(Model); back.opening != nil || len(attn.ran) != ran || len(back.adds) != 1 || back.adds[0].failed != deniedVM ||
				len(back.toasts) != 1 || back.toasts[0].kind != c.kind || lastToast(back) != c.says {
				t.Errorf("%v: ran %d more, adds %+v, toasts %+v; want %q", c.err, len(attn.ran)-ran, back.adds, back.toasts, c.says)
			}
		}
	}

	old := logsInBy(t, failed, "A", "login vm --ssh dev@vm.example", "vm")
	old.oldBuild = true
	next, _ := old.Update(loggedInMsg{host: "vm", add: &old.adds[0].hostToAdd})
	if back := next.(Model); len(attn.ran) != ran || back.adds[0].failed != deniedVM || lastToast(back) != "attn was upgraded: quit and reopen the board to add a host" {
		t.Errorf("attn upgraded meanwhile: ran %d more, adds %+v, toasts %q", len(attn.ran)-ran, back.adds, toastTexts(back))
	}

	at := logsInBy(t, details, "A", "login vm --ssh dev@vm.example", "vm")
	next, cmd := at.Update(loggedInMsg{host: "vm", add: &at.adds[0].hostToAdd})
	again := next.(Model)
	if cmd == nil || len(attn.ran) != ran+1 || strings.Join(attn.last().args, " ") != "host add vm ssh dev@vm.example --hooks" || again.adding() != "vm" || again.opening != nil {
		t.Errorf("logged in: ran %q, adding %q, opening %+v", attn.last().args, again.adding(), again.opening)
	}
	if got := rowLine(t, again, "vm"); !strings.HasPrefix(got, "vm adding") {
		t.Errorf("logged in: the row %q", got)
	}
}

// A failure that isn't for a login to the host asked for opens the form
// again, its why whole.
func TestAddHostOtherLogins(t *testing.T) {
	for _, why := range []string{
		"needs you: ssh can't log in to dev@vm by itself (Permission denied (publickey).): attn host login vm --ssh dev@vm asks you",
		"needs you: ssh can't log in to dev@vm.example by itself (Permission denied (publickey).): add your key to your agent (ssh-add), or run ssh dev@vm.example once by hand",
		tooManyVM,
		"needs you: dev@vm.example's host key has changed since ssh last saw it: find out why, then run ssh dev@vm.example once by hand",
		"installing it there: exit status 1: Permission denied",
	} {
		m, _, attn := sshModel(t, 160, 40)
		m, cmd := adds(t, typedIn(t, sshForm(t, m), "dev@vm.example"), "vm")
		attn.last().sayErr(t, "attn: vm: "+why)
		m = ends(t, m, cmd, attn, errExit1)
		if m.adds[0].failed != why || m.adds[0].needsLogin {
			t.Errorf("%s: %+v", why, m.adds[0])
		}
		if again := press(t, m, "A"); again.hostForm == nil || len(openerOf(m).logIns) != 0 {
			t.Errorf("%s: A opened no form", why)
		}
	}
}

// What a login shows stays on the terminal: the board says why one failed in
// attn's own words, never ssh's, and that you left one you did.
func TestLogInSaysWhy(t *testing.T) {
	const secret = "h0rse-battery"
	for _, c := range []struct{ name, logs, says string }{
		{"wrong three times", `printf '` + secret + `: Permission denied (password).\r\n' >&2; exit 255`,
			"ssh didn't log in: a wrong password or code, or it couldn't reach lab; N tries again, and attn host login lab in a terminal shows what ssh says"},
		{"attn's refusal", `echo "attn: lab: asleep since 10:42" >&2; exit 1`, "Couldn't log in to lab: lab: asleep since 10:42"},
		{"another status", `printf '` + secret + `' >&2; exit 3`, "Couldn't log in to lab: it ended with exit status 3: attn host login lab in a terminal shows more"},
		{"left", `exit 130`, "lab still needs a login"},
		{"left by a signal", `kill -INT $$`, "lab still needs a login"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, _, here := logInModel(t, 120, 32)
			here.logs = c.logs
			m = logsInBy(t, m, "N", "login lab", "lab")
			var out bytes.Buffer
			here.logIns[0].SetStdout(&out)
			next, _ := m.Update(loggedInMsg{host: "lab", err: here.logIns[0].Run()})
			if m = next.(Model); m.opening != nil || !slices.Equal(toastTexts(m), []string{c.says}) {
				t.Errorf("toasts %q, want %q", toastTexts(m), c.says)
			}
			if screen := ansi.Strip(out.String()); !strings.Contains(screen, "Logging in to lab") || !strings.Contains(screen, "what you type goes to ssh alone. ctrl+c goes back to the board.") {
				t.Errorf("the terminal shows %q", screen)
			}
		})
	}
}

// Where the board can't log in, it says what does, or when it can.
func TestLogInRefused(t *testing.T) {
	m, _, here := logInModel(t, 120, 32)
	here.inAttnTmux = true
	if at, cmd := pressCmd(t, m, "N"); cmd != nil || at.opening != nil ||
		lastToast(at) != "attn host login lab logs in there: run it in another terminal, as the board can't hand over this one" {
		t.Errorf("in attn's own tmux: %q", lastToast(at))
	}
	m.disconnectedAt = testNow
	if at, cmd := pressCmd(t, m, "N"); cmd != nil || at.opening != nil || lastToast(at) != "The daemon is out of reach: logging in to lab works once it's back" {
		t.Errorf("the daemon out of reach: %q", lastToast(at))
	}
}

// The palette logs in to the host selected as it opened, where it needs it;
// elsewhere it has no such row. Once the host needs it no more, or another is
// selected, the row says so and does nothing.
func TestPaletteLogsIn(t *testing.T) {
	m, api, here := logInModel(t, 120, 32)
	row := func(m Model) (paletteItem, bool) {
		i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == logInRow })
		if i < 0 {
			return paletteItem{}, false
		}
		return m.command.items[i], true
	}
	for _, host := range []string{model.HostLocal, "box", "gpu", "fresh"} {
		if it, ok := row(press(t, onHost(t, press(t, m, "g"), host), ":")); ok {
			t.Errorf("the palette on %s offers %q", host, it.label)
		}
	}
	if it, ok := row(press(t, press(t, m, "esc"), ":")); ok {
		t.Errorf("the palette on the board offers %q", it.label)
	}
	open := typePalette(t, press(t, m, ":"), "log in")
	if it, ok := open.command.selected(); !ok || it.label != "Log in to lab" || it.detail != "here, as attn host login lab" || it.why != "" {
		t.Fatalf("selected %+v", it)
	}
	golden(t, "login_palette_120x32", open)
	for why, change := range map[string]func(){
		"it no longer needs it":    func() { labOf(api).NeedsLogin = false },
		"it is no longer selected": func() { api.hosts = api.hosts[:1] },
	} {
		was := api.hosts
		at := serve(t, open, api, change)
		if it, _ := row(at); it.why != why {
			t.Errorf("%q, want %q", it.why, why)
		}
		if ran, cmd := pressCmd(t, at, "enter"); cmd != nil || ran.opening != nil || len(here.logIns) != 0 {
			t.Errorf("%s: the row ran", why)
		}
		serve(t, open, api, func() { api.hosts = was })
	}
	moved := open
	moved.hosts = slices.DeleteFunc(slices.Clone(open.hosts), func(h model.Host) bool { return h.Name == "lab" })
	if ran, cmd := pressCmd(t, moved, "enter"); cmd != nil || ran.opening != nil || len(here.logIns) != 0 {
		t.Error("the row ran on a host no longer selected")
	}
	logsInBy(t, open, "enter", "login lab", "lab")
}

// A host that needs a login and its details, and an add that failed for one
// and its details; at 120×32 and 80×24.
func TestLogInGolden(t *testing.T) {
	for _, size := range [][2]int{{120, 32}, {80, 24}} {
		w, h := size[0], size[1]
		at := func(name string) string { return fmt.Sprintf("login_%s_%dx%d", name, w, h) }
		m, _, _ := logInModel(t, w, h)
		golden(t, at("host"), m)
		golden(t, at("host_details"), press(t, m, "d"))

		m, _, attn := sshModel(t, w, h)
		failed := loginFailedAdd(t, m, attn)
		golden(t, at("add"), failed)
		failed.toasts = nil
		golden(t, at("add_details"), press(t, failed, "d"))
	}
}
