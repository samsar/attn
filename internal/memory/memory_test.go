package memory

import (
	"strings"
	"testing"
	"time"
)

// A note is one line, its place first.
func TestRender(t *testing.T) {
	n := Note{Pos: 12, At: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC), Source: SourceChief, Text: "ships on Tuesdays"}
	if got, want := n.Render(Project("/src/attn")), "project:/src/attn #12 · 2026-10-21 · chief · ships on Tuesdays"; got != want {
		t.Errorf("rendered %q, want %q", got, want)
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
