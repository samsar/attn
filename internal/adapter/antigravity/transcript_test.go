package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The conversations of the fixtures, whose own ids their lines have.
const (
	convMain  = "00000002-0000-4000-8000-953ccece723c"
	convChild = "00000003-0000-4000-8000-5b354c474146"
)

// fixtures are the transcripts agy 1.6.4 wrote, but for the subagent's.
var fixtures = []string{"background-and-subagent", "blocked-and-killed", "question-approvals-canceled", "rewind-or-compaction", "tools-canceled"}

// shelf is a home of agy's with the transcripts a test puts there. What it reads has
// limits of time. So a test that looks at an agent's use, or reads much at once, does so
// in a bubble, where it takes no time to work, on a slow machine either.
type shelf struct {
	*transcripts
	t *testing.T
	// log is what the reader logged.
	log *bytes.Buffer
}

func newShelf(t *testing.T) shelf {
	t.Helper()
	log := &bytes.Buffer{}
	return shelf{t: t, log: log, transcripts: newTranscripts(Config{
		Home: t.TempDir(), Stat: os.Stat, lookLimit: lookLimit,
		Log: slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "transcripts", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// linesOf are text's, each with its newline.
func linesOf(text string) []string {
	return slices.Collect(strings.Lines(text))
}

// put writes text at the end of conversation id's transcript.
func (s shelf) put(id, text string) {
	s.t.Helper()
	s.append(s.transcriptPath(id), text)
}

func (s shelf) append(path, text string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = f.WriteString(text)
	if err := errors.Join(err, f.Close()); err != nil {
		s.t.Fatal(err)
	}
}

func (s shelf) page(q node.TranscriptQuery) model.Transcript {
	s.t.Helper()
	got, err := s.Read(context.Background(), q)
	if err != nil {
		s.t.Fatal(err)
	}
	return got
}

// shown is each of records in a line, as a test writes it.
func shown(records []model.Record) []string {
	out := make([]string, 0, len(records))
	for _, r := range records {
		words := string(r.Kind)
		if r.Notice != "" {
			words = string(r.Notice)
		}
		if r.Tool == nil {
			text := strings.ReplaceAll(r.Text, "\n", " / ")
			out = append(out, words+": "+text[:min(len(text), 60)])
			continue
		}
		result := "…"
		if a := r.Tool.Result; a != nil {
			result = a.Summary()
			if a.Error {
				result = "FAILED " + result
			}
		}
		out = append(out, r.Tool.Name+"("+r.Tool.Input+") = "+result)
	}
	return out
}

func wantShown(t *testing.T, what string, got []model.Record, want ...string) {
	t.Helper()
	if lines := shown(got); !slices.Equal(lines, want) {
		t.Errorf("%s:\n  %s\nwant\n  %s", what, strings.Join(lines, "\n  "), strings.Join(want, "\n  "))
	}
}

// What agy wrote is shown as it went: what was canceled or refused, a command
// that went to the background, and a call agy was killed at. A rewind takes back
// what came after it, and a fork says where its earlier part is.
func TestWhatATranscriptShows(t *testing.T) {
	const (
		counted  = "text: one / two / three / four / five / six / seven / eight / nine"
		reopened = "info: agy was opened again: its subagents and background commands "
		blocked  = "error: An answer was blocked, in words made up"
	)
	want := map[string][]string{
		"background-and-subagent": {
			"prompt: Do these three things in order: / 1. Ask me one multiple-cho",
			"ask_question(Red or blue?) = A1: Red",
			"run_command(touch a.txt) = (no output)",
			"text: ok",
			"prompt: Count from 1 to 400 in English words, one per line, no tools",
			counted, "interrupted: interrupted",
			"prompt: Do this without waiting for any of it to finish: / 1. Run th",
			reopened,
			"run_command(sleep 40) = running in the background as task-11",
			"invoke_subagent(Run the shell command `touch b.txt`, then reply with the word done.) = started, and will say when it is done",
			"text: started",
			"task: a subagent says: done",
			"text: The subagent completed its task (`done`).",
			"task: task-11 finished with result: / Duration: 40s / Command exit",
			"text: The background `sleep 40` task finished with exit code 0.",
		},
		"blocked-and-killed": {
			"prompt: Do exactly this, in order, without comments. 1. With your fi",
			"write_file(/Users/you/agy-home/work/a.txt) = Created file.",
			"edit_file(/Users/you/agy-home/work/a.txt) = Made 1 replacement in /Users/you/agy-home/work/a.txt starting at line 1 (+1/-1 lines).",
			"run_command(for i in 1 2 3; do echo line $i; sleep 1; done; sleep 601) = running in the background as task-6",
			counted, "error: the filter blocked it, and here is why, in words made up", blocked,
			"text: one / two / three / four / five / six / seven", "error: the filter blocked it, and here is why, in words made up", blocked,
			"text: The numbers were blocked, so I left them out.",
			"prompt: Answer only: y",
			"text: y",
			"prompt: Start one subagent of type self with this task: \"Write a lon",
			"invoke_subagent(Write a long story about a parrot, all in one answer.) = started, and will say when it is done",
			"text: started",
			"prompt: Answer only: d",
			reopened,
			"text: d",
			"prompt: Run `sleep 5` in the background. Then write a story, and in ",
			"run_command(sleep 5) = running in the background as task-23",
			"text: A keeper found a parrot on the stairs. /  / It stayed for th",
			"run_command(echo end) = end",
			"task: task-23 finished with result: / Duration: 5s / Command exite",
			"text: Done.",
		},
		"question-approvals-canceled": {
			"prompt: Ask me one multiple-choice question with your question tool:",
			"ask_question(A or B?) = A1: A",
			"run_command(touch f1.txt) = (no output)",
			"run_command(touch f2.txt) = FAILED canceled",
			"prompt: Run the shell command `touch f3.txt`.",
			"run_command(touch f3.txt) = FAILED canceled",
			"prompt: Run the shell command `echo hi`, then count from 1 to 400 in",
			"run_command(echo hi) = FAILED canceled",
			"prompt: Run the shell command `touch f4.txt`.",
			"run_command(touch f4.txt) = FAILED no result: agy ended before there was one",
			"prompt: Count from 1 to 400 in English words, one per line, no tools",
			reopened, counted, "interrupted: interrupted",
			"prompt: Run the shell command `touch f4.txt`.",
			"run_command(touch f4.txt) = …",
		},
		"rewind-or-compaction": {
			"info: what came before this is in the conversation it was forked f",
			"prompt: First ask me one multiple-choice question with your question",
			"ask_question(A or B?) = A1: User Skipped",
			"run_command(touch h.txt) = FAILED canceled",
			"prompt: Count from 1 to 400 in English words, one per line, no tools",
		},
		"tools-canceled": {
			"prompt: Run the shell command: touch c.txt . If it is refused, run: ",
			"run_command(touch c.txt) = FAILED no result: agy ended before there was one",
			"prompt: Run these as two separate shell commands, one after the othe",
			reopened,
			"run_command(touch e.txt) = (no output)",
			"run_command(touch g.txt) = FAILED canceled",
		},
	}
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			s := newShelf(t)
			s.put(convMain, fixture(t, name))
			got := s.page(node.TranscriptQuery{SessionID: convMain})
			wantShown(t, name, got.Records, want[name]...)
			if got.Start != "" || got.End == "" || got.Reset || got.Missing {
				t.Errorf("start %q, end %q, reset %v, missing %v", got.Start, got.End, got.Reset, got.Missing)
			}
		})
	}
}

// A rewind shows once the prompt after it is written, and not before: the file
// says nothing of it until then. A refusal and a compaction are told as such.
func TestARewind(t *testing.T) {
	s := newShelf(t)
	all := linesOf(fixture(t, "rewind-or-compaction"))
	s.put(convMain, strings.Join(all[:7], ""))
	before := s.page(node.TranscriptQuery{SessionID: convMain})
	wantShown(t, "before the rewind", before.Records,
		"info: what came before this is in the conversation it was forked f",
		"prompt: First ask me one multiple-choice question with your question",
		"ask_question(A or B?) = A1: A",
		"run_command(touch h.txt) = FAILED refused by you",
		"prompt: /compact",
		"compacted: Conversation compacted")

	s.put(convMain, all[7])
	after := s.page(node.TranscriptQuery{SessionID: convMain, After: before.End})
	if !after.Reset {
		t.Error("a rewind past what a client has doesn't have it begin again")
	}
	wantShown(t, "after it", after.Records,
		"info: what came before this is in the conversation it was forked f",
		"prompt: First ask me one multiple-choice question with your question")
}

// A prompt typed while a reply is written comes after it, and what agy had to say
// meanwhile, that a command was killed, after that. A rewind to the prompt takes back
// all three. So it does for another agy's turn, once the first goes on without it.
func TestWhatCameMeanwhileAndARewind(t *testing.T) {
	s, c := newShelf(t), screen{}
	all := linesOf(fixture(t, "blocked-and-killed"))
	s.put(convMain, strings.Join(all[:15], ""))
	c.take(s.page(node.TranscriptQuery{SessionID: convMain}))
	kept := len(c.records) - 3
	wantShown(t, "before the rewind", c.records[kept:],
		"prompt: Answer only: x", "task: task-6 was canceled with result: / Tool execution was cancel", "text: x")
	for _, tt := range []struct {
		name string
		to   int // lines
		want []string
	}{
		{"after it", 17, []string{"prompt: Answer only: y", "text: y"}},
		{"another agy's turn", 20, []string{"prompt: Answer only: y", "text: y",
			"prompt: Answer only: b", "info: agy was opened again: its subagents and background commands ", "text: b"}},
		{"the first one's next", 21, []string{"prompt: Answer only: y", "text: y",
			"prompt: Start one subagent of type self with this task: \"Write a lon"}},
	} {
		s = newShelf(t)
		s.put(convMain, strings.Join(all[:tt.to], ""))
		wantShown(t, tt.name, s.page(node.TranscriptQuery{SessionID: convMain}).Records[kept:], tt.want...)
	}
}

// screen is a client that follows a transcript, as attn's own do.
type screen struct {
	records []model.Record
	end     string
	resets  int // how often it had to begin again
}

func (c *screen) take(got model.Transcript) {
	if got.Reset {
		c.records = nil
		c.resets++
	}
	for _, u := range got.Updates {
		i := slices.IndexFunc(c.records, func(r model.Record) bool { return r.ID == u.ID })
		if i >= 0 {
			c.records[i] = u
		}
	}
	c.records, c.end = append(c.records, got.Records...), got.End
}

// follow has c take in all that is new in conversation id. Where it has to begin
// again it gets the last page, and pages back for the others.
func (s shelf) follow(c *screen, id string, limit int) {
	s.t.Helper()
	for {
		got := s.page(node.TranscriptQuery{SessionID: id, After: c.end, Limit: limit})
		was := c.end
		c.take(got)
		if got.Reset && got.Start != "" {
			c.records = append(s.before(id, got.Start, limit), c.records...)
		}
		if c.end == was {
			return
		}
	}
}

// back is all of conversation id, read a page of limit at a time from its end.
func (s shelf) back(id string, limit int) []model.Record {
	s.t.Helper()
	return s.before(id, "", limit)
}

// before is all of conversation id that comes before start.
func (s shelf) before(id, start string, limit int) []model.Record {
	s.t.Helper()
	var all []model.Record
	for {
		got := s.page(node.TranscriptQuery{SessionID: id, Before: start, Limit: limit})
		if got.Reset {
			s.t.Fatal("a page's own start is refused")
		}
		all = append(slices.Clone(got.Records), all...)
		if start = got.Start; start == "" {
			return all
		}
	}
}

func same(t *testing.T, what string, got, want []model.Record) {
	t.Helper()
	g, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(g, w) && len(got)+len(want) > 0 {
		t.Fatalf("%s:\n  %s\nwant\n  %s", what, strings.Join(shown(got), "\n  "), strings.Join(shown(want), "\n  "))
	}
	ids := map[string]bool{}
	for _, r := range got {
		if ids[r.ID] {
			t.Fatalf("%s: two records are %s", what, r.ID)
		}
		ids[r.ID] = true
	}
}

// Each fixture, a line at a time and each line in two halves, shows the same to
// a client that follows it, to one that opens it then, and to one that pages
// back through it. Half a line is nothing yet.
func TestATranscriptAsItGrows(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			s, c := newShelf(t), screen{}
			for i, l := range linesOf(fixture(t, name)) {
				s.put(convMain, l[:len(l)/2])
				if i > 0 {
					had := c.end
					s.follow(&c, convMain, 0)
					if c.end != had {
						t.Fatalf("half of line %d was read", i)
					}
				}
				s.put(convMain, l[len(l)/2:])
				if i == 0 {
					c.take(s.page(node.TranscriptQuery{SessionID: convMain}))
				}
				s.follow(&c, convMain, 1+i%3)
				whole := s.page(node.TranscriptQuery{SessionID: convMain, Limit: maxPage})
				same(t, fmt.Sprintf("followed through line %d", i), c.records, whole.Records)
				same(t, fmt.Sprintf("paged back from line %d", i), s.back(convMain, 1+i%4), whole.Records)
			}
		})
	}
}

