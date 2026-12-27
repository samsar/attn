package codex

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/looks"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/terminal/locate"
)

// The terminal of a daemon's thread is named where one TUI alone can show it.
func TestPlace(t *testing.T) {
	const id1, id2, id3 = "01b00000-0000-7000-9000-000000000001", "01b00000-0000-7000-9000-000000000002", "01b00000-0000-7000-9000-000000000003"
	// opens has thread n opened now, and prompted in folder unless that is "".
	opens := func(w *world, n int, folder string) *rollout {
		w.opens(w.procs[10], threadN(n))
		if folder == "" {
			return nil
		}
		return w.thread(threadN(n), w.folder(folder)).turn("go").done()
	}
	tuiIn := func(w *world, pid int, folder string, args ...string) *fakeProc {
		p := w.run(pid, append([]string{"codex"}, args...)...)
		p.dir = w.folder(folder)
		return p
	}
	const one, two, three = "daemon's t1: turn done", "daemon's t2: turn done", "daemon's t3: turn done"
	for _, tt := range []struct {
		name string
		do   func(w *world)
		want []string
	}{
		{"a TUI and its thread", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
		}, []string{one + " in ttys100"}},
		{"two, each in a folder", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "b")
			opens(w, 2, "b")
		}, []string{one + " in ttys100", two + " in ttys101"}},
		{"told its folder", func(w *world) {
			tuiIn(w, 100, "a", "-C", "../b")
			opens(w, 1, "b")
		}, []string{one + " in ttys100"}},
		{"two TUIs in one folder", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "a")
			opens(w, 2, "a")
		}, []string{one, two}},
		{"two TUIs in one folder, one thread", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "a")
		}, []string{one}},
		{"a TUI whose folder isn't known", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			tuiIn(w, 101, "a").dir = ""
		}, []string{one}},
		{"another folder", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "b")
		}, []string{one}},
		{"a thread open before the TUI", func(w *world) {
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 100, "a")
		}, []string{one}},
		{"and prompted since", func(w *world) {
			th := opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 100, "a")
			th.turn("more").done()
		}, []string{one + " in ttys100"}},
		{"and beside the TUI's own first", func(w *world) {
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 100, "a")
			opens(w, 2, "")
		}, []string{one}},
		{"after a /new, not prompted", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			opens(w, 2, "")
		}, []string{one}},
		{"after a /new, prompted", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			opens(w, 2, "a")
		}, []string{one, two}},
		{"after a /new, the old one let go", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			opens(w, 2, "a")
			w.procs[10].closes(threadN(1))
		}, []string{two + " in ttys100"}},
		{"a /new in another folder, and prompted here since", func(w *world) {
			tuiIn(w, 100, "a")
			th := opens(w, 1, "a")
			w.pass(time.Minute)
			opens(w, 2, "")
			w.pass(time.Second)
			th.turn("more").done()
		}, []string{one + " in ttys100"}},
		{"another TUI only just opened", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "b")
			opens(w, 2, "")
		}, []string{one + " in ttys100"}},
		{"two TUIs in one folder, each told which to resume", func(w *world) {
			tuiIn(w, 100, "a", "resume", id1)
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "a", "resume", id2)
			opens(w, 2, "a")
		}, []string{one + " in ttys100", two + " in ttys101"}},
		{"told which to resume, then another begun there", func(w *world) {
			tuiIn(w, 100, "a", "resume", id1)
			opens(w, 1, "a")
			w.pass(time.Minute)
			opens(w, 3, "a")
		}, []string{one, three}},
		{"told which to resume, in a folder of its own", func(w *world) {
			tuiIn(w, 100, "b", "resume", id1)
			opens(w, 1, "a")
		}, []string{one + " in ttys100"}},
		{"told to resume one that isn't there", func(w *world) {
			tuiIn(w, 100, "a", "resume", id3)
			opens(w, 1, "a")
		}, []string{one + " in ttys100"}},
		{"told to resume one of an idle TUI's folder", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 2, "")
			w.pass(time.Minute)
			tuiIn(w, 101, "b", "resume", id1)
			opens(w, 1, "a")
		}, []string{one + " in ttys101"}},
		{"and begun before the idle one", func(w *world) {
			tuiIn(w, 101, "b", "resume", id1)
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 100, "a")
			opens(w, 2, "")
		}, []string{one + " in ttys101"}},
		{"told to resume one, the TUI in its folder showing none", func(w *world) {
			tuiIn(w, 100, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "b", "resume", id1)
			opens(w, 1, "a")
		}, []string{one + " in ttys101"}},
		{"one picked of an idle TUI's folder", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 2, "")
			w.pass(time.Minute)
			tuiIn(w, 101, "b", "resume", "--all")
			opens(w, 1, "a")
		}, []string{one}},
		{"and begun before the idle one", func(w *world) {
			tuiIn(w, 101, "b", "resume", "--all")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 100, "a")
			opens(w, 2, "")
		}, []string{one}},
		{"one picked, the TUI in its folder showing none", func(w *world) {
			tuiIn(w, 100, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "b", "resume", "--all")
			opens(w, 1, "a").turn("more").done()
		}, []string{one}},
		{"one that could show any, begun since", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			w.pass(time.Minute)
			tuiIn(w, 101, "b", "agents")
		}, []string{one + " in ttys100"}},
		{"one picked, no other TUI there", func(w *world) {
			tuiIn(w, 100, "a", "resume")
			opens(w, 1, "a")
		}, []string{one + " in ttys100"}},
		{"two begun at once, one of them idle", func(w *world) {
			tuiIn(w, 100, "a")
			tuiIn(w, 101, "b")
			opens(w, 2, "")
			opens(w, 1, "b")
		}, []string{one + " in ttys101"}},
		{"an idle TUI, and the thread of one closed 15 s before", func(w *world) {
			tuiIn(w, 101, "a")
			opens(w, 2, "")
			w.pass(10 * time.Second)
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			delete(w.procs, 100)
			w.pass(15 * time.Second)
		}, []string{one}},
		{"and that thread opened before the idle one's", func(w *world) {
			tuiIn(w, 100, "a")
			tuiIn(w, 101, "a")
			th := opens(w, 1, "a")
			w.pass(12 * time.Second)
			opens(w, 2, "")
			w.pass(time.Second)
			th.turn("more").done()
			delete(w.procs, 100)
			w.pass(15 * time.Second)
		}, []string{one}},
		{"one that runs its own, beside", func(w *world) {
			tuiIn(w, 100, "a")
			opens(w, 1, "a")
			tuiIn(w, 101, "a", "--no-daemon")
		}, []string{one + " in ttys100"}},
		{"one of another server, or another home", func(w *world) {
			tuiIn(w, 100, "a", "--remote", "ws://x")
			tuiIn(w, 101, "a").env = []string{"CODEX_HOME=" + w.folder("home")}
			tuiIn(w, 102, "a").env = []string{"HOME=" + w.folder("me")}
			opens(w, 1, "a")
		}, []string{one}},
	} {
		w := newWorld(t)
		w.daemon(10)
		tt.do(w)
		w.shows(tt.name, tt.want...)
	}
}

