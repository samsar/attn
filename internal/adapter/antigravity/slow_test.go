package antigravity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// slowly has the transcripts read at bytes a second.
func (t *transcripts) slowly(bytes int64) {
	t.readAt = func(f *os.File, b []byte, at int64) (int, error) {
		time.Sleep(time.Duration(len(b)) * time.Second / time.Duration(bytes))
		return f.ReadAt(b, at)
	}
}

// long is a transcript of about size bytes, whose first line is first: replies that
// used 11 tokens each, begun at step.
func long(first string, step, size int) (text string, replies int64) {
	var out strings.Builder
	out.WriteString(first)
	for out.Len() < size {
		out.WriteString(padded(step, 100<<10))
		step++
		replies++
	}
	return out.String(), replies
}

// padded is a reply of a little more than size bytes, which used 11 tokens.
func padded(step, size int) string {
	return stepLine(step, lineReply, "DONE", strings.Repeat("x", size), "model", "m", "input_tokens", 10, "output_tokens", 1, "response_id", fmt.Sprint("r", step))
}

// A look has little time, and on a slow volume each reads on from where the last one
// came to, until all is known.
func TestLooksOnASlowVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		text, replies := long("", 0, 3<<20)
		s.put(convA, text+began(9000, "look", convB))
		s.put(convB, text)
		s.slowly(4 << 20)
		for look := 1; ; look++ {
			begun := time.Now()
			got, err := s.use(t.Context(), convA)
			if err != nil {
				t.Fatalf("look %d: %v", look, err)
			}
			if took := time.Since(begun); took > lookLimit {
				t.Errorf("look %d took %v", look, took)
			}
			if got.spent != nil {
				if got.spent.Tokens() != 2*11*replies || look < 5 {
					t.Errorf("spent %d after %d looks, want %d", got.spent.Tokens(), look, 2*11*replies)
				}
				return
			}
			if look > 60 {
				t.Fatal("they come no further")
			}
		}
	})
}

// On a disk where not even one line is read in the time a look has, reads go on behind
// the looks, which take no longer for it, and all is known in the end.
func TestLooksOnAVerySlowDisk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		const short = 100
		for step := range short {
			s.put(convA, padded(step, 4<<10))
		}
		s.put(convA, padded(short, maxLine-1<<10)+padded(short+1, 10<<20)+padded(short+2, 4<<10))
		s.slowly(100 << 10)
		for look := 1; ; look++ {
			begun := time.Now()
			got, _ := s.use(t.Context(), convA) // most are late
			if took := time.Since(begun); took > lookLimit {
				t.Errorf("look %d took %v", look, took)
			}
			if got.spent != nil {
				if want := int64(11 * (short + 2)); got.spent.Tokens() != want { // of the longest line, none is known
					t.Errorf("spent %d, want %d", got.spent.Tokens(), want)
				}
				t.Logf("all is known at look %d", look)
				return
			}
			if look == 150 {
				t.Fatal("they come no further")
			}
			time.Sleep(2 * time.Second)
		}
	})
}

// A read that goes on behind its look keeps its place among the reads no longer than
// half of what any may take, and a line.
func TestALateReadEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		for step := range 500 {
			s.put(convA, padded(step, 4<<10))
		}
		s.slowly(100 << 10)
		var last atomic.Int64
		slow := s.readAt
		s.readAt = func(f *os.File, b []byte, at int64) (int, error) {
			defer func() { last.Store(time.Now().UnixNano()) }()
			return slow(f, b, at)
		}
		begun := time.Now()
		if _, err := s.use(t.Context(), convA); err == nil {
			t.Error("the look had its answer")
		}
		time.Sleep(time.Minute)
		if took := time.Duration(last.Load() - begun.UnixNano()); took < lookLimit || took > readLimit {
			t.Errorf("its read took %v", took)
		}
	})
}

