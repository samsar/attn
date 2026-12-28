package local

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/textutil"
)

// A run's process tree is read only on demand (an open agent view asks
// every 2 s). CPU is the per cent of a core used between two reads, so a
// read with no recent one before it samples for cpuWindow first. A
// process's CPU includes the children it waited for, so a tree's total
// only grows as processes end (platform.Usage).
const (
	cpuWindow = time.Second
	// rereadAfter is how long a read is reused, for any caller.
	rereadAfter = time.Second
	// sampleFor is how long a read can start the next one's window; older,
	// a CPU figure over minutes would pass for a current one.
	sampleFor = 10 * time.Second
	// maxNameRunes caps a process name, which the executable chose.
	maxNameRunes = 32
)

// Processes reads and signals the machine's processes; tests use a fake.
// Info and Start return platform.ErrNoProcess for an unused pid. Args and Env work
// only for this user's processes. ClockMoved is platform.ClockMoved.
type Processes interface {
	List() ([]platform.Proc, error)
	Usage(pid int) (platform.Usage, error)
	Info(pid int) (platform.Proc, error)
	Start(pid int) (time.Time, error)
	Args(pid int) ([]string, error)
	Env(pid int) ([]string, error)
	Signal(pid int, sig syscall.Signal) error
	ClockMoved() (time.Duration, error)
}

type machine struct{}

func (machine) List() ([]platform.Proc, error)           { return platform.Processes() }
func (machine) Usage(pid int) (platform.Usage, error)    { return platform.ProcUsage(pid) }
func (machine) Info(pid int) (platform.Proc, error)      { return platform.ProcBasic(pid) }
func (machine) Start(pid int) (time.Time, error)         { return platform.ProcStart(pid) }
func (machine) Args(pid int) ([]string, error)           { return platform.ProcArgs(pid) }
func (machine) Env(pid int) ([]string, error)            { return platform.ProcEnv(pid) }
func (machine) Signal(pid int, sig syscall.Signal) error { return platform.Signal(pid, sig) }
func (machine) ClockMoved() (time.Duration, error)       { return platform.ClockMoved() }

var errNoArgs = errors.New("its command line reads as empty")

// argv is pid's command line. One that reads as empty says nothing of what it runs
// (errNoArgs): Linux has that of a process that is starting or ending, and for good of
// one whose first thread has ended while others run.
func (n *Node) argv(pid int) ([]string, error) {
	argv, err := n.procs.Args(pid)
	if err == nil && len(argv) == 0 {
		err = errNoArgs
	}
	return argv, err
}

// watchClock logs, once per move, when the wall clock has moved more than
// platform.StartSlack from the boot time process starts are counted from
// (Linux only; set by hand, or stepped as a VM resumes). Until the daemon
// restarts, new processes' starts read that far off, beyond what claimOf
// matches. Only the observation loop calls it.
func (n *Node) watchClock() {
	moved, err := n.procs.ClockMoved()
	if err != nil {
		n.log.Debug("couldn't tell whether the wall clock moved", "err", err)
		return
	}
	if (moved - n.clockMoved).Abs() <= platform.StartSlack {
		return
	}
	n.clockMoved = moved
	if moved.Abs() <= platform.StartSlack {
		n.log.Info("the wall clock is back where it was when attn measured the boot time")
		return
	}
	n.log.Warn("the wall clock moved since attn measured the boot time: processes started since read as starting that far off until attn daemon restart",
		"moved", moved.Round(time.Millisecond))
}

// sample is one read of a process tree: its total CPU so far, and the
// read.
type sample struct {
	cpu  time.Duration
	read model.Process
}

// tree is the root of a process tree, by pid and the kernel's start time.
type tree struct {
	pid   int
	start time.Time
}

func (t tree) key() string { return node.ProcessKey(t.pid, t.start) }

