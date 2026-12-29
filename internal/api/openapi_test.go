package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/provider"
	"github.com/samsar/attn/internal/provider/exe"
	"github.com/samsar/attn/internal/provider/providertest"
	"github.com/samsar/attn/internal/state"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite/sqlitetest"
)

// These tests hold the router and the handlers to api/openapi.yaml: the
// same routes, and responses that validate against their documented
// schemas.

const specPath = "../../api/openapi.yaml"

func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

// walkSchemas calls fn for every schema reference reachable from doc's
// components and responses, walking into each schema once.
func walkSchemas(doc *openapi3.T, fn func(*openapi3.SchemaRef)) {
	walked := map[*openapi3.Schema]bool{}
	var visit func(*openapi3.SchemaRef)
	visit = func(ref *openapi3.SchemaRef) {
		if ref == nil || ref.Value == nil {
			return
		}
		fn(ref)
		s := ref.Value
		if walked[s] {
			return
		}
		walked[s] = true
		for _, p := range s.Properties {
			visit(p)
		}
		visit(s.Items)
	}
	for _, ref := range doc.Components.Schemas {
		visit(ref)
	}
	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			for _, p := range op.Parameters {
				visit(p.Value.Schema)
			}
			for _, resp := range op.Responses.Map() {
				for _, mt := range resp.Value.Content {
					visit(mt.Schema)
				}
			}
		}
	}
}

// strictSpec loads the spec for validating responses: every object schema
// with properties refuses undeclared ones, so a field the server sends and
// the spec omits fails. Only the test is strict; the spec leaves objects
// open, since clients ignore unknown fields. Each $ref is resolved in place,
// so the JSON Schema 2020-12 validator gets self-contained schemas.
func strictSpec(t *testing.T) *openapi3.T {
	t.Helper()
	doc := loadSpec(t)
	closed := false
	walkSchemas(doc, func(ref *openapi3.SchemaRef) {
		ref.Ref = ""
		if s := ref.Value; len(s.Properties) > 0 && s.AdditionalProperties.Has == nil && s.AdditionalProperties.Schema == nil {
			s.AdditionalProperties.Has = &closed
		}
	})
	return doc
}

var validationOptions = []openapi3.SchemaValidationOption{
	openapi3.EnableJSONSchema2020(),
	openapi3.VisitAsResponse(),
	openapi3.MultiErrors(),
}

func TestOpenAPIValid(t *testing.T) {
	doc := loadSpec(t)
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatal(err)
	}
	walkSchemas(doc, func(ref *openapi3.SchemaRef) {
		if ref.Value.Nullable {
			t.Errorf("a schema uses nullable, which OpenAPI 3.1 doesn't have: %s", ref.Ref)
		}
	})
	if !strings.Contains(doc.Info.Description, "the API never sends `null`") {
		t.Error("the spec doesn't state the no-null convention")
	}
}

// The validation the contract test relies on catches what it must.
func TestOpenAPIStrictValidation(t *testing.T) {
	health := strictSpec(t).Components.Schemas["Health"].Value
	valid := `{"status":"ok","pid":1,"home":"/h","version":"v","started_at":"2026-10-02T12:00:00Z"}`
	if err := visit(health, valid); err != nil {
		t.Fatalf("a valid Health fails: %v", err)
	}
	for name, body := range map[string]string{
		"an undeclared field": `{"status":"ok","pid":1,"home":"/h","version":"v","started_at":"2026-10-02T12:00:00Z","extra":1}`,
		"null":                `{"status":"ok","pid":null,"home":"/h","version":"v","started_at":"2026-10-02T12:00:00Z"}`,
		"a missing field":     `{"status":"ok","pid":1,"home":"/h","version":"v"}`,
	} {
		if visit(health, body) == nil {
			t.Errorf("%s passes", name)
		}
	}
}

func visit(schema *openapi3.Schema, body string) error {
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return err
	}
	return schema.VisitJSON(v, validationOptions...)
}

func TestOpenAPIRoutesMatchRouter(t *testing.T) {
	routes := (&Server{}).routes()
	routed := make([]string, 0, len(routes))
	for _, rt := range routes {
		routed = append(routed, rt.method+" "+rt.pattern)
	}
	var documented []string
	for path, item := range loadSpec(t).Paths.Map() {
		for method := range item.Operations() {
			documented = append(documented, method+" "+path)
		}
	}
	slices.Sort(routed)
	slices.Sort(documented)
	if !slices.Equal(routed, documented) {
		t.Errorf("routes and spec differ:\n routed     %v\n documented %v", routed, documented)
	}
}

// exchange is one request through the real router and what it answered.
type exchange struct {
	method, path string
	status       int
	contentType  string
	body         string
}

