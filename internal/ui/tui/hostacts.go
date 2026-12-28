package tui

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// Pausing, resuming and destroying a host (docs/ui.md, Hosts): the machine
// of a provider's host selected in Hosts, by attn host pause, start and
// destroy, which the board runs as it runs an add, one command per host
// at a time. The host's row says what goes on, and a toast how it ended.
// Destroying asks first, here: the command is told yes.

// hostVerb is one of them: its binding, the command it runs, the provider's
// capability it needs, and its words.
type hostVerb struct {
	name, command string
	label         string
	doing, done   string
	// of is what of the host it is done to ('s key), "" for the host itself.
	of string
	// took begins what the command says once the provider took the verb, the
	// wait for the host to stand as asked being all that is left, and begins
	// none of the ways it can stand then; "" for a command that says nothing
	// until it is done.
	took string
}

var (
	pauseVerb   = hostVerb{name: keys.PauseHost, command: "pause", label: "Pause", doing: "pausing", done: "paused", took: "paused"}
	resumeVerb  = hostVerb{name: keys.ResumeHost, command: "start", label: "Resume", doing: "resuming", done: "resumed", took: "starting;"}
	destroyVerb = hostVerb{name: keys.DestroyHost, command: "destroy", label: "Destroy", doing: "destroying", done: "destroyed"}
	removeVerb  = hostVerb{name: keys.DestroyHost, command: "remove", label: "Remove", doing: "removing", done: "removed"}
	hostVerbs   = []hostVerb{pauseVerb, resumeVerb, destroyVerb}
)

// cutOffGrace is how long a command other than an add has to exit once it
// is interrupted: it has nothing to clean up.
const cutOffGrace = 2 * time.Second

// hostAct is what the board does to a host now: since when, what its
// command has said, the provider and machine, and how many agents were
// working there as it began; key is the fingerprint of the host key it
// trusts, for the one that replaces it (hostkey.go).
type hostAct struct {
	verb                   hostVerb
	host                   string
	provider, machine, ssh string
	key                    string
	since                  time.Time
	working                int
	said                   heard
}

// actRun is its command.
type actRun struct {
	*childRun
	act hostAct
}

type (
	// actSaidMsg: run's command has said more.
	actSaidMsg struct{ run *actRun }
	// actEndedMsg: run's command ended.
	actEndedMsg struct{ run *actRun }
	// actHeldMsg is the hosts read once run's command ended.
	actHeldMsg struct {
		run *actRun
		hostsRead
	}
)

// next waits for run's command to say more or end.
func (r *actRun) next() tea.Msg {
	select {
	case <-r.ended:
		return actEndedMsg{r}
	case <-r.said.news:
		return actSaidMsg{r}
	}
}

// args is the attn command that does a. The board has asked already whether
// to destroy a machine, agents and all, and it is that machine or none.
func (a hostAct) args() []string {
	args := []string{"host", a.verb.command, a.host}
	if a.verb == destroyVerb {
		args = append(args, "--machine="+a.machine, "--yes", "--end")
	}
	if a.verb == removeVerb {
		args = append(args, "--ssh="+a.ssh, "--yes")
	}
	if a.key != "" {
		args = append(args, "--replace-host-key", a.key)
	}
	return args
}

// what is what a is done to: its host, or the host's key.
func (a hostAct) what() string { return a.host + a.verb.of }

// loosable reports whether cutting a's command off now loses no more than a
// wait: the provider took its verb, or it only looks.
func (a hostAct) loosable(s heard) bool { return a.verb == checkKeyVerb || a.taken(s) }

// taken reports whether the provider took a's verb.
func (a hostAct) taken(s heard) bool {
	return a.verb.took != "" && slices.ContainsFunc(s.lines, func(l string) bool { return strings.HasPrefix(l, a.verb.took) })
}

// startAct runs the command that does a.
func (d *hostRunner) startAct(a hostAct) (*actRun, error) {
	run, err := d.start(a.host, a.args())
	if err != nil {
		return nil, err
	}
	if d.act == nil {
		d.act = map[string]*actRun{}
	}
	d.act[a.host] = &actRun{childRun: run, act: a}
	return d.act[a.host], nil
}

