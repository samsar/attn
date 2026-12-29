package wire_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/version"
)

// fakeNode is a node whose answers each test sets; unset ones answer
// zero values.
type fakeNode struct {
	snapshot   func() node.Snapshot
	refresh    func(ctx context.Context) error
	start      func(ctx context.Context, id string) (node.Started, error) // for Start and Restart
	end        func(ctx context.Context, run string) error
	send       func(ctx context.Context, run string, r node.Reply) error
	transcript func(ctx context.Context) error
	interrupt  func(ctx context.Context, spec node.InterruptSpec) (bool, error)
	also       []node.HarnessInfo // the harnesses it runs beside Claude

	changed chan struct{}
	mu      sync.Mutex
	watched []bool // each SetWatched call, in order
	// ingested is each hook event taken in, and started each run id Start
	// or Restart was asked for.
	ingested []model.HookEvent
	started  []string
}

func newFakeNode() *fakeNode { return &fakeNode{changed: make(chan struct{}, 1)} }

func (f *fakeNode) Info() node.Info {
	return node.Info{ID: "local", Host: "box-machine", Capabilities: []string{"runs"}, Harnesses: append([]node.HarnessInfo{
		{ID: "claude", Name: "Claude Code", Capabilities: []string{"hooks", "transcripts", "end", "arguments", "usage", "versions", "desk"}},
	}, f.also...)}
}

func (f *fakeNode) Snapshot() node.Snapshot {
	if f.snapshot == nil {
		return node.Snapshot{}
	}
	return f.snapshot()
}

func (f *fakeNode) Changed() <-chan struct{} { return f.changed }

func (f *fakeNode) SetWatched(watched bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched = append(f.watched, watched)
}

func (f *fakeNode) watches() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool(nil), f.watched...)
}

func (f *fakeNode) Ingest(e model.HookEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingested = append(f.ingested, e)
}
func (f *fakeNode) Refresh(ctx context.Context) error {
	if f.refresh != nil {
		return f.refresh(ctx)
	}
	return nil
}
func (*fakeNode) Process(context.Context, string) (model.Process, error) {
	return model.Process{}, node.ErrNoProcess
}

func (f *fakeNode) Transcript(ctx context.Context, _ node.TranscriptQuery) (model.Transcript, error) {
	if f.transcript == nil {
		return model.Transcript{}, nil
	}
	return model.Transcript{}, f.transcript(ctx)
}
func (*fakeNode) Search(context.Context, node.SearchQuery) (model.Matches, error) {
	return model.Matches{}, nil
}
func (*fakeNode) Work(context.Context, node.WorkQuery) (model.Work, error) { return model.Work{}, nil }
func (*fakeNode) Facts(context.Context, node.FactsQuery) (model.Facts, error) {
	return model.Facts{}, nil
}
func (f *fakeNode) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	f.mu.Lock()
	f.started = append(f.started, spec.ID)
	f.mu.Unlock()
	if f.start == nil {
		return node.Started{}, node.ErrCantStart
	}
	return f.start(ctx, spec.ID)
}

func (f *fakeNode) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	return f.Start(ctx, spec.RunSpec)
}

func (f *fakeNode) End(ctx context.Context, run string) error {
	if f.end == nil {
		return nil
	}
	return f.end(ctx, run)
}

func (*fakeNode) LeftBehind(context.Context, string, []string) ([]string, error) {
	return nil, node.ErrNoProcess
}

func (f *fakeNode) Send(ctx context.Context, run string, r node.Reply) error {
	if f.send == nil {
		return nil
	}
	return f.send(ctx, run, r)
}
func (*fakeNode) Stop(context.Context, string) error { return nil }
func (f *fakeNode) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	if f.interrupt == nil {
		return false, node.ErrNoHarness
	}
	return f.interrupt(ctx, spec)
}
func (*fakeNode) Hint(context.Context, map[string]string) error                   { return nil }
func (*fakeNode) StatusLines(context.Context, model.StatusLine, model.View) error { return nil }
func (*fakeNode) Hosting(context.Context) (node.Hosting, error)                   { return node.Hosting{}, nil }
func (*fakeNode) ServerGone(string) (bool, error)                                 { return false, nil }
func (*fakeNode) EndIdle(context.Context) (bool, error)                           { return false, nil }
func (*fakeNode) Run(ctx context.Context) error                                   { <-ctx.Done(); return ctx.Err() }

// hello is the handshake of a served node of this build.
func hello(n node.Node) wire.Hello {
	info := n.Info()
	info.ID = servedID
	return wire.Self(info, "0123abcd")
}

// link is a Server and a Remote over an in-memory listener whose streams
// the test can drop.
type link struct {
	remote  *wire.Remote
	ln      *memListener
	mu      sync.Mutex
	dials   []time.Time // when the Remote dialed
	dropped time.Time   // when the test last dropped the stream
	stream  net.Conn    // the last stream dialed
	fail    error       // when set, every dial fails with it
}

// serve runs a Server for n with handshake h, and a Remote reaching it,
// until the test ends.
func serve(t *testing.T, n node.Node, h wire.Hello) *link {
	t.Helper()
	return serveWith(t, n, h, linkOptions{})
}

// serveFailing is serve with every dial failing with fail until
// failDials changes it.
func serveFailing(t *testing.T, n node.Node, h wire.Hello, fail error) *link {
	t.Helper()
	return serveWith(t, n, h, linkOptions{fail: fail})
}

// linkOptions customize serveWith. wrap puts a handler around the Server,
// served by a plain http.Server, so node changes reach no watch.
type linkOptions struct {
	fail           error
	wrap           func(http.Handler) http.Handler
	log, remoteLog *slog.Logger
	attn           string
	positions      wire.Positions
	takes          []string // the Mac's harnesses
	told           func(ids []string)
	asks           func(ctx context.Context, harness string) error // POST ask-sign-in
	speaks         node.Speaks
}