// TestOpenAPIResponsesMatchSchemas drives every documented JSON operation,
// and the problems the API answers, through the real router, and validates
// each response against its documented status, content type and schema.
// It also fails for a declared property no response carried, so every
// optional field is exercised.
func TestOpenAPIResponsesMatchSchemas(t *testing.T) {
	waiting := testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval)
	waiting.ChangedAt = testNow.Add(-time.Hour)
	waiting.TTY, waiting.Terminal, waiting.TerminalID = "/dev/ttys003", model.TerminalITerm2, "0D5F2A6E-1111-4222-8333-944455556666"
	asking := testRun("pid:3:3", model.ActivityNeedsYou, model.BecauseQuestion)
	asking.Pending = model.Pending{ID: "r-1", Kind: model.PendingQuestion, Tool: "AskUserQuestion", Wants: "Which one?", Since: testNow, AfterTurn: true}
	asking.HeardAt, asking.By = testNow, node.ByHook
	asking.Conversation.Context = node.Context{Tokens: 124_500, Window: 200_000}
	asking.Conversation.Model, asking.Conversation.SessionID = "claude-opus-5-5", "00000000-0000-4000-8000-000000000003"
	asking.TTY, asking.Terminal = "/dev/ttys006", model.TerminalRex
	asking.TerminalID = "session:01a19caf-0000-7000-8000-00000000000a/block:01a19caf-0000-7000-8000-00000000000b"
	// A background job the asking session started, which sits under it.
	job := testRun("bg:7c0ffee1", model.ActivityRunning, "")
	job.Kind, job.StartedBy = model.KindBackground, "pid:3:3"
	job.Conversation.SessionID = "7c0ffee1-0000-4000-8000-000000000009"
	// A background session handed over from a hosted session, shown in a tab
	// by its pane in attn's tmux.
	handedOver := testRun("bg:5f3e9a1c", model.ActivityRunning, "")
	handedOver.Kind, handedOver.TTY, handedOver.Terminal = model.KindBackground, "/dev/ttys012", model.TerminalTmux
	handedOver.Pane = node.Pane{Key: "pid:12:12", PID: 12, SessionID: "00000000-0000-4000-8000-000000000012", RunID: "r-00000000000c", Attached: true, AttachedIn: model.PlaceTab}
	// A hosted agent in its own tmux, which a board shows in place of itself.
	hosted := testRun("pid:5:5", model.ActivityRunning, "")
	hosted.Terminal, hosted.RunID, hosted.Attached, hosted.AttachedIn = model.TerminalTmux, "r-0123456789ab", true, model.PlaceBoard
	hosted.Version = "2.1.300"
	// Two more hosted agents at their prompts, which take replies; a terminal
	// shows the second.
	replied, refusing := testRun("pid:8:8", model.ActivityNeedsYou, model.BecauseTurnDone), testRun("pid:10:10", model.ActivityNeedsYou, model.BecauseTurnDone)
	replied.Terminal, replied.RunID, replied.Version = model.TerminalTmux, "r-000000000008", "2.1.299"
	refusing.Terminal, refusing.RunID, refusing.Attached, refusing.AttachedIn = model.TerminalTmux, "r-00000000000a", true, model.PlaceSplit
	refusing.Version = "2.1.300"
	// And one at its prompt that you drop, which ends its Claude.
	dropped := testRun("pid:14:14", model.ActivityNeedsYou, model.BecauseTurnDone)
	dropped.Terminal, dropped.RunID = model.TerminalTmux, "r-00000000000e"
	// An OpenCode session its TUI shows (the second of its two tabs), observed
	// beside Claude's, of a harness whose plugin reports its servers and TUIs.
	openCode := testRun("opencode:ses_fake0001", model.ActivityNeedsYou, model.BecauseApproval)
	openCode.Harness, openCode.PID, openCode.Version = "opencode", 0, "2.1.0"
	openCode.Pane = node.Pane{Key: "pid:901:901", PID: 901, StartedAt: testNow.Add(-time.Hour)}
	openCode.Tab = &model.Tab{N: 2, Of: 2}
	openCode.Conversation.SessionID = "ses_fake0001"
	openCode.Conversation.Spent = &model.Spent{Input: 1200, Output: 340, Reasoning: 50, CacheRead: 300, CacheWrite: 10, CostUSD: 0.42}
	withOpenCode := func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) {
			so.Harnesses = append(slices.Clone(testHarnesses), node.HarnessInfo{ID: "opencode", Name: "OpenCode", Capabilities: []string{"hooks", "versions"}},
				node.HarnessInfo{ID: "metered", Name: "Metered", Capabilities: []string{"usage"}},
				node.HarnessInfo{ID: "codex", Name: "Codex", Capabilities: []string{"hooks", "transcripts", "versions", "tokens", "served", "hosts_alone"}})
		})
	}
	f := newFixture(t, withOpenCode, waiting, testRun("pid:2:2", model.ActivityRunning, ""), asking, testRun("pid:4:4", model.ActivityEnded, ""), job, handedOver, hosted, replied, refusing, dropped, openCode)
	f.node.mu.Lock()
	f.node.processes = map[string]model.Process{"pid:3:3": {
		PID: 100, StartedAt: testNow.Add(-time.Hour), Processes: 4, Under: []model.ProcessCount{{Name: "zsh", Count: 2}, {Name: "curio-mcp", Count: 1}},
		Unreadable: 1, CPUPercent: 12.5, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 412 << 20, ReadAt: testNow,
	}, "opencode:ses_fake0001": {
		PID: 901, StartedAt: testNow.Add(-time.Hour), Processes: 1, CPUPercent: 2, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 180 << 20, ReadAt: testNow, Shows: 2,
		Server: &model.Process{PID: 900, StartedAt: testNow.Add(-5 * time.Hour), Processes: 3, Under: []model.ProcessCount{{Name: "zsh", Count: 2}},
			Unreadable: 1, CPUPercent: 30, CPUSince: testNow.Add(-2 * time.Second), MemoryBytes: 600 << 20, ReadAt: testNow},
	}}
	f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) {
		c.Path, c.Version = "/opt/test/claude", "2.1.301"
		c.Hooks = model.Hooks{Installed: true, LastEventAt: testNow, Events: 3, FromSpool: 1}
		c.Usage = model.UsageSource{
			File: "/Users/test/.claude.json", Cache: model.UsageCached, FetchedAt: testNow, Error: "not JSON: unexpected end of JSON input",
			RefreshedAt: testNow, RefreshError: "claude -p /usage exited with status 1",
		}
	})
	f.node.snap.Health.Harnesses = append(f.node.snap.Health.Harnesses, node.HarnessHealth{
		Harness: "opencode", LastAttempt: testNow, LastSuccess: testNow, Path: "/opt/homebrew/bin/opencode", Version: "2.1.0", ServerVersion: "2.0.32",
		Hooks: model.Hooks{Waiting: "turn attn's plugin on in OpenCode", Unsure: "OpenCode didn't say", LastEventAt: testNow, Events: 4, Unmatched: model.UnmatchedHooks{NoProcess: 1}, Reporting: &model.Reporting{Servers: 1, TUIs: 2}},
	})
	f.node.snap.Usage = []model.AccountUsage{claudeUsage(61.4), model.AccountUsage{
		Harness: "metered", ConfigDir: "/Users/test/.metered", Host: "box",
		Limits: []model.UsageLimit{
			{ID: "main", Name: "Main models", ReportedAt: testNow, Windows: []model.LimitWindow{{Slot: "primary", UsedPercent: new(104.5)}, {Slot: "secondary", Minutes: 43200}}},
			{ID: "extra"},
		},
	}.At(testNow)}
	f.node.mu.Unlock()
	f.srv.Sync()

	var exchanges []exchange
	record := func(method, path string) {
		rec := f.do(t, method, path, nil)
		exchanges = append(exchanges, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	recordRec := func(method, path string, rec *httptest.ResponseRecorder) {
		exchanges = append(exchanges, exchange{method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})
	}
	const actPath = "/v1/agents/{id}/actions/park"
	until := testNow.Add(time.Hour).Format(time.RFC3339)
	recordRec(http.MethodPost, actPath, f.post(t, "pid:1:1", "wait", "k-1", `{"on":"time","until":"`+until+`"}`))
	recordRec(http.MethodPost, actPath, f.post(t, "pid:2:2", "wait", "k-2", `{"on":"review","note":"from infra"}`))
	recordRec(http.MethodPost, actPath, f.post(t, "pid:2:2", "park", "", ""))      // 400: no key
	recordRec(http.MethodPost, actPath, f.post(t, "pid:9:9", "park", "k-3", ""))   // 404
	recordRec(http.MethodPost, actPath, f.post(t, "pid:2:2", "done", "k-1", ""))   // 422
	recordRec(http.MethodPost, actPath, f.post(t, "pid:4:4", "resume", "k-7", "")) // 409: its process ended
	recordRec(http.MethodPost, actPath, f.post(t, "pid:3:3", "edit", "k-4", `{"title":"mine","goal":"ship it","done_when":"CI green"}`))
	recordRec(http.MethodPost, actPath, f.post(t, "pid:1:1", "done", "k-6", ""))
	// Done and drop of hosted agents: one at its prompt, its Claude ended, then
	// refused when told to leave it running; one working, refused; one of
	// yours told to end, refused.
	recordRec(http.MethodPost, actPath, f.post(t, "pid:14:14", "drop", "k-8", ""))
	recordRec(http.MethodPost, actPath, f.post(t, "pid:14:14", "done", "k-11", `{"process":"keep"}`)) // 409: attn ends it already
	recordRec(http.MethodPost, actPath, f.post(t, "pid:5:5", "done", "k-9", ""))                      // 409: it is working
	recordRec(http.MethodPost, actPath, f.post(t, "pid:2:2", "done", "k-10", `{"process":"end"}`))    // 409: attn didn't start it
	// Runs started: one Claude lists, with its agent; one not yet listed; one
	// refused, one that exited, one with no runtime.
	dir, err := json.Marshal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runBody := `{"dir":` + string(dir) + `,"args":["--model","opus"],"env":["HOME=/Users/test"]}`
	starting := func(started node.Started, err error) {
		f.node.mu.Lock()
		f.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return started, err }
		f.node.mu.Unlock()
	}
	keyed := http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {"k-run-1"}}
	starting(node.Started{ID: "r-0123456789ab", Key: "pid:5:5"}, nil)
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, runBody))
	starting(node.Started{ID: "r-0123456789ab"}, nil)
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, runBody))
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", http.Header{"Content-Type": {"application/json"}}, runBody)) // 400: no key
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, `{"dir":"relative"}`))                                // 400
	starting(node.Started{}, node.ErrExited)
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, runBody)) // 422
	starting(node.Started{}, fmt.Errorf("%w: tmux isn't installed", node.ErrCantStart))
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, runBody)) // 503
	// OpenCode, whose TUI replaces its older running server.
	f.node.mu.Lock()
	f.node.harnesses = openCodeHarnesses()
	f.node.mu.Unlock()
	starting(node.Started{ID: "r-0123456789ac"}, nil)
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {"k-run-oc"}},
		`{"harness":"opencode","dir":`+string(dir)+`}`))
	f.node.mu.Lock()
	f.node.harnesses = nil
	f.node.mu.Unlock()
	// Replies: a command sent, its operation, a retry, one whose typing a
	// terminal refused (failed), and the refusals.
	const replyPath = "/v1/agents/{id}/replies"
	f.node.mu.Lock()
	f.node.send = func(_ context.Context, run string, _ node.Reply) error {
		if run == "r-00000000000a" {
			return fmt.Errorf("%w: run r-00000000000a", node.ErrAttached)
		}
		return nil
	}
	f.node.mu.Unlock()
	command, err := json.Marshal(model.ReplyRequest{Text: "/compact", Turn: f.turn(t, "pid:8:8"), Command: true})
	if err != nil {
		t.Fatal(err)
	}
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:8:8", "k-reply-1", string(command)))
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:8:8", "k-reply-1", string(command))) // 200: a retry
	record(http.MethodGet, "/v1/operations/"+operationID(t, "k-reply-1"))
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:10:10", "k-reply-2", replyBody("yes", f.turn(t, "pid:10:10"))))
	record(http.MethodGet, "/v1/operations/"+operationID(t, "k-reply-2")+"?wait=1")
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:8:8", "k-reply-3", replyBody("and this", f.turn(t, "pid:8:8")))) // 409: one on its way
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:10:10", "k-reply-4", replyBody("yes", "t-000000000000")))        // 409: moved on
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:8:8", "", replyBody("yes", "")))                                 // 400
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:9:9", "k-reply-5", replyBody("yes", "")))                        // 404
	recordRec(http.MethodPost, replyPath, f.replyTo(t, "pid:8:8", "k-reply-1", replyBody("no", "")))                         // 422
	record(http.MethodGet, "/v1/operations/o-ffffffffffff")                                                                  // 404
	record(http.MethodGet, "/v1/operations/o-ffffffffffff?wait=99")                                                          // 400
	// The keys: a rebinding, a refused one, then a file with more problems than
	// are served.
	jsonBody := http.Header{"Content-Type": {"application/json"}}
	jsonBodyOnly := jsonBody
	recordRec(http.MethodPatch, "/v1/keys", f.send(t, http.MethodPatch, "/v1/keys", jsonBody, `{"set":{"archived":["A"]}}`))
	recordRec(http.MethodPatch, "/v1/keys", f.send(t, http.MethodPatch, "/v1/keys", jsonBody, `{"theme":"dark","mouse":"on"}`))
	recordRec(http.MethodPatch, "/v1/keys", f.send(t, http.MethodPatch, "/v1/keys", jsonBody, `{"theme":"black"}`))         // 400
	recordRec(http.MethodPatch, "/v1/keys", f.send(t, http.MethodPatch, "/v1/keys", jsonBody, `{"set":{"archive":["A"]}}`)) // 400
	record(http.MethodGet, "/v1/keys")
	if err := os.WriteFile(f.config, []byte("keys:\n  park: X\n"+strings.Repeat("  nope: x\n", 30)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.opts.Keys.(*config.Keys).Reload()
	record(http.MethodGet, "/v1/keys")
	recordRec(http.MethodPatch, "/v1/keys", f.send(t, http.MethodPatch, "/v1/keys", jsonBody, `{"reset":["park"]}`)) // 409
	// Restarts onto the installed Claude: one taken, waiting for the reply on
	// its way; a retry; its operation and agent; refusals (already open, one of
	// yours, no key, a malformed body, no such agent, a reused key); cancelled,
	// then again; then every agent behind, and again with none left.
	restartPath, restartsPath := "/v1/agents/{id}/restart", "/v1/restarts"
	restartOf := func(run string) string { return "/v1/agents/" + state.AgentID("local", run) + "/restart" }
	restartKeyed := func(key string) http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {key}}
	}
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), restartKeyed("k-restart-1"), ""))
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), restartKeyed("k-restart-1"), "")) // 200: a retry
	record(http.MethodGet, "/v1/operations/"+operationID(t, "k-restart-1"))
	record(http.MethodGet, "/v1/agents/"+state.AgentID("local", "pid:8:8"))
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), restartKeyed("k-restart-2"), `{"no_save":true}`)) // 409: open
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:2:2"), restartKeyed("k-restart-3"), ""))                 // 409: yours
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), jsonBodyOnly, ""))                                // 400: no key
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), restartKeyed("k-restart-4"), `{"no_save":"x"}`))  // 400
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, "/v1/agents/a-ffffffffffff/restart", restartKeyed("k-restart-5"), ""))  // 404
	recordRec(http.MethodPost, restartPath, f.send(t, http.MethodPost, restartOf("pid:8:8"), restartKeyed("k-restart-1"), `{"no_save":true}`)) // 422
	recordRec(http.MethodDelete, restartPath, f.send(t, http.MethodDelete, restartOf("pid:8:8"), nil, ""))
	recordRec(http.MethodDelete, restartPath, f.send(t, http.MethodDelete, restartOf("pid:8:8"), nil, ""))                // 409: none open
	recordRec(http.MethodDelete, restartPath, f.send(t, http.MethodDelete, "/v1/agents/a-ffffffffffff/restart", nil, "")) // 404
	recordRec(http.MethodPost, restartsPath, f.send(t, http.MethodPost, restartsPath, restartKeyed("k-restarts-1"), ""))  //
	recordRec(http.MethodPost, restartsPath, f.send(t, http.MethodPost, restartsPath, restartKeyed("k-restarts-2"), ""))  // 409: none left
	recordRec(http.MethodPost, restartsPath, f.send(t, http.MethodPost, restartsPath, jsonBodyOnly, `{"no_save":true}`))  // 400: no key
	// Moves into attn's tmux, on a node that starts runs: a preview, and one
	// whose Claude's environment can't be read; one taken, a retry, its
	// operation and agent; refusals (hosted by attn, no key, no such agent, a
	// reused key); a refused preview of a hosted agent; cancelled, then again
	// with none open; one whose Claude outlived attn's wait, its agent, and its
	// cancellation.
	mine := testRun("pid:16:16", model.ActivityRunning, "")
	mine.Terminal, mine.TTY, mine.Args, mine.ArgsRead = model.TerminalITerm2, "/dev/ttys016", []string{"--model", "opus"}, true
	mine.Conversation.SessionID = "00000000-0000-4000-8000-000000000016"
	theirs := testRun("pid:17:17", model.ActivityNeedsYou, model.BecauseTurnDone)
	theirs.Terminal, theirs.RunID = model.TerminalTmux, "r-000000000017"
	theirs.Conversation.SessionID = "00000000-0000-4000-8000-000000000017"
	mf := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
	}, mine, theirs)
	mf.node.mu.Lock()
	mf.node.leftBehind = []string{"AWS_PROFILE", "VIRTUAL_ENV"}
	mf.node.mu.Unlock()
	movePath := "/v1/agents/{id}/move"
	moveOf := func(run string) string { return "/v1/agents/" + state.AgentID("local", run) + "/move" }
	moveKeyed := func(key string) http.Header { return http.Header{"Idempotency-Key": {key}} }
	recordRec(http.MethodGet, movePath, mf.do(t, http.MethodGet, moveOf("pid:16:16"), nil))
	mf.node.mu.Lock()
	mf.node.leftBehindErr = node.ErrNoEnv
	mf.node.mu.Unlock()
	recordRec(http.MethodGet, movePath, mf.do(t, http.MethodGet, moveOf("pid:16:16"), nil)) // 200: unknown
	mf.node.mu.Lock()
	mf.node.leftBehindErr = nil
	mf.node.mu.Unlock()
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, moveOf("pid:16:16"), moveKeyed("k-move-1"), ""))
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, moveOf("pid:16:16"), moveKeyed("k-move-1"), "")) // 200: a retry
	recordRec(http.MethodGet, "/v1/operations/{id}", mf.do(t, http.MethodGet, "/v1/operations/"+operationID(t, "k-move-1"), nil))
	recordRec(http.MethodGet, "/v1/agents/{id}", mf.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "pid:16:16"), nil))
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, moveOf("pid:17:17"), moveKeyed("k-move-2"), ""))              // 409: attn hosts it
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, moveOf("pid:16:16"), nil, ""))                                // 400: no key
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, "/v1/agents/a-ffffffffffff/move", moveKeyed("k-move-3"), "")) // 404
	recordRec(http.MethodPost, movePath, mf.send(t, http.MethodPost, moveOf("pid:17:17"), moveKeyed("k-move-1"), ""))              // 422
	recordRec(http.MethodGet, movePath, mf.do(t, http.MethodGet, moveOf("pid:17:17"), nil))                                        // 409
	recordRec(http.MethodGet, movePath, mf.do(t, http.MethodGet, "/v1/agents/a-ffffffffffff/move", nil))                           // 404
	recordRec(http.MethodDelete, movePath, mf.do(t, http.MethodDelete, moveOf("pid:16:16"), nil))
	recordRec(http.MethodDelete, movePath, mf.do(t, http.MethodDelete, moveOf("pid:16:16"), nil))              // 409: none open
	recordRec(http.MethodDelete, movePath, mf.do(t, http.MethodDelete, "/v1/agents/a-ffffffffffff/move", nil)) // 404
	stuck := testRun("pid:18:18", model.ActivityNeedsYou, model.BecauseTurnDone)
	stuck.Cwd, stuck.Terminal, stuck.TTY, stuck.Args, stuck.ArgsRead = t.TempDir(), model.TerminalITerm2, "/dev/ttys018", []string{}, true
	stuck.Conversation.SessionID = "00000000-0000-4000-8000-000000000018"
	mf.node.set(stuck)
	mf.srv.Sync()
	mf.node.mu.Lock()
	mf.node.transcripts = present{}
	mf.node.end = func(context.Context) error { return node.ErrNotExited }
	mf.node.mu.Unlock()
	if rec := mf.send(t, http.MethodPost, moveOf("pid:18:18"), moveKeyed("k-move-4"), ""); rec.Code != http.StatusCreated {
		t.Fatalf("a move of one at its safe point: %d %s", rec.Code, rec.Body)
	}
	mf.takeMoveSteps(t.Context())
	recordRec(http.MethodGet, "/v1/agents/{id}", mf.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "pid:18:18"), nil)) // its move not_exited
	recordRec(http.MethodDelete, movePath, mf.do(t, http.MethodDelete, moveOf("pid:18:18"), nil))                                  // 200: outlived, called off
	asked := "/v1/agents/" + state.AgentID("local", "pid:3:3")
	for _, path := range []string{"/v1/healthz", "/v1/status", "/v1/views/board", "/v1/views/board?search=mine", "/v1/views/archived?search=title", "/v1/agents", "/v1/actions", "/v1/usage",
		asked, asked + "/process", "/v1/agents/a-ffffffffffff", "/v1/agents/a-ffffffffffff/process",
		"/v1/agents/" + state.AgentID("local", "pid:2:2") + "/process", "/v1/agents/" + state.AgentID("local", "opencode:ses_fake0001") + "/process"} {
		record(http.MethodGet, path)
	}
	// The board above asked for a star, its agents past five; then it is asked.
	record(http.MethodPost, "/v1/asks/star")
	record(http.MethodPost, "/v1/usage/refresh")
	// The agent view's tabs: a transcript's end, what came after it, a
	// conversation without one; its conversations once a /clear began a second;
	// a page of its events with more left.
	f.node.mu.Lock()
	f.node.transcripts, f.node.works = specTranscripts{}, specWork{}
	f.node.mu.Unlock()
	for _, path := range []string{asked + "/transcript", asked + "/transcript?after=c.2&wait=1&limit=50", asked + "/transcript?after=c.3&wait=1",
		"/v1/agents/" + state.AgentID("local", "pid:1:1") + "/transcript", asked + "/transcript?session=00000000-0000-4000-8000-000000000003",
		asked + "/transcript?before=c.1&after=c.2", "/v1/agents/a-ffffffffffff/transcript", asked + "/transcript?after=bad", asked + "/transcript?after=busy&wait=1",
		asked + "/transcript?after=locked&wait=1",
		asked + "/transcript?item=bsh000001", asked + "/transcript?item=7c0ffee1", asked + "/transcript?item=../x",
		asked + "/transcript?item=bsh000001&session=00000000-0000-4000-8000-000000000003",
		asked + "/transcript/matches?q=parser", asked + "/transcript/matches?q=parser&item=bsh000001", asked + "/transcript/matches?q=parser&after=c.2",
		asked + "/transcript/matches?q=.", asked + "/transcript/matches?q=parser&after=older", asked + "/transcript/matches?q=parser&after=busy",
		"/v1/agents/a-ffffffffffff/transcript/matches?q=parser", "/v1/agents/" + state.AgentID("local", "pid:1:1") + "/transcript/matches?q=parser",
		asked + "/work", "/v1/agents/a-ffffffffffff/work"} {
		record(http.MethodGet, path)
	}
	// The card: as the edit above wrote it; written at version 1 once you
	// looked; the fields the chief wrote since then marked changed, and read
	// again since a version; refusals (stale, no version, a malformed body, a
	// bad link, no such agent). The facts since you looked, and those of a
	// conversation without a transcript. Changes after an event and since a
	// time, a page of one.
	card := asked + "/card"
	record(http.MethodGet, card)
	f.post(t, "pid:3:3", "seen", "k-seen-card", "")
	yours := `{"title":"mine too","stands":"tests pass","next_step":"open the PR"}`
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, card, http.Header{"Content-Type": {"application/json"}, "If-Match": {`"1"`}}, yours))
	chiefs := model.CardPatch{Needs: new("a review"), Decisions: &[]string{"a mutex, not a queue"}, Links: &[]model.Link{{URL: "https://github.com/o/r/pull/12", Label: "the PR"}},
		Health: &model.HealthLine{Verdict: model.VerdictWatch, Why: "the tests run slower each time"}}
	if _, err := f.srv.opts.State.WriteCard(state.AgentID("local", "pid:3:3"), model.AuthorChief, 2, chiefs, testNow); err != nil {
		t.Fatal(err)
	}
	record(http.MethodGet, card)
	record(http.MethodGet, card+"?since=0")
	// The chief writing a field you wrote, as the route answers the state's
	// refusal: the API writes as you, so no request can reach it.
	if _, err := f.srv.opts.State.WriteCard(state.AgentID("local", "pid:3:3"), model.AuthorChief, 3, model.CardPatch{Stands: new("its own words")}, testNow); !errors.Is(err, state.ErrYours) {
		t.Fatalf("the chief's write of where it stands, which you wrote: %v", err)
	} else {
		recordRec(http.MethodPatch, card, f.refused(card, err)) // 409
	}
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, card, jsonBody, `{"version":0,"goal":"again"}`))                             // 412
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, card, jsonBody, `{"goal":"again"}`))                                         // 428
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, card, jsonBody, `{"version":1,"progress":"half"}`))                          // 400
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, card, jsonBody, `{"version":1,"links":[{"url":"file:///etc/passwd"}]}`))     // 400
	recordRec(http.MethodPatch, card, f.send(t, http.MethodPatch, "/v1/agents/a-ffffffffffff/card", jsonBody, `{"version":0,"goal":"again"}`)) // 404
	record(http.MethodGet, card+"?since=x")                                                                                                    // 400
	record(http.MethodGet, "/v1/agents/a-ffffffffffff/card")                                                                                   // 404
	f.node.mu.Lock()
	f.node.facts = specFacts{}
	f.node.mu.Unlock()
	for _, path := range []string{asked + "/facts", asked + "/facts?since=" + testNow.Format(time.RFC3339), "/v1/agents/" + state.AgentID("local", "pid:1:1") + "/facts",
		asked + "/facts?since=yesterday", "/v1/agents/a-ffffffffffff/facts",
		"/v1/changes?after=1", "/v1/changes?since=" + testNow.Add(-time.Hour).Format(time.RFC3339) + "&limit=1", "/v1/changes", "/v1/changes?after=-1"} {
		record(http.MethodGet, path)
	}
	cleared := asking
	cleared.Conversation.SessionID = "00000000-0000-4000-8000-000000000033"
	f.node.set(waiting, testRun("pid:2:2", model.ActivityRunning, ""), cleared, testRun("pid:4:4", model.ActivityEnded, ""))
	f.srv.Sync()
	for _, path := range []string{asked + "/conversations", "/v1/agents/a-ffffffffffff/conversations", asked + "/events?limit=1", asked + "/events?before=0", "/v1/agents/a-ffffffffffff/events"} {
		record(http.MethodGet, path)
	}
	hook := `{"v":1,"id":"e1","at":"2026-10-02T12:00:00Z","event":"Stop","session_id":"s1","ancestry":["pid:1:1"],"background":1}`
	recordRec(http.MethodPost, "/v1/hooks", f.send(t, http.MethodPost, "/v1/hooks", nil, hook))
	recordRec(http.MethodPost, "/v1/hooks", f.send(t, http.MethodPost, "/v1/hooks", nil, `{"v":2}`)) // 400
	record(http.MethodGet, "/v1/views/inbox")                                                        // 404
	record(http.MethodPost, "/v1/agents")                                                            // 405, the default response
	record(http.MethodGet, "/v1/watch?since=nope")                                                   // 400

	// A failing poll adds last_error; an attn mcp of another build, acting for
	// someone, adds clients (the chief's is listed only while a desk runs, see
	// TestChiefsOlderMCPListed).
	f.node.mu.Lock()
	f.node.snap.Health = withClaude(f.node.snap.Health, func(c *node.HarnessHealth) { c.ConsecutiveFailures, c.FailingSince, c.LastError = 1, testNow, "boom" })
	f.node.mu.Unlock()
	f.srv.Sync()
	f.do(t, http.MethodGet, "/v1/views/board", http.Header{"User-Agent": {"attn-mcp/v0"}, "X-Attn-Actor": {"helper"}, model.BuildHeader: {v2.Header()}})
	record(http.MethodGet, "/v1/status")

	// A store in trouble: writes failing, and the last daily backup too.
	db := &failingStore{Store: sqlitetest.Open(t), info: &store.Info{
		SizeBytes: 4096, LastBackup: testNow.Add(-25 * time.Hour), BackupError: "back up attn.db: disk I/O error",
	}}
	troubled := newFixture(t, func(o *Options) { o.State = newTestState(t, db) }, testRun("pid:1:1", model.ActivityRunning, ""))
	diskFull := errors.New("database or disk is full")
	db.failing.Store(&diskFull)
	troubled.post(t, "pid:1:1", "park", "k-5", "")
	troubled.srv.opts.State.NoteUpgrade("attn.db is newer than it")
	rec := troubled.do(t, http.MethodGet, "/v1/status", nil)
	exchanges = append(exchanges, exchange{http.MethodGet, "/v1/status", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})

	// Resumes of hosted agents whose processes ended: one started, answered with
	// the agent and followed as an operation; one whose folder is gone, refused,
	// its operation saying why; one whose conversation never began, started
	// afresh.
	resumed, gone := testRun("pid:11:11", model.ActivityNeedsYou, model.BecauseTurnDone), testRun("pid:12:12", model.ActivityNeedsYou, model.BecauseTurnDone)
	resumed.Cwd, gone.Cwd = t.TempDir(), filepath.Join(t.TempDir(), "gone")
	unbegun := testRun("pid:14:14", model.ActivityNeedsYou, model.BecauseTurnDone)
	unbegun.Cwd, unbegun.Conversation = t.TempDir(), node.Conversation{SessionID: "00000000-0000-4000-8000-000000000014"}
	hosting := newFixture(t, func(o *Options) {
		o.State = newTestState(t, sqlitetest.Open(t), func(so *state.Options) { so.Hosts = true })
		o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
	}, resumed, gone, unbegun)
	hosting.node.transcripts = absentFor{unbegun.Conversation.SessionID}
	hosting.node.set()
	hosting.srv.Sync()
	hosting.node.start = func(_ context.Context, spec node.RunSpec) (node.Started, error) {
		back := testRun("pid:13:13", model.ActivityNeedsYou, model.BecauseTurnDone)
		back.Cwd, back.Terminal, back.RunID = spec.Dir, model.TerminalTmux, spec.ID
		if spec.Begin != "" {
			back.Conversation = node.Conversation{SessionID: spec.Begin}
		}
		hosting.node.mu.Lock()
		hosting.node.snap.Runs = []node.Run{back}
		hosting.node.mu.Unlock()
		return node.Started{ID: spec.ID, Key: "pid:13:13"}, nil
	}
	for _, resume := range []struct{ run, key string }{{"pid:11:11", "k-resume-1"}, {"pid:12:12", "k-resume-2"}, {"pid:14:14", "k-resume-3"}} { // the second: 409, its folder is gone
		recordRec(http.MethodPost, actPath, hosting.post(t, resume.run, "resume", resume.key, ""))
		path := "/v1/operations/" + operationID(t, resume.key)
		recordRec(http.MethodGet, path, hosting.do(t, http.MethodGet, path, nil))
	}

	// An agent of a harness the daemon doesn't run, as in an attn.db a later
	// attn wrote: node reads of it are refused, as is a run asked of that
	// harness.
	elsewhere, foreign := foreignFixture(t)
	of := "/v1/agents/" + foreign
	for _, path := range []string{of + "/transcript", of + "/work", of + "/facts"} {
		recordRec(http.MethodGet, path, elsewhere.do(t, http.MethodGet, path, nil))
	}
	recordRec(http.MethodPost, "/v1/runs", f.send(t, http.MethodPost, "/v1/runs", keyed, `{"harness":"opencode","dir":`+string(dir)+`}`)) // 409

	// The chief's desk: started, then running, and a request without a key;
	// still running with chief: off; one that exited as it started, one where
	// attn can't start runs; a daemon hosting none.
	cf := newChiefFixture(t)
	chiefKeyed := func(key string) http.Header {
		return http.Header{"Content-Type": {"application/json"}, "Idempotency-Key": {key}}
	}
	recordRec(http.MethodPost, "/v1/chief", cf.send(t, http.MethodPost, "/v1/chief", chiefKeyed("k-chief-1"), `{"env":["HOME=/Users/test"]}`))
	recordRec(http.MethodPost, "/v1/chief", cf.send(t, http.MethodPost, "/v1/chief", chiefKeyed("k-chief-2"), "")) // 200
	recordRec(http.MethodPost, "/v1/chief", cf.send(t, http.MethodPost, "/v1/chief", jsonBody, ""))                // 400
	cf.setting(model.ChiefSetting{Off: true})
	recordRec(http.MethodGet, "/v1/chief", cf.do(t, http.MethodGet, "/v1/chief", nil))
	for _, fails := range []error{node.ErrExited, fmt.Errorf("%w: tmux isn't installed", node.ErrCantStart)} { // 422, 503
		failing := newChiefFixture(t)
		failing.node.start = func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, fails }
		recordRec(http.MethodPost, "/v1/chief", failing.send(t, http.MethodPost, "/v1/chief", chiefKeyed("k-chief-4"), ""))
	}
	recordRec(http.MethodGet, "/v1/chief", f.do(t, http.MethodGet, "/v1/chief", nil))                             // 404
	recordRec(http.MethodPost, "/v1/chief", f.send(t, http.MethodPost, "/v1/chief", chiefKeyed("k-chief-5"), "")) // 404

	// The desk's lifecycle: a reload onto a newer Claude waiting for its turn to
	// end, with its context; a new desk asked for while it works (202), the
	// reload cancelled for it, and the last reload.
	lf, _ := deskFixture(t)
	lf.node.mu.Lock()
	lf.node.snap.Health = withClaude(lf.node.snap.Health, func(c *node.HarnessHealth) { c.Version = "2.1.305" })
	for i := range lf.node.snap.Runs {
		r := &lf.node.snap.Runs[i]
		r.Activity, r.Because, r.Conversation.Context = model.ActivityRunning, "", node.Context{Tokens: 50_000, Window: 200_000}
	}
	lf.node.mu.Unlock()
	lf.startedBeforeRelay(t)
	lf.rebuilt(v2)
	lf.srv.keepDesk(t.Context())
	recordRec(http.MethodGet, "/v1/chief", lf.do(t, http.MethodGet, "/v1/chief", nil))
	recordRec(http.MethodPost, "/v1/chief", lf.send(t, http.MethodPost, "/v1/chief", chiefKeyed("k-desk-new"), `{"new":true}`)) // 202
	// Its turn ends and the new desk's Claude exits as it starts: the running
	// one runs on, the lifecycle saying why.
	lf.setStart(func(context.Context, node.RunSpec) (node.Started, error) { return node.Started{}, node.ErrExited })
	lf.node.mu.Lock()
	for i := range lf.node.snap.Runs {
		lf.node.snap.Runs[i].Activity, lf.node.snap.Runs[i].Because = model.ActivityNeedsYou, model.BecauseTurnDone
	}
	lf.node.mu.Unlock()
	lf.srv.Sync()
	lf.srv.keepDesk(t.Context())
	recordRec(http.MethodGet, "/v1/chief", lf.do(t, http.MethodGet, "/v1/chief", nil))

	// The chief's errands: one run by an agent's opening, which wrote its card
	// and judged the agent stuck; one that failed; one started by a tripwire and
	// still running; a page and the rest; refusals (unknown before, malformed
	// since, limit out of range); none from a daemon hosting no chief. The chief
	// pauses past 80% of the 5h window.
	ef := newChiefFixture(t, testRun("pid:61:61", model.ActivityNeedsYou, model.BecauseTurnDone))
	ef.runErrands(t)
	ef.post(t, "pid:61:61", model.ActionSeen, "k-errand-look", "")
	waitFor(t, func() bool { e := ef.errandsOf(t, "").Errands; return len(e) == 1 && e[0].State == model.ErrandDone })
	errandsAgent := state.AgentID("local", "pid:61:61")
	for _, e := range []model.Errand{
		{ID: "e-0000000000f1", Agent: errandsAgent, Why: model.ErrandAfterTurn, Model: "sonnet", State: model.ErrandFailed, Turns: 3,
			Detail: "its turns ran out before it answered", StartedAt: testNow.Add(-time.Hour), EndedAt: testNow.Add(-time.Hour + time.Minute)},
		{ID: "e-0000000000f2", Agent: errandsAgent, Why: model.ErrandTripwire, Tripwire: model.TripRepeatedFailure, Model: "sonnet",
			State: model.ErrandRunning, StartedAt: testNow.Add(-2 * time.Hour)},
	} {
		if err := ef.srv.opts.State.RecordErrand(e, testNow); err != nil {
			t.Fatal(err)
		}
	}
	errands := "/v1/chief/errands"
	for _, path := range []string{errands, errands + "?limit=1", errands + "?limit=1&before=e-0000000000f1",
		errands + "?since=" + testNow.Add(-90*time.Minute).Format(time.RFC3339),
		errands + "?before=e-ffffffffffff", errands + "?since=yesterday", errands + "?limit=0"} {
		recordRec(http.MethodGet, errands, ef.do(t, http.MethodGet, path, nil))
	}
	recordRec(http.MethodGet, errands, f.do(t, http.MethodGet, errands, nil)) // 404
	ef.node.mu.Lock()
	ef.node.snap.Usage = []model.AccountUsage{claudeUsage(83)}
	ef.node.mu.Unlock()
	ef.srv.Sync()
	waitFor(t, func() bool { return ef.chiefNowOf(t).Paused != "" })
	recordRec(http.MethodGet, "/v1/chief", ef.do(t, http.MethodGet, "/v1/chief", nil))
	recordRec(http.MethodGet, errands, ef.do(t, http.MethodGet, errands, nil))
	ef.setting(model.ChiefSetting{Off: true})
	ef.srv.Notify()
	waitFor(t, func() bool { return ef.errandsOf(t, "").Off != "" })
	recordRec(http.MethodGet, errands, ef.do(t, http.MethodGet, errands, nil))

	// The hosts: just this Mac's node, then a fleet's with one host not
	// answering.
	record(http.MethodGet, "/v1/hosts")
	// attn doctor as the daemon runs it, here none: its finding says so.
	record(http.MethodGet, "/v1/doctor")
	fixes, _, _ := doctorFixture(t, &fakeDoctor{out: `{"findings":[{"verdict":"warn","topic":"hooks","text":"not installed","fix":{"command":"attn install hooks","by":"anyone"}}]}`})
	recordRec(http.MethodGet, "/v1/doctor", fixes.do(t, http.MethodGet, "/v1/doctor", nil))
	fleet := newFixture(t, func(o *Options) { o.Hosts, o.Machines, o.Providers = specHosts{}, specMachines{}, specProviders() })
	recordRec(http.MethodGet, "/v1/hosts", fleet.do(t, http.MethodGet, "/v1/hosts", nil))
	recordRec(http.MethodGet, "/v1/providers", fleet.do(t, http.MethodGet, "/v1/providers", nil))
	// A provider host's machine: its reach while it runs, none while it
	// sleeps, none for an ssh: host, this Mac or no host; a look; a dial of
	// any host; and forget, for a machine missing and one that isn't.
	for _, host := range []string{"sb2", "fx", "sb", "lab", "local", "nosuch"} {
		reach := "/v1/hosts/" + host + "/reach"
		recordRec(http.MethodGet, reach, fleet.do(t, http.MethodGet, reach, nil))
	}
	for _, host := range []string{"sb2", "lab", "local", "ghost", "nosuch"} {
		look := "/v1/hosts/" + host + "/look"
		recordRec(http.MethodPost, look, fleet.do(t, http.MethodPost, look, nil))
	}
	for _, host := range []string{"key", "local", "nosuch"} {
		dial := "/v1/hosts/" + host + "/dial"
		recordRec(http.MethodPost, dial, fleet.do(t, http.MethodPost, dial, nil))
	}
	for _, host := range []string{"gone", "sb", "nosuch"} {
		forget := "/v1/hosts/" + host + "/forget"
		recordRec(http.MethodPost, forget, fleet.do(t, http.MethodPost, forget, nil))
	}
	// A host not answering: a read of its agent is a 503.
	down := withBoxDown(t, onHost("box", "pid:7:7"))
	for _, tab := range []string{"/process", "/transcript"} {
		path := "/v1/agents/" + state.AgentID("box", "box/pid:7:7") + tab
		recordRec(http.MethodGet, path, down.do(t, http.MethodGet, path, nil))
	}
	// Its machine asleep: the agent as it was, marked.
	down.node.mu.Lock()
	down.node.snap.Runs = nil
	down.node.snap.Hosts = []node.Host{{Name: "box", Since: testNow, Why: "box is asleep", Provider: "exe", Machine: model.MachineAsleep, MachineSince: testNow}}
	down.node.mu.Unlock()
	down.srv.Sync()
	recordRec(http.MethodGet, "/v1/agents/{id}", down.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("box", "box/pid:7:7"), nil))

	// An agent that needed you, which attn hasn't been able to tell of for a while.
	lost := testRun("pid:1:1", model.ActivityNeedsYou, model.BecauseApproval)
	unseen := newFixture(t, nil, lost)
	lost.Activity, lost.Because = model.ActivityUnknown, ""
	unseen.node.set(lost)
	unseen.srv.Sync()
	unseen.srv.opts.State.Expire(testNow.Add(model.LostAfter))
	recordRec(http.MethodGet, "/v1/agents/{id}", unseen.do(t, http.MethodGet, "/v1/agents/"+state.AgentID("local", "pid:1:1"), nil))

	// The stats and sql.
	exchanges = append(exchanges, statsExchanges(t)...)
	exchanges = append(exchanges, keptExchanges(t)...)
	exchanges = append(exchanges, searchExchanges(t)...)
	// An agent whose process attn ended, which hasn't exited.
	exchanges = append(exchanges, unexitedExchanges(t)...)
	// The chief's memory, and a shift change.
	exchanges = append(exchanges, memoryExchanges(t)...)
	// The chief's proposals.
	exchanges = append(exchanges, proposalExchanges(t)...)
	// attn mcp's tools, as a relay is served them.
	exchanges = append(exchanges, mcpExchanges(t)...)

	// A watch asked for while the daemon shuts down: 503.
	closing := newFixture(t, nil)
	closing.srv.hub.close()
	rec = closing.do(t, http.MethodGet, "/v1/watch", nil)
	exchanges = append(exchanges, exchange{http.MethodGet, "/v1/watch", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()})

	doc := strictSpec(t)
	seen := map[*openapi3.Schema]map[string]bool{}
	for _, ex := range exchanges {
		schema := responseSchema(t, doc, ex)
		if schema == nil {
			continue
		}
		var v any
		if err := json.Unmarshal([]byte(ex.body), &v); err != nil {
			t.Errorf("%s %s: %v", ex.method, ex.path, err)
			continue
		}
		if err := schema.VisitJSON(v, validationOptions...); err != nil {
			t.Errorf("%s %s (%d) doesn't match its schema: %v\n%s", ex.method, ex.path, ex.status, err, ex.body)
		}
		recordProperties(schema, v, seen)
	}
	for schema, props := range seen {
		for name := range schema.Properties {
			if !props[name] {
				t.Errorf("no response carried %s.%s; exercise it or drop it from the spec", schemaName(schema), name)
			}
		}
	}

	// The watch stream: only its status and content type.
	c := f.serveSocket(t)
	s := openWatch(t, c, "")
	if ct, _, _ := mime.ParseMediaType(s.resp.Header.Get("Content-Type")); ct != "text/event-stream" {
		t.Errorf("watch content type %q", ct)
	}
}

