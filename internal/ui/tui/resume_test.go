package tui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

// resumable is a, whose process has ended, as the daemon serves it when it can
// resume the conversation in attn's tmux: with resume.
func resumable(a model.Agent) model.Agent {
	a.Activity, a.PID, a.TTY, a.Terminal = model.ActivityEnded, 0, "", ""
	if !slices.Contains(a.Actions, model.ActionResume) {
		a.Actions = append(slices.Clone(a.Actions), model.ActionResume)
	}
	return a
}

// resumedRun is the run attn's tmux resumes conversations in, in these tests.
const resumedRun = "r-0123456789ab"

// back is a as resume returns it once resumed in attn's tmux: active, at its
// prompt, hosted, detached.
func back(a model.Agent) model.Agent {
	a.State, a.Intent, a.Activity, a.Because, a.Left = model.StateNeedsYou, model.IntentActive, model.ActivityNeedsYou, model.BecauseTurnDone, nil
	a.Runtime, a.RunID, a.PID, a.Detail = model.RuntimeTmux, resumedRun, 4242, "turn done"
	a.Display = model.DisplayFor(model.StateNeedsYou, model.BecauseTurnDone)
	return a
}

// resumed is resume's answer for a: the agent as back has it, and the resume
// started, its run listed by Claude.
func resumed(a model.Agent) model.ActionResult {
	return model.ActionResult{Agent: back(a), Operation: resumeOp(a, model.OperationStarted)}
}

// resuming is resume's answer for a before Claude lists its run: the agent
// still ended, and the resume starting.
func resuming(a model.Agent) model.ActionResult {
	return model.ActionResult{Agent: a, Operation: resumeOp(a, model.OperationStarting)}
}

func resumeOp(a model.Agent, state model.OperationState) *model.Operation {
	return &model.Operation{ID: "o-0123456789ab", Kind: model.OperationResume, Agent: a.ID, Run: resumedRun, State: state, CreatedAt: testNow}
}

// u on an archived agent whose process ended, which the daemon can resume,
// resumes it in attn's tmux instead of showing the pick-up panel: resume is
// asked once, one at a time with Enter, b, s and N, toasting after half a
// second; once back, it opens in the board's split as b does, and the view
// returns to the board with the agent selected. Its status bar says u brings
// it back beside the board. No tab opens.
func TestResumeFromArchived(t *testing.T) {
	agents := archivedAgents()
	agents[3] = resumable(agents[3])
	m, api := archivedModelOf(t, agents, 120, 32)
	m = press(t, m, "j", "j", "j")
	if a, _ := m.archivedSelected(); a.ID != "a-00000000000d" {
		t.Fatalf("on %q", a.Title)
	}
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "u  back beside the board ↗") || strings.Contains(plain, "how to pick it up") {
		t.Errorf("the status bar:\n%s", plain)
	}
	api.result = resumed(agents[3])
	m, cmd := pressCmd(t, m, "u")
	if m.pickUp != nil || m.opening == nil || m.opening.what != "Resuming “nightly import of the bookmark archive” in attn's tmux" {
		t.Fatalf("u: pick-up %v, under way %+v", m.pickUp != nil, m.opening)
	}
	for _, k := range []string{"u", "b", "enter"} {
		if again, _ := pressCmd(t, m, k); len(again.toasts) != 1 || !strings.HasPrefix(again.toasts[0].text, "Still resuming “nightly import") {
			t.Errorf("%s meanwhile: %+v", k, again.toasts)
		}
	}
	m = settle(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionResume || api.acts[0].id != "a-00000000000d" {
		t.Fatalf("acts %+v", api.acts)
	}
	if here := openerOf(m); !slices.Equal(here.opened, []string{"split a-00000000000d"}) {
		t.Errorf("opened %q, want its split alone", here.opened)
	}
	if m.opening != nil || m.archived.open || m.selID != "a-00000000000d" || len(m.toasts) != 1 ||
		m.toasts[0].text != "“nightly import of the bookmark archive” is back, beside the board: needs you" {
		t.Errorf("Archived open %v, selected %q, under way %v, toasts %+v", m.archived.open, m.selID, m.opening != nil, m.toasts)
	}
}

