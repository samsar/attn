package tui

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Adding a host (docs/ui.md, Hosts): the board runs attn host new itself,
// as its child, one command per host, so a host is added by
// the one command that knows how, however it was asked for. The host's row in Hosts says what
// the command last said; a toast says how it ended, and a failure stays as
// a row until an add of that name succeeds or you clear it. Quitting cuts the command off
// and says where it left things.
//
// Nothing the command writes waits on the board: while an agent fills the
// board's terminal the board takes no messages, and a full pipe would
// stall an install on the new host. So what it says goes into a buffer,
// which the board reads when told there is news.

const (
	// maxSaid is how many of a command's last lines the board keeps, and
	// maxSaidRunes how much of each.
	maxSaid      = 200
	maxSaidRunes = 800
	// maxSaidBytes is how much of a line is read: the rest of a longer one is
	// dropped, as maxSaidRunes would.
	maxSaidBytes = 4 << 10
	// cutOffWait is how long a command cut off has to say where it stands
	// and exit before it is killed, and cutOffQuiet how long that goes on
	// before the terminal, the board gone from it, says so.
	cutOffWait  = 10 * time.Second
	cutOffQuiet = time.Second
	// cutOffLook is how often what a command says is looked at meanwhile.
	cutOffLook = 50 * time.Millisecond
)

// Child is one of attn's own commands, running.
type Child interface {
	// Interrupt asks it to stop, as ctrl+c does in a terminal.
	Interrupt() error
	// Kill ends it and what it started.
	Kill() error
	// Wait returns once it has exited and all it wrote was taken: nil for
	// exit 0.
	Wait() error
}

// RunAttn starts this attn with args and nothing to read, in the board's
// environment. What it writes goes to stdout and stderr, which never block.
type RunAttn func(args []string, stdout, stderr io.Writer) (Child, error)

// hostToAdd is a host as the add form asks for it: its name; the provider
// to make its machine and that provider's flags that are on, or dest, the
// ssh destination of a machine attn puts itself on; and whether attn's
// hooks go in there. goesOn is the machine attn made for that name before,
// which the add goes on with; "" for a new one. hostKey is the fingerprint
// of dest's host key, new to ssh, that the add trusts, as a failed add's
// why showed it, and replaceKey that of one that changed, which it trusts in
// the old one's place.
type hostToAdd struct {
	name, provider string
	flags          []string
	dest           string
	hooks          bool
	goesOn         string
	hostKey        string
	replaceKey     string
}

// args is the attn command that adds h.
func (h hostToAdd) args() []string {
	args := h.machineArgs()
	if h.hooks {
		args = append(args, "--hooks")
	}
	if h.hostKey != "" {
		args = append(args, "--host-key", h.hostKey)
	}
	if h.replaceKey != "" {
		args = append(args, "--replace-host-key", h.replaceKey)
	}
	return args
}

// machineArgs is the attn command that puts attn on h's machine, without
// the hooks. One that goes on with a machine names it and takes no option,
// so it makes no other where that one is gone.
func (h hostToAdd) machineArgs() []string {
	switch {
	case h.dest != "":
		return []string{"host", "add", h.name, "ssh", h.dest}
	case h.goesOn != "":
		return []string{"host", "new", h.name, h.provider, "--machine", h.goesOn}
	}
	args := []string{"host", "new", h.name, h.provider}
	for _, flag := range h.flags {
		args = append(args, "--option", flag+"=true")
	}
	return args
}

// command is the attn command that adds h, as its words name it.
func (h hostToAdd) command() string { return "attn " + strings.Join(h.args()[:2], " ") }

// location is where h is to be: its destination, or its provider.
func (h hostToAdd) location() string { return cmp.Or(h.dest, h.provider) }

