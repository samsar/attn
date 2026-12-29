package local

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/safefile"
)

// A reply on a harness's queue (harness.Queues) stays there until the harness
// takes it. So the node, which put it there, follows it until it is off the
// queue: taken, as the harness's hooks say, or taken back, whatever becomes of
// who asked for it. Each is noted in a file before it is put there: a node that
// stops leaves them to the next, which hears first what the hooks spooled
// meanwhile. No reply is ever put on a queue twice.

const (
	// takeBackIn bounds one taking back of a reply.
	takeBackIn = 20 * time.Second
	// raceIn is how long the hooks may still say that the harness took a reply
	// taken back: it takes one as it begins the turn, not before.
	raceIn = 3 * time.Second
	// tellIn is how long they may take to say so of one that left the queue: a
	// harness can compact the conversation before it runs them.
	tellIn = time.Minute
	// takeBackTries is how often the node tries to take back a reply,
	// takeBackAgain apart, before it says that it couldn't. It then tries again
	// every takeBackEvery, until the reply is takeBackFor old. A node that finds
	// one older than that has those tries too, as the first may fail for no more
	// than a host still starting.
	takeBackTries = 3
	takeBackAgain = 3 * time.Second
	takeBackEvery = time.Minute
	takeBackFor   = 24 * time.Hour
	// keepReplyEnd is how long a reply that ended is kept, for whoever asked for
	// it to read how (node.Snapshot's Replies): long enough for a Mac that slept
	// or lost the way here meanwhile. keepReplyEnds is the most kept, and
	// forgetEvery how often those past either are looked for.
	keepReplyEnd  = 24 * time.Hour
	keepReplyEnds = 100
	forgetEvery   = time.Minute
)

// offQueue is how a reply is known to be off its queue.
type offQueue string

const (
	offTakenBack offQueue = "taken_back" // the node took it off
	offLeft      offQueue = "left"       // it wasn't there to take
	offNever     offQueue = "never"      // it was never put there
)

// queuedReply is a reply the node put on a harness's queue, or was about to; it
// never holds the text.
type queuedReply struct {
	Harness string `json:"harness"`
	Session string `json:"session"`
	// Run and Key are the id and key of the run it is for.
	Run string `json:"run"`
	Key string `json:"key"`
	// Reply is its sender's id for it, and ID its name on the queue. Hash is its
	// words' (model.PromptHash).
	Reply string    `json:"reply"`
	ID    string    `json:"id"`
	Hash  string    `json:"hash"`
	At    time.Time `json:"at"`
	// Off is "" while it may be on the queue.
	Off offQueue `json:"off,omitempty"`
	// End is how it ended, at EndedAt; "" while the node waits for that.
	End     node.ReplyOutcome `json:"end,omitempty"`
	EndedAt time.Time         `json:"ended_at,omitzero"`
	// TakenAt is when the harness took it, once the hooks said so.
	TakenAt time.Time `json:"taken_at,omitzero"`

	// said is what the hooks said of it, ReplyTaken or ReplyPassed, and news is
	// signalled as they do. due: the node is to follow it.
	said node.ReplyOutcome
	news chan struct{}
	due  bool
}

// open reports whether the node still follows r.
func (r *queuedReply) open() bool { return r.End == "" || r.Off == "" }

// replyQueue holds the replies the node put on queues, oldest first, as its file
// does; with none, they are kept in memory alone.
type replyQueue struct {
	file string
	log  *slog.Logger
	due  chan struct{} // cap 1: a reply is due

	mu      sync.Mutex
	replies []*queuedReply
}

// newReplyQueue is the queue kept in file, with what an earlier node left there
// due. How a reply ended there is kept afresh, since whoever asked for it may not
// have read it yet.
func newReplyQueue(file string, log *slog.Logger) *replyQueue {
	q := &replyQueue{file: file, log: log, due: make(chan struct{}, 1)}
	if file == "" {
		return q
	}
	b, err := os.ReadFile(file)
	if err == nil {
		err = json.Unmarshal(b, &q.replies)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		q.replies = nil
		log.Warn("can't read which replies an earlier node left on a harness's queue", "err", err)
	}
	// A null in the file reads as no reply at all.
	q.replies = slices.DeleteFunc(q.replies, func(r *queuedReply) bool { return r == nil })
	for _, r := range q.replies {
		r.news, r.due = make(chan struct{}, 1), r.open()
		if r.End == node.ReplyTaken {
			r.said = node.ReplyTaken
		}
		if r.End != "" {
			r.EndedAt = time.Now()
		}
	}
	return q
}

// kept is the replies less those past keeping, each ended keepReplyEnd ago, or
// with keepReplyEnds ended ones after it. Callers hold mu.
func (q *replyQueue) kept() []*queuedReply {
	kept, ended := slices.Clone(q.replies), 0
	for i, r := range slices.Backward(q.replies) {
		if !r.open() {
			if ended++; ended > keepReplyEnds || time.Since(r.EndedAt) > keepReplyEnd {
				kept = slices.Delete(kept, i, i+1)
			}
		}
	}
	return kept
}

