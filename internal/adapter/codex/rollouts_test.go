package codex

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRolloutNames(t *testing.T) {
	const id, own = "01b00000-0000-7000-8000-000000000001", "01b00000-0000-7000-8000-000000000009"
	for _, tt := range []struct {
		name string
		want rolloutFile
		ok   bool
	}{
		{"rollout-2026-01-02T13-00-00-" + id + ".jsonl", rolloutFile{id: id, thread: id, path: "rollout-2026-01-02T13-00-00-" + id + ".jsonl"}, true},
		{"rollout-2026-01-02T13-00-00-" + id + ".jsonl.zst", rolloutFile{id: id, thread: id, path: "rollout-2026-01-02T13-00-00-" + id + ".jsonl"}, true},
		{"rollout-2026-01-02T13-00-00-" + id + "_" + own + ".jsonl", rolloutFile{id: own, thread: id, path: "rollout-2026-01-02T13-00-00-" + id + "_" + own + ".jsonl"}, true},
		{"rollout-2026-01-02T13-00-00-" + id + ".jsonl.tmp", rolloutFile{}, false},
		{"notes.jsonl", rolloutFile{}, false},
	} {
		if got, ok := rolloutAt(tt.name); got != tt.want || ok != tt.ok {
			t.Errorf("rolloutAt(%q) = %+v, %v", tt.name, got, ok)
		}
	}
}

// A thread that was reverted has two rollouts, the newer its current one.
func TestRolloutsTakesARevertedThreadsNewest(t *testing.T) {
	h := newHome(t)
	h.rollout(threadN(1), "")
	again := strings.Replace(h.path(threadN(1)), ".jsonl", "_"+threadN(2)+".jsonl", 1)
	h.write(again, "")
	h.write(filepath.Join(h.dir, archiveDir, "rollout-2026-01-02T13-00-00-"+threadN(3)+".jsonl"), "")
	all, err := h.read.rollouts()
	if err != nil {
		t.Fatal(err)
	}
	if got := all.byThread[threadN(1)].id; got != threadN(2) {
		t.Errorf("current rollout = %s, want %s", got, threadN(2))
	}
	if len(all.byID) != 3 || !all.byThread[threadN(3)].archived {
		t.Errorf("rollouts = %+v", all)
	}
}

// One folder that can't be read doesn't hide the others.
func TestRolloutsPastAnUnreadableFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	h := newHome(t)
	h.rollout(threadN(1), begin(threadN(1), "").String())
	closed := filepath.Join(h.dir, "sessions", "2026", "02")
	if err := os.Mkdir(closed, 0); err != nil {
		t.Fatal(err)
	}
	if l := h.threads(); len(l.Threads) != 1 || l.Skipped != 1 {
		t.Errorf("listing = %+v", l)
	}
	if s, err := h.read.Status(t.Context(), threadN(1)); err != nil || s.Missing {
		t.Errorf("status = %+v, %v", s, err)
	}
	if err := os.Chmod(filepath.Join(h.dir, "sessions"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(filepath.Join(h.dir, "sessions"), 0o700); err != nil {
			t.Error(err)
		}
	})
	if _, err := h.read.Threads(t.Context()); !errors.Is(err, fs.ErrPermission) || strings.Contains(err.Error(), h.dir) {
		t.Errorf("none of them readable: %v", err)
	}
}

