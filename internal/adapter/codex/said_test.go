package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// spoken is what there is to index, by thread.
func (h *testHome) spoken() map[string]harness.Spoken {
	h.t.Helper()
	all, err := (&Adapter{read: h.read}).Conversations()
	if err != nil {
		h.t.Fatal(err)
	}
	out := map[string]harness.Spoken{}
	for _, s := range all {
		out[s.Session] = s
	}
	return out
}

// said is what is read of s from from: each message, with its record, and the
// parts.
func (h *testHome) said(s harness.Spoken, from int64) ([]string, []harness.SaidPart, error) {
	var out []string
	var parts []harness.SaidPart
	err := (&Adapter{read: h.read}).ReadSaid(h.t.Context(), s, from, func(p harness.SaidPart) error {
		for _, m := range p.Said {
			out = append(out, fmt.Sprintf("%s %s: %s", m.Record, m.Kind, m.Text))
		}
		parts = append(parts, p)
		return nil
	})
	return out, parts, err
}

func (h *testHome) says(what string, s harness.Spoken, from int64, want ...string) harness.SaidPart {
	h.t.Helper()
	got, parts, err := h.said(s, from)
	if err != nil || !slices.Equal(got, want) || len(parts) == 0 || !parts[len(parts)-1].End {
		h.t.Fatalf("%s: said %q, %v; want %q", what, got, err, want)
	}
	return parts[len(parts)-1]
}

// Threads you talk in are indexed, archived and compressed ones too, each with its
// own words alone and its subagents' reports; codex exec's and a reviewer's aren't.
func TestWhatWasSaid(t *testing.T) {
	h := newHome(t)
	if _, err := (&Adapter{read: h.read}).Conversations(); !errors.Is(err, harness.ErrNoTranscripts) {
		t.Fatalf("of no Codex home: %v", err)
	}
	long := strings.Repeat("filler ", 1000) + "zanzibar"
	main := begin(threadN(1), "").prompt("find the walrus\nplease").item(itemCommand, `,"status":"completed","command":["ls"],"aggregated_output":"tusk"`).
		words(long).item(itemPrompt, `,"content":[{"type":"local_image"}]`)
	h.rollout(threadN(1), main.String()+`{"timestamp":"2026-01-02T13:09:00Z","ordin`)
	h.write(strings.Replace(h.path(threadN(2)), sessionsDir, archiveDir, 1), begin(threadN(2), "").prompt("an archived one").String())
	h.packed(threadN(3), begin(threadN(3), "").prompt("a packed one").words("indeed").String())
	h.rollout(threadN(4), begin(threadN(4), `,"source":"exec"`).prompt("a script's").String())
	h.rollout(threadN(5), begin(threadN(5), `,"thread_source":"guardian_review"`).prompt("may it?").String())
	h.rollout(threadN(6), begin(threadN(6), subagentOf(threadN(1), threadN(1))).prompt("look there").words("Looking.").words("It is there.").done().String())
	h.rollout(threadN(7), begin(threadN(7), subagentOf(threadN(1), threadN(6))).prompt("look deeper").String())
	h.rollout(threadN(8), begin(threadN(8), `,"history_mode":"legacy"`).prompt("in the older form").String())
	fork := begin(threadN(9), forkOf(threadN(1), main))
	fork.ordinal = main.ordinal + 1
	h.rollout(threadN(9), fork.prompt("its own").String())
	h.write(h.dir+"/session_index.jsonl", fmt.Sprintf(`{"id":%q,"thread_name":"The packed one"}`+"\n", threadN(3)))

	all := h.spoken()
	if len(all) != 5 {
		t.Fatalf("lists %d threads: %+v", len(all), all)
	}
	first := all[threadN(1)]
	end := h.says("a thread", first, 0, "1.0 prompt: find the walrus\nplease", "3.0 text: "+long)
	if end.Title != "find the walrus" || end.Named != "" || end.Folder != "/Users/test/projects/proj-1" || end.Offset != int64(main.Len()) || end.Offset > first.Size {
		t.Errorf("a thread's part: %+v", end)
	}
	for _, s := range []string{"1.0", "3.0"} {
		tr, err := h.read.Read(t.Context(), node.TranscriptQuery{SessionID: threadN(1), At: s})
		if err != nil || tr.Reset || !slices.ContainsFunc(tr.Records, func(r model.Record) bool { return r.ID == s }) {
			t.Errorf("record %s isn't where a transcript has it: %v", s, err)
		}
	}
	h.says("an archived thread", all[threadN(2)], 0, "1.0 prompt: an archived one")
	packed := h.says("a compressed one", all[threadN(3)], 0, "1.0 prompt: a packed one", "2.0 text: indeed")
	if packed.Named != "The packed one" || packed.Offset != all[threadN(3)].Size {
		t.Errorf("a compressed thread's part: %+v", packed)
	}
	h.says("the older form", all[threadN(8)], 0)
	h.says("a fork", all[threadN(9)], 0, "6.0 prompt: its own")

	subagents, err := (&Adapter{read: h.read}).Subagents(first)
	slices.SortFunc(subagents, func(a, b harness.Spoken) int { return strings.Compare(a.Item, b.Item) })
	if err != nil || len(subagents) != 2 || subagents[0].Session != threadN(1) || subagents[0].Item != threadN(6) {
		t.Fatalf("its subagents: %+v, %v", subagents, err)
	}
	h.says("a subagent", subagents[0], 0, "3.0 text: It is there.")
	h.says("one that said nothing", subagents[1], 0)
}

