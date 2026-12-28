package tui

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Setup's panel (docs/ui.md, Setup): what attn found here, and what it does
// once you say so, each line marked as it is done. A new attn home opens it by
// itself, once; after that its key does, from the board. What is left to set up
// stands in the board's status bar until it is done or you say not now.

// Setup is attn's setup here, for the board: attn setup's own.
type Setup interface {
	// Glance is what the board says of setup by itself. It is asked every
	// glanceEvery, so it runs nothing of a coding agent's.
	Glance(ctx context.Context) model.SetupGlance
	// Look is what setup finds here, and would do.
	Look(ctx context.Context) model.Setup
	// Do does choice, telling said after each step.
	Do(ctx context.Context, choice model.SetupChoice, said func(model.Setup)) model.Setup
	// Later notes that you were shown it and chose nothing.
	Later(ctx context.Context) error
}

const (
	// glanceEvery is how often the board looks whether something is left to set
	// up: a coding agent installed since, say.
	glanceEvery = time.Minute
	// setupShows is how long a setup that went well shows its marks before the
	// board takes the screen back.
	setupShows = 1500 * time.Millisecond
	// maxSetupWidth is the panel's widest.
	maxSetupWidth = 84
)

type (
	glancedMsg     struct{ glance model.SetupGlance }
	setupLookedMsg struct{ found model.Setup }
	// setupSaidMsg is a step done, with those still to come in news.
	setupSaidMsg struct {
		now  model.Setup
		news <-chan setupSaidMsg
		last bool
	}
	setupShownMsg struct{}
	setupLaterMsg struct{ err error }
	// hooksBackMsg is how putting attn's hooks back in names went.
	hooksBackMsg struct {
		names []string
		now   model.Setup
	}
)

// setupState is what the board knows of setup.
type setupState struct {
	of       Setup // nil where the board has none
	glance   model.SetupGlance
	asked    time.Time // when the board last glanced
	open     bool      // open the panel at the first frame
	panel    *setupPanel
	putsBack bool // hooks are being put back
}

// setupPanel is the panel while it is open.
type setupPanel struct {
	found  *model.Setup // nil while attn looks
	ticked map[string]bool
	row    int
	exact  bool
	doing  bool
	done   bool
	// unasked: it opened by itself, so Enter counts from takes on, not one
	// meant for the board under it.
	unasked bool
	takes   time.Time
}

// readFirst is how long a panel you didn't ask for shows before Enter agrees
// to it.
const readFirst = 700 * time.Millisecond

// The panel's rows that aren't a coding agent.
const (
	rowHooks = "\x00hooks"
	rowLogin = "\x00login"
	rowDaily = "\x00daily"
)

// updateSetup is update with setup around it: its messages, and a look at the
// clock whether anything is left to set up.
func (m Model) updateSetup(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case glancedMsg:
		m.setup.glance = msg.glance
		m.takeNotes(msg.glance.Notes)
		if msg.glance.Ask && m.atRest() {
			opened, look := m.openSetup()
			if n, ok := opened.(Model); ok && n.setup.panel != nil {
				n.setup.panel.unasked = true
			}
			return opened, look
		}
		return m, nil
	case setupLookedMsg:
		if m.setup.panel != nil {
			unasked := m.setup.panel.unasked
			m.setup.panel = newSetupPanel(msg.found)
			if unasked {
				m.setup.panel.takes = m.clock().Add(readFirst)
			}
		}
		return m, nil
	case setupSaidMsg:
		return m.onSetupSaid(msg)
	case setupShownMsg:
		if p := m.setup.panel; p != nil && p.done {
			m.setup.panel = nil
			m.addToast(toastOK, "attn is set up")
			return m.lookAgain()
		}
		return m, nil
	case setupLaterMsg:
		if msg.err != nil {
			m.addToast(toastErr, "Couldn't keep that you chose not now: "+cleanErr(msg.err))
		}
		return m.lookAgain()
	case hooksBackMsg:
		return m.onHooksBack(msg)
	}
	next, cmd := m.updateStar(msg)
	n, ok := next.(Model)
	if !ok || n.setup.of == nil {
		return next, cmd
	}
	switch msg.(type) {
	case dataMsg, tickMsg:
		if n.setup.open && n.haveData {
			n.setup.open = false
			opened, look := n.openSetup()
			return opened, tea.Batch(cmd, look)
		}
		if n.haveData && n.setup.panel == nil && !n.setup.putsBack && n.now.Sub(n.setup.asked) >= glanceEvery {
			n.setup.asked = n.now
			return n, tea.Batch(cmd, n.glanceCmd())
		}
	}
	return n, cmd
}

