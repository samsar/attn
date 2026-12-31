package claude

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/hookfile"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// adapterWith returns an Adapter at /opt/test/claude, modified by cfg.
func adapterWith(t *testing.T, cfg func(*Config)) *Adapter {
	t.Helper()
	c := Config{ClaudeBin: "/opt/test/claude", ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
	if cfg != nil {
		cfg(&c)
	}
	return New(c)
}

func TestHarnessCore(t *testing.T) {
	a := adapterWith(t, nil)
	if a.ID() != "claude" || a.Name() != "Claude Code" {
		t.Errorf("ID %q, Name %q", a.ID(), a.Name())
	}
	want := []string{"hooks", "transcripts", "end", "arguments", "usage", "versions", "desk", "tokens", "restart", "move", "reply"}
	if got := harness.Capabilities(a); !slices.Equal(got, want) {
		t.Errorf("capabilities %v, want %v", got, want)
	}
	if why := model.HarnessWordsOf(a.ID()).NoReply; why != "" {
		t.Errorf("attn replies to it, and yet says it doesn't: %s", why)
	}
}

// A run starts the poll's claude with the arguments asked for, or with
// those for a resume or a fresh begin, in the requested environment as
// Claude gets it.
func TestLaunch(t *testing.T) {
	env := []string{"HOME=/Users/test", "CLAUDE_CODE_USE_BEDROCK=1"}
	nested := append(slices.Clone(env), "CLAUDECODE=1")
	for _, tt := range []struct {
		name    string
		spec    node.RunSpec
		argv    []string
		wantEnv []string
	}{
		{"a new one", node.RunSpec{Args: []string{"--model", "opus", "fix the parser"}, Env: env},
			[]string{"/opt/test/claude", "--model", "opus", "fix the parser"}, env},
		{"a resume", node.RunSpec{Args: []string{"--model", "opus", "fix the parser"}, Resume: "s1", Env: env},
			[]string{"/opt/test/claude", "--resume", "s1", "--model", "opus"}, env},
		{"begun afresh", node.RunSpec{Args: []string{"-c", "--model", "opus"}, Begin: "s1", Env: env},
			[]string{"/opt/test/claude", "--session-id", "s1", "--model", "opus"}, env},
		{"begun with a first message", node.RunSpec{Args: []string{"--model", "opus"}, Begin: "s1", Prompt: "--fix the\nparser", Env: env},
			[]string{"/opt/test/claude", "--session-id", "s1", "--model", "opus", "--", "--fix the\nparser"}, env},
		{"begun with a first message after options that take all they can",
			node.RunSpec{Args: []string{"--mcp-config", "/h/t-1.json", "--allowedTools", "mcp__attn-task__card"}, Begin: "s1", Prompt: "fix the parser", Env: env},
			[]string{"/opt/test/claude", "--session-id", "s1", "--mcp-config", "/h/t-1.json", "--allowedTools", "mcp__attn-task__card", "--", "fix the parser"}, env},
		{"a new one with a first message", node.RunSpec{Prompt: "fix the parser", Env: env},
			[]string{"/opt/test/claude", "--", "fix the parser"}, env},
		{"a resume, which has its first message", node.RunSpec{Args: []string{"--model", "opus"}, Resume: "s1", Prompt: "fix the parser", Env: env},
			[]string{"/opt/test/claude", "--resume", "s1", "--model", "opus"}, env},
		{"asked from inside a session", node.RunSpec{Env: nested},
			[]string{"/opt/test/claude"}, []string{"HOME=/Users/test"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd, err := adapterWith(t, nil).Launch(tt.spec)
			if err != nil || !slices.Equal(cmd.Argv, tt.argv) || !slices.Equal(cmd.Env, tt.wantEnv) {
				t.Errorf("Launch = %+v, %v; want argv %q, env %q", cmd, err, tt.argv, tt.wantEnv)
			}
		})
	}
	none := adapterWith(t, func(c *Config) {
		c.ClaudeBin = ""
		c.LookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	})
	if _, err := none.Launch(node.RunSpec{}); !errors.Is(err, node.ErrCantStart) || !errors.Is(err, ErrClaudeNotFound) {
		t.Errorf("without a claude: %v, want ErrCantStart and ErrClaudeNotFound", err)
	}
}

func TestMatches(t *testing.T) {
	a := adapterWith(t, nil)
	for _, tt := range []struct {
		argv []string
		want bool
	}{
		{[]string{"claude"}, true},
		{[]string{"/Users/test/.local/bin/claude", "--resume", "s1"}, true},
		{[]string{"claude", "", "", ""}, true}, // npm's, its title written over its arguments
		{[]string{"node", "--no-warnings", "/opt/homebrew/bin/claude", "--model", "opus"}, true},
		{[]string{"bun", "/Users/test/.bun/bin/claude"}, true},
		{[]string{"node", "/Users/test/projects/attn/server.js"}, false},
		{[]string{"node"}, false},
		{[]string{"opencode", "--session", "ses_1"}, false},
		{nil, false},
	} {
		if got := a.Matches(tt.argv); got != tt.want {
			t.Errorf("Matches(%q) = %v, want %v", tt.argv, got, tt.want)
		}
	}
}

// Hook installation is read from Claude's settings, reread when the file
// changes.
func TestHooksInstalled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	a := adapterWith(t, func(c *Config) { c.Settings = path })
	if a.HooksInstalled() {
		t.Error("installed without a settings file")
	}
	hooks := make([]hookfile.Hook, 0, len(Hooks))
	for _, h := range Hooks {
		hooks = append(hooks, hookfile.Hook{Event: h.Event, Command: HookCommand(h.Event), Async: h.Async, Timeout: h.Timeout})
	}
	installed, err := hookfile.AddHooks(nil, hooks)
	if err != nil {
		t.Fatal(err)
	}
	write := func(b []byte, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	t1 := time.Now().Add(-time.Hour)
	write(installed, t1)
	if !a.HooksInstalled() {
		t.Error("not installed once the settings run attn's hooks")
	}
	write([]byte(`{"disableAllHooks":true}`), t1.Add(time.Minute))
	if a.HooksInstalled() {
		t.Error("installed with hooks turned off")
	}
	if adapterWith(t, nil).HooksInstalled() {
		t.Error("installed with no settings file named")
	}
}

// A user-started Claude is ended by SIGTERM and waited for as long as its
// shutdown may take, its SessionEnd budget unknown.
func TestEnd(t *testing.T) {
	if sig, wait := adapterWith(t, nil).End(); sig != syscall.SIGTERM || wait != 75*time.Second {
		t.Errorf("End = %v, %v; want SIGTERM, 75s", sig, wait)
	}
}

// A resume carries a Claude's own options, no prompt, and nothing naming
// another conversation.
func TestCarried(t *testing.T) {
	a := adapterWith(t, nil)
	for _, tt := range []struct{ argv, want []string }{
		{[]string{"claude", "--model", "opus", "-c", "fix the parser"}, []string{"--model", "opus"}},
		{[]string{"node", "--no-warnings", "/opt/homebrew/bin/claude", "--resume", "s1", "--effort", "high"}, []string{"--effort", "high"}},
		{[]string{"claude"}, nil},
	} {
		if got := a.Carried(tt.argv); !slices.Equal(got, tt.want) {
			t.Errorf("Carried(%q) = %q, want %q", tt.argv, got, tt.want)
		}
	}
}

// A Claude started by another session's command carries that session's
// variables, which no Claude attn starts gets; any other Claude carries
// none.
func TestInherited(t *testing.T) {
	a := adapterWith(t, nil)
	own := []string{"HOME=/Users/test", "CLAUDE_CODE_SSE_PORT=1234", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_CUSTOM_OAUTH_URL=https://example.invalid"}
	if got := a.Inherited(own); got != nil {
		t.Errorf("Inherited of a Claude you started = %q, want none", got)
	}
	nested := append(slices.Clone(own), "CLAUDECODE=1", "CLAUDE_PID=4242")
	if got, want := a.Inherited(nested), []string{"CLAUDE_CODE_SSE_PORT", "CLAUDE_CODE_USE_BEDROCK", "CLAUDECODE", "CLAUDE_PID"}; !slices.Equal(got, want) {
		t.Errorf("Inherited of a Claude a session started = %q, want %q", got, want)
	}
}

// Claude's usage cache is reread only when its file changes; a missing
// file says so.
func TestReadUsage(t *testing.T) {
	path := globalConfigWith(t, func(map[string]any) {})
	a := adapterWith(t, func(c *Config) { c.UsageFile, c.ConfigDir = path, "/Users/test/link/../.claude/" })
	// The account's key is the folder as given: worked out anew, it would
	// part the samples kept so far from those to come.
	if a.ConfigDir() != "/Users/test/link/../.claude/" {
		t.Errorf("ConfigDir %q", a.ConfigDir())
	}
	if a.UsageFile() != path || a.RefetchesAfter() != time.Minute {
		t.Errorf("UsageFile %q, RefetchesAfter %v", a.UsageFile(), a.RefetchesAfter())
	}
	u, fresh, err := a.ReadUsage()
	if err != nil || !fresh || u.State != model.UsageCached || len(u.Limits) != 1 {
		t.Fatalf("first read: %+v, %v, %v", u, fresh, err)
	}
	if u, fresh, err := a.ReadUsage(); err != nil || fresh || !reflect.DeepEqual(u, harness.Usage{}) {
		t.Errorf("unchanged: %+v, %v, %v; want nothing read", u, fresh, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, fresh, err := a.ReadUsage(); err != nil || !fresh {
		t.Errorf("changed: %v, %v; want it read", fresh, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if u, fresh, err := a.ReadUsage(); !errors.Is(err, fs.ErrNotExist) || fresh || len(u.Limits) != 1 {
		t.Errorf("gone: %+v, %v, %v; want ErrNotExist beside the limit", u, fresh, err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, fresh, err := a.ReadUsage(); err != nil || !fresh {
		t.Errorf("back: %v, %v; want it read again", fresh, err)
	}
}

func TestHarnessTranscripts(t *testing.T) {
	a := adapterWith(t, nil)
	tr, err := a.Read(t.Context(), node.TranscriptQuery{Harness: ID, SessionID: "00000000-0000-4000-8000-000000000001", Cwd: "/Users/test/p"})
	if err != nil || !tr.Missing {
		t.Errorf("Read = %+v, %v; want it missing", tr, err)
	}
	w, err := a.Work(t.Context(), node.WorkQuery{Harness: ID, SessionID: "00000000-0000-4000-8000-000000000001", Cwd: "/Users/test/p"})
	if err != nil || !w.Missing {
		t.Errorf("Work = %+v, %v; want it missing", w, err)
	}
}
