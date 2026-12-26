package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/model/modeltest"
	"github.com/samsar/attn/internal/terminal"
)

// ofMeridian makes a an agent of Meridian's, at its prompt in its own folder.
func ofMeridian(a *model.Agent) {
	a.Harness, a.SessionID, a.Job, a.Spent, a.Tab = modeltest.Meridian, "mer-1", "", nil, nil
	a.Cwd, a.Folder, a.Version = "/Users/test/projects/proj-1", "proj-1", "0.8.0"
}

// withMeridian is f with its first agent Meridian's, which attn does
// capabilities for, 0.9.0 installed.
func withMeridian(f fixture, capabilities ...string) fixture {
	ofMeridian(&f.Board.Columns[0].Rows[0])
	f.Status.Harnesses = append(f.Status.Harnesses, model.HarnessStatus{ID: modeltest.Meridian, Name: modeltest.MeridianName, Capabilities: capabilities})
	f.Board.Harnesses = append(f.Board.Harnesses, model.HarnessVersions{ID: modeltest.Meridian, Installed: "0.9.0", Behind: 1})
	return f
}

// says fails the test unless what m shows for what is want, or, for want
// ending in …, begins with it; and if it is in another harness's words.
func says(t *testing.T, what, got, want string) {
	t.Helper()
	modeltest.NoClaude(t, got)
	if start, ok := strings.CutSuffix(want, "…"); got != want && (!ok || !strings.HasPrefix(got, start)) {
		t.Errorf("%s: %q\nwant %q", what, got, want)
	}
}

// Opened, or said how to open, an agent of a third harness is spoken of in its
// own words with its own command; one of a harness attn's table doesn't know is
// given no command at all.
func TestOpenedInItsOwnWords(t *testing.T) {
	unshownAs := func(harness string) model.Agent {
		a := model.Agent{ID: "a-1", Title: "fix it", Kind: model.KindBackground, State: model.StateRunning, Activity: model.ActivityRunning}
		ofMeridian(&a)
		a.Harness, a.Job = harness, "5f3e9a1c"
		return a
	}
	mer, pi := unshownAs(modeltest.Meridian), unshownAs("pi")
	_, how := fallback(mer, terminal.ErrUnsupported)
	says(t, "Enter on one no terminal shows", how, "mer resume mer-1 in /Users/test/projects/proj-1 opens “fix it”: Meridian runs it on with no window open")
	says(t, "its needs-you line", opensUnshown(mer), "mer resume mer-1 opens it, in its folder")
	_, how = fallback(pi, terminal.ErrUnsupported)
	says(t, "Enter on an unknown harness's", how, "“fix it”: it runs in the background, and no terminal attn can find shows it")
	says(t, "its needs-you line", opensUnshown(pi), "no terminal attn can find shows it")

	mer.Runtime, mer.RunID, mer.ShownBy = model.RuntimeTmux, "r-0123456789ab", &model.ShownBy{}
	says(t, "one another session shows", hostedNoTab(mer), "attn attach a-1 opens “fix it” in a terminal: it runs in attn's tmux")
	openCode := mer
	openCode.Harness = model.HarnessOpenCode
	says(t, "one another of OpenCode's shows", hostedNoTab(openCode), "attn attach a-1 opens “fix it” in a terminal: it runs in attn's tmux")

	m := boardModel(t, withMeridian(cardFixture(t)), 120, 32)
	for harness, want := range map[string]string{
		modeltest.Meridian: "resume it in its folder (mer resume), or mark it done (D)",
		"pi":               "resume it in its folder, or mark it done (D)",
	} {
		a := m.board.Columns[0].Rows[0]
		a.Harness, a.Activity, a.Because = harness, model.ActivityEnded, model.BecauseExited
		a.State, a.Actions = model.StateNeedsYou, nil
		lines := m.needsYou(a, 160)
		got := strings.TrimSpace(ansi.Strip(lines[len(lines)-1]))
		modeltest.NoClaude(t, got)
		if !strings.HasSuffix(got, want) {
			t.Errorf("%s, ended: %q, want it to end %q", harness, got, want)
		}
	}
}

