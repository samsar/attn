package codex

import (
	"slices"
	"strings"
	"testing"
)

// What a resume keeps, drops and refuses of each option, however it is
// spelled.
func TestResumeArgs(t *testing.T) {
	for _, tt := range []struct {
		args    string // split at spaces
		carried string
		refuses string // the option named, "" for none
	}{
		{"", "", ""},
		{"fix the build", "", ""},
		{"-c a=1 --config b=2 --config=c=3 -cd=4", "-c a=1 --config b=2 --config c=3 -c d=4", ""},
		{"-p work --profile=home -phome", "-p work --profile home -p home", ""},
		{"--enable x --disable y --add-dir ../lib --search", "--enable x --disable y --add-dir ../lib --search", ""},
		{"--no-daemon --no-alt-screen --strict-config", "--no-alt-screen --strict-config", ""},
		{"-m gpt -s read-only -a never --approve-for-me", "", ""},
		{"--model=gpt -sread-only -a=never --yolo --not-so-yolo --dangerously-bypass-approvals-and-sandbox", "", ""},
		{"-C /tmp --cd=/tmp -i a.png b.png --image c.png -c a=1 look", "-c a=1", ""},
		{"--worktree --last --all --include-non-interactive", "", ""},
		{"resume " + turnsThread + " --no-daemon -c a=1", "-c a=1", ""},
		{"-c a=1 -- -c b=2", "-c a=1", ""},
		{"--remote ws://x", "", "--remote"},
		{"--remote=ws://x", "", "--remote"},
		{"--remote-auth-token-env X", "", "--remote-auth-token-env"},
		{"--cloud --env e", "", "--cloud"},
		{"--env e", "", "--env"},
		{"--oss", "", "--oss"},
		{"--local-provider ollama", "", "--local-provider"},
		{"--dangerously-bypass-hook-trust", "", "--dangerously-bypass-hook-trust"},
		{"--dream -c a=1", "-c a=1", "--dream"},
		{"-z", "", "-z"},
	} {
		args := strings.Fields(tt.args)
		if got := Carried(args); !slices.Equal(got, strings.Fields(tt.carried)) {
			t.Errorf("Carried(%q) = %q, want %q", tt.args, got, tt.carried)
		}
		why := Refuses(args)
		if (why != "") != (tt.refuses != "") || !strings.Contains(why, tt.refuses) {
			t.Errorf("Refuses(%q) = %q, want it to name %q", tt.args, why, tt.refuses)
		}
	}
}

func TestStartAndResume(t *testing.T) {
	if got := Start([]string{"-m", "gpt", "hi"}); !slices.Equal(got, []string{"--no-daemon", "-m", "gpt", "hi"}) {
		t.Errorf("Start = %q", got)
	}
	if got := Start([]string{"-m", "gpt", noDaemon, "--", noDaemon}); !slices.Equal(got, []string{"--no-daemon", "-m", "gpt", "--", "--no-daemon"}) {
		t.Errorf("Start with it already = %q", got)
	}
	got := Resume(turnsThread, []string{"-c", "a=1"})
	if !slices.Equal(got, []string{"resume", turnsThread, "--no-daemon", "-c", "a=1"}) {
		t.Errorf("Resume = %q", got)
	}
	// Its own command line, read back, carries the same.
	if again := Carried(got); !slices.Equal(again, []string{"-c", "a=1"}) || Refuses(got) != "" {
		t.Errorf("a resumed session's: %q, %q", again, Refuses(got))
	}
}

func TestOptionsAreNamedOnce(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range options {
		for _, name := range o.names {
			if seen[name] || o.resume == 0 || (o.resume == refuse) != (o.why != "") {
				t.Errorf("%s: %+v", name, o)
			}
			seen[name] = true
		}
	}
}
