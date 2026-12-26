package opencode

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/harness/harnesstest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

func search(t *testing.T, a *Adapter, q node.SearchQuery) model.Matches {
	t.Helper()
	m, err := a.Search(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func recordIDs(m model.Matches) []string {
	ids := make([]string, len(m.Matches))
	for i, match := range m.Matches {
		ids[i] = match.Record
	}
	return ids
}

// Every record that holds the words is found, whether a response's parts are
// in it or are rows of their own.
func TestSearch(t *testing.T) {
	inline, _ := messagesDB(t)
	rows, _ := splitDB(t)
	parts, _ := partsDB(t)
	for _, tt := range []struct {
		path, session, search string
		want                  []string
		inTools               int
	}{
		{inline, msgsSession, "fix parser", []string{"8.0", "14.3"}, 1},
		{inline, msgsSession, "LEXER", []string{"12.3", "12.9", "12.13", "21.0", "22.1"}, 4},
		{inline, msgsSession, "fake prompt", []string{"8.0", "14.1", "14.2", "21.0"}, 2},
		{inline, msgsSession, "conversation compacted", []string{"17.0"}, 0},
		{inline, msgsSession, "zebra", []string{}, 0},
		{inline, msgsSession, "callid", []string{}, 0},
		{rows, msgsSession, "fix parser", []string{"8.0", "14.3"}, 1},
		{rows, msgsSession, "LEXER", []string{"12.3", "12.9", "12.13", "21.0", "22.1"}, 4},
		{parts, splitSession, "split fake", []string{"1.0", "5.1", "5.2", "5.8", "5.9", "5.10", "5.11", "6.0", "9.0"}, 4},
	} {
		a, _ := testAdapter(t, tt.path, nil)
		m := search(t, a, node.SearchQuery{SessionID: tt.session, Search: tt.search})
		if got := recordIDs(m); !slices.Equal(got, tt.want) || m.Total != len(tt.want) || m.InTools != tt.inTools || m.More || m.TooLong > 0 || m.Missing || m.Reset {
			t.Errorf("%s %q: %q, %+v; want %q", tt.session, tt.search, got, m, tt.want)
		}
	}
}

// The words are found past what a record shows: in the middle of an output that
// a read cuts, in all a tool was given, and in a long message.
func TestSearchPastWhatIsShown(t *testing.T) {
	for _, shape := range []struct {
		name string
		db   func(*testing.T) (string, *sql.DB)
		// output puts text in the output of the 100,000-line read, and given in
		// what it was given.
		output, given string
	}{
		{"inline", messagesDB,
			`UPDATE session_message SET data = json_set(data, '$.content[0].state.content[0].text', json_extract(data, '$.content[0].state.content[0].text') || char(10) || 'a zebra' || char(10) || 'its end') WHERE session_id = 'ses_fakemsgs0011' AND seq = 13`,
			`UPDATE session_message SET data = json_set(data, '$.content[0].state.input.note', 'an okapi') WHERE session_id = 'ses_fakemsgs0011' AND seq = 13`},
		{"rows", splitDB,
			`UPDATE session_part SET data = json_set(data, '$.state.content[0].text', json_extract(data, '$.state.content[0].text') || char(10) || 'a zebra' || char(10) || 'its end') WHERE json_extract(data, '$.id') = 'call_f14'`,
			`UPDATE session_part SET data = json_set(data, '$.state.input.note', 'an okapi') WHERE json_extract(data, '$.id') = 'call_f14'`},
	} {
		t.Run(shape.name, func(t *testing.T) {
			path, db := shape.db(t)
			long := strings.Repeat("words of a message\n", 400) + "a giraffe"
			write(t, db, shape.output, shape.given,
				`UPDATE session_message SET data = json_set(data, '$.text', '`+long+`') WHERE session_id = 'ses_fakemsgs0011' AND seq = 21`)
			a, _ := testAdapter(t, path, nil)
			zebra := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "zebra"})
			if len(zebra.Matches) != 1 || zebra.Matches[0].Record != "13.0" || zebra.Matches[0].Past == nil {
				t.Fatalf("a zebra: %+v", zebra)
			}
			if p := zebra.Matches[0].Past; p.Input || p.Line+len(p.Lines)-1 != p.Of || !slices.Equal(p.Lines[len(p.Lines)-2:], []string{"a zebra", "its end"}) {
				t.Errorf("the lines around it: %+v", p)
			}
			okapi := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "okapi"})
			if len(okapi.Matches) != 1 || okapi.Matches[0].Past == nil || !okapi.Matches[0].Past.Input || !slices.Contains(okapi.Matches[0].Past.Lines, "an okapi") {
				t.Errorf("what it was given: %+v", okapi)
			}
			giraffe := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "giraffe"})
			if !slices.Equal(recordIDs(giraffe), []string{"21.0"}) || giraffe.Matches[0].Past == nil || giraffe.Matches[0].Past.Line != 399 || giraffe.Matches[0].Past.Of != 401 {
				t.Errorf("a long message: %+v", giraffe)
			}
		})
	}
}

