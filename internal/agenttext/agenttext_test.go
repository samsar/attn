package agenttext

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/model"
)

// fakeTranscript pages records as the API does: size records before a
// cursor "c<n>" (the records before the n-th), or the end, whose End reads
// the same page again. A cursor of another file ("x…") resets to the end,
// as the API's does.
type fakeTranscript struct {
	session string
	records []model.Record
	size    int
	missing bool
	reads   int
	// From read number replacedFrom on (1 is the first), every cursor is of a
	// replaced file; from slowFrom on, every read times out. 0 means never.
	replacedFrom, slowFrom int
}

func (f *fakeTranscript) page(_ context.Context, session, before string) (model.Transcript, error) {
	f.reads++
	if f.slowFrom > 0 && f.reads >= f.slowFrom {
		return model.Transcript{}, fmt.Errorf("get the transcript: %w", context.DeadlineExceeded)
	}
	if session != "" && session != f.session {
		return model.Transcript{}, fmt.Errorf("asked for session %q, not %q", session, f.session)
	}
	out := model.Transcript{SessionID: f.session, Missing: f.missing}
	if f.missing {
		return out, nil
	}
	end := len(f.records)
	switch {
	case before == "":
		out.End = "c" + strconv.Itoa(end)
	case strings.HasPrefix(before, "x") || f.replacedFrom > 0 && f.reads >= f.replacedFrom:
		out.Reset, out.End = true, "c"+strconv.Itoa(end)
	default:
		n, err := strconv.Atoi(strings.TrimPrefix(before, "c"))
		if err != nil || n > end {
			return model.Transcript{}, fmt.Errorf("bad cursor %q", before)
		}
		end = n
	}
	start := max(end-f.size, 0)
	out.Records = slices.Clone(f.records[start:end])
	if start > 0 {
		out.Start = "c" + strconv.Itoa(start)
	}
	return out, nil
}

func prompt(text string) model.Record { return model.Record{Kind: model.RecordPrompt, Text: text} }
func reply(text string) model.Record  { return model.Record{Kind: model.RecordText, Text: text} }

func toolCall(name, input string, head ...string) model.Record {
	return model.Record{Kind: model.RecordTool, Tool: &model.ToolCall{Name: name, Input: input, Result: &model.ToolResult{Lines: len(head), Head: head}}}
}

func notice(kind model.NoticeKind, text string) model.Record {
	return model.Record{Kind: model.RecordNotice, Notice: kind, Text: text}
}

// numbered gives each record an id from its position, as API ids stay
// stable while the transcript grows.
func numbered(rs ...model.Record) []model.Record {
	for i := range rs {
		rs[i].ID = "r" + strconv.Itoa(i)
	}
	return rs
}

func texts(out Text) []string {
	s := make([]string, 0, len(out.Records))
	for _, r := range out.Records {
		s = append(s, r.Kind+" "+r.Text)
	}
	return s
}

// An answer holds prompts, replies and a line per call, never a result or
// notice: the newest that fit its budget, and where it stopped.
func TestReadText(t *testing.T) {
	long := strings.Repeat("x", 120)
	tests := []struct {
		name    string
		records []model.Record
		size    int
		budget  int
		want    []string
		before  bool
	}{
		{
			name: "all of it, from its start",
			records: []model.Record{
				prompt("tidy the widget"), reply("on it"), toolCall("Bash", "go test ./widget/...", "ok  widget", "PASS"),
				reply("done"),
			},
			size: 10, budget: 1000,
			want: []string{"prompt tidy the widget", "reply on it", "tool Bash: go test ./widget/...", "reply done"},
		},
		{
			name: "no notices",
			records: []model.Record{
				prompt("hello"), notice(model.NoticeOutput, "a command's output"), notice(model.NoticeCompacted, "Conversation compacted"),
				notice(model.NoticeTask, "a background task completed"), reply("hi"),
			},
			size: 10, budget: 1000,
			want: []string{"prompt hello", "reply hi"},
		},
		{
			name:    "the newest that fit, across pages",
			records: []model.Record{prompt("aaaa"), reply("bbbb"), prompt("cccc"), reply("dddd"), prompt("eeee")},
			size:    2, budget: 12,
			want:   []string{"prompt cccc", "reply dddd", "prompt eeee"},
			before: true,
		},
		{
			name:    "the newest alone past the budget, cut from its start",
			records: []model.Record{prompt("older"), reply("0123456789")},
			size:    10, budget: 5,
			want:   []string{"reply …6789"},
			before: true,
		},
		{
			name:    "the conversation's first record alone past the budget: nothing before it",
			records: []model.Record{reply("0123456789")},
			size:    10, budget: 5,
			want: []string{"reply …6789"},
		},
		{
			name:    "a tool's line cut to 100 characters",
			records: []model.Record{toolCall("Bash", long)},
			size:    10, budget: 1000,
			want: []string{"tool Bash: " + strings.Repeat("x", 100-len("Bash: ")-1) + "…"},
		},
		{
			name:    "a call with no input",
			records: []model.Record{toolCall("ExitPlanMode", "")},
			size:    10, budget: 1000,
			want: []string{"tool ExitPlanMode"},
		},
		{
			name:    "nothing to say",
			records: []model.Record{notice(model.NoticeInfo, "Claude Code says")},
			size:    10, budget: 1000,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeTranscript{session: "s1", records: numbered(tt.records...), size: tt.size}
			out, err := Read(t.Context(), f.page, Cursor{}, tt.budget, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			if got := texts(out); !slices.Equal(got, tt.want) {
				t.Errorf("records %q, want %q", got, tt.want)
			}
			if (out.Before != "") != tt.before {
				t.Errorf("before %q, want one: %v", out.Before, tt.before)
			}
			if out.Session != "s1" || out.Records == nil {
				t.Errorf("session %q, records %v", out.Session, out.Records)
			}
		})
	}
}

