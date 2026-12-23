package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/textutil"
)

// Signing a harness in on a host from the board (docs/ui.md, Hosts): the board
// hands its terminal to attn host signin, as Enter does to attn attach,
// where the harness's own sign-in runs: Claude's prints a link and takes the
// code you paste, OpenCode's asks which account to connect. N in Hosts does
// it on a host where no harness can run without, then goes on to the folder
// picker; so does an add that ended well, for Claude on the host it added,
// where you still are on it, and stops there; so does Enter in the picker,
// for the harness picked, then starting the agent; and a palette row does it
// alone. Once it ends, the board reads the hosts until that one says how the
// harness stands. Of what the sign-in prints, the board keeps at most the
// line that says why it failed, for its toast.

// The palette's rows that sign Claude in, and connect an account in OpenCode,
// on the host selected.
const (
	signInRow  = "sign_in"
	connectRow = "connect"
)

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

// signIn is a sign-in of harness on host, asked for that far into Hosts, had
// the accounts it said it had as it was. added is what is still to say of the
// add it came from, "" for nothing.
type signIn struct {
	host    string
	harness string
	had     *model.HostAccounts
	then    signInFor
	level   hostLevel
	added   string
}

// connects reports whether it connects one of the harness's accounts, which
// it may do without, rather than signing the harness itself in.
func (s signIn) connects() bool { return s.harness == model.HarnessOpenCode }

// name is its harness, as the board calls it.
func (s signIn) name() string { return model.HarnessWord(s.harness) }

