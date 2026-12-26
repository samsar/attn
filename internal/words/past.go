package words

import (
	"strings"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
)

// aroundLines is how many lines of a passage come before those that hold the
// words, and how many after.
const aroundLines = 2

// Part is one text of a record, and what the record shows of it: the beginning
// of each of its first lines, a … where one is cut.
type Part struct {
	Text, Shown string
	// Input says it is what a tool was given.
	Input bool
}

// Past returns the lines around the place past what parts show that holds the
// most of q's words, the first such: those that nothing of the record shows
// count before the rest. It is nil where a place shown holds as many. shown is
// the words that the record shows.
func (q Query) Past(shown Set, parts ...Part) *model.Passage {
	missing := Set(1<<len(q)-1) &^ shown
	least := 0
	if missing != 0 {
		least = len(q) - 1 // no place without a missing word weighs more
	}
	past := make([]*stretch, len(parts))
	for i, p := range parts {
		seen := q.stretch(missing)
		past[i] = q.stretch(missing)
		if q.split(p, seen, past[i]); missing == 0 {
			least = max(least, seen.most)
		}
	}
	var out *model.Passage
	for i, p := range parts {
		if s := past[i]; s.most > least {
			out, least = p.around(s.best), s.most
		}
	}
	return out
}

// split has seen take where q's words are in p's text that it shows, and past
// where they are beyond that.
func (q Query) split(p Part, seen, past *stretch) {
	at := newPlace(p)
	for m := range q.marks(p.Text) {
		into, shown := past, at.line < len(at.shown)
		if !shown && past.full() {
			break // the rest is past what is shown too, and nothing weighs more
		}
		if shown && at.shows(m) {
			into = seen
		}
		if most := lineRunes - leadRunes; m.end-m.start > most { // a longer one (encoded data) by its beginning
			m.end, m.to = m.start+most, runesOn(p.Text, m.from, most)
		}
		into.take(m)
	}
	seen.close()
	past.close()
}

// place walks a part's text by line, beside what is shown of it: line begins at
// byte start, and at is how far its end has been looked for.
type place struct {
	text  string
	shown []string
	line  int
	start int
	at    int
}

func newPlace(p Part) *place {
	pl := &place{text: p.Text}
	if p.Shown != "" {
		pl.shown = strings.Split(p.Shown, "\n")
	}
	return pl
}

// shows reports whether what is shown holds m, a mark in bytes that begins no
// earlier than the last one asked for.
func (p *place) shows(m mark) bool {
	for {
		i := strings.IndexByte(p.text[p.at:m.from], '\n')
		if i < 0 {
			break
		}
		p.at += i + 1
		p.line, p.start = p.line+1, p.at
	}
	p.at = m.from
	for line, start := p.line, p.start; ; line++ {
		if line >= len(p.shown) || max(m.from, start)-start > len(p.shown[line]) {
			return false
		}
		piece, _, more := strings.Cut(p.text[start:m.to], "\n") // a word of several tokens can go over a line's end
		if !strings.HasPrefix(p.shown[line], piece) {
			return false
		}
		if !more {
			return true
		}
		start += len(piece) + 1
	}
}

// around is the passage of marks, a stretch of them.
func (p Part) around(marks []mark) *model.Passage {
	from, to := marks[0].from, 0
	var held Set
	for _, m := range marks {
		if word := Set(1) << m.word; held&word == 0 { // another of a word it has adds nothing
			held, to = held|word, max(to, m.to)
		}
	}
	shown := 0
	if p.Shown != "" {
		shown = strings.Count(p.Shown, "\n") + 1
	}
	begins := strings.Count(p.Text[:from], "\n") // the lines the stretch begins and ends at
	ends := begins + strings.Count(p.Text[from:to], "\n")
	i, start := begins, strings.LastIndexByte(p.Text[:from], '\n')+1 // line i starts at byte start
	for ; i > max(begins-aroundLines, shown); i-- {
		start = strings.LastIndexByte(p.Text[:start-1], '\n') + 1
	}
	out := &model.Passage{Input: p.Input, Line: i + 1, Of: strings.Count(p.Text, "\n") + 1}
	for ; i <= min(ends+aroundLines, out.Of-1); i++ {
		line, _, _ := strings.Cut(p.Text[start:], "\n")
		at := 0
		if i == begins {
			at = from - start
		}
		out.Lines = append(out.Lines, within(line, at))
		start += len(line) + 1
	}
	return out
}

// within is line, or of a longer one the lineRunes that hold a place's words,
// which begin at byte at. It is a copy, which doesn't keep the whole text.
func within(line string, at int) string {
	if utf8.RuneCountInString(line) <= lineRunes {
		return strings.Clone(line)
	}
	from := startBefore(line, at)
	to := runesOn(line, from, lineRunes)
	before, after := "", ""
	if from > 0 {
		before = "…"
	}
	if to < len(line) {
		after = "…"
	}
	return before + line[from:to] + after
}
