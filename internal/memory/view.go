package memory

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The wake view is a pure function of a log and its summaries: the same
// memory gives the same lines, so a desk's prompt stays the same for its
// whole conversation. It starts from the canonical cover, oldest broadest;
// summaries not merged yet are split at once, newest first, while the
// budget allows, the rest standing as one line each that says recall finds
// them; then merged ones are split, newest first, until the budget: the
// newest notes whole, older ones coarser.

// LineKind is what a view's line stands for.
type LineKind string

const (
	// KindNote is one note, whole.
	KindNote LineKind = "note"
	// KindSummary is a merged summary of its node's notes.
	KindSummary LineKind = "summary"
	// KindPending is notes with no merged line yet, or older than the view's
	// lines reach: recall finds them.
	KindPending LineKind = "pending"
)

// Line is one line of a view: what it stands for, the positions it covers,
// its notes' dates and, for a note, its source.
type Line struct {
	Kind   LineKind  `json:"kind"`
	Node   Node      `json:"node"`
	Lo     int       `json:"from_pos"`
	Hi     int       `json:"to_pos"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Source Source    `json:"source,omitempty"`
	Text   string    `json:"text"`
	// Older marks a pending line that stands for notes older than the view
	// had room for, rather than a summary not merged yet.
	Older bool `json:"older,omitempty"`
}

// item is a node a view is being built from, or with whole the range
// [lo, hi) that a too-small budget leaves as one line.
type item struct {
	node   Node
	lo, hi int
	whole  bool
}

// View is l's wake view in at most budget lines, oldest first.
func View(l Log, budget int) []Line {
	lines, _ := BuildView(len(l.Notes), budget,
		func(node Node) (Summary, error) { return l.Nodes[node], nil },
		func(positions []int) (map[int]Note, error) {
			out := make(map[int]Note, len(positions))
			for _, p := range positions {
				out[p] = l.Notes[p]
			}
			return out, nil
		},
	)
	return lines
}

// BuildView builds a wake view of n notes in at most budget lines without
// loading the whole log. fetchSummary is called at most once per distinct
// level>0 summary node inspected (at most ~2*budget nodes); fetchNotes is
// called once with the sorted unique note positions needed to render the final
// lines (at most 2*budget positions).
func BuildView(n, budget int, fetchSummary func(Node) (Summary, error), fetchNotes func([]int) (map[int]Note, error)) ([]Line, error) {
	if n <= 0 || budget <= 0 {
		return nil, nil
	}
	items := cover(n, budget)
	summaries := make(map[Node]Summary, min(budget*2, n))
	fetched := make(map[Node]bool, min(budget*2, n))
	getSummary := func(node Node) (Summary, error) {
		if fetched[node] {
			return summaries[node], nil
		}
		s, err := fetchSummary(node)
		if err != nil {
			return Summary{}, err
		}
		summaries[node], fetched[node] = s, true
		return s, nil
	}
	for len(items) < budget {
		i := -1
		for j, it := range slices.Backward(items) {
			if it.whole || it.node.Level == 0 {
				continue
			}
			s, err := getSummary(it.node)
			if err != nil {
				return nil, err
			}
			if !s.Merged {
				i = j
				break
			}
		}
		if i < 0 {
			i = newest(items, func(item) bool { return true })
		}
		if i < 0 {
			break
		}
		a, b := items[i].node.Children()
		items = append(items[:i], append([]item{{node: a}, {node: b}}, items[i+1:]...)...)
	}
	positions := make([]int, 0, len(items)*2)
	for _, it := range items {
		lo, hi := it.lo, it.hi
		if !it.whole {
			lo, hi = it.node.Span()
		}
		positions = append(positions, lo)
		if hi-1 != lo {
			positions = append(positions, hi-1)
		}
		if !it.whole && it.node.Level > 0 {
			if _, err := getSummary(it.node); err != nil {
				return nil, err
			}
		}
	}
	slices.Sort(positions)
	positions = slices.Compact(positions)
	notes, err := fetchNotes(positions)
	if err != nil {
		return nil, err
	}
	out := make([]Line, 0, len(items))
	for _, it := range items {
		out = append(out, renderItem(it, notes, summaries))
	}
	return out, nil
}

// PredictNodes returns the level>0 summary nodes inspected when building a
// wake view of n notes with budget lines assuming summaries are merged.
// Callers can prefetch these nodes in a single batch query and fall back to
// point lookups only when an unmerged summary triggers a different split.
func PredictNodes(n, budget int) []Node {
	if n <= 0 || budget <= 0 {
		return nil
	}
	items := cover(n, budget)
	seen := make(map[Node]bool, min(budget*2, n))
	out := make([]Node, 0, min(budget*2, n))
	add := func(node Node) {
		if node.Level > 0 && !seen[node] {
			seen[node] = true
			out = append(out, node)
		}
	}
	for _, it := range items {
		if !it.whole {
			add(it.node)
		}
	}
	for len(items) < budget {
		i := newest(items, func(item) bool { return true })
		if i < 0 {
			break
		}
		a, b := items[i].node.Children()
		add(a)
		add(b)
		items = append(items[:i], append([]item{{node: a}, {node: b}}, items[i+1:]...)...)
	}
	return out
}

// LineFrom builds node's line from its boundary notes and summary without
// requiring the full Log.
func LineFrom(node Node, first, last Note, sum Summary) Line {
	lo, hi := node.Span()
	ln := Line{Node: node, Lo: lo, Hi: hi, From: first.At, To: last.At}
	switch {
	case node.Level == 0:
		ln.Kind, ln.Source, ln.Text = KindNote, first.Source, first.Text
		if first.Forgotten {
			ln.Text = Forgotten
		}
	case sum.Merged:
		ln.Kind, ln.Text = KindSummary, sum.Text
	default:
		ln.Kind = KindPending
	}
	return ln
}

func renderItem(it item, notes map[int]Note, summaries map[Node]Summary) Line {
	if it.whole {
		return Line{Kind: KindPending, Older: true, Lo: it.lo, Hi: it.hi, From: notes[it.lo].At, To: notes[it.hi-1].At}
	}
	lo, hi := it.node.Span()
	return LineFrom(it.node, notes[lo], notes[hi-1], summaries[it.node])
}

// cover is the canonical cover of n notes, its oldest nodes made one line
// where it holds more than budget.
func cover(n, budget int) []item {
	nodes := Cover(n)
	if len(nodes) <= budget {
		items := make([]item, 0, len(nodes))
		for _, node := range nodes {
			items = append(items, item{node: node})
		}
		return items
	}
	keep := nodes[len(nodes)-(budget-1):]
	hi := n
	if len(keep) > 0 {
		hi, _ = keep[0].Span()
	}
	items := []item{{lo: 0, hi: hi, whole: true}}
	for _, node := range keep {
		items = append(items, item{node: node})
	}
	return items
}

// newest returns the index of the newest splittable item that ok accepts,
// or -1.
func newest(items []item, ok func(item) bool) int {
	for i, it := range slices.Backward(items) {
		if !it.whole && it.node.Level > 0 && ok(it) {
			return i
		}
	}
	return -1
}

// LineOf is node's line in l, which must cover it: the note whole, its
// summary, or pending.
func (l Log) LineOf(node Node) Line { return l.line(item{node: node}) }

// line renders it as a line of l.
func (l Log) line(it item) Line {
	lo, hi := it.lo, it.hi
	if !it.whole {
		lo, hi = it.node.Span()
	}
	ln := Line{Node: it.node, Lo: lo, Hi: hi, From: l.Notes[lo].At, To: l.Notes[hi-1].At}
	switch {
	case it.whole:
		ln.Kind, ln.Older, ln.Node = KindPending, true, Node{}
	case it.node.Level == 0:
		note := l.Notes[lo]
		ln.Kind, ln.Source, ln.Text = KindNote, note.Source, note.Text
		if note.Forgotten {
			ln.Text = Forgotten
		}
	case l.merged(it.node):
		ln.Kind, ln.Text = KindSummary, l.Nodes[it.node].Text
	default:
		ln.Kind = KindPending
	}
	return ln
}

// Render is ln as the desk reads it, its place first, e.g. "you #12 ·
// 2026-10-21 · chief · …" or "you 3:0 · 2026-10-01 to 2026-10-20 · …".
func (ln Line) Render(scope Scope) string {
	label := scope.Label()
	switch ln.Kind {
	case KindNote:
		return fmt.Sprintf("%s %s · %s · %s · %s", label, ln.Node, dates(ln.From, ln.To), ln.Source, ln.Text)
	case KindSummary:
		return fmt.Sprintf("%s %s · %s · %s", label, ln.Node, dates(ln.From, ln.To), ln.Text)
	case KindPending:
	}
	why := "not summarized yet: memory_recall finds them"
	if ln.Older {
		why = "older than this view reaches: memory_recall finds them"
	}
	return fmt.Sprintf("%s notes %d–%d · %s · %s", label, ln.Lo, ln.Hi-1, dates(ln.From, ln.To), why)
}

// Label is how a view's line names the scope: you, or project:<folder>.
func (s Scope) Label() string { return string(s) }

// dates is a line's days: one, or the first to the last.
func dates(from, to time.Time) string {
	a, b := from.Format(time.DateOnly), to.Format(time.DateOnly)
	if a == b {
		return a
	}
	return a + " to " + b
}

// RenderAll is lines as the desk reads them, a line each.
func RenderAll(scope Scope, lines []Line) string {
	var b strings.Builder
	for _, ln := range lines {
		b.WriteString(ln.Render(scope))
		b.WriteByte('\n')
	}
	return b.String()
}

// Split is how a view of budget lines divides between two scopes of na and
// nb notes: half each, a scope that needs fewer (one line a note at most)
// leaving the rest to the other.
func Split(budget, na, nb int) (a, b int) {
	a = min(na, budget-budget/2)
	b = min(nb, budget-a)
	a = min(na, budget-b)
	return a, b
}
