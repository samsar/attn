package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// attn mcp's tools, which the daemon runs for each actor and serves to the
// attn mcp relaying them: GET /v1/mcp/tools is the actor's list, held while
// it is the one the relay has; POST /v1/mcp/tools/{name} calls a tool of it.
// X-Attn-Actor chooses whose list: yours; the chief's, with memory's, its change
// and its task tools; or, for the agent of one of the chief's tasks, yours with
// its own card. The socket stays the boundary, as for every route.

const (
	// mcpHold is how long a list request waits for a list other than the
	// relay's before answering that it is still the one.
	mcpHold = 50 * time.Second
	// maxMCPWaiting caps concurrent long-polling GET /v1/mcp/tools?after=... requests.
	maxMCPWaiting = 64
	// maxToolArgs bounds a call's arguments.
	maxToolArgs = 256 << 10
	// mcpCallRoute is a tool's call, whose request line names the tool.
	mcpCallRoute = "/v1/mcp/tools/{name}"
	// mcpClient is attn mcp's name for itself, on its User-Agent.
	mcpClient = "attn-mcp"
)

// mcpTools is the catalog of attn mcp's tools, built at the first request
// that needs it, then kept, as is a failure to build it. chief is the
// chief's list's fingerprint as last seen, as the catalog was built or at
// the desk's last look (lookAtTools); changed is closed when it changes,
// which releases the lists held.
type mcpTools struct {
	mu      sync.Mutex
	cat     *mcpserver.Catalog
	err     error
	chief   string
	changed chan struct{}
	waiting atomic.Int32
}

// tools is the catalog: each actor's tools reading through this API, in
// process, as attn-mcp acting for it, so each read passes its route's checks
// and logs its request line as an attn mcp's would.
func (s *Server) tools() (*mcpserver.Catalog, error) {
	s.mcp.mu.Lock()
	defer s.mcp.mu.Unlock()
	if s.mcp.cat == nil && s.mcp.err == nil {
		c := client.InProcess(s.handler).As(mcpClient)
		s.mcp.cat, s.mcp.err = mcpserver.NewCatalog(context.Background(), c, c.Acting(chiefActor), mcpserver.Options{Version: s.opts.Health.Version, Now: s.opts.Now, Home: s.opts.UserHome, Scrub: chief.ScrubRead})
		if s.mcp.err != nil {
			s.log.Error("attn couldn't build attn mcp's tools: every attn mcp serves its own", "err", s.mcp.err)
		} else {
			s.mcp.chief = s.chiefList(s.mcp.cat).Fingerprint
		}
	}
	return s.mcp.cat, s.mcp.err
}

// closeTools ends the catalog's sessions, once no request uses them.
func (s *Server) closeTools() error {
	s.mcp.mu.Lock()
	defer s.mcp.mu.Unlock()
	if s.mcp.cat == nil {
		return nil
	}
	err := s.mcp.cat.Close()
	s.mcp.cat, s.mcp.err = nil, errors.New("the daemon has stopped")
	return err
}

// servesRelay reports whether the daemon serves relay version v.
func servesRelay(v int) bool { return v == model.Relay }

// relayOf is the relay version r names, 0 for none.
func relayOf(r *http.Request) int {
	v, err := strconv.Atoi(r.Header.Get(model.RelayHeader))
	if err != nil {
		return 0
	}
	return v
}

