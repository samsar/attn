package claude

import (
	"slices"
	"testing"
)

// A resume carries every option a run started with, values as Claude read
// them, except those that name another conversation, start a fresh one,
// only mattered at first start, or start it elsewhere; and no prompts,
// which Claude would submit again.
func TestResumeArgs(t *testing.T) {
	for _, tt := range []struct {
		name       string
		args, want []string
	}{
		{"none", nil, nil},
		{"options with values", []string{"--model", "opus", "--permission-mode", "plan", "--dangerously-skip-permissions"},
			[]string{"--model", "opus", "--permission-mode", "plan", "--dangerously-skip-permissions"}},
		{"a prompt", []string{"fix the flaky test"}, nil},
		{"a prompt among options", []string{"--model", "opus", "fix it", "--effort", "high"},
			[]string{"--model", "opus", "--effort", "high"}},
		{"a value that looks like an option", []string{"--append-system-prompt", "-be terse", "go"},
			[]string{"--append-system-prompt", "-be terse"}},
		{"a value after =", []string{"--model=sonnet", "go"}, []string{"--model=sonnet"}},
		{"variadic values, to the next option", []string{"--add-dir", "/a", "/b", "--model", "opus"},
			[]string{"--add-dir", "/a", "/b", "--model", "opus"}},
		{"variadic values take what follows", []string{"--allowed-tools", "Bash", "Edit"},
			[]string{"--allowed-tools", "Bash", "Edit"}},
		{"an agent of the chief's", []string{"--model", "opus", "--mcp-config", "/h/chief-tasks/t-1.json", "--allowedTools", "mcp__attn-task__card"},
			[]string{"--model", "opus", "--mcp-config", "/h/chief-tasks/t-1.json", "--allowedTools", "mcp__attn-task__card"}},
		{"a variadic value after = is its only one", []string{"--add-dir=/a", "go"}, []string{"--add-dir=/a"}},
		{"an optional value", []string{"--debug", "api,hooks", "--verbose"}, []string{"--debug", "api,hooks", "--verbose"}},
		{"an optional value left out", []string{"-d", "--verbose"}, []string{"-d", "--verbose"}},
		{"another conversation", []string{"--resume", "abc", "--continue", "-c", "-r", "--model", "opus"}, []string{"--model", "opus"}},
		{"a resume picker", []string{"--resume", "--model", "opus"}, []string{"--model", "opus"}},
		{"a session id, a fork", []string{"--session-id", "0000", "--fork-session", "--name", "fixer"}, []string{"--name", "fixer"}},
		{"what only the first start meant", []string{"--prefill", "draft", "-w", "feature", "--tmux", "--rewind-files", "u-1", "--resume-session-at", "m-1", "--reply-on-resume"}, nil},
		{"started elsewhere", []string{"--bg", "--background", "--desktop", "--await-claim", "--cloud", "x", "--model", "opus"}, []string{"--model", "opus"}},
		{"a worktree without a name", []string{"--worktree", "--model", "opus"}, []string{"--model", "opus"}},
		{"after --, prompts alone", []string{"--model", "opus", "--", "--not-an-option"}, []string{"--model", "opus"}},
		{"short flags run together", []string{"-pc", "--model", "opus"}, []string{"--model", "opus"}},
		{"a short option's value run in", []string{"-rabc", "-nfixer"}, []string{"-nfixer"}},
		{"a short option that ends a run of them takes the next", []string{"-hn", "fixer", "go"}, []string{"-hn", "fixer"}},
		{"print, and what only print reads", []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json",
			"--include-partial-messages", "--max-turns", "3", "--no-session-persistence", "--model", "opus", "go"}, []string{"--model", "opus"}},
		{"print run together with a name: it goes, the name with it", []string{"-pn", "fixer", "--model", "opus"}, []string{"--model", "opus"}},
		{"an option Claude doesn't declare takes nothing", []string{"--new-flag", "value", "--model", "opus"}, []string{"--new-flag", "--model", "opus"}},
		{"a value missing at the end", []string{"--model"}, []string{"--model"}},
	} {
		if got := ResumeArgs(tt.args); !slices.Equal(got, tt.want) {
			t.Errorf("%s: ResumeArgs(%q) = %q, want %q", tt.name, tt.args, got, tt.want)
		}
	}
}

// A resume names its conversation first, as one argument after --resume,
// then what it carries.
func TestResume(t *testing.T) {
	got := Resume("0b4f5c3e-1111-4222-8333-944455556666", []string{"--model", "opus"})
	want := []string{"--resume", "0b4f5c3e-1111-4222-8333-944455556666", "--model", "opus"}
	if !slices.Equal(got, want) {
		t.Errorf("Resume = %q, want %q", got, want)
	}
}

// A fresh begin names its id first, as one argument after --session-id,
// then what it carries.
func TestBegin(t *testing.T) {
	got := Begin("0b4f5c3e-1111-4222-8333-944455556666", []string{"--model", "opus"})
	want := []string{"--session-id", "0b4f5c3e-1111-4222-8333-944455556666", "--model", "opus"}
	if !slices.Equal(got, want) {
		t.Errorf("Begin = %q, want %q", got, want)
	}
}

// Claude's own arguments follow its executable, or when a JavaScript
// runtime runs it, its script, whatever runtime options come before.
func TestCommandArgs(t *testing.T) {
	for _, tt := range []struct {
		name       string
		argv, want []string
	}{
		{"none", nil, nil},
		{"the native install", []string{"claude", "--model", "opus", "fix it"}, []string{"--model", "opus", "fix it"}},
		{"by its path", []string{"/Users/someone/.local/bin/claude"}, []string{}},
		{"node on its script, read before Claude sets its title", []string{"node", "/opt/lib/node_modules/@anthropic-ai/claude-code/cli.js", "-c"}, []string{"-c"}},
		{"node's own options first", []string{"/usr/local/bin/node", "--no-warnings", "--max-old-space-size=8192", "/opt/cli.js", "--model", "opus"},
			[]string{"--model", "opus"}},
		{"bun", []string{"bun", "/opt/cli.js"}, []string{}},
		{"a runtime with no script", []string{"node", "--version"}, nil},
	} {
		if got := CommandArgs(tt.argv); !slices.Equal(got, tt.want) {
			t.Errorf("%s: CommandArgs(%q) = %q, want %q", tt.name, tt.argv, got, tt.want)
		}
	}
}
