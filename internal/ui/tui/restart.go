package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// Restarting agents onto the installed Claude, from the palette (docs/ui.md):
// restart the palette's agent, saving first or not, call its restart off, or
// restart every attn-hosted agent on an older Claude. The daemon waits for
// each agent's safe point; the card shows the restart pending. There is no
// key: restarts are rare, and the palette finds them by name.

// The palette's restart rows, by name; none has a binding.
const (
	restartRow       = "restart"
	restartPlainRow  = "restart_no_save"
	cancelRestartRow = "cancel_restart"
	restartAllRow    = "restart_all"
)

// restartSynonyms are the words that find the restart rows.
var restartSynonyms = []string{"upgrade", "update", "version", "new version", "reload", "claude", "relaunch"}

// restartedMsg is the result of a restart row: which row, the agent (none
// for all), and the operations the daemon took or called off.
type restartedMsg struct {
	row   string
	agent model.Agent
	ops   []model.Operation
	err   error
}

// restartItems is the palette's restart rows, shown while an agent runs an
// older Claude than the installed one, or the palette's agent has a restart
// open. A row that doesn't apply says why.
func (m Model) restartItems(a model.Agent, ok bool) []paletteItem {
	installed := m.board.Installed
	// An agent of an observe-only harness (OpenCode) has no rows of its own.
	ok = ok && !model.ObservedOnly(a.Harness)
	open := ok && a.Restart != nil
	if installed == "" || m.board.Behind == 0 && !open {
		return nil
	}
	onto := "Restart on Claude " + installed
	var items []paletteItem
	switch {
	case open:
		it := newItem(kindAction, cancelRestartRow, "Call off the restart", "", restartSynonyms, "cancel")
		it.detail = a.Restart.Words()
		if a.Restart.State == model.OperationStarting {
			it.why = "attn is restarting it now"
		}
		it.ofAgent = true
		items = append(items, it)
	case ok:
		saving := newItem(kindAction, restartRow, onto, "", restartSynonyms)
		saving.detail = "saves first"
		plain := newItem(kindAction, restartPlainRow, onto+" without saving", "", restartSynonyms)
		saving.why, plain.why = cantRestart(a, installed), cantRestart(a, installed)
		saving.ofAgent, plain.ofAgent = true, true
		items = append(items, saving, plain)
	}
	all := newItem(kindAction, restartAllRow, "Restart all on Claude "+installed, "", restartSynonyms)
	switch n := m.restartable(); {
	case m.searched():
		// The board holds only the agents the search matches; the daemon reports
		// how many it takes.
	case n == 0:
		all.why = "no agent attn started runs an older Claude, with no restart open"
	case n == 1:
		all.detail = "1 agent attn started"
	default:
		all.detail = fmt.Sprintf("%d agents attn started", n)
	}
	return append(items, all)
}

// cantRestart is why a can't be restarted onto installed, as far as the board
// knows, or ""; the daemon has the final say.
func cantRestart(a model.Agent, installed string) string {
	switch {
	case a.Remote():
		return "it runs on " + a.Host + ": restarting an agent onto a new version on another host comes later"
	case !a.Hosted():
		return "only for agents attn started"
	case !live(a):
		return "its process has ended"
	case a.Version == "":
		return "attn can't tell which Claude it runs"
	case !model.Behind(a.Version, installed):
		return "it runs Claude " + a.Version
	}
	return ""
}

// restartable counts the agents restart all applies to: attn-hosted, on an
// older Claude than installed, with no restart open.
func (m Model) restartable() int {
	n := 0
	for _, a := range m.boardRows() {
		if a.Restart == nil && cantRestart(a, m.board.Installed) == "" {
			n++
		}
	}
	return n
}

// boardRows is every agent the board holds (only search matches during a
// search).
func (m Model) boardRows() []model.Agent {
	var out []model.Agent
	for _, c := range m.board.Columns {
		out = append(out, c.Rows...)
	}
	return out
}

func isRestartRow(name string) bool {
	switch name {
	case restartRow, restartPlainRow, cancelRestartRow, restartAllRow:
		return true
	}
	return false
}