// In a terminal that doesn't split (tmux, Terminal), u resumes the agent and
// opens nothing: the toast says it is back, and Archived stays open with the
// agent selected on the board.
func TestResumeWhereTheBoardDoesntSplit(t *testing.T) {
	agents := archivedAgents()
	agents[3] = resumable(agents[3])
	m, api := archivedModelOf(t, agents, 120, 32)
	openerOf(m).app = model.TerminalTmux
	m = press(t, m, "j", "j", "j")
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "u  back to the board") {
		t.Errorf("the status bar:\n%s", plain)
	}
	api.result = resumed(agents[3])
	m = settle(t, m, cmdOf(t, m, "u"))
	if here := openerOf(m); len(here.opened) != 0 {
		t.Errorf("opened %q", here.opened)
	}
	if !m.archived.open || m.selID != "a-00000000000d" || len(m.toasts) != 1 ||
		m.toasts[0].text != "“nightly import of the bookmark archive” is back on the board, in attn's tmux: needs you" {
		t.Errorf("Archived open %v, selected %q, toasts %+v", m.archived.open, m.selID, m.toasts)
	}

	// On the board likewise: back in attn's tmux, Enter opens it.
	m, api = apiModel(t, loadFixture(t, "mixed"), 120, 32)
	openerOf(m).app = model.TerminalTmux
	a := resumable(m.board.Columns[0].Rows[0])
	m.board.Columns[0].Rows[0], api.f.Board.Columns[0].Rows[0] = a, a
	if hints := m.actionHints(a); !slices.Contains(hints, "resume") {
		t.Errorf("the hints: %q", hints)
	}
	api.result = resumed(a)
	m = settle(t, m, cmdOf(t, m, "u"))
	if want := "“" + a.Title + "” is back in attn's tmux: needs you; ⏎ opens it"; len(m.toasts) != 1 || m.toasts[0].text != want || len(openerOf(m).opened) != 0 {
		t.Errorf("toasts %+v, opened %q; want %q, nothing opened", m.toasts, openerOf(m).opened, want)
	}
	api.result = resuming(a)
	m.toasts = nil
	m = settle(t, m, cmdOf(t, m, "u"))
	if want := "“" + a.Title + "” is resuming in attn's tmux: Claude is starting"; len(m.toasts) != 1 || m.toasts[0].text != want || len(openerOf(m).opened) != 0 {
		t.Errorf("toasts %+v, opened %q; want %q, nothing opened", m.toasts, openerOf(m).opened, want)
	}
}

// On the board, u on an agent whose process ended on its own resumes it in
// attn's tmux and opens it in the board's split: by id once Claude lists it,
// by run id until then, with the split showing Claude starting. The toasts
// say so.
func TestResumeOnTheBoard(t *testing.T) {
	for _, app := range []model.Terminal{model.TerminalITerm2, model.TerminalGhostty} {
		t.Run(app.Name(), func(t *testing.T) {
			m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
			openerOf(m).app = app
			a := resumable(m.board.Columns[0].Rows[0])
			a.Because, a.Detail = model.BecauseExited, "ended · its terminal closed, or it was stopped"
			m.board.Columns[0].Rows[0], api.f.Board.Columns[0].Rows[0] = a, a
			if hints := m.actionHints(a); !slices.Contains(hints, "resume beside ↗") {
				t.Errorf("the hints: %q", hints)
			}
			api.result = resumed(a)
			m = settle(t, m, cmdOf(t, m, "u"))
			if len(api.acts) != 1 || api.acts[0].action != model.ActionResume {
				t.Fatalf("acts %+v", api.acts)
			}
			if want := "“" + a.Title + "” is back, beside the board: needs you"; len(m.toasts) != 1 || m.toasts[0].text != want {
				t.Errorf("toasts %+v, want %q", m.toasts, want)
			}

			// Started but not yet listed by Claude: the split shows its run, and the
			// toast says it is resuming.
			api.result = resuming(resumingOnBoard(a))
			m.toasts = nil
			m = settle(t, m, cmdOf(t, m, "u"))
			if want := "“" + a.Title + "” is resuming beside the board: Claude is starting"; len(m.toasts) != 1 || m.toasts[0].text != want {
				t.Errorf("toasts %+v, want %q", m.toasts, want)
			}
			if here := openerOf(m); !slices.Equal(here.opened, []string{"split " + a.ID, "split " + resumedRun}) {
				t.Errorf("opened %q, want its split by its id, then by its run's", here.opened)
			}
		})
	}
}

// resumingOnBoard is a as resume returns it once attn has started resuming it
// but Claude hasn't listed it: on the board, in Needs you, saying so.
func resumingOnBoard(a model.Agent) model.Agent {
	a.State, a.Intent, a.Because, a.Left = model.StateNeedsYou, model.IntentActive, model.BecauseExited, nil
	a.Detail, a.Display = "resuming it in attn's tmux", model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
	return a
}

