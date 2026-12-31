package tui

import (
	"context"
	"errors"
	"net/http"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

const (
	// processEvery is how often the view reads the open agent's process use;
	// the daemon measures CPU between two reads.
	processEvery = 2 * time.Second
	// factsEvery is how often a live agent's Overview rereads its facts so the
	// counts move as it works.
	factsEvery = 5 * time.Second
	// cardRetry is the wait before rereading a card whose first read failed;
	// after firstTries failures the agent is marked read anyway.
	cardRetry  = 2 * time.Second
	firstTries = 3
)

// agentView is an agent open full screen, k9s-style: one level in from the
// board, Esc back out. Its id is empty on the board.
type agentView struct {
	id string
	// column is the board's column it was in as it opened, or -1.
	column int
	// gen identifies this opening: replies to an earlier opening of the same
	// agent are dropped, so reads don't pile up as you step away and back.
	gen int
	// detail is the agent as last fetched (have); err is why the last fetch
	// failed, until one works.
	detail model.AgentDetail
	have   bool
	err    string
	// process is the last process-use read; processErr is why the last read
	// failed; gone means the daemon found no live process. polling means a
	// read is in flight or due.
	process    *model.Process
	processErr string
	gone       bool
	polling    bool
	// card and facts are the last reads of the agent's card and of its
	// conversation since you last looked; cardErr and factsErr say why a read
	// failed. seen and seenAt are the card version and time of your previous
	// look, captured as the view opens, before marking it read moves the
	// daemon's copy; changes and facts are judged against them while the view
	// stays open. based means they are known: until a first card read works,
	// every read is a first.
	card     *model.Card
	cardErr  string
	facts    *model.Facts
	factsErr string
	seen     int64
	seenAt   time.Time
	based    bool
	// mark is the agent to mark read (or whose look to note, if already read)
	// once the first card read is in, or when the view closes first; nil once
	// done. firstFails counts failed first reads. factsDue means a facts
	// reread is scheduled.
	mark       *model.Agent
	firstFails int
	factsDue   bool
	// scroll is the Overview's first visible line.
	scroll int
	// desk: it is what the desk's page read of the chief's desk (deskview.go), which
	// ~ opens and which has no tabs.
	desk bool
	// tab is the tab shown; the other tabs' views load when first shown.
	// drill is a conversation or piece of work opened one level further in.
	tab           agentTab
	transcript    transcriptView
	conversations conversationsView
	events        eventsView
	work          workView
	drill         transcriptView
}

// drilled reports whether a conversation or piece of work is drilled into.
func (v agentView) drilled() bool { return v.drill.agent != "" }

type (
	agentMsg struct {
		id     string
		detail model.AgentDetail
		err    error
	}
	// processMsg is a read of agent id's process use, for opening gen.
	processMsg struct {
		id  string
		gen int
		p   model.Process
		err error
	}
	processDueMsg struct {
		id  string
		gen int
	}
	// seenMsg is the result of marking an agent read.
	seenMsg struct {
		agent model.Agent
		err   error
	}
	// cardMsg is a read of agent id's card, facts, or both (cardAsked,
	// factsAsked). first marks a read made before one worked, which supplies
	// the previous look.
	cardMsg struct {
		id         string
		gen        int
		card       model.Card
		cardErr    error
		facts      model.Facts
		factsErr   error
		first      bool
		cardAsked  bool
		factsAsked bool
	}
	cardDueMsg struct {
		id  string
		gen int
	}
	factsDueMsg struct {
		id  string
		gen int
	}
)

// cardAsk is a request for an open agent's card (changes judged since
// version seen) and facts (since seenAt). Before a first read works (based
// false), the daemon's own last-seen marks are used instead.
type cardAsk struct {
	id          string
	gen         int
	seen        int64
	seenAt      time.Time
	based       bool
	card, facts bool
}

func (v agentView) cardAsk(card, facts bool) cardAsk {
	return cardAsk{id: v.id, gen: v.gen, seen: v.seen, seenAt: v.seenAt, based: v.based, card: card, facts: facts}
}

// fetch reads the card, then the facts since the previous look. A first
// read always reads the card and skips the facts if it fails, since the
// previous look is then unknown.
func (q cardAsk) fetch(ctx context.Context, api API) cardMsg {
	msg := cardMsg{id: q.id, gen: q.gen, first: !q.based}
	if q.card || !q.based {
		var since *int64
		if q.based {
			since = &q.seen
		}
		msg.cardAsked = true
		msg.card, msg.cardErr = api.Card(ctx, q.id, since)
	}
	if !q.facts || (!q.based && msg.cardErr != nil) {
		return msg
	}
	factsSince := q.seenAt
	if !q.based {
		factsSince = msg.card.SeenAt
	}
	if factsSince.IsZero() {
		// Never looked: ask from the beginning explicitly; a zero time would
		// leave it to the daemon, whose mark may have moved since.
		factsSince = time.Unix(0, 0)
	}
	msg.factsAsked = true
	msg.facts, msg.factsErr = api.Facts(ctx, q.id, factsSince)
	return msg
}

func (m Model) cardCmd(q cardAsk) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		return q.fetch(ctx, api)
	}
}

