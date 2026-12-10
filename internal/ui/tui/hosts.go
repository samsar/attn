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
)

// Hosts, a top-level view beside the board, opened by its key (3 by
// default) or the palette's Hosts (docs/ui.md, Hosts): a table of every
// host attn holds, this Mac first, then config.yaml's order, in a box (its
// name, state, the board's agents on it, its system, how attn reaches it,
// and what is wrong there); zen keeps the name, state, agents and status.
// Enter on a host shows its agents and d its details, one level in, where
// Esc goes back to the hosts; from the hosts, Esc goes to the board. N
// starts an agent on the host selected, as N then tab does on the board.
// It draws what the board's refresh reads already (GET /v1/hosts and the
// board's agents) and writes nothing: adding, removing, taking and signing
// in a host, and the doctor, stay commands, named in its details.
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

// hostsShown is the hosts Hosts lists: every host the daemon holds, as
// last read; this Mac's row alone where none were read.
func (m Model) hostsShown() []model.Host {
	if len(m.hosts) > 0 {
		return m.hosts
	}
	return []model.Host{{Name: model.HostLocal, Kind: model.HostKindLocal}}
}

// hostRows is the hosts as rows that the selection follows by name.
func (m Model) hostRows() table[model.Host] {
	return table[model.Host]{rows: m.hostsShown(), key: func(h model.Host) string { return h.Name }, pal: m.pal}
}

// hostSelected is the host Hosts' selection is on, which a level in is
// about.
func (m Model) hostSelected() model.Host {
	h, _ := m.hostRows().selected(m.hostView.table)
	return h
}

// onHostsKey handles a key in Hosts: on a host's agents, as on any table
// of agents; in its details, Enter its agents, Esc and back the hosts; on
// the hosts, Enter and d go in, Esc and back to the board, the moving keys
// move. The rest are shared keys (N, the view keys, the keys, the palette).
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
// the first selected, sorted as a host's agents were last.
func (m *Model) showHostAgents() {
	m.hostView.level = hostAgentsLevel
	m.hostView.agents = tableState{sorted: m.hostView.agents.sorted, desc: m.hostView.agents.desc}
}

// cantStartOn says why no agent can start on h now, in the words the
// daemon refuses one with: a host whose node isn't connected, or a Claude
// there that says it isn't signed in; "" where one can, this Mac always.
func cantStartOn(h model.Host) string {
	switch {
	case h.Name == model.HostLocal:
		return ""
	case h.State != model.HostConnected:
		words := h.Name + " " + h.StateWords()
		if h.Why != "" {
			words += " (" + h.Why + ")"
		}
		return words
	case h.SignedOut(model.HarnessClaude):
		c, _ := harnessOn(h, model.HarnessClaude)
		return fmt.Sprintf("%s on %s isn't signed in: attn host signin %s signs it in", cmp.Or(c.Name, "Claude"), h.Name, h.Name)
	}
	return ""
}

// harnessOn is harness id on h as its node last said, if it said.
func harnessOn(h model.Host, id string) (model.HostHarness, bool) {
	for _, hh := range h.Harnesses {
		if hh.ID == id {
			return hh, true
		}
	}
	return model.HostHarness{}, false
}

