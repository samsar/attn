package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// Hosts, a top-level view beside the board, opened by its key (3 by
// default) or the palette's Hosts (docs/ui.md, Hosts): a table of every
// host attn holds, this Mac first, then config.yaml's order, in a box (its
// name, state, the board's agents on it, its system, how attn reaches it,
// and what is wrong there); zen keeps the name, state, agents and status.
// Under them go the hosts this board is adding or failed to (hostadds.go),
// and the machines attn made at a provider that no host holds.
// Enter on a host shows its agents and d its details, one level in, where
// Esc goes back to the hosts; from the hosts, Esc goes to the board. N
// starts an agent on the host selected, as N then tab does on the board,
// signing Claude in there first where it isn't (signin.go), A adds a host at
// a provider (addhost.go), and p, u and X pause, resume and destroy the one
// selected, a provider's (hostacts.go).
// It draws what the board's refresh reads already (GET /v1/hosts and the
// board's agents). Removing and taking a host, and the doctor, stay
// commands, named in its details.
// Switching away keeps the host selected.

// viewHosts is the palette's row that opens Hosts, and its name in the
// rule.
const viewHosts = "hosts"

// hostLevel is how far into Hosts you are.
type hostLevel int

const (
	hostsLevel       hostLevel = iota // the hosts
	hostAgentsLevel                   // the agents of the host selected
	hostDetailsLevel                  // its details
)

// hostsView is Hosts, kept for the board's run: whether it shows, how far
// in, the hosts' table, and the table of a host's agents.
type hostsView struct {
	open   bool
	level  hostLevel
	table  tableState
	agents tableState
}

// Hosts' columns: the widest a host's name and location grow, and the
// narrowest its status is cut to.
const (
	maxHostWidth     = 24
	maxLocationWidth = 24
	minStatusWidth   = 20
	// detailLabelWidth is a details row's label, as wide as location's and
	// two cells.
	detailLabelWidth = 10
)

// hostsItem is the palette's row that opens Hosts, showing key's key.
func (Model) hostsItem(key string) paletteItem {
	it := newItem(kindView, viewHosts, "Hosts", key, viewSynonyms[viewHosts])
	it.detail = "every host attn holds: its state, its agents and what is wrong there"
	return it
}

// openHosts switches to the hosts, the host selected as you left it; one
// level in, it goes back to them; there already, it does nothing. It reads
// nothing: the board's refresh reads the hosts.
func (m Model) openHosts() (Model, tea.Cmd) {
	switch {
	case m.topViewShown() == viewHosts:
		return m, nil
	case m.onHosts():
		m.hostView.level = hostsLevel
		return m, nil
	}
	var closed tea.Cmd
	if m.open.id != "" {
		closed = m.closeAgent()
	}
	m.archived = archivedView{}
	m.leaveViews()
	m.hostView.open, m.hostView.level = true, hostsLevel
	return m, closed
}

// onHosts reports whether Hosts shows, at any level, no agent's view over
// it.
func (m Model) onHosts() bool { return m.hostView.open && m.open.id == "" }

// hostRow is a row of Hosts: a host the daemon holds, with act what this
// board does to it now; or, with add, one this board is adding or failed
// to; or, with unheld, a machine attn made that no host holds. The last two
// have only their name and provider.
type hostRow struct {
	model.Host
	act    *hostAct
	add    *hostAdd
	unheld *model.KeptMachine
}

// key names r for the selection to follow: a host's name, which its add has
// too, so the selection stays on it once it is held.
func (r hostRow) key() string {
	if r.unheld != nil {
		return "unheld/" + r.unheld.Provider + "/" + r.unheld.Machine
	}
	return r.Name
}

// addFailed reports whether r is an add that failed.
func (r hostRow) addFailed() bool { return r.add != nil && r.add.failed != "" }

// notHeld says why r is no host an agent can be on; "" for a host the
// daemon holds, unless this board destroys it.
func (r hostRow) notHeld() string {
	switch {
	case r.unheld != nil:
		return unheldWords
	case r.add != nil && r.add.failed != "":
		return "attn couldn't add it"
	case r.add != nil:
		return "attn is adding it"
	case r.act != nil && r.act.verb == removeVerb:
		return "attn is removing it"
	case r.act != nil && r.act.verb == destroyVerb:
		return "attn is destroying it"
	}
	return ""
}

// unheldWords says what a machine attn made that no host holds is.
const unheldWords = "attn made it, no host holds it"

// hostsShown is the rows of Hosts: every host the daemon holds, as last
// read, this Mac's alone where none were read; those this board adds or
// failed to; then the machines attn made that no host holds. A host being
// added shows as its add alone, whatever the daemon or its provider says of
// it meanwhile.
func (m Model) hostsShown() []hostRow {
	rows := make([]hostRow, 0, len(m.hosts)+len(m.adds)+len(m.unheld)+1)

	for _, h := range m.hosts {
		switch {
		case m.addingHost(h.Name):
		case m.act[h.Name] != nil:
			rows = append(rows, hostRow{Host: h, act: m.act[h.Name]})
		default:
			rows = append(rows, hostRow{Host: h})
		}
	}
	if len(rows) == 0 {
		rows = append(rows, hostRow{Name: model.HostLocal, Kind: model.HostKindLocal})
	}
	for _, a := range m.adds {
		rows = append(rows, hostRow{Name: a.name, Provider: a.provider, add: &a})
	}
	for _, k := range m.unheld {
		if !slices.ContainsFunc(m.adds, func(a hostAdd) bool { return a.name == k.Name && a.provider == k.Provider }) {
			rows = append(rows, hostRow{Name: k.Machine, Provider: k.Provider, unheld: &k})
		}
	}
	return rows
}

// holds reports whether the daemon holds host name, as last read.
func (m Model) holds(name string) bool {
	return slices.ContainsFunc(m.hosts, func(h model.Host) bool { return h.Name == name })
}

