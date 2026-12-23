package model

import "strings"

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

// RunResult is POST /v1/runs's answer. Agent is absent when Claude hadn't
// listed its session by the time the daemon stopped waiting. AskStar says,
// as the board's does, that attn should ask for a star now.
type RunResult struct {
	Run     HostedRun `json:"run"`
	Agent   *Agent    `json:"agent,omitempty"`
	AskStar bool      `json:"ask_star,omitempty"`
}

// Command is the shell command that does r by hand in a terminal.
func (r RunRequest) Command() string {
	words := make([]string, 0, 1+len(r.Args))
	words = append(words, "claude")
	for _, a := range r.Args {
		words = append(words, shellQuote(a))
	}
	return "cd " + shellQuote(r.Dir) + " && " + strings.Join(words, " ")
}
