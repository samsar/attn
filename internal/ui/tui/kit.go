package tui

// The design kit: small components shared by every band of the screen.

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// blankSpaces provides zero-allocation space padding up to 256 cells.
var blankSpaces = strings.Repeat(" ", 256)

func spaces(n int) string {
	if n <= 0 {
		return ""
	}
	if n <= len(blankSpaces) {
		return blankSpaces[:n]
	}
	return strings.Repeat(" ", n)
}

// fit truncates or pads s to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := lipgloss.Width(s)
	if sw == w {
		return s
	}
	if sw > w {
		s = ansi.Truncate(s, w, "…")
		sw = lipgloss.Width(s)
	}
	if n := w - sw; n > 0 {
		return s + spaces(n)
	}
	return s
}

// fitRight is s in exactly w cells, right-aligned like a number column.
func fitRight(s string, w int) string {
	if w <= 0 {
		return ""
	}
	sw := lipgloss.Width(s)
	if sw == w {
		return s
	}
	if sw < w {
		return spaces(w-sw) + s
	}
	s = ansi.Truncate(s, w, "…")
	if n := w - lipgloss.Width(s); n > 0 {
		return s + spaces(n)
	}
	return s
}

// spread puts left and right on one line of w cells, cutting left if they
// don't fit.
func spread(left, right string, w int) string {
	lw, rw := lipgloss.Width(left), lipgloss.Width(right)
	gap := w - lw - rw
	if gap < 1 {
		return fit(left, w-rw-1) + " " + right
	}
	return left + spaces(gap) + right
}

// block pads or clips a multi-line string to exactly w×h.
func block(s string, w, h int) string {
	if h <= 0 || w <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > h {
		lines = lines[:h]
	}
	for i := range lines {
		lines[i] = fit(lines[i], w)
	}
	blank := spaces(w)
	for len(lines) < h {
		lines = append(lines, blank)
	}
	return strings.Join(lines, "\n")
}

// withBg paints bg behind an already-styled line, re-applying it after
// every SGR reset so inner styles don't punch holes, and pads it to w
// cells.
func withBg(s string, w int, bg color.Color) string {
	seq, _, _ := strings.Cut(lipgloss.NewStyle().Background(bg).Render("x"), "x")
	return withBgSeq(s, w, seq)
}

func (p palette) withBg(s string, w int, bg color.Color) string {
	return withBgSeq(s, w, p.bgSeq(bg))
}

func withBgSeq(s string, w int, seq string) string {
	s = fit(s, w)
	return seq + strings.ReplaceAll(s, "\x1b[m", "\x1b[m"+seq) + "\x1b[m"
}

// pill is a solid, bold label.
func (p palette) pill(text string, bg color.Color) string {
	return lipgloss.NewStyle().Foreground(p.ink).Background(bg).Bold(true).Padding(0, 1).Render(text)
}

// outlinePill is a quieter pill: colored text on a raised surface.
func (p palette) outlinePill(text string, fg color.Color) string {
	return lipgloss.NewStyle().Foreground(fg).Background(p.keyBg).Bold(true).Padding(0, 1).Render(text)
}

// crumbs is where you are as a path of chips, shown in the location bar
// below 24 rows where the rule doesn't show it (Model.barLeft): earlier
// levels in key-cap gray, the current one in the accent.
func (p palette) crumbs(levels ...string) string {
	st := p.styles()
	chips := make([]string, len(levels))
	for i, level := range levels {
		if i == len(levels)-1 {
			chips[i] = p.pill(level, p.accent)
		} else {
			chips[i] = st.crumbPast.Render(level)
		}
	}
	return strings.Join(chips, st.faintSep)
}

// path is where you are as the rule shows it (Model.pathRule), in room
// cells as words, not chips: earlier levels in subtle text, the current one
// bold in the accent, faint › between. If they don't fit, earlier levels
// collapse to …, then the current one is cut.
func (p palette) path(room int, levels ...string) string {
	if len(levels) == 0 || room <= 0 {
		return ""
	}
	st := p.styles()
	last := len(levels) - 1
	hereRendered := st.accentBold.Render(levels[last])
	for from := range levels {
		var words []string
		if from > 0 {
			words = append(words, st.subtle.Render("…"))
		}
		for _, level := range levels[from:last] {
			words = append(words, st.subtle.Render(level))
		}
		if s := strings.Join(append(words, hereRendered), st.faintSep); lipgloss.Width(s) <= room {
			return s
		}
	}
	return st.accentBold.Render(ansi.Truncate(levels[last], room, "…"))
}

