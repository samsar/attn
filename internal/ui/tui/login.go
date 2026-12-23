package tui

import (
	"errors"
	"slices"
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
// for want of it, is to add.
type logIn struct {
	host string
	add  *hostToAdd
}

// dest is where ssh reaches a host attn doesn't hold yet, "" for one it does.
func (l logIn) dest() string {
	if l.add == nil {
		return ""
	}
	return l.add.dest
}

type (
	// loggedInMsg: the board has its terminal back from the login; err is why
	// it failed, or that it was left, and held as backMsg's.
	loggedInMsg struct {
		logIn
		err  error
		held bool
	}
	// logInReadMsg is the hosts read once a login of host ended well, as soon
	// as it no longer needed one, or the last read of the wait.
	logInReadMsg struct {
		host string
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
	h, err := m.here.Login(m.ctx, l.host, l.dest())
	switch {
	case errors.Is(err, terminal.ErrCantOpen):
		m.addToast(toastErr, terminal.LoginCommand(l.host, l.dest())+" logs in there: run it in another terminal, as the board can't hand over this one")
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
		m.addToast(notLoggedIn(msg))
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
		func(read hostsRead) bool { return read.err == nil && !needsLogin(read.hosts.Hosts, msg.host) },
		func(read hostsRead) tea.Msg { return logInReadMsg{msg.host, read} }))
	return next, tea.Batch(fetch, read)
}

// notLoggedIn says why msg's login failed, or that you left it.
func notLoggedIn(msg loggedInMsg) (toastKind, string) {
	h, ok := errors.AsType[*terminal.HandoverError](msg.err)
	switch {
	case ok && h.Left:
		return toastInfo, msg.host + " still needs a login"
	case ok:
		return toastErr, "Couldn't log in to " + msg.host + ": " + textutil.Clean(h.Said, maxSaidRunes)
	}
	return toastErr, "Couldn't log in to " + msg.host + ": " + cleanErr(msg.err)
}

// needsLogin reports whether host, of hosts, says it needs a login. After
// one that ended well it says so until the daemon's dial is over.
func needsLogin(hosts []model.Host, host string) bool {
	return slices.ContainsFunc(hosts, func(h model.Host) bool { return h.Name == host && h.NeedsLogin })
}

// onLogInRead says how the login left its host: connected, and what N does
// there next, or not, and why.
func (m Model) onLogInRead(msg logInReadMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	m.takeRead(msg.hostsRead)
	r, held := m.hostNamed(msg.host)
	switch {
	case msg.err != nil:
		m.addToast(toastErr, "Logged in to "+msg.host+", but attn can't tell whether it is connected: "+cleanErr(msg.err))
	case !held:
		m.addToast(toastErr, "attn holds no "+msg.host+" any more")
	case r.State == model.HostConnected:
		m.addToast(toastOK, m.connectedWords(r.Host))
	case r.NeedsLogin, r.State == model.HostUpgrading:
		m.addToast(toastInfo, "Logged in to "+msg.host+": it isn't connected yet")
	default:
		m.addToast(toastErr, "Logged in to "+msg.host+", but "+cantStartOn(r.Host))
	}
	return m, nil
}

// connectedWords says h is connected, and what N does there, where it does
// anything.
func (m Model) connectedWords(h model.Host) string {
	next := m.keys.says(keys.New, "starts an agent there")
	switch {
	case cantStartOn(h) != "", tmuxStartsNone(h):
		next = ""
	case toSignIn(h) != "":
		next = m.keys.says(keys.New, signsInWords(toSignIn(h)))
	}
	if next == "" {
		return h.Name + " connected"
	}
	return h.Name + " connected: " + next
}

// needsLoginOf reports whether why, attn host add's failure for dest, is a
// login ssh can't do there by itself (needs you: ssh can't log in to dev@vm
// by itself (…): attn host login vm --ssh dev@vm asks you), and is why less
// the command, which here is A. Any other why is as it was.
func needsLoginOf(why, dest string) (needs bool, shown string) {
	if dest == "" || !strings.HasPrefix(why, "needs you: ssh can't log in to "+dest+" by itself") {
		return false, why
	}
	if i := strings.LastIndex(why, ": attn host login "); i >= 0 {
		why = why[:i]
	}
	return true, why
}

// ── The palette ─────────────────────────────────────────────────────────

// hostToLogIn is the host the palette logs ssh in to: the one selected in
// Hosts as it opens, where it needs a login, else "".
func (m Model) hostToLogIn() string {
	if r := m.hostRowSelected(); m.onHosts() && r.notHeld() == "" && r.NeedsLogin {
		return r.Name
	}
	return ""
}

// logInItems is the palette's row that logs ssh in to the host that needed
// it as the palette opened, as signInItems is a sign-in's.
func (m Model) logInItems() []paletteItem {
	name := m.command.logIn
	if name == "" {
		return nil
	}
	it := newItem(kindAction, logInRow, "Log in to "+name, "", []string{"login", "ssh", "password", "passphrase", "code", "host"})
	it.detail = "here, as " + terminal.LoginCommand(name, "")
	switch {
	case !m.onHosts() || m.hostRowSelected().Name != name:
		it.why = "it is no longer selected"
	case m.hostToLogIn() != name:
		it.why = "it no longer needs it"
	}
	return []paletteItem{it}
}
