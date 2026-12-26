// Package words is what attn takes a search's words to match in what was said:
// every word, in any order, each the start of a word there, case and accents
// ignored. The index's own tokenizer finds the messages; this says where the
// words are in one, and finds them in what the index doesn't hold, by the same
// rule.
package words

import (
	"iter"
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The line shown of a message found: up to lineRunes of it, beginning up to
// leadRunes before the words, so they show even where the line is cut.
const (
	lineRunes = 240
	leadRunes = 24
)

// Query is a search's words, the longest first, so that where one begins
// another the longer is marked. Each is its tokens: a path is several.
type Query [][]string

// Set is which words of a Query a text holds, a bit for each: memory.Words
// takes 16 at most.
type Set uint16

// Parse returns search's words; none where it holds no letter or digit.
func Parse(search string) Query {
	typed := memory.Words(search)
	q := make(Query, len(typed))
	for i, w := range typed {
		for start, end := next(w, 0); start < end; start, end = next(w, end) {
			q[i] = append(q[i], fold(w[start:end]))
		}
	}
	slices.SortStableFunc(q, func(a, b []string) int { return size(b) - size(a) })
	return q
}

func size(word []string) int {
	n := 0
	for _, t := range word {
		n += len(t)
	}
	return n
}

// All reports whether s is every word of q, which has one.
func (q Query) All(s Set) bool { return len(q) > 0 && bits.OnesCount16(uint16(s)) == len(q) }

// next is the first token of text from byte i on: a run of letters and digits,
// as the index's tokenizer reads a word (unicode61). It is empty at text's end.
func next(text string, i int) (start, end int) {
	for i < len(text) {
		r, n := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, n = utf8.DecodeRuneInString(text[i:])
		}
		if letterOrDigit(r) {
			break
		}
		i += n
	}
	start = i
	for i < len(text) {
		r, n := rune(text[i]), 1
		if r >= utf8.RuneSelf {
			r, n = utf8.DecodeRuneInString(text[i:])
		}
		if !letterOrDigit(r) && (r < utf8.RuneSelf || !unicode.IsMark(r)) {
			break
		}
		i += n
	}
	return start, i
}

func letterOrDigit(r rune) bool {
	if r < utf8.RuneSelf {
		return 'a' <= r|0x20 && r|0x20 <= 'z' || '0' <= r && r <= '9'
	}
	return unicode.IsLetter(r) || unicode.IsNumber(r)
}

// fold is token in lower case, without diacritics, as the index keeps it
// (remove_diacritics 2).
func fold(token string) string {
	if ascii(token) {
		return strings.ToLower(token)
	}
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(token))
}

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// begins reports whether token, folded, begins with want, or is it when whole.
// Most tokens are ASCII and none of a search's, so those are compared as they
// are, a transcript being tens of megabytes of them.
func begins(token, want string, whole bool) bool {
	if !ascii(token) {
		token = fold(token)
		return strings.HasPrefix(token, want) && (!whole || len(token) == len(want))
	}
	if len(token) < len(want) || whole && len(token) != len(want) {
		return false
	}
	for i := range len(want) {
		c := token[i]
		if 'A' <= c && c <= 'Z' {
			c |= 0x20
		}
		if c != want[i] {
			return false
		}
	}
	return true
}

// matchesAt reports whether word is at text's token from start to end: its
// tokens those in a row from there, the last as a prefix. to is where that ends.
func matchesAt(text string, start, end int, word []string) (to int, ok bool) {
	for i, want := range word {
		if i > 0 {
			start, end = next(text, end)
		}
		if start == end || !begins(text[start:end], want, i < len(word)-1) {
			return 0, false
		}
	}
	return end, len(word) > 0
}

// Held returns which of q's words text holds.
func (q Query) Held(text string) Set {
	var held Set
	for start, end := next(text, 0); start < end && !q.All(held); start, end = next(text, end) {
		for w, word := range q {
			if held&(1<<w) != 0 {
				continue
			}
			if _, ok := matchesAt(text, start, end, word); ok {
				held |= 1 << w
			}
		}
	}
	return held
}

// Shown returns which of q's words r shows: its text, or a tool call's name,
// input and the beginning of its output.
func (q Query) Shown(r model.Record) Set {
	if r.Tool == nil {
		return q.Held(r.Text)
	}
	held := q.Held(r.Tool.Name) | q.Held(r.Tool.Input)
	if r.Tool.Result != nil {
		held |= q.Held(strings.Join(r.Tool.Result.Head, "\n"))
	}
	return held
}

