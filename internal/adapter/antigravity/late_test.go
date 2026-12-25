package antigravity

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

// lateReads is how often look reads the last steps of a conversation, all 256 of them.
func (w *world) lateReads(look func()) int {
	n, was := 0, w.a.db.log
	w.a.db.log = func(query string) {
		if was(query); query == queryLast {
			n++
		}
	}
	defer func() { w.a.db.log = was }()
	look()
	return n - 1 // the last by place is read at each look
}

// longerTurn is an agent, 100, on a conversation where the last step by place is another's,
// who has gone. Until it replies the agent is in doubt.
func longerTurn(w *world, last func(time.Time, int) written) []written {
	w.agy(100).holds(convA)
	w.pass(time.Minute)
	rows := []written{at(w.now, 0, stepPrompt, statusDone), at(w.now, 1, stepReply, statusDone)}
	w.steps(convA, rows...)
	w.summary(convA, row{})
	w.look()
	w.agy(200, "--conversation", convA).opens(convA).shows(convA)
	w.pass(time.Second)
	w.look()
	rows = append(rows, at(w.now, 2, stepPrompt, statusDone))
	for idx := 3; idx < 9; idx++ {
		rows = append(rows, at(w.now, idx, stepTool, statusDone, 1, 2, 3))
	}
	rows = append(rows, last(w.now, 9))
	w.steps(convA, rows...)
	w.pass(time.Second)
	w.end(200)
	w.look()
	w.look()
	w.pass(time.Minute)
	return rows
}

func replied(t time.Time, idx int) written { return at(t, idx, stepReply, statusDone) }

// replies writes the agent's next turn, in the place of the other's first steps.
func (w *world) replies(rows []written) {
	rows[2], rows[3] = at(w.now, 2, stepPrompt, statusDone), replied(w.now, 3)
	w.steps(convA, rows...)
}

// fails has the agent's next reply fail, and agy give up on it.
func (w *world) fails(rows []written) {
	rows[4], rows[5], rows[6] = at(w.now, 4, stepPrompt, statusDone), blocked(w.now, 5), at(w.now, 6, stepError, statusDone)
	w.steps(convA, rows...)
}

// The last steps are read once, and again only after agy has written, for an agent in
// doubt and for one that is past it: beside agy's WAL, a killed one's, and with none.
func TestTheLastStepsAreReadOnce(t *testing.T) {
	for name, tt := range map[string]struct {
		replied bool
		says    string
	}{"in doubt": {false, saysLeft}, "past it": {true, saysDone}} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				rows, path := longerTurn(w, replied), w.path(stepsName(convA))
				if w.steps(convA, rows...); tt.replied {
					w.replies(rows)
				}
				reads := func(when string, want ...int) {
					t.Helper()
					for i, n := range want {
						w.pass(6 * time.Second)
						if got := w.lateReads(func() { wantSaying(t, w, when, map[int]string{100: tt.says}) }); got != n {
							t.Errorf("%s, look %d: read %d times, want %d", when, i+1, got, n)
						}
					}
				}
				reads("written to just now", 1, 1, 0, 0)
				if closed(path) {
					t.Error("it has no WAL")
				}
				left := map[string][]byte{}
				for _, end := range []string{"", "-wal"} {
					b, err := os.ReadFile(path + end)
					if err != nil {
						t.Fatal(err)
					}
					left[path+end] = b
				}
				w.closeDB(convA)
				reads("closed", 1, 1, 0, 0)
				for file, b := range left {
					if err := os.WriteFile(file, b, 0o600); err != nil {
						t.Fatal(err)
					}
					w.dates(file)
				}
				reads("left by a killed agy", 1, 1, 0, 0)
				w.listErr = errors.New("made up")
				if _, err := w.a.Observe(t.Context()); err == nil {
					t.Error("a look with no processes worked")
				}
				w.listErr = nil
				reads("after a look that failed", 1, 0)
				w.pass(time.Minute)
				reads("after a minute with no look", 1, 0)
			})
		})
	}
}

