package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// show is a record on one line: its kind, its text or call, and "=" with
// the call's result.
func show(r model.Record) string {
	if r.Tool == nil {
		if r.Notice != "" {
			return string(r.Notice) + ": " + r.Text
		}
		return string(r.Kind) + ": " + r.Text
	}
	s := r.Tool.Name + "(" + r.Tool.Input + ")"
	if r.Tool.Result.Error {
		s += " failed"
	}
	if r.Tool.Result.Lines > 0 {
		s += " = " + strings.Join(r.Tool.Result.Head, "|")
	}
	return s
}

func showAll(records []model.Record) []string {
	out := make([]string, 0, len(records))
	for _, r := range records {
		out = append(out, show(r))
	}
	return out
}

func equalLines(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func (h *testHome) transcript(q node.TranscriptQuery) model.Transcript {
	h.t.Helper()
	tr, err := h.read.Read(h.t.Context(), q)
	if err != nil {
		h.t.Fatal(err)
	}
	return tr
}

var rootRecords = []string{
	"prompt: fake words 84",
	"text: fake words 85",
	"spawn_agent(fake prompt 89) = Fakename: pending init",
	"wait(Fakename) = Fakename: completed|fake last agent message 92",
	"text: fake words 96",
	"prompt: fake words 100",
	"text: fake words 101",
	"request_user_input(fake question 105) = fake answer 106",
	"text: fake words 109",
	"compacted: Conversation compacted",
	"prompt: fake words 113",
	"text: fake words 114",
	"prompt: fake words 117",
	"text: fake words 118",
	"prompt: fake words 122",
	"Bash(sleep 12)",
	"text: fake words 125",
}

func TestTranscriptOfRecordedThreads(t *testing.T) {
	h := recordedHome(t)
	for _, tt := range []struct {
		thread, item string
		want         []string
	}{
		{thread: turnsThread, want: []string{
			"prompt: fake words 3",
			"text: fake words 4",
			"prompt: fake words 8",
			"text: fake words 9",
			"text: fake words 13\n\nfake title 14\n- fake option 1\n- fake option 2",
			"text: fake words 16",
			"Bash(echo fake; sleep 45) = fake output",
			"prompt: fake words 20",
			"text: fake words 21",
			"Bash(curl -sI https://fake.example) failed = fake output",
			"text: fake words 25",
			"prompt: fake words 29",
			"text: fake words 30",
			"Bash(curl -sI https://fake.example) = fake output",
			"text: fake words 34",
			"prompt: fake words 39",
			"error: fake message 40",
			"prompt: fake words 43",
			"text: fake words 44",
			"interrupted: interrupted by you",
			"Bash(sleep 60)",
		}},
		{thread: rootThread, want: rootRecords},
		{thread: forkThread, want: rootRecords}, // it says nothing of its own yet
		{thread: rootThread, item: childThread, want: []string{
			"prompt: fake words 130",
			"text: fake words 131",
			"Bash(sleep 5)",
			"text: fake words 135",
		}},
		{thread: killedThread, want: []string{
			"prompt: fake words 140",
			"text: fake words 141",
			"probe - ping (MCP)() = fake words 145",
			"Bash(touch fake.txt) failed = fake output",
			"text: fake words 149",
			"prompt: fake words 153",
			"text: fake words 154",
		}},
	} {
		tr := h.transcript(node.TranscriptQuery{SessionID: tt.thread, Item: tt.item})
		equalLines(t, showAll(tr.Records), tt.want)
		if tr.Missing || tr.Reset || tr.Start != "" || tr.End == "" || tr.SessionID != tt.thread || tr.Item != tt.item {
			t.Errorf("%s: %+v", tt.thread, tr)
		}
	}
}

func TestTranscriptMissing(t *testing.T) {
	h := recordedHome(t)
	h.rollout(threadN(1), `{"timestamp":"2026-01-02T13:00:00Z","type":"session_me`) // Codex is still writing it
	h.rollout(threadN(2), "")
	for _, q := range []node.TranscriptQuery{
		{SessionID: threadN(1)},
		{SessionID: threadN(2)},
		{SessionID: threadN(3)},
		{SessionID: "../../auth"},
		{SessionID: rootThread, Item: threadN(3)},
		{SessionID: turnsThread, Item: childThread}, // another thread's subagent
	} {
		if tr := h.transcript(q); !tr.Missing || len(tr.Records) != 0 {
			t.Errorf("%+v: %+v", q, tr)
		}
	}
}

// replied is the message that passes on answers of yours, as Codex writes it.
func replied(answers string) string { return "<" + answerTag + "\n" + answers + "\n</" + answerTag }

// Every kind of item attn shows, in the shapes Codex's source gives those no
// recorded thread has.
func TestRecordsOfItems(t *testing.T) {
	long := strings.Repeat("y", recordRunes+1)
	for _, tt := range []struct {
		name string
		line func(*script)
		want []string
	}{
		{name: "a prompt an editor added to", line: func(s *script) { s.prompt("# Context\nopen.go\n## My request for Codex:\nfix it") }, want: []string{"prompt: fix it"}},
		{name: "a question that doesn't wait, in the message's text", line: func(s *script) {
			s.item(itemWords, `,"content":[{"type":"Text","text":"Tea or coffee?\n- tea\n- coffee"}],"questions":[{"title":"Tea or coffee?","options":["tea","coffee"]}]`)
		}, want: []string{"text: Tea or coffee?\n- tea\n- coffee"}},
		{name: "a question that doesn't wait, apart from it", line: func(s *script) {
			s.item(itemWords, `,"content":[],"questions":[{"title":"Tea or coffee?","options":["tea","coffee"]},{"title":"Why?"}]`)
		}, want: []string{"text: Tea or coffee?\n- tea\n- coffee\n\nWhy?"}},
		{name: "your answer to one", line: func(s *script) { s.prompt(replied(`{"questionItemId":"q","question":"Tea?","answer":"yes"}`)) }, want: []string{"request_user_input_async(Tea?) = yes"}},
		{name: "your answers to two", line: func(s *script) {
			s.prompt(replied(`[{"question":"Tea?","answer":"yes"},{"question":"Milk?","answer":"no"}]`))
		}, want: []string{"request_user_input_async(Tea?) = yes", "request_user_input_async(Milk?) = no"}},
		{name: "your answer, which an editor added to", line: func(s *script) {
			s.prompt("# Context from my IDE setup:\nopen.go\n## My request for Codex:\n" + replied(`{"question":"Tea?","answer":"yes"}`))
		}, want: []string{"request_user_input_async(Tea?) = yes"}},
		{name: "an answer in another form", line: func(s *script) { s.prompt(replied("Tea")) }, want: []string{"request_user_input_async() = Tea"}},
		{name: "an answer in another form of JSON", line: func(s *script) { s.prompt(replied(`{"said":"Tea"}`)) }, want: []string{`request_user_input_async() = {"said":"Tea"}`}},
		{name: "a prompt with an image", line: func(s *script) {
			s.item(itemPrompt, `,"content":[{"type":"text","text":"look"},{"type":"local_image","path":"/x.png"}]`)
		}, want: []string{"prompt: look\n[image]"}},
		{name: "a plan", line: func(s *script) { s.item(itemPlan, `,"text":"1. do it"`) }, want: []string{"text: 1. do it"}},
		{name: "an edit", line: func(s *script) {
			s.item(itemEdit, `,"status":"completed","changes":{"/Users/test/projects/proj-1/b.go":{"type":"add","content":"x"},"/etc/a":{"type":"delete","content":"x"}}`)
		}, want: []string{"apply_patch(/etc/a, b.go)"}},
		{name: "an edit declined", line: func(s *script) {
			s.item(itemEdit, `,"status":"declined","changes":{"/Users/test/projects/proj-1/b.go":{"type":"update","unified_diff":"x"}}`)
		}, want: []string{"apply_patch(b.go) failed = declined"}},
		{name: "a command that failed without a word", line: func(s *script) {
			s.item(itemCommand, `,"status":"failed","command":["/bin/zsh","-lc","false\ntrue"],"exit_code":1,"aggregated_output":""`)
		}, want: []string{"Bash(false …) failed = exit status 1"}},
		{name: "a command no shell ran", line: func(s *script) {
			s.item(itemCommand, `,"status":"completed","command":["ls","-l"],"exit_code":0,"aggregated_output":"a\nb\n"`)
		}, want: []string{"Bash(ls -l) = a|b"}},
		{name: "an MCP tool that failed", line: func(s *script) {
			s.item(itemMCP, `,"status":"failed","server":"docs","tool":"find","arguments":{"n":3,"q":"fake"},"error":{"message":"no such page"}`)
		}, want: []string{`docs - find (MCP)(q="fake") failed = no such page`}},
		{name: "an MCP tool whose result is an error", line: func(s *script) {
			s.item(itemMCP, `,"status":"completed","server":"docs","tool":"find","arguments":null,"result":{"content":[{"type":"text","text":"bad"}],"isError":true}`)
		}, want: []string{"docs - find (MCP)() failed = bad"}},
		{name: "a tool of a client's", line: func(s *script) {
			s.item(itemTool, `,"status":"completed","tool":"lookup","arguments":{"q":"fake"},"content_items":[{"type":"inputText","text":"found"}]`)
		}, want: []string{`lookup(q="fake") = found`}},
		{name: "a subagent that failed", line: func(s *script) {
			s.item(itemAgents, fmt.Sprintf(`,"status":"completed","tool":"wait","receiver_agents":[{"thread_id":%q}],"agents_states":{%q:{"errored":"it broke"}}`, childThread, childThread))
		}, want: []string{"wait(" + childThread + ") = " + childThread + ": errored|it broke"}},
		{name: "a subagent's word", line: func(s *script) {
			s.item(itemAgent, fmt.Sprintf(`,"kind":"interrupted","agent_thread_id":%q,"agent_path":"/root/fake"`, childThread))
		}, want: []string{"task: subagent /root/fake interrupted"}},
		{name: "a web search", line: func(s *script) { s.item(itemSearch, `,"query":"fake"`) }, want: []string{"WebSearch(fake)"}},
		{name: "a web search by the extension", line: func(s *script) { s.item(itemExtension, `,"kind":"web.search","query":"fake"`) }, want: []string{"WebSearch(fake)"}},
		{name: "an image looked at", line: func(s *script) { s.item(itemImage, `,"path":"file:///Users/test/projects/proj-1/a%20b.png"`) }, want: []string{"view_image(a b.png)"}},
		{name: "an image made", line: func(s *script) { s.item(itemMade, `,"status":"completed","revised_prompt":"a fake cat"`) }, want: []string{"image_generation(a fake cat)"}},
		{name: "an image not made", line: func(s *script) { s.item(itemMade, `,"status":"failed","revised_prompt":"a fake cat"`) }, want: []string{"image_generation(a fake cat) failed"}},
		{name: "an image made by the extension", line: func(s *script) {
			s.item(itemExtension, `,"kind":"image_gen.generation","status":"completed","revisedPrompt":"a fake cat"`)
		}, want: []string{"image_generation(a fake cat)"}},
		{name: "a review", line: func(s *script) { s.item(itemReview, `,"user_facing_hint":"current changes"`) }, want: []string{"info: code review started: current changes"}},
		{name: "a review of nothing named", line: func(s *script) { s.item(itemReview, "") }, want: []string{"info: code review started"}},
		{name: "a turn a new one replaced", line: func(s *script) { s.event(typeTurnAborted, `,"reason":"replaced"`) }, want: []string{"interrupted: interrupted: replaced"}},
		{name: "an error without words", line: func(s *script) {
			s.event(typeTurnComplete, `,"error":{"message":"","codex_error_info":"server_overloaded"}`)
		}, want: []string{"error: error: overloaded"}},
		{name: "a prompt too long", line: func(s *script) { s.prompt(long) }, want: []string{"prompt: " + long[1:]}},
		{name: "a prompt too long to decode", line: func(s *script) { s.prompt(strings.Repeat("y", maxLine)) }, want: []string{"info: a message or tool call of 1 MB, too long to show"}},
		{name: "reasoning", line: func(s *script) { s.item("Reasoning", `,"summary_text":["PLANTED"]`) }},
		{name: "an item of an unknown type", line: func(s *script) { s.item("Dream", `,"text":"PLANTED"`) }},
		{name: "a line of an unknown type", line: func(s *script) { s.line("dream", `{"type":"dreamt","text":"PLANTED"}`) }},
	} {
		h := newHome(t)
		s := begin(threadN(1), "")
		tt.line(s)
		h.rollout(threadN(1), s.String())
		got := showAll(h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).Records)
		if tt.name == "a prompt too long" {
			got[0] = strings.Replace(got[0], "…", "y", 1)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: %.200q, want %.200q", tt.name, got, tt.want)
		}
	}
}

