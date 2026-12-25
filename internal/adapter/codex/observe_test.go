package codex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

const testUser = 501

// world is a Codex home and the processes of a machine, as an Adapter sees
// them. Its clock starts at the time scripts begin at.
type world struct {
	*testHome
	a     *Adapter
	now   time.Time
	procs map[int]*fakeProc
}

// fakeProc is a process: what it was run with, where, and the lock files it
// holds open.
type fakeProc struct {
	pid, parent int
	uid         int
	start       time.Time
	argv, env   []string
	exe, dir    string // exe is "" for a file that is gone
	exeFails    error  // as its file is asked for
	asked       int    // how often that was
	place       locate.Place
	holds       []string // threads
	fails       error
	dead        bool // it ended, and its parent hasn't collected it
	hangs       chan struct{}
	aboutHangs  chan struct{} // the same, but for the locks it holds
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{testHome: newHome(t), now: at(1000), procs: map[int]*fakeProc{}}
	w.write(filepath.Join(w.dir, "sessions", "keep"), "")
	w.a = New(Config{
		Bin: "/opt/codex", Home: w.dir, User: testUser, Log: w.read.log, Now: func() time.Time { return w.now },
		Processes: func() ([]platform.Proc, error) {
			out := make([]platform.Proc, 0, len(w.procs))
			for _, p := range w.procs {
				out = append(out, platform.Proc{PID: p.pid, PPID: p.parent, UID: p.uid, Comm: filepath.Base(p.argv[0]), Start: p.start, Dead: p.dead})
			}
			return out, nil
		},
		ProcArgs: func(pid int) ([]string, error) { return ofProc(w, pid, func(p *fakeProc) []string { return p.argv }) },
		ProcEnv:  func(pid int) ([]string, error) { return ofProc(w, pid, func(p *fakeProc) []string { return p.env }) },
		ProcVar: func(pid int, name string) (string, error) {
			env, err := ofProc(w, pid, func(p *fakeProc) []string {
				if p.hangs != nil {
					<-p.hangs
				}
				return p.env
			})
			if err == nil && env == nil {
				err = platform.ErrNoEnv
			}
			for _, kv := range env {
				if value, ok := strings.CutPrefix(kv, name+"="); ok {
					return value, nil
				}
			}
			return "", err
		},
		ProcExe: func(pid int) (string, error) {
			p, ok := w.procs[pid]
			switch {
			case !ok:
				return "", platform.ErrNoProcess
			case p.hangs != nil:
				<-p.hangs
				return "", errors.New("too late")
			case p.aboutHangs != nil:
				<-p.aboutHangs
				return "", errors.New("too late")
			case p.exeFails == nil && p.exe == "":
				return "", platform.ErrExeGone
			}
			p.asked++
			return p.exe, p.exeFails
		},
		ProcDir: func(pid int) (string, error) {
			return ofProc(w, pid, func(p *fakeProc) string {
				if p.hangs != nil {
					<-p.hangs
				}
				if p.aboutHangs != nil {
					<-p.aboutHangs
				}
				return p.dir
			})
		},
		Locate: func(pid int) (locate.Place, error) {
			return ofProc(w, pid, func(p *fakeProc) locate.Place { return p.place })
		},
		OpenFiles: func(pid int) ([]platform.OpenFile, error) {
			p, ok := w.procs[pid]
			if !ok {
				return nil, platform.ErrNoProcess
			}
			if p.hangs != nil {
				<-p.hangs
			}
			var out []platform.OpenFile
			for _, id := range p.holds {
				out = append(out, platform.OpenFile{Path: w.lockPath(id), Write: true})
			}
			return out, p.fails
		},
	})
	return w
}

func ofProc[T any](w *world, pid int, of func(*fakeProc) T) (T, error) {
	p, ok := w.procs[pid]
	if !ok {
		var none T
		return none, platform.ErrNoProcess
	}
	return of(p), nil
}

func (w *world) lockPath(id string) string { return filepath.Join(w.dir, locksDir, id+lockExt) }

// run starts process pid, a second before now.
func (w *world) run(pid int, argv ...string) *fakeProc {
	p := &fakeProc{
		pid: pid, parent: 1, uid: testUser, start: w.now.Add(-time.Second), argv: argv, exe: argv[0], dir: w.folder("proj-1"),
		place: locate.Place{TTY: fmt.Sprintf("/dev/ttys%03d", pid), App: model.TerminalGhostty},
	}
	w.procs[pid] = p
	return p
}

func (w *world) daemon(pid int) *fakeProc {
	p := w.run(pid, "/Users/test/.codex/packages/app-server-daemon/releases/0.180.1-aarch64-apple-darwin/bin/codex",
		"app-server", "--listen", "unix://", "--managed-daemon")
	p.dir, p.place = "/", locate.Place{}
	return p
}

// folder is a project's, made as asked for.
func (w *world) folder(name string) string {
	dir := filepath.Join(w.dir, "projects", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		w.t.Fatal(err)
	}
	return dir
}

// opens has p open thread id now.
func (w *world) opens(p *fakeProc, id string) {
	w.lock(id+lockExt, w.now)
	p.holds = append(p.holds, id)
}

func (p *fakeProc) closes(id string) {
	p.holds = slices.DeleteFunc(slices.Clone(p.holds), func(held string) bool { return held == id })
}

// thread begins the rollout of thread id, in folder, as made at now.
func (w *world) thread(id, folder string) *rollout {
	r := &rollout{w: w, id: id}
	w.rollout(id, "")
	r.line("session_meta", fmt.Sprintf(`{"id":%q,"session_id":%q,"timestamp":%q,"cwd":%q,"cli_version":"0.180.0","source":"cli","thread_source":"user","history_mode":"paginated"}`,
		id, id, w.now.Format(time.RFC3339Nano), folder))
	return r
}

// rollout is one that grows with the world's clock.
type rollout struct {
	w  *world
	id string
	n  int
}

func (r *rollout) line(kind, payload string) *rollout {
	r.w.append(r.w.path(r.id), fmt.Sprintf(`{"timestamp":%q,"ordinal":%d,"type":%q,"payload":%s}`+"\n", r.w.now.Format(time.RFC3339Nano), r.n, kind, payload))
	r.n++
	if err := os.Chtimes(r.w.path(r.id), r.w.now, r.w.now); err != nil {
		r.w.t.Fatal(err)
	}
	return r
}

func (r *rollout) turn(prompt string) *rollout {
	r.line("event_msg", `{"type":"task_started","turn_id":"t"}`)
	return r.line("event_msg", fmt.Sprintf(`{"type":"item_completed","turn_id":"t","item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":%q}]}}`, prompt))
}

func (r *rollout) done() *rollout {
	return r.line("event_msg", `{"type":"task_complete","turn_id":"t"}`)
}

func (r *rollout) aborted() *rollout {
	return r.line("event_msg", `{"type":"turn_aborted","turn_id":"t","reason":"interrupted"}`)
}

func (w *world) pass(d time.Duration) { w.now = w.now.Add(d) }

func (w *world) hook(event, thread, agent string) {
	w.a.Take(model.HookEvent{Harness: ID, Event: event, SessionID: thread, Subagent: agent != "", Agent: agent, At: w.now})
}

func (w *world) observe() harness.Observation {
	w.t.Helper()
	obs, err := w.a.Observe(w.t.Context())
	if err != nil {
		w.t.Fatal(err)
	}
	return obs
}

// shows checks the runs a look has: "<key> <thread>: <detail>", then where one
// is shown. Processes are p<pid>, threads t<n>.
func (w *world) shows(when string, want ...string) harness.Observation {
	w.t.Helper()
	obs := w.observe()
	got := make([]string, 0, len(obs.Runs))
	for _, r := range obs.Runs {
		got = append(got, w.say(r))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		w.t.Errorf("%s:\n got %q\nwant %q", when, got, want)
	}
	return obs
}

func (w *world) say(r node.Run) string {
	key := r.Key
	for _, p := range w.procs {
		if key == node.ProcessKey(p.pid, p.start) {
			key = fmt.Sprintf("p%d", p.pid)
		}
	}
	if id, ok := strings.CutPrefix(key, keyPrefix); ok && id == r.Conversation.SessionID {
		key = "daemon's"
	}
	where := ""
	if r.TTY != "" {
		where = " in " + strings.TrimPrefix(r.TTY, "/dev/")
	}
	return fmt.Sprintf("%s %s: %s%s", key, shortThread(r.Conversation.SessionID), r.Detail, where)
}

