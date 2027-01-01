package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The chief's proposals on screen: each agent's Overview shows its own in
// full, the chief's view lists them all first, and the app bar's top right
// counts them on every screen. y accepts one, doing what it shows as you
// (a status asking what its action's key would ask), and x declines it;
// either first points out one a refresh just put under it in place of
// another. Nothing shows where nothing waits: the open ones are read only while the
// chief counts any, so a view opened shows them at once. A daemon that
// serves no proposals counts none, and neither key does anything.

// proposalsRead is how many open proposals the board reads: every one, as
// the daemon keeps 50 open at most.
const proposalsRead = 50

// proposalsView is the open proposals as last read, newest first, and why
// they couldn't be read; moved is the one y and x answer where a refresh
// put it in place of another (guardAnswer); pressed is the last they
// answered, and answered that once the daemon took the answer.
type proposalsView struct {
	list              []model.Proposal
	err               string
	moved             string
	pressed, answered answerMark
}

// answerMark is a proposal y or x answered and the one that was next to it
// as they did: the one to move up in its place.
type answerMark struct{ id, next string }

type proposalsMsg struct {
	proposals model.Proposals
	err       error
}

// readsProposals reports whether a fetch reads the open proposals: the
// chief counts some.
func readsProposals(c *model.Chief) bool { return c != nil && c.ProposalsOpen() > 0 }

// fetchProposals reads the open proposals.
func fetchProposals(ctx context.Context, api API) *proposalsMsg {
	p, err := api.Proposals(ctx, model.ProposalsQuery{State: model.ProposalsOpen, Limit: proposalsRead})
	return &proposalsMsg{proposals: p, err: err}
}

// takeProposals takes in a fetch: none when the chief counts none, those
// read, or why they couldn't be. A daemon that serves none (404) has none.
// On an agent's Overview, y and x answer nothing a refresh put under them unseen
// (guardAnswer); keepingCard sees to that in the chief's view.
func (m *Model) takeProposals(msg *proposalsMsg) {
	was, _, _ := m.answering()
	switch {
	case m.chief.ProposalsOpen() == 0:
		m.proposals.list, m.proposals.err = nil, ""
	case msg == nil:
		// Not read this time: keep what was.
	case msg.err != nil:
		if notServed(msg.err) {
			m.proposals.list, m.proposals.err = nil, ""
		} else {
			m.proposals.err = cleanErr(msg.err)
		}
	default:
		m.proposals.list, m.proposals.err = cleanProposals(msg.proposals.Proposals), ""
	}
	if m.open.id != "" {
		m.guardAnswer(was)
	}
}

// sameChange reports whether p and q change the same thing, as one that
// supersedes the other does: an agent's field, its status, or the chief's
// instructions. Lessons stand side by side.
func sameChange(p, q model.Proposal) bool {
	return p.Kind != model.ProposalLesson && p.Agent == q.Agent && p.Kind == q.Kind && p.Target == q.Target
}

// answering is the proposal y and x answer where you are, and the one next
// to it, which takes its place once it's answered: the open agent's first
// and second on its Overview, or the chief view's selection and the one
// below it.
func (m Model) answering() (p, next model.Proposal, ok bool) {
	list, i := m.answerable()
	if i >= len(list) {
		return model.Proposal{}, model.Proposal{}, false
	}
	if i+1 < len(list) {
		next = list[i+1]
	}
	return list[i], next, true
}

// answerable is the proposals in the order y and x go down them where you
// are, from the one they answer: the open agent's on its Overview, oldest
// first, from its first; the chief view's from its selection; else none.
func (m Model) answerable() ([]model.Proposal, int) {
	switch {
	case m.open.id != "":
		if m.agentKeyView() == model.KeyViewAgent {
			return m.proposalsOf(m.open.id), 0
		}
	case m.onCards():
		if p, ok := m.proposalSelected(); ok {
			if i := slices.IndexFunc(m.proposals.list, func(q model.Proposal) bool { return q.ID == p.ID }); i >= 0 {
				return m.proposals.list, i
			} // it left while you type in its box
		}
	}
	return nil, 0
}

