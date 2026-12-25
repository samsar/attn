package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// errandSpec returns an errand spec for the chief's config in a test home.
func errandSpec() harness.ErrandSpec {
	return harness.ErrandSpec{
		Dir:    "/Users/test/.attn/chief-config/claude/errand",
		Prompt: "/Users/test/.attn/chief-config/claude/card-errand.md",
		Schema: []byte(`{"type":"object"}`),
		Packet: []byte("the card, its events and its transcript\n"),
		Size:   harness.ErrandUsual, MaxTurns: 3, MaxBudgetUSD: 0.3, Timeout: 2 * time.Minute,
	}
}

// claudeAt returns a claude in a temporary folder named for version, as
// Claude's installs are.
func claudeAt(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "versions", version)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "claude")
	if err := os.Symlink(file, bin); err != nil {
		t.Fatal(err)
	}
	return bin
}

// The errand's arguments on Claude 2.1.304, each as Claude's options table
// declares it, including --max-turns and --system-prompt-file, hidden from
// --help. The packet is never on the command line.
func TestErrandArgsAreClaude2_1_304s(t *testing.T) {
	spec := errandSpec()
	want := []string{
		"-p",
		"--output-format", "json",
		"--json-schema", `{"type":"object"}`,
		"--model", "sonnet",
		"--tools", "",
		"--safe-mode",
		"--strict-mcp-config",
		"--settings", `{"disableAllHooks":true,"apiKeyHelper":""}`,
		"--no-session-persistence",
		"--max-turns", "3",
		"--max-budget-usd", "0.3",
		"--system-prompt-file", "/Users/test/.attn/chief-config/claude/card-errand.md",
	}
	got := ErrandArgs(spec)
	if !slices.Equal(got, want) {
		t.Errorf("args %q\nwant %q", got, want)
	}
	for _, hidden := range []string{"--max-turns", "--system-prompt-file"} {
		if !slices.Contains(got, hidden) {
			t.Errorf("the recipe lost %s, hidden from 2.1.304's --help", hidden)
		}
	}
	if slices.ContainsFunc(got, func(a string) bool { return strings.Contains(a, string(spec.Packet[:10])) }) {
		t.Error("the packet is on the command line")
	}
}

// Each size of errand keeps the model it has always run on.
func TestErrandModels(t *testing.T) {
	for size, want := range map[harness.ErrandSize]string{harness.ErrandUsual: "sonnet", harness.ErrandSmall: "haiku"} {
		spec := errandSpec()
		spec.Size = size
		args := ErrandArgs(spec)
		if i := slices.Index(args, "--model"); i < 0 || args[i+1] != want || (*Adapter)(nil).ErrandModel(size) != want {
			t.Errorf("a %s errand runs with %q, on %q; want %s", size, args, (*Adapter)(nil).ErrandModel(size), want)
		}
	}
}

// An errand's environment is the daemon's without an API key or token,
// which would bill it, or the switch that turns structured outputs off,
// and marked as attn's own work.
func TestErrandEnv(t *testing.T) {
	env := []string{"HOME=/Users/test", "ANTHROPIC_API_KEY=sk-ant-x", "ANTHROPIC_AUTH_TOKEN=t", "PATH=/usr/bin",
		"CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS=1", "ATTN_INTERNAL=0"}
	want := []string{"HOME=/Users/test", "PATH=/usr/bin", "ATTN_INTERNAL=1"}
	if got := ErrandEnv(env); !slices.Equal(got, want) {
		t.Errorf("env %q, want %q", got, want)
	}
}

