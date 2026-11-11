package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/state"
)

// Each routed request is logged at debug by its method, route and the client
// its User-Agent names, refused or not; the agent id and query in its path
// never are.
func TestRequestsAreLogged(t *testing.T) {
	var logBuf bytes.Buffer
	debug := func(o *Options) {
		o.Log = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	f := newFixture(t, debug, testRun("pid:1:1", model.ActivityRunning, ""))
	id := state.AgentID("local", "pid:1:1")
	f.do(t, http.MethodGet, "/v1/agents/"+id+"/events?limit=3", http.Header{"User-Agent": {"attn-mcp/v0.4.0"}})
	f.do(t, http.MethodPost, "/v1/agents/"+id+"/actions/park", http.Header{"User-Agent": {"attn/v0.4.0"}}) // no Idempotency-Key: refused
	f.do(t, http.MethodGet, "/v1/status", http.Header{"User-Agent": {"curl/8.7.1"}})
	f.do(t, http.MethodGet, "/v1/status", http.Header{"User-Agent": {"\x1b[31m" + strings.Repeat("x", 100)}})
	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(logBuf.String()), "\n") {
		var rec struct {
			Msg    string `json:"msg"`
			Method string `json:"method"`
			Route  string `json:"route"`
			Client string `json:"client"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec.Msg != "request" {
			continue
		}
		got = append(got, rec.Client+" "+rec.Method+" "+rec.Route)
		if strings.Contains(line, id) || strings.Contains(line, "limit") {
			t.Errorf("a request's line names its path: %s", line)
		}
	}
	want := []string{
		"attn-mcp GET /v1/agents/{id}/events", "attn POST /v1/agents/{id}/actions/{action}", "curl GET /v1/status",
		"[31m" + strings.Repeat("x", maxProductRunes-len("[31m")-1) + "… GET /v1/status",
	}
	if !slices.Equal(got, want) {
		t.Errorf("logged %q, want %q", got, want)
	}
}