// From Archived, u on an ended agent that attn starts resuming before Claude
// lists it: its run still opens in the split. One you archived stays in
// Archived until Claude lists it, as the toast says, with Archived open; one
// that left the board when its process ended is back on the board, which the
// view returns to with the agent selected.
func TestResumingFromArchived(t *testing.T) {
	agents := archivedAgents()
	agents[1], agents[3] = resumable(agents[1]), resumable(agents[3])
	m, api := archivedModelOf(t, agents, 120, 32)
	selected := m.selID
	m = press(t, m, "j")
	done := agents[1]
	done.Detail = "resuming it in attn's tmux"
	api.result = resuming(done)
	m = settle(t, m, cmdOf(t, m, "u"))
	if want := "“" + done.Title + "” is resuming beside the board: it's on the board once Claude lists it"; len(m.toasts) != 1 || m.toasts[0].text != want || m.selID != selected || !m.archived.open {
		t.Errorf("one you archived: Archived open %v, selected %q, toasts %+v; want %q", m.archived.open, m.selID, m.toasts, want)
	}

	m.toasts = nil
	m = press(t, m, "j", "j")
	api.result = resuming(resumingOnBoard(agents[3]))
	m = settle(t, m, cmdOf(t, m, "u"))
	if want := "“" + agents[3].Title + "” is resuming beside the board: needs you"; len(m.toasts) != 1 || m.toasts[0].text != want || m.selID != agents[3].ID || m.archived.open {
		t.Errorf("one that had ended: Archived open %v, selected %q, toasts %+v; want %q", m.archived.open, m.selID, m.toasts, want)
	}
	if here := openerOf(m); !slices.Equal(here.opened, []string{"split " + resumedRun, "split " + resumedRun}) {
		t.Errorf("opened %q, want the runs' splits", here.opened)
	}
}