// stepLine is a line as agy writes it, with what a test says of it.
func stepLine(index int, kind, status, content string, more ...any) string {
	m := map[string]any{}
	for i := 0; i+1 < len(more); i += 2 {
		m[more[i].(string)] = more[i+1]
	}
	rest := ""
	if len(m) > 0 {
		b, err := json.Marshal(m)
		if err != nil {
			panic(err)
		}
		rest = "," + strings.TrimSuffix(strings.TrimPrefix(string(b), "{"), "}")
	}
	text, err := json.Marshal(content)
	if err != nil {
		panic(err)
	}
	at := time.Date(2026, 12, 24, 9, 0, index, 0, time.UTC).Format(time.RFC3339)
	return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":%q,"status":%q,"created_at":%q,"content":%s%s}`+"\n", index, kind, status, at, text, rest)
}

func calls(names ...string) []map[string]any {
	out := make([]map[string]any, len(names))
	for i, n := range names {
		out[i] = map[string]any{"name": n, "args": map[string]any{"CommandLine": n + " it"}}
	}
	return out
}

// A line of a kind attn doesn't know is passed over, but in the place of a
// call's result it is that, and one with an error tells all of it. So is a line that
// isn't a step, or isn't JSON, or has a field of another type.
func TestLinesAttnDoesntKnow(t *testing.T) {
	s := newShelf(t)
	s.put(convA, strings.Join([]string{
		stepLine(0, linePrompt, "DONE", "<USER_REQUEST>\ngo\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nsecret of agy's\n</ADDITIONAL_METADATA>"),
		stepLine(1, "EPHEMERAL_MESSAGE", "DONE", "for the model alone"),
		"not json at all\n", "{}\n", "\n", `{"type":"USER_INPUT","content":"no step"}` + "\n",
		stepLine(2, lineReply, "DONE", "", "tool_calls", calls("one", "two"), "thinking", "a thought"),
		stepLine(3, "RUN_COMMAND", "DONE", "Created At: now\nof another kind"),
		stepLine(4, lineResult, "DONE", "of its own"),
		stepLine(5, lineError, "ERROR", "", "error", "the model is overloaded\nand what it is to do"),
		stepLine(5, "NEW_KIND", "ERROR", "", "error", "exit status 1\nthe reason itself"),
		stepLine(6, lineResult, "DONE", "of no call"),
		`{"step_index":7,"type":"PLANNER_RESPONSE","status":4,"created_at":12,"content":"mistyped","input_tokens":"many"}` + "\n",
		stepLine(8, lineMessage, "DONE", "in a form of its own"),
	}, ""))
	got := s.page(node.TranscriptQuery{SessionID: convA})
	wantShown(t, "a transcript with unknown lines", got.Records,
		"prompt: go", "one(one it) = of another kind", "two(two it) = of its own",
		"error: the model is overloaded", "error: exit status 1 / the reason itself", "output: of no call", "text: mistyped")
}

