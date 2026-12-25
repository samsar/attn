package local

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
)

// fakeProcesses is a process table the test sets. A signal sent to a
// process ends it at once unless it lingers, which only SIGKILL ends.
type fakeProcesses struct {
	mu      sync.Mutex
	procs   []platform.Proc
	usage   map[int]platform.Usage
	args    map[int][]string
	env     map[int][]string
	errs    map[int]error
	lists   int
	sent    []signalled
	lingers map[int]bool
	// denied are the pids that no signal reaches.
	denied map[int]bool
	// readErrs fails reading a process's args or env while it still
	// exists; blinds hides a pid's start once signalled, until it exits.
	readErrs map[int]error
	blinds   map[int]bool
	// empties is how many more times a pid's args read as empty, -1 for always.
	empties map[int]int
	// read is the pids whose args or env were read, in order.
	read []int
	// moved and clockErr are what ClockMoved returns.
	moved    time.Duration
	clockErr error
	// listErr fails List, when set.
	listErr error
}

// fail sets what List fails with.
func (f *fakeProcesses) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listErr = err
}

type signalled struct {
	pid int
	sig syscall.Signal
}

// Args are those that args gives pid, or some program's.
func (f *fakeProcesses) Args(pid int) ([]string, error) {
	argv, err := f.started(pid, f.args)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch left := f.empties[pid]; {
	case err != nil:
		return nil, err
	case left != 0:
		f.empties[pid] = max(left-1, -1)
		return nil, nil
	case argv == nil:
		return []string{"a-program"}, nil
	}
	return argv, nil
}

func (f *fakeProcesses) Env(pid int) ([]string, error) {
	return f.started(pid, f.env)
}

func (f *fakeProcesses) started(pid int, of map[int][]string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[pid]; err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(f.procs, func(p platform.Proc) bool { return p.PID == pid }) {
		return nil, platform.ErrNoProcess
	}
	if err := f.readErrs[pid]; err != nil {
		return nil, err
	}
	f.read = append(f.read, pid)
	return slices.Clone(of[pid]), nil
}

func (f *fakeProcesses) Signal(pid int, sig syscall.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, signalled{pid, sig})
	i := slices.IndexFunc(f.procs, func(p platform.Proc) bool { return p.PID == pid })
	switch {
	case i < 0:
		return platform.ErrNoProcess
	case f.denied[pid]:
		return platform.ErrNotPermitted
	case !f.lingers[pid] || sig == syscall.SIGKILL:
		f.procs = slices.Delete(f.procs, i, i+1)
	case f.blinds[pid]:
		f.errs[pid] = errors.New("sysctl: resource temporarily unavailable")
	}
	return nil
}

func (f *fakeProcesses) exit(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.procs = slices.DeleteFunc(f.procs, func(p platform.Proc) bool { return p.PID == pid })
	delete(f.errs, pid)
}

func (f *fakeProcesses) readPIDs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.read)
}