// hostAdd is an add this board ran: the host asked for, since when, what
// its command said as last read, and why it failed, "" while it runs;
// newKey is the fingerprint of the host key new to ssh that why shows,
// which A trusts, changed both keys of one that changed, nil for none, which
// A asks about (hostkey.go), and needsLogin says why is a login ssh can't do
// by itself, which A does (login.go), offering none of your keys with noKeys.
type hostAdd struct {
	hostToAdd
	since              time.Time
	said               heard
	failed             string
	newKey             string
	changed            *keyChange
	needsLogin, noKeys bool
}

// newKeyOf reads why, attn host add's failure for dest, for a host key
// new to ssh that it shows (needs you: dev@vm's host key is new to ssh:
// ED25519 SHA256:…): its fingerprint, and why less the command's word on
// --host-key, which here is A. A why that shows none is as it was, with
// no fingerprint.
func newKeyOf(why, dest string) (fingerprint, shown string) {
	rest, ok := strings.CutPrefix(why, "needs you: "+dest+"'s host key is new to ssh: ")
	key := shownKey.FindStringSubmatch(rest)
	if !ok || dest == "" || key == nil {
		return "", why
	}
	if i := strings.Index(why, trustsIt); i >= 0 {
		why = why[:i]
	}
	return key[1], why
}

// shownKey is a key's type and fingerprint as attn host add shows a host
// key new to ssh, and trustsIt what it says after them of --host-key.
var shownKey = regexp.MustCompile(`^[A-Z0-9-]+ (SHA256:[A-Za-z0-9+/]{43})(?:[,;]|$)`)

const trustsIt = "; if it is the host's, --host-key "

// hostRunner runs the board's commands that change a host, one per host:
// an add, or a pause, a resume or a destroy (hostacts.go). Only Update and,
// once the board has ended, cutOff touch it.
type hostRunner struct {
	attn RunAttn
	add  map[string]*addRun
	act  map[string]*actRun
}

// childRun is one of those commands, about host name, running or ended but
// not yet taken in.
type childRun struct {
	child Child
	said  *saidSoFar
	ended chan struct{} // closed once it ended, err how
	err   error
}

// addRun is the command that adds host.
type addRun struct {
	*childRun
	host hostToAdd
}

type (
	// addSaidMsg: run's command has said more.
	addSaidMsg struct{ run *addRun }
	// addEndedMsg: run's command ended.
	addEndedMsg struct{ run *addRun }
	// addHeldMsg is the hosts read once run's command ended.
	addHeldMsg struct {
		run *addRun
		hostsRead
	}
)

// hostsRead is the hosts as the daemon holds them, or why they couldn't be
// read.
type hostsRead struct {
	hosts model.Hosts
	err   error
}

// startAdd runs the command that adds h.
func (d *hostRunner) startAdd(h hostToAdd) (*addRun, error) {
	run, err := d.start(h.name, h.args())
	if err != nil {
		return nil, err
	}
	if d.add == nil {
		d.add = map[string]*addRun{}
	}
	d.add[h.name] = &addRun{childRun: run, host: h}
	return d.add[h.name], nil
}

// start runs attn with args, a command about host name.
func (d *hostRunner) start(name string, args []string) (*childRun, error) {
	said := &saidSoFar{name: name, news: make(chan struct{}, 1)}
	stdout, stderr := &saidLines{to: said}, &saidLines{to: said, stderr: true}
	child, err := d.attn(args, stdout, stderr)
	if err != nil {
		return nil, err
	}
	run := &childRun{child: child, said: said, ended: make(chan struct{})}
	go func() {
		defer close(run.ended)
		run.err = child.Wait()
		stdout.end()
		stderr.end()
	}()
	return run, nil
}

// next waits for run's command to say more or end.
func (r *addRun) next() tea.Msg {
	select {
	case <-r.ended:
		return addEndedMsg{r}
	case <-r.said.news:
		return addSaidMsg{r}
	}
}