// A failed reply's own words show once, whether or not it says why it failed.
func TestAFailedReply(t *testing.T) {
	for name, tt := range map[string]struct {
		more []any
		want []string
	}{
		"it says why":    {[]any{"error", "blocked"}, []string{"prompt: go", "text: half an ans", "error: blocked"}},
		"it says no why": {nil, []string{"prompt: go", "text: half an ans", "error: it failed"}},
	} {
		s := newShelf(t)
		s.put(convA, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "ERROR", "half an ans", tt.more...))
		wantShown(t, name, s.page(node.TranscriptQuery{SessionID: convA}).Records, tt.want...)
	}
}

// Results can come in another order than their calls: a lower step than the one
// before is a rewind only where one can begin.
func TestResultsOutOfOrder(t *testing.T) {
	s, c := newShelf(t), screen{}
	s.put(convA, stepLine(0, linePrompt, "DONE", "go"))
	c.take(s.page(node.TranscriptQuery{SessionID: convA}))
	for _, l := range []string{
		stepLine(1, lineReply, "DONE", "", "tool_calls", calls("one", "two")), stepLine(3, lineResult, "DONE", "of two"),
		stepLine(4, lineMessage, "DONE", "[Message] timestamp=x sender=system priority=y content=meanwhile"), stepLine(2, lineResult, "DONE", "of one"),
		stepLine(5, lineReply, "DONE", "done"),
	} {
		s.put(convA, l)
		s.follow(&c, convA, 0)
	}
	want := []string{"prompt: go", "one(one it) = of one", "two(two it) = of two", "info: meanwhile", "text: done"}
	wantShown(t, "to one that follows", c.records, want...)
	wantShown(t, "to one that opens it", s.page(node.TranscriptQuery{SessionID: convA}).Records, want...)
}

