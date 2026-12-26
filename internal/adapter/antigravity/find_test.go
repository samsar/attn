package antigravity

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness/harnesstest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func (s shelf) find(q node.SearchQuery) model.Matches {
	s.t.Helper()
	got, err := s.Search(s.t.Context(), q)
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// adapter is an adapter that reads s's files.
func (s shelf) adapter() *Adapter { return &Adapter{transcripts: s.transcripts} }

// A search of what agy wrote keeps what every harness's does, in a conversation, a
// subagent's and a command's output.
func TestSearch(t *testing.T) {
	s := newShelf(t)
	long := strings.Repeat("filler ", 1000) + "zanzibar"
	s.put(convA, stepLine(0, linePrompt, "DONE", typedBegins+"\nfind the walrus\n"+typedEnds)+
		stepLine(1, lineReply, "DONE", "The walrus is here. "+long, "tool_calls", []map[string]any{
			{"name": toolCommand, "args": map[string]any{"CommandLine": "ls walrus\necho second-line", "toolSummary": "List it"}},
			{"name": "tracker", "args": map[string]any{"Query": `walrus "quoted"`, "More": "narwhal"}},
		})+
		stepLine(2, lineResult, "DONE", "walrus\n"+strings.Repeat("line\n", 60)+"deep walrus-tail")+
		stepLine(3, lineResult, "DONE", "none")+
		stepLine(4, lineReply, "DONE", "done with the walrus"))
	s.put(convMain, fixture(t, "background-and-subagent"))
	s.put(convChild, fixture(t, "subagent-child"))
	s.append(s.outputPath(convMain, "task-6"), "one walrus\r\ntwo\r\nwalrus three\r\n")
	for name, tt := range map[string]struct {
		q        node.SearchQuery
		searches []string
	}{
		"a conversation": {node.SearchQuery{SessionID: convA}, []string{
			"walrus", "zanzibar", "second-line", "narwhal", "walrus-tail", "quoted", "walrus narwhal", "ls line",
		}},
		"a subagent":         {node.SearchQuery{SessionID: convMain, Item: convChild}, []string{"touch"}},
		"a command's output": {node.SearchQuery{SessionID: convMain, Item: convMain + "_task-6"}, []string{"walrus", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			harnesstest.Search(t, s.adapter(), tt.q, "nowhere-in-it", tt.searches...)
		})
	}
	if _, err := s.Search(t.Context(), node.SearchQuery{SessionID: convMain, Item: convA, Search: "walrus"}); err != nil {
		t.Errorf("another's conversation: %v", err)
	}
	if got := s.find(node.SearchQuery{SessionID: convMain, Item: convA, Search: "walrus"}); !got.Missing {
		t.Errorf("another's conversation: %+v", got)
	}
}

// What a rewind took back isn't found, also by a search on from before it. Paging on
// from a match before it goes past what it took back, and doesn't begin again.
func TestSearchPastARewind(t *testing.T) {
	s := newShelf(t)
	turn := func(at int, words string) string {
		return stepLine(at, linePrompt, "DONE", "ask "+words) + stepLine(at+1, lineReply, "DONE", "tell "+words)
	}
	s.put(convA, turn(0, "walrus one")+turn(2, "walrus two"))
	before := s.find(node.SearchQuery{SessionID: convA, Search: "walrus"})
	if before.Total != 4 || before.Reset {
		t.Fatalf("before: %+v", before)
	}
	s.put(convA, turn(2, "walrus three")+turn(4, "walrus four"))
	after := s.find(node.SearchQuery{SessionID: convA, Search: "walrus", After: before.End})
	if after.Total != 6 || !after.Reset {
		t.Errorf("after: %+v", after)
	}
	if got := s.find(node.SearchQuery{SessionID: convA, Search: "two"}); got.Total != 0 {
		t.Errorf("taken back, and found: %+v", got)
	}
	want := []string{"text: tell walrus one", "prompt: ask walrus three", "text: tell walrus three", "prompt: ask walrus four", "text: tell walrus four"}
	page := s.page(node.TranscriptQuery{SessionID: convA, At: after.Matches[1].Record, Limit: 1})
	got := page.Records
	if !page.More || page.Reset || page.Start == "" {
		t.Errorf("around a match: %+v", page)
	}
	c := screen{records: got, end: page.End}
	s.follow(&c, convA, 1)
	if c.resets > 0 {
		t.Error("paging on began again")
	}
	wantShown(t, "from the match on", c.records[slices.IndexFunc(c.records, func(r model.Record) bool { return r.ID == after.Matches[1].Record }):], want...)
	same(t, "with what is before", append(s.before(convA, page.Start, 1), c.records...), s.page(node.TranscriptQuery{SessionID: convA}).Records)

	// The record of a rewound part is no more, as is one of another shape.
	if got := s.page(node.TranscriptQuery{SessionID: convA, At: before.Matches[2].Record}); !got.Reset || len(got.Records) != 6 {
		t.Errorf("around a rewound record: %+v", got)
	}
	if _, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: convA, At: "x.1"}); !errors.Is(err, node.ErrBadCursor) {
		t.Errorf("around no record: %v", err)
	}
}

// Each fixture opened at any of its records shows it, and the rest by paging from
// there both ways.
func TestAroundEachRecord(t *testing.T) {
	for _, name := range fixtures {
		s := newShelf(t)
		s.put(convMain, fixture(t, name))
		whole := s.page(node.TranscriptQuery{SessionID: convMain, Limit: maxPage}).Records
		for i, r := range whole {
			page := s.page(node.TranscriptQuery{SessionID: convMain, At: r.ID, Limit: 1 + i%5})
			if r.ID == "0.0" { // that it is a fork, which is no record of a line's
				continue
			}
			if page.Reset || !slices.ContainsFunc(page.Records, func(p model.Record) bool { return p.ID == r.ID }) {
				t.Fatalf("%s: around %s: %+v", name, r.ID, page)
			}
			c := screen{records: page.Records, end: page.End}
			if page.Start != "" {
				c.records = append(s.before(convMain, page.Start, 2), c.records...)
			}
			s.follow(&c, convMain, 2)
			same(t, name+" around "+r.ID, c.records, whole)
			if c.resets > 0 {
				t.Errorf("%s around %s: reading on, it began again %d times", name, r.ID, c.resets)
			}
		}
	}
}
