package opencode

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The messages-2.1.2.sql session the transcript tests read, its
// subagents, and its base time in OpenCode's milliseconds.
const (
	msgsSession = "ses_fakemsgs0011"
	fgKid       = "ses_fakekid00012"
	bgKid       = "ses_fakekid00013"
	grandKid    = "ses_fakegkid0014"
	msgsBase    = 1792600000000
)

// messagesDB is the fixture database with OpenCode 2.1.0's session tables,
// 2.1.2's messages, and the tables attn never reads.
func messagesDB(t *testing.T) (string, *sql.DB) {
	t.Helper()
	return fixtureDB(t, "schema-2.1.0.sql", "forbidden-2.1.0.sql", "sessions-2.1.0.sql", "messages-2.1.2.sql")
}

// describe renders r as the one-line form the tests compare.
func describe(r model.Record) string {
	s := r.ID + " " + string(r.Kind)
	if r.Notice != "" {
		s += " " + string(r.Notice)
	}
	if r.Text != "" {
		s += ": " + strings.ReplaceAll(r.Text, "\n", "⏎")
	}
	if c := r.Tool; c != nil {
		s += " " + c.Name + " " + c.Input
		switch res := c.Result; {
		case res == nil:
			s += " → running"
		case res.Error:
			s += fmt.Sprintf(" → failed, %d lines", res.Lines)
		default:
			s += fmt.Sprintf(" → %d lines", res.Lines)
		}
	}
	return s
}

func describeAll(records []model.Record) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = describe(r)
	}
	return out
}

// read runs a's read of q, failing the test on an error.
func read(t *testing.T, a *Adapter, q node.TranscriptQuery) model.Transcript {
	t.Helper()
	tr, err := a.Read(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// msgsRecords is every record of the fixture session, in order.
var msgsRecords = []string{
	"4.0 notice info: agent: build",
	"5.0 notice info: model: opencode/fake-model-10 → opencode/fake-model-11",
	"6.0 notice info: folder: /Users/test/projects/proj-10 → /Users/test/projects/proj-11",
	"8.0 prompt: fake prompt one: fix the parser",
	"9.0 notice info: Instructions updated: AGENTS.md",
	"10.0 notice info: skill: fake-skill",
	"12.2 text: fake reply one",
	"12.3 tool shell go test ./... → 2 lines",
	"12.4 tool shell go test ./parser → failed, 2 lines",
	"12.5 tool edit internal/parser.go → 1 lines",
	"12.6 tool write internal/parser_test.go → 1 lines",
	"12.7 tool read go.mod → 1 lines",
	"12.8 tool grep func Parse → 1 lines",
	"12.9 tool glob **/*.go → 2 lines",
	"12.10 tool webfetch https://example.invalid/doc → failed, 1 lines",
	"12.11 tool websearch fake query → 1 lines",
	"12.12 tool skill fake-skill → 1 lines",
	"12.13 tool patch *** Begin Patch … → 1 lines",
	`12.14 tool execute const a = await tools.edit({ path: "internal/ast.go" }) … · 2 calls → 1 lines`,
	"12.15 tool fake_mcp_tool target=\"fake target\" → 1 lines",
	"13.0 tool read big.log → 100000 lines",
	"14.0 text: fake reply two",
	"14.1 tool subagent fake foreground task → 3 lines",
	"14.2 tool subagent fake background task → 1 lines",
	`14.3 tool shell git add -A && git commit -m "feat: fake parser fix" → 1 lines`,
	`14.4 tool shell git commit -m "fake commit that failed" → failed, 1 lines`,
	"14.5 tool bash ls → failed, 1 lines",
	"14.6 text: fake summary words",
	"16.0 prompt: !ls -la",
	"16.1 notice output: fake-file-a⏎fake-file-b",
	"17.0 notice compacted: conversation compacted (auto)",
	"18.0 notice task: a background task ended: fake background task",
	"21.0 prompt: fake prompt two: and the lexer",
	"22.0 text: fake working on it",
	"22.1 tool shell go test ./lexer → running",
}

// The end of a session is every record in order, keyed by message seq and
// part index: prompts, replies, one line per tool call with paths relative
// to the folder and first output lines (a non-zero shell exit failed), and
// OpenCode's notices. No reasoning, and nothing from retries, updates
// without a description, or successful turn ends. It stops before a call
// still streaming its input, and End says so. OpenCode 1 sessions read the
// same; aborts and interrupts say so. A plugin's tool reads as a plain call
// whatever its name or metadata: shell failure comes only from shell's types.
func TestTranscriptRecords(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession})
	if got := describeAll(tr.Records); !slices.Equal(got, msgsRecords) {
		t.Errorf("records:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(msgsRecords, "\n"))
	}
	if tr.Start != "" || tr.End != fmt.Sprintf("22.2.%d", msgsBase+92000) || tr.Missing {
		t.Errorf("start %q, end %q, missing %v", tr.Start, tr.End, tr.Missing)
	}
	if r := tr.Records[3]; !r.At.Equal(time.UnixMilli(msgsBase + 10000)) {
		t.Errorf("a prompt's time %v", r.At)
	}
	if r := tr.Records[7]; !r.At.Equal(time.UnixMilli(msgsBase+11100)) || !slices.Equal(r.Tool.Result.Head, []string{"ok      fake/parser    0.1s", "ok      fake/lexer    0.2s"}) {
		t.Errorf("a call's time and first lines: %+v", r)
	}
	for _, c := range []struct {
		session string
		want    []string
	}{
		{"ses_fakeintr0003", []string{"16.0 prompt: fake prompt three", "17.0 text: fake first try", "18.0 tool shell make fake-slow-test → failed, 3 lines",
			"18.1 tool shell make fake-hung-test → failed, 1 lines", "18.2 tool fake_plugin_tool target=\"fake plugin target\" → 1 lines",
			"18.3 tool shell fake plugin shell → 1 lines", "18.4 tool patch target=\"fake plugin patch\" → 1 lines",
			"18.5 tool execute fake plugin code · 2 calls → 1 lines", "18.6 tool shell fake plugin shell past int64 → failed, 1 lines",
			"18.7 notice error: error: aborted", "19.0 notice interrupted: interrupted by you"}},
		{"ses_fakev1aa0008", []string{"0.0 prompt: fake v1 prompt", "1.0 tool bash make build → 1 lines", "1.1 tool read main.go → 1 lines"}},
		{"ses_fakefail0004", []string{"15.0 prompt: fake prompt four", "16.0 notice error: error: rate limited", "17.0 notice error: compaction failed: timed out",
			"18.0 notice error: the turn failed: rate limited"}},
	} {
		if got := describeAll(read(t, a, node.TranscriptQuery{SessionID: c.session}).Records); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n%s\nwant\n%s", c.session, strings.Join(got, "\n"), strings.Join(c.want, "\n"))
		}
	}
}