func (f *fakeProcesses) signals() []signalled {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

func (f *fakeProcesses) List() ([]platform.Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	f.lists++
	return slices.Clone(f.procs), nil
}

func (f *fakeProcesses) Usage(pid int) (platform.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[pid]; err != nil {
		return platform.Usage{}, err
	}
	return f.usage[pid], nil
}

func (f *fakeProcesses) Info(pid int) (platform.Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.errs[pid]; err != nil {
		return platform.Proc{}, err
	}
	for _, p := range f.procs {
		if p.PID == pid {
			return p, nil
		}
	}
	return platform.Proc{}, platform.ErrNoProcess
}

func (f *fakeProcesses) Start(pid int) (time.Time, error) {
	p, err := f.Info(pid)
	return p.Start, err
}

func (f *fakeProcesses) ClockMoved() (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.moved, f.clockErr
}

func (f *fakeProcesses) setClock(moved time.Duration, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.moved, f.clockErr = moved, err
}

// use adds cpu to pid's usage and sets its memory.
func (f *fakeProcesses) use(pid int, cpu time.Duration, memory uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.usage[pid]
	u.CPU += cpu
	u.Memory = memory
	f.usage[pid] = u
}

func (f *fakeProcesses) listed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

// sessionTree is busyRun's process with two shells, a command, an MCP
// server, and an unrelated process that reuses one of their names.
func sessionTree() *fakeProcesses {
	start := time.UnixMicro(1000000)
	return &fakeProcesses{
		procs: []platform.Proc{
			{PID: 1, PPID: 0, Comm: "launchd"},
			{PID: 4242, PPID: 900, Comm: "claude", Start: start},
			{PID: 5001, PPID: 4242, Comm: "zsh"},
			{PID: 5002, PPID: 4242, Comm: "zsh"},
			{PID: 5003, PPID: 5001, Comm: "go"},
			{PID: 5004, PPID: 4242, Comm: "curio-mcp\x1b[31m"},
			{PID: 6000, PPID: 1, Comm: "zsh"},
		},
		usage: map[int]platform.Usage{
			4242: {CPU: time.Hour, Memory: 400 << 20},
			5001: {CPU: time.Second, Memory: 2 << 20},
			5002: {CPU: time.Second, Memory: 2 << 20},
			5003: {CPU: time.Minute, Memory: 100 << 20},
			5004: {CPU: time.Minute, Memory: 50 << 20},
			6000: {CPU: 10 * time.Hour, Memory: 1 << 30},
		},
		errs: map[int]error{},
	}
}

// CPU is measured over cpuWindow on a first read, then over the time
// since the last read.
func TestProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		n := startWith(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}}, Options{Processes: procs})
		go func() {
			time.Sleep(cpuWindow / 2)
			procs.use(4242, 300*time.Millisecond, 400<<20) // 30% of a core over the window
			procs.use(5003, 900*time.Millisecond, 120<<20)
		}()
		first := time.Now()
		p, err := n.Process(t.Context(), runKey)
		if err != nil {
			t.Fatal(err)
		}
		want := model.Process{
			PID: 4242, StartedAt: time.UnixMicro(1000000), Processes: 5,
			Under:      []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "curio-mcp[31m", Count: 1}, {Name: "go", Count: 1}},
			CPUPercent: 120, CPUSince: first, MemoryBytes: (400 + 2 + 2 + 120 + 50) << 20, ReadAt: first.Add(cpuWindow),
		}
		if !sameProcess(p, want) {
			t.Errorf("first read:\n got %+v\nwant %+v", p, want)
		}

		// Within rereadAfter, the last read is reused.
		lists := procs.listed()
		if again, err := n.Process(t.Context(), runKey); err != nil || !sameProcess(again, p) || procs.listed() != lists {
			t.Errorf("read again at once: %+v, %v; %d lists, was %d", again, err, procs.listed(), lists)
		}

		// 2 s on, the read measures from the last one without waiting.
		// The command ended and its shell waited for it, so its CPU is now
		// the shell's.
		time.Sleep(2 * time.Second)
		procs.mu.Lock()
		procs.procs = slices.DeleteFunc(procs.procs, func(p platform.Proc) bool { return p.PID == 5003 })
		procs.usage[5001] = platform.Usage{CPU: time.Second + time.Minute + 900*time.Millisecond + 500*time.Millisecond, Memory: 2 << 20}
		procs.mu.Unlock()
		procs.use(4242, 500*time.Millisecond, 400<<20)
		before := time.Now()
		p, err = n.Process(t.Context(), runKey)
		if err != nil || time.Since(before) != 0 {
			t.Fatalf("second read: %v, after %s", err, time.Since(before))
		}
		if p.Processes != 4 || p.CPUPercent != 50 || !p.CPUSince.Equal(first.Add(cpuWindow)) || p.MemoryBytes != (400+2+2+50)<<20 {
			t.Errorf("second read: %+v", p)
		}
	})
}

