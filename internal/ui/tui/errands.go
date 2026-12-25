package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The chief's errands in its view: today's count against the cap, their
// tokens and Claude's cost estimate, the pause and why; agents judged stuck;
// then each errand, newest first, Enter opening its agent. The pause also
// shows at the app bar's top right (appBar), before the chief's word.

// errandsShown is how many of the newest errands the chief view reads;
// wideErrands is the row width from which rows show tokens.
const (
	errandsShown = 50
	wideErrands  = 100
)

type errandsMsg struct {
	errands model.Errands
	err     error
}

// onErrands takes in a fetch of the chief's errands, keeping the selection
// within them.
func (m *Model) onErrands(msg errandsMsg) {
	if msg.err != nil {
		m.errandsErr = cleanErr(msg.err)
		return
	}
	e := cleanErrands(msg.errands)
	m.errands, m.errandsErr = &e, ""
	m.errand.row = max(min(m.errand.row, m.chiefRows()-1), 0)
}

// cleanErrands cleans every daemon-supplied string in e.
func cleanErrands(e model.Errands) model.Errands {
	e.Paused, e.Off, e.Refused, e.Before = clean(e.Paused), clean(e.Off), clean(e.Refused), clean(e.Before)
	stuck := make([]model.Stuck, len(e.Stuck))
	for i, s := range e.Stuck {
		stuck[i] = model.Stuck{Agent: clean(s.Agent), Title: clean(s.Title), Why: clean(s.Why), At: s.At}
	}
	errands := make([]model.Errand, len(e.Errands))
	for i, x := range e.Errands {
		x.ID, x.Agent, x.Title, x.Tripwire, x.Model, x.Detail = clean(x.ID), clean(x.Agent), clean(x.Title), clean(x.Tripwire), clean(x.Model), clean(x.Detail)
		x.Wrote, x.Yours = cleanAll(x.Wrote), cleanAll(x.Yours)
		errands[i] = x
	}
	e.Stuck, e.Errands = stuck, errands
	return e
}

// cleanAll cleans each of ss.
func cleanAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = clean(s)
	}
	return out
}

// errandSelected is the errand the chief view's cursor is on: its list runs
// through the proposals, the earlier desks, then the errands.
func (m Model) errandSelected() (model.Errand, bool) {
	i := m.errand.row - m.beforeErrands()
	if m.errands == nil || i < 0 || i >= len(m.errands.Errands) {
		return model.Errand{}, false
	}
	return m.errands.Errands[i], true
}

// errandsLines is the chief view's errands section, w cells by at most rows:
// its head (errandsHead), then the errands, keeping the selected one in view.
func (m Model) errandsLines(w, rows int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	head := m.sectionTitle("ERRANDS")
	switch {
	case m.errands == nil && m.errandsErr != "":
		return []string{head, faint.Render(ansi.Truncate("can't read them: "+m.errandsErr, w, "…"))}
	case m.errands == nil:
		return []string{head, faint.Render("reading them…")}
	}
	e := m.errands
	lines := m.errandsHead(w)
	if len(e.Errands) == 0 {
		return append(lines, faint.Render("none yet: an agent's card is kept after its turn ends"))
	}
	room := max(rows-len(lines), 1)
	row := m.errand.row - m.beforeErrands()
	start, end := rowStack.window(len(e.Errands), room, max(row, 0), max(m.errand.start-m.beforeErrands(), 0))
	for i := start; i < end; i++ {
		lines = append(lines, m.errandRow(e.Errands[i], w, i == row))
	}
	return lines
}

// errandsHead is the text above the errands, w cells wide, once read: the
// day's count and spend, where what they read goes unless they run on Claude,
// why they're paused or not running, and stuck agents.
func (m Model) errandsHead(w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	e := m.errands
	d := e.Today
	today := fmt.Sprintf("  %d of %d today · %s in · %s out · %s cached", d.Count, d.Cap, tokens(d.TokensIn), tokens(d.TokensOut), tokens(d.TokensCached))
	if d.CostUSD > 0 || d.TokensOut == 0 {
		// A harness that names no cost has cost something all the same.
		today += fmt.Sprintf(" · $%.2f", d.CostUSD)
	}
	lines := []string{ansi.Truncate(m.sectionTitle("ERRANDS")+faint.Render(today), w, "…")}
	if e.Off == "" {
		if to := model.ErrandsGoTo(m.chief.Harness); to != "" {
			lines = append(lines, wrapped(faint, to, w)...)
		}
	}
	switch {
	case e.Off != "":
		lines = append(lines, wrapped(faint, "none run: "+e.Off, w)...)
	case e.Paused != "":
		lines = append(lines, wrapped(lipgloss.NewStyle().Foreground(m.pal.stuck), "paused: "+e.Paused+"; they run again once it lifts", w)...)
	case e.Refused != "":
		lines = append(lines, wrapped(lipgloss.NewStyle().Foreground(m.pal.stuck), "the last one was refused: "+e.Refused+"; the next one due tries again", w)...)
	}
	for _, s := range e.Stuck {
		row := lipgloss.NewStyle().Foreground(m.pal.stuck).Bold(true).Render("stuck ") + lipgloss.NewStyle().Foreground(m.pal.text).Render(s.Title) +
			faint.Render("  "+s.Why+" · "+model.FormatSince(m.now.Sub(s.At))+" ago")
		lines = append(lines, ansi.Truncate(row, w, "…"))
	}
	return lines
}

