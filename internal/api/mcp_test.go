package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/mcpserver"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// relayAs is what a relay acting for actor sends: its version, its client
// and, unless "", its actor.
func relayAs(actor string) http.Header {
	h := http.Header{"User-Agent": {"attn-mcp/v1"}, model.RelayHeader: {strconv.Itoa(model.Relay)}}
	if actor != "" {
		h.Set("X-Attn-Actor", actor)
	}
	return h
}

// toolsOf is the list r answered and the names of its tools.
func toolsOf(t *testing.T, r *httptest.ResponseRecorder) (model.MCPTools, []string) {
	t.Helper()
	l := decode[model.MCPTools](t, r, "application/json")
	names := make([]string, 0, len(l.Tools))
	for _, raw := range l.Tools {
		var tool mcp.Tool
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	return l, names
}

// callOf posts a call of tool name with body as actor's relay.
func (f *fixture) callOf(t *testing.T, actor, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	h := relayAs(actor)
	h.Set("Content-Type", "application/json")
	return f.send(t, http.MethodPost, "/v1/mcp/tools/"+name, h, body)
}

// yourTools counts the tools of every attn mcp; the chief's adds memory's
// four, its change tools' seven and its six task tools.
const yourTools = 20

// Each actor is served its list: yours the reads, the chief's those and
// memory's, its change tools and its task tools, each with its instructions; the ETag is
// the fingerprint, which tells the lists apart.
func TestMCPToolsList(t *testing.T) {
	f := newFixture(t, nil)
	yours, yourNames := toolsOf(t, f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("")))
	rec := f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("chief"))
	chiefs, chiefNames := toolsOf(t, rec)
	if len(yourNames) != yourTools || slices.ContainsFunc(yourNames, func(n string) bool { return strings.HasPrefix(n, "memory_") }) {
		t.Errorf("your tools %q, want the reads", yourNames)
	}
	if len(chiefNames) != yourTools+17 || !slices.Contains(chiefNames, "memory_forget") || !slices.Contains(chiefNames, "propose") || !slices.Contains(chiefNames, "start_task") || !slices.IsSorted(chiefNames) {
		t.Errorf("the chief's tools %q, want the reads, memory's, its change tools and its task tools, in name order", chiefNames)
	}
	if yours.Relay != model.Relay || yours.Fingerprint == "" || yours.Fingerprint == chiefs.Fingerprint ||
		!strings.Contains(chiefs.Instructions, "memory_") || strings.Contains(yours.Instructions, "memory_") {
		t.Errorf("yours %+v\nthe chief's %+v", yours, chiefs)
	}
	if etag := rec.Header().Get("ETag"); etag != strconv.Quote(chiefs.Fingerprint) {
		t.Errorf("ETag %q, want the fingerprint quoted", etag)
	}
}

// A request without the relay version the daemon serves is refused (409),
// so the relay serves its own attn's tools; an actor without tools is
// refused (404).
func TestMCPToolsRefused(t *testing.T) {
	f := newFixture(t, nil)
	for _, c := range []struct {
		name   string
		header http.Header
		status int
		typ    string
	}{
		{"no relay", http.Header{"User-Agent": {"attn-mcp/v1"}}, http.StatusConflict, model.ProblemRelayVersion},
		{"a later relay", http.Header{model.RelayHeader: {"2"}}, http.StatusConflict, model.ProblemRelayVersion},
		{"another actor", relayAs("helper"), http.StatusNotFound, model.ProblemNoActor},
	} {
		for _, rec := range []*httptest.ResponseRecorder{
			f.do(t, http.MethodGet, "/v1/mcp/tools", c.header),
			f.send(t, http.MethodPost, "/v1/mcp/tools/board", c.header, ""),
		} {
			if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != c.status || p.Type != c.typ {
				t.Errorf("%s: %d %+v, want %d %s", c.name, rec.Code, p, c.status, c.typ)
			}
		}
	}
}

