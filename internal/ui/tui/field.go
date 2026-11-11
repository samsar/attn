package tui

import (
	"image/color"
	"strings"
	"unicode"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/clipperhouse/uax29/v2/graphemes"

	"github.com/samsar/attn/internal/textutil"
)

// A field is a one-line text input with the cursor anywhere in it, shared by
// the forms, the card editor and the searches. It stores text as grapheme
// clusters (what a key steps over and the screen draws in one or two cells)
// and takes the keys a macOS terminal sends to edit a line:
//
//   - ← → and ctrl+b ctrl+f move a character; home end and ctrl+a ctrl+e
//     go to either end;
//   - option+← option+→ move a word: iTerm2 and Ghostty send Esc b and
//     Esc f by default (alt+b, alt+f); terminals that send the modified
//     arrow give alt+left and alt+right; ctrl+← ctrl+→ too;
//   - backspace deletes back, delete (fn+delete) and ctrl+d forward;
//     option+backspace (alt+backspace) and ctrl+w the word back, alt+d
//     the word forward; ctrl+k to the end; ctrl+u clears it;
//   - any other key that types text inserts it at the cursor, as a paste
//     does.
//
// It stays one line: a typed or pasted line break becomes a space, and
// anything that would move the terminal's cursor or reorder text is dropped
// (textutil.OneLine). It holds up to limit runes, what the daemon keeps.
type field struct {
	text  []string // grapheme clusters
	pos   int      // the cursor: how many clusters precede it
	limit int      // in runes
}

// newField is a field holding text, truncated to limit, with the cursor at
// the end.
func newField(text string, limit int) field {
	f := field{limit: limit}
	f.insert(text)
	return f
}

func (f field) value() string { return strings.Join(f.text, "") }

func (f field) empty() bool { return len(f.text) == 0 }

// key edits the field by msg and reports whether the text changed (cursor
// moves don't count).
func (f *field) key(msg tea.KeyPressMsg) (changed bool) {
	was := f.value()
	switch msg.String() {
	case "left", "ctrl+b":
		f.pos = max(f.pos-1, 0)
	case "right", "ctrl+f":
		f.pos = min(f.pos+1, len(f.text))
	case "alt+left", "alt+b", "ctrl+left":
		f.pos = f.wordBefore()
	case "alt+right", "alt+f", "ctrl+right":
		f.pos = f.wordAfter()
	case "home", "ctrl+a":
		f.pos = 0
	case "end", "ctrl+e":
		f.pos = len(f.text)
	case "backspace", "ctrl+h":
		f.cut(max(f.pos-1, 0), f.pos)
	case "delete", "ctrl+d":
		f.cut(f.pos, min(f.pos+1, len(f.text)))
	case "alt+backspace", "ctrl+w":
		f.cut(f.wordBefore(), f.pos)
	case "alt+delete", "alt+d":
		f.cut(f.pos, f.wordAfter())
	case "ctrl+k":
		f.cut(f.pos, len(f.text))
	case "ctrl+u":
		f.cut(0, len(f.text))
	default:
		f.insert(msg.Text)
	}
	return f.value() != was
}

// paste inserts text at the cursor and reports whether the text changed.
func (f *field) paste(text string) (changed bool) {
	was := f.value()
	f.insert(text)
	return f.value() != was
}

// insert types s at the cursor on one line, as many whole clusters as the
// limit allows.
func (f *field) insert(s string) {
	room := f.limit - utf8.RuneCountInString(f.value())
	var typed strings.Builder
	for _, g := range segment(textutil.OneLine(s)) {
		n := utf8.RuneCountInString(g)
		if n > room {
			break
		}
		typed.WriteString(g)
		room -= n
	}
	if typed.Len() > 0 {
		f.set(strings.Join(f.text[:f.pos], "")+typed.String(), strings.Join(f.text[f.pos:], ""))
	}
}

// cut deletes clusters [from, to), leaving the cursor at from.
func (f *field) cut(from, to int) {
	if from < to {
		f.set(strings.Join(f.text[:from], ""), strings.Join(f.text[to:], ""))
	}
}

// set makes the text before + after, with the cursor between. The text is
// resegmented whole because clusters can join across the cursor (a
// combining mark, the halves of a flag); the cursor then goes after the
// joined cluster.
func (f *field) set(before, after string) {
	f.text = segment(before + after)
	f.pos = min(len(segment(before)), len(f.text))
}

func segment(s string) []string {
	var out []string
	for g := graphemes.FromString(s); g.Next(); {
		out = append(out, g.Value())
	}
	return out
}

