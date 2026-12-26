package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The synthesized conversation (testdata/transcripts/conversation-2.1.292.jsonl)
// holds every record type and content block of 2.1.292's transcripts, with
// made-up text; these are the records each becomes, in order. Thinking,
// isMeta, the compaction's summary, a sidechain, attachments other than a
// prompt typed while Claude worked, and Claude Code's own records become
// none.
var conversationRecords = []string{
	"prompt: /model opus",
	"output: Set model to opus (claude-opus-5-5)",
	"prompt: Make the widget parser tolerate a trailing comma.\nKeep the old error for two commas.",
	"text: I'll look at the parser first.",
	"tool: Bash(git status --short …) → 3 lines [ M parser.go| M parser_test.go|?? notes.md]",
	"tool: Read(internal/widget/parser.go) → 60 lines",
	"tool: Grep(trailing) → No matches found",
	"tool: notes-server - search_notes (MCP)(query=\"comma rules\") → 2 lines [two notes found|[image]]",
	"tool: Edit(internal/widget/parser.go) → error: File has not been read yet. Read it first before writing to it.",
	"prompt: also run the tests when you're done",
	"tool: Agent(Review the parser change) → The review found nothing to change.",
	"interrupted: interrupted by you",
	"task: a background task completed: Background build finished",
	"error: API Error: 529 the service is overloaded",
	"info: No response requested.",
	"compacted: Conversation compacted",
	"info: Context low · run /compact",
	"text: Done: a trailing comma is fine now. 🎉 文字化け check",
}

// brief renders a record on one line for comparison: its kind (or notice)
// and text, or its call with its result.
func brief(r model.Record) string {
	switch r.Kind {
	case model.RecordTool:
		s := fmt.Sprintf("tool: %s(%s)", r.Tool.Name, r.Tool.Input)
		switch res := r.Tool.Result; {
		case res == nil:
			return s + " → running"
		case res.Error:
			return s + " → error: " + res.Summary()
		case res.Lines > 1 && res.Lines <= 3:
			return s + " → " + res.Summary() + " [" + strings.Join(res.Head, "|") + "]"
		default:
			return s + " → " + res.Summary()
		}
	case model.RecordNotice:
		return string(r.Notice) + ": " + r.Text
	case model.RecordPrompt, model.RecordText, model.RecordOutput:
	}
	return string(r.Kind) + ": " + r.Text
}

func briefs(records []model.Record) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = brief(r)
	}
	return out
}

// readerFixture is a TranscriptReader over a temporary config dir, with
// one session's transcript to write.
type readerFixture struct {
	t      *testing.T
	reader *TranscriptReader
	path   string
}

func newReaderFixture(t *testing.T) *readerFixture {
	t.Helper()
	config := t.TempDir()
	return &readerFixture{
		t:      t,
		reader: NewTranscriptReader(config, slog.New(slog.NewTextHandler(io.Discard, nil))),
		path:   filepath.Join(config, "projects", encodeProjectDir(testCwd), testSession+".jsonl"),
	}
}

// conversation returns the synthesized conversation's lines, each with its
// newline.
func conversation(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "transcripts", "conversation-2.1.292.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(b), "\n")
	return lines[:len(lines)-1]
}

func (f *readerFixture) read(q node.TranscriptQuery) model.Transcript {
	f.t.Helper()
	tr, err := f.readErr(q)
	if err != nil {
		f.t.Fatal(err)
	}
	return tr
}

func (f *readerFixture) readErr(q node.TranscriptQuery) (model.Transcript, error) {
	q.SessionID, q.Cwd = testSession, testCwd
	return f.reader.Read(context.Background(), q)
}