// u from Archived on an attn-hosted agent whose Claude still runs (marked
// done, session open) brings it back to the board and opens it in the split,
// as b does: no resume to wait for, back on the board, agent selected. An
// agent run in your own tab has no split: u just brings it back, Archived
// staying open.
func TestBringBackAHostedAgentBeside(t *testing.T) {
	agents := archivedAgents()
	hosted := &agents[0]
	hosted.Runtime, hosted.RunID, hosted.Terminal, hosted.TTY = model.RuntimeTmux, resumedRun, model.TerminalTmux, ""
	m, api := archivedModelOf(t, agents, 120, 32)
	if plain := ansi.Strip(m.View().Content); !strings.Contains(plain, "u  back beside the board ↗") {
		t.Errorf("the status bar:\n%s", plain)
	}
	api.result = model.ActionResult{Agent: back(*hosted), Change: 41}
	m, cmd := pressCmd(t, m, "u")
	if m.opening == nil || m.opening.what != "Bringing “fix token refresh race” back beside the board" {
		t.Fatalf("u: under way %+v", m.opening)
	}
	m = settle(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionResume || api.acts[0].id != hosted.ID {
		t.Fatalf("acts %+v", api.acts)
	}
	if here := openerOf(m); !slices.Equal(here.opened, []string{"split " + hosted.ID}) {
		t.Errorf("opened %q", here.opened)
	}
	if m.archived.open || m.selID != hosted.ID || len(m.toasts) != 1 || m.toasts[0].text != "“fix token refresh race” is back, beside the board: needs you" {
		t.Errorf("Archived open %v, selected %q, toasts %+v", m.archived.open, m.selID, m.toasts)
	}

	m, api = archivedModel(t, 120, 32)
	api.result = model.ActionResult{Agent: back(archivedAgents()[0]), Change: 41}
	m, cmd = pressCmd(t, m, "u")
	if m.opening != nil {
		t.Fatalf("u on one of yours: under way %+v", m.opening)
	}
	m = settle(t, m, cmd)
	if len(openerOf(m).opened) != 0 || !m.archived.open || len(m.toasts) != 1 || m.toasts[0].text != "“fix token refresh race” is back on the board: needs you" {
		t.Errorf("one of yours: opened %q, Archived open %v, toasts %+v", openerOf(m).opened, m.archived.open, m.toasts)
	}
}

// On the board, u on a held, attn-hosted agent whose Claude runs only makes it
// active again; nothing opens.
func TestResumeAHeldAgentOpensNothing(t *testing.T) {
	m, api, here := hostedModel(t, model.TerminalITerm2, 120, 32)
	race := m.board.Columns[0].Rows[1]
	race.State, race.Intent, race.Actions = model.StatePaused, model.IntentPaused, append(slices.Clone(race.Actions), model.ActionResume)
	m.board.Columns[0].Rows[1] = race
	if hints := m.actionHints(race); !slices.Contains(hints, "resume") {
		t.Errorf("the hints: %q", hints)
	}
	api.result = model.ActionResult{Agent: back(race), Change: 41}
	m, cmd := pressCmd(t, m, "u")
	if m.opening != nil {
		t.Fatalf("u: under way %+v", m.opening)
	}
	m = settle(t, m, cmd)
	if len(api.acts) != 1 || api.acts[0].action != model.ActionResume || len(here.opened) != 0 {
		t.Errorf("acts %+v, opened %q; want it resumed, nothing opened", api.acts, here.opened)
	}
}

// Where the split can't show it, the agent is back anyway, and the toasts say
// so, then why the split failed (b's words) with the command to open it by
// hand, by run id until Claude lists it. Where the split shows it but
// couldn't be brought forward, it is beside the board, and the toast says
// why. Nothing opens in its place.
func TestResumeWhereTheSplitCant(t *testing.T) {
	denied := fmt.Errorf("iTerm2: %w: %w", terminal.ErrNotPermitted,
		&procutil.ExitError{Code: 1, Stderr: "execution error: Not authorized to send Apple events to iTerm2. (-1743)"})
	allow := "macOS doesn't let attn control iTerm2: allow it in System Settings › Privacy & Security › Automation, under the terminal attn runs in"
	for _, tt := range []struct {
		name     string
		starting bool
		err      error
		want     []string
	}{
		{"scripting denied", false, denied, []string{
			"“M5 weekly digest” is back in attn's tmux: needs you; ⏎ opens it",
			"attn attach a-000000000001 opens “M5 weekly digest” in a terminal. " + allow,
		}},
		{"scripting denied, Claude starting", true, denied, []string{
			"“M5 weekly digest” is resuming in attn's tmux: Claude is starting",
			"attn attach " + resumedRun + " opens “M5 weekly digest” in a terminal. " + allow,
		}},
		{"its run ended at once", false, fmt.Errorf("%w: no session", terminal.ErrRunEnded), []string{
			"“M5 weekly digest” is back in attn's tmux: needs you; ⏎ opens it",
			"“M5 weekly digest” has ended: attn's tmux no longer runs it",
		}},
		{"in the split, not brought forward", false, fmt.Errorf("%w: %w", terminal.ErrShownNotFocused, denied), []string{
			"“M5 weekly digest” is back, beside the board: needs you",
			"“M5 weekly digest” is in the split beside the board, but attn couldn't bring it to the front: " + allow,
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
			a := resumable(m.board.Columns[0].Rows[0])
			m.board.Columns[0].Rows[0], api.f.Board.Columns[0].Rows[0] = a, a
			api.result = resumed(a)
			if tt.starting {
				api.result = resuming(resumingOnBoard(a))
			}
			here := openerOf(m)
			here.err = tt.err
			m = settle(t, m, cmdOf(t, m, "u"))
			if got := toastTexts(m); !slices.Equal(got, tt.want) {
				t.Errorf("toasts %q\nwant %q", got, tt.want)
			}
			if len(here.opened) != 1 || !strings.HasPrefix(here.opened[0], "split ") || m.opening != nil {
				t.Errorf("opened %q, under way %v; want the split alone", here.opened, m.opening != nil)
			}
		})
	}
}

// The split gets its own openBudget after the resume answers, as b does: a
// terminal app that doesn't answer is cut off, the agent back anyway, and the
// toast says why. Time is synctest's.
func TestResumeSplitTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
		a := resumable(m.board.Columns[0].Rows[0])
		m.board.Columns[0].Rows[0], api.f.Board.Columns[0].Rows[0] = a, a
		api.result = resumed(a)
		openerOf(m).hangs = true
		start := time.Now()
		m = settle(t, m, cmdOf(t, m, "u"))
		if took := time.Since(start); took != openBudget {
			t.Errorf("took %s, want %s", took, openBudget)
		}
		want := []string{
			"“M5 weekly digest” is back in attn's tmux: needs you; ⏎ opens it",
			"attn attach a-000000000001 opens “M5 weekly digest” in a terminal: nothing answered in 5s, so attn stopped. If macOS asks whether attn may control iTerm2, allow it, then try again",
		}
		if got := toastTexts(m); !slices.Equal(got, want) || m.opening != nil {
			t.Errorf("toasts %q, under way %v\nwant %q", got, m.opening != nil, want)
		}
	})
}

