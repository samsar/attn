package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// queuer is a plugin that keeps a queue for each session, as Codex does.
type queuer struct {
	*plugin

	qmu   sync.Mutex
	queue []queuedText
	// added counts what was ever put there. addErr is what Enqueue says, having
	// put the text there when it wraps node.ErrMaybeTyped, and dequeueErr what
	// Dequeue does, doing nothing. slow has Enqueue answer only as its ctx ends.
	added              int
	addErr, dequeueErr error
	slow               bool
	asked              int
	// names: its events name what it takes off its queue, as OpenCode's do.
	names bool
}

func (q *queuer) Rules() harness.Rules {
	rules := q.plugin.Rules()
	rules.NamesQueued = q.names
	return rules
}

type queuedText struct{ session, id, text string }

func (q *queuer) Enqueue(ctx context.Context, session, id, text string) error {
	if q.slow {
		<-ctx.Done()
	}
	q.qmu.Lock()
	defer q.qmu.Unlock()
	if q.addErr == nil || errors.Is(q.addErr, node.ErrMaybeTyped) {
		q.queue, q.added = append(q.queue, queuedText{session, id, text}), q.added+1
	}
	return q.addErr
}

func (q *queuer) Dequeue(_ context.Context, session, id string) (bool, error) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	q.asked++
	if q.dequeueErr != nil {
		return false, q.dequeueErr
	}
	was := len(q.queue)
	q.queue = slices.DeleteFunc(q.queue, func(t queuedText) bool { return t.session == session && t.id == id })
	return len(q.queue) < was, nil
}

// takes has the harness take the next message off its queue.
func (q *queuer) takes() {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	q.queue = q.queue[1:]
}

func (q *queuer) fails(add, dequeue error) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	q.addErr, q.dequeueErr = add, dequeue
}

func (q *queuer) holds() (now, ever int) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	return len(q.queue), q.added
}

// there is a queuer on a host: where the login shell puts it, which it can't be
// asked anything before it is told, and signed in as auth says.
type there struct {
	*queuer
	found atomic.Bool
	auth  func(context.Context) (harness.Auth, error)
	auths atomic.Int32
}

func (h *there) Login([]string) { h.found.Store(true) }

func (h *there) Auth(ctx context.Context, _ []string, _ harness.Reason) (harness.Auth, error) {
	h.auths.Add(1)
	return h.auth(ctx)
}

var errNotFound = errors.New("there is no plugin on the login PATH")

func (h *there) Enqueue(ctx context.Context, session, id, text string) error {
	if !h.found.Load() {
		return errNotFound
	}
	return h.queuer.Enqueue(ctx, session, id, text)
}

func (h *there) Dequeue(ctx context.Context, session, id string) (bool, error) {
	if !h.found.Load() {
		return false, errNotFound
	}
	return h.queuer.Dequeue(ctx, session, id)
}

const (
	queuedSession = "q1"
	queuedRunKey  = "pid:4343:1000000"
)

// queueing is a node over a queuer whose run r-1 is in its runtime: a host's,
// over on, where that is set.
type queueing struct {
	t     *testing.T
	h     *queuer
	on    *there
	rt    *fakeRuntime
	logs  *syncBuffer
	file  string
	spool string
	n     *Node
	stop  func()
}

func newQueueing(t *testing.T) *queueing {
	t.Helper()
	return newQueueingOn(t, nil)
}

// newQueueingOn is newQueueing on a host whose harness auth signs in; nil for
// this Mac's node.
func newQueueingOn(t *testing.T, auth func(context.Context) (harness.Auth, error)) *queueing {
	t.Helper()
	q := &queueing{t: t, h: &queuer{plugin: &plugin{installed: true}}, logs: &syncBuffer{}}
	if auth != nil {
		q.on = &there{queuer: q.h, auth: auth}
	}
	dir := t.TempDir()
	q.file, q.spool = filepath.Join(dir, "replies.json"), filepath.Join(dir, "hooks.jsonl")
	q.rt = &fakeRuntime{sessions: []tmux.Session{{ID: "r-1", PID: 4343}}}
	run := pluginRun(queuedSession, model.ActivityNeedsYou, model.BecauseTurnDone, time.Now())
	run.Key, run.PID, run.StartedAt, run.Pane = queuedRunKey, 4343, time.UnixMicro(1000000), node.Pane{}
	run.Terminal = model.TerminalTmux
	q.h.set(run)
	q.start()
	t.Cleanup(func() { q.stop() })
	return q
}