// Any write is seen at the next look, whatever it leaves of the files as it was.
func TestAWriteAfterTheLastStepsWereRead(t *testing.T) {
	type sizes struct{ main, wal int64 }
	listed := func(t *testing.T, path string) (s sizes) {
		t.Helper()
		for end, size := range map[string]*int64{"": &s.main, "-wal": &s.wal} {
			if info, err := os.Stat(path + end); err == nil {
				*size = info.Size()
			}
		}
		return s
	}
	for _, tt := range []struct {
		name string
		// before is what agy does while nothing is known, writes its next turn.
		before func(w *world)
		writes func(t *testing.T, w *world, path string, rows []written)
		same   func(before, after sizes) bool
	}{
		{"to the WAL alone", nil, func(_ *testing.T, w *world, _ string, rows []written) { w.fails(rows) },
			func(before, after sizes) bool { return after.main == before.main && after.wal > before.wal }},
		{"to the WAL from its start", func(w *world) { w.exec(stepsName(convA), "PRAGMA wal_checkpoint(RESTART)") },
			func(_ *testing.T, w *world, _ string, rows []written) { w.fails(rows) },
			func(before, after sizes) bool { return after == before && before.wal > 0 }},
		{"and folds the WAL into its file", nil, func(_ *testing.T, w *world, _ string, rows []written) {
			w.fails(rows)
			w.closeDB(convA)
		}, func(before, after sizes) bool { return before.wal > 0 && after.wal == 0 }},
		{"to its file, of the same size", func(w *world) { w.closeDB(convA) }, func(_ *testing.T, w *world, _ string, rows []written) {
			w.reopenDB(convA)
			w.fails(rows)
			w.closeDB(convA)
		}, func(before, after sizes) bool { return after == before }},
		{"to another file, put in its place with the same size and time", func(w *world) { w.closeDB(convA) },
			func(t *testing.T, w *world, path string, rows []written) {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				w.reopenDB(convA)
				w.fails(rows)
				w.closeDB(convA)
				b, err := os.ReadFile(path)
				if err == nil {
					err = os.WriteFile(path+".new", b, 0o600)
				}
				if err = errors.Join(err, os.Chtimes(path+".new", info.ModTime(), info.ModTime()), os.Rename(path+".new", path)); err != nil {
					t.Fatal(err)
				}
			}, func(before, after sizes) bool { return after == before }},
		{"once the clock is set back", nil, func(_ *testing.T, w *world, _ string, rows []written) {
			w.setBack(20 * time.Second)
			w.fails(rows)
		}, func(before, after sizes) bool { return after != before }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				rows, path := longerTurn(w, replied), w.path(stepsName(convA))
				if w.replies(rows); tt.before != nil {
					tt.before(w)
				}
				w.pass(time.Minute)
				w.look()
				w.pass(2 * time.Second)
				if n := w.lateReads(func() { wantSaying(t, w, "before", map[int]string{100: saysDone}) }); n != 0 {
					t.Errorf("read %d times with nothing written, want none", n)
				}
				was := listed(t, path)
				tt.writes(t, w, path, rows)
				if is := listed(t, path); !tt.same(was, is) {
					t.Errorf("the files' sizes went from %v to %v", was, is)
				}
				w.pass(12 * time.Second) // when the files are old enough to go by
				wantSaying(t, w, "after it", map[int]string{100: saysFailed})
			})
		})
	}
}

