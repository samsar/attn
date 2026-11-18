package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// Server timeouts. Peers are `attn node dial-stdio` and curl, which send
// headers at once. There is no idle timeout: a connection lives as long as
// its stream, which the pings watch.
const (
	readHeaderTimeout = 10 * time.Second
	shutdownWait      = 5 * time.Second
)

// Request and answer bodies for calls whose bodies aren't contract types.
type (
	runRequest        struct{ Run string }
	sendRequest       struct{ Run, Text string }
	leftBehindRequest struct {
		Run string
		Env []string
	}
	leftBehindAnswer   struct{ Names []string }
	hintRequest        struct{ Hints map[string]string }
	statusLinesRequest struct {
		Setting model.StatusLine
		View    model.View
	}
	goneAnswer  struct{ Gone bool }
	endedAnswer struct{ Ended bool }
)

// Server answers for one node: the handshake, the watch, and every
// contract call except Ingest (hooks reach a node on its own host) and Run
// (the node runs itself). For a node.Logged it also serves the log and
// acks.
type Server struct {
	n     node.Node
	hello Hello
	log   *slog.Logger
	mux   *http.ServeMux
	// logged is n as a node.Logged, or nil.
	logged node.Logged
	// installer names the attn that installed the node, asked at each
	// handshake; nil for none.
	installer func() string

	mu       sync.Mutex
	watchers map[chan struct{}]bool // each open watch, and whether it watches
	watched  bool                   // as last told to the node
}

// NewServer returns a Server for n. hello is its handshake; the clock is
// filled in per answer.
func NewServer(n node.Node, hello Hello, log *slog.Logger) *Server {
	s := &Server{n: n, hello: hello, log: log, mux: http.NewServeMux(), watchers: map[chan struct{}]bool{}}
	s.mux.HandleFunc("GET "+prefix+"hello", s.handshake)
	s.mux.HandleFunc("GET "+prefix+"snapshot", s.snapshot)
	s.mux.HandleFunc("GET "+prefix+"watch", s.watch)
	s.mux.HandleFunc("GET "+prefix+"process", s.process)
	s.mux.HandleFunc("GET "+prefix+"hosting", s.hosting)
	s.mux.HandleFunc("GET "+prefix+"server-gone", s.serverGone)
	s.mux.HandleFunc("POST "+prefix+"refresh", s.refresh)
	s.mux.HandleFunc("POST "+prefix+"transcript", answer(s, n.Transcript))
	s.mux.HandleFunc("POST "+prefix+"work", answer(s, n.Work))
	s.mux.HandleFunc("POST "+prefix+"facts", answer(s, n.Facts))
	s.mux.HandleFunc("POST "+prefix+"start", answer(s, n.Start))
	s.mux.HandleFunc("POST "+prefix+"restart", answer(s, n.Restart))
	s.mux.HandleFunc("POST "+prefix+"end", done(s, func(ctx context.Context, r runRequest) error { return n.End(ctx, r.Run) }))
	s.mux.HandleFunc("POST "+prefix+"left-behind", answer(s, func(ctx context.Context, r leftBehindRequest) (leftBehindAnswer, error) {
		names, err := n.LeftBehind(ctx, r.Run, r.Env)
		return leftBehindAnswer{Names: names}, err
	}))
	s.mux.HandleFunc("POST "+prefix+"send", done(s, func(ctx context.Context, r sendRequest) error { return n.Send(ctx, r.Run, r.Text) }))
	s.mux.HandleFunc("POST "+prefix+"stop", done(s, func(ctx context.Context, r runRequest) error { return n.Stop(ctx, r.Run) }))
	s.mux.HandleFunc("POST "+prefix+"hint", done(s, func(ctx context.Context, r hintRequest) error { return n.Hint(ctx, r.Hints) }))
	s.mux.HandleFunc("POST "+prefix+"status-lines", done(s, func(ctx context.Context, r statusLinesRequest) error {
		return n.StatusLines(ctx, r.Setting, r.View)
	}))
	s.mux.HandleFunc("POST "+prefix+"end-idle", answer(s, func(ctx context.Context, _ struct{}) (endedAnswer, error) {
		ended, err := n.EndIdle(ctx)
		return endedAnswer{Ended: ended}, err
	}))
	if logged, ok := n.(node.Logged); ok {
		s.logged = logged
		s.mux.HandleFunc("GET "+prefix+"log", s.readLog)
		s.mux.HandleFunc("POST "+prefix+"ack", done(s, logged.Ack))
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, problem{Type: problemPrefix + problemNotFound, Title: "no such call", Status: http.StatusNotFound,
			Detail: r.Method + " " + r.URL.Path + " is no call of /node/v0"})
	})
	return s
}

