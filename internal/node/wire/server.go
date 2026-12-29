package wire

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/textutil"
)

// Server timeouts. Peers are `attn node dial-stdio` and curl, which send
// headers at once. There is no idle timeout: a connection lives as long as
// its stream, which the pings watch.
const (
	readHeaderTimeout = 10 * time.Second
	shutdownWait      = 5 * time.Second
	// firstLookWait is how long a watch waits at most for the node's first look
	// at what the Mac takes: well within callWait, which the Mac gives a watch to
	// begin.
	firstLookWait = callWait / 2
)

// Request and answer bodies for calls whose bodies aren't contract types.
type (
	runRequest  struct{ Run string }
	sendRequest struct {
		Run   string
		Reply node.Reply
	}
	askSignInRequest  struct{ Harness string }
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
	goneAnswer      struct{ Gone bool }
	endedAnswer     struct{ Ended bool }
	interruptAnswer struct{ Interrupted bool }
)

// Server answers for one node: the handshake, the watch, every contract
// call but Run (the node runs itself), and the hooks of its own host. For
// a node.Logged it also serves the log and acks.
type Server struct {
	n     node.Node
	hello Hello
	log   *slog.Logger
	mux   *http.ServeMux
	// calls is each call the server answers, with its class.
	calls []call
	// logged is n as a node.Logged, or nil.
	logged node.Logged
	// installer names the attn that installed the node, survey what its
	// runtime makes of the tmux there, signedIn asks the node to look at its
	// sign-in again, asksSignIn has it ask one harness and waits, and takes
	// tells it which harnesses the Mac takes; each asked per call, nil for none.
	// speaks gives what was said in the conversations there, nil for a node that
	// can't.
	installer  func() string
	survey     func(ctx context.Context) model.HostTmux
	signedIn   func()
	asksSignIn func(ctx context.Context, harness string) error
	takes      func(ids []string)
	speaks     node.Speaks

	mu       sync.Mutex
	watchers map[chan struct{}]bool // each open watch, and whether it watches
	watched  bool                   // as last told to the node
}

// call is one call the server answers: its method and path, and whether it
// changes anything on the node, so a viewer that only reads would be one
// check on writes away.
type call struct {
	pattern string
	write   bool
	handler http.HandlerFunc
}

// NewServer returns a Server for n. hello is its handshake; the clock is
// filled in per answer.
func NewServer(n node.Node, hello Hello, log *slog.Logger) *Server {
	s := &Server{n: n, hello: hello, log: log, mux: http.NewServeMux(), watchers: map[chan struct{}]bool{}}
	s.calls = []call{
		{"GET hello", false, s.handshake},
		{"GET snapshot", false, s.snapshot},
		{"GET watch", false, s.watch},
		{"GET process", false, s.process},
		{"GET hosting", false, s.hosting},
		{"GET server-gone", false, s.serverGone},
		{"POST refresh", false, s.refresh},
		{"POST transcript", false, answer(s, n.Transcript)},
		{"POST search", false, answer(s, n.Search)},
		{"POST work", false, answer(s, n.Work)},
		{"POST facts", false, answer(s, n.Facts)},
		{"POST spoken", false, answer(s, s.spoken)},
		{"POST said", false, s.said},
		{"POST left-behind", false, answer(s, func(ctx context.Context, r leftBehindRequest) (leftBehindAnswer, error) {
			names, err := n.LeftBehind(ctx, r.Run, r.Env)
			return leftBehindAnswer{Names: names}, err
		})},
		{"POST sign-in", false, s.signIn},
		{"POST ask-sign-in", false, done(s, s.askSignIn)},
		{"POST start", true, starting(s, func(spec node.RunSpec) node.RunSpec { return spec }, n.Start)},
		{"POST restart", true, starting(s, func(spec node.RestartSpec) node.RunSpec { return spec.RunSpec }, n.Restart)},
		{"POST end", true, done(s, func(ctx context.Context, r runRequest) error { return n.End(ctx, r.Run) })},
		{"POST send", true, done(s, func(ctx context.Context, r sendRequest) error { return n.Send(ctx, r.Run, r.Reply) })},
		{"POST interrupt", true, answer(s, func(ctx context.Context, spec node.InterruptSpec) (interruptAnswer, error) {
			ok, err := n.Interrupt(ctx, spec)
			return interruptAnswer{Interrupted: ok}, err
		})},
		{"POST stop", true, done(s, func(ctx context.Context, r runRequest) error { return n.Stop(ctx, r.Run) })},
		{"POST hint", true, done(s, func(ctx context.Context, r hintRequest) error { return n.Hint(ctx, r.Hints) })},
		{"POST status-lines", true, done(s, func(ctx context.Context, r statusLinesRequest) error {
			return n.StatusLines(ctx, r.Setting, r.View)
		})},
		{"POST end-idle", true, answer(s, func(ctx context.Context, _ struct{}) (endedAnswer, error) {
			ended, err := n.EndIdle(ctx)
			return endedAnswer{Ended: ended}, err
		})},
		{"POST hook", true, s.hook},
	}
	if logged, ok := n.(node.Logged); ok {
		s.logged = logged
		s.calls = append(s.calls, call{"GET log", false, s.readLog}, call{"POST ack", true, done(s, logged.Ack)})
	}
	for _, c := range s.calls {
		method, path, _ := strings.Cut(c.pattern, " ")
		s.mux.HandleFunc(method+" "+prefix+path, c.handler)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, problem{Type: problemPrefix + problemNotFound, Title: "no such call", Status: http.StatusNotFound,
			Detail: r.Method + " " + r.URL.Path + " is no call of /node/v0"})
	})
	return s
}

