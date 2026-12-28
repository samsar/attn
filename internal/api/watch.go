package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// The watch stream (GET /v1/watch) sends change notices over server-sent
// events; clients refetch what they show. Each client's buffer holds one
// notice, the latest, so a slow client never blocks the daemon or grows
// its memory: it just sees fewer, later sequence numbers.

var (
	errTooManyWatchers = errors.New("too many watch streams")
	errHubClosed       = errors.New("the daemon is shutting down")
)

// hub fans change notices out to the open watch streams.
type hub struct {
	max       int
	onWatched func(bool) // told when the node is first watched, and when no longer

	mu    sync.Mutex
	start uint64 // the sequence this daemon started at
	seq   uint64
	subs  map[*subscriber]struct{}
	// held means the chief's errands are due, which counts as a watcher (hold),
	// as an open board does.
	held   bool
	closed bool
	done   chan struct{} // closed on shutdown
	// watchMu serializes onWatched notifications outside mu so SetWatched
	// never runs while mu is held; notified is the last value sent to onWatched.
	watchMu  sync.Mutex
	notified bool
	// changed is signalled at every published notice, for the daemon's own
	// followers (RunHints), which watch no stream: a stream would make the node
	// poll as fast as for a board. It coalesces.
	changed chan struct{}
}

// subscriber is one open stream: a buffer of one notice.
type subscriber struct {
	notices chan uint64
}

func newHub(start uint64, maxStreams int, onWatched func(bool)) *hub {
	return &hub{
		max:       maxStreams,
		onWatched: onWatched,
		start:     start,
		seq:       start,
		subs:      map[*subscriber]struct{}{},
		done:      make(chan struct{}),
		changed:   make(chan struct{}, 1),
	}
}

// admits reports why a new stream would be refused, or nil. Callers hold mu.
func (h *hub) admits() error {
	switch {
	case h.closed:
		return errHubClosed
	case len(h.subs) >= h.max:
		return errTooManyWatchers
	}
	return nil
}

// wouldAdmit is admits for a caller that opens no stream.
func (h *hub) wouldAdmit() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.admits()
}

// subscribe opens a stream and returns it with the sequence range at that
// moment: notices published after it arrive on the subscriber.
func (h *hub) subscribe() (sub *subscriber, start, current uint64, err error) {
	h.mu.Lock()
	if err := h.admits(); err != nil {
		h.mu.Unlock()
		return nil, 0, 0, err
	}
	sub = &subscriber{notices: make(chan uint64, 1)}
	h.subs[sub] = struct{}{}
	start, current = h.start, h.seq
	h.mu.Unlock()
	h.notifyWatched()
	return sub, start, current, nil
}

func (h *hub) unsubscribe(sub *subscriber) {
	h.mu.Lock()
	if _, ok := h.subs[sub]; !ok {
		h.mu.Unlock()
		return
	}
	delete(h.subs, sub)
	h.mu.Unlock()
	h.notifyWatched()
}

// hold sets whether the chief's errands are due: while they are, the node is
// watched as for an open board, so it refreshes the account's usage, which
// their pause reads.
func (h *hub) hold(due bool) {
	h.mu.Lock()
	h.held = due
	h.mu.Unlock()
	h.notifyWatched()
}

// notifyWatched calls onWatched outside mu whenever whether the node is
// watched (a stream is open, or errands are due) differs from the last value
// notified. watchMu preserves notification order without holding mu.
func (h *hub) notifyWatched() {
	h.watchMu.Lock()
	defer h.watchMu.Unlock()
	h.mu.Lock()
	now := len(h.subs) > 0 || h.held
	if now == h.notified {
		h.mu.Unlock()
		return
	}
	h.notified = now
	h.mu.Unlock()
	h.onWatched(now)
}

// publish tells every stream about seq, replacing a notice a stream hasn't
// sent yet. It never blocks. A sequence no newer than the last is ignored.
func (h *hub) publish(seq uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if seq <= h.seq {
		return
	}
	h.seq = seq
	select {
	case h.changed <- struct{}{}:
	default: // one is pending already
	}
	for sub := range h.subs {
		select {
		case <-sub.notices: // drop the stale notice
		default:
		}
		sub.notices <- seq
	}
}