func shortThread(id string) string {
	if id == "" {
		return "opening"
	}
	return "t" + strings.TrimLeft(id[len(id)-12:], "0")
}

// A Codex that would run its own session and opens none for a while asks you
// something first; one that shows the daemon's never does.
func TestObserveAnOpeningQuestion(t *testing.T) {
	w := newWorld(t)
	w.daemon(10)
	w.run(90, "codex") // shows the daemon's
	p := w.run(100, "codex", "--no-daemon")
	w.now = p.start.Add(asksAfter - time.Second)
	if obs := w.shows("as it starts"); !obs.Due.Equal(p.start.Add(asksAfter)) || !obs.Unseen {
		t.Errorf("as it starts: due %s, unseen %t; want a look as soon as it should have opened", obs.Due, obs.Unseen)
	}
	w.pass(time.Second)
	obs := w.shows("once it should have opened", "p100 opening: "+detailOpening+" in ttys100")
	if !obs.Due.IsZero() || obs.Unseen {
		t.Errorf("as it asks: due %s, unseen %t", obs.Due, obs.Unseen)
	}
	r := obs.Runs[0]
	if !r.Opening || r.PID != 100 || !r.StartedAt.Equal(p.start) || r.Kind != model.KindInteractive || r.Cwd != p.dir ||
		r.Activity != model.ActivityNeedsYou || r.Because != model.BecauseDialog || !r.ChangedAt.Equal(p.start) {
		t.Errorf("run = %+v", r)
	}

	w.opens(p, threadN(1))
	w.pass(time.Second)
	if r := w.shows("answered", "p100 t1: turn done in ttys100").Runs[0]; r.Opening {
		t.Errorf("run = %+v", r)
	}
	p.holds = nil // between two threads
	w.pass(time.Minute)
	w.shows("one look without", "p100 t1: turn done in ttys100")

	delete(w.procs, p.pid)
	unseen := w.run(110, "codex", "--no-daemon")
	unseen.fails = errors.New("no")
	w.pass(time.Minute)
	for _, r := range w.observe().Runs {
		if r.Opening {
			t.Errorf("one whose threads were never seen asks: %+v", r)
		}
	}
}

// One look is no proof that a Codex asks something, nor that one that did is
// gone: right after attn starts, a working one can read as holding no thread.
func TestObserveAnOpeningTwoLooksAgreeOn(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.pass(time.Hour)
	if obs := w.shows("one look at an old one"); !obs.Due.Equal(w.now.Add(agreeAfter)) || !obs.Unseen {
		t.Errorf("due %s, unseen %t; want another look in %s, and its run not said to have ended", obs.Due, obs.Unseen, agreeAfter)
	}
	w.opens(p, threadN(1))
	w.pass(agreeAfter)
	if obs := w.shows("the next", "p100 t1: turn done in ttys100"); !obs.Due.IsZero() || obs.Unseen {
		t.Errorf("due %s, unseen %t", obs.Due, obs.Unseen)
	}

	asks := "p110 opening: " + detailOpening + " in ttys110"
	q := w.run(110, "codex", "--no-daemon")
	delete(w.procs, p.pid)
	w.a = New(w.a.cfg) // attn starts again
	w.pass(time.Hour)
	w.shows("one look at one that asks")
	w.pass(agreeAfter)
	w.shows("two", asks)
	missed := func(when string) {
		t.Helper()
		delete(w.procs, q.pid)
		w.pass(agreeAfter)
		obs := w.observe()
		if len(obs.Runs) != 1 || !obs.Runs[0].Opening || obs.Runs[0].PID != q.pid {
			t.Errorf("%s: %+v, want it kept", when, obs.Runs)
		}
		if !obs.Due.Equal(w.now.Add(agreeAfter)) {
			t.Errorf("%s: due %s, want another look in %s", when, obs.Due, agreeAfter)
		}
	}
	missed("missed once")
	w.procs[q.pid] = q
	w.pass(agreeAfter)
	if obs := w.shows("found again", asks); !obs.Due.IsZero() {
		t.Errorf("found again: due %s", obs.Due)
	}
	missed("missed again")
	w.pass(agreeAfter)
	if obs := w.shows("gone"); !obs.Due.IsZero() {
		t.Errorf("gone: due %s", obs.Due)
	}
}

// A look that couldn't read a Codex says nothing of whether it asks you something:
// only one that read it can agree with another that did. It is looked at once more
// for that, a second later, and then as often as any; and one shown as asking
// stays so until a look reads it.
func TestObserveAnOpeningThatCantBeRead(t *testing.T) {
	w := newWorld(t)
	look := func(when string, due time.Time, unseen bool, runs ...string) {
		t.Helper()
		if obs := w.shows(when, runs...); !obs.Due.Equal(due) || obs.Unseen != unseen {
			t.Errorf("%s: due %s, unseen %t; want %s, %t", when, obs.Due, obs.Unseen, due, unseen)
		}
	}
	no := errors.New("no")
	p := w.run(100, "codex", "--no-daemon")
	asks, opens := "p100 opening: "+detailOpening+" in ttys100", p.start.Add(asksAfter)
	look("as it starts", opens, true)
	p.fails = no
	w.pass(time.Second)
	look("unread before it should have opened", opens, true)
	w.now = opens
	look("unread as it should have", opens.Add(agreeAfter), true)
	w.pass(agreeAfter / 2)
	look("a hook's look between", opens.Add(agreeAfter), true)
	w.pass(agreeAfter / 2)
	look("unread once more", time.Time{}, true)
	w.pass(time.Minute)
	look("unread for a while", time.Time{}, true)
	p.fails = nil
	look("read again", time.Time{}, false, asks)

	p.fails = no
	w.pass(agreeAfter)
	look("unread as it asks", time.Time{}, false, asks)
	w.pass(time.Minute)
	look("and for a while", time.Time{}, false, asks)
	delete(w.procs, p.pid)
	w.pass(agreeAfter)
	w.observe()
	w.procs[p.pid] = p
	w.pass(agreeAfter)
	look("unread after a look that missed it", time.Time{}, false, asks)
	p.fails = nil
	w.opens(p, threadN(1))
	w.pass(agreeAfter)
	look("answered", time.Time{}, false, "p100 t1: turn done in ttys100")

	// A working one, as attn starts: the first look reads it as holding nothing.
	delete(w.procs, p.pid)
	q := w.run(110, "codex", "--no-daemon")
	w.a = New(w.a.cfg)
	w.pass(time.Hour)
	look("read once", w.now.Add(agreeAfter), true)
	q.fails = no
	w.pass(time.Minute) // as after a sleep
	look("then unread", w.now.Add(agreeAfter), true)
	q.fails = nil
	w.opens(q, threadN(2))
	w.pass(agreeAfter)
	look("then read as it is", time.Time{}, false, "p110 t2: turn done in ttys110")

	delete(w.procs, q.pid)
	r := w.run(120, "codex", "--no-daemon")
	r.fails = no
	w.a = New(w.a.cfg)
	w.pass(time.Hour)
	look("unread at first", time.Time{}, true)
	r.fails = nil
	w.pass(time.Minute)
	look("then read once", w.now.Add(agreeAfter), true)
	w.pass(agreeAfter)
	look("and twice", time.Time{}, false, "p120 opening: "+detailOpening+" in ttys120")
}

// A run that a look misses is looked for once more, as soon as two looks can
// agree that it is gone, whatever looks come between and unless one is due
// sooner; found or gone, it brings no more.
func TestObserveOnceMoreForAMissedRun(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	due := func(when string, want time.Time, runs ...string) {
		t.Helper()
		if obs := w.shows(when, runs...); !obs.Due.Equal(want) {
			t.Errorf("%s: due %s, want %s", when, obs.Due, want)
		}
	}
	const shown = "p100 t1: turn done in ttys100"
	due("running", time.Time{}, shown)
	key := node.ProcessKey(p.pid, p.start)
	kept := key + " t1: turn done in ttys100"
	for range 2 {
		delete(w.procs, p.pid)
		w.pass(time.Minute)
		agree := w.now.Add(agreeAfter)
		due("missed", agree, kept)
		w.pass(agreeAfter / 2)
		due("a hook's look between", agree, kept)
		w.procs[p.pid] = p
		w.pass(agreeAfter / 2)
		due("found", time.Time{}, shown)
	}

	delete(w.procs, p.pid)
	w.pass(time.Minute)
	q := w.run(110, "codex", "--no-daemon")
	due("missed as another starts", w.now.Add(agreeAfter), kept)
	w.pass(agreeAfter)
	due("gone, the other still to open", q.start.Add(asksAfter))
}

