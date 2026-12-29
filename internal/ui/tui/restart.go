package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// Restarting agents onto the installed version of their harness, from the
// palette (docs/ui.md): restart the palette's agent, saving first or not, call
// its restart off, or restart every attn-hosted agent on an older version. The daemon waits for
// each agent's safe point; the card shows the restart pending. There is no
// key: restarts are rare, and the palette finds them by name.

// The palette's restart rows, by name; none has a binding.
const (
	restartRow       = "restart"
	restartPlainRow  = "restart_no_save"
	cancelRestartRow = "cancel_restart"
	restartAllRow    = "restart_all"
)

// restartSynonyms are the words that find the restart rows, the names of the
// harnesses they restart among them.
func restartSynonyms(harnesses ...string) []string {
	names := strings.Fields(strings.ToLower(strings.Join(harnesses, " ")))
	return slices.Concat([]string{"upgrade", "update", "version", "new version", "reload", "relaunch"}, names)
}

// restartedMsg is the result of a restart row: which row, the agent (none
// for all), and the operations the daemon took or called off.
type restartedMsg struct {
	row   string
	agent model.Agent
	ops   []model.Operation
	err   error
}

// restartItems is the palette's restart rows, shown while an agent runs an
// older version of its harness than the installed one, or the palette's agent
// has a restart open. A row that doesn't apply says why.
func (m Model) restartItems(a model.Agent, ok bool) []paletteItem {
	// An agent of a harness attn doesn't restart has no rows of its own, nor one of
	// a harness whose install names no version.
	own := m.restartsOnto(a.Harness)
	ok = ok && own.Installed != ""
	open := ok && a.Restart != nil
	behind := slices.DeleteFunc(m.restartable(), func(h model.HarnessVersions) bool { return h.Behind == 0 })
	switch {
	case len(behind) == 0 && !open:
		return nil
	case len(behind) == 0:
		behind = append(behind, own)
	}
	word := model.HarnessWord(own.ID)
	onto := "Restart on " + word + " " + own.Installed
	warns := func(harness string) string {
		if _, replaces := m.replacing(model.HostLocal, harness); replaces {
			return model.RestartsServer(harness)
		}
		return ""
	}
	var items []paletteItem
	switch {
	case open:
		it := newItem(kindAction, cancelRestartRow, "Call off the restart", "", restartSynonyms(word), "cancel")
		it.detail = a.Restart.Words(a.Harness)
		if a.Restart.State == model.OperationStarting {
			it.why = "attn is restarting it now"
		}
		it.ofAgent = true
		items = append(items, it)
	case ok && !m.harnessCan(own.ID, model.CapReply): // it can't be asked to save
		plain := newItem(kindAction, restartPlainRow, onto, "", restartSynonyms(word))
		plain.why, plain.ofAgent, plain.warns = cantRestart(a, own.Installed), true, warns(own.ID)
		items = append(items, plain)
	case ok:
		saving := newItem(kindAction, restartRow, onto, "", restartSynonyms(word))
		saving.detail = "saves first"
		plain := newItem(kindAction, restartPlainRow, onto+" without saving", "", restartSynonyms(word))
		saving.why, plain.why = cantRestart(a, own.Installed), cantRestart(a, own.Installed)
		saving.ofAgent, plain.ofAgent = true, true
		saving.warns, plain.warns = warns(own.ID), warns(own.ID)
		items = append(items, saving, plain)
	}
	names, versions := make([]string, len(behind)), make([]string, len(behind))
	for i, h := range behind {
		names[i] = model.HarnessWord(h.ID)
		versions[i] = names[i] + " " + h.Installed
	}
	all := newItem(kindAction, restartAllRow, "Restart all on "+strings.Join(versions, " and "), "", restartSynonyms(names...))
	for _, h := range behind {
		all.warns = cmp.Or(all.warns, warns(h.ID))
	}
	switch n := m.restartCount(); {
	case m.searched():
		// The board holds only the agents the search matches; the daemon reports
		// how many it takes.
	case n == 0:
		all.why = "no agent attn started runs an older " + strings.Join(names, " or ") + ", with no restart open"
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
		return "attn can't tell which " + model.HarnessWord(a.Harness) + " it runs"
	case !model.Behind(a.Version, installed):
		return "it runs " + model.HarnessWord(a.Harness) + " " + a.Version
	}
	return ""
}

// restartable is the harnesses attn restarts, each with its installed version
// and how many agents run an older one: Claude as the board has long said it,
// then those the daemon says it restarts.
func (m Model) restartable() []model.HarnessVersions {
	var out []model.HarnessVersions
	if m.board.Installed != "" && m.harnessCan(model.HarnessClaude, model.CapRestart) {
		out = append(out, model.HarnessVersions{ID: model.HarnessClaude, Installed: m.board.Installed, Behind: m.board.Behind})
	}
	for _, h := range m.board.Harnesses {
		if h.ID != model.HarnessClaude && len(m.status.Harnesses) > 0 && m.harnessCan(h.ID, model.CapRestart) {
			out = append(out, h)
		}
	}
	return out
}

// restartsOnto is harness id (Claude Code when empty) as restartable has it,
// or zero where attn doesn't restart it.
func (m Model) restartsOnto(id string) model.HarnessVersions {
	id = cmp.Or(id, model.HarnessClaude)
	for _, h := range m.restartable() {
		if h.ID == id {
			return h
		}
	}
	return model.HarnessVersions{}
}

// restartCount counts the agents restart all applies to: attn-hosted, on an
// older version than installed, with no restart open.
func (m Model) restartCount() int {
	n := 0
	for _, a := range m.boardRows() {
		if installed := m.restartsOnto(a.Harness).Installed; installed != "" && a.Restart == nil && cantRestart(a, installed) == "" {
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
		m.addToast(toastOK, m.restartedText(fmt.Sprintf("%d agents restart", len(msg.ops)), msg, "each"))
	case msg.row == restartAllRow:
		m.addToast(toastOK, m.restartedText("1 agent restarts", msg, "it"))
	default:
		m.addToast(toastOK, m.restartedText(title+" restarts", msg, "it"))
	}
	return m, m.requestFetch()
}

// restartedText is a toast's account of the restarts msg took, for who: onto
// which versions, once whom can, saving first or not.
func (m Model) restartedText(who string, msg restartedMsg, whom string) string {
	how, saves := "saving first", func(op model.Operation) bool { return op.Save }
	switch {
	case !slices.ContainsFunc(msg.ops, saves):
		how = "without saving"
	case slices.ContainsFunc(msg.ops, func(op model.Operation) bool { return !op.Save }):
		how = "saving first where attn can ask for that"
	}
	var onto []string
	for _, op := range msg.ops {
		if on := model.HarnessWord(m.harnessOf(op, msg.agent)) + " " + clean(op.Version); !slices.Contains(onto, on) {
			onto = append(onto, on)
		}
	}
	return fmt.Sprintf("%s on %s once %s can, %s", who, strings.Join(onto, " and "), whom, how)
}

// harnessOf is the harness of the agent op restarts, asked for on the palette's
// agent a: for one the board's search hides, the one whose installed version
// op restarts onto.
func (m Model) harnessOf(op model.Operation, a model.Agent) string {
	if op.Agent == a.ID {
		return a.Harness
	}
	if col, row, ok := m.find(op.Agent); ok {
		return m.board.Columns[col].Rows[row].Harness
	}
	for _, h := range m.restartable() {
		if h.Installed == op.Version {
			return h.ID
		}
	}
	return ""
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