// takeHosts keeps the hosts the daemon holds, and the machines attn made
// that none holds, as read now. A failed add whose host it holds after all
// is over, and a question about a host that changed is closed.
func (m *Model) takeHosts(hosts []model.Host, kept []model.KeptMachine) {
	m.hosts, m.unheld, m.hostsErr = hosts, kept, ""
	m.adds = slices.DeleteFunc(slices.Clone(m.adds), func(a hostAdd) bool { return a.failed != "" && m.holds(a.name) })
	m.closeStaleQuestion()
	m.closeStaleKeyForm()
}

// hostRows is the rows of Hosts, which the selection follows by key.
func (m Model) hostRows() table[hostRow] {
	return table[hostRow]{rows: m.hostsShown(), key: hostRow.key, pal: m.pal}
}

// hostRowSelected is the row Hosts' selection is on, which a level in is
// about, and hostSelected its host.
func (m Model) hostRowSelected() hostRow {
	r, _ := m.hostRows().selected(m.hostView.table)
	return r
}

func (m Model) hostSelected() model.Host { return m.hostRowSelected().Host }

// onHostsKey handles a key in Hosts: on a host's agents, as on any table
// of agents; in its details, Enter its agents, Esc and back the hosts; on
// the hosts, Enter and d go in, Esc and back to the board, the moving keys
// move. The rest are shared keys (N, A, the view keys, the keys, the
// palette).
func (m Model) onHostsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch m.hostView.level {
	case hostAgentsLevel:
		return m.onAgentListKey(msg, func(m *Model) { m.hostView.level = hostsLevel })
	case hostDetailsLevel:
		if k == keys.Esc {
			m.hostView.level = hostsLevel
			return m, nil
		}
		switch name := m.keys.in(model.KeyViewHosts, k); name {
		case keys.Back:
			m.hostView.level = hostsLevel
		case keys.HostAgents:
			m.showHostAgents()
		case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last, keys.Details:
		default:
			return m.onSharedKey(name)
		}
		return m, nil
	case hostsLevel:
	}
	if k == keys.Esc {
		m.leaveViews()
		return m, nil
	}
	switch name := m.keys.in(model.KeyViewHosts, k); name {
	case keys.Back:
		m.leaveViews()
	case keys.HostAgents:
		m.showHostAgents()
	case keys.Details:
		m.hostView.level = hostDetailsLevel
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.First, keys.Last:
		_, h := m.bodySize()
		m.hostsTable().move(&m.hostView.table, name, h)
	default:
		return m.onSharedKey(name)
	}
	return m, nil
}

// showHostAgents goes one level in, to the agents of the host selected,
// the first selected, sorted as a host's agents were last. A machine no
// host holds has none to show, which a toast says.
func (m *Model) showHostAgents() {
	if r := m.hostRowSelected(); r.unheld != nil {
		m.addToast(toastErr, "No agents on "+r.Name+": "+r.notHeld())
		return
	}
	m.hostView.level = hostAgentsLevel
	m.hostView.agents = tableState{sorted: m.hostView.agents.sorted, desc: m.hostView.agents.desc}
}

// cantStartOn says why no agent can start on h now, whatever its harness
// (cantStart): "" where one can, this Mac always, or could once the board
// signed one in (toSignIn).
func (m Model) cantStartOn(h model.Host) string { return cantStart(h, m.toSignIn(h)) }

// toSignIn is the harness to sign in on h before any agent can start there: the
// one a new agent there would use; "" where one there needs no sign-in.
func (m Model) toSignIn(h model.Host) string {
	var ids []string
	for _, hh := range h.Harnesses {
		switch {
		case hh.Missing:
		case !hh.NoModel():
			return ""
		default:
			ids = append(ids, hh.ID)
		}
	}
	if len(ids) == 0 {
		return ""
	}
	return m.defaultHarness(h.Name, ids)
}

// cantStart says why no agent of harness can start on h now: its node isn't
// connected, as the daemon would refuse it; or the harness there says it
// isn't signed in, and either the tmux there, as its node found it when it
// connected, starts none, or a sign-in isn't the board's to do. "" where one
// can, this Mac always, or could once the board signed it in (signsIn).
func cantStart(h model.Host, harness string) string {
	switch {
	case h.Name == model.HostLocal:
		return ""
	case h.State != model.HostConnected:
		words := h.Name + " " + h.StateWords()
		if h.Why != "" {
			words += " (" + h.Why + ")"
		}
		return words
	case !h.SignedOut(harness):
		return ""
	case tmuxStartsNone(h):
		return h.Tmux.Words()
	case !signsIn(h, harness):
		hh, _ := h.Harness(harness)
		return fmt.Sprintf("%s on %s isn't signed in: run %s there, as attn reaches %s by its command alone", cmp.Or(hh.Name, model.HarnessWord(harness)), h.Name, model.HarnessFactsOf(harness).SignIn, h.Name)
	}
	return ""
}

// tmuxStartsNone reports whether the tmux h's node found as it connected
// starts no agents. It may have been replaced since, which the node sees as
// it is asked to start one.
func tmuxStartsNone(h model.Host) bool { return h.Tmux != nil && !h.Tmux.Starts }

// claudeOn is Claude on h: as its node says, or, on this Mac, as the
// daemon's status does, where whether it is signed in is unknown; false
// where neither says.
func (m Model) claudeOn(h model.Host) (model.HostHarness, bool) {
	if h.Kind != model.HostKindLocal {
		return h.Harness(model.HarnessClaude)
	}
	c := model.HostHarness{ID: model.HarnessClaude, Version: cmp.Or(m.status.Claude.Version, m.board.Installed), Hooks: m.status.Hooks.Installed}
	for _, hs := range m.status.Harnesses {
		if hs.ID == model.HarnessClaude {
			c.Name, c.Version = hs.Name, cmp.Or(hs.Version, c.Version)
		}
	}
	return c, c.Version != ""
}

// answers reports whether h's node answers: this Mac always, another host
// while connected.
func answers(h model.Host) bool {
	return h.Kind == model.HostKindLocal || h.State == model.HostConnected
}

// ── What is wrong on a host ─────────────────────────────────────────────

// trouble is how much a problem on a host matters, which its color says.
type trouble int

