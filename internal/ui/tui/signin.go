package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// Signing Claude in on a host from the board (docs/ui.md, Hosts): the board
// hands its terminal to attn host signin, as Enter does to attn attach,
// where Claude's own sign-in there prints a link and takes the code you
// paste. N in Hosts does it on a host whose Claude says it isn't signed in,
// then goes on to the folder picker; so does an add that ended well, for the
// host it added, where you still are on it, and stops there; so does Enter in the picker, then
// starting the agent; and a palette row does it alone. Once it ends, the
// board reads the hosts until that one says how its Claude stands. Of what
// the sign-in prints, the board keeps at most the line that says why it
// failed, for its toast.

// signInRow is the palette's row that signs Claude in on the host selected.
const signInRow = "sign_in"

const (
	// hostSettles bounds the wait, once a sign-in or a login (login.go) ended
	// well, for the host to say so: its node asks Claude again then, or the
	// daemon dials it, either of which takes a moment.
	hostSettles = 10 * time.Second
	// hostSettleEvery is how often the hosts are read meanwhile.
	hostSettleEvery = 300 * time.Millisecond
)

// signInFor is what a sign-in goes on to.
type signInFor int

const (
	signInAlone   signInFor = iota
	signInToPick            // the folder picker, on the host
	signInToStart           // an agent, in the folder picked
	signInAdded             // nothing, on the host just added: a toast says N starts an agent
)

// signIn is a sign-in of Claude on host, asked for that far into Hosts.
// added is what is still to say of the add it came from, "" for nothing.
type signIn struct {
	host  string
	then  signInFor
	level hostLevel
	added string
}

type (
	// signedInMsg: the board has its terminal back from the sign-in; err is
	// why it failed, or that it was left, and held as backMsg's.
	signedInMsg struct {
		signIn
		err  error
		held bool
	}
	// signInReadMsg is the hosts read once it ended with err, as soon as its
	// host no longer said it was signed out, or the last read of the wait.
	signInReadMsg struct {
		signIn
		hostsRead
		ended error
	}
)

// signsIn reports whether a sign-in from the board is what h's Claude
// needs: it says it isn't signed in, on a host with a terminal to do it in,
// which one config.yaml reaches by exec: lacks.
func signsIn(h model.Host) bool {
	return h.State == model.HostConnected && h.SignedOut(model.HarnessClaude) && (h.Kind != model.HostKindExec || h.Provider != "")
}

// signClaudeIn hands the board's terminal to s, one at a time with Enter,
// o, b, s and N. Where it can't, why says so, and nothing is handed over.
func (m Model) signClaudeIn(s signIn) (next Model, cmd tea.Cmd, why string) {
	if !m.disconnectedAt.IsZero() {
		return m, nil, "The daemon is out of reach: " + cmp.Or(m.keys.says(keys.New, "works"), "signing in works") + " once it's back"
	}
	return m.lendToSignIn(s)
}

// lendToSignIn is signClaudeIn, the daemon known to answer.
func (m Model) lendToSignIn(s signIn) (next Model, cmd tea.Cmd, why string) {
	h, err := m.here.SignIn(m.ctx, s.host)
	switch {
	case errors.Is(err, terminal.ErrCantOpen):
		return m, nil, "attn host signin " + s.host + " signs Claude in there: run it in another terminal, as the board can't hand over this one"
	case err != nil:
		return m, nil, "Couldn't sign Claude in on " + s.host + ": " + cleanErr(err)
	}
	what := "Signing Claude in on " + s.host
	next, cmd = m.lendScreen(h, what, "Open the link in your browser, then paste the code it gives you here.",
		func(err error, held bool) tea.Msg { return signedInMsg{signIn: s, err: err, held: held} })
	return next, cmd, ""
}

