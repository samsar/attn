package claude

import (
	"slices"
	"testing"
)

func TestScrubEnv(t *testing.T) {
	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/Users/test",
		"CLAUDECODE=1",
		"CLAUDE_PID=4276",
		"CLAUDE_EFFORT=high",
		"CLAUDE_CODE_ENTRYPOINT=cli",
		"CLAUDE_CODE_SESSION_ID=00000000-0000-4000-8000-000000000001",
		"CLAUDE_CODE_MESSAGING_TOKEN=secret",
		"CLAUDE_CONFIG_DIR=/Users/test/.claude-work",
		"CLAUDE_CODE_CUSTOM_OAUTH_URL=https://claude.example.invalid",
		"CLAUDE_CODE_OAUTH_CLIENT_ID=00000000-0000-4000-8000-000000000002",
		"CLAUDECODEX=kept", // only the exact name is a session variable
		"ATTN_HOME=/tmp/attn",
	}
	want := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/Users/test",
		"CLAUDE_CONFIG_DIR=/Users/test/.claude-work",
		"CLAUDE_CODE_CUSTOM_OAUTH_URL=https://claude.example.invalid",
		"CLAUDE_CODE_OAUTH_CLIENT_ID=00000000-0000-4000-8000-000000000002",
		"CLAUDECODEX=kept",
		"ATTN_HOME=/tmp/attn",
	}
	if got := ScrubEnv(env); !slices.Equal(got, want) {
		t.Errorf("ScrubEnv() = %q, want %q", got, want)
	}
}

// A Claude attn starts gets the client's environment whole, user
// CLAUDE_CODE_* settings included; from inside a Claude session, scrubbed
// of that session's identity.
func TestLaunchEnv(t *testing.T) {
	shell := []string{"PATH=/usr/bin", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/Users/test/.claude-work"}
	if got := LaunchEnv(shell); !slices.Equal(got, shell) {
		t.Errorf("from a shell: %q, want it whole", got)
	}
	inSession := append(slices.Clone(shell), "CLAUDECODE=1", "CLAUDE_CODE_SESSION_ID=x", "CLAUDE_CODE_CHILD_SESSION=1", "CLAUDE_PID=4276")
	if got, want := LaunchEnv(inSession), []string{"PATH=/usr/bin", "CLAUDE_CONFIG_DIR=/Users/test/.claude-work"}; !slices.Equal(got, want) {
		t.Errorf("from inside a session: %q, want %q", got, want)
	}
}
