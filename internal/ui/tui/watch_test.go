package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// waitMsg returns the next message of type T the watcher sends within a few
// seconds, dropping others.
func waitMsg[T tea.Msg](t *testing.T, msgs <-chan tea.Msg) T {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case msg := <-msgs:
			if m, ok := msg.(T); ok {
				return m
			}
		case <-deadline:
			var zero T
			t.Fatalf("no %T within 5s", zero)
			return zero
		}
	}
}

// Against the real API: losing the daemon shows as disconnected, and a daemon
// back on the socket brings a reconnect and a refetch.
func TestWatchShowsDisconnectAndReconnect(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{
		Runs: []node.Run{{Key: "pid:1:1", Harness: "claude", PID: 1, Kind: model.KindInteractive, Cwd: "/Users/test/p", Name: "p-name",
			Activity: model.ActivityRunning, Detail: "busy"}},
		Health: node.Health{Interval: 2 * time.Second, Harnesses: []node.HarnessHealth{{Harness: "claude", LastSuccess: time.Now()}}},
	})
	s := apitest.Start(t, n, apitest.Options{})
	msgs := make(chan tea.Msg, 64)
	go watch(t.Context(), streams(s.Client), func(msg tea.Msg) { msgs <- msg }, func() time.Time { return testNow })

	waitMsg[connectedMsg](t, msgs)
	if ev := waitMsg[noticeMsg](t, msgs); ev.event.Seq != s.State.Seq() {
		t.Errorf("first notice %+v, want a reset at %d", ev.event, s.State.Seq())
	}

	m := newModel(t.Context(), s.Client, apps(&fakeTerminal{}), &fakeOpener{app: model.TerminalITerm2}, func() time.Time { return testNow })
	m = send(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	m = send(t, m, m.fetchCmd()())
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "p-name") {
		t.Fatalf("the board didn't load:\n%s", plain)
	}

	s.Stop(t)
	m = send(t, m, waitMsg[disconnectedMsg](t, msgs))
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "disconnected from the daemon since") || !strings.Contains(plain, "showing the board as of") {
		t.Errorf("no disconnected state:\n%s", plain)
	}

	s.Restart(t)
	next, cmd := m.Update(waitMsg[connectedMsg](t, msgs))
	m = next.(Model)
	if cmd == nil {
		t.Fatal("reconnecting didn't refetch")
	}
	m = send(t, m, cmd())
	if plain := ansi.Strip(m.View().Content); strings.Contains(plain, "disconnected") || !strings.Contains(plain, "p-name") {
		t.Errorf("after reconnecting:\n%s", plain)
	}
}

// While the board takes nothing (its terminal handed to attn attach), the
// stream is still read, so it never goes quiet, and an ended stream is
// reopened. Back, the board takes the message being delivered as it left,
// then one merged message for everything since: here the reconnect, never
// the disconnect before it.
func TestWatchReadsOnWhileTheBoardTakesNothing(t *testing.T) {
	opened := fakeStreams(make(chan *fakeStream))
	handing := make(chan tea.Msg, 8) // each message, as the board is handed it
	board := make(chan tea.Msg)      // the board takes a message only as the test reads one
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watch(ctx, opened.open, func(msg tea.Msg) {
			handing <- msg
			select { // as the program's Send, which gives up as the board ends
			case board <- msg:
			case <-ctx.Done():
			}
		}, func() time.Time { return testNow })
	}()
	first := opened.next(t)
	if msg := nextMsg(t, board); msg != (connectedMsg{}) {
		t.Fatalf("first %#v, want the connect", msg)
	}
	<-handing

	notice := func(seq uint64) client.Event { return client.Event{Type: client.EventChange, Seq: seq} }
	first.say(t, notice(1), nil)
	if msg := nextMsg(t, handing); msg != (noticeMsg{event: notice(1)}) {
		t.Fatalf("handing the board %#v, want the first notice", msg)
	}
	first.say(t, notice(2), nil)
	first.say(t, notice(3), nil)
	first.say(t, client.Event{}, client.ErrStreamStale)
	second := opened.next(t)
	if second.since != 3 {
		t.Errorf("reopened after %d, want after the last notice, 3", second.since)
	}
	second.say(t, notice(4), nil) // read once the reconnect was put

	if msg := nextMsg(t, board); msg != (noticeMsg{event: notice(1)}) {
		t.Errorf("back, the board took %#v, want the notice it was handed as it went", msg)
	}
	if msg := nextMsg(t, board); msg != (connectedMsg{}) {
		t.Errorf("then %#v, want the reconnect alone", msg)
	}
	cancel()
	<-done
}