// claudeOn is Claude on h: as its node says, or, on this Mac, as the
// daemon's status does, where whether it is signed in is unknown; false
// where neither says.
func (m Model) claudeOn(h model.Host) (model.HostHarness, bool) {
	if h.Kind != model.HostKindLocal {
		return harnessOn(h, model.HarnessClaude)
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
// doesn't answer; an upgrade under way, or that it is still connecting;
// then Claude not signed in, no hooks, a tmux that can't start agents;
// then a gap in its log.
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
		out = append(out, machineProblems(h)...)
	case h.State == model.HostOffline || h.State == model.HostRefused:
		why := cmp.Or(h.Why, "it doesn't answer")
		out = append(out, problem{why, why, noAnswer})
	case h.State == model.HostConnecting:
		out = append(out, problem{"not reached yet", "not reached yet", merelySo})
	}
	if h.SignedOut(model.HarnessClaude) {
		out = append(out, problem{"claude not signed in", "Claude isn't signed in there", toFix})
	}
	if c, known := m.claudeOn(h); known && !c.Hooks {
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
func machineProblems(h model.Host) []problem {
	switch h.MachineState {
	case model.MachineAsleep:
		return []problem{{"attn host start " + h.Name + " wakes it", "", merelySo}}
	case model.MachineStopped:
		return []problem{{"attn host start " + h.Name + " starts it", "", merelySo}}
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
		return m.hostDetails(m.hostSelected(), w, h)
	case hostsLevel:
	}
	return m.hostsTable().draw(m.hostView.table, w, h)
}

// hostsTable is the hosts as a table: NAME, STATE, AGENTS, SYSTEM,
// LOCATION and STATUS, a host that doesn't answer dimmed but for its state
// and status; under them, why the hosts couldn't be read, or, where this
// Mac is the only one, how to add one.
func (m Model) hostsTable() table[model.Host] {
	t := m.hostRows()
	counts := make(map[string]model.Counts, len(t.rows))
	totals := 1
	for _, h := range t.rows {
		c := tally(m.agentsOn(h.Name))
		counts[h.Name], totals = c, max(totals, len(strconv.Itoa(c.Total)))
	}
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	t.title, t.zen = viewHosts, m.zen()
	t.cols = []column[model.Host]{
		{header: "NAME", width: fitUpTo(maxHostWidth), zen: true, name: true, cell: func(h model.Host) string { return text.Render(h.Name) }},
		{header: "STATE", width: fitUpTo(0), zen: true, lit: true, cell: m.hostStateShort},
		{header: "AGENTS", width: fitUpTo(0), zen: true, cell: func(h model.Host) string { return m.countsCell(counts[h.Name], totals) }},
		{header: "SYSTEM", width: fitUpTo(0), drop: 2, cell: func(h model.Host) string { return subtle.Render(systemOf(h)) }},
		{header: "LOCATION", width: fitUpTo(maxLocationWidth), drop: 1, cell: func(h model.Host) string { return subtle.Render(locationOf(h)) }},
		{header: "STATUS", width: flexFrom(minStatusWidth), zen: true, lit: true, cell: m.hostStatus},
	}
	t.dim = func(h model.Host) bool { return !answers(h) }
	t.foot = m.hostsFoot()
	return t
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
	case len(m.hosts) == 1:
		return wrapped(lipgloss.NewStyle().Foreground(m.pal.faint), "attn host add <name> ssh <destination> puts attn on a Linux host", w)
	}
	return nil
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
		return "this Mac"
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
// but for the host; with none, that an agent can start there, if one can.
func (m Model) hostAgents() table[model.Agent] {
	h := m.hostSelected()
	t := m.agentsTable(m.agentsOn(h.Name), false)
	t.empty = m.noAgents(m.hostView.agents.search, "no agents on "+h.Name+" yet", cantStartOn(h) == "")
	return t
}

// hostDetails is h's details in a box titled with its name, w×h: what is
// wrong and what fixes it first, then a row each for its state (a
// provider's machine's while it isn't running), where it is and how it's
// kept, its machine and system, a provider host's idle policy, its tmux,
// attn and Claude there, its home, the last gap in its log and its
// agents, each wrapped under its label.
func (m Model) hostDetails(h model.Host, w, ht int) string {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	room := w - 5 // the box's edges, the bar's cell and a cell each side
	lines := []string{""}
	add := func(label, value string, style lipgloss.Style) {
		for _, l := range m.detailRows(label, value, style, room) {
			lines = append(lines, "  "+l)
		}
	}
	// drawn is a row whose value is drawn already, in colors of its own.
	drawn := func(label, value string) { lines = append(lines, "  "+m.detailLine(label, value, room)) }
	label := "why"
	for _, p := range m.hostProblems(h) {
		if p.trouble != merelySo {
			add(label, p.long, m.troubleStyle(p.trouble))
			label = ""
		}
	}
	label = "fix"
	for _, fix := range m.hostFixes(h) {
		add(label, fix, text)
		label = ""
	}
	state := m.hostState(h)
	switch {
	case h.MachineShown():
		state = m.machineStateIn(h, h.MachineSinceWords()+", as "+h.Provider+" says")
	case h.State != model.HostOffline && !answers(h) && !h.Since.IsZero():
		state += lipgloss.NewStyle().Foreground(m.pal.subtle).Render(" since " + clock(h.Since))
	}
	drawn("state", state)
	add("location", reachedWords(h), text)
	machine := "–"
	if n := h.Node; n != nil {
		machine = cmp.Or(n.Machine, "–")
	}
	add("machine", machine+" · "+systemOf(h), text)
	if h.Provider != "" {
		add("idle", "keep: attn pauses and stops no machine by itself", text)
	}
	if t := h.Tmux; h.Kind != model.HostKindLocal {
		add("tmux", tmuxVersion(t), text)
	}
	add("attn", m.attnWords(h), text)
	add("claude", m.claudeWords(h), text)
	home := h.Home
	if h.Kind == model.HostKindLocal {
		home = m.homeDir
	}
	add("home", orDash(home), text)
	if h.Gap != nil {
		add("gap", h.Gap.Words(), text)
	}
	agents := tally(m.agentsOn(h.Name))
	drawn("agents", m.countsCell(agents, len(strconv.Itoa(agents.Total))))
	return m.pal.box(h.Name, "", lines, w, ht)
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
		return "this Mac"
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

// tmuxVersion is the version of the tmux a host's node found; – where it
// hasn't said.
func tmuxVersion(t *model.HostTmux) string {
	if t == nil || t.Version == "" {
		return "–"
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
			parts = append(parts, "this Mac's build")
		} else {
			parts = append(parts, "not this Mac's "+mac.Build())
		}
	}
	return strings.Join(append(parts, "clock "+model.SkewWords(n.Skew())), " · ")
}

// claudeWords is Claude on h for its details: its version, whether it is
// signed in and how, and whether attn's hooks run there; – where nothing
// says. What is wrong there is a problem of its own.
func (m Model) claudeWords(h model.Host) string {
	c, ok := m.claudeOn(h)
	if !ok {
		return "–"
	}
	words := nonEmpty(c.Version)
	switch {
	case c.SignedIn == nil:
	case *c.SignedIn && c.Method != "":
		words = append(words, "signed in ("+c.Method+")")
	case *c.SignedIn:
		words = append(words, "signed in")
	default:
		words = append(words, "not signed in")
	}
	if c.Hooks {
		words = append(words, "hooks in")
	} else {
		words = append(words, "no hooks")
	}
	return strings.Join(words, " · ")
}

// hostFixes are the commands that fix what needs you on h: starting a
// provider's machine asleep or stopped, forgetting one missing, the doctor
// for a host otherwise offline or refused, signing Claude in, putting
// attn's hooks there; on this Mac, installing its hooks.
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
		fixes = append(fixes, "attn host start "+h.Name)
	case h.ProviderFailing == "" && h.MachineState == model.MachineMissing:
		fixes = append(fixes, "attn host forget "+h.Name)
	case h.MachineState == model.MachineStarting:
	case h.State == model.HostOffline || h.State == model.HostRefused:
		fixes = append(fixes, "attn doctor --host "+h.Name)
	}
	if h.SSH == "" || !known {
		return fixes
	}
	if h.SignedOut(model.HarnessClaude) {
		fixes = append(fixes, "attn host signin "+h.Name)
	}
	if !c.Hooks {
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
// details, a new agent on the host selected, moving, then Esc to the board;
// on a host's agents, a table of agents' keys; in its details, its agents,
// a new agent there, and Esc back to the hosts.
func (m Model) hostsKeys(a model.Agent, ok bool) []string {
	host := m.hostSelected().Name
	newOne := m.keys.pair(keys.New, "new agent on "+m.hostWords(host))
	switch m.hostView.level {
	case hostAgentsLevel:
		return m.agentListKeys(a, ok, m.hostView.agents, newOne, viewHosts)
	case hostDetailsLevel:
		return slices.Concat(m.keys.pair(keys.HostAgents, "its agents →"), newOne, []string{keys.Esc, viewHosts + " ←"})
	case hostsLevel:
	}
	pairs := slices.Concat(m.keys.pair(keys.HostAgents, "its agents →"), m.keys.pair(keys.Details, "details →"), newOne)
	pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
	return append(pairs, keys.Esc, "board ←")
}
