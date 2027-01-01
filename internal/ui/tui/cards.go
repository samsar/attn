package tui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/model"
)

// The chief's view (docs/ui.md, Chief) is one large card over a list. First come the
// cards for you, one at a time: what the chief asks or tells you, what its desk waits
// on, its agents' approvals and questions, tasks on hold, and its proposals. Under
// them the list has the work, then what has finished, and the card shows whichever
// the selection is on. The card keeps one height where the window has room, so that
// the list stays put.
//
// The selection stays on what it is on as any of it changes (keepingCard), so that
// nothing new takes the place of what you read; the count of those for you says that
// there is more. Where what you answer had to change under it, the first key says so
// instead of answering (guardLine, guardAnswer).

// cardGroup is where a card goes: those for you first, then the list's two parts.
type cardGroup int

const (
	forYou cardGroup = iota
	theWork
	finished
)

// words heads the group.
func (g cardGroup) words() string { return [...]string{"For you", "The work", "Finished"}[g] }

// chiefCard is something the chief's view shows: a line of the chief's, with the task
// it is about where that is known; what its desk itself waits on; a proposal; or a
// task alone.
type chiefCard struct {
	group    cardGroup
	line     *model.ChiefSays
	desk     bool
	proposal *model.Proposal
	task     *model.Task
	req      model.TaskRequest // task's
}

// key names c for the selection to stay on: a line about a task is the task's card.
func (c chiefCard) key() string {
	switch {
	case c.task != nil:
		return "task/" + c.task.ID
	case c.line != nil:
		return "line/" + strconv.FormatInt(c.line.ID, 10)
	case c.proposal != nil:
		return "proposal/" + c.proposal.ID
	}
	return "desk"
}

// lineID is the id of c's line, 0 for none.
func (c chiefCard) lineID() int64 {
	if c.line == nil {
		return 0
	}
	return c.line.ID
}

// cardsView is where you are in the cards: whether the view just opened, and goes to
// the first for you once it is read; the line a refresh put under you, which the next
// answer points out; the answer being typed, and the one on its way; and what you
// answered, by task, until its agent writes again.
//
// fresh is while the view has only just opened, so that a second press of the key
// that opened it answers nothing.
type cardsView struct {
	opened  bool
	fresh   bool
	moved   int64
	reply   *lineReply
	sending int64
	said    map[string]lineAnswer
	change  changeRead
}

// lineReply is your own words for the chief, being typed, and the card they answer,
// a line's or a lesson's, which stays as it is meanwhile.
type lineReply struct {
	card chiefCard
	box  field
}

// freshFor is how long the view has only just opened, and cardsReadMsg its end.
const freshFor = 700 * time.Millisecond

type cardsReadMsg struct{}

type lineAnswer struct {
	text string
	at   time.Time
}

// maxReply is the longest answer in your own words, as the daemon takes it.
const maxReply = 1000

// withChiefFor is how long a task whose agent ended its turn is the chief's to look
// at before it counts as waiting for you.
const withChiefFor = 10 * time.Minute

// taskIsYours reports whether t waits for you rather than for the chief: its agent
// asks something only you can answer, it is on hold, or the chief doesn't take it up.
func (m Model) taskIsYours(t model.Task) bool {
	if t.Phase == model.TaskQueued {
		return t.Held
	}
	if !taskNeedsYou(t) {
		return false
	}
	switch t.Agent.Because { //nolint:exhaustive // the rest are the chief's to look at first
	case model.BecauseApproval, model.BecauseQuestion, model.BecauseDialog:
		return true
	}
	return !m.chief.Running || t.Quiet || m.now.Sub(t.Agent.Since) >= withChiefFor
}

// cardTaskDisplay is taskDisplay, but for a task the chief is to look at.
func (m Model) cardTaskDisplay(t model.Task) model.Display {
	if taskNeedsYou(t) && !m.taskIsYours(t) {
		return model.Display{Glyph: glyphNotYet, Label: "with chief", Token: model.TokenWaiting}
	}
	return taskDisplay(t)
}

// deskAsks is what the chief's desk itself waits on you for, while it asks something.
func (m Model) deskAsks() (what string, since time.Time, ok bool) {
	desk := m.chief.Desk
	if !m.chief.Running || desk == nil {
		return "", time.Time{}, false
	}
	state, because := desk.Counted()
	if state != model.StateNeedsYou || because != model.BecauseQuestion && because != model.BecauseApproval && because != model.BecauseDialog {
		return "", time.Time{}, false
	}
	_, what = needsText(*desk)
	return what, desk.Since, true
}

// cards is everything the view shows, in order. A task shows once: on the line about
// it, if there is one.
func (m Model) cards() []chiefCard {
	var yours, held, work, ended []chiefCard
	shown := map[string]bool{}
	for i := range m.chief.Says {
		c := chiefCard{line: &m.chief.Says[i]}
		if t, ok := m.taskNamed(c.line.Task); ok {
			c.task = &t
			c.req, _ = m.requestOf(t.ID)
			shown[t.ID] = true
		}
		yours = append(yours, c)
	}
	if _, _, ok := m.deskAsks(); ok {
		yours = append(yours, chiefCard{desk: true})
	}
	for _, r := range m.tasks.list {
		for i := range r.Tasks {
			c := chiefCard{task: &r.Tasks[i], req: r}
			switch {
			case shown[c.task.ID]:
			case c.task.Phase == model.TaskEnded:
				c.group = finished
				ended = append(ended, c)
			case !m.taskIsYours(*c.task):
				c.group = theWork
				work = append(work, c)
			case c.task.Held:
				held = append(held, c)
			default:
				yours = append(yours, c)
			}
		}
	}
	yours = append(yours, held...)
	for i := range m.proposals.list {
		yours = append(yours, chiefCard{proposal: &m.proposals.list[i]})
	}
	slices.SortStableFunc(work, func(a, b chiefCard) int { return cmp.Compare(workRank(*a.task), workRank(*b.task)) })
	slices.SortStableFunc(ended, func(a, b chiefCard) int { return b.task.EndedAt.Compare(a.task.EndedAt) })
	return slices.Concat(yours, work, ended)
}