// Which record each message and part makes, and whether it holds the read
// back. An empty reply, a call streaming input, or a running compaction or
// ! command holds it back until something follows or the response is done,
// then shows nothing. A response error shows only once a message follows,
// since OpenCode clears it when retrying the step. A shell command failed
// if it exits non-zero, times out or is killed by a signal.
func TestSlots(t *testing.T) {
	at := time.UnixMilli(msgsBase)
	tool := func(status string) part {
		return part{typ: "tool", name: "shell", status: status, input: "make", created: at}
	}
	shell := func(ended func(*part)) part {
		p := tool("completed")
		ended(&p)
		return p
	}
	for _, c := range []struct {
		name     string
		m        message
		followed bool
		want     []string // each slot: its record described, "-" for none, "…" while open
	}{
		{"a prompt", message{typ: "user", text: "fix it"}, false, []string{"7.0 prompt: fix it"}},
		{"a blank prompt", message{typ: "user", text: "  "}, false, []string{"-"}},
		{"reasoning, a reply", message{typ: "assistant", parts: []part{{typ: "reasoning", text: "hmm"}, {typ: "text", text: "done"}}}, false,
			[]string{"-", "7.1 text: done"}},
		{"a reply still empty", message{typ: "assistant", parts: []part{{typ: "text"}}}, false, []string{"…"}},
		{"a reply empty, a call after it", message{typ: "assistant", parts: []part{{typ: "text"}, tool("running")}}, false,
			[]string{"-", "7.1 tool shell make → running"}},
		{"a reply empty, its response done", message{typ: "assistant", completed: at, parts: []part{{typ: "text"}}}, false, []string{"-"}},
		{"a call streaming", message{typ: "assistant", parts: []part{tool("streaming")}}, false, []string{"…"}},
		{"a call streaming, followed", message{typ: "assistant", parts: []part{tool("streaming")}}, true, []string{"-"}},
		{"a call ending", message{typ: "assistant", parts: []part{tool("completed"), tool("error")}}, false,
			[]string{"7.0 tool shell make → 0 lines", "7.1 tool shell make → failed, 0 lines"}},
		{"a shell command ending badly", message{typ: "assistant", parts: []part{
			shell(func(p *part) { p.nonZero = true }), shell(func(p *part) { p.timedOut = true }),
			shell(func(p *part) { p.killed = true }), shell(func(*part) {}),
		}}, false, []string{"7.0 tool shell make → failed, 0 lines", "7.1 tool shell make → failed, 0 lines", "7.2 tool shell make → failed, 0 lines",
			"7.3 tool shell make → 0 lines"}},
		{"an error, alone", message{typ: "assistant", errType: "provider.auth"}, false, nil},
		{"an error, followed", message{typ: "assistant", errType: "provider.auth"}, true, []string{"7.0 notice error: error: authentication failed"}},
		{"a turn that succeeded", message{typ: "idle", status: "succeeded"}, false, []string{"-"}},
		{"a turn interrupted", message{typ: "idle", status: "interrupted"}, false, []string{"7.0 notice interrupted: interrupted by you"}},
		{"a turn failed", message{typ: "idle", status: "failed", errType: "fake.new-kind"}, false, []string{"7.0 notice error: the turn failed: fake.new-kind"}},
		{"a compaction running", message{typ: "compaction", status: "running"}, false, []string{"…"}},
		{"a compaction running, followed", message{typ: "compaction", status: "running"}, true, []string{"-"}},
		{"a compaction done", message{typ: "compaction", status: "completed", reason: "manual"}, false, []string{"7.0 notice compacted: conversation compacted (manual)"}},
		{"a ! command running", message{typ: "shell", text: "make", status: "running"}, false, []string{"7.0 prompt: !make", "…"}},
		{"a ! command with no output", message{typ: "shell", text: "true", status: "exited"}, false, []string{"7.0 prompt: !true", "-"}},
		{"an update with no description", message{typ: "system"}, false, []string{"-"}},
		{"a background end with no description", message{typ: "synthetic"}, false, []string{"-"}},
		{"an agent switched", message{typ: "agent-switched", text: "plan"}, false, []string{"7.0 notice info: agent: plan"}},
		{"a kind attn doesn't know", message{typ: "fake-kind", text: "x"}, false, []string{"-"}},
	} {
		c.m.seq, c.m.created = 7, at
		var got []string
		for _, s := range c.m.slots("/Users/test/projects/proj-11", c.followed) {
			switch {
			case !s.settled:
				got = append(got, "…")
			case s.rec == nil:
				got = append(got, "-")
			default:
				got = append(got, describe(*s.rec))
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A page is up to the requested number of records before a cursor; Start
// is the previous page's cursor, "" at the beginning. A cursor whose
// message is gone pages from the end, reset.
func TestTranscriptPages(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	last := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Limit: 5})
	if got := describeAll(last.Records); !slices.Equal(got, msgsRecords[len(msgsRecords)-5:]) || last.Start != "16.2.0" {
		t.Errorf("the last 5: %q, start %q", got, last.Start)
	}
	before := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Before: last.Start, Limit: 5})
	if got := describeAll(before.Records); !slices.Equal(got, msgsRecords[len(msgsRecords)-10:len(msgsRecords)-5]) || before.Start != "14.4.0" || before.End != "" {
		t.Errorf("the 5 before: %q, start %q, end %q", got, before.Start, before.End)
	}
	first := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Before: "8.0.0"})
	if got := describeAll(first.Records); !slices.Equal(got, msgsRecords[:3]) || first.Start != "" {
		t.Errorf("the first: %q, start %q", got, first.Start)
	}
	if at := read(t, a, node.TranscriptQuery{SessionID: msgsSession, At: "120.0", Limit: 5}); !at.Reset || !reflect.DeepEqual(at.Records, last.Records) {
		t.Errorf("at a record attn never indexed: reset %v, %d records", at.Reset, len(at.Records))
	}
	write(t, db, "DELETE FROM session_message WHERE session_id = 'ses_fakemsgs0011' AND seq >= 17")
	if gone := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Before: "18.0.0", Limit: 2}); !gone.Reset ||
		!slices.Equal(describeAll(gone.Records), []string{"16.0 prompt: !ls -la", "16.1 notice output: fake-file-a⏎fake-file-b"}) {
		t.Errorf("a cursor reverted away: %+v", gone)
	}
}

