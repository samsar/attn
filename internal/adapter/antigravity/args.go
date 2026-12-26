package antigravity

import (
	"regexp"
	"slices"
	"strings"
)

// noServer has an agy run its session itself, whatever your settings say of a
// shared server: only so does its process hold its conversation, and end with it.
const noServer = "--no-server"

// treatment is what attn does with an option agy is run with.
type treatment int

const (
	// again gives it at the start, and at each resume.
	again treatment = iota + 1
	// itsModel gives it at the start. A resume names the model that the conversation
	// had last instead (modelOn).
	itsModel
	// prompt gives it at the start alone. That there was one is kept, without what
	// it said.
	prompt
	// once gives it at the start, and never keeps it.
	once
	// own is given by attn itself.
	own
	// refuse starts no agy with it.
	refuse
)

type option struct {
	names []string
	// valued says that it takes a value, as the next argument or after "=".
	valued bool
	use    treatment
	why    string // for one refused, all attn says of it but its name
}

// Why attn starts no agy with an option, before its name.
const (
	whyPrints  = "attn starts Antigravity in a window of its own, not for one answer: leave out "
	whyServer  = "attn runs Antigravity's session in its own process, not on a server: leave out "
	whyChooses = "attn chooses the conversation Antigravity opens: leave out "
	whyLog     = "attn reads in Antigravity's own log what it does: leave out "
	whyHome    = "attn reads what Antigravity keeps in your home folder alone: leave out "
	whyNoneYet = "attn doesn't start Antigravity with it yet: leave out "
	whyTells   = "Antigravity opens no window with it: leave out "
	whyUnknown = "attn doesn't know this option of Antigravity's: leave out "
)

// options are agy's own, as of 1.6.4 (agy --help). An option not here is refused:
// whether it takes a value isn't known, nor what leaving it out would change. None
// that has agy ask you less is ever attn's own to give: those are here to be kept
// where you gave them.
var options = []option{
	{names: []string{"--model"}, valued: true, use: itsModel},
	{names: []string{"--effort"}, valued: true, use: again},
	{names: []string{"--mode"}, valued: true, use: again},
	{names: []string{"--add-dir"}, valued: true, use: again},
	{names: []string{"--agent"}, valued: true, use: again},
	{names: []string{"--settings"}, valued: true, use: again},
	{names: []string{"--project"}, valued: true, use: again},
	{names: []string{"--sandbox"}, use: again},
	{names: []string{"--dangerously-skip-permissions"}, use: again},

	{names: []string{"-i", "--prompt-interactive"}, valued: true, use: prompt},
	{names: []string{"--new-project"}, use: once},
	{names: []string{noServer}, use: own},

	{names: []string{"-p", "--print", "--prompt"}, valued: true, use: refuse, why: whyPrints},
	{names: []string{"--print-timeout"}, valued: true, use: refuse, why: whyPrints},
	{names: []string{"--output-format"}, valued: true, use: refuse, why: whyPrints},
	{names: []string{"--input-format"}, valued: true, use: refuse, why: whyPrints},
	{names: []string{"--json-schema"}, valued: true, use: refuse, why: whyPrints},
	{names: []string{"--disable-slash-commands"}, use: refuse, why: whyPrints},
	{names: []string{"--server"}, use: refuse, why: whyServer},
	{names: []string{"--hub"}, valued: true, use: refuse, why: whyServer},
	{names: []string{"--hub-port"}, valued: true, use: refuse, why: whyServer},
	{names: []string{"--remote-agent"}, valued: true, use: refuse, why: whyServer},
	{names: []string{"--remote-control"}, use: refuse, why: whyNoneYet},
	{names: []string{"--conversation", "--resume", "-r"}, valued: true, use: refuse, why: whyChooses},
	{names: []string{"--continue", "-c"}, use: refuse, why: whyChooses},
	{names: []string{"--log-file"}, valued: true, use: refuse, why: whyLog},
	{names: []string{"--gemini_dir"}, valued: true, use: refuse, why: whyHome},
	{names: []string{"--help", "-h", "--version"}, use: refuse, why: whyTells},
}

// arg is one of agy's arguments: an option with its value, or a word that is
// none's (no name).
type arg struct {
	option
	name  string // as it was spelled
	value string // or the word itself
	// given is the arguments it was read from.
	given []string
	known bool
	// lacks says that it takes a value, and that attn can't tell which: there is
	// none, or what follows begins with a dash, and may be an option.
	lacks bool
}