// workRank has what is at work before what is to come.
func workRank(t model.Task) int {
	switch t.Phase { //nolint:exhaustive // the ended have a part of their own
	case model.TaskStarted:
		return 0
	case model.TaskStarting:
		return 1
	}
	return 2
}

// chiefRows is how many cards there are.
func (m Model) chiefRows() int { return len(m.cards()) }

// cardSelected is the card shown.
func (m Model) cardSelected() (chiefCard, bool) {
	if r := m.deck.reply; r != nil {
		return r.card, true
	}
	cards := m.cards()
	if m.chiefRow >= len(cards) {
		return chiefCard{}, false
	}
	return cards[m.chiefRow], true
}

// proposalSelected is the proposal on the card shown.
func (m Model) proposalSelected() (model.Proposal, bool) {
	if c, ok := m.cardSelected(); ok && c.proposal != nil {
		return *c.proposal, true
	}
	return model.Proposal{}, false
}

// ── Staying on a card ───────────────────────────────────────────────────

// keepingCard does change, which may change the cards, and stays on the one shown:
// the same task, line or proposal, else the proposal that superseded it, else the
// proposal that was next, else what is in its place.
func (m *Model) keepingCard(change func()) {
	cards := m.cards()
	was, had := chiefCard{}, m.chiefRow < len(cards)
	if had {
		was = cards[m.chiefRow]
	}
	wasProposal, next, _ := m.answering()
	change()
	cards = m.cards()
	place := func(same func(chiefCard) bool) bool {
		i := slices.IndexFunc(cards, same)
		if i >= 0 {
			m.chiefRow = i
		}
		return i >= 0
	}
	ofProposal := func(p model.Proposal) bool {
		return p.ID != "" && (place(func(c chiefCard) bool { return c.proposal != nil && c.proposal.ID == p.ID }) ||
			place(func(c chiefCard) bool { return c.proposal != nil && sameChange(*c.proposal, p) }))
	}
	switch {
	case !had:
	case was.proposal != nil:
		if !ofProposal(*was.proposal) {
			ofProposal(next)
		}
	case place(func(c chiefCard) bool { return c.key() == was.key() }):
	case was.line != nil:
		place(func(c chiefCard) bool { return c.lineID() == was.line.ID })
	}
	m.chiefRow = max(min(m.chiefRow, len(cards)-1), 0)
	if m.onCards() {
		m.guardAnswer(wasProposal)
	}
	if m.chiefOpen { // on a page over the cards too, which goes back to them
		m.guardLine(was.lineID())
	}
	m.forgetSaid()
}

// onCards reports whether the cards show.
func (m Model) onCards() bool {
	return m.open.id == "" && m.chiefOpen && !m.mem.open && m.chiefIn == chiefCards
}

// guardLine marks the line now shown where it isn't was, the one shown before, so
// that a key meant for that, or for no answer, says so rather than answer this one.
func (m *Model) guardLine(was int64) {
	if c, ok := m.cardSelected(); ok && c.lineID() != was && !m.deck.opened {
		m.deck.moved = c.lineID()
	}
}

// openedCards goes to the first card for you, if there is one, as the view opens.
func (m *Model) openedCards() {
	if c := m.cards(); len(c) > 0 && c[0].group == forYou {
		m.chiefRow = 0
	}
	m.deck.moved, m.proposals.moved = 0, ""
}

// forgetSaid drops what you answered of tasks whose agent wrote since, or that ended.
func (m *Model) forgetSaid() {
	for id, a := range m.deck.said {
		if t, ok := m.taskNamed(id); m.tasks.have && (!ok || t.Phase == model.TaskEnded || t.WroteAt.After(a.at)) {
			delete(m.deck.said, id)
		}
	}
}

// ── Its keys ────────────────────────────────────────────────────────────

// onCardsKey handles a key in the chief's view: a number or r answers the line shown;
// Esc and back go from the list to the first card for you, and from there, or with
// none, to the board; Enter goes to what is shown, g to its task's page, d to the
// desk, X acts on its task; the rest are shared keys (the chief's and the view keys
// among them).
func (m Model) onCardsKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.deck.reply != nil {
		return m.onReplyKey(msg)
	}
	k := msg.String()
	card, _ := m.cardSelected()
	if n := choiceKey(card, k); n > 0 {
		return m.answerLine(card, card.line.Choices[n-1])
	}
	name := m.keys.in(model.KeyViewChief, k)
	if k == keys.Esc {
		name = keys.Back
	}
	switch name {
	case keys.Back:
		if cards := m.cards(); card.group != forYou && len(cards) > 0 && cards[0].group == forYou {
			m.moveInChief(keys.FirstInChief)
			return m, nil
		}
		m.leaveViews()
	case keys.MoveDown, keys.MoveUp, keys.PageDown, keys.PageUp, keys.FirstInChief, keys.Last:
		m.moveInChief(name)
	case keys.AcceptProposal, keys.DeclineProposal:
		return m.answer(name == keys.AcceptProposal)
	case keys.AnswerChief:
		switch p := card.proposal; {
		case card.line != nil && !m.lineMoved(card):
			m.deck.reply = &lineReply{card: card, box: field{limit: maxReply}}
		case p != nil && p.Lesson != nil && !m.proposalMoved(*p):
			m.deck.reply = &lineReply{card: card, box: newField(p.Lesson.Text, memory.MaxText)}
		}
	case keys.OpenChiefItem:
		return m.openCard()
	case keys.OpenTask:
		if t, ok := m.taskHere(); ok {
			return m.openTask(t)
		}
	case keys.Details:
		return m, m.openDesk()
	case keys.TakeBackInstructions: // the desk's page's
	default:
		return m.onChiefSharedKey(name)
	}
	return m, nil
}