// cutOff lets the command finish, for cutOffWait at most, and only until
// cutting it off loses nothing but a wait (loosable); then it is
// interrupted, and killed if it still runs after cutOffGrace.
func (r *actRun) cutOff(say func(string)) error {
	a, cut := r.act, false
	var err error
	r.await(cutOffWait, a.loosable, func() { say(a.verb.doing + " " + a.what() + ", which may take " + cutOffWait.String()) })
	if !r.over() {
		cut, err = true, r.child.Interrupt()
		if !r.await(cutOffGrace, nil, func() {}) {
			err = errors.Join(err, r.child.Kill())
			<-r.ended
		}
	}
	say(a.leftWords(r.said.read(), r.err, cut))
	return err
}

// over reports whether r has ended.
func (r *childRun) over() bool {
	select {
	case <-r.ended:
		return true
	default:
		return false
	}
}

// leftWords says where a's command, which ended with err as the board did,
// left its host; cut is whether it was cut off, and so didn't get to say.
func (a hostAct) leftWords(said heard, err error, cut bool) string {
	switch {
	case a.verb == checkKeyVerb:
		return a.what() + " was being " + a.verb.done + ": nothing changed"
	case err == nil && a.verb == destroyVerb && !said.destroyed():
		return a.unlisted()
	case err == nil && a.verb == replaceKeyVerb && !said.replacedKey():
		return a.host + ": " + said.last
	case err == nil:
		return a.what() + " was " + a.verb.done
	case a.taken(said) && a.verb == resumeVerb:
		return a.host + " is starting: attn host list says once it's connected"
	case a.taken(said):
		return a.host + " was " + a.verb.done
	case !cut:
		return "couldn't " + strings.ToLower(a.verb.label) + " " + a.what() + ": " + cmp.Or(said.why, cleanErr(err))
	case a.verb == destroyVerb:
		return a.host + " was being destroyed and was cut off: attn host destroy " + a.host + " again finishes it"
	}
	return a.what() + " was being " + a.verb.done + " and was cut off: attn host list says how it stands"
}

// ── Asking ──────────────────────────────────────────────────────────────

// Changes on different hosts run independently. Only one command can
// own a particular row, including a pending add or key replacement.
func (m Model) hostBusy(name string) string {
	if a := m.act[name]; a != nil {
		return "Still " + a.verb.doing + " " + a.what()
	}
	if m.addingHost(name) {
		return "Still adding " + name
	}
	return ""
}

func (m Model) cantChangeHosts(do, key string) string {
	switch {
	case m.oldBuild:
		return "attn was upgraded: quit and reopen the board to " + do
	case !m.disconnectedAt.IsZero():
		return "The daemon is out of reach: " + key + " works once it's back"
	}
	return ""
}

// cantAct says why v can't be done to r, "" where it can be tried: it is no
// provider's machine, or one its provider or attn won't do v to.
func (m Model) cantAct(v hostVerb, r hostRow) string {
	do := strings.ToLower(v.label)
	if why := m.cantChangeHosts(do+" a host", cmp.Or(m.keys.cap(v.name), v.label+" in the palette")); why != "" {
		return why
	}
	if why := m.hostBusy(r.Name); why != "" {
		return why
	}
	switch h := r.Host; {
	case r.unheld != nil && v == destroyVerb:
		return "No host holds " + r.Name + ": " + model.RemovalWords(r.Provider, r.unheld.Machine)
	case r.unheld != nil:
		return "No host holds " + r.Name + ": " + m.addKey() + " goes on with it"
	case r.add != nil:
		return "Can't " + do + " " + r.Name + ": " + r.notHeld()
	case h.Kind == model.HostKindLocal:
		return "attn can't " + do + " this machine"
	case v == removeVerb:
		if removable(h) {
			return ""
		}
		return "attn can't remove " + h.Name + " as an ssh host"
	case h.Provider == "" && v == destroyVerb:
		return "attn can't destroy " + h.Name + ", which isn't a provider's machine: attn host remove " + h.Name + " takes attn off it"
	case h.Provider == "":
		return "attn can't " + do + " " + h.Name + ", which isn't a provider's machine"
	case h.MachineState == model.MachineMissing:
		return h.Provider + " lists no " + h.Name + ": attn host forget " + h.Name + " once it's gone"
	case h.MachineUnlisted:
		return h.Provider + " lists no " + h.Machine + ": attn host remove " + h.Name + " --forget once it's gone"
	case !m.canDo(h.Provider, v):
		return h.Provider + " can't " + v.command + " a machine"
	case v == pauseVerb && (h.MachineState == model.MachineAsleep || h.MachineState == model.MachineStopped):
		return h.Name + " is " + string(h.MachineState) + " already"
	case v == resumeVerb && (h.MachineState == model.MachineRunning || h.MachineState == model.MachineStarting):
		return h.Name + " is " + string(h.MachineState) + " already"
	case v == destroyVerb && !h.Ours && h.MachineState != "" && h.MachineState != model.MachineUnknown:
		return "attn didn't make " + h.Name + "'s machine: attn host destroy " + h.Name + " --force destroys it all the same"
	}
	return ""
}