// write runs each statement against the database, as OpenCode's server
// would.
func write(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// Following from the end returns nothing until the session changes, then
// the newly settled slots plus, as updates, earlier records whose messages
// changed (a call ended, a reply filled in). An empty reply holds the read
// back until the response continues. A cursor past the end, or whose
// message a revert removed, reads the end, reset.
func TestTranscriptFollows(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	end := read(t, a, node.TranscriptQuery{SessionID: msgsSession}).End
	if still := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: end}); len(still.Records) > 0 || len(still.Updates) > 0 || still.End != end {
		t.Errorf("nothing new: %+v", still)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = %d, data = json_set(data,
		'$.content[1].state', json('{"status":"completed","input":{"command":"go test ./lexer"},"content":[{"type":"text","text":"ok"}],"metadata":{"exit":0}}'),
		'$.content[2].state', json('{"status":"running","input":{"pattern":"fake"},"metadata":{}}'))
		WHERE session_id = 'ses_fakemsgs0011' AND seq = 22`, msgsBase+93000))
	next := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: end})
	if got := describeAll(next.Records); !slices.Equal(got, []string{"22.2 tool grep fake → running"}) {
		t.Errorf("after a call ended and the next began: %q", got)
	}
	if got := describeAll(next.Updates); !slices.Equal(got, []string{"22.0 text: fake working on it", "22.1 tool shell go test ./lexer → 1 lines"}) {
		t.Errorf("updates %q", got)
	}
	if next.End != fmt.Sprintf("22.3.%d", msgsBase+93000) {
		t.Errorf("end %q", next.End)
	}

	write(t, db, fmt.Sprintf(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES
		('msg_fake3001', 'ses_fakemsgs0011', 'assistant', 23, %d, %d, '{"agent":"build","model":{"id":"m","providerID":"p"},"content":[{"type":"text","text":""}],"time":{"created":1}}')`,
		msgsBase+94000, msgsBase+94000))
	held := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: next.End})
	if len(held.Records) > 0 || held.End != fmt.Sprintf("23.0.%d", msgsBase+94000) {
		t.Errorf("a reply still empty: %q, end %q", describeAll(held.Records), held.End)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = %d, data = json_insert(data, '$.content[#]', json('{"type":"text","text":"filled in"}'))
		WHERE session_id = 'ses_fakemsgs0011' AND seq = 23`, msgsBase+95000))
	passed := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: held.End})
	if got := describeAll(passed.Records); !slices.Equal(got, []string{"23.1 text: filled in"}) {
		t.Errorf("the response gone on: %q", got)
	}

	for _, c := range []struct{ name, cursor, last string }{{"past the end", "99.0.0", "23.1"}, {"reverted away", held.End, "22.2"}} {
		if c.name == "reverted away" {
			write(t, db, "DELETE FROM session_message WHERE session_id = 'ses_fakemsgs0011' AND seq >= 23")
		}
		r := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: c.cursor})
		if !r.Reset || len(r.Records) == 0 || r.Records[len(r.Records)-1].ID != c.last {
			t.Errorf("a cursor %s: reset %v, %q", c.name, r.Reset, describeAll(r.Records))
		}
	}
}

// A follow returns at most one read's worth of changed messages as
// updates; beyond that it reads the end, reset, since a client missing some
// would show them stale.
func TestTranscriptFollowPastWhatAReadGives(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	rows := make([]string, 0, messageBatch+1)
	for i := range messageBatch + 1 {
		at := msgsBase + 100000 + i
		rows = append(rows, fmt.Sprintf(`('msg_fake4%03d', 'ses_fakemsgs0011', 'user', %d, %d, %d, '{"text":"fake prompt %d"}')`, i, 100+i, at, at, i))
	}
	write(t, db, `INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES `+strings.Join(rows, ", "))
	end := read(t, a, node.TranscriptQuery{SessionID: msgsSession}).End
	changed := func(n int) model.Transcript {
		t.Helper()
		write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = time_updated + 1000000,
			data = json_set(data, '$.text', 'changed ' || json_extract(data, '$.text')) WHERE session_id = 'ses_fakemsgs0011' AND seq >= %d`, 100+messageBatch+1-n))
		return read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: end})
	}
	if got := changed(messageBatch); got.Reset || len(got.Updates) != messageBatch || got.Updates[0].Text != "changed fake prompt 1" {
		t.Errorf("%d changed: reset %v, %d updates, the first %q", messageBatch, got.Reset, len(got.Updates), describeAll(got.Updates[:min(1, len(got.Updates))]))
	}
	got := changed(messageBatch + 1)
	if last := got.Records[len(got.Records)-1]; !got.Reset || len(got.Updates) > 0 || last.ID != fmt.Sprintf("%d.0", 100+messageBatch) {
		t.Errorf("%d changed: reset %v, %d updates, the last record %q", messageBatch+1, got.Reset, len(got.Updates), describe(last))
	}
}

