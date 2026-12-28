package api

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// sse reads a watch stream message by message.
type sse struct {
	t    *testing.T
	resp *http.Response
	r    *bufio.Reader
}

func openWatch(t *testing.T, c *http.Client, query string) *sse {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://attn/v1/watch"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("watch answered %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return &sse{t: t, resp: resp, r: bufio.NewReader(resp.Body)}
}

// next is the next message, up to its blank line, within a second.
func (s *sse) next() string {
	s.t.Helper()
	got := make(chan string, 1)
	go func() {
		var msg strings.Builder
		for {
			line, err := s.r.ReadString('\n')
			if err != nil {
				got <- msg.String() + "<" + err.Error() + ">"
				return
			}
			if line == "\n" {
				got <- msg.String()
				return
			}
			msg.WriteString(line)
		}
	}()
	select {
	case m := <-got:
		return m
	case <-time.After(time.Second):
		s.t.Fatal("no message within 1s")
		return ""
	}
}

func change(seq uint64) string {
	return fmt.Sprintf("event: change\nid: %d\ndata: {\"seq\":%d}\n", seq, seq)
}

func reset(seq uint64) string {
	return fmt.Sprintf("event: reset\nid: %d\ndata: {\"seq\":%d}\n", seq, seq)
}

func TestWatchFirstNotice(t *testing.T) {
	f := newFixture(t, nil, testRun("a", model.ActivityRunning, ""))
	c := f.serveSocket(t)
	start := uint64(testStart.UnixMilli())
	f.node.set(testRun("a", model.ActivityRunning, ""), testRun("b", model.ActivityRunning, ""))
	f.srv.Sync()
	current := f.srv.opts.State.Seq()
	if current != start+2 {
		t.Fatalf("seq %d, want start+2", current)
	}

	tests := []struct {
		name, query, want string
	}{
		{"no since", "", reset(current)},
		{"since from before this daemon", fmt.Sprintf("?since=%d", start-1), reset(current)},
		{"since ahead of this daemon", fmt.Sprintf("?since=%d", current+1), reset(current)},
		{"since this daemon's start", fmt.Sprintf("?since=%d", start), change(current)},
		{"since an older sequence", fmt.Sprintf("?since=%d", start+1), change(current)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := openWatch(t, c, tt.query)
			if got := s.next(); got != "retry: 2000\n" {
				t.Errorf("first message %q, want the retry hint", got)
			}
			if got := s.next(); got != tt.want {
				t.Errorf("notice %q, want %q", got, tt.want)
			}
		})
	}
}

// A client that is current hears nothing until the next change.
func TestWatchCurrentThenChanges(t *testing.T) {
	f := newFixture(t, nil)
	c := f.serveSocket(t)
	current := f.srv.opts.State.Seq()
	s := openWatch(t, c, fmt.Sprintf("?since=%d", current))
	if got := s.next(); got != "retry: 2000\n" {
		t.Fatalf("first message %q", got)
	}
	waitFor(t, func() bool { return f.srv.hub.count() == 1 })

	f.node.set(testRun("a", model.ActivityNeedsYou, model.BecauseApproval))
	f.srv.Sync()
	if got := s.next(); got != change(current+1) {
		t.Errorf("after a change: %q", got)
	}
	f.srv.Sync() // nothing changed: no notice
	f.node.set()
	f.srv.Sync()
	if got := s.next(); got != change(current+2) {
		t.Errorf("after a second change: %q", got)
	}
}

func TestWatchPing(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.PingInterval = 20 * time.Millisecond })
	c := f.serveSocket(t)
	s := openWatch(t, c, "")
	s.next() // retry
	s.next() // reset
	if got := s.next(); got != ": ping\n" {
		t.Errorf("keepalive %q", got)
	}
}

// Publishing never waits on a subscriber, and one that doesn't read sees
// only the latest notice.
func TestHubCoalesces(t *testing.T) {
	h := newHub(1000, 64, func(bool) {})
	sub, _, _, err := h.subscribe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		for seq := uint64(1001); seq <= 2000; seq++ {
			h.publish(seq)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("publishing to a subscriber that doesn't read blocked")
	}
	if got := <-sub.notices; got != 2000 {
		t.Errorf("subscriber sees %d, want only the latest, 2000", got)
	}
	select {
	case got := <-sub.notices:
		t.Errorf("a second notice %d is buffered", got)
	default:
	}
	h.publish(1500) // older than the last: ignored
	select {
	case got := <-sub.notices:
		t.Errorf("an old sequence %d was published", got)
	default:
	}
}