func serveWith(t *testing.T, n node.Node, h wire.Hello, o linkOptions) *link {
	t.Helper()
	l := &link{ln: newMemListener(), fail: o.fail}
	var opts wire.RemoteOptions
	opts.Name, opts.Kind, opts.Log = "box", model.HostKindExec, cmp.Or(o.remoteLog, discard)
	opts.Version, opts.Commit = version.Version, version.Commit
	opts.Attn, opts.Positions, opts.Takes = o.attn, o.positions, o.takes
	opts.Conn = l
	l.remote = wire.NewRemote(opts)
	srv := wire.NewServer(n, h, cmp.Or(o.log, discard))
	srv.SetTakes(o.told)
	srv.SetAsksSignIn(o.asks)
	if o.speaks != nil {
		srv.SetSpeaks(o.speaks)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	if o.wrap == nil {
		running.Go(func() {
			if err := srv.Serve(ctx, l.ln); err != nil {
				t.Errorf("serve: %v", err)
			}
		})
	} else {
		var p http.Protocols
		p.SetUnencryptedHTTP2(true)
		hs := &http.Server{Handler: o.wrap(srv), Protocols: &p}
		running.Go(func() { _ = hs.Serve(l.ln) })
		context.AfterFunc(ctx, func() { _ = hs.Close() })
	}
	running.Go(func() { _ = l.remote.Run(ctx) })
	t.Cleanup(func() {
		cancel()
		running.Wait()
	})
	return l
}

// Dial dials the listener unless the test is failing dials.
func (l *link) Dial(ctx context.Context) (io.ReadWriteCloser, error) {
	l.mu.Lock()
	l.dials = append(l.dials, time.Now())
	fail := l.fail
	l.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	s, err := l.ln.Dial(ctx)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	l.stream = s.(net.Conn)
	l.mu.Unlock()
	return s, nil
}

func (l *link) drop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped = time.Now()
	l.stream.Close()
}

// redialedAfter is how long after the drop the Remote redialed.
func (l *link) redialedAfter() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dials[len(l.dials)-1].Sub(l.dropped)
}

func (l *link) failDials(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fail = err
}

// gaps returns the intervals between consecutive dials.
func (l *link) gaps() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	var gaps []time.Duration
	for i := 1; i < len(l.dials); i++ {
		gaps = append(gaps, l.dials[i].Sub(l.dials[i-1]))
	}
	return gaps
}

// ownWords is the error it holds in words of its own.
type ownWords struct{ error }

func (ownWords) Error() string   { return "its files don't answer in time" }
func (w ownWords) Unwrap() error { return w.error }

// Each contract error crosses the wire as its own problem and comes back
// matching errors.Is, with the node's text cleaned and cut; any other
// error comes back as text alone.
func TestErrorsCrossTheWire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		var answer error
		n.end = func(context.Context, string) error { return answer }
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		for _, want := range []error{
			node.ErrNoProcess, node.ErrBadCursor, node.ErrBusy, node.ErrCantStart, node.ErrCantBegin, node.ErrExited,
			node.ErrNotExited, node.ErrNoRun, node.ErrAttached, node.ErrNotReady, node.ErrNotBegun, node.ErrHeld, node.ErrMaybeTyped, node.ErrNoEnter, node.ErrLeft, node.ErrNoEnv,
			node.ErrNoHarness, node.ErrNotAnswering, node.ErrFollowed, node.ErrBadPosition, node.ErrLocked, node.ErrNoFolder,
			node.ErrNotInstalled, node.ErrNoHooks, node.ErrMaybeHungUp, node.ErrInUse, node.ErrMayBeInUse, node.ErrNoConversation, node.ErrNotSearched, node.ErrTooLong,
		} {
			answer = fmt.Errorf("the node's words: %w", want)
			err := l.remote.End(t.Context(), "pid:1:1")
			if !errors.Is(err, want) || err.Error() != answer.Error() {
				t.Errorf("%v came back as %v", answer, err)
			}
		}
		// One in words of its own, which don't name the contract's, keeps them.
		answer = ownWords{node.ErrBusy}
		if err := l.remote.End(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrBusy) || err.Error() != answer.Error() {
			t.Errorf("%v came back as %v", answer, err)
		}
		// A node reporting that its own host isn't answering is not a drop
		// of this stream, so the call isn't retried.
		answer = fmt.Errorf("box isn't answering: %w", node.ErrNotAnswering)
		if err := l.remote.End(t.Context(), "pid:1:1"); errors.Is(err, wire.ErrDropped) {
			t.Errorf("%v came back as this stream's drop: %v", answer, err)
		}
		// ErrNoHarness wrapped in ErrCantStart crosses as no-harness, the
		// more telling.
		answer = fmt.Errorf("%w: %w: %q", node.ErrCantStart, node.ErrNoHarness, "opencode")
		if err := l.remote.End(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNoHarness) || err.Error() != answer.Error() {
			t.Errorf("%v came back as %v", answer, err)
		}
		answer = errors.New("a disk \x1b[31mfilled\x1b[0m up " + strings.Repeat("and more ", 40))
		err := l.remote.End(t.Context(), "pid:1:1")
		if err == nil || strings.ContainsRune(err.Error(), '\x1b') || len([]rune(err.Error())) > 200 || !strings.HasPrefix(err.Error(), "a disk") {
			t.Errorf("another error came back as %q", err)
		}
		for _, sentinel := range []error{node.ErrNoRun, node.ErrMaybeTyped, wire.ErrDropped} {
			if errors.Is(err, sentinel) {
				t.Errorf("another error came back as %v", sentinel)
			}
		}
	})
}

// A reply whose answer is lost to a dropped stream may have been typed
// and is never retried; one the node refused typed nothing and returns
// its own error. A host that doesn't answer fails at once, typing nothing.
func TestALostReplyMayHaveBeenTyped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		var (
			l     *link
			typed atomic.Int32
		)
		n.send = func(ctx context.Context, run string, _ node.Reply) error {
			if run == "r-refused" {
				return fmt.Errorf("refused: %w", node.ErrAttached)
			}
			typed.Add(1)
			l.drop()
			<-ctx.Done()
			return ctx.Err()
		}
		l = serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		if err := l.remote.Send(t.Context(), "r-refused", node.Reply{Text: "hi"}); !errors.Is(err, node.ErrAttached) || errors.Is(err, node.ErrMaybeTyped) {
			t.Errorf("a refused reply: %v", err)
		}
		if err := l.remote.Send(t.Context(), "r-1", node.Reply{Text: "hi"}); !errors.Is(err, node.ErrMaybeTyped) {
			t.Errorf("a reply whose answer was lost: %v, want maybe typed", err)
		}
		awaitState(t, l.remote, model.HostOffline)
		awaitState(t, l.remote, model.HostConnected)
		synctest.Wait()
		if got := typed.Load(); got != 1 {
			t.Errorf("the node was asked to type it %d times, want once", got)
		}
		l.failDials(errors.New("no route to box"))
		l.drop()
		awaitState(t, l.remote, model.HostOffline)
		err := l.remote.Send(t.Context(), "r-1", node.Reply{Text: "hi"})
		if !errors.Is(err, node.ErrNotAnswering) || errors.Is(err, node.ErrMaybeTyped) || !strings.HasPrefix(err.Error(), "box offline since") {
			t.Errorf("a reply to a host that doesn't answer: %v", err)
		}
	})
}

