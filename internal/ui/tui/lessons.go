package tui

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
)

// The chief's proposals about no agent, as cards: a lesson to keep for future work,
// whose words you may change as you keep it, a change to its own instructions, line
// by line, and a draft for your library, whole.

// proposalWord is p's word on its card.
func proposalWord(p model.Proposal) string {
	switch p.Kind {
	case model.ProposalLesson:
		return "LESSON"
	case model.ProposalInstructions:
		return "ITS INSTRUCTIONS"
	case model.ProposalLibrary:
		return "FOR YOUR LIBRARY"
	case model.ProposalField, model.ProposalStatus:
	}
	return "PROPOSAL"
}

// cleanText is s with each of its lines cleaned.
func cleanText(s string) string { return strings.Join(cleanLines(strings.Split(s, "\n")), "\n") }

// ownParts is p, about no agent, on its card.
func (m Model) ownParts(p model.Proposal, w int) []cardPart {
	foot := m.footPart("", "made "+m.ago(p.MadeAt)+" ago", w)
	if isLong(p) {
		return append(m.changeParts(p, w, nil), foot)
	}
	st, l := m.pal.styles(), p.Lesson
	if l == nil {
		return []cardPart{cardWords(st.strongBold, p.Does, w, 90, 1), foot}
	}
	holds := "Holds everywhere."
	if l.Folder != "" {
		holds = "Holds in " + lastOf(l.Folder) + "."
	}
	from := "The chief's words, so it only advises. "
	if l.Yours {
		from = "Your words. "
	}
	parts := []cardPart{cardWords(st.strongBold, "“"+l.Text+"”", w, 90, 1), cardWords(st.subtle, from+holds, w, 70, 1), cardWords(st.text, p.Why, w, 50, 0), blankPart()}
	if r := m.deck.reply; r != nil {
		k := kit{m: m, w: w}
		return append(parts, cardPart{lines: k.input(r.box, "the lesson, in your own words", true, w, 3), keep: 100, least: 1}, foot)
	}
	return append(parts, m.keyPart(keys.AcceptProposal, "keep it for future work", 60), m.keyPart(keys.AnswerChief, "change the words, and keep it", 55),
		m.keyPart(keys.DeclineProposal, "don't: it isn't suggested again", 60), foot)
}

// isLong reports whether p is a change of several lines, which you read on in where
// its card has no room for them: to the chief's instructions, or to your library.
func isLong(p model.Proposal) bool { return p.Instructions != nil || p.Library != nil }

// changeLines is p's change, w wide: the lines it takes out and those it puts in, or
// a draft as it would be kept.
func (m Model) changeLines(p model.Proposal, w int) []string {
	st := m.pal.styles()
	if d := p.Library; d != nil {
		var out []string
		for l := range strings.SplitSeq(d.Text, "\n") {
			style := st.text
			if strings.HasPrefix(l, "#") {
				style = st.strongBold
			}
			if l == "" {
				out = append(out, "")
				continue
			}
			out = append(out, wrapped(style, l, w)...)
		}
		return out
	}
	lines := func(mark, text string, style lipgloss.Style) []string {
		if text == "" {
			return nil
		}
		var out []string
		for l := range strings.SplitSeq(text, "\n") {
			at := mark
			for _, row := range wrapped(style, l, max(w-2, 1)) {
				out = append(out, style.Render(at)+" "+row)
				at = " "
			}
		}
		return out
	}
	return slices.Concat(lines("-", p.Instructions.Out, st.stuck), lines("+", p.Instructions.In, st.run))
}