func TestTranscriptRecords(t *testing.T) {
	f := newReaderFixture(t)
	lines := conversation(t)
	writeFile(t, f.path, lines...)

	tr := f.read(node.TranscriptQuery{})
	if got := briefs(tr.Records); !slices.Equal(got, conversationRecords) {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(conversationRecords, "\n"))
	}
	if tr.Start != "" || tr.Missing || tr.Reset || len(tr.Updates) > 0 || tr.SessionID != testSession {
		t.Errorf("start %q, missing %v, reset %v, %d updates, session %q", tr.Start, tr.Missing, tr.Reset, len(tr.Updates), tr.SessionID)
	}
	size := int64(len(strings.Join(lines, "")))
	if c, err := parseCursor(tr.End); err != nil || c.offset != size {
		t.Errorf("end %q (%v), want the file's end, %d", tr.End, err, size)
	}
	seen := map[string]bool{}
	for _, r := range tr.Records {
		if seen[r.ID] || r.ID == "" {
			t.Errorf("id %q again, or empty", r.ID)
		}
		seen[r.ID] = true
		if r.At.IsZero() || r.At.Year() != 2026 {
			t.Errorf("%s: at %v", r.ID, r.At)
		}
	}
	// Of the Read call's 60 lines, the first 40 are kept.
	read := tr.Records[5].Tool.Result
	if len(read.Head) != headLines || read.Head[0] != "     1→line 1 of the parser" {
		t.Errorf("Read's head: %d lines, first %q", len(read.Head), read.Head[0])
	}
}

// Paging back from the end gives every record once, in order, each call
// with its result whichever page the result was in; one-record pages split
// every call from its result.
func TestTranscriptPagesBack(t *testing.T) {
	for _, limit := range []int{1, 2, 5, 100} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			f := newReaderFixture(t)
			writeFile(t, f.path, conversation(t)...)
			tr := f.read(node.TranscriptQuery{Limit: limit})
			all := tr.Records
			for pages := 1; tr.Start != ""; pages++ {
				if pages > 100 {
					t.Fatal("paging back never reached the start")
				}
				tr = f.read(node.TranscriptQuery{Before: tr.Start, Limit: limit})
				if tr.End != "" || tr.Reset {
					t.Errorf("a page back has end %q, reset %v", tr.End, tr.Reset)
				}
				all = append(slices.Clone(tr.Records), all...)
			}
			if got := briefs(all); !slices.Equal(got, conversationRecords) {
				t.Errorf("records, %d a page:\n%s", limit, strings.Join(got, "\n"))
			}
		})
	}
}

// Opened at any of its records, a transcript has that record, whole pages on
// both sides, and cursors that read the rest, each record once.
func TestTranscriptOpensAtARecord(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, conversation(t)...)
	for i, r := range f.read(node.TranscriptQuery{}).Records {
		for _, limit := range []int{1, 6, 100} {
			tr := f.read(node.TranscriptQuery{At: r.ID, Limit: limit})
			if !slices.ContainsFunc(tr.Records, func(x model.Record) bool { return x.ID == r.ID }) || tr.Reset {
				t.Errorf("at record %d, %d a page: %v, reset %v", i, limit, briefs(tr.Records), tr.Reset)
				continue
			}
			// Whole at once, though its result may be past the page's end.
			if got := briefs(tr.Records); !slices.Contains(got, conversationRecords[i]) {
				t.Errorf("at record %d, %d a page: %v, want %s among them", i, limit, got, conversationRecords[i])
			}
			all := tr.Records
			for before, pages := tr.Start, 0; before != "" && pages < 100; pages++ {
				p := f.read(node.TranscriptQuery{Before: before, Limit: limit})
				all, before = append(slices.Clone(p.Records), all...), p.Start
			}
			for more, after, pages := tr.More, tr.End, 0; more && pages < 100; pages++ {
				p := f.read(node.TranscriptQuery{After: after, Limit: limit})
				for _, u := range p.Updates {
					if j := slices.IndexFunc(all, func(x model.Record) bool { return x.ID == u.ID }); j >= 0 {
						all[j] = u
					}
				}
				all, more, after = append(all, p.Records...), p.More, p.End
			}
			if got := briefs(all); !slices.Equal(got, conversationRecords) {
				t.Errorf("around record %d, %d a page:\n%s", i, limit, strings.Join(got, "\n"))
			}
		}
	}
	// A place no line starts at, and one past the end, get the end.
	for _, at := range []string{"3.0", "999999999.0"} {
		if tr := f.read(node.TranscriptQuery{At: at}); !tr.Reset || len(tr.Records) != len(conversationRecords) || tr.More {
			t.Errorf("at %s: reset %v, %d records, more %v", at, tr.Reset, len(tr.Records), tr.More)
		}
	}
}

