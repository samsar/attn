package words

import (
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// marked is line with its marks in brackets.
func marked(line string, marks [][2]int) string {
	runes := []rune(line)
	var b strings.Builder
	at := 0
	for _, m := range marks {
		b.WriteString(string(runes[at:m[0]]) + "[" + string(runes[m[0]:m[1]]) + "]")
		at = m[1]
	}
	return b.String() + string(runes[at:])
}

func TestLine(t *testing.T) {
	filler := strings.Repeat("filler ", 100)
	for _, tt := range []struct{ name, text, query, want string }{
		{"a word", "fix the token refresh", "token", "fix the [token] refresh"},
		{"by its start, in any case", "Tokens are refreshed", "TOKEN refresh", "[Tokens] are [refreshed]"},
		{"accents either way", "le café du coin, cafe\u0301 noir", "cafe", "le [café] du coin, [cafe\u0301] noir"},
		{"accents asked for", "the cafe", "café", "the [cafe]"},
		{"not inside a word", "retoken token", "token", "retoken [token]"},
		{"a path", "see internal/search/line.go, and internal search", "internal/search/li", "see [internal/search/line].go, and internal search"},
		{"the longer of two", "the tokenizer", "tok tokenizer", "the [tokenizer]"},
		{"line breaks and spaces", "one\n\n  two\tthree", "two", "one [two] three"},
		{"near the start", "one\ntwo", "two", "one [two]"},
		{"a paragraph's start", filler + "\n- the token", "token", "…- the [token]"},
		{"the most words together", "token " + filler + "refresh the token " + filler, "refresh token", ""},
		{"past a match longer than a line", strings.Repeat("a", 300) + " a b", "a b", "…[a] [b]"},
		{"each word counted once", "b b b " + filler + "\n- a b", "a b", "…- [a] [b]"},
		{"no words marked", "nothing here", "zebra", "nothing here"},
		{"escapes", "a \x1b[31mred token", "token", "a [31mred [token]"},
		{"numbers", "pr 1234 merged", "123", "pr [1234] merged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			line, marks := Parse(tt.query).Line(tt.text)
			got := marked(line, marks)
			if tt.want == "" { // cut both ends
				if !strings.Contains(got, "[refresh] the [token]") || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") {
					t.Errorf("%q", got)
				}
				return
			}
			if got != tt.want {
				t.Errorf("%q, want %q", got, tt.want)
			}
		})
	}
	line, marks := Parse("needle").Line(strings.Repeat("é", 5000) + " needle " + strings.Repeat("é", 5000))
	if n := len([]rune(line)); n > lineRunes+2 || len(marks) != 1 || marks[0][0] > leadRunes+1 {
		t.Errorf("%d runes, marks %v", n, marks)
	}
}

func TestHeld(t *testing.T) {
	for _, tt := range []struct {
		text, query string
		want        bool
	}{
		{"fix the token refresh", "REFRESH tok", true},
		{"fix the token", "token refresh", false},
		{"the tokenizer", "tok tokenizer", true}, // one word can be the start of two typed
		{"retoken", "token", false},
		{"le café du coin", "CAFE", true},
		{"see internal/search/line.go", "internal/search/li", true},
		{"see internal and search", "internal/search", false},
		{"internal/searches", "internal/search/li", false},
		{"one\ntwo", "one/two", true}, // as the index reads a word of several tokens
		{"42 files", "4", true},
		{"漢字 and more", "漢", true},
		{"anything", "", false},
		{"anything", "- ^ *", false},
	} {
		q := Parse(tt.query)
		if got := q.All(q.Held(tt.text)); got != tt.want {
			t.Errorf("%q holds %q: %v", tt.text, tt.query, got)
		}
	}
	q := Parse("zebra token")
	if got := q.Held("the token") | q.Held("a zebra"); !q.All(got) || q.All(q.Held("the token")) {
		t.Errorf("held in two texts: %b", got)
	}
}

func TestMarks(t *testing.T) {
	for _, tt := range []struct{ text, query, want string }{
		{"Fix the tokens\nof the café", "token cafe the", "Fix [the] [tokens]\nof [the] [café]"},
		{"é token", "token", "é [token]"},
		{"nothing", "token", "nothing"},
	} {
		if got := marked(tt.text, Parse(tt.query).Marks(tt.text)); got != tt.want {
			t.Errorf("%q, want %q", got, tt.want)
		}
	}
}

// A record shows a message's text, and of a call its name, its input and the
// beginning of its output.
func TestShown(t *testing.T) {
	query := Parse("bash comma parser")
	call := func(name, input string, r *model.ToolResult) model.Record {
		return model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: name, Input: input, Result: r}}
	}
	for _, tc := range []struct {
		name string
		r    model.Record
		all  bool
	}{
		{"a message", model.Record{Kind: model.RecordText, Text: "Bash runs the parser on a comma"}, true},
		{"a message without one", model.Record{Kind: model.RecordText, Text: "the parser takes a comma"}, false},
		{"a call and its output", call("Bash", "go test ./parser", &model.ToolResult{Lines: 90, Head: []string{"ok", "a comma"}}), true},
		{"a call that runs", call("Bash", "go test ./parser", nil), false},
	} {
		if got := query.All(query.Shown(tc.r)); got != tc.all {
			t.Errorf("%s: every word %v, want %v", tc.name, got, tc.all)
		}
	}
}