// guardAnswer marks the proposal y and x now answer where a refresh put it
// in place of was, so that their next press says so rather than answering
// one you haven't read. Only the one next to a proposal you answered, as
// you answered it, moves up unmarked: going down the list takes a key a
// proposal.
func (m *Model) guardAnswer(was model.Proposal) {
	now, _, ok := m.answering()
	if !ok || was.ID == "" || now.ID == was.ID || m.proposals.answered == (answerMark{id: was.ID, next: now.ID}) {
		return
	}
	m.proposals.moved = now.ID
}

// proposalMoved points out, once, that a refresh put p under you.
func (m *Model) proposalMoved(p model.Proposal) bool {
	if p.ID != m.proposals.moved {
		return false
	}
	m.proposals.moved = ""
	m.addToast(toastInfo, "the proposal here just changed: read it, then answer")
	return true
}

// answer is y (accept) or x on the proposal where you are (answering). One a
// refresh just put there is pointed out instead, once.
func (m Model) answer(accept bool) (tea.Model, tea.Cmd) {
	p, next, ok := m.answering()
	switch {
	case !ok:
		return m, nil
	case m.proposalMoved(p):
		return m, nil
	case accept && m.onCards() && m.changeUnread(p):
		m.addToast(toastInfo, "there is more of it than fits here: "+m.keys.says(keys.OpenChiefItem, "reads on"))
		return m, nil
	}
	m.proposals.pressed = answerMark{id: p.ID, next: next.ID}
	return m.answerProposal(p, accept)
}

// cleanProposals cleans every daemon-supplied string in ps.
func cleanProposals(ps []model.Proposal) []model.Proposal {
	out := make([]model.Proposal, len(ps))
	for i, p := range ps {
		p.ID, p.Agent, p.Title, p.Target, p.Does, p.Why, p.Detail = clean(p.ID), clean(p.Agent), clean(p.Title), clean(p.Target),
			clean(p.Does), clean(p.Why), clean(p.Detail)
		if f := p.Field; f != nil {
			c := model.FieldChange{Name: clean(f.Name), To: cleanValue(f.To), Now: cleanValue(f.Now), NowBy: f.NowBy}
			p.Field = &c
		}
		if s := p.Status; s != nil {
			c := *s
			c.Action, c.Note = clean(c.Action), clean(c.Note)
			p.Status = &c
		}
		if l := p.Lesson; l != nil {
			p.Lesson = &model.Lesson{Text: clean(l.Text), Folder: clean(l.Folder), Task: clean(l.Task), Yours: l.Yours}
		}
		if c := p.Instructions; c != nil {
			p.Instructions = &model.InstructionsChange{Out: cleanText(c.Out), In: cleanText(c.In)}
		}
		if d := p.Library; d != nil {
			p.Library = &model.LibraryDraft{Kind: clean(d.Kind), Name: clean(d.Name), Text: strings.TrimSpace(cleanText(d.Text))}
		}
		evidence := make([]model.Evidence, len(p.Evidence))
		for j, e := range p.Evidence {
			evidence[j] = model.Evidence{Seq: e.Seq, Words: clean(e.Words)}
		}
		p.Evidence = evidence
		out[i] = p
	}
	return out
}

func cleanValue(v model.FieldValue) model.FieldValue {
	return model.FieldValue{Text: clean(v.Text), Items: cleanAll(v.Items)}
}

// cleanAll cleans each of ss.
func cleanAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = clean(s)
	}
	return out
}

// proposalsOf is agent id's open proposals, oldest first: y and x answer
// the first, which a new one never takes the place of.
func (m Model) proposalsOf(id string) []model.Proposal {
	var out []model.Proposal
	for _, p := range slices.Backward(m.proposals.list) {
		if p.Agent == id {
			out = append(out, p)
		}
	}
	return out
}

// proposalsBadge is the app bar's count of open proposals ("◇ 3 proposals",
// short "◇ 3"), while any are open and the board's data can be trusted;
// else "".
func (m Model) proposalsBadge(short bool) string {
	n := m.chief.ProposalsOpen()
	switch {
	case n == 0 || !m.haveData || m.stale:
		return ""
	case short:
		return "◇ " + strconv.Itoa(n)
	}
	return "◇ " + countOf(n, "proposal")
}

