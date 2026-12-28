package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/search"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// Search finds conversations by what was said in them (internal/search). What
// is searched for is never logged.
type Search interface {
	// Status is how the index stands, for /v1/status.
	Status() model.SearchStatus
	Find(ctx context.Context, query string, limit int) (model.Found, error)
	Best(ctx context.Context, query string) (map[string]search.Hit, error)
	In(ctx context.Context, session string) (harnessID, folder string, err error)
	Said(ctx context.Context, session, item string, q store.SaidQuery) (store.SaidPage, error)
	Rebuild() error
}

// indexCursor begins a cursor into what the index kept of a conversation.
const indexCursor = "index:"

// search serves the conversations where one message holds every word of q, each
// with its agent where attn knows one, or how to resume it.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	limit, err := intParam(r.URL.Query(), "limit", search.MaxFound, 1, search.MaxFound)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if s.opts.Search == nil {
		s.searchFailed(w, r, noSearch)
		return
	}
	found, err := s.opts.Search.Find(r.Context(), state.CleanSearch(r.URL.Query().Get("q")), limit)
	if err != nil {
		s.searchFailed(w, r, err)
		return
	}
	known, err := s.opts.State.LocalConversations()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	agents := make(map[string]state.LocalConversation, len(known))
	for _, c := range known {
		agents[c.SessionID] = c
	}
	for i := range found.Conversations {
		c := &found.Conversations[i]
		c.Folder = s.opts.State.FolderName(c.Cwd)
		if a, ok := agents[c.SessionID]; ok {
			c.Agent, c.AgentTitle, c.OnBoard, c.Current = a.AgentID, a.Title, a.OnBoard, a.Current
		} else if c.Source == model.SaidInTranscript {
			c.Resume = model.ResumeCommands(c.Harness, c.SessionID, c.Cwd)
		}
	}
	s.writeJSON(w, r, found)
}

// said is, by session, the best message of each conversation where one holds
// every word of query, and why there may be others; none without words. A
// search that fails finds none: what asks for it searches on without, as it does
// for a daemon that indexes no harness's conversations.
func (s *Server) said(r *http.Request, query string) (map[string]state.Said, string) {
	query = state.CleanSearch(query)
	if query == "" || s.opts.Search == nil {
		return nil, ""
	}
	st := s.opts.Search.Status()
	best, err := s.opts.Search.Best(r.Context(), query)
	if err != nil {
		if r.Context().Err() == nil {
			s.log.Debug("conversations not searched", "request_id", textutil.LogValue(requestID(r.Context())), "err", textutil.LogError(err))
		}
		if none, ok := errors.AsType[*search.UnavailableError](err); ok {
			return nil, none.Error()
		}
		return nil, model.SearchNote(model.SearchFailed, err.Error())
	}
	out := make(map[string]state.Said, len(best))
	for session, h := range best {
		out[session] = state.Said{Score: h.Score, At: h.At, Line: h.Line}
	}
	return out, model.SearchNote(st.State, st.Why)
}

// noSearch is what a daemon with no index says of a search.
var noSearch = &search.UnavailableError{State: model.SearchFailed, Why: "attn runs no harness here whose conversations it indexes"}

