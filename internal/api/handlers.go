package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, r, s.opts.Health)
}

// status refreshes first, as the board does, so the trust it reports is the
// board's and not up to 15s older.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	s.refresh(r)
	st := s.opts.State.Status(s.opts.Now())
	st.Watchers = s.hub.count()
	st.Config = s.opts.Keys.Map().Config
	if s.opts.Tokens != nil {
		tokens := s.opts.Tokens.Status()
		st.Tokens = &tokens
	}
	if s.opts.Transcripts != nil {
		transcripts := s.opts.Transcripts.Status()
		st.Transcripts = &transcripts
	}
	if s.opts.Search != nil {
		search := s.opts.Search.Status()
		st.Search = &search
	}
	st.Clients = s.clients()
	s.writeJSON(w, r, st)
}

// view serves a view by name: the board, with whether to ask for a star,
// or the agents off it (most recently archived first), each narrowed by the
// search parameter, the latter also by what was said in their conversations.
// Both refresh first: whether an archived agent's process lives decides what
// restoring it does.
func (s *Server) view(w http.ResponseWriter, r *http.Request) {
	switch name := r.PathValue("name"); name {
	case "board":
		s.refresh(r)
		b := s.opts.State.Board(r.URL.Query().Get("search"))
		b.AskStar = s.askStar(r.Context())
		s.writeJSON(w, r, b)
	case "archived":
		s.refresh(r)
		s.lookAtUnexited(r.Context())
		search := r.URL.Query().Get("search")
		said, note := s.said(r, search)
		v, err := s.opts.State.Archived(search, said)
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		v.Note = note
		s.writeJSON(w, r, v)
	default:
		writeProblem(w, r, http.StatusNotFound, problemNotFound, fmt.Sprintf("view %q not found", name))
	}
}

// usage answers from the state without a poll: the numbers come from Claude's
// cache of them, whatever the poll shows.
func (s *Server) usage(w http.ResponseWriter, r *http.Request) {
	s.Sync()
	s.writeJSON(w, r, s.opts.State.Usage())
}

// refreshUsage has the harnesses here fetch their usage, and answers once they
// have, each bounded by the node, or as the daemon stops.
func (s *Server) refreshUsage(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	res := model.UsageRefresh{Harnesses: []model.UsageFetch{}}
	if s.opts.Usage != nil {
		res.Harnesses = s.opts.Usage.RefreshUsage(ctx)
	}
	s.writeJSON(w, r, res)
}

func (s *Server) agents(w http.ResponseWriter, r *http.Request) {
	s.refresh(r)
	s.writeJSON(w, r, s.opts.State.Agents())
}

// agent serves one agent as its own view shows it, refreshed first as the
// board is.
func (s *Server) agent(w http.ResponseWriter, r *http.Request) {
	s.refresh(r)
	s.lookAtUnexited(r.Context())
	d, err := s.opts.State.Agent(r.PathValue("id"))
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	d.HostName = s.hostName(d.Agent.Host)
	if s.opts.Transcripts != nil {
		if c, ok := s.opts.State.LocalConversation(d.Agent.ID); ok {
			d.Transcript = s.opts.Transcripts.Transcript(r.Context(), c)
		}
	}
	s.writeJSON(w, r, d)
}

// process serves what an agent's live process and its descendants use, read
// now from its node; only an agent's own view asks.
func (s *Server) process(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	run, err := s.opts.State.RunOf(id)
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
		return
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	p, err := s.opts.Node.Process(r.Context(), run)
	switch {
	case errors.Is(err, node.ErrNoProcess):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, id+" has no live process")
		return
	case err != nil && r.Context().Err() != nil:
		// The client left within the first read's second (attn agent show
		// interrupted, a view closed at once): nothing failed and no one reads the
		// answer.
		s.log.Debug("process read abandoned", "request_id", requestID(r.Context()), "err", err)
		return
	case errors.Is(err, node.ErrNotAnswering):
		s.notAnswering(w, r, err)
		return
	case err != nil:
		s.serverError(w, r, fmt.Errorf("read the processes of %s: %w", id, err))
		return
	}
	s.writeJSON(w, r, p)
}

// refresh brings the state up to date before a read: with the node's current
// view if it observed in the last 2s, else after waiting up to RefreshTimeout
// for a new observation. A slower poll isn't the reader's error: it gets the
// last state, and /v1/status says how old that is.
func (s *Server) refresh(r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.opts.RefreshTimeout)
	defer cancel()
	if err := s.opts.Node.Refresh(ctx); err != nil {
		s.log.Debug("serving without a fresh poll", "request_id", requestID(r.Context()), "err", err)
	}
	s.Sync()
}