// ServeHTTP answers r, setting the node's clock header.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(clockHeader, time.Now().UTC().Format(time.RFC3339Nano))
	s.mux.ServeHTTP(w, r)
}

// Serve answers on ln until ctx ends, then ends the watches and waits
// briefly for other calls. It closes ln.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	stopping, stop := context.WithCancel(ctx)
	defer stop()
	srv := &http.Server{
		Handler:           s,
		Protocols:         protocols(true),
		HTTP2:             http2Config(),
		ReadHeaderTimeout: readHeaderTimeout,
		BaseContext:       func(net.Listener) context.Context { return stopping },
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelWarn),
	}
	go s.follow(stopping)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	select {
	case err := <-served:
		return fmt.Errorf("serve the node: %w", err)
	case <-ctx.Done():
	}
	// Cancelling the base context ends the watches.
	stop()
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWait)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		s.log.Warn("calls still open as the node stopped serving", "err", err)
		if err := srv.Close(); err != nil {
			s.log.Warn("close the node's connections", "err", err)
		}
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve the node: %w", err)
	}
	return nil
}

// follow signals every open watch on each node change until ctx ends. A
// watch that falls behind has one pending signal, never a backlog.
func (s *Server) follow(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.n.Changed():
			s.mu.Lock()
			for ch := range s.watchers {
				signal(ch)
			}
			s.mu.Unlock()
		}
	}
}

// join registers a watch and returns leave to remove it; the node is
// watched while any open watch says watched.
func (s *Server) join(watched bool) (ch chan struct{}, leave func()) {
	ch = make(chan struct{}, 1)
	s.mu.Lock()
	s.watchers[ch] = watched
	s.tellWatched()
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.watchers, ch)
		s.tellWatched()
		s.mu.Unlock()
	}
}

// tellWatched tells the node when whether it is watched changes. Callers
// hold mu so the node hears changes in order; SetWatched never blocks.
func (s *Server) tellWatched() {
	watched := false
	for _, w := range s.watchers {
		watched = watched || w
	}
	if watched != s.watched {
		s.watched = watched
		s.n.SetWatched(watched)
	}
}