// Process is what run's processes use now: its own process tree, or, for a
// run with no process of its own (an OpenCode session), the trees of its
// pane and of the harness server that runs it. Concurrent callers for one
// run share a read, since a first read samples for cpuWindow.
func (n *Node) Process(ctx context.Context, run string) (model.Process, error) {
	read := n.reads.DoChan(run, func() (any, error) { return n.readRun(run) })
	select {
	case <-ctx.Done():
		// The shared read goes on for other callers, a second at most.
		return model.Process{}, ctx.Err()
	case r := <-read:
		if r.Err != nil {
			return model.Process{}, r.Err
		}
		return r.Val.(model.Process), nil
	}
}

// readRun reads run's processes, or returns ErrNoProcess if none runs.
func (n *Node) readRun(run string) (model.Process, error) {
	own, shows, server, ok := n.trees(run)
	if !ok {
		return model.Process{}, node.ErrNoProcess
	}
	reads, err := n.readTrees([]tree{own, server})
	if err != nil {
		return model.Process{}, err
	}
	var p model.Process
	if r := reads[0]; r != nil {
		p = *r
		p.Shows = shows
	}
	p.Server = reads[1]
	if p.PID == 0 && p.Server == nil {
		return model.Process{}, node.ErrNoProcess
	}
	return p, nil
}

// trees is what run's process panel reads, as of the last poll: its own
// process; or, for a run without one (other than a parked job), its pane
// with how many runs that pane shows, and its harness server
// (harness.Served). A missing tree is zero; ok is false when both are.
func (n *Node) trees(run string) (own tree, shows int, server tree, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	runs := n.runs()
	i := slices.IndexFunc(runs, func(r node.Run) bool { return r.Key == run && r.Activity != model.ActivityEnded })
	if i < 0 {
		return tree{}, 0, tree{}, false
	}
	r := runs[i]
	switch {
	case r.PID > 0 && !r.StartedAt.IsZero():
		return tree{pid: r.PID, start: r.StartedAt}, 0, tree{}, true
	case r.Parked():
		return tree{}, 0, tree{}, false
	}
	if r.Pane.PID > 0 && !r.Pane.StartedAt.IsZero() {
		own = tree{pid: r.Pane.PID, start: r.Pane.StartedAt}
		shows = countRuns(runs, func(o *node.Run) bool {
			return o.Harness == r.Harness && o.Pane.Key == r.Pane.Key && o.Activity != model.ActivityEnded
		})
	}
	if w := n.watchOf(r.Harness); w != nil && w.served != nil {
		if pid, start, served := w.served.Server(r.Conversation.SessionID); served {
			server = tree{pid: pid, start: start}
		}
	}
	return own, shows, server, own != (tree{}) || server != (tree{})
}

// readTrees reads each tree, in order; nil for a zero tree or one whose
// process is gone. A read within rereadAfter is reused; a tree with no read
// within sampleFor is read twice, cpuWindow apart, all such trees at once.
func (n *Node) readTrees(trees []tree) ([]*model.Process, error) {
	now := time.Now()
	out := make([]*model.Process, len(trees))
	last := make([]sample, len(trees))
	reread := make([]bool, len(trees))
	watch := false
	n.samplesMu.Lock()
	for i, t := range trees {
		if t == (tree{}) {
			continue
		}
		s, have := n.samples[t.key()]
		switch {
		case have && now.Sub(s.read.ReadAt) < rereadAfter:
			read := s.read
			out[i] = &read
		case have && now.Sub(s.read.ReadAt) <= sampleFor:
			last[i], reread[i] = s, true
		default:
			reread[i], watch = true, true
		}
	}
	n.samplesMu.Unlock()
	if watch {
		for i, t := range trees {
			if !reread[i] || last[i].read.PID != 0 {
				continue
			}
			first, err := n.readProcesses(t.pid, t.start)
			switch {
			case errors.Is(err, node.ErrNoProcess):
				reread[i] = false
			case err != nil:
				return nil, err
			default:
				last[i] = first
			}
		}
		time.Sleep(cpuWindow)
	}
	for i, t := range trees {
		if !reread[i] {
			continue
		}
		cur, err := n.readProcesses(t.pid, t.start)
		switch {
		case errors.Is(err, node.ErrNoProcess):
			continue
		case err != nil:
			return nil, err
		}
		cur.read.CPUSince = last[i].read.ReadAt
		if span := cur.read.ReadAt.Sub(last[i].read.ReadAt); span > 0 {
			// A process reparented to launchd takes its CPU with it, so
			// clamp at zero.
			cur.read.CPUPercent = max(float64(cur.cpu-last[i].cpu)/float64(span)*100, 0)
		}
		n.samplesMu.Lock()
		n.samples[t.key()] = cur
		n.samplesMu.Unlock()
		read := cur.read
		out[i] = &read
	}
	return out, nil
}

