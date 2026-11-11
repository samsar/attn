package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The card editor (e; docs/ui.md): every card field as a text field under
// its label; lists (decisions, links) one item per line, each ending in an
// empty line for a new item, so the box grows. Enter writes your changes,
// as you, at the version the card was read at; Esc cancels.

// fieldLimits are each field's rune limits, as the daemon enforces them:
// per decision, and per link (URL, a space, label).
var fieldLimits = map[string]int{
	model.FieldTitle: 200, model.FieldGoal: 1000, model.FieldDoneWhen: 1000, model.FieldStands: 200,
	model.FieldNextStep: 1000, model.FieldNeeds: 1000, model.FieldDecisions: 300, model.FieldLinks: 2201,
}

const (
	maxEditorWidth = 80
	// maxFieldLines is how many lines the focused field shows: the cursor's
	// and those around it.
	maxFieldLines = 4
	// maxListItems is the most decisions, or links, a card holds, as the
	// daemon enforces.
	maxListItems = 20
)

// slot is an editor line you type into: a card text field or a list item.
type slot struct {
	name  string
	field field
}

// editor edits an agent's card as read, prefilled.
type editor struct {
	agent model.Agent
	card  model.Card
	slots []slot
	focus int
}

// newEditor is the editor of a's card c, with a's own title (its harness's
// until you give one) and the cursor at the title's end. Each list ends in
// an empty line for a new item unless it is full.
func newEditor(a model.Agent, c model.Card) *editor {
	e := &editor{agent: a, card: c}
	for _, name := range model.CardFields {
		switch name {
		case model.FieldDecisions:
			for _, d := range c.Decisions.Value {
				e.add(name, d)
			}
			e.addEmpty(name, len(c.Decisions.Value))
		case model.FieldLinks:
			for _, l := range c.Links.Value {
				e.add(name, strings.TrimSpace(l.URL+" "+l.Label))
			}
			e.addEmpty(name, len(c.Links.Value))
		default:
			e.add(name, e.was(name))
		}
	}
	return e
}

func (e *editor) add(name, text string) {
	e.slots = append(e.slots, slot{name: name, field: newField(text, fieldLimits[name])})
}

// addEmpty appends list name's trailing empty line, given it holds n
// items, unless it is full.
func (e *editor) addEmpty(name string, n int) {
	if n < maxListItems {
		e.add(name, "")
	}
}

// was is text field name's value when the editor opened.
func (e *editor) was(name string) string {
	if name == model.FieldTitle {
		return e.agent.Title
	}
	return e.card.TextField(name).Value
}

// key handles a key press: done means the editor closes, submit that the
// write goes ahead. Tab and the up and down arrows move between lines;
// other keys edit the focused one.
func (e *editor) key(msg tea.KeyPressMsg) (done, submit bool) {
	switch msg.String() {
	case "esc":
		return true, false
	case "enter":
		return true, true
	case "tab", "down":
		e.focus = (e.focus + 1) % len(e.slots)
	case "shift+tab", "up":
		e.focus = (e.focus + len(e.slots) - 1) % len(e.slots)
	default:
		e.slots[e.focus].field.key(msg)
		e.grow()
	}
	return false, false
}

func (e *editor) paste(text string) {
	e.slots[e.focus].field.paste(text)
	e.grow()
}

// grow gives the focused list a new empty line once its last line has
// text, unless it is full.
func (e *editor) grow() {
	s := e.slots[e.focus]
	if !listField(s.name) || s.field.empty() || len(e.items(s.name)) >= maxListItems {
		return
	}
	if next := e.focus + 1; next < len(e.slots) && e.slots[next].name == s.name {
		return
	}
	e.slots = slices.Insert(e.slots, e.focus+1, slot{name: s.name, field: newField("", fieldLimits[s.name])})
}

// listField reports whether the card's field name is a list.
func listField(name string) bool { return name == model.FieldDecisions || name == model.FieldLinks }

// text is text field name's value, trimmed.
func (e *editor) text(name string) string {
	i := slices.IndexFunc(e.slots, func(s slot) bool { return s.name == name })
	return strings.TrimSpace(e.slots[i].field.value())
}