// A reply written again in its own place replaces the first, though a page ends
// between the two.
func TestAReplyWrittenAgain(t *testing.T) {
	s := newShelf(t)
	s.put(convA, stepLine(0, linePrompt, "DONE", "go")+stepLine(1, lineReply, "DONE", "the first")+stepLine(1, lineReply, "DONE", "the second"))
	wantShown(t, "a record at a time", s.back(convA, 1), "prompt: go", "text: the second")
}

// What arrived while a reply was being written has a higher number than the
// reply, and stays, wherever a page or a client's place is. A rewind to where it
// was takes it back as ever.
func TestWhatArrivesDuringAReply(t *testing.T) {
	message := func(step int, words string) string {
		return stepLine(step, lineMessage, "DONE", "[Message] timestamp=x sender=system priority=y content="+words)
	}
	begun := stepLine(0, linePrompt, "DONE", "go") + stepLine(1, lineReply, "DONE", "", "tool_calls", calls("one"))
	for _, tt := range []struct {
		name string
		then []string
		want []string
		back int // rewinds
	}{
		{"a message", []string{message(4, "by the way"), stepLine(3, lineReply, "DONE", "so"), stepLine(5, lineReply, "DONE", "on")},
			[]string{"info: by the way", "text: so", "text: on"}, 0},
		{"two messages and a prompt", []string{message(4, "by the way"), message(5, "and"), stepLine(6, linePrompt, "DONE", "wait"), stepLine(3, lineReply, "DONE", "so")},
			[]string{"info: by the way", "info: and", "prompt: wait", "text: so"}, 0},
		{"and a rewind to the first", []string{message(4, "by the way"), stepLine(3, lineReply, "DONE", "so"), stepLine(5, lineReply, "DONE", "on"), stepLine(4, linePrompt, "DONE", "again")},
			[]string{"text: so", "prompt: again"}, 1},
		{"a message while agy compacts", []string{message(4, "by the way"), stepLine(3, lineCompaction, "DONE", ""), stepLine(5, lineReply, "DONE", "on")},
			[]string{"info: by the way", "compacted: Conversation compacted", "text: on"}, 0},
		{"a prompt while agy compacts", []string{stepLine(4, linePrompt, "DONE", "wait"), stepLine(3, lineCompaction, "DONE", "")},
			[]string{"prompt: wait", "compacted: Conversation compacted"}, 0},
		{"a prompt, and a rewind to it", []string{stepLine(4, linePrompt, "DONE", "wait"), stepLine(3, lineReply, "DONE", "so"), stepLine(4, linePrompt, "DONE", "again")},
			[]string{"text: so", "prompt: again"}, 1},
		{"a prompt, and a rewind to it from a call", []string{stepLine(5, linePrompt, "DONE", "wait"), stepLine(3, lineReply, "DONE", "so", "tool_calls", calls("two")), stepLine(4, lineResult, "DONE", "of two"), stepLine(5, linePrompt, "DONE", "again")},
			[]string{"text: so", "two(two it) = of two", "prompt: again"}, 1},
		{"a prompt and a message, a rewind to the prompt, and on", []string{stepLine(4, linePrompt, "DONE", "wait"), message(5, "by the way"), stepLine(3, lineReply, "DONE", "so"), stepLine(4, linePrompt, "DONE", "again"), stepLine(5, lineReply, "DONE", "on")},
			[]string{"text: so", "prompt: again", "text: on"}, 1},
		{"a reply in the message's own place", []string{message(3, "by the way"), stepLine(3, lineReply, "DONE", "so")},
			[]string{"text: so"}, 1},
		{"after what a rewind goes back before", []string{stepLine(3, linePrompt, "DONE", "ask"), message(5, "by the way"), stepLine(3, lineReply, "DONE", "so")},
			[]string{"text: so"}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, c := newShelf(t), screen{}
			s.put(convA, begun+stepLine(2, lineResult, "DONE", "of one"))
			c.take(s.page(node.TranscriptQuery{SessionID: convA}))
			for _, l := range tt.then {
				s.put(convA, l)
				s.follow(&c, convA, 0)
				whole := s.page(node.TranscriptQuery{SessionID: convA})
				same(t, "followed", c.records, whole.Records)
				for limit := 1; limit < 5; limit++ {
					same(t, fmt.Sprintf("paged back by %d", limit), s.back(convA, limit), whole.Records)
				}
			}
			if c.resets != tt.back {
				t.Errorf("it began again %d times, want %d", c.resets, tt.back)
			}
			wantShown(t, "in the end", c.records, append([]string{"prompt: go", "one(one it) = of one"}, tt.want...)...)
		})
	}
	// A page that ends at such a reply still ends the calls before it.
	s := newShelf(t)
	s.put(convA, begun+message(4, "by the way")+stepLine(3, lineReply, "DONE", "so"))
	wantShown(t, "a call without a result, paged", s.back(convA, 1), "prompt: go", "one(one it) = FAILED no result: agy ended before there was one", "info: by the way", "text: so")
}

