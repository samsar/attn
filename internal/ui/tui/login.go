package tui

import (
	"cmp"
	"errors"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// Logging ssh in to a host from the board (docs/ui.md, Hosts): the board
// hands its terminal to attn host login, as it does to a sign-in of Claude,
// and there ssh asks you itself for a password, a key's passphrase or a
// one-time code; what you type is ssh's alone. A on an add that failed for
// want of a login does it, then runs that add again; N in Hosts does on a
// host that needs one, as a palette row does, and the board then reads the
// hosts until the daemon, which dials that one at once, says how it went.

// logInRow is the palette's row that logs ssh in to the host selected.
const logInRow = "log_in"

// logIn is a login of host: one the daemon holds, or one add, which failed
// for want of it, is to add. noKeys has ssh offer it none of your keys, as it
// allows fewer than ssh offers.
type logIn struct {
	host   string
	add    *hostToAdd
	noKeys bool
}

// login is l as the terminal it is lent runs it.
func (l logIn) login() terminal.Login {
	t := terminal.Login{Host: l.host, NoKeys: l.noKeys}
	if l.add != nil {
		t.Dest = l.add.dest
	}
	return t
}

type (
	// loggedInMsg: the board has its terminal back from the login; err is why
	// it failed, or that it was left, and held as backMsg's.
	loggedInMsg struct {
		logIn
		err  error
		held bool
	}
	// settledMsg is the hosts read once you did what ssh to host needed, a
	// login, or its key replaced, as soon as it no longer needed it, or the
	// last read of the wait.
	settledMsg struct {
		host  string
		login bool
		hostsRead
	}
)

// logInTo hands the board's terminal to l, one at a time with Enter, o, b, s
// and N; where it can't, a toast says why.
func (m Model) logInTo(l logIn) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	if !m.disconnectedAt.IsZero() {
		m.addToast(toastErr, "The daemon is out of reach: logging in to "+l.host+" works once it's back")
		return m, nil
	}
	h, err := m.here.Login(m.ctx, l.login())
	switch {
	case errors.Is(err, terminal.ErrCantOpen):
		m.addToast(toastErr, l.login().Command()+" logs in there: run it in another terminal, as the board can't hand over this one")
		return m, nil
	case err != nil:
		m.addToast(toastErr, "Couldn't log in to "+l.host+": "+cleanErr(err))
		return m, nil
	}
	return m.lendScreen(h, "Logging in to "+l.host, "ssh asks for what "+l.host+" wants, and what you type goes to ssh alone.",
		func(err error, held bool) tea.Msg { return loggedInMsg{l, err, held} })
}

// onLoggedIn takes the terminal back, as onBack does. After a login that
// ended well, the add it was for runs again, or the board sees whether its
// host connects; after one you left, or that failed, all is as it was, a
// toast saying so.
func (m Model) onLoggedIn(msg loggedInMsg) (tea.Model, tea.Cmd) {
	fetch := m.takeBack(msg.held)
	if msg.err != nil {
		m.addToast(m.notLoggedIn(msg))
		return m, fetch
	}
	if msg.add != nil {
		if why := m.cantAdd(); why != "" {
			m.addToast(toastErr, why)
			return m, fetch
		}
		next, cmd := m.addAgain(*msg.add)
		return next, tea.Batch(fetch, cmd)
	}
	next, read := m.begin("Seeing whether "+msg.host+" connects", m.readUntil(
		func(read hostsRead) bool { return read.err == nil && !read.named(msg.host).NeedsLogin },
		func(read hostsRead) tea.Msg { return settledMsg{msg.host, true, read} }))
	return next, tea.Batch(fetch, read)
}

// notLoggedIn says why msg's login failed, or that you left it; for ssh's
// own failure, the likely causes, what tries again, and the command that
// shows which it was.
func (m Model) notLoggedIn(msg loggedInMsg) (toastKind, string) {
	h, ok := errors.AsType[*terminal.HandoverError](msg.err)
	switch {
	case ok && h.Left:
		return toastInfo, msg.host + " still needs a login"
	case ok && h.BySSH():
		again := m.keys.says(keys.New, "tries again")
		if msg.add != nil {
			again = m.keys.says(keys.AddHost, "tries again")
		}
		if again != "" {
			again += ", and "
		}
		return toastErr, h.Said + "; " + again + msg.login().Command() + " in a terminal shows what ssh says"
	case ok:
		return toastErr, "Couldn't log in to " + msg.host + ": " + textutil.Clean(h.Said, maxSaidRunes)
	}
	return toastErr, "Couldn't log in to " + msg.host + ": " + cleanErr(msg.err)
}