// A request naming the list the relay has is held: answered 204 at 50 s
// while the list is still that one, at once for another, and at once as the
// daemon stops.
func TestMCPToolsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, nil)
		l, _ := toolsOf(t, f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("")))
		held := func() <-chan *httptest.ResponseRecorder {
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- f.do(t, http.MethodGet, "/v1/mcp/tools?after="+l.Fingerprint, relayAs("")) }()
			return answered
		}
		answered := held()
		time.Sleep(mcpHold - time.Second)
		synctest.Wait()
		select {
		case rec := <-answered:
			t.Fatalf("answered %d before 50 s", rec.Code)
		default:
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if rec := <-answered; rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || rec.Header().Get("ETag") != strconv.Quote(l.Fingerprint) {
			t.Errorf("at 50 s: %d %q, ETag %q; want 204", rec.Code, rec.Body, rec.Header().Get("ETag"))
		}

		if rec := f.do(t, http.MethodGet, "/v1/mcp/tools?after=other", relayAs("")); rec.Code != http.StatusOK {
			t.Errorf("after another list: %d, want the list at once", rec.Code)
		}

		answered = held()
		synctest.Wait()
		if err := f.srv.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case rec := <-answered:
			if rec.Code != http.StatusNoContent {
				t.Errorf("as the daemon stops: %d, want 204", rec.Code)
			}
		default:
			t.Error("a held request outlived the daemon's stop")
		}
	})
}

// A chief's list request held is answered once the desk's look finds the
// chief's list changed (its start on record now asking about
// memory_forget), with that list; a look finding it the same releases
// nothing.
func TestMCPToolsReleasedByTheChiefsChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := deskFixture(t)
		c.startedBeforeRelay(t)
		c.rebuilt(v2)
		l, names := toolsOf(t, c.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("chief")))
		if slices.Contains(names, "memory_forget") {
			t.Fatalf("the chief's tools %q, its desk asking nothing", names)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- c.do(t, http.MethodGet, "/v1/mcp/tools?after="+l.Fingerprint, relayAs("chief"))
		}()
		synctest.Wait()
		c.srv.lookAtTools()
		synctest.Wait()
		select {
		case rec := <-answered:
			t.Fatalf("answered %d with nothing changed", rec.Code)
		default:
		}
		c.srv.keepDesk(t.Context())
		c.takeSteps(t)
		c.srv.keepDesk(t.Context())
		synctest.Wait()
		select {
		case rec := <-answered:
			if _, names := toolsOf(t, rec); rec.Code != http.StatusOK || !slices.Contains(names, "memory_forget") {
				t.Errorf("released with %d, the tools %q; want the list asking about memory_forget", rec.Code, names)
			}
		default:
			t.Error("the held request waits on though the chief's list changed")
		}
		if err := c.srv.Shutdown(t.Context()); err != nil {
			t.Error(err)
		}
	})
}