// A line too long to decode is told of by its size, and as a call's result is
// that call's.
func TestALineTooLongToDecode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		huge := strings.Repeat("x", maxLine)
		s.put(convA, stepLine(0, linePrompt, "DONE", huge)+
			stepLine(1, lineReply, "DONE", "", "tool_calls", calls("one"))+stepLine(2, lineResult, "DONE", huge)+
			stepLine(3, "EPHEMERAL_MESSAGE", "DONE", huge)+stepLine(4, lineReply, "DONE", "done"))
		got := s.page(node.TranscriptQuery{SessionID: convA})
		wantShown(t, "long lines", got.Records,
			"info: a message or tool call of 1 MB, too long to show", "one(one it) = 1 MB of output, too long to show", "text: done")
	})
}

// How a command ended is told where it failed, and what it wrote is without
// agy's own lines around it.
func TestWhatACallReturned(t *testing.T) {
	const stamps = "Created At: 2026-12-24T04:00:00-05:00\nCompleted At: 2026-12-24T04:00:01-05:00\nDuration: 1s\n"
	for _, tt := range []struct {
		name    string
		line    string
		failed  bool
		returns []string
	}{
		{"a command's output", stepLine(1, lineResult, "DONE", stamps+"Command exited with code 0.\n\nCommand output:\n  a\nb\n", "exit_code", 0), false, []string{"  a", "b"}},
		{"a command that failed", stepLine(1, lineResult, "DONE", stamps+"Command exited with code 2.\n\nCommand output:\nno such file\n", "exit_code", 2), true, []string{"Command exited with code 2.", "no such file"}},
		{"one that failed without a word", stepLine(1, lineResult, "DONE", stamps+"Command exited with code 1.\n\nNo output from the command.", "exit_code", 1), true, []string{"Command exited with code 1."}},
		{"another tool's words", stepLine(1, lineResult, "DONE", stamps+"Showing lines 1 to 2 of 2\n1: a\n2: b"), false, []string{"Showing lines 1 to 2 of 2", "1: a", "2: b"}},
		{"one you refused", stepLine(1, lineResult, "ERROR", stamps+"Encountered error", "error", "permission check failed: user denied permission to run command:\nx\nDo not"), true, []string{"refused by you"}},
		{"one that went wrong", stepLine(1, lineResult, "ERROR", stamps+"Encountered error", "error", "no such tool"), true, []string{"no such tool"}},
		{"one that says no more than that", stepLine(1, lineResult, "ERROR", stamps), true, []string{"it failed"}},
		{"one canceled", stepLine(1, lineResult, "CANCELED", stamps+"Step was canceled"), true, []string{"canceled"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			l, ok := parseLine([]byte(tt.line))
			if !ok {
				t.Fatal("it isn't a step")
			}
			if got := resultOf(l); got.Error != tt.failed || !slices.Equal(got.Head, tt.returns) {
				t.Errorf("%v, failed %v; want %v, %v", got.Head, got.Error, tt.returns, tt.failed)
			}
		})
	}
}

