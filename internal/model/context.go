package model

import "math"

// Context is how full an agent's context window is as of its last
// response, with the percentage Claude Code would show.
type Context struct {
	UsedTokens   int64 `json:"used_tokens"`
	WindowTokens int64 `json:"window_tokens"`
	UsedPercent  int   `json:"used_percent"`
}

// ContextOf rounds the percentage as Claude Code does, capped at 100; it
// is nil when either count is unknown (zero).
func ContextOf(used, window int64) *Context {
	if used <= 0 || window <= 0 {
		return nil
	}
	pct := int(math.Round(float64(used) / float64(window) * 100))
	return &Context{UsedTokens: used, WindowTokens: window, UsedPercent: min(pct, 100)}
}

// Spent is what a conversation and its subagents have spent, as the
// harness records it. CostUSD is the harness's estimate, zero where it
// prices none (a free model).
type Spent struct {
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	Reasoning  int64   `json:"reasoning"`
	CacheRead  int64   `json:"cache_read"`
	CacheWrite int64   `json:"cache_write"`
	CostUSD    float64 `json:"cost_usd"`
}

// Tokens sums every kind of token.
func (s Spent) Tokens() int64 { return s.Input + s.Output + s.Reasoning + s.CacheRead + s.CacheWrite }
