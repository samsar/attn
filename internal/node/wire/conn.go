package wire

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

var (
	// ErrDropped means the stream to the node was lost or never answered,
	// so the call may or may not have reached the node. It also matches
	// node.ErrNotAnswering.
	ErrDropped error = unanswered("the stream to the node dropped")
	// ErrTooLarge means an answer exceeded its size cap.
	ErrTooLarge = errors.New("the node's answer is too large")
	// errLateWatch means a watch didn't begin within callWait.
	errLateWatch = errors.New("the watch didn't begin in time")
)

// unanswered is an error with its own text that errors.Is matches to
// node.ErrNotAnswering, without repeating that error's text.
type unanswered string

func (e unanswered) Error() string { return string(e) }

func (unanswered) Is(target error) bool { return target == node.ErrNotAnswering }

// baseURL is a placeholder: every call goes over the stream, whatever
// the URL names.
const baseURL = "http://node"

// Conn is one connection to a node over a stream, carrying many calls at
// once. It doesn't redial; a Remote does.
type Conn struct {
	cc       *http.ClientConn
	lost     chan struct{}
	lostOnce sync.Once
}

// Connect opens a connection over stream, which reaches a node's socket.
// The connection owns the stream and closes it on Close.
func Connect(ctx context.Context, stream io.ReadWriteCloser) (*Conn, error) {
	tr := &http.Transport{
		Protocols: protocols(false),
		HTTP2:     http2Config(),
		Proxy:     nil,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return asConn(stream), nil
		},
	}
	cc, err := tr.NewClientConn(ctx, "http", "node:80")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("%w: %w", ErrDropped, err), stream.Close())
	}
	c := &Conn{cc: cc, lost: make(chan struct{})}
	cc.SetStateHook(func(cc *http.ClientConn) {
		if cc.Err() != nil {
			c.markLost()
		}
	})
	return c, nil
}

// Lost is closed once the connection is lost: the stream dropped, a ping
// went unanswered, or Close was called.
func (c *Conn) Lost() <-chan struct{} { return c.lost }

func (c *Conn) markLost() { c.lostOnce.Do(func() { close(c.lost) }) }

func (c *Conn) Close() error {
	c.markLost()
	return c.cc.Close()
}

func (c *Conn) Hello(ctx context.Context) (Hello, error) {
	var h Hello
	_, err := c.call(ctx, http.MethodGet, "hello", nil, nil, &h, maxAnswer)
	return h, err
}

// Snapshot returns the node's view and the call's Timing, from which the
// clock skew is measured.
func (c *Conn) Snapshot(ctx context.Context) (node.Snapshot, Timing, error) {
	var snap node.Snapshot
	t, err := c.call(ctx, http.MethodGet, "snapshot", nil, nil, &snap, maxSnapshot)
	if err != nil {
		return snap, t, err
	}
	if err := checkSnapshot(snap); err != nil {
		return node.Snapshot{}, t, err
	}
	return snap, t, nil
}

// checkSnapshot refuses an answer that names more runs than a node may,
// before the daemon copies it into the board.
func checkSnapshot(snap node.Snapshot) error {
	if n := len(snap.Runs) + len(snap.Unseen); n > maxRuns {
		return fmt.Errorf("%w: its snapshot names %d runs, over %d", ErrTooLarge, n, maxRuns)
	}
	return nil
}

func (c *Conn) Refresh(ctx context.Context) error {
	_, err := c.call(ctx, http.MethodPost, "refresh", nil, struct{}{}, nil, 0)
	return err
}

func (c *Conn) Process(ctx context.Context, run string) (model.Process, error) {
	var p model.Process
	_, err := c.call(ctx, http.MethodGet, "process", url.Values{"run": {run}}, nil, &p, maxAnswer)
	return p, err
}

func (c *Conn) Transcript(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	var t model.Transcript
	_, err := c.call(ctx, http.MethodPost, "transcript", nil, q, &t, maxAnswer)
	return t, err
}

func (c *Conn) Search(ctx context.Context, q node.SearchQuery) (model.Matches, error) {
	var m model.Matches
	_, err := c.call(ctx, http.MethodPost, "search", nil, q, &m, maxAnswer)
	return m, err
}

func (c *Conn) Work(ctx context.Context, q node.WorkQuery) (model.Work, error) {
	var w model.Work
	_, err := c.call(ctx, http.MethodPost, "work", nil, q, &w, maxAnswer)
	return w, err
}

func (c *Conn) Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error) {
	var f model.Facts
	_, err := c.call(ctx, http.MethodPost, "facts", nil, q, &f, maxAnswer)
	return f, err
}

// answerMargin is how long before a start's caller stops waiting the node is
// to answer it, for the answer to come back in.
const answerMargin = time.Second

// within has the node answer a start or a restart before ctx ends, so that
// its caller hears how far it came rather than cut the call off.
func within(ctx context.Context) url.Values {
	by, ok := ctx.Deadline()
	if !ok {
		return nil
	}
	left := time.Until(by)
	return url.Values{"within": {(left - min(answerMargin, left/8)).String()}}
}

