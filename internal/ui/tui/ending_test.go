package tui

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// endingModel is the hosted fixture's board at w×h with the attn-hosted
// agent selected, busy being what the daemon says its Claude is doing (""
// at its prompt).
func endingModel(t *testing.T, w, h int, busy string) (Model, *fakeAPI) {
	t.Helper()
	f := hostedFixture(t)
	race := &f.Board.Columns[0].Rows[1]
	race.Busy = busy
	m, api := apiModel(t, f, w, h)
	return press(t, m, "j"), api
}

// D on an attn-hosted agent at its prompt ends its Claude at once without
// asking; X asks as usual and says its Claude ends. The toast says attn ends
// it. On one of your own, either key asks as usual, with no word of Claude.
func TestArchivingAHostedAgentAtItsPrompt(t *testing.T) {
	m, api := endingModel(t, 120, 32, "")
	race := m.board.Columns[0].Rows[1]
	api.result = model.ActionResult{Agent: done(race), Change: 9, Ending: race.RunID}
	m, cmd := pressCmd(t, m, "D")
	if m.form != nil || cmd == nil {
		t.Fatalf("D: form %+v, cmd %v; want it done at once", m.form, cmd != nil)
	}
	m = run(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionDone || api.acts[0].req != (model.ActionRequest{}) {
		t.Errorf("acts %+v, want done, asking nothing of its Claude", api.acts)
	}
	if len(m.toasts) != 1 || m.toasts[0].text != "“token refresh, safely” → done; attn is ending its Claude" {
		t.Errorf("toasts %+v", m.toasts)
	}

	m, _ = endingModel(t, 120, 32, "")
	m = press(t, m, "X")
	if m.form == nil || m.form.busy != "" || !m.form.ends {
		t.Fatalf("X: form %+v, want the confirmation saying its Claude ends", m.form)
	}
	box := wordsIn(m.formBox(*m.form))
	if !strings.Contains(box, "Drop “token refresh, safely”?") || !strings.Contains(box, "Its Claude ends, and it moves to Archived. u resumes it later.") ||
		!strings.Contains(box, " enter drop ") {
		t.Errorf("X's confirmation:\n%s", box)
	}

	yours, _ := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	yours = press(t, yours, "X")
	if yours.form == nil || yours.form.ends || strings.Contains(ansi.Strip(yours.formBox(*yours.form)), "Claude") {
		t.Errorf("X on one of yours: %+v", yours.form)
	}
	if yours = press(t, yours, "esc", "D"); yours.form != nil {
		t.Errorf("D on one of yours asked: %+v", yours.form)
	}
}

// D or X on an attn-hosted agent whose Claude is working asks whether to end
// it, saying what it's doing: e ends it, l leaves it running, each sent as
// the action's process and toasted; n and Esc cancel, and Enter and y do
// nothing, since neither answer is the safe default.
func TestArchivingAHostedAgentThatWorks(t *testing.T) {
	for _, tt := range []struct {
		action, key string
		answer      string
		process     model.ProcessChoice
		toast       string
	}{
		{model.ActionDone, "D", keyEndIt, model.ProcessEnd, "“token refresh, safely” → done; attn is ending its Claude"},
		{model.ActionDone, "D", keyLeaveRunning, model.ProcessKeep, "“token refresh, safely” → done; its Claude runs on"},
		{model.ActionDrop, "X", keyEndIt, model.ProcessEnd, "“token refresh, safely” → dropped; attn is ending its Claude"},
		{model.ActionDrop, "X", keyLeaveRunning, model.ProcessKeep, "“token refresh, safely” → dropped; its Claude runs on"},
	} {
		t.Run(tt.action+" "+tt.answer, func(t *testing.T) {
			m, api := endingModel(t, 120, 32, "has 2 subagents running")
			race := m.board.Columns[0].Rows[1]
			api.result = model.ActionResult{Agent: archivedAs(race, tt.action), Change: 9}
			if tt.process == model.ProcessEnd {
				api.result.Ending = race.RunID
			}
			m = press(t, m, tt.key)
			if m.form == nil || m.form.busy != "“token refresh, safely” has 2 subagents running" {
				t.Fatalf("%s: form %+v, want it asking", tt.key, m.form)
			}
			for _, k := range []string{"enter", "y"} {
				if m, cmd := pressCmd(t, m, k); cmd != nil || m.form == nil {
					t.Fatalf("%s answered the question: cmd %v, form %+v", k, cmd != nil, m.form)
				}
			}
			m, cmd := pressCmd(t, m, tt.answer)
			if m.form != nil || cmd == nil {
				t.Fatalf("%s: form %+v, cmd %v", tt.answer, m.form, cmd != nil)
			}
			m = run(t, m, cmd)
			if len(api.acts) != 1 || api.acts[0].action != tt.action || api.acts[0].req.Process != tt.process {
				t.Errorf("acts %+v, want %s with process %s", api.acts, tt.action, tt.process)
			}
			if len(m.toasts) != 1 || m.toasts[0].text != tt.toast {
				t.Errorf("toasts %+v, want %q", m.toasts, tt.toast)
			}
		})
	}
	for _, k := range []string{"n", "esc"} {
		m, api := endingModel(t, 120, 32, "is working")
		m = press(t, m, "D", k)
		if m.form != nil || len(api.acts) != 0 {
			t.Errorf("%s: form %+v, acts %+v; want it cancelled", k, m.form, api.acts)
		}
	}
}

// Ending an OpenCode agent attn hosts says so in OpenCode's name: X's
// confirmation, and the toasts of e and l on a working one.
func TestArchivingAHostedOpenCodeAgent(t *testing.T) {
	f := hostedFixture(t)
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: model.HarnessOpenCode, Name: "OpenCode",
		Capabilities: []string{"hooks", "transcripts", "end", "arguments", "versions", "served", "begin", "interrupt"}})
	race := &f.Board.Columns[0].Rows[1]
	race.Harness, race.PID = model.HarnessOpenCode, 0
	m, _ := apiModel(t, f, 120, 32)
	m = press(t, m, "j", "X")
	if box := wordsIn(m.formBox(*m.form)); !strings.Contains(box, "Its OpenCode ends, and it moves to Archived. u resumes it later.") {
		t.Errorf("X's confirmation:\n%s", box)
	}
	for answer, toast := range map[string]string{keyEndIt: "“token refresh, safely” → done; attn is ending its OpenCode", keyLeaveRunning: "“token refresh, safely” → done; its OpenCode runs on"} {
		race.Busy = "is working"
		m, api := apiModel(t, f, 120, 32)
		api.result = model.ActionResult{Agent: archivedAs(*race, model.ActionDone), Change: 9}
		if answer == keyEndIt {
			api.result.Ending = race.RunID
		}
		m, cmd := pressCmd(t, press(t, m, "j", "D"), answer)
		if m = run(t, m, cmd); len(m.toasts) != 1 || m.toasts[0].text != toast {
			t.Errorf("%s: toasts %+v, want %q", answer, m.toasts, toast)
		}
	}
}

