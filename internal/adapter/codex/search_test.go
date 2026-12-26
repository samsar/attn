package codex

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/harness/harnesstest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func (h *testHome) search(q node.SearchQuery) model.Matches {
	h.t.Helper()
	m, err := h.read.Search(h.t.Context(), q)
	if err != nil {
		h.t.Fatal(err)
	}
	return m
}

func matched(m model.Matches) []string {
	out := make([]string, 0, len(m.Matches))
	for _, match := range m.Matches {
		out = append(out, match.Record)
	}
	return out
}

// searchedHome has a thread, threadN(1), that says things of every kind, its fork,
// threadN(2), and its subagent, threadN(3).
func searchedHome(t *testing.T) *testHome {
	h := newHome(t)
	parent := begin(threadN(1), "").
		prompt("find the walrus").
		words("The walrus is here. "+strings.Repeat("filler ", 1000)+"zanzibar").
		ended("exec-1", "ls walrus\necho second-line", "walrus\n"+strings.Repeat("line\n", 60)+"deep walrus-tail").
		item(itemMCP, `,"server":"probe","tool":"track","status":"completed","arguments":{"query":"walrus \"quoted\"","more":{"deep":"narwhal"}},"result":{"content":[{"type":"text","text":"tusk"}]}`).
		item(itemEdit, `,"status":"completed","changes":{"/Users/test/projects/proj-1/a.go":{"type":"update","unified_diff":"@@ -1 +1 @@\n-old\n+aardvark","move_path":null},"/tmp/b.go":{"type":"add","content":"pangolin"}}`)
	forkedAt := parent.ordinal
	size := parent.Len()
	parent.prompt("only in the parent, a walrus")
	h.rollout(threadN(1), parent.String())
	fork := begin(threadN(2), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, threadN(1), forkedAt, size))
	fork.ordinal = forkedAt + 1
	h.rollout(threadN(2), fork.prompt("a walrus of its own").String())
	h.rollout(threadN(3), begin(threadN(3), fmt.Sprintf(`,"parent_thread_id":%q,"subagent_history_start_ordinal":2`, threadN(1))).
		prompt("its parent's walrus").prompt("its own walrus").String())
	return h
}

func TestSearch(t *testing.T) {
	h := searchedHome(t)
	recorded := recordedHome(t)
	h.packed(threadN(4), begin(threadN(4), "").prompt("a packed walrus").words("tusk").String())
	for _, tt := range []struct {
		name     string
		h        *testHome
		q        node.SearchQuery
		searches []string
	}{
		{"a thread", h, node.SearchQuery{SessionID: threadN(1)}, []string{
			"walrus", "zanzibar", "second-line", "narwhal", "walrus-tail", "quoted", "walrus narwhal", "ls line", "tusk", "aardvark", "pangolin", "a.go",
		}},
		{"a fork", h, node.SearchQuery{SessionID: threadN(2)}, []string{"walrus", "own", "pangolin"}},
		{"a subagent", h, node.SearchQuery{SessionID: threadN(1), Item: threadN(3)}, []string{"walrus"}},
		{"a command's output", h, node.SearchQuery{SessionID: threadN(1), Item: "exec-1"}, []string{"walrus", "deep", "line"}},
		{"compressed", h, node.SearchQuery{SessionID: threadN(4)}, []string{"walrus", "tusk"}},
		{"recorded", recorded, node.SearchQuery{SessionID: turnsThread}, []string{"fake", "curl", "interrupted", "fake output"}},
		{"recorded, forked", recorded, node.SearchQuery{SessionID: forkThread}, []string{"fake", "compacted", "sleep"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			harnesstest.Search(t, &Adapter{read: tt.h.read}, tt.q, "nowhere-in-it", tt.searches...)
		})
	}
	for _, tt := range []struct {
		q    node.SearchQuery
		want []string
	}{
		{node.SearchQuery{SessionID: threadN(1), Search: "walrus"}, []string{"1.0", "2.0", "3.0", "4.0", "6.0"}},
		{node.SearchQuery{SessionID: threadN(2), Search: "walrus"}, []string{"1.0", "2.0", "3.0", "4.0", "7.0"}},
		{node.SearchQuery{SessionID: threadN(1), Item: threadN(3), Search: "walrus"}, []string{"2.0"}},
		{node.SearchQuery{SessionID: threadN(1), Item: "exec-1", Search: "walrus"}, []string{"0.0", "61.0"}},
		{node.SearchQuery{SessionID: threadN(1), Search: "update"}, nil}, // a change's type isn't its text
	} {
		if got := h.search(tt.q); !slices.Equal(matched(got), tt.want) {
			t.Errorf("%+v: %v, want %v", tt.q, matched(got), tt.want)
		}
	}
	got := h.search(node.SearchQuery{SessionID: threadN(1), Search: "walrus-tail"})
	if p := got.Matches[0].Past; p == nil || p.Input || p.Line+len(p.Lines)-1 != 62 || p.Of != 62 || got.InTools != 1 {
		t.Errorf("past what a call shows: %+v %+v", got, p)
	}
	if got = h.search(node.SearchQuery{SessionID: threadN(1), Search: "aardvark"}); got.Matches[0].Past == nil || !got.Matches[0].Past.Input {
		t.Errorf("in what an edit wrote: %+v", got)
	}
	for _, q := range []node.SearchQuery{
		{SessionID: threadN(4), Item: threadN(3)}, {SessionID: threadN(1), Item: "exec-9"}, {SessionID: "../../auth"},
	} {
		if q.Search = "walrus"; !h.search(q).Missing {
			t.Errorf("%+v isn't missing", q)
		}
	}
}

