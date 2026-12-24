package claude

import (
	"testing"

	"github.com/samsar/attn/internal/harness"
)

// Claude's settings are where its sessions here read them: this Mac's from
// CLAUDE_CONFIG_DIR as the shell sets it, a host's only from one that names the
// same folder wherever a session starts.
func TestWhereItsHooksGo(t *testing.T) {
	for _, tt := range []struct {
		dir    string
		onHost bool
		want   string
	}{
		{"", false, "/home/dev/.claude/settings.json"},
		{"/work/claude", false, "/work/claude/settings.json"},
		{"work", false, "work/settings.json"},
		{"", true, "/home/dev/.claude/settings.json"},
		{"/work/claude", true, "/work/claude/settings.json"},
		{"work", true, "/home/dev/.claude/settings.json"},
	} {
		p := harness.Place{Getenv: func(name string) string {
			if name != "CLAUDE_CONFIG_DIR" {
				t.Errorf("read %s", name)
			}
			return tt.dir
		}, UserHome: "/home/dev", OnHost: tt.onHost}
		if got := Kind.Hooks.In(p); got != tt.want {
			t.Errorf("CLAUDE_CONFIG_DIR %q, on a host %v: %q, want %q", tt.dir, tt.onHost, got, tt.want)
		}
	}
}