// Of the database and its WAL each part counts by itself, but for how long ago they were
// written to: that only says whether they can be gone by.
func TestWhatTheDiskSaysOfADatabase(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "x.db")
	write := func(file, text string, ago time.Duration) {
		t.Helper()
		if err := errors.Join(os.WriteFile(file, []byte(text), 0o600), os.Chtimes(file, now.Add(-ago), now.Add(-ago))); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "main", time.Minute)
	write(path+"-wal", "wal", time.Minute)
	was := onDisk(path, now)
	if was == "" || onDisk(path, now.Add(time.Hour)) != was {
		t.Fatalf("it says %q, and %q an hour later", was, onDisk(path, now.Add(time.Hour)))
	}
	for _, tt := range []struct {
		name string
		do   func()
		old  bool
	}{
		{"the WAL is larger", func() { write(path+"-wal", "wal.", time.Minute) }, true},
		{"the WAL is from later", func() { write(path+"-wal", "wal", 59*time.Second) }, true},
		{"the database is larger", func() { write(path, "main.", time.Minute) }, true},
		{"the database is from later", func() { write(path, "main", 59*time.Second) }, true},
		{"the database is another file", func() {
			write(path+".new", "main", time.Minute)
			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"there is no WAL", func() {
			if err := os.Remove(path + "-wal"); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"the WAL is new", func() { write(path+"-wal", "wal", settled-time.Millisecond) }, false},
		{"the database is new", func() { write(path, "main", settled-time.Millisecond) }, false},
		{"the database is dated ahead", func() { write(path, "main", -time.Hour) }, false},
		{"there is no database", func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		write(path, "main", time.Minute)
		write(path+"-wal", "wal", time.Minute)
		was := onDisk(path, now)
		tt.do()
		if is := onDisk(path, now); is == was || (is != "") != tt.old {
			t.Errorf("%s: it says %q, and before %q", tt.name, is, was)
		}
	}
}

// What agy writes while a look reads is seen at the next, on a disk whose clock is behind too.
func TestAWriteAsTheLastStepsAreRead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.disk = -time.Minute
		rows := longerTurn(w, replied)
		w.replies(rows)
		w.pass(5 * time.Second)
		n, was := 0, w.a.db.log
		w.a.db.log = func(query string) {
			if was(query); query == queryLast {
				if n++; n == 2 {
					w.fails(rows)
				}
			}
		}
		w.look()
		w.a.db.log = was
		if n != 2 {
			t.Fatalf("the last steps were read %d times", n-1)
		}
		w.pass(5 * time.Second)
		wantSaying(t, w, "the next look", map[int]string{100: saysFailed})
	})
}

// A file written to a moment ago, or by its time later than now, can be written to again
// with nothing to show it, as where the disk counts in seconds. So can one from longer ago
// once the clock is set back.
func TestAWriteInTheSameTick(t *testing.T) {
	for name, tt := range map[string]struct {
		// disk is how far the disk's clock is ahead, and the first look so long after a
		// write. The clock is set back by back, then agy writes again, and then is the next.
		disk, first, back, then time.Duration
	}{
		"just now":                   {0, 2 * time.Second, 0, 5 * time.Second},
		"ahead of now":               {time.Minute, 2 * time.Second, 0, 5 * time.Second},
		"9 s ago":                    {-7 * time.Second, 2 * time.Second, 0, 5 * time.Second},
		"once the clock is set back": {0, 12 * time.Second, 12 * time.Second, 11 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			inWorld(t, func(t *testing.T, w *world) {
				w.disk = tt.disk
				rows, path := longerTurn(w, replied), w.path(stepsName(convA))
				w.replies(rows)
				w.exec(stepsName(convA), "PRAGMA wal_checkpoint(RESTART)")
				before := map[string]os.FileInfo{}
				for _, end := range []string{"", "-wal"} {
					info, err := os.Stat(path + end)
					if err != nil {
						t.Fatal(err)
					}
					before[path+end] = info
				}
				w.pass(tt.first)
				wantSaying(t, w, "before", map[int]string{100: saysDone})
				if tt.back > 0 {
					w.setBack(tt.back)
				}
				w.pass(500 * time.Millisecond)
				w.fails(rows)
				for file, info := range before {
					if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
						t.Fatal(err)
					}
					if is, err := os.Stat(file); err != nil || is.Size() != info.Size() {
						t.Errorf("its size went from %d to %d, %v", info.Size(), is.Size(), err)
					}
				}
				w.pass(tt.then)
				wantSaying(t, w, "after it", map[int]string{100: saysFailed})
			})
		})
	}
}

