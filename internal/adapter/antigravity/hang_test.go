package antigravity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/procutil"
)

// An agy whose open files don't answer keeps its conversation for a look, then
// is unknown with its age. It isn't asked about again while the call is out,
// and what that answers in the end counts for nothing. The others are as ever.
func TestOpenFilesThatHang(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.agy(200)
		w.look()
		seen := w.now.Local().Format(time.TimeOnly)
		asked := p.asked.Load()
		p.hang = make(chan struct{})
		p.closes(convA) // what the call that hangs is to answer, late
		for i, want := range []string{saysBusy, "unknown | " + unknownFiles + " (last seen at " + seen + ")", "unknown | " + unknownFiles + " (last seen at " + seen + ")"} {
			w.pass(time.Minute)
			began := time.Now()
			got := w.saying()
			if got[100] != want || got[200] != saysDone {
				t.Errorf("look %d: %v, want %q", i, got, want)
			}
			if took := time.Since(began); i > 0 && took != 0 || took > lookLimit {
				t.Errorf("look %d took %v", i, took)
			}
		}
		if n := p.asked.Load() - asked; n != 1 {
			t.Errorf("asked %d times while it hung, want once", n)
		}
		if n := strings.Count(w.log.String(), "level=WARN"); n != 1 {
			t.Errorf("that it doesn't answer, logged %d times:\n%s", n, w.log.String())
		}
		p.reopens(convA)
		close(p.hang)
		p.hang = nil
		synctest.Wait()
		if got := w.saying()[100]; got != saysBusy {
			t.Errorf("once it answers: %q", got)
		}
		p.closes(convA)
		if got := w.saying()[100]; got != saysBusy {
			t.Errorf("the late answer counted as a look: %q", got)
		}
	})
}

// However many agys hang, only so many calls are out, and a look waits for no
// more than those.
func TestCallsThatHangAreCapped(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		hang := make(chan struct{})
		var ps []*proc
		for pid := 100; pid < 100+3*maxStuck; pid++ {
			p := w.agy(pid)
			p.hang = hang
			ps = append(ps, p)
		}
		began := time.Now()
		for range 3 {
			for pid, got := range w.saying() {
				if got != "unknown | "+unknownFiles {
					t.Errorf("%d says %q", pid, got)
				}
			}
		}
		if took := time.Since(began); took > maxStuck*lookLimit {
			t.Errorf("three looks took %v, want %v at most", took, maxStuck*lookLimit)
		}
		asked := int64(0)
		for _, p := range ps {
			asked += p.asked.Load()
		}
		if asked != maxStuck {
			t.Errorf("%d calls out, want %d", asked, maxStuck)
		}
		close(hang)
		synctest.Wait()
		for pid, got := range w.saying() {
			if got != saysDone {
				t.Errorf("once they answer %d says %q", pid, got)
			}
		}
	})
}

// A late answer about a process that has ended says nothing of the one that has
// its pid now.
func TestALateAnswerForAnotherProcess(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		old := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		old.hang = make(chan struct{})
		w.look()
		w.pass(time.Minute)
		w.agy(100)
		if got := w.says(); got != saysDone {
			t.Errorf("the new one says %q", got)
		}
		close(old.hang)
		synctest.Wait()
		r := w.look().Runs[0]
		if said(r) != saysDone || r.Conversation.SessionID != "" {
			t.Errorf("after the late answer it says %q on %q", said(r), r.Conversation.SessionID)
		}
	})
}

// A process that won't say which file it runs isn't taken for an agy, holds up
// no agy known by its name, and is asked again once it can answer.
func TestAProgramThatHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		hang := make(chan struct{})
		for pid := 200; pid < 200+2*maxStuck; pid++ {
			p := w.agy(pid)
			p.Comm, p.hang = "gravity", hang
		}
		for range 2 {
			if got := w.saying(); len(got) != 1 || got[100] != saysBusy {
				t.Errorf("while they hang: %v", got)
			}
		}
		for pid := 200; pid < 200+2*maxStuck; pid++ {
			w.procs[pid].hang = nil
		}
		close(hang)
		synctest.Wait()
		if n := len(w.look().Runs); n != 1+2*maxStuck {
			t.Errorf("%d runs once they answer, want %d", n, 1+2*maxStuck)
		}
	})
}