// Scanning back and forward finds the same whole lines, wherever they fall
// in the blocks read, plain or compressed, and no line half written.
func TestScanFindsEveryWholeLine(t *testing.T) {
	var content strings.Builder
	content.WriteString("{}\n")
	for i := range 40 {
		content.WriteString(strings.Repeat("x", i*i*37%(3*blockBytes/2)) + "\n")
	}
	want := strings.SplitAfter(content.String(), "\n")
	want = want[:len(want)-1]
	h := newHome(t)
	h.rollout(threadN(1), content.String()+"half a line")
	h.packed(threadN(2), content.String()+"half a line")
	for _, id := range []string{threadN(1), threadN(2)} {
		s, err := openRollout(t.Context(), h.path(id))
		if err != nil {
			t.Fatal(err)
		}
		end, err := s.complete()
		if err != nil || end != int64(content.Len()) {
			t.Fatalf("complete = %d, %v; want %d", end, err, content.Len())
		}
		read := func(into *[]string) func(start, stop int64) (bool, error) {
			return func(start, stop int64) (bool, error) {
				b, err := s.read(start, stop-start)
				*into = append(*into, string(b))
				return true, err
			}
		}
		var back, forward []string
		if err := errors.Join(s.back(end, read(&back)), s.forward(0, read(&forward))); err != nil {
			t.Fatal(err)
		}
		slices.Reverse(back)
		if !slices.Equal(back, want) || !slices.Equal(forward, want) {
			t.Errorf("%d lines back, %d forward, want %d", len(back), len(forward), len(want))
		}
		if err := s.close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Of a compressed rollout too long to hold, the end is read, at the offsets
// it has uncompressed.
func TestLastBytesKeepsOffsets(t *testing.T) {
	content := strings.Repeat("0123456789\n", 50_000)
	tail, size, err := lastBytes(t.Context(), strings.NewReader(content[3:]), []byte(content[:3]), 1000)
	if err != nil || size != int64(len(content)) || !strings.HasSuffix(content, string(tail)) || len(tail) < 1000 || len(tail) > 2000+blockBytes {
		t.Fatalf("lastBytes = %d bytes, %d, %v", len(tail), size, err)
	}
	base := size - int64(len(tail))
	s := source{ReaderAt: shifted{strings.NewReader(string(tail)), base}, base: base, size: size}
	if b, err := s.read(size-11, 11); err != nil || string(b) != "0123456789\n" {
		t.Errorf("read = %q, %v", b, err)
	}
	if at, err := s.startsLine(base); at || err != nil {
		t.Errorf("startsLine(base) = %v, %v: what comes before it is lost", at, err)
	}
}

func TestOpenRolloutRefusesWhatIsNoFile(t *testing.T) {
	h := newHome(t)
	if _, err := openRollout(t.Context(), h.path(threadN(1))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a rollout that is gone: %v", err)
	}
	if _, err := openRollout(t.Context(), h.dir); !errors.Is(err, errNotRegular) {
		t.Errorf("a folder: %v", err)
	}
	h.write(h.path(threadN(2))+packedExt, "not zstd")
	if _, err := openRollout(t.Context(), h.path(threadN(2))); err == nil {
		t.Error("a broken compressed rollout opened")
	}
}

func TestLine(t *testing.T) {
	meta := `{"timestamp":"2026-01-02T13:00:00Z","type":"session_meta","payload":{}}` + "\n"
	huge := strings.Repeat("x", maxLine)
	for _, tt := range []struct {
		name, line string
		kind       string // "" for none
		long       bool
	}{
		{"an event", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"task_started","turn_id":"t"}}`, typeTurnStarted, false},
		{"a turn's context, whose payload has no type", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"turn_context","payload":{"model":"m"}}`, typeTurnContext, false},
		{"its keys in another order", `{"type":"event_msg","payload":{"turn_id":"t","type":"task_started"},"ordinal":3}`, typeTurnStarted, false},
		{"an unknown type", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"task_dreamt"}}`, "", false},
		{"an unknown item", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"item_completed","item":{"type":"Dream"}}}`, typeItem, false},
		{"a field of another type", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"task_started","turn_id":7}}`, typeTurnStarted, false},
		{"cut off", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"task_sta`, "", false},
		{"cut off, of a type read", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"task_started","tur`, "", false},
		{"not JSON", `hello`, "", false},
		{"empty", ``, "", false},
		{"a huge item", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"event_msg","payload":{"type":"item_completed","item":"` + huge + `"}}`, typeItem, true},
		{"a huge anything else", `{"timestamp":"2026-01-02T13:00:00Z","ordinal":3,"type":"compacted","payload":{"message":"` + huge + `"}}`, "", false},
	} {
		s := source{ReaderAt: strings.NewReader(meta + tt.line + "\n"), size: int64(len(meta) + len(tt.line) + 1)}
		l, ok, err := s.line(int64(len(meta)), s.size)
		if err != nil || ok != (tt.kind != "") || l.kind != tt.kind || (l.long > 0) != tt.long {
			t.Errorf("%s: %+v, %v, %v", tt.name, l, ok, err)
		}
		if ok && l.ordinal != 3 {
			t.Errorf("%s: ordinal %d", tt.name, l.ordinal)
		}
	}
}
