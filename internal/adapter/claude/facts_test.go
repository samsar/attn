package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// factsTranscript is the synthesized conversation the facts are read from
// (testdata/transcripts/facts-2.1.304.jsonl): a PR opened, then, after the
// user looked at 09:30, two files written, a commit made and one failed, a
// command whose output reads like a commit and a pr-link, and a second PR,
// the first relinked along the way.
func factsTranscript(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "transcripts", "facts-2.1.304.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func factsAt(clock string) time.Time {
	at, err := time.Parse(time.RFC3339, "2026-10-18T"+clock+"Z")
	if err != nil {
		panic(err)
	}
	return at
}

func (f *readerFixture) facts(since time.Time) model.Facts {
	f.t.Helper()
	got, err := f.reader.Facts(context.Background(), node.FactsQuery{SessionID: testSession, Cwd: testCwd, Since: since})
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// Since the user looked: the first prompt, the last one and Claude's last words, the tool
// calls, the files edited, the commit that worked (not the failed one, nor
// one a tool's output mentions), and the PR first linked since, leaving
// out the relinked older one; each with its source. With no look, all of
// it; after the last record, only the prompt and words.
func TestFacts(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, factsTranscript(t))
	first := &model.Fact{Text: "Make the parser tolerate a trailing comma.", At: factsAt("09:00:00"), From: model.FromTranscript}
	prompt := &model.Fact{Text: "Now keep two commas an error.", At: factsAt("10:00:00"), From: model.FromTranscript}
	words := &model.Fact{Text: "Done: two commas stay an error, and PR #8 is up.", At: factsAt("10:00:17"), From: model.FromTranscript}
	for _, tt := range []struct {
		name  string
		since time.Time
		want  model.Facts
	}{
		{"since you looked at 09:30", factsAt("09:30:00"), model.Facts{
			First: first, Prompt: prompt, Words: words,
			ToolCalls: model.Fact{Count: 6, At: factsAt("10:00:12"), From: model.FromTranscript},
			Files:     model.Fact{Count: 2, Items: []string{"internal/widget/parser.go", "internal/widget/parser_test.go"}, At: factsAt("10:00:04"), From: model.FromTranscript},
			Commits:   model.Fact{Count: 1, Items: []string{"fix(widget): two commas stay an error"}, At: factsAt("10:00:06"), From: model.FromTranscript},
			PRs:       &model.Fact{Count: 1, Items: []string{"test/alpha#8"}, At: factsAt("10:00:14"), From: model.FromPRLink},
		}},
		{"before you ever looked", time.Time{}, model.Facts{
			First: first, Prompt: prompt, Words: words,
			ToolCalls: model.Fact{Count: 8, At: factsAt("10:00:12"), From: model.FromTranscript},
			Files:     model.Fact{Count: 2, Items: []string{"internal/widget/parser.go", "internal/widget/parser_test.go"}, At: factsAt("10:00:04"), From: model.FromTranscript},
			Commits:   model.Fact{Count: 1, Items: []string{"fix(widget): two commas stay an error"}, At: factsAt("10:00:06"), From: model.FromTranscript},
			PRs:       &model.Fact{Count: 2, Items: []string{"test/alpha#8", "test/alpha#7"}, At: factsAt("10:00:14"), From: model.FromPRLink},
		}},
		{"after the last record", factsAt("11:00:00"), model.Facts{
			First: first, Prompt: prompt, Words: words,
			ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript},
			Commits: model.Fact{From: model.FromTranscript}, PRs: &model.Fact{From: model.FromPRLink},
		}},
	} {
		tt.want.SessionID, tt.want.Since = testSession, tt.since
		if got := f.facts(tt.since); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s:\n%+v\nwant %+v", tt.name, got, tt.want)
		}
	}
}