const (
	// noAnswer: the host doesn't answer, in the error color.
	noAnswer trouble = iota
	// toFix: something you should fix, in the needs-you color.
	toFix
	// merelySo: worth knowing, nothing to fix, subtle.
	merelySo
)

// problem is something wrong on a host: in a few words for its STATUS, and
// whole for its details.
type problem struct {
	short, long string
	trouble     trouble
}

// hostProblems is what is wrong on h, the worst first: an upgrade that
// failed, its provider failing, its machine missing or in error, or why it
// doesn't answer, a login it needs or a key that changed in a few words; an upgrade under way, or
// that it is still connecting; then a harness not signed in, no hooks, a tmux
// that can't start agents; then a gap in its log.
func (m Model) hostProblems(h model.Host) []problem {
	var out []problem
	u := h.Upgrade
	switch {
	case u != nil && u.Failed != "":
		out = append(out, problem{"upgrade failed: " + u.Failed, "upgrading to " + u.To + " failed " + u.Step + ": " + u.Failed, noAnswer})
	case u != nil:
		out = append(out, problem{u.Step, "upgrading to " + u.To + ": " + u.Step, merelySo})
	case h.ProviderFailing != "":
		out = append(out, problem{"provider failing: " + h.ProviderFailing, h.Provider + " isn't answering: " + h.ProviderFailing, noAnswer})
	case h.MachineShown():
		out = append(out, m.machineProblems(h)...)
	case h.State == model.HostOffline || h.State == model.HostRefused:
		why := cmp.Or(h.Why, "it doesn't answer")
		p := problem{why, why, noAnswer}
		if h.NeedsLogin {
			p.short, p.trouble = "needs a login", toFix
		}
		if h.KeyChanged {
			p.short, p.trouble = "host key changed", toFix
		}
		out = append(out, p)
	case h.State == model.HostConnecting:
		out = append(out, problem{"not reached yet", "not reached yet", merelySo})
	}
	for _, hh := range h.Harnesses {
		switch {
		case signedOut(hh):
			severity := toFix
			if h.LeavesSignIn(hh) {
				severity = merelySo
			}
			out = append(out, problem{hh.ID + " not signed in", model.HarnessWord(hh.ID) + " isn't signed in there", severity})
		case !hh.Missing && hh.NoModel():
			out = append(out, problem{hh.ID + " no model", model.HarnessWord(hh.ID) + " has no model to run", merelySo})
		}
	}
	if c, known := m.claudeOn(h); known && !c.Missing && !c.Hooks {
		out = append(out, problem{"no hooks", "no hooks: attn can't tell its agents' state from Claude's hooks", toFix})
	}
	if t := h.Tmux; t != nil && !t.Starts {
		out = append(out, problem{strings.TrimSpace("tmux " + t.Version + " " + t.Why), "tmux " + tmuxWords(t), toFix})
	}
	if h.Gap != nil {
		out = append(out, problem{"a gap in its log", h.Gap.Words(), merelySo})
	}
	return out
}

// machineProblems is what is wrong with a provider host's machine that
// isn't running: missing, in error, unlisted, or in a state attn doesn't
// know; and, merely so, what wakes one asleep or stopped, or that attn
// waits for one starting or not listed yet.
func (m Model) machineProblems(h model.Host) []problem {
	switch h.MachineState {
	case model.MachineAsleep:
		return []problem{{m.resumesIt(h.Name, "resumes it"), "", merelySo}}
	case model.MachineStopped:
		return []problem{{m.resumesIt(h.Name, "starts it"), "", merelySo}}
	case model.MachineStarting:
		return []problem{{"attn dials it once it runs", "", merelySo}}
	case model.MachineMissing:
		words := "missing: " + h.Provider + " lists no " + h.Name
		if !h.MachineSince.IsZero() {
			words += " since " + h.MachineSince.Local().Format(machineClock)
		}
		return []problem{{words, words, toFix}}
	case model.MachineError:
		why := cmp.Or(h.MachineWhy, "as "+h.Provider+" says")
		return []problem{{"in error: " + why, h.Provider + " says " + h.Name + " is in error: " + why, noAnswer}}
	case model.MachineUnknown:
		switch {
		case h.MachineUnlisted:
			return []problem{{h.Provider + " lists no " + h.Machine, h.Why, toFix}}
		case h.MachineWhy == "":
			return []problem{{"not listed yet", h.Why, merelySo}}
		}
		return []problem{{h.Provider + " says " + h.MachineWhy, h.Why, toFix}}
	case model.MachineRunning:
	}
	return nil
}

// machineClock is how a machine's since reads in the hosts' words: 10:42.
const machineClock = "15:04"

// troubleStyle is the color of a problem that matters as t does.
func (m Model) troubleStyle(t trouble) lipgloss.Style {
	switch t {
	case noAnswer:
		return lipgloss.NewStyle().Foreground(m.pal.errored)
	case toFix:
		return lipgloss.NewStyle().Foreground(m.pal.needs)
	case merelySo:
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle)
}

// hostStatus is h's STATUS: a green ok where nothing is wrong, else each
// problem in a few words, in its color.
func (m Model) hostStatus(h model.Host) string {
	problems := m.hostProblems(h)
	if len(problems) == 0 {
		return lipgloss.NewStyle().Foreground(m.pal.running).Render("ok")
	}
	words := make([]string, len(problems))
	for i, p := range problems {
		words[i] = m.troubleStyle(p.trouble).Render(p.short)
	}
	return strings.Join(words, lipgloss.NewStyle().Foreground(m.pal.faint).Render(" · "))
}

// ── Drawing ─────────────────────────────────────────────────────────────

// hostsBody is Hosts, w×h, at its level: the hosts, a host's agents, or
// its details.
func (m Model) hostsBody(w, h int) string {
	if !m.haveData {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render("loading the hosts…"))
	}
	switch m.hostView.level {
	case hostAgentsLevel:
		return m.hostAgents().draw(m.hostView.agents, w, h)
	case hostDetailsLevel:
		return m.rowDetails(m.hostRowSelected(), w, h)
	case hostsLevel:
	}
	return m.hostsTable().draw(m.hostView.table, w, h)
}