// A refused resume toasts why in the daemon's words (folder gone, or already
// resuming); one attn can't resume here (no tmux) shows the pick-up panel.
// Neither opens anything.
func TestResumeRefused(t *testing.T) {
	agents := archivedAgents()
	agents[3] = resumable(agents[3])
	m, api := archivedModelOf(t, agents, 120, 32)
	m = press(t, m, "j", "j", "j")
	api.err = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
		Type: model.ProblemCantResume, Detail: "its folder, /Users/you/projects/curio, is gone",
	}}
	m = settle(t, m, cmdOf(t, m, "u"))
	if len(m.toasts) != 1 || m.toasts[0].kind != toastErr ||
		m.toasts[0].text != "resume “nightly import of the bookmark archive”: its folder, /Users/you/projects/curio, is gone" {
		t.Errorf("toasts %+v", m.toasts)
	}

	api.err = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{
		Type: model.ProblemProcessEnded, Detail: "its process has ended, and attn can't start Claude here (tmux isn't installed); to pick it up, run this in a terminal: cd …",
	}}
	m.toasts = nil
	m = settle(t, m, cmdOf(t, m, "u"))
	if m.pickUp == nil || m.pickUp.ID != "a-00000000000d" || len(m.toasts) != 0 {
		t.Errorf("no tmux: pick-up %v, toasts %+v", m.pickUp, m.toasts)
	}
	if here := openerOf(m); len(here.opened) != 0 || !m.archived.open {
		t.Errorf("opened %q, Archived open %v; want nothing opened, Archived as it was", here.opened, m.archived.open)
	}
}

// recovered is the mixed board after attn's tmux stopped and attn resumed its
// agents: one back at its prompt after a restart, one whose turn was cut
// short, and one attn couldn't resume, which needs you, saying why, with
// resume offered to retry.
func recovered(t *testing.T) fixture {
	t.Helper()
	f := loadFixture(t, "mixed")
	rows := f.Board.Columns[0].Rows
	for i, detail := range map[int]string{3: "resumed after a restart", 4: "its turn was cut short"} {
		rows[i].Runtime, rows[i].RunID, rows[i].Terminal, rows[i].Detail = model.RuntimeTmux, "r-00000000000"+string(rune('a'+i)), model.TerminalTmux, detail
	}
	rows[2] = resumable(rows[2])
	rows[2].Because, rows[2].Detail = model.BecauseExited, "couldn't resume: its folder, /Users/you/projects/curio, is gone"
	rows[2].Display = model.DisplayFor(model.StateNeedsYou, model.BecauseExited)
	return f
}

// Resumes done during recovery, which nobody asked for, open nothing: the
// board takes in the agents brought back, from Archived too, and only their
// cards say so.
func TestRecoveryOpensNothing(t *testing.T) {
	m, api := archivedModelOf(t, archivedAgents(), 120, 32)
	api.f = recovered(t)
	m = settle(t, m, func() tea.Msg { return noticeMsg{event: client.Event{Type: client.EventChange}} })
	if api.fetches == 0 || m.board.Columns[0].Rows[3].Detail != "resumed after a restart" {
		t.Fatalf("fetches %d; the board not taken in", api.fetches)
	}
	if here := openerOf(m); len(here.opened) != 0 || len(m.toasts) != 0 || m.opening != nil || !m.archived.open {
		t.Errorf("opened %q, toasts %+v, under way %v, Archived open %v; want nothing opened or said", here.opened, m.toasts, m.opening != nil, m.archived.open)
	}
}