// choiceKey is which of the answers c offers key k picks, from 1; 0 for none.
func choiceKey(c chiefCard, k string) int {
	if n, err := strconv.Atoi(k); err == nil && len(k) == 1 && c.line != nil && n >= 1 && n <= len(c.line.Choices) {
		return n
	}
	return 0
}

// lineMoved points out, once, that a refresh put c's line under you.
func (m *Model) lineMoved(c chiefCard) bool {
	if m.deck.moved == 0 || m.deck.moved != c.lineID() {
		return false
	}
	m.deck.moved = 0
	m.addToast(toastInfo, "the card here just changed: read it, then answer")
	return true
}

func (m Model) onReplyKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	r := *m.deck.reply
	switch msg.String() {
	case keys.Esc:
		m.deck.reply = nil
		m.guardLine(r.card.lineID()) // another may have come while you typed
		if p, ok := m.proposalSelected(); ok && (r.card.proposal == nil || r.card.proposal.ID != p.ID) {
			m.proposals.moved = p.ID
		}
		return m, nil
	case "enter":
		text := strings.TrimSpace(r.box.value())
		switch {
		case text == "":
		case r.card.proposal != nil:
			p, next, _ := m.answering()
			m.proposals.pressed = answerMark{id: p.ID, next: next.ID}
			return m, m.acceptCmd(*r.card.proposal, model.AcceptRequest{Text: text})
		default:
			return m.answerLine(r.card, text)
		}
		return m, nil
	}
	r.box.key(msg)
	m.deck.reply = &r
	return m, nil
}

func (m *Model) pasteReply(text string) {
	if m.deck.reply != nil {
		r := *m.deck.reply
		r.box.paste(text)
		m.deck.reply = &r
	}
}

// moveInChief moves the selection as binding name does. A page is one card among
// those for you, and as much as shows of the list.
func (m *Model) moveInChief(name string) {
	cards := m.cards()
	yours := slices.IndexFunc(cards, func(c chiefCard) bool { return c.group != forYou })
	if yours < 0 {
		yours = len(cards)
	}
	page := 1
	if m.chiefRow > yours || m.chiefRow == yours && name == keys.PageDown {
		page = m.listPage()
	}
	if name == keys.FirstInChief {
		name = keys.First
	}
	row := movedRow(name, m.chiefRow, len(cards), page)
	if name == keys.PageUp && m.chiefRow > yours {
		row = max(row, yours)
	}
	m.chiefRow, m.proposals.moved, m.deck = row, "", cardsView{sending: m.deck.sending, said: m.deck.said}
}

// openCard is Enter in the chief's view: its task's agent, or the task's page while
// there is none to go to; a proposal's agent; the desk, for what it asks itself.
func (m Model) openCard() (tea.Model, tea.Cmd) {
	c, ok := m.cardSelected()
	switch {
	case !ok:
		return m, nil
	case c.proposal != nil && isLong(*c.proposal):
		m.readOn(*c.proposal)
		return m, nil
	case c.proposal != nil && c.proposal.Agent == "":
		if t, ok := m.lessonTask(*c.proposal); ok {
			return m.openTask(t)
		}
		return m, nil
	case c.proposal != nil:
		return m.openAgent(model.Agent{ID: c.proposal.Agent, Title: c.proposal.Title}, tabOverview)
	case c.task == nil:
		return m.onChief()
	case !hasAgent(*c.task):
		return m.openTask(*c.task)
	}
	return m.goToTask()
}

// ── Your answers ────────────────────────────────────────────────────────

// lineAnsweredMsg is the daemon's answer to yours to the line on card.
type lineAnsweredMsg struct {
	card  chiefCard
	text  string
	chief model.Chief
	err   error
}

// answerLine tells the chief text, your answer to the line on c. One you can't have
// read yet, as the view only just opened, isn't answered; and one a refresh just put
// there is pointed out instead, once.
func (m Model) answerLine(c chiefCard, text string) (tea.Model, tea.Cmd) {
	if m.deck.reply == nil && (m.deck.fresh || m.deck.opened) {
		return m, nil
	}
	if m.deck.sending == c.line.ID || m.deck.reply == nil && m.lineMoved(c) {
		return m, nil
	}
	m.deck.sending = c.line.ID
	ctx, api := m.ctx, m.api
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		chief, err := api.AnswerChief(ctx, c.line.ID, text)
		return lineAnsweredMsg{card: c, text: text, chief: chief, err: err}
	}
}

// onLineAnswered says what became of your answer; words of your own that didn't
// arrive stay in their box.
func (m Model) onLineAnswered(msg lineAnsweredMsg) (tea.Model, tea.Cmd) {
	m.deck.sending = 0
	if msg.err != nil {
		m.addToast(toastErr, "The chief didn't get your answer: "+cleanErr(msg.err))
		return m, m.requestFetch()
	}
	if r := m.deck.reply; r != nil && r.card.lineID() == msg.card.line.ID {
		m.deck.reply = nil
	}
	if t := msg.card.task; t != nil {
		if m.deck.said == nil {
			m.deck.said = map[string]lineAnswer{}
		}
		m.deck.said[t.ID] = lineAnswer{text: msg.text, at: m.now}
	}
	m.keepingCard(func() { m.takeChief(msg.chief) })
	m.addToast(toastOK, quote(msg.text)+" → the chief")
	return m, m.requestFetch()
}