// A thread that another TUI may have shown until it closed isn't taken for the
// one left's, until it is prompted again or a TUI is told to resume it.
func TestPlaceOnceATUIHasGone(t *testing.T) {
	begin := func(args ...string) (*world, *rollout) {
		w := newWorld(t)
		d := w.daemon(10)
		a := w.folder("a")
		w.run(100, append([]string{"codex"}, args...)...).dir = a
		w.opens(d, threadN(1))
		th := w.thread(threadN(1), a).turn("one").done()
		w.pass(time.Minute)
		w.run(101, "codex").dir = a
		w.opens(d, threadN(2))
		w.thread(threadN(2), a).turn("two").done()
		w.shows("two TUIs", "daemon's t1: turn done", "daemon's t2: turn done")
		w.pass(time.Minute)
		w.opens(d, threadN(3)) // a /new in the second
		d.closes(threadN(2))
		w.hook(HookSessionEnd, threadN(2), "")
		w.pass(time.Second)
		th.turn("more").done() // in the first
		w.shows("a /new", "daemon's t1: turn done")
		delete(w.procs, 100)
		for range 3 {
			w.pass(time.Second)
			w.shows("the first closed", "daemon's t1: turn done")
		}
		return w, th
	}
	w, th := begin()
	th.turn("again").done()
	w.shows("prompted again", "daemon's t1: turn done in ttys101")

	w, _ = begin("agents")
	w.run(102, "codex", "resume", threadN(1)).dir = w.folder("b")
	w.shows("resumed", "daemon's t1: turn done in ttys102")
}

