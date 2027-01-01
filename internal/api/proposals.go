package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// The chief's proposals over the API: listed for every client; made by the
// chief's attn mcp alone (X-Attn-Actor: chief), and answered by anyone but
// it. The chief's tools always act as the chief, and the desk has no other
// way to the socket, so a client claiming to be the chief only lowers its
// own power. A proposal's words never reach the request's log line, which
// names its id alone.

// proposals is GET /v1/proposals: open ones (the default), ended ones or
// all, of one agent if asked, newest first, 50 unless asked (200 at most).
func (s *Server) proposals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := intParam(q, "limit", 50, 1, 200)
	pq := model.ProposalsQuery{State: q.Get("state"), Agent: q.Get("agent"), Before: q.Get("before"), Limit: limit}
	switch pq.State {
	case "":
		pq.State = model.ProposalsOpen
	case model.ProposalsOpen, model.ProposalsEnded, model.ProposalsAll:
	default:
		if err == nil {
			err = errors.New("state must be open, ended or all")
		}
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	out, err := s.opts.State.Proposals(pq)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, out)
}

// propose is POST /v1/proposals, the chief's alone: 201 with the proposal,
// 200 for one open already.
func (s *Server) propose(w http.ResponseWriter, r *http.Request) {
	if actorOf(r) != chiefActor {
		writeProblem(w, r, http.StatusForbidden, problemChiefOnly, "only the chief of staff proposes; you change it yourself")
		return
	}
	var req model.ProposeRequest
	body, err := readBody(w, r, maxCardBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if req.Kind.OfNoAgent() {
		if err := s.readOwn(r.Context(), &req); err != nil {
			if !errors.Is(err, state.ErrNotFound) {
				err = &state.Refusal{Kind: state.ErrInvalid, Reason: err.Error()}
			}
			s.proposalRefused(w, r, err)
			return
		}
	}
	made, err := s.opts.State.Propose(req, s.deskFrom(r.Context()), s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.proposalRefused(w, r, err)
		return
	}
	status := http.StatusCreated
	if made.Repeat {
		status = http.StatusOK
	}
	s.writeJSONStatus(w, r, status, made)
}

// deskFrom is where the chief's write or proposal came from: its desk's
// conversation, and when its turn began.
func (s *Server) deskFrom(ctx context.Context) state.FromDesk {
	from, _ := s.deskTurn(ctx)
	return from
}

// proposalRefused answers a refused proposal: one attn won't keep 400, the
// chief's own refusals as chiefRefused answers them, and no such agent 404.
func (s *Server) proposalRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadProposal, err.Error())
	case chiefsRefused(w, r, err):
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// chiefsRefused answers what refuses a proposal or write of the chief's
// alone, and reports whether it did: a field it writes itself 409
// not-yours, one declined lately 409, past a cap 429.
func chiefsRefused(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, state.ErrNotYours):
		writeProblem(w, r, http.StatusConflict, problemNotYours, err.Error())
	case errors.Is(err, state.ErrDeclined):
		writeProblem(w, r, http.StatusConflict, problemDeclinedRecently, err.Error())
	case errors.Is(err, state.ErrCapped):
		writeProblem(w, r, http.StatusTooManyRequests, problemProposalCap, err.Error())
	default:
		return false
	}
	return true
}

// acceptProposal is POST /v1/proposals/{id}/accept: what it shows, done
// once as you. Done or drop of an agent attn hosts takes process, as the
// action does.
func (s *Server) acceptProposal(w http.ResponseWriter, r *http.Request) {
	if chiefAnswers(w, r) {
		return
	}
	var req model.AcceptRequest
	body, err := readBody(w, r, maxActionBody)
	if err == nil && len(body) > 0 {
		err = decodeBody(r, body, &req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if p, own, err := s.opts.State.OwnProposal(r.PathValue("id"), model.ProposalAccepted); own || err != nil {
		var a model.ProposalAnswer
		if err == nil {
			a, err = s.acceptOwn(r, p, req.Text)
		}
		s.hub.publish(s.opts.State.Seq())
		if err != nil {
			s.answerRefused(w, r, err)
			return
		}
		s.writeJSON(w, r, a)
		return
	}
	if req.Text != "" {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, "text goes with a lesson")
		return
	}
	// A status's action is decided on a fresh poll, as an action is.
	s.refresh(r)
	a, err := s.opts.State.AcceptProposal(r.PathValue("id"), req.Process, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.answerRefused(w, r, err)
		return
	}
	s.writeJSON(w, r, a)
}

// declineProposal is POST /v1/proposals/{id}/decline, which changes nothing
// on its agent.
func (s *Server) declineProposal(w http.ResponseWriter, r *http.Request) {
	if chiefAnswers(w, r) {
		return
	}
	a, err := s.opts.State.DeclineProposal(r.PathValue("id"), s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.answerRefused(w, r, err)
		return
	}
	s.writeJSON(w, r, a)
}

// chiefAnswers refuses an answer from the chief, 403, and reports whether
// it did: every answer is yours.
func chiefAnswers(w http.ResponseWriter, r *http.Request) bool {
	if actorOf(r) != chiefActor {
		return false
	}
	writeProblem(w, r, http.StatusForbidden, problemAnswerIsYours, "the person answers proposals; the chief can't")
	return true
}

// answerRefused answers a refused answer: no such proposal 404, one ended
// 409 proposal-ended, one moved on 409 proposal-stale, and the action's own
// refusals as an action's are answered.
func (s *Server) answerRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrProposalEnded):
		writeProblem(w, r, http.StatusConflict, problemProposalEnded, err.Error())
	case errors.Is(err, state.ErrProposalStale):
		writeProblem(w, r, http.StatusConflict, problemProposalStale, err.Error())
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, state.ErrWorking), errors.Is(err, state.ErrEnding):
		refuseEnding(w, r, err)
	case errors.Is(err, state.ErrCantEnd):
		writeProblem(w, r, http.StatusConflict, problemCantEnd, err.Error())
	case errors.Is(err, state.ErrEnded):
		writeProblem(w, r, http.StatusConflict, problemProcessEnded, err.Error())
	case errors.Is(err, state.ErrStale):
		writeProblem(w, r, http.StatusPreconditionFailed, problemStaleCard, err.Error())
	default:
		s.serverError(w, r, err)
	}
}