func (c *Conn) Start(ctx context.Context, spec node.RunSpec) (node.Started, error) {
	var s node.Started
	_, err := c.call(ctx, http.MethodPost, "start", within(ctx), spec, &s, maxAnswer)
	return s, err
}

func (c *Conn) Restart(ctx context.Context, spec node.RestartSpec) (node.Started, error) {
	var s node.Started
	_, err := c.call(ctx, http.MethodPost, "restart", within(ctx), spec, &s, maxAnswer)
	return s, err
}

func (c *Conn) End(ctx context.Context, run string) error {
	_, err := c.call(ctx, http.MethodPost, "end", nil, runRequest{Run: run}, nil, 0)
	return err
}

func (c *Conn) LeftBehind(ctx context.Context, run string, env []string) ([]string, error) {
	var a leftBehindAnswer
	_, err := c.call(ctx, http.MethodPost, "left-behind", nil, leftBehindRequest{Run: run, Env: env}, &a, maxAnswer)
	return a.Names, err
}

func (c *Conn) Interrupt(ctx context.Context, spec node.InterruptSpec) (bool, error) {
	var a interruptAnswer
	_, err := c.call(ctx, http.MethodPost, "interrupt", nil, spec, &a, maxAnswer)
	return a.Interrupted, err
}

func (c *Conn) Send(ctx context.Context, run string, r node.Reply) error {
	_, err := c.call(ctx, http.MethodPost, "send", nil, sendRequest{Run: run, Reply: r}, nil, 0)
	return err
}

func (c *Conn) AskSignIn(ctx context.Context, harness string) error {
	_, err := c.call(ctx, http.MethodPost, "ask-sign-in", nil, askSignInRequest{Harness: harness}, nil, 0)
	return err
}

func (c *Conn) Stop(ctx context.Context, run string) error {
	_, err := c.call(ctx, http.MethodPost, "stop", nil, runRequest{Run: run}, nil, 0)
	return err
}

func (c *Conn) Hint(ctx context.Context, hints map[string]string) error {
	_, err := c.call(ctx, http.MethodPost, "hint", nil, hintRequest{Hints: hints}, nil, 0)
	return err
}

func (c *Conn) StatusLines(ctx context.Context, setting model.StatusLine, view model.View) error {
	_, err := c.call(ctx, http.MethodPost, "status-lines", nil, statusLinesRequest{Setting: setting, View: view}, nil, 0)
	return err
}

func (c *Conn) Hosting(ctx context.Context) (node.Hosting, error) {
	var h node.Hosting
	_, err := c.call(ctx, http.MethodGet, "hosting", nil, nil, &h, maxAnswer)
	return h, err
}

func (c *Conn) ServerGone(ctx context.Context, server string) (bool, error) {
	var a goneAnswer
	_, err := c.call(ctx, http.MethodGet, "server-gone", url.Values{"server": {server}}, nil, &a, maxAnswer)
	return a.Gone, err
}

func (c *Conn) EndIdle(ctx context.Context) (bool, error) {
	var a endedAnswer
	_, err := c.call(ctx, http.MethodPost, "end-idle", nil, struct{}{}, &a, maxAnswer)
	return a.Ended, err
}

// ReadLog returns a page of the node's log and the call's Timing.
func (c *Conn) ReadLog(ctx context.Context, q node.LogQuery) (node.Page, Timing, error) {
	query := url.Values{
		"epoch": {q.Epoch}, "after": {strconv.FormatUint(q.After, 10)}, "limit": {strconv.Itoa(q.Limit)},
		"view": {strconv.FormatBool(q.View)},
	}
	var p node.Page
	t, err := c.call(ctx, http.MethodGet, "log", query, nil, &p, maxAnswer)
	return p, t, err
}

func (c *Conn) Ack(ctx context.Context, a node.Ack) error {
	_, err := c.call(ctx, http.MethodPost, "ack", nil, a, nil, 0)
	return err
}

// Timing is when a call left and came back, and the node's clock as it
// answered (zero when the answer didn't carry it).
type Timing struct {
	Sent, Received, Clock time.Time
}

// Skew is how far the node's clock is ahead of this one, assuming the
// node answered halfway through the call; zero without the node's clock.
func (t Timing) Skew() time.Duration {
	if t.Clock.IsZero() {
		return 0
	}
	return t.Clock.Sub(t.Sent.Add(t.Received.Sub(t.Sent) / 2))
}