// Start, Restart and End are retried once on the next connection when the
// stream drops under them.
func TestAskedOnceMoreOnADroppedStream(t *testing.T) {
	for _, c := range []struct {
		name string
		call func(context.Context, *wire.Remote) (node.Started, error)
	}{
		{"start", func(ctx context.Context, r *wire.Remote) (node.Started, error) {
			return r.Start(ctx, node.RunSpec{ID: "r-1"})
		}},
		{"restart", func(ctx context.Context, r *wire.Remote) (node.Started, error) {
			return r.Restart(ctx, node.RestartSpec{ID: "r-1", Replace: "pid:1:1"})
		}},
		{"end", func(ctx context.Context, r *wire.Remote) (node.Started, error) {
			return node.Started{ID: "r-1", Key: "pid:9:9"}, r.End(ctx, "pid:9:9")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newFakeNode()
				l, asked := serveDroppingOnce(t, n)
				awaitState(t, l.remote, model.HostConnected)
				s, err := c.call(t.Context(), l.remote)
				if err != nil || s != (node.Started{ID: "r-1", Key: "pid:9:9"}) || asked.Load() != 2 {
					t.Errorf("= %+v, %v, the node asked %d times; want the second answer", s, err, asked.Load())
				}
			})
		})
	}
}

// serveDroppingOnce is serve, with n's Start, Restart and End dropping the
// stream the first time and answering after that; asked counts calls.
func serveDroppingOnce(t *testing.T, n *fakeNode) (*link, *atomic.Int32) {
	t.Helper()
	var (
		l     *link
		asked atomic.Int32
	)
	answer := func(ctx context.Context) error {
		if asked.Add(1) == 1 {
			l.drop()
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	n.start = func(ctx context.Context, id string) (node.Started, error) {
		if err := answer(ctx); err != nil {
			return node.Started{}, err
		}
		return node.Started{ID: id, Key: "pid:9:9"}, nil
	}
	n.end = func(ctx context.Context, _ string) error { return answer(ctx) }
	l = serve(t, n, hello(n))
	return l, &asked
}

// When the stream drops under a call and the host doesn't come back, End
// fails as a drop once ctx ends, and Start returns the run without its
// key, per the contract.
func TestADropTheHostDoesntComeBackFrom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l, asked := serveDroppingOnce(t, n)
		awaitState(t, l.remote, model.HostConnected)
		l.failDials(errors.New("no route to box"))
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		began := time.Now()
		err := l.remote.End(ctx, "pid:9:9")
		if !errors.Is(err, wire.ErrDropped) || !errors.Is(err, node.ErrNotAnswering) || !errors.Is(err, context.DeadlineExceeded) ||
			time.Since(began) != 30*time.Second || asked.Load() != 1 {
			t.Errorf("End = %v after %v, the node asked %d times; want the drop as ctx ends", err, time.Since(began), asked.Load())
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l, asked := serveDroppingOnce(t, n)
		awaitState(t, l.remote, model.HostConnected)
		l.failDials(errors.New("no route to box"))
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if s, err := l.remote.Start(ctx, node.RunSpec{ID: "r-1"}); err != nil || s != (node.Started{ID: "r-1"}) || asked.Load() != 1 {
			t.Errorf("Start = %+v, %v, the node asked %d times; want the run without its key", s, err, asked.Load())
		}
	})
}

// A stream dropped mid-watch makes the host not answering and every call
// fail at once; the Remote redials a second later and the host answers
// again.
func TestADroppedStreamIsDialedAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		n.snapshot = func() node.Snapshot { return node.Snapshot{Runs: []node.Run{{Key: "pid:1:1"}}} }
		l := serve(t, n, hello(n))
		up := awaitState(t, l.remote, model.HostConnected)
		if up.Node == nil || up.Node.ID != servedID || up.Node.Machine != "box-machine" || len(l.remote.Snapshot().Runs) != 1 {
			t.Fatalf("connected: %+v, %+v", up, l.remote.Snapshot())
		}
		l.drop()
		down := awaitState(t, l.remote, model.HostOffline)
		if down.Why == "" || down.Since.Before(up.Since) {
			t.Errorf("not answering: %+v", down)
		}
		if _, err := l.remote.Process(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNotAnswering) || !strings.HasPrefix(err.Error(), "box offline since") {
			t.Errorf("a call while it doesn't answer: %v", err)
		}
		awaitState(t, l.remote, model.HostConnected)
		if after := l.redialedAfter(); len(l.gaps()) != 1 || after != time.Second {
			t.Errorf("dialed again after %v (%d dials), want a second", after, len(l.gaps())+1)
		}
	})
}

// A snapshot naming more runs than attn takes is refused at the connection,
// so a hostile node can't make the daemon copy an unbounded board.
func TestASnapshotOverItsRunsDropsTheHost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		wrap := func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/node/v0/snapshot" {
					// Compact runs: the struct's marshal is over the byte cap
					// before the run cap can be seen.
					var b strings.Builder
					b.WriteString(`{"Runs":[`)
					for i := range 60_000 {
						if i > 0 {
							b.WriteByte(',')
						}
						b.WriteString(`{"Key":"pid:1:1"}`)
					}
					b.WriteString(`]}`)
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, b.String())
					return
				}
				h.ServeHTTP(w, r)
			})
		}
		l := serveWith(t, n, hello(n), linkOptions{wrap: wrap})
		off := awaitState(t, l.remote, model.HostOffline)
		if !strings.Contains(off.Why, "snapshot names") {
			t.Errorf("why = %q, want the run cap", off.Why)
		}
	})
}

