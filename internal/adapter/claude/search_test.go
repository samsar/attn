package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/harness/harnesstest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

func (f *readerFixture) search(q node.SearchQuery) model.Matches {
	f.t.Helper()
	q.SessionID, q.Cwd = testSession, testCwd
	m, err := f.reader.Search(f.t.Context(), q)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// recordIDs is the ids of m's records.
func recordIDs(m model.Matches) []string {
	ids := make([]string, len(m.Matches))
	for i, match := range m.Matches {
		ids[i] = match.Record
	}
	return ids
}

// Every record that holds the words is found, whichever of its lines each is
// on, and nothing a transcript doesn't show.
func TestSearch(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, conversation(t)...)
	tr := f.read(node.TranscriptQuery{})
	for _, tt := range []struct {
		search string
		want   []int // of conversationRecords
	}{
		{"trailing", []int{2, 6, 17}},
		{"COMMA trail", []int{2, 17}},
		{"git notes.md", []int{4}}, // what a tool was given, and its result
		{"grep found", []int{6}},   // its name
		{"internal/widget/parser", []int{5, 8}},
		{"review nothing", []int{10}},
		{"interrupted by you", []int{11}},
		{"background build", []int{12}},
		{"文字化け", []int{17}},
		{"trailing zebra", nil},
		{"parentuuid", nil},
		{"sidechain record", nil}, // a line of a subagent's, which the view leaves out
		{"toolu_01A", nil},
	} {
		want, inTools := []string{}, 0
		for _, i := range tt.want {
			want = append(want, tr.Records[i].ID)
			if tr.Records[i].Tool != nil {
				inTools++
			}
		}
		m := f.search(node.SearchQuery{Search: tt.search})
		if got := recordIDs(m); !slices.Equal(got, want) || m.Total != len(want) || m.InTools != inTools {
			t.Errorf("%q: %q, %d in all, %d in tools; want %q, %d in tools", tt.search, got, m.Total, m.InTools, want, inTools)
		}
		if m.SessionID != testSession || m.End != tr.End || m.More || m.TooLong > 0 || m.Reset || m.Missing {
			t.Errorf("%q: %+v, want the end %s", tt.search, m, tr.End)
		}
	}
	harnesstest.Search(t, f.reader, node.SearchQuery{SessionID: testSession, Cwd: testCwd}, "zebra", "trailing", "git notes.md", "internal/widget/parser", "the", "文字化け")
}

