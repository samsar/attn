package model

import "testing"

// A run's command by hand names its harness's executable, Claude's where it
// names none, each argument quoted for a shell.
func TestRunRequestCommand(t *testing.T) {
	for _, tt := range []struct {
		r    RunRequest
		want string
	}{
		{RunRequest{Dir: "/Users/test/my proj", Args: []string{"--resume", "s-1"}}, "cd '/Users/test/my proj' && claude --resume s-1"},
		{RunRequest{Harness: HarnessOpenCode, Dir: "/Users/test/proj", Args: []string{"--session", "ses_a"}}, "cd /Users/test/proj && opencode --session ses_a"},
		{RunRequest{Harness: HarnessCodex, Dir: "/Users/test/proj", Args: []string{"-m", "gpt"}}, "cd /Users/test/proj && codex --no-daemon -m gpt"},
		{RunRequest{Harness: HarnessCodex, Dir: "/Users/test/proj", Args: []string{"--no-daemon"}}, "cd /Users/test/proj && codex --no-daemon"},
	} {
		if got := tt.r.Command(); got != tt.want {
			t.Errorf("Command() = %q, want %q", got, tt.want)
		}
	}
}

// The attn new that asks for a run names its host, harness and folder, each
// quoted for a shell.
func TestRunRequestNewCommand(t *testing.T) {
	r := RunRequest{Host: "box", Harness: HarnessOpenCode, Dir: "/home/dev/my proj", Hooks: true}
	if got, want := r.NewCommand(), "attn new --host box --harness opencode --dir '/home/dev/my proj' --hooks"; got != want {
		t.Errorf("NewCommand() = %q, want %q", got, want)
	}
}

// A start replaces a running server of any other version, older or newer;
// none runs, or the same version, and it replaces nothing.
func TestReplacing(t *testing.T) {
	for _, tt := range []struct {
		version, server string
		want            bool
	}{
		{"2.5.1", "2.5.0", true},
		{"2.5.0", "2.5.1", true},
		{"2.5.1", "2.5.1", false},
		{"2.5.1", "", false},
		{"", "2.5.1", false},
	} {
		r, ok := HarnessStatus{Version: tt.version, ServerVersion: tt.server}.Replacing()
		if ok != tt.want || (ok && r != (ServerReplaced{From: tt.server, To: tt.version})) {
			t.Errorf("%s over %s: %+v, %v", tt.version, tt.server, r, ok)
		}
	}
	for id, want := range map[string]string{"": "Claude", HarnessClaude: "Claude", HarnessOpenCode: "OpenCode", "pi": "pi"} {
		if got := HarnessWord(id); got != want {
			t.Errorf("HarnessWord(%q) = %q", id, got)
		}
	}
}