// canDo reports whether provider has what v runs, as far as the board knows:
// one the daemon's answer doesn't name, or not read yet, is asked by the
// command.
func (m Model) canDo(provider string, v hostVerb) bool {
	i := slices.IndexFunc(m.providers, func(p model.Provider) bool { return p.Name == provider })
	return i < 0 || slices.Contains(m.providers[i].Capabilities, v.command)
}

// verbNamed is the verb of binding name.
func verbNamed(name string) (hostVerb, bool) {
	i := slices.IndexFunc(hostVerbs, func(v hostVerb) bool { return v.name == name })
	if i < 0 {
		return hostVerb{}, false
	}
	return hostVerbs[i], true
}

func removable(h model.Host) bool {
	return h.Kind == model.HostKindSSH && h.Provider == "" && h.SSH != ""
}

// onHostVerb does v to the host selected, destroying once asked; a toast
// says why where it can't be. The key that destroys clears a failed add's
// row, at once: no host is behind it.
func (m Model) onHostVerb(v hostVerb) (tea.Model, tea.Cmd) {
	r := m.hostRowSelected()
	if v == destroyVerb && r.addFailed() {
		return m.clearAdd(r.Name)
	}
	if v == destroyVerb && removable(r.Host) {
		v = removeVerb
	}
	if why := m.cantAct(v, r); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	if v == destroyVerb || v == removeVerb {
		m.destroying = &hostAct{verb: v, host: r.Name, provider: r.Provider, machine: r.Machine, ssh: r.SSH}
		return m, nil
	}
	return m.startVerb(v, r.Host)
}

// onDestroyKey takes y alone as yes, as nothing brings a machine back, and
// not on a screen too small to show what it answers; n, q or Esc as no.
func (m Model) onDestroyKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y":
		if m.tooSmall() {
			return m, nil
		}
	case "n", "q", "esc":
		m.destroying = nil
		return m, nil
	default:
		return m, nil
	}
	m.closeStaleQuestion()
	if m.destroying == nil {
		return m, nil
	}
	r, _ := m.hostNamed(m.destroying.host)
	v := m.destroying.verb
	m.destroying = nil
	if why := m.cantAct(v, r); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	return m.startVerb(v, r.Host)
}

// closeStaleQuestion closes the question whether to destroy a host that has
// left the hosts, or is another machine now, a toast saying so: it would be
// answered for a machine it didn't name.
func (m *Model) closeStaleQuestion() {
	a := m.destroying
	if a == nil {
		return
	}
	switch r, ok := m.hostNamed(a.host); {
	case !ok:
		m.addToast(toastErr, "attn holds no "+a.host+" any more")
	case a.verb == removeVerb && (!removable(r.Host) || r.SSH != a.ssh):
		m.addToast(toastErr, a.host+" is reached elsewhere now: nothing is removed")
	case r.Provider != a.provider || r.Machine != a.machine:
		m.addToast(toastErr, a.host+" is another machine now, "+cmp.Or(r.Machine, "no provider's")+": nothing is destroyed")
	default:
		return
	}
	m.destroying = nil
}

// hostNamed is the row of the host the daemon holds as name.
func (m Model) hostNamed(name string) (hostRow, bool) {
	rows := m.hostsShown()
	i := slices.IndexFunc(rows, func(r hostRow) bool { return r.Name == name && r.add == nil && r.unheld == nil })
	if i < 0 {
		return hostRow{}, false
	}
	return rows[i], true
}

// ── Running ─────────────────────────────────────────────────────────────

// startVerb does v to h, a provider's host.
func (m Model) startVerb(v hostVerb, h model.Host) (tea.Model, tea.Cmd) {
	return m.startAct(hostAct{verb: v, host: h.Name, provider: h.Provider, machine: h.Machine, ssh: h.SSH, working: tally(m.agentsOn(h.Name)).Running})
}