// changeParts is a change of several lines: what it is, its lines, why, and the keys
// that answer it. shown, where there is one, takes what of the change is cut.
func (m Model) changeParts(p model.Proposal, w int, shown *changeShown) []cardPart {
	st := m.pal.styles()
	what, accept, decline := "The chief would change how it works:", "change them: you can take it back", "leave them as they are"
	if d := p.Library; d != nil {
		what, accept, decline = "The chief drafted a "+d.Kind+" for your library:", "keep it in your library, where you can change it", "don't: it isn't suggested again"
	}
	diff := m.changeLines(p, w)
	from := m.changeFrom(p)
	change := cardPart{lines: diff, keep: 90, least: 1, cut: func(n int) []string {
		if shown != nil {
			*shown = changeShown{from: min(from, len(diff)-n), lines: n, of: len(diff)}
		}
		return cutLines(diff[min(from, len(diff)-n):], w, n, st.subtle.Render("…"))
	}}
	yes := m.keyPart(keys.AcceptProposal, accept, 95)
	if shown == nil && m.changeUnread(p) {
		yes = m.keyPart(keys.OpenChiefItem, "read the rest of it", 95)
	}
	return []cardPart{cardWords(st.strongBold, what, w, 60, 0), change, blankPart(), cardWords(st.text, p.Why, w, 50, 0), blankPart(),
		yes, m.keyPart(keys.DeclineProposal, decline, 60)}
}

// changeRead is how far you read a change that its card has no room for: from which
// of its lines it shows, and whether you came to its end.
type changeRead struct {
	id   string
	from int
	done bool
}

// changeShown is which lines of a change its card shows, where it has no room for
// them all.
type changeShown struct{ from, lines, of int }

// changeFrom is the line of p's change its card begins at.
func (m Model) changeFrom(p model.Proposal) int {
	if m.deck.change.id == p.ID {
		return m.deck.change.from
	}
	return 0
}

// changeCut is what p's card shows of its change; zero where it shows it all.
func (m Model) changeCut(p model.Proposal) changeShown {
	var shown changeShown
	w, h := m.bodySize()
	card, ok := m.cardSelected()
	if !ok || !isLong(p) || card.proposal == nil || card.proposal.ID != p.ID {
		return shown
	}
	r := m.cardRoom(m.cards(), w, h)
	fitCard(append(m.changeParts(p, r.inner, &shown), m.footPart("", "made "+m.ago(p.MadeAt)+" ago", r.inner)), min(r.least, r.room), r.room)
	return shown
}

// changeUnread reports whether p's change has lines you can't have read yet, its card
// having no room for them.
func (m Model) changeUnread(p model.Proposal) bool {
	if !isLong(p) || m.deck.change.id == p.ID && m.deck.change.done {
		return false
	}
	s := m.changeCut(p)
	return s.from+s.lines < s.of
}

// readOn shows the next lines of p's change, and after the last its first again.
func (m *Model) readOn(p model.Proposal) {
	s := m.changeCut(p)
	if s.of == 0 {
		return
	}
	next := changeRead{id: p.ID, done: m.deck.change.id == p.ID && m.deck.change.done}
	if s.from+s.lines < s.of {
		next.from = min(s.from+max(s.lines-1, 1), s.of-s.lines) // the last line shown was cut short
		next.done = next.done || next.from+s.lines >= s.of
	}
	m.deck.change = next
}

// ownKeys are the status bar's keys for p, a proposal about no agent.
func (m Model) ownKeys(p model.Proposal) []string {
	if m.changeUnread(p) {
		return slices.Concat(m.keys.pair(keys.OpenChiefItem, "read on"), m.keys.pair(keys.DeclineProposal, "decline"))
	}
	if p.Lesson == nil {
		return slices.Concat(m.keys.pair(keys.AcceptProposal, "accept"), m.keys.pair(keys.DeclineProposal, "decline"))
	}
	pairs := slices.Concat(m.keys.pair(keys.AcceptProposal, "keep"), m.keys.pair(keys.AnswerChief, "change the words"), m.keys.pair(keys.DeclineProposal, "don't"))
	if _, ok := m.lessonTask(p); ok {
		pairs = append(pairs, m.keys.pair(keys.OpenChiefItem, "its task →")...)
	}
	return pairs
}

// lessonTask is the task a lesson came of, where the view has it.
func (m Model) lessonTask(p model.Proposal) (model.Task, bool) {
	if p.Lesson == nil || p.Lesson.Task == "" {
		return model.Task{}, false
	}
	return m.taskNamed(p.Lesson.Task)
}