// What a thread goes on to say is read from where it was left. A revert gives it
// another rollout, read from its start, without what was taken back.
func TestSaidSince(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "").prompt("one").words("two")
	h.rollout(threadN(1), s.String())
	read := h.says("at first", h.spoken()[threadN(1)], 0, "1.0 prompt: one", "2.0 text: two")
	kept, size := s.ordinal, s.Len()
	s.prompt("three")
	h.append(h.path(threadN(1)), s.String()[size:])
	read = h.says("since", h.spoken()[threadN(1)], read.Offset, "3.0 prompt: three")
	if _, _, err := h.said(h.spoken()[threadN(1)], read.Offset-1); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("from inside a line: %v", err)
	}

	was := h.spoken()[threadN(1)]
	reverted := begin(threadN(1), fmt.Sprintf(`,"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d}`, threadN(1), kept, size))
	reverted.ordinal = kept + 5
	h.rollout(threadN(1)+"_"+threadN(2), reverted.words("four").String())
	now := h.spoken()[threadN(1)]
	if now.Inode == was.Inode {
		t.Fatal("a reverted thread is still its first rollout")
	}
	h.says("reverted", now, 0, "1.0 prompt: one", "2.0 text: two", "8.0 text: four")
	if _, _, err := h.said(was, 0); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("the rollout it left: %v", err)
	}
}

// Much that was said comes in parts, and one part's failure to be taken ends the
// read.
func TestSaidInParts(t *testing.T) {
	h := newHome(t)
	s := begin(threadN(1), "")
	for i := range partMessages + 5 {
		s.prompt(fmt.Sprint("n", i))
	}
	h.rollout(threadN(1), s.String())
	c := h.spoken()[threadN(1)]
	all, parts, err := h.said(c, 0)
	if err != nil || len(all) != partMessages+5 || len(parts) != 2 || parts[0].End || parts[0].Offset <= 0 || parts[0].Offset >= parts[1].Offset {
		t.Fatalf("%d messages in %d parts, %v", len(all), len(parts), err)
	}
	h.says("the second part", c, parts[0].Offset, all[partMessages:]...)
	full := errors.New("full")
	if err := (&Adapter{read: h.read}).ReadSaid(t.Context(), c, 0, func(harness.SaidPart) error { return full }); !errors.Is(err, full) {
		t.Errorf("a part not taken: %v", err)
	}
}

// A rollout that can't be read holds up no other, and one deleted is listed no more.
func TestUnreadableRollout(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").prompt("one").String())
	h.rollout(threadN(2), begin(threadN(2), "").prompt("two").String())
	if err := os.Chmod(h.path(threadN(2)), 0); err != nil {
		t.Fatal(err)
	}
	all := h.spoken()
	if len(all) != 2 {
		t.Fatalf("lists %+v", all)
	}
	h.says("the other", all[threadN(1)], 0, "1.0 prompt: one")
	if _, _, err := h.said(all[threadN(2)], 0); err == nil || strings.Contains(err.Error(), threadN(2)) {
		t.Errorf("the unreadable one: %v", err)
	}
	h.remove(h.path(threadN(1)))
	if _, there := h.spoken()[threadN(1)]; there {
		t.Error("a deleted thread is still listed")
	}
	// With the folder of those not archived gone, nothing says they were deleted.
	archived := filepath.Join(h.dir, archiveDir, filepath.Base(h.path(threadN(3))))
	h.write(archived, begin(threadN(3), "").prompt("three").String())
	if err := os.RemoveAll(filepath.Join(h.dir, sessionsDir)); err != nil {
		t.Fatal(err)
	}
	if left, err := (&Adapter{read: h.read}).Conversations(); !errors.Is(err, harness.ErrNoTranscripts) || len(left) != 1 {
		t.Errorf("without its sessions folder: %+v, %v", left, err)
	}
}
