package claude

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/node"
)

func TestContextWindow(t *testing.T) {
	tests := map[string]int64{
		"claude-opus-5-5":                    1_000_000,
		"claude-opus-5":                      1_000_000,
		"claude-opus-4-8":                    1_000_000,
		"claude-opus-4-7":                    1_000_000,
		"us.anthropic.claude-opus-4-7":       1_000_000, // a provider's id
		"claude-sonnet-5-5":                  1_000_000,
		"claude-fable-5-1":                   1_000_000,
		"claude-mythos-preview":              1_000_000,
		"claude-opus-4-6":                    200_000, // 1M only as opus[1m], which the transcript doesn't say
		"claude-opus-4-20250514":             200_000,
		"claude-sonnet-4-5-20250929":         200_000,
		"claude-sonnet-4@20250514":           200_000,
		"claude-haiku-4-5-20251001":          200_000,
		"claude-3-5-haiku-20241022":          200_000,
		"claude-opus-6":                      0, // a model this attn doesn't know
		syntheticModel:                       0,
		"":                                   0,
		"anthropic.claude-fable-5-1-v1:0":    1_000_000,
		"global.anthropic.claude-sonnet-4-6": 200_000,
	}
	for model, want := range tests {
		if got := ContextWindow(model); got != want {
			t.Errorf("ContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}

func TestContextTokens(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	message := func(typ string, in, cw, cr int64) iteration {
		return iteration{Type: typ, InputTokens: n(in), OutputTokens: n(9), CacheCreationInputTokens: n(cw), CacheReadInputTokens: n(cr)}
	}
	tests := []struct {
		name string
		u    apiUsage
		want int64
	}{
		{"input, cache writes and reads, never output", apiUsage{InputTokens: 6, CacheCreationInputTokens: 400, CacheReadInputTokens: 9000}, 9406},
		{"no input at all", apiUsage{Iterations: []iteration{message("message", 1, 2, 3)}}, 0},
		{"the last message iteration", apiUsage{InputTokens: 900, Iterations: []iteration{message("message", 1, 2, 3), message("message", 10, 20, 30)}}, 60},
		{"a fallback message counts", apiUsage{InputTokens: 900, Iterations: []iteration{message("fallback_message", 10, 20, 30)}}, 60},
		{"an advisor's message and a compaction are passed over",
			apiUsage{InputTokens: 900, Iterations: []iteration{message("message", 10, 20, 30), message("advisor_message", 7, 7, 7), message("compaction", 5, 5, 5)}}, 60},
		{"the last that isn't a message: the response's own counts",
			apiUsage{InputTokens: 900, Iterations: []iteration{message("message", 10, 20, 30), message("tool_search", 1, 1, 1)}}, 900},
		{"a message missing a count: the response's own counts",
			apiUsage{InputTokens: 900, Iterations: []iteration{{Type: "message", InputTokens: n(10), CacheCreationInputTokens: n(20), CacheReadInputTokens: n(30)}}}, 900},
		{"a message with no input: the response's own counts", apiUsage{InputTokens: 900, Iterations: []iteration{message("message", 0, 0, 0)}}, 900},
		{"only an advisor's message", apiUsage{InputTokens: 900, Iterations: []iteration{message("advisor_message", 1, 1, 1)}}, 900},
	}
	for _, tt := range tests {
		if got := tt.u.contextTokens(); got != tt.want {
			t.Errorf("%s: %d tokens, want %d", tt.name, got, tt.want)
		}
	}
}

// The synthesized transcripts use 2.1.289's record shapes: usage counts
// from the last iteration, titles and prompts mentioning the markers
// change nothing, and a compaction empties the context until the next
// response, skipping a synthetic API error that used none.
func TestUsageFromTranscripts(t *testing.T) {
	tests := []struct {
		fixture string
		want    usage
	}{
		{"synthesized-2.1.289.jsonl", usage{tokens: 3 + 1200 + 262000, model: "claude-opus-5-5"}},
		{"compacted-2.1.289.jsonl", usage{model: "claude-opus-5-5"}},
	}
	for _, tt := range tests {
		b, err := os.ReadFile("testdata/transcripts/" + tt.fixture)
		if err != nil {
			t.Fatal(err)
		}
		f := newTitleFixture(t)
		writeFile(t, f.path(testCwd, testSession), string(b))
		if got := f.used(); got != tt.want {
			t.Errorf("%s: %+v, want %+v", tt.fixture, got, tt.want)
		}
		if got := f.title(); got != "fix the faked race" {
			t.Errorf("%s: title %q", tt.fixture, got)
		}
	}
}

// response is an assistant record of model whose request read tokens.
func response(t *testing.T, model string, tokens int64, extra map[string]any) string {
	t.Helper()
	rec := map[string]any{
		"type": "assistant", "isSidechain": false, "sessionId": testSession,
		"message": map[string]any{
			"model": model, "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "faked"}},
			"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": tokens - 1, "output_tokens": 50},
		},
	}
	maps.Copy(rec, extra)
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestUsageLatestResponseWins(t *testing.T) {
	f := newTitleFixture(t)
	path := f.path(testCwd, testSession)
	writeFile(t, path, response(t, "claude-opus-5-5", 1000, nil), filler(200), response(t, "claude-sonnet-4-6", 2000, nil))
	if got := f.used(); got != (usage{tokens: 2000, model: "claude-sonnet-4-6"}) {
		t.Errorf("used %+v, want the latest response's", got)
	}
	// Appended: a subagent's record, an unmetered one, a synthetic error, and
	// a user line quoting a record, none of which count.
	appendFile(t, path,
		response(t, "claude-haiku-4-5", 9, map[string]any{"isSidechain": true}),
		response(t, "claude-haiku-4-5", 9, map[string]any{"isUnmetered": true}),
		response(t, syntheticModel, 9, map[string]any{"isApiErrorMessage": true}),
		`{"type":"user","message":{"role":"user","content":"{\"type\":\"assistant\",\"message\":{\"usage\":{\"input_tokens\":9}}}"}}`+"\n",
	)
	if got := f.used(); got != (usage{tokens: 2000, model: "claude-sonnet-4-6"}) {
		t.Errorf("used %+v after records that don't count", got)
	}
	appendFile(t, path, `{"type":"system","subtype":"compact_boundary","content":"Conversation compacted"}`+"\n")
	if got := f.used(); got != (usage{model: "claude-sonnet-4-6"}) {
		t.Errorf("used %+v after a compaction: no tokens, of the same model", got)
	}
	appendFile(t, path, response(t, "claude-sonnet-4-6", 18000, nil))
	if got := f.used(); got != (usage{tokens: 18000, model: "claude-sonnet-4-6"}) {
		t.Errorf("used %+v after the next response", got)
	}
}

// A response too long to decode is skipped; the one before it stands until
// the next.
func TestUsageSkipsLongLines(t *testing.T) {
	f := newTitleFixture(t)
	long := response(t, "claude-opus-5-5", 5000, map[string]any{"padding": strings.Repeat("x", maxLineBytes)})
	writeFile(t, f.path(testCwd, testSession), response(t, "claude-opus-5-5", 1000, nil), long)
	if got := f.used(); got.tokens != 1000 {
		t.Errorf("used %+v, want the response before the long one", got)
	}
}

// A field of an unexpected type loses only itself.
func TestUsageMistypedField(t *testing.T) {
	f := newTitleFixture(t)
	writeFile(t, f.path(testCwd, testSession), response(t, "claude-opus-5-5", 1000, map[string]any{"isSidechain": "no"}))
	if got := f.used(); got.tokens != 1000 {
		t.Errorf("used %+v", got)
	}
}

// A run carries its conversation's model and context use from its
// transcript; after a compaction, the model and no context until the next
// response.
func TestObserveCarriesTheConversationsModel(t *testing.T) {
	h := newHarness(t, nil)
	h.output = []byte(`[{"pid": 1001, "kind": "interactive", "cwd": "` + testCwd + `", "sessionId": "` + testSession + `", "status": "idle"}]`)
	path := filepath.Join(h.configDir, "projects", encodeProjectDir(testCwd), testSession+".jsonl")
	writeFile(t, path, response(t, "claude-opus-5-5", 410_000, nil))
	c := h.observe().Runs[0].Conversation
	if c.Model != "claude-opus-5-5" || c.Context != (node.Context{Tokens: 410_000, Window: 1_000_000}) {
		t.Errorf("conversation %+v", c)
	}
	appendFile(t, path, `{"type":"system","subtype":"compact_boundary","content":"Conversation compacted"}`+"\n")
	if c := h.observe().Runs[0].Conversation; c.Model != "claude-opus-5-5" || c.Context.Tokens != 0 {
		t.Errorf("after a compaction: %+v", c)
	}
}