// start runs a node, as the next one after one stopped.
func (q *queueing) start() {
	q.t.Helper()
	o, hs := Options{
		Host: "test-mac", Runtime: q.rt, Replies: q.file, Spool: q.spool,
		Log: slog.New(slog.NewTextHandler(q.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}, harness.NewRegistry(q.h)
	if q.on != nil {
		q.on.found.Store(false)
		o.Served, hs = served(nil), harness.NewRegistry(q.on)
	}
	q.n = New(hs, o)
	ctx, cancel := context.WithCancel(q.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = q.n.Run(ctx)
	}()
	q.stop = func() { cancel(); <-done }
	synctest.Wait()
}

func (q *queueing) send(text string) error { return q.sendAs("o-1", text) }

// sendAs sends text under id, its sender's own for it.
func (q *queueing) sendAs(id, text string) error {
	q.t.Helper()
	return q.n.Send(q.t.Context(), "r-1", node.Reply{ID: id, Text: text})
}

// prompt is the hook event of the run taking text as a prompt, now.
func (*queueing) prompt(text string) model.HookEvent {
	e := pluginEvent(fmt.Sprintf("%s at %d", text, time.Now().UnixNano()), "started", queuedSession, time.Now())
	e.PromptHash = model.PromptHash(text)
	return e
}

func (q *queueing) prompted(text string) {
	q.n.Ingest(q.prompt(text))
	synctest.Wait()
}

// wait lets d pass.
func wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// ended is how the node says each reply to the run ended, oldest first.
func (q *queueing) ended() string {
	q.t.Helper()
	var ends []string
	for key, replies := range q.n.Snapshot().Replies {
		if key != queuedRunKey {
			q.t.Errorf("a reply ended on %q", key)
		}
		for _, r := range replies {
			ends = append(ends, string(r.How))
		}
	}
	return strings.Join(ends, " ")
}

// is checks how the run's replies ended and that left are still on its queue.
func (q *queueing) is(when, ended string, left int) {
	q.t.Helper()
	if got := q.ended(); got != ended {
		q.t.Errorf("%s: ended %q, want %q", when, got, ended)
	}
	if now, _ := q.h.holds(); now != left {
		q.t.Errorf("%s: %d left on the queue, want %d", when, now, left)
	}
}

// A reply for a harness that keeps a queue goes there, and is followed until it
// is off it: every way that can go, a second at a time.
func TestQueuedReply(t *testing.T) {
	const just = time.Millisecond
	busy := errors.New("the app-server is busy")
	for _, tt := range []struct {
		name string
		run  func(q *queueing)
	}{
		{"taken", func(q *queueing) {
			wait(8 * time.Second)
			q.is("before", "", 1)
			q.h.takes()
			q.prompted("yes")
			q.is("at once", "taken", 0)
		}},
		{"taken, its words respaced", func(q *queueing) {
			q.h.takes()
			q.prompted(" yes\n")
			q.is("at once", "taken", 0)
		}},
		{"not taken in time", func(q *queueing) {
			wait(node.QueueWait - just)
			q.is("just before", "", 1)
			wait(just)
			q.is("as it is taken back", "", 0)
			wait(raceIn)
			q.is("once nothing took it", "not_taken", 0)
		}},
		{"taken as it is taken back", func(q *queueing) {
			wait(node.QueueWait)
			q.is("as it is taken back", "", 0)
			wait(time.Second)
			q.prompted("yes")
			q.is("told", "taken", 0)
		}},
		{"after a prompt of yours", func(q *queueing) {
			wait(5 * time.Second)
			q.prompted("no, wait")
			q.is("as it is taken back", "", 0)
			wait(raceIn)
			q.is("once nothing took it", "passed", 0)
		}},
		{"after the same words of yours", func(q *queueing) {
			wait(5 * time.Second)
			q.prompted("yes")
			q.is("at once", "taken", 0)
			wait(time.Hour)
			if _, ever := q.h.holds(); ever != 1 {
				q.t.Errorf("put there %d times", ever)
			}
		}},
		{"left the queue, untold", func(q *queueing) {
			q.h.takes()
			wait(node.QueueWait + tellIn - just)
			q.is("just before", "", 0)
			wait(just)
			q.is("after", "untold", 0)
		}},
		{"left the queue, told late", func(q *queueing) {
			q.h.takes()
			wait(node.QueueWait + 20*time.Second)
			q.prompted("yes")
			q.is("told", "taken", 0)
		}},
		{"a subagent's prompt meanwhile", func(q *queueing) {
			e := q.prompt("yes")
			e.Subagent = true
			q.n.Ingest(e)
			synctest.Wait()
			q.is("which says nothing", "", 1)
		}},
		{"another session's prompt meanwhile", func(q *queueing) {
			e := q.prompt("yes")
			e.SessionID = "q2"
			q.n.Ingest(e)
			synctest.Wait()
			q.is("which says nothing", "", 1)
		}},
		{"a prompt from before it", func(q *queueing) {
			e := q.prompt("yes")
			e.At = e.At.Add(-time.Minute)
			q.n.Ingest(e)
			synctest.Wait()
			q.is("which says nothing", "", 1)
		}},
		{"can't be taken back, then can", func(q *queueing) {
			q.h.fails(nil, busy)
			wait(node.QueueWait + (takeBackTries-1)*takeBackAgain - just)
			q.is("as it tries again", "", 1)
			wait(just)
			q.is("as it can't", "stuck", 1)
			wait(takeBackEvery)
			q.is("still", "stuck", 1)
			q.h.fails(nil, nil)
			wait(takeBackEvery + raceIn)
			q.is("since it could", "not_taken", 0)
		}},
		{"can't be taken back once", func(q *queueing) {
			q.h.fails(nil, busy)
			wait(node.QueueWait)
			q.h.fails(nil, nil)
			wait(takeBackAgain)
			q.is("at the next try", "", 0)
			wait(raceIn)
			q.is("once nothing took it", "not_taken", 0)
		}},
		{"taken, and nothing says it's off the queue", func(q *queueing) {
			q.h.fails(nil, busy)
			q.prompted("yes")
			wait(keepReplyEnd / 2)
			q.is("minutes on", "taken", 1)
			if n := strings.Count(q.logs.String(), "can't take a reply off its harness's queue"); n != 1 {
				q.t.Errorf("the log says so %d times, want once", n)
			}
			q.h.fails(nil, nil)
			wait(takeBackEvery)
			q.is("since it could tell", "taken", 0)
		}},
		{"can't be taken back, and is taken", func(q *queueing) {
			q.h.fails(nil, busy)
			wait(node.QueueWait + (takeBackTries-1)*takeBackAgain)
			q.is("as it can't", "stuck", 1)
			q.h.takes()
			q.prompted("yes")
			q.h.fails(nil, nil)
			wait(takeBackEvery)
			q.is("since it was", "taken", 0)
		}},
		{"can never be taken back", func(q *queueing) {
			q.h.fails(nil, busy)
			wait(takeBackFor + 2*takeBackEvery)
			q.is("a day on", "", 1)
			asked := q.h.asked
			wait(time.Hour)
			if q.h.asked != asked {
				q.t.Errorf("still asked %d times an hour after giving up", q.h.asked-asked)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueing(t)
				if err := q.send("yes"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				tt.run(q)
				if len(q.rt.sent) != 0 {
					t.Errorf("typed %q", q.rt.sent)
				}
			})
		})
	}
}

// Of a harness whose events name what it takes off its queue, that alone says a
// reply was taken, whatever its words are by then: a turn begun says nothing.
// One taken isn't looked for on the queue.
func TestQueuedReplyByName(t *testing.T) {
	for _, tt := range []struct {
		name string
		run  func(q *queueing, takes func(id string))
	}{
		{"taken", func(q *queueing, takes func(string)) {
			q.prompted("yes")
			q.is("as a turn begins", "", 1)
			q.h.takes()
			takes(q.n.replies.replies[0].ID)
			q.is("at once", "taken", 0)
			wait(time.Hour)
			if q.h.asked != 0 {
				q.t.Errorf("asked to take it back %d times", q.h.asked)
			}
		}},
		{"another first", func(q *queueing, takes func(string)) {
			takes("yours")
			q.is("as it is taken back", "", 0)
			wait(raceIn)
			q.is("once nothing took it", "passed", 0)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueing(t)
				q.stop()
				q.h.names = true
				q.start()
				if err := q.send("yes"); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				tt.run(q, func(id string) {
					e := pluginEvent("takes "+id, "delivered", queuedSession, time.Now())
					e.Queued = id
					q.n.Ingest(e)
					synctest.Wait()
				})
			})
		})
	}
}

