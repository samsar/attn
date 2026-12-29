package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/textutil"
)

// An agent's view reads its tabs here: a conversation's transcript, its
// conversations, and its part of the event log. The transcript is read from
// its node on request; its content is never logged.

// Bounds on the queries.
const (
	maxTranscriptRecords = 500
	maxEventsPage        = state.MaxEvents
	defaultEventsPage    = 100
	// maxWaitSeconds is the longest a transcript read after a cursor waits, the
	// node's own cap.
	maxWaitSeconds = 5
	// busyRetrySeconds is the Retry-After for a read refused because too many
	// reads wait or the harness's sessions are locked: as soon as the board
	// retries a failed one.
	busyRetrySeconds = 2
)

// Transcripts keeps copies of the transcripts Claude deletes (internal/transcripts).
type Transcripts interface {
	// Status is how the keeping stands, for /v1/status.
	Status() model.TranscriptsStatus
	// Transcript is how the transcript of c, an agent's current conversation,
	// stands; nil when there is nothing to say of it.
	Transcript(ctx context.Context, c state.LocalConversation) *model.AgentTranscript
	// Restore puts session's transcript back for a resume in cwd, reporting
	// whether it did: not when Claude has it or attn has no copy.
	Restore(ctx context.Context, cwd, session string) (bool, error)
}

// transcript serves a window of one of an agent's conversations, read from
// its host's node: the current one or the one session names; or, with item,
// the transcript or output of a piece of the current conversation's
// background work (a job's being the job's own conversation), or of session's.
// It returns the end, the records before a cursor, those around a record, or
// those after a cursor, waiting up to wait seconds for something new.
func (s *Server) transcript(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := transcriptQuery(r.URL.Query())
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	item := q.Item
	n, ok := s.agentsTranscript(w, r, id, &q)
	if !ok {
		return
	}
	if tr, ok := s.readTranscript(w, r, n, q, id); ok {
		tr.Agent, tr.Item = id, item
		s.writeJSON(w, r, tr)
	}
}

// agentsTranscript has q name the conversation r asks for of agent id's, and
// returns where it is read; or answers why it isn't, returning false.
func (s *Server) agentsTranscript(w http.ResponseWriter, r *http.Request, id string, q *node.TranscriptQuery) (reader, bool) {
	where, err := s.transcriptOf(id, r.URL.Query().Get("session"), q)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return reader{}, false
	case err != nil:
		s.serverError(w, r, err)
		return reader{}, false
	}
	q.Harness, q.SessionID, q.Cwd = where.Harness, where.SessionID, where.Cwd
	n, err := s.nodeOf(id)
	var host string
	if err == nil {
		host, err = s.opts.State.HostOf(id)
	}
	if err != nil {
		s.nodeOfFailed(w, r, err)
		return reader{}, false
	}
	if host == model.HostLocal {
		host = ""
	}
	return reader{Node: n, host: host}, true
}

// readTranscript reads q from n, for agent id or, with none, for a conversation
// of no agent's; or answers why it can't, returning false. A transcript that is
// gone, or whose host isn't answering, asked for at a record, is read from what the
// search index kept of it.
func (s *Server) readTranscript(w http.ResponseWriter, r *http.Request, n reader, q node.TranscriptQuery, id string) (model.Transcript, bool) {
	if tr, ok, err := s.indexedPage(r.Context(), n.host, q); ok || err != nil {
		switch {
		case errors.Is(err, node.ErrBadCursor):
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		case err != nil:
			s.searchFailed(w, r, err)
		}
		return tr, ok
	}
	// A waiting read ends when its client leaves or when the daemon begins to
	// stop, which would otherwise wait it out.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	tr, err := n.Transcript(ctx, q)
	apart := n.host != "" && errors.Is(err, node.ErrNotAnswering)
	if q.At != "" && (err == nil && tr.Missing || apart) {
		if kept, ok := s.indexedAt(r.Context(), n.host, q); ok {
			if apart {
				kept.Apart = n.host
			}
			tr, err = kept, nil
		}
	}
	switch {
	case errors.Is(err, context.Canceled) && r.Context().Err() == nil && s.stopping.Err() != nil:
		// The daemon is stopping: end the wait as one that found nothing new, and
		// the client asks the next daemon again.
		tr = model.Transcript{SessionID: q.SessionID, End: q.After}
	case err != nil:
		s.transcriptFailed(w, r, id, q.Harness, err)
		return tr, false
	}
	if tr.Records == nil {
		tr.Records = []model.Record{}
	}
	return tr, true
}

// transcriptFailed answers a read or a search of a transcript that failed with
// err, of agent id or, with none, of a conversation of no agent's.
func (s *Server) transcriptFailed(w http.ResponseWriter, r *http.Request, id, harness string, err error) {
	switch {
	case errors.Is(err, node.ErrBadCursor):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, node.ErrBusy):
		s.busy(w, r, err)
	case errors.Is(err, node.ErrLocked):
		s.locked(w, r, err)
	case errors.Is(err, node.ErrNoHarness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.agentsHarness(id, harness))
	case r.Context().Err() != nil:
		// The client left while it was read: nothing failed.
		s.log.Debug("transcript read abandoned", "request_id", requestID(r.Context()), "err", err)
	case errors.Is(err, node.ErrNotAnswering):
		s.notAnswering(w, r, err)
	default:
		s.serverError(w, r, fmt.Errorf("read a transcript of %s: %w", cmp.Or(id, "a conversation"), err))
	}
}