// runRestart asks the daemon to do what the named restart row says, on a or
// on every agent.
func (m Model) runRestart(name string, a model.Agent) (tea.Model, tea.Cmd) {
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		msg := restartedMsg{row: name, agent: a}
		var op model.Operation
		switch name {
		case restartRow, restartPlainRow:
			op, msg.err = api.Restart(ctx, a.ID, model.RestartRequest{NoSave: name == restartPlainRow}, client.NewIdempotencyKey())
		case cancelRestartRow:
			op, msg.err = api.CancelRestart(ctx, a.ID)
		case restartAllRow:
			var rs model.Restarts
			rs, msg.err = api.RestartAll(ctx, model.RestartRequest{}, client.NewIdempotencyKey())
			msg.ops = rs.Operations
		}
		if op.ID != "" {
			msg.ops = []model.Operation{op}
		}
		return msg
	}
}

// onRestarted toasts what the daemon took, or why not in its words; the
// watch stream brings the updated cards.
func (m Model) onRestarted(msg restartedMsg) (tea.Model, tea.Cmd) {
	title := "“" + msg.agent.Title + "”"
	if msg.err != nil {
		what := "restart " + title
		switch msg.row {
		case cancelRestartRow:
			what = "call off the restart of " + title
		case restartAllRow:
			what = "restart all"
		}
		m.addToast(toastErr, what+": "+cleanErr(msg.err))
		return m, nil
	}
	switch {
	case msg.row == cancelRestartRow:
		m.addToast(toastOK, "The restart of "+title+" is called off")
	case len(msg.ops) == 0:
	case msg.row == restartAllRow && len(msg.ops) > 1:
		m.addToast(toastOK, restartedText(fmt.Sprintf("%d agents restart", len(msg.ops)), msg.ops[0], "each"))
	case msg.row == restartAllRow:
		m.addToast(toastOK, restartedText("1 agent restarts", msg.ops[0], "it"))
	default:
		m.addToast(toastOK, restartedText(title+" restarts", msg.ops[0], "it"))
	}
	return m, m.requestFetch()
}

// restartedText is a toast's account of op for who: onto which Claude, once
// whom can, saving first or not.
func restartedText(who string, op model.Operation, whom string) string {
	how := "saving first"
	if !op.Save {
		how = "without saving"
	}
	return fmt.Sprintf("%s on Claude %s once %s can, %s", who, clean(op.Version), whom, how)
}

// versionText describes a's harness version against installed: behind,
// current, or newer; or a's version alone when installed is unknown.
func versionText(a model.Agent, installed string) string {
	switch order, ok := model.CompareVersions(a.Version, installed); {
	case !ok:
		return a.Version
	case order < 0:
		return a.Version + " · " + installed + " installed"
	case order == 0:
		return a.Version + ", the one installed"
	}
	return a.Version + " · newer than the " + installed + " installed"
}

// harnessName is the daemon's name for harness id ("Claude Code",
// "OpenCode"), or id when the status doesn't name it.
func (m Model) harnessName(id string) string {
	for _, h := range m.status.Harnesses {
		if h.ID == id && h.Name != "" {
			return h.Name
		}
	}
	return id
}

// capTranscripts is the harness capability, as the daemon's status names it,
// for reading sessions: agent transcripts, background work and facts come
// from it, as do the chief's errands.
const capTranscripts = "transcripts"

// harnessCan reports whether harness id (Claude Code when empty) has
// capability part per the daemon's status. A status listing no harnesses
// (an older daemon) grants everything; an unlisted harness gets nothing.
func (m Model) harnessCan(id, part string) bool {
	if len(m.status.Harnesses) == 0 {
		return true
	}
	id = cmp.Or(id, model.HarnessClaude)
	i := slices.IndexFunc(m.status.Harnesses, func(h model.HarnessStatus) bool { return h.ID == id })
	return i >= 0 && slices.Contains(m.status.Harnesses[i].Capabilities, part)
}

// installed is the installed version of harness id as the board reports it,
// or "".
func (m Model) installed(id string) string {
	for _, h := range m.board.Harnesses {
		if h.ID == id {
			return h.Installed
		}
	}
	if id == model.HarnessClaude {
		return m.board.Installed
	}
	return ""
}