// A page cuts a text in SQL before a record is made of it. A search, which reads
// it whole, looks at the same records, and a word past that cut comes with its
// lines, whichever lines the cut leaves in the record.
func TestSearchLooksAtWhatAPageShows(t *testing.T) {
	wide := make([]string, 60) // the page's cut comes within the first ten
	for i := range wide {
		wide[i] = fmt.Sprintf("%d %s", i, strings.Repeat("wide ", 200))
	}
	wide[19] = "a zebra " + wide[19]
	patch := []string{"*** Begin Patch", "*** Update File: a.go", "-an okapi", "+a tapir", "*** End Patch"}
	mcp := `say "hi" to the lemur` + strings.Repeat(" and on", 60) + ` to a c:\ocelot`
	quoted := func(text string) string { return "'" + strings.ReplaceAll(text, "'", "''") + "'" }
	message := func(seq int, field, text string) string {
		return fmt.Sprintf(`UPDATE session_message SET data = json_set(data, '$.%s', %s) WHERE session_id = 'ses_fakemsgs0011' AND seq = %d`, field, quoted(text), seq)
	}
	for _, shape := range []struct {
		name string
		db   func(*testing.T) (string, *sql.DB)
		rows bool
	}{{"inline", messagesDB, false}, {"rows", splitDB, true}} {
		t.Run(shape.name, func(t *testing.T) {
			path, db := shape.db(t)
			part := func(id string, seq, i int, field, text string) string {
				if shape.rows {
					return fmt.Sprintf(`UPDATE session_part SET data = json_set(data, '$.%s', %s) WHERE json_extract(data, '$.id') = '%s'`, field, quoted(text), id)
				}
				return message(seq, fmt.Sprintf("content[%d].%s", i, field), text)
			}
			write(t, db,
				part("call_f14", 13, 0, "state.content[0].text", strings.Join(wide, "\n")),
				part("call_f11", 12, 13, "state.input.patchText", strings.Join(patch, "\n")),
				part("call_f13", 12, 15, "state.input.target", mcp),
				message(21, "text", strings.Repeat("a line\r\n", 500)+strings.Repeat("a giraffe\r\n", 3)),
				message(16, "output.output", strings.Join(wide, "\n")),
				message(16, "command", "ls "+strings.Repeat("dir ", 1200)+"gecko"))
			a, _ := testAdapter(t, path, nil)
			q := node.SearchQuery{SessionID: msgsSession}
			harnesstest.Search(t, a, q, "axolotl", "zebra", "giraffe", "okapi", "lemur", "ocelot", "gecko", "wide", "wide zebra", "fake", "lexer")
			for _, tt := range []struct {
				search string
				want   []string
				past   *model.Passage // of the first
			}{
				{"zebra", []string{"13.0", "16.1"}, &model.Passage{Line: 18, Of: 60, Lines: []string{
					wide[17][:240] + "…", wide[18][:240] + "…", wide[19][:240] + "…", wide[20][:240] + "…", wide[21][:240] + "…"}}},
				{"okapi", []string{"12.13"}, &model.Passage{Input: true, Line: 2, Of: 5, Lines: patch[1:]}},
				{"lemur", []string{"12.15"}, nil},
			} {
				m := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: tt.search})
				if !slices.Equal(recordIDs(m), tt.want) || !reflect.DeepEqual(m.Matches[0].Past, tt.past) {
					t.Errorf("%q: %q, %+v; want %q, %+v", tt.search, recordIDs(m), m.Matches[0].Past, tt.want, tt.past)
				}
			}
			page, whole := recordsRead(t, a, false), recordsRead(t, a, true)
			if len(page) < len(msgsRecords) || !reflect.DeepEqual(whole, page) {
				t.Errorf("a search looks at\n%q\nand a page has\n%q", describeAll(whole), describeAll(page))
			}
		})
	}
}

