package tui

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
	"github.com/samsar/attn/internal/terminal/locate"
)

// moveRows is the palette's move rows, as rowText reads them.
func moveRows(m Model) []string {
	var out []string
	for _, it := range m.command.items {
		if isMoveRow(it.name) {
			out = append(out, rowText(m, it))
		}
	}
	return out
}

// The palette offers moving its agent into attn's tmux: an agent you started
// qualifies; attn-hosted, ended, background-job and archived agents are
// dimmed, saying why. While a move is open it offers calling it off, dimmed
// once attn ends its Claude.
func TestPaletteOffersMove(t *testing.T) {
	m := press(t, boardModel(t, cardFixture(t), 120, 32), ":")
	if rows := moveRows(m); !slices.Equal(rows, []string{"action Move into attn"}) {
		t.Errorf("on one of yours: %q", rows)
	}
	for _, tt := range []struct {
		why  string
		edit func(*model.Agent)
	}{
		{"attn hosts it already", func(a *model.Agent) { a.Runtime, a.RunID = model.RuntimeTmux, "r-0123456789ab" }},
		{"its process has ended: u resumes it in attn's tmux", func(a *model.Agent) { a.Activity = model.ActivityEnded }},
		{"it runs as a background job, in no terminal of yours", func(a *model.Agent) { a.Kind = model.KindBackground }},
		{"you archived it: u brings it back first", func(a *model.Agent) { a.State = model.StateDone }},
	} {
		f := cardFixture(t)
		tt.edit(&f.Board.Columns[0].Rows[0])
		if rows := moveRows(press(t, boardModel(t, f, 120, 32), ":")); !slices.Equal(rows, []string{"action Move into attn (" + tt.why + ")"}) {
			t.Errorf("%s: %q", tt.why, rows)
		}
	}
	for _, tt := range []struct {
		move model.Move
		want string
	}{
		{model.Move{State: model.OperationWaiting, Waits: "its turn to end"}, "action Call off the move"},
		{model.Move{State: model.OperationEnding}, "action Call off the move (attn is moving it now)"},
		{model.Move{State: model.OperationEnding, NotExited: true}, "action Call off the move"},
		{model.Move{State: model.OperationStarting}, "action Call off the move (attn is moving it now)"},
	} {
		f := cardFixture(t)
		mv := tt.move
		mv.Operation = "o-1"
		f.Board.Columns[0].Rows[0].Move = &mv
		if rows := moveRows(press(t, boardModel(t, f, 120, 32), ":")); !slices.Equal(rows, []string{tt.want}) {
			t.Errorf("a move %+v: %q, want %q", tt.move, rows, tt.want)
		}
	}
}

// boxWords is the words of m's move confirmation, single-spaced, without the
// popup's edges.
func boxWords(m Model) string {
	return wordsIn(m.moveBox(*m.moving))
}

// iTermTab is the tab of the fixture's first agent, in iTerm2, with its shell
// read.
var iTermTab = terminal.Tab{App: model.TerminalITerm2, Ref: terminal.Ref{TTY: "/dev/ttys004", ID: "w0t1p0:x"}, Shell: locate.Shell{PID: 300}, Types: true}

