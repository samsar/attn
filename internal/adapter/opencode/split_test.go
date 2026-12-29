package opencode

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The messages-2.4.0.sql session whose responses' parts are rows of
// session_part, its subagent, and its base time in OpenCode's milliseconds.
const (
	splitSession = "ses_fakeprts0015"
	splitKid     = "ses_fakeprtk0016"
	splitBase    = 1792700000000
)

// partsDB is a database OpenCode 2.4 migrated in place: the sessions 2.1
// wrote, their responses inline, and messages-2.4.0.sql's, whose parts are
// rows, plus the tables attn never reads.
func partsDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	return fixtureDB(t, "schema-2.4.0.sql", "forbidden-2.1.0.sql", "sessions-2.1.0.sql", "messages-2.1.2.sql", "messages-2.4.0.sql")
}

// splitDB is messagesDB's sessions on 2.4's tables, every response's parts
// moved into rows as 2.4 moves one it writes again.
func splitDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	return fixtureDB(t, "schema-2.4.0.sql", "forbidden-2.1.0.sql", "sessions-2.1.0.sql", "messages-2.1.2.sql", "split-2.4.0.sql")
}

// splitRecords is every record of the 2.4 session, in order.
var splitRecords = []string{
	"1.0 prompt: fake prompt five: split the parts",
	"2.0 text: fake reply before 2.4",
	"4.0 prompt: fake prompt six",
	"5.1 text: fake split reply",
	"5.2 tool shell go test ./... → 2 lines",
	"5.3 tool shell go test ./split → failed, 2 lines",
	"5.4 tool edit internal/split.go → 1 lines",
	"5.5 tool patch *** Begin Patch … → 1 lines",
	`5.6 tool execute const b = await tools.write({ path: "internal/nested.go" }) … · 1 calls → 1 lines`,
	"5.7 tool read big.log → 100000 lines",
	"5.8 tool webfetch https://example.invalid/split → failed, 1 lines",
	"5.9 tool subagent fake split subagent task → 1 lines",
	`5.10 tool shell git add -A && git commit -m "feat: fake split commit" → 1 lines`,
	"5.11 text: fake split summary",
	"6.0 text: fake split part first",
	"6.1 text: fake inline after the parts",
	"8.0 prompt: fake prompt seven: still going",
	"9.0 text: fake split working",
	"9.1 tool shell go test ./split/more → running",
}