// mark is where a word is in a text, from one byte up to another, and which it
// is; start and end are the same in runes.
type mark struct{ from, to, start, end, word int }

// marks is where q's words are in text, in order of where they begin.
func (q Query) marks(text string) iter.Seq[mark] {
	return func(yield func(mark) bool) {
		at, n := 0, 0 // byte at is rune n
		for from, end := next(text, 0); from < end; from, end = next(text, end) {
			for w, word := range q {
				to, ok := matchesAt(text, from, end, word)
				if !ok {
					continue
				}
				n += utf8.RuneCountInString(text[at:from])
				at = from
				if !yield(mark{from: from, to: to, start: n, end: n + utf8.RuneCountInString(text[from:to]), word: w}) {
					return
				}
				break
			}
		}
	}
}

// Marks is where q's words are in text, each from one rune up to another, in
// order. One word of several tokens may lie over another's.
func (q Query) Marks(text string) [][2]int {
	out := [][2]int{}
	for m := range q.marks(text) {
		out = append(out, [2]int{m.start, m.end})
	}
	return out
}

// Line returns the line of text that holds the most of q's words, the first
// such, on one line, and where they are in it.
func (q Query) Line(text string) (line string, marks [][2]int) {
	at, s := -1, q.stretch(0)
	for m := range q.marks(text) {
		if at < 0 {
			at = m.from
		}
		if s.take(m); s.full() {
			break
		}
	}
	if s.close(); len(s.best) > 0 {
		at = s.best[0].from
	}
	from := 0
	if at >= 0 {
		from = startBefore(text, at)
	}
	to := runesOn(text, from, lineRunes)
	line = strings.Join(strings.Fields(textutil.OneLine(text[from:to])), " ")
	if from > 0 {
		line = "…" + line
	}
	if to < len(text) {
		line += "…"
	}
	return line, q.Marks(line)
}

// weights is how much each of q's words counts for a place that holds it: those
// of first, more than all the others together.
func (q Query) weights(first Set) []int {
	out := make([]int, len(q))
	for w := range out {
		out[w] = 1
		if first&(1<<w) != 0 {
			out[w] = len(q)
		}
	}
	return out
}

// stretch finds, of marks taken in order, those of a line's length whose words
// weigh the most, the first such. It holds no more than a line's at a time, as
// a text can be megabytes of one word.
type stretch struct {
	weights []int
	near    []mark // a line's length from the first on, as far as it has come
	held    []int  // how often near holds each word
	weight  int    // of the words near holds
	best    []mark
	most    int
}

// stretch looks for the words of first before the others.
func (q Query) stretch(first Set) *stretch {
	return &stretch{weights: q.weights(first), held: make([]int, len(q))}
}

func (s *stretch) take(m mark) {
	past := 0
	for ; past < len(s.near) && m.end-s.near[past].start > lineRunes-leadRunes; past++ {
		s.weigh(s.near[past:])
		if word := s.near[past].word; s.held[word] == 1 {
			s.weight -= s.weights[word]
		}
		s.held[s.near[past].word]--
	}
	s.near = slices.Delete(s.near, 0, past)
	if m.end-m.start > lineRunes-leadRunes {
		return // longer than a line by itself
	}
	s.near = append(s.near, m)
	if s.held[m.word]++; s.held[m.word] == 1 {
		s.weight += s.weights[m.word]
	}
}

func (s *stretch) weigh(marks []mark) {
	if s.weight > s.most {
		s.best, s.most = slices.Clone(marks), s.weight
	}
}

// close is once every mark is taken.
func (s *stretch) close() { s.weigh(s.near) }

// full reports whether no stretch can weigh more than the one found.
func (s *stretch) full() bool {
	every := 0
	for _, w := range s.weights {
		every += w
	}
	return s.most == every
}

// startBefore is where the line of a word at byte at begins: at its
// paragraph's start when near, else at a word's up to leadRunes before.
func startBefore(text string, at int) int {
	floor := at
	for n := 0; n < leadRunes && floor > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(text[:floor])
		floor -= size
	}
	if floor == 0 {
		return 0
	}
	from := at
	for i := at; i > floor; {
		r, size := utf8.DecodeLastRuneInString(text[:i])
		switch {
		case r == '\n':
			return i
		case unicode.IsSpace(r):
			from = i
		}
		i -= size
	}
	return from
}

// runesOn is the byte n runes on from byte from, or text's end.
func runesOn(text string, from, n int) int {
	for i := range text[from:] {
		if n == 0 {
			return from + i
		}
		n--
	}
	return len(text)
}