// overview reports whether the open agent's Overview shows; facts are
// read only while it does.
func (m Model) overview() bool {
	return m.open.id != "" && m.open.tab == tabOverview && !m.open.drilled()
}

// factsCmd rereads the open agent's facts, or returns nil while the
// previous look is still unknown.
func (m Model) factsCmd() tea.Cmd {
	if m.open.id == "" || !m.open.based {
		return nil
	}
	return m.cardCmd(m.open.cardAsk(false, true))
}

func fetchAgent(ctx context.Context, api API, id string) agentMsg {
	d, err := api.Agent(ctx, id)
	return agentMsg{id: id, detail: d, err: err}
}

// openAgent opens a full screen on tab and marks it read, as Enter does.
// The card (and on the Overview, the facts) is read first, so changes are
// judged from before this look. The view it replaces marks its own agent
// if it hadn't yet. y and x answer its proposals as it shows them.
func (m Model) openAgent(a model.Agent, tab agentTab) (Model, tea.Cmd) {
	return m.openAgentAt(a, tab, nil, "")
}

// openAgentAt opens a as openAgent does, on tab, or, given what was said and the
// words it was found by, at that message, searched for them: on the Transcript
// tab where it is in a's current conversation, else in the conversation or
// subagent it is in, one level into Conversations.
func (m Model) openAgentAt(a model.Agent, tab agentTab, said *model.SaidLine, found string) (Model, tea.Cmd) {
	gaveWay := m.flushMark()
	column, _, onBoard := m.find(a.ID)
	if !onBoard {
		column = -1
	}
	m.open = agentView{id: a.ID, column: column, gen: m.open.gen + 1, tab: tab, transcript: m.newTranscript(a.ID, ""), mark: &a}
	m.proposals.moved = ""
	var list tea.Cmd
	switch {
	case said == nil:
	case said.Session == a.SessionID && said.Item == "":
		m.open.tab = tabTranscript
		m.openFound(&m.open.transcript, said.Record, found)
	default:
		m.open.tab, m.open.drill, m.open.conversations.selID = tabConversations, m.newTranscriptAt(a.ID, "", *said, found), said.Session
		list = m.fetchConversations()
	}
	ctx, api := m.ctx, m.api
	cmds := []tea.Cmd{gaveWay, m.tabCmd(), list, func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		return fetchAgent(ctx, api, a.ID)
	}, m.cardCmd(m.open.cardAsk(true, m.overview()))}
	if live(a) {
		m.open.polling = true
		cmds = append(cmds, m.processCmd())
	}
	return m, tea.Batch(cmds...)
}