// Of the reads that go on behind the looks there is one at most for each transcript
// and maxReads in all, and none holds more of a line than it can decode.
func TestReadsBehindTheLooks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		heap := func() int64 {
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		s.put(convA, padded(1, 10<<20)+reply(2, "m", 10))
		ids := append(make([]string, 0, maxReads+4), convA)
		for i := range maxReads + 3 {
			id := fmt.Sprintf("0000000a-0000-4000-8000-%012d", i)
			if err := errors.Join(os.MkdirAll(filepath.Dir(s.transcriptPath(id)), 0o700), os.Link(s.transcriptPath(convA), s.transcriptPath(id))); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		s.slowly(100 << 10)
		var mu sync.Mutex
		out, most, slow := map[string]int{}, 0, s.readAt
		s.readAt = func(f *os.File, b []byte, at int64) (int, error) {
			count := func(n int) {
				mu.Lock()
				defer mu.Unlock()
				if out[f.Name()] += n; out[f.Name()] == 0 {
					delete(out, f.Name())
				} else if out[f.Name()] > 1 {
					t.Error("two reads of one transcript are out")
				}
				most = max(most, len(out))
			}
			count(1)
			defer count(-1)
			return slow(f, b, at)
		}
		before := heap()
		for look := 1; ; look++ {
			known := 0
			for _, id := range ids {
				begun := time.Now()
				got, _ := s.use(t.Context(), id) // most are late
				if took := time.Since(begun); took > lookLimit {
					t.Errorf("look %d took %v", look, took)
				}
				if got.model == "m" {
					known++
				}
			}
			if known == len(ids) {
				break
			}
			if look == 1 || look == 10 {
				if held := heap() - before; held > maxReads*blockBytes*4 {
					t.Errorf("%d KB are held at look %d", held>>10, look)
				}
			}
			if look == 500 {
				t.Fatalf("%d of %d are known", known, len(ids))
			}
			time.Sleep(2 * time.Second)
		}
		if most != maxReads {
			t.Errorf("%d reads were out at once, want %d", most, maxReads)
		}
	})
}

// A read that is back late doesn't put its place, or what it had read, over what a
// later one found: the file can have been begun again meanwhile, in its own place too.
func TestAReadThatIsBackLate(t *testing.T) {
	for _, anew := range []bool{false, true} {
		t.Run(fmt.Sprintf("a new file %t", anew), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newShelf(t)
				s.put(convA, reply(1, "old", 10)+reply(2, "old", 10))
				release, reading := make(chan struct{}), s.readAt
				s.readAt = func(f *os.File, b []byte, at int64) (int, error) {
					n, err := reading(f, b, at)
					if at > 0 { // its second line, the last thing read
						<-release
					}
					return n, err
				}
				if got, err := s.use(t.Context(), convA); err == nil || got != (usage{}) {
					t.Fatalf("a look that doesn't answer: %+v, %v", got, err)
				}
				synctest.Wait()
				s.readAt = reading
				path := s.transcriptPath(convA)
				if anew {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(path, []byte(reply(1, "new", 20)), 0o600); err != nil {
					t.Fatal(err)
				}
				s.work(convA, time.Time{})
				close(release)
				synctest.Wait()
				if y := s.tallies[convA]; y.model != "new" {
					t.Errorf("what is known is the late read's: %+v", y)
				}
				// Its lines are as long as the old ones, so that one begins where those ended.
				s.put(convA, reply(2, "new", 20)+reply(3, "new", 20))
				got, err := s.use(t.Context(), convA)
				if err != nil || got.model != "new" || got.spent == nil || got.spent.Tokens() != 3*21 {
					t.Errorf("then %+v, %v", got, err)
				}
			})
		})
	}
}

// Two agents that go on writing, and whose transcripts take all the time each look has
// for them, don't keep the others' from being read, and are read behind the looks.
func TestSlowTranscriptsBesideOthers(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		slow := map[string]bool{}
		for i := range 5 {
			id := fmt.Sprintf("0000000e-0000-4000-8000-%012d", i)
			w.agy(100 + i).holds(id)
			w.steps(id, at(w.now, 0, stepReply, statusDone))
			w.summary(id, row{})
			w.transcript(id, reply(1, "m", 10))
			if i < 2 {
				slow[w.a.transcripts.transcriptPath(id)] = true
			}
		}
		w.a.transcripts.openFile = func(path string) (*os.File, error) {
			if slow[path] {
				time.Sleep(lookLimit * 6 / 5)
			}
			return openRegular(path)
		}
		written := reply(1, "m", 10)
		for i := range 5 {
			w.look()
			time.Sleep(time.Second)
			written += reply(2+i, "m", 10)
			for path := range slow {
				w.write(path, written)
			}
		}
		runs := w.look().Runs
		time.Sleep(lookLimit) // for the calls still out to end
		for _, r := range runs {
			want := "m, 10 of 0, spent 11"
			if r.PID < 102 { // all but what was written since the look before
				want = "m, 10 of 0, spent 55"
			}
			if got := uses(r); got != want {
				t.Errorf("agy %d uses %s, want %s", r.PID, got, want)
			}
		}
	})
}

