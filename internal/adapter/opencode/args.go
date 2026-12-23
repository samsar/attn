package opencode

import (
	"slices"
	"strings"
)

// OpenCode's arguments, as of 2.5.1 (packages/cli/src/commands/commands.ts):
// a folder or a command, and options, each perhaps with its value after
// "=". attn starts the TUI itself in the run's folder on a session it
// chooses, so a start carries only --auto, and a begin its prompt.

// autoNames are --auto and its hidden aliases, which run every tool
// without asking.
var autoNames = []string{"--auto", "--yolo", "--dangerously-skip-permissions"}

// promptNames name a prompt for the TUI to submit as it begins.
var promptNames = []string{"--prompt", "-p"}

// refused are options attn starts no TUI with for a reason of their own,
// and why; any other but --auto and --prompt it refuses as well
// (refusedOption).
var refused = []struct {
	names []string
	why   string
}{
	{[]string{"--session", "-s", "--continue", "-c"}, "attn chooses the session: leave out "},
	{[]string{"--standalone", "--server"}, "attn starts OpenCode on its shared server, so its turns outlive the TUI: leave out "},
	{[]string{"--print-logs"}, "it would write OpenCode's log into the agent's pane: leave out "},
	{[]string{"-h", "--help", "-v", "--version", "--wizard", "--completions"}, "it starts no TUI: leave out "},
}

// arg is one of OpenCode's arguments as argv spells it: an option's name
// (before any "=") and value, inline when given after "=", or a positional
// (name empty).
type arg struct {
	name, value string
	inline      bool
}

// parse splits args, OpenCode's arguments after its executable, as its CLI
// reads them: an option in valued takes the next argument unless it has
// its value after "="; everything after "--" is positional.
func parse(args []string) []arg {
	var out []arg
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			for _, p := range args[i+1:] {
				out = append(out, arg{value: p})
			}
			return out
		case a == "-" || !strings.HasPrefix(a, "-"):
			out = append(out, arg{value: a})
		default:
			name, value, inline := strings.Cut(a, "=")
			if !inline && slices.Contains(valued, name) && i+1 < len(args) {
				i++
				value = args[i]
			}
			out = append(out, arg{name: name, value: value, inline: inline})
		}
	}
	return out
}

// CarriedArgs returns what of args, OpenCode's arguments after its
// executable, a start carries: --auto, however it was spelled, given
// without a value. A value is never read as --auto: with one given
// (--auto=false), anywhere, none is carried. Prompts, sessions, folders,
// commands and every other option stay behind.
func CarriedArgs(args []string) []string {
	parsed := parse(args)
	if slices.ContainsFunc(parsed, bareAuto) && !slices.ContainsFunc(parsed, valuedAuto) {
		return []string{"--auto"}
	}
	return nil
}

// bareAuto reports whether a is --auto or an alias of it, without a value.
func bareAuto(a arg) bool { return slices.Contains(autoNames, a.name) && !a.inline }

// valuedAuto reports whether a is --auto or an alias of it with a value
// after "=".
func valuedAuto(a arg) bool { return slices.Contains(autoNames, a.name) && a.inline }

// promptOf returns the last prompt args names, as --prompt; nil for none.
func promptOf(args []string) []string {
	var out []string
	for _, a := range parse(args) {
		if slices.Contains(promptNames, a.name) {
			out = []string{"--prompt", a.value}
		}
	}
	return out
}

// Refuses says why attn starts no TUI with args, OpenCode's arguments after
// its executable, in words naming the fix; "" when it can start one: with
// --auto, without a value, and --prompt alone. A command is named first,
// then an option, then a folder, since an option attn doesn't know may take
// a value, which reads as a folder.
func Refuses(args []string) string {
	parsed := parse(args)
	for _, a := range parsed {
		if a.name == "" && slices.Contains(subcommands, a.value) {
			return "attn starts OpenCode's TUI, not opencode " + a.value + ": leave it out"
		}
	}
	for _, a := range parsed {
		if why := refusedOption(a); a.name != "" && why != "" {
			return why
		}
	}
	if slices.ContainsFunc(parsed, func(a arg) bool { return a.name == "" }) {
		return "give the folder to attn new, not to opencode"
	}
	return ""
}

// refusedOption says why attn starts no TUI with the option a, or "" for
// --auto without a value and --prompt, however spelled. --auto with a value
// is refused, never read as --auto, which would run every tool without
// asking where you wrote --auto=false.
func refusedOption(a arg) string {
	name := a.name
	switch {
	case bareAuto(a), slices.Contains(promptNames, name):
		return ""
	case valuedAuto(a):
		return "attn takes " + name + " without a value: write " + name + ", or leave it out"
	}
	for _, r := range refused {
		if slices.Contains(r.names, name) {
			return r.why + name
		}
	}
	return "attn starts OpenCode with --auto and --prompt alone: leave out " + name
}

// Carried returns what a start carries of argv, an OpenCode TUI's command
// line; nil for any other command line.
func (*Adapter) Carried(argv []string) []string {
	if !Matches(argv) {
		return nil
	}
	return CarriedArgs(argv[1:])
}

// CarriedArgs is the package's CarriedArgs, for harness.Arguments.
func (*Adapter) CarriedArgs(args []string) []string { return CarriedArgs(args) }

// Refuses is the package's Refuses, for harness.Arguments.
func (*Adapter) Refuses(args []string) string { return Refuses(args) }

// Inherited is the package's Inherited, for harness.Arguments.
func (*Adapter) Inherited(env []string) []string { return Inherited(env) }

// Inherited returns the names of env's variables that tie a process to the
// run whose shell started it: OpenCode's session, and, where a Claude
// session's command started it (CLAUDECODE set), that session's variables,
// as Claude's adapter lists them.
func Inherited(env []string) []string {
	nested := slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "CLAUDECODE=") })
	var names []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if name == sessionEnv || (nested && claudeSessionVar(name)) {
			names = append(names, name)
		}
	}
	return names
}

// claudeSessionVar reports whether name is a variable Claude Code sets for
// its commands that ties them to one session: CLAUDECODE, CLAUDE_PID,
// CLAUDE_EFFORT, and every CLAUDE_CODE_* except the two that say where
// Claude signs in.
func claudeSessionVar(name string) bool {
	switch {
	case name == "CLAUDECODE", name == "CLAUDE_PID", name == "CLAUDE_EFFORT":
		return true
	case strings.HasPrefix(name, "CLAUDE_CODE_"):
		return name != "CLAUDE_CODE_CUSTOM_OAUTH_URL" && name != "CLAUDE_CODE_OAUTH_CLIENT_ID"
	}
	return false
}
