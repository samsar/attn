package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The agent view (docs/ui.md): one agent full screen. The Overview tab has
// a header, what it needs from you, its card, where it runs and its process
// use, and its session. Every number is labeled.

const (
	// labelWidth is the width of a labeled row's label.
	labelWidth = 13
	sectionGap = 3
)

// agentBody is the open agent's view, w×h: its tabs, then the tab shown or
// a drilled-in conversation. The Overview is scrolled to its scroll line,
// with the lines hidden above and below counted.
func (m Model) agentBody(w, h int) string {
	a, ok := m.openAgentNow()
	if !ok {
		faint := lipgloss.NewStyle().Foreground(m.pal.faint)
		msg := "loading the agent…"
		if m.open.err != "" {
			msg = "can't show the agent: " + m.open.err
		}
		return "\n" + lipgloss.PlaceHorizontal(w, lipgloss.Center, faint.Render(msg))
	}
	lines := []string{m.tabBar(w), ""}
	ch := max(h-tabRows, 1)
	switch {
	case m.open.drilled():
		lines = append(lines, m.transcriptBody(m.open.drill, w, ch)...)
	case m.open.tab == tabTranscript:
		lines = append(lines, m.transcriptBody(m.open.transcript, w, ch)...)
	case m.open.tab == tabConversations:
		lines = append(lines, m.conversationsBody(w, ch)...)
	case m.open.tab == tabEvents:
		lines = append(lines, m.eventsBody(w, ch)...)
	case m.open.tab == tabBackground:
		lines = append(lines, m.workBody(w, ch)...)
	default:
		lines = append(lines, m.overviewShown(a, w, ch)...)
	}
	return strings.Join(lines, "\n")
}

// scrolled is h lines of lines from scroll on; when not all fit, the first
// and last say how many more are above and below, and which keys scroll.
func (m Model) scrolled(lines []string, h, scroll int) []string {
	if len(lines) <= h {
		return lines
	}
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	start := min(scroll, len(lines)-h)
	out := slices.Clone(lines[start : start+h])
	more := func(n int, binding, does string) string {
		text := fmt.Sprintf("%d more lines", n)
		switch key, arrow := m.keys.moveKeys(binding); {
		case arrow != "":
			text += " · " + key + " or " + arrow + " " + does
		case key != "":
			text += " · " + key + " " + does
		}
		return text
	}
	if start > 0 {
		out[0] = faint.Render("▲ " + more(start+1, keys.MoveUp, "scrolls up"))
	}
	if below := len(lines) - start - h; below > 0 {
		out[h-1] = faint.Render("▼ " + more(below+1, keys.MoveDown, "scrolls down"))
	}
	return out
}

// beside puts left and right side by side, left in w cells.
func beside(left, right []string, w int) []string {
	n := max(len(left), len(right))
	out := make([]string, n)
	for i := range n {
		var l, r string
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out[i] = fit(l, w) + strings.Repeat(" ", sectionGap) + r
	}
	return out
}

// machineLead begins the view's first line while a's host's machine isn't
// running: "with box, asleep since 10:42:00 · ". An unknown agent's own
// words say that already, so it has none.
func (m Model) machineLead(a model.Agent) string {
	text := machineText(a)
	if text == "" || a.State == model.StateUnknown {
		return ""
	}
	return lipgloss.NewStyle().Foreground(m.machineColor(a)).Render(text) + lipgloss.NewStyle().Foreground(m.pal.faint).Render(" · ")
}

// reasonText follows a's state word on the view's first line: why it needs
// you, or what its card says.
func reasonText(a model.Agent) string {
	if a.State == model.StateNeedsYou {
		return " · " + strings.ReplaceAll(string(a.Because), "_", " ")
	}
	rest := strings.TrimPrefix(a.Detail, a.Display.Label)
	rest = strings.TrimLeft(rest, ": ")
	if rest == "" {
		return ""
	}
	return " · " + rest
}

// terminalText is where a runs (its terminal app or attn's tmux, and tty),
// or "".
func terminalText(a model.Agent) string {
	tty := strings.TrimPrefix(a.TTY, "/dev/")
	switch name := a.TerminalName(); {
	case name != "" && tty != "":
		return name + " " + tty
	case name != "":
		return name
	}
	return tty
}

