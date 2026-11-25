package memory

import (
	"fmt"
	"math/bits"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestDueAsEachBlockCompletes holds the counter: appending the note at n
// makes due exactly the nodes whose blocks it completes, each once.
func TestDueAsEachBlockCompletes(t *testing.T) {
	seen := map[Node]int{}
	for pos := range 1024 {
		for _, node := range Due(pos) {
			if _, hi := node.Span(); hi != pos+1 {
				t.Fatalf("note %d made %v due, which ends at %d", pos, node, hi)
			}
			if prev, ok := seen[node]; ok {
				t.Fatalf("%v came due at notes %d and %d", node, prev, pos)
			}
			seen[node] = pos
		}
	}
	for k := 1; k <= 10; k++ {
		for i := range 1024 >> k {
			node := Node{Level: k, Idx: i}
			if _, ok := seen[node]; !ok {
				t.Errorf("%v never came due in 1024 notes", node)
			}
		}
	}
	for pos, want := range map[int][]Node{
		0: nil,
		1: {{1, 0}},
		3: {{1, 1}, {2, 0}},
		7: {{1, 3}, {2, 1}, {3, 0}},
		9: {{1, 4}},
	} {
		if got := Due(pos); !reflect.DeepEqual(got, want) {
			t.Errorf("Due(%d) = %v, want %v", pos, got, want)
		}
	}
}

// TestCoverIsTheBinaryDigits holds the cover to n's digits, oldest
// broadest, covering [0, n) once.
func TestCoverIsTheBinaryDigits(t *testing.T) {
	for n := range 2049 {
		c := Cover(n)
		if len(c) != bits.OnesCount(uint(n)) {
			t.Fatalf("Cover(%d) has %d nodes, want %d", n, len(c), bits.OnesCount(uint(n)))
		}
		at := 0
		for i, node := range c {
			lo, hi := node.Span()
			if lo != at {
				t.Fatalf("Cover(%d)[%d] = %v starts at %d, want %d", n, i, node, lo, at)
			}
			if i > 0 && node.Level >= c[i-1].Level {
				t.Fatalf("Cover(%d) isn't broadest first: %v", n, c)
			}
			at = hi
		}
		if at != n {
			t.Fatalf("Cover(%d) ends at %d", n, at)
		}
	}
}

func TestAbove(t *testing.T) {
	for _, tc := range []struct {
		pos, n int
		want   []Node
	}{
		{0, 1, nil},
		{0, 2, []Node{{1, 0}}},
		{5, 8, []Node{{1, 2}, {2, 1}, {3, 0}}},
		{5, 7, []Node{{1, 2}}},
		{12, 13, nil},
	} {
		if got := Above(tc.pos, tc.n); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Above(%d, %d) = %v, want %v", tc.pos, tc.n, got, tc.want)
		}
	}
}

// day is when the note at pos was written in the tests' logs: a day each.
func day(pos int) time.Time { return time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC).AddDate(0, 0, pos) }

// logOf is a log of n notes with every summary over them merged, as
// "s<level>:<idx>".
func logOf(n int) Log {
	l := Log{Scope: You, Nodes: map[Node]Summary{}}
	for pos := range n {
		l.Notes = append(l.Notes, Note{Pos: pos, At: day(pos), Source: SourceChief, Text: fmt.Sprintf("n%d", pos)})
		for _, node := range Due(pos) {
			l.Nodes[node] = Summary{Text: "s" + node.String(), Merged: true}
		}
	}
	return l
}

func places(lines []Line) []string {
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		if ln.Kind == KindPending {
			out = append(out, fmt.Sprintf("pending %d-%d", ln.Lo, ln.Hi-1))
			continue
		}
		out = append(out, ln.Node.String())
	}
	return out
}

// TestViewOfThirteen is the design's example: 13 notes at 6 lines are
// (3, 0) and notes 8 to 12.
func TestViewOfThirteen(t *testing.T) {
	got := places(View(logOf(13), 6))
	want := []string{"3:0", "#8", "#9", "#10", "#11", "#12"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("View(13, 6) = %v, want %v", got, want)
	}
	if got := places(View(logOf(13), 3)); !reflect.DeepEqual(got, []string{"3:0", "2:2", "#12"}) {
		t.Errorf("View(13, 3) = %v, want the cover", got)
	}
}

