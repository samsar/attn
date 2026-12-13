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
// palette's Add a host, asks for a new machine at a provider, every field
// in sight at once, and Enter has attn host new make it and put attn there
// (hostadds.go). A name that can't be one says why as it is typed. With a
// failed add's row selected the form is as that add was; with a machine
// attn made that no host holds, it is for going on with that one.

const (
	// maxNameRunes caps the name's field: past a name's 32, so a longer one
	// says why it is refused.
	maxNameRunes = 64
	// hostFormLabel is the width of the form's labels, at least.
	hostFormLabel = 12
	// longestName is as long as a host's name goes, which the form keeps
	// room for.
	longestName = 32
	nameRule    = "lower-case letters, digits and -"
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
	hooksField
)

// hostForm is the add form while it is open: the name, the provider chosen
// ("" for the first), its flags that are on, whether attn's hooks go in,
// and the row the keys act on.
type hostForm struct {
	name     field
	provider string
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

// noMakers says no provider of the daemon's makes machines, and what adds a
// host all the same.
const noMakers = "No provider here makes machines: attn host add <name> ssh <destination> adds one you have"

// cantAdd says why no host can be added from the board now, "" where one
// can: the board is an older build than the daemon, which the command would
// be too; it is adding one; or the daemon is out of reach.
func (m Model) cantAdd() string {
	switch adding := m.adding(); {
	case m.oldBuild:
		return "attn was upgraded: quit and reopen the board to add a host"
	case adding != "":
		return "Still adding " + adding + ": one host at a time"
	case !m.disconnectedAt.IsZero():
		return "The daemon is out of reach: " + m.addKey() + " works once it's back"
	case m.providers != nil && len(m.makers()) == 0:
		return noMakers
	}
	return ""
}

// addKey names what opens the form: its key, or the palette's row where it
// has none.
func (m Model) addKey() string { return cmp.Or(m.keys.cap(keys.AddHost), "Add a host in the palette") }

// onAddHost opens the add form over the hosts, empty, as a failed add
// selected was, or for the machine selected that no host holds; a toast
// says why where no host can be added now.
func (m Model) onAddHost() (tea.Model, tea.Cmd) {
	if why := m.cantAdd(); why != "" {
		m.addToast(toastErr, why)
		return m, nil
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
	f := &hostForm{name: newField("", maxNameRunes), hooks: true}
	switch {
	case r.add != nil:
		f.name, f.provider, f.flags, f.hooks = newField(r.add.name, maxNameRunes), r.add.provider, r.add.flags, r.add.hooks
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
		return "local is this Mac"
	case strings.HasPrefix(name, "-"):
		return "a name doesn't begin with -" // the command would read it as a flag
	case !config.ValidHostName(name):
		return nameRule + ", at most 32"
	case m.holds(name):
		return name + " is a host already"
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

// hostFields are the rows of f the keys stop at: not the provider's flags
// where the add goes on with a machine made before, as they are for a new
// one.
func (m Model) hostFields(f hostForm) []formField {
	p := f.maker(m.makers())
	out := []formField{{kind: nameField}, {kind: machineField}}
	if m.goesOn(f.name.value(), p.Name) == "" {
		for _, o := range flagsOf(p) {
			out = append(out, formField{flagField, o.Name})
		}
	}
	return append(out, formField{kind: hooksField})
}

// onHostFormKey handles a key in the add form: Esc closes it; Enter adds
// the host once its name can be one; tab and ↓, shift+tab and ↑ go between
// the rows; ←/→ choose the provider and space toggles, on their rows; on
// the name, every other key edits it.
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
	case f.at.kind == machineField && k == "left":
		f.choose(m.makers(), -1)
	case f.at.kind == machineField && k == "right":
		f.choose(m.makers(), 1)
	case k == "space":
		f.toggle()
	}
	m.hostForm = &f
	return m, nil
}

// onHostFormPaste pastes into the name, the form's one text, and goes to
// it.
func (m Model) onHostFormPaste(text string) (tea.Model, tea.Cmd) {
	f := *m.hostForm
	f.at = formField{kind: nameField}
	f.name.paste(text)
	m.hostForm = &f
	return m, nil
}

// step moves d rows among fields, wrapping around.
func (f *hostForm) step(fields []formField, d int) {
	f.at = fields[(max(slices.Index(fields, f.at), 0)+d+len(fields))%len(fields)]
}

// choose moves the choice d providers on among makers, wrapping around.
func (f *hostForm) choose(makers []model.Provider, d int) {
	if len(makers) == 0 {
		return
	}
	chosen := f.maker(makers).Name
	i := slices.IndexFunc(makers, func(p model.Provider) bool { return p.Name == chosen })
	f.provider = makers[(i+d+len(makers))%len(makers)].Name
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
	case nameField, machineField:
	}
}

// submitHostForm adds the host f asks for, once its name can be one and the
// daemon has said who makes machines; a toast says why where none can be
// added any more.
func (m Model) submitHostForm(f hostForm) (tea.Model, tea.Cmd) {
	name, p := f.name.value(), f.maker(m.makers())
	if name == "" || m.nameWhy(name) != "" || p.Name == "" {
		return m, nil
	}
	if why := m.cantAdd(); why != "" {
		m.addToast(toastErr, why)
		return m, nil
	}
	h := hostToAdd{name: name, provider: p.Name, hooks: f.hooks, goesOn: m.goesOn(name, p.Name)}
	for _, o := range flagsOf(p) {
		if slices.Contains(f.flags, o.Name) {
			h.flags = append(h.flags, o.Name)
		}
	}
	m.hostForm = nil
	return m.startAdd(h)
}

// takeProviders keeps the providers the daemon serves, closing the form
// where none of them makes machines.
func (m *Model) takeProviders(served []model.Provider, err error) {
	switch {
	case err != nil:
		m.providersErr = cleanErr(err)
	case served != nil:
		m.providers, m.providersErr, m.providersRead = served, "", true
		if m.hostForm != nil && len(m.makers()) == 0 {
			m.hostForm = nil
			m.addToast(toastErr, noMakers)
		}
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
// is kept for what is wrong with the name, and as many as the provider with
// the most flags and the longest name take.
func (m Model) hostFormBox(f hostForm) string {
	w := min(maxPickerWidth, m.w-4)
	makers := m.makers()
	p := f.maker(makers)
	label := hostFormLabel
	for _, p := range makers {
		for _, o := range flagsOf(p) {
			label = max(label, lipgloss.Width(o.Name)+2)
		}
	}
	d := hostFormDraw{Model: m, form: f, goesOn: m.goesOn(f.name.value(), p.Name), label: label, room: max(w-4-label, 1)}
	accent := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	lines := []string{accent.Render("Add a host") + "  " + lipgloss.NewStyle().Foreground(m.pal.subtle).Render("a new machine, with attn put on it"), ""}
	lines = append(lines, d.nameLines()...)
	lines = append(lines, d.row(formField{kind: machineField}, "machine", d.machineWords(makers, p)))
	flags, most := d.flagLines(p), 0
	for _, p := range makers {
		most = max(most, len(d.flagLines(p)))
	}
	lines = append(lines, flags...)
	lines = append(lines, d.toggle(formField{kind: hooksField}, "hooks", "attn's hooks in Claude's settings there, so each turn reaches the board at once", f.hooks)...)
	does := wrapped(faint, makesWords(p, cmp.Or(m.rightName(f), "<name>")), w-4)
	if d.goesOn != "" {
		does = wrapped(faint, p.Name+"'s "+d.goesOn+", which attn made before, goes on: nothing new is made", w-4)
	}
	tall := len(does)
	for _, p := range makers {
		tall = max(tall, len(wrapped(faint, makesWords(p, strings.Repeat("x", longestName)), w-4)))
	}
	does = append(does, slices.Repeat([]string{""}, most-len(flags)+tall-len(does))...)
	lines = append(append(lines, ""), does...)
	return m.panel(append(lines, m.pal.keyHints("enter", "add", "tab", "next", "space", "toggle", "esc", "close")), w, m.pal.accent)
}

// rightName is the name typed in f, "" where it can't be a host's.
func (m Model) rightName(f hostForm) string {
	if name := f.name.value(); m.nameWhy(name) == "" {
		return name
	}
	return ""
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

// nameLines are the name, and under it what is wrong with it, if anything.
func (d hostFormDraw) nameLines() []string {
	text, style := d.form.name, d.pal.fieldStyle(d.pal.text)
	typing := d.form.at.kind == nameField
	hint := lipgloss.NewStyle().Foreground(d.pal.faint).Render(nameRule)
	var value string
	switch {
	case typing && text.empty():
		value = text.line(1, style) + " " + hint
	case typing:
		value = text.line(d.room, style)
	case text.empty():
		value = hint
	default:
		value = style.text.Render(ansi.Truncate(text.value(), d.room, "…"))
	}
	why := lipgloss.NewStyle().Foreground(d.pal.errored).Render(fit(d.nameWhy(text.value()), d.room))
	return []string{d.row(formField{kind: nameField}, "name", value), strings.Repeat(" ", d.label) + why}
}

// machineWords is the machine asked for, a new one at p, between ‹ › where
// there are others to choose; or that the providers aren't read yet.
func (d hostFormDraw) machineWords(makers []model.Provider, p model.Provider) string {
	text := lipgloss.NewStyle().Foreground(d.pal.text)
	switch {
	case p.Name == "" && d.providersErr != "":
		return lipgloss.NewStyle().Foreground(d.pal.errored).Render(fit("attn couldn't read the providers: "+d.providersErr, d.room))
	case p.Name == "":
		return lipgloss.NewStyle().Foreground(d.pal.subtle).Render("looking at the providers…")
	case len(makers) > 1:
		turn := lipgloss.NewStyle().Foreground(d.pal.accent)
		return turn.Render("‹ ") + text.Render("a new one at "+p.Name) + turn.Render(" ›")
	}
	return text.Render("a new one at " + p.Name)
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