// views names the top-level views as the rule does at one of them
// (Model.pathRule), each after its key's cap, faint, as the agent view's
// tabs are named after theirs (none where caps has none): here, the one
// shown, bold in the accent, as path has it, the others faint, two cells
// apart.
func (p palette) views(here string, names, caps []string) string {
	st := p.styles()
	words := make([]string, len(names))
	for i, name := range names {
		if name == here {
			words[i] = st.accentBold.Render(name)
		} else {
			words[i] = st.faint.Render(name)
		}
		if caps[i] != "" {
			words[i] = st.faint.Render(caps[i]) + " " + words[i]
		}
	}
	return strings.Join(words, "  ")
}

// keyHint renders one key/label pair as a key cap and optional subtle label.
func (p palette) keyHint(key, label string) string {
	st := p.styles()
	part := st.keyCap.Render(key)
	if label != "" {
		part += " " + st.subtle.Render(label)
	}
	return part
}

// keyHints renders key/label pairs as key caps, a key with no label alone.
func (p palette) keyHints(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, p.keyHint(pairs[i], pairs[i+1]))
	}
	return strings.Join(parts, "  ")
}

// stack is a column of items, each size rows tall and gap rows apart, that
// scrolls by whole items when they don't all fit: the board's cards,
// Archived's rows.
type stack struct{ size, gap int }

// rowStack is items one row tall with no gaps.
var rowStack = stack{size: 1}

// fits is how many items fit in h rows.
func (s stack) fits(h int) int { return max((h+s.gap)/(s.size+s.gap), 0) }

// page is how many items a page moves in h rows, at least one: one less
// than fit between the above and below counts (window), so a page never
// skips an unseen item and the item a page left at the bottom shows at the
// top of the next.
func (s stack) page(h int) int { return max(s.fits(h-2)-1, 1) }

// turn turns a page in direction d (1 down, -1 up), like vim's ctrl+f and
// ctrl+b, over n items of which [start, end) show: the window moves so the
// last shown item shows first (down) or the first shows last (up), never
// past either end, so the last page shows the end and no blank rows. item
// is that one, where the selection goes. If the window already shows that
// end, nothing moves: ok is false and item is the first or last, where the
// selection goes, as vim's cursor does.
func (s stack) turn(n, h, start, end, d int) (top, item int, ok bool) {
	switch {
	case d > 0 && end >= n:
		return start, max(n-1, 0), false
	case d < 0 && start <= 0:
		return start, 0, false
	case d > 0:
		item = max(end-1, start+1)
		top, _ = s.window(n, h, item, item)
	default:
		// The first window showing item shows it last, unless too few rows
		// remain to keep one: then the window runs on to the end and the item
		// before it shows last.
		item = max(min(start, end-2), 0)
		if top, _ = s.window(n, h, item, 0); top >= start {
			item = start - 1
			top, _ = s.window(n, h, item, 0)
		}
	}
	return top, item, true
}

// window is the items [start, end) of n that h rows show with the cursor
// visible, given the previous start. When not every item fits, a row at
// the top says how many are above (when start > 0) and one at the bottom
// how many are below (when end < n), and the items get what they leave.
func (s stack) window(n, h, cursor, start int) (int, int) {
	if s.fits(h) >= n {
		return 0, n
	}
	start = max(min(start, cursor, n-1), 0)
	for {
		rows := h
		if start > 0 {
			rows-- // the ▲ row
		}
		end := start + s.fits(rows)
		if end < n {
			end = start + s.fits(rows-1) // the ▼ row
		}
		end = max(min(end, n), start+1)
		if end == n && start > 0 {
			// Nothing below: let the window reach back up rather than leave rows
			// empty.
			if fill := n - s.fits(h-1); fill < start {
				start = fill
				continue
			}
		}
		if cursor < end {
			return start, end
		}
		start++
	}
}
