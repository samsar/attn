package gitcommit

import (
	"strings"
	"testing"
)

// Each way Claude Code writes a commit message is read. Nothing commits for
// a command that isn't its own git commit, a dry run, or a commit whose
// status the call can't report; operators inside quotes, substitutions or
// here-document bodies split nothing.
func TestMessage(t *testing.T) {
	for _, tt := range commitCases {
		if msg, commits := Message(tt.command); msg != tt.msg || commits != tt.commits {
			t.Errorf("%q: %q, %v; want %q, %v", tt.command, msg, commits, tt.msg, tt.commits)
		}
	}
}

// Any command line is read without panicking, and a commit's message is
// one line.
func FuzzMessage(f *testing.F) {
	for _, tt := range commitCases {
		f.Add(tt.command)
	}
	f.Fuzz(func(t *testing.T, command string) {
		msg, commits := Message(command)
		if commits && !strings.Contains(command, "commit") || strings.Contains(msg, "\n") || !commits && msg != "" {
			t.Errorf("%q: %q, %v", command, msg, commits)
		}
	})
}

var commitCases = []struct {
	command, msg string
	commits      bool
}{
	{"git commit -m \"fix: a thing\"", "fix: a thing", true},
	{"git commit -am 'fix: a thing'", "fix: a thing", true},
	{"git commit -m fix", "fix", true},
	{"git commit --message=\"fix: \\\"quoted\\\" thing\"", "fix: \"quoted\" thing", true},
	{"git -C /Users/test/projects/alpha commit -q -m \"$(cat <<'EOF'\nfeat: heredoc\n\nBody.\nEOF\n)\"", "feat: heredoc", true},
	{"git add -A && git commit -q -F - <<'MSG'\nfix: on stdin\nMSG", "fix: on stdin", true},
	{"git commit -F - <<EOF\n\nfirst line after a blank\nEOF", "first line after a blank", true},
	{"git commit -q -F - <<'MSG'\nMSG", "", true},
	{"git commit -q -F - <<'MSG'\nsays -m in its words\nMSG", "says -m in its words", true},
	{"git commit --amend --no-edit", "", true},
	{"git commit -F notes.txt", "", true},
	{"git status && git commit", "", true},
	{"git commit-tree HEAD^{tree}", "", false},
	{"git log --oneline", "", false},
	{"echo committed", "", false},
	// Only a command of its own: at the line's start, or after &&, ||, ;, |
	// or a newline.
	{"cd /Users/test/projects/alpha && git commit -m \"x\"", "x", true},
	{"git add -A &&\n  git commit -m x", "x", true},
	{"git add -A && \\\n  git commit -m x", "x", true},
	{"echo msg | git commit -F -", "", true},
	{"echo git commit && ls", "", false},
	{"echo \"git commit -m x\"", "", false},
	{"git log --grep \"git commit\"", "", false},
	{"(git commit -m x)", "", false},
	{"# git commit -m x\nls", "", false},
	// Only one that commits.
	{"git commit --dry-run -m x", "", false},
	{"git commit -m \"say --dry-run\"", "say --dry-run", true},
	// Only one whose status the call reports: nothing after it but what runs
	// on success.
	{"git commit -m \"x\" && git push", "x", true},
	{"git commit -m x && git log --oneline | head -1", "x", true},
	{"git commit -m x 2>&1", "x", true},
	{"git commit -m x &>/dev/null", "x", true},
	{"git commit -m x\n", "x", true},
	{"git commit -m \"x\" || true", "", false},
	{"git commit -m \"x\" && git push || true", "", false},
	{"git commit -m x | tail -3", "", false},
	{"git commit -m x; git log -1", "", false},
	{"git commit -m x\ngit log -1", "", false},
	{"git commit -m x &", "", false},
	{"git commit -q -F - <<'MSG'\nfix: x\nMSG\ngit log -1", "", false},
	// Operators that split nothing.
	{"git commit -m \"a; b || c | d & e\"", "a; b || c | d & e", true},
	{"git commit -m 'it && that'", "it && that", true},
	{"git add -A && git commit -q -F - <<'MSG'\nfix: a || b; c\nMSG", "fix: a || b; c", true},
	{"git commit -q -F - <<MSG\nfix: it's \"done\" | x\nMSG\n", "fix: it's \"done\" | x", true},
	{"git commit -m \"$(cat <<'EOF'\nfeat: it's \"quoted\"; so\n\nBody || more.\nEOF\n)\" && git push", "feat: it's \"quoted\"; so", true},
	{"git commit -m \"$(cat <<'EOF'\nfeat: x\nEOF\n)\" || true", "", false},
}