// forget drops the replies past keeping.
func (q *replyQueue) forget() {
	q.mu.Lock()
	past := len(q.kept()) < len(q.replies)
	q.mu.Unlock()
	if past {
		q.change(func() {})
	}
}

// save writes the replies to the file, less those past keeping. Callers hold mu.
func (q *replyQueue) save() error {
	q.replies = q.kept()
	if q.file == "" {
		return nil
	}
	b, err := json.Marshal(q.replies)
	if err != nil {
		return fmt.Errorf("write down the replies on a queue: %w", err)
	}
	if _, err := safefile.Edit(q.file, 0o600, func(safefile.File) ([]byte, error) { return b, nil }, nil); err != nil {
		return fmt.Errorf("write down the replies on a queue: %w", err)
	}
	return nil
}

// change makes change to the replies and saves them. A failure to save is
// logged: this node goes by what it holds.
func (q *replyQueue) change(change func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	change()
	if err := q.save(); err != nil {
		q.log.Warn("a node that starts now would not know how the replies on a queue stand", "err", err)
	}
}

// add notes r, about to be put on its queue. On an error it mustn't be.
func (q *replyQueue) add(r *queuedReply) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.replies = append(q.replies, r)
	err := q.save()
	if err != nil {
		q.replies = q.replies[:len(q.replies)-1]
	}
	return err
}

// drop forgets r, which nobody can say any more of.
func (q *replyQueue) drop(r *queuedReply) {
	q.change(func() {
		q.replies = slices.DeleteFunc(q.replies, func(other *queuedReply) bool { return other == r })
	})
}

// follow makes r due.
func (q *replyQueue) follow(r *queuedReply) {
	q.mu.Lock()
	r.due = true
	q.mu.Unlock()
	signal(q.due)
}

// takeDue returns the replies due, each once.
func (q *replyQueue) takeDue() []*queuedReply {
	q.mu.Lock()
	defer q.mu.Unlock()
	var due []*queuedReply
	for _, r := range q.replies {
		if r.due {
			r.due = false
			due = append(due, r)
		}
	}
	return due
}

// hear takes in e, which says that its session took a prompt: the first reply on
// its queue that is it. Any other there was passed over.
func (q *replyQueue) hear(e model.HookEvent, is func(*queuedReply) bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	taken := false
	for _, r := range q.replies {
		if r.Harness != e.HarnessOf() || r.Session != e.SessionID || e.At.Before(r.At) || !r.open() || r.said == node.ReplyTaken {
			continue
		}
		r.said = node.ReplyPassed
		if !taken && is(r) {
			r.said, r.TakenAt, taken = node.ReplyTaken, e.At, true
		}
		signal(r.news)
	}
}

// heard is what the hooks said of r, if anything.
func (q *replyQueue) heard(r *queuedReply) node.ReplyOutcome {
	q.mu.Lock()
	defer q.mu.Unlock()
	return r.said
}

// await waits until the hooks say r was taken, or any of enough, at most until
// at or ctx's end, and returns what they said last.
func (q *replyQueue) await(ctx context.Context, r *queuedReply, at time.Time, enough ...node.ReplyOutcome) node.ReplyOutcome {
	late := time.NewTimer(time.Until(at))
	defer late.Stop()
	for {
		said := q.heard(r)
		if said == node.ReplyTaken || slices.Contains(enough, said) {
			return said
		}
		select {
		case <-r.news:
		case <-late.C:
			return q.heard(r)
		case <-ctx.Done():
			return said
		}
	}
}

// ends adds how each reply ended to out, by its run's key.
func (q *replyQueue) ends(out map[string][]node.ReplyEnd) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, r := range q.replies {
		if r.End != "" {
			out[r.Key] = append(out[r.Key], node.ReplyEnd{ID: r.Reply, How: r.End, TakenAt: r.TakenAt})
		}
	}
}

// enqueue puts reply on the queue that h, run's harness, keeps for its
// conversation, and leaves it to followReplies. One refused is kept as unsent, for
// a sender the answer doesn't reach.
func (n *Node) enqueue(ctx context.Context, h harness.Queues, run node.Run, reply node.Reply) error {
	if run.Conversation.SessionID == "" {
		return node.ErrNotBegun
	}
	r := &queuedReply{
		Harness: run.Harness, Session: run.Conversation.SessionID, Run: run.RunID, Key: run.Key, Reply: reply.ID,
		ID: "attn-" + rand.Text(), Hash: model.PromptHash(reply.Text), At: time.Now(), news: make(chan struct{}, 1),
	}
	if err := n.replies.add(r); err != nil {
		return err
	}
	err := n.signedOut(ctx, r.Harness)
	if err == nil {
		n.inLogin(ctx)
		err = h.Enqueue(ctx, r.Session, r.ID, reply.Text)
	}
	switch {
	case err == nil:
		n.log.Info("put a reply on a harness's queue", "run", r.Run, "harness", r.Harness)
	case errors.Is(err, node.ErrMaybeTyped):
		n.log.Warn("can't tell whether a reply is on a harness's queue", "run", r.Run, "harness", r.Harness, "err", err)
	default:
		n.replies.change(func() { r.Off, r.End, r.EndedAt = offNever, node.ReplyUnsent, time.Now() })
		signal(n.changed)
		return err
	}
	n.replies.follow(r)
	return err
}