// Only a look that read what a process runs can agree with one that missed it
// that a thread has gone: found again and unread, it is as it was. What has gone,
// or been let go, ends as soon as ever.
func TestObserveAMissedProcessThatCantBeRead(t *testing.T) {
	no := errors.New("no")
	for _, tt := range []struct {
		name string
		run  func(*world) *fakeProc
		// is what its thread's run is, before what it says; lets says that a thread
		// it lets go for another is a run that ends.
		is   string
		lets int
	}{
		{"a TUI", func(w *world) *fakeProc { return w.run(100, "codex", "--no-daemon") }, "p100 t%d: %s in ttys100", 0},
		{"the daemon", func(w *world) *fakeProc { return w.daemon(100) }, "daemon's t%d: %s", 1},
	} {
		// missed is a world whose last look missed p, which ran a thread.
		missed := func(t *testing.T) (*world, *fakeProc) {
			w := newWorld(t)
			p := tt.run(w)
			w.opens(p, threadN(1))
			w.thread(threadN(1), w.folder("proj-1")).turn("one")
			w.shows("before", fmt.Sprintf(tt.is, 1, "busy"))
			delete(w.procs, p.pid)
			w.pass(agreeAfter)
			if obs := w.observe(); len(obs.Runs) != 1 || !obs.Due.Equal(w.now.Add(agreeAfter)) {
				t.Errorf("missed once: %+v", obs)
			}
			w.pass(agreeAfter)
			return w, p
		}
		look := func(t *testing.T, w *world, when string, due time.Time, exits int, runs ...string) {
			t.Helper()
			obs := w.shows(when, runs...)
			if !obs.Due.Equal(due) || len(obs.Exits) != exits {
				t.Errorf("%s: due %s, exits %v; want %s, %d", when, obs.Due, obs.Exits, due, exits)
			}
			for _, exit := range obs.Exits {
				if exit != model.ExitOnPurpose {
					t.Errorf("%s: exit %q", when, exit)
				}
			}
		}
		busy, unseen := fmt.Sprintf(tt.is, 1, "busy"), fmt.Sprintf(tt.is, 1, detailUnseen)

		t.Run(tt.name+", unread for a while", func(t *testing.T) {
			w, p := missed(t)
			w.procs[p.pid], p.fails = p, no
			look(t, w, "unread", time.Time{}, 0, busy)
			w.pass(time.Minute)
			look(t, w, "and for a while", time.Time{}, 0, unseen)
			p.fails = nil
			look(t, w, "read again", time.Time{}, 0, busy)
		})
		t.Run(tt.name+", its arguments unread too", func(t *testing.T) {
			w, p := missed(t)
			args := w.a.cfg.ProcArgs
			w.a.cfg.ProcArgs = func(int) ([]string, error) { return nil, no }
			w.procs[p.pid], p.fails = p, no
			look(t, w, "unread", time.Time{}, 0, busy)
			w.a.cfg.ProcArgs, p.fails = args, nil
			look(t, w, "read again", time.Time{}, 0, busy)
		})
		t.Run(tt.name+", which let the thread go for another", func(t *testing.T) {
			w, p := missed(t)
			w.procs[p.pid] = p
			p.closes(threadN(1))
			w.opens(p, threadN(2))
			w.thread(threadN(2), w.folder("proj-1")).turn("two")
			look(t, w, "read", time.Time{}, tt.lets, fmt.Sprintf(tt.is, 2, "busy"))
		})
		t.Run(tt.name+", unread, which then exits", func(t *testing.T) {
			w, p := missed(t)
			w.procs[p.pid], p.fails = p, no
			look(t, w, "unread", time.Time{}, 0, busy)
			w.hook(HookSessionEnd, threadN(1), "")
			delete(w.procs, p.pid)
			look(t, w, "said to have ended", time.Time{}, 1)
		})
	}

	// Read as let go, before the daemon was missed and found unread.
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.thread(threadN(1), w.folder("proj-1")).turn("one").done()
	const daemons = "daemon's t1: turn done"
	w.shows("before", daemons)
	d.closes(threadN(1))
	w.pass(agreeAfter)
	w.shows("let go", daemons)
	delete(w.procs, d.pid)
	w.pass(agreeAfter)
	w.shows("then missed", daemons)
	w.procs[d.pid], d.fails = d, no
	w.pass(agreeAfter)
	if obs := w.shows("then unread"); len(obs.Exits) != 1 {
		t.Errorf("then unread: exits %v", obs.Exits)
	}

	// Gone without a word: two looks more, as for one never missed before.
	w = newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	const shown = "p100 t1: turn done in ttys100"
	key := node.ProcessKey(p.pid, p.start)
	kept := key + " t1: turn done in ttys100"
	w.shows("before", shown)
	delete(w.procs, p.pid)
	w.pass(agreeAfter)
	w.shows("missed", kept)
	w.procs[p.pid], p.fails = p, no
	w.pass(agreeAfter)
	w.shows("unread", shown)
	delete(w.procs, p.pid)
	w.pass(agreeAfter)
	if obs := w.shows("missed again", key+" t1: "+detailUnseen+" in ttys100"); !obs.Due.Equal(w.now.Add(agreeAfter)) {
		t.Errorf("missed again: due %s", obs.Due)
	}
	w.pass(agreeAfter)
	w.shows("gone")

	// Its pid is another's by the next look.
	w = newWorld(t)
	p = w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.shows("before", shown)
	delete(w.procs, p.pid)
	w.pass(time.Minute)
	w.shows("missed", kept)
	w.pass(time.Minute)
	w.run(100, "codex", "--no-daemon").fails = no
	w.shows("its pid used again")
}

// A Codex that runs its own session is on the board as it opens, and what it
// does is what its rollout says.
func TestObserveATUIsOwn(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.shows("before its thread opens")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	w.opens(p, threadN(2)) // its reviewer's
	obs := w.shows("before its first prompt", "p100 t1: turn done in ttys100")
	r := obs.Runs[0]
	if r.PID != 100 || !r.StartedAt.Equal(p.start) || r.Kind != model.KindInteractive || r.Terminal != model.TerminalGhostty ||
		r.Cwd != p.dir || r.Conversation.Title != "" || !r.ChangedAt.Equal(at(1000)) {
		t.Errorf("run = %+v", r)
	}
	w.pass(time.Minute)
	th := w.thread(threadN(1), p.dir)
	th.turn("fix the build\nplease")
	r = w.shows("at its first prompt", "p100 t1: busy in ttys100").Runs[0]
	if r.Conversation.Title != "fix the build" || r.Version != "0.180.0" || r.Activity != model.ActivityRunning || !r.ChangedAt.Equal(w.now) {
		t.Errorf("run = %+v", r)
	}
	w.pass(time.Minute)
	th.done()
	w.write(filepath.Join(w.dir, "session_index.jsonl"), fmt.Sprintf(`{"id":%q,"thread_name":"Build fix"}`+"\n", threadN(1)))
	r = w.shows("once it is done", "p100 t1: turn done in ttys100").Runs[0]
	if r.Conversation.Title != "Build fix" || r.Because != model.BecauseTurnDone || !r.ChangedAt.Equal(w.now) {
		t.Errorf("run = %+v", r)
	}
	if !w.a.Shows(threadN(1)) || w.a.Shows(threadN(7)) {
		t.Error("Shows")
	}
	if _, _, ok := w.a.Server(threadN(1)); ok {
		t.Error("a server runs a TUI's own thread")
	}
}