func sameProcess(a, b model.Process) bool {
	return a.PID == b.PID && a.StartedAt.Equal(b.StartedAt) && a.Processes == b.Processes && slices.Equal(a.Under, b.Under) &&
		a.Unreadable == b.Unreadable && a.CPUPercent == b.CPUPercent && a.CPUSince.Equal(b.CPUSince) &&
		a.MemoryBytes == b.MemoryBytes && a.ReadAt.Equal(b.ReadAt)
}

// A read long after the last samples anew; a CPU figure over minutes
// would pass for a current one.
func TestProcessReadLongAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		n := startWith(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}}, Options{Processes: procs})
		if _, err := n.Process(t.Context(), runKey); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		poll(t, n)
		procs.use(4242, time.Minute, 400<<20) // all of it before the next window
		before := time.Now()
		p, err := n.Process(t.Context(), runKey)
		if err != nil || p.CPUPercent != 0 || !p.CPUSince.Equal(before) || time.Since(before) != cpuWindow {
			t.Errorf("%+v, %v, after %s", p, err, time.Since(before))
		}
	})
}

// Another user's process counts as Unreadable; one that ends mid-read
// isn't counted.
func TestProcessUnreadable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		procs.errs[5002] = errors.New("operation not permitted")
		procs.errs[5004] = platform.ErrNoProcess
		n := startWith(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}}, Options{Processes: procs})
		p, err := n.Process(t.Context(), runKey)
		if err != nil {
			t.Fatal(err)
		}
		want := []model.ProcessCount{{Name: "go", Count: 1}, {Name: "zsh", Count: 2}}
		slices.SortFunc(p.Under, func(a, b model.ProcessCount) int { return a.Count - b.Count })
		if p.Processes != 4 || p.Unreadable != 1 || p.MemoryBytes != (400+2+100)<<20 || !slices.Equal(p.Under, want) {
			t.Errorf("%+v", p)
		}
	})
}

// A run that ended, or whose pid was reused, has no process.
func TestProcessNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		obs := &fakeObserver{runs: []node.Run{busyRun(time.Now())}}
		n := startWith(t, obs, Options{Processes: procs})
		if _, err := n.Process(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("a run the node doesn't know: %v", err)
		}
		procs.mu.Lock()
		procs.procs[1].Start = time.UnixMicro(4000000) // past platform.StartSlack
		procs.mu.Unlock()
		if _, err := n.Process(t.Context(), runKey); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("a pid reused: %v", err)
		}
		procs.mu.Lock()
		procs.procs[1].Start = time.UnixMicro(1000000)
		procs.errs[4242] = platform.ErrNoProcess
		procs.mu.Unlock()
		if _, err := n.Process(t.Context(), runKey); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("a process gone as it is read: %v", err)
		}
		obs.setRuns()
		poll(t, n)
		if _, err := n.Process(t.Context(), runKey); !errors.Is(err, node.ErrNoProcess) {
			t.Errorf("a run that ended: %v", err)
		}
	})
}

// A first read's wait ends with the caller's context, but the read goes
// on for the next caller.
func TestProcessCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		n := startWith(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}}, Options{Processes: procs})
		ctx, cancel := context.WithTimeout(t.Context(), cpuWindow/2)
		defer cancel()
		if _, err := n.Process(ctx, runKey); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v", err)
		}
		time.Sleep(cpuWindow / 2)
		synctest.Wait()
		before := time.Now()
		if _, err := n.Process(t.Context(), runKey); err != nil || time.Since(before) != 0 || procs.listed() != 2 {
			t.Errorf("the next asker: %v, after %s; %d lists", err, time.Since(before), procs.listed())
		}
	})
}