// transcriptOf is the conversation q reads for agent id: the one session
// names, or its current one; for a job q.Item names, which the agent started,
// the job's own conversation, which q then reads in place of the item. An item
// is of the conversation session names, when one does.
func (s *Server) transcriptOf(id, session string, q *node.TranscriptQuery) (node.TranscriptQuery, error) {
	if q.Item != "" && session == "" {
		if job, ok := s.opts.State.Job(id, q.Item); ok {
			q.Item = ""
			return job, nil
		}
	}
	return s.opts.State.Transcript(id, session)
}

// agentsHarness says that agent id's harness isn't one the node runs (an
// attn.db a later attn wrote), and which it runs.
func (s *Server) agentsHarness(id, harness string) string {
	return fmt.Sprintf("%s is an agent of %q, which attn doesn't run here: it runs %s", id, harness, s.runsWords())
}

// transcriptQuery reads a transcript's query: at most one of before, after and
// at, a work item, the most records wanted, and how long to wait.
func transcriptQuery(v url.Values) (node.TranscriptQuery, error) {
	q := node.TranscriptQuery{Before: v.Get("before"), After: v.Get("after"), At: v.Get("at"), Item: v.Get("item")}
	switch {
	case q.Before != "" && q.After != "":
		return q, errors.New("before and after can't both be given")
	case q.At != "" && (q.Before != "" || q.After != ""):
		return q, errors.New("at can't be given with before or after")
	case q.At != "" && !recordID.MatchString(q.At):
		return q, fmt.Errorf("at must be a record's id, not %q", q.At)
	case q.Item != "" && !workItemID.MatchString(q.Item):
		return q, fmt.Errorf("item must be a piece of work's id, not %q", q.Item)
	}
	limit, err := intParam(v, "limit", 0, 1, maxTranscriptRecords)
	if err != nil {
		return q, err
	}
	wait, err := intParam(v, "wait", 0, 0, maxWaitSeconds)
	if err != nil {
		return q, err
	}
	if wait > 0 && q.After == "" {
		return q, errors.New("wait goes with after: only a read after a cursor waits")
	}
	q.Limit, q.Wait = limit, time.Duration(wait)*time.Second
	return q, nil
}

// workItemID is the shape of a work item's id, and recordID of a record's.
var (
	workItemID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	recordID   = regexp.MustCompile(`^[0-9]{1,18}\.[0-9]{1,6}$`)
)

// work serves the background work of an agent's current conversation, read
// from its host's node, refreshed first as its view is: whether unfinished
// work still runs depends on whether its process lives.
func (s *Server) work(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.refresh(r)
	q, live, err := s.opts.State.Work(id)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	n, err := s.nodeOf(id)
	if err != nil {
		s.nodeOfFailed(w, r, err)
		return
	}
	work, err := n.Work(r.Context(), q)
	switch {
	case err != nil && r.Context().Err() != nil:
		s.log.Debug("work read abandoned", "request_id", requestID(r.Context()), "err", err)
		return
	case errors.Is(err, node.ErrBusy):
		s.busy(w, r, err)
		return
	case errors.Is(err, node.ErrNoHarness):
		writeProblem(w, r, http.StatusConflict, problemNoHarness, s.agentsHarness(id, q.Harness))
		return
	case errors.Is(err, node.ErrNotAnswering):
		s.notAnswering(w, r, err)
		return
	case errors.Is(err, node.ErrLocked):
		s.locked(w, r, err)
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("read the background work of %s: %w", id, err))
		return
	}
	s.writeJSON(w, r, s.opts.State.SettleWork(id, work, live))
}

// busy answers a read that the node had no room for, or whose files didn't answer
// in time: not attn's failure either, and to be tried again.
func (s *Server) busy(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Debug("a read was refused for now", "request_id", textutil.LogValue(requestID(r.Context())), "path", textutil.LogValue(r.URL.Path), "err", textutil.LogError(err))
	w.Header().Set("Retry-After", strconv.Itoa(busyRetrySeconds))
	writeProblem(w, r, http.StatusServiceUnavailable, problemTooManyWaiting, err.Error())
}

// locked answers a read of an agent's sessions that its harness held locked
// past the node's wait: not attn's failure, and the node logs it only now
// and then, since each open view retries until it frees.
func (s *Server) locked(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Debug("its harness holds its sessions locked", "request_id", textutil.LogValue(requestID(r.Context())), "path", textutil.LogValue(r.URL.Path), "err", textutil.LogError(err))
	w.Header().Set("Retry-After", strconv.Itoa(busyRetrySeconds))
	writeProblem(w, r, http.StatusServiceUnavailable, problemLocked, err.Error())
}

// conversations serves every conversation of an agent, most recent first,
// refreshed first as its view is: whether one is current depends on whether
// its process lives.
func (s *Server) conversations(w http.ResponseWriter, r *http.Request) {
	s.refresh(r)
	cs, err := s.opts.State.Conversations(r.PathValue("id"))
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, cs)
}

// events serves a page of an agent's event log, most recent first, before a
// seq.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := intParam(q, "limit", defaultEventsPage, 1, maxEventsPage)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	var before int64
	if b := q.Get("before"); b != "" {
		if before, err = strconv.ParseInt(b, 10, 64); err != nil || before < 1 {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("before must be an event's seq, not %q", b))
			return
		}
	}
	s.Sync()
	page, err := s.opts.State.Events(r.PathValue("id"), before, limit)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, page)
}

// intParam is v's integer parameter name, between lo and hi, or def when not
// given.
func intParam(v url.Values, name string, def, lo, hi int) (int, error) {
	s := v.Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be a number from %d to %d, not %q", name, lo, hi, s)
	}
	return n, nil
}
