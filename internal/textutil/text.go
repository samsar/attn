package textutil

import (
	"strings"
	"unicode/utf8"
)

const tabWidth = 4

// Text sanitizes s like Clean but keeps its lines, for prose such as a
// prompt or a tool's output. Escape sequences are removed whole (so no
// "[31m" is left), tabs become four spaces, CR LF and lone CR end a line,
// and trailing spaces and surrounding blank lines are dropped. Past
// maxRunes (a line break counts as one) the text is cut, at a line end
// when one is near, and cut reports it. maxRunes <= 0 means no cap.
//
// Text is idempotent.
func Text(s string, maxRunes int) (text string, cut bool) {
	s = strings.ReplaceAll(stripEscapes(s), "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == 0x2028 || r == 0x2029 {
			return '\n'
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(lineOf(l), " ")
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	text = strings.Join(lines, "\n")
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return text, false
	}
	return cutText(text, maxRunes), true
}

// lineOf sanitizes one line, expanding tabs.
func lineOf(l string) string {
	var b strings.Builder
	b.Grow(len(l))
	for _, r := range l {
		switch {
		case r == '\t':
			b.WriteString(strings.Repeat(" ", tabWidth))
		case forbidden(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// cutText cuts text to maxRunes runes ending in "…", at a line end within
// the last fifth when there is one.
func cutText(text string, maxRunes int) string {
	n, end := 0, len(text)
	for i := range text {
		if n == maxRunes-1 {
			end = i
			break
		}
		n++
	}
	keep := text[:end]
	if nl := strings.LastIndexByte(keep, '\n'); nl >= 0 && utf8.RuneCountInString(keep[nl:]) <= maxRunes/5 {
		keep = keep[:nl]
	}
	return strings.TrimRight(keep, " \n") + "…"
}

// stripEscapes removes escape sequences whole: CSI, the OSC, DCS, SOS, PM
// and APC strings (ended by BEL or ESC \), and any other ESC with the
// character after it.
func stripEscapes(s string) string {
	if !strings.ContainsAny(s, "\x1b\u009b\u009d") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == 0x1b && i+1 < len(s) && s[i+1] == '[':
			i = skipCSI(s, i+2)
		case r == 0x9b:
			i = skipCSI(s, i+size)
		case r == 0x1b && i+1 < len(s) && strings.IndexByte("]PX^_", s[i+1]) >= 0:
			i = skipString(s, i+2)
		case r == 0x9d:
			i = skipString(s, i+size)
		case r == 0x1b:
			i += size
			if i < len(s) {
				_, next := utf8.DecodeRuneInString(s[i:])
				i += next
			}
		default:
			b.WriteString(s[i : i+size])
			i += size
		}
	}
	return b.String()
}

// skipCSI returns the index just past the final byte (0x40–0x7E) of the
// CSI whose parameters start at i, or len(s).
func skipCSI(s string, i int) int {
	for ; i < len(s); i++ {
		if c := s[i]; c >= 0x40 && c <= 0x7e {
			return i + 1
		}
	}
	return i
}

// skipString returns the index just past the BEL or ESC \ ending the
// control string at i, or len(s).
func skipString(s string, i int) int {
	for ; i < len(s); i++ {
		switch {
		case s[i] == 0x07:
			return i + 1
		case s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\':
			return i + 2
		}
	}
	return i
}
