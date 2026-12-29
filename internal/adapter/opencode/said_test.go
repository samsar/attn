package opencode

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
)

// said is what is read of s from from: each message with its record, and the
// last part.
func said(t *testing.T, a *Adapter, s harness.Spoken, from int64) ([]string, harness.SaidPart, error) {
	t.Helper()
	var out []string
	var last harness.SaidPart
	err := a.ReadSaid(t.Context(), s, from, func(p harness.SaidPart) error {
		for _, m := range p.Said {
			out = append(out, fmt.Sprintf("%s %s: %s", m.Record, m.Kind, m.Text))
		}
		last = p
		return nil
	})
	return out, last, err
}

func says(t *testing.T, a *Adapter, s harness.Spoken, from int64, want ...string) harness.SaidPart {
	t.Helper()
	got, last, err := said(t, a, s, from)
	if err != nil || !slices.Equal(got, want) || !last.End {
		t.Fatalf("said %q, %v; want %q", got, err, want)
	}
	return last
}

// listed is the session id as the index is given it now.
func listed(t *testing.T, a *Adapter, id string) harness.Spoken {
	t.Helper()
	all, err := a.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.Session == id {
			return s
		}
	}
	t.Fatalf("%s isn't listed", id)
	return harness.Spoken{}
}

// everythingSaid is every message of every session and subagent.
func everythingSaid(t *testing.T, a *Adapter) (out []string) {
	t.Helper()
	all, err := a.Conversations()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		subagents, err := a.Subagents(c)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range append([]harness.Spoken{c}, subagents...) {
			got, last, err := said(t, a, s, 0)
			if err != nil {
				t.Fatal(err)
			}
			out = append(append(out, got...), last.Named, last.Folder)
		}
	}
	return out
}

const newMessage = `INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('%s', '%s', '%s', %d, %d, %d, '%s')`

// The index gets what you and OpenCode said in each session, with its title and
// folder, and of a subagent its report; then what was said since, under the
// session's mark, once it is whole. A revert that took words back says so.
func TestWhatWasSaid(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	c := listed(t, a, msgsSession)
	got, last, err := said(t, a, c, 0)
	if err != nil || last.Named == "" || last.Folder == "" || !last.End || last.Offset > c.Size {
		t.Fatalf("its last part: %+v, %v", last, err)
	}
	var want []string
	for _, r := range msgsRecords {
		if strings.Contains(r, " prompt: ") || strings.Contains(r, " text: ") {
			want = append(want, strings.ReplaceAll(r, "⏎", "\n"))
		}
	}
	working := want[len(want)-1] // the reply it is still writing
	if !slices.Equal(got, want[:len(want)-1]) {
		t.Errorf("said\n%q\nand its transcript has\n%q", got, want)
	}

	subagents, err := a.Subagents(c)
	ids := make([]string, 0, len(subagents))
	for _, s := range subagents {
		ids = append(ids, s.Item)
		if got, _, err := said(t, a, s, 0); err != nil || len(got) > 1 || len(got) == 1 && !strings.Contains(got[0], " text: ") {
			t.Errorf("%s's report: %q, %v", s.Item, got, err)
		}
	}
	slices.Sort(ids)
	if want := []string{grandKid, fgKid, bgKid}; err != nil || len(ids) != 3 || !slices.Contains(ids, want[0]) || !slices.Contains(ids, want[1]) || !slices.Contains(ids, want[2]) {
		t.Errorf("its subagents: %q, %v", ids, err)
	}

	write(t, db, fmt.Sprintf(newMessage, "msg_new1", msgsSession, "user", 40, msgsBase+200000, msgsBase+200000, `{"text":"what of the walrus","time":{"created":1792600200000}}`),
		fmt.Sprintf(newMessage, "msg_new2", msgsSession, "assistant", 41, msgsBase+201000, msgsBase+201000, `{"content":[{"type":"text","text":"It "}],"time":{"created":1792600201000}}`))
	now := listed(t, a, msgsSession)
	if now.Size == c.Size {
		t.Fatal("two more messages left its mark as it was")
	}
	half := says(t, a, now, last.Offset, working, "40.0 prompt: what of the walrus")
	write(t, db, fmt.Sprintf(`UPDATE session_message SET time_updated = %d, data = '{"content":[{"type":"text","text":"It swims."}],"finish":"stop","time":{"created":1792600201000,"completed":1792600202000}}' WHERE id = 'msg_new2'`, msgsBase+202000))
	done := listed(t, a, msgsSession)
	if done.Size == now.Size {
		t.Fatal("a reply finished left its mark as it was")
	}
	end := says(t, a, done, half.Offset, "41.0 text: It swims.")

	write(t, db, "DELETE FROM session_message WHERE id = 'msg_new2'")
	if back := listed(t, a, msgsSession); back.Size == done.Size {
		t.Error("a revert left its mark as it was")
	} else if _, _, err := said(t, a, back, end.Offset); !errors.Is(err, harness.ErrTakenBack) {
		t.Errorf("after a revert: %v", err)
	}
}