// A conversation without a transcript is missing; a transcript longer than
// a read covers, read from its end, is partial when the read stops before
// the user's last look.
func TestFactsMissingAndPartial(t *testing.T) {
	f := newReaderFixture(t)
	if got := f.facts(time.Time{}); !got.Missing || got.ToolCalls.From != model.FromTranscript {
		t.Errorf("no transcript: %+v", got)
	}
	snapshot := `{"type":"file-history-snapshot","messageId":"m","snapshot":{"x":"` + strings.Repeat("a", 1<<20) + `"}}` + "\n"
	writeFile(t, f.path, factsTranscript(t), strings.Repeat(snapshot, scanBytes>>20+1),
		`{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":"one more"},"uuid":"u","timestamp":"2026-10-18T12:00:00.000Z","cwd":"`+testCwd+`","sessionId":"`+testSession+`"}`+"\n")
	got := f.facts(factsAt("09:30:00"))
	if !got.Partial || got.Prompt == nil || got.Prompt.Text != "one more" || got.Words != nil || got.ToolCalls.Count != 0 {
		t.Errorf("past what a read goes through: %+v", got)
	}
	if got.First == nil || got.First.Text != "Make the parser tolerate a trailing comma." {
		t.Errorf("its first prompt is read from the beginning: %+v", got.First)
	}
	if got := f.facts(factsAt("12:30:00")); got.Partial || got.Prompt == nil || got.Prompt.Text != "one more" {
		t.Errorf("a read that passed when you looked within what it goes through: %+v", got)
	}
}

// An answer longer than a fact holds is cut, and keeps its last paragraph
// beside: what it asks you is there.
func TestFactsOfALongAnswer(t *testing.T) {
	f := newReaderFixture(t)
	long, err := json.Marshal(strings.Repeat("What I did, at length. ", 400) + "\n\nShall I push it?")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.path, factsTranscript(t),
		`{"parentUuid":null,"isSidechain":false,"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":`+string(long)+`}]},"uuid":"u","timestamp":"2026-10-18T12:00:00.000Z","cwd":"`+testCwd+`","sessionId":"`+testSession+`"}`+"\n")
	got := f.facts(time.Time{}).Words
	if got == nil || !got.Cut || got.End != "Shall I push it?" || !strings.HasPrefix(got.Text, "What I did, at length.") || strings.Contains(got.Text, "push") {
		t.Errorf("%+v", got)
	}
}

// The first prompt is the first that says something: a command alone doesn't. A recap
// is shown without Claude Code's note on how to turn it off.
func TestFactsFirstPromptAndRecapNote(t *testing.T) {
	prompt := func(text, at string) string {
		return `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":"` + text + `"},"uuid":"u` + at + `","timestamp":"2026-10-18T` + at + `.000Z","cwd":"` + testCwd + `","sessionId":"` + testSession + `"}` + "\n"
	}
	f := newReaderFixture(t)
	writeFile(t, f.path, prompt("/clear", "09:00:00"), prompt("/review the parser", "09:01:00"), prompt("now the lexer", "09:02:00"),
		recapRecord("09:03:00", "The parser is reviewed. (turn off recaps in /config)"))
	got := f.facts(time.Time{})
	if got.First == nil || got.First.Text != "/review the parser" || got.Prompt == nil || got.Prompt.Text != "now the lexer" {
		t.Errorf("first %+v, last %+v", got.First, got.Prompt)
	}
	if got.Recap == nil || got.Recap.Text != "The parser is reviewed." {
		t.Errorf("recap %+v", got.Recap)
	}
}