// Reading back from the end with each answer's before yields every record
// exactly once, in order, for any budget and page size, and never a tool
// result.
func TestReadTextBackToTheStart(t *testing.T) {
	var records []model.Record
	var want []string
	for i := range 23 {
		switch i % 3 {
		case 0:
			records = append(records, prompt(fmt.Sprintf("prompt %d %s", i, strings.Repeat("p", i+1))))
			want = append(want, fmt.Sprintf("prompt prompt %d %s", i, strings.Repeat("p", i+1)))
		case 1:
			records = append(records, toolCall("Read", fmt.Sprintf("file%d.go", i), "SECRET result line "+strconv.Itoa(i)))
			want = append(want, fmt.Sprintf("tool Read: file%d.go", i))
		default:
			records = append(records, notice(model.NoticeOutput, "SECRET output"), reply(fmt.Sprintf("reply %d", i)))
			want = append(want, fmt.Sprintf("reply reply %d", i))
		}
	}
	for _, size := range []int{1, 2, 5, 40} {
		// Each budget holds the longest record whole: only an answer's newest
		// record is ever cut.
		for _, budget := range []int{32, 40, 64, 1000} {
			t.Run(fmt.Sprintf("pages of %d, a budget of %d", size, budget), func(t *testing.T) {
				f := &fakeTranscript{session: "s1", records: numbered(slices.Clone(records)...), size: size}
				var got []string
				var from Cursor
				for range 100 {
					out, err := Read(t.Context(), f.page, from, budget, time.Time{})
					if err != nil {
						t.Fatal(err)
					}
					n := 0
					for _, r := range out.Records {
						n += utf8.RuneCountInString(r.Text)
						if strings.Contains(r.Text, "SECRET") {
							t.Fatalf("a result or a notice reached it: %q", r.Text)
						}
					}
					if n > budget {
						t.Fatalf("an answer of %d characters, past its budget of %d", n, budget)
					}
					got = append(texts(out), got...)
					if out.Before == "" {
						break
					}
					if from, err = ParseCursor(out.Before); err != nil {
						t.Fatal(err)
					}
				}
				if !slices.Equal(got, want) {
					t.Errorf("read back:\n%q\nwant:\n%q", got, want)
				}
			})
		}
	}
}

