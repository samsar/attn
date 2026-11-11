package claude

import (
	"path/filepath"
	"slices"
	"strings"
)

// Resuming a conversation attn hosts: claude --resume <session> in its
// folder, with the arguments it started with minus those that can't go
// with a resume. Claude parses its command line with commander, and this
// parses it as Claude Code 2.1.296 does, from the options its binary
// declares: what each takes, and which name another conversation, start a
// fresh one, or only mean something at first start.

// arity is what one of Claude's options takes after it.
type arity int

const (
	flag     arity = iota // nothing
	required              // the next argument, whatever it is
	optional              // the next argument, unless it is an option
	variadic              // the next argument, then each that isn't an option
)

// takes maps every name of each of Claude's value-taking options to what
// it takes. An option missing here is a flag; one a later Claude adds that
// does take a value has it read as a prompt and dropped with the prompts.
var takes = byName(map[arity][]string{
	optional: {
		"-d", "--debug", "--prompt-suggestions", "-r", "--resume", "--from-pr", "-w", "--worktree",
		"--teleport", "--cloud", "--remote", "--remote-control", "--rc",
	},
	variadic: {
		"--allowedTools", "--allowed-tools", "--tools", "--disallowedTools", "--disallowed-tools", "--mcp-config",
		"--betas", "--add-dir", "--file", "--channels", "--dangerously-load-development-channels",
	},
	required: {
		"--debug-file", "--output-format", "--json-schema", "--input-format", "--thinking", "--thinking-display",
		"--max-thinking-tokens", "--max-turns", "--max-budget-usd", "--task-budget",
		"--permission-prompt-tool", "--permission-prompts", "--system-prompt", "--system-prompt-file",
		"--append-system-prompt", "--append-system-prompt-file", "--system-prompt-snapshot",
		"--append-subagent-system-prompt", "--append-subagent-system-prompt-file", "--plan-mode-instructions",
		"--permission-mode", "--inherit-permission-mode", "--watch-artifact", "--watch-artifact-no-autoreact",
		"--prefill", "--prefill-b64", "--deep-link-repo", "--deep-link-last-fetch", "--deep-link-cwd-b64",
		"--resume-session-at", "--resume-drops-turn", "--rewind-files",
		"--model", "--effort", "--agent", "--fallback-model", "--workload", "--settings", "--client-data-url",
		"--managed-settings", "--project-config-root", "--session-id", "-n", "--name", "--agents",
		"--setting-sources", "--plugin-dir", "--plugin-dir-no-mcp", "--plugin-url",
		"--advisor", "--autocompact", "--proactivity", "--messaging-socket-path",
		"--agent-id", "--agent-name", "--team-name", "--agent-color", "--parent-session-id", "--teammate-mode",
		"--agent-type", "--sdk-url", "--forward-home-settings", "--attach-serve", "--environment", "--pool",
		"--correlation-id", "--ref", "--on-branch", "--remote-control-session-name-prefix",
	},
})

// conflicts are the options a resume drops, by every name: those naming
// another conversation or a copy (--continue, --resume, --session-id,
// --fork-session, --from-pr, --teleport, --cloud, --remote); those that
// only meant something at first start (a drafted prompt, a deep link's
// folder, a truncated or rewound resume, a new worktree); those that start
// it outside attn's pane (--bg, an SDK spare, the desktop app); and
// --print, with the options only --print reads.
var conflicts = byName(map[bool][]string{true: {
	"-c", "--continue", "-r", "--resume", "--session-id", "--fork-session", "--from-pr", "--teleport",
	"--cloud", "--remote", "--attach-serve", "--environment", "--pool", "--correlation-id", "--ref",
	"--on-branch", "--forward-home-settings",
	"--prefill", "--prefill-b64", "--deep-link-origin", "--deep-link-repo", "--deep-link-last-fetch", "--deep-link-cwd-b64",
	"--resume-session-at", "--resume-drops-turn", "--rewind-files", "--reply-on-resume",
	"-w", "--worktree", "--tmux", "--bg", "--background", "--await-claim", "--desktop",
	"-p", "--print", "--output-format", "--input-format", "--json-schema", "--include-partial-messages",
	"--include-hook-events", "--replay-user-messages", "--forward-subagent-text", "--no-session-persistence",
	"--max-turns", "--max-budget-usd", "--max-thinking-tokens", "--permission-prompt-tool", "--workload",
	"--append-subagent-system-prompt", "--append-subagent-system-prompt-file",
}})