// specHosts is a fleet whose hosts carry every field the spec documents:
// this Mac's node, a host that answered once and doesn't now, with a gap
// in what attn read of its log, an ssh host kept by systemd, its tmux too
// old to start agents, being upgraded, one whose agents run in attn's own
// tmux, and a provider's machine, asleep since the test began, that will be
// stopped by its provider in two hours, and an ssh host that needs you to
// log in.
type specHosts struct{}

func (specHosts) For(string) (node.Node, bool) { return nil, false }

func (specHosts) Hosts() []model.Host {
	return []model.Host{
		{Name: model.HostLocal, Kind: model.HostKindLocal, State: model.HostConnected, Since: testStart,
			Node: &model.HostNode{ID: "local", Machine: "test-mac", OS: "darwin", Arch: "arm64", Version: "test", Commit: "abc1234", Hash: "0123abcd"}},
		{Name: "box", Kind: model.HostKindExec, State: model.HostOffline, Since: testNow, Why: "docker exited (exit status 1): no such container",
			Node: &model.HostNode{ID: "n-0123456789ab", Machine: "box", OS: "linux", Arch: "amd64", Version: "test", Commit: "abc1234", SkewMS: -1200},
			Gap:  &model.HostGap{From: testStart, To: testNow, Records: 37, Why: "the node's log passed its 16 MiB cap with no attn acknowledging it"}},
		{Name: "vm", Kind: model.HostKindSSH, State: model.HostUpgrading, Since: testNow, Why: "upgrading attn there", SSH: "dev@vm.example",
			Node: &model.HostNode{ID: "n-ba9876543210", Machine: "vm", OS: "linux", Arch: "amd64", Version: "old", Commit: "fed4321", Hash: "6abdffedcd664c1b"},
			Kept: &model.HostKept{By: model.KeptBySystemd, Unit: "attn-node.service"},
			Tmux: &model.HostTmux{Version: "3.4", Why: "too old for attn to start agents (3.5 or later)"},
			Harnesses: []model.HostHarness{{ID: "opencode", Name: "OpenCode", Missing: true}, {ID: "third", Name: "Third", HooksWaiting: "approve attn's hooks in third"},
				{ID: "codex", Name: "Codex", HooksUnsure: "Codex lists none of them"}},
			Upgrade: &model.HostUpgrade{To: "test (abc1234)", Step: "pushing the build", Since: testNow, Failed: "the host took no byte for 1m0s"}},
		{Name: "lab", Kind: model.HostKindSSH, State: model.HostConnected, Since: testNow, SSH: "dev@lab.example", Home: "/home/dev",
			Node: &model.HostNode{ID: "n-0123456789cd", Machine: "lab", OS: "linux", Arch: "arm64", Version: "test", Commit: "abc1234", Hash: "0123abcd"},
			Tmux: &model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"},
			Harnesses: []model.HostHarness{{ID: "claude", Name: "Claude Code", Version: "2.1.322", SignedIn: new(true), Method: "claude.ai", Hooks: true},
				{ID: "opencode", Name: "OpenCode", Version: "2.6.7", ServerVersion: "2.6.6", SignedIn: new(true), Accounts: &model.HostAccounts{Count: 1, To: []string{"anthropic"}}}}},
		{Name: "sb", Kind: model.HostKindNone, State: model.HostOffline, Since: testNow, Why: "sb is asleep since 10:42: attn host start sb wakes it",
			Provider: "exe", Machine: "sb1", MachineState: model.MachineAsleep, MachineSince: testStart, LeftS: 7200, Location: "sb1 (lon)",
			MachineKind: "standalone", Ours: true},
		{Name: "sb2", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, Why: "exe isn't answering (exe.dev unreachable); attn doesn't dial sb2 until it does",
			Provider: "exe", Machine: "sb2-3fa9c2", MachineState: model.MachineUnknown, MachineSince: testStart, MachineWhy: "hibernating",
			ProviderFailing: "exe.dev unreachable"},
		{Name: "gone", Kind: model.HostKindNone, State: model.HostOffline, Since: testNow, Why: "exe lists no gone since 10:42: attn host forget gone once it's gone",
			Provider: "exe", Machine: "gone", MachineState: model.MachineMissing, MachineSince: testStart},
		{Name: "key", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, SSH: "dev@key.example", NeedsLogin: true,
			Why: "needs you: ssh can't log in to dev@key.example by itself (dev@key.example: Permission denied (password).): attn host login key asks you"},
		{Name: "keys", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, SSH: "dev@keys.example", NeedsLogin: true, TooManyKeys: true,
			Why: "needs you: ssh offers dev@keys.example more keys than it allows: set IdentitiesOnly yes for it in your ssh config, or attn host login keys --no-keys asks you"},
		{Name: "rebuilt", Kind: model.HostKindSSH, State: model.HostOffline, Since: testNow, SSH: "dev@rebuilt.example", KeyChanged: true,
			Why: "needs you: dev@rebuilt.example's host key has changed since ssh last saw it: attn host key rebuilt shows both, and asks"},
		{Name: "typo", Kind: model.HostKindNone, State: model.HostOffline, Since: testNow,
			Why:      "exe lists no tpyo, typo's machine: check its name in config.yaml, or attn host remove typo --forget once it's gone",
			Provider: "exe", Machine: "tpyo", MachineState: model.MachineUnknown, MachineSince: testStart, MachineUnlisted: true},
	}
}