// recordsRead is the records of the fixture session's messages, read for a
// search (whole) or for a page.
func recordsRead(t *testing.T, a *Adapter, whole bool) (out []model.Record) {
	t.Helper()
	err := a.within(t.Context(), func(tx *sql.Tx) error {
		l, _, err := a.lookAt(t.Context(), tx, msgsSession, "")
		if err != nil {
			return err
		}
		ms, err := l.read(queryAfter, []any{l.id, 0, 1000}, whole)
		for _, m := range ms {
			for _, s := range m.slots(l.cwd, l.followed(m)) {
				if s.rec != nil {
					out = append(out, *s.rec)
				}
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Searched on from its end, a search finds what was written since, and what a
// message not finished then has now.
func TestSearchOn(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	first := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "the lexer"})
	if !slices.Equal(recordIDs(first), []string{"21.0"}) || first.End != "22.0.0" {
		t.Fatalf("first: %+v", first)
	}
	write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = %d, data = json_set(data, '$.content[1].state',
		json('{"status":"completed","input":{"command":"go test ./lexer"},"content":[{"type":"text","text":"a zebra"}],"metadata":{"exit":0}}'))
		WHERE session_id = 'ses_fakemsgs0011' AND seq = 22`, msgsBase+93000),
		fmt.Sprintf(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES
		('msg_fake3001', 'ses_fakemsgs0011', 'user', 23, %d, %d, '{"text":"a zebra in the lexer","time":{"created":1}}')`, msgsBase+94000, msgsBase+94000))
	for _, tt := range []struct {
		search string
		want   []string
	}{{"lexer", []string{"22.1", "23.0"}}, {"zebra", []string{"22.1", "23.0"}}, {"parser", []string{}}} {
		next := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: tt.search, After: first.End})
		if !slices.Equal(recordIDs(next), tt.want) || next.End != "23.0.0" || next.Reset {
			t.Errorf("%q since: %+v, want %q", tt.search, next, tt.want)
		}
	}
	write(t, db, "DELETE FROM session_message WHERE session_id = 'ses_fakemsgs0011' AND seq >= 22")
	if back := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "the lexer", After: "23.0.0"}); !back.Reset || !slices.Equal(recordIDs(back), []string{"21.0"}) {
		t.Errorf("once reverted: %+v", back)
	}
}