// proposalLines is the Overview's PROPOSALS for agent a, w cells wide:
// each open one in full, oldest first, the first ending with its keys; or
// that they can't be read. None while there are none.
func (m Model) proposalLines(a model.Agent, w int) []string {
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	mine := m.proposalsOf(a.ID)
	switch {
	case len(mine) == 0 && m.proposals.err == "":
		return nil
	case len(mine) == 0:
		return []string{faint.Render(ansi.Truncate("the chief's proposals can't be read: "+m.proposals.err, w, "…"))}
	}
	var lines []string
	for i, p := range mine {
		if i > 0 && m.narrowAgent() {
			lines = append(lines, "") // where no labels beside them tell them apart
		}
		lines = append(lines, m.proposalBlock(p, a.Harness, w, i == 0)...)
	}
	return lines
}

// proposalBlock is one proposal, on an agent of harness, in full, w cells wide: what it would do
// beside its label (a field's value now, then the one proposed, each
// whole), then the chief's why and its events, faint, and when it was
// made, with the keys that answer it on the first.
func (m Model) proposalBlock(p model.Proposal, harness string, w int, first bool) []string {
	text := lipgloss.NewStyle().Foreground(m.pal.text)
	faint := lipgloss.NewStyle().Foreground(m.pal.faint)
	indent := cardLabelWidth
	if m.narrowAgent() {
		indent = 0 // the label over it
	}
	room := max(w-indent, 1)
	label, what := "status", wrapped(text, p.Does, room)
	if f := p.Field; f != nil {
		label = model.FieldLabel(f.Name)
		now := "nothing yet"
		if v := valueWords(f.Now); v != "" {
			now = strings.TrimSpace(whose(f.NowBy, harness) + " “" + v + "”")
		}
		what = append(wrapped(text, now, room), wrapped(text, "→ “"+valueWords(f.To)+"”", room)...)
	}
	body := slices.Concat(what, wrapped(faint, p.Why, room))
	for _, e := range p.Evidence {
		body = append(body, wrapped(faint, "· "+e.Words, room)...)
	}
	made := faint.Render("made " + model.FormatSince(m.now.Sub(p.MadeAt)) + " ago")
	if first {
		if hint := m.answerHints(); hint != "" {
			made += faint.Render(" · ") + hint
		}
	}
	body = append(body, made)
	if indent == 0 {
		return append([]string{faint.Render(label)}, body...)
	}
	pad := strings.Repeat(" ", indent)
	lines := make([]string, len(body))
	for i, l := range body {
		lines[i] = pad + l
	}
	lines[0] = faint.Render(fit(label, cardLabelWidth)) + body[0]
	return lines
}

// answerHints is the keys that answer a proposal: "y accept · x decline",
// as bound.
func (m Model) answerHints() string {
	var hints []string
	for _, b := range []struct{ name, does string }{{keys.AcceptProposal, "accept"}, {keys.DeclineProposal, "decline"}} {
		if k := m.keys.cap(b.name); k != "" {
			hints = append(hints, k+" "+b.does)
		}
	}
	return lipgloss.NewStyle().Foreground(m.pal.subtle).Render(strings.Join(hints, " · "))
}

// whose names a field's writer as its value's owner: yours, the chief's, the
// agent's, or, for a title an agent of harness gave itself, its harness's (Claude's).
func whose(a model.Author, harness string) string {
	switch a {
	case model.AuthorYou:
		return "yours"
	case model.AuthorChief:
		return "the chief's"
	case model.AuthorAgent:
		return "the agent's"
	case model.AuthorClaude:
		return model.HarnessWordsOf(harness).Word + "'s"
	}
	return ""
}

// valueWords is a field's value in a line: its text, or its items joined.
func valueWords(v model.FieldValue) string {
	if len(v.Items) > 0 {
		return strings.Join(v.Items, "; ")
	}
	return v.Text
}

// The answers.

// proposalAnsweredMsg is the daemon's answer to y (accepted) or x on p.
type proposalAnsweredMsg struct {
	p        model.Proposal
	accepted bool
	process  model.ProcessChoice
	answer   model.ProposalAnswer
	err      error
}

// answerProposal answers p: x declines it at once; y accepts a field at
// once, and a status after its action's own question, where it asks one.
func (m Model) answerProposal(p model.Proposal, accept bool) (tea.Model, tea.Cmd) {
	if !accept {
		return m, m.declineCmd(p)
	}
	if p.Status == nil {
		return m, m.acceptCmd(p, model.AcceptRequest{})
	}
	i := slices.IndexFunc(m.actions, func(a model.Action) bool { return a.Name == p.Status.Action })
	if i < 0 {
		return m, m.acceptCmd(p, model.AcceptRequest{})
	}
	a, ok := m.agentNow(p.Agent)
	if !ok {
		a = model.Agent{ID: p.Agent, Title: p.Title}
	}
	f := confirming(m.actions[i], a)
	f.req, f.proposal = p.Status.Request(), &p
	if !f.advance(m.now) {
		return m, m.acceptCmd(p, model.AcceptRequest{})
	}
	m.form = f
	return m, nil
}

