package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/safefile"
)

// What a hosted run's program leaves behind. One that quits ends what it began.
// One that is hung up can leave commands running in sessions of their own, which
// no hangup reaches, and once it has gone nothing says that they were its. So the
// node notes them right before the hangup, and ends those that outlive it, each
// known by its pid and its start, looked at again right before each signal. The
// notes are kept in a file too, for the next node to go by should this one die in
// between. A hangup that tmux gives no answer to in time can come yet, as from one
// that was frozen: its note stays until the program is seen gone, or tmux says
// that it runs on.

const (
	// killLeftAfter is how long what is left has to end as it is asked to
	// (SIGTERM) before it is killed, and endLeftWithin how long the node goes on.
	killLeftAfter = 2 * time.Second
	endLeftWithin = 4 * time.Second
	// lookAgainEvery is how often the node looks at a run whose hangup may come
	// yet, and how long it gives tmux to answer; hangupWithin is when it gives up.
	lookAgainEvery = 2 * time.Second
	hangupWithin   = time.Hour
	// cantEndAll is what the log says where what is left may go on.
	cantEndAll = "can't end all that a run attn hung up left running"
)

// leftover is a run being hung up: its program, and what that began. id is its
// note's. since is when its hangup was left open, zero while it is under way.
type leftover struct {
	run     string
	program tree
	begun   []tree
	id      int
	since   time.Time
}

// programOf is the process that e says the run's pane runs, a child of its
// server's.
func (n *Node) programOf(e tmux.Ending) (tree, error) {
	p, err := n.procs.Info(e.PID)
	switch {
	case err != nil:
		return tree{}, fmt.Errorf("look at its process %d: %w", e.PID, err)
	case p.Dead || p.PPID != e.Host.PID:
		return tree{}, fmt.Errorf("process %d is none that attn's tmux runs", e.PID)
	}
	return tree{pid: p.PID, start: p.Start}, nil
}

// hangUp hangs up r, as closing does, and ends what that leaves running: nothing,
// where the node can't read what r's program has begun.
func (n *Node) hangUp(r quitting, closing func() error) error {
	l, err := leftover{run: r.run, program: r.program}, r.unknown
	var unread []int
	if err == nil {
		l.begun, unread, err = n.begunBy(r.program)
		l.begun = join(r.begun, l.begun)
	}
	known := err == nil
	switch {
	case !known:
		n.log.Warn("can't tell what a run attn hangs up has begun, which may go on", "run", r.run, "err", err)
	case len(unread) > 0:
		n.log.Warn("can't tell what some processes are that a run attn hangs up has begun, which may go on", "run", r.run, "pids", unread)
	}
	if known {
		l.id = n.hangups.note(l)
		// The hangup can reach them too.
		n.tellEnds(context.Background(), l.run, append(pidsOf(l.begun), l.program.pid)...)
	}
	if err := closing(); err != nil && !n.hasQuit(err, r.host) && (!known || !errors.Is(n.same(r.program.pid, r.program.start), node.ErrNoProcess)) {
		if known {
			n.hangups.leave(l)
		}
		return err
	}
	if known {
		n.endLeft(l)
	}
	return nil
}

// begunBy is what program has begun that still runs, and what that has in turn.
// unread are the pids of those whose command line can't be read, which are left
// alone, with all they began.
func (n *Node) begunBy(program tree) (begun []tree, unread []int, err error) {
	all, err := n.procs.List()
	if err != nil {
		return nil, nil, fmt.Errorf("list the processes: %w", err)
	}
	i := slices.IndexFunc(all, program.is)
	if i < 0 {
		return nil, nil, nil
	}
	servers := n.sharedServers()
	found := descend(all, all[i:i+1], func(p platform.Proc) bool {
		ends, err := n.endsWithRun(p, servers)
		if err != nil {
			unread = append(unread, p.PID)
		}
		return ends
	})
	return treesOf(found[1:]), unread, nil
}