// Following: an appended record comes after the end, a call without its
// result yet is running, and its result, once written, updates it. A line
// still being written waits for its newline.
func TestTranscriptFollows(t *testing.T) {
	f := newReaderFixture(t)
	lines := conversation(t)
	writeFile(t, f.path, lines[:12]...) // to Claude's first words
	tr := f.read(node.TranscriptQuery{})
	if got := briefs(tr.Records); !slices.Equal(got, conversationRecords[:4]) {
		t.Fatalf("records:\n%s", strings.Join(got, "\n"))
	}
	end := tr.End

	if next := f.read(node.TranscriptQuery{After: end}); len(next.Records) > 0 || next.End != end || next.Reset {
		t.Errorf("nothing new gave %d records, end %q, reset %v", len(next.Records), next.End, next.Reset)
	}

	// The Bash call, and half its result's line.
	call, result := lines[12], lines[14]
	appendFile(t, f.path, call, lines[13], result[:40])
	next := f.read(node.TranscriptQuery{After: end})
	if got := briefs(next.Records); !slices.Equal(got, []string{"tool: Bash(git status --short …) → running"}) || len(next.Updates) > 0 {
		t.Fatalf("after the call: %q, %d updates", got, len(next.Updates))
	}
	callID := next.Records[0].ID
	end = next.End

	// The rest of the result's line: an update to the call.
	appendFile(t, f.path, result[40:])
	next = f.read(node.TranscriptQuery{After: end})
	if len(next.Records) > 0 || len(next.Updates) != 1 || next.Updates[0].ID != callID || brief(next.Updates[0]) != conversationRecords[4] {
		t.Fatalf("after the result: %v, updates %v", briefs(next.Records), briefs(next.Updates))
	}

	// The rest of the conversation, all at once.
	appendFile(t, f.path, lines[15:]...)
	next = f.read(node.TranscriptQuery{After: next.End})
	if got := briefs(next.Records); !slices.Equal(got, conversationRecords[5:]) {
		t.Errorf("the rest:\n%s", strings.Join(got, "\n"))
	}
}

// A read after a cursor waits for a new line, the end of the wait, or the
// caller leaving. Past the concurrent wait limit, a read that would wait
// is refused, logged at most once a minute; one that doesn't wait reads as
// usual.
func TestTranscriptWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReaderFixture(t)
		lines := conversation(t)
		writeFile(t, f.path, lines[:7]...)
		end := f.read(node.TranscriptQuery{}).End

		go func() {
			time.Sleep(1200 * time.Millisecond)
			appendFile(t, f.path, lines[11])
		}()
		start := time.Now()
		next := f.read(node.TranscriptQuery{After: end, Wait: 3 * time.Second})
		if got := briefs(next.Records); !slices.Equal(got, []string{"text: I'll look at the parser first."}) {
			t.Errorf("waited for %q", got)
		}
		if took := time.Since(start); took < 1200*time.Millisecond || took > 1200*time.Millisecond+waitStep {
			t.Errorf("answered after %s, want within a step of the line", took)
		}

		start = time.Now()
		next = f.read(node.TranscriptQuery{After: next.End, Wait: time.Minute})
		if len(next.Records) > 0 || time.Since(start) != maxWait {
			t.Errorf("waiting for nothing: %d records after %s, want none after %s", len(next.Records), time.Since(start), maxWait)
		}

		var logged bytes.Buffer
		f.reader.log = slog.New(slog.NewTextHandler(&logged, nil))
		f.reader.waiting.Store(maxWaiting)
		for range 3 {
			if _, err := f.readErr(node.TranscriptQuery{After: next.End, Wait: maxWait}); !errors.Is(err, node.ErrBusy) {
				t.Errorf("a read past the cap: %v", err)
			}
		}
		if n := strings.Count(logged.String(), "too many waiting"); n != 1 {
			t.Errorf("three refused reads logged %d times:\n%s", n, logged.String())
		}
		time.Sleep(busyWarnEvery)
		if _, err := f.readErr(node.TranscriptQuery{After: next.End, Wait: maxWait}); !errors.Is(err, node.ErrBusy) || strings.Count(logged.String(), "too many waiting") != 2 {
			t.Errorf("a minute on, a refused read: %v, logged:\n%s", err, logged.String())
		}
		if tr, err := f.readErr(node.TranscriptQuery{After: next.End}); err != nil || tr.End != next.End {
			t.Errorf("a read past the cap that doesn't wait: %v, end %q", err, tr.End)
		}
		if n := f.reader.waiting.Load(); n != maxWaiting {
			t.Errorf("the refused reads left %d waiting, want %d", n, maxWaiting)
		}
		f.reader.waiting.Store(0)

		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(time.Second, cancel)
		_, err := f.reader.Read(ctx, node.TranscriptQuery{SessionID: testSession, Cwd: testCwd, After: next.End, Wait: maxWait})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("an asker who left got %v", err)
		}
	})
}