// A known agy whose name changes, and which won't say what it runs now, hasn't
// ended.
func TestAKnownAgyWhoseProgramHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		p.Comm, p.exeErr = "gravity", nil
		hang := make(chan struct{})
		w.cfg.ProcExe = nil
		w.a.cfg.ProcExe = func(int) (string, error) { <-hang; return "/bin/zsh", nil }
		for range 3 {
			if n := len(w.look().Runs); n != 1 {
				t.Errorf("%d runs, want 1", n)
			}
		}
		close(hang)
		synctest.Wait()
	})
}

// Agy's own folders on a volume that hangs, or can't be read: the same.
func TestAHomeThatHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		hang := make(chan struct{})
		w.statHang = hang
		first, second := w.says(), w.says()
		if first != saysBusy || !strings.HasPrefix(second, "unknown | "+unknownFiles) {
			t.Errorf("%q, then %q", first, second)
		}
		w.statHang = nil
		close(hang)
		synctest.Wait()
		if got := w.says(); got != saysBusy {
			t.Errorf("once it answers: %q", got)
		}
		w.statErr = errors.New("no such luck")
		if first, second := w.says(), w.says(); first != saysBusy || !strings.HasPrefix(second, "unknown | "+unknownFiles) {
			t.Errorf("failing: %q, then %q", first, second)
		}
	})
}

// A database that hangs holds a look up for its limit, once, and the
// conversations read before it keep what they said.
func TestADatabaseThatHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.agy(200)
		hang := make(chan struct{})
		w.a.db.log = func(q string) {
			if q == queryOpen {
				<-hang
			}
		}
		began := time.Now()
		for range 3 {
			if got := w.saying(); got[100] != "unknown | "+unknownRead || got[200] != saysDone {
				t.Errorf("%v", got)
			}
		}
		if took := time.Since(began); took != lookLimit {
			t.Errorf("three looks took %v, want %v", took, lookLimit)
		}
		w.a.db.log = nil
		close(hang)
		synctest.Wait()
		if got := w.saying(); got[100] != saysBusy {
			t.Errorf("once it answers: %v", got)
		}
	})
}

// An agy whose conversation gives no answer keeps for one look what it last said
// of that one, and of no other.
func TestADatabaseThatHangsLater(t *testing.T) {
	for _, tt := range []struct {
		name, hangs string // a conversation, or agy's list
		do          func(w *world, p *proc)
		want        []string
	}{
		{"its own", convA, func(*world, *proc) {}, []string{saysBusy, "unknown | " + unknownRead}},
		{"agy's list", summaries, func(*world, *proc) {}, []string{saysBusy, "unknown | " + unknownRead}},
		{"that of a subagent, as it waits itself", convB, func(w *world, _ *proc) { w.steps(convA, approval(w.now, false)) }, []string{saysApproval, saysApproval}},
		{"that of a subagent, as it waits for it", convB, func(w *world, _ *proc) { w.steps(convA, at(w.now, 1, stepReply, statusDone)) }, []string{saysBusy, "unknown | " + unknownRead}},
		{"another it has gone to", convC, func(_ *world, p *proc) { p.holds(convC) }, []string{"unknown | " + unknownRead, "unknown | " + unknownRead}},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
			w.steps(convB, at(w.now, 1, stepReply, statusGenerating))
			w.summary(convB, row{parent: convA, status: summaryRunning})
			w.steps(convC)
			if got := w.says(); got != saysBusy {
				t.Fatalf("%s: at first %q", tt.name, got)
			}
			tt.do(w, p)
			quick, hang := w.a.reads, make(chan struct{})
			w.a.reads = looks.New(nil, lookLimit, maxStuck)
			if _, err := looks.Do(t.Context(), w.a.reads, tt.hangs, func() (int, error) { <-hang; return 0, nil }); err == nil {
				t.Fatal("it didn't hang")
			}
			for i, want := range tt.want {
				if got, _, _ := strings.Cut(w.says(), " (last seen"); got != want {
					t.Errorf("%s, look %d: %q, want %q", tt.name, i, got, want)
				}
			}
			w.a.reads = quick
			close(hang)
			synctest.Wait()
		})
	}
}

