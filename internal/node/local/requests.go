package local

import (
	"slices"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

const (
	// maxHeld bounds the open requests kept of one run.
	maxHeld = 64
	// askedLead is how long before an event that shows its thread going on a
	// request must have been asked to be ended by it (harness.SettlesAsked):
	// less than you take to answer, and more than two hooks come out of order.
	askedLead = time.Second
)

// thread is who asks within a run: a conversation, or one of its subagents.
type thread struct{ session, agent string }

// request is one that stays open until an event of its thread settles it.
type request struct {
	thread
	tool, wants string
	at          time.Time
	said        harness.Signal
	event       model.HookEvent // that raised it
}

func threadOf(e model.HookEvent) thread { return thread{session: e.SessionID, agent: e.Agent} }

func requestOf(e model.HookEvent, s harness.Signal) request {
	return request{thread: threadOf(e), tool: e.Tool, wants: e.Wants, at: e.At, said: s, event: e}
}

// askedBy reports whether t asked q, by until.
func (q request) askedBy(t thread, until time.Time) bool { return q.thread == t && !q.at.After(until) }

// settles reports whether e, interpreted as s, ends q.
func settles(e model.HookEvent, s harness.Signal, q request) bool {
	switch s.Settles {
	case harness.SettlesNone:
	case harness.SettlesCall:
		return q.askedBy(threadOf(e), e.At) && q.tool == e.Tool && q.wants == e.Wants
	case harness.SettlesAsked, harness.SettlesThread:
		return q.askedBy(threadOf(e), settledUntil(e, s))
	}
	return false
}

// settledUntil is up to when the requests of its thread are over by e,
// interpreted as s, for one that settles more than a call's.
func settledUntil(e model.HookEvent, s harness.Signal) time.Time {
	if s.Settles == harness.SettlesAsked {
		return e.At.Add(-askedLead)
	}
	return e.At
}

// hold keeps the request e raised, unless its thread has gone on since: an
// event the daemon wasn't there to take arrives late.
func (g *heard) hold(e model.HookEvent, s harness.Signal) {
	if !e.At.After(g.settled[threadOf(e)]) {
		return
	}
	if len(g.held) >= maxHeld {
		g.held = slices.Delete(g.held, 0, 1)
	}
	g.held = append(g.held, requestOf(e, s))
}

// settle ends the requests that e, interpreted as s, settles.
func (g *heard) settle(e model.HookEvent, s harness.Signal) {
	switch s.Settles {
	case harness.SettlesNone:
	case harness.SettlesCall:
		g.held = slices.DeleteFunc(g.held, func(q request) bool { return settles(e, s, q) })
	case harness.SettlesAsked, harness.SettlesThread:
		g.settleUntil(threadOf(e), settledUntil(e, s))
	}
}

// settleUntil ends the requests t asked until at.
func (g *heard) settleUntil(t thread, at time.Time) {
	if !at.After(g.settled[t]) {
		return
	}
	if g.settled == nil {
		g.settled = map[thread]time.Time{}
	}
	g.settled[t] = at
	g.held = slices.DeleteFunc(g.held, func(q request) bool { return q.askedBy(t, at) })
}

// asking is the open request that has waited longest in r, whose record is of
// recorded. One asked in another conversation, or before r began, went with
// the thread that asked it. The conversation's own is over too once its record
// is newer, since nothing is recorded while it waits; a subagent's isn't, as
// the conversation goes on without it.
func (g *heard) asking(r node.Run, recorded time.Time) (request, bool) {
	i := slices.IndexFunc(g.held, func(q request) bool {
		return q.session == r.Conversation.SessionID && !q.at.Before(r.StartedAt) && (q.agent != "" || !recorded.After(q.at))
	})
	if i < 0 {
		return request{}, false
	}
	return g.held[i], true
}

// hearStopped ends the requests of each subagent the harness says has stopped,
// by its id. Callers hold mu.
func (w *watch) hearStopped(stopped map[string]time.Time) {
	if len(stopped) == 0 {
		return
	}
	for _, g := range w.heard {
		for _, q := range slices.Clone(g.held) {
			if at, ok := stopped[q.agent]; ok && q.agent != "" {
				g.settleUntil(q.thread, at)
			}
		}
	}
}

// leaveRequests spools the requests still open, for the node that starts next:
// nothing else tells it that an agent waits for you, since its harness reports
// a request once. What comes meanwhile is spooled too, and settles them then.
// A request loses what it wants, as any event on disk does, so it ends as its
// thread goes on, not as its call has run.
func (n *Node) leaveRequests() {
	if n.spool.Path == "" {
		return
	}
	var open []model.HookEvent
	n.mu.Lock()
	for _, w := range n.watches {
		for key := range w.byProcess {
			if g := w.heard[key]; g != nil {
				for _, q := range g.held {
					open = append(open, q.event)
				}
			}
		}
		for _, u := range w.unclaimed {
			if u.signal.Held {
				open = append(open, u.event)
			}
		}
	}
	n.mu.Unlock()
	for _, e := range open {
		if err := n.spool.Append(e); err != nil {
			n.log.Warn("a request still open is lost with this node", "harness", e.HarnessOf(), "err", err)
		}
	}
}