// Paging back from the end comes to the beginning, each record once, in a
// fork's parent too.
func TestTranscriptPages(t *testing.T) {
	h := recordedHome(t)
	more := script{ordinal: 200}
	h.append(h.path(forkThread), more.prompt("my own").String())
	want := append(slices.Clone(rootRecords), "prompt: my own")
	for _, limit := range []int{1, 3, 100, maxPage + 1} {
		var got []string
		ids := map[string]bool{}
		before := ""
		for pages := 0; ; pages++ {
			tr := h.transcript(node.TranscriptQuery{SessionID: forkThread, Before: before, Limit: limit})
			for _, r := range tr.Records {
				if ids[r.ID] {
					t.Fatalf("record %s twice", r.ID)
				}
				ids[r.ID] = true
			}
			got = append(showAll(tr.Records), got...)
			if tr.Start == "" {
				break
			}
			if before = tr.Start; pages > 200 {
				t.Fatal("paging never ends")
			}
		}
		equalLines(t, got, want)
	}
}

func TestTranscriptCursors(t *testing.T) {
	h := recordedHome(t)
	for _, q := range []node.TranscriptQuery{
		{Before: "x"}, {Before: turnsThread}, {After: turnsThread + ".-1"}, {After: "../x.1"}, {Before: turnsThread + ".0", After: turnsThread + ".0"},
	} {
		q.SessionID = turnsThread
		if _, err := h.read.Read(t.Context(), q); !errors.Is(err, node.ErrBadCursor) {
			t.Errorf("%+v: %v", q, err)
		}
	}
	// One of a rollout this thread doesn't have, or that points nowhere, is
	// answered with the end.
	for _, q := range []node.TranscriptQuery{
		{Before: rootThread + ".0"}, {After: rootThread + ".0"}, {Before: turnsThread + ".7"}, {After: turnsThread + ".7"}, {After: turnsThread + ".99999999"},
	} {
		q.SessionID, q.Limit = turnsThread, 2
		tr := h.transcript(q)
		if !tr.Reset || len(tr.Records) != 2 || tr.End == "" {
			t.Errorf("%+v: %+v", q, tr)
		}
	}
}