// onCard takes in a read of the open agent's card, facts, or both. A first
// read arriving after another worked is dropped.
func (m *Model) onCard(msg cardMsg) tea.Cmd {
	if msg.id != m.open.id || msg.gen != m.open.gen || (msg.first && m.open.based) {
		return nil
	}
	var cmds []tea.Cmd
	if msg.cardAsked && msg.cardErr != nil {
		m.open.cardErr = cleanErr(msg.cardErr)
	} else if msg.cardAsked {
		c := cleanCard(msg.card)
		m.open.card, m.open.cardErr = &c, ""
	}
	if msg.first {
		cmds = append(cmds, m.firstRead(msg))
	}
	if msg.factsAsked && msg.factsErr != nil {
		m.open.factsErr = cleanErr(msg.factsErr)
	} else if msg.factsAsked {
		f := cleanFacts(msg.facts)
		m.open.facts, m.open.factsErr = &f, ""
	}
	if msg.factsAsked {
		cmds = append(cmds, m.factsLater())
	}
	return tea.Batch(cmds...)
}

// firstRead handles a first card read. On success it records the previous
// look and marks the agent read. On failure it retries after cardRetry;
// after firstTries failures the agent is marked read anyway, and changes
// are then judged from this look.
func (m *Model) firstRead(msg cardMsg) tea.Cmd {
	if msg.cardErr == nil {
		m.open.seen, m.open.seenAt, m.open.based = msg.card.Seen, msg.card.SeenAt, true
		var facts tea.Cmd
		if !msg.factsAsked && m.overview() {
			facts = m.factsCmd()
		}
		return tea.Batch(m.flushMark(), facts)
	}
	if m.open.firstFails++; m.open.firstFails >= firstTries {
		return m.flushMark()
	}
	return m.later(cardRetry, cardDueMsg{id: msg.id, gen: msg.gen})
}

// onCardDue retries the first card read, if the same opening is still
// showing and none has worked.
func (m Model) onCardDue(msg cardDueMsg) (Model, tea.Cmd) {
	if msg.id != m.open.id || msg.gen != m.open.gen || m.open.based {
		return m, nil
	}
	return m, m.cardCmd(m.open.cardAsk(true, m.overview()))
}

// factsLater schedules a facts reread while a live agent's Overview shows,
// one at a time.
func (m *Model) factsLater() tea.Cmd {
	a, ok := m.openAgentNow()
	if !ok || !live(a) || !m.overview() || m.open.factsDue {
		return nil
	}
	m.open.factsDue = true
	return m.later(factsEvery, factsDueMsg{id: m.open.id, gen: m.open.gen})
}

// onFactsDue rereads the facts if the same opening still shows a live
// agent's Overview.
func (m Model) onFactsDue(msg factsDueMsg) (Model, tea.Cmd) {
	if msg.id != m.open.id || msg.gen != m.open.gen {
		return m, nil
	}
	m.open.factsDue = false
	if a, ok := m.openAgentNow(); !ok || !live(a) || !m.overview() {
		return m, nil
	}
	return m, m.factsCmd()
}

// flushMark marks the open agent read (or notes the look) if still pending.
func (m *Model) flushMark() tea.Cmd {
	a := m.open.mark
	if a == nil {
		return nil
	}
	m.open.mark = nil
	return m.markRead(*a)
}

// wentTo notes a look at an already-read agent that Enter or o went to;
// enter.go marks unread ones itself.
func (m Model) wentTo(a model.Agent, err error) tea.Cmd {
	if err != nil || a.Unread {
		return nil
	}
	return m.markRead(a)
}

// cleanCard cleans every daemon-supplied string in c.
func cleanCard(c model.Card) model.Card {
	for _, name := range model.CardFields {
		if f := c.TextField(name); f != nil {
			f.Value = clean(f.Value)
		}
	}
	decisions := make([]string, len(c.Decisions.Value))
	for i, d := range c.Decisions.Value {
		decisions[i] = clean(d)
	}
	links := make([]model.Link, len(c.Links.Value))
	for i, l := range c.Links.Value {
		links[i] = model.Link{URL: clean(l.URL), Label: clean(l.Label)}
	}
	c.Decisions.Value, c.Links.Value = decisions, links
	return c
}

