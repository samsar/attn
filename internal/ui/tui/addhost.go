package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The form that adds a host (docs/ui.md, Hosts): A in Hosts, or the
// palette's Add a host, asks for a new machine at a provider or one your
// ssh reaches, every field in sight at once, and Enter has attn host new
// make it, or attn host add take it, and put attn there (hostadds.go). A
// name or destination that can't be one says why as it is typed. With a
// failed add's row selected the form is as that add was; with a machine
// attn made that no host holds, it is for going on with that one.

const (
	// maxNameRunes caps the name's field: past a name's 32, so a longer one
	// says why it is refused; maxDestRunes the destination's, past its 255.
	maxNameRunes = 64
	maxDestRunes = 300
	// hostFormLabel is the width of the form's labels, at least: the
	// longest, the destination's, and a gap.
	hostFormLabel = len(destLabel) + 2
	// longestName is as long as a host's name goes, which the form keeps
	// room for; shownDest as much of a destination as the line saying what
	// Enter does shows, so that line is no taller than a provider's.
	longestName = 32
	shownDest   = 40
	nameRule    = "lower-case letters, digits and -"
	destLabel   = "destination"
	destRule    = "letters, digits and ._-+@:[]/, no leading -, at most 255"
	destHint    = "a ~/.ssh/config alias, user@host, or ssh://user@host:port"
	bySSH       = "one you reach by ssh"
)

// formField is a row of the add form: its kind and, for a flag, its name.
type formField struct {
	kind fieldKind
	flag string
}

type fieldKind int

const (
	nameField fieldKind = iota
	machineField
	flagField
	destField
	hooksField
)

// hostForm is the add form while it is open: the name; the machine asked
// for, the provider chosen ("" for the first) or, with ssh, one reached by
// ssh at dest; the provider's flags that are on; whether attn's hooks go
// in; and the row the keys act on.
type hostForm struct {
	name     field
	provider string
	ssh      bool
	dest     field
	flags    []string
	hooks    bool
	at       formField
}

// makers are the providers that make machines, in the order served.
func (m Model) makers() []model.Provider {
	var out []model.Provider
	for _, p := range m.providers {
		if p.Creates() {
			out = append(out, p)
		}
	}
	return out
}

// maker is the provider chosen in f among makers, the first unless one of
// them is; zero with none.
func (f hostForm) maker(makers []model.Provider) model.Provider {
	if len(makers) == 0 {
		return model.Provider{}
	}
	return makers[max(slices.IndexFunc(makers, func(p model.Provider) bool { return p.Name == f.provider }), 0)]
}

// flagsOf are p's options the form shows: those on or not given.
func flagsOf(p model.Provider) []model.ProviderOption {
	var out []model.ProviderOption
	for _, o := range p.Options {
		if o.Kind == model.OptionFlag {
			out = append(out, o)
		}
	}
	return out
}

// viaSSH reports whether f asks for a machine reached by ssh: chosen, or the
// one choice once the providers are read and none makes machines.
func (m Model) viaSSH(f hostForm) bool {
	return f.ssh || m.providers != nil && len(m.makers()) == 0
}

// cantAdd says why no host can be added from the board now, "" where one
// can.
func (m Model) cantAdd() string { return m.cantChangeHosts("add a host", m.addKey()) }

// addKey names what opens the form: its key, or the palette's row where it
// has none.
func (m Model) addKey() string { return cmp.Or(m.keys.cap(keys.AddHost), "Add a host in the palette") }

// onAddHost opens the add form over the hosts, empty, as a failed add
// selected was, or for the machine selected that no host holds; a toast
// says why where no host can be added now. On a failed add in Hosts whose
// why shows a host key new to ssh, it runs that add again at once, trusting
// that key; on one whose why shows a key that changed, it asks whether to
// replace the old one first (hostkey.go); on one that failed for a login ssh
// can't do by itself, it hands the terminal over for you to do it, then runs
// that add again.
func (m Model) onAddHost() (tea.Model, tea.Cmd) {
	if why := m.cantAdd(); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	if r := m.hostRowSelected(); m.onHosts() && r.addFailed() {
		h := r.add.hostToAdd
		switch {
		case r.add.newKey != "":
			h.hostKey = r.add.newKey
			return m.addAgain(h)
		case r.add.changed != nil:
			m.keyForm = newKeyForm(h.name, h.dest, *r.add.changed, &h)
			return m, nil
		case r.add.needsLogin:
			return m.logInTo(logIn{host: h.name, add: &h, noKeys: r.add.noKeys})
		}
	}
	m, cmd := m.openHosts()
	m.form, m.hostForm = nil, newHostForm(m.hostRowSelected())
	if m.providers == nil {
		cmd = tea.Batch(cmd, m.requestFetch())
	}
	return m, cmd
}