// Move into attn asks what the move would leave behind, then confirms,
// saying what becomes of the tab and naming the variables left behind; no
// asks nothing; yes takes the move, which the board follows: once started,
// it runs attn attach in the tab left behind, and a toast says so.
func TestPaletteMovesIntoAttn(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	openerOf(m).tab = iTermTab
	api.preview = model.MovePreview{Variables: []string{"AWS_PROFILE", "VIRTUAL_ENV"}}
	m = runPalette(t, m, "move into attn")
	if m.moving == nil || m.moving.agent.ID != digest.ID || m.moving.tab != iTermTab {
		t.Fatalf("the confirmation: %+v", m.moving)
	}
	box := boxWords(m)
	for _, words := range []string{
		"Move “M5 weekly digest” into attn?",
		"its Claude ends in its tab once its turn is done, then resumes in attn's tmux, the same agent with its arguments",
		"its tab gets its shell back, then shows the agent again with attn attach",
		"Don't run the resume command Claude prints there as it ends: attn has the conversation then.",
		"left behind AWS_PROFILE, VIRTUAL_ENV it resumes in your login shell, which lacks them or sets them otherwise",
		"enter move", "esc cancel",
	} {
		if !strings.Contains(box, words) {
			t.Errorf("the confirmation lacks %q:\n%s", words, box)
		}
	}
	if m = press(t, m, "n"); m.moving != nil || len(api.moves) != 0 {
		t.Fatalf("n: still open, or asked %+v", api.moves)
	}

	m = runPalette(t, m, "move into attn")
	api.moved = model.Operation{ID: "o-1", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationWaiting}
	api.looks = []model.Operation{
		{ID: "o-1", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationEnding},
		{ID: "o-1", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationStarted},
	}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if len(api.moves) != 1 || api.moves[0] != (restartAsked{id: digest.ID}) {
		t.Fatalf("asked %+v", api.moves)
	}
	if !slices.Equal(api.looked, []string{"o-1", "o-1"}) {
		t.Errorf("looked at %q, want the move until it ended", api.looked)
	}
	if got := openerOf(m).reattached; !slices.Equal(got, []string{digest.ID}) {
		t.Errorf("reattached %q, want the agent, in its tab", got)
	}
	texts := toastTexts(m)
	if !slices.Contains(texts, "“M5 weekly digest” moves into attn's tmux once its turn is done") ||
		!slices.Contains(texts, "“M5 weekly digest” moved into attn · its tab shows it again") {
		t.Errorf("toasts %q", texts)
	}
}

// Where attn can't run attn attach in the tab (Ghostty, a shell not back at
// its prompt), a toast says Enter opens it; a failed move says why, as does
// one refused or that can't be asked for.
func TestPaletteMoveElsewhere(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	ghostty := terminal.Tab{App: model.TerminalGhostty}
	openerOf(m).tab = ghostty
	openerOf(m).reattachErr = terminal.ErrCantOpen
	m = runPalette(t, m, "move into attn")
	if box := boxWords(m); !strings.Contains(box, "its tab gets its shell back; enter on the board, or attn attach there, opens it") ||
		strings.Contains(box, "left behind") {
		t.Errorf("in Ghostty, nothing left behind:\n%s", box)
	}
	api.moved = model.Operation{ID: "o-2", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationWaiting}
	api.looks = []model.Operation{{ID: "o-2", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationStarted}}
	m, cmd := pressCmd(t, m, "enter")
	m = settle(t, m, cmd)
	if texts := toastTexts(m); texts[len(texts)-1] != "“M5 weekly digest” moved into attn · Enter opens it" {
		t.Errorf("in Ghostty: %q", texts)
	}

	openerOf(m).tab = iTermTab
	openerOf(m).reattachErr = terminal.ErrNotAtPrompt
	m = runPalette(t, m, "move into attn")
	api.looks = []model.Operation{{ID: "o-2", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationStarted}}
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if texts := toastTexts(m); texts[len(texts)-1] != "“M5 weekly digest” moved into attn · Enter opens it" {
		t.Errorf("its shell not at its prompt: %q", texts)
	}

	m = runPalette(t, m, "move into attn")
	api.looks = []model.Operation{{ID: "o-2", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationFailed, Detail: "its folder, /x, is gone"}}
	m, cmd = pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if texts := toastTexts(m); texts[len(texts)-1] != "“M5 weekly digest” didn't move into attn: its folder, /x, is gone" {
		t.Errorf("failed: %q", texts)
	}

	api.previewErr = &client.APIError{Status: http.StatusConflict, Problem: model.Problem{Type: model.ProblemCantMove, Detail: "attn hosts it already: it runs in attn's tmux"}}
	m = runPalette(t, m, "move into attn")
	if texts := toastTexts(m); m.moving != nil || !strings.HasSuffix(texts[len(texts)-1], "attn hosts it already: it runs in attn's tmux") {
		t.Errorf("refused: %q, confirmation %+v", texts, m.moving)
	}
}