// readProcesses reads the tree rooted at pid, started at start. A process
// that ends mid-read is left out; one whose usage can't be read (another
// user's) counts as Unreadable.
func (n *Node) readProcesses(pid int, start time.Time) (sample, error) {
	all, err := n.procs.List()
	if err != nil {
		return sample{}, fmt.Errorf("list the processes: %w", err)
	}
	tree := under(all, pid, start)
	if tree == nil {
		return sample{}, node.ErrNoProcess
	}
	var (
		s     = sample{read: model.Process{PID: pid, StartedAt: start}}
		names = map[string]int{}
	)
	for i, p := range tree {
		u, err := n.procs.Usage(p.PID)
		switch {
		case errors.Is(err, platform.ErrNoProcess) && i == 0:
			return sample{}, node.ErrNoProcess
		case errors.Is(err, platform.ErrNoProcess):
			continue
		case err != nil:
			s.read.Unreadable++
		default:
			s.cpu += u.CPU
			s.read.MemoryBytes += u.Memory
		}
		s.read.Processes++
		if i > 0 {
			names[textutil.Clean(p.Comm, maxNameRunes)]++
		}
	}
	s.read.Under = counted(names)
	s.read.ReadAt = time.Now()
	return s, nil
}

// under is the process pid started at start, then its descendants,
// nearest first; nil if there is none. A start within platform.StartSlack
// matches: the start may come from another process's read (an OpenCode
// hook's), and on Linux two processes can read one start apart.
func under(all []platform.Proc, pid int, start time.Time) []platform.Proc {
	i := slices.IndexFunc(all, func(p platform.Proc) bool {
		return p.PID == pid && p.Start.Sub(start).Abs() <= platform.StartSlack
	})
	if i < 0 {
		return nil
	}
	return descend(all, all[i:i+1], func(platform.Proc) bool { return true })
}

// descend is roots, then their descendants among all, nearest first, leaving
// out each that keep refuses with its own.
func descend(all, roots []platform.Proc, keep func(platform.Proc) bool) []platform.Proc {
	children := map[int][]platform.Proc{}
	for _, p := range all {
		children[p.PPID] = append(children[p.PPID], p)
	}
	tree := slices.Clone(roots)
	// No real table has a cycle, but one would never end the walk.
	seen := map[int]bool{}
	for _, p := range roots {
		seen[p.PID] = true
	}
	for i := 0; i < len(tree); i++ {
		for _, c := range children[tree[i].PID] {
			if !seen[c.PID] && keep(c) {
				seen[c.PID] = true
				tree = append(tree, c)
			}
		}
	}
	return tree
}

// counted is how many processes run each name, most first.
func counted(names map[string]int) []model.ProcessCount {
	out := make([]model.ProcessCount, 0, len(names))
	for name, n := range names {
		out = append(out, model.ProcessCount{Name: name, Count: n})
	}
	slices.SortFunc(out, func(a, b model.ProcessCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	})
	return out
}

// forgetSamples drops reads older than sampleFor.
func (n *Node) forgetSamples(now time.Time) {
	n.samplesMu.Lock()
	defer n.samplesMu.Unlock()
	for key, s := range n.samples {
		if now.Sub(s.read.ReadAt) > sampleFor {
			delete(n.samples, key)
		}
	}
}