// newHostForm is the form with r selected, its name the row in use.
func newHostForm(r hostRow) *hostForm {
	f := &hostForm{name: newField("", maxNameRunes), dest: newField("", maxDestRunes), hooks: true}
	switch {
	case r.addFailed():
		f.name, f.provider, f.flags, f.hooks = newField(r.add.name, maxNameRunes), r.add.provider, r.add.flags, r.add.hooks
		f.ssh, f.dest = r.add.dest != "", newField(r.add.dest, maxDestRunes)
	case r.unheld != nil:
		f.name, f.provider = newField(r.unheld.Name, maxNameRunes), r.unheld.Provider
	}
	return f
}

// nameWhy says why the name typed can't be a new host's, "" for one that
// can or none typed.
func (m Model) nameWhy(name string) string {
	switch {
	case name == "":
		return ""
	case name == model.HostLocal:
		return "local is this machine"
	case strings.HasPrefix(name, "-"):
		return "a name doesn't begin with -" // the command would read it as a flag
	case !config.ValidHostName(name):
		return nameRule + ", at most 32"
	case m.hostBusy(name) != "":
		return m.hostBusy(name)
	case m.holds(name):
		return name + " is a host already"
	}
	return ""
}

// destWhy says why dest can't be an ssh host's destination, "" for one that
// can or none typed. ssh reads a + in an ssh:// destination's user as a
// space, so that user would be another than the one typed.
func destWhy(dest string) string {
	uri, isURI := strings.CutPrefix(dest, "ssh://")
	at := strings.LastIndex(uri, "@")
	switch {
	case dest == "":
		return ""
	case !config.ValidDestination(dest):
		return destRule
	case isURI && at >= 0 && strings.Contains(uri[:at], "+"):
		return "ssh reads + in an ssh:// user as a space: write user@host"
	}
	return ""
}

// goesOn is the machine attn made for name with provider that no host
// holds, which an add of that name goes on with; "" for none.
func (m Model) goesOn(name, provider string) string {
	for _, k := range m.unheld {
		if name != "" && k.Name == name && k.Provider == provider {
			return k.Machine
		}
	}
	return ""
}

// hostFields are the rows of f the keys stop at: the destination for a
// machine reached by ssh; for a new one, the provider's flags, which a
// machine made before that the add goes on with has not.
func (m Model) hostFields(f hostForm) []formField {
	p := f.maker(m.makers())
	out := []formField{{kind: nameField}, {kind: machineField}}
	switch {
	case m.viaSSH(f):
		out = append(out, formField{kind: destField})
	case m.goesOn(f.name.value(), p.Name) == "":
		for _, o := range flagsOf(p) {
			out = append(out, formField{flagField, o.Name})
		}
	}
	return append(out, formField{kind: hooksField})
}

// onHostFormKey handles a key in the add form: Esc closes it; Enter adds
// the host once every row is right; tab and ↓, shift+tab and ↑ go between
// the rows; ←/→ choose the machine and space toggles, on their rows; on
// the name and the destination, every other key edits it.
func (m Model) onHostFormKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	f := *m.hostForm
	switch k := msg.String(); {
	case k == keys.Esc:
		m.hostForm = nil
		return m, nil
	case k == "enter":
		return m.submitHostForm(f)
	case k == "tab", k == "down":
		f.step(m.hostFields(f), 1)
	case k == "shift+tab", k == "up":
		f.step(m.hostFields(f), -1)
	case f.at.kind == nameField:
		f.name.key(msg)
	case f.at.kind == destField:
		f.dest.key(msg)
	case f.at.kind == machineField && k == "left":
		m.choose(&f, -1)
	case f.at.kind == machineField && k == "right":
		m.choose(&f, 1)
	case k == "space":
		f.toggle()
	}
	m.hostForm = &f
	return m, nil
}