// specMachines is the provider hosts of specHosts: sb2 runs, reached by
// ssh, and fx by a command; sb is asleep; ghost is of a provider this build lacks; lab and vm
// are ssh: hosts; there is no other.
type specMachines struct{}

func (specMachines) Reach(host string) (provider.Reach, error) {
	switch host {
	case "sb2":
		return provider.Reach{SSH: &provider.SSHReach{Destination: "vm+sb2-3fa9c2@vm.exe.xyz"}}, nil
	case "fx":
		return provider.Reach{Exec: &provider.ExecReach{Dial: []string{"/opt/fx/dial", "fx-1"}}}, nil
	case "sb":
		return provider.Reach{}, &NoReachError{Why: "sb is asleep since 10:42: attn host start sb wakes it"}
	}
	return provider.Reach{}, specMachines{}.Look(host)
}

func (specMachines) Kept() []model.KeptMachine {
	return []model.KeptMachine{
		{Provider: "exe", Machine: "sb3-3fa9c2", Name: "sb3", State: model.MachineAsleep, Location: "sb3-3fa9c2 (lon)", Kind: "standalone"},
		{Provider: "fx", Machine: "odd", State: model.MachineUnknown},
	}
}

// specProviders is exe, with a flag a form offers, and fx, which makes no
// machines.
func specProviders() []*provider.Calls {
	log := slog.New(slog.DiscardHandler)
	return []*provider.Calls{
		provider.NewCalls("exe", exe.New(exe.Options{Log: log}), log),
		provider.NewCalls("fx", &providertest.Fake{About: provider.Info{Name: "fx", Capabilities: []provider.Verb{provider.VerbStop}}}, log),
	}
}