// An answer in part, as of a process that ends midway, is an error to the
// adapter, never fewer files: the whole look is dropped.
func TestALookThatFailsInPart(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		p := onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		w.look()
		p.closes(convA)
		p.openErr = errors.New("one of its files can't be looked at")
		if got := w.says(); got != saysBusy {
			t.Errorf("says %q", got)
		}
		r := w.look().Runs[0]
		if !strings.HasPrefix(said(r), "unknown | "+unknownFiles) || r.Conversation.SessionID != convA || r.Key != node.ProcessKey(100, p.Start) {
			t.Errorf("then says %q on %q", said(r), r.Conversation.SessionID)
		}
	})
}

// Agys whose files answer slowly, or just in time, share the time there is: a
// look ends within its limit, one it had no time for keeps what it last said and
// then is unknown, never done or ended, and in the end each has its turn.
func TestManySlowAgys(t *testing.T) {
	for _, tt := range []struct {
		name  string
		takes time.Duration
	}{
		{"slow", 300 * time.Millisecond},
		{"just in time", lookLimit - time.Millisecond},
	} {
		inWorld(t, func(t *testing.T, w *world) {
			const agys = 12
			for i := range agys {
				id := strings.Replace(convA, "0000000a", fmt.Sprintf("%08x", i), 1)
				w.agy(100 + i).holds(id)
				w.steps(id, at(w.now, 0, stepPrompt, statusDone))
				w.summary(id, row{status: summaryRunning, busy: true})
			}
			for range 2 {
				for pid, got := range w.saying() {
					if got != saysBusy {
						t.Fatalf("%d says %q", pid, got)
					}
				}
			}
			quick := w.a.cfg.OpenFiles
			w.a.cfg.OpenFiles = func(pid int) ([]platform.OpenFile, error) { time.Sleep(tt.takes); return quick(pid) }
			seen := map[int]bool{}
			for range 100 {
				before := map[int]int64{}
				for pid, p := range w.procs {
					before[pid] = p.asked.Load()
				}
				began := time.Now()
				got := w.saying()
				if took := time.Since(began); took > observeLimit {
					t.Fatalf("%s: a look took %v", tt.name, took)
				}
				if len(got) != agys {
					t.Fatalf("%s: %d runs", tt.name, len(got))
				}
				for pid, says := range got {
					if says != saysBusy && !strings.HasPrefix(says, "unknown | "+unknownFiles+" (last seen at ") {
						t.Errorf("%s: %d says %q", tt.name, pid, says)
					}
					seen[pid] = seen[pid] || w.procs[pid].asked.Load() > before[pid]
				}
			}
			if len(seen) != agys {
				t.Errorf("%s: %d agys", tt.name, len(seen))
			}
			for pid, had := range seen {
				if !had {
					t.Errorf("%s: %d never had its turn", tt.name, pid)
				}
			}
			time.Sleep(time.Second) // for the calls still out
		})
	}
}