// endsWithRun reports whether p, begun under a run, is ended with it: not one of
// servers, nor another server that sessions share (Options.Shares), which one begun
// there may have started, nor this node. The error is why p's command line,
// which tells, can't be read.
func (n *Node) endsWithRun(p platform.Proc, servers []tree) (bool, error) {
	if p.Dead || p.PID == os.Getpid() || slices.ContainsFunc(servers, func(t tree) bool { return t.near(p) }) {
		return false, nil
	}
	argv, err := n.procs.Args(p.PID)
	switch {
	case errors.Is(err, platform.ErrNoProcess):
		return false, nil
	case err != nil && !errors.Is(err, platform.ErrArgsOverwritten):
		return false, err
	}
	return n.shares == nil || !n.shares(argv), nil
}

// sharedServers are the processes that ran, at the last look, the sessions that
// have no process of their own (harness.Served).
func (n *Node) sharedServers() []tree {
	n.mu.Lock()
	runs := n.runs()
	n.mu.Unlock()
	var servers []tree
	for _, r := range runs {
		w := n.watchOf(r.Harness)
		if r.PID != 0 || w == nil || w.served == nil {
			continue
		}
		if pid, start, ok := w.served.Server(r.Conversation.SessionID); ok {
			servers = append(servers, tree{pid: pid, start: start})
		}
	}
	return servers
}

// endLeft ends what l's program began, as noted before it was hung up and as it
// has begun since, and forgets l, unless the processes can't be listed: l is left
// open then, to be settled once they can. The program itself it only waits for. A
// node that stops meanwhile waits for it: it takes a moment, endLeftWithin at most.
func (n *Node) endLeft(l leftover) {
	var (
		since = time.Now()
		asked = map[string]bool{} // by process key
		last  error
	)
	for {
		left, gone, err := n.leftOf(&l)
		waited := time.Since(since)
		over := waited >= endLeftWithin
		switch {
		case err == nil && len(left) == 0 && (gone || over):
			if len(asked) > 0 {
				n.log.Info("ended what a run attn hung up left running", "run", l.run, "processes", len(asked))
			}
			n.hangups.forget(l.id)
			return
		case over && err != nil && (l.since.IsZero() || time.Since(l.since) < hangupWithin):
			// Said now, and once more when the node gives up.
			if l.since.IsZero() {
				n.log.Warn(cantEndAll, "run", l.run, "pids", pidsOf(l.begun), "err", errors.Join(err, last))
			}
			n.hangups.leave(l)
			return
		case over:
			if err != nil {
				left = l.begun
			}
			n.log.Warn(cantEndAll, "run", l.run, "pids", pidsOf(left), "err", errors.Join(err, last))
			n.hangups.forget(l.id)
			return
		}
		if since := slices.DeleteFunc(slices.Clone(left), func(t tree) bool { return asked[t.key()] }); len(since) > 0 {
			n.tellEnds(context.Background(), l.run, pidsOf(since)...)
		}
		for _, t := range left {
			sig := syscall.SIGTERM
			if waited >= killLeftAfter {
				sig = syscall.SIGKILL
			} else if asked[t.key()] {
				continue
			}
			if n.same(t.pid, t.start) != nil {
				continue // the next look tells
			}
			asked[t.key()] = true
			if err := n.procs.Signal(t.pid, sig); err != nil && !errors.Is(err, platform.ErrNoProcess) {
				last = err
			}
		}
		time.Sleep(endPace)
	}
}