// The daemon's threads are runs from their first prompt, and none of what else
// it runs is, nor any other program of Codex's.
func TestObserveTheDaemons(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.shows("not prompted, so it may be a reviewer's")
	w.thread(threadN(1), w.folder("proj-1")).turn("one")
	for id, name := range map[string]string{guardianThread: "guardian", childThread: "child"} {
		w.opens(d, id)
		w.rollout(id, fixture(t, "rollouts-0.180.0/"+name+".jsonl"))
	}
	w.opens(w.run(11, "codex", "exec", "do it"), threadN(3))
	w.opens(w.run(12, "codex", "app-server"), threadN(4))
	w.run(13, "codex", "app-server", "daemon", "pid-update-loop")
	for id := 3; id <= 4; id++ {
		w.thread(threadN(id), "/elsewhere").turn("other")
	}
	theirs := w.run(14, "codex", "--no-daemon")
	theirs.uid = testUser + 1
	w.opens(theirs, threadN(5))
	w.run(15, "vim", "codex")
	w.pass(walkEvery)
	obs := w.shows("prompted", "daemon's t1: busy")
	r := obs.Runs[0]
	if r.Key != RunKey(threadN(1)) || r.PID != 0 || !r.StartedAt.Equal(at(1000)) || r.Kind != model.KindInteractive || r.Pane != (node.Pane{}) || r.Version != "0.180.1" {
		t.Errorf("run = %+v", r)
	}
	if pid, start, ok := w.a.Server(threadN(1)); pid != 10 || !start.Equal(d.start) || !ok {
		t.Errorf("server = %d %v %v", pid, start, ok)
	}
	if obs.Path != "/opt/codex" || obs.Skipped != 0 || obs.Unseen {
		t.Errorf("observation = %+v", obs)
	}
}

// The next request to the model of a thread that slept on a question says
// nothing, since the sleep may only have run out, and nor does its turn's end,
// which may leave the question open; any other's says that its turn goes on, or
// is done.
func TestARequestOfAThreadThatSlept(t *testing.T) {
	w := newWorld(t)
	w.opens(w.run(100, "codex", "--no-daemon"), threadN(1))
	th := w.thread(threadN(1), "/p").turn("one")
	says := func(when string, want [2]string) {
		t.Helper()
		for i, event := range []string{HookPreModelRequest, HookStop} {
			e, ok := w.a.Take(model.HookEvent{Harness: ID, Event: event, SessionID: threadN(1), At: w.now})
			if got := said(w.a.Interpret(e)); !ok || got != want[i] {
				t.Errorf("%s, %s: %q, %v; want %q", when, event, got, ok, want[i])
			}
		}
	}
	goesOn := [2]string{"running busy settles-asked", "turn_end needs_you turn_done turn done settles-thread"}
	nothing := [2]string{"settles-asked", "turn_end settles-thread"}
	w.shows("running", "p100 t1: busy in ttys100")
	says("running", goesOn)
	th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":"q","questions":[{"title":"Which one?"}]}}`)
	th.line("response_item", `{"type":"function_call","call_id":"s","name":"sleep","arguments":"{}"}`)
	w.shows("asleep", "p100 t1: question: Which one? in ttys100")
	says("asleep", nothing)
	w.pass(time.Minute)
	th.line("response_item", `{"type":"function_call_output","call_id":"s","output":"x"}`)
	w.shows("awake", "p100 t1: question: Which one? in ttys100")
	says("awake", nothing)
	w.pass(time.Second)
	th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":"<`+answerTag+`a</`+answerTag+`"}]}}`)
	w.shows("answered", "p100 t1: busy in ttys100")
	says("answered", goesOn)
	th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":"q2","questions":[{"title":"And now?"}]}}`).done()
	w.shows("over", "p100 t1: question: And now? in ttys100")
	says("over", goesOn)
}

// Nothing ends by one look that doesn't find it, unless Codex said that it let
// it go; and how it ended is told where it can be.
func TestObserveEndings(t *testing.T) {
	embedded := func(w *world) *fakeProc {
		p := w.run(100, "codex", "--no-daemon")
		w.opens(p, threadN(1))
		return p
	}
	daemons := func(w *world) *fakeProc {
		d := w.daemon(10)
		w.opens(d, threadN(1))
		w.thread(threadN(1), "/p").turn("one").done()
		return d
	}
	for _, tt := range []struct {
		name  string
		start func(*world) *fakeProc
		then  func(*world, *fakeProc)
		every time.Duration
		looks int // that still show it
		exit  model.Exit
	}{
		{"a TUI killed", embedded, func(w *world, p *fakeProc) { delete(w.procs, p.pid) }, time.Second, 1, ""},
		{"a TUI killed that its parent hasn't collected", embedded, func(_ *world, p *fakeProc) { p.dead = true }, time.Second, 1, ""},
		{"a TUI you quit", embedded, func(w *world, p *fakeProc) {
			w.hook(HookSessionEnd, threadN(1), "")
			delete(w.procs, p.pid)
		}, time.Second, 0, model.ExitOnPurpose},
		{"a thread let go", daemons, func(_ *world, d *fakeProc) { d.closes(threadN(1)) }, time.Second, 1, model.ExitOnPurpose},
		{"a thread that Codex said it let go", daemons, func(w *world, d *fakeProc) {
			w.hook(HookSessionEnd, threadN(1), "")
			d.closes(threadN(1))
		}, time.Second, 0, model.ExitOnPurpose},
		{"one said so while the daemon can't be looked at", daemons, func(w *world, d *fakeProc) {
			w.hook(HookSessionEnd, threadN(1), "")
			d.fails = errors.New("no")
		}, time.Second, 0, model.ExitOnPurpose},
		{"the daemon gone for good", daemons, func(w *world, d *fakeProc) { delete(w.procs, d.pid) }, 5 * time.Second, 4, model.ExitClosed},
		{"the daemon gone, and looked for seldom", daemons, func(w *world, d *fakeProc) { delete(w.procs, d.pid) }, time.Minute, 1, model.ExitClosed},
	} {
		w := newWorld(t)
		p := tt.start(w)
		if n := len(w.observe().Runs); n != 1 {
			t.Fatalf("%s: %d runs", tt.name, n)
		}
		key := w.observe().Runs[0].Key
		w.pass(time.Second)
		tt.then(w, p)
		for i := range tt.looks {
			var due time.Time // the first alone brings another
			if i == 0 {
				due = w.now.Add(agreeAfter)
			}
			if obs := w.observe(); len(obs.Runs) != 1 || len(obs.Exits) != 0 || !obs.Due.Equal(due) {
				t.Errorf("%s: look %d has %d runs, exits %v, due %s; want one, due %s", tt.name, i+1, len(obs.Runs), obs.Exits, obs.Due, due)
			}
			w.pass(tt.every)
		}
		if obs := w.observe(); len(obs.Runs) != 0 || obs.Exits[key] != tt.exit || !obs.Due.IsZero() {
			t.Errorf("%s: then %d runs, exits %v, due %s; want %q", tt.name, len(obs.Runs), obs.Exits, obs.Due, tt.exit)
		}
	}
}

// Codex runs the hook just before it lets the thread go, and a thread let go
// can be opened again.
func TestObserveASessionEndThatIsNotTheEnd(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.thread(threadN(1), "/p").turn("one").done()
	w.pass(time.Second)
	w.hook(HookSessionEnd, threadN(1), "")
	w.shows("still open", "daemon's t1: turn done")
	d.closes(threadN(1))
	w.shows("let go")
	w.pass(time.Second)
	w.opens(d, threadN(1))
	w.shows("opened again", "daemon's t1: turn done")
	d.closes(threadN(1))
	w.shows("missed once", "daemon's t1: turn done")
	d.holds = []string{threadN(1)}
	w.shows("found", "daemon's t1: turn done")
	d.closes(threadN(1))
	w.shows("missed once more", "daemon's t1: turn done")
}

// A daemon that restarts, onto a new version say, goes on with its threads:
// each is the same run, but a turn it cut off is over unless it goes on.
func TestObserveADaemonThatRestarts(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.opens(d, threadN(2))
	one, two := w.thread(threadN(1), "/a").turn("one"), w.thread(threadN(2), "/b").turn("two").done()
	both := []string{"daemon's t1: busy", "daemon's t2: turn done"}
	w.shows("before", both...)
	delete(w.procs, d.pid)
	for range 3 {
		w.pass(2 * time.Second)
		w.shows("while there is none", both...)
	}
	d = w.daemon(20)
	w.pass(2 * time.Second)
	w.shows("while the new one opens them", both...)
	w.opens(d, threadN(1))
	w.opens(d, threadN(2))
	w.shows("once it has", "daemon's t1: turn done · interrupted", "daemon's t2: turn done")
	w.pass(time.Second)
	one.turn("go on")
	obs := w.shows("gone on with", "daemon's t1: busy", "daemon's t2: turn done")
	two.turn("more")
	if len(obs.Exits) != 0 {
		t.Errorf("exits = %v", obs.Exits)
	}
	if pid, _, _ := w.a.Server(threadN(1)); pid != 20 {
		t.Errorf("server = %d", pid)
	}
}