// A search goes through a session messageBatch messages at a time, and one that
// runs out of time says where it came to.
func TestSearchALongSession(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	rows := make([]string, 0, 3*messageBatch)
	for i := range cap(rows) {
		rows = append(rows, fmt.Sprintf(`('msg_long%05d', 'ses_fakemsgs0011', 'user', %d, 1, 1, '{"text":"zebra %d","time":{"created":1}}')`, i, 100+i, i))
	}
	write(t, db, "INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES "+strings.Join(rows, ","))
	whole := search(t, a, node.SearchQuery{SessionID: msgsSession, Search: "zebra"})
	if whole.Total != len(rows) || whole.End != fmt.Sprintf("%d.0.0", 99+len(rows)) {
		t.Errorf("%d found to %s, want %d", whole.Total, whole.End, len(rows))
	}
	q := node.SearchQuery{SessionID: msgsSession, Search: "zebra"}
	found := map[string]bool{}
	for turns := 0; ; turns++ {
		m, err := a.search(t.Context(), q, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range m.Matches {
			found[match.Record] = true
		}
		if !m.More {
			break
		}
		if m.End == q.After || turns > 10 {
			t.Fatalf("no further than %s", m.End)
		}
		q.After = m.End
	}
	if len(found) != len(rows) {
		t.Errorf("%d found bit by bit, want %d", len(found), len(rows))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.Search(ctx, q); !errors.Is(err, context.Canceled) {
		t.Errorf("the asker gone: %v", err)
	}
}

func TestSearchMissingAndRefused(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	for _, q := range []node.SearchQuery{{SessionID: "ses_nosuch"}, {SessionID: "../x"}, {SessionID: msgsSession, Item: "ses_fakechild0001"}} {
		q.Search = "fake"
		if m := search(t, a, q); !m.Missing || m.Matches == nil {
			t.Errorf("%+v: %+v", q, m)
		}
	}
	if m := search(t, a, node.SearchQuery{SessionID: msgsSession, Item: grandKid, Search: "subagent spawned"}); !slices.Equal(recordIDs(m), []string{"4.0"}) || m.Item != grandKid {
		t.Errorf("a subagent's: %+v", m)
	}
	if _, err := a.Search(t.Context(), node.SearchQuery{SessionID: msgsSession, Search: "fake", After: "nonsense"}); !errors.Is(err, node.ErrBadCursor) {
		t.Errorf("a bad cursor: %v", err)
	}
	none, _ := testAdapter(t, path+".none", nil)
	if m := search(t, none, node.SearchQuery{SessionID: msgsSession, Search: "fake"}); !m.Missing {
		t.Errorf("no database: %+v", m)
	}
}

// A transcript opens at a record with some before it, on to its end or, with
// More, to where the next read goes on.
func TestTranscriptOpensAtARecord(t *testing.T) {
	path, _ := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	ids := make([]string, len(msgsRecords))
	for i, r := range msgsRecords {
		ids[i], _, _ = strings.Cut(r, " ")
	}
	for i, id := range ids {
		tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession, At: id, Limit: 6})
		at := slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == id })
		if at < 0 || tr.Reset {
			t.Fatalf("at %s: %q, reset %v", id, describeAll(tr.Records), tr.Reset)
		}
		first := i - at
		if !slices.Equal(describeAll(tr.Records), msgsRecords[first:first+len(tr.Records)]) || at == 0 && i > 0 {
			t.Errorf("at %s: %q", id, describeAll(tr.Records))
		}
		if more := first+len(tr.Records) < len(msgsRecords); more != tr.More {
			t.Errorf("at %s: more %v, with the first %d of %d", id, tr.More, first+len(tr.Records), len(msgsRecords))
		}
		all := tr.Records
		for turns := 0; tr.More; turns++ {
			if turns > len(ids) {
				t.Fatalf("at %s: no end", id)
			}
			tr = read(t, a, node.TranscriptQuery{SessionID: msgsSession, After: tr.End, Limit: 6})
			all = append(all, tr.Records...)
		}
		if !slices.Equal(describeAll(all), msgsRecords[first:]) {
			t.Errorf("on from %s: %q", id, describeAll(all))
		}
	}
	if tr := read(t, a, node.TranscriptQuery{SessionID: msgsSession, At: "14.99", Limit: 3}); !tr.Reset {
		t.Errorf("at no record: %+v", tr)
	}
}

// A text cut at what a search reads of one is counted, so the answer says it
// didn't go through all.
func TestTooLongToSearch(t *testing.T) {
	long := strings.Repeat("é", wholeChars)
	if !(message{uncut: uncut{output: long}}).tooLong() || (message{uncut: uncut{output: long[:len(long)-2]}}).tooLong() || !(message{parts: []part{{uncut: uncut{given: long}}}}).tooLong() {
		t.Error("a text as long as is read of one, or not")
	}
}

var _ harness.Transcripts = (*Adapter)(nil)
