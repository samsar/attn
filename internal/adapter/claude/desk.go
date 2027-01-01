package claude

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
)

// The chief of staff's desk on Claude Code, per Claude Code 2.1.304's
// options and settings (from its --help and its binary):
//   - --restricted removes the tools that run commands or code and
//     WebFetch, reads none of the user's settings files (managed settings
//     and --settings still apply), and confines file tools to the working
//     directory, the desk's home;
//   - --tools lists the desk's tools by name, so a tool a later Claude adds
//     is never granted unasked. WebSearch is among them and WebFetch isn't: a
//     search sends its words to the search's provider, where a page's address
//     could carry what the desk read of your agents to whoever serves it;
//   - --strict-mcp-config with --mcp-config gives it attn mcp alone;
//   - --settings is attn's file: attn's hooks so the board reads its
//     status, claude.ai connectors off, managed instruction files only,
//     auto memory off, the user's tui setting, so the desk scrolls (page
//     keys, the wheel) as their other sessions do, and permissions.ask
//     naming the tools attn mcp marks destructive (memory_forget), so Claude
//     asks the user before each call even where they allowed attn's other
//     tools (checked in 2.1.327's binary: "permissions.ask) forced this
//     prompt"), permissions.allow naming WebSearch, which it would ask
//     about each time, and permissions.deny naming its own instructions
//     (deskDenied);
//   - --system-prompt-file replaces Claude's prompt, and --name chief sets
//     its prompt box and title;
//   - --system-prompt-snapshot off keeps Claude from recording the prompt,
//     so a resumed desk sends the prompt and tool descriptions as they are
//     now rather than as recorded (checked through 2.1.307).
// --system-prompt-file is in 2.1.304's option table but hidden from
// --help, so it isn't promised: a test names it, and newer versions are
// rechecked for it, as for ResumeArgs' table.

// DeskVersion is the oldest Claude Code the desk runs on, the one whose
// options attn checked. Older or unknown versions are refused, since the
// desk's rules rest on options they may lack or read differently.
const DeskVersion = "2.1.304"

// toolWebSearch is Claude's name for its search of the web.
const toolWebSearch = "WebSearch"

// deskTools are the desk's built-in tools: file tools, skills, asking the
// user and searching the web, by Claude 2.1.304's names. Leaving out
// ToolSearch turns tool search off, so attn mcp's tools load directly.
var deskTools = []string{"Read", "Edit", "Write", "Glob", "Grep", "NotebookEdit", "Skill", "AskUserQuestion", toolWebSearch}

// deskDenied keeps the desk's file tools off its own instructions, which change only
// as the user accepts a change to them, and off Claude's own folder in its home, whose
// skills, agents and settings would instruct it too. A path is from the desk's home,
// and Edit's rules cover every tool that writes.
var deskDenied = []string{"Edit(prompt.md)", "Edit(prompt.local.md)", "Edit(.claude/**)", "Edit(CLAUDE.md)", "Edit(CLAUDE.local.md)", "Edit(.mcp.json)"}

// The desk's configuration files in its config folder, and its name.
const (
	deskPrompt   = "system-prompt.md"
	deskMCP      = "mcp.json"
	deskSettings = "settings.json"
	deskName     = "chief"
	// deskServer is attn mcp's name in the desk's MCP config, which Claude
	// names its tools by (mcp__attn__board).
	deskServer = "attn"
	// autoMemoryEnv turns auto memory off alongside the setting, a second
	// guard in case either is read differently.
	autoMemoryEnv = "CLAUDE_CODE_DISABLE_AUTO_MEMORY"
	// internalEnv marks a session attn starts for its own work, whose hooks
	// report nothing; the desk must not have it, so the board can read it.
	internalEnv = "ATTN_INTERNAL"
)

var (
	_ harness.Desk         = (*Adapter)(nil)
	_ harness.SessionTools = (*Adapter)(nil)
)

// Desk returns Claude's recipe for the desk. It is refused with a
// *harness.NoDesk for a Claude older than DeskVersion or of unknown
// version.
func (a *Adapter) Desk(spec harness.DeskSpec) (harness.DeskRecipe, error) {
	path, err := a.ClaudePath()
	if err != nil {
		return harness.DeskRecipe{}, fmt.Errorf("%w: %w", node.ErrCantStart, err)
	}
	if err := deskVersionOK(a.cachedInstalledVersion(path)); err != nil {
		return harness.DeskRecipe{}, err
	}
	return DeskRecipe(spec, userTUI(a.cfg.Settings))
}