func (m Model) glanceCmd() tea.Cmd {
	ctx, of := m.ctx, m.setup.of
	return func() tea.Msg { return glancedMsg{of.Glance(ctx)} }
}

// lookAgain has the board glance at setup now.
func (m Model) lookAgain() (tea.Model, tea.Cmd) {
	m.setup.asked = m.now
	return m, m.glanceCmd()
}

// openSetup opens the panel and has attn look.
func (m Model) openSetup() (tea.Model, tea.Cmd) {
	if m.setup.of == nil {
		m.addToast(toastErr, "This board can't set attn up: run attn setup")
		return m, nil
	}
	m.setup.panel = &setupPanel{}
	ctx, of := m.ctx, m.setup.of
	return m, func() tea.Msg { return setupLookedMsg{of.Look(ctx)} }
}

// setupKey is setup's key on the board: hooks that broke go back at once, and
// else the panel opens.
func (m Model) setupKey() (tea.Model, tea.Cmd) {
	broken := m.setup.glance.Broken
	if len(broken) == 0 || m.setup.of == nil {
		return m.openSetup()
	}
	if m.setup.putsBack {
		return m, nil
	}
	m.setup.putsBack = true
	names := make([]string, len(broken))
	ids := make([]string, len(broken))
	for i, c := range broken {
		ids[i], names[i] = c.ID, c.Name
	}
	ctx, of := m.ctx, m.setup.of
	return m, func() tea.Msg {
		return hooksBackMsg{names, of.Do(ctx, model.SetupChoice{CLIs: ids}, func(model.Setup) {})}
	}
}

func (m Model) onHooksBack(msg hooksBackMsg) (tea.Model, tea.Cmd) {
	m.setup.putsBack = false
	said := false
	for _, step := range msg.now.Steps {
		if step.Kind == model.SetupHooks && step.State == model.SetupFailed {
			m.addToast(toastErr, "Couldn't put "+clean(step.Does)+": "+clean(step.Why))
			said = true
		}
	}
	if !said {
		m.addToast(toastOK, "attn's hooks are back in "+strings.Join(msg.names, " and "))
	}
	return m.lookAgain()
}

// newSetupPanel is the panel over what attn found, everything ticked but what
// asks a server.
func newSetupPanel(found model.Setup) *setupPanel {
	p := &setupPanel{found: &found, ticked: map[string]bool{}}
	for _, c := range found.CLIs {
		p.ticked[c.ID] = true
	}
	p.ticked[rowLogin] = true
	return p
}

func (p setupPanel) step(kind, cli string) (model.SetupStep, bool) {
	if p.found == nil {
		return model.SetupStep{}, false
	}
	i := slices.IndexFunc(p.found.Steps, func(s model.SetupStep) bool { return s.Kind == kind && s.CLI == cli })
	if i < 0 {
		return model.SetupStep{}, false
	}
	return p.found.Steps[i], true
}

// choosable reports whether step can still be chosen.
func choosable(step model.SetupStep) bool {
	return step.State == model.SetupTodo || step.State == model.SetupLeft || step.State == model.SetupFailed
}

// rows are the rows you can toggle, by coding agent or row name.
func (p setupPanel) rows() []string {
	if p.found == nil {
		return nil
	}
	var rows []string
	for _, c := range p.found.CLIs {
		if s, ok := p.step(model.SetupHooks, c.ID); ok && choosable(s) {
			rows = append(rows, c.ID)
		}
	}
	if len(rows) > 0 {
		rows = append(rows, rowHooks)
	}
	login, _ := p.step(model.SetupLogin, "")
	linger, _ := p.step(model.SetupLinger, "")
	if choosable(login) || login.State == model.SetupInPlace && choosable(linger) {
		rows = append(rows, rowLogin)
	}
	if s, ok := p.step(model.SetupDaily, ""); ok && choosable(s) {
		rows = append(rows, rowDaily)
	}
	return rows
}

// clis are the coding agents whose hooks can go in.
func (p setupPanel) clis() []string {
	return slices.DeleteFunc(p.rows(), func(r string) bool { return strings.HasPrefix(r, "\x00") })
}