// A read after the end polls each step until the session changes or the
// wait is up. Beyond the concurrent-wait limit it is refused, logged once a
// minute; a caller that leaves ends it.
func TestTranscriptWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path, db := messagesDB(t)
		looks := 0
		var mu sync.Mutex
		a, _ := testAdapter(t, path, func(q string) {
			if q != queryEnds {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			// The third look writes after taking its snapshot, so only the
			// fourth sees it.
			if looks++; looks == 3 {
				write(t, db, fmt.Sprintf("UPDATE session_message SET time_updated = %d WHERE session_id = 'ses_fakemsgs0011' AND seq = 21", msgsBase+99000))
			}
		})
		end := read(t, a, node.TranscriptQuery{SessionID: msgsSession}).End
		start := time.Now()
		next := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: end, Wait: 3 * time.Second})
		if took := time.Since(start); took != 2*waitStep || len(next.Updates) == 0 || next.Updates[0].ID != "21.0" {
			t.Errorf("answered after %s with %q, want after two steps with the change", took, describeAll(next.Updates))
		}
		start = time.Now()
		if quiet := read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: next.End, Wait: time.Minute}); time.Since(start) != maxWait || quiet.End != next.End {
			t.Errorf("waiting for nothing: after %s, %+v", time.Since(start), quiet)
		}
		a.waiting.Store(maxWaiting)
		if _, err := a.Read(t.Context(), node.TranscriptQuery{SessionID: msgsSession, After: next.End, Wait: time.Second}); !errors.Is(err, node.ErrBusy) {
			t.Errorf("a read past the cap: %v", err)
		}
		if a.waiting.Load() != maxWaiting {
			t.Errorf("the refused read left %d waiting", a.waiting.Load())
		}
		a.waiting.Store(0)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		if _, err := a.Read(ctx, node.TranscriptQuery{SessionID: msgsSession, After: next.End, Wait: maxWait}); !errors.Is(err, context.Canceled) {
			t.Errorf("an asker who left: %v", err)
		}
	})
}

