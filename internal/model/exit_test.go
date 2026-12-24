package model

import (
	"testing"
	"time"
)

// attn waits as long as Claude's own shutdown may take plus a margin: its
// SessionEnd hooks' 60 s at most, or the budget its environment gives, up
// to an hour; anything else in the variable counts for nothing.
func TestClaudeExitWait(t *testing.T) {
	for _, tt := range []struct {
		env  []string
		want time.Duration
	}{
		{nil, 75 * time.Second},
		{[]string{"PATH=/usr/bin"}, 75 * time.Second},
		{[]string{sessionEndBudgetEnv + "=1000"}, 25 * time.Second},
		{[]string{sessionEndBudgetEnv + "=0"}, 25 * time.Second},
		{[]string{sessionEndBudgetEnv + "=120000"}, 135 * time.Second},
		{[]string{sessionEndBudgetEnv + "=99999999999999999"}, time.Hour + 15*time.Second},
		{[]string{sessionEndBudgetEnv + "=soon"}, 75 * time.Second},
		{[]string{sessionEndBudgetEnv + "=-5"}, 75 * time.Second},
		{[]string{"X" + sessionEndBudgetEnv + "=1000"}, 75 * time.Second},
	} {
		if got := claudeExitWait(tt.env); got != tt.want {
			t.Errorf("claudeExitWait(%q) = %v, want %v", tt.env, got, tt.want)
		}
	}
}
