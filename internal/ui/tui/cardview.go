package tui

import (
	"cmp"
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The agent's card in its view (docs/ui.md): every field with who wrote it
// and when, marked changed when someone else wrote it since you last
// looked; the chief's verdict on how it's going, when there is one; and the
// facts since then, each with its source.

// cardLabelWidth is the width of a card or fact label: "where it stands"
// and a space.
const cardLabelWidth = 16

// cardLines is a's card under its title, w cells wide: how to write it
// while it's empty (and, for a harness attn can't read, when the chief
// will), else every field but the title (shown in the header), wrapped
// under its label, with who wrote it and when.
func (m Model) cardLines(a model.Agent, w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	c := m.open.card
	title := m.sectionTitle("CARD")
	switch {
	case c == nil && m.open.cardErr != "":
		return []string{title, faint.Render(ansi.Truncate("can't read its card: "+m.open.cardErr, w, "…"))}
	case c == nil:
		return []string{title, faint.Render("reading its card…")}
	case c.Version == 0 && !m.harnessCan(a.Harness, model.CapTranscripts):
		hint := "nothing written yet: the chief writes no " + m.harnessName(a.Harness) + " agent's card, as attn doesn't read its sessions"
		if m.canEdit(a) {
			hint += " · " + m.keys.says(model.ActionEdit, "writes it meanwhile")
		}
		return append([]string{title}, wrapped(faint, hint, w)...)
	case c.Version == 0:
		hint := "nothing written yet"
		if m.canEdit(a) {
			hint += " · " + m.keys.says(model.ActionEdit, "writes it")
		}
		return []string{title, faint.Render(hint)}
	}
	head := title + faint.Render(fmt.Sprintf("  version %d", c.Version))
	if n := len(c.Changed()); n > 0 {
		head += faint.Render(" · ") + m.changedMark(fmt.Sprintf("%d changed since you looked", n))
	}
	lines := []string{head}
	for _, name := range model.CardFields[1:] {
		lines = append(lines, m.cardFieldLines(*c, name, w)...)
	}
	return append(lines, m.healthLines(*c, w)...)
}

// healthLines is the chief's verdict under its label, w cells wide: in its
// color, with the wrapped reason and who wrote it when; nothing if none.
func (m Model) healthLines(c model.Card, w int) []string {
	h := c.Health.Value
	if h.Empty() {
		return nil
	}
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	vw := max(w-cardLabelWidth, 1)
	verdict := lipgloss.NewStyle().Foreground(m.verdictColor(h.Verdict)).Bold(h.Verdict == model.VerdictStuck).Render(string(h.Verdict))
	text := lipgloss.Width(string(h.Verdict))
	why := ""
	if h.Why != "" {
		why = lipgloss.NewStyle().Foreground(m.pal.text).Render(": " + h.Why)
		text += 2 + lipgloss.Width(h.Why)
	}
	line := faint.Render(fit(model.FieldLabel(model.FieldHealth), cardLabelWidth)) + ansi.Truncate(verdict+why, vw, "…")
	if after := m.writtenText(c.Health.Written, vw-min(text, vw), "  "); after != "" {
		return []string{line + after}
	}
	return []string{line, strings.Repeat(" ", cardLabelWidth) + m.writtenText(c.Health.Written, vw, "")}
}

// verdictColor maps fine, watch and stuck to the running, waiting and
// stuck colors.
func (m Model) verdictColor(v model.Verdict) color.Color {
	switch v {
	case model.VerdictWatch:
		return m.pal.needs
	case model.VerdictStuck:
		return m.pal.stuck
	case model.VerdictFine:
		return m.pal.running
	}
	return m.pal.text
}

// cardFieldLines is c's field name under its label, w cells wide: text
// wrapped, lists one item per line, links as label then URL; who wrote it
// and when after the last line, or on its own line if that doesn't fit.
func (m Model) cardFieldLines(c model.Card, name string, w int) []string {
	body := lipgloss.NewStyle().Foreground(m.pal.text)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	var values []string
	switch name {
	case model.FieldDecisions:
		for _, d := range c.Decisions.Value {
			values = append(values, "· "+d)
		}
	case model.FieldLinks:
		for _, l := range c.Links.Value {
			values = append(values, strings.TrimSpace(l.Label+"  "+l.URL))
		}
	default:
		if v := c.TextField(name).Value; v != "" {
			values = []string{v}
		}
	}
	vw := max(w-cardLabelWidth, 1)
	wrapped := make([]string, 0, len(values))
	for _, v := range values {
		wrapped = append(wrapped, strings.Split(ansi.Wrap(v, vw, ""), "\n")...)
	}
	label := faint.Render(fit(model.FieldLabel(name), cardLabelWidth))
	indent := strings.Repeat(" ", cardLabelWidth)
	if len(wrapped) == 0 {
		return []string{label + faint.Render("–") + m.writtenText(c.WrittenOf(name), vw-1, "  ")}
	}
	out := make([]string, len(wrapped), len(wrapped)+1)
	for i, l := range wrapped {
		lead := indent
		if i == 0 {
			lead = label
		}
		out[i] = lead + body.Render(l)
	}
	written := c.WrittenOf(name)
	if after := m.writtenText(written, vw-lipgloss.Width(wrapped[len(wrapped)-1]), "  "); after != "" || written.By == "" {
		out[len(out)-1] += after
		return out
	}
	return append(out, indent+m.writtenText(written, vw, ""))
}

// writtenText is who wrote a field and how long ago, faint, then "changed"
// after lead when it did; "" if nothing wrote it or it's wider than w.
func (m Model) writtenText(wr model.Written, w int, lead string) string {
	if wr.By == "" {
		return ""
	}
	words := string(wr.By)
	if !wr.At.IsZero() {
		words += " · " + model.FormatSince(m.now.Sub(wr.At)) + " ago"
	}
	text := lipgloss.NewStyle().Foreground(m.pal.faint).Render(lead + words)
	width := len(lead) + lipgloss.Width(words)
	if wr.Changed {
		text += lipgloss.NewStyle().Foreground(m.pal.faint).Render(" · ") + m.changedMark("changed")
		width += 3 + len("changed")
	}
	if width > w {
		return ""
	}
	return text
}

// changedMark marks what changed since you looked, in bold accent.
func (m Model) changedMark(words string) string {
	return lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render(words)
}

// factsLines is the open agent's facts since you last looked, w cells wide:
// your last prompt and its last words, then the counts, each with its
// source, skipping facts the harness doesn't record (OpenCode's pull
// requests); for a harness attn can't read, why there are none.
func (m Model) factsLines(a model.Agent, w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	head := m.sectionTitle("SINCE YOU LOOKED")
	switch {
	case m.open.based && !m.open.seenAt.IsZero():
		head += faint.Render("  " + m.open.seenAt.Local().Format("Jan 2 15:04") + ", " + model.FormatSince(m.now.Sub(m.open.seenAt)) + " ago")
	case m.open.based:
		head += faint.Render("  you haven't looked yet")
	}
	lines := []string{head}
	f := m.open.facts
	if why := m.unreadWhy(a, "what its session says"); why != "" {
		return append(lines, wrapped(faint, why, w)...)
	}
	switch {
	case a.SessionID == "":
		return append(lines, faint.Render("no conversation yet"))
	case f == nil && m.open.factsErr != "":
		return append(lines, faint.Render(ansi.Truncate("can't read its transcript: "+m.open.factsErr, w, "…")))
	case f == nil:
		return append(lines, faint.Render("reading its transcript…"))
	case f.Missing:
		return append(lines, wrapped(faint, cmp.Or(m.deletedWords("attn's copy is in the Transcript tab"), "its transcript can't be found"), w)...)
	}
	for _, said := range []struct {
		label string
		fact  *model.Fact
	}{{"your prompt", f.Prompt}, {"its words", f.Words}, {"its recap", f.Recap}} {
		if said.fact != nil {
			first, _, _ := strings.Cut(said.fact.Text, "\n")
			lines = append(lines, m.factRow(said.label, first, said.fact.From, model.FormatSince(m.now.Sub(said.fact.At))+" ago", w))
		}
	}
	if m.quiet(*f) {
		return append(lines, faint.Render("nothing in its transcript since you looked"))
	}
	for _, counted := range []struct {
		label string
		fact  *model.Fact
	}{{"tool calls", &f.ToolCalls}, {"files edited", &f.Files}, {"commits", &f.Commits}, {"PRs linked", f.PRs}} {
		if counted.fact == nil {
			continue // the harness doesn't record it: OpenCode's pull requests
		}
		value := strconv.Itoa(counted.fact.Count)
		if len(counted.fact.Items) > 0 {
			value += " · " + strings.Join(counted.fact.Items, ", ")
		}
		lines = append(lines, m.factRow(counted.label, value, counted.fact.From, "", w))
	}
	if f.Partial {
		lines = append(lines, faint.Render(ansi.Truncate("read from after you looked: what came before isn't counted", w, "…")))
	}
	return lines
}

// quiet reports whether nothing happened since you looked: no tool call, no
// linked PR, and no prompt or reply.
func (m Model) quiet(f model.Facts) bool {
	since := func(fact *model.Fact) bool { return fact != nil && fact.At.After(m.open.seenAt) }
	return f.ToolCalls.Count == 0 && (f.PRs == nil || f.PRs.Count == 0) && !since(f.Prompt) && !since(f.Words)
}

// minFactValue is the fewest cells a fact's value keeps beside its source
// and time before the time is dropped.
const minFactValue = 12

// factRow is a fact under its label, w cells wide: its value, cut to leave
// room for its source, then the time, which goes first on a narrow screen.
func (m Model) factRow(label, value, from, when string, w int) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	room := max(w-cardLabelWidth, 1)
	tail := "  · " + from
	if when != "" && room-lipgloss.Width(tail+" · "+when) >= minFactValue {
		tail += " · " + when
	}
	value = ansi.Truncate(value, max(room-lipgloss.Width(tail), 1), "…")
	return faint.Render(fit(label, cardLabelWidth)) + lipgloss.NewStyle().Foreground(m.pal.text).Render(value) + faint.Render(tail)
}

// titleWritten is who wrote a's title and when, for the view's header:
// yours, with the harness's beside it, else the harness's.
func (m Model) titleWritten(a model.Agent) string {
	var when time.Time
	if c := m.open.card; c != nil {
		when = c.Title.At
	}
	owner := m.titleOwner(a)
	if a.TitleSource != model.TitleFromYou {
		return "  " + owner
	}
	words := "  yours"
	if !when.IsZero() {
		words += " · " + model.FormatSince(m.now.Sub(when)) + " ago"
	}
	return words + ", in place of " + owner + " “" + a.SessionTitle + "”"
}

// titleOwner is who owns a's title when you gave none: its harness
// (Claude, OpenCode).
func (m Model) titleOwner(a model.Agent) string {
	if a.Harness == "" || a.Harness == model.HarnessClaude {
		return "Claude's"
	}
	return m.harnessName(a.Harness) + "'s"
}