// A foreign cursor, or two cursors, are refused; a session not in
// session_v2, a malformed id, or a missing database are not found.
func TestTranscriptRefusedAndMissing(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	for _, q := range []node.TranscriptQuery{
		{SessionID: msgsSession, After: "x"}, {SessionID: msgsSession, Before: "1.2"}, {SessionID: msgsSession, After: "-2.0.0"},
		{SessionID: msgsSession, Before: "1.0.0", After: "2.0.0"},
	} {
		if _, err := a.Read(t.Context(), q); !errors.Is(err, node.ErrBadCursor) {
			t.Errorf("%+v: %v, want a bad cursor", q, err)
		}
	}
	for _, id := range []string{"ses_nosuch", "../etc", ""} {
		if tr := read(t, a, node.TranscriptQuery{SessionID: id}); !tr.Missing || tr.Records == nil {
			t.Errorf("%q: %+v, want missing", id, tr)
		}
	}
	gone, _ := testAdapter(t, t.TempDir()+"/opencode.db", nil)
	if tr := read(t, gone, node.TranscriptQuery{SessionID: msgsSession}); !tr.Missing {
		t.Errorf("no database: %+v", tr)
	}
}

// A subagent session at any depth under the agent reads as its own
// transcript; any other session is not found.
func TestTranscriptOfAnItem(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Item: grandKid})
	if got := describeAll(tr.Records); tr.Item != grandKid ||
		!slices.Equal(got, []string{"4.0 prompt: You are a subagent spawned by another session.⏎PLANTED", "5.0 notice error: the turn failed: timed out"}) {
		t.Errorf("the grandchild: %q", got)
	}
	for _, item := range []string{"ses_fakechild0001", msgsSession, "ses_nosuch"} {
		if tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession, Item: item}); !tr.Missing {
			t.Errorf("%s, not under it: %+v", item, tr)
		}
	}
}