// byName inverts m, mapping each name to its key.
func byName[V comparable](m map[V][]string) map[string]V {
	out := map[string]V{}
	for v, names := range m {
		for _, name := range names {
			out[name] = v
		}
	}
	return out
}

// ResumeArgs returns args, the arguments a run started with, as a resume
// carries them: every option with its value except those that conflict,
// and no prompts, which Claude would submit again. Everything after "--"
// is a prompt.
func ResumeArgs(args []string) []string {
	var out []string
	for i := 0; i < len(args); {
		if args[i] == "--" {
			break
		}
		if !isOption(args[i]) {
			i++ // a prompt
			continue
		}
		names, n := option(args[i:])
		if !slices.ContainsFunc(names, func(name string) bool { return conflicts[name] }) {
			out = append(out, args[i:i+n]...)
		}
		i += n
	}
	return out
}

// jsRuntimes run Claude from its script; Claude's own arguments follow the
// script.
var jsRuntimes = map[string]bool{"node": true, "nodejs": true, "bun": true}

// CommandArgs returns Claude's own arguments in argv: those after the
// executable for the native install, or after the script, skipping runtime
// options, for a Claude a JavaScript runtime runs. npm's install under node
// can be read only before Claude sets its title, which overwrites its
// arguments (platform.ErrArgsOverwritten).
func CommandArgs(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	if !jsRuntimes[filepath.Base(argv[0])] {
		return argv[1:]
	}
	for i, a := range argv[1:] {
		if !isOption(a) {
			return argv[i+2:]
		}
	}
	return nil
}

// Resume returns Claude's arguments to resume conversation session with
// carried, from ResumeArgs.
func Resume(session string, carried []string) []string {
	return append([]string{"--resume", session}, carried...)
}

// Begin returns Claude's arguments to begin conversation session afresh
// under its own id, with carried from ResumeArgs. Claude Code 2.1.299
// refuses --session-id for a conversation whose transcript already exists
// in the folder's project, so it never restarts one that had begun there.
func Begin(session string, carried []string) []string {
	return append([]string{"--session-id", session}, carried...)
}

// option parses the option args begins with as commander does: the
// options it names (several for combined short flags, -pc), and how many
// arguments it takes, its own included.
func option(args []string) ([]string, int) {
	a := args[0]
	if name, _, inline := strings.Cut(a, "="); strings.HasPrefix(a, "--") && inline {
		// A value after "=" is the option's only one, a variadic's too.
		return []string{name}, 1
	}
	if strings.HasPrefix(a, "--") || len(a) == 2 || takes[a] != flag || conflicts[a] {
		return []string{a}, valuesLen(args)
	}
	// Combined short options: flags, until one that takes a value, which takes
	// the rest of the argument or, if none is left, the next one.
	var names []string
	for i := 1; i < len(a); i++ {
		name := "-" + a[i:i+1]
		names = append(names, name)
		if takes[name] == flag {
			continue
		}
		if i+1 < len(a) {
			return names, 1
		}
		return names, valuesLen(append([]string{name}, args[1:]...))
	}
	return names, 1
}

// valuesLen returns how many arguments the option args begins with takes
// on its own, as commander reads them, its own included.
func valuesLen(args []string) int {
	switch takes[args[0]] {
	case required:
		return min(2, len(args))
	case optional:
		if len(args) > 1 && !isOption(args[1]) {
			return 2
		}
	case variadic:
		if len(args) == 1 {
			return 1
		}
		return 2 + leadingValues(args[2:])
	case flag:
	}
	return 1
}

// leadingValues counts the arguments before the first option, which a
// variadic option takes.
func leadingValues(args []string) int {
	for i, a := range args {
		if isOption(a) {
			return i
		}
	}
	return len(args)
}

// isOption reports whether commander reads a as an option: a dash and
// something after it.
func isOption(a string) bool { return len(a) > 1 && a[0] == '-' }
