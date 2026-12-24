package codex

import (
	"slices"
	"strings"
)

// noDaemon has a TUI run its threads itself, so that its hooks, commands and
// MCP servers have the environment of its own pane, and it holds the lock
// files of the threads it runs.
const noDaemon = "--no-daemon"

// treatment is what a resume does with an option its thread was begun with.
type treatment int

const (
	// carry gives it again: Codex keeps nothing of it with the thread.
	carry treatment = iota + 1
	// drop leaves it out: Codex saved it with the thread, or it was for the
	// beginning alone.
	drop
	// refuse resumes no thread with it.
	refuse
)

// values is how many arguments an option takes after its name.
type values int

const (
	none values = iota
	one
	several // up to the next option
)

type option struct {
	names  []string
	values values
	resume treatment
	why    string // for one refused, what it does
}

// options are the TUI's own, as of Codex 0.180.0 (codex --help). An option
// not here is refused: whether it takes a value isn't known, nor what
// leaving it out would change.
var options = []option{
	{names: []string{"-c", "--config"}, values: one, resume: carry},
	{names: []string{"-p", "--profile"}, values: one, resume: carry},
	{names: []string{"--enable"}, values: one, resume: carry},
	{names: []string{"--disable"}, values: one, resume: carry},
	{names: []string{"--add-dir"}, values: one, resume: carry},
	{names: []string{"--search"}, resume: carry},
	{names: []string{"--no-alt-screen"}, resume: carry},
	{names: []string{"--strict-config"}, resume: carry},

	// Saved with the thread. Given again they would undo what you changed
	// in it since.
	{names: []string{"-m", "--model"}, values: one, resume: drop},
	{names: []string{"-s", "--sandbox"}, values: one, resume: drop},
	{names: []string{"-a", "--ask-for-approval"}, values: one, resume: drop},
	{names: []string{"--approve-for-me", "--not-so-yolo"}, resume: drop},
	{names: []string{"--dangerously-bypass-approvals-and-sandbox", "--yolo"}, resume: drop},

	// For the beginning alone, or the choice of a thread.
	{names: []string{"-C", "--cd"}, values: one, resume: drop},
	{names: []string{"-i", "--image"}, values: several, resume: drop},
	{names: []string{"--worktree"}, resume: drop},
	{names: []string{"--last"}, resume: drop},
	{names: []string{"--all"}, resume: drop},
	{names: []string{"--include-non-interactive"}, resume: drop},
	{names: []string{noDaemon}, resume: drop}, // Resume adds it

	{names: []string{"--remote"}, values: one, resume: refuse, why: "it shows a session of another server"},
	{names: []string{"--remote-auth-token-env"}, values: one, resume: refuse, why: "it shows a session of another server"},
	{names: []string{"--cloud"}, resume: refuse, why: "it runs the session in the cloud"},
	{names: []string{"--env"}, values: one, resume: refuse, why: "it runs the session in the cloud"},
	{names: []string{"--oss"}, resume: refuse, why: "it uses a model on this machine"},
	{names: []string{"--local-provider"}, values: one, resume: refuse, why: "it uses a model on this machine"},
	{names: []string{"--dangerously-bypass-hook-trust"}, resume: refuse, why: "it runs hooks you haven't trusted"},
}

func optionNamed(name string) (option, bool) {
	i := slices.IndexFunc(options, func(o option) bool { return slices.Contains(o.names, name) })
	if i < 0 {
		return option{}, false
	}
	return options[i], true
}

// arg is one of Codex's arguments: an option with its values, or anything
// else (no name).
type arg struct {
	option
	name    string   // as it was spelled
	values  []string // or the argument itself, where name is empty
	known   bool
	literal bool // it came after "--"
}

// parse reads args, Codex's after its executable, as its command line does:
// --name value, --name=value, -mvalue and -m=value. All after "--" are
// prompts. An option attn doesn't know is taken to have no value.
func parse(args []string) []arg {
	var out []arg
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			for _, a := range args[i+1:] {
				out = append(out, arg{values: []string{a}, literal: true})
			}
			break
		}
		a, inline := split(args[i])
		for !inline && i+1 < len(args) && a.takes(args[i+1]) {
			i++
			a.values = append(a.values, args[i])
		}
		out = append(out, a)
	}
	return out
}

// takes reports whether next, the argument after a and the values it has, is
// one more.
func (a arg) takes(next string) bool {
	switch a.option.values {
	case none:
		return false
	case one:
		return len(a.values) == 0
	case several:
		return len(a.values) == 0 || !isOption(next)
	}
	return false
}

func isOption(s string) bool { return len(s) > 1 && s[0] == '-' }

// split reads one argument, reporting whether it has its value inline.
func split(s string) (a arg, inline bool) {
	if !isOption(s) {
		return arg{values: []string{s}}, false
	}
	name, value, inline := strings.Cut(s, "=")
	if !strings.HasPrefix(s, "--") && len(s) > 2 {
		name, value, inline = s[:2], strings.TrimPrefix(s[2:], "="), true
	}
	o, known := optionNamed(name)
	a = arg{option: o, name: name, known: known}
	if inline {
		a.values = []string{value}
	}
	return a, inline
}

// commandOf is the subcommand args run, "" for the TUI alone. Codex takes
// the first word for one if it is the name of one, and else for a prompt.
func commandOf(args []string) string {
	for _, a := range parse(args) {
		if a.name != "" {
			continue
		}
		if !a.literal && slices.Contains(subcommands, a.values[0]) {
			return a.values[0]
		}
		break
	}
	return ""
}

// subcommands are Codex's, as of 0.180.0 (codex --help), with their aliases.
var subcommands = []string{
	"agents", "app", "app-server", "archive", "completion", "debug", "delete", "doctor", "e", "exec", "exec-server", "execpolicy",
	"features", "fork", "git-credential", "help", "login", "logout", "mcp", "migrate-nfs-db", "migrate-rollouts", "plugin", "queue",
	"remote-control", "responses-api-proxy", "resume", "review", "sandbox", "tcp-tunnel", "unarchive", "update",
}

// Start is the arguments to begin a thread with args. Codex refuses an
// option like noDaemon given twice.
func Start(args []string) []string {
	options, prompts := args, []string(nil)
	if i := slices.Index(args, "--"); i >= 0 {
		options, prompts = args[:i], args[i:]
	}
	isNoDaemon := func(a string) bool { return a == noDaemon }
	return slices.Concat([]string{noDaemon}, slices.DeleteFunc(slices.Clone(options), isNoDaemon), prompts)
}

// Resume is the arguments to go on with thread, with args: what Carried
// keeps of those it last ran with. It belongs in the thread's own folder,
// or Codex asks which of the two to use.
func Resume(thread string, args []string) []string {
	return append([]string{"resume", thread, noDaemon}, args...)
}

// Carried is what a resume gives again of args, a TUI's arguments after its
// executable: only what Codex doesn't save with the thread.
func Carried(args []string) []string {
	var out []string
	for _, a := range parse(args) {
		if a.known && a.resume == carry {
			out = append(append(out, a.name), a.values...)
		}
	}
	return out
}

// Refuses says why attn resumes no thread that a TUI with args runs, in
// words naming the option; "" when it can.
func Refuses(args []string) string {
	for _, a := range parse(args) {
		switch {
		case a.name == "":
		case !a.known:
			return "attn doesn't know Codex's option " + a.name
		case a.resume == refuse:
			return "attn doesn't resume a session run with " + a.name + ": " + a.why
		}
	}
	return ""
}
