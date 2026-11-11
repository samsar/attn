package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The command palette's matching: each typed word is found in an item's
// text (label, an agent's folder, an action's name) as a whole word, a word
// start, or its letters in order; or at the start of one of the item's
// synonyms (archive finds Done and Drop). An item ranks by your loosest
// word, so a query matched whole outranks one matched loosely.

// tier is how well a word or query matches an item; higher is better.
type tier int

const (
	unmatched tier = iota
	// looseMatch: the word's letters in order in the item's own words run
	// together ("tkrf" in "fix token refresh").
	looseMatch
	// prefixMatch: the start of one of the item's own words or synonyms.
	prefixMatch
	// wordMatch: one of the item's own words, whole.
	wordMatch
)

// haystack is what an item is matched against: its own words, its
// synonyms, and its own words run together for loose matches.
type haystack struct {
	words, synonyms []string
	run             string
}

// newHaystack builds the haystack of an item's own texts (label, an agent's
// folder…) and synonyms.
func newHaystack(texts []string, synonyms []string) haystack {
	var h haystack
	for _, t := range texts {
		h.words = append(h.words, matchWords(t)...)
	}
	h.run = strings.Join(h.words, "")
	for _, s := range synonyms {
		h.synonyms = append(h.synonyms, matchWords(s)...)
	}
	return h
}

// matchWords is text's words in lower case: runs of letters and digits, as
// a text field counts words, so "fix/token-refresh" is three.
func matchWords(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// match is how well the query words match h: the tier of the worst-matching
// word, unmatched if any word fails; and whether every word matched h's own
// words rather than its synonyms. No words match everything, whole.
func (h haystack) match(query []string) (tier, bool) {
	worst, own := wordMatch, true
	for _, w := range query {
		t, ownWord := h.matchWord(w)
		if t == unmatched {
			return unmatched, false
		}
		worst, own = min(worst, t), own && ownWord
	}
	return worst, own
}

// matchWord is how well one word matches h, and whether it matched h's own
// words. A synonym counts as a prefix at most, so an item named by the word
// ranks above one the word merely describes.
func (h haystack) matchWord(w string) (tier, bool) {
	best := unmatched
	for _, x := range h.words {
		if x == w {
			return wordMatch, true
		}
		if strings.HasPrefix(x, w) {
			best = prefixMatch
		}
	}
	if best == prefixMatch {
		return prefixMatch, true
	}
	for _, s := range h.synonyms {
		if strings.HasPrefix(s, w) {
			return prefixMatch, false
		}
	}
	if inOrder(w, h.run) {
		return looseMatch, true
	}
	return unmatched, false
}

// inOrder reports whether w's letters all appear in s, in order.
func inOrder(w, s string) bool {
	for _, r := range w {
		i := strings.IndexRune(s, r)
		if i < 0 {
			return false
		}
		s = s[i+utf8.RuneLen(r):]
	}
	return true
}