// A call answers MCP's CallToolResult as the tool gave it, with the
// fingerprint of its list; its request line names the tool and no
// argument, and its reads follow as attn mcp's, with its request id. A
// tool's own error is still 200; a tool not in the actor's list, arguments
// that aren't one object or too many are refused, and none of those runs a
// tool.
func TestMCPCall(t *testing.T) {
	var log bytes.Buffer
	f := newFixture(t, func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval))
	l, _ := toolsOf(t, f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("")))

	rec := f.callOf(t, "", "board", `{"search":"zebracorn"}`)
	res := decode[mcp.CallToolResult](t, rec, "application/json")
	if rec.Code != http.StatusOK || res.IsError || rec.Header().Get(model.ToolsHeader) != l.Fingerprint || res.StructuredContent == nil {
		t.Fatalf("board: %d %+v, list %q", rec.Code, res, rec.Header().Get(model.ToolsHeader))
	}
	if rec := f.callOf(t, "", "agent", `{"id":"a-00000000ffff"}`); rec.Code != http.StatusOK || !decode[mcp.CallToolResult](t, rec, "application/json").IsError {
		t.Errorf("an unknown agent: %d %s, want the tool's error", rec.Code, rec.Body)
	}
	if rec := f.callOf(t, "", "board", `{"limit":3}`); rec.Code != http.StatusOK || !decode[mcp.CallToolResult](t, rec, "application/json").IsError {
		t.Errorf("an argument board doesn't take: %d %s, want the tool's error", rec.Code, rec.Body)
	}
	if rec := f.callOf(t, "", "status", ""); rec.Code != http.StatusOK || decode[mcp.CallToolResult](t, rec, "application/json").IsError {
		t.Errorf("no arguments: %d %s, want the tool's answer", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		name, tool, body string
		status           int
		typ              string
	}{
		{"memory's for you", "memory_wake", "{}", http.StatusNotFound, model.ProblemNoTool},
		{"no such tool", "act", "{}", http.StatusNotFound, model.ProblemNoTool},
		{"not an object", "board", `["search"]`, http.StatusBadRequest, problemBadRequest},
		{"null", "board", `null`, http.StatusBadRequest, problemBadRequest},
		{"two values", "board", `{} {}`, http.StatusBadRequest, problemBadRequest},
		{"too many", "board", `{"search":"` + strings.Repeat("x", maxToolArgs) + `"}`, http.StatusRequestEntityTooLarge, problemTooLarge},
	} {
		rec := f.callOf(t, "", c.tool, c.body)
		if p := decode[model.Problem](t, rec, "application/problem+json"); rec.Code != c.status || p.Type != c.typ {
			t.Errorf("%s: %d %+v, want %d %s", c.name, rec.Code, p, c.status, c.typ)
		}
	}

	var lines, ids []string
	for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
		var r struct {
			Msg, Method, Route, Client, Tool string
			RequestID                        string `json:"request_id"`
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		if r.Msg == "request" {
			lines = append(lines, strings.TrimSpace(r.Client+" "+r.Method+" "+r.Route+" "+r.Tool))
			ids = append(ids, r.RequestID)
		}
		if strings.Contains(line, "zebracorn") {
			t.Errorf("a line names an argument: %s", line)
		}
	}
	if want := []string{
		"attn-mcp GET /v1/mcp/tools", "attn-mcp POST /v1/mcp/tools/{name} board", "attn-mcp GET /v1/views/{name}", "attn-mcp GET /v1/status",
	}; len(lines) < len(want) || !slices.Equal(lines[:len(want)], want) {
		t.Errorf("the request lines %q, want them to begin %q", lines, want)
	} else if ids[1] == "" || ids[0] == ids[1] || ids[2] != ids[1] || ids[3] != ids[1] {
		t.Errorf("request ids %q of %q: want the call's reads to carry its id, the list another", ids[:4], lines[:4])
	}
	if slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, " act") }) {
		t.Errorf("a line names a tool no list has: %q", lines)
	}
}

// textsFunc and worksFunc read transcripts and background work for a fake
// node.
type (
	textsFunc func(context.Context, node.TranscriptQuery) (model.Transcript, error)
	worksFunc func(context.Context) (model.Work, error)
)

func (f textsFunc) Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	return f(ctx, q)
}
func (f worksFunc) Work(ctx context.Context, _ node.WorkQuery) (model.Work, error) { return f(ctx) }