// A response OpenCode 2.4 wrote reads from its part rows, by ordinal
// whatever order they were written in, each kind as an inline part reads
// (reasoning shows nothing): a record is keyed by its place in the
// response, not its ordinal, so the read at ordinal 8 is 5.7. A response
// holding both shapes reads its rows, then its inline parts, as OpenCode
// reads it. A response 2.3 wrote, inline, reads as before beside them. The
// read stops before a call streaming its input, and the end's newest change
// is a part's, its response's row untouched since the response began.
func TestSplitTranscriptRecords(t *testing.T) {
	path, _ := partsDB(t)
	a, _ := testAdapter(t, path, nil)
	tr := read(t, a, node.TranscriptQuery{SessionID: splitSession})
	if got := describeAll(tr.Records); !slices.Equal(got, splitRecords) {
		t.Errorf("records:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(splitRecords, "\n"))
	}
	if tr.Start != "" || tr.End != fmt.Sprintf("9.2.%d", splitBase+92000) || tr.Missing {
		t.Errorf("start %q, end %q, missing %v", tr.Start, tr.End, tr.Missing)
	}
	if r := tr.Records[4]; !r.At.Equal(time.UnixMilli(splitBase+11200)) ||
		!slices.Equal(r.Tool.Result.Head, []string{"ok      fake/split    0.1s", "ok      fake/parts    0.2s"}) {
		t.Errorf("a call's time, from its part, and first lines: %+v", r)
	}
	if r := tr.Records[3]; !r.At.Equal(time.UnixMilli(splitBase + 11000)) {
		t.Errorf("a reply's time, its response's: %v", r.At)
	}
	kid := read(t, a, node.TranscriptQuery{SessionID: splitSession, Item: splitKid})
	if got := describeAll(kid.Records); !slices.Equal(got, []string{"1.0 prompt: fake split subagent prompt", "2.0 text: fake split subagent words"}) {
		t.Errorf("the subagent: %q", got)
	}
	if got := describeAll(read(t, a, node.TranscriptQuery{SessionID: msgsSession}).Records); !slices.Equal(got, msgsRecords) {
		t.Errorf("a session 2.1 wrote, in the same database:\n%s", strings.Join(got, "\n"))
	}
}

// Responses whose every part was moved into rows read exactly as they did
// inline: the same records, times and cursors on every page, item, follow,
// work and facts.
func TestSplitReadsAsInline(t *testing.T) {
	inlinePath, _ := messagesDB(t)
	splitPath, split := splitDB(t)
	var inline, rows int
	if err := split.QueryRow(`SELECT (SELECT count(*) FROM session_message WHERE json_array_length(data, '$.content') > 0),
		(SELECT count(*) FROM session_part)`).Scan(&inline, &rows); err != nil || inline != 0 || rows < 40 {
		t.Fatalf("the split fixture: %d responses inline, %d part rows, %v", inline, rows, err)
	}
	a, _ := testAdapter(t, inlinePath, nil)
	b, _ := testAdapter(t, splitPath, nil)
	end := read(t, a, node.TranscriptQuery{SessionID: msgsSession}).End
	for _, q := range []node.TranscriptQuery{
		{SessionID: msgsSession}, {SessionID: msgsSession, Limit: 5}, {SessionID: msgsSession, Before: "16.2.0", Limit: 5},
		{SessionID: msgsSession, Before: "14.4.0", Limit: 5}, {SessionID: msgsSession, After: end}, {SessionID: msgsSession, After: "12.3.0"},
		{SessionID: msgsSession, Item: fgKid}, {SessionID: msgsSession, Item: bgKid}, {SessionID: msgsSession, Item: grandKid},
		{SessionID: "ses_fakeintr0003"}, {SessionID: "ses_fakev1aa0008"}, {SessionID: "ses_fakefail0004"}, {SessionID: "ses_fakeroot0001"},
	} {
		if want, got := read(t, a, q), read(t, b, q); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v:\n got %q %+v\nwant %q %+v", q, describeAll(got.Records), got, describeAll(want.Records), want)
		}
	}
	for _, id := range []string{msgsSession, "ses_fakeintr0003"} {
		for _, since := range []time.Time{{}, time.UnixMilli(msgsBase + 25000)} {
			q := node.FactsQuery{SessionID: id, Since: since}
			want, werr := a.Facts(t.Context(), q)
			got, gerr := b.Facts(t.Context(), q)
			if werr != nil || gerr != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("facts of %s since %v:\n got %+v %v\nwant %+v %v", id, since, got, gerr, want, werr)
			}
		}
	}
	want, werr := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession})
	got, gerr := b.Work(t.Context(), node.WorkQuery{SessionID: msgsSession})
	if werr != nil || gerr != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("work:\n got %+v %v\nwant %+v %v", got, gerr, want, werr)
	}
}

// Only a tool output's first lines leave SQLite from a part row too: the
// 300 KB one is cut in the query, and no Split statement selects a row's
// data, a part or a call whole.
func TestSplitOutputsAreCutInTheQuery(t *testing.T) {
	path, _ := partsDB(t)
	a, _ := testAdapter(t, path, nil)
	var got []message
	err := a.db.within(t.Context(), func(tx *sql.Tx) error {
		l, _, err := a.lookAt(t.Context(), tx, splitSession, "")
		if err != nil {
			return err
		}
		got, err = l.messages(5, 1, false)
		return err
	})
	if err != nil || len(got) != 1 || len(got[0].parts) != 12 {
		t.Fatalf("%+v, %v", got, err)
	}
	if p := got[0].parts[7]; p.name != "read" || len([]rune(p.output)) > outputChars || p.lines != 99999 {
		t.Errorf("the 300 KB output reached Go as %d runes, %d line breaks, from %q", len([]rune(p.output)), p.lines, p.name)
	}
	whole := regexp.MustCompile(`(?i)^(?:(?:[a-z]\.)?(?:data|value)|body)$`)
	for _, q := range splitTwins {
		for _, column := range selected(q) {
			if whole.MatchString(column) {
				t.Errorf("a statement selects %s whole:\n%s", column, q)
			}
		}
	}
}

