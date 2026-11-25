package docs

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/samsar/attn/internal/memory"
)

// A search takes a query as a recall of the chief's memory takes one, and
// splits each word as SQLite's unicode61 tokenizer splits text, into runs
// of letters and digits, case-folded. A section holds a word when one of
// its words starts with it. It reads every section in memory, which a
// build's few hundred kilobytes make a matter of microseconds.

// Bounds on a search's answer.
const (
	// MaxHits bounds the sections a search answers.
	MaxHits = 8
	// maxLines bounds a hit's lines, and maxLineRunes each line.
	maxLines     = 3
	maxLineRunes = 240
	// lineLead is how much of a cut line comes before its first hit.
	lineLead = 40
	// maxHits bounds how much one word's hits in a section's text count.
	maxHits = 5
	// headingWeight is what a word in a section's heading path counts.
	headingWeight = 3
)

// ErrNoWords means a query holds no word to search for.
var ErrNoWords = errors.New("holds no word to search for")

// stopWords are words a question holds that say nothing of where to look,
// dropped unless they are all it holds. attn is among them: every page is
// about it.
var stopWords = map[string]bool{
	"a": true, "an": true, "and": true, "are": true, "aren": true, "as": true, "at": true, "attn": true, "be": true, "by": true,
	"can": true, "could": true, "couldn": true, "did": true, "didn": true, "do": true, "does": true, "doesn": true, "don": true,
	"for": true, "from": true, "get": true, "has": true, "hasn": true, "have": true, "haven": true, "how": true,
	"i": true, "if": true, "in": true, "is": true, "isn": true,
	"it": true, "its": true, "me": true, "my": true, "not": true, "of": true, "on": true, "or": true, "should": true,
	"so": true, "that": true, "the": true, "this": true, "to": true, "was": true, "wasn": true, "what": true, "when": true,
	"where": true, "which": true, "who": true, "why": true, "will": true, "with": true, "won": true, "would": true,
	"you": true, "your": true,
}

// Words is s split as SQLite's unicode61 tokenizer splits text: runs of
// letters and digits, case-folded.
func Words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// Query is q's words as a search takes them: a recall's words, each split
// as Words splits text, without repeats, one-letter words and stop words
// unless that leaves none.
func Query(q string) []string {
	var all []string
	for _, w := range memory.Words(q) {
		for _, t := range Words(w) {
			if !slices.Contains(all, t) {
				all = append(all, t)
			}
		}
	}
	kept := slices.DeleteFunc(slices.Clone(all), func(t string) bool { return utf8.RuneCountInString(t) < 2 || stopWords[t] })
	if len(kept) == 0 {
		return all
	}
	return kept
}

// Hit is a section a search found, the words it doesn't hold, and up to
// three of its lines holding the most of them, each cut to 240 runes
// around its first.
type Hit struct {
	Section *Section
	Missing []string
	Lines   []string
}

// Found is what a search found: the words it took, whether a section holds
// every one, up to MaxHits sections, and how many more it matched.
type Found struct {
	Words []string
	Every bool
	Hits  []Hit
	More  int
}

// Search finds the sections holding words, of page alone unless "": those
// holding every word first, then those holding the most. Among those
// holding as many, each word in a section's heading path counts 3, and
// each of its hits in the text 1, 5 at most; ties go to the pages' and the
// sections' order.
func (x *Index) Search(q, page string) (Found, error) {
	words := Query(q)
	if len(words) == 0 {
		return Found{}, fmt.Errorf("%q %w", q, ErrNoWords)
	}
	if page != "" {
		if _, ok := x.Page(page); !ok {
			return Found{}, fmt.Errorf("attn's docs have no page %q: they are %s", page, strings.Join(Names, ", "))
		}
	}
	type scored struct {
		s            *Section
		held, weight int
	}
	var found []scored
	most := 0
	for _, p := range x.Pages {
		if page != "" && p.Name != page {
			continue
		}
		for _, s := range p.Sections {
			held, weight := s.score(words)
			if held > 0 {
				found = append(found, scored{s, held, weight})
				most = max(most, held)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b scored) int { return cmp.Or(cmp.Compare(b.held, a.held), cmp.Compare(b.weight, a.weight)) })
	out := Found{Words: words, Every: most == len(words), More: max(0, len(found)-MaxHits)}
	for _, f := range found[:min(len(found), MaxHits)] {
		out.Hits = append(out.Hits, Hit{Section: f.s, Missing: f.s.missing(words), Lines: f.s.linesHolding(words)})
	}
	return out, nil
}

// score is how many of words s holds, and their weight.
func (s *Section) score(words []string) (held, weight int) {
	for _, w := range words {
		inHeading := holds(s.heading, w)
		hits := min(count(s.words, w), maxHits)
		if inHeading {
			weight += headingWeight
		}
		if inHeading || hits > 0 {
			held++
			weight += hits
		}
	}
	return held, weight
}

// missing is the words s doesn't hold.
func (s *Section) missing(words []string) []string {
	var out []string
	for _, w := range words {
		if !holds(s.heading, w) && !holds(s.words, w) {
			out = append(out, w)
		}
	}
	return out
}

// linesHolding is up to maxLines of s's lines holding the most of words,
// in the order s has them, each cut around its first.
func (s *Section) linesHolding(words []string) []string {
	type line struct{ i, held int }
	var lines []line
	for i, l := range s.lines {
		have := Words(l)
		held := 0
		for _, w := range words {
			if holds(have, w) {
				held++
			}
		}
		if held > 0 {
			lines = append(lines, line{i, held})
		}
	}
	slices.SortStableFunc(lines, func(a, b line) int { return cmp.Compare(b.held, a.held) })
	lines = lines[:min(len(lines), maxLines)]
	slices.SortFunc(lines, func(a, b line) int { return cmp.Compare(a.i, b.i) })
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, excerpt(s.lines[l.i], words))
	}
	return out
}

// excerpt is line cut to maxLineRunes around the first of words it holds,
// a cut end marked with …; a line that fits, a table row among them,
// whole.
func excerpt(line string, words []string) string {
	r := []rune(line)
	if len(r) <= maxLineRunes {
		return line
	}
	start := max(0, firstHit(r, words)-lineLead)
	end := min(len(r), start+maxLineRunes-2)
	start = max(0, end-(maxLineRunes-2))
	out := string(r[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(r) {
		out += "…"
	}
	return out
}

// firstHit is the rune at which the first word of r that starts with one
// of words begins; 0 for none.
func firstHit(r []rune, words []string) int {
	word := func(c rune) bool { return unicode.IsLetter(c) || unicode.IsNumber(c) }
	for i := 0; i < len(r); i++ {
		if !word(r[i]) || (i > 0 && word(r[i-1])) {
			continue
		}
		j := i
		for j < len(r) && word(r[j]) {
			j++
		}
		w := strings.ToLower(string(r[i:j]))
		if slices.ContainsFunc(words, func(q string) bool { return strings.HasPrefix(w, q) }) {
			return i
		}
		i = j
	}
	return 0
}

// holds reports whether one of have starts with w.
func holds(have []string, w string) bool {
	return slices.ContainsFunc(have, func(h string) bool { return strings.HasPrefix(h, w) })
}

// count is how many of have start with w.
func count(have []string, w string) int {
	n := 0
	for _, h := range have {
		if strings.HasPrefix(h, w) {
			n++
		}
	}
	return n
}
