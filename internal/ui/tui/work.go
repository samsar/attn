package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

// The agent view's Background tab (docs/ui.md): the current conversation's
// background work, newest first, each workflow's agents under it. Enter opens
// a piece's transcript or output one level further in. Work ends without the
// board changing, so the tab re-reads it every workEvery while it or a piece
// of it is shown.

const (
	workEvery = 2 * time.Second
	// Column widths (status glyph and word, kind, max type, run time), and the
	// widths below which the table drops the start time, then the type.
	workStatusWidth = 11
	workKindWidth   = 8
	workTypeWidth   = 14
	workRanWidth    = 4
	workStartedFrom = 100
	workTypeFrom    = 70
	// workCrumbRunes is how much of a work label the location bar shows.
	workCrumbRunes = 24
)

type workView struct {
	listView
	work model.Work
	have bool
	err  string
	// fetching: a read is in flight; polling: the next read is scheduled.
	fetching, polling bool
	// selID is the selected piece of work, kept across refetches.
	selID string
}

func (wv *workView) move(name string, h int) { wv.listView.move(name, len(wv.work.Items), h) }

// Background tab messages, tagged with the view's opening gen.
type (
	workMsg struct {
		agent string
		gen   int
		w     model.Work
		err   error
	}
	workDueMsg struct {
		agent string
		gen   int
	}
)

// fetchWork reads the open agent's background work unless a read is in
// flight.
func (m *Model) fetchWork() tea.Cmd {
	if m.open.work.fetching {
		return nil
	}
	m.open.work.fetching = true
	ctx, api, id, gen := m.ctx, m.api, m.open.id, m.open.gen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		w, err := api.Work(ctx, id)
		return workMsg{agent: id, gen: gen, w: w, err: err}
	}
}

// onWork takes a read of the open agent's work, keeping the same piece
// selected, and schedules the next read while the tab is shown.
func (m *Model) onWork(msg workMsg) tea.Cmd {
	if msg.agent != m.open.id || msg.gen != m.open.gen {
		return nil
	}
	wv := &m.open.work
	wv.fetching = false
	if msg.err != nil {
		wv.err = cleanErr(msg.err)
	} else {
		wv.work, wv.have, wv.err = cleanWork(msg.w), true, ""
		if i := slices.IndexFunc(wv.work.Items, func(it model.WorkItem) bool { return it.ID == wv.selID }); wv.selID != "" && i >= 0 {
			wv.row = i
		}
		m.trackWork()
	}
	if wv.polling || !m.workShown() {
		return nil
	}
	wv.polling = true
	return m.later(workEvery, workDueMsg{agent: msg.agent, gen: msg.gen})
}

// onWorkDue re-reads the work while the tab or a piece of it is shown.
func (m *Model) onWorkDue(msg workDueMsg) tea.Cmd {
	if msg.agent != m.open.id || msg.gen != m.open.gen {
		return nil
	}
	m.open.work.polling = false
	if !m.workShown() {
		return nil
	}
	return m.fetchWork()
}

// workShown reports whether the Background tab, or a piece of work opened
// from it, is on screen.
func (m Model) workShown() bool {
	return m.open.id != "" && m.open.tab == tabBackground && (!m.open.drilled() || m.open.drill.item != "")
}

func (m *Model) trackWork() {
	wv := &m.open.work
	_, h := m.tabContentSize()
	wv.track(len(wv.work.Items), h)
	wv.selID = ""
	if wv.row < len(wv.work.Items) {
		wv.selID = wv.work.Items[wv.row].ID
	}
}

func (m Model) selectedWork() (model.WorkItem, bool) {
	wv := m.open.work
	if wv.row < len(wv.work.Items) {
		return wv.work.Items[wv.row], true
	}
	return model.WorkItem{}, false
}

// openWork opens the selected piece's transcript or output one level further
// in, followed while it runs, or says it has nothing to read.
func (m Model) openWork() (tea.Model, tea.Cmd) {
	it, ok := m.selectedWork()
	switch {
	case !ok:
		return m, nil
	case it.Kind == model.WorkWorkflow:
		m.addToast(toastInfo, "A workflow has no transcript of its own: its agents, under it, do")
		return m, nil
	case !it.Readable:
		m.addToast(toastInfo, "attn can't find a transcript or output of "+quote(it.Label))
		return m, nil
	}
	m.open.drill = m.newItemTranscript(m.open.id, it.ID)
	return m, m.tabCmd()
}

// workOpened is the drilled-in piece of work, as the tab last read it.
func (m Model) workOpened() (model.WorkItem, bool) {
	i := slices.IndexFunc(m.open.work.work.Items, func(it model.WorkItem) bool { return it.ID == m.open.drill.item })
	if i < 0 {
		return model.WorkItem{ID: m.open.drill.item}, false
	}
	return m.open.work.work.Items[i], true
}

// ── Drawing it ──────────────────────────────────────────────────────────

