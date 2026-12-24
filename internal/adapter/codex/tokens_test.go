package codex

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

const allBytes = 1 << 30

// afresh has the next listing look at the home as it is now.
func (w *world) afresh() { w.a.read.listedAt = time.Time{} }

func (w *world) tokenFiles(thread string) []harness.TokenFile {
	w.t.Helper()
	w.afresh()
	files, err := w.a.TokenFiles(thread, "")
	if err != nil {
		w.t.Fatal(err)
	}
	return files
}

func (w *world) readTokens(f harness.TokenFile, from harness.TokenPlace, maxBytes int64) harness.TokenRead {
	w.t.Helper()
	read, err := w.a.ReadTokens("", f, from, time.UTC, maxBytes)
	if err != nil {
		w.t.Fatal(err)
	}
	return read
}

// showFiles is each file's thread, and whether it is a subagent's.
func showFiles(files []harness.TokenFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		of, _ := rolloutAt(f.Path)
		s := shortThread(of.thread)
		if of.id != of.thread {
			s += " reverted"
		}
		if f.Subagents {
			s += " sub"
		}
		out = append(out, s)
	}
	return out
}

func TestTokensOfRecordedThreads(t *testing.T) {
	w := newWorld(t)
	for id, name := range recorded {
		w.rollout(id, fixture(t, "rollouts-0.180.0/"+name+".jsonl"))
	}
	day := func(model string, responses, input, cacheRead, output int64) harness.TokenDay {
		return harness.TokenDay{Day: "2026-01-02", Model: model, Responses: responses, Input: input, CacheRead: cacheRead, Output: output}
	}
	for _, tt := range []struct {
		thread string
		files  int
		own    []harness.TokenDay
		others []harness.TokenDay
	}{
		{turnsThread, 2, []harness.TokenDay{day("gpt-6.3-astra", 9, 15432, 122512, 384)}, []harness.TokenDay{day("codex-auto-review", 1, 1485, 5888, 166)}},
		{rootThread, 2, []harness.TokenDay{day("gpt-6.3-astra", 12, 20414, 145525, 475)}, []harness.TokenDay{day("gpt-6.3-astra", 2, 11442, 11340, 45)}},
		{forkThread, 1, nil, nil}, // all it holds is its parent's
		{killedThread, 1, []harness.TokenDay{day("gpt-6.3-astra", 4, 2379, 45996, 222)}, nil},
	} {
		files := w.tokenFiles(tt.thread)
		var own, others []harness.TokenDay
		for _, f := range files {
			read := w.readTokens(f, harness.TokenPlace{}, allBytes)
			if f.Subagents {
				others = append(others, read.Days...)
			} else {
				own = append(own, read.Days...)
			}
			if read.Unfinished || read.Place.Offset != f.Size || read.Place.Skipped != 0 || read.Totals != nil {
				t.Errorf("%s: read to %+v of %d", tt.thread, read.Place, f.Size)
			}
		}
		if len(files) != tt.files || !slices.Equal(own, tt.own) || !slices.Equal(others, tt.others) {
			t.Errorf("%s: %d files, its own %+v, others' %+v", tt.thread, len(files), own, others)
		}
	}
}