// parse reads args, agy's after its executable, as readArgs does. All after "--"
// are words.
func parse(args []string) []arg {
	var out []arg
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			for _, word := range args[i:] {
				out = append(out, arg{value: word, given: []string{word}})
			}
			break
		}
		if !strings.HasPrefix(args[i], "-") {
			out = append(out, arg{value: args[i], given: args[i : i+1]})
			continue
		}
		name, value, inline := strings.Cut(args[i], "=")
		a := arg{name: name, value: value, given: args[i : i+1]}
		if at := slices.IndexFunc(options, func(o option) bool { return slices.Contains(o.names, name) }); at >= 0 {
			a.option, a.known = options[at], true
		}
		if a.valued && !inline {
			if a.lacks = i+1 == len(args) || strings.HasPrefix(args[i+1], "-"); !a.lacks {
				a.value, a.given = args[i+1], args[i:i+2]
				i++
			}
		}
		out = append(out, a)
	}
	return out
}

// Start is the arguments to begin a conversation with args: your own, less a
// prompt whose words attn no longer has (Carried).
func Start(args []string) []string {
	return append([]string{noServer}, given(args, func(a arg) bool { return a.use != own && (a.use != prompt || !a.lacks) })...)
}

// Resume is the arguments to go on with conversation, by an agent started with
// args: those again, but for the model, which is model, "" to leave agy to choose.
func Resume(conversation string, args []string, model string) []string {
	out := append([]string{"--conversation", conversation, noServer}, given(args, func(a arg) bool { return a.use == again })...)
	if model == "" {
		return out
	}
	return append(out, "--model", model)
}

// Carried is what attn keeps of args, an agy's after its executable: what a
// resume gives again, and that it was given a first prompt, by that option without
// a value. What the prompt said is kept nowhere.
func Carried(args []string) []string {
	out := given(args, func(a arg) bool { return (a.use == again || a.use == itsModel) && !a.lacks })
	if Prompted(args) {
		out = append(out, promptOption)
	}
	return out
}

// promptOption is what Carried says a first prompt by.
const promptOption = "-i"

// Prompted reports whether args, or what Carried kept of them, have a first prompt.
func Prompted(args []string) bool {
	return slices.ContainsFunc(parse(args), func(a arg) bool { return a.use == prompt })
}

// valueOf is what args give for the option name, the last where there are more; "" for
// none.
func valueOf(args []string, name string) string {
	value := ""
	for _, a := range parse(args) {
		if a.name == name && !a.lacks {
			value = a.value
		}
	}
	return value
}

// given is the arguments of args that keep holds for, as they were spelled.
func given(args []string, keep func(arg) bool) []string {
	var out []string
	for _, a := range parse(args) {
		if keep(a) {
			out = append(out, a.given...)
		}
	}
	return out
}

// Refuses says why attn starts no agy with args, in words naming what to leave
// out; "" when it does. It quotes no word of theirs but the name of a command,
// as one may be a prompt.
func Refuses(args []string) string {
	for _, a := range parse(args) {
		switch {
		case a.name == "" && slices.Contains(subcommands, a.value):
			return "attn starts Antigravity's own window, not agy " + a.value + ": leave it out"
		case a.name == "":
			return "attn gives Antigravity its first prompt by an option: put -i before it, and quotes around it"
		case !a.known:
			return whyUnknown + a.name
		case a.use == refuse:
			return a.why + a.name
		case a.lacks:
			return "attn can't tell what " + a.name + " is given: put its value right after it, as " + a.name + "=…"
		}
	}
	return ""
}

// optionName is what an option's name looks like. Another word with a dash before it can
// be a prompt's.
var optionName = regexp.MustCompile(`^--?[A-Za-z][A-Za-z0-9_-]*$`)

// Loses is the first option of args, an agy's after its executable, that Resume wouldn't
// give it again though it may count still, "" for none. Which conversation it opened is
// none: a resume names it.
func Loses(args []string) string {
	for _, a := range parse(args) {
		switch {
		case a.name == "", a.why == whyChooses:
		case !optionName.MatchString(a.name):
			return "an option attn can't read"
		case !a.known, a.use == refuse, a.lacks && (a.use == again || a.use == itsModel):
			return a.name
		}
	}
	return ""
}
