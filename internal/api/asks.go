package api

import (
	"context"
	"net/http"
)

// askStar reports whether a client should ask for a star now: config.yaml
// doesn't turn the ask off, and the state says it is due. A failed read asks
// nothing, logged at most every misreadEvery, and is tried again at the next
// board.
func (s *Server) askStar(ctx context.Context) bool {
	if !s.opts.Keys.AskStar() {
		return false
	}
	due, err := s.opts.State.StarDue(ctx)
	if err != nil {
		s.misread("whether to ask for a star", err)
		return false
	}
	return due
}

// askedStar records that a client asked for a star, as it first draws the
// ask or opens the repository for you, and answers the ask as first made;
// asking again changes nothing. The watch streams hear of it, so another
// board drops the ask at once rather than at its next change.
func (s *Server) askedStar(w http.ResponseWriter, r *http.Request) {
	ask, err := s.opts.State.AskedStar(s.opts.Now())
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.hub.publish(s.opts.State.Touch())
	s.writeJSON(w, r, ask)
}
