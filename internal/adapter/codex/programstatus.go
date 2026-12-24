package codex

import (
	"bytes"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// Codex's TUI reports its state to its terminal as OSC 7501 (program
// status): ESC ] 7501 ; state=<state>:app=codex[:kind=…][:id=…] ST, which
// tmux passes on in a pane's output.

// ProgramStatus is one report. State is idle, working, blocked, done, error
// or clear; Kind says what blocks it (permission or question), and Prompt
// names a prompt that comes before the session, which its own clear ends.
type ProgramStatus struct {
	State, Kind, Prompt string
}

// The prompts Codex may open with.
const (
	promptTrust = "startup/trust"
	promptHooks = "startup/hooks"
)

// StatusReader finds the reports in a pane's output, which may be cut
// anywhere from one read to the next. The zero StatusReader is ready.
type StatusReader struct {
	held []byte // the start of a report, waiting for the rest
}

var reportStart = []byte("\x1b]7501;")

// maxReport is the longest report read, in bytes; Codex's are under 100.
const maxReport = 1 << 10

// Read returns the reports that output, what came after the last read's,
// completes.
func (r *StatusReader) Read(output []byte) []ProgramStatus {
	var out []ProgramStatus
	b := slices.Concat(r.held, output)
	r.held = nil
	for {
		i := bytes.IndexByte(b, reportStart[0])
		if i < 0 {
			return out
		}
		b = b[i:]
		if !bytes.HasPrefix(b, reportStart) {
			if bytes.HasPrefix(reportStart, b) {
				r.held = bytes.Clone(b)
				return out
			}
			b = b[1:]
			continue
		}
		// It ends at BEL or ST, whose first byte ends it as well as both.
		end := bytes.IndexAny(b[len(reportStart):], "\x07\x1b")
		if end < 0 {
			if len(b) <= maxReport {
				r.held = bytes.Clone(b)
				return out
			}
			b = b[len(reportStart):]
			continue
		}
		body := b[len(reportStart):][:end]
		if s, ok := parseStatus(string(body)); ok {
			out = append(out, s)
		}
		b = b[len(reportStart)+end:]
	}
}

// parseStatus reads a report's fields; false for another program's.
func parseStatus(body string) (ProgramStatus, bool) {
	var s ProgramStatus
	app := ""
	for field := range strings.SplitSeq(body, ":") {
		switch key, value, _ := strings.Cut(field, "="); key {
		case "state":
			s.State = value
		case "app":
			app = value
		case "kind":
			s.Kind = value
		case "id":
			s.Prompt = value
		}
	}
	// A clear names no program.
	return s, app == ID || (app == "" && s.State == "clear")
}

// Signal is what s says of the run in its pane.
func (s ProgramStatus) Signal() harness.Signal {
	switch s.State {
	case "working":
		return busy
	case "blocked":
		return s.blocked()
	case "done", "idle":
		// It goes from done or error to idle at your next key in the pane, and
		// straight to idle as you interrupt a turn.
		return turnDone
	case "error":
		return failedWith("")
	case "clear":
		if s.Prompt == "" {
			return harness.Signal{Exit: model.ExitOnPurpose}
		}
	}
	return harness.Signal{}
}

// blocked is a wait on you. Which request it is, a hook says, so it is a
// follow-up of one already known.
func (s ProgramStatus) blocked() harness.Signal {
	dialog := harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseDialog}
	switch {
	case s.Prompt == promptTrust:
		dialog.Detail = "trust the folder"
		return dialog
	case s.Prompt == promptHooks:
		dialog.Detail = "review the hooks"
		return dialog
	case s.Kind == "permission":
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "permission prompt", FollowUp: true}
	case s.Kind == "question":
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: detailQuestion, FollowUp: true}
	}
	dialog.Detail, dialog.FollowUp = "waiting for you", true
	return dialog
}