// TestViewSplitsWhatIsntMergedFirst splits a summary not merged yet before
// any merged one, and leaves one past the budget a pending line.
func TestViewSplitsWhatIsntMergedFirst(t *testing.T) {
	l := logOf(13)
	l.Nodes[Node{3, 0}] = Summary{}
	if got, want := places(View(l, 6)), []string{"2:0", "2:1", "1:4", "#10", "#11", "#12"}; !reflect.DeepEqual(got, want) {
		t.Errorf("View with (3,0) due = %v, want it split first: %v", got, want)
	}
	l.Nodes[Node{2, 0}], l.Nodes[Node{1, 0}], l.Nodes[Node{1, 1}] = Summary{}, Summary{}, Summary{}
	got := View(l, 4)
	if want := []string{"pending 0-3", "2:1", "2:2", "#12"}; !reflect.DeepEqual(places(got), want) {
		t.Errorf("View(4) = %v, want %v", places(got), want)
	}
	if r := got[0].Render(You); r != "you notes 0–3 · 2026-10-01 to 2026-10-04 · not summarized yet: memory_recall finds them" {
		t.Errorf("a pending line renders %q", r)
	}
}

// TestViewTooSmallForTheCover makes the oldest of a cover past the budget
// one line.
func TestViewTooSmallForTheCover(t *testing.T) {
	for budget, want := range map[int][]string{
		1: {"pending 0-12"},
		2: {"pending 0-11", "#12"},
	} {
		if got := places(View(logOf(13), budget)); !reflect.DeepEqual(got, want) {
			t.Errorf("View(13, %d) = %v, want %v", budget, got, want)
		}
	}
}

func TestViewRenders(t *testing.T) {
	l := logOf(3)
	l.Notes[1].Forgotten, l.Notes[1].Text = true, ""
	got := RenderAll(Project("/src/attn"), View(l, 3))
	want := strings.Join([]string{
		"project:/src/attn #0 · 2026-10-01 · chief · n0",
		"project:/src/attn #1 · 2026-10-02 · chief · (forgotten)",
		"project:/src/attn #2 · 2026-10-03 · chief · n2",
	}, "\n") + "\n"
	if got != want {
		t.Errorf("rendered\n%s\nwant\n%s", got, want)
	}
	if got := View(logOf(4), 1)[0].Render(You); got != "you 2:0 · 2026-10-01 to 2026-10-04 · s2:0" {
		t.Errorf("a summary renders %q", got)
	}
}

func TestViewIsTheSameEachTime(t *testing.T) {
	l := logOf(1000)
	for _, node := range []Node{{3, 100}, {1, 498}, {5, 2}} {
		l.Nodes[node] = Summary{}
	}
	a, b := RenderAll(You, View(l, Lines)), RenderAll(You, View(l, Lines))
	if a != b {
		t.Error("one log gave two views")
	}
}

func TestUpto(t *testing.T) {
	l := logOf(13)
	if got := places(View(l.Upto(8), 1)); !reflect.DeepEqual(got, []string{"3:0"}) {
		t.Errorf("a view of the first 8 = %v", got)
	}
	if n := len(l.Upto(20).Notes); n != 13 {
		t.Errorf("Upto past the log kept %d notes", n)
	}
}

func TestSplit(t *testing.T) {
	for _, tc := range []struct{ budget, na, nb, a, b int }{
		{96, 500, 500, 48, 48},
		{96, 10, 500, 10, 86},
		{96, 500, 10, 86, 10},
		{96, 3, 4, 3, 4},
		{1, 5, 5, 1, 0},
	} {
		if a, b := Split(tc.budget, tc.na, tc.nb); a != tc.a || b != tc.b {
			t.Errorf("Split(%d, %d, %d) = %d, %d, want %d, %d", tc.budget, tc.na, tc.nb, a, b, tc.a, tc.b)
		}
	}
}

func TestCut(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes
	got := Cut(long, MaxText)
	if len(got) > MaxText || !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "éé") {
		t.Errorf("Cut gave %d bytes: %q", len(got), got)
	}
	if Cut("short", MaxText) != "short" {
		t.Error("Cut changed a short line")
	}
}

