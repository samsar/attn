package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// Moving a session you started into attn's tmux, from the palette (docs/ui.md).
// Move into attn asks the daemon what the move would leave behind, then asks
// for confirmation, saying what becomes of its tab and naming the environment
// variables its Claude has that your login shell lacks or sets differently;
// y or Enter confirms. The daemon waits for the agent's safe point, ends its
// Claude in its tab, and resumes the conversation in attn's tmux. The board
// follows the move, tolerating failed looks while the daemon restarts; once
// it starts, in iTerm2 it runs attn attach in the tab the move left (once its
// shell is back at the prompt), so you stay where you were; otherwise a toast
// says Enter opens it. A move that ends nothing (model.HarnessFacts' MovesBeside)
// begins at once and leaves its tab as it is. There is no key: moves are rare, and the
// palette finds them by name.

// The palette's move rows, by name; neither has a binding.
const (
	moveRow       = "move"
	cancelMoveRow = "cancel_move"
)

// moveSynonyms are the words that find the move rows.
var moveSynonyms = []string{"host", "hosted", "adopt", "tmux", "attach", "into attn", "tab"}

const (
	// moveLookWait is how long each look at a followed move waits for it to end:
	// the daemon's own bound on such a look.
	moveLookWait = 20 * time.Second
	// moveLookAgain is the delay before looking again after a failed look; a
	// restarting daemon answers again within seconds.
	moveLookAgain = 5 * time.Second
	// moveLookTries is how many consecutive looks may fail before the board stops
	// following a move: at least two minutes' worth.
	moveLookTries = 24
)

// moveConfirm is the open move confirmation: the agent, its tab as found when
// you asked (while its Claude runs), and what the move would leave behind, or
// that the daemon can't tell (unknown); replaces says that it restarts its harness's
// server.
type moveConfirm struct {
	agent     model.Agent
	tab       terminal.Tab
	variables []string
	unknown   bool
	replaces  bool
}

// moveFollow is a move the board follows until it ends: its agent, the tab
// the agent's Claude runs in, the move's operation, and the count of
// consecutive failed looks.
type moveFollow struct {
	agent model.Agent
	tab   terminal.Tab
	id    string
	fails int
}

type (
	// movePreviewMsg is what moving agent would leave behind, and its tab.
	movePreviewMsg struct {
		agent   model.Agent
		tab     terminal.Tab
		preview model.MovePreview
		err     error
	}
	// movedMsg is the result of asking for a move, or calling one off (cancel).
	movedMsg struct {
		agent  model.Agent
		tab    terminal.Tab
		op     model.Operation
		cancel bool
		err    error
	}
	// moveFollowedMsg is the followed move as a look found it, or why the look
	// failed.
	moveFollowedMsg struct {
		follow moveFollow
		op     model.Operation
		err    error
	}
	// moveFollowAgainMsg: look again at the followed move after a failed look.
	moveFollowAgainMsg struct {
		follow moveFollow
	}
	// reattachedMsg is the result of running attn attach in the tab a move left.
	reattachedMsg struct {
		agent model.Agent
		err   error
	}
)

// moveItems is the palette's move rows for its agent: Move into attn (dimmed,
// saying why, where it doesn't apply), and Call off the move while one is
// open (dimmed while attn ends its Claude or resumes its conversation). None
// for a harness attn doesn't move.
func (m Model) moveItems(a model.Agent, ok bool) []paletteItem {
	if !ok || !m.harnessCan(a.Harness, model.CapMove) {
		return nil
	}
	if mv := a.Move; mv != nil {
		it := newItem(kindAction, cancelMoveRow, "Call off the move", "", moveSynonyms, "cancel")
		it.detail = mv.Words(a.Harness)
		if !mv.CanCallOff() {
			it.why = "attn is moving it now"
		}
		it.ofAgent = true
		return []paletteItem{it}
	}
	it := newItem(kindAction, moveRow, "Move into attn", "", moveSynonyms)
	it.detail = "its tab gets its shell back"
	if model.HarnessFactsOf(a.Harness).MovesBeside {
		it.detail = "its tab goes on showing it too"
	}
	it.why, it.ofAgent = cantMove(a), true
	return []paletteItem{it}
}

// cantMove is why a can't be moved into attn's tmux, as far as the board
// knows, or ""; the daemon has the final say.
func cantMove(a model.Agent) string {
	switch {
	case a.Remote():
		return "it runs on " + a.Host + ": moving an agent into attn's tmux on another host comes later"
	case a.Hosted():
		return "attn hosts it already"
	case !live(a):
		return "its process has ended: u resumes it in attn's tmux"
	case a.PID == 0 && model.HarnessWordsOf(a.Harness).Served && !model.HarnessFactsOf(a.Harness).MovesBeside:
		return model.HarnessWordsOf(a.Harness).InDaemon()
	case a.Kind != model.KindInteractive || a.Parent != "":
		return "it runs as a background job, in no terminal of yours"
	case a.State == model.StateDone || a.State == model.StateDropped:
		return "you archived it: u brings it back first"
	}
	return ""
}