// acceptCmd accepts p as req says: what becomes of a hosted agent's Claude, or a
// lesson in your own words.
func (m Model) acceptCmd(p model.Proposal, req model.AcceptRequest) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		a, err := api.AcceptProposal(ctx, p.ID, req)
		return proposalAnsweredMsg{p: p, accepted: true, process: req.Process, answer: a, err: err}
	}
}

// declineCmd declines p.
func (m Model) declineCmd(p model.Proposal) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		a, err := api.DeclineProposal(ctx, p.ID)
		return proposalAnsweredMsg{p: p, answer: a, err: err}
	}
}

// onProposalAnswered toasts what an answer did, in the daemon's words where
// it was refused; a working Claude the board hadn't seen asks whether to end
// it, as the action's key now would. The fetch brings the list up to date.
func (m Model) onProposalAnswered(msg proposalAnsweredMsg) (tea.Model, tea.Cmd) {
	if apiErr, ok := errors.AsType[*client.APIError](msg.err); ok {
		switch apiErr.Problem.Type {
		case model.ProblemWorking:
			if a, found := m.agentNow(msg.p.Agent); found && !m.overlaid() && msg.p.Status != nil {
				if i := slices.IndexFunc(m.actions, func(x model.Action) bool { return x.Name == msg.p.Status.Action }); i >= 0 {
					p := msg.p
					m.form = &form{action: m.actions[i], agent: a, req: p.Status.Request(), busy: clean(apiErr.Problem.Detail), proposal: &p}
					return m, m.requestFetch()
				}
			}
		case model.ProblemProposalEnded, model.ProblemProposalStale:
			m.addToast(toastInfo, "the chief's proposal moved on: "+textutil.Clean(apiErr.Problem.Detail, 300))
			return m, m.requestFetch()
		}
	}
	if msg.err != nil {
		m.addToast(toastErr, "couldn't answer the chief's proposal: "+cleanErr(msg.err))
		return m, m.requestFetch()
	}
	if msg.p.ID == m.proposals.pressed.id {
		m.proposals.answered = m.proposals.pressed
	}
	if r := m.deck.reply; r != nil && r.card.proposal != nil && r.card.proposal.ID == msg.p.ID {
		m.deck.reply = nil
	}
	switch {
	case msg.p.Kind.OfNoAgent():
		m.addToast(toastOK, ownAnswered(msg))
	case !msg.accepted:
		m.addToast(toastOK, "declined")
	case msg.p.Field != nil:
		m.addToast(toastOK, "accepted: "+fieldWords(msg.p.Field.Name)+" is now “"+valueWords(msg.p.Field.To)+"”")
	default:
		m.addToast(toastOK, "accepted: “"+msg.p.Title+"” → "+statusDone(msg))
	}
	cmds := []tea.Cmd{m.requestFetch()}
	if res := msg.answer.Action; res != nil && res.Ending != "" {
		cmds = append(cmds, m.watchExit(msg.p.Agent, res.Ending))
	}
	return m, tea.Batch(cmds...)
}

// statusDone is what an accepted status did, as a toast says it.
func statusDone(msg proposalAnsweredMsg) string {
	res := msg.answer.Action
	if res == nil {
		return msg.p.Does
	}
	a := cleanAgent(res.Agent)
	switch {
	case res.Ending != "":
		return shown(a) + "; attn is ending its " + model.HarnessWord(a.Harness)
	case msg.process == model.ProcessKeep:
		return shown(a) + "; its " + model.HarnessWord(a.Harness) + " runs on"
	}
	return shown(a)
}

// fieldWords names a card's field as a toast's subject.
func fieldWords(name string) string {
	switch name {
	case model.FieldTitle, model.FieldGoal, model.FieldNextStep, model.FieldDecisions:
		return "the " + model.FieldLabel(name)
	case model.FieldNeeds:
		return "what it needs from you"
	}
	return model.FieldLabel(name)
}
