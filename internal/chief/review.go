package chief

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// What the chief learns from what you typed in all your sessions, and what it would
// add to your library from it.

const (
	// maxDraft is how long a draft for your library may be, in characters.
	maxDraft = 6000
	// maxTyped is how much of a prompt the chief reads, in characters.
	maxTyped = 500
	// repeatIn is in how many conversations words come back to count as repeated;
	// repeatsShown how many such the chief reads, each up to maxRepeated characters.
	repeatIn, repeatsShown, maxRepeated = 3, 12, 600
	// Words are near enough the same where the two have sameShare of all their words
	// in common. A sentence of fewer than fewWords says too little to count, and one
	// of more than manyWords is no sentence.
	sameShare           = 0.8
	fewWords, manyWords = 4, 60
	// maxSentences bounds the sentences compared, the newest.
	maxSentences = 8000
)

var (
	pasted = regexp.MustCompile(`(?s)<pasted_content\b.*?(?:</pasted_content[^>]*>|\z)`)
	fenced = regexp.MustCompile("(?s)```.*?(?:```|\\z)")
)

// Typed is a prompt of yours as the chief reads it: one line, cut, its secrets, and
// what you pasted in it, left out.
func Typed(text string) string {
	text = fenced.ReplaceAllString(pasted.ReplaceAllString(text, " [pasted text] "), " [code] ")
	text, _ = textutil.Text(agenttext.Visible(text), 0)
	text, _ = ScrubRead(text) // by its lines: a password's value ends with its own
	return clean(strings.Join(strings.Fields(text), " "), maxTyped)
}

// fromAgent begins what another agent sent a session, which its transcript may have as a
// prompt.
var fromAgent = regexp.MustCompile(`^\s*(?:<(?:teammate|cross-session|agent)-message\b|Another Claude session sent a message)`)

// FromAgent reports whether text, a prompt as a transcript has it, is another agent's.
func FromAgent(text string) bool { return fromAgent.MatchString(text) }

// Typing is one prompt of yours: in which conversation, in which folder, and when.
type Typing struct {
	Conversation string
	Folder       string
	At           time.Time
	Text         string
}

// sentence is a sentence or a line of yours, and its words.
type sentence struct {
	text  string
	words map[string]bool
	in    Typing
}

// said is a sentence you typed more than once: words, as first met, and every time.
type said struct {
	words map[string]bool
	times []sentence
}

// Repeats is what you typed in several conversations, sentences that came back
// together as one, those in the most conversations first. typed is newest first.
func Repeats(typed []Typing) []model.Repeated {
	var groups []*said
	having := map[string][]int{} // the groups that have a word
	n := 0
	for _, t := range typed {
		for _, s := range sentences(t) {
			if n++; n > maxSentences {
				return together(groups)
			}
			g := like(groups, having, s.words)
			if g == nil {
				g = &said{words: s.words}
				for w := range s.words {
					having[w] = append(having[w], len(groups))
				}
				groups = append(groups, g)
			}
			g.times = append(g.times, s)
		}
	}
	return together(groups)
}

// sentences are the sentences and lines of t, without what you pasted or quoted.
func sentences(t Typing) []sentence {
	var out []sentence
	for line := range strings.Lines(strings.ReplaceAll(passedOn.ReplaceAllString(t.Text, "\n"), notOwn, "\n")) {
		for _, text := range splitSentences(line) {
			words := map[string]bool{}
			for w := range strings.FieldsFuncSeq(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\'' }) {
				words[w] = true
			}
			if len(words) >= fewWords && len(words) <= manyWords {
				out = append(out, sentence{text: strings.TrimSpace(text), words: words, in: t})
			}
		}
	}
	return out
}

// splitSentences is line in its sentences, each with its mark.
func splitSentences(line string) []string {
	var out []string
	from := 0
	for i := range len(line) - 1 {
		if strings.IndexByte(".!?", line[i]) >= 0 && line[i+1] == ' ' {
			out = append(out, line[from:i+1])
			from = i + 1
		}
	}
	return append(out, line[from:])
}

// like is the group whose words are the nearest to words, and near enough; nil for
// none.
func like(groups []*said, having map[string][]int, words map[string]bool) *said {
	common := map[int]int{}
	for w := range words {
		for _, g := range having[w] {
			common[g]++
		}
	}
	var (
		best  *said
		share float64
	)
	for _, i := range slices.Sorted(maps.Keys(common)) {
		g := groups[i]
		if s := float64(common[i]) / float64(len(words)+len(g.words)-common[i]); s >= sameShare && s > share {
			best, share = g, s
		}
	}
	return best
}

// together is groups as the chief reads them: those in too few conversations left
// out, and those of the same conversations as one, as a prompt of several sentences is.
func together(groups []*said) []model.Repeated {
	type one struct {
		model.Repeated
		texts []sentence
	}
	var order []*one
	by := map[string]*one{}
	for _, g := range groups {
		convs, folders := map[string]bool{}, map[string]bool{}
		for _, s := range g.times {
			convs[s.in.Conversation] = true
			if s.in.Folder != "" {
				folders[s.in.Folder] = true
			}
		}
		if len(convs) < repeatIn {
			continue
		}
		last, first := g.times[0], g.times[len(g.times)-1] // the newest came first
		key := strings.Join(slices.Sorted(maps.Keys(convs)), "\x00")
		o := by[key]
		if o == nil {
			o = &one{}
			o.Conversations, o.Folders, o.First, o.Last = len(convs), slices.Sorted(maps.Keys(folders)), first.in.At, last.in.At
			by[key], order = o, append(order, o)
		}
		o.Times = max(o.Times, len(g.times))
		o.texts = append(o.texts, last)
	}
	slices.SortStableFunc(order, func(a, b *one) int {
		return cmp.Or(cmp.Compare(b.Conversations, a.Conversations), cmp.Compare(b.Times, a.Times))
	})
	out := make([]model.Repeated, 0, min(len(order), repeatsShown))
	for _, o := range order[:min(len(order), repeatsShown)] {
		// In the order you typed them, as steps are.
		slices.SortStableFunc(o.texts, func(a, b sentence) int { return a.in.At.Compare(b.in.At) })
		texts := make([]string, len(o.texts))
		for i, s := range o.texts {
			texts[i], _ = ScrubRead(clean(s.text, 0))
		}
		o.Text = clean(strings.Join(texts, " "), maxRepeated)
		out = append(out, o.Repeated)
	}
	return out
}

// Draft is d as attn takes it for your library: a rule or a workflow, its text
// markdown, its secrets left out.
func Draft(d model.LibraryDraft) (model.LibraryDraft, error) {
	switch {
	case d.Kind != model.LibraryRule && d.Kind != model.LibraryWorkflow:
		return d, fmt.Errorf("kind is %s or %s", model.LibraryRule, model.LibraryWorkflow)
	case !model.IsLibraryName(d.Name):
		return d, fmt.Errorf("name is %s, such as large-feature", model.LibraryNameRule)
	}
	text, _ := textutil.Text(agenttext.Visible(strings.ReplaceAll(d.Text, "\r\n", "\n")), 0)
	text, _ = Scrub(text)
	text = strings.TrimSpace(text)
	switch n := len([]rune(text)); {
	case text == "":
		return d, errors.New("text is required: the whole of it, in markdown, its title first as a heading")
	case n > maxDraft:
		return d, fmt.Errorf("text is %d characters, and a draft is %d at most", n, maxDraft)
	}
	d.Text = text + "\n"
	return d, nil
}
