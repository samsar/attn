package claude

import (
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
)

// Variables the user sets to sign Claude in through an OAuth endpoint
// other than Anthropic's. Claude then keeps its global config, usage cache
// included, under another name (GlobalConfig).
const (
	customOAuthEnv   = "CLAUDE_CODE_CUSTOM_OAUTH_URL"
	oauthClientIDEnv = "CLAUDE_CODE_OAUTH_CLIENT_ID"
)

// Kind is Claude Code as attn knows it whether or not one runs.
var Kind = harness.Kind{
	ID:     ID,
	Env:    harness.Env{Places: []string{homeEnv}, Session: SessionVar},
	Hooks:  settingsHooks{},
	SignIn: harness.SignIn{Args: []string{"auth", "login"}, Check: AuthOf},
}

// homeEnv names Claude's config directory, ~/.claude where it is unset.
const homeEnv = "CLAUDE_CONFIG_DIR"

// ScrubEnv returns env without the variables that tie a process to one
// Claude session (SessionVar). Otherwise a daemon auto-started from inside
// a session would carry its identity, socket and token for life and pass
// them to every claude it runs. CLAUDE_CONFIG_DIR and the rest are kept.
func ScrubEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); !SessionVar(name) {
			out = append(out, kv)
		}
	}
	return out
}

// SessionVar reports whether name is a variable Claude sets for its
// commands that ties them to one session: CLAUDECODE, CLAUDE_PID,
// CLAUDE_EFFORT, and every CLAUDE_CODE_* except the two that say where
// Claude signs in.
func SessionVar(name string) bool {
	switch {
	case name == "CLAUDECODE", name == "CLAUDE_PID", name == "CLAUDE_EFFORT":
		return true
	case strings.HasPrefix(name, "CLAUDE_CODE_"):
		return name != customOAuthEnv && name != oauthClientIDEnv
	}
	return false
}

// LaunchEnv returns the environment a Claude attn starts for a client gets:
// the client's whole, user CLAUDE_CODE_* settings included, unless the
// client runs inside a Claude session (CLAUDECODE set), which would make
// the new session its child; then it is scrubbed (ScrubEnv), since attn
// can't tell user settings from the session's.
func LaunchEnv(env []string) []string {
	if nested(env) {
		return ScrubEnv(env)
	}
	return env
}

// nested reports whether env belongs to a process started by a Claude
// session's command (CLAUDECODE is set).
func nested(env []string) bool {
	return slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "CLAUDECODE=") })
}