// hostsTable is the hosts as a table: NAME, STATE, AGENTS, SYSTEM,
// LOCATION and STATUS, a host that doesn't answer, or that the daemon
// doesn't hold, dimmed but for its state and status; under them, why the
// hosts couldn't be read, or, where this Mac is the only one, how to add
// one.
func (m Model) hostsTable() table[hostRow] {
	t := m.hostRows()
	counts := make(map[string]model.Counts, len(t.rows))
	totals := 1
	for _, r := range t.rows {
		c := tally(m.agentsAt(r))
		counts[r.key()], totals = c, max(totals, len(strconv.Itoa(c.Total)))
	}
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	t.title, t.zen, t.slim = viewHosts, m.zen(), m.narrow()
	t.cols = []column[hostRow]{
		{header: "NAME", width: fitUpTo(maxHostWidth), zen: true, name: true, slim: slimText, cell: func(r hostRow) string { return text.Render(r.Name) }},
		{header: "STATE", width: fitUpTo(0), zen: true, lit: true, slim: slimLead, brief: m.hostDot, cell: m.rowState},
		{header: "AGENTS", width: fitUpTo(0), zen: true, cell: func(r hostRow) string {
			if r.unheld != nil {
				return subtle.Render(fitRight("–", totals))
			}
			if t.slim {
				return m.countsCell(counts[r.key()], 1) // in no column
			}
			return m.countsCell(counts[r.key()], totals)
		}, slim: slimEnd, brief: func(r hostRow) string {
			if r.notHeld() != "" || !answers(r.Host) {
				return m.rowState(r)
			}
			return m.countsOf(counts[r.key()])
		}},
		{header: "SYSTEM", width: fitUpTo(0), drop: 2, cell: func(r hostRow) string { return subtle.Render(systemOf(r.Host)) }},
		{header: "LOCATION", width: fitUpTo(maxLocationWidth), drop: 1, cell: func(r hostRow) string { return subtle.Render(rowLocation(r)) }},
		{header: "STATUS", width: flexFrom(minStatusWidth), zen: true, lit: true, most: 3, cell: m.rowStatus},
	}
	t.dim = func(r hostRow) bool { return r.notHeld() != "" || !answers(r.Host) }
	t.foot = m.hostsFoot()
	return t
}

// hostDot is r's state as a dot in its color, filled where it answers, and in its
// first problem's color where it has one.
func (m Model) hostDot(r hostRow) string {
	switch {
	case r.notHeld() != "" || !answers(r.Host):
		state := m.rowState(r)
		return strings.Replace(state, ansi.Strip(state), "○", 1)
	default:
		if problems := m.hostProblems(r.Host); len(problems) > 0 {
			return m.troubleStyle(problems[0].trouble).Render("●")
		}
		return fg(m.pal.running).Render("●")
	}
}

// hostsFoot is what goes under the hosts: why they couldn't be read, or,
// where this Mac is the only one, how to add one.
func (m Model) hostsFoot() []string {
	w, _ := m.bodySize()
	w -= 5 // the box's edges, the selection's bar and a cell each side
	stuck := lipgloss.NewStyle().Foreground(m.pal.stuck)
	switch {
	case m.hostsErr != "" && len(m.hosts) > 0:
		return wrapped(stuck, "attn couldn't read the hosts just now: "+m.hostsErr+"; they show as last read", w)
	case m.hostsErr != "":
		return wrapped(stuck, "attn couldn't read the hosts: "+m.hostsErr, w)
	case len(m.hosts) == 0:
		return wrapped(stuck, "attn couldn't read the hosts: the daemon served none", w)
	case len(m.hostsShown()) == 1:
		return wrapped(lipgloss.NewStyle().Foreground(m.pal.faint), m.howToAdd(), w)
	}
	return nil
}

// howToAdd is what adds a host from here, and which.
func (m Model) howToAdd() string {
	makers := m.makers()
	names := make([]string, len(makers))
	for i, p := range makers {
		names[i] = p.Name
	}
	which := bySSH
	if len(names) > 0 {
		which = "a new machine at " + strings.Join(names, " or ") + ", or " + bySSH
	}
	return m.addKey() + " adds a host: " + which
}

// agentsAt is the board's agents on r, none on one the daemon doesn't hold:
// those of a host being destroyed are there until it is gone.
func (m Model) agentsAt(r hostRow) []model.Agent {
	if r.add != nil || r.unheld != nil {
		return nil
	}
	return m.agentsOn(r.Name)
}

// agentsOn is the board's agents on host, in its order.
func (m Model) agentsOn(host string) []model.Agent {
	var out []model.Agent
	for _, a := range m.boardOrder() {
		if cmp.Or(a.Host, model.HostLocal) == host {
			out = append(out, a)
		}
	}
	return out
}

// tally counts agents by state, as the board's counts do.
func tally(agents []model.Agent) model.Counts {
	var c model.Counts
	for _, a := range agents {
		switch a.State {
		case model.StateNeedsYou:
			c.NeedsYou++
		case model.StateRunning:
			c.Running++
		case model.StateWaiting:
			c.Waiting++
		case model.StatePaused:
			c.Paused++
		case model.StateUnknown:
			c.Unknown++
		case model.StateDone, model.StateDropped, model.StateEnded:
		}
		c.Total++
	}
	return c
}

// countsCell is how many agents c counts: the total, right-aligned in
// totals cells, then each state's count in brackets, as the app bar says
// them; a faint 0 for none.
func (m Model) countsCell(c model.Counts, totals int) string {
	if c.Total == 0 {
		return lipgloss.NewStyle().Foreground(m.pal.faint).Render(fitRight("0", totals))
	}
	out := lipgloss.NewStyle().Foreground(m.pal.text).Render(fitRight(strconv.Itoa(c.Total), totals))
	if each := m.countsOf(c); each != "" {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		out += faint.Render(" (") + each + faint.Render(")")
	}
	return out
}