// Words past what a record shows of its text are found, with the lines around
// them: of a long message, of a tool's output and of what the tool was given.
func TestSearchPastWhatIsShown(t *testing.T) {
	var out strings.Builder
	for i := range 200 {
		fmt.Fprintf(&out, "line %d\n", i+1)
	}
	output := strings.Replace(out.String(), "line 120\n", "a zebra\n", 1)
	message := strings.Repeat("words of a message\n", 400) + "a giraffe\nits end"
	f := newReaderFixture(t)
	writeFile(t, f.path,
		assistantLine(t, `[{"type":"text","text":`+quoted(t, message)+`}]`, false),
		assistantLine(t, `[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"go test ./...\nrm lemur.txt","description":"Test the ocelot"}}]`, false),
		toolResultLine(t, "toolu_1", output),
		assistantLine(t, `[{"type":"tool_use","id":"toolu_2","name":"Write","input":{"file_path":"`+testCwd+`/a.go","content":"package a\n\n// okapi\n"}}]`, false),
		toolResultLine(t, "toolu_2", "File created"),
		assistantLine(t, `[{"type":"tool_use","id":"toolu_3","name":"mcp__zoo__find","input":{"query":"say \"hi\" to the tapir\nand the ibex"}}]`, false),
		toolResultLine(t, "toolu_3", "none"),
	)
	records := f.read(node.TranscriptQuery{}).Records
	harnesstest.Search(t, f.reader, node.SearchQuery{SessionID: testSession, Cwd: testCwd}, "axolotl", "zebra", "giraffe", "lemur", "okapi", "lemur zebra", "words", "line")
	for _, tt := range []struct {
		search string
		want   model.Match
	}{
		{"zebra", model.Match{Record: records[1].ID, Tool: true, Past: &model.Passage{Line: 118, Of: 200, Lines: []string{"line 118", "line 119", "a zebra", "line 121", "line 122"}}}},
		{"giraffe", model.Match{Record: records[0].ID, Past: &model.Passage{Line: 399, Of: 402,
			Lines: []string{"words of a message", "words of a message", "a giraffe", "its end"}}}},
		{"lemur", model.Match{Record: records[1].ID, Tool: true, Past: &model.Passage{Input: true, Line: 2, Of: 3, Lines: []string{"rm lemur.txt", "Test the ocelot"}}}},
		{"okapi", model.Match{Record: records[2].ID, Tool: true, Past: &model.Passage{Input: true, Line: 2, Of: 4, Lines: []string{"package a", "", "// okapi"}}}},
		{"lemur zebra", model.Match{Record: records[1].ID, Tool: true, Past: &model.Passage{Input: true, Line: 2, Of: 3, Lines: []string{"rm lemur.txt", "Test the ocelot"}}}},
		{"tapir", model.Match{Record: records[3].ID, Tool: true}}, // shown, in quotes
		{"ibex", model.Match{Record: records[3].ID, Tool: true, Past: &model.Passage{Input: true, Line: 2, Of: 2, Lines: []string{"and the ibex"}}}},
		{"command line 12", model.Match{}}, // a field's name is no text of it
	} {
		want := []model.Match{tt.want}
		if tt.want.Record == "" {
			want = []model.Match{}
		}
		if got := f.search(node.SearchQuery{Search: tt.search}).Matches; !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %s, want %s", tt.search, asJSON(t, got), asJSON(t, want))
		}
	}
}

// A line a view doesn't decode is searched all the same, up to searchBytes; a
// longer one is counted.
func TestSearchLongLines(t *testing.T) {
	filler := strings.Repeat("filler line\n", decodeBytes/12+1000)
	f := newReaderFixture(t)
	paste := `{"parentUuid":null,"isSidechain":false,"promptId":"p-2","type":"user","message":{"role":"user","content":` + quoted(t, "a giraffe\n"+filler) +
		`},"uuid":"u-9","timestamp":"2026-10-07T09:40:00.000Z"}` + "\n"
	writeFile(t, f.path,
		assistantLine(t, `[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"cat big"}}]`, false),
		toolResultLine(t, "toolu_1", filler+"a zebra\n"),
		paste,
		assistantLine(t, `[{"type":"tool_use","id":"toolu_2","name":"Write","input":{"file_path":"/w/big","content":`+quoted(t, filler+"an okapi")+`}}]`, false),
		assistantLine(t, `[{"type":"tool_use","id":"toolu_3","name":"Bash","input":{"command":"cat bigger"}}]`, false),
		toolResultLine(t, "toolu_3", strings.Repeat("more filler\n", searchBytes/12+1000)+"a lemur\n"),
	)
	var records []model.Record
	for tr := f.read(node.TranscriptQuery{}); ; tr = f.read(node.TranscriptQuery{Before: tr.Start}) {
		if records = append(tr.Records, records...); tr.Start == "" {
			break
		}
	}
	if len(records) != 4 || !records[0].Tool.Result.TooLong || !records[3].Tool.Result.TooLong {
		t.Fatalf("records: %q", briefs(records))
	}
	for _, tt := range []struct {
		search string
		record int
		last   string // of the passage's lines
	}{
		{"zebra", 0, "a zebra"},
		{"giraffe", 1, "filler line"},
		{"okapi", 2, "an okapi"},
	} {
		m := f.search(node.SearchQuery{Search: tt.search})
		if len(m.Matches) != 1 || m.Matches[0].Record != records[tt.record].ID || m.TooLong != 1 {
			t.Fatalf("%q: %s", tt.search, asJSON(t, m))
		}
		p := m.Matches[0].Past
		if p == nil || p.Lines[len(p.Lines)-1] != tt.last || !strings.Contains(strings.Join(p.Lines, "\n"), tt.search) {
			t.Errorf("%q: %+v", tt.search, p)
		}
	}
	if m := f.search(node.SearchQuery{Search: "lemur"}); m.Total != 0 || m.TooLong != 1 {
		t.Errorf("past what is decoded: %s", asJSON(t, m))
	}
	if m := f.search(node.SearchQuery{Search: "bigger"}); !slices.Equal(recordIDs(m), []string{records[3].ID}) {
		t.Errorf("the call with too long a result: %s", asJSON(t, m))
	}
}