// call sends one call and decodes at most limit bytes of the answer into
// out when out isn't nil. A problem answer becomes an *Error; anything
// that kept the answer from arriving whole is ErrDropped.
func (c *Conn) call(ctx context.Context, method, path string, query url.Values, in, out any, limit int64) (Timing, error) {
	t := Timing{Sent: time.Now()}
	resp, err := c.send(ctx, method, path, query, in)
	if err != nil {
		return t, err
	}
	defer resp.Body.Close()
	t.Received = time.Now()
	if clock, err := time.Parse(time.RFC3339Nano, resp.Header.Get(clockHeader)); err == nil {
		t.Clock = clock
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return t, errorOf(resp.StatusCode, resp.Body)
	}
	if out == nil {
		return t, nil
	}
	var reader io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return t, fmt.Errorf("%w: reading its answer to %s: %w", ErrDropped, path, err)
		}
		defer func() { _ = gz.Close() }() // reading says what it would
		reader = gz
	}
	b, err := io.ReadAll(io.LimitReader(reader, limit+1))
	switch {
	case err != nil:
		return t, fmt.Errorf("%w: reading its answer to %s: %w", ErrDropped, path, err)
	case int64(len(b)) > limit:
		return t, fmt.Errorf("%w: its answer to %s is over %d MiB", ErrTooLarge, path, limit>>20)
	}
	if err := json.Unmarshal(b, out); err != nil {
		return t, fmt.Errorf("the node's answer to %s isn't its JSON: %w", path, err)
	}
	return t, nil
}

// send sends one call and returns the response with its body unread.
func (c *Conn) send(ctx context.Context, method, path string, query url.Values, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("encode the call to %s: %w", path, err)
		}
		body = bytes.NewReader(b)
	}
	target := baseURL + prefix + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("make the call to %s: %w", path, err)
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if path != "watch" {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	resp, err := c.cc.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("%w: calling %s: %w", ErrDropped, path, err)
	}
	return resp, nil
}

// Watch is an open watch on the node: a coalesced signal on Changed after
// each changed event, until it ends.
type Watch struct {
	changed chan struct{}
	ended   chan struct{}
	err     error
	cancel  context.CancelFunc
}

// Watch opens a watch on the node, for a Mac that takes the harnesses takes
// names, by id; the node counts as watched while an open watch says watched.
// A healthy watch begins within firstLookWait, so one that hasn't within
// callWait means a frozen stream, which the pings would take 30 s to
// detect.
func (c *Conn) Watch(ctx context.Context, watched bool, takes []string) (*Watch, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	late := time.AfterFunc(callWait, func() { cancel(errLateWatch) })
	resp, err := c.send(ctx, http.MethodGet, "watch", url.Values{"watched": {strconv.FormatBool(watched)}, "takes": takes}, nil)
	late.Stop()
	switch {
	case err != nil && errors.Is(context.Cause(ctx), errLateWatch):
		cancel(nil)
		return nil, fmt.Errorf("%w: its watch didn't begin within %v", ErrDropped, callWait)
	case err != nil:
		cancel(nil)
		return nil, err
	case resp.StatusCode != http.StatusOK:
		defer resp.Body.Close()
		cancel(nil)
		return nil, errorOf(resp.StatusCode, resp.Body)
	}
	// A watch whose answer began just as the wait ended is already
	// cancelled: it ends at once and the host is redialed.
	w := &Watch{changed: make(chan struct{}, 1), ended: make(chan struct{}), cancel: func() { cancel(nil) }}
	go w.read(resp.Body)
	return w, nil
}

// read reads events until the stream ends, then records why in w.err.
func (w *Watch) read(body io.ReadCloser) {
	defer close(w.ended)
	defer body.Close()
	lines := bufio.NewScanner(body)
	for lines.Scan() {
		if lines.Text() == "event: changed" {
			signal(w.changed)
		}
	}
	w.err = fmt.Errorf("%w: the watch ended", ErrDropped)
	if err := lines.Err(); err != nil {
		w.err = fmt.Errorf("%w: the watch ended: %w", ErrDropped, err)
	}
}

func (w *Watch) Changed() <-chan struct{} { return w.changed }

// Ended is closed once the watch has ended; Err then says why.
func (w *Watch) Ended() <-chan struct{} { return w.ended }

func (w *Watch) Err() error {
	<-w.ended
	return w.err
}

func (w *Watch) Close() {
	w.cancel()
	<-w.ended
}

// asConn returns stream as a net.Conn for HTTP/2. A stream that isn't
// one already gets no deadlines; the pings watch it instead.
func asConn(stream io.ReadWriteCloser) net.Conn {
	if c, ok := stream.(net.Conn); ok {
		return c
	}
	return streamConn{stream}
}

type streamConn struct{ io.ReadWriteCloser }

func (streamConn) LocalAddr() net.Addr              { return streamAddr{} }
func (streamConn) RemoteAddr() net.Addr             { return streamAddr{} }
func (streamConn) SetDeadline(time.Time) error      { return nil }
func (streamConn) SetReadDeadline(time.Time) error  { return nil }
func (streamConn) SetWriteDeadline(time.Time) error { return nil }

type streamAddr struct{}

func (streamAddr) Network() string { return "stream" }
func (streamAddr) String() string  { return "stream" }