// watch streams server-sent "changed" events: one on open and one after
// each node change, until the client or server leaves.
func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	watched, err := strconv.ParseBool(r.URL.Query().Get("watched"))
	if err != nil {
		badRequest(w, "watched is true or false")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		badRequest(w, "this connection can't stream")
		return
	}
	ch, leave := s.join(watched)
	defer leave()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	signal(ch)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if _, err := fmt.Fprint(w, "event: changed\ndata: {}\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// SetInstaller has each handshake name the attn installer returns as the
// one that put the node there (Hello.InstalledBy), asked at each answer,
// as attn host take may change it while the node runs. Call it before
// Serve.
func (s *Server) SetInstaller(installer func() string) { s.installer = installer }

// handshake answers hello with the current clock, log position and
// installer.
func (s *Server) handshake(w http.ResponseWriter, r *http.Request) {
	h := s.hello
	h.Clock = time.Now()
	if s.logged != nil {
		info := s.logged.LogInfo()
		h.Log = &info
	}
	if s.installer != nil {
		h.InstalledBy = s.installer()
	}
	s.writeJSON(w, r, h)
}

// readLog answers a page of the node's log. Query: epoch, after (a seq),
// limit (default maxLogPage) and view.
func (s *Server) readLog(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lq := node.LogQuery{Epoch: q.Get("epoch"), Limit: maxLogPage}
	var err error
	if v := q.Get("after"); v != "" {
		if lq.After, err = strconv.ParseUint(v, 10, 64); err != nil {
			badRequest(w, "after is a record's seq")
			return
		}
	}
	if v := q.Get("limit"); v != "" {
		if lq.Limit, err = strconv.Atoi(v); err != nil || lq.Limit < 0 {
			badRequest(w, "limit is a count of records")
			return
		}
	}
	if v := q.Get("view"); v != "" {
		if lq.View, err = strconv.ParseBool(v); err != nil {
			badRequest(w, "view is true or false")
			return
		}
	}
	page, err := s.logged.ReadLog(r.Context(), lq)
	s.reply(w, r, page, err)
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, r, s.n.Snapshot())
}

func (s *Server) process(w http.ResponseWriter, r *http.Request) {
	p, err := s.n.Process(r.Context(), r.URL.Query().Get("run"))
	s.reply(w, r, p, err)
}

func (s *Server) hosting(w http.ResponseWriter, r *http.Request) {
	h, err := s.n.Hosting(r.Context())
	s.reply(w, r, h, err)
}

func (s *Server) serverGone(w http.ResponseWriter, r *http.Request) {
	gone, err := s.n.ServerGone(r.URL.Query().Get("server"))
	s.reply(w, r, goneAnswer{Gone: gone}, err)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	if err := s.n.Refresh(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// answer adapts call to a handler that decodes Req and answers Resp.
func answer[Req, Resp any](s *Server, call func(context.Context, Req) (Resp, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !read(w, r, &req) {
			return
		}
		resp, err := call(r.Context(), req)
		s.reply(w, r, resp, err)
	}
}

// done adapts call to a handler that decodes Req and answers 204 or a
// problem.
func done[Req any](s *Server, call func(context.Context, Req) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !read(w, r, &req) {
			return
		}
		if err := call(r.Context(), req); err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// read decodes r's body into v, answering a problem and false when it
// can't. Request bodies (a reply's text, an environment) are never logged.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest)).Decode(v); err != nil {
		badRequest(w, "the body isn't the call's JSON: "+err.Error())
		return false
	}
	return true
}

func (s *Server) reply(w http.ResponseWriter, r *http.Request, v any, err error) {
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.writeJSON(w, r, v)
}

// fail answers err as a problem. Contract errors and calls cut short (the
// Mac gave up, or the node is stopping) log at debug; the node's own
// failures warn. It always writes, since a handler that wrote nothing
// would answer 200.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	p := problemOf(err)
	switch {
	case r.Context().Err() != nil:
		s.log.Debug("a call cut short", "call", r.URL.Path, "err", err)
	case p.Status == http.StatusInternalServerError:
		s.log.Warn("a call failed", "call", r.URL.Path, "err", err)
	default:
		s.log.Debug("a call refused", "call", r.URL.Path, "problem", p.Type)
	}
	writeProblem(w, p)
}

func badRequest(w http.ResponseWriter, detail string) {
	writeProblem(w, problem{Type: problemPrefix + problemBadRequest, Title: "bad request", Status: http.StatusBadRequest, Detail: detail})
}

// writeJSON answers v; a write to a client that has gone logs at debug.
func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(v)
	switch {
	case err == nil:
	case r.Context().Err() != nil:
		s.log.Debug("an answer no one reads", "call", r.URL.Path, "err", err)
	default:
		s.log.Warn("write an answer", "call", r.URL.Path, "err", err)
	}
}

// signal wakes whoever waits on ch without blocking: ch holds one signal,
// and a pending one already says everything.
func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