func (specMachines) Look(host string) error {
	switch host {
	case "sb", "sb2", "gone":
		return nil
	case "ghost":
		return &NoReachError{Why: "no provider nosuch in this build"}
	case "lab", "vm", "box":
		return fmt.Errorf("%w: %s is reached as config.yaml's ssh: or exec: says", ErrNotAMachine, host)
	}
	return fmt.Errorf("%w: attn holds no host %s", ErrNoHost, host)
}

// specTranscripts reads transcripts whose records hold every field the spec
// documents: the end, with a page before it; what came after a cursor,
// reset, with an update; nothing new, its records nil as a node may leave
// them; a conversation without a transcript; a foreign cursor; a read
// refused because too many wait, and one its harness held locked.
type specTranscripts struct{}

func (specTranscripts) Read(_ context.Context, q node.TranscriptQuery) (model.Transcript, error) {
	switch {
	case q.After == "bad":
		return model.Transcript{}, node.ErrBadCursor
	case q.After == "busy":
		return model.Transcript{}, node.ErrBusy
	case q.After == "locked":
		return model.Transcript{}, fmt.Errorf("%w: read opencode.db: database is locked", node.ErrLocked)
	case !strings.HasSuffix(q.Cwd, "pid:3:3"):
		return model.Transcript{SessionID: q.SessionID, Missing: true}, nil
	case q.After == "c.3":
		return model.Transcript{SessionID: q.SessionID, End: "c.3"}, nil
	case q.After != "":
		call := model.Record{ID: "10.0", At: testNow, Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "go test ./...",
			Result: &model.ToolResult{Error: true, Lines: 2, Head: []string{"FAIL", "exit 1"}}}}
		huge := model.Record{ID: "20.0", At: testNow, Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Read",
			Result: &model.ToolResult{TooLong: true, Bytes: 3 << 20}}}
		return model.Transcript{SessionID: q.SessionID, Records: []model.Record{huge}, Updates: []model.Record{call}, End: "c.3", Reset: true}, nil
	}
	return model.Transcript{SessionID: q.SessionID, Start: "c.1", End: "c.2", Records: []model.Record{
		{ID: "1.0", At: testNow, Kind: model.RecordPrompt, Text: "fix the parser", Cut: true},
		{ID: "2.0", At: testNow, Kind: model.RecordNotice, Notice: model.NoticeCompacted, Text: "Conversation compacted"},
		{ID: "3.0", At: testNow, Kind: model.RecordTool, Tool: &model.ToolCall{Name: "Bash", Input: "git status", Result: &model.ToolResult{Lines: 1, Head: []string{"clean"}}}},
	}}, nil
}