// followReplies follows each reply on a queue until ctx ends, once the node has
// observed: by then it has heard the hooks spooled before it began.
func (n *Node) followReplies(ctx context.Context, observed <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-observed:
	}
	var following sync.WaitGroup
	defer following.Wait()
	forget := time.NewTicker(forgetEvery)
	defer forget.Stop()
	for {
		for _, r := range n.replies.takeDue() {
			following.Go(func() { n.followReply(ctx, r) })
		}
		select {
		case <-ctx.Done():
			return
		case <-n.replies.due:
		case <-forget.C:
			n.replies.forget()
		}
	}
}

// followReply waits for r to be taken, and records how it ended: taken back when
// it isn't in time, or another prompt was. One taken by its words is looked for on
// the queue too, since you may have typed them there yourself, which leaves it to
// be taken a second time. Cut short by ctx, it leaves r to the next node.
func (n *Node) followReply(ctx context.Context, r *queuedReply) {
	said := n.replies.await(ctx, r, r.At.Add(node.QueueWait), node.ReplyPassed)
	if said == node.ReplyTaken {
		n.endReply(r, node.ReplyTaken)
		if w := n.watchOf(r.Harness); w != nil && w.rules.NamesQueued {
			n.replies.change(func() { r.Off = offLeft }) // it was this very one
		}
	}
	if !n.takeBack(ctx, r) || said == node.ReplyTaken {
		return
	}
	end, wait := node.ReplyNotTaken, raceIn
	switch {
	case r.Off == offLeft:
		end, wait = node.ReplyUntold, tellIn
	case said == node.ReplyPassed:
		end = node.ReplyPassed
	}
	if n.replies.await(ctx, r, time.Now().Add(wait)) == node.ReplyTaken {
		end = node.ReplyTaken
	} else if ctx.Err() != nil {
		return
	}
	n.endReply(r, end)
}

// takeBack sees r off its queue, trying again while it can't tell, and reports
// whether it is: not when ctx ended first, or it gave up on r.
func (n *Node) takeBack(ctx context.Context, r *queuedReply) bool {
	for try := 1; ctx.Err() == nil && r.Off == ""; try++ {
		on, err := n.dequeue(ctx, r)
		switch {
		case err == nil && on:
			n.replies.change(func() { r.Off = offTakenBack })
			n.log.Info("took a reply off its harness's queue", "run", r.Run, "harness", r.Harness, "end", r.End)
			continue
		case err == nil:
			n.replies.change(func() { r.Off = offLeft })
			continue
		case ctx.Err() != nil:
			continue
		case try >= takeBackTries && time.Since(r.At) > takeBackFor:
			n.log.Warn("gave up taking a reply off its harness's queue, which may still take it", "run", r.Run, "harness", r.Harness, "err", err)
			n.replies.drop(r)
			return false
		}
		again := takeBackAgain
		if try >= takeBackTries {
			again = takeBackEvery
		}
		if try == takeBackTries {
			if r.End == "" {
				n.endReply(r, node.ReplyStuck)
			}
			n.log.Warn("can't take a reply off its harness's queue; trying again until it can", "run", r.Run, "harness", r.Harness, "end", r.End, "err", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(again):
		}
	}
	return r.Off != ""
}

// dequeue asks r's harness once to take it off its queue.
func (n *Node) dequeue(ctx context.Context, r *queuedReply) (bool, error) {
	h, ok := part[harness.Queues](n, r.Harness)
	if !ok {
		return false, fmt.Errorf("this node doesn't run %s", r.Harness)
	}
	ctx, cancel := context.WithTimeout(ctx, takeBackIn)
	defer cancel()
	n.inLogin(ctx)
	return h.Dequeue(ctx, r.Session, r.ID)
}

// endReply records that r ended so, for Snapshot. What the harness took stays
// taken.
func (n *Node) endReply(r *queuedReply, how node.ReplyOutcome) {
	if r.End == how || r.End == node.ReplyTaken {
		return
	}
	n.replies.change(func() { r.End, r.EndedAt = how, time.Now() })
	n.log.Debug("how a reply on a queue ended", "run", r.Run, "harness", r.Harness, "how", how)
	signal(n.changed)
}
