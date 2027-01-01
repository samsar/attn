package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// route is one operation in api/openapi.yaml. The table builds the mux
// and is what the contract test compares with the spec.
type route struct {
	method  string
	pattern string
	handle  http.HandlerFunc
}

func (s *Server) routes() []route {
	return []route{
		{http.MethodGet, "/v1/healthz", s.healthz},
		{http.MethodGet, "/v1/status", s.status},
		{http.MethodGet, "/v1/views/{name}", s.view},
		{http.MethodGet, "/v1/agents", s.agents},
		{http.MethodGet, "/v1/agents/{id}", s.agent},
		{http.MethodGet, "/v1/agents/{id}/process", s.process},
		{http.MethodGet, "/v1/agents/{id}/transcript", s.transcript},
		{http.MethodGet, "/v1/agents/{id}/transcript/matches", s.matches},
		{http.MethodGet, "/v1/agents/{id}/conversations", s.conversations},
		{http.MethodGet, "/v1/agents/{id}/events", s.events},
		{http.MethodGet, "/v1/agents/{id}/work", s.work},
		{http.MethodGet, "/v1/agents/{id}/card", s.card},
		{http.MethodPatch, "/v1/agents/{id}/card", s.writeCard},
		{http.MethodGet, "/v1/agents/{id}/facts", s.facts},
		{http.MethodGet, "/v1/changes", s.changes},
		{http.MethodPost, "/v1/agents/{id}/actions/{action}", s.act},
		{http.MethodPost, "/v1/agents/{id}/replies", s.reply},
		{http.MethodPost, "/v1/agents/{id}/restart", s.restart},
		{http.MethodDelete, "/v1/agents/{id}/restart", s.cancelRestart},
		{http.MethodPost, "/v1/restarts", s.restartAll},
		{http.MethodGet, "/v1/agents/{id}/move", s.movePreview},
		{http.MethodPost, "/v1/agents/{id}/move", s.move},
		{http.MethodDelete, "/v1/agents/{id}/move", s.cancelMove},
		{http.MethodGet, "/v1/operations/{id}", s.operation},
		{http.MethodPost, "/v1/runs", s.startRun},
		{http.MethodGet, "/v1/chief", s.chiefView},
		{http.MethodPost, "/v1/chief", s.startChief},
		{http.MethodGet, "/v1/memory", s.memoryView},
		{http.MethodGet, "/v1/memory/wake", s.memoryWake},
		{http.MethodGet, "/v1/memory/notes", s.memoryNotes},
		{http.MethodPost, "/v1/memory/notes", s.addNote},
		{http.MethodPost, "/v1/memory/forget", s.forget},
		{http.MethodGet, "/v1/library", s.library},
		{http.MethodGet, libraryRoute, s.libraryItem},
		{http.MethodPut, libraryRoute, s.writeLibraryItem},
		{http.MethodDelete, libraryRoute, s.removeLibraryItem},
		{http.MethodGet, "/v1/proposals", s.proposals},
		{http.MethodPost, "/v1/proposals", s.propose},
		{http.MethodPost, "/v1/proposals/{id}/accept", s.acceptProposal},
		{http.MethodPost, "/v1/proposals/{id}/decline", s.declineProposal},
		{http.MethodGet, "/v1/tasks", s.tasks},
		{http.MethodPost, "/v1/tasks", s.startTask},
		{http.MethodGet, "/v1/tasks/{id}", s.task},
		{http.MethodGet, "/v1/tasks/{id}/record", s.taskRecord},
		{http.MethodGet, "/v1/chief/sessions", s.sessionsReview},
		{http.MethodPatch, "/v1/tasks/{id}", s.leaveTaskAlone},
		{http.MethodPost, "/v1/tasks/{id}/cancel", s.cancelTask},
		{http.MethodPost, "/v1/tasks/{id}/messages", s.messageAgent},
		{http.MethodPost, "/v1/tasks/{id}/end", s.endTask},
		{http.MethodPost, "/v1/chief/say", s.tellPerson},
		{http.MethodPost, "/v1/chief/instructions/undo", s.undoInstructions},
		{http.MethodPost, "/v1/chief/lines/{id}/answer", s.answerLine},
		{http.MethodPatch, "/v1/card", s.writeOwnCard},
		{http.MethodPost, "/v1/asks/star", s.askedStar},
		{http.MethodGet, "/v1/search", s.search},
		{http.MethodPost, "/v1/search/rebuild", s.rebuildSearch},
		{http.MethodGet, "/v1/conversations/{session}/transcript", s.conversationTranscript},
		{http.MethodGet, "/v1/conversations/{session}/transcript/matches", s.conversationMatches},
		{http.MethodGet, "/v1/actions", s.actions},
		{http.MethodGet, "/v1/keys", s.keys},
		{http.MethodPatch, "/v1/keys", s.changeKeys},
		{http.MethodGet, "/v1/watch", s.watch},
		{http.MethodPost, "/v1/hooks", s.hook},
		{http.MethodGet, "/v1/usage", s.usage},
		{http.MethodPost, "/v1/usage/refresh", s.refreshUsage},
		{http.MethodGet, "/v1/hosts", s.hosts},
		{http.MethodGet, "/v1/hosts/{name}/reach", s.hostReach},
		{http.MethodPost, "/v1/hosts/{name}/hold", s.holdHost},
		{http.MethodPost, "/v1/hosts/{name}/unhold", s.unholdHost},
		{http.MethodPost, "/v1/hosts/{name}/dial", s.dialHost},
		{http.MethodPost, "/v1/hosts/{name}/look", s.lookHost},
		{http.MethodPost, "/v1/hosts/{name}/forget", s.forgetHost},
		{http.MethodGet, "/v1/providers", s.providers},
		{http.MethodGet, "/v1/doctor", s.doctor},
		{http.MethodGet, "/v1/stats/" + model.StatsTime, s.statsOf(model.StatsTime)},
		{http.MethodGet, "/v1/stats/" + model.StatsWaits, s.statsOf(model.StatsWaits)},
		{http.MethodGet, "/v1/stats/" + model.StatsAgents, s.statsOf(model.StatsAgents)},
		{http.MethodGet, "/v1/stats/" + model.StatsTokens, s.statsOf(model.StatsTokens)},
		{http.MethodGet, "/v1/stats/" + model.StatsUsage, s.statsOf(model.StatsUsage)},
		{http.MethodGet, "/v1/stats/" + model.StatsChief, s.statsOf(model.StatsChief)},
		{http.MethodGet, "/v1/sql", s.sql},
		{http.MethodGet, "/v1/mcp/tools", s.listTools},
		{http.MethodPost, mcpCallRoute, s.callTool},
	}
}

