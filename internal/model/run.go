package model

import (
	"cmp"
	"strings"
)

// RunRequest is POST /v1/runs: start Harness (the default when empty) on
// Host (this Mac when empty) in the absolute directory Dir, with Args after
// its executable and Env, the caller's environment, which a run on a host
// never takes: it starts in that host's login shell's. Create has Dir made,
// and its parents, where nothing is there. Hooks has attn's hooks first put
// in the harness on Host, where they aren't in it: a run of OpenCode's needs
// them.
type RunRequest struct {
	Host    string   `json:"host,omitempty"`
	Harness string   `json:"harness,omitempty"`
	Dir     string   `json:"dir"`
	Create  bool     `json:"create,omitempty"`
	Hooks   bool     `json:"hooks,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
}

// ProblemNoHooks is POST /v1/runs's refusal of a run on a host whose harness
// lacks the hooks it reports by, which a request with Hooks puts in.
const ProblemNoHooks = "urn:attn:problem:no-hooks"

// HostedRun is a run attn started in its runtime; ID names it there.
type HostedRun struct {
	ID      string  `json:"id"`
	Runtime Runtime `json:"runtime"`
	Dir     string  `json:"dir"`
}

// RunResult is POST /v1/runs's answer. Harness is the id of the harness
// started. Agent is absent when the harness hadn't shown its session by the
// time the daemon stopped waiting. Replaces says the start replaced the
// harness's running server, of another version. AskStar says, as the
// board's does, that attn should ask for a star now.
type RunResult struct {
	Run      HostedRun       `json:"run"`
	Harness  string          `json:"harness,omitempty"`
	Agent    *Agent          `json:"agent,omitempty"`
	Replaces *ServerReplaced `json:"replaces,omitempty"`
	AskStar  bool            `json:"ask_star,omitempty"`
}

// ServerReplaced is a harness's server a start replaced: the version that
// ran, and the version that replaces it.
type ServerReplaced struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Replacing says whether a start of h replaces its running server: one
// runs, and its version isn't the installed one. OpenCode's TUI replaces a
// server of any other version, older or newer.
func (h HarnessStatus) Replacing() (ServerReplaced, bool) {
	return replacing(h.Version, h.ServerVersion)
}

func replacing(installed, server string) (ServerReplaced, bool) {
	r := ServerReplaced{From: server, To: installed}
	return r, r.From != "" && r.To != "" && r.From != r.To
}

// HarnessWord names harness id in a sentence: Claude for Claude Code, as
// attn's words have it, OpenCode for OpenCode, else the id.
func HarnessWord(id string) string {
	switch id {
	case "", HarnessClaude:
		return "Claude"
	case HarnessOpenCode:
		return "OpenCode"
	}
	return id
}

// HarnessSite is where harness id says how to install it, "" where attn
// doesn't know.
func HarnessSite(id string) string {
	switch id {
	case HarnessClaude:
		return "https://code.claude.com/docs/en/setup"
	case HarnessOpenCode:
		return "https://opencode.ai"
	}
	return ""
}

// HarnessFacts is what attn's words and its doctors go by for a harness where
// no adapter of it runs.
type HarnessFacts struct {
	// Polled: attn sees its agents without attn's hooks, which then only say
	// sooner what they do. The agents of any other report by the hooks alone.
	Polled bool
	// NeedsSignIn: signed out, it runs nothing, which a doctor calls a failure.
	NeedsSignIn bool
	// Plugin: attn's hooks in it are a plugin, a folder of attn's alone, rather
	// than lines in a file others write too.
	Plugin bool
}

// harnessFacts are the facts of each harness attn knows, by id.
var harnessFacts = map[string]HarnessFacts{
	HarnessClaude:   {Polled: true, NeedsSignIn: true},
	HarnessOpenCode: {Plugin: true},
}

// HarnessFactsOf is harness id's facts; for one attn doesn't know, that it
// reports by hooks in a file it shares.
func HarnessFactsOf(id string) HarnessFacts { return harnessFacts[id] }

// HooksWord is what attn's hooks in the harness are called.
func (f HarnessFacts) HooksWord() string {
	if f.Plugin {
		return "plugin"
	}
	return "hooks"
}

// NewCommand is the attn new that asks for r on its host, less the harness's
// arguments.
func (r RunRequest) NewCommand() string {
	words := []string{"attn", "new", "--host", shellQuote(r.Host), "--harness", shellQuote(r.Harness), "--dir", shellQuote(r.Dir)}
	if r.Hooks {
		words = append(words, "--hooks")
	}
	return strings.Join(words, " ")
}

// Command is the shell command that does r by hand in a terminal, with the
// executable of r's harness (claude where it names none).
func (r RunRequest) Command() string {
	words := make([]string, 0, 1+len(r.Args))
	words = append(words, cmp.Or(r.Harness, HarnessClaude))
	for _, a := range r.Args {
		words = append(words, shellQuote(a))
	}
	return "cd " + shellQuote(r.Dir) + " && " + strings.Join(words, " ")
}