// An ended agent of a harness that has a conversation in one process at a time says
// that u resumes it, which looks first, and names no command, which wouldn't: nor where
// attn can't resume it, as one of no conversation.
func TestNoCommandForAConversationInOneProcess(t *testing.T) {
	m := boardModel(t, cardFixture(t), 120, 32)
	a := m.board.Columns[0].Rows[0]
	a.Harness, a.Activity, a.Because = model.HarnessAntigravity, model.ActivityEnded, model.BecauseExited
	a.State, a.Actions = model.StateNeedsYou, []string{model.ActionResume}
	a.Detail = "couldn't resume: its conversation is open in another process: in Ghostty; end it there, then resume it here"
	said := ansi.Strip(strings.Join(m.needsYou(a, 200), "\n"))
	if !strings.Contains(said, a.Detail) || !strings.Contains(said, "u resumes it, unless it's open elsewhere, or mark it done (D)") || strings.Contains(said, "agy") {
		t.Errorf("says %q", said)
	}
	if canPickUp(a) {
		t.Error("the board offers to pick it up by hand")
	}
	a.Actions = nil
	if said := ansi.Strip(strings.Join(m.needsYou(a, 200), "\n")); !strings.Contains(said, "resume it in its folder, or mark it done (D)") {
		t.Errorf("where attn can't resume it: %q", said)
	}
	a.Harness = model.HarnessClaude
	if said := ansi.Strip(strings.Join(m.needsYou(a, 200), "\n")); !strings.Contains(said, "resume it in its folder (claude --resume), or mark it done (D)") {
		t.Errorf("Claude's says %q", said)
	}
}

// The panel that says how to pick an ended agent up promises no resume from a
// harness attn doesn't know the command of.
func TestPickUpTextOfAnUnknownHarness(t *testing.T) {
	a := model.Agent{ID: "a-1", Title: "fix it", Activity: model.ActivityEnded}
	ofMeridian(&a)
	says(t, "Meridian's", pickUpText(a, "Meridian", testNow), "Its process has ended. attn can't start Meridian here: run this in a terminal, and the same agent goes on as its conversation resumes.")
	a.Harness = "pi"
	says(t, "an unknown one's", pickUpText(a, "pi", testNow), "Its process has ended. attn can't start pi here: this goes to its folder.")
}

// A background session of a harness that serves its own is told apart from an
// ended one when neither its window nor its server runs.
func TestAServedSessionWithNoProcess(t *testing.T) {
	m := boardModel(t, withMeridian(cardFixture(t)), 120, 32)
	m.open.gone = true
	a := m.board.Columns[0].Rows[0]
	a.PID = 0
	for harness, want := range map[string]string{
		modeltest.Meridian: "none: neither a TUI that shows it nor Meridian CLI's server runs",
		"pi":               "none: its process has ended",
	} {
		a.Harness = harness
		says(t, harness, strings.TrimSpace(ansi.Strip(strings.Join(m.processLines(a, 160)[1:], " "))), want)
	}
}

// Moved into attn's tmux, an agent of a third harness is asked about in its
// harness's words.
func TestMovedInItsOwnWords(t *testing.T) {
	f := withMeridian(cardFixture(t), model.CapMove)
	m, api := apiModel(t, f, 120, 40)
	openerOf(m).tab = iTermTab
	api.preview = model.MovePreview{Variables: []string{"AWS_PROFILE"}}
	m = runPalette(t, m, "move into attn")
	if m.moving == nil {
		t.Fatalf("no confirmation; toasts %q", toastTexts(m))
	}
	box := boxWords(m)
	modeltest.NoClaude(t, box)
	for _, words := range []string{
		"Once its turn is done, its Meridian ends in its tab, and its conversation resumes in attn's tmux",
		"Don't run the resume command Meridian prints there as it ends: attn hosts the conversation then.",
		"Your tab's Meridian has them;",
	} {
		if !strings.Contains(box, words) {
			t.Errorf("the confirmation lacks %q:\n%s", words, box)
		}
	}
	if quiet := tabWords(iTermTab, model.HarnessWordsOf("pi")); strings.Contains(quiet, "resume command") {
		t.Errorf("of a harness that prints none: %q", quiet)
	}

	f.Board.Columns[0].Rows[0].Move = &model.Move{Operation: "o-1", State: model.OperationEnding, NotExited: true}
	m = press(t, boardModel(t, f, 120, 32), ":")
	i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return isMoveRow(it.name) })
	says(t, "the open move", m.command.items[i].detail, "into attn: the Meridian attn ended in your tab hasn't exited, so attn starts nothing")
}