// D on an agent seen at its prompt that has since started working: the
// daemon refuses it as working and the board then asks, in the daemon's
// words, over that agent; if you moved on, a toast says why.
func TestArchivingAHostedAgentThatBeganWorking(t *testing.T) {
	refusal := &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
		Type: model.ProblemWorking, Detail: "“token refresh, safely” is working",
	}}
	m, api := endingModel(t, 120, 32, "")
	api.err = refusal
	m, cmd := pressCmd(t, m, "D")
	m = run(t, m, cmd)
	if m.form == nil || m.form.busy != "“token refresh, safely” is working" || len(m.toasts) != 0 {
		t.Fatalf("refused as working: form %+v, toasts %+v; want it asking", m.form, m.toasts)
	}
	api.err = nil
	m, cmd = pressCmd(t, m, keyEndIt)
	run(t, m, cmd)
	if len(api.acts) != 2 || api.acts[1].req.Process != model.ProcessEnd {
		t.Errorf("acts %+v, want done again, ending it", api.acts)
	}

	m, api = endingModel(t, 120, 32, "")
	api.err = refusal
	m, cmd = pressCmd(t, m, "D")
	m = press(t, m, "k")
	m = run(t, m, cmd)
	if m.form != nil || len(m.toasts) != 1 || m.toasts[0].text != "“token refresh, safely” is working; D asks whether to end it" {
		t.Errorf("refused once you moved on: form %+v, toasts %+v", m.form, m.toasts)
	}
}

// The question, and Drop's confirmation of an attn-hosted agent at its
// prompt, at each checked size.
func TestEndingGolden(t *testing.T) {
	for _, size := range [][2]int{{80, 24}, {120, 32}, {160, 40}, {200, 50}} {
		golden(t, fmt.Sprintf("end_working_%dx%d", size[0], size[1]), endWorking(t, size[0], size[1]))
		golden(t, fmt.Sprintf("drop_hosted_%dx%d", size[0], size[1]), dropHosted(t, size[0], size[1]))
	}
}

// endWorking is D on an attn-hosted agent whose Claude is working, asking.
func endWorking(t *testing.T, w, h int) Model {
	t.Helper()
	m, _ := endingModel(t, w, h, "has 2 subagents · 1 shell running")
	return press(t, m, "D")
}

// dropHosted is X on an attn-hosted agent at its prompt, confirming.
func dropHosted(t *testing.T, w, h int) Model {
	t.Helper()
	m, _ := endingModel(t, w, h, "")
	return press(t, m, "X")
}

// done is a as the daemon returns it after done.
func done(a model.Agent) model.Agent { return archivedAs(a, model.ActionDone) }

// archivedAs is a as the daemon returns it after action (done or drop).
func archivedAs(a model.Agent, action string) model.Agent {
	a.State, a.Intent, a.Detail = model.StateDone, model.IntentDone, "done"
	if action == model.ActionDrop {
		a.State, a.Intent, a.Detail = model.StateDropped, model.IntentDropped, "dropped"
	}
	a.Display = model.DisplayFor(a.State, "")
	return a
}