func TestTranscriptFollows(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").prompt("one")
	h.rollout(threadN(1), s.String())
	end := h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).End

	if tr := h.transcript(node.TranscriptQuery{SessionID: threadN(1), After: end}); len(tr.Records) != 0 || tr.End != end || tr.Reset {
		t.Errorf("nothing new: %+v", tr)
	}
	written := s.Len()
	s.words("two").words("three")
	h.append(h.path(threadN(1)), s.String()[written:s.Len()-10]) // the last half written
	tr := h.transcript(node.TranscriptQuery{SessionID: threadN(1), After: end, Wait: time.Minute})
	equalLines(t, showAll(tr.Records), []string{"text: two"})
	h.append(h.path(threadN(1)), s.String()[s.Len()-10:])
	tr = h.transcript(node.TranscriptQuery{SessionID: threadN(1), After: tr.End, Wait: time.Minute})
	equalLines(t, showAll(tr.Records), []string{"text: three"})
}

// A read that waits returns what comes, and gives up when its caller does,
// or as its thread goes.
func TestTranscriptWaits(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").prompt("one")
	h.rollout(threadN(1), s.String())
	q := node.TranscriptQuery{SessionID: threadN(1), After: h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).End, Wait: maxWait}

	type answer struct {
		model.Transcript
		err error
	}
	wait := func(ctx context.Context) <-chan answer {
		got := make(chan answer, 1)
		go func() {
			tr, err := h.read.Read(ctx, q)
			got <- answer{tr, err}
		}()
		for h.read.waiting.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		return got
	}
	ctx, cancel := context.WithCancel(t.Context())
	got := wait(ctx)
	cancel()
	if a := <-got; !errors.Is(a.err, context.Canceled) {
		t.Errorf("cancelled: %v", a.err)
	}
	got = wait(t.Context())
	written := s.Len()
	h.append(h.path(threadN(1)), s.words("two").String()[written:])
	if a := <-got; a.err != nil || len(a.Records) != 1 {
		t.Errorf("grown: %+v", a)
	}
	q.After = h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).End
	got = wait(t.Context())
	h.remove(h.path(threadN(1)))
	if a := <-got; a.err != nil || !a.Missing {
		t.Errorf("gone: %+v", a)
	}
	if n := h.read.waiting.Load(); n != 0 {
		t.Errorf("%d reads still count as waiting", n)
	}
}

