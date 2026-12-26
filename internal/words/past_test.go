package words

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// numbered is lines "line 1" to "line n", with what at says in place of some.
func numbered(n int, at map[int]string) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
		if s, ok := at[i+1]; ok {
			lines[i] = s
		}
	}
	return strings.Join(lines, "\n")
}

// head is what a record shows of text: its first lines, each cut to runes.
func head(text string, lines, runes int) string {
	all := strings.Split(text, "\n")
	all = all[:min(lines, len(all))]
	for i, l := range all {
		if r := []rune(l); len(r) > runes {
			all[i] = string(r[:runes-1]) + "…"
		}
	}
	return strings.Join(all, "\n")
}

func TestPast(t *testing.T) {
	long := strings.Repeat("filler ", 60)
	output := func(text string) Part { return Part{Text: text, Shown: head(text, 40, 240)} }
	for _, tt := range []struct {
		name, query string
		parts       []Part
		want        *model.Passage
	}{
		{"shown", "zebra", []Part{output(numbered(100, map[int]string{3: "a zebra", 80: "a zebra"}))}, nil},
		{"shown, and again and again past it", "zebra",
			[]Part{output(strings.Replace(numbered(300, nil), "line 3\n", "a zebra\n", 1) + strings.Repeat("\na zebra "+long, 5))}, nil},
		{"in the middle of a long output", "zebra", []Part{output(numbered(100, map[int]string{80: "a zebra"}))},
			&model.Passage{Line: 78, Of: 100, Lines: []string{"line 78", "line 79", "a zebra", "line 81", "line 82"}}},
		{"beside the lines shown", "zebra", []Part{output(numbered(100, map[int]string{42: "a zebra"}))},
			&model.Passage{Line: 41, Of: 100, Lines: []string{"line 41", "a zebra", "line 43", "line 44"}}},
		{"on the last line", "zebra", []Part{output(numbered(60, map[int]string{60: "a zebra"}))},
			&model.Passage{Line: 58, Of: 60, Lines: []string{"line 58", "line 59", "a zebra"}}},
		{"past the cut of a line shown", "zebra", []Part{output("first\n" + long + "a zebra " + long + "\nlast")},
			&model.Passage{Line: 2, Of: 3, Lines: []string{"…filler filler filler a zebra " + strings.Repeat("filler ", 30) + "f…", "last"}}},
		{"a word shown, the other not", "zebra crossing", []Part{output(numbered(100, map[int]string{2: "a zebra", 50: "a zebra", 90: "the crossing", 91: "a crossing"}))},
			&model.Passage{Line: 88, Of: 100, Lines: []string{"line 88", "line 89", "the crossing", "a crossing", "line 92"}}},
		{"apart where shown, together past it", "zebra crossing",
			[]Part{output(numbered(100, map[int]string{2: "a zebra", 38: "the crossing", 90: "a zebra crossing"}))},
			&model.Passage{Line: 88, Of: 100, Lines: []string{"line 88", "line 89", "a zebra crossing", "line 91", "line 92"}}},
		{"the first that holds the most", "zebra crossing",
			[]Part{output(numbered(200, map[int]string{50: "a zebra", 100: "a crossing", 101: "for a zebra", 150: "a zebra crossing"}))},
			&model.Passage{Line: 98, Of: 200, Lines: []string{"line 98", "line 99", "a crossing", "for a zebra", "line 102", "line 103"}}},
		{"in what a tool was given", "zebra",
			[]Part{{Text: "go test\necho zebra", Shown: "go test …", Input: true}, output(numbered(3, nil))},
			&model.Passage{Input: true, Line: 2, Of: 2, Lines: []string{"echo zebra"}}},
		{"nothing shown of it", "zebra", []Part{{Text: "a zebra\nb"}}, &model.Passage{Line: 1, Of: 2, Lines: []string{"a zebra", "b"}}},
		{"over a line's end", "a/zebra", []Part{output(numbered(50, map[int]string{44: "a", 45: "zebra"}))},
			&model.Passage{Line: 42, Of: 50, Lines: []string{"line 42", "line 43", "a", "zebra", "line 46", "line 47"}}},
		{"one longer than a line", "zebra", []Part{{Text: "zebra" + strings.Repeat("9", 400), Shown: "zeb…"}},
			&model.Passage{Line: 1, Of: 1, Lines: []string{"zebra" + strings.Repeat("9", 235) + "…"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := Parse(tt.query)
			var shown Set
			for _, p := range tt.parts {
				shown |= q.Held(p.Shown)
			}
			if got := q.Past(shown, tt.parts...); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("%+v, want %+v", got, tt.want)
			}
		})
	}
}

// A text can be megabytes of a word searched for, of which no more is held than
// a line's length at a time.
func TestPastHoldsLittle(t *testing.T) {
	for _, p := range []Part{
		{Text: strings.Repeat("a ", 1<<20), Shown: "b"},
		{Text: strings.Repeat("a\n", 1<<20), Shown: "a\na"},
	} {
		q := Parse("a c")
		p.Text += "c"
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got := q.Past(0, p)
		runtime.ReadMemStats(&after)
		if got == nil || !strings.Contains(strings.Join(got.Lines, "\n"), "c") {
			t.Errorf("found %+v", got)
		}
		if n := after.TotalAlloc - before.TotalAlloc; n > 256<<10 {
			t.Errorf("%d KB for a text of %d KB", n>>10, len(p.Text)>>10)
		}
	}
}

// A passage is always of what the record doesn't show, and shows a word it
// doesn't, however the text is laid out.
func FuzzPast(f *testing.F) {
	f.Add("one\ntwo zebra\nthree", "zebra", uint8(1), uint8(6))
	f.Add(strings.Repeat("a b c ", 200), "c b", uint8(3), uint8(20))
	f.Add("a\n\nb/zebra "+strings.Repeat("z", 700)+" x\r", "b/zebra x", uint8(2), uint8(9))
	f.Fuzz(func(t *testing.T, text, query string, lines, runes uint8) {
		q := Parse(query)
		if len(q) == 0 || !q.All(q.Held(text)) {
			t.Skip()
		}
		for _, m := range q.Marks(text) {
			if m[1]-m[0] > lineRunes-leadRunes {
				t.Skip() // one longer than a line shows its beginning alone
			}
		}
		p := Part{Text: text, Shown: head(text, int(lines%50), int(runes)+2)}
		shown := q.Held(p.Shown)
		got := q.Past(shown, p)
		if got == nil {
			if !q.All(shown) {
				t.Fatalf("%q in %q shows %q, and nothing past it", query, text, p.Shown)
			}
			return
		}
		if n := strings.Count(text, "\n") + 1; got.Of != n || got.Line < 1 || got.Line+len(got.Lines)-1 > n {
			t.Fatalf("%q in %q: lines %d on of %d, %d of them", query, text, got.Line, n, len(got.Lines))
		}
		if held := q.Held(strings.Join(got.Lines, "\n")); held == 0 || !q.All(shown) && held&^shown == 0 {
			t.Fatalf("%q in %q shows %q, and past it %q", query, text, p.Shown, got.Lines)
		}
	})
}
