package model

import (
	"regexp"
	"strings"
	"time"
)

// LeftHow is how an agent left the board.
type LeftHow string

const (
	// LeftMarkedDone: you marked it done.
	LeftMarkedDone LeftHow = "marked_done"
	// LeftEndedSession: its hooks reported you ended the session (/exit,
	// ctrl-c or ctrl-d twice, /logout).
	LeftEndedSession LeftHow = "ended_session"
	// LeftDropped: you dropped it.
	LeftDropped LeftHow = "dropped"
	// LeftProcessEnded: its process ended, and nothing told attn that you
	// ended it.
	LeftProcessEnded LeftHow = "process_ended"
)

// Words is how every client says h.
func (h LeftHow) Words() string {
	switch h {
	case LeftMarkedDone:
		return "you marked it done"
	case LeftEndedSession:
		return "you ended its session"
	case LeftDropped:
		return "you dropped it"
	case LeftProcessEnded:
	}
	return "its process ended"
}

// Left is how and when an agent left the board.
type Left struct {
	How LeftHow   `json:"how"`
	At  time.Time `json:"at"`
}

// LeftWords is how every client says a left the board, noting when its
// session is still open (no resume needed); "" while it is on the board.
func (a Agent) LeftWords() string {
	switch {
	case a.Left == nil:
		return ""
	case a.Activity != ActivityEnded:
		return a.Left.How.Words() + " · session still open"
	}
	return a.Left.How.Words()
}

// PickUp is the shell commands that resume a in a terminal of your own
// once its process has ended: cd into its folder, then resume its session,
// which brings the same agent back. Without a known session it is the cd
// alone, since a fresh claude there would be another agent.
func (a Agent) PickUp() []string {
	cd := "cd " + shellQuote(a.Cwd)
	switch {
	case a.SessionID == "":
		return []string{cd}
	case a.Harness == HarnessOpenCode:
		return []string{cd, "opencode --session " + shellQuote(a.SessionID)}
	}
	return []string{cd, "claude --resume " + shellQuote(a.SessionID)}
}

// shellSafe is what a shell word may hold unquoted.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellQuote is s as one shell word, single-quoted when needed.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Archived is the Archived view (GET /v1/views/archived): agents off the
// board, the most recent to leave first. A search keeps those whose title,
// folder, goal or done-when holds each of its words.
type Archived struct {
	View   string `json:"view"`
	Seq    uint64 `json:"seq"`
	Search string `json:"search,omitempty"`
	// Total counts the agents off the board and Matching those the search
	// matches (all, without one). Agents is the most recent of those, up
	// to the view's limit.
	Total    int     `json:"total"`
	Matching int     `json:"matching"`
	Agents   []Agent `json:"agents"`
}