func isMoveRow(name string) bool { return name == moveRow || name == cancelMoveRow }

// runMove asks the daemon what the named move row says, for a: what moving it
// would leave behind, with its tab read now while its Claude runs; or a call
// off of its move.
func (m Model) runMove(name string, a model.Agent) (tea.Model, tea.Cmd) {
	ctx, api, here := m.ctx, m.api, m.here
	if name == cancelMoveRow {
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
			defer cancel()
			op, err := api.CancelMove(ctx, a.ID)
			return movedMsg{agent: a, op: op, cancel: true, err: err}
		}
	}
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		preview, err := api.MovePreview(ctx, a.ID)
		return movePreviewMsg{agent: a, tab: here.TabOf(a), preview: preview, err: err}
	}
}

// onMovePreview opens the move confirmation, or says why the move can't be
// asked for.
func (m Model) onMovePreview(msg movePreviewMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.addToast(toastErr, "move “"+msg.agent.Title+"” into attn: "+cleanErr(msg.err))
		return m, nil
	}
	vars := make([]string, 0, len(msg.preview.Variables))
	for _, v := range msg.preview.Variables {
		vars = append(vars, clean(v))
	}
	m.moving = &moveConfirm{agent: msg.agent, tab: msg.tab, variables: vars, unknown: msg.preview.Unknown, replaces: msg.preview.Replaces != nil}
	return m, nil
}

// onMoveConfirmKey takes y or Enter as yes, starting the move; n, q or Esc as
// no.
func (m Model) onMoveConfirmKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	c := *m.moving
	switch msg.String() {
	case "y", "enter":
	case "n", "q", "esc":
		m.moving = nil
		return m, nil
	default:
		return m, nil
	}
	m.moving = nil
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		op, err := api.Move(ctx, c.agent.ID, client.NewIdempotencyKey())
		return movedMsg{agent: c.agent, tab: c.tab, op: op, err: err}
	}
}

// onMoved toasts what the daemon took, or why not; once a move is taken, the
// board follows it.
func (m Model) onMoved(msg movedMsg) (tea.Model, tea.Cmd) {
	title := "“" + msg.agent.Title + "”"
	switch {
	case msg.err != nil && msg.cancel:
		m.addToast(toastErr, "call off the move of "+title+": "+cleanErr(msg.err))
		return m, nil
	case msg.err != nil:
		m.addToast(toastErr, "move "+title+" into attn: "+cleanErr(msg.err))
		return m, nil
	case msg.cancel:
		m.addToast(toastOK, "The move of "+title+" is called off")
		return m, m.requestFetch()
	}
	when := " moves into attn's tmux once its turn is done"
	if movesNow(msg.agent) {
		when = " moves into attn's tmux now"
	}
	m.addToast(toastOK, title+when)
	return m, tea.Batch(m.requestFetch(), m.followMove(moveFollow{agent: msg.agent, tab: msg.tab, id: msg.op.ID}))
}

// movesNow reports whether a, as the board saw it, is at the point a move
// waits for: its turn done, or ended in an error; or its move ends nothing. The
// daemon also waits for background work.
func movesNow(a model.Agent) bool {
	return model.HarnessFactsOf(a.Harness).MovesBeside || a.Activity == model.ActivityNeedsYou && (a.Because == model.BecauseTurnDone || a.Because == model.BecauseError)
}

// followMove looks at f's move, waiting for it to end.
func (m Model) followMove(f moveFollow) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		op, err := api.Operation(ctx, f.id, moveLookWait)
		return moveFollowedMsg{follow: f, op: op, err: err}
	}
}