func (p setupPanel) isTicked(row string) bool {
	if row == rowHooks {
		return slices.ContainsFunc(p.clis(), func(id string) bool { return p.ticked[id] })
	}
	return p.ticked[row]
}

func (p setupPanel) choice() model.SetupChoice {
	rows := p.rows()
	c := model.SetupChoice{Login: slices.Contains(rows, rowLogin) && p.ticked[rowLogin], Daily: slices.Contains(rows, rowDaily) && p.ticked[rowDaily]}
	for _, id := range p.clis() {
		if p.ticked[id] {
			c.CLIs = append(c.CLIs, id)
		}
	}
	return c
}

// nothing reports whether nothing is left to choose.
func (p setupPanel) nothing() bool {
	c := p.choice()
	return len(c.CLIs) == 0 && !c.Login && !c.Daily
}

// onSetupKey handles a key in the panel. Its ticks change only before it
// begins, and while it works no key closes it.
func (m Model) onSetupKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := *m.setup.panel
	key := msg.String()
	switch {
	case p.doing:
		return m, nil
	case p.done:
		if key == "enter" || key == keys.Esc || key == "q" {
			m.setup.panel = nil
			return m.lookAgain()
		}
		return m, nil
	case key == keys.Esc || key == "q":
		m.setup.panel = nil
		ctx, of := m.ctx, m.setup.of
		return m, func() tea.Msg { return setupLaterMsg{of.Later(ctx)} }
	case p.found == nil, key == "enter" && m.clock().Before(p.takes):
		return m, nil
	}
	rows := p.rows()
	switch key {
	case "up", "k":
		p.row = max(p.row-1, 0)
	case "down", "j":
		p.row = min(p.row+1, max(len(rows)-1, 0))
	case "v":
		p.exact = !p.exact
	case "space":
		if p.row >= len(rows) {
			break
		}
		row, on := rows[p.row], !p.isTicked(rows[p.row])
		ticked := maps.Clone(p.ticked)
		if row == rowHooks {
			for _, id := range p.clis() {
				ticked[id] = on
			}
		} else {
			ticked[row] = on
		}
		p.ticked = ticked
	case "enter":
		if p.nothing() {
			m.setup.panel = nil
			ctx, of := m.ctx, m.setup.of
			return m, func() tea.Msg { return setupLaterMsg{of.Later(ctx)} }
		}
		p.doing = true
		m.setup.panel = &p
		return m, m.doSetup(p.choice())
	}
	m.setup.panel = &p
	return m, nil
}

// doSetup does choice, each step's end a message.
func (m Model) doSetup(choice model.SetupChoice) tea.Cmd {
	ctx, of := m.ctx, m.setup.of
	news := make(chan setupSaidMsg, 16)
	go func() {
		defer close(news)
		last := of.Do(ctx, choice, func(now model.Setup) {
			now.Steps = slices.Clone(now.Steps)
			news <- setupSaidMsg{now: now, news: news}
		})
		news <- setupSaidMsg{now: last, news: news, last: true}
	}()
	return nextSetup(news)
}

func nextSetup(news <-chan setupSaidMsg) tea.Cmd {
	return func() tea.Msg {
		if said, ok := <-news; ok {
			return said
		}
		return nil
	}
}

func (m Model) onSetupSaid(msg setupSaidMsg) (tea.Model, tea.Cmd) {
	next := nextSetup(msg.news)
	if m.setup.panel == nil {
		return m, next
	}
	p := *m.setup.panel
	now := msg.now
	p.found = &now
	if msg.last {
		p.doing, p.done = false, true
		next = m.requestFetch()
		if !now.Failed() && len(humanTodos(now)) == 0 {
			next = tea.Batch(next, m.later(setupShows, setupShownMsg{}))
		}
	}
	m.setup.panel = &p
	return m, next
}

// humanTodos are what is left for you but opening the board, which is open.
func humanTodos(s model.Setup) []model.HumanTodo {
	return slices.DeleteFunc(slices.Clone(s.NeedsHuman), func(t model.HumanTodo) bool { return t.Command == "attn" })
}

// ── The status bar ──────────────────────────────────────────────────────

