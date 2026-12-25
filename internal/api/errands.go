package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// The chief's card errands. internal/chief runs them, reading agents through
// the state and each agent's node as the API's reads do (errandAgents), and
// writing their cards as the chief. GET /v1/chief/errands lists them, GET
// /v1/chief says why they wait, and the seen action runs an agent's errand at
// once when its card is behind its events.

// Bounds on GET /v1/chief/errands' page, and on the events an errand's packet
// reads.
const (
	defaultErrands = 50
	maxErrands     = 200
	errandEvents   = 50
)

// RunErrands runs the chief's card errands until ctx ends, stopping those
// running with it; it does nothing for a daemon that hosts no chief.
func (s *Server) RunErrands(ctx context.Context) {
	if s.errands != nil {
		s.errands.Run(ctx)
	}
}

// newErrands is s's runner of the chief's card errands, nil for a daemon
// that hosts no chief.
func (s *Server) newErrands() *chief.Errands {
	if s.opts.Chief == nil {
		return nil
	}
	return chief.NewErrands(chief.ErrandsOptions{
		Desk: s.opts.Chief, Agents: errandAgents{s}, Memory: s.memory, Notify: s.Notify, Watch: s.hub.hold, Now: s.opts.Now, Log: s.log,
	})
}

// errandAgents is how the chief's errands read and write the agents, through
// s's state and each agent's node.
type errandAgents struct{ s *Server }

func (a errandAgents) ErrandAgents() []state.ErrandAgent { return a.s.opts.State.ErrandAgents() }

func (a errandAgents) Card(id string) (model.Card, error) { return a.s.opts.State.Card(id, nil) }

func (a errandAgents) Events(id string, after int64) ([]model.AgentEvent, error) {
	page, err := a.s.opts.State.Events(id, 0, errandEvents)
	if err != nil {
		return nil, err
	}
	var out []model.AgentEvent
	for _, e := range page.Events {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out, nil
}

func (a errandAgents) Facts(ctx context.Context, id string, since time.Time) (model.Facts, error) {
	q, err := a.s.opts.State.Facts(id)
	if err != nil {
		return model.Facts{}, err
	}
	q.Since = since
	n, err := a.s.nodeOf(id)
	if err != nil {
		return model.Facts{}, err
	}
	return n.Facts(ctx, q)
}

func (a errandAgents) Transcript(ctx context.Context, id string, q model.TranscriptQuery) (model.Transcript, error) {
	where, err := a.s.opts.State.Transcript(id, q.Session)
	if err != nil {
		return model.Transcript{}, err
	}
	n, err := a.s.nodeOf(id)
	if err != nil {
		return model.Transcript{}, err
	}
	return n.Transcript(ctx, node.TranscriptQuery{Harness: where.Harness, SessionID: where.SessionID, Cwd: where.Cwd, Before: q.Before, Limit: q.Limit})
}

func (a errandAgents) WriteCard(id string, version int64, p model.CardPatch, errand string, scrubbed int) ([]string, error) {
	wrote, err := a.s.opts.State.WriteErrandCard(id, version, p, errand, scrubbed, a.s.opts.Now())
	a.s.hub.publish(a.s.opts.State.Seq())
	return wrote, err
}

func (a errandAgents) RecordErrand(e model.Errand) error {
	return a.s.opts.State.RecordErrand(e, a.s.opts.Now())
}

func (a errandAgents) FailRunningErrands() ([]model.Errand, error) {
	return a.s.opts.State.FailRunningErrands(a.s.opts.Now())
}

func (a errandAgents) ErrandsSince(since time.Time) (model.ErrandsDay, error) {
	return a.s.opts.State.ErrandsSince(since)
}

func (a errandAgents) Usage() model.Usage { return a.s.opts.State.Usage() }

func (s *Server) chiefErrands(w http.ResponseWriter, r *http.Request) {
	if s.errands == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon hosts no chief of staff")
		return
	}
	before, since, limit, err := errandsQuery(r)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	out := model.Errands{Seq: s.opts.State.Seq(), Paused: s.errands.Paused(), Off: s.errands.Off(), Refused: s.errands.Refused()}
	out.Errands, out.Before, err = s.opts.State.Errands(before, since, limit)
	if errors.Is(err, state.ErrInvalid) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	if err == nil {
		out.Today, err = s.errands.Today()
	}
	if err == nil {
		out.Stuck, err = s.opts.State.Stuck()
	}
	if err != nil {
		s.serverError(w, r, fmt.Errorf("read the chief's errands: %w", err))
		return
	}
	s.writeJSON(w, r, out)
}

// errandsQuery reads GET /v1/chief/errands' query: before, an errand id;
// since, an RFC 3339 time; and limit, 1 to maxErrands.
func errandsQuery(r *http.Request) (before string, since time.Time, limit int, err error) {
	v := r.URL.Query()
	before, limit = v.Get("before"), defaultErrands
	if s := v.Get("since"); s != "" {
		if since, err = time.Parse(time.RFC3339Nano, s); err != nil {
			return "", time.Time{}, 0, fmt.Errorf("since must be an RFC 3339 time, not %q", s)
		}
	}
	if l := v.Get("limit"); l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > maxErrands {
			return "", time.Time{}, 0, fmt.Errorf("limit must be 1 to %d, not %q", maxErrands, l)
		}
	}
	return before, since, limit, nil
}
