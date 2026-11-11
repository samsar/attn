package claude

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

// Transcripts shaped as Claude Code 2.1.305 writes them, with made-up
// values: a record per content block, each with the response's usage under
// its message id, output rising as it streams.

const tokenSession = "00000000-0000-4000-8000-0000000000e1"

// responseLine returns one record of response id, at when, of model, with
// its usage.
func responseLine(id, model string, when time.Time, in, write, read, out int64, extra string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":%q,%s"message":{"id":%q,"model":%q,"role":"assistant","content":[{"type":"text","text":"e2e words"}],"usage":{"input_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d}}}`,
		when.UTC().Format(time.RFC3339Nano), tokenSession, extra, id, model, in, write, read, out) + "\n"
}

// costLine returns Claude's totals for a process of session starting at
// start.
func costLine(session string, start int64, cost float64, out int64) string {
	return fmt.Sprintf(`{"type":"cost-state","sessionId":%q,"totalCostUSD":%v,"totalAPIDuration":900,"totalAPIDurationWithoutRetries":800,"totalToolDuration":5,"totalLinesAdded":12,"totalLinesRemoved":3,"totalDuration":4000,"startTime":%d,"modelUsage":{"claude-opus-5-5":{"inputTokens":10,"outputTokens":%d,"cacheReadInputTokens":300,"cacheCreationInputTokens":20,"thinkingTokens":0,"webSearchRequests":0,"costUSD":%v},"claude-haiku-4-5":{"inputTokens":1,"outputTokens":2,"cacheReadInputTokens":3,"cacheCreationInputTokens":4,"thinkingTokens":0,"webSearchRequests":0,"costUSD":0.01}},"hasUnknownModelCost":false}`,
		session, cost, start, out, cost) + "\n"
}

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			t.Fatal(err)
		}
	}
}

// tokenFixture returns an adapter whose config directory holds a
// conversation in /Users/test/projects/api with its transcript, two
// subagents' and a workflow agent's, a workflow journal, a link posing as
// an agent's transcript, and a file of another name.
func tokenFixture(t *testing.T) (*Adapter, string) {
	t.Helper()
	config := t.TempDir()
	a := adapterWith(t, func(c *Config) { c.ConfigDir = config })
	dir := filepath.Join(config, "projects", encodeProjectDir("/Users/test/projects/api"))
	main := filepath.Join(dir, tokenSession+".jsonl")
	writeLines(t, main, `{"type":"user","message":{"role":"user","content":"hi"}}`+"\n")
	sub := filepath.Join(dir, tokenSession, "subagents")
	writeLines(t, filepath.Join(sub, "agent-b2.jsonl"), responseLine("msg_s2", "claude-haiku-4-5", tokenT0, 1, 2, 3, 4, ""))
	writeLines(t, filepath.Join(sub, "agent-a1.jsonl"), responseLine("msg_s1", "claude-haiku-4-5", tokenT0, 1, 2, 3, 4, ""))
	writeLines(t, filepath.Join(sub, "workflows", "wf-1", "agent-w1.jsonl"), responseLine("msg_w1", "claude-haiku-4-5", tokenT0, 1, 2, 3, 4, ""))
	writeLines(t, filepath.Join(sub, "workflows", "wf-1", "journal.jsonl"), `{"type":"started","agentId":"w1"}`+"\n")
	writeLines(t, filepath.Join(sub, "notes.txt"), "not a transcript\n")
	if err := os.Symlink(main, filepath.Join(sub, "agent-link.jsonl")); err != nil {
		t.Fatal(err)
	}
	return a, main
}

var tokenT0 = time.Date(2026, 10, 5, 22, 30, 0, 0, time.UTC)

// A conversation's token files are its transcript, then its subagents' and
// workflow agents', each a regular file; not a workflow journal, a link or
// other files; none for a conversation without a transcript or an invalid
// session id.
func TestTokenFiles(t *testing.T) {
	a, main := tokenFixture(t)
	files, err := a.TokenFiles(tokenSession, "/Users/test/projects/api")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(files))
	for _, f := range files {
		rel, _ := filepath.Rel(filepath.Dir(main), f.Path)
		got = append(got, fmt.Sprintf("%s %v", rel, f.Subagents))
		if f.Inode == 0 || f.Size == 0 {
			t.Errorf("%s: inode %d, size %d", rel, f.Inode, f.Size)
		}
	}
	want := []string{
		tokenSession + ".jsonl false",
		tokenSession + "/subagents/agent-a1.jsonl true",
		tokenSession + "/subagents/agent-b2.jsonl true",
		tokenSession + "/subagents/workflows/wf-1/agent-w1.jsonl true",
	}
	if !slices.Equal(got, want) {
		t.Errorf("files %q, want %q", got, want)
	}
	for _, session := range []string{"00000000-0000-4000-8000-0000000000e2", "../../etc"} {
		if files, err := a.TokenFiles(session, "/Users/test/projects/api"); err != nil || files != nil {
			t.Errorf("%s: %v, %v; want none", session, files, err)
		}
	}
}

// read reads f from place, at most maxBytes, in UTC.
func read(t *testing.T, a *Adapter, path string, sub bool, from harness.TokenPlace, maxBytes int64) harness.TokenRead {
	t.Helper()
	f, ok, err := tokenFile(path, sub)
	if err != nil || !ok {
		t.Fatalf("token file: %v, %v", ok, err)
	}
	r, err := a.ReadTokens(tokenSession, f, from, time.UTC, maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// A response counts once by message id: input and cache from its first
// record, output the highest any record says; none of Claude's own
// (<synthetic>) or unmetered ones; days by each record's time in the given
// zone; an overlong line skipped and counted; lines without usage skipped,
// broken ones included.
func TestReadTokens(t *testing.T) {
	a, main := tokenFixture(t)
	writeLines(t, main,
		responseLine("msg_1", "claude-opus-5-5", tokenT0, 3, 100, 2000, 1, ""),
		responseLine("msg_1", "claude-opus-5-5", tokenT0.Add(time.Second), 3, 100, 2000, 40, ""),
		responseLine("msg_1", "claude-opus-5-5", tokenT0.Add(2*time.Second), 3, 100, 2000, 25, ""),
		`{"type":"attachment","attachment":{"type":"file","content":"the word usage here"}}`+"\n",
		`{"type":"assistant", this line is broken and holds no marker`+"\n",
		responseLine("msg_2", "<synthetic>", tokenT0, 0, 0, 0, 0, ""),
		responseLine("msg_3", "claude-opus-5-5", tokenT0, 9, 9, 9, 9, `"isUnmetered":true,`),
		responseLine("msg_4", "claude-opus-5-5", tokenT0.Add(2*time.Hour), 5, 0, 3000, 7, ""),
		`{"type":"user","message":{"role":"user","content":"`+strings.Repeat("x", tokenLineBytes)+`"}}`+"\n",
		responseLine("msg_5", "claude-haiku-4-5", tokenT0.Add(2*time.Hour), 1, 1, 1, 1, ""),
	)
	r := read(t, a, main, false, harness.TokenPlace{}, 64<<20)
	want := []harness.TokenDay{
		{Day: "2026-10-05", Model: "claude-opus-5-5", Responses: 1, Input: 3, CacheWrite: 100, CacheRead: 2000, Output: 40},
		{Day: "2026-10-06", Model: "claude-haiku-4-5", Responses: 1, Input: 1, CacheWrite: 1, CacheRead: 1, Output: 1},
		{Day: "2026-10-06", Model: "claude-opus-5-5", Responses: 1, Input: 5, CacheRead: 3000, Output: 7},
	}
	if !slices.Equal(r.Days, want) {
		t.Errorf("days %+v\nwant %+v", r.Days, want)
	}
	info, err := os.Stat(main)
	if err != nil {
		t.Fatal(err)
	}
	if r.Place.Offset != info.Size() || r.Place.LastResponse != "msg_5" || r.Place.LastOutput != 1 || r.Place.Skipped != 1 || r.Place.Inode == 0 || r.Unfinished {
		t.Errorf("place %+v, unfinished %v; want the end, msg_5, a line skipped", r.Place, r.Unfinished)
	}
	f, _, err := tokenFile(main, false)
	if err != nil {
		t.Fatal(err)
	}
	local, err := a.ReadTokens(tokenSession, f, harness.TokenPlace{}, time.FixedZone("UTC+3", 3*3600), 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Days) != 2 || local.Days[0].Day != "2026-10-06" {
		t.Errorf("in UTC+3, every response is of the 6th: %+v", local.Days)
	}
}

// A response whose records straddle two reads counts once, the second
// adding only the output it raised; a read goes past its byte limit to the
// end of that line, with nothing unfinished; a line still being written
// waits, reported unfinished.
func TestReadTokensOnFromAPlace(t *testing.T) {
	a, main := tokenFixture(t)
	first := responseLine("msg_1", "claude-opus-5-5", tokenT0, 3, 100, 2000, 1, "")
	writeLines(t, main, first, responseLine("msg_1", "claude-opus-5-5", tokenT0, 3, 100, 2000, 30, ""))
	start, err := os.Stat(main)
	if err != nil {
		t.Fatal(err)
	}
	before := start.Size() - int64(len(first)) - int64(len(responseLine("msg_1", "claude-opus-5-5", tokenT0, 3, 100, 2000, 30, "")))
	r1 := read(t, a, main, false, harness.TokenPlace{}, before+10)
	if len(r1.Days) != 1 || r1.Days[0].Responses != 1 || r1.Days[0].Output != 1 || r1.Place.Offset != before+int64(len(first)) || r1.Unfinished {
		t.Fatalf("the first read: %+v, place %+v, unfinished %v", r1.Days, r1.Place, r1.Unfinished)
	}
	writeLines(t, main, `{"type":"assistant","timestamp":"2026-10-05T22:30:00Z","message":{"id":"msg_2"`)
	r2 := read(t, a, main, false, r1.Place, 64<<20)
	if len(r2.Days) != 1 || r2.Days[0].Responses != 0 || r2.Days[0].Output != 29 || r2.Place.LastOutput != 30 {
		t.Errorf("the second read: %+v, place %+v; want only the output raised", r2.Days, r2.Place)
	}
	info, err := os.Stat(main)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Place.Offset >= info.Size() || !r2.Unfinished {
		t.Errorf("the second read took the line still being written, or didn't say so: %+v, unfinished %v", r2.Place, r2.Unfinished)
	}
}

// A place from another file, or past this one's end, is refused: the file
// was replaced, and its conversation is reread from the start.
func TestReadTokensRefusesAReplacedFile(t *testing.T) {
	a, main := tokenFixture(t)
	writeLines(t, main, responseLine("msg_1", "claude-opus-5-5", tokenT0, 1, 1, 1, 1, ""))
	r := read(t, a, main, false, harness.TokenPlace{}, 64<<20)
	f, _, err := tokenFile(main, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, place := range []harness.TokenPlace{
		{Device: r.Place.Device, Inode: r.Place.Inode + 1, Offset: 10},
		{Device: r.Place.Device, Inode: r.Place.Inode, Offset: r.Place.Offset + 1},
	} {
		if _, err := a.ReadTokens(tokenSession, f, place, time.UTC, 64<<20); !errors.Is(err, harness.ErrPlaceNotOfFile) {
			t.Errorf("place %+v: %v; want it refused", place, err)
		}
	}
}

// Claude's totals: each process's newest, by startTime, under the
// conversation's own id; none from a subagent's file or from records of
// the conversation it was forked from.
func TestReadTokensTotals(t *testing.T) {
	a, main := tokenFixture(t)
	writeLines(t, main,
		costLine("00000000-0000-4000-8000-0000000000aa", 1000, 9, 900),
		costLine(tokenSession, 2000, 1.5, 100),
		costLine(tokenSession, 2000, 2.5, 150),
		costLine(tokenSession, 3000, 0.25, 7),
	)
	r := read(t, a, main, false, harness.TokenPlace{}, 64<<20)
	want := []harness.TokenTotal{
		{Process: 2000, CostUSD: 2.5, Input: 11, CacheWrite: 24, CacheRead: 303, Output: 152, LinesAdded: 12, LinesRemoved: 3, APIMS: 900, DurationMS: 4000},
		{Process: 3000, CostUSD: 0.25, Input: 11, CacheWrite: 24, CacheRead: 303, Output: 9, LinesAdded: 12, LinesRemoved: 3, APIMS: 900, DurationMS: 4000},
	}
	if !slices.Equal(r.Totals, want) {
		t.Errorf("totals %+v\nwant %+v", r.Totals, want)
	}
	sub := filepath.Join(filepath.Dir(main), tokenSession, "subagents", "agent-a1.jsonl")
	writeLines(t, sub, costLine(tokenSession, 5000, 1, 1))
	if r := read(t, a, sub, true, harness.TokenPlace{}, 64<<20); len(r.Totals) != 0 || len(r.Days) != 1 {
		t.Errorf("a subagent's file: totals %+v, days %+v; want its response, no totals", r.Totals, r.Days)
	}
}