// A thread's files are all of its rollouts, then its subagents' and
// reviewer's, each under the name it has wherever Codex keeps it.
func TestTokenFiles(t *testing.T) {
	w := newWorld(t)
	first := begin(threadN(1), "").turn()
	w.rollout(threadN(1), first.String())
	w.rollout(threadN(2), begin(threadN(2), subagentOf(threadN(1), threadN(1))).String())
	w.rollout(threadN(3), begin(threadN(3), subagentOf(threadN(1), threadN(2))).String())
	w.rollout(threadN(4), begin(threadN(4), forkOf(threadN(1), first)).String())
	reverted := strings.Replace(w.path(threadN(1)), ".jsonl", "_"+threadN(5)+".jsonl", 1)
	w.write(reverted, begin(threadN(1), forkOf(threadN(1), first)).String())
	before := w.tokenFiles(threadN(1))
	equalLines(t, showFiles(before), []string{"t1", "t1 reverted", "t2 sub", "t3 sub"})
	for _, f := range before {
		info, err := os.Stat(f.Path)
		if err != nil || f.Size != info.Size() || f.Inode == 0 {
			t.Errorf("%+v, %v", f, err)
		}
	}
	equalLines(t, showFiles(w.tokenFiles(threadN(4))), []string{"t4"})

	// Archived, and compressed: files of other sizes, under the same names.
	archived := filepath.Join(w.dir, archiveDir, filepath.Base(w.path(threadN(1))))
	if err := os.MkdirAll(filepath.Dir(archived), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(w.path(threadN(1)), archived); err != nil {
		t.Fatal(err)
	}
	w.packed(threadN(2), begin(threadN(2), subagentOf(threadN(1), threadN(1))).String())
	w.remove(w.path(threadN(2)))
	after := w.tokenFiles(threadN(1))
	for i, f := range after {
		if f.Path != before[i].Path || (f.Inode == before[i].Inode) != (i != 2) {
			t.Errorf("file %d: %+v, was %+v", i, f, before[i])
		}
	}

	for _, id := range []string{threadN(9), "", "../../etc", "01b00000"} {
		if files := w.tokenFiles(id); len(files) != 0 {
			t.Errorf("%q: %+v", id, files)
		}
	}
}

// Files that can't all be told are an error, which names none of them: one
// left out would be counted again as it came back.
func TestTokenFilesUnread(t *testing.T) {
	w := newWorld(t)
	w.rollout(threadN(1), begin(threadN(1), "").String())
	w.rollout(threadN(2), begin(threadN(2), subagentOf(threadN(1), threadN(1))).String())
	fails := func(when string) {
		t.Helper()
		w.afresh()
		files, err := w.a.TokenFiles(threadN(1), "")
		if err == nil || files != nil || strings.Contains(err.Error(), w.dir) || strings.Contains(err.Error(), threadN(2)) {
			t.Errorf("%s: %+v, %v", when, files, err)
		}
	}
	chmod := func(path string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	chmod(w.path(threadN(2)), 0)
	fails("a rollout nobody can read")
	chmod(w.path(threadN(2)), 0o600)
	day := filepath.Dir(w.path(threadN(1)))
	chmod(day, 0)
	fails("a folder nobody can read")
	chmod(day, 0o700)
	equalLines(t, showFiles(w.tokenFiles(threadN(1))), []string{"t1", "t2 sub"})

	// One gone since the files were listed is looked for again.
	w.remove(w.path(threadN(2)))
	files, err := w.a.TokenFiles(threadN(1), "")
	if err != nil {
		t.Fatal(err)
	}
	equalLines(t, showFiles(files), []string{"t1"})
}

// A rollout read in parts comes to what it does read at once.
func TestReadTokensGoesOn(t *testing.T) {
	w := newWorld(t)
	s := begin(threadN(1), "")
	for n := range 40 {
		s.response(threadN(1), fmt.Sprintf("r%d", n), tokens{Input: 100, CacheRead: 60, CacheWrite: 10, Output: 7, Reasoning: 3}, tokens{})
	}
	s.response(threadN(1), "r39", tokens{Input: 100}, tokens{}) // written again
	s.response(threadN(7), "r40", tokens{Input: 100}, tokens{}) // another thread's
	written := s.String()
	w.rollout(threadN(1), written+`{"timestamp":"2026-01-02T13:00:00Z","type":"token_usage_`)
	f := w.tokenFiles(threadN(1))[0]
	var sum harness.TokenDay
	from, reads := harness.TokenPlace{}, 0
	for {
		read := w.readTokens(f, from, 1000)
		for _, d := range read.Days {
			sum.Day, sum.Model = d.Day, d.Model
			sum.Responses += d.Responses
			sum.Input += d.Input
			sum.CacheWrite += d.CacheWrite
			sum.CacheRead += d.CacheRead
			sum.Output += d.Output
		}
		reads++
		from = read.Place
		if read.Unfinished {
			break
		}
	}
	if want := (harness.TokenDay{Day: "2026-01-02", Model: "gpt-fake", Responses: 40, Input: 1200, CacheWrite: 400, CacheRead: 2400, Output: 280}); sum != want || reads < 5 {
		t.Errorf("%d reads came to %+v, want %+v", reads, sum, want)
	}
	if from.Offset != int64(len(written)) || from.LastResponse != "r39" {
		t.Errorf("read to %+v, want %d", from, len(written))
	}
	other := from
	other.Inode++
	past := from
	past.Offset = f.Size + 1
	for _, place := range []harness.TokenPlace{other, past} {
		if _, err := w.a.ReadTokens("", f, place, time.UTC, allBytes); !errors.Is(err, harness.ErrPlaceNotOfFile) {
			t.Errorf("%+v: %v", place, err)
		}
	}
	w.remove(w.path(threadN(1)))
	if _, err := w.a.ReadTokens("", f, from, time.UTC, allBytes); !errors.Is(err, harness.ErrPlaceNotOfFile) {
		t.Errorf("gone: %v", err)
	}
}

// A subagent's rollout archived since the listing is found again, though whose it
// is wasn't read yet; one that no listing finds a file for is passed over.
func TestTokenFilesOfAMovedRollout(t *testing.T) {
	w := newWorld(t)
	w.rollout(threadN(1), begin(threadN(1), "").String())
	w.rollout(threadN(2), begin(threadN(2), subagentOf(threadN(1), threadN(1))).String())
	if _, err := w.a.read.listing(true); err != nil {
		t.Fatal(err)
	}
	archived := filepath.Join(w.dir, archiveDir, filepath.Base(w.path(threadN(2))))
	if err := errors.Join(os.MkdirAll(filepath.Dir(archived), 0o700), os.Rename(w.path(threadN(2)), archived)); err != nil {
		t.Fatal(err)
	}
	files, err := w.a.TokenFiles(threadN(1), "")
	if err != nil {
		t.Fatal(err)
	}
	equalLines(t, showFiles(files), []string{"t1", "t2 sub"})
	if err := os.Symlink(filepath.Join(w.dir, "nowhere"), w.path(threadN(3))); err != nil {
		t.Fatal(err)
	}
	equalLines(t, showFiles(w.tokenFiles(threadN(1))), []string{"t1", "t2 sub"})
}

// Days are those of the zone asked for, and a line too long to read is
// counted as passed over, unless it is known to be of no response.
func TestReadTokensDaysAndLongLines(t *testing.T) {
	w := newWorld(t)
	s := begin(threadN(1), "").response(threadN(1), "r1", tokens{Input: 1}, tokens{})
	s.ordinal = 12 * 60 * 60 // seconds, to the next day
	s.response(threadN(1), "r2", tokens{Input: 2}, tokens{})
	long := strings.Repeat("x", maxLine)
	s.line("compacted", fmt.Sprintf(`{"message":%q}`, long))
	s.line(typeUsage, fmt.Sprintf(`{"thread_id":%q,"x":%q}`, threadN(1), long))
	s.response(threadN(1), "r3", tokens{Input: 4}, tokens{})
	w.rollout(threadN(1), s.String())
	f := w.tokenFiles(threadN(1))[0]
	for zone, want := range map[int]string{0: "2026-01-02 1, 2026-01-03 6", 14: "2026-01-03 7", -12: "2026-01-02 7"} {
		read, err := w.a.ReadTokens("", f, harness.TokenPlace{}, time.FixedZone("", zone*60*60), allBytes)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range read.Days {
			got = append(got, fmt.Sprintf("%s %d", d.Day, d.Input))
		}
		if strings.Join(got, ", ") != want || read.Place.Skipped != 1 {
			t.Errorf("%d hours: %q, %d passed over; want %s", zone, got, read.Place.Skipped, want)
		}
	}
}

// A compressed rollout is read whole at once, and says no more until it is
// expanded, as another file.
func TestReadTokensCompressed(t *testing.T) {
	w := newWorld(t)
	s := begin(threadN(1), "")
	for n := range 40 {
		s.response(threadN(1), fmt.Sprintf("r%d", n), tokens{Input: 100}, tokens{})
	}
	w.packed(threadN(1), s.String())
	f := w.tokenFiles(threadN(1))[0]
	read := w.readTokens(f, harness.TokenPlace{}, 1)
	if len(read.Days) != 1 || read.Days[0].Responses != 40 || read.Unfinished || read.Place.Offset != f.Size {
		t.Errorf("read %+v of %d", read, f.Size)
	}
	if again := w.readTokens(f, read.Place, allBytes); len(again.Days) != 0 || again.Place != read.Place {
		t.Errorf("read again: %+v", again)
	}
	w.rollout(threadN(1), s.String())
	w.remove(w.path(threadN(1)) + packedExt)
	if g := w.tokenFiles(threadN(1))[0]; g.Path != f.Path || g.Inode == f.Inode {
		t.Errorf("expanded: %+v, was %+v", g, f)
	}

	w.write(w.path(threadN(2))+packedExt, "not zstd")
	if _, err := w.a.ReadTokens("", harness.TokenFile{Path: w.path(threadN(2))}, harness.TokenPlace{}, time.UTC, allBytes); err == nil {
		t.Error("a damaged file read as one that holds nothing")
	}
}