// A search goes on from its end: over what is written since alone, whether it came
// to the end or ran out of time, in a fork's parent too.
func TestSearchGoesOn(t *testing.T) {
	h := searchedHome(t)
	q := node.SearchQuery{SessionID: threadN(2), Search: "walrus"}
	whole := h.search(q)
	q.After = whole.End
	h.append(h.path(threadN(2)), (&script{ordinal: 50}).prompt("another walrus").String())
	if got := h.search(q); !slices.Equal(matched(got), []string{"50.0"}) || got.Reset || got.End == whole.End {
		t.Errorf("what was written since: %+v", got)
	}
	var found []string
	q.After = ""
	for searches := 1; ; searches++ {
		got, err := h.read.search(t.Context(), q, 0) // a line at a time
		if err != nil || got.Reset || got.End == q.After {
			t.Fatalf("on from %s: %+v, %v", q.After, got, err)
		}
		found = append(found, matched(got)...)
		if q.After = got.End; !got.More {
			if searches < 5 {
				t.Errorf("done after %d searches", searches)
			}
			break
		}
	}
	if want := append(matched(whole), "50.0"); !slices.Equal(found, want) {
		t.Errorf("found %v, want %v", found, want)
	}
	q.After = threadN(9) + ".0"
	if got := h.search(q); !got.Reset || len(got.Matches) != len(found) {
		t.Errorf("on from a place it doesn't have: %+v", got)
	}
}

// Whoever was at the end of a thread that is then reverted begins again, however
// its base says where that was.
func TestGoingOnAfterARevert(t *testing.T) {
	for name, offset := range map[string]func(int) int{
		"as it is": func(n int) int { return n }, "none": func(int) int { return 0 }, "off by one": func(n int) int { return n + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			first := begin(threadN(1), "").prompt("a walrus")
			kept := first.Len()
			h.rollout(threadN(1), first.prompt("an undone walrus").String())
			q := node.SearchQuery{SessionID: threadN(1), Search: "walrus"}
			q.After = h.search(q).End
			end := h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).End

			fork := begin(threadN(2), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":2,"end_byte_offset":%d}`, threadN(1), offset(kept)))
			fork.ordinal = 3
			h.rollout(threadN(2), fork.prompt("a new walrus").String())
			q.SessionID = threadN(2)
			if got := h.search(q); !got.Reset || !slices.Equal(matched(got), []string{"1.0", "3.0"}) {
				t.Errorf("searched: %+v", got)
			}
			if tr := h.transcript(node.TranscriptQuery{SessionID: threadN(2), After: end}); !tr.Reset || len(tr.Records) != 2 {
				t.Errorf("followed: %+v", tr)
			}
		})
	}
}

// A record opens though a line after it can't be read.
func TestTranscriptAroundPastADamagedLine(t *testing.T) {
	h := newHome(t)
	parent := begin(threadN(1), "")
	for range 3000 {
		parent.prompt("one of many")
	}
	h.rollout(threadN(1), parent.String())
	fork := begin(threadN(2), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":3001,"end_byte_offset":%d}`, threadN(1), parent.Len()))
	fork.ordinal = 3002
	fork.prompt("a walrus").WriteString("\n{\n")
	h.rollout(threadN(2), fork.prompt("the last").String())
	at := h.search(node.SearchQuery{SessionID: threadN(2), Search: "walrus"}).Matches[0].Record
	if tr := h.transcript(node.TranscriptQuery{SessionID: threadN(2), At: at, Limit: 4}); tr.Reset || !slices.Contains(showAll(tr.Records), "prompt: a walrus") {
		t.Errorf("around %s: %+v", at, tr)
	}
}

// A compressed fork whose beginning isn't held is searched as far back as its
// pages go: not on into its parent.
func TestSearchStopsWhereAHistoryIsCut(t *testing.T) {
	h := newHome(t)
	parent := begin(threadN(1), "").prompt("the parent's walrus")
	h.rollout(threadN(1), parent.String())
	fork := begin(threadN(2), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":2,"end_byte_offset":%d}`, threadN(1), parent.Len()))
	fork.ordinal = 3
	fork.prompt("a lost walrus")
	for filler := strings.Repeat("x", maxLine/2); fork.Len() < 2*unpackedBytes+maxLine; {
		fork.line("compacted", fmt.Sprintf(`{"message":%q}`, filler))
	}
	h.packed(threadN(2), fork.prompt("the last walrus").String())
	got := h.search(node.SearchQuery{SessionID: threadN(2), Search: "walrus"})
	if got.Total != 1 || got.More || got.End == "" {
		t.Errorf("%+v", got)
	}
}

// A call's line is one line, and short, whatever its arguments are named.
func TestCallShownOnOneLine(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").
		item(itemMCP, fmt.Sprintf(`,"server":"probe","tool":"t","status":"completed","arguments":{%q:"v"}`, "a\x1b[31m\n"+strings.Repeat("n", 3000))).
		item(itemMCP, fmt.Sprintf(`,"server":"probe","tool":"t","status":"completed","arguments":{"q":%q}`, strings.Repeat(`"`, 300))).String())
	for _, r := range h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).Records {
		if in := r.Tool.Input; strings.ContainsAny(in, "\x1b\n") || len([]rune(in)) > inputRunes {
			t.Errorf("%d runes: %.80q", len([]rune(in)), in)
		}
	}
}