// hostState is h's state in the words attn host list says it: connected in
// the running color; offline and refused (a failed upgrade among them) in
// the error color; connecting and upgrading subtle; – where none was read.
func (m Model) hostState(h model.Host) string {
	return m.hostStateIn(h, h.StateWords())
}

// hostStateShort is hostState as the hosts table says it: an offline host
// says for how long (offline 12m), so STATUS keeps its room; the clock time
// is in its details. A provider host whose machine isn't running says the
// machine's state, for how long (asleep 1h).
func (m Model) hostStateShort(h model.Host) string {
	if h.MachineShown() {
		return m.machineStateIn(h, h.MachineStateWords(m.now))
	}
	words := h.StateWords()
	if h.State == model.HostOffline && !h.Since.IsZero() {
		words = "offline " + model.FormatSince(m.now.Sub(h.Since))
	}
	return m.hostStateIn(h, words)
}

// machineStateIn is words in h's machine's state's color: asleep and
// stopped faint, as nothing is wrong; starting subtle; missing in the
// needs-you color; error in the error color.
func (m Model) machineStateIn(h model.Host, words string) string {
	color := m.pal.subtle
	switch h.MachineState {
	case model.MachineAsleep, model.MachineStopped:
		color = m.pal.faint
	case model.MachineMissing:
		color = m.pal.needs
	case model.MachineError:
		color = m.pal.errored
	case model.MachineRunning, model.MachineStarting, model.MachineUnknown:
	}
	return lipgloss.NewStyle().Foreground(color).Render(words)
}

// hostStateIn is words in h's state's color.
func (m Model) hostStateIn(h model.Host, words string) string {
	style := lipgloss.NewStyle().Foreground(m.pal.subtle)
	switch h.State {
	case model.HostConnected:
		style = lipgloss.NewStyle().Foreground(m.pal.running)
	case model.HostOffline, model.HostRefused:
		style = lipgloss.NewStyle().Foreground(m.pal.errored)
	case "":
		style = lipgloss.NewStyle().Foreground(m.pal.faint)
	case model.HostConnecting, model.HostUpgrading:
	}
	return style.Render(cmp.Or(words, "–"))
}

// rowState is r's STATE: a host's (hostStateShort); pausing, resuming,
// destroying or adding, for how long, subtle; failed, in the error color;
// kept, faint.
func (m Model) rowState(r hostRow) string {
	switch {
	case r.unheld != nil:
		return lipgloss.NewStyle().Foreground(m.pal.faint).Render("kept")
	case r.add != nil && r.add.failed != "":
		return lipgloss.NewStyle().Foreground(m.pal.errored).Render("failed")
	case r.add != nil:
		return lipgloss.NewStyle().Foreground(m.pal.subtle).Render("adding " + model.FormatSince(m.now.Sub(r.add.since)))
	case r.act != nil:
		return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(r.act.verb.doing + " " + model.FormatSince(m.now.Sub(r.act.since)))
	}
	return m.hostStateShort(r.Host)
}

// rowStatus is r's STATUS: a host's (hostStatus), or what this board does
// to it; what its add last said or why it failed; what a machine no host holds is, and its state where it
// isn't running.
func (m Model) rowStatus(r hostRow) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	switch {
	case r.unheld != nil && r.unheld.State != model.MachineRunning:
		return subtle.Render(unheldWords + " · " + string(r.unheld.State))
	case r.unheld != nil:
		return subtle.Render(unheldWords)
	case r.add != nil && r.add.failed != "":
		return lipgloss.NewStyle().Foreground(m.pal.errored).Render(r.add.failed)
	case r.add != nil:
		return subtle.Render(cmp.Or(r.add.said.last, "starting "+r.add.command()))
	case r.act != nil:
		return subtle.Render(r.act.status())
	}
	return m.hostStatus(r.Host)
}

// rowLocation is r's LOCATION: a host's (locationOf); an add's provider or
// destination; the provider of a machine no host holds and where it says it
// is, less the machine's name, which is its row's.
func rowLocation(r hostRow) string {
	switch {
	case r.unheld != nil:
		return strings.TrimSpace(r.Provider + " " + strings.TrimSpace(strings.TrimPrefix(r.unheld.Location, r.unheld.Machine)))
	case r.add != nil:
		return r.add.location()
	}
	return locationOf(r.Host)
}

// systemOf is h's system as its node's handshake says it (linux/amd64);
// – before any.
func systemOf(h model.Host) string {
	if n := h.Node; n != nil && n.OS != "" {
		return n.OS + "/" + n.Arch
	}
	return "–"
}

// locationOf is where h is: this Mac, its provider and where it says its
// machine is, its ssh destination, or its exec command (which the daemon
// doesn't serve).
func locationOf(h model.Host) string {
	switch {
	case h.Kind == model.HostKindLocal:
		return "this machine"
	case h.Provider != "":
		return h.Provider + " " + cmp.Or(h.Location, h.Machine)
	case h.SSH != "":
		return h.SSH
	case h.Kind == model.HostKindExec:
		return "its command (exec:)"
	}
	return string(h.Kind)
}

// hostAgents is the agents of the host selected, as Agents' table has them
// but for the host; with none, what N does there, if one can start by then.
func (m Model) hostAgents() table[model.Agent] {
	r := m.hostRowSelected()
	t := m.agentsTable(m.agentsAt(r), false)
	none, starts := "no agents on "+r.Name+" yet", startsOne
	switch why := r.notHeld(); {
	case why != "":
		none, starts = "no agents on "+r.Name+": "+why, ""
	case r.NeedsLogin:
		none, starts = "no agents on "+r.Name+": it needs a login", logsIn
	case r.KeyChanged:
		none, starts = "no agents on "+r.Name+": its host key changed", showsKeys
	case m.cantStartOn(r.Host) != "", tmuxStartsNone(r.Host):
		starts = ""
	case m.toSignIn(r.Host) != "":
		starts = signsInWords(m.toSignIn(r.Host))
	}
	t.empty = m.noAgents(m.hostView.agents.search, none, starts)
	return t
}

// details is the rows of a details box, each wrapped or cut to room cells.
type details struct {
	m     Model
	room  int
	lines []string
}

