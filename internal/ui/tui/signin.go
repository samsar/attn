package tui

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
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
// picker; so does an add that ended well, for one that can't on the host it
// added, where you still are on it, and stops there; so does Enter in the
// picker, for the harness picked, then starting the agent; and a palette row
// does it alone. On the way to something else, one that the harness there says
// it doesn't need, signed in since it last said, is none, and the board goes
// on, saying so. Once it ends, the board reads the hosts until that one says
// how the harness stands. Of what the sign-in prints, the board keeps at most
// the line that says why it failed, for its toast. Whether a harness has one
// sign-in, or accounts to connect, is model.HarnessFacts' to say.

// signInRow begins the names of the palette's rows that sign a harness in, or
// connect an account in it, on the host selected; the harness's id ends each.
const signInRow = "sign_in:"

const (
	// hostSettles bounds the wait, once a sign-in or a login (login.go) ended
	// well, for the host to say so: its node asks the harness again then, or
	// the daemon dials it, either of which takes a moment.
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
func (s signIn) connects() bool { return model.HarnessFactsOf(s.harness).Accounts }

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
	name := model.HarnessWord(harness)
	if model.HarnessFactsOf(harness).Accounts {
		return "connects an account in " + name + " there"
	}
	return "signs " + name + " in there"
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
	h, err := m.here.SignIn(m.ctx, s.host, s.harness, s.then != signInAlone)
	switch {
	case errors.Is(err, terminal.ErrCantOpen):
		return m, nil, model.SignInCommand(s.host, s.harness) + " " + signsInWords(s.harness) + ": run it in another terminal, as the board can't hand over this one"
	case err != nil:
		return m, nil, s.couldnt() + cleanErr(err)
	}
	next, cmd = m.lendScreen(h, s.doing(), model.HarnessFactsOf(s.harness).SignInHow,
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

// signInAfter is the sign-in that run goes on to, its command having ended
// well and the hosts read since: where a harness there needs one
// (needsSignIn), an agent could start there after, and you are still on it
// among the hosts, where its add left you, with nothing else begun. Elsewhere
// there is none (false): the terminal is never taken from what you went on to.
func (m Model) signInAfter(run *addRun) (signIn, bool) {
	h, said := m.hostSelected(), run.said.read()
	s := signIn{host: run.host.name, harness: m.needsSignIn(h, said), then: signInAdded, level: hostsLevel}
	if m.opening != nil || !m.stillOn(s) || s.harness == "" || tmuxStartsNone(h) {
		return signIn{}, false
	}
	if left := said.findings(s.host, isSignedOut(s.harness)); left != "" {
		s.added = s.host + " added: connected" + left
	}
	return s, true
}

// needsSignIn is the harness on h, just added, that an add signs in (addSignsIn)
// and is signed out, as h says, or, where h doesn't yet, its doctor (said): the
// one a new agent there would use, else the first; "" for none.
func (m Model) needsSignIn(h model.Host, said heard) string {
	var ids []string
	for _, hh := range h.Harnesses {
		if signedOut(hh) && addSignsIn(hh.ID) {
			ids = append(ids, hh.ID)
		}
	}
	for _, id := range said.signedOut() {
		if !slices.Contains(ids, id) && !h.SignedIn(id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return m.defaultHarness(h.Name, ids)
}

// addSignsIn reports whether adding a host goes on to sign harness id in there:
// it has one sign-in, and beginning that ends none it has, which is yours to ask
// for.
func addSignsIn(id string) bool {
	facts := model.HarnessFactsOf(id)
	return !facts.Accounts && !facts.SignInEnds
}

// signedOut reports whether hh has one sign-in and says it is signed out,
// which is something to fix there; a harness that works through accounts
// blocks nothing until you start one of its agents.
func signedOut(hh model.HostHarness) bool {
	return !hh.Missing && hh.NoModel() && !model.HarnessFactsOf(hh.ID).Accounts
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
// (ended), once. One left before it began, or that wasn't needed (unbegun), had
// the host say that the harness may be signed in: it reads until the host's node
// says no more that it is signed out.
func (m Model) readSignIn(s signIn, ended error) tea.Cmd {
	done := func(read hostsRead) bool { return read.err == nil && s.settled(read.hosts.Hosts) }
	switch {
	case unbegun(ended):
		done = func(read hostsRead) bool {
			return read.err == nil && (s.settled(read.hosts.Hosts) || slices.ContainsFunc(read.hosts.Hosts, func(h model.Host) bool {
				return h.Name == s.host && h.State == model.HostConnected && !h.SignedOut(s.harness)
			}))
		}
	case ended != nil:
		done = func(hostsRead) bool { return true }
	}
	return m.readUntil(done, func(read hostsRead) tea.Msg { return signInReadMsg{s, read, ended} })
}

// unbegun reports whether a sign-in that ended with err did before the harness's
// own began, and notNeeded whether that is as the harness there needs none.
func unbegun(err error) bool {
	h, ok := errors.AsType[*terminal.HandoverError](err)
	return ok && (h.Unchanged || h.NotNeeded)
}

func notNeeded(err error) bool {
	h, ok := errors.AsType[*terminal.HandoverError](err)
	return ok && h.NotNeeded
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
	starts, picks := msg.then == signInToStart && picking != nil, msg.then == signInToPick && m.stillOn(msg.signIn)
	if notNeeded(msg.ended) && (starts || picks) {
		m.addToast(toastInfo, msg.name()+" on "+msg.host+" says it needs no sign-in now")
	}
	switch {
	case starts:
		return m.pickFolder(*picking)
	case picks:
		return m.newAgentOn(msg.host)
	}
	r, _ := m.hostNamed(msg.host)
	sure, next := r.SignedIn(msg.harness), m.keys.says(keys.New, "starts an agent there")
	switch on, _ := r.Harness(msg.harness); {
	case msg.then == signInAdded && sure:
		m.addToast(toastOK, msg.host+" connected, "+msg.name()+" signed in: "+next)
	case msg.then == signInAdded:
		m.addToast(toastInfo, msg.host+" connected. "+msg.unsure()+": "+next)
	case !msg.connects() && sure:
		m.addToast(toastOK, msg.name()+" is signed in on "+msg.host)
	case !msg.connects():
		m.addToast(toastInfo, msg.unsure())
	case on.Accounts != nil:
		m.addToast(toastOK, msg.name()+" on "+msg.host+": "+on.Accounts.Words())
	default:
		m.addToast(toastOK, msg.name()+"'s sign-in on "+msg.host+" ended well")
	}
	return m, nil
}

// unsure says that its sign-in ended well, and that its host can't tell what
// came of it, which stops no agent from starting there.
func (s signIn) unsure() string {
	return s.name() + "'s sign-in on " + s.host + " ended well, but attn can't tell whether it is signed in"
}

// stillOn reports whether you are where you asked for s: its host selected,
// as far into Hosts, with no search being typed, nothing open over it, and
// nothing begun on that host since. A picker opened over anything else would
// take the keys meant for it, and its Enter starts an agent.
func (m Model) stillOn(s signIn) bool {
	_, _, _, typing := m.typing()
	r := m.hostRowSelected()
	return m.onHosts() && !m.overlaid() && !typing && m.hostView.level == s.level && r.Name == s.host && r.act == nil && cmp.Or(r.notHeld(), m.cantStartOn(r.Host)) == ""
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
	ended, well := msg.ended, msg.name()+"'s sign-in ended well"
	if notNeeded(ended) {
		ended, well = nil, msg.name()+" there says it needs no sign-in"
	}
	h, failed := errors.AsType[*terminal.HandoverError](ended)
	switch {
	case failed && h.Unchanged && read && r.State == model.HostConnected && !r.SignedOut(msg.harness):
		return toastInfo, cantTell + msg.host + ", and any sign-in it has stands"
	case failed && h.Left && (!read || r.State == model.HostConnected):
		return toastInfo, still
	case failed && !h.Left:
		return toastErr, msg.couldnt() + textutil.Clean(h.Said, 200)
	case ended != nil && !failed:
		return toastErr, msg.couldnt() + cleanErr(ended)
	case !read:
		return toastErr, cantTell + msg.host + ": " + cleanErr(msg.err)
	case !held:
		return toastErr, "attn holds no " + msg.host + " any more"
	case r.State != model.HostConnected:
		return toastErr, cantTell + msg.host + ": " + m.cantStartOn(r.Host)
	case r.SignedOut(msg.harness):
		lacks := "it isn't signed in"
		if msg.connects() {
			lacks = "it has no model to run"
		}
		return toastErr, fmt.Sprintf("%s, but %s still says %s: attn doctor --host %s says more", well, msg.host, lacks, msg.host)
	}
	return toastOK, ""
}

// ── The palette ─────────────────────────────────────────────────────────

// signInsHere is the host selected in Hosts, and the harnesses there that the
// palette signs in, or connects an account in: each with one sign-in that says
// it needs it, and each that works through accounts; none anywhere else.
func (m Model) signInsHere() (host string, harnesses []string) {
	r := m.hostRowSelected()
	if !m.onHosts() || r.notHeld() != "" || r.State != model.HostConnected || !lends(r.Host) {
		return "", nil
	}
	for _, hh := range r.Harnesses {
		if signedOut(hh) || model.HarnessFactsOf(hh.ID).Accounts && !hh.Missing {
			harnesses = append(harnesses, hh.ID)
		}
	}
	return r.Name, harnesses
}

// signInItems is the palette's rows that sign a harness in on the host
// selected as it opened, or connect an account in one, for each that it could
// (signInsHere). Once the selection has moved off the host, or it isn't so any
// more, the row says so.
func (m Model) signInItems() []paletteItem {
	synonyms := []string{"login", "log in", "auth", "signin", "account", "host"}
	items := make([]paletteItem, 0, len(m.command.signIns))
	for _, id := range m.command.signIns {
		s := signIn{host: m.command.signInOn, harness: id}
		label, over, words := "Sign in "+s.name()+" on "+s.host, s.name()+" no longer says it needs it", synonyms
		if s.connects() {
			label, over, words = "Connect an account in "+s.name()+" on "+s.host, "it no longer has "+s.name(), append(slices.Clip(synonyms), "sign in", "provider")
		}
		it := newItem(kindAction, signInRow+id, label, "", words)
		it.detail = "here, as " + model.SignInCommand(s.host, id)
		it.why = m.cantSignIn(s, over)
		items = append(items, it)
	}
	return items
}

// cantSignIn is why the palette's row for s does nothing now: the selection
// moved, the host went, or it needs it no more (over); "" where it does.
func (m Model) cantSignIn(s signIn, over string) string {
	switch r := m.hostRowSelected(); {
	case !m.onHosts() || r.Name != s.host:
		return "it is no longer selected"
	case r.State != model.HostConnected:
		return "it is " + r.StateWords()
	}
	if !m.offersSignIn(s.host, s.harness) {
		return over
	}
	return ""
}

// offersSignIn reports whether the palette would offer harness's sign-in on
// host now.
func (m Model) offersSignIn(host, harness string) bool {
	on, ids := m.signInsHere()
	return on == host && slices.Contains(ids, harness)
}

// signInOf is the harness the palette's row name signs in, or connects an
// account in; false for any other row.
func signInOf(name string) (harness string, ok bool) { return strings.CutPrefix(name, signInRow) }