// The token counts come to the end of a long transcript on a slow volume, whatever
// they need to know first: what another that begins the same has, and what came
// before a place they go on from. Each call ends in time.
func TestTokensOnASlowVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		first := stepLine(0, linePrompt, "DONE", "go")
		shared, both := long(first, 1, 6<<20)
		rest, own := long("", 1000, 12<<20)
		s.put(convA, shared)
		s.put(convB, shared+rest)
		s.slowly(3 << 20)
		var place harness.TokenPlace
		var responses, calls int64
		read := func() bool {
			t.Helper()
			files, err := s.TokenFiles(convB, "")
			if err != nil {
				t.Fatal(err)
			}
			begun := time.Now()
			got, err := s.ReadTokens(convB, files[0], place, time.UTC, 1<<30)
			if err != nil {
				t.Fatal(err)
			}
			if took := time.Since(begun); took > 3*readLimit {
				t.Errorf("a call took %v", took)
			}
			for _, d := range got.Days {
				responses += d.Responses
			}
			if got.Unfinished || got.Place.Inode != files[0].Inode || got.Place.Offset < place.Offset {
				t.Fatalf("from %+v: %+v", place, got)
			}
			place = got.Place
			if calls++; calls > 60 {
				t.Fatal("they come no further")
			}
			return place.Offset < files[0].Size
		}
		for read() {
		}
		if responses != own || both == 0 || calls < 4 {
			t.Errorf("%d responses after %d calls, want its own %d", responses, calls, own)
		}
		if len(s.earlier) > 0 {
			t.Errorf("%d looks back are kept", len(s.earlier))
		}
		s.put(convB, reply(5000, "m", 10))
		for read() {
		}
		if responses != own+1 {
			t.Errorf("%d responses once there is one more, want %d", responses, own+1)
		}
	})
}

// More lines that attn can't make out than one read takes in are read on from where
// the last stopped, whether that was for the time or for the bytes, and none is read
// again once all are.
func TestManyOddLines(t *testing.T) {
	for name, tt := range map[string]struct{ speed, maxBytes int64 }{
		"slow":           {speed: 3 << 20, maxBytes: 1 << 30},
		"little at once": {speed: 1 << 30, maxBytes: 1 << 20},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newShelf(t)
				odd, lines := long("", 1, 12<<20)
				s.put(convA, reply(0, "m", 10)+strangely(odd))
				s.slowly(tt.speed)
				var read atomic.Int64
				slow := s.readAt
				s.readAt = func(f *os.File, b []byte, at int64) (int, error) {
					read.Add(int64(len(b)))
					return slow(f, b, at)
				}
				var place harness.TokenPlace
				next := func() (harness.TokenRead, bool, error) {
					t.Helper()
					got, more, err := s.readSome(convA, place, tt.maxBytes)
					if err == nil {
						place = got.Place
					}
					return got, more, err
				}
				reads := 1
				_, more, err := next()
				for ; more; reads++ {
					if reads > 60 {
						t.Fatal("they come no further")
					}
					_, more, err = next()
				}
				if !errors.Is(err, errStrange) || reads < 4 || place.Skipped != 0 {
					t.Errorf("after %d reads: %+v, %v", reads, place, err)
				}
				read.Store(0)
				if _, _, err := next(); !errors.Is(err, errStrange) || read.Load() > 0 {
					t.Errorf("once more, %d bytes: %v", read.Load(), err)
				}
				s.put(convA, reply(9000, "m", 10))
				if got, more, err := next(); err != nil || more || place.Skipped != lines || len(got.Days) != 1 || got.Days[0].Responses != 1 {
					t.Errorf("once there is another: %+v, %v", got, err)
				}
			})
		})
	}
}