// A session with more than a batch of messages comes in parts, and a session
// deleted is listed no more, nor read.
func TestSaidInParts(t *testing.T) {
	path, db := messagesDB(t)
	a, _ := testAdapter(t, path, nil)
	before, last, err := said(t, a, listed(t, a, msgsSession), 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range messageBatch + 3 {
		write(t, db, fmt.Sprintf(newMessage, fmt.Sprint("msg_n", i), msgsSession, "user", 100+i, msgsBase+300000, msgsBase+300000, fmt.Sprintf(`{"text":"n%d","time":{"created":1792600300000}}`, i)))
	}
	c := listed(t, a, msgsSession)
	parts := 0
	if err := a.ReadSaid(t.Context(), c, last.Offset, func(harness.SaidPart) error { parts++; return nil }); err != nil || parts != 2 {
		t.Errorf("%d parts, %v", parts, err)
	}
	if all, _, err := said(t, a, c, 0); err != nil || len(all) != len(before)+1+messageBatch+3 { // and the reply they follow
		t.Errorf("%d messages from its start, %v", len(all), err)
	}
	// Long messages end a part sooner.
	long := strings.Repeat("a long word ", saidRunes/12)
	for i := range 6 {
		write(t, db, fmt.Sprintf(newMessage, fmt.Sprint("msg_l", i), msgsSession, "user", 500+i, msgsBase+400000, msgsBase+400000, fmt.Sprintf(`{"text":"%s","time":{"created":1792600400000}}`, long)))
	}
	parts, whole := 0, 0
	if err := a.ReadSaid(t.Context(), listed(t, a, msgsSession), 100+messageBatch+3, func(p harness.SaidPart) error { parts, whole = parts+1, whole+len(p.Said); return nil }); err != nil || parts != 2 || whole != 6 {
		t.Errorf("%d long messages in %d parts, %v", whole, parts, err)
	}
	write(t, db, fmt.Sprintf("DELETE FROM session_message WHERE session_id = '%s'", msgsSession), fmt.Sprintf("DELETE FROM session_v2 WHERE id = '%s'", msgsSession))
	all, err := a.Conversations()
	if err != nil || slices.ContainsFunc(all, func(s harness.Spoken) bool { return s.Session == msgsSession }) {
		t.Errorf("a deleted session is still listed, %v", err)
	}
	if _, _, err := said(t, a, c, 0); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("a deleted session: %v", err)
	}
}

// With no database, or another's, nothing says what sessions there are.
func TestNothingToIndex(t *testing.T) {
	a, _ := testAdapter(t, filepath.Join(t.TempDir(), "none.db"), nil)
	if all, err := a.Conversations(); !errors.Is(err, harness.ErrNoTranscripts) || len(all) != 0 {
		t.Errorf("of no database: %+v, %v", all, err)
	}
}
