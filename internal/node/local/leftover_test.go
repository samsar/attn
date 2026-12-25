package local

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// quitter is a harness whose runs quit on ctrl+c, and whose session servedBy
// runs in process server.
type quitter struct {
	*fakeObserver
	server tree
	// hears is told what attn ends, where set.
	hears func(pids ...int)
}

const servedBy = "s-served"

func (quitter) Quits() {}

func (q quitter) Ends(pids ...int) {
	if q.hears != nil {
		q.hears(pids...)
	}
}

func (q quitter) Server(session string) (int, time.Time, bool) {
	return q.server.pid, q.server.start, session == servedBy && q.server.pid != 0
}

// hungRun is a node that hosts one run, r-1, whose program takes no ctrl+c and,
// once hung up, exits a moment later, leaving what it began to process 1.
type hungRun struct {
	n     *Node
	rt    *fakeRuntime
	procs *fakeProcesses
	logs  *syncBuffer
	hears *atomic.Pointer[func(pids ...int)] // as tells set it
}

// hungProgram is the pid of its program, and hungBegan when that and most of the
// rest began.
const hungProgram = 41

var hungBegan = time.UnixMicro(1_700_000_000_000_000)

func startHungRun(t *testing.T, file string, procs *fakeProcesses, runs ...node.Run) hungRun {
	t.Helper()
	f := hungRun{rt: &fakeRuntime{quits: map[string]int{"r-1": 0}}, procs: procs, logs: &syncBuffer{}, hears: &atomic.Pointer[func(pids ...int)]{}}
	procs.procs = append(procs.procs,
		platform.Proc{PID: fakeServer.PID, PPID: 1, Start: fakeServer.Started},
		platform.Proc{PID: hungProgram, PPID: fakeServer.PID, Start: hungBegan})
	f.rt.host(tmux.Session{ID: "r-1", PID: hungProgram})
	f.rt.hungUp = func() {
		go func() {
			time.Sleep(10 * time.Millisecond)
			procs.leave(hungProgram)
		}()
	}
	obs := &fakeObserver{runs: append(runs, inTmux(node.ProcessKey(hungProgram, hungBegan), hungProgram))}
	// Codex's own reading of its server's start is a little off the node's.
	f.n = New(harness.NewRegistry(quitter{obs, tree{pid: 64, start: hungBegan.Add(10 * time.Millisecond)}, f.told}),
		Options{Runtime: f.rt, Processes: procs, Hangups: file, Shares: func(argv []string) bool { return slices.Contains(argv, "--shared") },
			Log: slog.New(slog.NewJSONHandler(f.logs, nil))})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = f.n.Run(ctx) // it ends with ctx
	}()
	t.Cleanup(func() { cancel(); <-done })
	synctest.Wait()
	return f
}

// tells has hears told of what attn ends, as the run's harness.
func (f hungRun) tells(hears func(pids ...int)) { f.hears.Store(&hears) }

func (f hungRun) told(pids ...int) {
	if hears := f.hears.Load(); hears != nil {
		(*hears)(pids...)
	}
}

// leave ends pid, whose children process 1 then has.
func (f *fakeProcesses) leave(pid int) {
	f.exit(pid)
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.procs {
		if f.procs[i].PPID == pid {
			f.procs[i].PPID = 1
		}
	}
}

// begin adds procs to those that run.
func (f *fakeProcesses) begin(procs ...platform.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.procs = append(f.procs, procs...)
}