// cutOff drains all pending children concurrently so shutdown takes at
// most one grace period. The terminal has only one writer.
func (d *hostRunner) cutOff(say func(string)) error {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var err error
	finish := func(stop func(func(string)) error) {
		wg.Go(func() {
			e := stop(func(line string) { mu.Lock(); defer mu.Unlock(); say(line) })
			mu.Lock()
			err = errors.Join(err, e)
			mu.Unlock()
		})
	}
	for _, r := range d.add {
		finish(r.cutOff)
	}
	for _, r := range d.act {
		finish(r.cutOff)
	}
	d.add, d.act = nil, nil
	wg.Wait()
	return err
}

// cutOff interrupts the add, so its command cleans up and says where it
// stands, and kills it if it hasn't exited after cutOffWait. One that ended
// by itself, which the board quit before taking in, only says how.
func (r *addRun) cutOff(say func(string)) error {
	if r.over() {
		say(r.endedWords())
		return nil
	}
	err, killed := r.child.Interrupt(), false
	if !r.await(cutOffWait, nil, func() { say("stopping the add of " + r.host.name + ", which may take " + cutOffWait.String()) }) {
		err, killed = errors.Join(err, r.child.Kill()), true
		<-r.ended
	}
	say(r.leftWords(killed))
	return err
}

// await waits for r to end, or for what it has said to be enough (nil:
// nothing is), for limit at most, calling slow once that goes on past
// cutOffQuiet. It reports whether either came. What r says is looked at
// rather than waited for: the board's own wait for it, left behind as the
// board ended, may take the news.
func (r *childRun) await(limit time.Duration, enough func(heard) bool, slow func()) bool {
	quiet, over := time.After(cutOffQuiet), time.After(limit)
	look := time.NewTicker(cutOffLook)
	defer look.Stop()
	for {
		if enough != nil && enough(r.said.read()) {
			return true
		}
		select {
		case <-r.ended:
			return true
		case <-quiet:
			slow()
		case <-look.C:
		case <-over:
			return false
		}
	}
}

// endedWords says how an add that ended by itself went, as its toast would.
func (r *addRun) endedWords() string {
	name, said := r.host.name, r.said.read()
	switch {
	case r.err == nil:
		return name + " was added"
	case said.holding():
		return name + " was added, but isn't connected yet: " + r.failure(said)
	}
	return "couldn't add " + name + ": " + r.failure(said)
}

// failure is why the add failed, its command having ended and said said.
func (r *addRun) failure(said heard) string {
	return cmp.Or(said.notConnected(), said.cutOff(), said.why, r.host.command()+" ended: "+cleanErr(r.err))
}

// leftWords says where a command cut off left its add: sb3 was being added
// and was cut off: exe's machine sb3-3fa9c2 is kept, … One killed before it
// said so may have made a machine, or a ~/.attn on the host, all the same,
// so that is said for it.
func (r *addRun) leftWords(killed bool) string {
	h, said := r.host, r.said.read()
	words := h.name + " was being added and was cut off"
	switch cut := said.cutOff(); {
	case r.err == nil:
		return h.name + " was added"
	case cut != "":
		rest := strings.TrimPrefix(cut, cutOffWord)
		if next, ok := strings.CutPrefix(rest, "; "); ok {
			rest = ": " + next
		}
		return words + rest
	case killed && h.dest != "":
		return fmt.Sprintf("%s: any ~/.attn it made there is left: %s again goes on with it", words, strings.Join(append([]string{"attn"}, h.args()...), " "))
	case killed:
		return fmt.Sprintf("%s: any machine %s made for it is kept, attn's: attn host new %s %s again goes on with it, and attn host list names it",
			words, h.provider, h.name, h.provider)
	case said.why != "":
		return words + ": " + said.why
	}
	return words
}