// A host that doesn't answer is redialed after 1 s, doubling to 60 s; a
// successful connection resets it to 1 s.
func TestTheBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serveFailing(t, n, hello(n), errors.New("no route to box"))
		time.Sleep(4 * time.Minute)
		want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
		gaps := l.gaps()
		if len(gaps) < len(want) {
			t.Fatalf("gaps %v", gaps)
		}
		for i, w := range want {
			if gaps[i] != w*time.Second {
				t.Errorf("gaps %v, want %v seconds first", gaps, want)
				break
			}
		}
		if h := l.remote.Status(); h.State != model.HostConnecting && (h.State != model.HostOffline || h.Why != "no route to box") {
			t.Errorf("host %+v", h)
		}
		l.failDials(nil)
		awaitState(t, l.remote, model.HostConnected)
		l.drop()
		awaitState(t, l.remote, model.HostOffline)
		awaitState(t, l.remote, model.HostConnected)
		if after := l.redialedAfter(); after != time.Second {
			t.Errorf("after a handshake, dialed again after %v, want a second", after)
		}
	})
}

// A node of another build, an unsupported protocol or without a valid id
// is refused with a reason, and redialed a minute later.
func TestARefusedNode(t *testing.T) {
	for _, c := range []struct {
		name  string
		hello func(wire.Hello) wire.Hello
		why   string
	}{
		{"another version", func(h wire.Hello) wire.Hello { h.Version = "0.9.0"; return h },
			fmt.Sprintf("refused: box runs attn 0.9.0 (%s), this machine %s (%s): /node/v0 needs the same build", version.Commit, version.Version, version.Commit)},
		{"another commit", func(h wire.Hello) wire.Hello { h.Commit = "abc1234def"; return h },
			fmt.Sprintf("refused: box runs attn %s (abc1234), this machine %s (%s): /node/v0 needs the same build", version.Version, version.Version, version.Commit)},
		{"a newer protocol", func(h wire.Hello) wire.Hello { h.Proto, h.MinProto = 2, 1; return h }, "refused: box speaks /node/v1 to v2, and this machine v0"},
		{"no id", func(h wire.Hello) wire.Hello { h.Info.ID = "local"; return h }, `refused: box's node has no id attn reads ("local")`},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newFakeNode()
				answered := c.hello(hello(n))
				l := serve(t, n, answered)
				h := awaitState(t, l.remote, model.HostRefused)
				if h.Why != c.why {
					t.Errorf("why %q, want %q", h.Why, c.why)
				}
				if h.Node == nil || h.Node.ID != answered.Info.ID || h.Node.Version != answered.Version || h.Node.Commit != answered.Commit {
					t.Errorf("the node shown %+v, want the one that answered", h.Node)
				}
				if _, err := l.remote.Process(t.Context(), "pid:1:1"); !errors.Is(err, node.ErrNotAnswering) || !strings.Contains(err.Error(), c.why) {
					t.Errorf("a call to a refused node: %v", err)
				}
				time.Sleep(90 * time.Second)
				if gaps := l.gaps(); len(gaps) != 1 || gaps[0] != time.Minute {
					t.Errorf("asked again after %v, want a minute", gaps)
				}
			})
		})
	}
}

// A snapshot over its 16 MiB cap leaves the host not answering. A node
// that shakes hands but never connects is dialed less and less often.
func TestAnAnswerPastItsCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Runs: []node.Run{{Key: "pid:1:1", Detail: strings.Repeat("x", 17<<20)}}}
		}
		l := serve(t, n, hello(n))
		h := awaitState(t, l.remote, model.HostOffline)
		if !strings.Contains(h.Why, "too large") || !strings.Contains(h.Why, "over 16 MiB") {
			t.Errorf("why %q", h.Why)
		}
		time.Sleep(10 * time.Second)
		if gaps := l.gaps(); !slices.Equal(gaps, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
			t.Errorf("dialed again after %v, want 1, 2 and 4 s", gaps)
		}
	})
}

// A reopened watch (SetWatched) that the node refuses, or that never
// begins because the stream is frozen, leaves the host not answering (at
// once, or after 10 s) and it is redialed.
func TestAWatchOpenedAgainThatFails(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(http.ResponseWriter, *http.Request)
		after  time.Duration
		why    string
	}{
		{"refused", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, 0,
			"the node answered 500, not a problem attn reads"},
		{"never begun", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, 10 * time.Second,
			"the stream to the node dropped: its watch didn't begin within 10s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n := newFakeNode()
				var watches atomic.Int32
				l := serveWith(t, n, hello(n), linkOptions{wrap: func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path == "/node/v0/watch" && watches.Add(1) == 2 {
							c.answer(w, r)
							return
						}
						next.ServeHTTP(w, r)
					})
				}})
				awaitState(t, l.remote, model.HostConnected)
				flipped := time.Now()
				l.remote.SetWatched(true)
				down := awaitState(t, l.remote, model.HostOffline)
				if down.Why != c.why || down.Since.Sub(flipped) != c.after {
					t.Errorf("not answering %v after the watch was opened again, why %q; want %v, %q", down.Since.Sub(flipped), down.Why, c.after, c.why)
				}
				awaitState(t, l.remote, model.HostConnected)
			})
		})
	}
}

// A call the Mac gives up on (a long poll whose view closed) logs at
// debug on the node, never as a warning.
func TestAnAbandonedCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		n.transcript = func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}
		var logs lockedBuffer
		l := serveWith(t, n, hello(n), linkOptions{log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
		awaitState(t, l.remote, model.HostConnected)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := l.remote.Transcript(ctx, node.TranscriptQuery{After: "c1", Wait: 5 * time.Second}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("an abandoned transcript read: %v", err)
		}
		synctest.Wait()
		if got := logs.String(); strings.Contains(got, "level=WARN") || !strings.Contains(got, `msg="a call cut short" call=/node/v0/transcript`) {
			t.Errorf("the node's log:\n%s", got)
		}
	})
}

// A node of an older attn doesn't have every call: that one fails as such, and
// the rest are answered as before.
func TestACallAnOlderNodeDoesntHave(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serveWith(t, n, hello(n), linkOptions{wrap: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/node/v0/search" {
					r.URL.Path = "/node/v0/unknown"
				}
				next.ServeHTTP(w, r)
			})
		}})
		awaitState(t, l.remote, model.HostConnected)
		_, err := l.remote.Search(t.Context(), node.SearchQuery{SessionID: "s", Search: "zebra"})
		if !errors.Is(err, node.ErrOlder) || errors.Is(err, node.ErrNotAnswering) || strings.Contains(err.Error(), "zebra") {
			t.Errorf("a search: %v, want %v", err, node.ErrOlder)
		}
		if _, err := l.remote.Transcript(t.Context(), node.TranscriptQuery{SessionID: "s"}); err != nil {
			t.Errorf("a read: %v", err)
		}
	})
}