// stop ends the run as done does, and waits until all of it is over.
func (f hungRun) stop(t *testing.T) {
	t.Helper()
	if err := f.n.Stop(t.Context(), "r-1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(tmux.QuitWithin + endLeftWithin + time.Second)
	synctest.Wait()
}

// signalled checks which processes got which signals.
func (f hungRun) signalled(t *testing.T, want map[int][]syscall.Signal) {
	t.Helper()
	got := map[int][]syscall.Signal{}
	for _, s := range f.procs.signals() {
		got[s.pid] = append(got[s.pid], s.sig)
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("signalled %v, want %v; the log:\n%s", got, want, f.logs)
	}
}

// What a run's program began and a hangup left running is ended, whether the run
// ends or is restarted: asked to, and killed if it doesn't, with what was begun
// since it was noted. Nothing else is: no server that sessions share, nor what
// that runs, no process that has the pid of one that ended, none whose command
// line can't be read, and none begun elsewhere.
func TestAHangupLeavesNothingRunning(t *testing.T) {
	term, kill := syscall.SIGTERM, syscall.SIGKILL
	for _, restart := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f := startHungRun(t, "", &fakeProcesses{
				procs: []platform.Proc{
					{PID: 50, PPID: hungProgram, Start: hungBegan},
					{PID: 51, PPID: 50, Start: hungBegan},
					{PID: 52, PPID: 51, Start: hungBegan}, // takes no SIGTERM
					{PID: 53, PPID: hungProgram, Start: hungBegan},
					{PID: 60, PPID: 50, Start: hungBegan},
					{PID: 61, PPID: 60, Start: hungBegan},
					{PID: 62, PPID: hungProgram, Start: hungBegan, Dead: true},
					{PID: 63, PPID: hungProgram, Start: hungBegan}, // whose command line can't be read
					{PID: 64, PPID: 50, Start: hungBegan},          // runs another run's session
					{PID: 65, PPID: 64, Start: hungBegan},
					{PID: 66, PPID: 50, Start: hungBegan}, // a shared server too, whichever its harness
					{PID: 67, PPID: 66, Start: hungBegan},
					{PID: os.Getpid(), PPID: 50, Start: hungBegan},
					{PID: 70, PPID: 1, Start: hungBegan},
					{PID: 71, PPID: fakeServer.PID, Start: hungBegan},
				},
				args:     map[int][]string{60: {"server", "--shared"}, 66: {"other-server", "--shared"}},
				lingers:  map[int]bool{52: true},
				readErrs: map[int]error{51: platform.ErrArgsOverwritten, 63: platform.ErrNotPermitted},
			}, node.Run{Key: "claude:" + servedBy, Harness: "claude", Conversation: node.Conversation{SessionID: servedBy}})
			hungUp := f.rt.hungUp
			f.rt.hungUp = func() {
				later := hungBegan.Add(time.Hour)
				f.procs.exit(53)
				f.procs.begin(platform.Proc{PID: 53, PPID: 1, Start: later}, platform.Proc{PID: 54, PPID: 51, Start: later}, platform.Proc{PID: 55, PPID: hungProgram, Start: later})
				hungUp()
			}
			if restart {
				starting, stop := context.WithTimeout(t.Context(), tmux.QuitWithin+endLeftWithin)
				defer stop()
				if _, err := f.n.Restart(starting, node.RestartSpec{ID: "r-1", Harness: "claude", Dir: "/Users/test/projects/attn", Resume: "s-1", Replace: node.ProcessKey(hungProgram, hungBegan)}); err != nil {
					t.Errorf("Restart: %v", err)
				}
			} else {
				f.stop(t)
			}
			f.signalled(t, map[int][]syscall.Signal{50: {term}, 51: {term}, 52: {term, kill}, 54: {term}, 55: {term}})
			if out := f.logs.String(); !strings.Contains(out, `"msg":"ended what a run attn hung up left running","run":"r-1","processes":5}`) ||
				!strings.Contains(out, `which may go on","run":"r-1","pids":[63]}`) {
				t.Errorf("restart %v: the log:\n%s", restart, out)
			}
		})
	}
}