// starting adapts a start or restart, whose run spec is spec's, to a
// handler that refuses a spec carrying an environment as a bad request: a
// host's runs start in its own login shell's, and nothing of the Mac's
// goes along. A caller that says how long it waits (within) is answered by
// then, with the run as far as it is.
func starting[Req any](s *Server, spec func(Req) node.RunSpec, call func(context.Context, Req) (node.Started, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !read(w, r, &req) {
			return
		}
		if len(spec(req).Env) > 0 {
			badRequest(w, "a run here starts in its login shell's environment, never one sent")
			return
		}
		ctx := r.Context()
		if v := r.URL.Query().Get("within"); v != "" {
			wait, err := time.ParseDuration(v)
			if err != nil {
				badRequest(w, "within is how long to answer in")
				return
			}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, wait)
			defer cancel()
		}
		started, err := call(ctx, req)
		s.reply(w, r, started, err)
	}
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
// each node change, until the client or server leaves. The first waits, for
// firstLookWait at most, until the node has looked once at each harness the Mac
// takes, whatever came of it: the Mac shows the host as connected from then on,
// and a node that just started would show none of its agents yet.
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
	takes := r.URL.Query()["takes"]
	if s.takes != nil {
		s.takes(takes)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	signal(ch)
	unlooked := func(h node.HarnessHealth) bool { return h.LastAttempt.IsZero() && slices.Contains(takes, h.Harness) }
	late := time.After(firstLookWait) // nil once the first event is out
	for {
		select {
		case <-r.Context().Done():
			return
		case <-late:
		case <-ch:
			if late != nil && slices.ContainsFunc(s.n.Snapshot().Health.Harnesses, unlooked) {
				continue // the look still to come signals ch as it ends
			}
		}
		late = nil
		if _, err := fmt.Fprint(w, "event: changed\ndata: {}\n\n"); err != nil {
			return
		}
		flusher.Flush()
	}
}

// SetInstaller has each handshake name the attn installer returns as the
// one that put the node there (Hello.InstalledBy), asked at each answer,
// as attn host take may change it while the node runs. Call it before
// Serve.
func (s *Server) SetInstaller(installer func() string) { s.installer = installer }

// SetSurvey has each handshake say what the node's runtime makes of the
// tmux there (Hello.Tmux), asked at each answer, as one may be installed
// while the node runs. Call it before Serve.
func (s *Server) SetSurvey(survey func(ctx context.Context) model.HostTmux) { s.survey = survey }

// SetSignedIn has POST sign-in ask the node to look at its sign-in again,
// as attn node sign-in does once a sign-in there ends. Call it before
// Serve; without it the call does nothing.
func (s *Server) SetSignedIn(look func()) { s.signedIn = look }

