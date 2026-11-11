package claude

import (
	"slices"
	"strings"
)

// Context use is computed as Claude Code 2.1.289 computes the percentage
// its statusline shows (context_window.used_percentage): the input tokens
// of the last response (fresh, cache writes and cache reads, never output)
// out of the window of the model that gave it.

// syntheticModel is the model Claude names on records it makes itself,
// such as an API error shown as a response, which used no context.
const syntheticModel = "<synthetic>"

type apiUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	// Iterations are the requests of a multi-request response; the last one
	// that is a message holds what the context holds now.
	Iterations []iteration `json:"iterations"`
}

// iteration is one request of a response. Its counts are pointers because
// an iteration missing a count isn't a message Claude counts.
type iteration struct {
	Type                     string `json:"type"`
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
}

// usage is how many tokens of model's context window a conversation's last
// response read. Zero tokens means no response since the conversation
// began or was last compacted.
type usage struct {
	tokens int64
	model  string
}

// usageOf returns what an assistant record says of the context, and
// whether it counts: a real model's response on the session's own thread.
func usageOf(rec record) (usage, bool) {
	m := rec.Message
	if m.Usage == nil || m.Model == syntheticModel || rec.IsSidechain || rec.IsUnmetered {
		return usage{}, false
	}
	return usage{tokens: m.Usage.contextTokens(), model: m.Model}, true
}

// contextTokens returns the input tokens of the response's last request,
// as Claude counts them: from its last iteration that isn't an advisor
// message or a compaction, if that is a whole message, otherwise from the
// response's own counts.
func (u apiUsage) contextTokens() int64 {
	total := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	if total == 0 {
		return 0
	}
	for _, it := range slices.Backward(u.Iterations) {
		if it.Type == "advisor_message" || it.Type == "compaction" {
			continue
		}
		if n, ok := it.inputTokens(); ok {
			return n
		}
		break
	}
	return total
}

// inputTokens returns the input tokens of a message iteration that has
// every count and some input.
func (it iteration) inputTokens() (int64, bool) {
	if it.Type != "message" && it.Type != "fallback_message" ||
		it.InputTokens == nil || it.OutputTokens == nil || it.CacheCreationInputTokens == nil || it.CacheReadInputTokens == nil {
		return 0, false
	}
	n := *it.InputTokens + *it.CacheCreationInputTokens + *it.CacheReadInputTokens
	return n, n > 0
}

// contextWindows sizes Claude's model families in tokens, per Claude Code
// 2.1.289's model catalog. The native-1M families come first, since their
// names extend the older families'. A family is matched anywhere in the
// model id, which a provider may prefix (us.anthropic.claude-…) and an
// older model dates (claude-sonnet-4-5-20250929).
var contextWindows = []struct {
	family string
	tokens int64
}{
	{"claude-opus-4-7", 1_000_000},
	{"claude-opus-4-8", 1_000_000},
	{"claude-opus-5", 1_000_000},
	{"claude-sonnet-5", 1_000_000},
	{"claude-fable-5", 1_000_000},
	{"claude-mythos", 1_000_000},
	{"claude-opus-4", 200_000},
	{"claude-sonnet-4", 200_000},
	{"claude-haiku-4", 200_000},
	{"claude-3", 200_000},
}

// ContextWindow returns model's context window in tokens, or 0 for an
// unknown model. A session that chose a 1M window on a model that defaults
// to 200k (sonnet[1m], the context-1m beta, CLAUDE_CODE_MAX_CONTEXT_TOKENS)
// can't be told apart, since the transcript's model id lacks the [1m]; its
// context reads against 200k, capped at 100%.
func ContextWindow(model string) int64 {
	for _, w := range contextWindows {
		if strings.Contains(model, w.family) {
			return w.tokens
		}
	}
	return 0
}