// onHostFormPaste pastes into the destination while it is the row typed
// on, as a destination is often copied from elsewhere; else into the name,
// going to it.
func (m Model) onHostFormPaste(text string) (tea.Model, tea.Cmd) {
	f := *m.hostForm
	if f.at.kind == destField {
		f.dest.paste(text)
	} else {
		f.at = formField{kind: nameField}
		f.name.paste(text)
	}
	m.hostForm = &f
	return m, nil
}

// step moves d rows among fields, wrapping around.
func (f *hostForm) step(fields []formField, d int) {
	f.at = fields[(max(slices.Index(fields, f.at), 0)+d+len(fields))%len(fields)]
}

// choose moves f's machine d choices on, wrapping around: a new one at each
// provider that makes machines, then one reached by ssh.
func (m Model) choose(f *hostForm, d int) {
	makers := m.makers()
	n := len(makers) + 1 // the last is ssh
	i := n - 1
	if !m.viaSSH(*f) {
		chosen := f.maker(makers).Name
		i = max(slices.IndexFunc(makers, func(p model.Provider) bool { return p.Name == chosen }), 0)
	}
	i = (i + d + n) % n
	f.ssh = i == n-1
	if !f.ssh {
		f.provider = makers[i].Name
	}
}

// toggle turns the flag or the hooks the keys are on on or off.
func (f *hostForm) toggle() {
	switch f.at.kind {
	case hooksField:
		f.hooks = !f.hooks
	case flagField:
		on := slices.Contains(f.flags, f.at.flag)
		f.flags = slices.DeleteFunc(slices.Clone(f.flags), func(name string) bool { return name == f.at.flag })
		if !on {
			f.flags = append(f.flags, f.at.flag)
		}
	case nameField, machineField, destField:
	}
}

// submitHostForm adds the host f asks for, once every row is right and, for
// a new machine, the daemon has said who makes them; a toast says why where
// none can be added any more.
func (m Model) submitHostForm(f hostForm) (tea.Model, tea.Cmd) {
	h, ok := m.toAdd(f)
	if !ok {
		return m, nil
	}
	if why := m.cantAdd(); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	m.hostForm = nil
	return m.startAdd(h)
}

// toAdd is the host f asks for, and whether every row of f is right.
func (m Model) toAdd(f hostForm) (hostToAdd, bool) {
	name := f.name.value()
	if name == "" || m.nameWhy(name) != "" {
		return hostToAdd{}, false
	}
	if m.viaSSH(f) {
		dest := f.dest.value()
		return hostToAdd{name: name, dest: dest, hooks: f.hooks}, dest != "" && destWhy(dest) == ""
	}
	p := f.maker(m.makers())
	h := hostToAdd{name: name, provider: p.Name, hooks: f.hooks, goesOn: m.goesOn(name, p.Name)}
	for _, o := range flagsOf(p) {
		if slices.Contains(f.flags, o.Name) {
			h.flags = append(h.flags, o.Name)
		}
	}
	return h, p.Name != ""
}

// takeProviders keeps the providers the daemon serves.
func (m *Model) takeProviders(served []model.Provider, err error) {
	switch {
	case err != nil:
		m.providersErr = cleanErr(err)
	case served != nil:
		m.providers, m.providersErr, m.providersRead = served, "", true
	}
}

// addHostItem is the palette's row that opens the form, over Hosts, found
// by the name of each provider that makes machines too.
func (m Model) addHostItem() paletteItem {
	words := slices.Clone(actionSynonyms[keys.AddHost])
	for _, p := range m.makers() {
		words = append(words, p.Name)
	}
	return newItem(kindAction, keys.AddHost, "Add a host", keys.AddHost, words)
}

// ── Drawing ─────────────────────────────────────────────────────────────