// What can't be looked at keeps what was last known for a look, then is
// unknown, and the others are as ever.
func TestObserveWhatCantBeSeen(t *testing.T) {
	w := newWorld(t)
	d, p := w.daemon(10), w.run(100, "codex", "--no-daemon")
	w.opens(d, threadN(1))
	w.opens(p, threadN(2))
	w.thread(threadN(1), "/a").turn("one")
	w.shows("before", "daemon's t1: busy", "p100 t2: turn done in ttys100")
	w.pass(time.Second)
	d.fails = fmt.Errorf("list the open files: %w", &fs.PathError{Op: "lstat", Path: w.path(threadN(1)), Err: syscall.EIO})
	since := w.now
	w.shows("one look", "daemon's t1: busy", "p100 t2: turn done in ttys100")
	w.pass(time.Second)
	obs := w.shows("two looks", "daemon's t1: "+detailUnseen, "p100 t2: turn done in ttys100")
	i := slices.IndexFunc(obs.Runs, func(r node.Run) bool { return r.PID == 0 })
	if r := obs.Runs[i]; r.Activity != model.ActivityUnknown || !r.ChangedAt.Equal(since) {
		t.Errorf("run = %+v", r)
	}
	d.fails = nil
	w.shows("seen again", "daemon's t1: busy", "p100 t2: turn done in ttys100")

	// A rollout that can't be read, though it changed.
	w.pass(time.Second)
	w.append(w.path(threadN(1)), "{}\n")
	if err := os.Chmod(w.path(threadN(1)), 0); err != nil {
		t.Fatal(err)
	}
	w.shows("one look at the rollout", "daemon's t1: busy", "p100 t2: turn done in ttys100")
	w.pass(time.Second)
	w.shows("two", "daemon's t1: "+detailUnread, "p100 t2: turn done in ttys100")
	if err := os.Chmod(w.path(threadN(1)), 0o600); err != nil {
		t.Fatal(err)
	}
	w.shows("read again", "daemon's t1: busy", "p100 t2: turn done in ttys100")

	// One never seen is counted.
	w.run(101, "codex").fails = errors.New("no")
	if obs := w.observe(); obs.Skipped != 1 || !obs.Unseen {
		t.Errorf("skipped = %d, unseen %t", obs.Skipped, obs.Unseen)
	}
	if log := w.log.String(); strings.Contains(log, w.dir) || strings.Contains(log, threadN(1)) || !strings.Contains(log, "input/output error") {
		t.Errorf("the log names a path or a thread, or not why: %s", log)
	}
}

// A live process whose files read as those of one that is gone goes on, for as
// long as it is listed; one listed with nothing left of it has ended.
func TestObserveAProcessThatReadsAsGone(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.shows("before", "p100 t1: turn done in ttys100")
	p.fails = fmt.Errorf("pid 100: %w", platform.ErrNoProcess)
	w.pass(time.Second)
	w.shows("one look", "p100 t1: turn done in ttys100")
	for range 3 {
		w.pass(time.Minute)
		if obs := w.shows("the next", "p100 t1: "+detailUnseen+" in ttys100"); len(obs.Exits) != 0 {
			t.Errorf("exits = %v", obs.Exits)
		}
	}
	if log := w.log.String(); log != "" {
		t.Errorf("log: %s", log)
	}
	argv := w.a.cfg.ProcArgs
	w.a.cfg.ProcArgs = func(int) ([]string, error) { return nil, platform.ErrNoProcess }
	w.pass(time.Second)
	w.shows("not reaped yet", "p100 t1: "+detailUnseen+" in ttys100")
	w.shows("a look at once after", "p100 t1: "+detailUnseen+" in ttys100")
	w.pass(time.Second)
	w.shows("the second")

	w.a.cfg.ProcArgs, p.fails = argv, nil
	w.shows("back", "p100 t1: turn done in ttys100")
	p.uid++ // which leaves it out of those looked at
	w.pass(time.Second)
	w.shows("not listed", "p100 t1: turn done in ttys100")
	w.pass(time.Second)
	w.shows("nor again")
}

// A command line that reads as empty, as Linux gives that of a process that is ending
// or whose first thread has ended, is one that couldn't be read: not a copy of its
// parent's, which has none that attn read where it is a shell. A known Codex goes on
// by the one read before, and one that attn never saw is counted for as long as it
// lives. The others are seen as ever.
func TestObserveAnEmptyCommandLine(t *testing.T) {
	const known = "p100 t1: turn done in ttys100"
	for _, tt := range []struct {
		name   string
		parent int // 50 is a shell, 100 the Codex known before
	}{{"under a shell", 50}, {"under a Codex", 100}} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			empty, argv := map[int]bool{}, w.a.cfg.ProcArgs
			w.a.cfg.ProcArgs = func(pid int) ([]string, error) {
				if empty[pid] {
					return nil, nil
				}
				return argv(pid)
			}
			w.run(50, "zsh")
			private := w.run(60, "ssh-agent") // yours too, and nobody's business
			private.fails, private.exeFails = platform.ErrNotPermitted, platform.ErrNotPermitted
			p := w.run(100, "codex", "--no-daemon")
			p.parent = 50
			w.opens(p, threadN(1))
			if obs := w.shows("before", known); obs.Skipped != 0 || obs.Unseen || private.asked != 0 {
				t.Errorf("before: skipped %d, unseen %t, asked about ssh's agent %d times", obs.Skipped, obs.Unseen, private.asked)
			}

			other := w.run(200, "codex", "--no-daemon")
			other.parent, other.fails, empty[200] = tt.parent, platform.ErrNoProcess, true
			for range 3 {
				w.pass(time.Minute)
				if obs := w.shows("beside one never seen", known); obs.Skipped != 1 || !obs.Unseen || len(obs.Exits) != 0 {
					t.Errorf("beside one never seen: skipped %d, unseen %t, exits %v", obs.Skipped, obs.Unseen, obs.Exits)
				}
			}
			other.dead = true
			if obs := w.shows("once that is dead", known); obs.Skipped != 0 || obs.Unseen {
				t.Errorf("once that is dead: skipped %d, unseen %t", obs.Skipped, obs.Unseen)
			}

			p.fails, empty[100] = platform.ErrNoProcess, true
			w.pass(time.Second)
			w.shows("its own is empty, one look", known)
			for range 3 {
				w.pass(time.Minute)
				if obs := w.shows("its own is empty", "p100 t1: "+detailUnseen+" in ttys100"); len(obs.Exits) != 0 {
					t.Errorf("its own is empty: exits %v", obs.Exits)
				}
			}
			p.dead = true
			w.pass(time.Second)
			w.shows("dead, one look", "p100 t1: "+detailUnseen+" in ttys100")
			w.pass(time.Second)
			w.shows("dead, two")
		})
	}
}

// What attn can't tell of a process since it started, it says, as a run from
// before may be that one's.
func TestObserveUnseenSinceTheStart(t *testing.T) {
	no := errors.New("no")
	for _, tt := range []struct {
		name        string
		spoil, mend func(w *world, d *fakeProc)
	}{
		{"its files", func(_ *world, d *fakeProc) { d.fails = no }, func(_ *world, d *fakeProc) { d.fails = nil }},
		{"its transcript", func(w *world, _ *fakeProc) {
			if err := os.Chmod(w.path(threadN(1)), 0); err != nil {
				w.t.Fatal(err)
			}
		}, func(w *world, _ *fakeProc) {
			if err := os.Chmod(w.path(threadN(1)), 0o600); err != nil {
				w.t.Fatal(err)
			}
		}},
	} {
		w := newWorld(t)
		d := w.daemon(10)
		w.opens(d, threadN(1))
		w.thread(threadN(1), "/a").turn("one")
		tt.spoil(w, d)
		for range 3 {
			if obs := w.shows(tt.name); !obs.Unseen || obs.Skipped != 1 {
				t.Errorf("%s: unseen %t, skipped %d", tt.name, obs.Unseen, obs.Skipped)
			}
			w.pass(time.Second)
		}
		tt.mend(w, d)
		if obs := w.shows(tt.name+", seen", "daemon's t1: busy"); obs.Unseen || obs.Skipped != 0 {
			t.Errorf("%s, seen: unseen %t, skipped %d", tt.name, obs.Unseen, obs.Skipped)
		}
		// Seen once, it keeps its runs, so none is missing.
		w.pass(time.Second)
		d.fails = no
		if obs := w.observe(); obs.Unseen {
			t.Errorf("%s: unseen once it was", tt.name)
		}
	}

	w := newWorld(t)
	w.run(100, "codex")
	w.a.cfg.ProcArgs = func(int) ([]string, error) { return nil, no }
	if obs := w.observe(); !obs.Unseen || obs.Skipped != 1 {
		t.Errorf("its arguments: unseen %t, skipped %d", obs.Unseen, obs.Skipped)
	}
}

