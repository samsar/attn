package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// The chief of staff's errands on Claude Code: claude -p answering in JSON
// by --json-schema, per Claude Code 2.1.304's options (from its --help and
// its binary):
//   - --output-format json prints one result: its subtype (success,
//     error_max_turns, error_max_budget_usd,
//     error_max_structured_output_retries, error_during_execution),
//     is_error, num_turns, total_cost_usd, usage and structured_output.
//     The answer comes through a StructuredOutput tool Claude adds for
//     --json-schema after --tools applies, so --tools "" removes every
//     other tool and keeps it;
//   - --safe-mode and --strict-mcp-config load nothing of the user's (no
//     CLAUDE.md, skills, plugins, hooks or MCP servers), and --settings
//     turns hooks off. In -p an invalid settings file is silently ignored,
//     so safety rests on --tools "", --safe-mode and ATTN_INTERNAL=1, never
//     on --settings;
//   - --safe-mode leaves auth alone (2.1.305 still reads an apiKeyHelper
//     from merged settings), so --settings sets an empty one, which Claude
//     takes as none: errands bill the user's Claude plan, never a helper's
//     API key (a managed apiKeyHelper, above --settings, still applies);
//   - --no-session-persistence saves no session; --max-turns,
//     --max-budget-usd and attn's timeout bound it;
//   - --system-prompt-file replaces Claude's prompt with attn's.
// --max-turns and --system-prompt-file are hidden from --help, so the
// desk's version check applies to errands too, and a test names each.

// Bounds on what an errand prints: one JSON result, its answer a few KiB.
const (
	maxErrandStdout = 1 << 20
	maxErrandStderr = 64 << 10
)

// errandEnvDropped are variables an errand never gets: an API key or token
// would bill errands to it instead of the user's Claude plan, and turning
// structured outputs off would leave the schema to retries alone.
var errandEnvDropped = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_DISABLE_STRUCTURED_OUTPUTS"}

// errandSettings turns every hook off and blanks any user apiKeyHelper,
// for the same reason as errandEnvDropped.
const errandSettings = `{"disableAllHooks":true,"apiKeyHelper":""}`

var _ harness.Errands = (*Adapter)(nil)

// CanRunErrands refuses, with a *harness.NoDesk, a Claude older than
// DeskVersion or of unknown version, as Desk does: errands use 2.1.304's
// options.
func (a *Adapter) CanRunErrands() error {
	_, err := a.errandClaude()
	return err
}

func (a *Adapter) errandClaude() (string, error) {
	path, err := a.ClaudePath()
	if err != nil {
		return "", fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	return path, deskVersionOK(a.cachedInstalledVersion(path))
}

// ErrandModel is the alias of the model errands of size run on, which follows
// Claude's newest of that kind.
func (*Adapter) ErrandModel(size harness.ErrandSize) string { return errandModel(size) }

func errandModel(size harness.ErrandSize) string {
	if size == harness.ErrandSmall {
		return "haiku"
	}
	return "sonnet"
}

// Errand runs one errand with attn's claude, in the environment ErrandEnv
// makes, with spec's packet on stdin.
func (a *Adapter) Errand(ctx context.Context, spec harness.ErrandSpec) (harness.ErrandResult, error) {
	path, err := a.errandClaude()
	if err != nil {
		return harness.ErrandResult{}, err
	}
	out, err := a.cfg.Run(ctx, procutil.Cmd{
		Path:      path,
		Args:      ErrandArgs(spec),
		Env:       ErrandEnv(a.env),
		Dir:       spec.Dir,
		Stdin:     spec.Packet,
		Timeout:   spec.Timeout,
		MaxStdout: maxErrandStdout,
		MaxStderr: maxErrandStderr,
	})
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		// Claude reports its own failures (turns or budget spent) in its result
		// while exiting non-zero; the result says what it spent.
		if r, perr := parseErrand(exit.Stdout); perr == nil {
			return r, nil
		}
		return harness.ErrandResult{}, fmt.Errorf("claude -p exited with status %d", exit.Code)
	}
	if err != nil && !errors.Is(err, procutil.ErrOutputLeftOpen) {
		return harness.ErrandResult{}, errandFailed(err)
	}
	return parseErrand(out)
}