// userTUI is the tui setting (Claude's renderer: fullscreen or default) in
// the user's settings file at path, or "" when it has none or can't be
// read. --restricted reads none of the user's settings, so the desk's file
// carries it.
func userTUI(path string) string {
	if path == "" {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var s struct {
		TUI string `json:"tui"`
	}
	if json.Unmarshal(b, &s) != nil {
		return ""
	}
	return s.TUI
}

// deskVersionOK refuses an installed version older than DeskVersion or
// unknown.
func deskVersionOK(version string) error {
	order, ok := model.CompareVersions(version, DeskVersion)
	switch {
	case !ok:
		return &harness.NoDesk{Reason: fmt.Sprintf("the chief needs Claude Code %s or later, the one whose options attn checked, and attn can't tell which this is: its install doesn't name its version",
			DeskVersion)}
	case order < 0:
		return &harness.NoDesk{Reason: fmt.Sprintf("the chief needs Claude Code %s or later, the one whose options attn checked, and this is %s: claude update installs the newest",
			DeskVersion, version)}
	}
	return nil
}

// DeskRecipe returns the desk's arguments, environment and three files for
// spec, with tui the user's renderer setting ("" for Claude's default).
func DeskRecipe(spec harness.DeskSpec, tui string) (harness.DeskRecipe, error) {
	mcp, err := mcpConfig(deskServer, spec.MCP)
	if err != nil {
		return harness.DeskRecipe{}, err
	}
	set, err := deskSettingsFile(tui, spec.MCP.Argv[0], spec.Ask)
	if err != nil {
		return harness.DeskRecipe{}, err
	}
	return harness.DeskRecipe{
		Args: DeskArgs(spec.Config),
		Env:  DeskEnv(spec.Env),
		Files: []harness.DeskFile{
			{Name: deskPrompt, Data: []byte(spec.Prompt)},
			{Name: deskMCP, Data: mcp},
			{Name: deskSettings, Data: set},
		},
	}, nil
}

// DeskArgs returns Claude's arguments for the desk, with its configuration
// in config. No --model: the desk runs on the user's default.
func DeskArgs(config string) []string {
	return []string{
		"--restricted",
		"--tools", strings.Join(deskTools, ","),
		"--strict-mcp-config", "--mcp-config", filepath.Join(config, deskMCP),
		"--settings", filepath.Join(config, deskSettings),
		"--system-prompt-file", filepath.Join(config, deskPrompt),
		"--system-prompt-snapshot", "off",
		"--name", deskName,
	}
}

// DeskEnv returns env as the desk gets it: as LaunchEnv gives it, minus
// ATTN_INTERNAL (which would silence its hooks), with auto memory off.
// LaunchEnv's scrub runs first, so it leaves the auto memory variable be.
func DeskEnv(env []string) []string {
	out := slices.DeleteFunc(slices.Clone(LaunchEnv(env)), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == internalEnv || name == autoMemoryEnv
	})
	return append(out, autoMemoryEnv+"=1")
}

// SessionTools returns an --mcp-config of attn mcp alone, and the arguments that
// add it to a session. Without --strict-mcp-config the person's own servers stay,
// and --allowedTools adds to what their settings allow. Both options take every
// argument up to the next option.
func (*Adapter) SessionTools(server string, mcp harness.Command, path string, allow []string) ([]byte, []string, error) {
	b, err := mcpConfig(server, mcp)
	if err != nil {
		return nil, nil, err
	}
	args := []string{"--mcp-config", path, "--allowedTools"}
	for _, name := range allow {
		args = append(args, "mcp__"+server+"__"+name)
	}
	return b, args, nil
}

// mcpConfig returns an --mcp-config of attn mcp alone, named server, by
// absolute path with its arguments and ATTN_HOME from its environment.
func mcpConfig(name string, mcp harness.Command) ([]byte, error) {
	if len(mcp.Argv) == 0 || !filepath.IsAbs(mcp.Argv[0]) {
		return nil, fmt.Errorf("attn mcp needs attn's absolute path, not %q", mcp.Argv)
	}
	type server struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	env := map[string]string{}
	for _, kv := range mcp.Env {
		if name, value, ok := strings.Cut(kv, "="); ok {
			env[name] = value
		}
	}
	cfg := map[string]map[string]server{"mcpServers": {name: {Command: mcp.Argv[0], Args: mcp.Argv[1:], Env: env}}}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("write attn mcp's config: %w", err)
	}
	return append(b, '\n'), nil
}

// deskSettingsFile returns the desk's --settings: claude.ai connectors off,
// only the organization's managed instruction files (the user's and the
// project's dropped), auto memory off, the user's tui when set, searches of
// the web allowed, each of attn mcp's tools in ask always asked, and attn's
// hooks as attn install writes them.
func deskSettingsFile(tui, attn string, ask []string) ([]byte, error) {
	type permissions struct {
		Allow []string `json:"allow"`
		Ask   []string `json:"ask"`
		Deny  []string `json:"deny"`
	}
	asked := make([]string, 0, len(ask))
	for _, name := range ask {
		asked = append(asked, "mcp__"+deskServer+"__"+name)
	}
	base, err := json.MarshalIndent(struct {
		DisableClaudeAiConnectors bool        `json:"disableClaudeAiConnectors"`
		InstructionFiles          string      `json:"instructionFiles"`
		AutoMemoryEnabled         bool        `json:"autoMemoryEnabled"`
		TUI                       string      `json:"tui,omitempty"`
		Permissions               permissions `json:"permissions"`
	}{DisableClaudeAiConnectors: true, InstructionFiles: "managed-only", TUI: tui, Permissions: permissions{Allow: []string{toolWebSearch}, Ask: asked, Deny: deskDenied}}, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("write the desk's settings: %w", err)
	}
	b, err := hookfile.AddHooks(append(base, '\n'), SettingsHooks(attn))
	if err != nil {
		return nil, fmt.Errorf("write the desk's settings: %w", err)
	}
	return b, nil
}
