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

// Match is q as an FTS5 query attn writes itself: each word quoted, its
// quotes doubled, matched as a prefix, every word required. No FTS5 syntax
// in q (quotes, *, NEAR, -, ^, a column's name) reaches SQLite as syntax:
// it is a word like any other, or, holding no letter or digit, none. ""
// when q has no word.
func Match(q string) string {
	var terms []string
	for w := range strings.FieldsSeq(q) {
		if len(terms) == maxWords {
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
		terms = append(terms, `"`+strings.ReplaceAll(w, `"`, `""`)+`"*`)
	}
	return strings.Join(terms, " ")
}