// startAdd adds h: its command starts, and its row shows in Hosts,
// selected, in place of an earlier add of that name that failed.
func (m Model) startAdd(h hostToAdd) (tea.Model, tea.Cmd) {
	if why := m.hostBusy(h.name); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	a := hostAdd{hostToAdd: h, since: m.now}
	run, err := m.runs.startAdd(h)
	if err != nil {
		a.failed = cleanErr(err)
	}
	m.adds = append(without(m.adds, h.name), a)
	t := m.hostRows()
	t.pick(&m.hostView.table, slices.IndexFunc(t.rows, func(r hostRow) bool { return r.add != nil && r.Name == h.name }))
	if err != nil {
		m.addToast(toastErr, "Couldn't add "+h.name+": "+a.failed)
		return m, nil
	}
	return m, run.next
}

// addAgain adds h again, on the hosts, as A does without asking where its
// failure said what was wanting.
func (m Model) addAgain(h hostToAdd) (tea.Model, tea.Cmd) {
	hosts, cmd := m.openHosts()
	next, started := hosts.startAdd(h)
	return next, tea.Batch(cmd, started)
}

// without is adds less the one of name.
func without(adds []hostAdd, name string) []hostAdd {
	return slices.DeleteFunc(slices.Clone(adds), func(a hostAdd) bool { return a.name == name })
}

// clearAdd takes the failed add of name off the hosts, a level in giving
// way to them. A machine attn made for it shows then as one no host holds.
func (m Model) clearAdd(name string) (tea.Model, tea.Cmd) {
	m.adds = without(m.adds, name)
	m.hostView.level = hostsLevel
	m.addToast(toastOK, name+" cleared: attn never added it")
	return m, nil
}

func (m Model) addingHost(name string) bool {
	return slices.ContainsFunc(m.adds, func(a hostAdd) bool { return a.name == name && a.failed == "" })
}

// changeAdd has change edit the add of name, in a list of the model's own.
func (m *Model) changeAdd(name string, change func(*hostAdd)) {
	m.adds = slices.Clone(m.adds)
	for i := range m.adds {
		if m.adds[i].name == name {
			change(&m.adds[i])
		}
	}
}

// onAddSaid takes in what run's command has said by now.
func (m Model) onAddSaid(msg addSaidMsg) (tea.Model, tea.Cmd) {
	m.changeAdd(msg.run.host.name, func(a *hostAdd) { a.said = msg.run.said.read() })
	return m, msg.run.next
}

// onAddEnded reads the hosts once run's command ended, at once rather than
// with the board's reconnect: whether the daemon holds the host says how
// the add ended. After one that ended well it reads on until the host says
// how each harness there stands, for hostSettles at most: its node asks one
// only once the daemon follows it, and what is next turns on the answer.
func (m Model) onAddEnded(msg addEndedMsg) (tea.Model, tea.Cmd) {
	name, said := msg.run.host.name, msg.run.said.read()
	m.changeAdd(name, func(a *hostAdd) { a.said = said })
	return m, m.readUntil(func(read hostsRead) bool {
		return msg.run.err != nil || len(said.signedOut()) > 0 || read.err != nil || !signInUnsaid(read.hosts.Hosts, name)
	}, func(read hostsRead) tea.Msg { return addHeldMsg{msg.run, read} })
}

// signInUnsaid reports whether host name, of hosts, is connected and has yet
// to say whether a harness an add signs in (addSignsIn) is signed in, or that
// it isn't there.
func signInUnsaid(hosts []model.Host, name string) bool {
	i := slices.IndexFunc(hosts, func(h model.Host) bool { return h.Name == name })
	if i < 0 || hosts[i].State != model.HostConnected {
		return false
	}
	return len(hosts[i].Harnesses) == 0 || slices.ContainsFunc(hosts[i].Harnesses, func(hh model.HostHarness) bool {
		return hh.SignedIn == nil && !hh.Missing && addSignsIn(hh.ID)
	})
}

// readHosts reads the hosts now and hands them on.
func (m Model) readHosts(then func(hostsRead) tea.Msg) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		hosts, err := api.Hosts(ctx)
		return then(hostsRead{hosts, err})
	}
}