// lendScreen lends the board's terminal to h (lend), which does what and
// prints there itself: on the alternate screen, so nothing of it stays in the
// terminal's scrollback, under what it does, how it goes on (how), and the
// way back.
func (m Model) lendScreen(h *terminal.Handover, what, how string, back func(err error, held bool) tea.Msg) (Model, tea.Cmd) {
	held := m.syncs && m.out != nil
	h.Before, h.After = ansi.SetModeAltScreenSaveCursor+ansi.EraseEntireScreen+ansi.CursorHomePosition+
		ansi.NewStyle().Bold().Styled(what)+"\r\n"+how+" ctrl+c goes back to the board.\r\n\r\n", ""
	if held {
		h.Before += ansi.ResetModeSynchronizedOutput // the board's frame was held until this one
	} else {
		h.After = ansi.ResetModeAltScreenSaveCursor
	}
	return m.lend(h, what, held, func(err error) tea.Msg { return back(err, held) })
}

// signInAlone signs Claude in on host and goes on to nothing.
func (m Model) signInAlone(host string) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	next, cmd, why := m.signClaudeIn(signIn{host: host, then: signInAlone})
	if why != "" {
		next.addToast(toastErr, why)
	}
	return next, cmd
}

// signInAfter is the sign-in that run goes on to, as N on the host it added
// would, its command having ended well and the hosts read since: where that
// is what Claude there needs, as its node or its doctor says, an agent could
// start there after, and you are still on it among the hosts, where its add
// left you, with nothing else begun. Elsewhere there is none (false): the
// terminal is never taken from what you went on to.
func (m Model) signInAfter(run *addRun) (signIn, bool) {
	s := signIn{host: run.host.name, then: signInAdded, level: hostsLevel}
	if m.opening != nil || !m.stillOn(s) {
		return signIn{}, false
	}
	h, said := m.hostSelected(), run.said.read()
	if !signsIn(h) && (h.SignedIn(model.HarnessClaude) || !said.signedOut()) || tmuxStartsNone(h) {
		return signIn{}, false
	}
	if left := said.findings(s.host, isSignedOut); left != "" {
		s.added = s.host + " added: connected" + left
	}
	return s, true
}

// onSignedIn takes the terminal back, as onBack does, and sees how the
// host's Claude stands.
func (m Model) onSignedIn(msg signedInMsg) (tea.Model, tea.Cmd) {
	fetch := m.takeBack(msg.held)
	if msg.added != "" {
		m.addToast(toastOK, msg.added)
	}
	next, read := m.begin("Seeing whether Claude is signed in on "+msg.host, m.readSignIn(msg.signIn, msg.err))
	return next, tea.Batch(fetch, read)
}

// readSignIn reads the hosts once s ended: until its host says how its
// Claude stands now (settled), or, where the sign-in failed or was left
// (ended), once.
func (m Model) readSignIn(s signIn, ended error) tea.Cmd {
	return m.readUntil(func(read hostsRead) bool { return ended != nil || read.err == nil && settled(read.hosts.Hosts, s.host) },
		func(read hostsRead) tea.Msg { return signInReadMsg{s, read, ended} })
}

// readUntil reads the hosts until done with a read, for hostSettles at most,
// and hands the last on.
func (m Model) readUntil(done func(hostsRead) bool, then func(hostsRead) tea.Msg) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, hostSettles)
		defer cancel()
		read := hostsRead{err: context.DeadlineExceeded}
		for {
			hosts, err := api.Hosts(ctx)
			if err == nil || read.err != nil {
				read = hostsRead{hosts, err}
			}
			if done(read) {
				return then(read)
			}
			select {
			case <-ctx.Done():
				return then(read)
			case <-time.After(hostSettleEvery):
			}
		}
	}
}

// settled reports whether host, of hosts, has no more to say of a sign-in
// that ended well: it says its Claude is signed in, or it won't say, refused
// or held no more. One that says it isn't may not have asked Claude again
// yet; one whose connection dropped is dialed again at once, and says so as
// it connects.
func settled(hosts []model.Host, host string) bool {
	i := slices.IndexFunc(hosts, func(h model.Host) bool { return h.Name == host })
	return i < 0 || hosts[i].State == model.HostRefused || hosts[i].State == model.HostConnected && hosts[i].SignedIn(model.HarnessClaude)
}