// ── Drawing the card ────────────────────────────────────────────────────

const (
	// cardWide is the widest the view's column gets, and cardEdges what a card's
	// border and margins take of it.
	cardWide, cardEdges = 84, 4
	// tallCards is the height from which cards keep one height, of cardTall lines at
	// least, with a blank row over them.
	tallCards, cardTall = 28, 13
	// bareCards is the height under which a card has no border nor heading.
	bareCards = 8
	// stepBar is the widest a task's progress gets in the list, and leastBar the
	// narrowest column that has it.
	stepBar, leastBar = 12, 60
)

// cardPart is some lines of a card. In a window too short for the whole card, the
// parts of the lowest keep are cut first, each down to least lines by cut, or to its
// first lines without one. A foot part goes to the card's bottom; choices are the
// answers a line offers, one on each of its lines.
type cardPart struct {
	lines   []string
	keep    int
	least   int
	cut     func(n int) []string
	foot    bool
	choices bool
}

// fitCard is parts in room lines at most, and as many at least, blank ones over the
// foot: the lines, and which answer each offers, from 1.
func fitCard(parts []cardPart, least, room int) (lines []string, picks []int) {
	total := 0
	order := make([]int, len(parts))
	for i, p := range parts {
		total += len(p.lines)
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(parts[a].keep, parts[b].keep) })
	for _, i := range order {
		p := &parts[i]
		n := max(len(p.lines)-max(total-room, 0), min(p.least, len(p.lines)))
		if n == len(p.lines) {
			continue
		}
		total -= len(p.lines) - n
		if p.cut != nil && n > 0 {
			p.lines = p.cut(n)
		} else {
			p.lines = p.lines[:n]
		}
	}
	padded := false
	for _, p := range parts {
		if p.foot && !padded {
			padded = true
			for ; total < least; total++ {
				lines, picks = append(lines, ""), append(picks, 0)
			}
		}
		for i, l := range p.lines {
			pick := 0
			if p.choices {
				pick = i + 1
			}
			lines, picks = append(lines, l), append(picks, pick)
		}
	}
	return lines, picks
}

// cardWords is s on as many lines as it takes, w wide, cut to end in … where it must be.
func cardWords(style lipgloss.Style, s string, w, keep, least int) cardPart {
	if s == "" {
		return cardPart{}
	}
	lines := wrapped(style, oneParagraph(s), w)
	return cardPart{lines: lines, keep: keep, least: least, cut: func(n int) []string { return cutLines(lines, w, n, style.Render("…")) }}
}

func blankPart() cardPart { return cardPart{lines: []string{""}} }

// cardTitle is c's word and name on its border, for one for you.
func (m Model) cardTitle(c chiefCard) string {
	if c.group != forYou {
		return ""
	}
	word, name := "", ""
	switch {
	case c.line != nil && len(c.line.Choices) > 0:
		word = "DECISION"
	case c.line != nil:
		word = "FROM THE CHIEF"
	case c.desk:
		word = "THE CHIEF ASKS"
	case c.proposal != nil:
		word, name = proposalWord(*c.proposal), c.proposal.Title
	case c.task.Held:
		word = "ON HOLD"
	default:
		switch c.task.Agent.Because { //nolint:exhaustive // the rest wait on you
		case model.BecauseApproval:
			word = "APPROVAL"
		case model.BecauseQuestion, model.BecauseDialog:
			word = "QUESTION"
		case model.BecauseError, model.BecauseExited:
			word = "STOPPED"
		default:
			word = "WAITS FOR YOU"
		}
	}
	if c.task != nil {
		name = c.task.Title
	}
	st := m.pal.styles()
	title := fg(m.pal.needs).Bold(true).Render("◆ " + word)
	if name != "" {
		title += "  " + st.strongBold.Render(name)
	}
	return title
}

// cardParts is what c says, w cells wide.
func (m Model) cardParts(c chiefCard, w int) []cardPart {
	switch {
	case c.line != nil:
		return m.lineParts(c, w)
	case c.desk:
		what, since, _ := m.deskAsks()
		return []cardPart{cardWords(m.pal.styles().strongBold, what, w, 90, 1), blankPart(),
			m.keyPart(keys.Chief, "open its desk to answer", 60), m.footPart("", "waiting "+m.ago(since), w)}
	case c.proposal != nil:
		return m.proposalParts(*c.proposal, w)
	case c.group == forYou:
		return m.yoursParts(c, w)
	}
	return m.workParts(c, w)
}

// ago is how long since at.
func (m Model) ago(at time.Time) string { return model.FormatSince(m.now.Sub(at)) }

// keyPart is a line with a binding's key and what it does here, none where it has no
// key.
func (m Model) keyPart(name, does string, keep int) cardPart {
	k := m.keys.cap(name)
	if k == "" {
		return cardPart{}
	}
	return cardPart{lines: []string{m.keyLine(k, m.pal.styles().subtle.Render(does))}, keep: keep}
}

func (m Model) keyLine(k, words string) string {
	return m.pal.styles().keyCap.Render(k) + "  " + words
}

