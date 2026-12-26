package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Marking the words a search found, in Search's and Archived's lines and in a
// transcript.

// found is how words found are marked, and foundHere those of a transcript's
// match you are at.
func (p palette) found() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(p.accent).Bold(true)
}

func (p palette) foundHere() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(p.ink).Background(p.accent).Bold(true)
}

// span is text in one style.
type span struct {
	text  string
	style lipgloss.Style
	// marks are where the words are in it, where they were looked for in more
	// than its text (body).
	marks [][2]int
}

// marked is text in style with marks, from one rune up to another and in order,
// in mark, and whether it has any.
func marked(text []rune, marks [][2]int, style, mark lipgloss.Style) (out string, has bool) {
	var b strings.Builder
	at := 0
	for _, w := range marks {
		from, to := max(w[0], at), min(w[1], len(text))
		if from >= to {
			continue
		}
		b.WriteString(style.Render(string(text[at:from])) + mark.Render(string(text[from:to])))
		at, has = to, true
	}
	return b.String() + style.Render(string(text[at:])), has
}

// body is lines of one text, a span each in style, with the words to mark looked
// for in all of it: a path typed can be over a line's end.
func (l recordLook) body(lines []string, style lipgloss.Style) []span {
	out := make([]span, len(lines))
	var marks [][2]int
	if len(l.query) > 0 {
		marks = l.query.Marks(strings.Join(lines, "\n"))
	}
	start := 0
	for i, line := range lines {
		out[i] = span{text: line, style: style}
		end := start + utf8.RuneCountInString(line)
		for _, m := range marks {
			if m[0] < end && m[1] > start {
				out[i].marks = append(out[i].marks, [2]int{max(m[0], start) - start, min(m[1], end) - start})
			}
		}
		start = end + 1
	}
	return out
}

// painting is spans on their way to the lines they are broken into, with the
// words to mark in each.
type painting struct {
	look  recordLook
	spans []span
	runes [][]rune
	marks [][][2]int
	// span and at are how far the lines have come: rune at of runes[span].
	span, at int
}

func (l recordLook) paint(spans []span) *painting {
	p := &painting{look: l, spans: spans, runes: make([][]rune, len(spans)), marks: make([][][2]int, len(spans))}
	for i, s := range spans {
		p.runes[i] = []rune(s.text)
		if p.marks[i] = s.marks; s.marks == nil && len(l.query) > 0 {
			p.marks[i] = l.query.Marks(s.text)
		}
	}
	return p
}

// line is the next of the lines, which has the spans' runes in order but for
// spaces dropped where a line was broken.
func (p *painting) line(text string) recordRow {
	var row recordRow
	left := []rune(text)
	for len(left) > 0 && p.span < len(p.runes) {
		all := p.runes[p.span]
		for p.at < len(all) && all[p.at] != left[0] && unicode.IsSpace(all[p.at]) {
			p.at++
		}
		n := 0
		for n < len(left) && p.at+n < len(all) && left[n] == all[p.at+n] {
			n++
		}
		if n == 0 {
			if p.at < len(all) {
				break // not the text's own: a … where a rune is wider than the line
			}
			p.span, p.at = p.span+1, 0
			continue
		}
		var within [][2]int
		for _, m := range p.marks[p.span] {
			if m[1] > p.at && m[0] < p.at+n {
				within = append(within, [2]int{max(m[0]-p.at, 0), m[1] - p.at})
			}
		}
		drawn, has := marked(left[:n], within, p.spans[p.span].style, p.look.mark)
		row.text, row.marked = row.text+drawn, row.marked || has
		left, p.at = left[n:], p.at+n
	}
	if len(left) > 0 {
		row.text += p.last().Render(string(left))
	}
	return row
}

// ahead reports whether a word to mark is past what the lines have come to.
func (p *painting) ahead() bool {
	for i := p.span; i < len(p.marks); i++ {
		for _, m := range p.marks[i] {
			if i > p.span || m[1] > p.at {
				return true
			}
		}
	}
	return false
}

// last is the style of what the lines have come to.
func (p *painting) last() lipgloss.Style { return p.spans[min(p.span, len(p.spans)-1)].style }

func textOf(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.text)
	}
	return b.String()
}

// wrap is spans on lines of up to w cells.
func (l recordLook) wrap(w int, spans ...span) []recordRow {
	p := l.paint(spans)
	lines := strings.Split(ansi.Wrap(textOf(spans), w, ""), "\n")
	out := make([]recordRow, len(lines))
	for i, line := range lines {
		out[i] = p.line(ansi.Truncate(line, w, "…"))
	}
	return out
}

// cut is spans on one line of w cells, cut with a … where they are longer, and
// whether that hides a word to mark: the … is marked then.
func (l recordLook) cut(w int, spans ...span) (line []recordRow, hides bool) {
	whole := textOf(spans)
	text := ansi.Truncate(whole, w, "…")
	p := l.paint(spans)
	if text == whole {
		return []recordRow{p.line(text)}, false
	}
	row := p.line(strings.TrimSuffix(text, "…"))
	style := p.last()
	if hides = p.ahead(); hides {
		style, row.marked = l.mark, true
	}
	row.text += style.Render("…")
	return []recordRow{row}, hides
}
