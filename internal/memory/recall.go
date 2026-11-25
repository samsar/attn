package memory

import (
	"strings"
	"unicode"
)

// Bounds on a recall's words: enough for any question, few enough that a
// query stays cheap.
const (
	maxWords     = 16
	maxWordRunes = 64
)

// Words is q's words as a recall takes them: split at spaces, control
// characters dropped, each cut to 64 runes, a word holding no letter or
// digit left out, 16 at most. attn's other searches by words take a query
// the same way.
func Words(q string) []string {
	var words []string
	for w := range strings.FieldsSeq(q) {
		if len(words) == maxWords {
			break
		}
		w = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, w)
		if !strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
			continue
		}
		if r := []rune(w); len(r) > maxWordRunes {
			w = string(r[:maxWordRunes])
		}
		words = append(words, w)
	}
	return words
}

// Match is q as an FTS5 query attn writes itself: each of its Words
// quoted, its quotes doubled, matched as a prefix, every word required. No
// FTS5 syntax in q (quotes, *, NEAR, -, ^, a column's name) reaches SQLite
// as syntax: it is a word like any other, or, holding no letter or digit,
// none. "" when q has no word.
func Match(q string) string {
	words := Words(q)
	terms := make([]string, len(words))
	for i, w := range words {
		terms[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"*`
	}
	return strings.Join(terms, " ")
}