// footPart is a card's last line: where its work is, and how long it waits.
func (m Model) footPart(where, when string, w int) cardPart {
	faint := m.pal.styles().subtle
	return cardPart{lines: []string{spread(faint.Render(ansi.Truncate(where, max(w-lipgloss.Width(when)-2, 0), "…")), faint.Render(when), w)}, keep: 20, foot: true}
}

// askedPart is what you asked that c's task came of, on a line.
func (m Model) askedPart(c chiefCard, w int) cardPart {
	const label = "You asked: "
	if c.task == nil || c.req.Text == "" {
		return cardPart{}
	}
	return cardPart{lines: []string{m.pal.styles().faint.Render(label) + m.pal.styles().subtle.Render(quoted(c.req.Text, w-len(label)))}, keep: 10, foot: true}
}

// lineParts is a line of the chief's: its words, why, the answers to pick from, or the
// one you type, and how the work it is about goes.
func (m Model) lineParts(c chiefCard, w int) []cardPart {
	st, l := m.pal.styles(), c.line
	parts := []cardPart{cardWords(st.strongBold, l.Text, w, 90, 1), cardWords(st.text, l.Why, w, 50, 0), blankPart()}
	switch r := m.deck.reply; {
	case r != nil:
		k := kit{m: m, w: w}
		parts = append(parts, cardPart{lines: k.input(r.box, "your answer, in your own words", true, w, 3), keep: 100, least: 1})
	case len(l.Choices) > 0:
		parts = append(parts, m.choicesPart(*l, w), m.keyPart(keys.AnswerChief, "say something else", 30))
	default:
		parts = append(parts, m.keyPart(keys.AnswerChief, "answer it here", 60), m.keyPart(keys.Chief, "open its desk", 40))
	}
	if c.task == nil {
		return append(parts, m.footPart("", m.ago(l.At)+" ago", w))
	}
	if t := *c.task; taskNeedsYou(t) && t.Agent.Because != model.BecauseTurnDone && m.taskIsYours(t) {
		parts = append(parts, m.keyPart(keys.OpenChiefItem, "its agent waits for you too: open it", 70))
	}
	parts = append(parts, blankPart(), m.barPart(*c.task, w, 40), m.askedPart(c, w))
	return append(parts, m.footPart(m.taskWhere(*c.task), "waiting "+m.ago(l.At), w))
}

// choicesPart is the answers l offers, each after the number that picks it; on one
// line where they must be.
func (m Model) choicesPart(l model.ChiefSays, w int) cardPart {
	st := m.pal.styles()
	const suggests = "the chief suggests this"
	lines := make([]string, len(l.Choices))
	for i, c := range l.Choices {
		lines[i] = m.keyLine(strconv.Itoa(i+1), st.strongBold.Render(c))
		if i+1 == l.Suggest {
			if tail := "   " + st.subtle.Render(suggests); lipgloss.Width(lines[i]+tail) <= w {
				lines[i] += tail
			} else {
				lines[i] += st.subtle.Render(" ✓")
			}
		}
		lines[i] = ansi.Truncate(lines[i], w, "…")
	}
	return cardPart{lines: lines, keep: 100, least: len(lines), choices: true}
}

// yoursParts is a task that waits for you with nothing said of it by the chief.
func (m Model) yoursParts(c chiefCard, w int) []cardPart {
	st, t := m.pal.styles(), *c.task
	var parts []cardPart
	since := t.CreatedAt
	if t.Held {
		parts = append(parts, cardWords(st.strongBold, "It waits "+waitsWords(t)+".", w, 90, 1), labelled(st, "Done when: ", t.DoneWhen, w, 40), blankPart(),
			m.keyPart(keys.Chief, "tell the chief what to do with it", 60), m.keyPart(keys.CallOffTask, "call it off", 55))
	} else {
		a := *t.Agent
		since = a.Since
		_, what := needsText(a)
		if a.Because == model.BecauseTurnDone {
			what = cmp.Or(t.Needs, t.Stands, "Its agent ended its turn.")
		}
		does := "open its agent to answer"
		if a.Because == model.BecauseApproval {
			does = "open its agent to approve it"
		}
		parts = append(parts, cardWords(st.strongBold, what, w, 90, 1))
		if t.Stands != what {
			parts = append(parts, cardWords(st.text, t.Stands, w, 50, 0))
		}
		parts = append(parts, blankPart(), m.keyPart(keys.OpenChiefItem, does, 60))
	}
	parts = append(parts, blankPart(), m.barPart(t, w, 40), m.askedPart(c, w))
	return append(parts, m.footPart(m.taskWhere(t), "waiting "+m.ago(since), w))
}

// proposalParts is one of the chief's proposals: what it would do, why, and the keys
// that answer it.
func (m Model) proposalParts(p model.Proposal, w int) []cardPart {
	if p.Kind.OfNoAgent() {
		return m.ownParts(p, w)
	}
	st := m.pal.styles()
	what, now := p.Does, ""
	if f := p.Field; f != nil {
		what = model.FieldLabel(f.Name) + " → “" + valueWords(f.To) + "”"
		if v := valueWords(f.Now); v != "" {
			now = "now “" + v + "”"
		}
	}
	return []cardPart{cardWords(st.strongBold, what, w, 90, 1), cardWords(st.subtle, now, w, 40, 0), cardWords(st.text, p.Why, w, 50, 0), blankPart(),
		m.keyPart(keys.AcceptProposal, "accept", 60), m.keyPart(keys.DeclineProposal, "decline", 60), m.keyPart(keys.OpenChiefItem, "open its agent", 30),
		m.footPart("", "made "+m.ago(p.MadeAt)+" ago", w)}
}

