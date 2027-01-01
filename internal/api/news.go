package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// The chief hears of its agents, and once a week that what you typed in all your
// sessions is there to learn from (review.go). RunNews types what the state has for the desk
// (state.WakeStep) at its prompt, starting the desk where none runs. The state
// knows when the desk could take it; what may be typed there, unsent, only the
// terminal knows, which RunNews asks first. Where that can't say that nothing is,
// the news waits, and the chief's view says on what.

// errDeskOpens is a desk that began and whose Claude attn doesn't see yet.
var errDeskOpens = errors.New("the desk hasn't opened yet")

// asking is what the desk was seen asking, as RunNews keeps it: in which run,
// since when, and whether nothing was typed at its prompt then.
type asking struct {
	run   string
	since time.Time
	empty bool
}

// RunNews tells the chief's desk what it hasn't heard of its agents until ctx
// ends. It looks after every poll, and when news may be due.
func (s *Server) RunNews(ctx context.Context) {
	if s.opts.Chief == nil || s.opts.Terminals == nil {
		return
	}
	var asked asking
	for {
		asked = s.watchAsking(ctx, asked)
		wait := maxTimerWait // a longer one would end late after a sleep
		if next := s.tellNews(ctx); !next.IsZero() {
			wait = min(max(next.Sub(s.opts.Now()), 0), maxTimerWait)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.newsSoon:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// tellNews tells the desk what there is to tell now, and returns when to look
// again though nothing changed, zero for whenever. With chief: off it tells
// nothing, a desk that runs on included.
func (s *Server) tellNews(ctx context.Context) time.Time {
	if s.opts.Chief.Off() {
		s.opts.State.WakeHeld(s.opts.Now())
		return time.Time{}
	}
	s.offerReview(ctx)
	step := s.opts.State.WakeStep(s.opts.Now())
	switch {
	case step.Start:
		s.startDeskForNews(ctx)
		s.hub.publish(s.opts.State.Seq())
	case step.Run != "":
		again := s.typeNews(ctx, step)
		s.hub.publish(s.opts.State.Seq())
		return again
	case step.Next.IsZero():
		// The desk is at a turn, or there is no news.
		s.opts.State.WakeHeld(s.opts.Now())
	}
	return step.Next
}

// typeNews types the news at the prompt of the desk's run, once surely nothing
// is typed there and no terminal showing it is in use.
func (s *Server) typeNews(ctx context.Context, step state.WakeStep) time.Time {
	rest := node.Rest{Prompted: step.Prompted, Quiet: state.KeysQuiet}
	looking, cancel := context.WithTimeout(ctx, deskWait)
	err := s.opts.Terminals.AtRest(looking, step.Run, rest)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Debug("the news for the chief waits", "err", err)
		}
		return s.opts.State.WakeWaits(newsWaits(err), s.opts.Now())
	}
	begun, ok := s.opts.State.BeginWake(step.Run, s.opts.Now())
	if !ok {
		return time.Time{}
	}
	s.working.Add(1)
	defer s.working.Add(-1)
	// A daemon that stops finishes what it types.
	op, err := s.typeReply(context.WithoutCancel(ctx), begun, func(ctx context.Context, run string, r node.Reply) error {
		return s.opts.Terminals.SendAtRest(ctx, run, r.Text, rest)
	})
	switch {
	case err != nil:
		s.log.Error("record telling the chief's desk of its agents", "operation", begun.Op.ID, "err", err)
	case op.State == model.OperationFailed:
		s.log.Warn("attn couldn't tell the chief's desk of its agents; it tries again", "operation", op.ID, "why", op.Detail)
	default:
		s.log.Info("told the chief's desk of its agents", "operation", op.ID, "run", step.Run)
	}
	return time.Time{}
}

// newsWaits is what the news waits for, in words that follow "waits for", where
// the desk's terminal gave err; "" for its moment.
func newsWaits(err error) string {
	switch {
	case errors.Is(err, node.ErrAttached):
		return "you to leave the desk, or 2 minutes without a key there"
	case errors.Is(err, node.ErrTyped):
		return state.WaitsSent
	case errors.Is(err, node.ErrNotReady), errors.Is(err, node.ErrNoRun), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return ""
	}
	return "attn's tmux, which said: " + firstLine(err.Error())
}

// startDeskForNews starts the desk to tell it, one start at a time with attn
// chief's: its last conversation resumed, else a new one. Whatever comes of one,
// the next waits, longer each time (state.StartsDesk).
func (s *Server) startDeskForNews(ctx context.Context) {
	s.chiefMu.Lock()
	defer s.chiefMu.Unlock()
	if !s.opts.State.StartsDesk(s.opts.Now()) {
		return // it was started meanwhile
	}
	s.working.Add(1)
	defer s.working.Add(-1)
	switch err := s.wakeDesk(ctx); {
	case err == nil:
		s.opts.State.DeskStarted("", s.opts.Now())
	case ctx.Err() != nil:
	case errors.Is(err, errDeskOpens):
		s.opts.State.DeskStarted("the desk, which hasn't opened yet: attn chief shows what it waits at", s.opts.Now())
	default:
		s.log.Warn("attn couldn't start the chief's desk to tell it of its agents; it tries again later", "err", firstLine(err.Error()))
		s.opts.State.DeskStarted("the desk, which attn couldn't start: "+wakeStartWords(err), s.opts.Now())
	}
}

// wakeDesk starts the desk to tell it something; errDeskOpens where one began
// already, and only its Claude isn't seen yet.
func (s *Server) wakeDesk(ctx context.Context) error {
	if err := s.opts.Chief.Check(); err != nil {
		return err
	}
	desk, err := s.opts.State.Chief()
	if err != nil {
		return fmt.Errorf("read the chief's desk: %w", err)
	}
	if desk.Run != nil {
		return errDeskOpens
	}
	starting, cancel := context.WithTimeout(ctx, resumeWait)
	defer cancel()
	s.opts.State.DeskBegan()
	key := fmt.Sprintf("news:%d", s.opts.Now().UnixMilli())
	if desk.Desk != nil && desk.Desk.SessionID != "" {
		err = s.resumeEarlier(starting, key, desk.Desk.ID, nil)
	} else {
		_, err = s.startNewDesk(starting, key, nil)
	}
	s.Sync()
	return err
}

// wakeStartWords is why the desk didn't start to be told, for the chief's view.
func wakeStartWords(err error) string {
	if errors.Is(err, node.ErrExited) {
		return "its " + model.HarnessWord(model.HarnessClaude) + " exited as it started; attn chief starts it"
	}
	return chiefStartWords(err)
}

// watchAsking has the desk's terminal take what is typed while the desk asks
// something as the answer, not as words at its prompt, where nothing was typed
// there as it began to ask. It returns what the desk asks now.
func (s *Server) watchAsking(ctx context.Context, asked asking) asking {
	d, ok := s.opts.State.DeskTyping()
	if !ok {
		return asked
	}
	looking, cancel := context.WithTimeout(ctx, deskWait)
	defer cancel()
	switch {
	case d.Asks && asked.run == d.Run && asked.since.Equal(d.Since):
		return asked
	case d.Asks:
		empty, err := s.opts.Terminals.Empty(looking, d.Run, d.Prompted, d.Since)
		if err != nil {
			s.log.Debug("can't tell what is typed at the chief's desk's prompt", "err", err)
		}
		return asking{run: d.Run, since: d.Since, empty: err == nil && empty}
	case asked.empty && asked.run == d.Run:
		if err := s.opts.Terminals.Answered(looking, d.Run, d.Since); err != nil {
			s.log.Debug("can't tell the chief's desk's terminal that it was answered", "err", err)
		}
	}
	return asking{}
}