// Restarted, an agent of a third harness is offered its own harness's installed
// version, beside Claude's agents, which keep theirs.
func TestRestartsEachOnItsOwnHarness(t *testing.T) {
	f := withMeridian(behindFixture(t), model.CapRestart, model.CapReply)
	m, api := apiModel(t, f, 120, 32)
	m = press(t, m, ":")
	want := []string{
		"action Restart on Meridian 0.9.0", "action Restart on Meridian 0.9.0 without saving",
		"action Restart all on Claude 2.1.301 and Meridian 0.9.0",
	}
	if rows := restartRows(m); !slices.Equal(rows, want) {
		t.Errorf("on Meridian's: %q\nwant %q", rows, want)
	}
	m = press(t, m, "esc")
	mer, claudes := f.Board.Columns[0].Rows[0], f.Board.Columns[0].Rows[2]
	api.restarted = []model.Operation{{ID: "o-1", Agent: mer.ID, Save: true, Version: "0.9.0"}}
	m = runPalette(t, m, "restart on meridian")
	says(t, "taken", m.toasts[len(m.toasts)-1].text, "“"+mer.Title+"” restarts on Meridian 0.9.0 once it can, saving first")
	api.restarted = append(api.restarted, model.Operation{ID: "o-2", Agent: claudes.ID, Save: true, Version: "2.1.301"},
		model.Operation{ID: "o-3", Agent: "a-hiddenbysearch", Save: true, Version: "0.9.0"})
	m = runPalette(t, m, "restart all")
	if got := m.toasts[len(m.toasts)-1].text; got != "3 agents restart on Meridian 0.9.0 and Claude 2.1.301 once each can, saving first" {
		t.Errorf("all taken: %q", got)
	}

	alone := withMeridian(cardFixture(t), model.CapRestart, model.CapReply)
	hosted := &alone.Board.Columns[0].Rows[0]
	hosted.Runtime, hosted.RunID = model.RuntimeTmux, "r-0123456789ab"
	for _, tt := range []struct {
		name string
		edit func(a *model.Agent)
		rows []string
	}{
		{"behind", func(*model.Agent) {}, []string{
			"action Restart on Meridian 0.9.0", "action Restart on Meridian 0.9.0 without saving", "action Restart all on Meridian 0.9.0"}},
		{"on the one installed", func(a *model.Agent) { a.Version = "0.9.0" }, []string{
			"action Restart on Meridian 0.9.0 (it runs Meridian 0.9.0)", "action Restart on Meridian 0.9.0 without saving (it runs Meridian 0.9.0)",
			"action Restart all on Meridian 0.9.0 (no agent attn started runs an older Meridian, with no restart open)"}},
		{"its version unread", func(a *model.Agent) { a.Version = "" }, []string{
			"action Restart on Meridian 0.9.0 (attn can't tell which Meridian it runs)",
			"action Restart on Meridian 0.9.0 without saving (attn can't tell which Meridian it runs)",
			"action Restart all on Meridian 0.9.0 (no agent attn started runs an older Meridian, with no restart open)"}},
	} {
		tt.edit(hosted)
		rows := restartRows(press(t, boardModel(t, alone, 120, 32), ":"))
		modeltest.NoClaude(t, rows...)
		if !slices.Equal(rows, tt.rows) {
			t.Errorf("%s: %q\nwant %q", tt.name, rows, tt.rows)
		}
	}
	hosted.Restart = &model.Restart{Operation: "o-1", State: model.OperationStarting, Save: true, Version: "0.9.0"}
	m = press(t, boardModel(t, alone, 120, 32), ":")
	i := slices.IndexFunc(m.command.items, func(it paletteItem) bool { return it.name == cancelRestartRow })
	says(t, "the open restart", m.command.items[i].detail, "on Meridian 0.9.0: ending its Meridian and resuming its conversation")
}