func TestScope(t *testing.T) {
	for in, want := range map[string]string{"you": "you", "project:/src/attn": "project", "agent:a-1": "agent"} {
		s, err := ParseScope(in)
		if err != nil || s.Kind() != want {
			t.Errorf("ParseScope(%q) = %q (%s), %v", in, s, s.Kind(), err)
		}
	}
	for _, in := range []string{"", "me", "project:", "project:src", "agent:"} {
		if _, err := ParseScope(in); err == nil {
			t.Errorf("ParseScope(%q) took it", in)
		}
	}
	if Project("/x").Folder() != "/x" || You.Folder() != "" {
		t.Error("Folder")
	}
}

func TestMatch(t *testing.T) {
	for q, want := range map[string]string{
		"":                       "",
		"deploy":                 `"deploy"*`,
		`say "hi" NEAR(a b)`:     `"say"* """hi"""* "NEAR(a"* "b)"*`,
		"- ^ * :":                "",
		"title:secret -foo ^bar": `"title:secret"* "-foo"* "^bar"*`,
		"a\x00b":                 `"ab"*`,
	} {
		if got := Match(q); got != want {
			t.Errorf("Match(%q) = %s, want %s", q, got, want)
		}
	}
	if got := strings.Count(Match(strings.Repeat("w ", 40)), `"*`); got != maxWords {
		t.Errorf("Match kept %d words", got)
	}
}

// Words are the words Match quotes, one for one, so every search by words
// takes a query as recall does.
func TestWordsAgreeWithMatch(t *testing.T) {
	for _, q := range []string{"", "deploy", `say "hi" NEAR(a b)`, "- ^ * :", "a\x00b", strings.Repeat("w ", 40), strings.Repeat("é", 70) + " x"} {
		words := Words(q)
		quoted := make([]string, len(words))
		for i, w := range words {
			quoted[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"*`
		}
		if got := strings.Join(quoted, " "); got != Match(q) {
			t.Errorf("Words(%q) = %q, which Match doesn't quote: %s", q, words, Match(q))
		}
	}
	if w := Words(strings.Repeat("é", 70)); len(w) != 1 || len([]rune(w[0])) != maxWordRunes {
		t.Errorf("a long word: %q, want one cut to %d runes", w, maxWordRunes)
	}
}

// FuzzWake holds the view's promises for any log size, budget and set of
// summaries not merged: every position covered once and in order, never
// past the budget, and with every summary merged and room for every note,
// each note whole.
func FuzzWake(f *testing.F) {
	f.Add(uint16(13), uint8(6), uint64(0))
	f.Add(uint16(1000), uint8(96), uint64(0xdeadbeef))
	f.Add(uint16(1), uint8(1), uint64(1))
	f.Fuzz(func(t *testing.T, size uint16, lines uint8, stale uint64) {
		n, budget := int(size%3000), int(lines%100)+1
		l := logOf(n)
		i := 0
		for node := range l.Nodes {
			if stale>>(uint(i)%64)&1 == 1 && i%3 == 0 {
				l.Nodes[node] = Summary{}
			}
			i++
		}
		view := View(l, budget)
		if n == 0 {
			if view != nil {
				t.Fatal("a view of nothing")
			}
			return
		}
		if len(view) > budget {
			t.Fatalf("%d lines past a budget of %d", len(view), budget)
		}
		at := 0
		for _, ln := range view {
			if ln.Lo != at || ln.Hi <= ln.Lo {
				t.Fatalf("line %v covers [%d, %d), want from %d", ln.Node, ln.Lo, ln.Hi, at)
			}
			at = ln.Hi
		}
		if at != n {
			t.Fatalf("the view covers to %d of %d", at, n)
		}
		if RenderAll(You, view) != RenderAll(You, View(l, budget)) {
			t.Fatal("one log gave two views")
		}
		if budget >= n && stale == 0 {
			for _, ln := range view {
				if ln.Kind != KindNote {
					t.Fatalf("room for every note, yet %v is a %s", ln.Node, ln.Kind)
				}
			}
		}
		// Each split of the newest line takes it a level down, one line more.
		if c := Cover(n); stale == 0 && budget >= len(c)+c[len(c)-1].Level {
			if last := view[len(view)-1]; last.Kind != KindNote || last.Lo != n-1 {
				t.Fatalf("the newest note isn't whole: %v", last.Node)
			}
		}
	})
}