// With the clock set back to before the files were written they are read at each look, and
// say the same.
func TestTheLastStepsOnceTheClockIsSetBack(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.replies(longerTurn(w, replied))
		w.pass(30 * time.Second)
		w.look()
		w.setBack(40 * time.Second)
		for range 2 {
			w.pass(2 * time.Second)
			if n := w.lateReads(func() { w.look() }); n != 1 {
				t.Errorf("read %d times, want once", n)
			}
		}
		w.pass(time.Minute)
		wantSaying(t, w, "once that time has come again", map[int]string{100: saysDone})
	})
}

// What was read holds with the files unchanged as another comes and goes, and as the doubt
// ends: whose the last step is is told by when the other left, at each look.
func TestTheDoubtChangesWithNothingWritten(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		saying := func(when, says string, reads int) {
			t.Helper()
			n := w.lateReads(func() {
				if got := w.saying()[100]; got != says {
					t.Errorf("%s: %s, want %s", when, got, says)
				}
			})
			if n != reads {
				t.Errorf("%s: read %d times, want %d", when, n, reads)
			}
		}
		// Its reply counts only once a look has read all the logs.
		rows := longerTurn(w, func(t time.Time, idx int) written { return final(at(t, idx, stepError, statusDone)) })
		limit := w.a.cfg.searchLimit
		others := []*proc{w.agy(400).holds(convB).shows(convB), w.agy(500).holds(convC).shows(convC), w.agy(600).holds(convD).shows(convD)}
		w.look()
		w.a.cfg.searchLimit = -1 // one a look
		w.pass(time.Second)
		w.replies(rows)
		w.pass(time.Minute)
		for _, p := range others {
			p.says("x.go:1", "something else")
		}
		saying("with logs unread", saysLeft, 1)
		w.a.cfg.searchLimit = limit
		w.pass(2 * time.Second)
		saying("once its reply counts", saysDone, 0)
		w.pass(2 * time.Second)
		saying("the look after", saysDone, 0)

		w.agy(300, "--conversation", convA).opens(convA).shows(convA)
		w.pass(2 * time.Second)
		w.look()
		w.end(300)
		w.look()
		w.pass(time.Minute)
		w.look()
		w.pass(2 * time.Second)
		saying("after one that wrote nothing", saysLeft, 0)
	})
}

// What is kept says the same as a read does, whatever is asked for with it.
func TestWhatIsKeptIsWhatARead(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.steps(convA, at(w.now, 0, stepPrompt, statusDone), replied(w.now.Add(8*time.Second), 1),
			at(w.now.Add(9*time.Second), 2, stepTool, statusDone, 1, 2, 3), replied(w.now.Add(2*time.Second), 3))
		w.pass(time.Minute)
		read := func(of wanted) steps {
			t.Helper()
			of.now = w.now
			got, err := reader{}.steps(t.Context(), w.path(stepsName(convA)), of)
			if err != nil || got.newest == nil {
				t.Fatalf("%+v, %v", got, err)
			}
			return got
		}
		was := read(wanted{replies: true})
		for _, of := range []wanted{{replies: true}, {over: w.now}, {over: w.now.Add(time.Hour)}, {came: stay{after: w.now}, over: w.now, waits: was.last}} {
			fresh := read(of)
			of.was = was
			of.was.seen, of.was.newest = w.now, &step{idx: 7}
			if kept := read(of); kept.newest != of.was.newest {
				t.Errorf("with %+v it was read anew", of)
			}
			of.was.newest = was.newest
			if kept := read(of); !reflect.DeepEqual(kept, fresh) {
				t.Errorf("with %+v kept %+v, read %+v", of, kept, fresh)
			}
		}
	})
}