// Search finds what holds every field the spec documents: a call, its words past
// what it shows; a transcript cut short, the search of it out of time; none; and
// it is refused by a node of an older attn, and by one with too many running.
func (specTranscripts) Search(_ context.Context, q node.SearchQuery) (model.Matches, error) {
	switch {
	case q.After == "older":
		return model.Matches{}, node.ErrOlder
	case q.After == "busy":
		return model.Matches{}, node.ErrBusy
	case !strings.HasSuffix(q.Cwd, "pid:3:3"):
		return model.Matches{SessionID: q.SessionID, Matches: []model.Match{}, Missing: true}, nil
	}
	return model.Matches{SessionID: q.SessionID, End: "c.3", Reset: q.After != "", More: q.After != "", TooLong: 1, Total: 12, InTools: 1, Matches: []model.Match{
		{Record: "1.0"}, {Record: "3.0", Tool: true, Past: &model.Passage{Input: true, Line: 41, Of: 90, Lines: []string{"the parser", "its tests"}}},
	}}, nil
}

// specWork reads background work holding every field the spec documents:
// one piece of each kind (running, ended, of a workflow, a job), with the
// read partial and the transcript missing.
type specWork struct{}

func (specWork) Work(_ context.Context, q node.WorkQuery) (model.Work, error) {
	started := testNow.Add(-time.Hour)
	return model.Work{SessionID: q.SessionID, Partial: true, Missing: true, Items: []model.WorkItem{
		{ID: "7c0ffee1", Kind: model.WorkJob, Label: "Start a background session", Status: model.WorkRunning, StartedAt: started},
		{ID: "bmo000001", Kind: model.WorkMonitor, Label: "Watch the build log", Status: model.WorkRunning, StartedAt: started},
		{ID: "bsh000002", Kind: model.WorkShell, Label: "make build-all", Status: model.WorkFailed, Detail: "exit 2", StartedAt: started, EndedAt: testNow, Readable: true},
		{ID: "bsh000001", Kind: model.WorkShell, Label: "Run the tests", Status: model.WorkRunning, StartedAt: started, Readable: true},
		{ID: "wtk000001", Kind: model.WorkWorkflow, Label: "review-loop", Status: model.WorkRunning, StartedAt: started},
		{ID: "a0b1c2d3e4f500101", Kind: model.WorkWorkflowAgent, Parent: "wtk000001", Type: "build", Label: "implement the fix", Status: model.WorkFinished, Readable: true},
		{ID: "a0b1c2d3e4f500001", Kind: model.WorkSubagent, Type: "Explore", Label: "Survey the parser tests", Status: model.WorkRunning, StartedAt: started, Readable: true},
	}}, nil
}