// SetAsksSignIn has POST ask-sign-in ask the node's harness, by id, whether it is
// signed in, and answer once it has. Call it before Serve; without it the call
// does nothing.
func (s *Server) SetAsksSignIn(ask func(ctx context.Context, harness string) error) {
	s.asksSignIn = ask
}

// SetTakes has each watch tell the node which harnesses, by id, the Mac that
// opened it takes from the node, which hold until the next. Call it before
// Serve.
func (s *Server) SetTakes(takes func(ids []string)) { s.takes = takes }

// handshake answers hello with the current clock, log position, installer
// and tmux.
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
	if s.survey != nil {
		t := s.survey(r.Context())
		h.Tmux = &t
	}
	s.writeJSON(w, r, h)
}

// hook takes one hook event of the node's own host from attn hook, which
// tries the node's socket when no daemon serves the home: decoded as the
// daemon decodes one, then taken in at once, since the hook may be
// holding up a Claude session.
func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	var e model.HookEvent
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHook))
	if err == nil {
		err = json.Unmarshal(body, &e)
	}
	switch {
	case err != nil:
		badRequest(w, "the body isn't a hook event: "+err.Error())
		return
	case e.V != model.HookEventVersion:
		badRequest(w, fmt.Sprintf("a hook event of version %d; this node reads version %d", e.V, model.HookEventVersion))
		return
	case e.Event == "":
		badRequest(w, "a hook event names its event")
		return
	}
	s.n.Ingest(e)
	w.WriteHeader(http.StatusAccepted)
}

// signIn asks the node to look at its sign-in again.
func (s *Server) signIn(w http.ResponseWriter, _ *http.Request) {
	if s.signedIn != nil {
		s.signedIn()
	}
	w.WriteHeader(http.StatusNoContent)
}

// askSignIn has the node ask a harness for its sign-in, whose answer its next
// snapshot has.
func (s *Server) askSignIn(ctx context.Context, r askSignInRequest) error {
	if s.asksSignIn == nil {
		return nil
	}
	return s.asksSignIn(ctx, r.Harness)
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
	call := textutil.LogValue(r.URL.Path)
	switch {
	case r.Context().Err() != nil:
		s.log.Debug("a call cut short", "call", call, "err", textutil.LogError(err))
	case p.Status == http.StatusInternalServerError:
		s.log.Warn("a call failed", "call", call, "err", textutil.LogError(err))
	default:
		s.log.Debug("a call refused", "call", call, "problem", textutil.LogValue(p.Type))
	}
	writeProblem(w, p)
}

// badRequest answers a call the node won't take as asked.
func badRequest(w http.ResponseWriter, detail string) {
	writeProblem(w, problem{Type: problemPrefix + problemBadRequest, Title: "bad request", Status: http.StatusBadRequest, Detail: detail})
}

// gzipMinBytes is the minimum JSON answer size to gzip-compress over SSH.
const gzipMinBytes = 2048

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

// writeJSON answers v; a write to a client that has gone logs at debug. When
// the client accepts gzip and the encoded payload is at least gzipMinBytes,
// the response is compressed with gzip.BestSpeed to cut SSH wire bandwidth.
func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	call := textutil.LogValue(r.URL.Path)
	raw, err := json.Marshal(v)
	if err != nil {
		s.log.Warn("encode an answer", "call", call, "err", textutil.LogError(err))
		return
	}
	raw = append(raw, '\n')
	w.Header().Set("Content-Type", "application/json")
	body := raw
	if len(raw) >= gzipMinBytes && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		var buf bytes.Buffer
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(&buf)
		_, werr := gz.Write(raw)
		cerr := gz.Close()
		gz.Reset(io.Discard)
		gzipWriterPool.Put(gz)
		if werr == nil && cerr == nil && buf.Len() < len(raw) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Vary", "Accept-Encoding")
			body = buf.Bytes()
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, err = w.Write(body)
	switch {
	case err == nil:
	case r.Context().Err() != nil:
		s.log.Debug("an answer no one reads", "call", call, "err", textutil.LogError(err))
	default:
		s.log.Warn("write an answer", "call", call, "err", textutil.LogError(err))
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

// drain takes ch's pending signal, if it holds one.
func drain(ch chan struct{}) {
	select {
	case <-ch:
	default:
	}
}