// isWord reports whether a cluster belongs to a word: a letter or digit
// plus combining marks. Spaces and punctuation separate words, as
// option+arrows treat them in a macOS text field.
func isWord(g string) bool {
	r, _ := utf8.DecodeRuneInString(g)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// wordBefore is where the word before the cursor starts, skipping anything
// in between.
func (f field) wordBefore() int {
	i := f.pos
	for i > 0 && !isWord(f.text[i-1]) {
		i--
	}
	for i > 0 && isWord(f.text[i-1]) {
		i--
	}
	return i
}

// wordAfter is where the word after the cursor ends, skipping anything in
// between.
func (f field) wordAfter() int {
	i := f.pos
	for i < len(f.text) && !isWord(f.text[i]) {
		i++
	}
	for i < len(f.text) && isWord(f.text[i]) {
		i++
	}
	return i
}

// ── Drawing ─────────────────────────────────────────────────────────────

// The cursor is a block on its character, drawn in reverse like a
// terminal's own cursor, so moving it never shifts the text; after the last
// character it is a block on its own cell (endCursor, a no-break space, so
// wrapping never breaks at it).
const endCursor = "\u00a0"

// fieldStyle is how a field draws its text, its cursor, and the … for
// hidden text.
type fieldStyle struct{ text, cursor, more lipgloss.Style }

// fieldStyle is a field's style in the palette p, its text in col.
func (p palette) fieldStyle(col color.Color) fieldStyle {
	return fieldStyle{
		text:   lipgloss.NewStyle().Foreground(col),
		cursor: lipgloss.NewStyle().Foreground(p.ink).Background(p.accent),
		more:   lipgloss.NewStyle().Foreground(p.faint),
	}
}

// line is the field on one line of at most w cells, with its cursor. If too
// long, it shows the cursor with up to a third of the box after it and as
// much before as fits (from the start once that reaches it), with … where
// text is hidden.
func (f field) line(w int, st fieldStyle) string {
	start, end := f.window(w)
	var b strings.Builder
	if start > 0 {
		b.WriteString(st.more.Render("…"))
	}
	b.WriteString(st.styled(strings.Join(f.text[start:f.pos], "")))
	if f.pos < end {
		b.WriteString(st.cursor.Render(f.text[f.pos]))
		b.WriteString(st.styled(strings.Join(f.text[f.pos+1:end], "")))
	} else {
		b.WriteString(st.cursor.Render(endCursor))
	}
	if end < len(f.text) {
		b.WriteString(st.more.Render("…"))
	}
	return b.String()
}

// window is the clusters [start, end) line shows in w cells.
func (f field) window(w int) (start, end int) {
	n := len(f.text)
	sums := make([]int, n+1) // cells before each cluster
	for i, g := range f.text {
		sums[i+1] = sums[i] + ansi.StringWidth(g)
	}
	fits := func(s, e int) bool {
		used := sums[e] - sums[s]
		if e == f.pos {
			used++ // the cursor's own cell, after the text
		}
		if s > 0 {
			used++
		}
		if e < n {
			used++
		}
		return used <= w
	}
	if fits(0, n) {
		return 0, n
	}
	end = f.pos
	for end < n && sums[end+1]-sums[f.pos] <= w/3 && fits(f.pos, end+1) {
		end++
	}
	start = f.pos
	for start > 0 && fits(start-1, end) {
		start--
	}
	for start == 0 && end < n && fits(0, end+1) {
		end++
	}
	return start, end
}

// item is one or two cells of a wrapped field: a text cluster or the
// cursor; at is the cluster's index.
type item struct {
	s      string
	w, at  int
	cursor bool
}

// lines wraps the field to lines of at most w cells, at spaces when
// possible and inside words longer than a line, dropping the spaces broken
// at; it draws the cursor when cursor is set. at is the cursor's line,
// shown or not.
func (f field) lines(w int, st fieldStyle, cursor bool) (lines []string, at int) {
	items := make([]item, 0, len(f.text)+1)
	for i, g := range f.text {
		items = append(items, item{s: g, w: ansi.StringWidth(g), at: i, cursor: cursor && i == f.pos})
	}
	if cursor && f.pos == len(f.text) {
		items = append(items, item{s: endCursor, w: 1, at: f.pos, cursor: true})
	}
	wrapped := wrapItems(items, w)
	for i, l := range wrapped {
		for _, it := range l {
			if it.at <= f.pos {
				at = i
			}
		}
		lines = append(lines, renderItems(l, st))
	}
	return lines, at
}

// wrapItems breaks items into lines of at most w cells: after a space
// where a word doesn't fit, and inside words longer than a line. Spaces at
// breaks are dropped. There is always at least one line.
func wrapItems(items []item, w int) [][]item {
	var lines [][]item
	var line []item
	used := 0
	broke := false // the previous line broke for room: leading spaces here are dropped
	flush := func() {
		lines = append(lines, line)
		line, used, broke = nil, 0, true
	}
	for i := 0; i < len(items); {
		if items[i].s == " " {
			switch {
			case used == 0 && broke && !items[i].cursor:
			case used+1 <= w:
				line = append(line, items[i])
				used++
			default:
				flush()
				if items[i].cursor { // the cursor is on it: it starts the next line
					line = append(line, items[i])
					used, broke = 1, false
				}
			}
			i++
			continue
		}
		j, width := i, 0
		for j < len(items) && items[j].s != " " {
			width += items[j].w
			j++
		}
		if used > 0 && used+width > w {
			flush()
		}
		for _, it := range items[i:j] {
			if used > 0 && used+it.w > w {
				flush()
			}
			line = append(line, it)
			used += it.w
			broke = false
		}
		i = j
	}
	return append(lines, line)
}

// renderItems draws a line of items in st, text and cursor.
func renderItems(items []item, st fieldStyle) string {
	var out, run strings.Builder
	for _, it := range items {
		if !it.cursor {
			run.WriteString(it.s)
			continue
		}
		out.WriteString(st.styled(run.String()))
		out.WriteString(st.cursor.Render(it.s))
		run.Reset()
	}
	out.WriteString(st.styled(run.String()))
	return out.String()
}

// styled is text in st's text style, or "" for none.
func (st fieldStyle) styled(text string) string {
	if text == "" {
		return ""
	}
	return st.text.Render(text)
}