// Conversations that answer slowly are the same: what the time runs out for
// keeps its last word for a look, then says how old that is.
func TestManySlowConversations(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		const agys = 12
		for i := range agys {
			id := strings.Replace(convA, "0000000a", fmt.Sprintf("%08x", i), 1)
			w.agy(100 + i).holds(id)
			w.steps(id, at(w.now, 0, stepPrompt, statusDone), approval(w.now, false))
			w.summary(id, row{status: summaryRunning})
		}
		w.look()
		w.a.db.log = func(q string) {
			if q == queryOpen {
				time.Sleep(400 * time.Millisecond)
			}
		}
		aged := "unknown | " + unknownRead + " (last seen at " + w.now.Local().Format(time.TimeOnly) + ")"
		cut := 0
		for i := range 20 {
			began := time.Now()
			for pid, got := range w.saying() {
				if got == saysApproval || i > 0 && got == aged {
					if got == aged {
						cut++
					}
					continue
				}
				t.Errorf("look %d: %d says %q", i, pid, got)
			}
			if took := time.Since(began); took > observeLimit {
				t.Errorf("look %d took %v", i, took)
			}
		}
		if cut == 0 {
			t.Error("the time ran out for none")
		}
		time.Sleep(time.Second)
	})
}

// Programs, files and databases that all hang together hold a look up for its
// limit at most, and the next ones less.
func TestEverythingHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		onTurn(w, at(w.now, 1, stepReply, statusGenerating))
		for i := range 8 {
			w.agy(200 + i).Comm = "gravity"
		}
		w.look()
		hang := make(chan struct{})
		for i := range 8 {
			w.agy(300 + i).Comm = "gravity"
		}
		w.a.cfg.ProcExe = func(int) (string, error) { <-hang; return "/opt/agy", nil }
		w.a.cfg.OpenFiles = func(int) ([]platform.OpenFile, error) { <-hang; return nil, errors.New("late") }
		w.a.db.log = func(string) { <-hang }
		w.a.cfg.Bin, w.a.cfg.LookPath = "", func(string) (string, error) { <-hang; return "", errors.New("late") }
		total := time.Duration(0)
		for range 10 {
			began := time.Now()
			w.look()
			took := time.Since(began)
			if total += took; took > observeLimit {
				t.Errorf("a look took %v", took)
			}
		}
		// Each call that hangs is waited for once.
		if most := (3*maxStuck + 1) * lookLimit; total > most {
			t.Errorf("ten looks took %v, want %v at most", total, most)
		}
		close(hang)
		synctest.Wait()
	})
}

// An agy that never says its version holds one look up, for a moment, and none
// after that, however often it is asked: soon at first, and then ever more seldom.
func TestAVersionThatHangs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		takes time.Duration
		// How often it is asked in the first ten minutes, and in three hours after
		// that at least, when a try begins no sooner than the last has ended.
		soon, later int64
	}{
		{"past its own limit", versionTimeout + versionDrain, 5, 17},
		{"past the look's", 5 * time.Minute, 2, 12},
		{"past the time to ask again", versionRetry + 5*time.Minute, 1, 7},
	} {
		synctest.Test(t, func(t *testing.T) {
			var asked atomic.Int64
			a := New(Config{Run: func(context.Context, procutil.Cmd) ([]byte, error) {
				asked.Add(1)
				time.Sleep(tt.takes)
				return nil, procutil.ErrTimeout
			}})
			ctx := t.Context()
			a.node.Store(&ctx)
			var held time.Duration
			looks := func(lasts time.Duration) {
				for began := time.Now(); time.Since(began) < lasts; time.Sleep(2 * time.Second) {
					asks := time.Now()
					if got := a.InstalledVersion(path); got != "" {
						t.Errorf("%s: %q", tt.name, got)
					}
					held += time.Since(asks)
				}
			}
			looks(10 * time.Minute)
			soon := asked.Load()
			if soon != tt.soon {
				t.Errorf("%s: asked %d times in ten minutes, want %d", tt.name, soon, tt.soon)
			}
			looks(3 * time.Hour)
			if n := asked.Load() - soon; n < tt.later || n > int64(3*time.Hour/versionRetry) {
				t.Errorf("%s: asked %d times in the three hours after, want %d at least", tt.name, n, tt.later)
			}
			if held != versionWait {
				t.Errorf("%s: it held the looks up for %v, want %v", tt.name, held, versionWait)
			}
			time.Sleep(time.Hour)
		})
	}
}

