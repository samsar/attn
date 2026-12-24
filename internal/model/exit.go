package model

import (
	"strconv"
	"strings"
	"time"
)

// How long attn waits for a Claude it ended to exit, whether hung up to
// restart it in its pane or sent SIGTERM to move it (Claude treats both
// alike): as long as Claude's own shutdown may take, plus a margin. Claude
// force-exits max(15 s, its SessionEnd budget + 5 s) after, a few seconds
// of cleanup aside. The budget is sessionEndBudgetEnv's when set, else its
// SessionEnd hooks' longest timeout, at most 60 s: 75 s without it.
const (
	sessionEndBudgetEnv = "CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS"
	hooksBudget         = 60 * time.Second
	failsafeFloor       = 15 * time.Second
	failsafePast        = 5 * time.Second
	replacedMargin      = 10 * time.Second
	// maxBudget caps a user-set budget that attn waits out.
	maxBudget = time.Hour
)

// claudeExitWait is Claude's ExitWait. A run attn started passes its own
// environment; a move passes none, since attn reads no user values from a
// user-started Claude's.
func claudeExitWait(env []string) time.Duration {
	budget := hooksBudget
	for _, kv := range env {
		v, ok := strings.CutPrefix(kv, sessionEndBudgetEnv+"=")
		if !ok {
			continue
		}
		if ms, err := strconv.ParseInt(v, 10, 64); err == nil && ms >= 0 {
			budget = time.Duration(min(ms, maxBudget.Milliseconds())) * time.Millisecond
		}
	}
	return max(failsafeFloor, budget+failsafePast) + replacedMargin
}

// openCodeExitWait is how long an OpenCode TUI may take to end: 10 s of
// teardown, then 1.5 s to flush its log, rounded up.
const openCodeExitWait = 12 * time.Second

// codexExitWait is how long a Codex TUI may take to end: a signal ends it
// within 20 ms, and one you quit gives attn's hooks 3 s at most.
const codexExitWait = 5 * time.Second

// antigravityExitWait is how long an agy may take to end, with room to spare:
// a signal ends it within 0.2 s, at rest and in a turn.
const antigravityExitWait = 5 * time.Second

// unknownExitWait is the wait for a harness whose table entry gives none:
// long enough for the slowest attn knows.
const unknownExitWait = 75 * time.Second