// Only a tool output's first lines leave SQLite, however long it is: the
// 300 KB one is cut in the query. No statement selects a row's data or a
// part whole.
func TestOutputsAreCutInTheQuery(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	var got []message
	err := a.db.within(t.Context(), func(tx *sql.Tx) error {
		l, _, err := a.lookAt(t.Context(), tx, msgsSession, "")
		if err != nil {
			return err
		}
		got, err = l.messages(13, 1, false)
		return err
	})
	if err != nil || len(got) != 1 || len(got[0].parts) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if p := got[0].parts[0]; len([]rune(p.output)) > outputChars || p.lines != 99999 {
		t.Errorf("the 300 KB output reached Go as %d runes, %d line breaks", len([]rune(p.output)), p.lines)
	}
	whole := regexp.MustCompile(`(?i)^(?:(?:m\.)?data|p\.value|body)$`)
	for _, q := range statements {
		for _, column := range selected(q) {
			if whole.MatchString(column) {
				t.Errorf("a statement selects %s whole:\n%s", column, q)
			}
		}
	}
}

// selected returns, as written, the columns of q's last SELECT, the one
// whose rows reach Go.
func selected(q string) []string {
	i := strings.LastIndex(q, "\n\t\tSELECT ")
	if i < 0 {
		i = strings.Index(q, "SELECT ")
	}
	list := q[i:]
	list = list[strings.Index(list, "SELECT ")+len("SELECT "):]
	depth, start := 0, 0
	var out []string
	for j, r := range list {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			out = append(out, strings.TrimSpace(list[start:j]))
			start = j + 1
		case depth == 0 && strings.HasPrefix(list[j:], " FROM "):
			return append(out, strings.TrimSpace(list[start:j]))
		}
	}
	return out
}

// The agent's background work is every session under it at any depth,
// newest first: kind, the call's task (else its title), its parent when
// that is a subagent, and its state (running while a turn claims it and a
// server runs, else as its last turn ended). The running count comes from
// the last observation.
func TestWork(t *testing.T) {
	path, _ := messagesDB(t)
	a, p := testAdapter(t, path, nil)
	got, err := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession})
	if err != nil {
		t.Fatal(err)
	}
	ms := func(off int64) time.Time { return time.UnixMilli(msgsBase + off) }
	want := []model.WorkItem{
		{ID: grandKid, Kind: model.WorkSubagent, Parent: fgKid, Type: "general", Label: "fake grandchild task from its call", Status: model.WorkFailed,
			StartedAt: ms(40000), EndedAt: ms(50000), Readable: true},
		{ID: bgKid, Kind: model.WorkSubagent, Type: "explore", Label: "fake background task", Status: model.WorkRunning, StartedAt: ms(32000), Readable: true},
		{ID: fgKid, Kind: model.WorkSubagent, Type: "general", Label: "fake foreground task", Status: model.WorkFinished,
			StartedAt: ms(31000), EndedAt: ms(58000), Readable: true},
	}
	if !reflect.DeepEqual(got.Items, want) || got.Running != (model.WorkCounts{Subagents: 1}) || got.Missing {
		t.Errorf("work:\n got %+v\nwant %+v", got, want)
	}
	tuiShows(a, tuiKey, msgsSession)
	observe(t, a)
	if counts, jobs := a.Running(node.WorkQuery{SessionID: msgsSession}); counts != (model.WorkCounts{Subagents: 1}) || jobs != nil {
		t.Errorf("running %+v, %v", counts, jobs)
	}
	p.end(950)
	observe(t, a)
	if got, _ := a.Work(t.Context(), node.WorkQuery{SessionID: msgsSession}); got.Items[1].Status != model.WorkUnknown {
		t.Errorf("with no server, a claimed subagent: %+v", got.Items[1])
	}
	if got, _ := a.Work(t.Context(), node.WorkQuery{SessionID: "ses_nosuch"}); !got.Missing {
		t.Errorf("a session there isn't: %+v", got)
	}
}