// workParts is a task in the list: how it goes, step by step; or, ended, what came of
// it, what was checked, and what wasn't.
func (m Model) workParts(c chiefCard, w int) []cardPart {
	st, t := m.pal.styles(), *c.task
	d := m.cardTaskDisplay(t)
	state := m.statusStyle(d.Token).Render(d.Glyph + " " + d.Label)
	title := cardPart{lines: []string{spread(st.strongBold.Render(ansi.Truncate(t.Title, max(w-lipgloss.Width(state)-2, 1), "…")), state, w)}, keep: 100, least: 1}
	if t.Phase == model.TaskEnded {
		return []cardPart{title, cardWords(st.text, endWords(t), w, 90, 1), blankPart(),
			labelled(st, "Checked: ", t.Checked, w, 50), labelled(st, "Not checked: ", t.Unchecked, w, 60),
			m.askedPart(c, w), m.footPart(m.taskWhere(t), m.ago(t.EndedAt)+" ago", w)}
	}
	now := m.taskNow(t)
	parts := []cardPart{title}
	if a, ok := m.deck.said[t.ID]; ok {
		hears := "The chief has it."
		if m.chief.News != nil && m.chief.News.Answers > 0 {
			hears = "The chief hears it next."
		}
		parts = append(parts, cardWords(st.strong, "You answered “"+a.text+"”. "+hears, w, 95, 1))
	}
	parts = append(parts, cardWords(st.text, now, w, 90, 1), m.barPart(t, w, 70), m.stepsPart(t, w))
	if len(t.Steps) == 0 {
		parts = append(parts, labelled(st, "Next: ", t.NextStep, w, 40))
	}
	wrote := ""
	if !t.WroteAt.IsZero() {
		wrote = "updated " + m.ago(t.WroteAt) + " ago"
	}
	return append(parts, m.askedPart(c, w), m.footPart(m.taskWhere(t), wrote, w))
}

func labelled(st *paletteStyles, label, s string, w, keep int) cardPart {
	if s == "" {
		return cardPart{}
	}
	return cardWords(st.subtle, label+s, w, keep, 0)
}

// taskWhere is t's folder, how long it has gone on, and the sub-agents it has.
func (m Model) taskWhere(t model.Task) string {
	parts := []string{lastOf(t.Folder)}
	if !t.StartedAt.IsZero() && t.Phase != model.TaskEnded {
		parts = append(parts, m.ago(t.StartedAt))
	}
	if t.Agent != nil {
		if n, _ := subagentsOf(*t.Agent); n > 0 {
			parts = append(parts, countOf(n, "sub-agent"))
		}
	}
	return strings.Join(nonEmpty(parts...), " · ")
}

// lastOf is the last name in a path.
func lastOf(path string) string {
	path = strings.TrimRight(path, "/")
	return path[strings.LastIndexByte(path, '/')+1:]
}

// progress is how many of t's steps are done, on a bar w wide with its count, "" for
// a task with none.
func (m Model) progress(t model.Task, w int) string {
	n := len(t.Steps)
	if n == 0 {
		return ""
	}
	st, done := m.pal.styles(), t.StepsDone()
	count := fmt.Sprintf("%d of %d", done, n)
	room := max(w-lipgloss.Width(count)-1, 0)
	full := room * done / n
	return st.run.Render(strings.Repeat("━", full)) + st.outline.Render(strings.Repeat("━", room-full)) + " " + st.subtle.Render(count)
}

func (m Model) barPart(t model.Task, w, keep int) cardPart {
	if len(t.Steps) == 0 {
		return cardPart{}
	}
	return cardPart{lines: []string{m.progress(t, w)}, keep: keep}
}

// stepsPart is t's steps, one a line: those around the one it is at, where they don't
// all fit.
func (m Model) stepsPart(t model.Task, w int) cardPart {
	st := m.pal.styles()
	lines, at := make([]string, len(t.Steps)), 0
	for i, s := range t.Steps {
		mark, style := st.faint.Render("○"), st.subtle
		switch s.State {
		case model.StepDone:
			mark, at = st.run.Render("✓"), min(i+1, len(t.Steps)-1)
		case model.StepDoing:
			mark, style, at = fg(m.pal.waiting).Render("●"), st.strongBold, i
		case model.StepTodo:
		}
		lines[i] = mark + " " + style.Render(ansi.Truncate(s.Text, max(w-2, 1), "…"))
	}
	return cardPart{lines: lines, keep: 45, cut: func(n int) []string {
		start := max(min(at-n/2, len(lines)-n), 0)
		return lines[start : start+n]
	}}
}

// ── Drawing the view ────────────────────────────────────────────────────

// cardHit is what a click on a row of the view meets: a card of the list, by its row,
// the card shown, or one of the answers on it.
type cardHit struct {
	row    int // -1 for none
	card   bool
	choice int
}

// cardsBody is the chief's view, w×h.
func (m Model) cardsBody(w, h int) string {
	lines, _ := m.cardsLines(w, h)
	return strings.Join(lines, "\n")
}

// cardSpace is what a card has: how wide its words are, and how many lines of them it
// has at least and at most.
type cardSpace struct{ inner, least, room int }

// cardRoom is the space of the card over cards' list, in a body w×h.
func (m Model) cardRoom(cards []chiefCard, w, h int) cardSpace {
	cw := min(w, cardWide)
	s, over := cardSpace{inner: cw - cardEdges}, 3
	if h >= tallCards {
		s.least = cardTall
		over++
	}
	if h < bareCards {
		s.inner, over = cw-2, 0
	}
	s.room = max(h-over-m.listLeast(cards, h), 1)
	return s
}