// leftOf are those l's program began that still run, with what they, and the
// program until it has gone, have begun since, which l then holds too.
func (n *Node) leftOf(l *leftover) (left []tree, gone bool, err error) {
	all, err := n.procs.List()
	if err != nil {
		return nil, false, fmt.Errorf("list the processes: %w", err)
	}
	servers := n.sharedServers()
	var program, roots []platform.Proc
	for _, p := range all {
		if l.program.is(p) {
			program = append(program, p)
		} else if slices.ContainsFunc(l.begun, func(t tree) bool { return t.is(p) }) {
			// One that can't be read any more is still what it was.
			if ends, err := n.endsWithRun(p, servers); ends || err != nil {
				roots = append(roots, p)
			}
		}
	}
	found := descend(all, slices.Concat(program, roots), func(p platform.Proc) bool {
		ends, _ := n.endsWithRun(p, servers) // one it can't tell isn't
		return ends
	})
	left = treesOf(found[len(program):])
	l.begun = join(l.begun, left)
	return left, len(program) == 0, nil
}

// followHangups settles the hangups left open, one at a time, until ctx ends.
func (n *Node) followHangups(ctx context.Context) {
	pace := time.NewTimer(0)
	defer pace.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-n.hangups.left:
		case <-pace.C:
		}
		for _, l := range n.hangups.leftOpen() {
			n.settle(ctx, l)
		}
		if len(n.hangups.leftOpen()) > 0 {
			pace.Reset(lookAgainEvery)
		}
	}
}

// settle ends what l's program left running once that has gone, and nothing
// before. While it runs, l takes in what it has begun since, unless tmux says that
// it hosts it still: tmux takes what it is asked in turn, so no hangup is coming,
// and whoever wants the run ended asks again.
func (n *Node) settle(ctx context.Context, l leftover) {
	givesUp := cantEndAll
	all, err := n.procs.List()
	if err == nil {
		givesUp = "a run attn hung up runs on, and what it began may go on after it"
		// l can be another node's, whose readings differ a little.
		l.begun = treesOf(running(all, l.begun))
		program := treesOf(running(all, []tree{l.program}))
		if len(program) == 0 {
			n.endLeft(l)
			return
		}
		l.program = program[0]
		if _, _, err = n.leftOf(&l); err == nil {
			n.hangups.put(l)
			var goesOn bool
			if goesOn, err = n.hosts(ctx, l); goesOn {
				n.hangups.forget(l.id)
				return
			}
		}
	}
	if time.Since(l.since) >= hangupWithin {
		n.log.Warn(givesUp, "run", l.run, "pid", l.program.pid, "pids", pidsOf(l.begun), "err", err)
		n.hangups.forget(l.id)
	}
}

// hosts reports whether tmux says that l's run has its program still. The error is
// why it doesn't say.
func (n *Node) hosts(ctx context.Context, l leftover) (bool, error) {
	if n.runtime == nil {
		return false, nil
	}
	asking, cancel := context.WithTimeout(ctx, lookAgainEvery)
	defer cancel()
	e, err := n.runtime.Ending(asking, l.run)
	return err == nil && e.PID == l.program.pid, err
}

// running are those of trees that run still, among all, near enough.
func running(all []platform.Proc, trees []tree) []platform.Proc {
	return slices.DeleteFunc(slices.Clone(all), func(p platform.Proc) bool {
		return !slices.ContainsFunc(trees, func(t tree) bool { return t.near(p) })
	})
}

// is reports whether p is t's process, and runs.
func (t tree) is(p platform.Proc) bool {
	return t.near(p) && p.Start.Equal(t.start)
}

// near is is for a t that another process read, or another of this one's ways to
// read it: their readings of one start can differ a little (platform.StartSlack).
func (t tree) near(p platform.Proc) bool {
	return t.pid > 0 && p.PID == t.pid && p.Start.Sub(t.start).Abs() <= platform.StartSlack && !p.Dead
}

// join is a with those of b that it lacks.
func join(a, b []tree) []tree {
	a = slices.Clip(a) // it can be a note's
	for _, t := range b {
		if !slices.ContainsFunc(a, func(was tree) bool { return was.key() == t.key() }) {
			a = append(a, t)
		}
	}
	return a
}

func pidsOf(trees []tree) []int {
	pids := make([]int, len(trees))
	for i, t := range trees {
		pids[i] = t.pid
	}
	return pids
}