// On Linux a process that is starting or ending reads as one with no command line, and
// so does one whose first thread has ended while others run, for good. That is no reason
// to end it: it can be a server that sessions share. One that is starting is read again,
// and one that stays so is left alone, with what it began, and named in the log, unless
// it was read before as the run's.
func TestAHangupLeavesAloneWhatReadsAsEmpty(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startHungRun(t, "", &fakeProcesses{
			procs: []platform.Proc{ // with pids that no process has: this one's own is passed over
				{PID: 9000050, PPID: hungProgram, Start: hungBegan},
				{PID: 9000051, PPID: hungProgram, Start: hungBegan},
				{PID: 9000060, PPID: hungProgram, Start: hungBegan},
				{PID: 9000061, PPID: 9000060, Start: hungBegan},
				{PID: 9000070, PPID: hungProgram, Start: hungBegan},
				{PID: 9000071, PPID: 9000070, Start: hungBegan},
			},
			args:    map[int][]string{9000060: {"server", "--shared"}},
			empties: map[int]int{9000050: 1, 9000060: 1, 9000070: -1},
		})
		hungUp := f.rt.hungUp
		f.rt.hungUp = func() {
			f.procs.mu.Lock()
			f.procs.empties[9000051] = -1
			f.procs.mu.Unlock()
			hungUp()
		}
		f.stop(t)
		f.signalled(t, map[int][]syscall.Signal{9000050: {syscall.SIGTERM}, 9000051: {syscall.SIGTERM}})
		if out := f.logs.String(); !strings.Contains(out, `which may go on","run":"r-1","pids":[9000070]}`) {
			t.Errorf("the log:\n%s", out)
		}
	})
}

// A harness that wants to know of what attn ends is told of all that before it is, though
// the run is another's: of the program and what that began before the hangup, and of what
// it has begun since before that gets a signal. One that hangs as it is told keeps none
// of it from ending in time.
func TestAHangupTellsTheHarness(t *testing.T) {
	for _, hangs := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			f := startHungRun(t, "", &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}}, lingers: map[int]bool{50: true}})
			hang := make(chan struct{})
			defer close(hang)
			var mu sync.Mutex
			told := map[int]bool{}
			tell := func(pids ...int) {
				mu.Lock()
				for _, pid := range pids {
					told[pid] = true
				}
				mu.Unlock()
				if hangs {
					<-hang
				}
			}
			f.tells(tell)
			hungUp := f.rt.hungUp
			f.rt.hungUp = func() {
				mu.Lock()
				if !told[hungProgram] || !told[50] || len(told) != 2 {
					t.Errorf("told of %v before the hangup", told)
				}
				mu.Unlock()
				f.procs.begin(platform.Proc{PID: 54, PPID: 50, Start: hungBegan.Add(time.Hour)})
				hungUp()
			}
			f.stop(t)
			f.signalled(t, map[int][]syscall.Signal{50: {syscall.SIGTERM, syscall.SIGKILL}, 54: {syscall.SIGTERM}})
			mu.Lock()
			defer mu.Unlock()
			if !hangs && !told[54] {
				t.Errorf("told of %v, want what was begun since too", told)
			}
		})
	}
}

// A process that asks for more time than there is gets none, and the log names
// it; one that is gone by its own at the hangup leaves nothing to say.
func TestAHangupThatLeavesSomething(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startHungRun(t, "", &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}}, denied: map[int]bool{50: true}})
		f.stop(t)
		if out := f.logs.String(); !strings.Contains(out, `"msg":"can't end all that a run attn hung up left running","run":"r-1","pids":[50],"err":`) {
			t.Errorf("the log:\n%s", out)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		f := startHungRun(t, "", &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}}})
		hungUp := f.rt.hungUp
		f.rt.hungUp = func() { f.procs.exit(50); hungUp() }
		f.stop(t)
		f.signalled(t, nil)
		if out := f.logs.String(); strings.Contains(out, "left running") {
			t.Errorf("the log:\n%s", out)
		}
	})
}