// How a reply ended is said for keepReplyEnd, with when it was taken, and then
// no more, in the file neither.
func TestQueuedReplyIsForgotten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		if err := q.send("yes"); err != nil {
			t.Fatal(err)
		}
		wait(time.Second)
		q.h.takes()
		taken := time.Now()
		q.prompted("yes")
		wait(keepReplyEnd - time.Second)
		if got := q.n.Snapshot().Replies[queuedRunKey]; len(got) != 1 || got[0].ID != "o-1" || got[0].How != node.ReplyTaken || !got[0].TakenAt.Equal(taken) {
			t.Errorf("replies %+v, want it taken at %v", got, taken)
		}
		wait(forgetEvery + time.Second)
		q.is("a while on", "", 0)
		if b, err := os.ReadFile(q.file); err != nil || string(b) != "[]" {
			t.Errorf("the file holds %s, %v", b, err)
		}
	})
}

// Of those that ended, the newest keepReplyEnds are kept, and every one that is
// still followed.
func TestQueuedRepliesKept(t *testing.T) {
	q := newReplyQueue("", slog.New(slog.DiscardHandler))
	waits := &queuedReply{Reply: "waits"}
	stuck := &queuedReply{Reply: "stuck", End: node.ReplyStuck, EndedAt: time.Now().Add(-2 * keepReplyEnd)}
	q.replies = append(q.replies, waits, stuck)
	for i := range keepReplyEnds + 5 {
		q.replies = append(q.replies, &queuedReply{Reply: strconv.Itoa(i), Off: offLeft, End: node.ReplyTaken, EndedAt: time.Now()})
	}
	q.forget()
	if n := len(q.replies); n != keepReplyEnds+2 || q.replies[0] != waits || q.replies[1] != stuck || q.replies[2].Reply != "5" {
		t.Errorf("kept %d, from %q", n, q.replies[min(2, n-1)].Reply)
	}
}