// hostFormBox draws the form: its title, its rows, what Enter does, and its
// keys. It is as tall whatever is typed or chosen, so nothing moves: a line
// is kept under each text for what is wrong with it, and as many as the
// machine with the most rows of its own and the longest words take.
func (m Model) hostFormBox(f hostForm) string {
	w := min(maxPickerWidth, m.w-4)
	makers, ssh := m.makers(), m.viaSSH(f)
	p := f.maker(makers)
	label := hostFormLabel
	for _, p := range makers {
		for _, o := range flagsOf(p) {
			label = max(label, lipgloss.Width(o.Name)+2)
		}
	}
	d := hostFormDraw{Model: m, form: f, label: label, room: max(w-4-label, 1)}
	what := "a new machine, with attn put on it"
	if ssh {
		what = "a machine you reach by ssh, with attn put on it"
	} else {
		d.goesOn = m.goesOn(f.name.value(), p.Name)
	}
	accent := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	lines := []string{accent.Render("Add a host") + "  " + lipgloss.NewStyle().Foreground(m.pal.subtle).Render(what), ""}
	lines = append(lines, d.textLines(formField{kind: nameField}, "name", f.name, nameRule, m.nameWhy(f.name.value()))...)
	lines = append(lines, d.row(formField{kind: machineField}, "machine", d.machineWords(makers, p, ssh)))
	// The machine's own rows: the destination, or the provider's flags.
	own := d.textLines(formField{kind: destField}, destLabel, f.dest, destHint, destWhy(f.dest.value()))
	most := len(own)
	for _, p := range makers {
		most = max(most, len(d.flagLines(p)))
	}
	if !ssh {
		own = d.flagLines(p)
	}
	lines = append(lines, own...)
	lines = append(lines, d.toggle(formField{kind: hooksField}, "hooks", m.hooksWords(), f.hooks)...)
	does := wrapped(faint, d.doesWords(p, ssh), w-4)
	tall := max(len(does), len(wrapped(faint, sshWords(strings.Repeat("x", shownDest), strings.Repeat("x", longestName)), w-4)))
	for _, p := range makers {
		tall = max(tall, len(wrapped(faint, makesWords(p, strings.Repeat("x", longestName)), w-4)))
	}
	does = append(does, slices.Repeat([]string{""}, most-len(own)+tall-len(does))...)
	lines = append(append(lines, ""), does...)
	return m.panel(append(lines, m.pal.keyHints("enter", "add", "tab", "next", "space", "toggle", "esc", "close")), w, m.pal.accent)
}

// hooksWords says what an add's yes to hooks puts in there: attn's plugin or hooks in
// each other harness this Mac has on too.
func (m Model) hooksWords() string {
	var too []string
	for _, id := range m.startHarnesses(model.HostLocal) {
		if facts := model.HarnessFactsOf(id); id != model.HarnessClaude && facts.OnHosts() {
			too = append(too, "its "+facts.HooksWord()+" in "+model.HarnessWord(id))
		}
	}
	what := "attn's hooks in Claude's settings there"
	if len(too) > 0 {
		what += ", and " + strings.Join(too, " and ")
	}
	return what + ", so each turn reaches the board at once"
}

// rightName is the name typed in f, "" where it can't be a host's.
func (m Model) rightName(f hostForm) string {
	if name := f.name.value(); m.nameWhy(name) == "" {
		return name
	}
	return ""
}

// rightDest is the destination typed in f, cut to shownDest cells, "" where
// it can't be one.
func rightDest(f hostForm) string {
	if dest := f.dest.value(); destWhy(dest) == "" {
		return ansi.Truncate(dest, shownDest, "…")
	}
	return ""
}

// doesWords is what Enter does, as the form stands: puts attn on a machine
// reached by ssh, goes on with one p made before, or has p make one.
func (d hostFormDraw) doesWords(p model.Provider, ssh bool) string {
	name := cmp.Or(d.rightName(d.form), "<name>")
	switch {
	case ssh:
		return sshWords(cmp.Or(rightDest(d.form), "<destination>"), name)
	case d.goesOn != "":
		return p.Name + "'s " + d.goesOn + ", which attn made before, goes on: nothing new is made"
	}
	return makesWords(p, name)
}

// sshWords is what Enter does for host name reached by ssh at dest.
func sshWords(dest, name string) string {
	return "attn puts itself on " + dest + " over your ssh, and holds it as " + name
}

