package harness

import (
	"bytes"
	"slices"
	"strings"
	"time"

	"encoding/json/jsontext"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/words"
)

const (
	// SearchTime is how long one search of a transcript goes on before it answers
	// with what it has: the API client gives up on an answer that takes 10 s to
	// begin.
	SearchTime = 4 * time.Second
	// matchBytes caps the text of the passages a search answers with, well under
	// the 4 MiB the API client reads.
	matchBytes = 512 << 10
)

// Matcher gathers the records of a transcript that hold every word searched
// for, as a harness reads them, oldest first.
type Matcher struct {
	query   words.Query
	by      time.Time
	matches []model.Match
	total   int
	inTools int
	bytes   int // the passages' text
}

// NewMatcher begins a search for search's words that has limit to answer in.
func NewMatcher(search string, limit time.Duration) *Matcher {
	return &Matcher{query: words.Parse(search), by: time.Now().Add(limit)}
}

// Late reports whether the search has gone on for as long as it may.
func (m *Matcher) Late() bool { return !time.Now().Before(m.by) }

// Look adds r, as the transcript shows it, if it holds every word. parts are the
// texts it shows the beginnings of, whole.
func (m *Matcher) Look(r model.Record, parts ...words.Part) {
	shows := m.query.Shown(r)
	held := shows
	for _, p := range parts {
		if m.query.All(held) {
			break
		}
		held |= m.query.Held(p.Text)
	}
	if !m.query.All(held) {
		return
	}
	match := model.Match{Record: r.ID, Tool: r.Tool != nil, Past: m.query.Past(shows, parts...)}
	m.total++
	if match.Tool {
		m.inTools++
	}
	m.bytes += size(match)
	m.matches = append(m.matches, match)
	drop := 0
	for ; len(m.matches)-drop > model.MaxMatches || m.bytes > matchBytes; drop++ {
		m.bytes -= size(m.matches[drop])
	}
	m.matches = m.matches[drop:]
}

func size(m model.Match) int {
	n := 0
	if m.Past != nil {
		for _, l := range m.Past.Lines {
			n += len(l)
		}
	}
	return n
}

// Into sets what was found in out.
func (m *Matcher) Into(out *model.Matches) {
	out.Matches, out.Total, out.InTools = append([]model.Match{}, m.matches...), m.total, m.inTools
}

// InputPart is what a tool was given, for a search: line, the text its call
// shows, whole, then every other text in input, a JSON object, but its own
// fields named fields, which line is from. shown is what the call shows of line.
func InputPart(input []byte, fields []string, line, shown string) words.Part {
	var texts []string
	if line != "" {
		texts = append(texts, line)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(input))
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			break // its end, or as far as it can be read
		}
		if in, n := dec.StackIndex(dec.StackDepth()); tok.Kind() != '"' || in == '{' && n%2 == 1 { // odd after a field's name
			continue
		}
		if name, ok := strings.CutPrefix(string(dec.StackPointer()), "/"); ok && slices.Contains(fields, name) {
			continue
		}
		if text, _ := textutil.Text(tok.String(), 0); text != "" {
			texts = append(texts, text)
		}
	}
	return words.Part{Text: strings.Join(texts, "\n"), Shown: shown, Input: true}
}

// Unquoted is what a call shows of a text it has quoted after its field's name,
// name="text", in the text's own characters. It ends at an escape of anything
// but a quote or a backslash: the word after such a one can't be told from the
// escape's letter where it shows (\nword).
func Unquoted(name, shown string) string {
	shown = strings.TrimPrefix(shown, name+`="`)
	var b strings.Builder
	for i := 0; i < len(shown) && shown[i] != '"'; i++ {
		if shown[i] == '\\' {
			if i++; i == len(shown) || shown[i] != '"' && shown[i] != '\\' {
				break
			}
		}
		b.WriteByte(shown[i])
	}
	return strings.TrimSpace(b.String())
}