// setupNote is what the board's status bar says of setup, on its right: hooks
// that broke, a coding agent found since, or that you put setup off.
func (m Model) setupNote() string {
	if !m.onBoard() || m.setup.panel != nil {
		return ""
	}
	key := m.keys.cap(keys.Setup) // unbound, the palette has it
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	g := m.setup.glance
	switch {
	case m.status.Daemon.UpgradeRefused != "":
		return lipgloss.NewStyle().Foreground(m.pal.stuck).Render("⚠ the new attn can't start: attn doctor says why")
	case len(g.Broken) > 0:
		return lipgloss.NewStyle().Foreground(m.pal.stuck).Render("⚠ attn's hooks left "+namesOf(g.Broken)) + "  " + m.pal.keyHints(key, "put them back")
	case len(g.New) > 0:
		return subtle.Render("found "+namesOf(g.New)) + "  " + m.pal.keyHints(key, "connect")
	case g.Newest != "":
		return subtle.Render("attn " + clean(g.Newest) + " is out: attn upgrade")
	case g.Off:
		return subtle.Render("hooks off") + "  " + m.pal.keyHints(key, "setup")
	}
	return ""
}

func namesOf(clis []model.SetupCLI) string {
	names := make([]string, len(clis))
	for i, c := range clis {
		names[i] = clean(c.Name)
	}
	return strings.Join(names, ", ")
}

// ── Drawing ─────────────────────────────────────────────────────────────

// setupBox draws the panel, on a short screen without the files it changes,
// which its keys' line needs the room of.
func (m Model) setupBox(p setupPanel) string {
	if box := m.setupBoxWith(p, true); lipgloss.Height(box) <= m.h {
		return box
	}
	return m.setupBoxWith(p, false)
}

func (m Model) setupBoxWith(p setupPanel, changes bool) string {
	w := min(maxSetupWidth, m.w-4)
	text, subtle, faint := lipgloss.NewStyle().Foreground(m.pal.text), lipgloss.NewStyle().Foreground(m.pal.subtle), lipgloss.NewStyle().Foreground(m.pal.faint)
	title := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("Set up attn")
	if p.found == nil {
		return m.panel([]string{title, "", subtle.Render("Looking for your coding agents…"), "", m.pal.keyHints("esc", "not now")}, w, m.pal.accent)
	}
	if p.found.Blocked != "" {
		lines := append([]string{title, ""}, wrapped(text, clean(p.found.Blocked), w-3)...)
		return m.panel(append(lines, "", m.pal.keyHints("esc", "close")), w, m.pal.accent)
	}
	lines := []string{title, "", subtle.Render("Found on this machine")}
	if len(p.found.CLIs) == 0 {
		lines = append(lines, wrapped(text, "  No coding agent yet. attn finds "+strings.Join(p.found.Missing, ", ")+" by itself once one is installed.", w-3)...)
	}
	for _, c := range p.found.CLIs {
		s, _ := p.step(model.SetupHooks, c.ID)
		about := make([]string, 0, 3)
		if c.SignedIn != nil {
			about = append(about, map[bool]string{true: "signed in", false: "not signed in"}[*c.SignedIn])
		}
		if c.Open != nil && *c.Open > 0 {
			about = append(about, strconv.Itoa(*c.Open)+plural(*c.Open, " session", " sessions")+" open")
		}
		if c.Early {
			about = append(about, "early support")
		}
		lines = append(lines, m.setupRow(p, c.ID, clean(c.Name), strings.Join(about, " · "), s, w)...)
	}
	lines = append(lines, "", subtle.Render(map[bool]string{false: "attn will", true: "attn now"}[p.done]))
	if clis := p.clis(); len(clis) > 0 && !p.done {
		lines = append(lines, m.setupRow(p, rowHooks, "add its hooks to these", "so it knows the moment one needs you", model.SetupStep{State: model.SetupTodo}, w)...)
	}
	if s, ok := p.step(model.SetupLogin, ""); ok {
		lines = append(lines, m.setupRow(p, rowLogin, "start at login", "so agents come back after a restart", s, w)...)
	}
	if s, ok := p.step(model.SetupLinger, ""); ok && s.State != model.SetupLeft {
		row := "" // start at login's tick is its own, but where that is in place already
		if login, _ := p.step(model.SetupLogin, ""); login.State == model.SetupInPlace {
			row = rowLogin
		}
		lines = append(lines, m.setupRow(p, row, "run while you're signed out", "systemd's lingering", s, w)...)
	}
	if s, ok := p.step(model.SetupDaily, ""); ok {
		lines = append(lines, m.setupRow(p, rowDaily, "look for new versions daily", "asks GitHub, sends nothing else", s, w)...)
	}
	switch todos := humanTodos(*p.found); {
	case p.done && len(todos) > 0:
		lines = append(lines, "", subtle.Render("For you"))
		for _, t := range todos {
			words := clean(t.What)
			if t.Command != "" && !strings.Contains(words, t.Command+",") {
				words += ": " + clean(t.Command)
			}
			for i, l := range wrapped(text, words, w-7) {
				lines = append(lines, map[bool]string{true: "  → ", false: "    "}[i == 0]+l)
			}
		}
	case p.exact && !p.done:
		lines = append(lines, "", subtle.Render("Exact changes"))
		for _, s := range p.found.Steps {
			row := cmp.Or(s.CLI, map[string]string{model.SetupLogin: rowLogin, model.SetupDaily: rowDaily}[s.Kind])
			if s.Kind == model.SetupMCP || !choosable(s) || s.Writes == "" || !p.ticked[row] {
				continue
			}
			lines = append(lines, wrapped(faint, "  "+textutil.Tilde(clean(s.Writes), m.homeDir), w-3)...)
		}
	case !p.done && changes:
		var files []string
		for _, s := range p.found.Steps {
			if s.Kind == model.SetupHooks && choosable(s) && p.ticked[s.CLI] {
				files = append(files, s.Files...)
			}
		}
		if len(files) > 0 {
			lines = append(append(lines, ""), wrapped(faint, "Changes "+textutil.Tilde(clean(strings.Join(files, ", ")), m.homeDir)+": each is backed up first, and attn uninstall takes it all out.", w-3)...)
		}
	}
	hints := []string{"enter", "set up", "space", "toggle", "v", "exact changes", "esc", "not now"}
	switch {
	case p.doing:
		hints = nil
	case p.done:
		hints = []string{"enter", "to the board"}
	case len(p.rows()) == 0:
		hints = []string{"esc", "close"}
	}
	if len(hints) > 0 {
		lines = append(lines, "", m.pal.keyHints(hints...))
	}
	return m.panel(lines, w, m.pal.accent)
}