// The threads of a daemon that is gone don't end while another runs that can't
// be seen: they may be its.
func TestObserveADaemonThatRestartsUnseen(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.thread(threadN(1), "/a").turn("one")
	w.shows("before", "daemon's t1: busy")
	delete(w.procs, d.pid)
	d = w.daemon(20)
	d.fails = errors.New("no")
	w.pass(time.Second)
	w.shows("one look", "daemon's t1: busy")
	for range 3 {
		w.pass(restartWithin)
		w.shows("the next", "daemon's t1: "+detailUnseen)
	}
	d.fails = nil
	w.opens(d, threadN(1))
	w.shows("seen", "daemon's t1: turn done · interrupted")
}

// A session's version is that of the file its process runs, which a TUI's
// arguments seldom name, and which can be newer than the Codex that began the
// thread.
func TestTheVersionOfASession(t *testing.T) {
	const release = "/Users/test/.codex/packages/standalone/releases/0.180.2-aarch64-apple-darwin/bin/codex"
	for _, tt := range []struct{ name, run, exe, want string }{
		{"by its name", "codex", release, "0.180.2"},
		{"through a link", "/Users/test/.local/bin/codex", release, "0.180.2"},
		{"its file since replaced", "codex", "", "0.180.0"},
		{"by a path since replaced", release, "", "0.180.2"},
		{"a file that names none", "codex", "/opt/codex", "0.180.0"},
	} {
		w := newWorld(t)
		p := w.run(100, tt.run, "resume", threadN(1), "--no-daemon")
		p.exe = tt.exe
		w.opens(p, threadN(1))
		w.thread(threadN(1), "/a").turn("one")
		if runs := w.observe().Runs; len(runs) != 1 || runs[0].Version != tt.want {
			t.Errorf("%s: %+v, want one of version %s", tt.name, runs, tt.want)
		}
	}
}

// The file a process runs is asked for until it is read, or two looks some time
// apart agree that it is gone: one alone can be wrong of a live process.
func TestTheVersionOfASessionReadLater(t *testing.T) {
	const release = "/Users/test/.codex/packages/standalone/releases/0.180.2-aarch64-apple-darwin/bin/codex"
	for _, tt := range []struct {
		name  string
		fails error
		// apart is how far apart the looks that fail are; then the file is read.
		looks int
		apart time.Duration
		want  string
		asked int
	}{
		{"gone at one look", platform.ErrExeGone, 1, time.Second, "0.180.2", 2},
		{"gone at two at once", platform.ErrNoProcess, 2, agreeAfter / 4, "0.180.2", 3},
		{"gone at two", platform.ErrExeGone, 2, agreeAfter, "0.180.0", 2},
		{"slow, however often", looks.ErrSlow, 3, time.Minute, "0.180.2", 4},
		{"slow at some in a row", looks.ErrSlow, 7, 2 * time.Second, "0.180.2", 2},
		{"stuck at some in a row", looks.ErrStuck, 3, 2 * time.Second, "0.180.2", 4},
		{"another user's", platform.ErrNotPermitted, 1, time.Minute, "0.180.0", 1},
	} {
		w := newWorld(t)
		p := w.run(100, "codex", "--no-daemon")
		w.opens(p, threadN(1))
		w.thread(threadN(1), "/a").turn("one")
		p.exe, p.exeFails = "", tt.fails
		for range tt.looks {
			w.observe()
			w.pass(tt.apart)
		}
		p.exe, p.exeFails = release, nil
		w.observe()
		w.pass(time.Minute)
		if runs := w.observe().Runs; len(runs) != 1 || runs[0].Version != tt.want || p.asked != tt.asked {
			t.Errorf("%s: %+v, want one of version %s; asked %d times, want %d", tt.name, runs, tt.want, p.asked, tt.asked)
		}
	}
}

// Once you typed something in a thread that slept on a question, a request to
// the model says that it goes on, as any other's does, whether or not a look has
// seen it since: a look can come before its rollout has what you typed. Until it
// sleeps on one again. Its turn's end says nothing until a look has seen that.
func TestATurnYouAnsweredBetweenLooks(t *testing.T) {
	w := newWorld(t)
	w.opens(w.run(100, "codex", "--no-daemon"), threadN(1))
	th := w.thread(threadN(1), "/p").turn("one")
	says := func(when string, want ...string) {
		t.Helper()
		for i, event := range []string{HookPreModelRequest, HookStop} {
			e, _ := w.a.Take(model.HookEvent{Harness: ID, Event: event, SessionID: threadN(1), At: w.now})
			if got := said(w.a.Interpret(e)); got != want[i] {
				t.Errorf("%s, %s: %q, want %q", when, event, got, want[i])
			}
		}
	}
	goesOn := []string{"running busy settles-asked", "turn_end needs_you turn_done turn done settles-thread"}
	nothing := []string{"settles-asked", "turn_end settles-thread"}
	th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":"q","questions":[{"title":"Which one?"}]}}`)
	th.line("response_item", `{"type":"function_call","call_id":"s","name":"sleep","arguments":"{}"}`)
	w.shows("asleep", "p100 t1: question: Which one? in ttys100")
	w.pass(time.Second)
	w.hook(HookUserPromptSubmit, threadN(2), "")
	w.a.Take(model.HookEvent{Harness: ID, Event: HookUserPromptSubmit, SessionID: threadN(1), Subagent: true, Agent: threadN(3), At: w.now})
	says("another's prompt", nothing...)
	w.hook(HookUserPromptSubmit, threadN(1), "")
	says("yours", goesOn[0], nothing[1])
	w.shows("a look too early", "p100 t1: question: Which one? in ttys100")
	says("and after it", goesOn[0], nothing[1])
	w.pass(time.Second)
	th.line("response_item", `{"type":"function_call_output","call_id":"s","output":"x"}`)
	w.shows("the sleep over, what you typed not there yet", "p100 t1: question: Which one? in ttys100")
	says("and after that", goesOn[0], nothing[1])
	th.line("event_msg", `{"type":"item_completed","turn_id":"t","item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":"in a moment"}]}}`)
	th.line("response_item", `{"type":"function_call","call_id":"s2","name":"sleep","arguments":"{}"}`)
	w.shows("asleep again", "p100 t1: question: Which one? in ttys100")
	says("and so", nothing[0], goesOn[1])
}

// The end of a turn last seen with a question open says nothing, whatever it did
// since: it may leave that to you, and only its rollout tells.
func TestATurnThatMayLeaveAQuestion(t *testing.T) {
	const nothing, done = "turn_end settles-thread", "turn_end needs_you turn_done turn done settles-thread"
	ask := func(th *rollout, id string) {
		th.line("event_msg", fmt.Sprintf(`{"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":%q,"questions":[{"title":%q}]}}`, id, id+"?"))
	}
	reply := func(th *rollout, id string) {
		th.line("event_msg", fmt.Sprintf(`{"type":"item_completed","turn_id":"t","item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":%q}]}}`, replyTo(id)))
	}
	for _, tt := range []struct {
		name        string
		seen, then  func(*world, *rollout)
		shows, over string
		stop        string
	}{
		{
			"asleep on two, one answered", func(_ *world, th *rollout) {
				ask(th, "tea")
				ask(th, "milk")
				th.line("response_item", `{"type":"function_call","call_id":"s","name":"sleep","arguments":"{}"}`)
			}, func(w *world, th *rollout) {
				w.hook(HookUserPromptSubmit, threadN(1), "")
				reply(th, "milk")
			}, "question: milk?", "question: tea?", nothing,
		},
		{"working on after it asked", func(_ *world, th *rollout) { ask(th, "tea") }, func(*world, *rollout) {}, "busy", "question: tea?", nothing},
		{"its question answered", func(_ *world, th *rollout) {
			ask(th, "tea")
			reply(th, "tea")
		}, func(*world, *rollout) {}, "busy", "turn done", done},
	} {
		w := newWorld(t)
		w.opens(w.run(100, "codex", "--no-daemon"), threadN(1))
		th := w.thread(threadN(1), "/p").turn("one")
		tt.seen(w, th)
		w.shows(tt.name, "p100 t1: "+tt.shows+" in ttys100")
		w.pass(time.Second)
		tt.then(w, th)
		th.done()
		e, _ := w.a.Take(model.HookEvent{Harness: ID, Event: HookStop, SessionID: threadN(1), At: w.now})
		if got := said(w.a.Interpret(e)); got != tt.stop {
			t.Errorf("%s: its end says %q, want %q", tt.name, got, tt.stop)
		}
		w.shows(tt.name+", over", "p100 t1: "+tt.over+" in ttys100")
	}
}

