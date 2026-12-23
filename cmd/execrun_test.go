package cmd

import (
	"testing"
	"time"
)

// A run replacing OpenCode waits out its teardown and log flush; any other
// waits out Claude's SessionEnd hooks.
func TestShutdownOf(t *testing.T) {
	if name, wait := shutdownOf("opencode", nil); name != "OpenCode" || wait != 12*time.Second {
		t.Errorf("OpenCode: %s, %v", name, wait)
	}
	if name, wait := shutdownOf("claude", []string{"CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS=3000"}); name != "Claude" || wait <= 0 {
		t.Errorf("Claude: %s, %v", name, wait)
	}
}