// A Codex of yours moves as Claude does, but for the modes it leaves on in its
// terminal: where attn doesn't open the attach there itself, you are told to
// reset it. One that Codex's daemon runs isn't moved, saying what to do.
func TestPaletteMovesACodex(t *testing.T) {
	const reset = "Codex leaves that terminal's modes on as it ends so: run reset there."
	fixtureOf := func(edit func(*model.Agent)) fixture {
		f := cardFixture(t)
		codexStatus(&f)
		a := &f.Board.Columns[0].Rows[0]
		a.Harness = model.HarnessCodex
		edit(a)
		return f
	}
	daemons := fixtureOf(func(a *model.Agent) { a.PID = 0 })
	want := []string{"action Move into attn (Codex's daemon runs it: quit it there, and once it has ended here, u resumes it in attn's tmux)"}
	if rows := moveRows(press(t, boardModel(t, daemons, 120, 32), ":")); !slices.Equal(rows, want) {
		t.Errorf("one its daemon runs: %q, want %q", rows, want)
	}

	for _, tt := range []struct {
		name  string
		tab   terminal.Tab
		err   error // of the attach there
		box   bool
		toast string
	}{
		{"in Ghostty", terminal.Tab{App: model.TerminalGhostty}, terminal.ErrCantOpen, true, " moved into attn · Enter opens it · run reset in the tab it left"},
		{"in iTerm2", iTermTab, nil, false, " moved into attn · its tab shows it again"},
		{"in iTerm2, its shell not at its prompt", iTermTab, terminal.ErrNotAtPrompt, false, " moved into attn · Enter opens it · run reset in the tab it left"},
	} {
		m, api := apiModel(t, fixtureOf(func(a *model.Agent) { a.PID = 700 }), 120, 32)
		codex := m.board.Columns[0].Rows[0]
		openerOf(m).tab, openerOf(m).reattachErr = tt.tab, tt.err
		m = runPalette(t, m, "move into attn")
		if box := boxWords(m); strings.Contains(box, reset) != tt.box || strings.Contains(box, "resume command") {
			t.Errorf("%s: its reset said %v, want %v:\n%s", tt.name, !tt.box, tt.box, box)
		}
		api.moved = model.Operation{ID: "o-1", Kind: model.OperationMove, Agent: codex.ID, State: model.OperationWaiting}
		api.looks = []model.Operation{{ID: "o-1", Kind: model.OperationMove, Agent: codex.ID, State: model.OperationStarted}}
		m, cmd := pressCmd(t, m, "y")
		m = settle(t, m, cmd)
		if texts := toastTexts(m); texts[len(texts)-1] != "“"+codex.Title+"”"+tt.toast {
			t.Errorf("%s: toasts %q, want the last %q", tt.name, texts, tt.toast)
		}
	}
}

// Call off the move asks the daemon to call it off, and a toast says so.
func TestPaletteCallsTheMoveOff(t *testing.T) {
	f := cardFixture(t)
	f.Board.Columns[0].Rows[0].Move = &model.Move{Operation: "o-3", State: model.OperationWaiting, Waits: "its turn to end"}
	m, api := apiModel(t, f, 120, 32)
	digest := m.board.Columns[0].Rows[0]
	api.moved = model.Operation{ID: "o-3", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationSkipped}
	m = runPalette(t, m, "call off the move")
	if len(api.moves) != 1 || api.moves[0] != (restartAsked{id: digest.ID, cancel: true}) {
		t.Fatalf("asked %+v", api.moves)
	}
	if texts := toastTexts(m); texts[len(texts)-1] != "The move of “M5 weekly digest” is called off" {
		t.Errorf("toasts %q", texts)
	}
}

