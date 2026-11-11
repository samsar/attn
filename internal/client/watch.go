package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/model"
)

type EventType string

const (
	// EventReset means refetch everything: the sequence doesn't continue the
	// one asked for (a first connect, or a new daemon).
	EventReset EventType = "reset"
	// EventChange means something a client shows changed.
	EventChange EventType = "change"
	// EventShutdown means the daemon is stopping; the stream ends.
	EventShutdown EventType = "shutdown"
)

// Event is one notice. Seq is zero for a shutdown.
type Event struct {
	Type EventType
	Seq  uint64
}

var (
	// ErrStreamStale means nothing, not even a keepalive, arrived within the
	// idle timeout, so the stream is presumed dead.
	ErrStreamStale = errors.New("watch stream went quiet")
	// ErrLineTooLong means the stream sent a line over 64 KiB, longer than any
	// attn event.
	ErrLineTooLong = errors.New("watch stream line too long")
)

const (
	maxSSELine = 64 << 10
	// defaultIdleTimeout is three missed keepalives (the daemon pings
	// every 15s).
	defaultIdleTimeout = 45 * time.Second
)

type WatchOption func(*Stream)

// WithIdleTimeout sets how long a stream may be silent before Next fails
// with ErrStreamStale.
func WithIdleTimeout(d time.Duration) WatchOption {
	return func(s *Stream) { s.idleTimeout = d }
}

// Stream is an open watch stream. Next is not safe for concurrent use;
// Close may be called from any goroutine.
type Stream struct {
	body        io.ReadCloser
	r           *bufio.Reader
	cancel      context.CancelFunc
	idleTimeout time.Duration
	idle        *time.Timer
	stale       atomic.Bool
}

// Watch opens the watch stream, resuming after since. Zero means no
// resumption: the stream starts with a reset.
func (c *Client) Watch(ctx context.Context, since uint64, opts ...WatchOption) (*Stream, error) {
	ctx, cancel := context.WithCancel(ctx)
	path := "/v1/watch"
	if since > 0 {
		path += "?since=" + strconv.FormatUint(since, 10)
	}
	resp, err := c.do(ctx, c.http, http.MethodGet, path, nil, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType != "text/event-stream" {
		closeBody(resp)
		cancel()
		return nil, fmt.Errorf("watch stream answered with %q, not an event stream", mediaType)
	}
	s := &Stream{body: resp.Body, r: bufio.NewReaderSize(resp.Body, maxSSELine), cancel: cancel, idleTimeout: defaultIdleTimeout}
	for _, opt := range opts {
		opt(s)
	}
	s.idle = time.AfterFunc(s.idleTimeout, func() {
		s.stale.Store(true)
		cancel()
	})
	return s, nil
}

// Next returns the next reset, change or shutdown event. Comments
// (keepalives), retry hints and events of other types are consumed
// silently; attn clients reconnect on their own schedule.
func (s *Stream) Next() (Event, error) {
	var event, data string
	for {
		line, err := s.readLine()
		if err != nil {
			if s.stale.Load() {
				return Event{}, ErrStreamStale
			}
			return Event{}, err
		}
		s.idle.Reset(s.idleTimeout)

		if line == "" {
			ev, ok, err := dispatch(event, data)
			if err != nil || ok {
				return ev, err
			}
			event, data = "", ""
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "event":
			event = value
		case "data":
			if data != "" {
				data += "\n"
			}
			data += value
		}
	}
}

// dispatch turns a complete message into an event; ok is false for a type
// attn doesn't use.
func dispatch(event, data string) (ev Event, ok bool, err error) {
	switch t := EventType(event); t {
	case EventShutdown:
		return Event{Type: t}, true, nil
	case EventReset, EventChange:
		var n model.Notice
		if err := json.Unmarshal([]byte(data), &n); err != nil {
			return Event{}, false, fmt.Errorf("decode %s event: %w", t, err)
		}
		return Event{Type: t, Seq: n.Seq}, true, nil
	}
	return Event{}, false, nil
}

func (s *Stream) readLine() (string, error) {
	line, err := s.r.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return "", ErrLineTooLong
	case err != nil:
		return "", err
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), nil
}

// Close ends the stream. Closing a body being read reports nothing useful,
// so it returns nothing.
func (s *Stream) Close() {
	s.idle.Stop()
	s.cancel()
	s.body.Close()
}