// A transcript replaced or truncated under a cursor: the read returns its
// end, reset, so what was shown is dropped.
func TestTranscriptReset(t *testing.T) {
	f := newReaderFixture(t)
	lines := conversation(t)
	writeFile(t, f.path, lines...)
	end := f.read(node.TranscriptQuery{}).End

	replacement := f.path + ".new"
	writeFile(t, replacement, lines[11])
	if err := os.Rename(replacement, f.path); err != nil {
		t.Fatal(err)
	}
	next := f.read(node.TranscriptQuery{After: end})
	if !next.Reset || !slices.Equal(briefs(next.Records), []string{"text: I'll look at the parser first."}) || next.End == end {
		t.Errorf("replaced: reset %v, %q, end %q", next.Reset, briefs(next.Records), next.End)
	}
	if before := f.read(node.TranscriptQuery{Before: end}); !before.Reset || before.End == "" {
		t.Errorf("paging back from the old file: reset %v, end %q", before.Reset, before.End)
	}

	// Truncated, same file: the cursor is past the end.
	end = next.End
	if err := os.Truncate(f.path, 10); err != nil {
		t.Fatal(err)
	}
	if next := f.read(node.TranscriptQuery{After: end}); !next.Reset || len(next.Records) > 0 {
		t.Errorf("cut short: reset %v, %d records", next.Reset, len(next.Records))
	}

	// Rewritten in place so the cursor falls mid-line.
	writeFile(t, f.path, lines[3], lines[11])
	mid := cursor{file: mustParse(t, end).file, offset: 5}
	if next := f.read(node.TranscriptQuery{After: mid.String()}); !next.Reset {
		t.Errorf("a cursor mid-line: reset %v", next.Reset)
	}
}