// Of two on one queue, each prompt takes the first with its words, and each is
// told of under its own id.
func TestTwoQueuedReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		for _, id := range []string{"o-1", "o-2"} {
			if err := q.sendAs(id, "yes"); err != nil {
				t.Fatal(err)
			}
		}
		q.h.takes()
		q.prompted("yes")
		q.is("the first taken, the second passed over", "taken", 0)
		wait(raceIn)
		q.is("the second", "taken passed", 0)
		if ends := q.n.Snapshot().Replies[queuedRunKey]; len(ends) != 2 || ends[0].ID != "o-1" || ends[1].ID != "o-2" {
			t.Errorf("ended %+v", ends)
		}
	})
}

// What the harness refuses, or can't be told, leaves nothing on its queue, and
// nothing typed in its place; what it refused is told of as never sent.
func TestQueuedReplyRefused(t *testing.T) {
	for _, tt := range []struct {
		name string
		do   func(q *queueing)
		want error
		ends string
	}{
		{"a turn you interrupted", func(q *queueing) { q.h.fails(node.ErrHeld, nil) }, node.ErrHeld, "unsent"},
		{"a conversation not begun", func(q *queueing) { q.h.fails(node.ErrNotBegun, nil) }, node.ErrNotBegun, "unsent"},
		{"a run with no conversation", func(q *queueing) {
			q.h.set(node.Run{Key: queuedRunKey, PID: 4343, StartedAt: time.UnixMicro(1000000), Terminal: model.TerminalTmux, Activity: model.ActivityNeedsYou})
			poll(q.t, q.n)
		}, node.ErrNotBegun, ""},
		{"nowhere to note it", func(q *queueing) {
			if err := os.Mkdir(q.file, 0o700); err != nil {
				q.t.Fatal(err)
			}
		}, nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueing(t)
				tt.do(q)
				err := q.send("yes")
				if err == nil || errors.Is(err, node.ErrMaybeTyped) || tt.want != nil && !errors.Is(err, tt.want) {
					t.Errorf("Send = %v, want %v", err, tt.want)
				}
				wait(time.Hour)
				if _, ever := q.h.holds(); ever != 0 || q.h.asked != 0 || len(q.rt.sent) != 0 || q.ended() != tt.ends {
					t.Errorf("queued %d, asked for back %d times, typed %q, ended %q", ever, q.h.asked, q.rt.sent, q.ended())
				}
			})
		})
	}
}

// A run the last look didn't see may be one whose harness keeps a queue: nothing
// is typed there.
func TestSendToARunNotSeen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		q.h.set()
		poll(t, q.n)
		if err := q.send("yes"); !errors.Is(err, node.ErrNoRun) {
			t.Errorf("Send = %v, want ErrNoRun", err)
		}
		if _, ever := q.h.holds(); ever != 0 || len(q.rt.sent) != 0 {
			t.Errorf("queued %d, typed %q", ever, q.rt.sent)
		}
	})
}