// lockedBuffer is a log buffer safe for concurrent writers.
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func TestTheSnapshotIsACopy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Runs: []node.Run{{Key: "pid:1:1"}}, Exits: map[string]model.Exit{"pid:1:1": model.ExitClosed}}
		}
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		mine := l.remote.Snapshot()
		mine.Runs[0].Key, mine.Exits["pid:1:1"] = "pid:2:2", model.ExitVanished
		if next := l.remote.Snapshot(); next.Runs[0].Key != "pid:1:1" || next.Exits["pid:1:1"] != model.ExitClosed {
			t.Errorf("the next snapshot %+v took a change to another", next)
		}
	})
}

// A node without a log's view says when it was read too, until the next.
func TestAViewWithoutALogSaysWhenItWasRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		h, _ := l.remote.Shown()
		read := h.ReadAt
		if !h.Answering || read.IsZero() || read.After(time.Now()) {
			t.Fatalf("connected: %+v; want it answering, read by now", h)
		}
		time.Sleep(time.Hour)
		if h, _ := l.remote.Shown(); !h.ReadAt.Equal(read) {
			t.Errorf("an hour on, nothing newer read: read at %v, want %v", h.ReadAt, read)
		}
		n.changed <- struct{}{}
		synctest.Wait()
		if h, _ := l.remote.Shown(); !h.ReadAt.After(read.Add(59 * time.Minute)) {
			t.Errorf("read again: read at %v, want an hour past %v", h.ReadAt, read)
		}
	})
}

// A view's read time is the wall clock's alone: a monotonic reading, which
// stops while the Mac sleeps, would leave a sleep out of a comparison with
// a time after it. (A synctest bubble's clock has none.)
func TestAViewsReadTimeIsTheWallClocks(t *testing.T) {
	n := newFakeNode()
	l := serve(t, n, hello(n))
	awaitState(t, l.remote, model.HostConnected)
	if h, _ := l.remote.Shown(); h.ReadAt.IsZero() || strings.Contains(h.ReadAt.String(), "m=") {
		t.Errorf("read at %s; want the wall clock alone", h.ReadAt)
	}
}

// SetWatched on the Remote reopens the watch, which tells the node
// whether a client watches.
func TestWatchedRidesOnTheWatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		l.remote.SetWatched(true)
		synctest.Wait()
		l.remote.SetWatched(false)
		synctest.Wait()
		if got := n.watches(); len(got) != 2 || !got[0] || got[1] {
			t.Errorf("the node was told %v, want watched then not", got)
		}
	})
}

// Each watch tells the node which harnesses the Mac takes from it. One that ends tells it
// nothing, so what it was told last holds while no Mac is there.
func TestTheWatchSaysWhatTheMacTakes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		var told [][]string
		l := serveWith(t, n, hello(n), linkOptions{takes: []string{"claude", "opencode"}, told: func(ids []string) { told = append(told, ids) }})
		awaitState(t, l.remote, model.HostConnected)
		synctest.Wait()
		if len(told) == 0 || !slices.Equal(told[len(told)-1], []string{"claude", "opencode"}) {
			t.Errorf("the node was told %q", told)
		}
		before := len(told)
		l.failDials(errors.New("no route to box"))
		l.drop()
		awaitState(t, l.remote, model.HostOffline)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(told) != before {
			t.Errorf("with the Mac gone, the node was told %q", told[before:])
		}
		l.failDials(nil)
		awaitState(t, l.remote, model.HostConnected)
		synctest.Wait()
		if len(told) == before || !slices.Equal(told[len(told)-1], []string{"claude", "opencode"}) {
			t.Errorf("with the Mac back, the node was told %q", told[before:])
		}
	})
}

// A host is shown as connected once its node has looked at each harness the Mac takes,
// so its agents don't show as unknown for want of that look, and until then as it was,
// its agents neither gone nor unseen. A look that failed counts, and shows as that at
// once. One that doesn't end holds the watch back for 5 s and no longer.
func TestAHostIsShownOnceItsNodeHasLooked(t *testing.T) {
	at := time.Unix(1791858000, 0)
	looked := func(id string) node.HarnessHealth {
		return node.HarnessHealth{Harness: id, LastAttempt: at, LastSuccess: at}
	}
	failed := node.HarnessHealth{Harness: "codex", LastAttempt: at, ConsecutiveFailures: 1, LastError: "boom", Stale: true}
	yet := func(id string) node.HarnessHealth { return node.HarnessHealth{Harness: id} }
	for _, tt := range []struct {
		name string
		// looks is what the node says of its harnesses: as the Mac connects, then a
		// second later each. The Mac takes Claude and Codex.
		looks [][]node.HarnessHealth
		after time.Duration // when the host is shown
		stale []string      // the harnesses whose agents are unknown then
	}{
		{"at once, looked at", [][]node.HarnessHealth{{looked("claude"), looked("codex")}}, 0, nil},
		{"one it doesn't take isn't waited for", [][]node.HarnessHealth{{looked("claude"), looked("codex"), yet("opencode")}}, 0, []string{"opencode"}},
		{"just started", [][]node.HarnessHealth{{yet("claude"), yet("codex")}, {looked("claude"), yet("codex")}, {looked("claude"), looked("codex")}}, 2 * time.Second, nil},
		{"one that can't be looked at", [][]node.HarnessHealth{{yet("claude"), yet("codex")}, {looked("claude"), failed}}, time.Second, []string{"codex"}},
		{"a look that hangs", [][]node.HarnessHealth{{yet("claude"), yet("codex")}, {looked("claude"), yet("codex")}}, 5 * time.Second, []string{"codex"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				n, began := newFakeNode(), time.Now()
				n.snapshot = func() node.Snapshot {
					i := min(int(time.Since(began)/time.Second), len(tt.looks)-1)
					return node.Snapshot{Health: node.Health{Harnesses: tt.looks[i]}}
				}
				l := serveWith(t, n, hello(n), linkOptions{takes: []string{"claude", "codex"}, told: func([]string) {}})
				for i := range tt.looks[1:] {
					time.AfterFunc(time.Duration(i+1)*time.Second, func() { n.changed <- struct{}{} })
				}
				for time.Since(began) < tt.after {
					synctest.Wait()
					if h, _ := l.remote.Shown(); h.Answering || l.remote.Status().State != model.HostConnecting {
						t.Fatalf("after %s: %+v", time.Since(began), l.remote.Status())
					}
					time.Sleep(time.Second)
				}
				synctest.Wait()
				if h, _ := l.remote.Shown(); !h.Answering || !slices.Equal(h.StaleIn, tt.stale) || l.remote.Status().State != model.HostConnected {
					t.Errorf("after %s: %+v, unknown in %q; want it shown, with %q", time.Since(began), l.remote.Status(), h.StaleIn, tt.stale)
				}
				// From then on each change comes through as it is.
				tt.looks = append(tt.looks[len(tt.looks)-1:], []node.HarnessHealth{looked("claude"), looked("codex")})
				began = time.Now()
				time.Sleep(time.Second)
				n.changed <- struct{}{}
				synctest.Wait()
				if h, _ := l.remote.Shown(); len(h.StaleIn) != 0 {
					t.Errorf("once it has looked at all: unknown in %q", h.StaleIn)
				}
			})
		})
	}
}