// One result is kept for each conversation that an agy is on, without what it was read from.
func TestWhatIsKeptOfTheLastSteps(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		w.replies(longerTurn(w, replied))
		w.pass(time.Minute)
		w.look()
		kept, ok := w.a.late[convA]
		if !ok || len(w.a.late) != 1 || kept.newest == nil || kept.files == "" {
			t.Fatalf("kept %+v", w.a.late)
		}
		if want := (steps{newest: kept.newest, spoke: kept.spoke, files: kept.files, seen: kept.seen}); !reflect.DeepEqual(kept, want) {
			t.Errorf("kept %+v, want %+v alone", kept, want)
		}
		w.steps(convB, at(w.now, 0, stepReply, statusDone))
		w.procs[100].holds(convB)
		w.pass(2 * time.Second)
		w.look()
		if _, is := w.a.late[convA]; is || len(w.a.late) != 1 {
			t.Errorf("gone to another, kept %+v", w.a.late)
		}
		w.end(100)
		w.look()
		w.look()
		if len(w.a.late) != 0 {
			t.Errorf("with none there, kept %+v", w.a.late)
		}
	})
}

// The step that is kept holds on to no payload, its own neither, and to no other step.
func TestTheKeptStepIsAlone(t *testing.T) {
	const large = maxReply - 1<<10
	for name, tt := range map[string]struct{ steps, size, times int }{"of a few large ones": {8, large, 8}, "of many": {repliesWithin, 0, 200}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			rows := make([]written, tt.steps)
			for idx := range rows {
				s := at(w.now.Add(time.Duration(idx)*time.Second), idx, stepTool, statusDone, 1, 2, 3).calls("run_command")
				s.raw = append(s.payload(), 0x7a, 0x80|byte(tt.size&0x7f), 0x80|byte(tt.size>>7&0x7f), byte(tt.size>>14)) // a field so long
				s.raw = append(s.raw, make([]byte, tt.size)...)
				rows[idx] = s
			}
			w.steps(convA, rows...)
			clear(rows)
			heap := func() int64 {
				runtime.GC()
				runtime.GC()
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				return int64(m.HeapAlloc)
			}
			kept := make([]steps, 0, tt.times)
			before := heap()
			for range tt.times {
				got, err := reader{}.steps(t.Context(), w.path(stepsName(convA)), wanted{replies: true})
				if err != nil || got.newest == nil || got.newest.tool != "run_command" {
					t.Fatalf("%+v, %v", got.newest, err)
				}
				kept = append(kept, steps{newest: got.newest, spoke: got.spoke, files: got.files})
			}
			if grew := heap() - before; grew > large {
				t.Errorf("%d results kept hold %d KB", len(kept), grew>>10)
			}
			runtime.KeepAlive(kept)
		})
	}
}

// writing does what writes to the database called name, whose files get the time it is by
// w's disk where that wrote to them.
func (w *world) writing(name string, do func()) {
	w.t.Helper()
	dated := func(file string) time.Time {
		info, err := os.Stat(file)
		if errors.Is(err, os.ErrNotExist) {
			return time.Time{}
		}
		if err != nil {
			w.t.Fatal(err)
		}
		return info.ModTime()
	}
	before := map[string]time.Time{}
	for _, file := range []string{w.path(name), w.path(name) + "-wal"} {
		before[file] = dated(file)
	}
	do()
	for file, was := range before {
		if is := dated(file); !is.IsZero() && !is.Equal(was) {
			w.dates(file)
		}
	}
}

// dates gives file the time it is, as w's disk has it.
func (w *world) dates(file string) {
	w.t.Helper()
	at := w.now.Add(w.disk)
	if err := os.Chtimes(file, at, at); err != nil {
		w.t.Fatal(err)
	}
}

// reopenDB has agy open a conversation's database again.
func (w *world) reopenDB(id string) {
	w.t.Helper()
	db := w.openDB(w.path(stepsName(id)))
	w.t.Cleanup(func() {
		if err := db.Close(); err != nil {
			w.t.Error(err)
		}
	})
	w.dbs[stepsName(id)] = db
}