// items is list name's items, trimmed, empty ones dropped.
func (e *editor) items(name string) []string {
	out := []string{}
	for _, s := range e.slots {
		if v := strings.TrimSpace(s.field.value()); s.name == name && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// patch is the write: each changed field at the version the card was read
// at; changed says whether there's anything to write. A link is its URL, a
// space, then its label.
func (e *editor) patch() (p model.CardPatch, changed bool) {
	p.Version = &e.card.Version
	for _, text := range []struct {
		name   string
		target **string
	}{
		{model.FieldTitle, &p.Title}, {model.FieldGoal, &p.Goal}, {model.FieldDoneWhen, &p.DoneWhen},
		{model.FieldStands, &p.Stands}, {model.FieldNextStep, &p.NextStep}, {model.FieldNeeds, &p.Needs},
	} {
		if v := e.text(text.name); v != strings.TrimSpace(e.was(text.name)) {
			*text.target, changed = &v, true
		}
	}
	if decisions := e.items(model.FieldDecisions); !slices.Equal(decisions, e.card.Decisions.Value) {
		p.Decisions, changed = &decisions, true
	}
	items := e.items(model.FieldLinks)
	links := make([]model.Link, 0, len(items))
	for _, it := range items {
		url, label, _ := strings.Cut(it, " ")
		links = append(links, model.Link{URL: url, Label: strings.TrimSpace(label)})
	}
	if !slices.Equal(links, e.card.Links.Value) {
		p.Links, changed = &links, true
	}
	return p, changed
}

type (
	// editCardMsg is agent's card, read to edit it from the board, which
	// doesn't show it.
	editCardMsg struct {
		agent model.Agent
		card  model.Card
		err   error
	}
	// cardWrittenMsg is the result of writing agent's card: the card as it
	// then is.
	cardWrittenMsg struct {
		agent model.Agent
		card  model.Card
		err   error
	}
)

// editCard opens the editor on a's card: the one its view shows, or from
// the board, after reading it.
func (m Model) editCard(a model.Agent) (Model, tea.Cmd) {
	if c := m.open.card; m.open.id == a.ID && c != nil {
		m.editor = newEditor(a, *c)
		return m, nil
	}
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		c, err := api.Card(ctx, a.ID, nil)
		return editCardMsg{agent: a, card: c, err: err}
	}
}

// onEditCard opens the editor on the card read, unless something else took
// the screen meanwhile.
func (m Model) onEditCard(msg editCardMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.err != nil:
		m.addToast(toastErr, "edit the card of "+quote(msg.agent.Title)+": "+cleanErr(msg.err))
	case !m.overlaid():
		m.editor = newEditor(msg.agent, cleanCard(msg.card))
	}
	return m, nil
}

func (m Model) onEditorKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	e := *m.editor
	done, submit := e.key(msg)
	m.editor = &e
	if !done {
		return m, nil
	}
	m.editor = nil
	if !submit {
		return m, nil
	}
	p, changed := e.patch()
	if !changed {
		m.addToast(toastInfo, "nothing changed on "+quote(e.agent.Title)+"'s card")
		return m, nil
	}
	ctx, api, a := m.ctx, m.api, e.agent
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		c, err := api.WriteCard(ctx, a.ID, p)
		return cardWrittenMsg{agent: a, card: c, err: err}
	}
}

// onCardWritten reports the write: saved, or refused (nothing written)
// because the card changed since you opened it, in which case the refetch
// brings it to edit again. The refetch's card is judged against the
// previous look as the view opened.
func (m Model) onCardWritten(msg cardWrittenMsg) (tea.Model, tea.Cmd) {
	title := quote(msg.agent.Title)
	if apiErr, ok := errors.AsType[*client.APIError](msg.err); ok && apiErr.Problem.Type == model.ProblemStaleCard {
		m.addToast(toastErr, "the card of "+title+" changed since you opened it, so nothing was saved; "+m.keys.says(model.ActionEdit, "edits it as it is now"))
		return m, m.requestFetch()
	}
	if msg.err != nil {
		m.addToast(toastErr, "edit the card of "+title+": "+cleanErr(msg.err))
		return m, nil
	}
	m.addToast(toastOK, "saved the card of "+title+" · version "+strconv.FormatInt(msg.card.Version, 10))
	return m, m.requestFetch()
}

