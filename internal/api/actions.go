package api

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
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
// run. Ending a working agent whose turn would outlive its process
// (OpenCode's) stops that turn first.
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
	req.TurnGoesOn = s.stopTurn(r, r.PathValue("id"), r.PathValue("action"), req, key)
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

// stopTurn stops the turn that req, done or drop with process end under
// key, would cut short in agent id, where its harness's server runs it on
// after the process ends (OpenCode's), and says why it goes on where it
// couldn't: "" when it stopped, was idle by then, or there was none to stop.
// A request answered from its key, or refused, stops nothing. The process is
// ended all the same. It logs the outcome, by agent and run id alone.
func (s *Server) stopTurn(r *http.Request, id, action string, req model.ActionRequest, key string) string {
	spec, run, ok := s.opts.State.TurnToStop(id, action, req, key)
	if !ok {
		return ""
	}
	name := model.HarnessWord(spec.Harness)
	stopped, err := s.opts.Node.Interrupt(r.Context(), spec)
	said := []any{"request_id", requestID(r.Context()), "agent", id, "run", run}
	outcome := "interrupted"
	switch {
	case errors.Is(err, node.ErrNoProcess):
		s.log.Info("stopped the turn of an agent you archived", append(said, "outcome", "no server")...)
		return turnGoesOn(name, name+"'s server isn't running")
	case err != nil:
		// What the harness said goes to the agent's event alone.
		s.log.Warn("couldn't stop the turn of an agent you archived", append(said, "outcome", "failed", "cause", procutil.ExitCause(err))...)
		return turnGoesOn(name, firstLine(err.Error()))
	case !stopped:
		outcome = "idle"
	}
	s.log.Info("stopped the turn of an agent you archived", append(said, "outcome", outcome)...)
	return ""
}

// turnGoesOn says, of a harness named name, why the turn of an agent you
// archived goes on in its server.
func turnGoesOn(name, why string) string {
	return fmt.Sprintf("its turn goes on in %s's server: attn couldn't stop it (%s)", name, why)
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
