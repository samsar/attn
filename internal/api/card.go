package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// An agent's card: read with who wrote each field, written compare-and-set
// on its version; what its conversation says since you last looked; and
// what changed on agents since a point in the event log.

// maxCardBody caps a card write: twenty links of 2000 bytes, plus a few
// thousand runes.
const maxCardBody = 128 << 10

// card serves an agent's card, each field with who wrote it. changed is
// judged against since when given, else against the version you last saw.
// Its ETag is its version, which a write names in If-Match.
func (s *Server) card(w http.ResponseWriter, r *http.Request) {
	var since *int64
	if v := r.URL.Query().Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("since must be a version of the card, 0 or more, not %q", v))
			return
		}
		since = &n
	}
	c, err := s.opts.State.Card(r.PathValue("id"), since)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	w.Header().Set("ETag", etag(c.Version))
	s.writeJSON(w, r, c)
}

// writeCard writes the body's fields to an agent's card, as you; nil fields
// are left alone. The write names the version it read, in If-Match or the
// body: a different current version is 412, naming it; none is 428. The
// chief's attn mcp (X-Attn-Actor: chief) writes as the chief: its own fields
// alone, each one you wrote proposed instead, past its caps 429.
func (s *Server) writeCard(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r, maxCardBody)
	var p model.CardPatch
	if err == nil {
		err = decodeBody(r, body, &p)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	version, err := readVersion(r.Header.Get("If-Match"), p.Version)
	switch {
	case errors.Is(err, errNoVersion):
		writeProblem(w, r, http.StatusPreconditionRequired, problemNoVersion, err.Error())
		return
	case err != nil:
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	var c model.Card
	if actorOf(r) == chiefActor {
		c, err = s.opts.State.WriteChiefCard(r.PathValue("id"), version, p, s.deskFrom(r.Context()), s.opts.Now())
	} else {
		c, err = s.opts.State.WriteCard(r.PathValue("id"), model.AuthorYou, version, p, s.opts.Now())
	}
	s.hub.publish(s.opts.State.Seq())
	if err != nil && !chiefsRefused(w, r, err) {
		s.cardRefused(w, r, err)
	}
	if err != nil {
		return
	}
	w.Header().Set("ETag", etag(c.Version))
	s.writeJSON(w, r, c)
}

// cardRefused answers a refused card write: no such agent 404, out of bounds
// 400, a stale version 412, and 409 for anyone but you writing a field you
// wrote (which the API, writing as you, meets only once the chief writes).
// Anything else is a server error.
func (s *Server) cardRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, state.ErrStale):
		writeProblem(w, r, http.StatusPreconditionFailed, problemStaleCard, err.Error())
	case errors.Is(err, state.ErrYours):
		writeProblem(w, r, http.StatusConflict, problemYours, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// errNoVersion is a card write that names no version it read.
var errNoVersion = errors.New("a write of a card names the version it read the card at: If-Match, or version in the body")

// readVersion is the version a card write names: in ifMatch, quoted as its
// ETag ("4") or bare, or in the body; if both are given they must agree.
func readVersion(ifMatch string, body *int64) (int64, error) {
	if ifMatch == "" {
		if body == nil {
			return 0, errNoVersion
		}
		if *body < 0 {
			return 0, fmt.Errorf("version must be 0 or more, not %d", *body)
		}
		return *body, nil
	}
	v, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(ifMatch), `"`), 10, 64)
	switch {
	case err != nil || v < 0:
		return 0, fmt.Errorf("If-Match must be a version of the card, as its ETag gives it, not %q", ifMatch)
	case body != nil && *body != v:
		return 0, fmt.Errorf("If-Match says version %d and the body %d: give one", v, *body)
	}
	return v, nil
}

// etag is a card's version as an entity tag.
func etag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

// facts serves what an agent's current conversation says since you last
// looked, or since the time asked, read from its host's node.
func (s *Server) facts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	q, err := s.opts.State.Facts(id)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	if v := r.URL.Query().Get("since"); v != "" {
		if q.Since, err = time.Parse(time.RFC3339, v); err != nil {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("since must be an RFC 3339 time, not %q", v))
			return
		}
	}
	n, err := s.nodeOf(id)
	if err != nil {
		s.nodeOfFailed(w, r, err)
		return
	}
	f, err := n.Facts(r.Context(), q)
	switch {
	case err != nil && r.Context().Err() != nil:
		// The client left before the read was done: nothing failed.
		s.log.Debug("facts read abandoned", "request_id", requestID(r.Context()), "err", err)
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
		s.serverError(w, r, fmt.Errorf("read the facts of %s: %w", id, err))
		return
	}
	f.Agent = id
	s.writeJSON(w, r, f)
}

// changes serves what changed on agents after an event (after, its seq) or
// since a time, from the event log.
func (s *Server) changes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var (
		after int64
		since time.Time
		err   error
	)
	if v := q.Get("after"); v != "" {
		if after, err = strconv.ParseInt(v, 10, 64); err != nil || after < 0 {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("after must be an event's seq, 0 or more, not %q", v))
			return
		}
	}
	if v := q.Get("since"); v != "" {
		if since, err = time.Parse(time.RFC3339, v); err != nil {
			writeProblem(w, r, http.StatusBadRequest, problemBadRequest, fmt.Sprintf("since must be an RFC 3339 time, not %q", v))
			return
		}
	}
	if q.Get("after") == "" && q.Get("since") == "" {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, "changes are since an event (after, its seq) or a time (since)")
		return
	}
	limit, err := intParam(q, "limit", state.MaxChanges, 1, state.MaxChanges)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	s.refresh(r)
	c, err := s.opts.State.Changes(after, since, limit)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, c)
}