// The run is claude -p with the recipe in the errand's folder, the packet
// on stdin. Its result's numbers and answer are read, never its text; a
// failure Claude reports in a result while exiting non-zero reads as that
// result; anything else is described in attn's words.
func TestErrand(t *testing.T) {
	success := `{"type":"result","subtype":"success","is_error":false,"num_turns":2,"total_cost_usd":0.041,` +
		`"result":"the model's words","usage":{"input_tokens":120,"cache_creation_input_tokens":9000,"cache_read_input_tokens":4000,"output_tokens":700},` +
		`"structured_output":{"stands":"tests pass"}}`
	maxTurns := `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":3,"total_cost_usd":0.09,"usage":{"input_tokens":30000,"output_tokens":900}}`
	for _, tt := range []struct {
		name    string
		out     []byte
		err     error
		want    harness.ErrandResult
		wantErr string
	}{
		{name: "an answer", out: []byte(success), want: harness.ErrandResult{
			Subtype: "success", Turns: 2, CostUSD: 0.041, TokensIn: 9120, TokensOut: 700, TokensCached: 4000,
			Output: []byte(`{"stands":"tests pass"}`),
		}},
		{name: "a line before the result", out: []byte("note\n" + success + "\n"), want: harness.ErrandResult{
			Subtype: "success", Turns: 2, CostUSD: 0.041, TokensIn: 9120, TokensOut: 700, TokensCached: 4000,
			Output: []byte(`{"stands":"tests pass"}`),
		}},
		{name: "its turns spent, exiting 1", err: &procutil.ExitError{Code: 1, Stdout: []byte(maxTurns)}, want: harness.ErrandResult{
			Subtype: "error_max_turns", Failed: true, Turns: 3, CostUSD: 0.09, TokensIn: 30000, TokensOut: 900,
		}},
		{name: "garbage", out: []byte("not json at all"), wantErr: "claude -p printed no result attn can read"},
		{name: "another kind of JSON", out: []byte(`{"type":"system"}`), wantErr: "claude -p printed no result attn can read"},
		{name: "a non-zero exit with no result", err: &procutil.ExitError{Code: 3, Stderr: "your org's secret"}, wantErr: "claude -p exited with status 3"},
		{name: "past its time", err: procutil.ErrTimeout, wantErr: "claude -p ran past its time, and was stopped"},
		{name: "a flood", err: procutil.ErrOutputTooLarge, wantErr: "claude -p printed more than 1024 KiB, and was stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var ran procutil.Cmd
			a := adapterWith(t, func(c *Config) {
				c.ClaudeBin = claudeAt(t, "2.1.304")
				c.Env = []string{"HOME=/Users/test", "ANTHROPIC_API_KEY=sk-ant-x"}
				c.Run = func(_ context.Context, cmd procutil.Cmd) ([]byte, error) {
					ran = cmd
					return tt.out, tt.err
				}
			})
			got, err := a.Errand(t.Context(), errandSpec())
			switch {
			case tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr):
				t.Errorf("err %v, want %q", err, tt.wantErr)
			case tt.wantErr == "" && err != nil:
				t.Errorf("err %v", err)
			case tt.wantErr == "" && !sameResult(got, tt.want):
				t.Errorf("result %+v\nwant %+v", got, tt.want)
			}
			if !slices.Equal(ran.Args, ErrandArgs(errandSpec())) || ran.Dir != errandSpec().Dir || string(ran.Stdin) != string(errandSpec().Packet) ||
				ran.Timeout != 2*time.Minute || !slices.Equal(ran.Env, []string{"HOME=/Users/test", "ATTN_INTERNAL=1"}) {
				t.Errorf("ran %+v", ran)
			}
		})
	}
}

func sameResult(a, b harness.ErrandResult) bool {
	return string(a.Output) == string(b.Output) && a.Subtype == b.Subtype && a.Failed == b.Failed && a.Turns == b.Turns &&
		a.CostUSD == b.CostUSD && a.TokensIn == b.TokensIn && a.TokensOut == b.TokensOut && a.TokensCached == b.TokensCached
}

// A Claude older than the checked version runs no errand; no claude is the
// node's can't-start.
func TestErrandRefused(t *testing.T) {
	a := adapterWith(t, func(c *Config) { c.ClaudeBin = claudeAt(t, "2.1.303") })
	if _, err := a.Errand(t.Context(), errandSpec()); !errors.As(err, new(*harness.NoDesk)) {
		t.Errorf("Claude 2.1.303: %v, want a refusal", err)
	}
	if err := a.CanRunErrands(); !errors.As(err, new(*harness.NoDesk)) {
		t.Errorf("CanRunErrands on Claude 2.1.303: %v, want a refusal", err)
	}
	if err := adapterWith(t, func(c *Config) { c.ClaudeBin = claudeAt(t, "2.1.305") }).CanRunErrands(); err != nil {
		t.Errorf("CanRunErrands on Claude 2.1.305: %v", err)
	}
	a = adapterWith(t, func(c *Config) {
		c.ClaudeBin = ""
		c.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	})
	if _, err := a.Errand(t.Context(), errandSpec()); !errors.Is(err, node.ErrCantStart) {
		t.Errorf("no claude: %v, want ErrCantStart", err)
	}
}

// An errand keeps the model Claude says answered, never the alias it was
// asked for, nor anything that isn't a model's name.
func TestErrandModel(t *testing.T) {
	for usage, want := range map[string]string{
		`{"claude-haiku-4-5-20251001":{"inputTokens":10}}`: "claude-haiku-4-5-20251001",
		`{"claude-sonnet-5-5":{},"claude-haiku-5-5":{}}`:   "claude-haiku-5-5",
		`{}`:                     "",
		`{"Haiku; rm -rf /":{}}`: "",
		`{"claude-opus-5-5[1m]":{"inputTokens":1}}`: "claude-opus-5-5[1m]",
	} {
		out := `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"modelUsage":` + usage + `,"structured_output":{}}`
		r, err := parseErrand([]byte(out))
		if err != nil || r.Model != want {
			t.Errorf("modelUsage %s: %q, %v; want %q", usage, r.Model, err, want)
		}
	}
}