// Searched on from its end, a search finds what was written since, and a call
// again whose result came; a transcript cut short is searched from its
// beginning.
func TestSearchOn(t *testing.T) {
	call := assistantLine(t, `[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"look for a zebra"}}]`, false)
	prompt := assistantLine(t, `[{"type":"text","text":"a zebra first"}]`, false)
	f := newReaderFixture(t)
	writeFile(t, f.path, prompt)
	first := f.search(node.SearchQuery{Search: "zebra"})
	if len(first.Matches) != 1 {
		t.Fatalf("first: %+v", first)
	}
	if none := f.search(node.SearchQuery{Search: "zebra", After: first.End}); none.Total != 0 || none.End != first.End || none.Reset {
		t.Errorf("nothing written: %+v", none)
	}
	appendFile(t, f.path, call, prompt)
	next := f.search(node.SearchQuery{Search: "zebra", After: first.End})
	if len(next.Matches) != 2 || next.InTools != 1 || next.End != first.End {
		t.Errorf("a call that runs: %+v, want the end kept at it, %s", next, first.End)
	}
	appendFile(t, f.path, toolResultLine(t, "toolu_1", strings.Repeat("a line\n", 60)+"a zebra"))
	done := f.search(node.SearchQuery{Search: "zebra", After: next.End})
	if !slices.Equal(recordIDs(done), recordIDs(next)) || done.Matches[0].Past != nil || done.End != f.read(node.TranscriptQuery{}).End {
		t.Errorf("once it ended: %+v", done)
	}
	if beside := f.search(node.SearchQuery{Search: "line zebra", After: next.End}); len(beside.Matches) != 1 || beside.Matches[0].Past == nil {
		t.Errorf("words its result alone has: %+v", beside)
	}
	writeFile(t, f.path, prompt)
	if again := f.search(node.SearchQuery{Search: "zebra", After: done.End}); !again.Reset || again.Total != 1 {
		t.Errorf("cut short: %+v", again)
	}
}

// A call that never got its result holds nothing up: once that would be too far
// on for a view to show it, the call is looked at without, and the next search
// goes on from the end.
func TestSearchPastACallLeftOpen(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, assistantLine(t, `[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"look for a zebra"}}]`, false))
	reply := assistantLine(t, `[{"type":"text","text":`+quoted(t, strings.Repeat("filler ", 10000))+`}]`, false)
	for written := 0; written <= callReach; written += len(reply) {
		appendFile(t, f.path, reply)
	}
	appendFile(t, f.path, reply)
	m := f.search(node.SearchQuery{Search: "zebra"})
	if len(m.Matches) != 1 || !m.Matches[0].Tool || m.End != f.read(node.TranscriptQuery{}).End {
		t.Errorf("found %+v, want the call and the transcript's end, %s", m, f.read(node.TranscriptQuery{}).End)
	}
}