// What a call is given is shown by the argument that says most, a path from the
// agent's folder.
func TestWhatACallIsGiven(t *testing.T) {
	for args, want := range map[string]string{
		`{"CommandLine":"make test\nmake lint","toolSummary":"Test"}`:         "make test …",
		`{"Path":"/work/a/b.go","StartLine":1}`:                               "a/b.go",
		`{"Path":"/else/b.go"}`:                                               "/else/b.go",
		`{"Message":"done","Recipient":"` + convMain + `"}`:                   "done",
		`{"Prompt":"look","Role":"Scout","TypeName":"self"}`:                  "look",
		`{"questions":[{"question":"A?","options":["x"]},{"question":"B?"}]}`: "A? …",
		`{"toolSummary":"List them","Action":"list"}`:                         `Action="list"`,
		`{"StartLine":1}`: "",
		`[1]`:             "",
		`{"questions":"mistyped","ServerName":"tracker","ToolName":"search"}`: `questions="mistyped"`,
	} {
		if got := (call{Name: "x", Args: json.RawMessage(args)}).input("/work"); got != want {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
}

// A cursor that isn't one is refused. One of a file that has been replaced or
// cut short, or that isn't at a line, is answered with the end, reset.
func TestCursors(t *testing.T) {
	s := newShelf(t)
	s.put(convA, fixture(t, "tools-canceled"))
	end := s.page(node.TranscriptQuery{SessionID: convA}).End
	for _, q := range []node.TranscriptQuery{{Before: "x"}, {After: "!.1"}, {After: "1.-1"}, {Before: "1.2.3.4"}, {Before: "1.2.-3"}, {Before: end, After: end}} {
		q.SessionID = convA
		if _, err := s.Read(context.Background(), q); !errors.Is(err, node.ErrBadCursor) {
			t.Errorf("before %q, after %q: %v", q.Before, q.After, err)
		}
	}
	inode, _, _ := strings.Cut(end, ".")
	for name, cursor := range map[string]string{"another file's": "1.0", "past the end": inode + ".zzzz", "within a line": inode + ".5"} {
		for _, q := range []node.TranscriptQuery{{SessionID: convA, Before: cursor}, {SessionID: convA, After: cursor}} {
			if got := s.page(q); !got.Reset || got.End != end || len(got.Records) != 6 {
				t.Errorf("%s: reset %v, end %q, %d records", name, got.Reset, got.End, len(got.Records))
			}
		}
	}
	if got := s.page(node.TranscriptQuery{SessionID: convA, After: end}); got.Reset || got.End != end || len(got.Records)+len(got.Updates) > 0 {
		t.Errorf("nothing new: %+v", got)
	}
}

// A conversation without a transcript is missing, as is an item that isn't of
// the conversation asked for: another's subagent, or a path.
func TestWhatIsntThere(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "background-and-subagent"))
	s.put(convChild, fixture(t, "subagent-child"))
	s.put(convA, fixture(t, "tools-canceled"))
	s.put(convB, "")
	for _, q := range []node.TranscriptQuery{
		{SessionID: convC}, {SessionID: "../" + convA}, {SessionID: ""}, {SessionID: convA, Item: convChild}, {SessionID: convMain, Item: convA},
		{SessionID: convMain, Item: convC}, {SessionID: convMain, Item: "../../x"}, {SessionID: convMain, Item: convMain + "_task-11"},
		{SessionID: convA, Item: convMain + "_task-11"}, {SessionID: convMain, Item: convMain + "_../task-1"}, {SessionID: convMain, Item: convMain + "/task-11"},
	} {
		if got := s.page(q); !got.Missing || len(got.Records) > 0 {
			t.Errorf("%q of %q: %+v", q.Item, q.SessionID, got)
		}
	}
	if got := s.page(node.TranscriptQuery{SessionID: convB}); got.Missing || len(got.Records) > 0 {
		t.Errorf("an empty transcript: %+v", got)
	}
}

// A subagent's transcript begins with what it was asked to do, and one of a
// subagent of its own is its agent's too.
func TestASubagentsTranscript(t *testing.T) {
	s := newShelf(t)
	s.put(convMain, fixture(t, "background-and-subagent"))
	s.put(convChild, fixture(t, "subagent-child"))
	s.put(convB, strings.ReplaceAll(fixture(t, "subagent-child"), convMain, convChild))
	for _, item := range []string{convChild, convB} {
		got := s.page(node.TranscriptQuery{SessionID: convMain, Item: item})
		if len(got.Records) != 4 || got.Item != item {
			t.Fatalf("%d records of %s", len(got.Records), got.Item)
		}
		wantShown(t, "a subagent's", got.Records[:2], "prompt: Run the shell command `touch b.txt`, then reply with the wor", "run_command(touch b.txt) = (no output)")
	}
}