// onMoveFollowed takes a look at a followed move: still open, it looks again;
// started, it runs attn attach in the tab left behind, if it left one; failed, it says why;
// called off, it says nothing more. A failed look is retried shortly (the
// daemon may be restarting) until moveLookTries fail in a row, or abandoned at
// once if the daemon says there is no such move; a toast then says Enter
// opens it once moved.
func (m Model) onMoveFollowed(msg moveFollowedMsg) (tea.Model, tea.Cmd) {
	f := msg.follow
	title := "“" + f.agent.Title + "”"
	if msg.err != nil {
		if errors.Is(msg.err, context.Canceled) {
			return m, nil
		}
		f.fails++
		if f.fails < moveLookTries && !refused(msg.err) {
			return m, m.later(moveLookAgain, moveFollowAgainMsg{follow: f})
		}
		m.addToast(toastErr, title+": the board can't follow its move ("+cleanErr(msg.err)+") · Enter opens it once it has moved")
		return m, nil
	}
	f.fails = 0
	switch {
	case !msg.op.State.Final():
		return m, m.followMove(f)
	case msg.op.State == model.OperationFailed:
		m.addToast(toastErr, title+" didn't move into attn: "+clean(msg.op.Detail))
		return m, m.requestFetch()
	case msg.op.State != model.OperationStarted:
		return m, nil
	case model.HarnessFactsOf(f.agent.Harness).MovesBeside:
		m.addToast(toastOK, title+" moved into attn · Enter opens it")
		return m, m.requestFetch()
	}
	ctx, here := m.ctx, m.here
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		return reattachedMsg{agent: f.agent, err: here.Reattach(ctx, f.tab, f.agent.ID)}
	}
}

// refused reports whether err is the daemon refusing a request (a 4xx),
// which retrying won't change.
func refused(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status >= 400 && apiErr.Status < 500
}

// onReattached says the agent moved into attn: shown by attn attach in the tab
// it left, or else opened with Enter.
func (m Model) onReattached(msg reattachedMsg) (tea.Model, tea.Cmd) {
	title := "“" + msg.agent.Title + "”"
	reset := ""
	if m.harnessWords(msg.agent).LeavesModes {
		reset = " · run reset in the tab it left"
	}
	switch {
	case msg.err == nil:
		m.addToast(toastOK, title+" moved into attn · its tab shows it again")
	case errors.Is(msg.err, terminal.ErrCantOpen), errors.Is(msg.err, terminal.ErrNotAtPrompt):
		m.addToast(toastOK, title+" moved into attn · Enter opens it"+reset)
	default:
		m.addToast(toastOK, title+" moved into attn · Enter opens it (attn couldn't open it in its tab: "+cleanErr(msg.err)+")"+reset)
	}
	return m, m.requestFetch()
}

// moveBox is the move confirmation: what happens to the agent and its tab,
// and what it leaves behind.
func (m Model) moveBox(c moveConfirm) string {
	k, h := m.kit(popMid, 13), m.harnessWords(c.agent)
	out := pop{width: popMid, title: "Move “" + ansi.Truncate(c.agent.Title, 40, "…") + "” into attn?", leave: "cancel"}
	when := "ends in its tab, then resumes in attn's tmux, the same agent with its arguments"
	if !movesNow(c.agent) {
		when = "ends in its tab once its turn is done, then resumes in attn's tmux, the same agent with its arguments"
	}
	becomes, know := tabWords(c.tab, h)
	if h.Facts.MovesBeside {
		when = "goes on; attn opens it in its tmux too, the same agent with its arguments"
		becomes, know = "goes on showing it, until you close it there", ""
	}
	out.body = append(k.fact("its "+h.Word, when), k.fact("its tab", becomes)...)
	if c.replaces {
		out.body = append(out.body, k.warn("It "+model.RestartsServer(c.agent.Harness)+".")...)
	}
	switch {
	case c.unknown:
		out.body = append(out.body, k.fact("left behind", "unknown: attn can't read its environment, and it resumes in your login shell's")...)
	case len(c.variables) > 0:
		out.body = append(out.body, k.fact("left behind", strings.Join(c.variables, ", "))...)
		out.body = append(out.body, k.fact("", "it resumes in your login shell, which lacks them or sets them otherwise")...)
	}
	if know != "" {
		out.note = k.help(know)
	}
	out.noteRows = len(out.note)
	out.primary = popKey{cap: "enter", label: "move"}
	return m.popup(out)
}

// tabWords is what the confirmation says becomes of tab, which showed an agent
// of h: its shell returns, then attn attach, where attn types into its app's
// tabs (iTerm2's, Rex's). know is what is yours to mind there: the command h may
// print on exit to resume the conversation, which would start a second process
// on the one attn now hosts, and, where attn doesn't type, what h left on of
// the terminal.
func tabWords(tab terminal.Tab, h model.HarnessWords) (becomes, know string) {
	var minds []string
	becomes = "gets its shell back; enter on the board, or attn attach there, opens it"
	if tab.Types {
		becomes = "gets its shell back, then shows the agent again with attn attach"
	} else if h.LeavesModes {
		minds = append(minds, h.Word+" leaves that terminal's modes on as it ends so: run reset there.")
	}
	if h.PrintsResume {
		minds = append(minds, "Don't run the resume command "+h.Word+" prints there as it ends: attn has the conversation then.")
	}
	return becomes, strings.Join(minds, " ")
}
