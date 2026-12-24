package api

import (
	"context"
	"sync"

	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// lookAtUnexited looks at each process attn ended that hasn't exited in time,
// by itself, right before an answer that names it to you with the command that
// ends it: the last poll may be seconds old, and a pid is given to another
// process once its own has gone. Only the answers that name one ask, and there
// is seldom one to look at. A host that takes too long leaves its processes
// unnamed.
func (s *Server) lookAtUnexited(ctx context.Context) {
	unexited := s.opts.State.Unexited()
	if len(unexited) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.RefreshTimeout)
	defer cancel()
	var looks sync.WaitGroup // at once, so that a slow host delays no other's
	for _, u := range unexited {
		looks.Go(func() {
			gone, err := s.processGone(ctx, u)
			if err != nil {
				s.log.Debug("can't look at a process attn ended", "request_id", requestID(ctx), "run", u.Run, "pid", u.PID, "err", err)
			}
			s.opts.State.SawUnexited(u, gone, err)
		})
	}
	looks.Wait()
}

// processGone asks u's host whether u no longer runs, until ctx ends. The call
// itself takes no context, so one ctx gave up on ends in its own time, 10 s at
// most.
func (s *Server) processGone(ctx context.Context, u state.Unexited) (bool, error) {
	n, ok := s.hostNode(u.Host)
	if !ok {
		return false, node.ErrNotAnswering
	}
	type answer struct {
		gone bool
		err  error
	}
	answers := make(chan answer, 1)
	go func() {
		gone, err := n.ServerGone(node.ServerName(u.PID, u.Start))
		answers <- answer{gone, err}
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case a := <-answers:
		return a.gone, a.err
	}
}
