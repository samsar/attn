package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// An in-process client hands each request to the handler: its method,
// path, query, body and headers (its product, its actor, no build: it is
// the daemon's own), and the handler's status, headers and body come back
// as a socket's would, a problem as an APIError.
func TestInProcess(t *testing.T) {
	var got *http.Request
	var body string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		body = string(b)
		if r.URL.Path == "/v1/agents/a-1" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"type":"urn:attn:problem:not-found","title":"not found","status":404,"detail":"no agent a-1","instance":"/","request_id":"r"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"note":{"scope":"you","pos":4}}`))
	})
	c := client.InProcess(h).As("attn-mcp").Acting("chief")
	a, err := c.AddNote(t.Context(), model.NoteRequest{Text: "remember"})
	if err != nil || a.Note.Pos != 4 {
		t.Fatalf("AddNote = %+v, %v", a, err)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/v1/memory/notes" || got.RequestURI != "/v1/memory/notes" || !strings.Contains(body, "remember") ||
		!strings.HasPrefix(got.UserAgent(), "attn-mcp/") || got.Header.Get("X-Attn-Actor") != "chief" || got.Header.Get(model.BuildHeader) != "" {
		t.Errorf("the handler got %s %s (%s), body %q, headers %v", got.Method, got.URL, got.RequestURI, body, got.Header)
	}
	if _, err := c.Board(t.Context(), "a word"); err != nil || got.URL.Query().Get("search") != "a word" || got.Body == nil {
		t.Errorf("Board: %v, query %q", err, got.URL.RawQuery)
	}
	_, err = c.Agent(t.Context(), "a-1")
	if e, ok := errors.AsType[*client.APIError](err); !ok || e.Status != http.StatusNotFound || e.Problem.Detail != "no agent a-1" {
		t.Errorf("a problem: %v, want its APIError", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got = nil
	if _, err := c.Status(ctx); !errors.Is(err, context.Canceled) || got != nil {
		t.Errorf("a cancelled request: %v, handled %v", err, got != nil)
	}
}

// A request that ends while the handler works, by its limit or cancelled by
// its caller, fails as just that where the handler wrote nothing, a status
// alone or part of an answer; a whole answer is returned however late.
func TestInProcessCut(t *testing.T) {
	const whole = `{"agent":"a-1","session_id":"s-1","items":[]}`
	for _, end := range []error{context.DeadlineExceeded, context.Canceled} {
		for _, tt := range []struct {
			name   string
			answer func(w http.ResponseWriter)
			want   error // nil for the whole answer
		}{
			{"nothing", func(http.ResponseWriter) {}, end},
			{"a status", func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) }, end},
			{"part of an answer", func(w http.ResponseWriter) { io.WriteString(w, whole[:20]) }, end},
			{"a whole answer", func(w http.ResponseWriter) { io.WriteString(w, whole) }, nil},
		} {
			t.Run(tt.name+", "+end.Error(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c := client.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						<-r.Context().Done()
						tt.answer(w)
					}))
					ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
					defer cancel()
					if errors.Is(end, context.Canceled) {
						time.AfterFunc(time.Second, cancel)
					}
					got, err := c.Work(ctx, "a-1")
					if !errors.Is(err, tt.want) {
						t.Fatalf("%v, want %v", err, tt.want)
					}
					if whole := got.SessionID == "s-1"; whole != (tt.want == nil) {
						t.Errorf("read %+v with %v", got, err)
					}
				})
			})
		}
	}
}

// MCPTools asks for the actor's list, naming the relay's version; with
// after, a 204 is the list unchanged. CallMCPTool posts a call's
// arguments, {} for none, and returns the answer as sent, with the list it
// was served from; a lost answer isn't retried.
func TestMCPTools(t *testing.T) {
	var (
		mu    sync.Mutex
		asked []*http.Request
		posts []string
	)
	c := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		asked = append(asked, r)
		posts = append(posts, string(b))
		n := len(asked)
		mu.Unlock()
		switch {
		case r.URL.Query().Get("after") == "fp-1":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"relay":1,"fingerprint":"fp-1","instructions":"read attn","tools":[{"name":"board","inputSchema":{"type":"object"}}]}`))
		case r.URL.Path == "/v1/mcp/tools/lost":
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close() // the call arrived; its answer never leaves
		default:
			if n == 3 && r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("a call sent as %q", r.Header.Get("Content-Type"))
			}
			w.Header().Set(model.ToolsHeader, "fp-1")
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"content":[{"type":"text","text":"3 agents"}],"isError":false}`))
		}
	})).As("attn-mcp")

	l, changed, err := c.MCPTools(t.Context(), "")
	if err != nil || !changed || l.Fingerprint != "fp-1" || l.Instructions != "read attn" || len(l.Tools) != 1 || !json.Valid(l.Tools[0]) {
		t.Fatalf("MCPTools = %+v, %v, %v", l, changed, err)
	}
	if _, changed, err := c.MCPTools(t.Context(), "fp-1"); err != nil || changed {
		t.Errorf("MCPTools after its list: changed %v, %v; want the list unchanged", changed, err)
	}
	res, served, err := c.CallMCPTool(t.Context(), "board", nil)
	if err != nil || served != "fp-1" || string(res) != `{"content":[{"type":"text","text":"3 agents"}],"isError":false}` {
		t.Errorf("CallMCPTool = %s, %q, %v", res, served, err)
	}
	if _, _, err := c.CallMCPTool(t.Context(), "lost", json.RawMessage(`{"a":1}`)); err == nil {
		t.Error("a call whose answer was lost: no error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 4 {
		t.Fatalf("%d requests, want 4: a lost call isn't retried", len(asked))
	}
	for _, r := range asked {
		if r.Header.Get(model.RelayHeader) != "1" || r.Header.Get("User-Agent") == "" {
			t.Errorf("%s %s without its relay version: %v", r.Method, r.URL, r.Header)
		}
	}
	if asked[1].URL.RawQuery != "after=fp-1" || asked[2].Method != http.MethodPost || asked[2].URL.Path != "/v1/mcp/tools/board" || posts[2] != "{}" || posts[3] != `{"a":1}` {
		t.Errorf("asked %s %s, then %s %s with %q", asked[1].Method, asked[1].URL, asked[2].Method, asked[2].URL, posts[2:])
	}
}