// close ends every stream with a shutdown event, and refuses new ones.
func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.done)
	}
}

func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// SSE messages.
const (
	retryOnConnect  = "retry: 2000\n\n"
	shutdownMessage = "event: shutdown\nretry: 1000\ndata: {}\n\n"
	pingMessage     = ": ping\n\n"
)

func notice(event string, seq uint64) string {
	return fmt.Sprintf("event: %s\nid: %d\ndata: {\"seq\":%d}\n\n", event, seq, seq)
}

// firstNotice is what a client resuming from since needs to hear at once:
// nothing if it is current, a change if it missed some of this daemon's
// changes, and a reset if since isn't from this daemon (or there is none).
func firstNotice(since uint64, hasSince bool, start, current uint64) string {
	switch {
	case !hasSince, since < start, since > current:
		return notice("reset", current)
	case since == current:
		return ""
	}
	return notice("change", current)
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	since, hasSince, err := parseSince(r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	// HEAD answers what GET would, without the stream: it never takes a
	// slot or counts as a watcher, which would speed up polling for nobody.
	if r.Method == http.MethodHead {
		if err := s.hub.wouldAdmit(); err != nil {
			s.refuseWatch(w, r, err)
			return
		}
		startStream(w)
		return
	}
	sub, start, current, err := s.hub.subscribe()
	if err != nil {
		s.refuseWatch(w, r, err)
		return
	}
	defer s.hub.unsubscribe(sub)

	startStream(w)
	id := requestID(r.Context())
	s.log.Debug("watch stream opened", "request_id", id, "watchers", s.hub.count())
	defer s.log.Debug("watch stream closed", "request_id", id)

	rc := http.NewResponseController(w)
	if err := s.send(w, rc, retryOnConnect+firstNotice(since, hasSince, start, current)); err != nil {
		return
	}
	ping := time.NewTicker(s.opts.PingInterval)
	defer ping.Stop()
	for {
		var msg string
		select {
		case <-r.Context().Done():
			return
		case <-s.hub.done:
			s.sendLast(w, rc, r, shutdownMessage)
			return
		case seq := <-sub.notices:
			msg = notice("change", seq)
		case <-ping.C:
			msg = pingMessage
		}
		if err := s.send(w, rc, msg); err != nil {
			s.log.Debug("watch stream write failed", "request_id", id, "err", err)
			return
		}
	}
}

// refuseWatch answers a stream the hub won't admit: 503, with how long to
// wait before trying again.
func (s *Server) refuseWatch(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errHubClosed) {
		w.Header().Set("Retry-After", "1")
		writeProblem(w, r, http.StatusServiceUnavailable, problemShuttingDown, "the daemon is shutting down")
		return
	}
	w.Header().Set("Retry-After", "5")
	writeProblem(w, r, http.StatusServiceUnavailable, problemTooManyWatchers,
		fmt.Sprintf("at most %d watch streams may be open", s.opts.MaxWatchers))
}

func startStream(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
}

// send writes msg and flushes it within the write timeout: a client that
// stops reading ends its stream rather than holding a goroutine forever.
func (s *Server) send(w http.ResponseWriter, rc *http.ResponseController, msg string) error {
	if err := rc.SetWriteDeadline(time.Now().Add(s.opts.WriteTimeout)); err != nil {
		return err
	}
	if _, err := io.WriteString(w, msg); err != nil {
		return err
	}
	return rc.Flush()
}

// sendLast sends a stream's final message. The stream ends either way, so
// a failure is only worth a debug line.
func (s *Server) sendLast(w http.ResponseWriter, rc *http.ResponseController, r *http.Request, msg string) {
	if err := s.send(w, rc, msg); err != nil {
		s.log.Debug("watch stream's last write failed", "request_id", requestID(r.Context()), "err", err)
	}
}

// parseSince reads the since query parameter: the last sequence the client
// saw.
func parseSince(r *http.Request) (since uint64, ok bool, err error) {
	q := r.URL.Query()
	if !q.Has("since") {
		return 0, false, nil
	}
	since, err = strconv.ParseUint(q.Get("since"), 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("since must be a sequence number, not %q", q.Get("since"))
	}
	return since, true, nil
}