func TestSearchPastWhatItReads(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").prompt("walrus "+strings.Repeat("y", maxLine)).prompt("a walrus").String())
	if got := h.search(node.SearchQuery{SessionID: threadN(1), Search: "walrus"}); got.TooLong != 1 || !slices.Equal(matched(got), []string{"2.0"}) {
		t.Errorf("a line too long: %+v", got)
	}
	h.rollout(threadN(2), strings.Replace(begin(threadN(2), "").prompt("walrus").String(), `"paginated"`, `"legacy"`, 1))
	q := node.SearchQuery{SessionID: threadN(2), Search: "walrus"}
	if got := h.search(q); got.Total != 0 || got.Missing || got.End == "" {
		t.Errorf("the older format: %+v", got)
	}
	if q.Search = "migrate-rollouts"; h.search(q).Total != 1 {
		t.Error("the older format's notice isn't found")
	}
}

// A window around a record has it with as many before as after, in a fork's parent
// too, and goes on both ways.
func TestTranscriptAround(t *testing.T) {
	h := recordedHome(t)
	h.append(h.path(forkThread), (&script{ordinal: 200}).prompt("my own").String())
	all := h.transcript(node.TranscriptQuery{SessionID: forkThread}).Records
	const limit = 4
	for i, r := range all {
		tr := h.transcript(node.TranscriptQuery{SessionID: forkThread, At: r.ID, Limit: limit})
		at := slices.IndexFunc(tr.Records, func(o model.Record) bool { return o.ID == r.ID })
		if at < 0 || tr.Reset || at != min(i, limit/2-1) {
			t.Errorf("around %s, the %dth: at %d of %v, reset %v", r.ID, i, at, showAll(tr.Records), tr.Reset)
			continue
		}
		var got []model.Record
		for start := tr.Start; start != ""; {
			page := h.transcript(node.TranscriptQuery{SessionID: forkThread, Before: start, Limit: limit})
			got, start = append(page.Records, got...), page.Start
		}
		got = append(got, tr.Records...)
		for more, end := tr.More, tr.End; more; {
			page := h.transcript(node.TranscriptQuery{SessionID: forkThread, After: end, Limit: limit})
			if page.Reset {
				t.Fatalf("on from %s: reset", end)
			}
			got, more, end = append(got, page.Records...), page.More, page.End
		}
		equalLines(t, showAll(got), showAll(all))
	}
	if tr := h.transcript(node.TranscriptQuery{SessionID: forkThread, At: "99999.0", Limit: 2}); !tr.Reset || len(tr.Records) != 2 {
		t.Errorf("around none: %+v", tr)
	}
	for _, q := range []node.TranscriptQuery{{At: "x"}, {At: "1"}, {At: "-1.0"}, {At: "1.0", After: forkThread + ".0"}} {
		q.SessionID = forkThread
		if _, err := h.read.Read(t.Context(), q); !errors.Is(err, node.ErrBadCursor) {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

func TestCommandOutputAround(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").ended("exec-1", "make", numbered(0, 250)).String())
	q := node.TranscriptQuery{SessionID: threadN(1), Item: "exec-1", At: "100.0", Limit: 10}
	tr := h.transcript(q)
	if len(tr.Records) != 10 || tr.Records[5].Text != "line 100" || !tr.More || tr.Start == "" || tr.Reset {
		t.Errorf("%+v", tr)
	}
	if q.At = "250.0"; !h.transcript(q).Reset {
		t.Error("around a line it doesn't have: not reset")
	}
}

var _ harness.Finds = (*Adapter)(nil)
