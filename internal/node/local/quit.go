package local

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/samsar/attn/internal/runtime/tmux"
)

// Ending a hosted run whose harness quits on ctrl+c (harness.Quits). It can
// take seconds, in which nothing else may wait, so Stop hands the run over and
// the node ends each on its own. A node that stops first leaves the run to the
// next, whose caller asks for it again.

// quits are the runs being ended so, by run id.
type quits struct {
	begun chan struct{} // cap 1: due has one

	mu     sync.Mutex
	due    []quitting
	ending map[string]bool // those due, and those under way
}

// quitting is a run to end: the server that hosts it, and its program, the
// process of its pane, or why the node couldn't tell which that is. begun is
// what that was seen to begin while ctrl+c was pressed at it.
type quitting struct {
	run     string
	host    tmux.Host
	program tree
	unknown error
	begun   []tree
}

// errTmuxWent is that attn's tmux ended, but not by attn, as attn ended a run.
var errTmuxWent = errors.New("attn's tmux went as attn ended a run of its")

func newQuits() *quits { return &quits{begun: make(chan struct{}, 1), ending: map[string]bool{}} }

// has reports whether run is being ended.
func (q *quits) has(run string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.ending[run]
}

// begin hands r over to be ended, unless it is already.
func (q *quits) begin(r quitting) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ending[r.run] {
		return
	}
	q.ending[r.run] = true
	q.due = append(q.due, r)
	signal(q.begun)
}

// take takes the runs handed over since it last did.
func (q *quits) take() []quitting {
	q.mu.Lock()
	defer q.mu.Unlock()
	due := q.due
	q.due = nil
	return due
}

// end notes that run ended, or that ending it failed: asked again, it is ended
// anew.
func (q *quits) end(run string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.ending, run)
}

// followQuits ends the runs that Stop hands over, each on its own, until ctx
// ends.
func (n *Node) followQuits(ctx context.Context) {
	var ending sync.WaitGroup
	defer ending.Wait()
	for {
		for _, r := range n.quits.take() {
			ending.Go(func() { n.endRun(ctx, r) })
		}
		select {
		case <-ctx.Done():
			return
		case <-n.quits.begun:
		}
	}
}

// endRun has r quit, and looks at once at what that changed.
func (n *Node) endRun(ctx context.Context, r quitting) {
	err := n.quit(ctx, r, 0, func() error { return n.runtime.Kill(ctx, r.run) })
	if ctx.Err() != nil {
		return
	}
	if err != nil && !errors.Is(err, errTmuxWent) {
		n.log.Warn("can't hang up a run attn ends", "run", r.run, "err", err)
	}
	n.quits.end(r.run)
	signal(n.kick)
}

// quit presses ctrl+c at r, at its process pid alone unless that is 0, every
// tmux.QuitEvery until it has quit, and after tmux.QuitWithin hangs it up, as
// closing does. Where attn's tmux goes first, which hangs it up too, it ends what
// that leaves, and returns errTmuxWent.
func (n *Node) quit(ctx context.Context, r quitting, pid int, closing func() error) error {
	began := time.Now()
	pressing, cancel := context.WithTimeout(ctx, tmux.QuitWithin)
	defer cancel()
	limit, _ := pressing.Deadline()
	pace := time.NewTicker(tmux.QuitEvery)
	defer pace.Stop()
	var (
		pressedAny bool
		refused    error // the last press, if tmux refused it or didn't answer
	)
	// By the clock too: pressing says a little late that it is over.
	for pressing.Err() == nil && time.Now().Before(limit) {
		// Read now, as nothing tells once tmux, and the program with it, has gone.
		if begun, _, err := n.begunBy(r.program); err == nil {
			r.begun = join(r.begun, begun)
		}
		pressed := time.Now()
		err := n.runtime.Interrupt(pressing, r.run, pid)
		if n.tmuxWent(err, r.host) {
			n.log.Warn("attn's tmux went as attn ended a run", "run", r.run)
			return errors.Join(errTmuxWent, n.hangUp(r, func() error { return nil }))
		}
		if n.hasQuit(err, r.host) {
			if pressedAny {
				n.log.Info("a run quit on ctrl+c", "run", r.run, "took", time.Since(began).Round(time.Millisecond).String())
			}
			return nil
		}
		pressedAny = pressedAny || err == nil
		// One cut short by the limit as it began says nothing of tmux.
		if time.Now().Before(limit) || time.Since(pressed) >= tmux.QuitEvery {
			refused = err
		}
		select {
		case <-pressing.Done():
		case <-pace.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	attrs := []any{"run", r.run, "after", tmux.QuitWithin.String()}
	if refused != nil {
		attrs = append(attrs, "err", refused)
	}
	n.log.Warn("a run attn ends didn't quit on ctrl+c; hanging up", attrs...)
	return n.hangUp(r, closing)
}

// hasQuit reports whether err, the runtime's of a run that host hosts, says
// that the run is gone, or runs another process. No answer says that only once
// host is gone, as attn ends one that hosts nothing.
func (n *Node) hasQuit(err error, host tmux.Host) bool {
	switch {
	case errors.Is(err, tmux.ErrNoSession), errors.Is(err, tmux.ErrReplaced):
		return true
	case errors.Is(err, tmux.ErrNoServer):
		gone, gerr := n.ServerGone(serverName(host))
		return gerr == nil && gone
	}
	return false
}

// tmuxWent reports whether err, the runtime's of a run that host hosts, says that
// host has ended, but not by attn, which ends one that hosts nothing: the run had
// quit by then.
func (n *Node) tmuxWent(err error, host tmux.Host) bool {
	return errors.Is(err, tmux.ErrNoServer) && n.hasQuit(err, host) && n.emptied.Load() != serverName(host)
}