func treesOf(procs []platform.Proc) []tree {
	trees := make([]tree, len(procs))
	for i, p := range procs {
		trees[i] = tree{pid: p.PID, start: p.Start}
	}
	return trees
}

// hangups notes the runs being hung up, in a file too where it has one.
type hangups struct {
	file string
	log  *slog.Logger
	left chan struct{} // cap 1: has one once a hangup is left open

	mu   sync.Mutex
	open []leftover
	last int // the last note's id
}

// notedHangup is a leftover in the file, its processes by key
// (node.ProcessKey).
type notedHangup struct {
	Run     string   `json:"run"`
	Program string   `json:"program"`
	Begun   []string `json:"begun"`
}

// newHangups is the notes kept in file, with those an earlier node left there,
// whose hangups are open.
func newHangups(file string, log *slog.Logger) *hangups {
	h := &hangups{file: file, log: log, left: make(chan struct{}, 1)}
	if file == "" {
		return h
	}
	var noted []notedHangup
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &noted)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Warn("can't read which runs an earlier attn was hanging up", "err", err)
		return h
	}
	for i, was := range noted {
		l := leftover{run: was.Run, program: treeNamed(was.Program), id: i + 1, since: time.Now()}
		for _, key := range was.Begun {
			l.begun = append(l.begun, treeNamed(key))
		}
		h.open, h.last = append(h.open, l), l.id
	}
	return h
}

// treeNamed is the process that key names; for a key that names none, the zero
// tree, which no process is.
func treeNamed(key string) tree {
	pid, start, ok := node.ParseProcessKey(key)
	if !ok {
		return tree{}
	}
	return tree{pid: pid, start: start}
}

// leftOpen are the hangups left open.
func (h *hangups) leftOpen() []leftover {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(h.open), func(l leftover) bool { return l.since.IsZero() })
}

// note notes l, about to be hung up, in place of any earlier hangup of its run,
// and returns the note's id.
func (h *hangups) note(l leftover) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.last++
	l.id, l.since = h.last, time.Time{}
	h.open = append(slices.DeleteFunc(h.open, func(was leftover) bool { return was.run == l.run }), l)
	h.save()
	return l.id
}

// leave leaves l's hangup open, from now on unless it was.
func (h *hangups) leave(l leftover) {
	if l.since.IsZero() {
		l.since = time.Now()
	}
	h.put(l)
	signal(h.left)
}

// put has l's note say what l does, unless another took its place.
func (h *hangups) put(l leftover) {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := h.at(l.id)
	if i < 0 {
		return
	}
	same := slices.Equal(h.open[i].begun, l.begun)
	h.open[i] = l
	if !same {
		h.save()
	}
}

// forget drops note id, whose hangup is over.
func (h *hangups) forget(id int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := h.at(id); i >= 0 {
		h.open = slices.Delete(h.open, i, i+1)
		h.save()
	}
}

// at is where note id is in open, -1 for one that isn't. Callers hold mu.
func (h *hangups) at(id int) int {
	return slices.IndexFunc(h.open, func(l leftover) bool { return l.id == id })
}

// save writes the notes to the file. A failure to is logged: this node goes by
// what it holds. Callers hold mu.
func (h *hangups) save() {
	if h.file == "" {
		return
	}
	noted := make([]notedHangup, len(h.open))
	for i, l := range h.open {
		noted[i] = notedHangup{Run: l.run, Program: l.program.key(), Begun: make([]string, len(l.begun))}
		for j, t := range l.begun {
			noted[i].Begun[j] = t.key()
		}
	}
	b, err := json.Marshal(noted)
	if err == nil {
		_, err = safefile.Edit(h.file, 0o600, func(safefile.File) ([]byte, error) { return b, nil }, nil)
	}
	if err != nil {
		h.log.Warn("an attn that starts now would not know what the runs being hung up began", "err", err)
	}
}