// A read that agent_work's or agent_text's own limit cuts says to ask again,
// keeping the pages agent_text has by then; one that answers past the limit all
// the same is shown; and polls too slow to wait for hide no answer.
func TestMCPCallInTime(t *testing.T) {
	const (
		again   = "the attn daemon didn't answer in time: it may be busy or stuck; ask again in a moment"
		session = "00000000-0000-4000-8000-000000000001"
	)
	id := state.AgentID("local", "pid:1:1")
	untilCut := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	stuckWork := worksFunc(func(ctx context.Context) (model.Work, error) { return model.Work{}, untilCut(ctx) })
	lateWork := worksFunc(func(context.Context) (model.Work, error) {
		time.Sleep(6 * time.Second) // as Claude's reader, which doesn't stop with the call
		return model.Work{SessionID: session, Items: []model.WorkItem{{ID: "sh-1", Kind: model.WorkShell, Label: "make test", Status: model.WorkFinished}}}, nil
	})
	stuckAt := func(page string) textsFunc {
		return func(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error) {
			if q.Before == page {
				return model.Transcript{}, untilCut(ctx)
			}
			return model.Transcript{SessionID: session, Start: "c1", End: "c2", Records: []model.Record{{ID: "r-2", Kind: model.RecordText, Text: "Pushed the fix."}}}, nil
		}
	}
	for _, tt := range []struct {
		name  string
		tool  string
		node  func(n *fakeNode)
		want  string
		fails bool
		took  time.Duration
	}{
		{"agent_work cut", "agent_work", func(n *fakeNode) { n.works = stuckWork }, again, true, 4500 * time.Millisecond},
		{"agent_work late", "agent_work", func(n *fakeNode) { n.works = lateWork }, id + "'s background work, none of it running:\n- shell sh-1 “make test” · finished\n", false, 6 * time.Second},
		{"agent_work with slow polls", "agent_work", func(n *fakeNode) { n.block = true }, id + "'s conversation has no transcript attn can find.\n", false, 4500 * time.Millisecond},
		{"agent_text cut at its first page", "agent_text", func(n *fakeNode) { n.transcripts = stuckAt("") }, again, true, 4 * time.Second},
		{"agent_text cut after a page", "agent_text", func(n *fakeNode) { n.transcripts = stuckAt("c1") }, id + ", conversation " + session + ": 1 records, the newest last; more before them: before=" + agenttext.Cursor{Session: session, Page: "c1"}.String() + "\n[agent] Pushed the fix.\n", false, 4 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
				f.node.mu.Lock()
				tt.node(f.node)
				f.node.mu.Unlock()
				start := time.Now()
				res := decode[mcp.CallToolResult](t, f.callOf(t, "", tt.tool, `{"id":"`+id+`"}`), "application/json")
				took := time.Since(start)
				var said strings.Builder
				for _, c := range res.Content {
					if text, ok := c.(*mcp.TextContent); ok {
						said.WriteString(text.Text)
					}
				}
				if got := said.String(); got != tt.want || res.IsError != tt.fails || took != tt.took {
					t.Errorf("after %v: %q, an error: %v; want %q after %v", took, got, res.IsError, tt.want, tt.took)
				}
				if err := f.srv.Shutdown(t.Context()); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// A read its caller cancels, through the handlers that answer nothing then,
// stays a cancellation: it says nothing of the daemon.
func TestInProcessReadCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, nil, testRun("pid:1:1", model.ActivityRunning, ""))
		untilCut := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		f.node.mu.Lock()
		f.node.works = worksFunc(func(ctx context.Context) (model.Work, error) { return model.Work{}, untilCut(ctx) })
		f.node.transcripts = textsFunc(func(ctx context.Context, _ node.TranscriptQuery) (model.Transcript, error) {
			return model.Transcript{}, untilCut(ctx)
		})
		f.node.mu.Unlock()
		c, id := client.InProcess(f.srv.handler), state.AgentID("local", "pid:1:1")
		for name, read := range map[string]func(context.Context) error{
			"work":       func(ctx context.Context) error { _, err := c.Work(ctx, id); return err },
			"transcript": func(ctx context.Context) error { _, err := c.Transcript(ctx, id, model.TranscriptQuery{}); return err },
		} {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			time.AfterFunc(time.Second, cancel)
			if err := read(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v, want the cancellation", name, err)
			}
			cancel()
		}
	})
}

// While a desk runs, the chief's list leaves out a destructive tool its
// start on record doesn't ask you about, and refuses its call, until a
// start that asks about it; with no desk running, nothing is left out.
func TestMCPChiefsUnasked(t *testing.T) {
	c, _ := deskFixture(t)
	served := func() []string {
		t.Helper()
		_, names := toolsOf(t, c.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("chief")))
		return names
	}
	if !slices.Contains(served(), "memory_forget") {
		t.Fatalf("the chief's tools %q, its desk asking about memory_forget", served())
	}
	if got := c.srv.unasked(mustTools(t, c.srv), mcpserver.Chief); len(got) != 0 {
		t.Errorf("unasked %q, its desk asking about every destructive tool", got)
	}

	c.startedBeforeRelay(t)
	c.rebuilt(deskBuild)
	if names := served(); slices.Contains(names, "memory_forget") || len(names) != yourTools+16 {
		t.Errorf("the chief's tools %q, its desk asking nothing: want memory_forget left out", names)
	}
	if rec := c.callOf(t, "chief", "memory_forget", `{"scope":"you","pos":0}`); rec.Code != http.StatusNotFound {
		t.Errorf("a call of memory_forget its desk doesn't ask about: %d %s", rec.Code, rec.Body)
	}
	if _, names := toolsOf(t, c.do(t, http.MethodGet, "/v1/mcp/tools", relayAs(""))); len(names) != yourTools {
		t.Errorf("your tools %q, want the reads whatever the desk asks", names)
	}
}