// specFacts reads facts holding every field the spec documents: your prompt
// and Claude's words, each count with its newest names, from the transcript
// and Claude's pr-link records, the read partial; and a conversation without
// a transcript.
type specFacts struct{}

func (specFacts) Facts(_ context.Context, q node.FactsQuery) (model.Facts, error) {
	if !strings.HasSuffix(q.Cwd, "pid:3:3") {
		return model.Facts{SessionID: q.SessionID, Since: q.Since, Missing: true,
			ToolCalls: model.Fact{From: model.FromTranscript}, Files: model.Fact{From: model.FromTranscript},
			Commits: model.Fact{From: model.FromTranscript}, PRs: &model.Fact{From: model.FromPRLink}}, nil
	}
	return model.Facts{
		SessionID: q.SessionID, Since: q.Since, Partial: true,
		First:     &model.Fact{Text: "look at the parser", At: testNow, From: model.FromTranscript},
		Prompt:    &model.Fact{Text: "fix the parser", At: testNow, From: model.FromTranscript},
		Words:     &model.Fact{Text: "Done…", Cut: true, End: "Shall I push it?", At: testNow, From: model.FromTranscript},
		Recap:     &model.Fact{Text: "The parser fix is done.", At: testNow, From: model.FromRecap},
		ToolCalls: model.Fact{Count: 3, At: testNow, From: model.FromTranscript},
		Files:     model.Fact{Count: 1, Items: []string{"parser.go"}, At: testNow, From: model.FromTranscript},
		Commits:   model.Fact{Count: 1, Items: []string{"fix: the parser"}, At: testNow, From: model.FromTranscript},
		PRs:       &model.Fact{Count: 1, Items: []string{"o/r#12"}, At: testNow, From: model.FromPRLink},
	}, nil
}