// A thread placed has its TUI's terminal, and the tab that TUI's own
// environment names where its terminal is one that names tabs.
func TestPlaceNamesTheTab(t *testing.T) {
	const tab = "11111111-2222-3333-4444-555555555555"
	w := newWorld(t)
	d, p := w.daemon(10), w.run(100, "codex")
	p.env = []string{"HOME=/nobody", "CODEX_HOME=" + w.dir, "ITERM_SESSION_ID=w0t0p0:" + tab}
	p.place = locate.Place{TTY: "/dev/ttys100", App: model.TerminalITerm2}
	w.opens(d, threadN(1))
	w.thread(threadN(1), p.dir).turn("one")
	r := w.shows("placed", "daemon's t1: busy in ttys100").Runs[0]
	if want := (node.Pane{Key: node.ProcessKey(100, p.start), PID: 100, StartedAt: p.start, Screen: true}); r.Pane != want || r.PID != 0 {
		t.Errorf("pane = %+v", r.Pane)
	}
	if r.TerminalID != tab || r.Terminal != model.TerminalITerm2 {
		t.Errorf("terminal %q, tab %q", r.Terminal, r.TerminalID)
	}

	w = newWorld(t)
	p = w.run(100, "codex", "--no-daemon")
	p.env = []string{"CODEX_HOME=" + w.dir, "ITERM_SESSION_ID=w0t0p0:" + tab} // inherited: it runs in Ghostty
	w.opens(p, threadN(1))
	if r := w.observe().Runs[0]; r.TerminalID != "" || r.TTY == "" {
		t.Errorf("tab %q, tty %q", r.TerminalID, r.TTY)
	}
}

// A place or folder that can't be read is looked for again.
func TestPlaceReadAgain(t *testing.T) {
	w := newWorld(t)
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	locates, folders := w.a.cfg.Locate, w.a.cfg.ProcDir
	w.a.cfg.Locate = func(int) (locate.Place, error) { return locate.Place{}, errors.New("no") }
	w.a.cfg.ProcDir = func(int) (string, error) { return "", platform.ErrNotPermitted }
	if r := w.shows("neither", "p100 t1: turn done").Runs[0]; r.Cwd != "" {
		t.Errorf("cwd = %q", r.Cwd)
	}
	w.a.cfg.Locate, w.a.cfg.ProcDir = locates, folders
	if r := w.shows("both", "p100 t1: turn done in ttys100").Runs[0]; r.Cwd != p.dir {
		t.Errorf("cwd = %q", r.Cwd)
	}
}

// links has w's folders asked about for hangLimit at most. link makes one to a
// folder, and stalls has asking about it hang.
func (w *world) links() (link func(name, to string) string, stalls func(path string)) {
	w.a.dirs = looks.New(nil, hangLimit, maxStuck)
	var stalled sync.Map
	hangs := make(chan struct{})
	w.t.Cleanup(func() { close(hangs) })
	w.a.cfg.Stat = func(path string) (fs.FileInfo, error) {
		if _, ok := stalled.Load(path); ok {
			<-hangs
		}
		return os.Stat(path)
	}
	link = func(name, to string) string {
		w.t.Helper()
		path := filepath.Join(w.dir, name)
		if err := os.Symlink(to, path); err != nil {
			w.t.Fatal(err)
		}
		return path
	}
	return link, func(path string) { stalled.Store(path, true) }
}

// A folder whose volume is stalled holds up no look, and is as it was last
// known. One never seen could be any other, so no terminal is named by it.
func TestPlaceInAFolderThatHangs(t *testing.T) {
	w := newWorld(t)
	link, stalls := w.links()
	w.daemon(10)
	w.run(100, "codex").dir = w.folder("a")
	w.opens(w.procs[10], threadN(1))
	w.thread(threadN(1), link("to-a", w.folder("a"))).turn("go").done()
	w.shows("by a link", "daemon's t1: turn done in ttys100")
	stalls(filepath.Join(w.dir, "to-a"))
	for range 3 {
		w.pass(time.Second)
		w.shows("the link stalled", "daemon's t1: turn done in ttys100")
	}

	other := link("to-b", w.folder("b"))
	stalls(other)
	w.run(101, "codex").dir = w.folder("b")
	w.opens(w.procs[10], threadN(2))
	w.thread(threadN(2), other).turn("go").done()
	for range 3 {
		w.pass(time.Second)
		w.shows("another, stalled from the start", "daemon's t1: turn done", "daemon's t2: turn done")
	}
}