// startAct does a, from now: its command starts, and its host's row says so.
// A host destroyed leaves the hosts, so its agents and details give way to
// them.
func (m Model) startAct(a hostAct) (tea.Model, tea.Cmd) {
	if why := m.hostBusy(a.host); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	a.since = m.now
	run, err := m.runs.startAct(a)
	if err != nil {
		m.addToast(toastErr, "Couldn't "+strings.ToLower(a.verb.label)+" "+a.what()+": "+cleanErr(err))
		return m, nil
	}
	m.setAct(a)
	if a.verb == destroyVerb || a.verb == removeVerb {
		m.hostView.level = hostsLevel
	}
	return m, run.next
}

func (m *Model) setAct(a hostAct) {
	m.act = maps.Clone(m.act)
	if m.act == nil {
		m.act = map[string]*hostAct{}
	}
	m.act[a.host] = &a
}

// onActSaid takes in what run's command has said by now.
func (m Model) onActSaid(msg actSaidMsg) (tea.Model, tea.Cmd) {
	a := msg.run.act
	a.said = msg.run.said.read()
	m.setAct(a)
	return m, msg.run.next
}

// onActEnded reads the hosts once run's command ended, so the host's row
// goes from what was done to how it stands.
func (m Model) onActEnded(msg actEndedMsg) (tea.Model, tea.Cmd) {
	return m, m.readHosts(func(read hostsRead) tea.Msg { return actHeldMsg{msg.run, read} })
}

// onActHeld ends what run did: a toast says how.
func (m Model) onActHeld(msg actHeldMsg) (tea.Model, tea.Cmd) {
	run, a := msg.run, msg.run.act
	delete(m.runs.act, a.host)
	m.act = maps.Clone(m.act)
	delete(m.act, a.host)
	if len(m.act) == 0 {
		m.act = nil
	}
	m.takeRead(msg.hostsRead)
	if a.verb == checkKeyVerb || a.verb == replaceKeyVerb {
		return m.onKeyAct(run)
	}
	said := run.said.read()
	if run.err == nil && a.verb == destroyVerb && !said.destroyed() {
		m.addToast(toastErr, a.unlisted())
		return m, m.requestFetch()
	}
	if run.err == nil {
		m.addToast(toastOK, m.doneWords(a))
		return m, m.requestFetch()
	}
	why := cmp.Or(said.why, "attn host "+a.verb.command+" ended: "+cleanErr(run.err))
	switch {
	case !a.taken(said):
		m.addToast(toastErr, "Couldn't "+strings.ToLower(a.verb.label)+" "+a.host+": "+why)
	case strings.HasPrefix(said.last, a.verb.took):
		m.addToast(toastErr, a.host+" "+a.verb.done+", but attn can't tell whether it's "+a.standsAs()+": "+why)
	default:
		// The command's last word is how the host stands instead.
		m.addToast(toastErr, a.host+" "+a.verb.done+", but it isn't "+a.standsAs()+" yet: "+said.last)
	}
	return m, m.requestFetch()
}

// destroyed reports whether a destroy that is done said the provider
// destroyed the machine.
func (h heard) destroyed() bool { return strings.HasSuffix(h.last, " destroyed") }

// unlisted is what is said of a destroy whose provider listed no such
// machine, as it doesn't asked through another account.
func (a hostAct) unlisted() string {
	return a.host + " is off attn, but " + a.provider + " listed no " + a.machine + " to destroy: it's gone, or another account's"
}

// standsAs is how a's host stands once a is done.
func (a hostAct) standsAs() string {
	if a.verb == resumeVerb {
		return "connected"
	}
	return "asleep"
}

// doneWords is the toast of a done: box paused, 2 agents frozen mid-turn: u
// resumes it.
func (m Model) doneWords(a hostAct) string {
	switch a.verb {
	case pauseVerb:
		words := a.host + " paused"
		if a.working > 0 {
			words += ", " + countOf(a.working, "agent") + " frozen mid-turn"
		}
		return words + ": " + m.resumesIt(a.host, "resumes it")
	case resumeVerb:
		return a.host + " resumed: connected"
	}
	return a.host + " " + a.verb.done
}

// resumesIt is what resumes host, and does: its key here, else the command.
func (m Model) resumesIt(host, does string) string {
	return cmp.Or(m.keys.cap(keys.ResumeHost), "attn host start "+host) + " " + does
}

// ── Drawing ─────────────────────────────────────────────────────────────

