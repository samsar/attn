package harness

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/words"
)

func matched(m *Matcher) model.Matches {
	var out model.Matches
	m.Into(&out)
	return out
}

// Every match is counted, and the newest kept: as many as an answer has, and
// as much of the text around them.
func TestMatcherKeepsTheNewest(t *testing.T) {
	m := NewMatcher("zebra", time.Hour)
	for i := range model.MaxMatches + 5 {
		m.Look(model.Record{ID: strconv.Itoa(i), Text: "a zebra"})
		m.Look(model.Record{ID: "other", Text: "a giraffe"})
	}
	if got := matched(m); got.Total != model.MaxMatches+5 || len(got.Matches) != model.MaxMatches || got.Matches[0].Record != "5" || got.InTools != 0 {
		t.Errorf("%d of %d from %s", len(got.Matches), got.Total, got.Matches[0].Record)
	}
	m = NewMatcher("zebra", time.Hour)
	line := strings.Repeat("filler ", 30)
	whole := words.Part{Text: strings.Repeat(line+"\n", 50) + "a zebra " + line + "\n" + line, Shown: line}
	for i := range 2000 {
		m.Look(model.Record{ID: strconv.Itoa(i), Tool: &model.ToolCall{Name: "Bash", Result: &model.ToolResult{Head: []string{line}}}}, whole)
	}
	got := matched(m)
	text := 0
	for _, match := range got.Matches {
		if match.Past == nil {
			t.Fatal("a match past what is shown without its lines")
		}
		text += len(strings.Join(match.Past.Lines, ""))
	}
	if got.Total != 2000 || got.InTools != 2000 || text > matchBytes || text < matchBytes-2000 || got.Matches[len(got.Matches)-1].Record != "1999" {
		t.Errorf("%d of %d, %d in tools, %d bytes around them", len(got.Matches), got.Total, got.InTools, text)
	}
	if none := matched(NewMatcher("zebra", 0)); none.Matches == nil || none.Total != 0 {
		t.Errorf("none looked at: %+v", none)
	}
	if !NewMatcher("zebra", 0).Late() || m.Late() {
		t.Error("late before its time, or not after")
	}
}

// What a tool was given is every text in it, the one its call shows first and
// once, without the fields' names; as much as can be read of one cut short.
func TestInputPart(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		fields      []string
		line, shown string
		want        string
	}{
		{"the line and the rest", `{"command":"go test\nrm x","description":"Test it","timeout":5,"flag":true}`, []string{"command"}, "go test\nrm x", "go test …", "go test\nrm x\nTest it"},
		{"inside others", `{"edits":[{"old":"a","new":"b"},["c",null]],"command":{"command":"d"}}`, []string{"command"}, "", "", "a\nb\nc\nd"},
		{"cut short", `{"file_path":"/w/a.go","content":"package a`, []string{"file_path"}, "/w/a.go", "a.go", "/w/a.go"},
		{"escape sequences", `{"q":"\u001b[31mred\u001b[0m"}`, nil, "", "", "red"},
		{"nothing", ``, nil, "", "", ""},
	} {
		want := words.Part{Text: tt.want, Shown: tt.shown, Input: true}
		if got := InputPart([]byte(tt.input), tt.fields, tt.line, tt.shown); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", tt.name, got, want)
		}
	}
}

// What a call shows of a text it quotes is that text's own beginning, as far as
// every word of it shows as it is.
func TestUnquoted(t *testing.T) {
	for shown, want := range map[string]string{
		`query="say \"hi\" to c:\\zebra"`: `say "hi" to c:\zebra`,
		`query="say \"hi\" to the ze…"`:   `say "hi" to the ze…`,
		`query="cut in an escape \…`:      `cut in an escape`,
		`query="a line\nzebra"`:           `a line`,
		`query=""`:                        ``,
	} {
		if got := Unquoted("query", shown); got != want {
			t.Errorf("%s: %q, want %q", shown, got, want)
		}
	}
}