// named is host as read holds it, zero where it holds none.
func (r hostsRead) named(host string) model.Host {
	for _, h := range r.hosts.Hosts {
		if h.Name == host {
			return h
		}
	}
	return model.Host{}
}

// takeRead takes in the hosts read, if they could be.
func (m *Model) takeRead(read hostsRead) {
	if read.err == nil {
		m.takeHosts(cleanHosts(read.hosts.Hosts), cleanKept(read.hosts.Kept))
	}
}

// onAddHeld ends run's add: the daemon's row takes its place where the
// daemon holds the host, which the command added, connected or not yet, or
// was refused, as another had; else it failed, and its row stays, saying
// why. One that ended well goes on to sign a harness in where that is next and
// you are still there (signInAfter), else a toast says what is next.
func (m Model) onAddHeld(msg addHeldMsg) (tea.Model, tea.Cmd) {
	run, name, said := msg.run, msg.run.host.name, msg.run.said.read()
	delete(m.runs.add, name)
	m.takeRead(msg.hostsRead)
	if run.err == nil {
		m.adds = without(m.adds, name)
		if s, ok := m.signInAfter(run); ok && msg.err == nil {
			if next, cmd, why := m.lendToSignIn(s); why == "" {
				return next, cmd
			}
		}
		m.addToast(toastOK, m.addedWords(name, said))
		return m, m.requestFetch()
	}
	key, why := newKeyOf(run.failure(said), run.host.dest)
	login, noKeys, why := needsLoginOf(why, run.host.dest)
	var changed *keyChange
	if both, shown, ok := keyChangeOf(why, run.host.dest); ok {
		changed, why = &both, shown
	}
	ended, held := "Couldn't add "+name, msg.err == nil && m.holds(name)
	if held {
		m.adds = without(m.adds, name)
	} else {
		m.changeAdd(name, func(a *hostAdd) {
			a.failed, a.newKey, a.changed, a.needsLogin, a.noKeys = why, key, changed, login, noKeys
		})
	}
	if held && said.holding() {
		ended = name + " added, not connected yet"
	}
	m.addToast(toastErr, ended+": "+why)
	return m, m.requestFetch()
}

// addedWords is the toast that host name was added, its command having said
// said, and what is next there: the tmux that starts no agents, else signing
// in the harness that needs it; then what else its doctor found.
func (m Model) addedWords(name string, said heard) string {
	r, _ := m.hostNamed(name)
	needs := m.needsSignIn(r.Host, said)
	if id := m.toSignIn(r.Host); needs == "" && model.HarnessFactsOf(id).SignInEnds {
		needs = id // yours to ask for, and nothing starts there before
	}
	switch {
	case tmuxStartsNone(r.Host):
		return name + " connected: " + r.Tmux.Words() + said.findings(name, isTmux)
	case needs != "":
		return name + " connected: " + cmp.Or(m.keys.cap(keys.New), model.SignInCommand(name, needs)) + " " + signsInWords(needs) + said.findings(name, isSignedOut(needs))
	}
	return name + " added: connected" + said.findings(name, nil)
}

// ── What a command says ─────────────────────────────────────────────────

// heard is what an add's command has said by now: its last lines, the host's
// name taken off those that begin with it; the last of those (last); why it
// failed (why), its last line as attn's error; and the host's doctor's
// findings that want a look.
type heard struct {
	lines  []string
	last   string
	why    string
	toLook []string
}

// notConnected is why the host isn't connected, where the command ended
// saying so: … sb3 isn't connected after 1m0s: <why>.
func (s heard) notConnected() string {
	_, rest, _ := strings.Cut(s.last, " isn't connected after ")
	_, why, _ := strings.Cut(rest, ": ")
	return why
}

// holding reports whether the command got as far as holding the host, which
// it says before it asks the daemon to connect, then whether it connected.
func (s heard) holding() bool {
	return s.notConnected() != "" || slices.ContainsFunc(s.lines, func(l string) bool { return strings.HasPrefix(l, "holding it") })
}