func mustTools(t *testing.T, s *Server) *mcpserver.Catalog {
	t.Helper()
	cat, err := s.tools()
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

// A relay the daemon serves is never behind: its requests, whatever build
// sends them, name no client in GET /v1/status. One of a relay version it
// doesn't serve, which serves its own attn's tools, is named as any other
// client is.
func TestRelaysAreNeverBehind(t *testing.T) {
	f := newFixture(t, nil)
	older := relayAs("")
	older.Set(model.BuildHeader, v2.Header())
	f.do(t, http.MethodGet, "/v1/mcp/tools", older)
	f.callOf(t, "", "status", "")
	if got := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json").Clients; len(got) != 0 {
		t.Errorf("clients %+v, want none for a relay", got)
	}
	older.Set(model.RelayHeader, "2")
	f.do(t, http.MethodGet, "/v1/mcp/tools", older)
	if got := decode[model.Status](t, f.do(t, http.MethodGet, "/v1/status", nil), "application/json").Clients; len(got) != 1 || got[0].Client != "attn-mcp" {
		t.Errorf("clients %+v, want the attn mcp of a relay not served", got)
	}
}

// mcpExchanges are the tool routes' answers for the contract test: a list,
// one held, a call, a tool's error, and each refusal.
func mcpExchanges(t *testing.T) []exchange {
	t.Helper()
	f := newFixture(t, nil, testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval))
	var out []exchange
	add := func(method, path string, rec *httptest.ResponseRecorder) {
		out = append(out, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	rec := f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("chief"))
	add(http.MethodGet, "/v1/mcp/tools", rec)
	l := decode[model.MCPTools](t, rec, "application/json")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	held := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/mcp/tools?after="+l.Fingerprint, nil)
	maps.Copy(held.Header, relayAs("chief"))
	answered := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(answered, held)
	add(http.MethodGet, "/v1/mcp/tools", answered)                                                    // 204
	add(http.MethodGet, "/v1/mcp/tools", f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("helper"))) // 404
	add(http.MethodGet, "/v1/mcp/tools", f.do(t, http.MethodGet, "/v1/mcp/tools", nil))               // 409
	const call = "/v1/mcp/tools/{name}"
	add(http.MethodPost, call, f.callOf(t, "", "board", `{}`))
	add(http.MethodPost, call, f.callOf(t, "", "agent", `{"id":"a-00000000ffff"}`))                           // 200, the tool's error
	add(http.MethodPost, call, f.callOf(t, "", "board", `[]`))                                                // 400
	add(http.MethodPost, call, f.callOf(t, "", "memory_note", `{}`))                                          // 404
	add(http.MethodPost, call, f.send(t, http.MethodPost, "/v1/mcp/tools/board", nil, `{}`))                  // 409
	add(http.MethodPost, call, f.callOf(t, "", "board", `{"search":"`+strings.Repeat("x", maxToolArgs)+`"}`)) // 413
	return out
}

func TestJSONContentLengthAndMCPWaitingCap(t *testing.T) {
	f := newFixture(t, nil)
	rec := f.do(t, http.MethodGet, "/v1/healthz", nil)
	if got, want := rec.Header().Get("Content-Length"), strconv.Itoa(rec.Body.Len()); got != want {
		t.Errorf("healthz Content-Length = %q, want %q", got, want)
	}
	prob := f.do(t, http.MethodGet, "/v1/mcp/tools", nil) // 409 problem
	if got, want := prob.Header().Get("Content-Length"), strconv.Itoa(prob.Body.Len()); got != want {
		t.Errorf("problem Content-Length = %q, want %q", got, want)
	}
	l, _ := toolsOf(t, f.do(t, http.MethodGet, "/v1/mcp/tools", relayAs("")))
	f.srv.mcp.waiting.Store(maxMCPWaiting)
	defer f.srv.mcp.waiting.Store(0)
	capped := f.do(t, http.MethodGet, "/v1/mcp/tools?after="+l.Fingerprint, relayAs(""))
	p := decode[model.Problem](t, capped, "application/problem+json")
	if capped.Code != http.StatusServiceUnavailable || p.Type != problemTooManyWaiting || capped.Header().Get("Retry-After") != "2" {
		t.Errorf("waiting cap: status %d, type %q, Retry-After %q", capped.Code, p.Type, capped.Header().Get("Retry-After"))
	}
}