// newDetails is the details of a box w cells wide, a blank line first.
func (m Model) newDetails(w int) *details {
	return &details{m: m, room: w - 5, lines: []string{""}} // the box's edges, the bar's cell and a cell each side
}

// add adds a row, value wrapped under its label; drawn one whose value is
// drawn already, in colors of its own.
func (d *details) add(label, value string, style lipgloss.Style) {
	for _, l := range d.m.detailRows(label, value, style, d.room) {
		d.lines = append(d.lines, "  "+l)
	}
}

func (d *details) drawn(label, value string) {
	d.lines = append(d.lines, "  "+d.m.detailLine(label, value, d.room))
}

// rowDetails is r's details, w×h.
func (m Model) rowDetails(r hostRow, w, h int) string {
	switch {
	case r.unheld != nil:
		return m.unheldDetails(*r.unheld, w, h)
	case r.add != nil:
		return m.addDetails(*r.add, w, h)
	}
	return m.hostDetails(r, w, h)
}

// addDetails is the details of an add: why it failed and what tries it
// again, or since when it runs; what was asked for; then what else its
// command said, oldest first, the last lines where not all fit.
func (m Model) addDetails(a hostAdd, w, h int) string {
	d := m.newDetails(w)
	text, subtle := lipgloss.NewStyle().Foreground(m.pal.text), lipgloss.NewStyle().Foreground(m.pal.subtle)
	if a.failed != "" {
		fix := fmt.Sprintf("%s, with %s selected, tries again", m.addKey(), a.name)
		switch {
		case a.newKey != "":
			fix = fmt.Sprintf("%s, with %s selected, trusts this key and tries again", m.addKey(), a.name)
		case a.changed != nil:
			fix = fmt.Sprintf("%s, with %s selected, asks whether to trust the new key, and tries again", m.addKey(), a.name)
		case a.needsLogin && a.noKeys:
			fix = fmt.Sprintf("%s, with %s selected, logs in, offering it none of your keys, and tries again", m.addKey(), a.name)
		case a.needsLogin:
			fix = fmt.Sprintf("%s, with %s selected, logs in and tries again", m.addKey(), a.name)
		case a.dest == "":
			fix += ", taking up a machine " + a.provider + " made for it"
		}
		d.add("why", a.failed, lipgloss.NewStyle().Foreground(m.pal.errored))
		d.add("fix", fix, text)
		if x := m.keys.cap(keys.DestroyHost); x != "" {
			d.add("", x+" clears this row", text)
		}
	} else {
		d.add("state", "adding since "+clock(a.since), subtle)
	}
	machine := "a new one at " + a.provider
	switch {
	case a.dest != "":
		machine = bySSH
	case a.goesOn != "":
		machine = a.provider + "'s " + a.goesOn + ", which attn made before"
	case len(a.flags) > 0:
		machine += " · " + strings.Join(a.flags, " · ")
	}
	d.add("machine", machine, text)
	if a.dest != "" {
		d.add("location", "ssh "+a.dest, text)
	}
	hooks := "no"
	if a.hooks {
		hooks = "yes"
	}
	d.add("hooks", hooks, text)
	lines := a.said.lines
	if last := len(lines) - 1; a.failed != "" && last >= 0 && strings.Contains(lines[last], a.failed) {
		lines = lines[:last] // the why, above
	}
	said := m.newDetails(w)
	said.lines = nil
	label := "said"
	for _, l := range lines {
		said.add(label, l, subtle)
		label = ""
	}
	// The box's edges take two rows, and the count of what is out of sight
	// one.
	if room := h - 2 - len(d.lines); len(said.lines) > room && room > 1 {
		hidden := len(said.lines) - (room - 1)
		d.add("said", fmt.Sprintf("▲ %d more", hidden), lipgloss.NewStyle().Foreground(m.pal.faint))
		said.lines = said.lines[hidden:]
	}
	return m.pal.box(a.name, "", append(d.lines, said.lines...), w, h)
}

// unheldDetails is the details of a machine attn made that no host holds:
// what it is, both ways on, and its state and where it is, as its provider
// last said.
func (m Model) unheldDetails(k model.KeptMachine, w, h int) string {
	d := m.newDetails(w)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	goesOn := m.addKey() + ", with it selected, goes on with it as " + k.Name
	if k.Name == "" {
		goesOn = "attn host add <name> " + k.Provider + " " + k.Machine + " holds it"
	}
	d.add("why", unheldWords, lipgloss.NewStyle().Foreground(m.pal.needs))
	d.add("fix", goesOn, text)
	d.add("", model.RemovalWords(k.Provider, k.Machine), text)
	d.add("state", string(k.State)+", as "+k.Provider+" says", lipgloss.NewStyle().Foreground(m.pal.subtle))
	d.add("location", model.Host{Provider: k.Provider, Machine: k.Machine, Location: k.Location, MachineKind: k.Kind, Ours: true}.MachineWords(), text)
	return m.pal.box(k.Machine, "", d.lines, w, h)
}