func TestWatchLimitAndWatched(t *testing.T) {
	f := newFixture(t, nil)
	c := f.serveSocket(t)
	streams := make([]*sse, 0, 64)
	for range 64 {
		s := openWatch(t, c, "")
		s.next()
		streams = append(streams, s)
	}
	waitFor(t, func() bool { return f.srv.hub.count() == 64 })

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://attn/v1/watch", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" ||
		!strings.Contains(body, problemTooManyWatchers) || resp.Header.Get("Content-Type") != "application/problem+json" {
		t.Errorf("65th watcher: %d, Retry-After %q, %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}

	for _, s := range streams {
		s.resp.Body.Close()
	}
	waitFor(t, func() bool { return f.srv.hub.count() == 0 })
	if got := f.node.watchedCalls(); !slices.Equal(got, []bool{true, false}) {
		t.Errorf("SetWatched calls %v, want [true false]: on the first stream and after the last", got)
	}
}

func TestWatchShutdown(t *testing.T) {
	f := newFixture(t, nil)
	c := f.serveSocket(t)
	streams := []*sse{openWatch(t, c, ""), openWatch(t, c, "")}
	for _, s := range streams {
		s.next()
		s.next()
	}
	waitFor(t, func() bool { return f.srv.hub.count() == 2 })

	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := f.srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("shutdown with open streams took %s", d)
	}
	for _, s := range streams {
		if got := s.next(); got != "event: shutdown\nretry: 1000\ndata: {}\n" {
			t.Errorf("last message %q", got)
		}
	}
}

// HEAD answers what GET would without opening a stream: the stream's
// headers, or the same 503 at the cap and while shutting down.
func TestWatchHead(t *testing.T) {
	f := newFixture(t, func(o *Options) { o.MaxWatchers = 1 })
	c := f.serveSocket(t)
	head := func() *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodHead, "http://attn/v1/watch", nil)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := head(); resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Errorf("HEAD /v1/watch: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if calls := f.node.watchedCalls(); len(calls) != 0 {
		t.Errorf("HEAD /v1/watch set watched %v; it opens no stream", calls)
	}

	openWatch(t, c, "").next()
	waitFor(t, func() bool { return f.srv.hub.count() == 1 })
	if resp := head(); resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "5" {
		t.Errorf("HEAD at the cap: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}

	f.srv.hub.close()
	if resp := head(); resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
		t.Errorf("HEAD while shutting down: %d, Retry-After %q", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

// A stream asked for once shutdown has begun is refused with a retry hint,
// as HEAD is; the open ones got their shutdown event.
func TestWatchRefusedWhileShuttingDown(t *testing.T) {
	f := newFixture(t, nil)
	f.srv.hub.close()
	rec := f.do(t, http.MethodGet, "/v1/watch", nil)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("watch while shutting down: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if p := decode[model.Problem](t, rec, "application/problem+json"); p.Type != problemShuttingDown || p.Detail != "the daemon is shutting down" {
		t.Errorf("problem %+v", p)
	}
}

// hub must not hold its mutex while invoking onWatched (SetWatched), so
// publish and count never block behind slow remote SetWatched calls.
func TestHubReleasesLockBeforeOnWatched(t *testing.T) {
	inCallback := make(chan struct{})
	release := make(chan struct{})
	h := newHub(1, 8, func(watched bool) {
		if watched {
			close(inCallback)
			<-release
		}
	})
	subDone := make(chan struct{})
	go func() {
		_, _, _, _ = h.subscribe()
		close(subDone)
	}()
	<-inCallback
	// publish and count must not block while onWatched is running.
	opsDone := make(chan struct{})
	go func() {
		h.publish(2)
		_ = h.count()
		close(opsDone)
	}()
	select {
	case <-opsDone:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("hub blocked publish/count while onWatched was running")
	}
	close(release)
	<-subDone
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 2s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
