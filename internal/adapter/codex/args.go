package codex

import (
	"cmp"
	"slices"
	"strings"
)

// noDaemon has a TUI run its threads itself, so that its hooks, commands and
// MCP servers have the environment of its own pane, and it holds the lock
// files of the threads it runs.
const noDaemon = "--no-daemon"

// Settings attn runs Codex with. noUpdate keeps it from asking first whether to
// install a new version, with that chosen, and itsFolder has a resumed thread
// go on in the folder it was in, where Codex may ask which.
const (
	noUpdate  = "check_for_update_on_startup=false"
	itsFolder = `tui.resume_cwd="session"`
)

// treatment is what attn does with an option Codex is run with.
type treatment int

const (
	// again gives it at the start, and at each resume.
	again treatment = iota + 1
	// saved gives it at the start alone: Codex gives it back with the thread.
	// Given again it would undo what you changed since, or worse: a model puts
	// its reasoning back to the default, and with a folder Codex doesn't resume.
	saved
	// sandbox says what its commands may do, which a resume gives again as one
	// option (sandboxOf), where Codex doesn't give it back.
	sandbox
	// once gives it at the start, with the prompt, and never keeps it.
	once
	// own is given by attn itself.
	own
	// refuse starts no Codex with it.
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
	use    treatment
	why    string // for one refused, all attn says of it but its name
}

// Why attn starts no Codex with an option, before its name.
const (
	whyFolder    = "give the folder to attn new, not to codex: leave out "
	whyChooses   = "attn chooses the session Codex opens: leave out "
	whyServer    = "attn runs Codex's session in its own process, not another server's: leave out "
	whyWorktree  = "Codex would make a worktree of its own, and leave it behind if you quit as it asks to trust it: leave out "
	whyLocal     = "attn doesn't start Codex on a model of this machine yet: leave out "
	whyHookTrust = "Codex would run hooks you haven't trusted: leave out "
	whyUnknown   = "attn doesn't know this option of Codex's: leave out "
)

// The options that say what Codex's commands may do, and the modes they name.
var (
	sandboxFlag  = []string{"-s", "--sandbox"}
	approveForMe = []string{"--approve-for-me", "--not-so-yolo"} // and has a reviewer answer for you
	yolo         = []string{"--dangerously-bypass-approvals-and-sandbox", "--yolo"}
)

const (
	sandboxConfig  = "sandbox_mode"
	workspaceWrite = "workspace-write"
	fullAccess     = "danger-full-access"
)

// options are the TUI's own, as of Codex 0.180.0 (codex --help). An option
// not here is refused: whether it takes a value isn't known, nor what
// leaving it out would change.
var options = []option{
	{names: []string{"-c", "--config"}, values: one, use: again}, // but for sandboxConfig and savedConfig
	{names: []string{"-p", "--profile"}, values: one, use: again},
	{names: []string{"--enable"}, values: one, use: again},
	{names: []string{"--disable"}, values: one, use: again},
	{names: []string{"--search"}, use: again},
	{names: []string{"--no-alt-screen"}, use: again},
	{names: []string{"--strict-config"}, use: again},

	{names: sandboxFlag, values: one, use: sandbox},
	{names: approveForMe, use: sandbox},
	{names: yolo, use: sandbox},

	{names: []string{"-m", "--model"}, values: one, use: saved},
	{names: []string{"-a", "--ask-for-approval"}, values: one, use: saved},
	{names: []string{"--add-dir"}, values: one, use: saved},

	{names: []string{"-i", "--image"}, values: several, use: once},
	{names: []string{noDaemon}, use: own},

	{names: []string{"-C", "--cd"}, values: one, use: refuse, why: whyFolder},
	{names: []string{"--last"}, use: refuse, why: whyChooses},
	{names: []string{"--all"}, use: refuse, why: whyChooses},
	{names: []string{"--include-non-interactive"}, use: refuse, why: whyChooses},
	{names: []string{"--remote"}, values: one, use: refuse, why: whyServer},
	{names: []string{"--remote-auth-token-env"}, values: one, use: refuse, why: whyServer},
	{names: []string{"--cloud"}, use: refuse, why: whyServer},
	{names: []string{"--env"}, values: one, use: refuse, why: whyServer},
	{names: []string{"--worktree"}, use: refuse, why: whyWorktree},
	{names: []string{"--oss"}, use: refuse, why: whyLocal},
	{names: []string{"--local-provider"}, values: one, use: refuse, why: whyLocal},
	{names: []string{"--dangerously-bypass-hook-trust"}, use: refuse, why: whyHookTrust},
}