// doing says what it does: Signing Claude in on box.
func (s signIn) doing() string {
	if s.connects() {
		return "Connecting an account in " + s.name() + " on " + s.host
	}
	return "Signing " + s.name() + " in on " + s.host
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

// signsIn reports whether a sign-in from the board is what harness on h
// needs: it says it isn't signed in, or has no model to run, on a host with a
// terminal to do it in (lends).
func signsIn(h model.Host, harness string) bool {
	return h.State == model.HostConnected && h.SignedOut(harness) && lends(h)
}

// lends reports whether a sign-in on h has a terminal there, which one on a
// host config.yaml reaches by exec: lacks.
func lends(h model.Host) bool { return h.Kind != model.HostKindExec || h.Provider != "" }

// signsInWords says what a sign-in of harness does on a host.
func signsInWords(harness string) string {
	if harness == model.HarnessOpenCode {
		return connectsOne
	}
	return signsClaudeIn
}

// signInFirst hands the board's terminal to s, one at a time with Enter,
// o, b, s and N. Where it can't, why says so, and nothing is handed over.
func (m Model) signInFirst(s signIn) (next Model, cmd tea.Cmd, why string) {
	if !m.disconnectedAt.IsZero() {
		return m, nil, "The daemon is out of reach: " + cmp.Or(m.keys.says(keys.New, "works"), "signing in works") + " once it's back"
	}
	return m.lendToSignIn(s)
}

// lendToSignIn is signInFirst, the daemon known to answer.
func (m Model) lendToSignIn(s signIn) (next Model, cmd tea.Cmd, why string) {
	if r, ok := m.hostNamed(s.host); ok {
		on, _ := r.Harness(s.harness)
		s.had = on.Accounts
	}
	h, err := m.here.SignIn(m.ctx, s.host, s.harness)
	switch {
	case errors.Is(err, terminal.ErrCantOpen):
		return m, nil, model.SignInCommand(s.host, s.harness) + " " + signsInWords(s.harness) + ": run it in another terminal, as the board can't hand over this one"
	case err != nil:
		return m, nil, s.couldnt() + cleanErr(err)
	}
	how := "Open the link in your browser, then paste the code it gives you here."
	if s.connects() {
		how = "OpenCode asks which account to connect, then how."
	}
	next, cmd = m.lendScreen(h, s.doing(), how,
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

// couldnt begins why it failed: Couldn't sign Claude in on box: .
func (s signIn) couldnt() string {
	if s.connects() {
		return "Couldn't connect an account in " + s.name() + " on " + s.host + ": "
	}
	return "Couldn't sign " + s.name() + " in on " + s.host + ": "
}

// signInAlone signs harness in on host and goes on to nothing.
func (m Model) signInAlone(host, harness string) (tea.Model, tea.Cmd) {
	if m.opening != nil {
		return m.stillOpening()
	}
	next, cmd, why := m.signInFirst(signIn{host: host, harness: harness, then: signInAlone})
	if why != "" {
		next.addToast(toastErr, why)
	}
	return next, cmd
}

// signInAfter is the sign-in of Claude that run goes on to, its command
// having ended well and the hosts read since: where that is what Claude there
// needs, as its node or its doctor says, an agent could start there after,
// and you are still on it among the hosts, where its add left you, with
// nothing else begun. Elsewhere there is none (false): the terminal is never
// taken from what you went on to.
func (m Model) signInAfter(run *addRun) (signIn, bool) {
	s := signIn{host: run.host.name, harness: model.HarnessClaude, then: signInAdded, level: hostsLevel}
	if m.opening != nil || !m.stillOn(s) {
		return signIn{}, false
	}
	h, said := m.hostSelected(), run.said.read()
	if !signsIn(h, s.harness) && (h.SignedIn(model.HarnessClaude) || !said.signedOut()) || tmuxStartsNone(h) {
		return signIn{}, false
	}
	if left := said.findings(s.host, isSignedOut); left != "" {
		s.added = s.host + " added: connected" + left
	}
	return s, true
}

// onSignedIn takes the terminal back, as onBack does, and sees how the
// harness there stands.
func (m Model) onSignedIn(msg signedInMsg) (tea.Model, tea.Cmd) {
	fetch := m.takeBack(msg.held)
	if msg.added != "" {
		m.addToast(toastOK, msg.added)
	}
	seeing := "Seeing whether " + msg.name() + " is signed in on " + msg.host
	if msg.connects() {
		seeing = "Seeing what " + msg.name() + " on " + msg.host + " has connected"
	}
	next, read := m.begin(seeing, m.readSignIn(msg.signIn, msg.err))
	return next, tea.Batch(fetch, read)
}

// readSignIn reads the hosts once s ended: until its host says how its
// harness stands now (settled), or, where the sign-in failed or was left
// (ended), once.
func (m Model) readSignIn(s signIn, ended error) tea.Cmd {
	return m.readUntil(func(read hostsRead) bool { return ended != nil || read.err == nil && s.settled(read.hosts.Hosts) },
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

// settled reports whether its host, of hosts, has no more to say of a sign-in
// that ended well: it says its harness is signed in, or, connecting an
// account, has other accounts than it had; or it won't say, refused or held
// no more. One that says it isn't may not have asked the harness again yet;
// one whose connection dropped is dialed again at once, and says so as it
// connects.
func (s signIn) settled(hosts []model.Host) bool {
	i := slices.IndexFunc(hosts, func(h model.Host) bool { return h.Name == s.host })
	return i < 0 || hosts[i].State == model.HostRefused || hosts[i].State == model.HostConnected && s.done(hosts[i])
}

// done reports whether h says what it was for is done.
func (s signIn) done(h model.Host) bool {
	if !s.connects() {
		return h.SignedIn(s.harness)
	}
	hh, _ := h.Harness(s.harness)
	return hh.Accounts != nil && !reflect.DeepEqual(hh.Accounts, s.had)
}

// onSignInRead goes on to what the sign-in was for, where the harness can run
// now; else you are where you were, told why.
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
		m.addToast(toastOK, msg.host+" connected, "+msg.name()+" signed in: "+m.keys.says(keys.New, "starts an agent there"))
		return m, nil
	}
	r, _ := m.hostNamed(msg.host)
	switch on, _ := r.Harness(msg.harness); {
	case !msg.connects():
		m.addToast(toastOK, msg.name()+" is signed in on "+msg.host)
	case on.Accounts != nil:
		m.addToast(toastOK, msg.name()+" on "+msg.host+": "+on.Accounts.Words())
	default:
		m.addToast(toastOK, msg.name()+"'s sign-in on "+msg.host+" ended well")
	}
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

// notSignedIn says why the harness isn't signed in on the host after msg's
// sign-in, the hosts read since taken in, or why attn can't tell; "" where it
// is, or, the sign-in having ended well, where the host can't tell.
func (m Model) notSignedIn(msg signInReadMsg) (toastKind, string) {
	cantTell, still := "attn can't tell whether "+msg.name()+" is signed in on ", msg.name()+" still isn't signed in on "+msg.host
	if msg.connects() {
		cantTell, still = "attn can't tell what "+msg.name()+" has connected on ", "No account was connected in "+msg.name()+" on "+msg.host
	}
	r, held := m.hostNamed(msg.host)
	read := msg.err == nil
	if read && held && r.State == model.HostConnected && msg.done(r.Host) {
		return toastOK, ""
	}
	h, failed := errors.AsType[*terminal.HandoverError](msg.ended)
	switch {
	case failed && h.Left && (!read || r.State == model.HostConnected):
		return toastInfo, still
	case failed && !h.Left:
		return toastErr, msg.couldnt() + textutil.Clean(h.Said, 200)
	case msg.ended != nil && !failed:
		return toastErr, msg.couldnt() + cleanErr(msg.ended)
	case !read:
		return toastErr, cantTell + msg.host + ": " + cleanErr(msg.err)
	case !held:
		return toastErr, "attn holds no " + msg.host + " any more"
	case r.State != model.HostConnected:
		return toastErr, cantTell + msg.host + ": " + cantStartOn(r.Host)
	case r.SignedOut(msg.harness):
		lacks := "it isn't signed in"
		if msg.connects() {
			lacks = "it has no model to run"
		}
		return toastErr, fmt.Sprintf("%s's sign-in ended well, but %s still says %s: attn doctor --host %s says more", msg.name(), msg.host, lacks, msg.host)
	}
	return toastOK, ""
}

// ── The palette ─────────────────────────────────────────────────────────

// hostToSignIn is the host the palette signs Claude in on: the one selected
// in Hosts as it opens, where its Claude needs it, else "".
func (m Model) hostToSignIn() string {
	if r := m.hostRowSelected(); m.onHosts() && r.notHeld() == "" && signsIn(r.Host, model.HarnessClaude) {
		return r.Name
	}
	return ""
}

// hostToConnect is the host the palette connects an account in OpenCode on:
// the one selected in Hosts as it opens, where OpenCode is, else "".
func (m Model) hostToConnect() string {
	r := m.hostRowSelected()
	if !m.onHosts() || r.notHeld() != "" || r.State != model.HostConnected || !lends(r.Host) {
		return ""
	}
	if hh, ok := r.Harness(model.HarnessOpenCode); !ok || hh.Missing {
		return ""
	}
	return r.Name
}

// signInItems is the palette's row that signs Claude in on the host that
// needed it as the palette opened, and the one that connects an account in
// OpenCode on the host that had it; none where there is none. Once the
// selection has moved off it, or it isn't so any more, the row says so.
func (m Model) signInItems() []paletteItem {
	synonyms := []string{"login", "log in", "auth", "signin", "account", "host"}
	var items []paletteItem
	if name := m.command.signIn; name != "" {
		it := newItem(kindAction, signInRow, "Sign in Claude on "+name, "", synonyms)
		it.detail = "here, as " + model.SignInCommand(name, model.HarnessClaude)
		it.why = m.cantSignIn(name, m.hostToSignIn(), "Claude no longer says it needs it")
		items = append(items, it)
	}
	if name := m.command.connect; name != "" {
		it := newItem(kindAction, connectRow, "Connect an account in OpenCode on "+name, "", append(synonyms, "sign in", "provider"))
		it.detail = "here, as " + model.SignInCommand(name, model.HarnessOpenCode)
		it.why = m.cantSignIn(name, m.hostToConnect(), "it no longer has OpenCode")
		items = append(items, it)
	}
	return items
}

// cantSignIn is why a palette row that signs in on host name does nothing now,
// now being the host it would be for: the selection moved, the host went, or
// it needs it no more (over); "" where it does.
func (m Model) cantSignIn(name, now, over string) string {
	switch r := m.hostRowSelected(); {
	case !m.onHosts() || r.Name != name:
		return "it is no longer selected"
	case r.State != model.HostConnected:
		return "it is " + r.StateWords()
	case now != name:
		return over
	}
	return ""
}
