// Package textutil makes strings from outside attn safe to store, log and
// draw.
package textutil

import (
	"strings"
	"unicode/utf8"
)

// Clean makes s safe to draw in a terminal, so it can't move the cursor,
// recolor the screen, write the clipboard or reorder surrounding text.
//
//   - Invalid UTF-8 becomes U+FFFD.
//   - Tab, CR, LF, U+2028 and U+2029 become a space, keeping s on one line.
//   - Other C0 controls, DEL, C1 controls, bidi controls (U+061C,
//     U+200E–U+200F, U+202A–U+202E, U+2066–U+2069) and the BOM (U+FEFF,
//     which some terminals draw as a gap) are removed. Without ESC or the
//     C1 CSI (U+009B), an escape sequence's parameters are inert text.
//   - The result is trimmed and, past maxRunes, cut to maxRunes-1 runes
//     plus "…". maxRunes <= 0 means no cap.
//
// Clean is idempotent. The result is a copy, so keeping it doesn't keep the
// text s was cut from.
func Clean(s string, maxRunes int) string {
	return strings.Clone(truncate(strings.TrimSpace(OneLine(s)), maxRunes))
}

// OneLine sanitizes s like Clean, but neither trims nor truncates it, for
// text fields where typed spaces must be kept. It returns s itself when there
// is nothing to change, so to keep the result of a part of a long text, use
// Clean or clone it.
func OneLine(s string) string {
	// Replace CR/LF explicitly first (zero-alloc when absent) so both runtime
	// callers and static log-injection analyzers see line breaks removed.
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	// Zero-allocation fast path for printable ASCII (the common case).
	i := 0
	for ; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f {
			break
		}
	}
	if i == len(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	b.WriteString(s[:i])
	for _, r := range s[i:] { // ranging over a string yields U+FFFD for each invalid byte
		switch {
		case lineBreak(r):
			b.WriteByte(' ')
		case forbidden(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// LogValue sanitizes s for structured logging by stripping CR/LF and control
// characters. Clean printable ASCII strings return without allocation.
func LogValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return OneLine(s)
}

// LogError returns err's message sanitized for structured logging, or "" for
// a nil error.
func LogError(err error) string {
	if err == nil {
		return ""
	}
	return LogValue(err.Error())
}

// LogSlice returns a copy of ss with each element sanitized for structured
// logging.
func LogSlice(ss []string) []string {
	if len(ss) == 0 {
		return nil
	}
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = LogValue(s)
	}
	return out
}

// lineBreak reports whether r ends a line.
func lineBreak(r rune) bool {
	switch r {
	case '\t', '\r', '\n', 0x2028, 0x2029:
		return true
	}
	return false
}

// forbidden reports whether r is a character Clean removes.
func forbidden(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x061c, r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0xfeff:
		return true
	}
	return false
}

func truncate(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes-1 {
			// Trimming the space a cut may leave before the ellipsis keeps Clean
			// idempotent.
			return strings.TrimSpace(s[:i]) + "…"
		}
		n++
	}
	return s
}
