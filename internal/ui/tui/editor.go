package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// The card editor (e; docs/ui.md): every card field as a text field under
// its label; lists (decisions, links) one item per line, each ending in an
// empty line for a new item. Enter writes your changes,
// as you, at the version the card was read at; Esc cancels.

// fieldLimits are each field's rune limits, as the daemon enforces them:
// per decision, and per link (URL, a space, label).
var fieldLimits = map[string]int{
	model.FieldTitle: 200, model.FieldGoal: 1000, model.FieldDoneWhen: 1000, model.FieldStands: 200,
	model.FieldNextStep: 1000, model.FieldNeeds: 1000, model.FieldDecisions: 300, model.FieldLinks: 2201,
}

const (
	// maxFieldLines is how many lines the focused field shows: the cursor's
	// and those around it.
	maxFieldLines = 4
	// maxListItems is the most decisions, or links, a card holds, as the
	// daemon enforces.
	maxListItems = 20
	// spareItems is how many list items you can add before the editor scrolls.
	spareItems = 2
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
	// lines is what the editor keeps for its fields, set as it opens so that it
	// stays as tall while you go through them and type.
	lines int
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
	e.lines = len(e.slots) + maxFieldLines - 1 + spareItems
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

// editorBox draws the editor: each line beside its field's label, the focused
// one in a well with its cursor, wrapped, and under them what the field is for.
// It keeps the lines it opened with, room for the focused one to wrap and a few
// more items (editor.lines); more of them scroll.
func (m Model) editorBox(e editor) string {
	k := m.kit(popMid, cardLabelWidth+1)
	out := pop{width: popMid, title: "Edit card", subject: e.agent.Title, leave: "cancel", note: m.slotNote(k, e), noteRows: 1}
	var body []string
	from, to := 0, 0
	for i := range e.slots {
		lines := k.slot(e, i)
		if i == e.focus {
			from, to = len(body), len(body)+len(lines)
		}
		body = append(body, lines...)
	}
	_, room := m.popFit(out, e.lines)
	if len(body) > room {
		inner := max(room-2, 1) // a line each for what is above and below
		start := min(min(max(to-inner, 0), from), len(body)-inner)
		end := start + inner
		shown := slices.Clone(body[start:end])
		if room > 2 {
			above, below := "", ""
			if start > 0 {
				above = fmt.Sprintf("▲ %d more", start)
			}
			if end < len(body) {
				below = fmt.Sprintf("▼ %d more", len(body)-end)
			}
			shown = append(append([]string{"  " + k.faint(above)}, shown...), "  "+k.faint(below))
		}
		body = shown
	}
	out.body = padded(body, room)
	out.primary = popKey{cap: "enter", label: "save"}
	out.keys = []string{"tab", "next field", "ctrl+u", "clear it"}
	return m.popup(out)
}

// slot is e's line i: beside its field's label where it is the field's first,
// or the focused one's.
func (k kit) slot(e editor, i int) []string {
	s, on := e.slots[i], i == e.focus
	label := ""
	if i == 0 || e.slots[i-1].name != s.name {
		label = model.FieldLabel(s.name)
	}
	hint := "–"
	switch {
	case s.name == model.FieldLinks && on:
		hint = "its URL, then its label"
	case s.name == model.FieldDecisions && !on:
		hint = "+ a decision"
	case s.name == model.FieldLinks:
		hint = "+ a link"
	case on:
		hint = ""
	}
	return k.field(label, s.field, hint, on, maxFieldLines)
}

// slotNote is what the focused field is for.
func (m Model) slotNote(k kit, e editor) []string {
	words := ""
	switch e.slots[e.focus].name {
	case model.FieldTitle:
		words = capitalize(m.titleNote(e.agent))
	case model.FieldGoal:
		words = "What this agent is for."
	case model.FieldDoneWhen:
		words = "How you will know it is done."
	case model.FieldStands:
		words = "Where it is now, in a line. Its card shows it."
	case model.FieldNextStep:
		words = "What it does next."
	case model.FieldNeeds:
		words = "What it needs from you."
	case model.FieldDecisions:
		words = "What was decided, one to a line. A new line opens as you type."
	case model.FieldLinks:
		words = "Its URL, a space, then its label, one to a line."
	}
	return []string{k.subtle(ansi.Truncate(words, k.w, "…"))}
}

// titleNote says whose a's title is and what clearing it does: it falls back
// to Claude's or OpenCode's (titleOwner).
func (m Model) titleNote(a model.Agent) string {
	if a.TitleSource == model.TitleFromYou {
		return "yours · clear it for " + m.titleOwner(a) + ", “" + a.SessionTitle + "”"
	}
	if a.TitleSource == model.TitleFromChief {
		return "the chief's · type your own to name it, or clear it for " + m.titleOwner(a) + ", “" + a.SessionTitle + "”"
	}
	return m.titleOwner(a) + " · type your own to name it, as the board will"
}
