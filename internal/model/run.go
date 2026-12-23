package model

import (
	"cmp"
	"strings"
)

// RunRequest is POST /v1/runs: start Harness (the default when empty) on
// Host (this Mac when empty) in the absolute directory Dir, with Args after
// its executable and Env, the caller's environment, which a run on a host
// never takes: it starts in that host's login shell's. Create has Dir made,
// and its parents, where nothing is there.
type RunRequest struct {
	Host    string   `json:"host,omitempty"`
	Harness string   `json:"harness,omitempty"`
	Dir     string   `json:"dir"`
	Create  bool     `json:"create,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []string `json:"env,omitempty"`
}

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
	r := ServerReplaced{From: h.ServerVersion, To: h.Version}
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
