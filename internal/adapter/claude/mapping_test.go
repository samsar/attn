package claude

import (
	"testing"

	"github.com/samsar/attn/internal/model"
)

func TestMapInteractive(t *testing.T) {
	tests := []struct {
		status, waitingFor string
		activity           model.Activity
		because            model.Because
		detail             string
	}{
		{"busy", "", model.ActivityRunning, "", "busy"},
		{"waiting", "permission prompt", model.ActivityNeedsYou, model.BecauseApproval, "permission prompt"},
		{"waiting", "sandbox request", model.ActivityNeedsYou, model.BecauseApproval, "sandbox request"},
		{"waiting", "worker request", model.ActivityNeedsYou, model.BecauseApproval, "worker request"},
		{"waiting", "input needed", model.ActivityNeedsYou, model.BecauseQuestion, "input needed"},
		{"waiting", "dialog open", model.ActivityNeedsYou, model.BecauseDialog, "dialog open"},
		{"waiting", "goal proposal", model.ActivityNeedsYou, model.BecauseDialog, "goal proposal"},
		{"waiting", "a dialog from a later claude", model.ActivityNeedsYou, model.BecauseDialog, "a dialog from a later claude"},
		{"waiting", "", model.ActivityNeedsYou, model.BecauseDialog, "waiting"},
		{"idle", "", model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"},
		{"", "", model.ActivityUnknown, "", "unknown: no status"},
		{"shell", "", model.ActivityUnknown, "", `unknown: status "shell"`},
	}
	for _, tt := range tests {
		e := Entry{Kind: model.KindInteractive, Status: tt.status, WaitingFor: tt.waitingFor}
		activity, because, detail := Map(e)
		if activity != tt.activity || because != tt.because || detail != tt.detail {
			t.Errorf("Map(status %q, waitingFor %q) = (%s, %q, %q), want (%s, %q, %q)",
				tt.status, tt.waitingFor, activity, because, detail, tt.activity, tt.because, tt.detail)
		}
	}
}

func TestMapBackground(t *testing.T) {
	tests := []struct {
		state, status, waitingFor, needs string
		activity                         model.Activity
		because                          model.Because
		detail                           string
	}{
		{"working", "busy", "", "", model.ActivityRunning, "", "working"},
		{"blocked", "waiting", "permission prompt", "", model.ActivityNeedsYou, model.BecauseApproval, "permission prompt"},
		{"blocked", "waiting", "sandbox request", "", model.ActivityNeedsYou, model.BecauseApproval, "sandbox request"},
		{"blocked", "waiting", "worker request", "", model.ActivityNeedsYou, model.BecauseApproval, "worker request"},
		{"blocked", "waiting", "input needed", "", model.ActivityNeedsYou, model.BecauseQuestion, "input needed"},
		{"blocked", "waiting", "goal proposal", "", model.ActivityNeedsYou, model.BecauseDialog, "goal proposal"},
		// What Claude says it waits on wins over the job's needs.
		{"blocked", "waiting", "permission prompt", "choose: allow or deny the computer-use action", model.ActivityNeedsYou, model.BecauseApproval, "permission prompt"},
		{"blocked", "waiting", "dialog open", "send a prompt to start", model.ActivityNeedsYou, model.BecauseDialog, "dialog open"},
		// Blocked with no reason named: the job state's needs, never a dialog.
		{"blocked", "idle", "", "send a prompt to start", model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"},
		{"blocked", "idle", "", "Should I open the pull request now?", model.ActivityNeedsYou, model.BecauseQuestion, "Should I open the pull request now?"},
		{"blocked", "idle", "", "approve 2 new project MCP servers (notes, search) — attach to respond", model.ActivityNeedsYou, model.BecauseQuestion, "approve 2 new project MCP servers (notes, search) — attach to respond"},
		{"blocked", "idle", "", "login required — run /login", model.ActivityNeedsYou, model.BecauseError, "login required — run /login"},
		{"blocked", "idle", "", "rate limited — wait and retry", model.ActivityNeedsYou, model.BecauseError, "rate limited — wait and retry"},
		{"blocked", "idle", "", "usage limit reached — check plan", model.ActivityNeedsYou, model.BecauseError, "usage limit reached — check plan"},
		{"blocked", "idle", "", "API overloaded — wait and retry", model.ActivityNeedsYou, model.BecauseError, "API overloaded — wait and retry"},
		{"blocked", "idle", "", "API unavailable — retry", model.ActivityNeedsYou, model.BecauseError, "API unavailable — retry"},
		{"blocked", "idle", "", "rate limited, so I stopped here", model.ActivityNeedsYou, model.BecauseQuestion, "rate limited, so I stopped here"},
		{"blocked", "idle", "", "", model.ActivityNeedsYou, model.BecauseQuestion, "waiting for you"},
		{"blocked", "", "", "", model.ActivityNeedsYou, model.BecauseQuestion, "waiting for you"},
		{"blocked", "waiting", "", "", model.ActivityNeedsYou, model.BecauseQuestion, "waiting for you"},
		{"done", "", "", "", model.ActivityNeedsYou, model.BecauseTurnDone, "done"},
		{"failed", "idle", "", "", model.ActivityNeedsYou, model.BecauseError, "failed"},
		{"stopped", "", "", "", model.ActivityEnded, "", "stopped"},
		// Needs count only while blocked.
		{"working", "idle", "", "send a prompt to start", model.ActivityRunning, "", "working"},
		{"done", "", "", "Should I open the pull request now?", model.ActivityNeedsYou, model.BecauseTurnDone, "done"},
		// No state: the interactive rules apply to the status.
		{"", "idle", "", "", model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"},
		{"", "idle", "", "Should I open the pull request now?", model.ActivityNeedsYou, model.BecauseTurnDone, "turn done"},
		{"", "busy", "", "", model.ActivityRunning, "", "busy"},
		{"", "", "", "", model.ActivityUnknown, "", "unknown: no status"},
		{"paused", "", "", "", model.ActivityUnknown, "", `unknown: state "paused"`},
	}
	for _, tt := range tests {
		e := Entry{Kind: model.KindBackground, State: tt.state, Status: tt.status, WaitingFor: tt.waitingFor, Needs: tt.needs}
		activity, because, detail := Map(e)
		if activity != tt.activity || because != tt.because || detail != tt.detail {
			t.Errorf("Map(state %q, status %q, waitingFor %q, needs %q) = (%s, %q, %q), want (%s, %q, %q)",
				tt.state, tt.status, tt.waitingFor, tt.needs, activity, because, detail, tt.activity, tt.because, tt.detail)
		}
	}
}