// What the board hasn't taken collapses into one equivalent message.
func TestMerge(t *testing.T) {
	notice := func(seq uint64) noticeMsg { return noticeMsg{event: client.Event{Type: client.EventChange, Seq: seq}} }
	first := disconnectedMsg{err: "the daemon stopped", at: testNow}
	later := disconnectedMsg{err: "connection refused", at: testNow.Add(time.Second)}
	for _, tt := range []struct {
		name                string
		pending, next, want tea.Msg
	}{
		{"a notice after a notice", notice(1), notice(2), notice(2)},
		{"a notice after a connect", connectedMsg{}, notice(2), connectedMsg{}},
		{"a connect after a notice", notice(1), connectedMsg{}, connectedMsg{}},
		{"a disconnect after a notice", notice(1), first, first},
		{"a disconnect after a connect", connectedMsg{}, first, first},
		{"a connect after a disconnect", first, connectedMsg{}, connectedMsg{}},
		{"a disconnect after a disconnect", first, later, first},
	} {
		if got := merge(tt.pending, tt.next); got != tt.want {
			t.Errorf("%s: %#v, want %#v", tt.name, got, tt.want)
		}
	}
}

// fakeStreams opens watch streams the test drives, handing each to it.
type fakeStreams chan *fakeStream

func (f fakeStreams) open(ctx context.Context, since uint64) (stream, error) {
	s := &fakeStream{ctx: ctx, since: since, says: make(chan fakeSaid)}
	select {
	case f <- s:
		return s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// next is the stream watch opens next, within a few seconds.
func (f fakeStreams) next(t *testing.T) *fakeStream {
	t.Helper()
	select {
	case s := <-f:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no stream opened within 5s")
		return nil
	}
}

// fakeStream yields what the test has it say, as it is read, until its
// context ends.
type fakeStream struct {
	ctx   context.Context
	since uint64
	says  chan fakeSaid
}

// fakeSaid is an event, or the error that ends a stream.
type fakeSaid struct {
	ev  client.Event
	err error
}

func (s *fakeStream) Next() (client.Event, error) {
	select {
	case next := <-s.says:
		return next.ev, next.err
	case <-s.ctx.Done():
		return client.Event{}, s.ctx.Err()
	}
}

func (*fakeStream) Close() {}

// say makes s yield ev, or end with err, failing the test if it isn't read
// within a few seconds.
func (s *fakeStream) say(t *testing.T, ev client.Event, err error) {
	t.Helper()
	select {
	case s.says <- fakeSaid{ev: ev, err: err}:
	case <-time.After(5 * time.Second):
		t.Fatalf("the stream wasn't read on: %+v, %v unsaid", ev, err)
	}
}

// nextMsg is the next message the watch sends the board, within a few
// seconds.
func nextMsg(t *testing.T, board <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-board:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("nothing sent within 5s")
		return nil
	}
}

func TestJitteredStaysWithinHalfToWhole(t *testing.T) {
	seen := map[bool]bool{}
	for range 1000 {
		d := jittered(maxBackoff)
		if d < maxBackoff/2 || d > maxBackoff {
			t.Fatalf("jittered(%s) = %s, outside [%s, %s]", maxBackoff, d, maxBackoff/2, maxBackoff)
		}
		seen[d < 3*maxBackoff/4] = true
	}
	if len(seen) != 2 {
		t.Error("1000 waits all fell in one half of the range: no jitter")
	}
}

// Once the daemon runs the build that replaced the board's own, the board
// says it is the old build, from the fetch after its reconnect; while
// disconnected, the board's staleness comes first.
func TestBoardSaysWhenItIsTheOldBuild(t *testing.T) {
	f := loadFixture(t, "mixed")
	newer := &model.Executable{Path: "/Users/test/projects/attn/bin/attn", Device: 16777230, Inode: 1002}
	m, api := apiModel(t, f, 120, 32)
	var asked []model.DaemonInfo
	m.outdated = func(d model.DaemonInfo) bool {
		asked = append(asked, d)
		return d.Executable != nil && *d.Executable == *newer
	}
	const notice = "attn was upgraded · the board opens again by itself"

	m = send(t, m, disconnectedMsg{err: "the daemon stopped", at: testNow})
	api.f.Status.Daemon.Executable = newer // the client that replaced it
	next, cmd := m.Update(connectedMsg{})
	m = next.(Model)
	if bar := ansi.Strip(m.locationBar()); strings.Contains(bar, notice) {
		t.Errorf("the notice shows before the fetch: %q", bar)
	}
	m = run(t, m, cmd)
	if bar := ansi.Strip(m.locationBar()); !strings.Contains(bar, notice) {
		t.Errorf("location bar %q lacks %q", bar, notice)
	}
	if len(asked) != 1 || asked[0].Executable != newer {
		t.Errorf("the check was asked about %+v", asked)
	}
	m = send(t, m, disconnectedMsg{err: "the daemon stopped", at: testNow})
	if bar := ansi.Strip(m.locationBar()); !strings.Contains(bar, "showing the board as of") || strings.Contains(bar, notice) {
		t.Errorf("disconnected, the location bar is %q", bar)
	}

	// A board without the check never says so.
	m, _ = apiModel(t, f, 120, 32)
	if next, cmd := m.Update(connectedMsg{}); strings.Contains(ansi.Strip(run(t, next.(Model), cmd).locationBar()), notice) {
		t.Error("a board without the check says it is outdated")
	}
}