// needsYou is what a needs from you, under what header, and where to answer; no
// header for one that needs nothing, or only your next prompt. Where matches the
// status bar's Enter hint (onEnter's order); for a background session with no
// findable terminal, it is the command that opens it, as Enter's toast says
// (backgroundNoTab).
func (m Model) needsYou(a model.Agent) (label, what, where string) {
	if label, what = needsText(a); label == "" {
		return "", "", ""
	}
	where = m.keys.says(keys.GoToTab, "goes to its "+orName(a.Terminal.Name(), "terminal")+" tab ↗")
	opens := a.AttachCommand() + " opens it"
	if m.here.InPlace() {
		opens = cmp.Or(m.keys.says(keys.GoToTab, "opens it here"), opens)
	}
	switch {
	case m.showsHere(a) && m.offered(a):
		where = cmp.Or(m.keys.says(keys.GoToTab, "bring it here"), "it's open in a terminal")
	case m.zooms(a):
		where = cmp.Or(m.keys.says(keys.GoToTab, "zooms it"), "it's open in the split beside the board")
	case openElsewhere(a):
		where = cmp.Or(m.keys.says(keys.GoToTab, "goes to it ↗"), "it's open in a terminal")
	case m.splits(a):
		where = cmp.Or(m.keys.says(keys.Split, "opens it beside the board ↗"), opens)
	case a.Hosted():
		where = opens
	case unshown(a):
		where = opensUnshown(a)
	case !m.focus.CanFocus(a):
		where = m.keys.says(keys.GoToTab, "says where it is")
	}
	if a.Because == model.BecauseExited {
		where = "resume it in its folder"
		h := model.HarnessWordsOf(a.Harness)
		switch command := h.ByHand(); {
		case command != "":
			where += " (" + command + ")"
		case h.Facts.OneProcess && slices.Contains(a.Actions, model.ActionResume):
			where = cmp.Or(m.keys.says(model.ActionResume, "resumes it, unless it's open elsewhere"), "resume it here")
		}
		if done := m.keys.cap(model.ActionDone); done != "" {
			where += ", or mark it done (" + done + ")"
		}
	}
	return label, what, where
}

// opensUnshown is the command that opens a, a background session no findable
// terminal shows, or that none shows it where attn knows no command.
func opensUnshown(a model.Agent) string {
	switch o := model.HarnessWordsOf(a.Harness).OpensUnshown(a); {
	case o.Command == "":
		return "no terminal attn can find shows it"
	case o.Folder != "":
		return o.Command + " " + o.Does + " it, in its folder"
	default:
		return o.Command + " " + o.Does + " it"
	}
}

// needsText is what a asks for, in its hooks' words when they gave some, else
// Claude's, and the header it goes under; none for one that needs nothing, or whose
// turn is done: it waits for your next prompt.
func needsText(a model.Agent) (label, what string) {
	if a.State != model.StateNeedsYou {
		return "", ""
	}
	switch a.Because {
	case model.BecauseApproval:
		if a.Pending != nil {
			return "approve", strings.TrimPrefix(a.Detail, "approve ")
		}
		return "approve", "it waits for your approval (" + a.Detail + ")"
	case model.BecauseQuestion:
		if a.Pending != nil {
			return "asks you", strings.TrimPrefix(a.Detail, "question: ")
		}
		return "asks you", "it has a question (" + a.Detail + ")"
	case model.BecauseDialog:
		return "dialog", "a dialog is open: " + a.Detail
	case model.BecauseError:
		return "failed", strings.TrimPrefix(a.Detail, "error: ")
	case model.BecauseExited:
		return "ended", a.Detail
	case model.BecauseTurnDone:
		return "", ""
	}
	return "needs you", a.Detail
}

// unreadWhy explains why a panel filled from the harness's sessions
// (transcript, background work, facts) is empty when attn can't read that
// harness's sessions, then what the panel can't show (what); "" when attn
// can read them.
func (m Model) unreadWhy(a model.Agent, what string) string {
	if m.harnessCan(a.Harness, model.CapTranscripts) {
		return ""
	}
	return "attn doesn't read " + m.harnessName(a.Harness) + "'s sessions: " + what + " can't show here"
}

// harnessWords is what attn says of a's harness, under the daemon's name for it
// where attn's table has none.
func (m Model) harnessWords(a model.Agent) model.HarnessWords {
	h := model.HarnessWordsOf(a.Harness)
	if h.Word == h.ID {
		h.Word = m.harnessName(h.ID)
	}
	return h
}

// harnessWord names a's harness in a sentence: Claude for Claude Code.
func (m Model) harnessWord(a model.Agent) string { return m.harnessWords(a).Word }