// onSettled says how what you did left msg's host: connected, and what N does
// there next, or not, and why. After a login, one needed still is that one,
// its dial not over; after a key was replaced, it is what comes next.
func (m Model) onSettled(msg settledMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	m.takeRead(msg.hostsRead)
	r, held := m.hostNamed(msg.host)
	did := "Replaced " + msg.host + "'s key"
	if msg.login {
		did = "Logged in to " + msg.host
	}
	switch {
	case msg.err != nil:
		m.addToast(toastErr, did+", but attn can't tell whether it is connected: "+cleanErr(msg.err))
	case !held:
		m.addToast(toastErr, "attn holds no "+msg.host+" any more")
	case r.State == model.HostConnected:
		m.addToast(toastOK, m.connectedWords(r.Host))
	case r.NeedsLogin && !msg.login:
		m.addToast(toastInfo, did+": "+cmp.Or(m.keys.says(keys.New, logsIn), "it needs a login"))
	case r.NeedsLogin, r.KeyChanged, r.State == model.HostUpgrading:
		m.addToast(toastInfo, did+": it isn't connected yet")
	default:
		m.addToast(toastErr, did+", but "+m.cantStartOn(r.Host))
	}
	return m, nil
}

// connectedWords says h is connected, and what N does there, where it does
// anything.
func (m Model) connectedWords(h model.Host) string {
	next := m.keys.says(keys.New, "starts an agent there")
	switch {
	case m.cantStartOn(h) != "", tmuxStartsNone(h):
		next = ""
	case m.toSignIn(h) != "":
		next = m.keys.says(keys.New, signsInWords(m.toSignIn(h)))
	}
	if next == "" {
		return h.Name + " connected"
	}
	return h.Name + " connected: " + next
}

// needsLoginOf reports whether why, attn host add's failure for dest, is a
// login ssh can't do there by itself (needs you: ssh can't log in to dev@vm
// by itself (…): attn host login vm --ssh dev@vm asks you), or one that
// offers none of your keys (needs you: ssh offers dev@vm more keys than it
// allows: …, or attn host login vm --ssh dev@vm --no-keys asks you), and is
// why less the command, which here is A. Any other why is as it was.
func needsLoginOf(why, dest string) (needs, noKeys bool, shown string) {
	if dest == "" {
		return false, false, why
	}
	noKeys = strings.HasPrefix(why, "needs you: ssh offers "+dest+" more keys than it allows")
	if !noKeys && !strings.HasPrefix(why, "needs you: ssh can't log in to "+dest+" by itself") {
		return false, false, why
	}
	before, _, named := strings.CutLast(why, "attn host login ")
	if !named {
		return false, false, why // a login of attn's wouldn't last, so its remedy is yours
	}
	return true, noKeys, strings.TrimRight(strings.TrimSuffix(before, "or "), ":, ")
}

// ── The palette ─────────────────────────────────────────────────────────

// hostToLogIn is the login the host selected in Hosts needs, which N does,
// as does the palette's row; none (false) where it needs none.
func (m Model) hostToLogIn() (logIn, bool) {
	r := m.hostRowSelected()
	if !m.onHosts() || r.notHeld() != "" || !r.NeedsLogin {
		return logIn{}, false
	}
	return logIn{host: r.Name, noKeys: r.TooManyKeys}, true
}

// logInItems is the palette's row that logs ssh in to the host that needed
// it as the palette opened, as signInItems is a sign-in's.
func (m Model) logInItems() []paletteItem {
	l := m.command.logIn
	if l == (logIn{}) {
		return nil
	}
	name := l.host
	it := newItem(kindAction, logInRow, "Log in to "+name, "", []string{"login", "ssh", "password", "passphrase", "code", "host"})
	it.detail = "here, as " + l.login().Command()
	switch now, _ := m.hostToLogIn(); {
	case !m.onHosts() || m.hostRowSelected().Name != name:
		it.why = "it is no longer selected"
	case now != l:
		it.why = "it no longer needs it"
	}
	return []paletteItem{it}
}