func mustParse(t *testing.T, s string) cursor {
	t.Helper()
	c, err := parseCursor(s)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTranscriptBadCursor(t *testing.T) {
	f := newReaderFixture(t)
	writeFile(t, f.path, conversation(t)...)
	end := f.read(node.TranscriptQuery{}).End
	for _, q := range []node.TranscriptQuery{
		{Before: "nonsense"}, {After: "1.-4"}, {After: "zz"}, {Before: end, After: end},
		{At: "nonsense"}, {At: "-4.0"}, {At: "4"}, {At: "4.x"}, {At: "0.0", After: end},
	} {
		if _, err := f.readErr(q); !errors.Is(err, node.ErrBadCursor) {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

// A conversation with no transcript (none written yet, or an invalid
// session id) is missing, as is one whose file went away.
func TestTranscriptMissing(t *testing.T) {
	f := newReaderFixture(t)
	if tr := f.read(node.TranscriptQuery{}); !tr.Missing || len(tr.Records) > 0 {
		t.Errorf("no file: missing %v, %d records", tr.Missing, len(tr.Records))
	}
	if tr, err := f.reader.Read(context.Background(), node.TranscriptQuery{SessionID: "../../etc/passwd", Cwd: testCwd}); err != nil || !tr.Missing {
		t.Errorf("a session id that isn't one: %v, missing %v", err, tr.Missing)
	}
	writeFile(t, f.path, conversation(t)...)
	end := f.read(node.TranscriptQuery{}).End
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	if tr := f.read(node.TranscriptQuery{After: end}); !tr.Missing {
		t.Errorf("a file gone: missing %v", tr.Missing)
	}
	// Found again in another project directory: the session's cwd changed.
	moved := filepath.Join(filepath.Dir(filepath.Dir(f.path)), "-elsewhere", testSession+".jsonl")
	writeFile(t, moved, conversation(t)...)
	if tr := f.read(node.TranscriptQuery{}); tr.Missing || len(tr.Records) != len(conversationRecords) {
		t.Errorf("moved: missing %v, %d records", tr.Missing, len(tr.Records))
	}
}

// A job handed to Claude's background host has no transcript until its
// first turn, so its conversation and facts come from the parking
// session's transcript; afterwards from its own, a cursor into the parking
// session's being answered with the job's end, reset. Unparked, it has
// none.
func TestTranscriptOfAJobHandedOver(t *testing.T) {
	const (
		job    = "5f3e9a1c-0000-4000-8000-000000002101"
		parked = "00000000-0000-4000-8000-000000003105"
	)
	f := newReaderFixture(t)
	ctx := context.Background()
	read := func(sessionID string, q node.TranscriptQuery) model.Transcript {
		t.Helper()
		q.SessionID, q.Cwd = sessionID, testCwd
		tr, err := f.reader.Read(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	facts := func(sessionID string) model.Facts {
		t.Helper()
		got, err := f.reader.Facts(ctx, node.FactsQuery{SessionID: sessionID, Cwd: testCwd})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	dir := filepath.Dir(f.path)
	writeFile(t, filepath.Join(dir, parked+".jsonl"), factsTranscript(t))
	const parkedWords = "Done: two commas stay an error, and PR #8 is up."

	for _, handed := range []map[string]string{nil, {"6a7b8c9d": parked}} {
		f.reader.handedOver(handed)
		if tr, fa := read(job, node.TranscriptQuery{}), facts(job); !tr.Missing || !fa.Missing {
			t.Errorf("parked %v: transcript missing %v, facts missing %v; want both", handed, tr.Missing, fa.Missing)
		}
	}

	f.reader.handedOver(map[string]string{"5f3e9a1c": parked})
	tr, want := read(job, node.TranscriptQuery{}), read(parked, node.TranscriptQuery{})
	if tr.Missing || tr.SessionID != job || len(tr.Records) == 0 || !reflect.DeepEqual(tr.Records, want.Records) || tr.End != want.End {
		t.Errorf("the job's transcript: missing %v, %s, %d records; want the parked session's %d", tr.Missing, tr.SessionID, len(tr.Records), len(want.Records))
	}
	if fa := facts(job); fa.Missing || fa.SessionID != job || fa.Words == nil || fa.Words.Text != parkedWords {
		t.Errorf("the job's facts: missing %v, %s, words %+v; want the parked session's", fa.Missing, fa.SessionID, fa.Words)
	}

	// Its first turn writes its own, read from then on.
	writeFile(t, filepath.Join(dir, job+".jsonl"), conversation(t)...)
	if got := read(job, node.TranscriptQuery{}); got.Missing || !reflect.DeepEqual(briefs(got.Records), conversationRecords) {
		t.Errorf("the job's own transcript: missing %v, records\n%s", got.Missing, strings.Join(briefs(got.Records), "\n"))
	}
	if got := read(job, node.TranscriptQuery{After: tr.End}); !got.Reset || !reflect.DeepEqual(briefs(got.Records), conversationRecords) {
		t.Errorf("after the parked session's end: reset %v, records\n%s", got.Reset, strings.Join(briefs(got.Records), "\n"))
	}
	if fa := facts(job); fa.Missing || fa.Words == nil || fa.Words.Text == parkedWords {
		t.Errorf("the job's own facts: missing %v, words %+v", fa.Missing, fa.Words)
	}
}

// A tool result too long to decode is described by its size, its call
// found from the line's first bytes; surrounding lines read as usual.
func TestTranscriptHugeResult(t *testing.T) {
	f := newReaderFixture(t)
	lines := conversation(t)
	huge := toolResultLine(t, "toolu_01A", strings.Repeat("output line\n", (decodeBytes/12)+1000))
	writeFile(t, f.path, lines[11], lines[12], huge, lines[15])
	tr := f.read(node.TranscriptQuery{})
	too := model.ToolResult{TooLong: true, Bytes: int64(len(huge) - 1)}
	want := []string{"text: I'll look at the parser first.", "tool: Bash(git status --short …) → " + too.Summary(), "tool: Read(internal/widget/parser.go) → running"}
	if got := briefs(tr.Records); !slices.Equal(got, want) {
		t.Fatalf("records:\n%s", strings.Join(got, "\n"))
	}
	if res := tr.Records[1].Tool.Result; res == nil || !reflect.DeepEqual(*res, too) {
		t.Fatalf("huge result: %+v", res)
	}
	if s := too.Summary(); !strings.HasSuffix(s, " MB of output, too long to show") {
		t.Errorf("summary %q", s)
	}
}

// Other lines too long to decode are read from their first bytes: a tool
// call (a Write of a large file) by its id, name and first input fields,
// still paired with its result; a user message (a large paste) described
// by its size; a subagent's, nothing.
func TestTranscriptHugeLines(t *testing.T) {
	f := newReaderFixture(t)
	big := strings.Repeat(`{"widget": "spare"},`, decodeBytes/20+5000)
	write := assistantLine(t, `[{"type":"tool_use","id":"toolu_01W","name":"Write","input":{"file_path":"/Users/test/projects/alpha/big.json","content":`+quoted(t, big)+`},"caller":{"type":"direct"}}]`, false)
	paste := `{"parentUuid":null,"isSidechain":false,"promptId":"p-2","type":"user","message":{"role":"user","content":` + quoted(t, strings.Repeat("pasted log line\n", decodeBytes/16+1000)) +
		`},"uuid":"u-9","timestamp":"2026-10-07T09:40:00.000Z","cwd":"` + testCwd + `","sessionId":"` + testSession + `","version":"2.1.292"}` + "\n"
	sidechain := assistantLine(t, `[{"type":"tool_use","id":"toolu_01S","name":"Write","input":{"file_path":"/Users/test/side.json","content":`+quoted(t, big)+`}}]`, true)
	writeFile(t, f.path, write, toolResultLine(t, "toolu_01W", "File created successfully at: /Users/test/projects/alpha/big.json"), paste, sidechain)

	tr := f.read(node.TranscriptQuery{})
	pasted := "a message of " + model.FormatBytes(uint64(len(paste)-1)) + ", too long to show"
	want := []string{"tool: Write(/Users/test/projects/alpha/big.json) → File created successfully at: /Users/test/projects/alpha/big.json", "info: " + pasted}
	if got := briefs(tr.Records); !slices.Equal(got, want) {
		t.Errorf("records:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// assistantLine returns an assistant record holding content, its fields in
// 2.1.292's order, with its newline.
func assistantLine(t *testing.T, content string, sidechain bool) string {
	t.Helper()
	return `{"parentUuid":"11111111-2222-4333-8444-000000000020","isSidechain":` + strconv.FormatBool(sidechain) +
		`,"message":{"model":"claude-opus-5-5","id":"msg_0020","type":"message","role":"assistant","content":` + content +
		`,"stop_reason":"tool_use","stop_sequence":null},"requestId":"req_20","type":"assistant","uuid":"11111111-2222-4333-8444-000000000021","timestamp":"2026-10-07T09:39:00.000Z","cwd":"` + testCwd + `","sessionId":"` + testSession + `","version":"2.1.292"}` + "\n"
}

func quoted(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A tool call's input on one line: the field Claude Code shows for the
// tool (the first text field for an unknown one), escape sequences removed
// whole, a file relative to the session's folder, further lines as an
// ellipsis, and what can be read of a truncated input.
func TestCallInput(t *testing.T) {
	for _, tt := range []struct {
		name, input, want string
	}{
		{"Bash", `{"command":"echo \u001b[32mgreen\u001b[0m \u001b]8;;https://x\u0007link\u001b]8;;\u0007"}`, "echo green link"},
		{"Bash", `{"description":"Run it","command":"go test ./...\ngo vet ./..."}`, "go test ./... …"},
		{"Read", `{"file_path":"/Users/test/projects/alpha/internal/x.go"}`, "internal/x.go"},
		{"Read", `{"file_path":"/Users/test/elsewhere/x.go"}`, "/Users/test/elsewhere/x.go"},
		{"Workflow", `{"scriptPath":"/Users/test/projects/alpha/run.js"}`, "run.js"},
		{"mcp__notes__find", `{"limit":3,"query":"   ","topic":"comma rules"}`, `topic="comma rules"`},
		{"Write", `{"file_path":"/Users/test/projects/alpha/big.json","content":"{\"widget`, "big.json"},
		{"Bash", `{"command":"`, ""},
		{"Bash", `not json`, ""},
	} {
		if got := inputOf(tt.name, []byte(tt.input), testCwd).line(); got != tt.want {
			t.Errorf("%s %s: %q, want %q", tt.name, tt.input, got, tt.want)
		}
	}
}

// A long unknown tool's value is cut inside its quotes, so the errand's
// scrubber still sees a closing quote to take it whole.
func TestCallInputKeepsALongQuotedValueClosed(t *testing.T) {
	long := strings.Repeat("a", 300)
	got := inputOf("mcp__x__login", []byte(`{"api_key":"`+long+`"}`), "").line()
	switch {
	case !strings.HasPrefix(got, `api_key="`):
		t.Errorf("callInput = %q, want api_key quoted", got)
	case !strings.HasSuffix(got, `"`):
		t.Errorf("callInput = %q, want a closing quote", got)
	case len([]rune(got)) > inputRunes:
		t.Errorf("callInput = %d runes, over %d", len([]rune(got)), inputRunes)
	}
}

// toolResultLine returns a user record holding call id's result, its fields
// in 2.1.292's order, with its newline.
func toolResultLine(t *testing.T, id, content string) string {
	t.Helper()
	text, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	return `{"parentUuid":"11111111-2222-4333-8444-000000000001","isSidechain":false,"promptId":"p-1","type":"user",` +
		`"message":{"role":"user","content":[{"tool_use_id":"` + id + `","type":"tool_result","content":` + string(text) + `}]},` +
		`"uuid":"11111111-2222-4333-8444-000000000002","timestamp":"2026-10-07T09:30:00.000Z","sessionId":"` + testSession + `","version":"2.1.292"}` + "\n"
}

// A 44 MB transcript, larger than any seen: its end and pages back from it
// each allocate a bounded amount whatever its size, never the whole file.
func TestTranscriptPagesWithinBounds(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a 48 MB file")
	}
	f := newReaderFixture(t)
	lines := conversation(t)
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(f.path)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := `{"type":"file-history-snapshot","messageId":"m-1","snapshot":{"files":"` + strings.Repeat("s", 200<<10) + `"},"isSnapshotUpdate":false}` + "\n"
	huge := toolResultLine(t, "toolu_01B", strings.Repeat("x", 3<<20))
	written := 0
	for i := 0; written < 48<<20; i++ {
		chunk := strings.Join(lines, "") + snapshot
		if i%8 == 0 {
			chunk += huge
		}
		n, err := out.WriteString(chunk)
		if err != nil {
			t.Fatal(err)
		}
		written += n
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	tr := f.read(node.TranscriptQuery{})
	for range 5 {
		tr = f.read(node.TranscriptQuery{Before: tr.Start})
	}
	runtime.ReadMemStats(&after)
	// About 2 MB; the race detector's bookkeeping makes it 9.
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 16<<20 {
		t.Errorf("six pages of a %d MB transcript allocated %d MB", written>>20, alloc>>20)
	}
	if len(tr.Records) != defaultPage && len(tr.Records) != defaultPage+1 {
		t.Errorf("a page back has %d records", len(tr.Records))
	}
}