// savedConfig are the settings of -c that Codex gives back with the thread, as
// it does what the options for them set.
var savedConfig = []string{"model", "model_provider", "model_reasoning_effort", "approval_policy", "approvals_reviewer"}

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
	return slices.Concat([]string{noDaemon, "-c", noUpdate}, slices.DeleteFunc(slices.Clone(options), isNoDaemon), prompts)
}

// Resume is the arguments to go on with thread, which was begun with args:
// those Codex doesn't give back with it. Full access it does give back, and one
// that could write in its folder comes back read-only.
func Resume(thread string, args []string) []string {
	out := append([]string{"resume", thread, noDaemon, "-c", noUpdate, "-c", itsFolder}, given(args, arg.resumed)...)
	if mode := sandboxOf(args); mode != "" && mode != fullAccess {
		out = append(out, "-s", mode)
	}
	return out
}

// sandboxOf is the sandbox that args start Codex in, "" where they don't say.
// approveForMe is no more than its mode here: the reviewer it sets is saved, and
// given to a resume it takes the thread's extra folders away.
func sandboxOf(args []string) string {
	var flag, config string
	for _, a := range parse(args) {
		switch name, value := a.setting(); {
		case a.is(yolo):
			return fullAccess
		case a.is(approveForMe):
			flag = workspaceWrite
		case a.is(sandboxFlag) && len(a.values) > 0:
			flag = a.values[0]
		case name == sandboxConfig:
			config = value
		}
	}
	return cmp.Or(flag, config)
}

// Carried is what attn keeps of args, a TUI's arguments after its executable:
// all it would start one with but the prompt and its images. A resume gives
// some of it again (Resume); a thread that had no prompt can't be resumed, so
// it begins again with it all.
func Carried(args []string) []string {
	return given(args, func(a arg) bool { return a.use == again || a.use == saved || a.use == sandbox })
}

// given is the options among args that keep holds for, each value after its
// name.
func given(args []string, keep func(arg) bool) []string {
	var out []string
	for _, a := range parse(args) {
		if keep(a) {
			out = append(append(out, a.name), a.values...)
		}
	}
	return out
}

// resumed reports whether a resume gives a again as it is.
func (a arg) resumed() bool {
	name, _ := a.setting()
	return a.use == again && name != sandboxConfig && !slices.Contains(savedConfig, name)
}

// is reports whether a is the option of names.
func (a arg) is(names []string) bool { return a.name != "" && slices.Contains(names, a.name) }

// setting is what a sets of Codex's config, and to what; "" for any but -c.
func (a arg) setting() (name, value string) {
	if !a.is([]string{"-c", "--config"}) || len(a.values) == 0 {
		return "", ""
	}
	name, value, _ = strings.Cut(a.values[0], "=")
	return strings.TrimSpace(name), strings.Trim(value, " \t\"'")
}

// Loses is the option among args, a running TUI's, that a resume of its thread
// can't give back; "" for none. One that only says which thread to open, or in
// which folder, a resume by the thread's id does without.
func Loses(args []string) string {
	for _, a := range parse(args) {
		if a.name != "" && (!a.known || a.use == refuse && a.why != whyFolder && a.why != whyChooses) {
			return a.name
		}
	}
	return ""
}

// Refuses says why attn starts no Codex with args, in words naming what to
// leave out; "" when it does. A subcommand is named first, since an option attn
// doesn't know may take a value, which reads as one.
func Refuses(args []string) string {
	if command := commandOf(args); command != "" {
		return "attn starts Codex's TUI, not codex " + command + ": leave it out"
	}
	for _, a := range parse(args) {
		switch {
		case a.name == "":
		case !a.known:
			return whyUnknown + a.name
		case a.use == refuse:
			return a.why + a.name
		}
	}
	return ""
}