// noTranscript is what a panel says when there is no record of a's current
// conversation: Claude writes none before a conversation's first message, and
// deletes one long unused, of which copied says what attn's copy, if any, has
// for the panel; another harness's may never have begun, or be gone.
func (m Model) noTranscript(a model.Agent, copied string) string {
	return cmp.Or(m.deletedWords(copied), m.harnessWords(a).NoTranscript())
}

// deletedWords says that Claude deleted the open agent's transcript, and what
// attn's copy has (AbsentWords); "" when Claude didn't.
func (m Model) deletedWords(copied string) string {
	if t := m.open.detail.Transcript; t != nil {
		return t.AbsentWords(copied)
	}
	return ""
}

func (m Model) sectionTitle(t string) string {
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Bold(true).Render(t)
}

func (m Model) row(label, value string, w int) string {
	l := lipgloss.NewStyle().Foreground(m.pal.faint).Render(fit(label, labelWidth))
	return l + lipgloss.NewStyle().Foreground(m.pal.text).Render(ansi.Truncate(value, max(w-labelWidth, 1), "…"))
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

func orName(name, fallback string) string {
	if name == "" {
		return fallback
	}
	return name
}

// ── The agent view's bands ──────────────────────────────────────────────

// minLocationTitle is the shortest the location bar cuts the open agent's
// title to, to fit what goes on its right.
const minLocationTitle = 24

// agentLevels is the path to the agent view from the top-level view it was
// opened from (the board, Agents, the chief's view): Archived or a host if
// opened from there, the agent, then a drilled-in conversation or work item.
func (m Model) agentLevels() []string {
	levels := []string{m.topView(), "agent"}
	switch {
	case m.archived.open:
		levels = []string{viewBoard, viewArchived, "agent"}
	case m.hostView.open && m.hostView.level == hostAgentsLevel:
		levels = []string{viewHosts, m.hostSelected().Name, "agent"}
	}
	switch {
	case m.open.drilled() && m.open.drill.item != "":
		levels = append(levels, m.workCrumb())
	case m.open.drilled():
		levels = append(levels, "conversation "+shortID(m.open.drill.session))
	}
	return levels
}

// agentLocation is the agent view's location bar: a search kept in the
// transcript on screen, after the path from the board below roomyHeight rows,
// and before the title there (on a roomy screen the rule shows both instead;
// see pathRule); on the right, the agent's position and keys, in
// the widest form that keeps the title whole or at least minLocationTitle
// cells. Esc belongs to the status bar.
func (m Model) agentLocation() string {
	var title string
	left := " " + m.barLeft(m.foundKept(), m.agentLevels()...) + "  "
	if !m.roomy() {
		a, _ := m.openAgentNow()
		title = lipgloss.NewStyle().Foreground(m.pal.strong).Render(a.Title)
	}
	help := m.navHints()
	long, short := m.position()
	right := m.notice()
	if right == "" {
		room := m.w - lipgloss.Width(left) - min(lipgloss.Width(title), minLocationTitle) - 3
		for _, form := range []string{strings.TrimSpace(long + "   " + help), strings.TrimSpace(short + "   " + help), help, ""} {
			if right = form; lipgloss.Width(form) <= room {
				break
			}
		}
	}
	return spread(left+title, right+" ", m.w)
}

// position is where the open agent sits, long and short: in the order of
// the view it was opened from (in Search, of the agents found), or on the
// board, where an archived agent goes once restored; among search matches
// while a search narrows it.
func (m Model) position() (long, short string) {
	subtle := lipgloss.NewStyle().Foreground(m.pal.subtle)
	if t, s, ok := m.agentList(); ok {
		where := ""
		switch {
		case s.search.on():
			where = " that match"
		case m.hostView.open:
			where = " on " + m.hostWords(m.hostSelected().Name)
		}
		rows := t.shownRows(*s)
		if i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.ID == m.open.id }); i >= 0 {
			short = fmt.Sprintf("agent %d of %d", i+1, len(rows))
			return subtle.Render(short + where), subtle.Render(short)
		}
	}
	archived, board := "archived", "on the board"
	if m.archived.list.Search != "" {
		archived = "archived that match"
	}
	if m.searched() {
		board = "on the board that match"
	}
	for _, in := range []struct {
		where string
		order []model.Agent
	}{{"found", m.agentsFound()}, {archived, m.archivedOrder()}, {board, m.boardOrder()}} {
		for i, a := range in.order {
			if a.ID == m.open.id {
				return subtle.Render(fmt.Sprintf("agent %d of %d %s", i+1, len(in.order), in.where)), subtle.Render(fmt.Sprintf("agent %d of %d", i+1, len(in.order)))
			}
		}
	}
	a, _ := m.openAgentNow()
	off := subtle.Render("off the board: " + a.Display.Label)
	return off, off
}