// searchFailed answers a search the index couldn't do.
func (s *Server) searchFailed(w http.ResponseWriter, r *http.Request, err error) {
	none, unavailable := errors.AsType[*search.UnavailableError](err)
	switch {
	case r.Context().Err() != nil:
		s.log.Debug("search abandoned", "request_id", textutil.LogValue(requestID(r.Context())), "err", textutil.LogError(err))
	case unavailable && none.State == model.SearchTurnedOff:
		writeProblem(w, r, http.StatusConflict, problemSearchOff, err.Error())
	case unavailable, errors.Is(err, search.ErrTookTooLong):
		w.Header().Set("Retry-After", strconv.Itoa(busyRetrySeconds))
		writeProblem(w, r, http.StatusServiceUnavailable, problemNoIndex, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// rebuildSearch deletes the index, for attn to build again.
func (s *Server) rebuildSearch(w http.ResponseWriter, r *http.Request) {
	if s.opts.Search == nil {
		s.searchFailed(w, r, noSearch)
		return
	}
	if err := s.opts.Search.Rebuild(); err != nil {
		s.searchFailed(w, r, err)
		return
	}
	s.writeJSON(w, r, s.opts.Search.Status())
}

// conversationTranscript serves a window of a conversation the index holds, as
// transcript does of an agent's: one attn never knew the agent of.
func (s *Server) conversationTranscript(w http.ResponseWriter, r *http.Request) {
	session := r.PathValue("session")
	q, err := transcriptQuery(r.URL.Query())
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if !s.foundTranscript(w, r, session, &q) {
		return
	}
	if tr, ok := s.readTranscript(w, r, s.opts.Node, q, ""); ok {
		s.writeJSON(w, r, tr)
	}
}

// foundTranscript has q name session, a conversation the index holds; or
// answers why it can't, returning false.
func (s *Server) foundTranscript(w http.ResponseWriter, r *http.Request, session string, q *node.TranscriptQuery) bool {
	if s.opts.Search == nil {
		s.searchFailed(w, r, noSearch)
		return false
	}
	harness, folder, err := s.opts.Search.In(r.Context(), session)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "attn has indexed no conversation "+session)
		return false
	case err != nil:
		s.searchFailed(w, r, err)
		return false
	}
	q.Harness, q.SessionID, q.Cwd = harness, session, folder
	return true
}

// indexedPage reads the page a cursor into the index asks for, failing with
// node.ErrBadCursor for one it never gave; false for any other query.
func (s *Server) indexedPage(ctx context.Context, q node.TranscriptQuery) (model.Transcript, bool, error) {
	before, isBefore := strings.CutPrefix(q.Before, indexCursor)
	after, isAfter := strings.CutPrefix(q.After, indexCursor)
	if s.opts.Search == nil || !isBefore && !isAfter {
		return model.Transcript{}, false, nil
	}
	id, err := strconv.ParseInt(before+after, 10, 64)
	if err != nil || id < 1 {
		return model.Transcript{}, false, fmt.Errorf("%w: %q", node.ErrBadCursor, before+after)
	}
	ask := store.SaidQuery{Before: id, Limit: q.Limit}
	if isAfter {
		ask = store.SaidQuery{After: id, Limit: q.Limit}
	}
	tr, err := s.indexed(ctx, q, ask)
	if isAfter && len(tr.Records) == 0 {
		tr.End = q.After
	}
	return tr, err == nil, err
}

// indexedAt reads what the index kept around the record q asks for; false where
// it has none. A failure is logged: the transcript is missing either way.
func (s *Server) indexedAt(ctx context.Context, q node.TranscriptQuery) (model.Transcript, bool) {
	if s.opts.Search == nil {
		return model.Transcript{}, false
	}
	tr, err := s.indexed(ctx, q, store.SaidQuery{Record: q.At, Limit: q.Limit})
	if err != nil {
		s.log.Warn("can't read a deleted conversation from the search index", "request_id", requestID(ctx), "err", err)
		return model.Transcript{}, false
	}
	return tr, len(tr.Records) > 0
}

// defaultIndexed is how many messages a page of the index has unless fewer are
// asked for, and indexedRunes caps each, as the transcript view's records are.
const (
	defaultIndexed = 100
	indexedRunes   = 4000
)

func (s *Server) indexed(ctx context.Context, q node.TranscriptQuery, ask store.SaidQuery) (model.Transcript, error) {
	if ask.Limit == 0 {
		ask.Limit = defaultIndexed
	}
	page, err := s.opts.Search.Said(ctx, q.SessionID, q.Item, ask)
	if err != nil {
		return model.Transcript{}, fmt.Errorf("read a conversation from the search index: %w", err)
	}
	out := model.Transcript{SessionID: q.SessionID, Item: q.Item, Records: make([]model.Record, len(page.Said)), Indexed: true, More: page.Later}
	for i, m := range page.Said {
		text, cut := textutil.Text(m.Text, indexedRunes)
		out.Records[i] = model.Record{ID: m.Record, At: m.At, Kind: m.Kind, Text: text, Cut: cut}
	}
	if page.Earlier {
		out.Start = indexCursor + strconv.FormatInt(page.First, 10)
	}
	if len(page.Said) > 0 {
		out.End = indexCursor + strconv.FormatInt(page.Last, 10)
	}
	return out, nil
}