// hostDetails is r's host's details in a box titled with its name, w×h:
// what is wrong and what fixes it first, or what this board does to it; then
// a row each for its state (a provider's machine's while it isn't running),
// where it is and how it's
// kept, its machine and system, a provider host's idle policy, its tmux,
// attn, Claude and any other harness there, its home, the last gap in its
// log and its agents, each wrapped under its label.
func (m Model) hostDetails(r hostRow, w, ht int) string {
	h := r.Host
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	d := m.newDetails(w)
	if a := r.act; a != nil {
		d.add("now", a.verb.doing+" since "+clock(a.since)+": "+a.status(), lipgloss.NewStyle().Foreground(m.pal.subtle))
	} else {
		label := "why"
		for _, p := range m.hostProblems(h) {
			if p.trouble != merelySo {
				d.add(label, p.long, m.troubleStyle(p.trouble))
				label = ""
			}
		}
		label = "fix"
		for _, fix := range m.hostFixes(h) {
			d.add(label, fix, text)
			label = ""
		}
	}
	state := m.hostState(h)
	switch {
	case h.MachineShown():
		state = m.machineStateIn(h, h.MachineSinceWords()+", as "+h.Provider+" says")
	case h.State != model.HostOffline && !answers(h) && !h.Since.IsZero():
		state += lipgloss.NewStyle().Foreground(m.pal.subtle).Render(" since " + clock(h.Since))
	}
	d.drawn("state", state)
	d.add("location", reachedWords(h), text)
	machine := "–"
	if n := h.Node; n != nil {
		machine = cmp.Or(n.Machine, "–")
	}
	d.add("machine", machine+" · "+systemOf(h), text)
	if h.Provider != "" {
		d.add("idle", "keep: attn pauses and stops no machine by itself", text)
	}
	if t := h.Tmux; h.Kind != model.HostKindLocal {
		d.add("tmux", tmuxVersion(t), text)
	}
	d.add("attn", m.attnWords(h), text)
	d.add("claude", m.claudeWords(h), text)
	for _, hh := range h.Harnesses {
		if hh.ID != model.HarnessClaude {
			d.add(hh.ID, otherWords(h, hh), text)
		}
	}
	home := h.Home
	if h.Kind == model.HostKindLocal {
		home = m.homeDir
	}
	d.add("home", orDash(home), text)
	if h.Gap != nil {
		d.add("gap", h.Gap.Words(), text)
	}
	agents := tally(m.agentsOn(h.Name))
	d.drawn("agents", m.countsCell(agents, len(strconv.Itoa(agents.Total))))
	return m.pal.box(h.Name, "", d.lines, w, ht)
}

// detailRows is a details row, w cells wide: its label faint, then value
// in style, wrapped under the label's width.
func (m Model) detailRows(label, value string, style lipgloss.Style, w int) []string {
	head := lipgloss.NewStyle().Foreground(m.pal.faint).Render(fit(label, detailLabelWidth))
	var out []string
	for l := range strings.SplitSeq(ansi.Wrap(value, max(w-detailLabelWidth, 1), ""), "\n") {
		out = append(out, head+style.Render(l))
		head = strings.Repeat(" ", detailLabelWidth)
	}
	return out
}

// detailLine is a details row whose value is drawn already, cut to fit w
// cells.
func (m Model) detailLine(label, value string, w int) string {
	return lipgloss.NewStyle().Foreground(m.pal.faint).Render(fit(label, detailLabelWidth)) + cut(value, max(w-detailLabelWidth, 1))
}

// reachedWords is how attn reaches h: this Mac; its provider's machine,
// never its destination; ssh and its destination; or its command; then
// how its node is kept running.
func reachedWords(h model.Host) string {
	var words []string
	switch {
	case h.Kind == model.HostKindLocal:
		return "this machine"
	case h.Provider != "":
		words = append(words, h.MachineWords())
	case h.SSH != "":
		words = append(words, "ssh "+h.SSH)
	case h.Kind == model.HostKindExec:
		words = append(words, "its command in config.yaml (exec:)")
	default:
		words = append(words, string(h.Kind))
	}
	if h.Kept != nil {
		words = append(words, h.Kept.Words())
	}
	return strings.Join(words, " · ")
}

// tmuxWords is why attn can't start agents with the tmux a host's node
// found: 3.4 is too old for attn to start agents (3.5 or later).
func tmuxWords(t *model.HostTmux) string {
	if t.Version != "" {
		return t.Version + " is " + t.Why
	}
	return t.Why
}

// tmuxVersion is the version of the tmux a host's node found, and, for
// attn's own, why it isn't the system's: 3.8a, attn's own: the system has
// none. – where it hasn't said.
func tmuxVersion(t *model.HostTmux) string {
	switch {
	case t == nil || t.Version == "":
		return "–"
	case t.Own != "":
		return strings.TrimPrefix(t.Words(), "tmux ")
	}
	return t.Version
}

// attnWords is attn on h: an upgrade under way; else its node's build,
// whether it is this Mac's, and how far its clock is from this Mac's; –
// before any handshake. An upgrade that failed is a problem of its own.
func (m Model) attnWords(h model.Host) string {
	if u := h.Upgrade; u != nil && u.Failed == "" {
		return "upgrading to " + u.To + ": " + u.Step
	}
	n := h.Node
	if n == nil || n.Version == "" {
		return "–"
	}
	if h.Kind == model.HostKindLocal {
		return n.Build()
	}
	parts := []string{n.Build()}
	if mac := m.hostsShown()[0].Node; mac != nil && mac.Version != "" {
		if mac.Version == n.Version && mac.Commit == n.Commit {
			parts = append(parts, "this machine's build")
		} else {
			parts = append(parts, "not this machine's "+mac.Build())
		}
	}
	return strings.Join(append(parts, "clock "+model.SkewWords(n.Skew())), " · ")
}

// claudeWords is Claude on h for its details: its version, whether it is
// signed in and how, and whether attn's hooks run there; – where nothing
// says. What is wrong there is a problem of its own.
func (m Model) claudeWords(h model.Host) string {
	c, ok := m.claudeOn(h)
	switch {
	case !ok:
		return "–"
	case c.Missing:
		return notThere
	}
	words := nonEmpty(c.Version, signInState(c))
	if c.Hooks {
		words = append(words, "hooks in")
	} else {
		words = append(words, "no hooks")
	}
	return strings.Join(words, " · ")
}

// signInState says whether hh, a harness with one sign-in, is signed in, and
// how; "" where nothing says.
func signInState(hh model.HostHarness) string {
	switch {
	case hh.SignedIn == nil:
		return ""
	case !*hh.SignedIn:
		return "not signed in"
	case hh.Method != "":
		return "signed in (" + hh.Method + ")"
	}
	return "signed in"
}

// notThere says a harness isn't on a host, in its details.
const notThere = "not on its login PATH"