// hangLimit is how long a call has to answer in the tests of those that never do.
// Each of those costs a test this long, but healthy ones beside them go by it too:
// on a loaded machine one can take more than 20 ms, and it isn't asked again soon.
const hangLimit = 250 * time.Millisecond

// answered waits until the last call about what, given up on, has answered.
func answered(t *testing.T, l *looks.Looks, what string) {
	t.Helper()
	for {
		_, err := looks.Do(t.Context(), l, what, func() (struct{}, error) { return struct{}{}, nil })
		if !errors.Is(err, looks.ErrStuck) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// A process that hangs costs one look a moment, and is asked about once.
func TestObserveAProcessThatHangs(t *testing.T) {
	w := newWorld(t)
	w.a.each = looks.New(nil, hangLimit, maxStuck)
	d, p := w.daemon(10), w.run(100, "codex", "--no-daemon")
	w.opens(d, threadN(1))
	w.opens(p, threadN(2))
	w.thread(threadN(1), "/a").turn("one")
	w.shows("before", "daemon's t1: busy", "p100 t2: turn done in ttys100")
	hangs := make(chan struct{})
	d.hangs = hangs
	w.pass(time.Second)
	w.shows("one look", "daemon's t1: busy", "p100 t2: turn done in ttys100")
	w.pass(time.Second)
	w.shows("two", "daemon's t1: "+detailUnseen, "p100 t2: turn done in ttys100")
	close(hangs)
	answered(t, w.a.each, node.ProcessKey(d.pid, d.start))
	d.hangs = nil
	w.shows("once it answers", "daemon's t1: busy", "p100 t2: turn done in ttys100")
}

// However many calls there are to make about a process, one that hangs holds up
// one of them, so that some that hang leave the others seen.
func TestObserveBesideProcessesThatHang(t *testing.T) {
	w := newWorld(t)
	w.a.each, w.a.about = looks.New(nil, hangLimit, maxStuck), looks.New(nil, hangLimit, maxStuck)
	exe := w.a.cfg.ProcExe
	var asked atomic.Int32
	w.a.cfg.ProcExe = func(pid int) (string, error) {
		if pid != 200 {
			asked.Add(1)
		}
		return exe(pid)
	}
	hangs := make(chan struct{})
	defer close(hangs)
	for pid := range maxStuck - 1 {
		w.run(100+pid, "codex", "--no-daemon").hangs = hangs
	}
	w.opens(w.run(200, "codex", "--no-daemon"), threadN(1))
	for range 4 {
		w.shows("beside them", "p200 t1: turn done in ttys200")
		w.pass(time.Second)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("asked %d times which file one runs that hadn't said what it holds", n)
	}
}

// A process that doesn't say which file it runs, or in which folder, still says
// which threads it holds.
func TestObserveAProcessWhoseFileHangs(t *testing.T) {
	w := newWorld(t)
	w.a.about = looks.New(nil, hangLimit, maxStuck)
	p := w.run(100, "codex", "--no-daemon")
	p.aboutHangs = make(chan struct{})
	defer close(p.aboutHangs)
	w.opens(p, threadN(1))
	th := w.thread(threadN(1), "/a").turn("one")
	for range 3 {
		w.shows("its file hanging", "p100 t1: busy in ttys100")
		w.pass(time.Second)
	}
	th.done()
	w.shows("its turn over", "p100 t1: turn done in ttys100")
}

// However many processes answer too late which file they run, a look waits for
// one, and none is asked again soon, the look that waited for it having failed
// or not.
func TestObserveProcessesThatAnswerLate(t *testing.T) {
	const processes = 6
	w := newWorld(t)
	want := make([]string, 0, processes)
	for i := range processes {
		p := w.run(100+i, "codex", "--no-daemon")
		p.exeFails = looks.ErrSlow
		w.opens(p, threadN(1+i))
		want = append(want, fmt.Sprintf("p%d t%d: turn done in ttys%d", 100+i, 1+i, 100+i))
	}
	asked := func(when string, want int) {
		t.Helper()
		n := 0
		for _, p := range w.procs {
			n += p.asked
		}
		if n != want {
			t.Errorf("%s: %d files asked for, want %d", when, n, want)
		}
	}
	sessions := filepath.Join(w.dir, "sessions")
	if err := os.Chmod(sessions, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sessions, 0o700) })
	if _, err := w.a.Observe(t.Context()); err == nil {
		t.Fatal("a look at a home that can't be read didn't fail")
	}
	asked("a look that failed", 1)
	if err := os.Chmod(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range processes - 1 {
		w.pass(time.Second)
		w.shows("each late", want...)
		asked("each late", i+2)
	}
	w.pass(time.Second)
	w.shows("all left alone", want...)
	asked("all left alone", processes)
	w.pass(askLateAgain)
	w.shows("a while later", want...)
	asked("a while later", processes+1)
}

// Processes that always answer late are asked once the others have been, each in
// its turn, however seldom looks come: they keep nothing else from being told.
func TestObserveBesideProcessesThatAreAlwaysLate(t *testing.T) {
	w := newWorld(t)
	list := w.a.cfg.Processes
	w.a.cfg.Processes = func() ([]platform.Proc, error) {
		all, err := list()
		slices.SortFunc(all, func(p, q platform.Proc) int { return p.PID - q.PID })
		return all, err
	}
	late := []*fakeProc{w.run(100, "codex", "--no-daemon"), w.run(101, "codex", "--no-daemon")}
	for i, p := range late {
		p.exeFails, p.dir = looks.ErrSlow, w.folder(fmt.Sprintf("late-%d", i))
		w.opens(p, threadN(2+i))
	}
	p := w.run(200, "codex", "--no-daemon")
	p.exe = "/Users/test/.codex/packages/standalone/releases/0.180.2-aarch64-apple-darwin/codex"
	w.opens(p, threadN(1))
	w.pass(time.Second)
	w.thread(threadN(1), "/p").turn("one").runs("a", "make").returned("a").done()
	w.begins(201, p, "make")
	const apart = askLateAgain + 50*time.Millisecond
	var obs harness.Observation
	for range 8 {
		obs = w.observe()
		w.pass(apart)
	}
	folders := map[string]bool{}
	for _, r := range obs.Runs {
		folders[r.Cwd] = true
		if r.Conversation.SessionID == threadN(1) && (r.Version != "0.180.2" || r.Work.Shells != 1) {
			t.Errorf("beside them: version %q, %d commands", r.Version, r.Work.Shells)
		}
	}
	for _, p := range late {
		if !folders[p.dir] {
			t.Errorf("%d: its folder was never told", p.pid)
		}
	}
	if a, b := late[0].asked, late[1].asked; a+b != 8 || a != b {
		t.Errorf("asked %d and %d times in 8 looks, want one of them at each", a, b)
	}
	if len(w.a.late) != len(late) {
		t.Errorf("late: %v", w.a.late)
	}
	delete(w.procs, late[0].pid)
	for range 2 {
		w.observe()
		w.pass(apart)
	}
	if len(w.a.late) != 1 {
		t.Errorf("late once one has ended: %v", w.a.late)
	}
}

// A look at Codex that takes too long, or can't be made, is a failure, and
// what it finds in the end counts for nothing.
func TestObserveFails(t *testing.T) {
	w := newWorld(t)
	w.opens(w.run(100, "codex", "--no-daemon"), threadN(1))
	w.shows("before", "p100 t1: turn done in ttys100")
	w.a.whole = looks.New(nil, hangLimit, 1)
	list, hangs := w.a.cfg.Processes, make(chan struct{})
	w.a.cfg.Processes = func() ([]platform.Proc, error) { <-hangs; return nil, nil }
	for _, want := range []error{looks.ErrSlow, looks.ErrStuck} {
		if _, err := w.a.Observe(t.Context()); !errors.Is(err, want) {
			t.Errorf("err = %v, want %v", err, want)
		}
	}
	close(hangs)
	answered(t, w.a.whole, "codex")
	w.a.whole = looks.New(nil, observeLimit, 1)
	w.a.cfg.Processes = list
	w.shows("after", "p100 t1: turn done in ttys100")

	no := errors.New("no")
	w.a.cfg.Processes = func() ([]platform.Proc, error) { return nil, no }
	if _, err := w.a.Observe(t.Context()); !errors.Is(err, no) {
		t.Errorf("err = %v", err)
	}
	w.a.cfg.Processes = list
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.a.Observe(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if err := os.Chmod(filepath.Join(w.dir, "sessions"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(w.dir, "sessions"), 0o700) })
	w.pass(walkEvery)
	if _, err := w.a.Observe(t.Context()); err == nil || strings.Contains(err.Error(), w.dir) {
		t.Errorf("err = %v", err)
	}
}

// After a /new the TUI runs the thread you left a while longer. It is taken
// for that one until the new one is prompted, or the old one let go.
func TestObserveANewThreadInATUI(t *testing.T) {
	open := func(t *testing.T) (*world, *fakeProc) {
		w := newWorld(t)
		p := w.run(100, "codex", "--no-daemon")
		w.opens(p, threadN(1))
		w.thread(threadN(1), p.dir).turn("one").done()
		w.shows("one", "p100 t1: turn done in ttys100")
		w.pass(time.Minute)
		w.opens(p, threadN(2))
		w.shows("a /new", "p100 t1: turn done in ttys100")
		return w, p
	}
	w, p := open(t)
	w.pass(time.Second)
	w.thread(threadN(2), p.dir).turn("two")
	w.hook(HookUserPromptSubmit, threadN(2), "")
	w.shows("prompted", "p100 t2: busy in ttys100")
	w.hook(HookSessionEnd, threadN(1), "")
	p.closes(threadN(1))
	w.shows("the old one let go", "p100 t2: busy in ttys100")

	w, p = open(t)
	p.closes(threadN(1))
	w.shows("let go unprompted", "p100 t2: turn done in ttys100")
	p.closes(threadN(2))
	for range 3 {
		w.shows("a TUI holding nothing", "p100 t2: turn done in ttys100")
	}

	w = newWorld(t)
	p = w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Minute)
	w.opens(p, threadN(2))
	if obs := w.shows("first seen with two"); obs.Skipped != 1 {
		t.Errorf("skipped = %d", obs.Skipped)
	}
}