// cleanFacts cleans every daemon-supplied string in f; prompts and
// Claude's words keep their line breaks.
func cleanFacts(f model.Facts) model.Facts {
	text := func(fact *model.Fact) *model.Fact {
		if fact == nil {
			return nil
		}
		out := *fact
		out.Text, _ = textutil.Text(fact.Text, 0)
		out.End, _ = textutil.Text(fact.End, 0)
		out.From = clean(fact.From)
		return &out
	}
	items := func(fact model.Fact) model.Fact {
		cleaned := make([]string, len(fact.Items))
		for i, it := range fact.Items {
			cleaned[i] = clean(it)
		}
		fact.Items, fact.From = cleaned, clean(fact.From)
		return fact
	}
	f.First, f.Prompt, f.Words, f.Recap = text(f.First), text(f.Prompt), text(f.Words), text(f.Recap)
	f.ToolCalls, f.Files, f.Commits = items(f.ToolCalls), items(f.Files), items(f.Commits)
	if f.PRs != nil {
		prs := items(*f.PRs)
		f.PRs = &prs
	}
	return f
}

// markRead marks a read. If it is read already, the daemon just notes the
// look and the board doesn't change.
func (m Model) markRead(a model.Agent) tea.Cmd {
	ctx, api := m.ctx, m.api
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		_, err := api.Act(ctx, a.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey())
		return seenMsg{agent: a, err: err}
	}
}

func (m Model) processCmd() tea.Cmd {
	ctx, api, id, gen := m.ctx, m.api, m.open.id, m.open.gen
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
		defer cancel()
		p, err := api.Process(ctx, id)
		return processMsg{id: id, gen: gen, p: p, err: err}
	}
}

// onProcessDue rereads process use if the same opening is still showing.
func (m Model) onProcessDue(msg processDueMsg) (Model, tea.Cmd) {
	if msg.id != m.open.id || msg.gen != m.open.gen {
		return m, nil
	}
	return m, m.processCmd()
}

// closeAgent returns to the view it was opened from, selects the agent
// there, and marks it read if not yet done. The narrow board shows the column the
// agent was in as it opened, where it has moved to another since (stay).
func (m *Model) closeAgent() tea.Cmd {
	id, column, mark := m.open.id, m.open.column, m.flushMark()
	a, _ := m.openAgentNow()
	title := a.Title
	m.open = agentView{gen: m.open.gen}
	if _, s, ok := m.agentList(); ok {
		s.key = id
	}
	if m.archived.open {
		m.archived.table.key = id
		m.followArchived()
		return mark
	}
	was := model.Agent{ID: id, Title: title}
	if now, _, ok := m.find(id); ok && m.narrow() && column >= 0 && now != column {
		m.col, m.selID = column, ""
	} else {
		m.selID = id
	}
	m.follow()
	m.left = nil // of one selected before it
	m.leaves(was)
	return mark
}

// onAgent takes in a fetch of the open agent, and starts process reads if
// it is live and none are running (after a resume, say).
func (m *Model) onAgent(msg agentMsg) tea.Cmd {
	if msg.id != m.open.id {
		return nil
	}
	if msg.err != nil {
		m.open.err = cleanErr(msg.err)
		return nil
	}
	d := msg.detail
	d.Agent, d.HostName = cleanAgent(d.Agent), clean(d.HostName)
	first := !m.open.have
	m.open.detail, m.open.have, m.open.err = d, true, ""
	var tasks tea.Cmd
	if _, known := m.requestOf(d.Agent.Task); first && d.Agent.Task != "" && !known {
		tasks = m.requestFetch() // what you asked for, which the Overview says
	}
	if !live(d.Agent) || m.open.polling {
		return tasks
	}
	m.open.polling = true
	return tea.Batch(tasks, m.processCmd())
}