// One that may be on the queue is followed as one that is.
func TestQueuedReplyUnanswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		q.h.fails(fmt.Errorf("%w: no answer", node.ErrMaybeTyped), nil)
		if err := q.send("yes"); !errors.Is(err, node.ErrMaybeTyped) {
			t.Fatalf("Send = %v", err)
		}
		wait(node.QueueWait + raceIn)
		q.is("in the end", "not_taken", 0)
	})
}

// One refused after its sender stopped waiting for the answer is told of as never
// sent, at the next node too: unless it may be on the queue, where it is
// followed as one that is.
func TestQueuedReplyWhoseSenderLeft(t *testing.T) {
	for _, tt := range []struct {
		name         string
		err          error
		first, later string
		ever         int
	}{
		{"never put there", errors.New("the app-server didn't start in time"), "unsent", "unsent", 0},
		{"maybe put there", fmt.Errorf("%w: no answer", node.ErrMaybeTyped), "", "not_taken", 1},
	} {
		synctest.Test(t, func(t *testing.T) {
			q := newQueueing(t)
			q.h.slow = true
			q.h.fails(tt.err, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			if err := q.n.Send(ctx, "r-1", node.Reply{ID: "o-9", Text: "yes"}); !errors.Is(err, tt.err) {
				t.Errorf("%s: Send = %v", tt.name, err)
			}
			synctest.Wait()
			q.is(tt.name+", at once", tt.first, tt.ever)
			q.stop()
			q.start()
			wait(node.QueueWait + raceIn)
			q.is(tt.name+", at the next node", tt.later, 0)
			if ends := q.n.Snapshot().Replies[queuedRunKey]; len(ends) != 1 || ends[0].ID != "o-9" {
				t.Errorf("%s: ended %+v", tt.name, ends)
			}
			if _, ever := q.h.holds(); ever != tt.ever {
				t.Errorf("%s: put there %d times, want %d", tt.name, ever, tt.ever)
			}
		})
	}
}

func isIn(context.Context) (harness.Auth, error) {
	return harness.Auth{SignedIn: true, Method: "chatgpt"}, nil
}

// A host's node takes a reply back though no Mac has reached it since it began,
// reading where its harness is first.
func TestAHostsNextNodeTakesAReplyBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueingOn(t, isIn)
		q.n.SetTakes([]string{pluginID})
		wait(time.Second)
		if err := q.send("yes"); err != nil {
			t.Fatal(err)
		}
		wait(time.Second)
		q.stop()
		asked := q.on.auths.Load()
		wait(time.Minute)
		q.start()
		wait(raceIn)
		q.is("with nobody there", "not_taken", 0)
		if n := q.on.auths.Load() - asked; n != 0 {
			t.Errorf("asked for its sign-in %d times", n)
		}
	})
}

// A reply to a harness that last said it is signed out has it asked again: only
// one that still is refuses it.
func TestAQueuedReplyAsksForTheSignIn(t *testing.T) {
	out := func(context.Context) (harness.Auth, error) { return harness.Auth{}, nil }
	never := func(ctx context.Context) (harness.Auth, error) { <-ctx.Done(); return harness.Auth{}, ctx.Err() }
	for _, tt := range []struct {
		name       string
		then, now  func(context.Context) (harness.Auth, error)
		want       error
		asks, ever int
		ended      string
	}{
		{"signed in", isIn, out, nil, 0, 1, ""},
		{"signed out still", out, out, node.ErrSignedOut, 1, 0, "unsent"},
		{"signed in since", out, isIn, nil, 1, 1, ""},
		{"can't tell now", out, func(context.Context) (harness.Auth, error) { return harness.Auth{}, errors.New("status 3") }, nil, 1, 1, ""},
		{"doesn't answer", out, never, context.DeadlineExceeded, 1, 0, "unsent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueingOn(t, tt.then)
				q.n.SetTakes([]string{pluginID})
				synctest.Wait()
				asked := q.on.auths.Load()
				q.on.auth = tt.now
				ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
				defer cancel()
				if err := q.n.Send(ctx, "r-1", node.Reply{ID: "o-1", Text: "yes"}); !errors.Is(err, tt.want) || (err == nil) != (tt.want == nil) {
					t.Errorf("Send = %v, want %v", err, tt.want)
				}
				synctest.Wait()
				if n := int(q.on.auths.Load() - asked); n != tt.asks {
					t.Errorf("asked again %d times, want %d", n, tt.asks)
				}
				if _, ever := q.h.holds(); ever != tt.ever || q.ended() != tt.ended {
					t.Errorf("put on the queue %d times, ended %q; want %d, %q", ever, q.ended(), tt.ever, tt.ended)
				}
			})
		})
	}
}