// newMux routes the table. Each path also gets a methodless twin that
// answers 405 with Allow, since the mux would otherwise send a known path
// with the wrong method on to "/" as a 404. A GET route answers HEAD too.
func (s *Server) newMux() *http.ServeMux {
	mux := http.NewServeMux()
	allowed := map[string][]string{}
	for _, rt := range s.routes() {
		mux.HandleFunc(rt.method+" "+rt.pattern, s.logged(rt))
		allowed[rt.pattern] = append(allowed[rt.pattern], rt.method)
		if rt.method == http.MethodGet {
			allowed[rt.pattern] = append(allowed[rt.pattern], http.MethodHead)
		}
	}
	for pattern, methods := range allowed {
		slices.Sort(methods)
		allow := strings.Join(methods, ", ")
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", allow)
			writeProblem(w, r, http.StatusMethodNotAllowed, problemMethodNotAllowed,
				fmt.Sprintf("%s %s is not allowed; use %s", r.Method, r.URL.Path, allow))
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, fmt.Sprintf("no route for %s", r.URL.Path))
	})
	return mux
}

// logged wraps rt's handler to first log the request at debug: its method,
// route, client and actor (X-Attn-Actor, e.g. chief for the chief of staff's
// attn mcp), for a call of attn mcp's tools the tool where it is one, and for
// an answer to a proposal its id.
// It never logs the path, whose ids and query name agents and sessions, nor
// a call's arguments. The log thus shows a client's requests, e.g. that attn
// mcp's tools send only reads. A client build other than the daemon's
// (X-Attn-Build) is recorded (builds.go), but for an attn mcp relaying the
// daemon's tools, which is never behind.
func (s *Server) logged(rt route) http.HandlerFunc {
	isMCPCall := rt.pattern == mcpCallRoute
	isProposal := strings.HasPrefix(rt.pattern, "/v1/proposals/")
	return func(w http.ResponseWriter, r *http.Request) {
		debug := s.log.Enabled(r.Context(), slog.LevelDebug)
		buildHeader := r.Header.Get(model.BuildHeader)
		checkBuild := s.builds.needsCheck(buildHeader) && !servesRelay(relayOf(r))
		if debug || checkBuild {
			client := product(r.UserAgent())
			actor := textutil.Clean(r.Header.Get(actorHeader), maxProductRunes)
			if debug {
				attrs := make([]any, 0, 14)
				attrs = append(attrs, "method", textutil.LogValue(r.Method), "route", rt.pattern, "client", textutil.LogValue(client))
				if actor != "" {
					attrs = append(attrs, "actor", textutil.LogValue(actor))
				}
				if isMCPCall {
					if name := r.PathValue("name"); s.knownTool(name) {
						attrs = append(attrs, "tool", textutil.LogValue(name))
					}
				}
				if isProposal {
					attrs = append(attrs, "proposal", textutil.Clean(r.PathValue("id"), maxProductRunes))
				}
				attrs = append(attrs, "request_id", textutil.LogValue(requestID(r.Context())))
				s.log.Debug("request", attrs...)
			}
			if checkBuild {
				s.builds.heard(buildHeader, client, actor, s.opts.Now())
			}
		}
		// A call of attn mcp's tools can wait on an agent for minutes, and is asked
		// again.
		if r.Method != http.MethodGet && r.Method != http.MethodHead && rt.pattern != mcpCallRoute {
			s.working.Add(1)
			defer s.working.Add(-1)
		}
		rt.handle(w, r)
	}
}

// actorHeader names whom a client acts for, for the record and not for
// security: the socket's mode is the boundary for every client.
const actorHeader = "X-Attn-Actor"

// maxProductRunes caps the client name a request line logs; attn's own are
// one word.
const maxProductRunes = 32

// product is the client a User-Agent names, without version or comments
// (attn-mcp for attn-mcp/0.4.0): attn's own clients are attn and attn-mcp,
// and anything else on the socket names itself (curl).
func product(userAgent string) string {
	name, _, _ := strings.Cut(userAgent, "/")
	name, _, _ = strings.Cut(name, " ")
	return textutil.Clean(name, maxProductRunes)
}