// The last lines are too long for five of them to be read in the time of one read, and
// attn can't make them out: a look comes past them, and the counts say what it is, not
// that nothing answers.
func TestLongOddLinesOnASlowVolume(t *testing.T) {
	const looked, counted = 300 << 10, 900 << 10
	odd := func(size int) string {
		var out strings.Builder
		for i := range oddLines + 2 {
			out.WriteString(strangely(padded(1+i, size)))
		}
		return out.String()
	}
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convA, reply(0, "m", 10)+odd(looked)+reply(100, "m", 10))
		s.slowly(4 << 20)
		for look := 1; ; look++ {
			got, err := s.use(t.Context(), convA)
			if err != nil || look > 60 {
				t.Fatalf("look %d: %+v, %v", look, got, err)
			}
			if got.spent != nil {
				if got.spent.Tokens() != 22 || look == 1 {
					t.Errorf("look %d: %d tokens", look, got.spent.Tokens())
				}
				break
			}
		}

		s.put(convB, reply(0, "m", 20)+odd(counted))
		s.slowly(1 << 20)
		var place harness.TokenPlace
		for said, reads := 0, 1; said < 3; reads++ {
			got, _, err := s.readSome(convB, place, 1<<30)
			switch {
			case errors.Is(err, errStrange):
				said++
			case err != nil || said > 0 || reads > 60:
				t.Fatalf("read %d, after it was said %d times: %+v, %v", reads, said, got, err)
			default:
				place = got.Place
			}
		}
	})
}

// Short lines can take up most of a read's time before a long one is met, which there
// isn't time for then: the next read begins with that one, and so comes past it. The
// looks and the counts read on, and what comes before the counts' place is read back.
func TestALongLineAfterShortOnes(t *testing.T) {
	short := func(step, size int) string {
		var out strings.Builder
		for ; out.Len() < size; step++ {
			out.WriteString(padded(step, 2<<10))
		}
		return out.String()
	}
	for _, tt := range []struct{ short, long, speed int }{
		{200 << 10, 300 << 10, 2 << 20},
		{500 << 10, 3 << 20, 7 << 20},
		// Half of the time is over as the long line's end is found.
		{49 << 10, 270 << 10, 14 << 20 / 10},
		{19 << 10, 300 << 10, 14 << 20 / 10},
		{3 << 10, 322 << 10, 14 << 20 / 10},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newShelf(t)
			s.put(convA, reply(0, "m", 10)+short(1, tt.short)+padded(5000, tt.long)+reply(5001, "m", 10))
			s.slowly(int64(tt.speed))
			for look := 1; ; look++ {
				got, err := s.use(t.Context(), convA)
				if err != nil || look > 20 {
					t.Fatalf("%+v, look %d: %+v, %v", tt, look, got, err)
				}
				if got.spent != nil {
					break
				}
			}
		})
	}
	for _, tt := range []struct {
		first       string
		long, short int
		speed       int64
	}{
		{"", 1000 << 10, 600 << 10, 1 << 20},
		{"", 3 << 20, 400 << 10, 12 << 20 / 10},
		// Half of the time is over as the long line's beginning is found.
		{"", 1000 << 10, 15 << 10, 68 << 20 / 100},
		{reply(0, "m", 10), 1000 << 10, 15 << 10, 68 << 20 / 100},
	} {
		synctest.Test(t, func(t *testing.T) {
			s := newShelf(t)
			past := tt.first + padded(1, tt.long) + short(2, tt.short)
			s.put(convA, past+reply(5000, "m", 10))
			s.slowly(tt.speed)
			files, err := s.TokenFiles(convA, "")
			if err != nil {
				t.Fatal(err)
			}
			place := harness.TokenPlace{Device: files[0].Device, Inode: files[0].Inode, Offset: int64(len(past))}
			for read := 1; ; read++ {
				got, more, err := s.readSome(convA, place, 1<<30)
				if err != nil || read > 20 {
					t.Fatalf("%d KB back at %d B/s, read %d: %+v, %v", tt.short>>10, tt.speed, read, got, err)
				}
				if !more {
					if len(got.Days) != 1 || got.Days[0].Responses != 1 {
						t.Errorf("read %d: %+v", read, got)
					}
					break
				}
			}
		})
	}
}