// While the processes can't be listed after a hangup, the log names what may go on,
// once, and the node looks again until they can, or an hour is over: a daemon that
// has just started too, which goes by the note it finds.
func TestAHangupWhoseProcessesCantBeListed(t *testing.T) {
	const says = `"msg":"can't end all that a run attn hung up left running","run":"r-1",`
	for _, tt := range []struct {
		name          string
		started, ends bool // by a node that has just started; the listing answers again
		says          int
	}{
		{"for a while", false, true, 1},
		{"for good", false, false, 2},
		{"for a while, from the start", true, true, 0},
		{"for good, from the start", true, false, 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "hangups.json")
			procs := &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}, {PID: 51, PPID: 50, Start: hungBegan}}}
			cant := errors.New("sysctl: not now")
			var f hungRun
			if tt.started {
				noted := `[{"run":"r-1","program":"` + node.ProcessKey(hungProgram, hungBegan) + `","begun":["` + node.ProcessKey(50, hungBegan) + `","` + node.ProcessKey(51, hungBegan) + `"]}]`
				if err := os.WriteFile(file, []byte(noted), 0o600); err != nil {
					t.Fatal(err)
				}
				procs.fail(cant)
				f = hungRun{rt: &fakeRuntime{}, procs: procs, logs: &syncBuffer{}}
				f.n = startWith(t, &fakeObserver{}, Options{Runtime: f.rt, Processes: procs, Hangups: file, Log: slog.New(slog.NewJSONHandler(f.logs, nil))})
			} else {
				f = startHungRun(t, file, procs)
				hungUp := f.rt.hungUp
				f.rt.hungUp = func() { procs.fail(cant); hungUp() }
				f.stop(t)
			}
			time.Sleep(time.Minute)
			synctest.Wait()
			f.signalled(t, nil)
			if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), node.ProcessKey(51, hungBegan)) {
				t.Errorf("%s: noted %q, %v, meanwhile; want what it began", tt.name, b, err)
			}
			var want map[int][]syscall.Signal
			if tt.ends {
				want = map[int][]syscall.Signal{50: {syscall.SIGTERM}, 51: {syscall.SIGTERM}}
				procs.fail(nil)
				time.Sleep(time.Minute)
			} else {
				time.Sleep(hangupWithin)
			}
			synctest.Wait()
			f.signalled(t, want)
			if b, err := os.ReadFile(file); err != nil || string(b) != "[]" {
				t.Errorf("%s: noted %q, %v, after it; want nothing left", tt.name, b, err)
			}
			if out := f.logs.String(); strings.Count(out, says) != tt.says || strings.Count(out, `"pids":[50,51],"err":"list the processes: sysctl: not now"`)+strings.Count(out, `"pids":[50,51],"err":"sysctl: not now"`) != tt.says {
				t.Errorf("%s: want it said %d times, with the pids:\n%s", tt.name, tt.says, out)
			}
		})
	}
}

// Where attn can't tell what the program it hangs up began, or which program
// that is, it signals nothing, and says so.
func TestAHangupThatCantTellWhatRuns(t *testing.T) {
	left := platform.Proc{PID: 50, PPID: hungProgram, Start: hungBegan}
	for name, breaks := range map[string]func(*fakeProcesses){
		"the processes can't be listed": func(f *fakeProcesses) { f.fail(errors.New("sysctl: not now")) },
		"its process isn't the server's": func(f *fakeProcesses) {
			f.leave(fakeServer.PID)
		},
	} {
		synctest.Test(t, func(t *testing.T) {
			f := startHungRun(t, "", &fakeProcesses{procs: []platform.Proc{left}})
			breaks(f.procs)
			f.stop(t)
			f.signalled(t, nil)
			if got := f.rt.hangups(); !slices.Equal(got, []string{"r-1"}) || !strings.Contains(f.logs.String(), "can't tell what a run attn hangs up has begun, which may go on") {
				t.Errorf("%s: hung up %q; the log:\n%s", name, got, f.logs)
			}
		})
	}
	// Restarted, the run's program is by then another's child, or another process.
	n := newNode(&fakeObserver{}, Options{Processes: &fakeProcesses{procs: []platform.Proc{{PID: hungProgram, Start: hungBegan}, left}}, Log: slog.New(slog.DiscardHandler)})
	for start, want := range map[time.Time]int{hungBegan: 1, hungBegan.Add(time.Second): 0} {
		if got, _, err := n.begunBy(tree{pid: hungProgram, start: start}); err != nil || len(got) != want {
			t.Errorf("begun by the process of %v: %+v, %v; want %d", start, got, err, want)
		}
	}
}