// A TUI that answers too late which folder it works in is left alone a while.
func TestPlaceOfATUIThatAnswersLate(t *testing.T) {
	w := newWorld(t)
	w.daemon(10)
	w.run(100, "codex")
	w.opens(w.procs[10], threadN(1))
	w.thread(threadN(1), w.folder("proj-1")).turn("go").done()
	asked, fails := 0, looks.ErrSlow
	w.a.cfg.ProcDir = func(int) (string, error) {
		if asked++; fails != nil {
			return "", fails
		}
		return w.folder("proj-1"), nil
	}
	for range 7 {
		w.shows("too late", "daemon's t1: turn done")
		w.pass(2 * time.Second)
	}
	if asked != 1 {
		t.Errorf("asked %d times in 14 s, want once", asked)
	}
	fails = nil
	w.pass(askLateAgain)
	w.shows("in time", "daemon's t1: turn done in ttys100")
}

// A TUI whose home may be this one, and doesn't answer, is one that can't be
// seen; one of another home is none of attn's.
func TestATUIWhoseHomeDoesntAnswer(t *testing.T) {
	w := newWorld(t)
	link, stalls := w.links()
	p := w.run(100, "codex", "--no-daemon")
	w.opens(p, threadN(1))
	p.env = []string{homeEnv + "=" + link("other", w.folder("other"))}
	if obs := w.shows("another home's"); obs.Unseen || obs.Skipped != 0 {
		t.Errorf("another home's: %+v", obs)
	}
	home := link("home", w.dir)
	stalls(home)
	p.env = []string{homeEnv + "=" + home}
	for range 2 {
		if obs := w.shows("no answer"); !obs.Unseen || obs.Skipped != 1 {
			t.Errorf("no answer: %+v", obs)
		}
	}
	p.env = []string{homeEnv + "=" + link("home-2", w.dir)}
	w.shows("this home's", "p100 t1: turn done in ttys100")
}

// Another TUI whose folder doesn't answer could be in the same one, so no
// terminal is named beside it, nor, once it has gone, before the next prompt.
func TestPlaceBesideAFolderThatHangs(t *testing.T) {
	w := newWorld(t)
	link, stalls := w.links()
	other := link("to-a", w.folder("a"))
	stalls(other)
	w.daemon(10)
	w.run(100, "codex").dir = w.folder("a")
	w.run(101, "codex", "-C", other)
	w.opens(w.procs[10], threadN(1))
	th := w.thread(threadN(1), w.folder("a")).turn("go").done()
	for range 2 {
		w.shows("beside it", "daemon's t1: turn done")
		w.pass(time.Second)
	}
	delete(w.procs, 101)
	for range 2 {
		w.shows("once it has gone", "daemon's t1: turn done")
		w.pass(time.Second)
	}
	th.turn("on").done()
	w.shows("prompted again", "daemon's t1: turn done in ttys100")
}

func TestRetainedThreadAfterTabExit(t *testing.T) {
	w := newWorld(t)
	d, p := w.daemon(10), w.run(100, "codex")
	w.opens(d, threadN(1))
	th := w.thread(threadN(1), p.dir).turn("one")
	key := w.shows("placed", "daemon's t1: busy in ttys100").Runs[0].Key
	delete(w.procs, 100)
	w.pass(time.Second)
	w.shows("tab closed", "daemon's t1: busy")
	w.pass(time.Second)
	w.shows("turn still working", "daemon's t1: busy")
	th.done()
	w.pass(time.Second)
	if obs := w.observe(); len(obs.Runs) != 0 || obs.Exits[key] != model.ExitOnPurpose {
		t.Fatalf("retained: %+v", obs)
	}
	w.pass(time.Second)
	th.turn("again")
	w.shows("new work", "daemon's t1: busy")
}

func TestRetainedThreadWithAnotherPossibleTab(t *testing.T) {
	w := newWorld(t)
	d, p := w.daemon(10), w.run(100, "codex")
	w.opens(d, threadN(1))
	w.thread(threadN(1), p.dir).turn("one").done()
	w.shows("placed", "daemon's t1: turn done in ttys100")
	delete(w.procs, 100)
	w.pass(time.Second)
	w.shows("first look", "daemon's t1: turn done")
	w.run(101, "codex").dir = p.dir
	w.pass(time.Second)
	if obs := w.observe(); len(obs.Runs) != 1 || len(obs.Exits) != 0 {
		t.Fatalf("another tab: %+v", obs)
	}
}