// errandsRoom is the rows left for errands under the desk and the errands
// head, as chiefBody lays them out; it is also the page size.
func (m Model) errandsRoom() int {
	if m.errands == nil {
		return 1
	}
	w, h := m.bodySize()
	return max(h-len(m.proposalsSection(w))-len(m.deskSection(w))-len(m.desksSection(w))-len(m.errandsHead(w)), 1)
}

// beforeErrands is how many rows the chief view's selection runs through
// before the errands: the proposals and the earlier desks.
func (m Model) beforeErrands() int { return len(m.proposals.list) + len(m.chief.Desks) }

// errandRow is one errand, w cells wide: start time, agent, reason, duration
// (or running), tokens on wide rows, and what it wrote or why not; bright
// behind a bar when selected.
func (m Model) errandRow(e model.Errand, w int, selected bool) string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	title := lipgloss.NewStyle().Foreground(m.pal.text)
	if selected {
		title = lipgloss.NewStyle().Foreground(m.pal.strong).Bold(true)
	}
	took := "running"
	if !e.EndedAt.IsZero() {
		took = model.FormatSince(e.EndedAt.Sub(e.StartedAt))
	}
	cells := []string{
		subtle.Render(fit(e.StartedAt.Local().Format("15:04"), 5)),
		title.Render(fit(orDash(e.Title), 20)),
		subtle.Render(fit(errandWhy(e), 22)),
		subtle.Render(fitRight(took, 7)),
	}
	if w >= wideErrands {
		cells = append(cells, subtle.Render(fitRight(tokens(e.TokensIn)+"/"+tokens(e.TokensOut), 11)))
	}
	line := " " + strings.Join(cells, " ") + "  " + m.errandOutcome(e)
	line = ansi.Truncate(line, w, "…")
	if !selected {
		return line
	}
	bar := lipgloss.NewStyle().Foreground(m.pal.accent).Render("▌")
	return bar + withBg(strings.TrimPrefix(line, " "), w-1, m.pal.selected)
}

// errandWhy is why e ran, in words.
func errandWhy(e model.Errand) string {
	switch e.Why {
	case model.ErrandOpened:
		return "you opened it"
	case model.ErrandTripwire:
		return "tripwire: " + tripWords(e.Tripwire)
	case model.ErrandAfterTurn:
		return "after its turn"
	case model.ErrandDue:
		return "memory: merging"
	case model.ErrandQuiet:
		return "memory: desk quiet"
	case model.ErrandShift:
		return "memory: new desk"
	}
	return string(e.Why)
}

// tripWords names a tripwire rule for an errand row.
func tripWords(rule string) string {
	switch rule {
	case model.TripRepeatedFailure:
		return "same failure"
	case model.TripEditsFailingTests:
		return "edits, tests failing"
	case model.TripLongTurn:
		return "long turn"
	case model.TripContext:
		return "context"
	case model.TripTokens:
		return "tokens, nothing done"
	}
	return rule
}

// errandOutcome is what e produced: the fields it wrote (and those it left
// as yours), or why it wrote none, in its state's color.
func (m Model) errandOutcome(e model.Errand) string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	switch e.State {
	case model.ErrandRunning:
		return ""
	case model.ErrandFailed:
		return lipgloss.NewStyle().Foreground(m.pal.errored).Render("failed: " + e.Detail)
	case model.ErrandStale, model.ErrandSkipped:
		return faint.Render(string(e.State) + ": " + e.Detail)
	case model.ErrandDone:
	}
	labels := make([]string, len(e.Wrote))
	for i, f := range e.Wrote {
		labels[i] = model.FieldLabel(f)
	}
	words := "wrote nothing new"
	if len(labels) > 0 {
		words = "wrote " + strings.Join(labels, ", ")
	}
	if n := len(e.Yours); n > 0 {
		words += fmt.Sprintf("; left %d of yours", n)
	}
	return lipgloss.NewStyle().Foreground(m.pal.text).Render(words)
}

// tokens formats n tokens for the chief view: 940, 9.1k, 1.2M.
func tokens(n int64) string {
	switch {
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1_000_000:
		return strconv.FormatFloat(float64(n)/1000, 'f', 1, 64) + "k"
	}
	return strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64) + "M"
}