// What comes before the place is looked up once for as long as the counts stay there:
// that a transcript is strange doesn't come and go, whether it grows or not.
func TestStrangeAfterALongPast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		past, _ := long("", 0, 12<<20)
		s.put(convA, past+strings.Repeat(strangely(reply(1, "m", 10)), oddLines))
		s.slowly(3 << 20)
		files, err := s.TokenFiles(convA, "")
		if err != nil {
			t.Fatal(err)
		}
		place := harness.TokenPlace{Device: files[0].Device, Inode: files[0].Inode, Offset: int64(len(past))}
		reads := 1
		for ; err == nil && reads < 60; reads++ {
			_, _, err = s.readSome(convA, place, 1<<30)
		}
		if !errors.Is(err, errStrange) || reads < 4 {
			t.Fatalf("after %d reads: %v", reads, err)
		}
		for i := range 6 {
			if i >= 3 {
				s.put(convA, strangely(reply(2, "m", 10)))
			}
			if got, _, err := s.readSome(convA, place, 1<<30); !errors.Is(err, errStrange) {
				t.Errorf("once more, %d: %+v, %v", i, got, err)
			}
		}
		s.put(convA, reply(9000, "m", 10))
		if got, _, err := s.readSome(convA, place, 1<<30); err != nil || got.Place.Skipped != oddLines+3 || len(s.earlier) > 0 {
			t.Errorf("once there is another: %+v, %v; %d looks back are kept", got, err, len(s.earlier))
		}
	})
}

// The list of an agent's work comes in time, and says that it isn't all there is.
func TestWorkOnASlowVolume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		text, _ := long(heard(0, convA, "go"), 1, 3<<20)
		for _, id := range []string{convB, convC, convD} {
			s.put(convA, began(1, "look", id))
			s.put(id, text)
		}
		s.slowly(1 << 20)
		begun := time.Now()
		got := s.work(convA, time.Time{})
		if took := time.Since(begun); took > workLimit {
			t.Errorf("it took %v", took)
		}
		if !got.Partial || len(got.Items) != 3 {
			t.Errorf("%+v", got)
		}
		for _, it := range got.Items {
			if it.Status != model.WorkUnknown {
				t.Errorf("one read in part is %s", it.Status)
			}
		}
		for i := 0; got.Partial && i < 30; i++ {
			got = s.work(convA, time.Time{})
		}
		if got.Partial || got.Items[0].Status != model.WorkFinished {
			t.Errorf("asked again and again: %+v", got)
		}
	})
}

// A subagent's transcript that was read whole can have grown since. Where the time runs
// out before that is read, its own or that of the whole list, the list says that it
// isn't all, and not how that one is doing.
func TestWorkThatGrewOnASlowVolume(t *testing.T) {
	grown, _ := long("", 100, 1900<<10)
	for name, tt := range map[string]struct{ main, child string }{
		"its own":        {child: padded(9, 4<<20)},
		"the whole list": {main: grown, child: padded(9, 900<<10)},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newShelf(t)
				s.put(convA, began(1, "look", convB))
				s.put(convB, heard(0, convA, "go")+reply(1, "m", 10))
				if got := s.work(convA, time.Time{}); got.Partial || len(got.Items) != 1 || got.Items[0].Status != model.WorkFinished {
					t.Fatalf("read whole: %+v", got)
				}
				s.put(convA, tt.main)
				s.put(convB, tt.child)
				s.slowly(1 << 20)
				if got := s.work(convA, time.Time{}); !got.Partial || len(got.Items) != 1 || got.Items[0].Status != model.WorkUnknown {
					t.Errorf("once it has grown: %+v", got)
				}
				time.Sleep(workLimit) // for the reads that are still out
			})
		})
	}
}

// Until a long transcript has been read through once, it says nothing of the model
// or of what runs, as what was so in its middle can be over.
func TestALongTranscriptsFirstLook(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		pad, _ := long("", 10, tallyBytes+maxLine)
		s.put(convA, reply(1, "old", 10)+behind(2, convA, "make a")+pad+heard(900, convA+"/task-2", "Command exited with code 0.")+behind(901, convA, "make b")+reply(902, "new", 20))
		running := func() int {
			counts, _ := s.Running(node.WorkQuery{SessionID: convA})
			return counts.Shells
		}
		got, err := s.use(t.Context(), convA)
		if err != nil || got != (usage{}) || running() != 0 {
			t.Errorf("read in part: %+v, %d running, %v", got, running(), err)
		}
		got, err = s.use(t.Context(), convA)
		if err != nil || got.model != "new" || got.context.Tokens != 20 || got.spent == nil || running() != 1 {
			t.Errorf("read through: %+v, %d running, %v", got, running(), err)
		}
		s.put(convA, pad+reply(5000, "newer", 30))
		if got, err = s.use(t.Context(), convA); err != nil || got.model == "" || running() != 1 {
			t.Errorf("as it grows by more than a look reads: %+v, %d running, %v", got, running(), err)
		}
	})
}