// A start is answered by the node a little before its caller stops waiting,
// so the caller hears why it took so long; and, where the node says nothing,
// as a run that names no server.
func TestAStartIsAnsweredInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		deaf := make(chan struct{})
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		start := func() (node.Started, time.Duration, error) {
			ctx, cancel := context.WithTimeout(t.Context(), 13*time.Second)
			defer cancel()
			began := time.Now()
			s, err := l.remote.Start(ctx, node.RunSpec{ID: "r-000000000001", Harness: "claude", Dir: "/home/dev"})
			return s, time.Since(began), err
		}
		n.start = func(ctx context.Context, id string) (node.Started, error) {
			<-ctx.Done()
			return node.Started{ID: id, Server: "7@1"}, nil
		}
		if s, took, err := start(); err != nil || s.Server != "7@1" || took != 12*time.Second {
			t.Errorf("answered %+v, %v after %s; want its server after 12s", s, err, took)
		}
		n.start = func(context.Context, string) (node.Started, error) {
			<-deaf
			return node.Started{}, nil
		}
		s, took, err := start()
		close(deaf)
		if err != nil || s != (node.Started{ID: "r-000000000001"}) || took != 13*time.Second {
			t.Errorf("no answer: %+v, %v after %s; want the run alone", s, err, took)
		}
	})
}

// The handshake carries the node's harnesses and capabilities (desk
// included) unchanged, since the Mac's fleet lists a host's harnesses from
// them.
func TestTheHandshakeCarriesTheHarnesses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		got, want := l.remote.Info(), n.Info()
		if !reflect.DeepEqual(got.Harnesses, want.Harnesses) || !slices.Equal(got.Capabilities, want.Capabilities) || got.ID != servedID {
			t.Errorf("the handshake's info %+v, want %+v as %s", got, want, servedID)
		}
	})
}

// A connected host's status names its home folder, from the handshake, and
// each harness there as its node's health says: its version, its sign-in
// (none where the node can't tell) and its hooks, the node's words
// cleaned.
func TestAHostsHarnessesAndHome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		signedIn := false
		n := newFakeNode()
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{{
				Harness: "claude", Version: "2.1.322\x1b[31m", SignedIn: &signedIn, Method: "", Hooks: model.Hooks{Installed: true},
			}}}}
		}
		h := hello(n)
		h.Home = "/home/dev"
		l := serve(t, n, h)
		awaitState(t, l.remote, model.HostConnected)
		got := l.remote.Status()
		want := []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.322[31m", SignedIn: &signedIn, Hooks: true}}
		if got.Home != "/home/dev" || !reflect.DeepEqual(got.Harnesses, want) || !got.SignedOut("claude") || got.SignedOut("opencode") {
			t.Errorf("the host's home %q and harnesses %+v; want %+v", got.Home, got.Harnesses, want)
		}
	})
}

// What a reply needs to know of a host comes with its view: which harnesses keep
// a queue, from the handshake, and how attn's hooks stand in those that don't run
// them. While it doesn't answer, neither is there.
func TestAHostsQueuesCross(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{
				{Harness: "claude", Hooks: model.Hooks{Installed: true}}, {Harness: "codex", Hooks: model.Hooks{Waiting: "trust them"}},
			}}}
		}
		h := hello(n)
		h.Info.Harnesses = []node.HarnessInfo{{ID: "claude"}, {ID: "codex", Capabilities: []string{model.CapReply, model.CapQueue}}}
		l := serve(t, n, h)
		awaitState(t, l.remote, model.HostConnected)
		got, _ := l.remote.Shown()
		if !got.Answering || !slices.Equal(got.Queues, []string{"codex"}) || !slices.Equal(got.Replying, []string{"codex"}) || !maps.Equal(got.Unhooked, map[string]model.Hooks{"codex": {Waiting: "trust them"}}) || !slices.Equal(got.Hooked, []string{"claude"}) {
			t.Errorf("shown %+v", got)
		}
		l.failDials(errors.New("no route to box"))
		l.drop()
		awaitState(t, l.remote, model.HostOffline)
		if got, _ := l.remote.Shown(); got.Answering || got.Queues != nil || got.Replying != nil || got.Unhooked != nil {
			t.Errorf("offline, shown %+v", got)
		}
	})
}

// A harness is asked for its sign-in now by its host's node, whose answer the
// host's status has as the call returns, read again though nothing of the node's
// runs changed. What the node can't ask is its own error.
func TestAHostIsAskedForASignIn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var in atomic.Bool
		n := newFakeNode()
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", SignedIn: new(in.Load())}}}}
		}
		l := serveWith(t, n, hello(n), linkOptions{asks: func(_ context.Context, harness string) error {
			if harness != "claude" {
				return fmt.Errorf("%w: %q", node.ErrNoHarness, harness)
			}
			in.Store(true)
			return nil
		}})
		awaitState(t, l.remote, model.HostConnected)
		if h := l.remote.Status(); !h.SignedOut("claude") {
			t.Fatalf("before: %+v", h.Harnesses)
		}
		if err := l.remote.AskSignIn(t.Context(), "claude"); err != nil {
			t.Fatal(err)
		}
		if h := l.remote.Status(); !h.SignedIn("claude") {
			t.Errorf("as it was answered: %+v", h.Harnesses)
		}
		if err := l.remote.AskSignIn(t.Context(), "nosuch"); !errors.Is(err, node.ErrNoHarness) {
			t.Errorf("no such harness: %v", err)
		}
	})
}

