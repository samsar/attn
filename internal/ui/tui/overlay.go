package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const (
	maxFormWidth  = 56
	maxToastWidth = 58
	// minToastWidth is the narrowest board less its margins: half of a narrow
	// board would wrap a toast too tall to show.
	minToastWidth = minWidth - 2
	// maxToastLines caps a toast's wrapped lines: enough for the longest (macOS
	// refusing a switch, with a long title) at 80 columns.
	maxToastLines = 8
)

// overlaid reports whether an overlay is open over the screen, taking its
// keys.
func (m Model) overlaid() bool {
	return m.command.open || m.form != nil || m.moving != nil || m.editor != nil || m.picker != nil || m.hostForm != nil || m.destroying != nil || m.keyForm != nil || m.pickUp != nil ||
		m.help.open
}

// compose draws the open overlay over the screen, dimmed behind it unless the
// palette is previewing a theme, and the toasts above the status bar, bottom
// right, newest lowest.
func (m Model) compose(screen string) string {
	layers := []*lipgloss.Layer{lipgloss.NewLayer(screen)}
	var box string
	switch {
	case m.command.open:
		box = m.paletteBox()
	case m.editor != nil:
		box = m.editorBox(*m.editor)
	case m.picker != nil:
		box = m.pickerBox(*m.picker)
	case m.hostForm != nil:
		box = m.hostFormBox(*m.hostForm)
	case m.destroying != nil:
		box = m.destroyBox(*m.destroying)
	case m.keyForm != nil:
		box = m.keyFormBox(*m.keyForm)
	case m.form != nil:
		box = m.formBox(*m.form)
	case m.moving != nil:
		box = m.moveBox(*m.moving)
	case m.pickUp != nil:
		box = m.pickUpBox(*m.pickUp)
	case m.help.open:
		box = m.helpBox()
	}
	if _, previewing := m.previewTheme(); box != "" && !previewing {
		layers[0] = lipgloss.NewLayer(m.dim(screen))
	}
	if box != "" {
		w, h := lipgloss.Width(box), lipgloss.Height(box)
		layers = append(layers, lipgloss.NewLayer(box).X(max((m.w-w)/2, 0)).Y(max((m.h-h)/3, 0)).Z(1))
	}
	y := m.h - 1
	if m.roomy() {
		y--
	}
	for _, t := range slices.Backward(m.toasts) {
		// A toast taller than the rows above it is cut to fit rather than dropped:
		// a fallback's first lines say where the agent is.
		room := y - 2 // the panel's padding
		if room < 1 {
			break
		}
		box := m.toastBox(t, room)
		y -= lipgloss.Height(box)
		layers = append(layers, lipgloss.NewLayer(box).X(max(m.w-lipgloss.Width(box)-1, 0)).Y(y).Z(2))
	}
	return lipgloss.NewCanvas(m.w, m.h).Compose(lipgloss.NewCompositor(layers...)).Render()
}

// formBox is the form's current step: a picker, a text input, or the
// confirmation.
func (m Model) formBox(f form) string {
	w := min(maxFormWidth, m.w-4)
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	title := lipgloss.NewStyle().Foreground(m.pal.accent).Bold(true).Render(f.action.Label) + "  " + text.Render(f.agent.Title)
	var body []string
	var hints []string
	switch {
	case f.param == nil && f.busy != "":
		body = append(body, wrapped(text, f.busy+": end it?", w-2)...)
		body = append(body, subtle.Render(fit(archivedEitherWay[f.action.Name], w-2)))
		hints = []string{keyEndIt, endItLabel, keyLeaveRunning, leaveRunningLabel, "n/esc", "cancel"}
	case f.param == nil:
		body = append(body, wrapped(text, fmt.Sprintf("%s “%s”?", f.action.Label, f.agent.Title), w-2)...)
		if f.ends {
			body = append(body, subtle.Render(fit(endsWords(m.harnessWord(f.agent)), w-2)))
		}
		hints = []string{"y/enter", strings.ToLower(f.action.Label), "n/esc", "cancel"}
	case f.param.Kind == model.ParamText:
		body = append(body, subtle.Render(f.param.Label), text.Render("› ")+f.text.line(w-4, m.pal.fieldStyle(m.pal.text)))
		hints = []string{"enter", "done", "esc", "cancel"}
	default:
		body = append(body, subtle.Render(f.param.Label))
		for i, o := range f.options {
			line := fmt.Sprintf(" %d  %s", i+1, o.label)
			if i == f.cursor {
				line = lipgloss.NewStyle().Foreground(m.pal.ink).Background(m.pal.accent).Bold(true).Render(fit(line, w-4))
			} else {
				line = text.Render(line)
			}
			body = append(body, line)
		}
		hints = []string{"1-9", "pick", "enter", "choose", "esc", "cancel"}
	}
	lines := append([]string{title, ""}, body...)
	lines = append(lines, "", m.pal.keyHints(hints...))
	return m.panel(lines, w, m.pal.accent)
}

// What the done or drop confirmation for an attn-hosted agent adds under its
// question: that its harness (Claude) ends, and that it is archived either
// way.
var archivedEitherWay = map[string]string{model.ActionDone: "it's done either way", model.ActionDrop: "it's dropped either way"}

func endsWords(harness string) string {
	return "attn ends its " + harness + "; u resumes it later"
}

func wrapped(style lipgloss.Style, s string, w int) []string {
	lines := strings.Split(ansi.Wrap(s, w, ""), "\n")
	for i, l := range lines {
		lines[i] = style.Render(l)
	}
	return lines
}

// toastBox is one toast, glyph and edge in its kind's color, its text wrapped
// to at most room lines, fading in its last second unless held.
func (m Model) toastBox(t toast, room int) string {
	glyph, col := "ℹ", m.pal.waiting
	switch t.kind {
	case toastOK:
		glyph, col = "✓", m.pal.running
	case toastErr:
		glyph, col = "✖", m.pal.errored
	case toastStar:
		glyph, col = "★", m.pal.accent
	case toastInfo:
	}
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	if !t.held && m.now.Sub(t.at) > t.life()-time.Second {
		text = lipgloss.NewStyle().Foreground(m.pal.subtle)
	}
	w := min(maxToastWidth, max(m.w/2, minToastWidth))
	wrapped := strings.Split(ansi.Wrap(t.text, w-6, ""), "\n")
	if limit := min(maxToastLines, room); len(wrapped) > limit {
		wrapped = wrapped[:limit]
		wrapped[limit-1] = ansi.Truncate(wrapped[limit-1]+" …", w-6, "…")
	}
	lines := make([]string, len(wrapped))
	for i, l := range wrapped {
		lead := "  "
		if i == 0 {
			lead = lipgloss.NewStyle().Foreground(col).Bold(true).Render(glyph) + " "
		}
		lines[i] = lead + text.Render(l)
	}
	return m.panel(lines, w, col)
}

// panel draws lines on a raised surface w cells wide, behind a bar in col.
func (m Model) panel(lines []string, w int, col color.Color) string {
	bar := lipgloss.NewStyle().Foreground(col).Render("▌")
	out := make([]string, 0, len(lines)+2)
	pad := withBg("", w-1, m.pal.raised)
	out = append(out, bar+pad)
	for _, l := range lines {
		out = append(out, bar+withBg(" "+l, w-1, m.pal.raised))
	}
	return strings.Join(append(out, bar+pad), "\n")
}