// One of a harness attn doesn't reply to can't be asked to save first: it has one row, and
// a restart of it beside another's says which of them saves.
func TestRestartsWithNothingToSave(t *testing.T) {
	f := withMeridian(behindFixture(t), model.CapRestart)
	m, api := apiModel(t, f, 120, 32)
	m = press(t, m, ":")
	want := []string{"action Restart on Meridian 0.9.0", "action Restart all on Claude 2.1.301 and Meridian 0.9.0"}
	if rows := restartRows(m); !slices.Equal(rows, want) {
		t.Errorf("on Meridian's: %q\nwant %q", rows, want)
	}
	m = press(t, m, "esc")
	mer, claudes := f.Board.Columns[0].Rows[0], f.Board.Columns[0].Rows[2]
	api.restarted = []model.Operation{{ID: "o-1", Agent: mer.ID, Version: "0.9.0"}}
	m = runPalette(t, m, "restart on meridian")
	says(t, "taken", m.toasts[len(m.toasts)-1].text, "“"+mer.Title+"” restarts on Meridian 0.9.0 once it can, without saving")
	api.restarted = append(api.restarted, model.Operation{ID: "o-2", Agent: claudes.ID, Save: true, Version: "2.1.301"})
	m = runPalette(t, m, "restart all")
	if got := m.toasts[len(m.toasts)-1].text; got != "2 agents restart on Meridian 0.9.0 and Claude 2.1.301 once each can, saving first where attn can ask for that" {
		t.Errorf("both taken: %q", got)
	}
}

// Brought back, an agent of a third harness is waited for in its harness's
// words, and its title and transcript are its harness's.
func TestResumedInItsOwnWords(t *testing.T) {
	starting := func(state model.State) model.Agent {
		a := model.Agent{ID: "a-1", Activity: model.ActivityEnded, State: state}
		ofMeridian(&a)
		return a
	}
	for _, tt := range []struct {
		state           model.State
		beside, resumes string
	}{
		{model.StateNeedsYou, "“fix it” is resuming beside the board: Meridian is starting", "“fix it” is resuming in attn's tmux: Meridian is starting"},
		{model.StateDone, "“fix it” is resuming beside the board: it's on the board once Meridian opens it", "“fix it” is resuming in attn's tmux: it's on the board once Meridian opens it"},
	} {
		m := boardModel(t, cardFixture(t), 120, 32)
		m.sayBeside(starting(tt.state), "“fix it”", false)
		m.sayResuming(starting(tt.state), "“fix it”", false)
		if got := toastTexts(m); !slices.Equal(got, []string{tt.beside, tt.resumes}) {
			t.Errorf("%s: %q\nwant %q", tt.state, got, []string{tt.beside, tt.resumes})
		}
	}

	f := withMeridian(cardFixture(t), model.CapTranscripts)
	m := boardModel(t, f, 120, 32)
	a := m.board.Columns[0].Rows[0]
	a.TitleSource, a.SessionTitle = model.TitleFromYou, "fix the digest"
	says(t, "the editor on its title", m.titleNote(a), "yours · clear it for Meridian's, “fix the digest”")
	says(t, "a proposal on its title", whose(model.AuthorClaude, a.Harness), "Meridian's")
	says(t, "no transcript yet", m.noTranscript(a, ""), "no transcript yet: Meridian writes it as its first turn ends")
	a.Harness = "pi"
	says(t, "an unknown harness's transcript", m.noTranscript(a, ""), "nothing to read: nothing has been said in it yet, or pi no longer keeps it")
}
