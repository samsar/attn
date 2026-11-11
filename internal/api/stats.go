package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/statement"
	"github.com/samsar/attn/internal/stats"
)

// The stats attn mcp's stats tools read: GET /v1/stats/{name}, numbers the
// daemon computes, and GET /v1/sql, one read-only statement over the copy of
// attn.db. Both are GETs, so attn mcp still sends only reads; the statement
// travels in the query, never in the logged request line (method and route).

// SQL runs sql's statements on the store's copy of attn.db.
type SQL interface {
	// Query runs stmt: statement.ErrRefused for a statement attn doesn't run, a
	// *statement.QueryError for SQLite's refusal or a timeout.
	Query(ctx context.Context, stmt string) (model.SQLResult, error)
}

// Tokens is the token reader, whose state /v1/status reports.
type Tokens interface {
	Status() model.TokensStatus
}

// statsAnswer is each stats name's answer to a query, with the board for the
// waits open now.
var statsAnswer = map[string]func(context.Context, *stats.Service, model.StatsQuery, func() model.Board) (any, error){
	model.StatsTime: func(ctx context.Context, s *stats.Service, q model.StatsQuery, _ func() model.Board) (any, error) {
		return s.Time(ctx, q)
	},
	model.StatsWaits: func(ctx context.Context, s *stats.Service, q model.StatsQuery, board func() model.Board) (any, error) {
		return s.Waits(ctx, q, board())
	},
	model.StatsAgents: func(ctx context.Context, s *stats.Service, q model.StatsQuery, _ func() model.Board) (any, error) {
		return s.Agents(ctx, q)
	},
	model.StatsTokens: func(ctx context.Context, s *stats.Service, q model.StatsQuery, _ func() model.Board) (any, error) {
		return s.Tokens(ctx, q)
	},
	model.StatsUsage: func(ctx context.Context, s *stats.Service, q model.StatsQuery, _ func() model.Board) (any, error) {
		return s.Usage(ctx, q)
	},
	model.StatsChief: func(ctx context.Context, s *stats.Service, q model.StatsQuery, _ func() model.Board) (any, error) {
		return s.Chief(ctx, q)
	},
}

// statsOf answers stats name (GET /v1/stats/{name}, one route per name) for
// the query's from, to, by (repeated or comma separated), project and agent.
func (s *Server) statsOf(name string) http.HandlerFunc {
	answer := statsAnswer[name]
	return func(w http.ResponseWriter, r *http.Request) {
		if s.opts.Stats == nil {
			writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon keeps no stats")
			return
		}
		board := func() model.Board {
			s.refresh(r)
			return s.opts.State.Board("")
		}
		v, err := answer(r.Context(), s.opts.Stats, statsQuery(r.URL.Query()), board)
		bad, isBad := errors.AsType[*stats.BadQuery](err)
		switch {
		case isBad:
			writeProblem(w, r, http.StatusBadRequest, problemBadStats, bad.Words)
		case err != nil:
			s.serverError(w, r, err)
		default:
			s.writeJSON(w, r, v)
		}
	}
}

func statsQuery(q url.Values) model.StatsQuery {
	out := model.StatsQuery{From: q.Get("from"), To: q.Get("to"), Project: q.Get("project"), Agent: q.Get("agent")}
	for _, by := range q["by"] {
		for b := range strings.SplitSeq(by, ",") {
			if b = strings.TrimSpace(b); b != "" {
				out.By = append(out.By, b)
			}
		}
	}
	return out
}

// sql runs q, one read-only statement, on the copy of attn.db. Neither the
// statement nor SQLite's words about it are logged; the request line names
// only its route.
func (s *Server) sql(w http.ResponseWriter, r *http.Request) {
	if s.opts.SQL == nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "this daemon runs no sql")
		return
	}
	res, err := s.opts.SQL.Query(r.Context(), r.URL.Query().Get("q"))
	qerr, isQuery := errors.AsType[*statement.QueryError](err)
	switch {
	case errors.Is(err, statement.ErrRefused):
		writeProblem(w, r, http.StatusBadRequest, problemSQLRefused, statement.ErrRefused.Error())
	case isQuery:
		writeProblem(w, r, http.StatusUnprocessableEntity, problemSQLError, qerr.Words)
	case err != nil && r.Context().Err() != nil:
		// The client left: no one reads an answer.
	case err != nil:
		s.serverError(w, r, err)
	default:
		s.writeJSON(w, r, res)
	}
}