// Facts are your last prompt and the agent's last words; and since you
// looked, its calls, the files they edited (by edit, write, patch, or
// nested in execute's code) newest first, and commits whose command exited
// 0. No recap or pull requests. A read is cached until the session's newest
// message or change moves.
func TestFacts(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	facts := func(since time.Time) model.Facts {
		t.Helper()
		f, err := a.Facts(t.Context(), node.FactsQuery{SessionID: msgsSession, Since: since})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	since := facts(time.UnixMilli(msgsBase + 25000))
	if since.ToolCalls.Count != 6 || since.Files.Count != 0 || since.Commits.Count != 1 || since.Prompt == nil {
		t.Errorf("since you looked: calls %+v, files %+v, commits %+v", since.ToolCalls, since.Files, since.Commits)
	}
	all := facts(time.Time{})
	if all.Prompt == nil || all.Prompt.Text != "fake prompt two: and the lexer" || all.Words == nil || all.Words.Text != "fake working on it" ||
		all.Recap != nil || all.PRs != nil {
		t.Errorf("your prompt, its words: %+v, %+v; recap %v, PRs %v", all.Prompt, all.Words, all.Recap, all.PRs)
	}
	if all.First == nil || all.First.Text != "fake prompt one: fix the parser" || !all.First.At.Before(all.Prompt.At) {
		t.Errorf("the first prompt: %+v", all.First)
	}
	if want := []string{"internal/ast.go", "internal/lexer.go", "internal/token.go", "internal/parser_test.go", "internal/parser.go"}; all.ToolCalls.Count != 20 ||
		all.Files.Count != 5 || !slices.Equal(all.Files.Items, want) {
		t.Errorf("calls %+v, files %+v", all.ToolCalls, all.Files)
	}
	if all.Commits.Count != 1 || !slices.Equal(all.Commits.Items, []string{"feat: fake parser fix"}) || !all.Commits.At.Equal(time.UnixMilli(msgsBase+30300)) {
		t.Errorf("commits %+v", all.Commits)
	}
	// Changed in place without touching its time, which OpenCode never
	// does, so the cached read still holds.
	write(t, db, `UPDATE session_message SET data = json_set(data, '$.text', 'changed') WHERE session_id = 'ses_fakemsgs0011' AND seq = 21`)
	if again := facts(time.Time{}); again.Prompt.Text != "fake prompt two: and the lexer" {
		t.Errorf("kept: %+v", again.Prompt)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = %d WHERE session_id = 'ses_fakemsgs0011' AND seq = 21`, msgsBase+99000))
	if fresh := facts(time.Time{}); fresh.Prompt.Text != "changed" {
		t.Errorf("read again once it changed: %+v", fresh.Prompt)
	}
	mine := facts(time.Time{})
	mine.Prompt.Text = "a caller's"
	if facts(time.Time{}).Prompt.Text != "changed" {
		t.Error("a caller's change reached the next")
	}
	if missing, err := a.Facts(t.Context(), node.FactsQuery{SessionID: "ses_nosuch"}); err != nil || !missing.Missing {
		t.Errorf("a session there isn't: %+v, %v", missing, err)
	}
}

// An answer longer than a fact holds is cut, and keeps its last paragraph
// beside.
func TestFactsOfALongAnswer(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	if _, err := db.Exec(`UPDATE session_message SET data = json_set(data, '$.content', json_array(json_object('type', 'text', 'text', ?)))
		WHERE session_id = ? AND seq = 22`, strings.Repeat("what I did ", 800)+"\n\nShall I push it?", msgsSession); err != nil {
		t.Fatal(err)
	}
	f, err := a.Facts(t.Context(), node.FactsQuery{SessionID: msgsSession})
	if err != nil || f.Words == nil || !f.Words.Cut || f.Words.End != "Shall I push it?" || strings.Contains(f.Words.Text, "push") {
		t.Errorf("words %+v, %v", f.Words, err)
	}
}

// Plugin tools may use any name (even a built-in's) and any metadata:
// their calls count, but no file is read from metadata in types patch and
// execute never write.
func TestFactsOfPluginsTools(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	f, err := a.Facts(t.Context(), node.FactsQuery{SessionID: "ses_fakeintr0003"})
	if err != nil {
		t.Fatal(err)
	}
	if f.ToolCalls.Count != 7 || f.Files.Count != 0 {
		t.Errorf("calls %+v, files %+v", f.ToolCalls, f.Files)
	}
}

// Facts redone because OpenCode opened the database during an immutable
// read count each call once, and the cached read agrees.
func TestFactsReadAgainCountOnce(t *testing.T) {
	path, db := messagesDB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	var opencode *sql.DB
	t.Cleanup(func() {
		if opencode != nil {
			opencode.Close()
		}
	})
	reads := 0
	a, _ := testAdapter(t, path, func(q string) {
		if q != queryCalls {
			return
		}
		reads++
		if opencode != nil {
			return
		}
		var err error
		if opencode, err = sql.Open("sqlite", path+"?_pragma=journal_mode(wal)"); err != nil {
			t.Fatal(err)
		}
		write(t, opencode, `UPDATE session_v2 SET title = 'fake title, renamed' WHERE id = 'ses_fakemsgs0011'`)
	})
	for _, which := range []string{"read again", "kept"} {
		f, err := a.Facts(t.Context(), node.FactsQuery{SessionID: msgsSession})
		if err != nil {
			t.Fatal(err)
		}
		if f.ToolCalls.Count != 20 {
			t.Errorf("%s: %d calls, want 20", which, f.ToolCalls.Count)
		}
	}
	if reads != 2 {
		t.Errorf("calls read %d times, want twice: the immutable read and the one after OpenCode opened it", reads)
	}
}

// A run's context is the newest response's five token counts after the
// last completed compaction, against the window a TUI reported for its
// model: none until a post-compaction response records one, and no window
// unless a TUI reported it. Spend sums the session and all under it.
func TestContextAndSpend(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, msgsSession)
	run := func() node.Run {
		t.Helper()
		r, ok := byKey(observe(t, a).Runs)[RunKey(msgsSession)]
		if !ok {
			t.Fatal("no run of the session")
		}
		return r
	}
	r := run()
	if r.Conversation.Context != (node.Context{}) || r.Conversation.Model != "opencode/fake-model-11" {
		t.Errorf("after a compaction, before a response: %+v", r.Conversation)
	}
	if want := (model.Spent{Input: 66000, Output: 5150, Reasoning: 1000, CacheRead: 140000, CacheWrite: 3500, CostUSD: 0.42}); r.Conversation.Spent == nil ||
		!sameSpent(*r.Conversation.Spent, want) {
		t.Errorf("spent %+v, want %+v", r.Conversation.Spent, want)
	}
	if r.Work != (model.WorkCounts{Subagents: 1}) || r.ShellLeft {
		t.Errorf("a turn running, a subagent with it: work %+v, left %v", r.Work, r.ShellLeft)
	}
	write(t, db, `UPDATE session_message SET data = json_set(data, '$.tokens', json('{"input":100,"output":20,"reasoning":3,"cache":{"read":4000,"write":7}}'),
		'$.model', json('{"id":"fake-model-12","providerID":"opencode"}')) WHERE session_id = 'ses_fakemsgs0011' AND seq = 22`)
	if c := run().Conversation; c.Context != (node.Context{Tokens: 4130}) || c.Model != "opencode/fake-model-12" {
		t.Errorf("a response after it, no window known: %+v", c)
	}
	e := model.HookEvent{V: 1, Harness: ID, Event: ReportTabs, At: time.Now(), Version: "2.1.2",
		Tabs: []model.HookTab{{SessionID: msgsSession, Active: true, Model: "opencode/fake-model-12", Window: 200000}}}
	a.Take(withReporter(e, tuiKey))
	if c := run().Conversation; c.Context != (node.Context{Tokens: 4130, Window: 200000}) {
		t.Errorf("its model's window reported: %+v", c.Context)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_v2 SET time_suspended = NULL, time_idle = %d WHERE id = 'ses_fakemsgs0011'`, msgsBase+96000))
	if r := run(); !r.ShellLeft || r.Because != model.BecauseTurnDone || r.Work != (model.WorkCounts{Subagents: 1}) {
		t.Errorf("its turn done, a subagent running: %+v", r)
	}
}