// makesWords is what Enter does for a new host name at p, "" while no
// provider is known.
func makesWords(p model.Provider, name string) string {
	if p.Name == "" {
		return ""
	}
	most := ""
	if p.MaxCreated > 0 {
		most = fmt.Sprintf(" (%d at most)", p.MaxCreated)
	}
	return p.Name + " makes " + name + "-<6 hex>, tagged as attn's" + most + ", and attn puts itself there"
}

// hostFormDraw draws the form's rows: each a label in label cells, then
// room cells.
type hostFormDraw struct {
	Model
	form        hostForm
	goesOn      string
	label, room int
}

// row is field at's row: its label, in the accent while the keys act on it,
// then value.
func (d hostFormDraw) row(at formField, label, value string) string {
	style := lipgloss.NewStyle().Foreground(d.pal.faint)
	if d.form.at == at {
		style = lipgloss.NewStyle().Foreground(d.pal.accent).Bold(true)
	}
	return style.Render(fit(label, d.label)) + value
}

// textLines are text's row, the hint in it while it is empty, and under it
// why, what is wrong with it, if anything.
func (d hostFormDraw) textLines(at formField, label string, text field, hint, why string) []string {
	style := d.pal.fieldStyle(d.pal.text)
	typing := d.form.at == at
	faint := lipgloss.NewStyle().Foreground(d.pal.faint)
	var value string
	switch {
	case typing && text.empty():
		value = text.line(1, style) + " " + faint.Render(ansi.Truncate(hint, d.room-2, "…"))
	case typing:
		value = text.line(d.room, style)
	case text.empty():
		value = faint.Render(ansi.Truncate(hint, d.room, "…"))
	default:
		value = style.text.Render(ansi.Truncate(text.value(), d.room, "…"))
	}
	wrong := lipgloss.NewStyle().Foreground(d.pal.errored).Render(fit(why, d.room))
	return []string{d.row(at, label, value), strings.Repeat(" ", d.label) + wrong}
}

// machineWords is the machine asked for, a new one at p or one reached by
// ssh, between ‹ › where there are others to choose; or that the providers
// aren't read yet.
func (d hostFormDraw) machineWords(makers []model.Provider, p model.Provider, ssh bool) string {
	words := "a new one at " + p.Name
	switch {
	case ssh:
		words = bySSH
	case p.Name == "" && d.providersErr != "":
		return lipgloss.NewStyle().Foreground(d.pal.errored).Render(fit("attn couldn't read the providers: "+d.providersErr, d.room))
	case p.Name == "":
		return lipgloss.NewStyle().Foreground(d.pal.subtle).Render("looking at the providers…")
	}
	text := lipgloss.NewStyle().Foreground(d.pal.text)
	if len(makers) == 0 {
		return text.Render(words)
	}
	turn := lipgloss.NewStyle().Foreground(d.pal.accent)
	return turn.Render("‹ ") + text.Render(words) + turn.Render(" ›")
}

// flagLines are p's flags, a toggle each, faint where the add goes on with
// a machine made before.
func (d hostFormDraw) flagLines(p model.Provider) []string {
	flags := flagsOf(p)
	out := make([]string, 0, len(flags))
	for _, o := range flags {
		out = append(out, d.toggle(formField{flagField, o.Name}, o.Name, o.Words, slices.Contains(d.form.flags, o.Name))...)
	}
	return out
}

// toggle is a row that is on (◼) or off (◻), and what it means, wrapped
// under itself.
func (d hostFormDraw) toggle(at formField, label, words string, on bool) []string {
	text := lipgloss.NewStyle().Foreground(d.pal.text)
	if at.kind == flagField && d.goesOn != "" {
		text = lipgloss.NewStyle().Foreground(d.pal.faint)
	}
	box := "◻ "
	if on {
		box = "◼ "
	}
	lines := wrapped(text, words, max(d.room-2, 1))
	for i, l := range lines {
		lines[i] = strings.Repeat(" ", d.label+2) + l
		if i == 0 {
			lines[i] = d.row(at, label, text.Render(box)+l)
		}
	}
	return lines
}