// responseSchema finds what the spec documents for ex: its status (or the
// default response) and content type.
func responseSchema(t *testing.T, doc *openapi3.T, ex exchange) *openapi3.Schema {
	t.Helper()
	path, _, _ := strings.Cut(ex.path, "?")
	switch {
	case strings.HasPrefix(path, "/v1/views/"):
		path = "/v1/views/{name}"
	case strings.HasPrefix(path, "/v1/operations/"):
		path = "/v1/operations/{id}"
	case strings.Contains(path, "/actions/"):
		path = "/v1/agents/{id}/actions/{action}"
	case strings.HasPrefix(path, "/v1/agents/") && strings.HasSuffix(path, "/transcript/matches"):
		path = "/v1/agents/{id}/transcript/matches"
	case strings.HasPrefix(path, "/v1/agents/") && strings.Count(path, "/") == 4:
		path = "/v1/agents/{id}/" + path[strings.LastIndexByte(path, '/')+1:]
	case strings.HasPrefix(path, "/v1/agents/"):
		path = "/v1/agents/{id}"
	case strings.HasPrefix(path, "/v1/conversations/"):
		_, tab, _ := strings.Cut(strings.TrimPrefix(path, "/v1/conversations/"), "/")
		path = "/v1/conversations/{session}/" + tab
	case strings.HasPrefix(path, "/v1/proposals/"):
		path = "/v1/proposals/{id}/" + path[strings.LastIndexByte(path, '/')+1:]
	case strings.HasPrefix(path, "/v1/hosts/"):
		path = "/v1/hosts/{name}/" + path[strings.LastIndexByte(path, '/')+1:]
	}
	item := doc.Paths.Find(path)
	if item == nil {
		t.Errorf("%s isn't documented", path)
		return nil
	}
	op := item.GetOperation(ex.method)
	if op == nil {
		// A method the path doesn't have: its 405 is the GET's default.
		op = item.Get
	}
	resp := op.Responses.Status(ex.status)
	if resp == nil {
		resp = op.Responses.Default()
	}
	if resp == nil {
		t.Errorf("%s %s: status %d isn't documented", ex.method, path, ex.status)
		return nil
	}
	if len(resp.Value.Content) == 0 {
		if ex.body != "" {
			t.Errorf("%s %s: %d documents no body, and sent %q", ex.method, path, ex.status, ex.body)
		}
		return nil
	}
	ct, _, _ := mime.ParseMediaType(ex.contentType)
	mt := resp.Value.Content.Get(ct)
	if mt == nil {
		t.Errorf("%s %s: %d with content type %q isn't documented", ex.method, path, ex.status, ct)
		return nil
	}
	return discriminated(t, mt.Schema.Value, ex)
}

// discriminated is the branch of schema's oneOf that ex's body names in its
// discriminator, or schema itself without one: the closed branch is what the
// body must match and whose properties it exercises.
func discriminated(t *testing.T, schema *openapi3.Schema, ex exchange) *openapi3.Schema {
	t.Helper()
	d := schema.Discriminator
	if d == nil {
		return schema
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(ex.body), &body); err != nil {
		t.Errorf("%s %s: %v", ex.method, ex.path, err)
		return nil
	}
	name, _ := body[d.PropertyName].(string)
	ref, ok := d.Mapping[name]
	if !ok {
		t.Errorf("%s %s: %s %q maps to no schema", ex.method, ex.path, d.PropertyName, name)
		return nil
	}
	for _, branch := range schema.OneOf {
		if branch.Ref == ref.Ref {
			return branch.Value
		}
	}
	t.Errorf("%s %s: %q isn't one of the schemas", ex.method, ex.path, ref.Ref)
	return nil
}

// recordProperties notes, for each object schema, which properties a
// response carried.
func recordProperties(schema *openapi3.Schema, v any, seen map[*openapi3.Schema]map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		if len(schema.Properties) == 0 {
			return
		}
		if seen[schema] == nil {
			seen[schema] = map[string]bool{}
		}
		for name, value := range v {
			seen[schema][name] = true
			if p := schema.Properties[name]; p != nil {
				recordProperties(p.Value, value, seen)
			}
		}
	case []any:
		if schema.Items != nil {
			for _, item := range v {
				recordProperties(schema.Items.Value, item, seen)
			}
		}
	}
}

// operationID is the id of the operation asked under key, as the replies'
// answers name it.
func operationID(t *testing.T, key string) string {
	t.Helper()
	sum := sha256.Sum256([]byte("attn/operation/v1\x00" + key))
	return "o-" + hex.EncodeToString(sum[:6])
}

func schemaName(s *openapi3.Schema) string {
	return fmt.Sprintf("{%s}", strings.Join(slices.Sorted(maps.Keys(s.Properties)), ","))
}