// A hangup that failed leaves all as it is where the program runs on, as tmux
// says, and is one like any other once the program has gone.
func TestAHangupThatFails(t *testing.T) {
	for _, gone := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "hangups.json")
			f := startHungRun(t, file, &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}}})
			f.rt.mu.Lock()
			f.rt.killErr = errors.New("ask attn's tmux: context deadline exceeded")
			f.rt.killing = func() {
				if gone {
					f.procs.leave(hungProgram)
				}
			}
			f.rt.mu.Unlock()
			f.stop(t)
			want := map[int][]syscall.Signal{}
			if gone {
				want[50] = []syscall.Signal{syscall.SIGTERM}
			}
			f.signalled(t, want)
			if failed := strings.Contains(f.logs.String(), "can't hang up a run attn ends"); failed == gone {
				t.Errorf("gone %v: the log:\n%s", gone, f.logs)
			}
			if b, err := os.ReadFile(file); err != nil || string(b) != "[]" {
				t.Errorf("gone %v: noted %q, %v; want nothing left", gone, b, err)
			}
		})
	}
}

// frozen has attn's tmux answer nothing, until thaw, which carries out the hangup
// that it was asked for, or doesn't.
func (f hungRun) frozen() (thaw func(hungUp bool)) {
	set := func(err error) {
		f.rt.mu.Lock()
		defer f.rt.mu.Unlock()
		f.rt.killErr, f.rt.endingErr, f.rt.interruptErr = err, err, err
	}
	set(errors.New("ask attn's tmux: context deadline exceeded"))
	return func(hungUp bool) {
		set(nil)
		if hungUp {
			f.rt.host()
			f.rt.hungUp()
		}
	}
}

// A hangup that tmux gives no answer to in time can come yet. Nothing is signalled
// while the program runs, and once it has gone, what it began by then ends: hung
// up as tmux thaws, or by the next stop. One that never comes is given up, in the
// log.
func TestAHangupThatComesLate(t *testing.T) {
	const waits = "a run attn hung up runs on, and what it began may go on after it"
	for _, how := range []string{"as tmux thaws", "restarted, as tmux thaws", "at the next stop", "never"} {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "hangups.json")
			f := startHungRun(t, file, &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}, {PID: 51, PPID: hungProgram, Start: hungBegan}}})
			var thaw func(bool)
			if how == "restarted, as tmux thaws" {
				restarting, stop := context.WithTimeout(t.Context(), tmux.QuitWithin+time.Second)
				defer stop()
				thaw = f.frozen()
				if _, err := f.n.Restart(restarting, node.RestartSpec{ID: "r-1", Harness: "claude", Dir: "/p", Resume: "s-1", Replace: node.ProcessKey(hungProgram, hungBegan)}); err == nil {
					t.Error("restarted by a frozen tmux")
				}
			} else {
				if err := f.n.Stop(t.Context(), "r-1"); err != nil {
					t.Fatal(err)
				}
				thaw = f.frozen()
			}
			time.Sleep(time.Minute)
			f.procs.exit(51)
			f.procs.begin(platform.Proc{PID: 54, PPID: hungProgram, Start: hungBegan.Add(time.Hour)})
			time.Sleep(time.Minute)
			synctest.Wait()
			f.signalled(t, nil)
			if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), node.ProcessKey(54, hungBegan.Add(time.Hour))) || strings.Contains(string(b), node.ProcessKey(51, hungBegan)) {
				t.Errorf("%s: noted %q, %v, while tmux is frozen; want what the program has begun by now", how, b, err)
			}

			want := map[int][]syscall.Signal{50: {syscall.SIGTERM}, 54: {syscall.SIGTERM}}
			switch how {
			case "never":
				time.Sleep(hangupWithin)
				want = nil
			case "at the next stop":
				thaw(false)
				time.Sleep(time.Minute)
				synctest.Wait()
				f.signalled(t, nil)
				f.stop(t)
			default:
				thaw(true)
				time.Sleep(time.Minute)
			}
			synctest.Wait()
			f.signalled(t, want)
			if b, err := os.ReadFile(file); err != nil || string(b) != "[]" {
				t.Errorf("%s: noted %q, %v, after it; want nothing left", how, b, err)
			}
			if n := strings.Count(f.logs.String(), waits); (n == 1) != (how == "never") || n > 1 {
				t.Errorf("%s: given up %d times; the log:\n%s", how, n, f.logs)
			}
		})
	}
}