// cardsLines is the view's rows, h of them, and what is on each.
func (m Model) cardsLines(w, h int) ([]string, []cardHit) {
	st, cw := m.pal.styles(), min(w, cardWide)
	indent := spaces((w - cw) / 2)
	var (
		lines []string
		hits  []cardHit
	)
	add := func(l string, hit cardHit) {
		if l != "" {
			l = indent + l
		}
		lines, hits = append(lines, fit(l, w)), append(hits, hit)
	}
	none := cardHit{row: -1}
	cards := m.cards()
	card, ok := m.cardSelected()
	if !ok {
		for _, l := range append([]string{""}, m.nothingAsked(cw-2)...) {
			add(" "+l, none)
		}
	} else {
		r := m.cardRoom(cards, w, h)
		if h >= tallCards {
			add("", none)
		}
		if h >= bareCards {
			add(m.cardsHead(cards, card, cw), none)
		}
		body, picks := fitCard(m.cardParts(card, r.inner), min(r.least, r.room), r.room)
		if h >= bareCards {
			lead := m.cardEdge(card)
			body = strings.Split(framed(m.cardTitle(card), body, cw, lead), "\n")
			picks = append(append([]int{0}, picks...), 0)
		}
		for i, l := range body {
			if h < bareCards {
				l = " " + l
			}
			add(l, cardHit{row: -1, card: true, choice: picks[i]})
		}
	}
	foot := m.footLines(cw - 2)
	if h-len(lines)-len(foot)-1 < leastTree {
		foot = nil
	}
	listed := h - len(lines)
	if len(foot) > 0 {
		listed -= len(foot) + 1
	}
	rows, at := m.listLines(cards)
	start, end := listWindow(len(rows), listed, at)
	for i, r := range rows[start:end] {
		above, below := cardsIn(rows[:start+1]), cardsIn(rows[end-1:])
		switch {
		case i == 0 && start > 0 && above > 0:
			add(m.moreCards("▲", above, cw), none)
		case i > 0 && i == end-start-1 && end < len(rows):
			add(m.moreCards("▼", below, cw), none)
		case r.card < 0:
			add(st.strongBold.Render(r.words), none)
		default:
			add(m.listRow(cards[r.card], cw, r.card == m.chiefRow), cardHit{row: r.card})
		}
	}
	if len(foot) > 0 {
		add("", none)
		for _, l := range foot {
			add("  "+l, none)
		}
	}
	for len(lines) < h {
		add("", none)
	}
	return lines[:h], hits[:h]
}

// framed is lines in a border of color edge's style, w wide, title on it.
func framed(title string, lines []string, w int, edge lipgloss.Style) string {
	inner := w - 2
	if title != "" {
		title = " " + ansi.Truncate(title, max(inner-3, 0), "…") + " "
	}
	side := edge.Render("│")
	out := []string{edge.Render("╭─") + title + edge.Render(strings.Repeat("─", max(inner-1-lipgloss.Width(title), 0))+"╮")}
	for _, l := range lines {
		out = append(out, side+" "+fit(l, inner-2)+" "+side)
	}
	return strings.Join(append(out, edge.Render("╰"+strings.Repeat("─", inner)+"╯")), "\n")
}

// cardEdge is the style of c's border: that of what needs you, or of the selection.
func (m Model) cardEdge(c chiefCard) lipgloss.Style {
	if c.group == forYou {
		return fg(m.pal.needs)
	}
	return m.pal.styles().accent
}

// cardsHead is the line over the card: the part it is in, and, for you, which of them
// it is; else how many wait for you, and the way back to them.
func (m Model) cardsHead(cards []chiefCard, c chiefCard, w int) string {
	st := m.pal.styles()
	yours := 0
	for _, o := range cards {
		if o.group == forYou {
			yours++
		}
	}
	right := ""
	switch {
	case c.group != forYou && yours > 0:
		right = fg(m.pal.needs).Bold(true).Render(fmt.Sprintf("◆ %d for you", yours)) + "  " + st.subtle.Render("esc goes back")
	case c.group == forYou && yours > 1:
		at := m.chiefRow
		right = st.subtle.Render(fmt.Sprintf("%d of %d", min(at+1, yours), yours))
		if yours <= 8 {
			dots := make([]string, yours)
			for i := range dots {
				dots[i] = st.faint.Render("○")
				if i == at {
					dots[i] = fg(m.pal.needs).Render("●")
				}
			}
			right += "  " + strings.Join(dots, " ")
		}
	}
	return spread(" "+st.strongBold.Render(c.group.words()), right+" ", w)
}

// leastTree is the fewest rows the list keeps before the view's foot goes.
const leastTree = 4

// listLeast is how many rows of a view h tall the card leaves the list.
func (m Model) listLeast(cards []chiefCard, h int) int {
	rows, _ := m.listLines(cards)
	switch {
	case h >= tallCards:
		return min(len(rows), 8)
	case h >= 16:
		return min(len(rows), 5)
	case h >= bareCards+3:
		return min(len(rows), 1)
	}
	return 0
}

// listLine is a row of the list: a card, by its row, or, with -1, a heading or a blank.
type listLine struct {
	card  int
	words string
}

// listLines is the list's rows, and the one selected, the first while a card for you is.
func (m Model) listLines(cards []chiefCard) (rows []listLine, at int) {
	group := forYou
	for i, c := range cards {
		if c.group == forYou {
			continue
		}
		if c.group != group {
			group = c.group
			rows = append(rows, listLine{card: -1}, listLine{card: -1, words: " " + group.words()})
		}
		if i == m.chiefRow {
			at = len(rows)
		}
		rows = append(rows, listLine{card: i})
	}
	return rows, at
}