// A database without session_part (OpenCode before 2.4) runs no Split
// statement. One whose session_part lacks a column a read needs fails the
// reads of what a session says, naming it, and nothing else: observations
// never read the table.
func TestSplitPartsTableMissing(t *testing.T) {
	path, _ := messagesDB(t)
	var mu sync.Mutex
	var ran []string
	a, _ := testAdapter(t, path, func(q string) {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, q)
	})
	read(t, a, node.TranscriptQuery{SessionID: msgsSession})
	if _, err := a.Facts(t.Context(), node.FactsQuery{SessionID: msgsSession}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	for _, q := range ran {
		for _, twin := range splitTwins {
			if q == twin {
				t.Errorf("ran a Split statement without session_part:\n%s", q)
			}
		}
	}
	mu.Unlock()

	short, db := partsDB(t)
	write(t, db, "ALTER TABLE session_part DROP COLUMN time_updated")
	b, _ := testAdapter(t, short, nil)
	if _, err := b.Read(t.Context(), node.TranscriptQuery{SessionID: splitSession}); !errors.Is(err, ErrNotV2) || !strings.Contains(err.Error(), "time_updated") {
		t.Errorf("a session_part without a column: %v, want ErrNotV2 naming it", err)
	}
	if _, err := b.Work(t.Context(), node.WorkQuery{SessionID: splitSession}); !errors.Is(err, ErrNotV2) {
		t.Errorf("its work: %v, want ErrNotV2", err)
	}
	if _, err := (reader{path: short}).read(t.Context(), []string{splitSession}); err != nil {
		t.Errorf("an observation: %v", err)
	}
}