// ownAnswered says what your answer to a proposal about no agent did.
func ownAnswered(msg proposalAnsweredMsg) string {
	switch {
	case msg.p.Kind == model.ProposalInstructions && msg.accepted:
		return "the chief's instructions are changed: it goes by them from its next pause"
	case msg.p.Kind == model.ProposalInstructions:
		return "the chief's instructions stay as they are"
	case msg.p.Kind == model.ProposalLibrary && msg.accepted:
		return "kept in your library: " + msg.p.Target + model.LibraryExt
	case !msg.accepted:
		return "not kept, nor suggested again"
	}
	text := ""
	if l := cmp.Or(msg.answer.Proposal.Lesson, msg.p.Lesson); l != nil {
		text = ": " + quote(clean(l.Text))
	}
	return "kept" + text
}

// ── The chief's instructions, on its desk's page ────────────────────────

// instructionsLines is how the chief's own instructions stand, w wide: who last
// changed them and why, how its tasks went since and before, and the key that takes
// the chief's change back; none where nothing was ever in them.
func (m Model) instructionsLines(w int) []string {
	in := m.chief.Instructions
	if in == nil {
		return nil
	}
	st := m.pal.styles()
	words := "Your part of its instructions, as found in their file."
	if !in.Now.At.IsZero() {
		words = "Its instructions were changed in their file by " + in.Now.At.Local().Format("Jan 2") + "."
	}
	switch {
	case in.Now.By == model.AuthorChief:
		words = "Its instructions changed " + in.Now.At.Local().Format("Jan 2") + ", as it proposed: " + clean(in.Now.Why)
	case in.Now.Why != "":
		words = "Your instructions to it: you " + clean(in.Now.Why) + " on " + in.Now.At.Local().Format("Jan 2") + "."
	}
	lines := wrapped(st.strong, words, w)
	if in.Before != nil {
		lines = append(lines, wrapped(st.subtle, "Since: "+wentWords(in.Now)+". Before: "+wentWords(*in.Before)+".", w)...)
	}
	if m.takesBack() {
		if says := m.keys.says(keys.TakeBackInstructions, "takes the change back."); says != "" {
			lines = append(lines, wrapped(st.subtle, says, w)...)
		}
	}
	return lines
}

// wentWords is how the tasks under v went: "4 tasks ended, 1 needed you".
func wentWords(v model.InstructionsVersion) string {
	if v.Tasks == 0 {
		return "no task ended yet"
	}
	words := countOf(v.Tasks, "task") + " ended, " + strconv.Itoa(v.Needed) + " needed you"
	if v.Dropped > 0 {
		words += ", " + strconv.Itoa(v.Dropped) + " dropped"
	}
	return words
}

// takesBack reports whether the last change to the instructions can be taken back: a
// version came before, and it isn't one you took back to.
func (m Model) takesBack() bool {
	in := m.chief.Instructions
	return in != nil && in.Before != nil && (in.Now.By == model.AuthorChief || in.Now.Why == "")
}

// instructionsBackMsg is the daemon's answer to taking back a change to them.
type instructionsBackMsg struct {
	chief model.Chief
	err   error
}

// takeBackInstructions puts the version before the last change back.
func (m Model) takeBackInstructions() tea.Cmd {
	if !m.takesBack() {
		return nil
	}
	ctx, api, version := m.ctx, m.api, m.chief.Instructions.Now.Version
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		c, err := api.UndoInstructions(ctx, version)
		return instructionsBackMsg{chief: c, err: err}
	}
}

func (m Model) onInstructionsBack(msg instructionsBackMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		m.addToast(toastErr, "couldn't take the change back: "+cleanErr(msg.err))
		return m, m.requestFetch()
	}
	m.keepingCard(func() { m.takeChief(msg.chief) })
	m.addToast(toastOK, "the chief's instructions are as they were before that change")
	return m, m.requestFetch()
}