// editorBox draws the editor: each line under its field's label, the
// focused one with its cursor, the title with what clearing it does; on a
// short screen, the lines around the focused one.
func (m Model) editorBox(e editor) string {
	w := min(maxEditorWidth, m.w-4)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	head := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render("Edit card") + "  " +
		lipgloss.NewStyle().Foreground(m.pal.text).Render(ansi.Truncate(e.agent.Title, w-30, "…"))
	head = spread(head, faint.Render("version "+strconv.FormatInt(e.card.Version, 10)), w-2)
	var body []string
	from, to := 0, 0
	for i, s := range e.slots {
		if i == e.focus {
			from = len(body)
		}
		body = append(body, m.slotLines(e, i, w-2)...)
		if s.name == model.FieldTitle {
			body = append(body, strings.Repeat(" ", cardLabelWidth+2)+faint.Render(ansi.Truncate(m.titleNote(e.agent), w-4-cardLabelWidth, "…")))
		}
		if i == e.focus {
			to = len(body)
		}
	}
	lines := []string{head, ""}
	// The box's own lines and padding, plus a line each for what's hidden above
	// and below.
	if room := max(m.h-10, 3); len(body) > room {
		inner := room - 2
		start := min(min(max(to-inner, 0), from), len(body)-inner)
		end := start + inner
		if start > 0 {
			lines = append(lines, faint.Render("… more above"))
		}
		lines = append(lines, body[start:end]...)
		if end < len(body) {
			lines = append(lines, faint.Render("… more below"))
		}
	} else {
		lines = append(lines, body...)
	}
	lines = append(lines, "", m.pal.keyHints("tab", "next", "enter", "save", "esc", "cancel", "ctrl+u", "clear"))
	return m.panel(lines, w, m.pal.accent)
}

// slotLines is e's line i under its label, w cells wide: the focused one
// wrapped, up to a field's line count around its cursor, with … for hidden
// lines; others on one line, cut; an empty one is a dash, or for a list's
// last, what it takes.
func (m Model) slotLines(e editor, i, w int) []string {
	s, focused := e.slots[i], i == e.focus
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	indent := strings.Repeat(" ", cardLabelWidth)
	label := indent
	switch first := i == 0 || e.slots[i-1].name != s.name; {
	case first && e.slots[e.focus].name == s.name:
		label = lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render(fit(model.FieldLabel(s.name), cardLabelWidth))
	case first:
		label = faint.Render(fit(model.FieldLabel(s.name), cardLabelWidth))
	}
	vw := max(w-cardLabelWidth-2, 1)
	if !focused {
		switch {
		case !s.field.empty():
			return []string{label + "  " + lipgloss.NewStyle().Foreground(m.pal.text).Render(ansi.Truncate(s.field.value(), vw, "…"))}
		case s.name == model.FieldDecisions:
			return []string{label + "  " + faint.Render("+ a decision")}
		case s.name == model.FieldLinks:
			return []string{label + "  " + faint.Render("+ a link: its URL, then its label")}
		}
		return []string{label + "  " + faint.Render("–")}
	}
	lines, at := s.field.lines(vw, m.pal.fieldStyle(m.pal.text), true)
	start := max(min(at-maxFieldLines+1, len(lines)-maxFieldLines), 0)
	end := min(start+maxFieldLines, len(lines))
	out := make([]string, 0, end-start)
	for j := start; j < end; j++ {
		pad, mark := indent, "  "
		if j == start {
			pad = label
		}
		switch {
		case j == start && start > 0, j == end-1 && end < len(lines):
			mark = faint.Render("… ")
		case j == start:
			mark = lipgloss.NewStyle().Foreground(m.pal.accent).Render("› ")
		}
		out = append(out, pad+mark+lines[j])
	}
	return out
}

// titleNote says whose a's title is and what clearing it does: it falls back
// to Claude's or OpenCode's (titleOwner).
func (m Model) titleNote(a model.Agent) string {
	if a.TitleSource == model.TitleFromYou {
		return "yours · clear it for " + m.titleOwner(a) + ", “" + a.SessionTitle + "”"
	}
	return m.titleOwner(a) + " · type your own to name it, as the board will"
}
