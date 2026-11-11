package tui

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
)

// Reconnect backoff: from 250ms, doubling to 5s, and back to 250ms after a
// successful connect. Each wait is jittered.
const (
	minBackoff = 250 * time.Millisecond
	maxBackoff = 5 * time.Second
)

var errDaemonStopped = errors.New("the daemon stopped")

type stream interface {
	Next() (client.Event, error)
	Close()
}

// watcher opens a watch stream resuming after since.
type watcher func(ctx context.Context, since uint64) (stream, error)

func streams(c *client.Client) watcher {
	return func(ctx context.Context, since uint64) (stream, error) {
		s, err := c.Watch(ctx, since)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
}

// watch follows the daemon's watch stream until ctx ends, outside Update,
// sending connectedMsg on each connect, noticeMsg for each reset or change,
// and disconnectedMsg when the stream ends, fails or goes quiet. It resumes
// from the last sequence seen and never starts the daemon.
//
// It never blocks on the board: a board that has handed its terminal to attn
// attach reads nothing until it's back, and an unread stream would go quiet
// and end, leaving the daemon polling at its slowest. Unread messages
// collapse into one (mailbox), plus at most one already being delivered.
func watch(ctx context.Context, open watcher, send func(tea.Msg), clock func() time.Time) {
	pending := make(mailbox, 1)
	var delivering sync.WaitGroup
	delivering.Go(func() { pending.deliver(ctx, send) })
	defer delivering.Wait()
	backoff := minBackoff
	var since uint64
	for {
		err := follow(ctx, open, pending.put, &since, &backoff)
		if ctx.Err() != nil {
			return
		}
		pending.put(disconnectedMsg{err: cleanErr(err), at: clock()})
		select {
		case <-ctx.Done():
			return
		case <-time.After(jittered(backoff)):
		}
		backoff = min(2*backoff, maxBackoff)
	}
}

// jittered spreads a wait of d over [d/2, d], so boards that lost the same
// daemon don't all reconnect the moment it comes back.
func jittered(d time.Duration) time.Duration {
	return d/2 + rand.N(d/2+1) //nolint:gosec // G404: spreading retries needs no cryptographic randomness
}

// follow reads one connection's events until it ends and returns why.
func follow(ctx context.Context, open watcher, put func(tea.Msg), since *uint64, backoff *time.Duration) error {
	s, err := open(ctx, *since)
	if err != nil {
		return err
	}
	defer s.Close()
	put(connectedMsg{})
	*backoff = minBackoff
	for {
		ev, err := s.Next()
		if err != nil {
			return err
		}
		if ev.Type == client.EventShutdown {
			return errDaemonStopped
		}
		*since = ev.Seq
		put(noticeMsg{event: ev})
	}
}

// mailbox holds the one message, merged, that the board hasn't taken yet.
// Only watch puts to it, and only deliver takes from it.
type mailbox chan tea.Msg

// put leaves msg for the board, merged with what it hasn't taken yet.
func (b mailbox) put(msg tea.Msg) {
	for {
		select {
		case b <- msg:
			return
		default:
		}
		select {
		case old := <-b:
			msg = merge(old, msg)
		default: // deliver took it meanwhile
		}
	}
}

// deliver hands waiting messages to the board as it takes them, until ctx
// ends.
func (b mailbox) deliver(ctx context.Context, send func(tea.Msg)) {
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-b:
			send(msg)
		}
	}
}

// merge is the one message equivalent to pending then next. A connect and a
// notice each trigger a fetch, so a notice after a connect adds nothing; a
// connect after a disconnect cancels it; the first disconnect's time is
// kept. Otherwise next supersedes pending.
func merge(pending, next tea.Msg) tea.Msg {
	switch pending.(type) {
	case connectedMsg:
		if _, ok := next.(noticeMsg); ok {
			return pending
		}
	case disconnectedMsg:
		if _, ok := next.(disconnectedMsg); ok {
			return pending
		}
	}
	return next
}