func TestTranscriptRefusesTooManyWaiting(t *testing.T) {
	h := recordedHome(t)
	h.read.waiting.Store(maxWaiting)
	q := node.TranscriptQuery{SessionID: turnsThread, After: h.transcript(node.TranscriptQuery{SessionID: turnsThread}).End, Wait: time.Minute}
	for range 3 {
		if _, err := h.read.Read(t.Context(), q); !errors.Is(err, node.ErrBusy) {
			t.Fatalf("err = %v", err)
		}
	}
	if n := strings.Count(h.log.String(), "refused"); n != 1 {
		t.Errorf("the log says so %d times:\n%s", n, h.log.String())
	}
	if n := h.read.waiting.Load(); n != maxWaiting {
		t.Errorf("waiting = %d after refusals", n)
	}
}

// A fork whose parent is gone or damaged shows what is its own, and one of a
// chain that never ends stops.
func TestForkWhoseHistoryIsLost(t *testing.T) {
	h := newHome(t)
	base := func(id string) string {
		return fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":9,"end_byte_offset":0}`, id)
	}
	h.rollout(threadN(1), begin(threadN(1), base(threadN(2))).prompt("mine").String())
	h.rollout(threadN(3), begin(threadN(3), base(threadN(4))).prompt("three").String())
	h.rollout(threadN(4), begin(threadN(4), base(threadN(3))).prompt("four").String())
	h.rollout(threadN(5), begin(threadN(5), base(threadN(6))).prompt("five").String())
	h.write(h.path(threadN(6))+packedExt, "not zstd")
	for id, want := range map[string]int{threadN(1): 1, threadN(3): maxParts, threadN(5): 1} {
		if tr := h.transcript(node.TranscriptQuery{SessionID: id}); len(tr.Records) != want || tr.Start != "" {
			t.Errorf("%s: %d records, start %q", id, len(tr.Records), tr.Start)
		}
		f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: id})
		if err != nil || !f.Partial {
			t.Errorf("%s: partial %v, %v", id, f.Partial, err)
		}
	}
}