// What is kept of a transcript is small, however long its lines are.
func TestWhatIsKeptOfLongLines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		pad := strings.Repeat("x", maxLine*3/4)
		const conversations = 40
		ids := make([]string, conversations)
		for i := range ids {
			ids[i] = fmt.Sprintf("0000000a-0000-4000-8000-%012d", i)
			s.put(ids[i], stepLine(1, lineReply, "DONE", "", "tool_calls", []map[string]any{{"name": toolSubagent, "args": map[string]any{"Prompt": "look " + pad, "TypeName": "self"}}})+
				stepLine(2, lineResult, "DONE", fmt.Sprintf("Created the following subagent:\n{\n  \"conversationId\":  \"0000000e-0000-4000-8000-%012d\"\n}\n", i)+pad)+
				strings.Replace(behind(3, ids[i], "make"), "Created At: x", "Created At: "+pad, 1)+
				stepLine(4, lineReply, "DONE", "", "tool_calls", []map[string]any{{"name": toolSubagent, "args": map[string]any{"Prompt": pad, "TypeName": "self"}}, {"name": "write_file", "args": map[string]any{"Content": pad[:1000]}}}))
		}
		heap := func() int64 {
			runtime.GC()
			runtime.GC()
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			return int64(m.HeapAlloc)
		}
		before := heap()
		for _, id := range ids {
			if _, err := s.tallied(t.Context(), id, ask[tally]); err != nil {
				t.Fatal(err)
			}
		}
		if each := (heap() - before) / conversations; each > 64<<10 {
			t.Errorf("%d KB are kept of each", each>>10)
		}
		if y := s.tallies[ids[0]]; len(y.work.items) != 2 || !y.last.calls || len(y.work.asked) != 1 {
			t.Errorf("%+v", y)
		}
	})
}

// Where every read that may be out is, more are refused: for a moment as too many,
// and once those have been out for long as files that don't answer. Both are to be
// tried again.
func TestReadsPastTheMost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		s.put(convA, fixture(t, "tools-canceled"))
		hang := make(chan struct{})
		s.openFile = func(string) (*os.File, error) { <-hang; return nil, fs.ErrNotExist }
		for range maxReads {
			go func() { _, _ = s.Read(t.Context(), node.TranscriptQuery{SessionID: convA}) }()
		}
		synctest.Wait()
		refused := func(want string) {
			t.Helper()
			for _, id := range []string{convA, convB} {
				_, read := s.Read(t.Context(), node.TranscriptQuery{SessionID: id})
				_, facts := s.Facts(t.Context(), node.FactsQuery{SessionID: id})
				_, work := s.Work(t.Context(), node.WorkQuery{SessionID: id})
				for _, err := range []error{read, facts, work} {
					if !errors.Is(err, node.ErrBusy) || err.Error() != want {
						t.Errorf("%v, want %q", err, want)
					}
				}
			}
		}
		refused(node.ErrBusy.Error())
		time.Sleep(readLimit + time.Millisecond)
		refused("agy's files don't answer in time")
		close(hang)
		synctest.Wait()
		s.openFile = openRegular
		if got := s.page(node.TranscriptQuery{SessionID: convA}); len(got.Records) == 0 || len(s.late) > 0 {
			t.Errorf("once they answer: %d records, late: %v", len(got.Records), s.late)
		}
	})
}