// A node that dies as it hangs up a run leaves what the run's program began to
// the next, which ends it, by pid and start, once the program has gone: it can
// still be exiting. Where it runs on, nothing is ended: it wasn't hung up, as tmux
// says, or is yet to be.
func TestAHangupThatADeadNodeBegan(t *testing.T) {
	file := filepath.Join(t.TempDir(), "hangups.json")
	begun := func() *fakeProcesses {
		return &fakeProcesses{procs: []platform.Proc{{PID: 50, PPID: hungProgram, Start: hungBegan}, {PID: 51, PPID: 50, Start: hungBegan}, {PID: 52, PPID: hungProgram, Start: hungBegan}}}
	}
	var noted []byte
	synctest.Test(t, func(t *testing.T) {
		f := startHungRun(t, file, begun())
		hungUp := f.rt.hungUp
		f.rt.hungUp = func() {
			var err error
			if noted, err = os.ReadFile(file); err != nil {
				t.Error(err)
			}
			hungUp()
		}
		f.stop(t)
		if b, err := os.ReadFile(file); err != nil || string(b) != "[]" {
			t.Errorf("noted %q, %v, once all was ended; want nothing", b, err)
		}
	})
	if !strings.Contains(string(noted), `"run":"r-1"`) || !strings.Contains(string(noted), node.ProcessKey(51, hungBegan)) {
		t.Fatalf("noted %q as the run was hung up; want what its program began", noted)
	}
	for _, program := range []string{"gone", "still exiting", "runs on", "hung up later"} {
		if err := os.WriteFile(file, noted, 0o600); err != nil {
			t.Fatal(err)
		}
		synctest.Test(t, func(t *testing.T) {
			f := hungRun{rt: &fakeRuntime{}, procs: begun(), logs: &syncBuffer{}}
			procs := f.procs
			procs.procs[0].Start = hungBegan.Add(10 * time.Millisecond) // as another node reads it
			procs.procs[2].Start = hungBegan.Add(time.Hour)             // another process
			procs.procs = append(procs.procs, platform.Proc{PID: hungProgram, PPID: fakeServer.PID, Start: hungBegan.Add(10 * time.Millisecond)})
			f.rt.host(tmux.Session{ID: "r-1", PID: hungProgram})
			f.rt.hungUp = func() { procs.leave(hungProgram) }
			want := map[int][]syscall.Signal{50: {syscall.SIGTERM}, 51: {syscall.SIGTERM}}
			var thaw func(bool)
			switch program {
			case "gone":
				procs.leave(hungProgram)
			case "still exiting":
				f.rt.host()
				procs.leave(fakeServer.PID) // the program's parent is process 1
				exiting := f
				go func() {
					time.Sleep(time.Second)
					exiting.signalled(t, nil)
					procs.leave(hungProgram)
				}()
				want[52] = []syscall.Signal{syscall.SIGTERM} // begun by it since
			case "runs on":
				want = nil
			case "hung up later":
				thaw = f.frozen()
				want[52] = []syscall.Signal{syscall.SIGTERM} // begun by it since
			}
			f.n = startWith(t, &fakeObserver{}, Options{Runtime: f.rt, Processes: procs, Hangups: file, Log: slog.New(slog.NewJSONHandler(f.logs, nil))})
			time.Sleep(time.Minute)
			synctest.Wait()
			if thaw != nil {
				f.signalled(t, nil)
				thaw(true)
				time.Sleep(time.Minute)
				synctest.Wait()
			}
			f.signalled(t, want)
			if b, err := os.ReadFile(file); err != nil || string(b) != "[]" {
				t.Errorf("%s: noted %q, %v, after it; want nothing", program, b, err)
			}
			if out := f.logs.String(); strings.Contains(out, "may go on") || strings.Contains(out, "can't") {
				t.Errorf("%s: the log:\n%s", program, out)
			}
		})
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs syncBuffer
	if h := newHangups(file, slog.New(slog.NewJSONHandler(&logs, nil))); len(h.leftOpen()) != 0 || !strings.Contains(logs.String(), "can't read which runs an earlier attn was hanging up") {
		t.Errorf("from a file cut short: %+v; the log:\n%s", h.leftOpen(), &logs)
	}
}