// cutOffWord begins what a command cut off says of where it leaves a
// machine: cut off; exe's machine sb3-3fa9c2 is kept, …
const cutOffWord = "cut off"

// cutOff is what the command said as it was cut off, "" where it wasn't or
// had nothing to say.
func (s heard) cutOff() string {
	if strings.HasPrefix(s.last, cutOffWord) {
		return s.last
	}
	return ""
}

// findings is what the toast that host name was added says of its doctor's
// findings, less those it says itself (said, nil for none), "" for none to
// look at.
func (s heard) findings(name string, said func(string) bool) string {
	n := len(s.toLook)
	if said != nil {
		n = len(slices.DeleteFunc(slices.Clone(s.toLook), said))
	}
	if n == 0 {
		return ""
	}
	return "; attn doctor --host " + name + " has " + countOf(n, "thing") + " to look at"
}

// signedOut are the harnesses an add signs in (addSignsIn) that the host's
// doctor says aren't signed in, which its node may not have said yet.
func (s heard) signedOut() []string {
	var ids []string
	for _, l := range s.toLook {
		if words := strings.Fields(l); len(words) > 1 && addSignsIn(words[1]) && isSignedOut(words[1])(l) {
			ids = append(ids, words[1])
		}
	}
	return ids
}

// isTmux reports whether finding, a line of a host's doctor (✗ tmux …), is
// about its tmux; isSignedOut, that harness there isn't signed in.
func isTmux(finding string) bool { return isAbout(finding, "tmux") }

func isSignedOut(harness string) func(finding string) bool {
	return func(finding string) bool {
		return isAbout(finding, harness) && strings.Contains(finding, "not signed in")
	}
}

func isAbout(finding, topic string) bool {
	words := strings.Fields(finding)
	return len(words) > 1 && words[1] == topic
}

// saidSoFar is what an add's command has said, as it says it; news holds
// something while there is more than was read.
type saidSoFar struct {
	name string
	news chan struct{}
	mu   sync.Mutex
	said heard
}

func (s *saidSoFar) read() heard {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.said
	out.lines, out.toLook = slices.Clone(out.lines), slices.Clone(out.toLook)
	return out
}

// hear takes one line the command wrote.
func (s *saidSoFar) hear(raw []byte, stderr bool) {
	line := textutil.Clean(string(raw), maxSaidRunes)
	if line == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if failed, ok := strings.CutPrefix(line, "attn: "); ok && stderr {
		s.said.why = strings.TrimPrefix(failed, s.name+": ")
	}
	if own, ok := strings.CutPrefix(line, s.name+": "); ok {
		line, s.said.last = own, own
	}
	if (strings.HasPrefix(line, "! ") || strings.HasPrefix(line, "✗ ")) && len(s.said.toLook) < maxSaid {
		s.said.toLook = append(s.said.toLook, line)
	}
	s.said.lines = append(s.said.lines, line)
	if over := len(s.said.lines) - maxSaid; over > 0 {
		s.said.lines = slices.Delete(s.said.lines, 0, over)
	}
	select {
	case s.news <- struct{}{}:
	default:
	}
}

// saidLines takes what an add's command writes on its stdout or its
// stderr, a line at a time, a line ending at \n or \r. It never blocks,
// whatever the board is doing.
type saidLines struct {
	to     *saidSoFar
	stderr bool
	line   []byte // the line so far
}

func (l *saidLines) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		i := bytes.IndexAny(rest, "\r\n")
		if i < 0 {
			l.add(rest)
			break
		}
		l.add(rest[:i])
		l.end()
		rest = rest[i+1:]
	}
	return len(p), nil
}

// add puts p on the line, as far as a line is read.
func (l *saidLines) add(p []byte) {
	l.line = append(l.line, p[:min(len(p), maxSaidBytes-len(l.line))]...)
}

// end ends the line.
func (l *saidLines) end() {
	l.to.hear(l.line, l.stderr)
	l.line = l.line[:0]
}