// onSignInRead goes on to what the sign-in was for, where its host's Claude
// is signed in now; else you are where you were, told why.
func (m Model) onSignInRead(msg signInReadMsg) (tea.Model, tea.Cmd) {
	m.endOpening()
	m.takeRead(msg.hostsRead)
	var picking *folderPicker
	if m.picker != nil && m.picker.signing {
		p := *m.picker
		p.signing = false
		picking, m.picker = &p, &p
	}
	if kind, why := m.notSignedIn(msg); why != "" {
		if picking != nil {
			picking.note = why
		} else {
			m.addToast(kind, why)
		}
		return m, nil
	}
	switch {
	case msg.then == signInToStart && picking != nil:
		return m.pickFolder(*picking)
	case msg.then == signInToPick && m.stillOn(msg.signIn):
		return m.newAgentOn(msg.host)
	case msg.then == signInAdded:
		m.addToast(toastOK, msg.host+" connected, Claude signed in: "+m.keys.says(keys.New, "starts an agent there"))
		return m, nil
	}
	m.addToast(toastOK, "Claude is signed in on "+msg.host)
	return m, nil
}

// stillOn reports whether you are where you asked for s: its host selected,
// as far into Hosts, with no search being typed, nothing open over it, and
// nothing begun on that host since. A picker opened over anything else would
// take the keys meant for it, and its Enter starts an agent.
func (m Model) stillOn(s signIn) bool {
	_, _, _, typing := m.typing()
	r := m.hostRowSelected()
	return m.onHosts() && !m.overlaid() && !typing && m.hostView.level == s.level && r.Name == s.host && r.act == nil && cmp.Or(r.notHeld(), cantStartOn(r.Host)) == ""
}

// notSignedIn says why the host's Claude isn't signed in after msg's
// sign-in, the hosts read since taken in, or why attn can't tell; "" where it
// is, or, the sign-in having ended well, where the host can't tell.
func (m Model) notSignedIn(msg signInReadMsg) (toastKind, string) {
	const cantTell = "attn can't tell whether Claude is signed in on "
	r, held := m.hostNamed(msg.host)
	read := msg.err == nil
	if read && held && r.State == model.HostConnected && r.SignedIn(model.HarnessClaude) {
		return toastOK, ""
	}
	h, failed := errors.AsType[*terminal.HandoverError](msg.ended)
	switch {
	case failed && h.Left && (!read || r.State == model.HostConnected):
		return toastInfo, "Claude still isn't signed in on " + msg.host
	case failed && !h.Left:
		return toastErr, "Couldn't sign Claude in on " + msg.host + ": " + textutil.Clean(h.Said, 200)
	case msg.ended != nil && !failed:
		return toastErr, "Couldn't sign Claude in on " + msg.host + ": " + cleanErr(msg.ended)
	case !read:
		return toastErr, cantTell + msg.host + ": " + cleanErr(msg.err)
	case !held:
		return toastErr, "attn holds no " + msg.host + " any more"
	case r.State != model.HostConnected:
		return toastErr, cantTell + msg.host + ": " + cantStartOn(r.Host)
	case r.SignedOut(model.HarnessClaude):
		return toastErr, fmt.Sprintf("Claude's sign-in ended well, but %s still says it isn't signed in: attn doctor --host %s says more", msg.host, msg.host)
	}
	return toastOK, ""
}

// ── The palette ─────────────────────────────────────────────────────────

// hostToSignIn is the host the palette signs Claude in on: the one selected
// in Hosts as it opens, where its Claude needs it, else "".
func (m Model) hostToSignIn() string {
	if r := m.hostRowSelected(); m.onHosts() && r.notHeld() == "" && signsIn(r.Host) {
		return r.Name
	}
	return ""
}

// signInItems is the palette's row that signs Claude in on the host that
// needed it as the palette opened; none where it needs none. Once the
// selection has moved off it, or it needs it no more, the row says so.
func (m Model) signInItems() []paletteItem {
	name := m.command.signIn
	if name == "" {
		return nil
	}
	it := newItem(kindAction, signInRow, "Sign in Claude on "+name, "", []string{"login", "log in", "auth", "signin", "account", "host"})
	it.detail = "here, as attn host signin " + name
	switch r := m.hostRowSelected(); {
	case !m.onHosts() || r.Name != name:
		it.why = "it is no longer selected"
	case r.State != model.HostConnected:
		it.why = "it is " + r.StateWords()
	case m.hostToSignIn() != name:
		it.why = "Claude no longer says it needs it"
	}
	return []paletteItem{it}
}