// listWindow is the rows [start, end) of n that room shows around row at; where they
// don't all fit the first or last of them stands for those left out.
func listWindow(n, room, at int) (start, end int) {
	if room <= 0 {
		return 0, 0
	}
	if n <= room {
		return 0, n
	}
	start = max(min(at-room+2, n-room), 0)
	return start, start + room
}

// listPage is how far a page goes in the list.
func (m Model) listPage() int {
	_, h := m.bodySize()
	shown := 0
	_, hits := m.cardsLines(m.bodyWidth(), h)
	for _, hit := range hits {
		if hit.row >= 0 {
			shown++
		}
	}
	return max(shown-1, 1)
}

func (m Model) bodyWidth() int {
	w, _ := m.bodySize()
	return w
}

// cardsIn is how many of rows are cards.
func cardsIn(rows []listLine) int {
	n := 0
	for _, r := range rows {
		if r.card >= 0 {
			n++
		}
	}
	return n
}

// moreCards says that n cards more are left out in a direction.
func (m Model) moreCards(arrow string, n, w int) string {
	return lipgloss.PlaceHorizontal(w, lipgloss.Center, m.pal.styles().faint.Render(fmt.Sprintf("%s %d more", arrow, n)))
}

// listRow is c on a line of the list, w wide: its state, its title, and how far it is
// and for how long; or, ended, what came of it.
func (m Model) listRow(c chiefCard, w int, selected bool) string {
	st, t := m.pal.styles(), *c.task
	d := m.cardTaskDisplay(t)
	state, cells := d.Glyph+" "+d.Label, 13
	if w < leastBar || c.group == finished {
		state, cells = d.Glyph, 2
	}
	name := st.text
	switch {
	case selected:
		name = st.strongBold
	case c.group == finished:
		name = st.subtle
	}
	right := st.subtle.Render(fitRight(m.ago(taskSince(t)), 5))
	if w >= leastBar {
		if bar := m.progress(t, stepBar+7); bar != "" && c.group == theWork {
			right = bar + " " + right
		}
	} else if len(t.Steps) > 0 && c.group == theWork {
		right = st.subtle.Render(fmt.Sprintf("%d of %d", t.StepsDone(), len(t.Steps)))
	}
	room := max(w-3-cells-lipgloss.Width(right)-2, 1)
	text := name.Render(ansi.Truncate(t.Title, room, "…"))
	words := endWords(t)
	if c.group == finished && t.Ended != model.TaskDone {
		words = strings.Join(nonEmpty(d.Label, words), ": ")
	}
	if c.group == finished && words != "" {
		if left := room - lipgloss.Width(text) - 2; left >= 12 {
			text += "  " + st.faint.Render(ansi.Truncate(oneParagraph(words), left, "…"))
		}
	}
	line := fit(m.statusStyle(d.Token).Render(state), cells) + spread(text, right, max(w-3-cells, 1))
	if selected {
		return st.accent.Render("▌") + withBgSeq(" "+line+" ", w-1, m.pal.bgSeq(m.pal.selected))
	}
	return "  " + line
}

// cardsKeys are the status bar's keys: those of the card shown, the desk's, then back.
func (m Model) cardsKeys() []string {
	if r := m.deck.reply; r != nil {
		sends := "send it to the chief"
		if r.card.proposal != nil {
			sends = "keep it so"
		}
		return []string{"⏎", sends, keys.Esc, "cancel"}
	}
	var pairs []string
	c, ok := m.cardSelected()
	if ok && c.line != nil {
		if n := len(c.line.Choices); n > 0 {
			pairs = append(pairs, "1-"+strconv.Itoa(n), "answer")
		}
		pairs = append(pairs, m.keys.pair(keys.AnswerChief, "your own words")...)
	}
	switch {
	case !ok:
	case c.proposal != nil && c.proposal.Kind.OfNoAgent():
		pairs = m.ownKeys(*c.proposal)
	case c.proposal != nil:
		pairs = slices.Concat(m.keys.pair(keys.AcceptProposal, "accept"), m.keys.pair(keys.DeclineProposal, "decline"), m.keys.pair(keys.OpenChiefItem, "its agent →"))
	case c.task != nil:
		pairs = append(pairs, m.taskKeys(*c.task)...)
	}
	back := viewBoard + " ←"
	if cards := m.cards(); ok && c.group != forYou && cards[0].group == forYou {
		back = "for you ←"
	}
	pairs = slices.Concat(pairs, m.deskKeys(true), []string{keys.Esc, back})
	if m.chiefRows() > 1 {
		pairs = append(pairs, m.keys.moves(keys.MoveDown, keys.MoveUp)...)
	}
	return pairs
}

// clickCards selects the row of the list at the body's row y, gives the answer
// there, or, on the card shown or its own row, opens its task's page, as a click on
// the board opens an agent's view; the rest as Enter does.
func (m Model) clickCards(y int) (tea.Model, tea.Cmd) {
	w, h := m.bodySize()
	_, hits := m.cardsLines(w, h)
	if y < 0 || y >= len(hits) || m.deck.reply != nil {
		return m, nil
	}
	c, ok := m.cardSelected()
	switch hit := hits[y]; {
	case hit.choice > 0:
		return m.answerLine(c, c.line.Choices[hit.choice-1])
	case ok && (hit.card || hit.row == m.chiefRow):
		if t, has := m.taskHere(); has {
			return m.openTask(t)
		}
		return m.openCard()
	case hit.row >= 0:
		m.chiefRow, m.proposals.moved, m.deck.moved = hit.row, "", 0
	}
	return m, nil
}
