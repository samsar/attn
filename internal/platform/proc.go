// Package platform holds the operating-system specifics attn needs, behind
// build tags.
package platform

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNoProcess means no process has the pid.
	ErrNoProcess = errors.New("no such process")
	// ErrNotPermitted means this user may not look into the process, or not
	// signal it, as when it is another user's. It can be this user's own too:
	// on Linux one under another primary group, with a capability of its own,
	// or that keeps itself private, and on macOS one that holds a file open
	// that the privacy settings keep from attn.
	ErrNotPermitted = errors.New("a process this user has no permission for")
	// ErrArgsOverwritten means the process wrote a title over its arguments
	// in kernel memory, as node does when a script sets process.title, so
	// they are lost.
	ErrArgsOverwritten = errors.New("it wrote over the arguments it was started with")
	// ErrNoEnv means no starting environment can be read: macOS keeps none
	// for Apple's own programs, and ProcEnv finds none past overwritten
	// arguments.
	ErrNoEnv = errors.New("no environment of its start to read")
)

// StartSlack is how far apart two processes' readings of one process's
// start may be and still mean that process. Linux gives starts to the
// hundredth from a boot time each process measures against the wall
// clock, so two readings can differ by a hundredth at a rounding edge, or
// more once the clock is set or stepped by a VM's time sync (ClockMoved).
// A process that reused the pid started well over this later.
const StartSlack = time.Second

// Proc is the kernel's view of a process.
type Proc struct {
	PID  int
	PPID int
	UID  int
	// PGID is its process group (the leader's pid). TPGID is the
	// foreground process group of its controlling terminal, the one that
	// gets input (a shell's own while it waits at its prompt); zero
	// without a terminal.
	PGID  int
	TPGID int
	// Comm is the executable's name as the kernel keeps it: cut to 16
	// bytes on macOS, 15 on Linux.
	Comm string
	// TTY is its controlling terminal (/dev/ttys003 on macOS, /dev/pts/3
	// on Linux), empty if none or if read by Processes.
	TTY   string
	Start time.Time
	// Dead is one that has ended and that its parent hasn't collected yet (a
	// zombie). It keeps its pid and its start, and no signal ends it.
	Dead bool
}

// Processes lists every process, without TTY, which would take a stat each. The
// attn that the end-to-end tests build lists theirs alone (proc_e2e.go). When
// called inside a ShareProcesses scope, concurrent and repeated calls reuse a
// single OS scan and each caller receives an independent slice copy.
func Processes() ([]Proc, error) {
	procShare.mu.Lock()
	b := procShare.batch
	procShare.mu.Unlock()
	if b == nil {
		return list()
	}
	b.once.Do(func() {
		b.procs, b.err = list()
	})
	if b.err != nil {
		return nil, b.err
	}
	return slices.Clone(b.procs), nil
}

type procBatch struct {
	once  sync.Once
	procs []Proc
	err   error
}

var procShare struct {
	mu    sync.Mutex
	refs  int
	batch *procBatch
}

// ShareProcesses opens a reference-counted window in which calls to Processes
// share a single OS process-table scan. Call the returned function when the
// poll cycle finishes.
func ShareProcesses() func() {
	procShare.mu.Lock()
	if procShare.refs == 0 {
		procShare.batch = &procBatch{}
	}
	procShare.refs++
	procShare.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			procShare.mu.Lock()
			procShare.refs--
			if procShare.refs == 0 {
				procShare.batch = nil
			}
			procShare.mu.Unlock()
		})
	}
}

var list = processes

// TestAgentDir marks the end-to-end suite's private copies of agent binaries.
// The attn built for those tests has its own process filter in proc_e2e.go.
const TestAgentDir = ".attn-e2e-agent"

var testingAgents bool

// TestAgent reports whether a normal daemon should skip this invocation.
// Check only the executable, never a prompt or the agent's working directory.
func TestAgent(argv []string) bool {
	return !testingAgents && len(argv) > 0 && strings.Contains(argv[0], "/"+TestAgentDir+"/")
}

// Usage is what a process has used since it started.
type Usage struct {
	// CPU is user plus system time, including waited-for children (added
	// when they end), so the CPU of a process tree only grows while it
	// lives.
	CPU time.Duration
	// Memory is the physical memory in use, in bytes: the physical
	// footprint on macOS (as Activity Monitor counts it), the resident set
	// on Linux.
	Memory uint64
}