func (m Model) archivedOrder() []model.Agent {
	if m.archived.open {
		return m.archived.list.Agents
	}
	return nil
}

// agentKeys are the agent view's key hints: Enter on the shown tab, back,
// the tab's own keys, opening an attn-hosted agent beside the board, card
// editing, previous and next, then the other actions. Only back until the
// agent is known (ok).
func (m Model) agentKeys(a model.Agent, ok bool) []string {
	back := []string{keys.Esc, m.topView() + " ←"}
	switch {
	case m.open.drilled():
		back[1] = "agent ←"
	case m.archived.open:
		back[1] = "archived ←"
	case m.hostView.open && m.hostView.level == hostAgentsLevel:
		back[1] = m.hostSelected().Name + " ←"
	}
	if !ok {
		return back
	}
	var pairs []string
	tab := m.tabPair(a)
	switch m.agentKeyView() {
	case model.KeyViewTranscript:
		pairs = append(m.transcriptKeys(back), tab...)
	case model.KeyViewConversations:
		if m.open.conversations.row < len(m.open.conversations.list) {
			pairs = m.keys.pair(keys.OpenConversation, "its transcript →")
		}
		pairs = slices.Concat(pairs, back, tab)
	case model.KeyViewBackground:
		if it, ok := m.selectedWork(); ok && it.Readable {
			pairs = m.keys.pair(keys.OpenWork, workOpens(it))
		}
		pairs = slices.Concat(pairs, back, tab)
	case model.KeyViewAgent, model.KeyViewEvents, model.KeyViewBoard, model.KeyViewAgents, model.KeyViewArchived, model.KeyViewKeys,
		model.KeyViewChief, model.KeyViewMemory, model.KeyViewHosts, model.KeyViewSearch:
		pairs = slices.Concat(m.keys.pair(keys.GoToTab, m.enterHint(a)), tab, back)
	}
	pairs = append(pairs, m.besideHint(a)...)
	actions := m.actionHints(a)
	if i := slices.Index(actions, m.keys.cap(model.ActionEdit)); i >= 0 && i%2 == 0 {
		pairs = append(pairs, actions[i], actions[i+1])
		actions = slices.Delete(actions, i, i+2)
	}
	pairs = append(pairs, m.keys.pairOf(keys.Previous, keys.Next, " ", "previous · next")...)
	return append(pairs, actions...)
}

// workOpens is what Enter opens for it, as its hint says.
func workOpens(it model.WorkItem) string {
	if it.Kind == model.WorkShell || it.Kind == model.WorkMonitor {
		return "its output →"
	}
	return "its transcript →"
}

// transcriptKeys are a transcript's own hints with back: show or fold the
// selected tool call's output, go through the matches of a search, which Esc
// drops where it is yours, search, follow again, and timestamps.
func (m Model) transcriptKeys(back []string) []string {
	tv := m.shownTranscript()
	var pairs []string
	if r, ok := tv.selected(); ok && tv.expandable(r) {
		does := "whole output"
		if tv.whole(r) {
			does = "fold it"
		}
		pairs = m.keys.pair(keys.Expand, does)
	}
	if tv.find.search.on() {
		pairs = append(pairs, m.keys.pairOf(keys.NextMatch, keys.PreviousMatch, " ", "next · previous match")...)
	}
	switch {
	case tv.find.yours():
		pairs = append(pairs, m.searchHints(tv.find.search)...)
	case tv.find.carried:
		pairs = slices.Concat(pairs, back, m.keys.pair(keys.Search, "edit"))
	default:
		pairs = slices.Concat(pairs, back, m.keys.pair(keys.Search, "search"))
	}
	if !tv.following && !tv.indexed {
		pairs = append(pairs, m.keys.pair(keys.Follow, "follow")...)
	}
	return append(pairs, m.keys.pair(keys.Timestamps, "timestamps")...)
}

// startsNext is what begins the next conversation of a in its session; "" for
// one its harness's server runs, which is a single conversation, and where attn
// doesn't know.
func startsNext(a model.Agent) string {
	h := model.HarnessWordsOf(a.Harness)
	if h.Served && live(a) && a.PID == 0 {
		return ""
	}
	return h.Next
}