// A transcript that hangs leaves the others the places it doesn't need, however long
// it is asked for: one for each that asks before a read is late, and one more. Once its disk answers,
// it is read again.
func TestATranscriptThatHangsBesideOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		all := []string{convA, convB, convC, convD}
		for _, id := range all {
			s.put(id, fixture(t, "tools-canceled"))
		}
		hang := make(chan struct{})
		var out, most atomic.Int32
		s.openFile = func(path string) (*os.File, error) {
			if path == s.transcriptPath(convA) {
				most.Store(max(most.Load(), out.Add(1)))
				<-hang
				out.Add(-1)
			}
			return openRegular(path)
		}
		ctx, stop := context.WithTimeout(t.Context(), time.Hour)
		defer stop()
		var asking sync.WaitGroup
		every := func(pause time.Duration, ask func()) {
			asking.Go(func() {
				for ctx.Err() == nil {
					ask()
					time.Sleep(pause)
				}
			})
		}
		for _, id := range all {
			told := func(what string, err error) {
				if (err != nil) != (id == convA) {
					t.Errorf("%s of %s: %v", what, id, err)
				}
			}
			every(2*time.Second, func() {
				_, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: id})
				told("a page", err)
			})
			every(5*time.Second, func() {
				_, err := s.Work(t.Context(), node.WorkQuery{SessionID: id})
				told("the work", err)
			})
			every(2*time.Second, func() {
				_, err := s.use(t.Context(), id)
				told("a look", err)
			})
		}
		every(30*time.Second, func() {
			if _, err := s.TokenFiles(convB, ""); err == nil {
				t.Error("the tokens are counted without one that can't be read")
			}
		})
		asking.Wait()
		if asks := int32(4); most.Load() > asks+1 {
			t.Errorf("%d reads of it were out at once, with %d that ask", most.Load(), asks)
		}
		s.put(convMain, heard(0, convB, "go")+stepLine(1, lineReply, "DONE", "done"))
		if got := s.page(node.TranscriptQuery{SessionID: convB, Item: convMain}); len(got.Records) != 2 {
			t.Errorf("a subagent begun meanwhile: %d records", len(got.Records))
		}
		s.put(convChild, heard(0, convA, "go"))
		if _, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: convB, Item: convChild}); err == nil || err.Error() != errNoAnswer.Error() {
			t.Errorf("a subagent whose agent hangs: %v, want %v", err, errNoAnswer)
		}
		close(hang)
		synctest.Wait()
		if got := s.page(node.TranscriptQuery{SessionID: convA}); len(got.Records) == 0 || len(s.late) > 0 {
			t.Errorf("once its disk answers: %d records, late: %v", len(got.Records), s.late)
		}
		if files, err := s.TokenFiles(convB, ""); err != nil || len(files) != 2 {
			t.Errorf("the tokens are in %d files, %v", len(files), err)
		}
	})
}

// Only reads that are late count against a transcript: on a disk that is slow, and
// answers in time, it has as many at once as there are screens on it.
func TestScreensOnOneSlowTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		text, _ := long("", 0, 1<<20)
		s.put(convA, text)
		s.slowly(1 << 20)
		var screens sync.WaitGroup
		for range 2 * maxLate {
			screens.Go(func() {
				for range 20 {
					begun := time.Now()
					if _, err := s.Read(t.Context(), node.TranscriptQuery{SessionID: convA}); err != nil {
						t.Errorf("a page: %v", err)
					}
					if took := time.Since(begun); took < readLimit/3 {
						t.Errorf("a page took %v: the disk isn't slow", took)
					}
				}
			})
		}
		screens.Wait()
	})
}

// A transcript that can't be searched in the time there is, is refused as too long: at
// first, and as it grows past that. One whose file doesn't answer isn't.
func TestSearchOfOneTooLong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newShelf(t)
		text, _ := long("", 0, 1<<20)
		s.put(convA, text)
		s.slowly(4 << 20)
		q := node.SearchQuery{SessionID: convA, Search: "walrus"}
		found := s.find(q)
		for range 9 {
			s.put(convA, text)
		}
		for _, after := range []string{"", found.End} {
			q.After = after
			begun := time.Now()
			_, err := s.Search(t.Context(), q)
			if took := time.Since(begun); !errors.Is(err, node.ErrTooLong) || took >= readLimit {
				t.Errorf("%v after %s, want it to be too long before %s", err, took, readLimit)
			}
		}
		s.readAt = func(f *os.File, b []byte, at int64) (int, error) {
			time.Sleep(time.Minute)
			return f.ReadAt(b, at)
		}
		if _, err := s.Search(t.Context(), q); !errors.Is(err, errNoAnswer) {
			t.Errorf("a file that doesn't answer: %v", err)
		}
		time.Sleep(time.Hour)
	})
}