// A node that stops leaves its replies to the next, which puts none there again:
// it hears what the hooks spooled first, then goes on from when each was sent.
func TestQueuedReplyOutlivesTheNode(t *testing.T) {
	const words = "my secret plan"
	for _, tt := range []struct {
		name string
		away time.Duration
		// meanwhile happens as no node runs.
		meanwhile func(q *queueing)
		then      func(q *queueing)
	}{
		{"taken meanwhile", 5 * time.Second, func(q *queueing) {
			q.h.takes()
			if err := (hook.Spool{Path: q.spool}).Append(q.prompt(words)); err != nil {
				q.t.Fatal(err)
			}
		}, func(q *queueing) { q.is("at once", "taken", 0) }},
		{"not taken yet", 5 * time.Second, nil, func(q *queueing) {
			q.is("at once", "", 1)
			wait(node.QueueWait - 15*time.Second + raceIn)
			q.is("in time", "not_taken", 0)
		}},
		{"an hour later", time.Hour, nil, func(q *queueing) {
			q.is("at once", "", 0)
			wait(raceIn)
			q.is("after", "not_taken", 0)
		}},
		{"told of by nobody", time.Hour, func(q *queueing) { q.h.takes() }, func(q *queueing) {
			wait(tellIn)
			q.is("after", "untold", 0)
		}},
		{"more than a day later, and not at the first try", takeBackFor + time.Hour, func(q *queueing) {
			q.h.fails(nil, errors.New("the app-server is starting"))
		}, func(q *queueing) {
			q.is("at once", "", 1)
			q.h.fails(nil, nil)
			wait(takeBackAgain)
			q.is("at the next try", "", 0)
			wait(raceIn)
			q.is("after", "not_taken", 0)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueing(t)
				if err := q.send(words); err != nil {
					t.Fatal(err)
				}
				wait(10 * time.Second)
				q.stop()
				if b, err := os.ReadFile(q.file); err != nil || strings.Contains(string(b), "secret") || !strings.Contains(string(b), queuedRunKey) {
					t.Errorf("the file holds %s, %v", b, err)
				}
				if tt.meanwhile != nil {
					tt.meanwhile(q)
				}
				wait(tt.away)
				q.start()
				tt.then(q)
				if _, ever := q.h.holds(); ever != 1 {
					t.Errorf("put there %d times", ever)
				}
				if strings.Contains(q.logs.String(), "secret") || strings.Contains(q.logs.String(), queuedSession+" ") {
					t.Errorf("the log says too much:\n%s", q.logs.String())
				}
			})
		})
	}
}

// A node whose file holds a null among the replies, which attn never writes,
// starts all the same, and follows the others.
func TestQueuedRepliesWithANull(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		if err := q.send("yes"); err != nil {
			t.Fatal(err)
		}
		q.stop()
		b, err := os.ReadFile(q.file)
		if err != nil || !strings.HasPrefix(string(b), "[{") {
			t.Fatalf("the file holds %s, %v", b, err)
		}
		if err := os.WriteFile(q.file, append([]byte("[null,"), b[1:]...), 0o600); err != nil {
			t.Fatal(err)
		}
		q.start()
		q.is("at once", "", 1)
		wait(node.QueueWait + raceIn)
		q.is("in time", "not_taken", 0)
	})
}

// A reply the harness took stays taken at the next node, even when none has yet
// seen it off the queue, and takes no later prompt with its words from another.
func TestTakenReplyOutlivesTheNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueing(t)
		q.h.fails(nil, errors.New("the app-server is busy"))
		if err := q.send("yes"); err != nil {
			t.Fatal(err)
		}
		q.h.takes()
		q.prompted("yes")
		q.is("told", "taken", 0)
		q.stop()
		wait(time.Hour)
		q.start()
		q.is("at the next node", "taken", 0)
		wait(node.QueueWait + tellIn)
		q.is("while it can't tell", "taken", 0)

		if err := q.send("yes"); err != nil {
			t.Fatal(err)
		}
		wait(time.Second)
		q.h.takes()
		q.prompted("yes")
		q.is("the same words again", "taken taken", 0)
		q.h.fails(nil, nil)
		wait(2 * takeBackEvery)
		q.is("once it can tell", "taken taken", 0)
	})
}