// A fork shows its parent only as far as it was forked, however its base
// says where that was.
func TestForkStopsWhereItWasForked(t *testing.T) {
	h := newHome(t)
	parent := begin(threadN(1), "").prompt("one")
	at := parent.Len()
	parent.prompt("two")
	h.rollout(threadN(1), parent.String())
	for i, offset := range []int{at, 0, at + 5, 1 << 30} {
		id := threadN(10 + i)
		h.rollout(id, begin(id, fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":2,"end_byte_offset":%d}`, threadN(1), offset)).String())
		equalLines(t, showAll(h.transcript(node.TranscriptQuery{SessionID: id}).Records), []string{"prompt: one"})
	}
}

// What a subagent was given of its parent's history isn't its own.
func TestSubagentShowsItsOwn(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), `,"subagent_history_start_ordinal":2`).prompt("its parent's").prompt("its own").String())
	equalLines(t, showAll(h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).Records), []string{"prompt: its own"})
}

func TestTranscriptInTheOlderFormat(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), strings.Replace(begin(threadN(1), "").prompt("x").String(), `"paginated"`, `"legacy"`, 1))
	equalLines(t, showAll(h.transcript(node.TranscriptQuery{SessionID: threadN(1)}).Records), []string{"info: " + oldFormat})
}