// listTools is GET /v1/mcp/tools: the actor's list, its ETag the
// fingerprint. With after naming that fingerprint, the request waits up to
// mcpHold for another, or until the chief's list changes or the daemon
// stops, else answers 204.
func (s *Server) listTools(w http.ResponseWriter, r *http.Request) {
	changed := s.listsChanged()
	actor, list, ok := s.servedList(w, r)
	if !ok {
		return
	}
	if after := r.URL.Query().Get("after"); after != "" && after == list.Fingerprint {
		if s.mcp.waiting.Add(1) > maxMCPWaiting {
			s.mcp.waiting.Add(-1)
			w.Header().Set("Retry-After", "2")
			writeProblem(w, r, http.StatusServiceUnavailable, problemTooManyWaiting,
				fmt.Sprintf("at most %d tool list requests may wait at once", maxMCPWaiting))
			return
		}
		defer s.mcp.waiting.Add(-1)
		s.holdList(r.Context(), changed)
		if list, ok = s.listFor(actor); !ok || list.Fingerprint == after {
			w.Header().Set("ETag", strconv.Quote(after))
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	w.Header().Set("ETag", strconv.Quote(list.Fingerprint))
	s.writeJSON(w, r, list.MCPTools)
}

// holdList waits mcpHold, or until changed closes, the client leaves or the
// daemon stops.
func (s *Server) holdList(ctx context.Context, changed <-chan struct{}) {
	t := time.NewTimer(mcpHold)
	defer t.Stop()
	select {
	case <-t.C:
	case <-changed:
	case <-ctx.Done():
	case <-s.stopping.Done():
	}
}

// listsChanged is closed once the chief's list changes from the one served
// now: a hold takes it before its list is read, so a change after that
// releases it.
func (s *Server) listsChanged() <-chan struct{} {
	s.mcp.mu.Lock()
	defer s.mcp.mu.Unlock()
	if s.mcp.changed == nil {
		s.mcp.changed = make(chan struct{})
	}
	return s.mcp.changed
}

// lookAtTools releases the lists held once the chief's list changed since
// last seen: the tools unasked leaves out follow the desk's run and its
// start on record, which change between polls. Your list changes only with
// the daemon, which releases them as it stops. It builds no catalog.
func (s *Server) lookAtTools() {
	s.mcp.mu.Lock()
	cat := s.mcp.cat
	s.mcp.mu.Unlock()
	if cat == nil {
		return
	}
	now := s.chiefList(cat).Fingerprint
	s.mcp.mu.Lock()
	defer s.mcp.mu.Unlock()
	if now == s.mcp.chief {
		return
	}
	s.mcp.chief = now
	if s.mcp.changed != nil {
		close(s.mcp.changed)
		s.mcp.changed = nil
	}
}

// callTool is POST /v1/mcp/tools/{name}: the tool called with the body, a
// JSON object, as its arguments, answered with MCP's CallToolResult as the
// actor's session gave it (a tool's error among them, still 200), and
// X-Attn-Tools the fingerprint of the list it was served from. The tool's
// reads carry the call's request id.
func (s *Server) callTool(w http.ResponseWriter, r *http.Request) {
	actor, list, ok := s.servedList(w, r)
	if !ok {
		return
	}
	name := r.PathValue("name")
	if !list.Has(name) {
		writeProblem(w, r, http.StatusNotFound, problemNoTool,
			fmt.Sprintf("attn mcp's tools have no %q: ask for the list again", textutil.Clean(name, maxProductRunes)))
		return
	}
	args, err := toolArgs(w, r)
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, problemTooLarge, fmt.Sprintf("a call's arguments are %d KiB at most", maxToolArgs>>10))
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	cat, err := s.tools()
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	res, err := cat.Call(client.WithRequestID(r.Context(), requestID(r.Context())), actor, name, args)
	switch {
	case r.Context().Err() != nil:
		return // the relay went: no one to answer
	case err != nil:
		s.serverError(w, r, err)
		return
	}
	w.Header().Set(model.ToolsHeader, list.Fingerprint)
	s.writeRawJSON(w, http.StatusOK, res)
}

// toolArgs reads a call's arguments: a JSON object, {} when none, sent as
// application/json, maxToolArgs at most.
func toolArgs(w http.ResponseWriter, r *http.Request) (json.RawMessage, error) {
	body, err := readBody(w, r, maxToolArgs)
	switch {
	case err != nil:
		return nil, err
	case len(body) == 0:
		return json.RawMessage("{}"), nil
	}
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		return nil, fmt.Errorf("the arguments must be application/json, not %q", mediaType)
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(body, &args); err != nil || args == nil {
		return nil, errors.New("the arguments must be one JSON object")
	}
	return body, nil
}

// servedList is the list r's actor is served, or answers why none: a relay
// version the daemon doesn't serve (409), an actor it serves no tools (404),
// or no catalog (500).
func (s *Server) servedList(w http.ResponseWriter, r *http.Request) (string, mcpserver.List, bool) {
	if v := r.Header.Get(model.RelayHeader); !servesRelay(relayOf(r)) {
		writeProblem(w, r, http.StatusConflict, problemRelayVersion,
			fmt.Sprintf("this daemon serves attn mcp's relay %d, not %q: an attn mcp of another version serves its own tools", model.Relay, textutil.Clean(v, maxProductRunes)))
		return "", mcpserver.List{}, false
	}
	if _, err := s.tools(); err != nil {
		s.serverError(w, r, err)
		return "", mcpserver.List{}, false
	}
	actor := actorOf(r)
	list, ok := s.listFor(actor)
	if !ok {
		writeProblem(w, r, http.StatusNotFound, problemNoActor,
			fmt.Sprintf("the daemon serves attn mcp's tools to you, to chief and to its agents (task:<id>), not %q", textutil.Clean(actor, maxProductRunes)))
	}
	return actor, list, ok
}

// listFor is actor's list as served now, without the tools unasked leaves
// out; false for an actor without tools.
func (s *Server) listFor(actor string) (mcpserver.List, bool) {
	cat, err := s.tools()
	if err != nil {
		return mcpserver.List{}, false
	}
	return cat.List(actor, s.unasked(cat, actor)...)
}

// chiefList is the chief's list in cat as served now.
func (s *Server) chiefList(cat *mcpserver.Catalog) mcpserver.List {
	l, _ := cat.List(chiefActor, s.unasked(cat, chiefActor)...)
	return l
}

// unasked is the tools a relay for actor isn't served yet: those the running
// desk's settings don't have Claude ask you about before each call, until
// the reload their change brings writes them. That is the chief's tools
// marked destructive that its start on record doesn't name, every one where
// none is on record for its run; nothing for you, or while no desk runs.
func (s *Server) unasked(cat *mcpserver.Catalog, actor string) []string {
	if actor != chiefActor || s.opts.Chief == nil {
		return nil
	}
	desk, err := s.opts.State.Chief()
	if err == nil && desk.Run == nil {
		return nil
	}
	out := cat.Destructive(actor)
	if err != nil {
		return out
	}
	started, err := s.opts.Chief.LastStarted()
	if err != nil || started.Run != desk.Run.ID {
		return out
	}
	return slices.DeleteFunc(out, func(name string) bool { return slices.Contains(started.Ask, name) })
}

// knownTool reports whether name is a tool of any actor's list, which a
// call's request line may name: attn's own word, never a client's.
func (s *Server) knownTool(name string) bool {
	cat, err := s.tools()
	if err != nil {
		return false
	}
	for _, actor := range []string{"", chiefActor, model.TaskActor + "any"} {
		if l, ok := cat.List(actor); ok && l.Has(name) {
			return true
		}
	}
	return false
}