// setupRow is one line of the panel: its tick, or how it went, its words, and
// what is said beside them; what went wrong goes under it.
func (m Model) setupRow(p setupPanel, row, label, about string, s model.SetupStep, w int) []string {
	const labelWidth = 30
	text, faint := lipgloss.NewStyle().Foreground(m.pal.text), lipgloss.NewStyle().Foreground(m.pal.faint)
	mark := map[bool]string{true: "[x]", false: "[ ]"}[p.isTicked(row)]
	switch {
	case s.State == model.SetupInPlace || s.State == model.SetupDone:
		mark = lipgloss.NewStyle().Foreground(m.pal.running).Render(" ✓ ")
	case s.State == model.SetupFailed && p.done:
		mark = lipgloss.NewStyle().Foreground(m.pal.errored).Render(" ✖ ")
	case s.State == model.SetupWaits:
		mark = lipgloss.NewStyle().Foreground(m.pal.stuck).Render(" ! ")
	case p.done || row == "":
		mark = faint.Render(" · ")
	case p.doing && p.isTicked(row):
		mark = faint.Render(" … ")
	}
	if s.State == model.SetupInPlace && s.Kind == model.SetupHooks {
		about = strings.Join(nonEmpty(about, "connected"), " · ")
	}
	rows := p.rows()
	line := mark + " " + text.Render(fit(label, min(labelWidth, w-10))) + faint.Render(about)
	if at := slices.Index(rows, row); at >= 0 && at == p.row && !p.doing && !p.done {
		line = lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("› ") + line
	} else {
		line = "  " + line
	}
	lines := []string{fit(line, w-3)}
	if s.Why != "" && (s.State == model.SetupFailed || s.State == model.SetupWaits) {
		for _, l := range wrapped(faint, textutil.Tilde(clean(s.Why), m.homeDir), w-9) {
			lines = append(lines, "      "+l)
		}
	}
	return lines
}

// setupItem is the palette's row that opens setup.
func setupItem() paletteItem {
	return newItem(kindAction, keys.Setup, "Set up attn", keys.Setup, []string{"install", "hooks", "login", "connect", "start", "coding agent"})
}