// A read that waits ends as something comes, as the file goes, or when its time
// is up, and past maxWaiting one is refused.
func TestWaitingForMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		all := linesOf(fixture(t, "tools-canceled"))
		s.put(convA, all[0]+all[1])
		end := s.page(node.TranscriptQuery{SessionID: convA}).End
		wait := func(d time.Duration, meanwhile func()) (model.Transcript, time.Duration) {
			begun := time.Now()
			go func() { time.Sleep(time.Second); meanwhile() }()
			got := s.page(node.TranscriptQuery{SessionID: convA, After: end, Wait: d})
			took := time.Since(begun)
			synctest.Wait()
			return got, took
		}
		if got, took := wait(3*time.Second, func() {}); len(got.Records) > 0 || got.End != end || took < 3*time.Second {
			t.Errorf("nothing came: %+v after %v", got, took)
		}
		if got, took := wait(time.Hour, func() { s.put(convA, all[2][:9]) }); len(got.Records) > 0 || got.End != end || took != maxWait {
			t.Errorf("half a line came: %+v after %v", got, took)
		}
		if got, took := wait(time.Hour, func() { s.put(convA, all[2][9:]) }); len(got.Records) != 1 || took > 2*time.Second {
			t.Errorf("a line came: %+v after %v", got, took)
		}
		end = s.page(node.TranscriptQuery{SessionID: convA}).End
		gone := func() {
			if err := os.RemoveAll(filepath.Join(s.brain, convA)); err != nil {
				t.Error(err)
			}
		}
		if got, took := wait(time.Hour, gone); !got.Missing || took > 2*time.Second {
			t.Errorf("it went: %+v after %v", got, took)
		}

		s.waiting.Store(maxWaiting)
		if _, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: convA, After: end, Wait: time.Second}); !errors.Is(err, node.ErrBusy) {
			t.Errorf("one too many: %v", err)
		}
	})
}

// A read of files that don't answer ends in time, and so do the many that
// follow, without a goroutine left behind for each look. What is said of it
// names no conversation.
func TestAVolumeThatHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convA, fixture(t, "tools-canceled")+began(20, "look", convB))
		s.put(convB, fixture(t, "subagent-child"))
		seen, err := s.use(t.Context(), convA)
		if err != nil || seen.spent == nil {
			t.Fatalf("%+v, %v", seen, err)
		}
		hang := make(chan struct{})
		var opened atomic.Int64
		s.stat = func(path string) (fs.FileInfo, error) {
			opened.Add(1)
			<-hang
			return os.Stat(path)
		}
		s.openFile = func(path string) (*os.File, error) {
			opened.Add(1)
			<-hang
			return openRegular(path)
		}
		for range 100 {
			begun := time.Now()
			got, err := s.use(t.Context(), convA)
			if took := time.Since(begun); took > lookLimit {
				t.Fatalf("a look took %v", took)
			}
			if err == nil || strings.Contains(err.Error(), convA) || got.model != seen.model || got.context != seen.context || *got.spent != *seen.spent {
				t.Fatalf("at a look: %+v, %v; want what it was, %+v", got, err, seen)
			}
		}
		if n := opened.Load(); n > 2 {
			t.Errorf("%d calls are out after the looks", n)
		}
		for i := range 3 * maxReads {
			begun := time.Now()
			_, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: convA})
			if !errors.Is(err, errNoAnswer) && !errors.Is(err, node.ErrBusy) || strings.Contains(err.Error(), convA) || time.Since(begun) > readLimit {
				t.Fatalf("read %d: %v after %v", i, err, time.Since(begun))
			}
		}
		if n := opened.Load(); n > maxReads {
			t.Errorf("%d calls are out", n)
		}
		if _, err := s.TokenFiles(convA, ""); err == nil {
			t.Error("the token files are all there")
		}
		close(hang)
		synctest.Wait()
		if got := s.page(node.TranscriptQuery{SessionID: convA}); len(got.Records) != 7 {
			t.Errorf("once it answers again: %d records", len(got.Records))
		}
	})
}

// What can't be read says why, and names neither a path nor a conversation.
func TestATranscriptThatCantBeRead(t *testing.T) {
	s := newShelf(t)
	s.put(convA, fixture(t, "tools-canceled"))
	path := s.transcriptPath(convB)
	if err := os.MkdirAll(path, 0o700); err != nil { // a folder in its place
		t.Fatal(err)
	}
	refused := errors.New("refused")
	ctx := context.Background()
	for _, id := range []string{convA, convB} {
		if id == convA {
			s.openFile = func(path string) (*os.File, error) {
				return nil, &fs.PathError{Op: "open", Path: path, Err: refused}
			}
		} else {
			s.openFile = openRegular
		}
		_, read := s.Read(ctx, node.TranscriptQuery{SessionID: id})
		_, work := s.Work(ctx, node.WorkQuery{SessionID: id})
		_, facts := s.Facts(ctx, node.FactsQuery{SessionID: id})
		_, files := s.TokenFiles(id, "")
		_, use := s.use(ctx, id)
		for what, err := range map[string]error{"read": read, "work": work, "facts": facts, "token files": files, "use": use} {
			if err == nil || strings.Contains(err.Error(), id) || strings.Contains(err.Error(), "/") {
				t.Errorf("%s: %v", what, err)
			}
		}
		s.Running(node.WorkQuery{SessionID: id})
		s.lastModel(ctx, id)
	}
	if said := s.log.String(); strings.Contains(said, convA) || strings.Contains(said, convB) || strings.Contains(said, s.brain) {
		t.Errorf("the log names one: %s", said)
	}
}

