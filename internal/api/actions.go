package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// maxActionBody caps an action's body: its params are a few short fields.
const maxActionBody = 64 << 10

// idempotencyKey is the shape of an Idempotency-Key header.
var idempotencyKey = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// actions serves the registry, each action's key the first it takes now
// (yours from config.yaml, or its default), so an older client that reads
// keys only from the registry still gets yours. GET /v1/keys has every key.
func (s *Server) actions(w http.ResponseWriter, r *http.Request) {
	actions := state.Actions()
	m := s.opts.Keys.Map()
	for i, a := range actions {
		if b, ok := m.Binding(a.Name); ok {
			actions[i].Key = ""
			if len(b.Keys) > 0 {
				actions[i].Key = b.Keys[0]
			}
		}
	}
	s.writeJSON(w, r, model.ActionList{Actions: actions})
}

// act takes an action on an agent. The Idempotency-Key header is required so
// a client can always retry: a request already taken under its key is
// answered again, never applied again. Done or drop of a hosted agent that
// ends its Claude answers once that is written; the recovery loop stops the
// run.
func (s *Server) act(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	req, err := decodeAction(w, r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	// An action that needs the agent's process is decided on a fresh poll: on
	// an older one, a process that has since ended looks live, and resuming the
	// agent would lose how it left. Resume on an ended process resumes its
	// conversation in attn's runtime.
	if state.NeedsProcess(r.PathValue("action")) {
		s.refresh(r)
		if r.PathValue("action") == model.ActionResume && req == (model.ActionRequest{}) && s.resumeHosted(w, r, key) {
			return
		}
	}
	res, err := s.opts.State.Act(r.PathValue("id"), r.PathValue("action"), req, key, s.opts.Now())
	// A change, or a failed save that the trust verdict now reports, is news to
	// the watch streams.
	s.hub.publish(s.opts.State.Seq())
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
		return
	case errors.Is(err, state.ErrEnded):
		writeProblem(w, r, http.StatusConflict, problemProcessEnded, err.Error())
		return
	case errors.Is(err, state.ErrCantResume):
		writeProblem(w, r, http.StatusConflict, problemCantResume, err.Error())
		return
	case errors.Is(err, state.ErrWorking):
		writeProblem(w, r, http.StatusConflict, problemWorking, err.Error())
		return
	case errors.Is(err, state.ErrCantEnd):
		writeProblem(w, r, http.StatusConflict, problemCantEnd, err.Error())
		return
	case errors.Is(err, state.ErrEnding):
		writeProblem(w, r, http.StatusConflict, problemEnding, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	if r.PathValue("action") == model.ActionSeen && s.errands != nil {
		// You looked at it: bring its card up to date if it is behind its events.
		s.errands.Opened(res.Agent.ID)
	}
	s.writeJSON(w, r, res)
}

// decodeAction reads an action's params: a JSON object with only
// ActionRequest's fields, or no body.
func decodeAction(w http.ResponseWriter, r *http.Request) (model.ActionRequest, error) {
	var req model.ActionRequest
	body, err := readBody(w, r, maxActionBody)
	if err != nil || len(body) == 0 {
		return req, err
	}
	return req, decodeBody(r, body, &req)
}