// An agy has longer to say its version than a file to be looked at. Where its
// file can't be, for now, it is of the version it last said.
func TestAnAgyWhoseFileHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		path := filepath.Join(w.home, "agy")
		w.write(path, "one")
		w.cfg.Run = func(context.Context, procutil.Cmd) ([]byte, error) {
			time.Sleep(commandWait - time.Millisecond)
			return []byte("1.6.4"), nil
		}
		w.restart()
		first := w.a.InstalledVersion(path)
		w.statHang = make(chan struct{})
		if second := w.a.InstalledVersion(path); first != "1.6.4" || second != first {
			t.Errorf("%q, then %q", first, second)
		}
		close(w.statHang)
		synctest.Wait()
	})
}

// A folder on PATH that hangs holds nobody up for more than a moment, and the
// agy found before is still the one.
func TestAPathThatHangs(t *testing.T) {
	inWorld(t, func(t *testing.T, w *world) {
		var hang chan struct{}
		asked := 0
		w.cfg.Bin, w.cfg.LookPath = "", func(string) (string, error) {
			asked++
			if hang != nil {
				<-hang
				return "/late/agy", nil
			}
			return "/found/agy", nil
		}
		w.restart()
		w.agy(100)
		if got := w.look().Path; got != "/found/agy" {
			t.Fatalf("at %q", got)
		}
		hang = make(chan struct{})
		asked = 0
		began := time.Now()
		for range 5 {
			obs := w.look()
			if obs.Path != "/found/agy" || w.a.Path() != "/found/agy" || len(obs.Runs) != 1 || said(obs.Runs[0]) != saysDone {
				t.Errorf("while it hangs: at %q, %d runs", obs.Path, len(obs.Runs))
			}
		}
		if took := time.Since(began); took != lookLimit || asked != 1 {
			t.Errorf("five looks took %v and asked %d times, want %v and once", took, asked, lookLimit)
		}
		close(hang)
		synctest.Wait()
		hang = nil
		if got := w.a.Path(); got != "/found/agy" {
			t.Errorf("once it answers: %q", got)
		}
	})
}

// A look that brings no answer is one trouble, whatever kept it.
func TestNoAnswerIsOneCause(t *testing.T) {
	var log bytes.Buffer
	var tr trouble
	for range 3 {
		for _, err := range []error{looks.ErrSlow, looks.ErrStuck, looks.ErrTooMany} {
			tr.note(slog.New(slog.NewTextHandler(&log, nil)), "it", err)
		}
	}
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), noAnswer) {
		t.Errorf("logged %d times:\n%s", n, log.String())
	}
}

// Where looks fail and work by turns, as slow ones do that share a time limit,
// that is one trouble.
func TestATroubleThatComesAndGoes(t *testing.T) {
	var log bytes.Buffer
	var tr trouble
	for i := range 10 * worksAgain {
		err := looks.ErrSlow
		if i%10 > 3 {
			err = nil
		}
		tr.note(slog.New(slog.NewTextHandler(&log, nil)), "it", err)
	}
	if n := strings.Count(log.String(), "\n"); n != 1 {
		t.Errorf("logged %d times, want once", n)
	}
}

// What is asked for each time, and gets no answer, is as it last was; an error
// is an answer.
func TestTheLastAnswerIsKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		k := kept[bool]{looks: looks.New(nil, time.Second, 1)}
		hang := make(chan struct{})
		for _, tt := range []struct {
			name string
			call func() (bool, error)
			want bool
		}{
			{"yes", func() (bool, error) { return true, nil }, true},
			{"slow", func() (bool, error) { <-hang; return false, nil }, true},
			{"stuck", func() (bool, error) { return false, nil }, true},
			{"released", func() (bool, error) { return true, nil }, true},
			{"failing", func() (bool, error) { return false, errors.New("no such luck") }, false},
		} {
			if tt.name == "released" {
				close(hang)
				synctest.Wait()
			}
			if got := k.ask(t.Context(), slog.New(slog.NewTextHandler(&log, nil)), "it", tt.call); got != tt.want {
				t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
			}
		}
	})
}