// status is what goes on with a's host, for its STATUS.
func (a hostAct) status() string {
	switch {
	case a.verb == checkKeyVerb:
		return "fetching the key it has now"
	case a.verb == replaceKeyVerb:
		return "fetching its key again, to replace the old one with"
	case a.verb == removeVerb:
		return "taking attn off " + a.ssh
	case a.verb == destroyVerb:
		return "destroying " + a.provider + "'s machine " + a.machine
	case a.taken(a.said) && a.verb == pauseVerb:
		return a.provider + " paused it; waiting for it to be asleep"
	case a.taken(a.said):
		return a.provider + " started it; waiting for it to connect"
	}
	return cmp.Or(a.said.last, "asking "+a.provider+" to "+strings.ToLower(a.verb.label)+" it")
}

// destroyBox asks whether to do a, which destroys its host: what goes with
// it, its agents as the board shows them now, and that nothing brings it
// back.
func (m Model) destroyBox(a hostAct) string {
	w := min(maxFormWidth, m.w-4)
	text, subtle := lipgloss.NewStyle().Foreground(m.pal.text), lipgloss.NewStyle().Foreground(m.pal.subtle)
	if a.verb == removeVerb {
		return m.panel(slices.Concat(
			[]string{text.Bold(true).Render("Remove an SSH host") + "  " + text.Render(a.host), ""},
			wrapped(text, "Take attn off "+a.ssh+" and remove "+a.host+" from config.yaml?", w-2),
			wrapped(subtle, "This stops the node, removes its ~/.attn and undoes attn's hook changes. The machine stays. Hosted sessions must end first.", w-2),
			[]string{"", m.pal.keyHints("y", "remove", "n/esc", "cancel")},
		), w, m.pal.errored)
	}
	goes := "Everything on it goes, transcripts included."
	switch n := len(m.agentsOn(a.host)); {
	case n == 1:
		goes = "Its agent ends, and everything on it goes, transcripts included."
	case n > 1:
		goes = fmt.Sprintf("Its %d agents end, and everything on it goes, transcripts included.", n)
	}
	return m.panel(slices.Concat(
		[]string{lipgloss.NewStyle().Foreground(m.pal.errored).Bold(true).Render("Destroy a host") + "  " + text.Render(a.host), ""},
		wrapped(text, "Destroy "+a.host+", "+a.provider+"'s machine "+a.machine+"?", w-2),
		wrapped(subtle, goes+" Nothing brings it back.", w-2),
		[]string{"", m.pal.keyHints("y", "destroy", "n/esc", "cancel")},
	), w, m.pal.errored)
}

// hostVerbKeys are the status bar's keys of the verbs that can be done to r
// now: pause for a machine that runs, resume for one that doesn't, and
// destroy for one known to be attn's, which it isn't until its provider has
// listed it. On a failed add, the key that clears its row.
func (m Model) hostVerbKeys(r hostRow) []string {
	if r.addFailed() {
		return m.keys.pair(keys.DestroyHost, "clear it")
	}
	var pairs []string
	if r.act != nil {
		return nil
	}
	if removable(r.Host) && m.cantAct(removeVerb, r) == "" {
		return m.keys.pair(keys.DestroyHost, "remove")
	}
	for _, v := range hostVerbs {
		known := v == resumeVerb || v == pauseVerb && r.MachineState == model.MachineRunning || v == destroyVerb && r.Ours
		if r.Provider != "" && known && m.cantAct(v, r) == "" {
			pairs = append(pairs, m.keys.pair(v.name, strings.ToLower(v.label))...)
		}
	}
	return pairs
}

// paletteHost is the host the palette's verbs act on: the one selected in
// Hosts as it opens, for a provider or a direct SSH host.
func (m Model) paletteHost() string {
	if r := m.hostRowSelected(); m.onHosts() && (r.Provider != "" || removable(r.Host)) && r.notHeld() == "" {
		return r.Name
	}
	return ""
}

// hostVerbItems are the palette's rows of the verbs, for the host selected
// as it opened; one that can't be done now says why, as all do once the
// selection has moved off it, rather than act on a host you didn't pick.
func (m Model) hostVerbItems() []paletteItem {
	name := m.command.host
	if name == "" {
		return nil
	}
	verbs := hostVerbs
	if removable(m.hostRowSelected().Host) {
		verbs = []hostVerb{removeVerb}
	}
	items := make([]paletteItem, len(verbs))
	for i, v := range verbs {
		items[i] = newItem(kindAction, v.name, v.label+" "+name, v.name, actionSynonyms[v.name])
		if items[i].why = m.cantAct(v, m.hostRowSelected()); m.paletteHost() != name {
			items[i].why = "it is no longer selected"
		}
	}
	return items
}