// A facts read since a time is reused while the transcript is the same
// file at the same size, as it is append-only. Another since, or growth,
// rereads it; one caller's changes to an answer don't reach another.
func TestFactsKept(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, factsTranscript(t))
	looked := factsAt("09:30:00")
	first := f.facts(looked)
	commit := func(got model.Facts) string {
		if len(got.Commits.Items) == 0 {
			return ""
		}
		return got.Commits.Items[0]
	}
	if commit(first) != "fix(widget): two commas stay an error" {
		t.Fatalf("the first read: %+v", first.Commits)
	}
	// Bytes changed in place at the same size, which never happens to a
	// transcript: only the cached answer still says the old thing.
	b, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(f.path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt(bytes.ReplaceAll(b, []byte("two commas stay"), []byte("TWO COMMAS STAY")), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	kept := f.facts(looked)
	if !reflect.DeepEqual(kept, first) {
		t.Errorf("read again, unchanged in size:\n%+v\nwant it as kept:\n%+v", kept, first)
	}
	kept.Commits.Items[0], kept.Prompt.Text = "changed by its caller", "changed by its caller"
	if again := f.facts(looked); commit(again) != "fix(widget): two commas stay an error" || again.Prompt.Text == "changed by its caller" {
		t.Errorf("a caller's change reached the next: %+v", again)
	}
	if other := f.facts(factsAt("09:00:00")); commit(other) != "fix(widget): TWO COMMAS STAY an error" {
		t.Errorf("since another time: %+v, want it read again", other.Commits)
	}
	appendFile(t, f.path, `{"parentUuid":null,"isSidechain":false,"type":"user","message":{"role":"user","content":"one more"},"uuid":"u-more","timestamp":"2026-10-18T10:30:00.000Z","cwd":"`+testCwd+`","sessionId":"`+testSession+`"}`+"\n")
	if grown := f.facts(looked); commit(grown) != "fix(widget): TWO COMMAS STAY an error" || grown.Prompt == nil || grown.Prompt.Text != "one more" {
		t.Errorf("once it grew: %+v, want it read again", grown)
	}
}

// A commit whose result is too long to read doesn't say whether it worked,
// so it isn't counted; one beside it whose result says it worked is.
func TestFactsCommitOfUnknownOutcome(t *testing.T) {
	f := newReaderFixture(t)
	call := func(id, at, msg string) string {
		return `{"parentUuid":null,"isSidechain":false,"type":"assistant","uuid":"u-` + id + `","timestamp":"2026-10-18T` + at + `.000Z","cwd":"` + testCwd + `","sessionId":"` + testSession +
			`","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"git commit -m \"` + msg + `\""}}]}}` + "\n"
	}
	result := func(id, at, out string) string {
		return `{"parentUuid":null,"isSidechain":false,"type":"user","uuid":"r-` + id + `","message":{"role":"user","content":[{"tool_use_id":"` + id + `","type":"tool_result","content":"` + out +
			`"}]},"timestamp":"2026-10-18T` + at + `.000Z","cwd":"` + testCwd + `","sessionId":"` + testSession + `"}` + "\n"
	}
	writeFile(t, f.path, factsTranscript(t),
		call("toolu_L1", "10:30:00", "feat: its output too long to read"), result("toolu_L1", "10:30:01", strings.Repeat("x", decodeBytes+1)),
		call("toolu_L2", "10:30:02", "feat: it worked"), result("toolu_L2", "10:30:03", "1 file changed"))
	got := f.facts(factsAt("09:30:00"))
	if want := []string{"feat: it worked", "fix(widget): two commas stay an error"}; got.Commits.Count != 2 || !reflect.DeepEqual(got.Commits.Items, want) {
		t.Errorf("commits %+v, want %q", got.Commits, want)
	}
}

// recapRecord returns a recap as Claude Code 2.1.305 writes one, at clock.
func recapRecord(clock, text string) string {
	return `{"parentUuid":null,"isSidechain":false,"type":"system","subtype":"away_summary","content":"` + text + `","timestamp":"2026-10-18T` +
		clock + `.000Z","uuid":"22222222-3333-4444-8555-0000000000f` + clock[len(clock)-1:] + `","isMeta":false,"userType":"external",` +
		`"entrypoint":"cli","cwd":"/Users/test/projects/alpha","sessionId":"00000000-0000-4000-8000-0000000000aa","version":"2.1.305","gitBranch":"main"}` + "\n"
}

// The recap is the newest one the walk reaches, cleaned, from Claude's own
// records; none if it reaches none.
func TestFactsRecap(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, factsTranscript(t))
	if got := f.facts(factsAt("09:30:00")); got.Recap != nil {
		t.Errorf("a recap with none written: %+v", got.Recap)
	}
	writeFile(t, f.path, factsTranscript(t), recapRecord("10:01:00", "Parser work, PR #7 up."),
		recapRecord("10:02:00", "Two commas stay an error\\u001b[31m; PR #8 is up."))
	want := &model.Fact{Text: "Two commas stay an error; PR #8 is up.", At: factsAt("10:02:00"), From: model.FromRecap}
	if got := f.facts(factsAt("09:30:00")); !reflect.DeepEqual(got.Recap, want) {
		t.Errorf("the recap: %+v, want %+v", got.Recap, want)
	}
}
