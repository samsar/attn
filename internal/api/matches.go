package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
	"github.com/samsar/attn/internal/words"
)

// matches serves the records that hold every word of q, of one of an agent's
// conversations or of an item of its background work, as transcript reads them.
// What is searched for is never logged.
func (s *Server) matches(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := matchQuery(r.URL.Query())
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	of := node.TranscriptQuery{Item: q.Item}
	n, ok := s.agentsTranscript(w, r, id, &of)
	if !ok {
		return
	}
	item := q.Item
	q.Harness, q.SessionID, q.Cwd, q.Item = of.Harness, of.SessionID, of.Cwd, of.Item
	if m, ok := s.findMatches(w, r, n, q, id); ok {
		m.Agent, m.Item = id, item
		s.writeJSON(w, r, m)
	}
}

// conversationMatches is matches for a conversation the index holds, one attn
// never knew the agent of.
func (s *Server) conversationMatches(w http.ResponseWriter, r *http.Request) {
	q, err := matchQuery(r.URL.Query())
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	var of node.TranscriptQuery
	on, ok := s.foundTranscript(w, r, &of)
	if !ok {
		return
	}
	q.Harness, q.SessionID, q.Cwd = of.Harness, of.SessionID, of.Cwd
	if m, ok := s.findMatches(w, r, on, q, ""); ok {
		s.writeJSON(w, r, m)
	}
}

func matchQuery(v url.Values) (node.SearchQuery, error) {
	q := node.SearchQuery{Search: state.CleanSearch(v.Get("q")), Item: v.Get("item"), After: v.Get("after")}
	switch {
	case len(words.Parse(q.Search)) == 0:
		return q, errors.New("q must have a word to search for")
	case q.Item != "" && !workItemID.MatchString(q.Item):
		return q, fmt.Errorf("item must be a piece of work's id, not %q", q.Item)
	}
	return q, nil
}

// findMatches has n search for q, for agent id or, with none, in a conversation
// of no agent's; or answers why it can't, returning false. A transcript that is
// gone, or whose host isn't answering, is searched in what the index kept of it.
func (s *Server) findMatches(w http.ResponseWriter, r *http.Request, n reader, q node.SearchQuery, id string) (model.Matches, bool) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	if s.opts.Search != nil && strings.HasPrefix(q.After, indexCursor) {
		m, err := s.indexedMatches(ctx, n.host, q)
		switch {
		case errors.Is(err, node.ErrBadCursor):
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		case err != nil:
			s.searchFailed(w, r, err)
		}
		return m, err == nil
	}
	began := time.Now()
	m, err := n.Search(ctx, q)
	s.noteSearch(ctx, id, q.After == "", time.Since(began), m, err)
	apart := n.host != "" && errors.Is(err, node.ErrNotAnswering)
	if s.opts.Search != nil && (err == nil && m.Missing || apart) {
		kept, failed := s.indexedMatches(ctx, n.host, q)
		switch {
		case failed != nil:
			s.log.Debug("can't search what the search index kept of a conversation", "request_id", textutil.LogValue(requestID(ctx)), "err", textutil.LogError(failed))
		case !apart, !kept.Missing:
			return kept, true
		}
	}
	switch {
	case err != nil && r.Context().Err() == nil && s.stopping.Err() != nil:
		writeProblem(w, r, http.StatusServiceUnavailable, problemShuttingDown, "the daemon is shutting down")
		return m, false
	case errors.Is(err, node.ErrOlder):
		writeProblem(w, r, http.StatusConflict, problemHostOlder, "its host's attn is older than this machine's, and can't search a transcript yet")
		return m, false
	case errors.Is(err, node.ErrNotSearched):
		writeProblem(w, r, http.StatusConflict, problemNotSearched, "attn can't search "+s.harnessName(q.Harness)+"'s transcripts yet")
		return m, false
	case errors.Is(err, node.ErrTooLong):
		writeProblem(w, r, http.StatusConflict, problemTooLong, "this transcript is too long to search")
		return m, false
	case err != nil:
		s.transcriptFailed(w, r, id, q.Harness, err)
		return m, false
	}
	return m, true
}

// slowMatches is how long a search of a transcript takes before the log says so:
// the largest seen take a third of a second.
const slowMatches = time.Second

// noteSearch logs a search of agent id's transcript, or with none of a
// conversation's, that was slow, refused as one too many, or that left something
// out, never what was searched for. A line too long to search is left out of
// every search on from the first, which alone says so.
func (s *Server) noteSearch(ctx context.Context, id string, first bool, took time.Duration, m model.Matches, err error) {
	busy := errors.Is(err, node.ErrBusy)
	left := m.More || first && m.TooLong > 0
	if !busy && (err != nil || took < slowMatches && !left) {
		return
	}
	s.log.Debug("a transcript's search was slow, refused or cut short", "request_id", requestID(ctx), "agent", id,
		"ms", took.Milliseconds(), "total", m.Total, "more", m.More, "too_long", m.TooLong, "busy", busy)
}

// indexedPageSize is how many messages of a conversation a search of what the
// index kept of it reads at a time.
const indexedPageSize = 200

// indexedMatches searches what the index kept of a conversation on host, its prompts
// and replies: missing where that is nothing. A cursor into the transcript, gone
// since, is answered with all of them, reset.
func (s *Server) indexedMatches(ctx context.Context, host string, q node.SearchQuery) (model.Matches, error) {
	out := model.Matches{SessionID: q.SessionID, Item: q.Item, Matches: []model.Match{}, Reset: q.After != ""}
	ask := store.SaidQuery{First: true, Limit: indexedPageSize}
	if after, ok := strings.CutPrefix(q.After, indexCursor); ok {
		id, err := strconv.ParseInt(after, 10, 64)
		if err != nil || id < 1 {
			return out, fmt.Errorf("%w: %q", node.ErrBadCursor, q.After)
		}
		out.End, out.Reset = q.After, false
		ask = store.SaidQuery{After: id, Limit: indexedPageSize}
	}
	found := harness.NewMatcher(q.Search, harness.SearchTime)
	for later := true; later; {
		page, err := s.opts.Search.Said(ctx, store.ConversationKey{Host: host, Session: q.SessionID}, q.Item, ask)
		if err != nil {
			return out, fmt.Errorf("search a conversation in the search index: %w", err)
		}
		for _, m := range page.Said {
			text, _ := textutil.Text(m.Text, indexedRunes)
			found.Look(model.Record{ID: m.Record, Kind: m.Kind, Text: text}, words.Part{Text: m.Text, Shown: text})
		}
		if len(page.Said) > 0 {
			out.End = indexCursor + strconv.FormatInt(page.Last, 10)
		}
		ask = store.SaidQuery{After: page.Last, Limit: indexedPageSize}
		out.More = page.Later && found.Late()
		later = page.Later && !out.More
	}
	out.Missing = out.End == ""
	out.Indexed = !out.Missing
	found.Into(&out)
	return out, nil
}
