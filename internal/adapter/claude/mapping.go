package claude

import (
	"fmt"

	"github.com/samsar/attn/internal/model"
)

// What `claude agents --json` reports, as of Claude Code 2.1.288.
const (
	statusBusy    = "busy"
	statusWaiting = "waiting"
	statusIdle    = "idle"

	stateWorking = "working"
	stateBlocked = "blocked"
	stateDone    = "done"
	stateFailed  = "failed"
	stateStopped = "stopped"
)

// Map turns what Claude reports for one session into its activity, the
// reason it needs the user, and the card's detail (docs/architecture.md).
// It is a pure function of e, so a table test pins every rule.
func Map(e Entry) (model.Activity, model.Because, string) {
	if e.Kind == model.KindBackground && e.State != "" {
		return mapState(e)
	}
	return mapStatus(e)
}

func mapStatus(e Entry) (model.Activity, model.Because, string) {
	switch e.Status {
	case statusBusy:
		return model.ActivityRunning, "", "busy"
	case statusWaiting:
		return mapWaiting(e.WaitingFor, "waiting")
	case statusIdle:
		return model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
	case "":
		return model.ActivityUnknown, "", "unknown: no status"
	}
	return model.ActivityUnknown, "", fmt.Sprintf("unknown: status %q", e.Status)
}

func mapState(e Entry) (model.Activity, model.Because, string) {
	switch e.State {
	case stateWorking:
		return model.ActivityRunning, "", "working"
	case stateBlocked:
		if e.WaitingFor == "" {
			return mapNeeds(e.Needs)
		}
		return mapWaiting(e.WaitingFor, "blocked")
	case stateDone:
		return model.ActivityNeedsYou, model.BecauseTurnDone, "done"
	case stateFailed:
		return model.ActivityNeedsYou, model.BecauseError, "failed"
	case stateStopped:
		return model.ActivityEnded, "", "stopped"
	}
	return model.ActivityUnknown, "", fmt.Sprintf("unknown: state %q", e.State)
}

// mapWaiting maps what a waiting session waits on. Claude's own words are
// the detail; anything not named as an approval or a question is a dialog
// (dialog open, goal proposal, and whatever a later Claude adds). bare is
// the detail when Claude doesn't say.
func mapWaiting(waitingFor, bare string) (model.Activity, model.Because, string) {
	switch waitingFor {
	case "permission prompt", "sandbox request", "worker request":
		return model.ActivityNeedsYou, model.BecauseApproval, waitingFor
	case "input needed":
		return model.ActivityNeedsYou, model.BecauseQuestion, waitingFor
	case "":
		return model.ActivityNeedsYou, model.BecauseDialog, bare
	}
	return model.ActivityNeedsYou, model.BecauseDialog, waitingFor
}

// needsPrompt is what a session handed to Claude's background host needs
// until it is sent a prompt, per the job's state (Claude Code 2.1.304).
const needsPrompt = "send a prompt to start"

// apiNeeds are the needs a job's state gives when the API refused its turn:
// 2.1.304's fixed words for each kind of API error, not a question from
// Claude.
var apiNeeds = map[string]bool{
	"login required — run /login":                           true,
	"org disabled OAuth — use API key or ask admin":         true,
	"account on hold — see detail":                          true,
	"cloud credentials unavailable — check or refresh them": true,
	"organization verification required — see detail":       true,
	"usage limit reached — check plan":                      true,
	"rate limited — wait and retry":                         true,
	"API overloaded — wait and retry":                       true,
	"API unavailable — retry":                               true,
	"request too large — /compact or trim":                  true,
	"invalid API request — see detail":                      true,
	"API error — see detail":                                true,
}

// mapNeeds maps a blocked job's needs from its state (jobs.go); "" when
// unknown. It is never a dialog, since Claude names those (waitingFor): a
// handed-over session not yet prompted is turn done, an API error is an
// error, and anything else is Claude's question in its own words.
func mapNeeds(needs string) (model.Activity, model.Because, string) {
	switch {
	case needs == needsPrompt:
		return model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"
	case apiNeeds[needs]:
		return model.ActivityNeedsYou, model.BecauseError, needs
	case needs == "":
		return model.ActivityNeedsYou, model.BecauseQuestion, "waiting for you"
	}
	return model.ActivityNeedsYou, model.BecauseQuestion, needs
}