// onProcess takes in a process-use read and schedules the next. Once the
// process has ended, reads stop.
func (m *Model) onProcess(msg processMsg) tea.Cmd {
	if msg.id != m.open.id || msg.gen != m.open.gen {
		return nil
	}
	apiErr, ok := errors.AsType[*client.APIError](msg.err)
	switch {
	case msg.err == nil:
		p := cleanProcess(msg.p)
		m.open.process, m.open.processErr, m.open.gone = &p, "", false
	case ok && apiErr.Status == http.StatusNotFound:
		m.open.process, m.open.processErr, m.open.gone, m.open.polling = nil, "", true, false
		return nil
	default:
		m.open.processErr = cleanErr(msg.err)
	}
	return m.later(processEvery, processDueMsg{id: msg.id, gen: msg.gen})
}

// onSeen toasts a failure to mark an unread agent read; a failed look at
// an already-read one changes nothing visible.
func (m *Model) onSeen(msg seenMsg) {
	if msg.err != nil && msg.agent.Unread {
		m.addToast(toastErr, "mark read "+quote(clean(msg.agent.Title))+": "+cleanErr(msg.err))
	}
}

// openAgentNow is the open agent as last fetched, or as the board has it
// until then.
func (m Model) openAgentNow() (model.Agent, bool) {
	if m.open.id == "" {
		return model.Agent{}, false
	}
	if m.open.have {
		return m.open.detail.Agent, true
	}
	for _, c := range m.board.Columns {
		for _, a := range c.Rows {
			if a.ID == m.open.id {
				return a, true
			}
		}
	}
	return model.Agent{}, false
}

// current is the agent keys act on: the open one, or the one selected in a
// table of agents, in Archived or on the board, or the one that has the task
// selected in the chief's view.
func (m Model) current() (model.Agent, bool) {
	if t, s, ok := m.agentList(); ok && m.open.id == "" {
		return t.selected(*s)
	}
	switch {
	case m.open.id != "":
		return m.openAgentNow()
	case m.chiefOpen:
		return m.taskAgent()
	case m.hostView.open, m.said.open, m.library.open:
		return model.Agent{}, false
	case m.archived.open:
		return m.archivedSelected()
	}
	return m.selected()
}

// boardOrder is the board's agents column by column, the attention order.
func (m Model) boardOrder() []model.Agent {
	var out []model.Agent
	for _, c := range m.board.Columns {
		out = append(out, c.Rows...)
	}
	return out
}

// viewOrder is the agents of the view the agent view was opened from, as
// it shows them.
func (m Model) viewOrder() []model.Agent {
	if m.archived.open {
		return m.archived.list.Agents
	}
	if t, s, ok := m.agentList(); ok {
		return t.shownRows(*s)
	}
	if m.said.open {
		return m.agentsFound()
	}
	return m.boardOrder()
}

// step opens the agent d places from the open one in the originating
// view's order. If the open agent has left that view, ] opens the first and
// [ the last.
func (m Model) step(d int) (Model, tea.Cmd) {
	order := m.viewOrder()
	i := -1
	for j, a := range order {
		if a.ID == m.open.id {
			i = j
		}
	}
	next := i + d
	if i < 0 && d < 0 {
		next = len(order) - 1
	}
	if next < 0 || next >= len(order) {
		return m, nil
	}
	return m.openAgent(order[next], m.open.tab)
}

// live reports whether a's run is still going.
func live(a model.Agent) bool { return a.Activity != model.ActivityEnded }

func cleanProcess(p model.Process) model.Process {
	under := make([]model.ProcessCount, len(p.Under))
	for i, c := range p.Under {
		under[i] = model.ProcessCount{Name: clean(c.Name), Count: c.Count}
	}
	p.Under = under
	return p
}
