package claude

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

// ShutdownWait returns how long attn waits for a Claude it ended to exit,
// given the environment it started in as far as attn knows: a run attn
// started passes its own; a move passes none, since attn reads no user
// values from a user-started Claude's environment.
func ShutdownWait(env []string) time.Duration {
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