// Following a 2.4 session sees changes to part rows alone: a call ended
// and the next began, as updates and new records; a part appended. A part
// whose event was timed before a message written ahead of it waits for the
// next change, then comes as an update.
func TestSplitFollows(t *testing.T) {
	path, db := partsDB(t)
	a, _ := testAdapter(t, path, nil)
	after := func(cursor string) model.Transcript {
		t.Helper()
		return read(t, a, node.TranscriptQuery{SessionID: splitSession, After: cursor})
	}
	end := read(t, a, node.TranscriptQuery{SessionID: splitSession}).End
	if still := after(end); len(still.Records) > 0 || len(still.Updates) > 0 || still.End != end {
		t.Errorf("nothing new: %+v", still)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_part SET time_updated = %d, data = json_set(data, '$.state',
		json('{"status":"completed","input":{"command":"go test ./split/more"},"content":[{"type":"text","text":"ok"}],"metadata":{"exit":0}}'))
		WHERE message_id = 'msg_fake5009' AND ordinal = 1`, splitBase+93000),
		fmt.Sprintf(`UPDATE session_part SET time_updated = %d, data = json_set(data, '$.state', json('{"status":"running","input":{"pattern":"split"},"metadata":{}}'))
		WHERE message_id = 'msg_fake5009' AND ordinal = 2`, splitBase+93000))
	next := after(end)
	if got := describeAll(next.Records); !slices.Equal(got, []string{"9.2 tool grep split → running"}) {
		t.Errorf("after a call ended and the next began: %q", got)
	}
	if got := describeAll(next.Updates); !slices.Equal(got, []string{"9.0 text: fake split working", "9.1 tool shell go test ./split/more → 1 lines"}) {
		t.Errorf("updates %q", got)
	}
	if next.End != fmt.Sprintf("9.3.%d", splitBase+93000) {
		t.Errorf("end %q", next.End)
	}

	write(t, db, fmt.Sprintf(`INSERT INTO session_part (message_id, session_id, ordinal, type, call_id, time_created, time_updated, data)
		VALUES ('msg_fake5009', 'ses_fakeprts0015', 3, 'text', NULL, %d, %d, '{"type":"text","text":"fake split more words"}')`, splitBase+94000, splitBase+94000))
	more := after(next.End)
	if got := describeAll(more.Records); !slices.Equal(got, []string{"9.3 text: fake split more words"}) || more.End != fmt.Sprintf("9.4.%d", splitBase+94000) {
		t.Errorf("a part appended: %q, end %q", got, more.End)
	}

	prompt := func(seq, at int) string {
		return fmt.Sprintf(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
			VALUES ('msg_fake60%02d', 'ses_fakeprts0015', 'user', %d, %d, %d, '{"text":"fake prompt %d"}')`, seq, seq, at, at, seq)
	}
	write(t, db, prompt(10, splitBase+96000))
	ahead := after(more.End)
	if got := describeAll(ahead.Records); !slices.Equal(got, []string{"10.0 prompt: fake prompt 10"}) {
		t.Errorf("a prompt: %q", got)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_part SET time_updated = %d, data = json_set(data, '$.text', 'fake split working, changed')
		WHERE message_id = 'msg_fake5009' AND ordinal = 0`, splitBase+95000))
	if quiet := after(ahead.End); len(quiet.Records) > 0 || len(quiet.Updates) > 0 {
		t.Errorf("a part timed before the prompt, alone: %+v", quiet)
	}
	write(t, db, prompt(11, splitBase+97000))
	late := after(ahead.End)
	if got := describeAll(late.Records); !slices.Equal(got, []string{"11.0 prompt: fake prompt 11"}) {
		t.Errorf("the next prompt: %q", got)
	}
	if got := describeAll(late.Updates); !slices.Contains(got, "9.0 text: fake split working, changed") {
		t.Errorf("the part timed before the prompt, once something followed: %q", got)
	}
}

// Facts come from part rows as from inline parts: the last words are the
// newest response's last non-blank reply, the calls, files and commits
// since you looked are its calls'. A part changed, its response's row
// untouched, gives way the cached read. A response holding both shapes
// says its inline words last, as its inline parts follow its rows.
func TestSplitFacts(t *testing.T) {
	path, db := partsDB(t)
	a, _ := testAdapter(t, path, nil)
	facts := func(since time.Time) model.Facts {
		t.Helper()
		f, err := a.Facts(t.Context(), node.FactsQuery{SessionID: splitSession, Since: since})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	all := facts(time.Time{})
	if all.Prompt == nil || all.Prompt.Text != "fake prompt seven: still going" || all.Words == nil || all.Words.Text != "fake split working" {
		t.Errorf("your prompt, its words: %+v, %+v", all.Prompt, all.Words)
	}
	if want := []string{"internal/nested.go", "internal/patched.go", "internal/split.go"}; all.ToolCalls.Count != 10 || all.Files.Count != 3 ||
		!slices.Equal(all.Files.Items, want) {
		t.Errorf("calls %+v, files %+v", all.ToolCalls, all.Files)
	}
	if all.Commits.Count != 1 || !slices.Equal(all.Commits.Items, []string{"feat: fake split commit"}) || !all.Commits.At.Equal(time.UnixMilli(splitBase+29100)) {
		t.Errorf("commits %+v", all.Commits)
	}
	if since := facts(time.UnixMilli(splitBase + 25000)); since.ToolCalls.Count != 2 || since.Files.Count != 0 || since.Commits.Count != 1 {
		t.Errorf("since you looked: calls %+v, files %+v, commits %+v", since.ToolCalls, since.Files, since.Commits)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_part SET time_updated = %d, data = json_set(data, '$.text', 'fake split working, changed')
		WHERE message_id = 'msg_fake5009' AND ordinal = 0`, splitBase+99000))
	if changed := facts(time.Time{}); changed.Words == nil || changed.Words.Text != "fake split working, changed" {
		t.Errorf("read again once a part changed: %+v", changed.Words)
	}
	write(t, db, "DELETE FROM session_part WHERE message_id = 'msg_fake5009'", "DELETE FROM session_message WHERE session_id = 'ses_fakeprts0015' AND seq >= 8")
	if both := facts(time.Time{}); both.Words == nil || both.Words.Text != "fake inline after the parts" || both.Words.At.Compare(time.UnixMilli(splitBase+31000)) != 0 {
		t.Errorf("a response holding both shapes: %+v", both.Words)
	}
}