// A prompt's hook has the next look find the thread's new rollout, also where the look
// that comes first fails.
func TestObserveAFirstPromptsHook(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.shows("before its first prompt", "p100 t1: turn done in ttys100")
	w.pass(time.Second)
	w.thread(threadN(1), p.dir).turn("one")
	w.hook(HookUserPromptSubmit, threadN(1), "")
	sessions := filepath.Join(w.dir, "sessions")
	if err := os.Chmod(sessions, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := w.a.Observe(t.Context()); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("looked without the rollouts: %v", err)
	}
	if err := os.Chmod(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	w.pass(time.Second)
	w.shows("in its first turn", "p100 t1: busy in ttys100")
}

// The threads of Codex's reviewers have no rollout until they are asked something. That is
// no reason to list the rollouts at every look, which takes a while in a home with many.
func TestObserveListsNoneForAReviewer(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	w.thread(threadN(1), p.dir).turn("one").done()
	w.pass(time.Second)
	w.opens(p, threadN(11))
	w.shows("met, and the rollouts listed", "p100 t1: turn done in ttys100")
	sessions := filepath.Join(w.dir, "sessions")
	if err := os.Chmod(sessions, 0); err != nil { // which listing them would find
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sessions, 0o700) })
	for w.pass(time.Second); w.now.Before(at(1001).Add(walkEvery)); w.pass(time.Second) {
		if _, err := w.a.look(t.Context(), w.a.seen, w.a.told); errors.Is(err, fs.ErrPermission) {
			t.Errorf("listed at %v: %v", w.now, err)
		}
	}
}

// A thread resumed goes on as it was, whatever ran it before.
func TestObserveAThreadOpenedAgain(t *testing.T) {
	w := newWorld(t)
	th := w.thread(threadN(1), w.folder("proj-1")).turn("one")
	w.pass(time.Hour)
	p := w.run(100, "codex", "resume", threadN(1), "--no-daemon")
	w.opens(p, threadN(1))
	w.pass(time.Second)
	r := w.shows("its last turn died with its process", "p100 t1: turn done · interrupted in ttys100").Runs[0]
	if !r.ChangedAt.Equal(at(1000)) {
		t.Errorf("changed at %v", r.ChangedAt)
	}
	th.turn("two")
	w.shows("prompted", "p100 t1: busy in ttys100")

	// The same thread, on the daemon next: one run at a time.
	w.pass(time.Second)
	th.done()
	delete(w.procs, p.pid)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.shows("moved to the daemon", "daemon's t1: turn done")

	// One forked and never prompted waits for you.
	w.rollout(threadN(2), begin(threadN(2), "").String())
	w.opens(d, threadN(2))
	w.shows("forked", "daemon's t1: turn done", "daemon's t2: turn done")
}

// A subagent's request ends with its turn, which only its rollout says when
// the turn was cut short.
func TestObserveASubagentStopped(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.thread(threadN(1), "/p").turn("one")
	w.opens(d, threadN(2))
	child := &rollout{w: w, id: threadN(2)}
	w.rollout(threadN(2), "")
	child.line("session_meta", fmt.Sprintf(`{"id":%q,"session_id":%q,"parent_thread_id":%q,"timestamp":"2026-01-02T13:00:00Z","cwd":"/p","cli_version":"0.180.0","source":{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":1}}},"history_mode":"paginated"}`,
		threadN(2), threadN(1), threadN(1), threadN(1)))
	child.turn("sub")
	w.shows("a subagent is no run", "daemon's t1: busy")
	w.pass(time.Second)
	w.hook(HookPermissionRequest, threadN(1), threadN(2))
	if obs := w.observe(); len(obs.Stopped) != 0 {
		t.Errorf("stopped = %v while it waits", obs.Stopped)
	}
	w.pass(time.Second)
	child.aborted()
	if obs := w.observe(); !obs.Stopped[threadN(2)].Equal(w.now) {
		t.Errorf("stopped = %v", obs.Stopped)
	}
	if obs := w.observe(); len(obs.Stopped) != 0 {
		t.Errorf("stopped = %v once told", obs.Stopped)
	}
	w.pass(time.Second)
	child.turn("again")
	w.hook(HookPermissionRequest, threadN(1), threadN(2))
	w.observe()
	w.hook(HookSubagentStop, threadN(1), threadN(2))
	child.done()
	if obs := w.observe(); len(obs.Stopped) != 0 {
		t.Errorf("stopped = %v though a hook said so", obs.Stopped)
	}
}

// Between its fork and what it goes on to run, a child looks like its parent.
func TestObserveAForkOfATUI(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex")
	w.opens(p, threadN(1))
	child := w.run(101, "codex")
	child.parent, child.holds = 100, p.holds
	w.shows("the fork", "p100 t1: turn done in ttys100")
	child.argv, child.holds = []string{"codex", "app-server", "--managed-daemon"}, nil
	w.opens(child, threadN(2))
	w.thread(threadN(2), "/p").turn("two")
	w.shows("a daemon now", "daemon's t2: busy", "p100 t1: turn done in ttys100")
}

// A rollout is read again only once it changed.
func TestObserveReadsWhatChanged(t *testing.T) {
	w := newWorld(t)
	d := w.daemon(10)
	w.opens(d, threadN(1))
	w.thread(threadN(1), "/p").turn("one")
	w.shows("read", "daemon's t1: busy")
	if err := os.Chmod(w.path(threadN(1)), 0); err != nil { // which opening it would find
		t.Fatal(err)
	}
	for range 3 {
		w.pass(walkEvery)
		w.shows("not read again", "daemon's t1: busy")
	}
}