// Concurrent callers share one read: two table lists in all.
func TestProcessReadsShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		procs := sessionTree()
		n := startWith(t, &fakeObserver{runs: []node.Run{busyRun(time.Now())}}, Options{Processes: procs})
		reads := make([]model.Process, 5)
		var wg sync.WaitGroup
		for i := range reads {
			wg.Go(func() {
				p, err := n.Process(t.Context(), runKey)
				if err != nil {
					t.Error(err)
				}
				reads[i] = p
			})
		}
		wg.Wait()
		if procs.listed() != 2 {
			t.Errorf("%d lists for %d askers at once, want 2", procs.listed(), len(reads))
		}
		for i, p := range reads {
			if !sameProcess(p, reads[0]) || p.Processes != 5 {
				t.Errorf("asker %d: %+v, the first %+v", i, p, reads[0])
			}
		}
	})
}

// under finds every descendant, matches a start read slightly apart (as
// on Linux) but not a reused pid, and survives a cyclic table.
func TestUnder(t *testing.T) {
	start := time.UnixMicro(7)
	all := []platform.Proc{
		{PID: 10, PPID: 1, Start: start}, {PID: 11, PPID: 10}, {PID: 12, PPID: 11}, {PID: 13, PPID: 12},
		{PID: 20, PPID: 21}, {PID: 21, PPID: 20},
	}
	if got := under(all, 10, start); len(got) != 4 || got[3].PID != 13 {
		t.Errorf("under 10: %+v", got)
	}
	if got := under(all, 10, start.Add(-10*time.Millisecond)); len(got) != 4 {
		t.Errorf("its start read a hundredth apart: %+v", got)
	}
	if got := under(all, 10, start.Add(platform.StartSlack+time.Millisecond)); got != nil {
		t.Errorf("another process with the pid: %+v", got)
	}
	if got := under([]platform.Proc{{PID: 22, PPID: 20, Start: start}, {PID: 20, PPID: 22}}, 22, start); len(got) != 2 {
		t.Errorf("under 22: %+v", got)
	}
	all[0].PPID = 13 // a loop through the root
	if got := under(all, 10, start); len(got) != 4 {
		t.Errorf("a loop: %+v", got)
	}
}

// The node logs once per clock move beyond platform.StartSlack, and when
// it comes back; nothing for smaller moves, and only debug on an error.
func TestWatchClock(t *testing.T) {
	var log bytes.Buffer
	procs := &fakeProcesses{}
	n := newNode(&fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.NewTextHandler(&log, nil))})
	const warned = `level=WARN msg="the wall clock moved since attn measured the boot time: processes started since read as starting that far off until attn daemon restart"`
	for _, step := range []struct {
		moved time.Duration
		err   error
		want  string // the line logged, "" for none
	}{
		{moved: 10 * time.Millisecond},
		{moved: -3 * time.Second, want: warned + " moved=-3s"},
		{moved: -3500 * time.Millisecond},
		{moved: 1500 * time.Millisecond, want: warned + " moved=1.5s"},
		{err: errors.New("clock_gettime: EINVAL")},
		{moved: 900 * time.Millisecond},
		{moved: 0, want: `level=INFO msg="the wall clock is back where it was when attn measured the boot time"`},
		{moved: -400 * time.Millisecond},
	} {
		procs.setClock(step.moved, step.err)
		log.Reset()
		n.watchClock()
		got := strings.TrimSuffix(log.String(), "\n")
		if _, after, ok := strings.Cut(got, " level="); ok {
			got = "level=" + after // past its time
		}
		if got != step.want {
			t.Errorf("moved %v, %v: logged %q, want %q", step.moved, step.err, got, step.want)
		}
	}

	// Every observation checks the clock.
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		procs := &fakeProcesses{moved: time.Hour}
		startWith(t, &fakeObserver{}, Options{Processes: procs, Log: slog.New(slog.NewTextHandler(&log, nil))})
		if !strings.Contains(log.String(), warned+" moved=1h0m0s") {
			t.Errorf("after an observation, the log lacks the clock's move:\n%s", log.String())
		}
	})
}