// A subagent call in a part row labels the session it made; one inline,
// in a session 2.1 wrote, still does.
func TestSplitWork(t *testing.T) {
	path, _ := partsDB(t)
	a, _ := testAdapter(t, path, nil)
	got, err := a.Work(t.Context(), node.WorkQuery{SessionID: splitSession})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.WorkItem{{ID: splitKid, Kind: model.WorkSubagent, Type: "general", Label: "fake split subagent task", Status: model.WorkFinished,
		StartedAt: time.UnixMilli(splitBase + 12010), EndedAt: time.UnixMilli(splitBase + 28000), Readable: true}}
	if !reflect.DeepEqual(got.Items, want) || got.Missing {
		t.Errorf("work:\n got %+v\nwant %+v", got, want)
	}
	inline, err := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession})
	if err != nil {
		t.Fatal(err)
	}
	if labels := []string{inline.Items[0].Label, inline.Items[1].Label, inline.Items[2].Label}; !slices.Equal(labels,
		[]string{"fake grandchild task from its call", "fake background task", "fake foreground task"}) {
		t.Errorf("inline calls' labels: %q", labels)
	}
}

// Over a 2.4 database, an observation and every agent-view read run only
// attn's statements, every Split one and none of those they stand in for,
// and return no planted secret: neither the tables attn never reads' nor
// the text a record never shows.
func TestSplitStatements(t *testing.T) {
	quoted := regexp.MustCompile(`'[^']*'`)
	forbidden := regexp.MustCompile(`(?i)\b(account|account_state|control_account|credential|session_share|kv|env_secret|session|message|part|event|permission)\b`)
	for _, q := range splitTwins {
		if m := forbidden.FindString(quoted.ReplaceAllString(q, "''")); m != "" {
			t.Errorf("%q names %s", q, m)
		}
	}

	path, db := partsDB(t)
	var mu sync.Mutex
	ran := map[string]bool{}
	a, _ := testAdapter(t, path, func(q string) {
		mu.Lock()
		defer mu.Unlock()
		ran[q] = true
	})
	tuiShows(a, tuiKey, splitSession, msgsSession)
	obs, err := a.Observe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]any, 0, 8)
	got = append(got, obs.Runs)
	end := ""
	for _, q := range []node.TranscriptQuery{{SessionID: splitSession}, {SessionID: splitSession, Before: "6.0.0"}, {SessionID: splitSession, Item: splitKid}} {
		tr := read(t, a, q)
		got = append(got, tr)
		if end == "" {
			end = tr.End
		}
	}
	write(t, db, fmt.Sprintf("UPDATE session_part SET time_updated = %d WHERE message_id = 'msg_fake5009' AND ordinal = 0", splitBase+99000))
	got = append(got, read(t, a, node.TranscriptQuery{SessionID: splitSession, After: end}))
	work, err := a.Work(t.Context(), node.WorkQuery{SessionID: splitSession})
	if err != nil {
		t.Fatal(err)
	}
	facts, err := a.Facts(t.Context(), node.FactsQuery{SessionID: splitSession})
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, work, facts, everythingSaid(t, a))
	mu.Lock()
	defer mu.Unlock()
	for q, twin := range splitTwins {
		if !ran[twin] {
			t.Errorf("a Split statement no read ran: %q", twin)
		}
		if ran[q] {
			t.Errorf("ran the statement a Split one stands in for: %q", q)
		}
	}
	for q := range ran {
		if !slices.Contains(statements, q) && !slices.Contains(slices.Collect(maps.Values(splitTwins)), q) {
			t.Errorf("ran a statement of no read's: %q", q)
		}
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	planted := regexp.MustCompile(`PLANTED-(?:account|account_state|control_account|credential|session_share|kv|env_secret|session|message|part)\b|PLANTED-"|PLANTED-split`)
	if m := planted.Find(b); m != nil {
		t.Errorf("a planted secret came back: %s", m)
	}
}