// A cursor reads on from where its answer stopped, however the transcript
// grew since.
func TestReadTextAsItGrows(t *testing.T) {
	f := &fakeTranscript{session: "s1", records: numbered(prompt("one"), reply("two"), prompt("three"), reply("four")), size: 3}
	first, err := Read(t.Context(), f.page, Cursor{}, 9, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(first); !slices.Equal(got, []string{"prompt three", "reply four"}) {
		t.Fatalf("first answer %q", got)
	}
	f.records = numbered(prompt("one"), reply("two"), prompt("three"), reply("four"), prompt("five"), reply("six"))
	from, err := ParseCursor(first.Before)
	if err != nil {
		t.Fatal(err)
	}
	next, err := Read(t.Context(), f.page, from, 9, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(next); !slices.Equal(got, []string{"prompt one", "reply two"}) || next.Before != "" {
		t.Errorf("next answer %q, before %q", got, next.Before)
	}
}

func TestReadTextRefuses(t *testing.T) {
	for _, tt := range []struct {
		name     string
		from     Cursor
		replaced int // the read from which the transcript is another file
		want     error
	}{
		{"a cursor of a transcript replaced since", Cursor{Session: "s1", Page: "x9"}, 0, ErrStaleCursor},
		{"a record no longer there", Cursor{Session: "s1", Page: "c2", Below: "r7"}, 0, ErrStaleCursor},
		{"a transcript replaced between the pages of one answer", Cursor{}, 2, ErrReplaced},
		{"a cursor's transcript replaced between the pages of one answer", Cursor{Session: "s1", Page: "c2"}, 2, ErrReplaced},
	} {
		f := &fakeTranscript{session: "s1", records: numbered(prompt("one"), reply("two"), prompt("three")), size: 1, replacedFrom: tt.replaced}
		if _, err := Read(t.Context(), f.page, tt.from, 100, time.Time{}); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	for _, bad := range []string{"", "not base64!", "e30", Cursor{Page: "c1"}.String()} {
		if _, err := ParseCursor(bad); err == nil {
			t.Errorf("ParseCursor(%q) took it", bad)
		}
	}
}

func TestReadTextMissing(t *testing.T) {
	f := &fakeTranscript{session: "s1", missing: true}
	out, err := Read(t.Context(), f.page, Cursor{}, 100, time.Time{})
	if err != nil || !out.Missing || out.Records == nil || len(out.Records) != 0 {
		t.Errorf("%+v, %v; want missing, no records", out, err)
	}
}

// A timed-out read ends the answer with what earlier pages gave and a
// cursor to read on; a timeout on the first read is an error.
func TestReadTextOutOfTime(t *testing.T) {
	records := numbered(prompt("one"), reply("two"), prompt("three"), reply("four"), prompt("five"))
	f := &fakeTranscript{session: "s1", records: records, size: 2, slowFrom: 2}
	out, err := Read(t.Context(), f.page, Cursor{}, 1000, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(out); !slices.Equal(got, []string{"reply four", "prompt five"}) || out.Before == "" {
		t.Fatalf("records %q, before %q; want the first page's, and a cursor", got, out.Before)
	}
	from, err := ParseCursor(out.Before)
	if err != nil {
		t.Fatal(err)
	}
	f.slowFrom = 0
	rest, err := Read(t.Context(), f.page, from, 1000, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(rest); !slices.Equal(got, []string{"prompt one", "reply two", "prompt three"}) || rest.Before != "" {
		t.Errorf("read on: %q, before %q; want the rest, to the start", got, rest.Before)
	}
	f.slowFrom = 1
	if _, err := Read(t.Context(), f.page, Cursor{}, 1000, time.Time{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the first read out of time: %v, want its error", err)
	}
}

// A transcript of records that are all left out is read a bounded number
// of pages per answer, with a cursor to go on.
func TestReadTextPagesAreBounded(t *testing.T) {
	records := make([]model.Record, 0, 3*maxPages)
	for range 3 * maxPages {
		records = append(records, notice(model.NoticeInfo, "nothing for the model"))
	}
	f := &fakeTranscript{session: "s1", records: numbered(append([]model.Record{prompt("the first")}, records...)...), size: 1}
	out, err := Read(t.Context(), f.page, Cursor{}, 100, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if f.reads != maxPages || len(out.Records) != 0 || out.Before == "" {
		t.Errorf("%d pages read, %d records, before %q; want %d, none, a cursor", f.reads, len(out.Records), out.Before, maxPages)
	}
}

// A failed call's mark goes past the line cap, still with nothing of its
// result.
func TestFailedMark(t *testing.T) {
	failed := toolCall("Bash", "go test ./sync/...", "--- FAIL: TestSync")
	failed.Tool.Result.Error = true
	long := toolCall("Bash", strings.Repeat("y", 150))
	long.Tool.Result.Error = true
	f := &fakeTranscript{session: "s1", records: numbered(failed, long, toolCall("Read", "sync.go")), size: 10}
	out, err := Read(t.Context(), f.page, Cursor{}, 1000, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"tool Bash: go test ./sync/... · failed", "tool Bash: " + strings.Repeat("y", 100-len("Bash: ")-1) + "… · failed", "tool Read: sync.go"}
	if got := texts(out); !slices.Equal(got, want) {
		t.Errorf("records %q, want %q", got, want)
	}
}

// A read since a time stops at the first record written before it, with
// nothing to read on; records without a time don't stop it.
func TestReadSince(t *testing.T) {
	at := func(r model.Record, minute int) model.Record {
		r.At = time.Date(2026, 10, 20, 12, minute, 0, 0, time.UTC)
		return r
	}
	records := numbered(at(prompt("old"), 1), at(reply("older words"), 2), at(prompt("new"), 5), reply("undated"), at(reply("newest"), 6))
	f := &fakeTranscript{session: "s1", records: records, size: 2}
	out, err := Read(t.Context(), f.page, Cursor{}, 1000, time.Date(2026, 10, 20, 12, 4, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(out); !slices.Equal(got, []string{"prompt new", "reply undated", "reply newest"}) || out.Before != "" {
		t.Errorf("records %q, before %q", got, out.Before)
	}
}

func TestVisible(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"plain", "plain"},
		{"approve\U000E0020\U000E0061\U000E006C\U000E006Cit", "approveit"},
		{"x\U000E0100\U000E01EFy", "xy"},
		{"zero\u200bwidth\u2060joined\u2061\u2062\u2063\u2064", "zerowidthjoined"},
		{"\U0001F468\u200d\U0001F469 \u0646\u200c\u0627", "\U0001F468\u200d\U0001F469 \u0646\u200c\u0627"},
	} {
		if got := Visible(tt.in); got != tt.want {
			t.Errorf("Visible(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