// otherWords is hh, a harness other than Claude on h, for its details: its
// version, whether it is signed in, or the accounts connected in it, and how
// attn's hooks in it stand, or that it isn't there.
func otherWords(h model.Host, hh model.HostHarness) string {
	if hh.Missing {
		return notThere
	}
	words := nonEmpty(hh.Version)
	switch accounts := model.HarnessFactsOf(hh.ID).Accounts; {
	case !accounts && hh.SignedIn == nil && h.Kind != model.HostKindLocal:
		words = append(words, "attn can't tell whether it is signed in")
	case !accounts:
		words = append(words, nonEmpty(signInState(hh))...)
	case hh.Accounts != nil:
		words = append(words, hh.Accounts.Words())
	}
	if hh.NoModel() && !signedOut(hh) {
		words = append(words, "no model to run")
	}
	return strings.Join(append(words, h.HooksWords(hh)), " · ")
}

// hostFixes are the commands that fix what needs you on h: starting a
// provider's machine asleep or stopped, forgetting one missing, logging ssh
// in where it needs you to, or replacing its key, the doctor for a host otherwise offline or
// refused, signing in a harness that needs it, putting attn's hooks there; on this Mac,
// installing its hooks.
func (m Model) hostFixes(h model.Host) []string {
	c, known := m.claudeOn(h)
	if h.Kind == model.HostKindLocal {
		if known && !c.Hooks {
			return []string{"attn install hooks"}
		}
		return nil
	}
	var fixes []string
	switch {
	case h.ProviderFailing == "" && (h.MachineState == model.MachineAsleep || h.MachineState == model.MachineStopped):
		fix := "attn host start " + h.Name
		if key := m.keys.cap(keys.ResumeHost); key != "" {
			fix = key + " resumes it, as " + fix + " does"
		}
		fixes = append(fixes, fix)
	case h.ProviderFailing == "" && h.MachineState == model.MachineMissing:
		fixes = append(fixes, "attn host forget "+h.Name)
	case h.MachineState == model.MachineStarting:
	case h.NeedsLogin:
		fix := terminal.Login{Host: h.Name, NoKeys: h.TooManyKeys}.Command()
		if key := m.keys.cap(keys.New); key != "" {
			fix = key + " logs in, as " + fix + " does"
		}
		fixes = append(fixes, fix)
	case h.KeyChanged:
		fix := "attn host key " + h.Name
		if key := m.keys.cap(keys.New); key != "" {
			fix = key + " shows both keys, and asks, as " + fix + " does"
		}
		fixes = append(fixes, fix)
	case h.State == model.HostOffline || h.State == model.HostRefused:
		fixes = append(fixes, "attn doctor --host "+h.Name)
	}
	for _, hh := range h.Harnesses {
		if !signedOut(hh) || h.LeavesSignIn(hh) || !signsIn(h, hh.ID) {
			continue
		}
		fix := model.SignInCommand(h.Name, hh.ID)
		if key := m.keys.cap(keys.New); key != "" && m.toSignIn(h) == hh.ID && m.cantStartOn(h) == "" {
			fix = key + " signs it in, as " + fix + " does"
		}
		fixes = append(fixes, fix)
	}
	if h.SSH != "" && known && !c.Missing && !c.Hooks {
		fixes = append(fixes, "attn host add "+h.Name+" --hooks")
	}
	return fixes
}

// ── Hosts' bands ────────────────────────────────────────────────────────

// hostsLevels is where you are in Hosts: hosts, a host, then its details.
func (m Model) hostsLevels() []string {
	switch m.hostView.level {
	case hostAgentsLevel:
		return []string{viewHosts, m.hostSelected().Name}
	case hostDetailsLevel:
		return []string{viewHosts, m.hostSelected().Name, "details"}
	case hostsLevel:
	}
	return []string{viewHosts}
}

// hostsLocation is Hosts' location bar: a table's (tablesLocation), with a
// host's agents' search kept.
func (m Model) hostsLocation() string {
	var s *search
	if m.hostView.level == hostAgentsLevel {
		s = &m.hostView.agents.search
	}
	return m.tablesLocation(s, m.hostsLevels()...)
}

// hostsKeys are Hosts' status-bar keys at its level: on the hosts, in, its
// details, a new agent on the host selected (or, where it needs one, the
// login, or its key replaced), pausing or resuming and destroying it where it is a provider's,
// adding a host (on a failed add whose why shows a host key new to ssh,
// trusting it, one that changed, replacing it, or that needs a login, the
// login), moving, then Esc to
// the board; on a host's agents, a table of agents' keys; in its details, its
// agents, a new agent there, the same three, and Esc back to the hosts. A row
// the daemon doesn't hold offers no new agent, and a machine no host holds
// no agents.
func (m Model) hostsKeys(a model.Agent, ok bool) []string {
	r := m.hostRowSelected()
	its, newOne := m.keys.pair(keys.HostAgents, "its agents →"), m.keys.pair(keys.New, "new agent on "+m.hostWords(r.Name))
	switch {
	case r.notHeld() != "":
		newOne = nil
	case r.NeedsLogin:
		newOne = m.keys.pair(keys.New, "log in")
	case r.KeyChanged:
		newOne = m.keys.pair(keys.New, "replace its key")
	}
	if r.unheld != nil {
		its = nil
	}
	switch m.hostView.level {
	case hostAgentsLevel:
		return m.agentListKeys(a, ok, m.hostView.agents, newOne, viewHosts)
	case hostDetailsLevel:
		return slices.Concat(its, newOne, m.hostVerbKeys(r), []string{keys.Esc, viewHosts + " ←"})
	case hostsLevel:
	}
	verbs, add := m.hostVerbKeys(r), m.keys.pair(keys.AddHost, "add a host")
	if r.addFailed() {
		switch {
		case r.add.newKey != "":
			add = m.keys.pair(keys.AddHost, "trust its key")
		case r.add.changed != nil:
			add = m.keys.pair(keys.AddHost, "replace its key")
		case r.add.needsLogin:
			add = m.keys.pair(keys.AddHost, "log in")
		}
		verbs, add = add, verbs // clearing the row goes first for want of room
	}
	pairs := slices.Concat(its, m.keys.pair(keys.Details, "details →"), newOne, verbs, add)
	pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
	return append(pairs, keys.Esc, "board ←")
}