// Whatever order things go in, a client that follows, one that pages back and
// one that opens the transcript show what is left of it: rewinds take back what
// came after them, and calls agy was closed at have no result. The one that follows
// is told to begin again at most once for each rewind.
func TestTranscriptsAtRandom(t *testing.T) {
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 1))
		s, c := newShelf(t), screen{}
		s.put(convA, "")
		c.take(s.page(node.TranscriptQuery{SessionID: convA}))
		type done struct {
			step int
			says []string
		}
		var live []done
		next, n, rewinds := 0, 0, 0
		add := func(text string, says ...string) {
			s.put(convA, text)
			live = append(live, done{next, says})
			next++
		}
		for range 60 {
			switch n++; r.IntN(7) {
			case 0, 1:
				word := fmt.Sprintf("ask %d", n)
				add(stepLine(next, linePrompt, "DONE", "<USER_REQUEST>\n"+word+"\n</USER_REQUEST>"), "prompt: "+word)
			case 2:
				word := fmt.Sprintf("say %d", n)
				add(stepLine(next, lineReply, "DONE", word), "text: "+word)
			case 3:
				word := fmt.Sprintf("note %d", n)
				add(stepLine(next, lineMessage, "DONE", "[Message] timestamp=x sender=system priority=y content="+word), "info: "+word)
			case 4: // calls, the last of which agy may be closed at
				names := []string{fmt.Sprintf("a%d", n), fmt.Sprintf("b%d", n), fmt.Sprintf("c%d", n)}[:1+r.IntN(3)]
				killed := r.IntN(3) == 0
				var says []string
				for i, name := range names {
					if says = append(says, name+"("+name+" it) = "+name+" gave"); killed && i == len(names)-1 {
						says[i] = name + "(" + name + " it) = FAILED no result: agy ended before there was one"
					}
				}
				at := next
				add(stepLine(next, lineReply, "DONE", "", "tool_calls", calls(names...)), says...)
				if r.IntN(2) == 0 {
					s.follow(&c, convA, 1+r.IntN(5))
				}
				for i, name := range names {
					if !killed || i < len(names)-1 {
						s.put(convA, stepLine(at+1+i, lineResult, "DONE", name+" gave"))
					}
				}
				next = at + 1 + len(names)
				word := fmt.Sprintf("so %d", n)
				add(stepLine(next, lineReply, "DONE", word), "text: "+word)
			case 5: // messages and prompts while a reply or a compaction is being written
				if len(live) == 0 {
					continue
				}
				word := fmt.Sprintf("slow %d", n)
				at := next
				next++
				for i := range 1 + r.IntN(3) {
					if note := fmt.Sprintf("late %d.%d", n, i); r.IntN(2) == 0 {
						add(stepLine(next, linePrompt, "DONE", note), "prompt: "+note)
					} else {
						add(stepLine(next, lineMessage, "DONE", "[Message] timestamp=x sender=system priority=y content="+note), "info: "+note)
					}
				}
				if r.IntN(2) == 0 {
					s.follow(&c, convA, 1+r.IntN(5))
				}
				if r.IntN(3) == 0 {
					s.put(convA, stepLine(at, lineCompaction, "DONE", ""))
					live = append(live, done{at, []string{"compacted: Conversation compacted"}})
				} else {
					s.put(convA, stepLine(at, lineReply, "DONE", word))
					live = append(live, done{at, []string{"text: " + word}})
				}
			case 6: // back to a prompt, and another in its place
				i := slices.IndexFunc(live, func(d done) bool { return strings.HasPrefix(d.says[0], "prompt") && r.IntN(3) == 0 })
				if i < 0 {
					continue
				}
				rewinds++
				next = live[i].step
				live = slices.DeleteFunc(live, func(d done) bool { return d.step >= next })
				word := fmt.Sprintf("again %d", n)
				add(stepLine(next, linePrompt, "DONE", "<USER_REQUEST>\n"+word+"\n</USER_REQUEST>"), "prompt: "+word)
			}
			if r.IntN(3) == 0 {
				s.follow(&c, convA, 1+r.IntN(5))
			}
		}
		var want []string
		for _, d := range live {
			want = append(want, d.says...)
		}
		whole := s.page(node.TranscriptQuery{SessionID: convA, Limit: maxPage})
		if len(whole.Records) < maxPage {
			wantShown(t, fmt.Sprintf("seed %d", seed), whole.Records, want...)
		}
		same(t, fmt.Sprintf("seed %d, paged back", seed), s.back(convA, 1+r.IntN(7)), whole.Records)
		s.follow(&c, convA, 0)
		tail := whole.Records[max(0, len(whole.Records)-len(c.records)):]
		same(t, fmt.Sprintf("seed %d, followed", seed), c.records, tail)
		if c.resets > rewinds {
			t.Errorf("seed %d: told to begin again %d times, for %d rewinds", seed, c.resets, rewinds)
		}
		if t.Failed() {
			return
		}
	}
}
