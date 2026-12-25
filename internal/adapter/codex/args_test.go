package codex

import (
	"slices"
	"strings"
	"testing"
)

// What attn keeps of a Codex's arguments, what a resume gives again of that,
// and what it starts none with, however each option is spelled.
func TestArguments(t *testing.T) {
	for _, tt := range []struct {
		args    string // split at spaces
		carried string
		again   string
		refuses string // the option named, "" for none
	}{
		{args: ""},
		{args: "fix the build"},
		{args: "-c a=1 --config b=2 --config=c=3 -cd=4", carried: "-c a=1 --config b=2 --config c=3 -c d=4", again: "-c a=1 --config b=2 --config c=3 -c d=4"},
		{args: "-p work --profile=home -phome", carried: "-p work --profile home -p home", again: "-p work --profile home -p home"},
		{args: "--enable x --disable y --search", carried: "--enable x --disable y --search", again: "--enable x --disable y --search"},
		{args: "--no-daemon --no-alt-screen --strict-config", carried: "--no-alt-screen --strict-config", again: "--no-alt-screen --strict-config"},
		{args: "-s workspace-write -a never", carried: "-s workspace-write -a never", again: "-s workspace-write"},
		{args: "--model=gpt -sread-only -a=never", carried: "--model gpt -s read-only -a never", again: "-s read-only"},
		{args: "--approve-for-me --add-dir ../lib", carried: "--approve-for-me --add-dir ../lib", again: "-s workspace-write"},
		{args: "--yolo -m gpt", carried: "--yolo -m gpt"},
		{args: "--not-so-yolo", carried: "--not-so-yolo", again: "-s workspace-write"},
		{args: "--dangerously-bypass-approvals-and-sandbox", carried: "--dangerously-bypass-approvals-and-sandbox"},
		{args: "--yolo -s read-only", carried: "--yolo -s read-only"},
		{args: "-s danger-full-access -a never", carried: "-s danger-full-access -a never"},
		{args: "--sandbox=workspace-write -c a=1", carried: "--sandbox workspace-write -c a=1", again: "-c a=1 -s workspace-write"},
		{args: `-c sandbox_mode="danger-full-access"`, carried: `-c sandbox_mode="danger-full-access"`},
		{args: `-c sandbox_mode="workspace-write" -c sandbox_workspace_write.network_access=true`, carried: `-c sandbox_mode="workspace-write" -c sandbox_workspace_write.network_access=true`, again: "-c sandbox_workspace_write.network_access=true -s workspace-write"},
		{args: "-s read-only -c sandbox_mode=danger-full-access", carried: "-s read-only -c sandbox_mode=danger-full-access", again: "-s read-only"},
		{
			args:    "-c sandbox_mode=read-only -c model=gpt -c model_reasoning_effort=high -c model_provider=x -c approval_policy=never -c approvals_reviewer=user",
			carried: "-c sandbox_mode=read-only -c model=gpt -c model_reasoning_effort=high -c model_provider=x -c approval_policy=never -c approvals_reviewer=user",
			again:   "-s read-only",
		},
		{args: "-i a.png b.png --image c.png -c a=1 look", carried: "-c a=1", again: "-c a=1"},
		{args: "-c a=1 -- -c b=2", carried: "-c a=1", again: "-c a=1"},
		{args: "-C /tmp", refuses: "-C"},
		{args: "--cd=/tmp", refuses: "--cd"},
		{args: "--worktree", refuses: "--worktree"},
		{args: "--last", refuses: "--last"},
		{args: "--all", refuses: "--all"},
		{args: "--include-non-interactive", refuses: "--include-non-interactive"},
		{args: "resume " + turnsThread + " --no-daemon -c a=1", carried: "-c a=1", again: "-c a=1", refuses: "codex resume"},
		{args: "--dream exec", refuses: "codex exec"},
		{args: "--remote ws://x", refuses: "--remote"},
		{args: "--remote=ws://x", refuses: "--remote"},
		{args: "--remote-auth-token-env X", refuses: "--remote-auth-token-env"},
		{args: "--cloud --env e", refuses: "--cloud"},
		{args: "--env e", refuses: "--env"},
		{args: "--oss", refuses: "--oss"},
		{args: "--local-provider ollama", refuses: "--local-provider"},
		{args: "--dangerously-bypass-hook-trust", refuses: "--dangerously-bypass-hook-trust"},
		{args: "--dream -c a=1", carried: "-c a=1", again: "-c a=1", refuses: "--dream"},
		{args: "-z", refuses: "-z"},
	} {
		args := strings.Fields(tt.args)
		kept := Carried(args)
		if !slices.Equal(kept, strings.Fields(tt.carried)) {
			t.Errorf("Carried(%q) = %q, want %q", tt.args, kept, tt.carried)
		}
		if again := Carried(kept); !slices.Equal(again, kept) {
			t.Errorf("Carried(%q), taken again = %q, want %q", tt.args, again, kept)
		}
		want := append(strings.Fields("resume "+turnsThread+" --no-daemon -c "+noUpdate+" -c "+itsFolder), strings.Fields(tt.again)...)
		if got := Resume(turnsThread, kept); !slices.Equal(got, want) {
			t.Errorf("Resume with %q = %q, want %q", tt.args, got, want)
		}
		why := Refuses(args)
		if (why != "") != (tt.refuses != "") || !strings.Contains(why, tt.refuses) {
			t.Errorf("Refuses(%q) = %q, want it to name %q", tt.args, why, tt.refuses)
		}
	}
}