// A search stops as its asker goes, even in a line with no end yet.
func TestSearchGivenUpInALine(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, strings.Repeat("x", 3*blockBytes))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.reader.Search(ctx, node.SearchQuery{SessionID: testSession, Cwd: testCwd, Search: "zebra"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

// A search that runs out of time says so and where it came to, from where the
// next goes on, until the whole has been gone through.
func TestSearchOutOfTime(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, conversation(t)...)
	whole := f.search(node.SearchQuery{Search: "parser"})
	q := node.SearchQuery{SessionID: testSession, Cwd: testCwd, Search: "parser"}
	records := map[string]bool{}
	for range conversation(t) {
		m, err := f.reader.search(t.Context(), q, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !m.More || m.End == q.After || m.Reset {
			t.Fatalf("out of time at once: %+v, after %s", m, q.After)
		}
		for _, match := range m.Matches {
			records[match.Record] = true
		}
		if q.After = m.End; m.End == whole.End {
			break
		}
	}
	if q.After != whole.End || len(records) != whole.Total-1 {
		t.Errorf("line by line to %s, %d records; want %s, %d but the call whose words are in its result", q.After, len(records), whole.End, whole.Total)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	q.After = ""
	if _, err := f.reader.Search(ctx, q); !errors.Is(err, context.Canceled) {
		t.Errorf("the asker gone: %v", err)
	}
}

// Background work is searched as its transcript reads: a subagent's, and a
// command's output line by line.
func TestSearchAnItem(t *testing.T) {
	f := newWorkFixture(t)
	f.install()
	long := strings.Repeat("x", 9000)
	writeFile(t, filepath.Join(f.tasks, "bsh000001.output"), "ok\n\x1b[32ma zebra\x1b[0m "+long+" a giraffe\n")
	search := func(item, search string) model.Matches {
		m, err := f.reader.Search(t.Context(), node.SearchQuery{SessionID: testSession, Cwd: testCwd, Item: item, Search: search})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	records := f.item(fixtureAgent, node.TranscriptQuery{}).Records
	word := strings.Fields(textutil.Clean(records[0].Text, 200))[0]
	if m := search(fixtureAgent, word); m.Item != fixtureAgent || !slices.Contains(recordIDs(m), records[0].ID) {
		t.Errorf("a subagent's: %+v", m)
	}
	output := f.item("bsh000001", node.TranscriptQuery{}).Records
	if m := search("bsh000001", "zebra"); !slices.Equal(recordIDs(m), []string{output[1].ID}) || m.Matches[0].Past != nil {
		t.Errorf("a command's: %s", asJSON(t, m))
	}
	if m := search("bsh000001", "giraffe"); len(m.Matches) != 1 || m.Matches[0].Past == nil || m.Matches[0].Past.Lines[0] != "…a giraffe" {
		t.Errorf("past what is shown of a line: %s", asJSON(t, m))
	}
	if m := search("bsh000009", "zebra"); !m.Missing {
		t.Errorf("none there: %+v", m)
	}
}

func TestSearchMissingAndRefused(t *testing.T) {
	f := newReaderFixture(t)
	if m := f.search(node.SearchQuery{Search: "zebra"}); !m.Missing || m.Matches == nil {
		t.Errorf("no transcript: %+v", m)
	}
	writeFile(t, f.path, conversation(t)...)
	if _, err := f.reader.Search(t.Context(), node.SearchQuery{SessionID: testSession, Cwd: testCwd, Search: "zebra", After: "nonsense"}); !errors.Is(err, node.ErrBadCursor) {
		t.Errorf("a bad cursor: %v", err)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "copy.jsonl")
	writeFile(t, copied, conversation(t)...)
	f.reader.copyOf = func(string) (harness.TranscriptCopy, error) { return harness.TranscriptCopy{Path: copied}, nil }
	if m := f.search(node.SearchQuery{Search: "trailing"}); m.Missing || m.Total != 3 {
		t.Errorf("attn's copy: %+v", m)
	}
}