// What a node says of OpenCode comes over whole, its words cleaned: its
// version and its running server's, whether it is there at all, and how many
// accounts it has connected, to what. A node of an earlier build names Claude
// alone and says none of it, and its host is as it was: OpenCode is not on it.
func TestAHostsOpenCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		at, yes := time.Unix(1791858000, 0), true
		n := newFakeNode()
		n.also = []node.HarnessInfo{{ID: "opencode", Name: "OpenCode"}}
		said := node.HarnessHealth{
			Harness: "opencode", LastSuccess: at, Path: "/usr/local/bin/opencode", Version: "2.6.7", ServerVersion: "2.6.6\x1b[31m", SignedIn: &yes,
			Accounts: &model.HostAccounts{Count: 2, To: []string{"anthropic", "open\x1bai", "\x07"}}, Hooks: model.Hooks{Installed: true},
		}
		third := node.HarnessHealth{Harness: "third", LastSuccess: at, Path: "/usr/local/bin/third", Hooks: model.Hooks{Waiting: "approve attn's\x1b hooks"}}
		fourth := node.HarnessHealth{Harness: "fourth", LastSuccess: at, Path: "/usr/local/bin/fourth", Hooks: model.Hooks{Unsure: "it didn't\x1b say"}}
		n.also = append(n.also, node.HarnessInfo{ID: "third", Name: "Third"}, node.HarnessInfo{ID: "fourth", Name: "Fourth"})
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: at, Path: "/usr/local/bin/claude"}, said, third, fourth}}}
		}
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		got, _ := l.remote.Status().Harness("opencode")
		want := model.HostHarness{ID: "opencode", Name: "OpenCode", Version: "2.6.7", ServerVersion: "2.6.6[31m", SignedIn: &yes,
			Accounts: &model.HostAccounts{Count: 2, To: []string{"anthropic", "openai"}}, Hooks: true}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("OpenCode there: %+v; want %+v", got, want)
		}
		if got, _ := l.remote.Status().Harness("third"); got != (model.HostHarness{ID: "third", Name: "Third", HooksWaiting: "approve attn's hooks"}) {
			t.Errorf("a harness whose hooks wait for you: %+v", got)
		}
		if got, _ := l.remote.Status().Harness("fourth"); got != (model.HostHarness{ID: "fourth", Name: "Fourth", HooksUnsure: "it didn't say"}) {
			t.Errorf("a harness whose hooks may not run: %+v", got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		at := time.Unix(1791858000, 0)
		n := newFakeNode()
		n.also = []node.HarnessInfo{{ID: "opencode", Name: "OpenCode"}}
		n.snapshot = func() node.Snapshot {
			return node.Snapshot{Health: node.Health{Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: at, Path: "/usr/local/bin/claude"}, {Harness: "opencode", LastSuccess: at}}}}
		}
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		if got, ok := l.remote.Status().Harness("opencode"); !ok || !got.Missing || got.Accounts != nil {
			t.Errorf("not installed there: %+v (named %v)", got, ok)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		n := newFakeNode()
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		if got, ok := l.remote.Status().Harness("opencode"); ok {
			t.Errorf("a node of an earlier build: %+v", got)
		}
		if host, _ := l.remote.Shown(); !slices.Equal(host.Harnesses, []string{"claude"}) {
			t.Errorf("a node of an earlier build shows %q", host.Harnesses)
		}
	})
}

// The skew assumes the node answered halfway through the call.
func TestSkew(t *testing.T) {
	sent := time.Unix(1791858000, 0)
	for _, c := range []struct {
		clock time.Time
		want  time.Duration
	}{
		{sent.Add(time.Second), 0},
		{sent.Add(4 * time.Second), 3 * time.Second},
		{sent.Add(-2 * time.Second), -3 * time.Second},
		{time.Time{}, 0},
	} {
		timing := wire.Timing{Sent: sent, Received: sent.Add(2 * time.Second), Clock: c.clock}
		if got := timing.Skew(); got != c.want {
			t.Errorf("clock %v: skew %v, want %v", c.clock, got, c.want)
		}
	}
}

// The node's socket also takes HTTP/1.1, for curl on its host, and each
// answer carries the clock header.
func TestHTTP1(t *testing.T) {
	n := newFakeNode()
	client := onSocket(t, wire.NewServer(n, hello(n), discard))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h wire.Hello
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	if resp.ProtoMajor != 1 || h.Info.ID != servedID || h.Version != version.Version || resp.Header.Get("Attn-Clock") == "" {
		t.Errorf("over %s: %+v, clock %q", resp.Proto, h, resp.Header.Get("Attn-Clock"))
	}
}

// onSocket serves srv on a unix socket until the test ends, returning a
// client of it that speaks HTTP/1.1, as curl and attn hook do.
func onSocket(t *testing.T, srv *wire.Server) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "wire")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "node.sock")
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", sock)
	}}}
}

// post posts body to path on client, returning the answer's status and
// problem type ("" for none).
func post(t *testing.T, client *http.Client, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://node/node/v0/"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var p struct{ Type string }
	_ = json.NewDecoder(resp.Body).Decode(&p) // a call answered with no body has no problem
	return resp.StatusCode, p.Type
}