// workBody is the Background tab's table, w by h. A narrow screen drops the
// start time, then the type. For a harness whose sessions attn doesn't read,
// it says why there is no work.
func (m Model) workBody(w, h int) []string {
	wv := m.open.work
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	a, _ := m.openAgentNow()
	if why := m.unreadWhy(a, "its background work"); why != "" {
		return wrapped(faint, why, w)
	}
	if wv.have && wv.work.Missing {
		return []string{faint.Render(m.noTranscript(a))}
	}
	if lines, ok := m.listState(wv.have, wv.err, len(wv.work.Items), "background work", "nothing in the background: no subagents, workflows, background commands or jobs in its current conversation"); !ok {
		return lines
	}
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	typeWidth, startedWidth := len("TYPE"), whenWidth
	for _, it := range wv.work.Items {
		typeWidth = max(typeWidth, lipgloss.Width(it.Type))
	}
	typeWidth = min(typeWidth, workTypeWidth)
	if w < workStartedFrom {
		startedWidth = 0
	}
	if w < workTypeFrom {
		typeWidth = 0
	}
	gap := strings.Repeat(" ", listGap)
	optional := func(s string, width int) string {
		if width == 0 {
			return ""
		}
		return fit(s, width) + gap
	}
	whatWidth := w - 1 - workStatusWidth - workKindWidth - workRanWidth - 3*listGap
	for _, width := range []int{typeWidth, startedWidth} {
		if width > 0 {
			whatWidth -= width + listGap
		}
	}
	whatWidth = max(whatWidth, 8)
	line := func(status, kind, typ, started, ran, what string) string {
		return " " + fit(status, workStatusWidth) + gap + fit(kind, workKindWidth) + gap + optional(typ, typeWidth) +
			optional(started, startedWidth) + fitRight(ran, workRanWidth) + gap + fit(what, whatWidth)
	}
	out := make([]string, 0, h)
	out = append(out, faint.Render(line("STATUS", "KIND", "TYPE", "STARTED", "RAN", "WHAT")))
	rows := make([]string, len(wv.work.Items))
	for i, it := range wv.work.Items {
		d := it.Status.Display()
		status := lipgloss.NewStyle().Foreground(m.pal.token(d.Token)).Render(d.Glyph + " " + d.Label)
		kind := it.Kind.Words()
		if it.Parent != "" {
			kind = "  " + kind
		}
		started := "–"
		if !it.StartedAt.IsZero() {
			started = when(it.StartedAt, m.now)
		}
		what := lipgloss.NewStyle().Foreground(m.pal.text).Render(ansi.Truncate(it.Label, whatWidth, "…"))
		if !it.Readable {
			what = subtle.Render(ansi.Truncate(it.Label, whatWidth, "…"))
		}
		if it.Detail != "" {
			what += faint.Render(" · " + it.Detail)
		}
		rows[i] = line(status, subtle.Render(kind), subtle.Render(ansi.Truncate(it.Type, typeWidth, "…")), subtle.Render(started), subtle.Render(it.RanWords(m.now)), what)
	}
	return append(out, m.listRows(rows, wv.listView, w, h-listHeaderRows)...)
}

// workCount is the tabs' line summary: how much work runs, of how much (a
// workflow's agents count as their workflow, as on the card), and whether
// earlier work isn't listed.
func (m Model) workCount() string {
	wv := m.open.work
	if !wv.have || wv.work.Missing {
		return ""
	}
	running, pieces := 0, 0
	for _, it := range wv.work.Items {
		if it.Kind == model.WorkWorkflowAgent {
			continue
		}
		pieces++
		if it.Status == model.WorkRunning {
			running++
		}
	}
	text := fmt.Sprintf("%d running · %d in all", running, pieces)
	if wv.work.Partial {
		text += " · older not read"
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(text)
}

// workLine is the line over a drilled-in piece of work: what it is, how it is
// doing, and how long it ran.
func (m Model) workLine() string {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	it, ok := m.workOpened()
	if !ok {
		return subtle.Render("background work " + it.ID)
	}
	parts := []string{it.Kind.Words()}
	if it.Type != "" {
		parts = append(parts, it.Type)
	}
	status := it.Status.Display().Label
	switch ran, known := it.Ran(m.now); {
	case !known:
	case it.Status == model.WorkRunning:
		status += " for " + model.FormatSince(ran)
	default:
		status += " · ran " + model.FormatSince(ran)
	}
	return subtle.Render(strings.Join(append(parts, it.Label, status), " · "))
}

// workCrumb is a drilled-in piece of work as the location bar names it: its
// kind and the start of its label.
func (m Model) workCrumb() string {
	it, _ := m.workOpened()
	label := it.Label
	if label == "" {
		label = it.ID
	}
	return it.Kind.Words() + " " + ansi.Truncate(label, workCrumbRunes, "…")
}

func cleanWork(w model.Work) model.Work {
	w.SessionID = clean(w.SessionID)
	items := make([]model.WorkItem, len(w.Items))
	for i, it := range w.Items {
		it.ID, it.Kind, it.Parent, it.Type = clean(it.ID), model.WorkKind(clean(string(it.Kind))), clean(it.Parent), clean(it.Type)
		it.Label, it.Status, it.Detail, it.Agent = clean(it.Label), model.WorkStatus(clean(string(it.Status))), clean(it.Detail), clean(it.Agent)
		items[i] = it
	}
	w.Items = items
	return w
}