// sameSpent reports whether a and b are equal, allowing for rounding in
// summed costs.
func sameSpent(a, b model.Spent) bool {
	costs := a.CostUSD - b.CostUSD
	a.CostUSD, b.CostUSD = 0, 0
	return a == b && costs < 1e-9 && costs > -1e-9
}

// A session's server is the one that passed its root's latest event, else
// the only server; with several and no event, none.
func TestServer(t *testing.T) {
	path, _ := messagesDB(t)
	a, p := testAdapter(t, path, nil)
	tuiShows(a, tuiKey, msgsSession)
	observe(t, a)
	if pid, start, ok := a.Server(msgsSession); !ok || pid != 950 || !start.Equal(tuiStart) {
		t.Errorf("the only server: %d, %v, %v", pid, start, ok)
	}
	p.mu.Lock()
	p.start[951] = tuiStart
	p.mu.Unlock()
	other := node.ProcessKey(951, tuiStart)
	a.Take(withReporter(ServerReport(time.Now()), other))
	if _, _, ok := a.Server(msgsSession); ok {
		t.Error("two servers, no event: one said")
	}
	a.Take(withReporter(model.HookEvent{V: 1, Harness: ID, Event: EventExecutionStarted, SessionID: grandKid, At: time.Now()}, other))
	if pid, _, ok := a.Server(msgsSession); !ok || pid != 951 {
		t.Errorf("a subagent's event passed by the second: %d, %v", pid, ok)
	}
}
