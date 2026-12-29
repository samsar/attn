package tui

import (
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
)

const (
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
	return m.setup.panel != nil || m.renews.news != nil || m.command.open || m.form != nil || m.moving != nil || m.editor != nil || m.picker != nil || m.hostForm != nil || m.destroying != nil || m.keyForm != nil || m.pickUp != nil ||
		m.help.open
}

// compose draws the open overlay over the screen, dimmed behind it unless the
// palette is previewing a theme, and the toasts above the status bar, bottom
// right, newest lowest.
func (m Model) compose(screen string) string {
	layers := []*lipgloss.Layer{lipgloss.NewLayer(screen)}
	var box string
	switch {
	case m.setup.panel != nil:
		box = m.setupBox(*m.setup.panel)
	case m.renews.news != nil:
		box = m.newsBox()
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
		x, y := max((m.w-w)/2, 0), m.popTopRow(h)
		moat := strings.TrimSuffix(strings.Repeat(spaces(w+2*popMoat)+"\n", h), "\n")
		layers = append(layers, lipgloss.NewLayer(moat).X(max(x-popMoat, 0)).Y(y).Z(1), lipgloss.NewLayer(box).X(x).Y(y).Z(2))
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
		layers = append(layers, lipgloss.NewLayer(box).X(max(m.w-lipgloss.Width(box)-1, 0)).Y(y).Z(3))
	}
	return lipgloss.NewCanvas(m.w, m.h).Compose(lipgloss.NewCompositor(layers...)).Render()
}

// formBox is the form's current step: a list, a text field, or the
// confirmation.
func (m Model) formBox(f form) string {
	k := m.kit(popSmall, 0)
	title := ansi.Truncate(f.agent.Title, 34, "…")
	if f.param == nil {
		return m.popup(m.confirmation(k, f, title))
	}
	out := pop{width: popSmall, title: f.action.Label, subject: title, leave: "cancel"}
	if f.param.Kind == model.ParamText {
		out.body = append([]string{k.subtle(capitalize(f.param.Label))}, k.input(f.text, "a few words", true, k.w, 1)...)
		out.primary = popKey{cap: "enter", label: "set it", off: f.text.empty()}
	} else {
		for i, o := range f.options {
			out.body = append(out.body, k.row(popRow{cap: strconv.Itoa(i + 1), label: o.label}, i == f.cursor))
		}
		out.primary = popKey{cap: "enter", label: "choose"}
		out.keys = []string{"↑↓", "move", fmt.Sprintf("1-%d", len(f.options)), "pick"}
	}
	// As tall at every step.
	out.body = padded(out.body, f.tallest(m.now))
	return m.popup(out)
}

// tallest is the lines of the form's tallest step.
func (f form) tallest(now time.Time) int {
	n := 0
	for _, p := range f.action.Params {
		switch p.Kind {
		case model.ParamChoice:
			n = max(n, len(p.Choices))
		case model.ParamTime:
			n = max(n, len(timeOptions(now)))
		case model.ParamText:
			n = max(n, 2)
		}
	}
	return n
}

// confirmation asks whether f's action goes ahead, on the agent title: where
// it ends the agent's harness at work, whether to end it or leave it running.
func (m Model) confirmation(k kit, f form, title string) pop {
	out := pop{width: popSmall, title: f.action.Label + " “" + title + "”?", leave: "cancel"}
	if f.action.Name == model.ActionDone {
		out.title = "Mark “" + title + "” done?"
	}
	harness := m.harnessWord(f.agent)
	if f.busy != "" {
		out.body = append(k.para("It "+strings.TrimSpace(strings.TrimPrefix(f.busy, "“"+f.agent.Title+"”"))+"."), "",
			k.row(popRow{cap: keyEndIt, label: "End it", right: k.subtle("its " + harness + " stops; u resumes it later")}, false),
			k.row(popRow{cap: keyLeaveRunning, label: "Leave it running", right: k.subtle("X in Archived ends it later")}, false))
		return out
	}
	switch {
	case f.ends:
		out.body = k.para("Its " + harness + " ends, and it moves to Archived. u resumes it later.")
	case archives(f.action.Name):
		out.body = k.para("It moves to Archived. u brings it back.")
	}
	out.primary = popKey{cap: "enter", label: strings.ToLower(f.action.Label)}
	return out
}

func wrapped(style lipgloss.Style, s string, w int) []string {
	lines := strings.Split(ansi.Wrap(s, w, ""), "\n")
	for i, l := range lines {
		lines[i] = style.Render(l)
	}
	return lines
}

// toastBox is one toast, glyph and edge in its kind's color, its text wrapped
// to at most room lines (lines), fading in its last second unless held.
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
	wrapped := t.lines(w-6, min(maxToastLines, room))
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