// A Codex of yours is moved unless it was started with an option that the
// resume would lose, or to run several sessions.
func TestMoves(t *testing.T) {
	a := New(Config{Home: t.TempDir()})
	for _, tt := range []struct{ argv, loses string }{
		{argv: "codex"},
		{argv: "/opt/codex --no-daemon -c a=1 -p work -s read-only --add-dir ../lib fix it"},
		{argv: "codex -C /tmp --no-daemon"},
		{argv: "codex resume --last --all --include-non-interactive -c a=1"},
		{argv: "codex resume " + turnsThread + " --no-daemon"},
		{argv: "codex fork " + turnsThread + " -c a=1"},
		{argv: "codex --no-daemon -- --worktree"},
		{argv: "codex --no-daemon --worktree", loses: "--worktree"},
		{argv: "codex --oss", loses: "--oss"},
		{argv: "codex -c a=1 --local-provider=ollama", loses: "--local-provider"},
		{argv: "codex --dangerously-bypass-hook-trust", loses: "--dangerously-bypass-hook-trust"},
		{argv: "codex --no-daemon --dream", loses: "--dream"},
	} {
		want := ""
		if tt.loses != "" {
			want = "it was started with " + tt.loses + ", which attn starts no Codex with, so moving it would lose that"
		}
		if got := a.Moves(strings.Fields(tt.argv)); got != want {
			t.Errorf("Moves(%q) = %q, want %q", tt.argv, got, want)
		}
	}
	for _, argv := range []string{"codex agents", "codex agents --no-daemon", "/opt/codex -c a=1 agents --no-daemon"} {
		if got := a.Moves(strings.Fields(argv)); !strings.HasPrefix(got, "it runs codex agents, where several sessions can be at work") {
			t.Errorf("Moves(%q) = %q, want it refused for that", argv, got)
		}
	}
	for _, argv := range [][]string{nil, {"node", "/opt/server.js"}, {"codex", "app-server"}} {
		if a.Moves(argv) == "" {
			t.Errorf("Moves(%q): want a refusal, being no TUI", argv)
		}
	}
}

// Its daemon, what updates that, and any other app-server serve every session.
func TestShares(t *testing.T) {
	a := New(Config{Home: t.TempDir()})
	for argv, want := range map[string]bool{
		"codex app-server --managed-daemon":              true,
		"/opt/codex app-server daemon pid-update-loop":   true,
		"codex app-server":                               true,
		"codex --no-daemon":                              false,
		"codex exec fix it":                              false,
		"/opt/codex/codex --codex-run-as-fs-helper":      false,
		"/opt/codex/codex-code-mode-host --listen stdio": false,
		"/bin/zsh -lc make":                              false,
		"":                                               false,
	} {
		if got := a.Shares(strings.Fields(argv)); got != want {
			t.Errorf("Shares(%q) = %v", argv, got)
		}
	}
}

func TestStart(t *testing.T) {
	first := []string{"--no-daemon", "-c", "check_for_update_on_startup=false"}
	for _, tt := range []struct{ args, want []string }{
		{nil, nil},
		{[]string{"-m", "gpt", "hi"}, []string{"-m", "gpt", "hi"}},
		{[]string{"-m", "gpt", noDaemon, "--", noDaemon}, []string{"-m", "gpt", "--", noDaemon}},
	} {
		if got := Start(tt.args); !slices.Equal(got, slices.Concat(first, tt.want)) {
			t.Errorf("Start(%q) = %q, want %q after %q", tt.args, got, tt.want, first)
		}
	}
}

func TestOptionsAreNamedOnce(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range options {
		for _, name := range o.names {
			if seen[name] || o.use == 0 || (o.use == refuse) != (o.why != "") {
				t.Errorf("%s: %+v", name, o)
			}
			seen[name] = true
		}
	}
}