// A transcript reads the same once its rollout is compressed, by the same
// cursors, and again once it isn't.
func TestTranscriptCompressed(t *testing.T) {
	h := recordedHome(t)
	plain := h.transcript(node.TranscriptQuery{SessionID: turnsThread, Limit: 5})
	h.remove(h.path(turnsThread))
	h.packed(turnsThread, fixture(t, "rollouts-0.180.0/turns.jsonl"))
	packed := h.transcript(node.TranscriptQuery{SessionID: turnsThread, Limit: 5})
	equalLines(t, showAll(packed.Records), showAll(plain.Records))
	if packed.Start != plain.Start || packed.End != plain.End {
		t.Errorf("cursors %s %s, were %s %s", packed.Start, packed.End, plain.Start, plain.End)
	}
	if tr := h.transcript(node.TranscriptQuery{SessionID: turnsThread, After: packed.End, Wait: 1}); tr.Reset || tr.Missing {
		t.Errorf("following it: %+v", tr)
	}
}

// A rollout that goes, or is cut short, while it is read gives what was
// read of it, and no error.
func TestRolloutThatVanishesMidRead(t *testing.T) {
	h := recordedHome(t)
	all, err := h.read.rollouts()
	if err != nil {
		t.Fatal(err)
	}
	opened, err := all.open(turnsThread)
	if err != nil {
		t.Fatal(err)
	}
	h.remove(h.path(turnsThread))
	if w, err := opened.lastPage(t.Context(), 100); err != nil || len(w.records) != 21 {
		t.Errorf("removed once open: %d records, %v", len(w.records), err)
	}
	if _, err := all.open(turnsThread); err == nil {
		t.Error("removed before it was open: no error")
	}
	if err := opened.close(); err != nil {
		t.Fatal(err)
	}

	if opened, err = all.open(rootThread); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(h.path(rootThread), 30_000); err != nil {
		t.Fatal(err)
	}
	if w, err := opened.lastPage(t.Context(), 100); err != nil || len(w.records) == 0 || len(w.records) >= len(rootRecords) {
		t.Errorf("cut short once open: %d records, %v", len(w.records), err)
	}
	if err := opened.close(); err != nil {
		t.Fatal(err)
	}
}

// Wherever a rollout ends, as it is written or after a crash, every read of
// it is an answer.
func TestRolloutCutAnywhere(t *testing.T) {
	for _, name := range []string{"turns", "root"} {
		content := fixture(t, "rollouts-0.180.0/"+name+".jsonl")
		h := newHome(t)
		for n := 0; n < len(content); n += 1499 {
			h.rollout(threadN(1), content[:n])
			missing := !strings.Contains(content[:n], "\n")
			tr := h.transcript(node.TranscriptQuery{SessionID: threadN(1)})
			s, err := h.read.Status(t.Context(), threadN(1))
			if err != nil {
				t.Fatal(err)
			}
			w := h.work(node.WorkQuery{SessionID: threadN(1)})
			f, err := h.read.Facts(t.Context(), node.FactsQuery{SessionID: threadN(1)})
			if err != nil {
				t.Fatal(err)
			}
			if tr.Missing != missing || s.Missing != missing || w.Missing != missing || f.Missing != missing {
				t.Errorf("%s cut at %d: missing %v %v %v %v, want %v", name, n, tr.Missing, s.Missing, w.Missing, f.Missing, missing)
			}
		}
	}
}