// A hook on a host reaches its node by the node's socket: an event the
// daemon would take is taken in at once (202); one it wouldn't (another
// version, no event, past 16 KiB, not JSON) is a bad request, taken in
// nowhere.
func TestTheHookRoute(t *testing.T) {
	n := newFakeNode()
	client := onSocket(t, wire.NewServer(n, hello(n), discard))
	event := func(v int, name, extra string) string {
		b, err := json.Marshal(model.HookEvent{V: v, ID: "e-1", Event: name, SessionID: "s-1", Wants: extra})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if code, typ := post(t, client, "hook", event(model.HookEventVersion, "Stop", "")); code != http.StatusAccepted || typ != "" {
		t.Errorf("an event: %d %s", code, typ)
	}
	for name, body := range map[string]string{
		"another version": event(model.HookEventVersion+1, "Stop", ""),
		"no event":        event(model.HookEventVersion, "", ""),
		"past 16 KiB":     event(model.HookEventVersion, "Notification", strings.Repeat("x", 16<<10)),
		"not JSON":        "Stop",
	} {
		if code, typ := post(t, client, "hook", body); code != http.StatusBadRequest || typ != "urn:attn:node:bad-request" {
			t.Errorf("%s: %d %s", name, code, typ)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.ingested) != 1 || n.ingested[0].ID != "e-1" || n.ingested[0].Event != "Stop" {
		t.Errorf("took in %+v", n.ingested)
	}
}

// A host's runs start in its own login shell's environment: a start or a
// restart that carries one (the Mac's) is a bad request, and starts
// nothing.
func TestAServedNodeRefusesAnEnvironment(t *testing.T) {
	n := newFakeNode()
	n.start = func(_ context.Context, id string) (node.Started, error) { return node.Started{ID: id}, nil }
	client := onSocket(t, wire.NewServer(n, hello(n), discard))
	for path, body := range map[string]string{
		"start":   `{"ID":"r-000000000001","Harness":"claude","Dir":"/home/dev","Env":["MAC_ONLY=1"]}`,
		"restart": `{"ID":"r-000000000001","Harness":"claude","Dir":"/home/dev","Env":["MAC_ONLY=1"],"Replace":"pid:1:1"}`,
	} {
		if code, typ := post(t, client, path, body); code != http.StatusBadRequest || typ != "urn:attn:node:bad-request" {
			t.Errorf("%s with an environment: %d %s", path, code, typ)
		}
	}
	if code, _ := post(t, client, "start", `{"ID":"r-000000000002","Harness":"claude","Dir":"/home/dev"}`); code != http.StatusOK {
		t.Errorf("start without one: %d", code)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Equal(n.started, []string{"r-000000000002"}) {
		t.Errorf("started %q", n.started)
	}
}

// Each handshake says what the node's runtime makes of the tmux there now,
// read as it answers, not once as the node started; POST sign-in has the
// node look at its sign-in again.
func TestTheSurveyAtEachHandshake(t *testing.T) {
	n := newFakeNode()
	srv := wire.NewServer(n, hello(n), discard)
	versions := []string{"3.4", "3.8"}
	var looked atomic.Int32
	srv.SetSurvey(func(context.Context) model.HostTmux {
		v := versions[0]
		versions = versions[1:]
		return model.HostTmux{Version: v, Starts: v == "3.8"}
	})
	srv.SetSignedIn(func() { looked.Add(1) })
	client := onSocket(t, srv)
	for _, want := range []model.HostTmux{{Version: "3.4"}, {Version: "3.8", Starts: true}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/hello", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var h wire.Hello
		err = json.NewDecoder(resp.Body).Decode(&h)
		resp.Body.Close()
		if err != nil || h.Tmux == nil || *h.Tmux != want {
			t.Errorf("the handshake's tmux: %+v, %v; want %+v", h.Tmux, err, want)
		}
	}
	if code, _ := post(t, client, "sign-in", ""); code != http.StatusNoContent || looked.Load() != 1 {
		t.Errorf("sign-in: %d, looked %d times", code, looked.Load())
	}
}

// What an ending would cut short on a host is as its node's last look had it, once
// attn asks that to look, as before it ends an agent there: the work that goes on
// in the run's process, a command left running once its turn is done, and that the
// look couldn't see it all. None of it is news of its own, which the node's log
// would tell of.
func TestAHostsWorkIsAskedFor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		quiet := node.Run{Key: "pid:1:1", Harness: "codex", RunID: "r-000000000001", Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone}
		busy := quiet
		busy.Work, busy.ShellLeft, busy.Unsure = model.WorkCounts{Shells: 1, Sessions: 2}, true, true
		var now atomic.Pointer[node.Run]
		now.Store(&quiet)
		n := newFakeNode()
		n.snapshot = func() node.Snapshot { return node.Snapshot{Runs: []node.Run{*now.Load()}} }
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)
		for _, want := range []node.Run{busy, quiet} {
			now.Store(&want)
			time.Sleep(3 * time.Second)
			if err := l.remote.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := l.remote.Snapshot().Runs; len(got) != 1 || got[0].Work != want.Work || got[0].ShellLeft != want.ShellLeft || got[0].Unsure != want.Unsure {
				t.Errorf("%+v\nwant %+v", got, want)
			}
		}
	})
}

// Remote.Refresh reuses a recently read snapshot within freshFor instead of
// issuing wire RPCs on every API read request.
func TestRemoteRefreshUsesFreshnessCache(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var refreshes atomic.Int32
		n := newFakeNode()
		n.refresh = func(context.Context) error {
			refreshes.Add(1)
			return nil
		}
		l := serve(t, n, hello(n))
		awaitState(t, l.remote, model.HostConnected)

		// Immediately after connect (snapshot just read), Refresh is a local no-op.
		for range 5 {
			if err := l.remote.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := refreshes.Load(); got != 0 {
			t.Fatalf("wire refreshes within freshFor = %d, want 0", got)
		}

		// Once past freshFor, Refresh issues one wire round-trip, then caches again.
		time.Sleep(3 * time.Second)
		for range 5 {
			if err := l.remote.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if got := refreshes.Load(); got != 1 {
			t.Fatalf("wire refreshes after freshFor = %d, want 1", got)
		}
	})
}

func TestWireGzipLargeSnapshot(t *testing.T) {
	n := newFakeNode()
	runs := make([]node.Run, 40)
	for i := range runs {
		runs[i] = node.Run{
			Key:          fmt.Sprintf("pid:%d:%d", 1000+i, 1700000000+i),
			Harness:      model.HarnessClaude,
			Cwd:          fmt.Sprintf("/home/exedev/projects/service-%02d/backend", i),
			Activity:     model.ActivityRunning,
			Detail:       "running tests and verifying migrations across packages",
			Conversation: node.Conversation{SessionID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i)},
		}
	}
	n.snapshot = func() node.Snapshot { return node.Snapshot{Runs: runs} }
	srv := wire.NewServer(n, hello(n), discard)
	// Verify raw socket response uses Content-Encoding: gzip when requested.
	rawClient := onSocket(t, srv)
	rawClient.Transport.(*http.Transport).DisableCompression = true
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://node/node/v0/snapshot", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := rawClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	compressed, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip snapshot: status=%d encoding=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Encoding"), len(compressed))
	}
	// Verify full Remote/Conn round-trip transparently decompresses and decodes all 40 runs.
	synctest.Test(t, func(t *testing.T) {
		n2 := newFakeNode()
		n2.snapshot = func() node.Snapshot { return node.Snapshot{Runs: runs} }
		l := serve(t, n2, hello(n2))
		awaitState(t, l.remote, model.HostConnected)
		if got := l.remote.Snapshot(); len(got.Runs) != 40 {
			t.Fatalf("Remote.Snapshot: %d runs, want 40", len(got.Runs))
		}
	})
}