// Golden frames of a recovered board: the cards, then u resuming the one attn
// couldn't, and the toast once back, beside the board and, where the board
// doesn't split, in attn's tmux; then both toasts where the split failed.
func TestResumeGolden(t *testing.T) {
	resume := func(t *testing.T, w, h int, setup func(*fakeOpener)) Model {
		m, api := apiModel(t, recovered(t), w, h)
		setup(openerOf(m))
		m = press(t, m, "j", "j")
		a, _ := m.selected()
		api.result = resumed(a)
		return settle(t, m, cmdOf(t, m, "u"))
	}
	for _, tc := range []struct {
		name string
		w, h int
		make func(t *testing.T) Model
	}{
		{"recovered_120x32", 120, 32, func(t *testing.T) Model { return boardModel(t, recovered(t), 120, 32) }},
		{"recovered_160x40", 160, 40, func(t *testing.T) Model { return boardModel(t, recovered(t), 160, 40) }},
		{"resumed_toast_80x24", 80, 24, func(t *testing.T) Model {
			return resume(t, 80, 24, func(o *fakeOpener) { o.app = model.TerminalTmux })
		}},
		{"resumed_beside_toast_80x24", 80, 24, func(t *testing.T) Model { return resume(t, 80, 24, func(*fakeOpener) {}) }},
		{"resumed_split_denied_120x32", 120, 32, func(t *testing.T) Model {
			return resume(t, 120, 32, func(o *fakeOpener) {
				o.err = fmt.Errorf("iTerm2: %w: %w", terminal.ErrNotPermitted, context.DeadlineExceeded)
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.make(t)
			m = send(t, m, tea.WindowSizeMsg{Width: tc.w, Height: tc.h})
			checkGolden(t, tc.name, ansi.Strip(m.View().Content))
		})
	}
}

// fresh is res with a resume that started the agent afresh, its conversation
// never having begun.
func fresh(res model.ActionResult) model.ActionResult {
	op := *res.Operation
	op.Fresh = true
	res.Operation = &op
	return res
}

// u on an agent whose conversation never began, which attn starts afresh,
// says it started (or is starting, until Claude lists it) and why, beside the
// board or, without a split, in attn's tmux, from Archived and on the board.
// One you archived reaches the board once Claude lists it.
func TestResumeAfreshSays(t *testing.T) {
	agents := archivedAgents()
	agents[1], agents[3] = resumable(agents[1]), resumable(agents[3])
	done, ended := "“"+agents[1].Title+"”", "“"+agents[3].Title+"”"
	for _, tt := range []struct {
		name   string
		splits bool
		agent  int
		answer func(model.Agent) model.ActionResult
		want   string
	}{
		{"beside the board", true, 3, resumed, ended + " started again beside the board: it had no conversation yet"},
		{"beside the board, Claude starting", true, 3, func(a model.Agent) model.ActionResult { return resuming(resumingOnBoard(a)) },
			ended + " is starting again beside the board: it had no conversation yet"},
		{"one you archived, Claude starting", true, 1, resuming, done + " is starting again beside the board: it's on the board once Claude lists it"},
		{"where the board doesn't split", false, 3, resumed, ended + " started again on the board, in attn's tmux: it had no conversation yet"},
		{"where the board doesn't split, Claude starting", false, 3, func(a model.Agent) model.ActionResult { return resuming(resumingOnBoard(a)) },
			ended + " is starting again on the board, in attn's tmux: it had no conversation yet"},
		{"where the board doesn't split, one you archived", false, 1, resuming, done + " is starting again in attn's tmux: it's on the board once Claude lists it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, api := archivedModelOf(t, agents, 120, 32)
			if !tt.splits {
				openerOf(m).app = model.TerminalTmux
			}
			for range tt.agent {
				m = press(t, m, "j")
			}
			api.result = fresh(tt.answer(agents[tt.agent]))
			m = settle(t, m, cmdOf(t, m, "u"))
			if len(m.toasts) != 1 || m.toasts[0].text != tt.want {
				t.Errorf("toasts %+v, want %q", m.toasts, tt.want)
			}
		})
	}

	m, api := apiModel(t, loadFixture(t, "mixed"), 120, 32)
	openerOf(m).app = model.TerminalTmux
	a := resumable(m.board.Columns[0].Rows[0])
	m.board.Columns[0].Rows[0], api.f.Board.Columns[0].Rows[0] = a, a
	title := "“" + a.Title + "”"
	for _, tt := range []struct {
		answer model.ActionResult
		want   string
	}{
		{fresh(resumed(a)), title + " started again in attn's tmux: it had no conversation yet; ⏎ opens it"},
		{fresh(resuming(resumingOnBoard(a))), title + " is starting again in attn's tmux: it had no conversation yet"},
	} {
		api.result = tt.answer
		m.toasts = nil
		m = settle(t, m, cmdOf(t, m, "u"))
		if len(m.toasts) != 1 || m.toasts[0].text != tt.want {
			t.Errorf("on the board: toasts %+v, want %q", m.toasts, tt.want)
		}
	}
}
