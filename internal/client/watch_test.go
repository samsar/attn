package client_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// scripted serves an event stream that writes script, then holds the
// connection open until the client leaves. It records the query.
func scripted(t *testing.T, script string, query *string) *client.Client {
	t.Helper()
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if query != nil {
			*query = r.URL.RawQuery
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, script)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
}

func TestWatchParsesTheStream(t *testing.T) {
	script := "retry: 2000\n\n" +
		": ping\n\n" +
		"event: reset\nid: 5\ndata: {\"seq\":5}\n\n" +
		"event: other\ndata: ignored\n\n" +
		"data: a message without an event type\n\n" +
		"event: change\r\nid: 6\r\ndata: {\"seq\":6}\r\n\r\n" +
		"event: shutdown\nretry: 1000\ndata: {}\n\n"
	var query string
	c := scripted(t, script, &query)
	s, err := c.Watch(t.Context(), 4)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if query != "since=4" {
		t.Errorf("query %q, want since=4", query)
	}
	want := []client.Event{{Type: client.EventReset, Seq: 5}, {Type: client.EventChange, Seq: 6}, {Type: client.EventShutdown}}
	for _, w := range want {
		ev, err := s.Next()
		if err != nil || ev != w {
			t.Fatalf("Next = %+v, %v; want %+v", ev, err, w)
		}
	}
}

func TestWatchWithoutSince(t *testing.T) {
	var query string
	c := scripted(t, "retry: 2000\n\n", &query)
	s, err := c.Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if query != "" {
		t.Errorf("query %q, want none", query)
	}
}

func TestWatchLineTooLong(t *testing.T) {
	c := scripted(t, "event: change\ndata: "+strings.Repeat("x", 70<<10)+"\n\n", nil)
	s, err := c.Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Next(); !errors.Is(err, client.ErrLineTooLong) {
		t.Errorf("err = %v, want ErrLineTooLong", err)
	}
}

func TestWatchHeartbeatTimeout(t *testing.T) {
	c := scripted(t, "retry: 2000\n\n", nil)
	s, err := c.Watch(t.Context(), 0, client.WithIdleTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	start := time.Now()
	if _, err := s.Next(); !errors.Is(err, client.ErrStreamStale) {
		t.Errorf("err = %v, want ErrStreamStale", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("a silent stream was noticed after %s", d)
	}
}

// A daemon that accepts the connection but never answers fails the watch
// instead of holding it forever.
func TestWatchGivesUpOnASilentDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "attn.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := ln.Accept(); err == nil {
			accepted <- conn
		}
	}()
	t.Cleanup(func() {
		select {
		case conn := <-accepted:
			conn.Close()
		default:
		}
	})

	c := client.New(sock)
	client.SetResponseHeaderTimeout(c, 50*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	stream, err := c.Watch(ctx, 0)
	if err == nil {
		stream.Close()
		t.Fatal("Watch succeeded against a daemon that never answered")
	}
	if ctx.Err() != nil || errors.Is(err, client.ErrDaemonUnreachable) {
		t.Errorf("Watch = %v; want the header timeout, well before the test's deadline, and not unreachable", err)
	}
}

func TestWatchRefusesANonStream(t *testing.T) {
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	}))
	if _, err := c.Watch(t.Context(), 0); err == nil {
		t.Error("a JSON answer was taken for a stream")
	}
}

func TestWatchAgainstTheAPI(t *testing.T) {
	n := apitest.NewNode(node.Snapshot{Health: nodeHealth(2*time.Second, node.HarnessHealth{LastSuccess: time.Now()})})
	s := apitest.Start(t, n, apitest.Options{})
	stream, err := s.Client.Watch(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	ev, err := stream.Next()
	if err != nil || ev.Type != client.EventReset || ev.Seq != s.State.Seq() {
		t.Fatalf("first event %+v, %v", ev, err)
	}
	n.Set(node.Snapshot{
		Runs:   []node.Run{{Key: "pid:1:1", Harness: "claude", Kind: model.KindInteractive, Activity: model.ActivityRunning, Detail: "busy"}},
		Health: nodeHealth(2*time.Second, node.HarnessHealth{LastSuccess: time.Now()}),
	})
	ev, err = stream.Next()
	if err != nil || ev.Type != client.EventChange || ev.Seq != s.State.Seq() {
		t.Errorf("after a change: %+v, %v (seq %d)", ev, err, s.State.Seq())
	}
}