// ErrandArgs returns Claude's arguments for spec: print mode, JSON result,
// the schema, the model, no tools, nothing of the user's, no hooks or API
// key helper, no saved session, its bounds and attn's prompt. The packet is
// never among them.
func ErrandArgs(spec harness.ErrandSpec) []string {
	return []string{
		"-p",
		"--output-format", "json",
		"--json-schema", string(spec.Schema),
		"--model", errandModel(spec.Size),
		"--tools", "",
		"--safe-mode",
		"--strict-mcp-config",
		"--settings", errandSettings,
		"--no-session-persistence",
		"--max-turns", strconv.Itoa(spec.MaxTurns),
		"--max-budget-usd", strconv.FormatFloat(spec.MaxBudgetUSD, 'f', -1, 64),
		"--system-prompt-file", spec.Prompt,
	}
}

// ErrandEnv returns env, the daemon's, scrubbed of session identity and
// errandEnvDropped, and marked as attn's own work (ATTN_INTERNAL=1): its
// hooks report nothing, and Claude lists it as a print session, which the
// board hides.
func ErrandEnv(env []string) []string {
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == internalEnv || slices.Contains(errandEnvDropped, name)
	})
	return append(out, internalEnv+"=1")
}

// errandFailed says in attn's words why an errand gave no result, never
// with Claude's stderr, which may quote the user's settings or the API's
// answer.
func errandFailed(err error) error {
	switch {
	case errors.Is(err, procutil.ErrTimeout):
		return errors.New("claude -p ran past its time, and was stopped")
	case errors.Is(err, procutil.ErrOutputTooLarge):
		return fmt.Errorf("claude -p printed more than %d KiB, and was stopped", maxErrandStdout>>10)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("claude -p was stopped: %w", context.Canceled)
	}
	// The error would name claude's path, which errors leave out.
	return errors.New("claude -p couldn't start")
}

// errandOutput is the part of claude -p's JSON result attn reads, never the
// result's text.
type errandOutput struct {
	Type         string  `json:"type"`
	Subtype      string  `json:"subtype"`
	IsError      bool    `json:"is_error"`
	NumTurns     int     `json:"num_turns"`
	TotalCostUSD float64 `json:"total_cost_usd"`
	Usage        struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
	ModelUsage       map[string]json.RawMessage `json:"modelUsage"`
	StructuredOutput json.RawMessage            `json:"structured_output"`
}

var errErrandNoResult = errors.New("claude -p printed no result attn can read")

// answeredBy is the model an errand ran on, as Claude names it in
// modelUsage, which an alias (--model haiku) doesn't say: the first by
// name where Claude used more than one, "" where it names none or one
// that isn't a model's name.
func answeredBy(usage map[string]json.RawMessage) string {
	names := slices.Sorted(maps.Keys(usage))
	if len(names) == 0 || !modelName.MatchString(names[0]) {
		return ""
	}
	return names[0]
}

// modelName is the shape of a model's name: claude-haiku-4-5-20251001.
var modelName = regexp.MustCompile(`^[a-z0-9][a-z0-9.\[\]-]{0,63}$`)

// parseErrand reads claude -p's JSON result from its whole output, or its
// last line if anything came before. TokensIn counts fresh input including
// cache writes; TokensCached counts cache reads.
func parseErrand(out []byte) (harness.ErrandResult, error) {
	out = bytes.TrimSpace(out)
	var o errandOutput
	if err := json.Unmarshal(out, &o); err != nil || o.Type != "result" {
		last := out[bytes.LastIndexByte(out, '\n')+1:]
		if err := json.Unmarshal(last, &o); err != nil || o.Type != "result" {
			return harness.ErrandResult{}, errErrandNoResult
		}
	}
	r := harness.ErrandResult{
		Subtype: o.Subtype, Model: answeredBy(o.ModelUsage), Failed: o.IsError, Turns: o.NumTurns, CostUSD: o.TotalCostUSD,
		TokensIn:     o.Usage.InputTokens + o.Usage.CacheCreationInputTokens,
		TokensOut:    o.Usage.OutputTokens,
		TokensCached: o.Usage.CacheReadInputTokens,
	}
	if len(o.StructuredOutput) > 0 && !bytes.Equal(o.StructuredOutput, []byte("null")) {
		r.Output = o.StructuredOutput
	}
	return r, nil
}
