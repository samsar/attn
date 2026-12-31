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
	// LeftChiefDone and LeftChiefDropped: the chief of staff ended it, as one it
	// started, done or dropped.
	LeftChiefDone    LeftHow = "chief_done"
	LeftChiefDropped LeftHow = "chief_dropped"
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
	case LeftChiefDone:
		return "the chief marked it done"
	case LeftChiefDropped:
		return "the chief dropped it"
	case LeftProcessEnded:
	}
	return "its process ended"
}

// Left is how and when an agent left the board. The Archived view and an agent's
// own view alone carry what became of a process that attn ends: Ending, that attn
// is at it still, and NotExited, that it hasn't exited in time.
type Left struct {
	How       LeftHow    `json:"how"`
	At        time.Time  `json:"at"`
	Ending    bool       `json:"ending,omitempty"`
	NotExited *NotExited `json:"not_exited,omitempty"`
}

// LeftWords is how every client says a left the board, noting when its
// session is still open, as you left it (no resume needed) or as attn ended it
// and it hasn't exited; "" while it is on the board.
func (a Agent) LeftWords() string {
	switch {
	case a.Left == nil:
		return ""
	case a.Left.NotExited != nil:
		return a.Left.How.Words() + " · " + a.NotExitedLeft(*a.Left.NotExited)
	case a.Activity != ActivityEnded:
		return a.Left.How.Words() + " · session still open"
	}
	return a.Left.How.Words()
}

// PickUp is the shell commands that resume a in a terminal of your own
// once its process has ended: cd into its folder, then resume its session,
// which brings the same agent back. It is the cd alone without a known
// session, since a fresh start there would be another agent, or for a
// harness whose command attn doesn't say (HarnessWords.ByHand).
func (a Agent) PickUp() []string {
	cd, resume := "cd "+shellQuote(a.Cwd), HarnessWordsOf(a.Harness).ByHand()
	if a.SessionID == "" || resume == "" {
		return []string{cd}
	}
	return []string{cd, resume + " " + shellQuote(a.SessionID)}
}

// PickUpWords ends a sentence on a, whose process has ended, with how to pick
// it up yourself in a terminal, on where (" on box", "" for here): PickUp's
// commands, which for a harness whose command attn doesn't know go only to its
// folder. For one that has a conversation in one process at a time it names the folder,
// and no command.
func (a Agent) PickUpWords(where string) string {
	h := HarnessWordsOf(a.Harness)
	if h.Facts.OneProcess {
		return "; its folder" + where + " is " + a.Cwd
	}
	to := "to pick it up"
	if a.SessionID != "" && h.ByHand() == "" {
		to = "to go to its folder"
	}
	return "; " + to + ", run this in a terminal" + where + ": " + strings.Join(a.PickUp(), " && ")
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
// folder, goal or done-when holds each of its words, or one message of one of
// whose conversations does.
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
	// Said is, by agent id, the best line said by those of Agents that only
	// what was said matches, and Note why a search may have missed some.
	Said map[string]SaidLine `json:"said,omitempty"`
	Note string              `json:"note,omitempty"`
}