// An agent at its turn's end moves now, as the confirmation and toast say;
// when the daemon can't read its Claude's environment, the confirmation says
// so rather than that nothing is left behind.
func TestPaletteMovesNow(t *testing.T) {
	f := cardFixture(t)
	a := &f.Board.Columns[0].Rows[0]
	a.Activity, a.Because = model.ActivityNeedsYou, model.BecauseTurnDone
	m, api := apiModel(t, f, 120, 32)
	openerOf(m).tab = iTermTab
	api.preview = model.MovePreview{Variables: []string{}, Unknown: true}
	m = runPalette(t, m, "move into attn")
	box := boxWords(m)
	for _, words := range []string{
		"its Claude ends in its tab, then resumes in attn's tmux",
		"left behind unknown: attn can't read its environment, and it resumes in your login shell's",
	} {
		if !strings.Contains(box, words) {
			t.Errorf("the confirmation lacks %q:\n%s", words, box)
		}
	}
	api.moved = model.Operation{ID: "o-1", Kind: model.OperationMove, Agent: a.ID, State: model.OperationWaiting}
	api.looks = []model.Operation{{ID: "o-1", Kind: model.OperationMove, Agent: a.ID, State: model.OperationStarted}}
	m, cmd := pressCmd(t, m, "y")
	m = settle(t, m, cmd)
	if texts := toastTexts(m); !slices.Contains(texts, "“"+a.Title+"” moves into attn's tmux now") {
		t.Errorf("toasts %q", texts)
	}
}

// A failed look at the move (say, a daemon restart) is retried shortly at the
// same move, which the board follows to the end: once started, it runs attn
// attach in the tab.
func TestPaletteMoveFollowsThroughAFailedLook(t *testing.T) {
	m, api := apiModel(t, cardFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	openerOf(m).tab = iTermTab
	follow := moveFollow{agent: digest, tab: iTermTab, id: "o-1"}
	next, cmd := m.Update(moveFollowedMsg{follow: follow, err: client.ErrDaemonUnreachable})
	m = next.(Model)
	again, ok := cmd().(timedMsg)
	if !ok || again.d != moveLookAgain {
		t.Fatalf("after a failed look: %+v, want a look again in %v", again, moveLookAgain)
	}
	if msg, ok := again.msg.(moveFollowAgainMsg); !ok || msg.follow.id != "o-1" || msg.follow.fails != 1 {
		t.Fatalf("looks again at %+v, want o-1, one failed", again.msg)
	}
	api.looks = []model.Operation{
		{ID: "o-1", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationWaiting},
		{ID: "o-1", Kind: model.OperationMove, Agent: digest.ID, State: model.OperationStarted},
	}
	m = settle(t, m, func() tea.Msg { return again.msg })
	if !slices.Equal(api.looked, []string{"o-1", "o-1"}) {
		t.Errorf("looked at %q, want o-1 until it ended", api.looked)
	}
	if got := openerOf(m).reattached; !slices.Equal(got, []string{digest.ID}) {
		t.Errorf("reattached %q, want the agent, in its tab", got)
	}
	if texts := toastTexts(m); texts[len(texts)-1] != "“M5 weekly digest” moved into attn · its tab shows it again" {
		t.Errorf("toasts %q", texts)
	}
}

// The board stops following at once a move the daemon says doesn't exist,
// and after moveLookTries consecutive failed looks; a toast says Enter opens
// it once moved.
func TestPaletteMoveFollowGivesUp(t *testing.T) {
	m, _ := apiModel(t, cardFixture(t), 120, 32)
	digest := m.board.Columns[0].Rows[0]
	for _, tt := range []struct {
		name  string
		fails int
		err   error
		says  string
	}{
		{"no such move", 0, &client.APIError{Status: http.StatusNotFound, Problem: model.Problem{Detail: "no operation o-1"}}, "no operation o-1"},
		{"out of reach, again and again", moveLookTries - 1, client.ErrDaemonUnreachable, ""},
	} {
		next, cmd := m.Update(moveFollowedMsg{follow: moveFollow{agent: digest, tab: iTermTab, id: "o-1", fails: tt.fails}, err: tt.err})
		m = next.(Model)
		if cmd != nil {
			t.Errorf("%s: looks again, want it given up", tt.name)
		}
		texts := toastTexts(m)
		if last := texts[len(texts)-1]; !strings.HasPrefix(last, "“M5 weekly digest”: the board can't follow its move (") ||
			!strings.HasSuffix(last, ") · Enter opens it once it has moved") || !strings.Contains(last, tt.says) {
			t.Errorf("%s: toast %q", tt.name, last)
		}
	}
}
