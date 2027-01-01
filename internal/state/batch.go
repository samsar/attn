package state

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
)

// batch is what one change writes in one transaction: its events first, then
// the rows, which point at the events' seqs.
type batch struct {
	events []store.Event
	agents map[string]store.Agent
	// cardFields are the card fields written, and cardVersions the writes that
	// wrote them.
	cardFields   []cardField
	cardVersions []store.CardVersion
	runs         []store.Run
	ended        []endedRun
	convs        []conversation
	// merges are agents folded into others, written before anything else, since
	// what follows may name the run of one that is now the other's.
	merges []merge
	// ops are the operations to store as they are now, and hosted the hosted
	// runs.
	ops    []store.Operation
	hosted []store.Hosted
	// args are the arguments runs' processes were started with, as the node
	// read them.
	args []runArgs
	// samples are the usage windows read anew.
	samples []store.UsageSample
	// hostLogs are the state's positions in hosts' logs, stored with the events
	// of the records they cover; hosts no longer held have their positions
	// removed.
	hostLogs []store.HostLog
	forget   []string
	// desks are the desk conversations begun.
	desks []store.ChiefDesk
	// proposals are the chief's proposals to store as they are now; intents
	// the agents whose intent the batch changes, and accepting the proposal
	// whose effect it writes, which what that effect moves leaves alone.
	proposals []store.Proposal
	intents   []string
	accepting string
	// taskRequests are what you asked the chief for, and tasks its tasks, to
	// store as they are now, a later one of a task over an earlier.
	taskRequests []store.TaskRequest
	tasks        []store.Task
	// ending is the chief's end of a task's agent, which tasksMoved gives the
	// task: its outcome, and that the chief needn't be told.
	ending *taskEnding
	// wakes are the lines typed into the desk, and messages what the chief
	// tells its agents, to store as they are now; prompted is the last prompt
	// the desk took; unsent is why a message didn't arrive, by id. says are the
	// lines the chief has for you, to store as they are now.
	wakes    []store.Wake
	prompted *store.DeskPrompt
	// reviewed is when the chief went through what you typed in all your sessions,
	// or was told to, where it did now.
	reviewed *time.Time
	messages []store.TaskMessage
	unsent   map[string]string
	says     []store.ChiefSay
	// notes are the lessons you kept, for the chief's memory, and instructions the
	// versions of its instructions, in order.
	notes        []store.NewNote
	instructions []store.InstructionsVersion
	// respond, when set, builds the response stored with the idempotency key,
	// once the events have their seqs; request is filled in with it.
	respond func(b *batch) ([]byte, error)
	request *store.Request
}

type cardField struct {
	agentID string
	field   store.CardField
}

type endedRun struct {
	key string
	at  time.Time
}

// runArgs is what a resume of run key's conversation carries over from the
// arguments its process was started with.
type runArgs struct {
	key  string
	args []string
}

type conversation struct {
	sessionID, agentID string
	at                 time.Time
}

// merge folds agent from, which attn made of the job with run key run, into
// agent into.
type merge struct{ from, into, run string }

func newBatch() *batch {
	return &batch{agents: map[string]store.Agent{}}
}

func (b *batch) empty() bool {
	return len(b.events) == 0 && len(b.agents) == 0 && len(b.cardFields) == 0 && len(b.cardVersions) == 0 && len(b.runs) == 0 &&
		len(b.ended) == 0 && len(b.convs) == 0 && len(b.merges) == 0 && len(b.ops) == 0 && len(b.hosted) == 0 &&
		len(b.args) == 0 && len(b.samples) == 0 && len(b.hostLogs) == 0 && len(b.forget) == 0 &&
		len(b.desks) == 0 && len(b.proposals) == 0 && len(b.taskRequests) == 0 && len(b.tasks) == 0 && len(b.wakes) == 0 &&
		len(b.messages) == 0 && len(b.unsent) == 0 && b.prompted == nil && b.reviewed == nil && len(b.says) == 0 &&
		len(b.notes) == 0 && len(b.instructions) == 0 && b.request == nil
}

// save writes rec, except its card.
func (b *batch) save(rec store.Agent) { b.agents[rec.ID] = rec }

// event appends an event of typ for rec and saves rec, so the seq of an event
// that is news to you lands in the row: unread and the board's attention
// order are judged by it (news).
func (b *batch) event(rec store.Agent, at time.Time, source store.Source, typ string, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s event: %w", typ, err)
	}
	b.save(rec)
	b.events = append(b.events, store.Event{
		At: at, Source: source, Type: typ, AgentID: rec.ID, SessionID: rec.SessionID, Payload: raw,
	})
	return nil
}

// write writes b. On success b's events have their seqs, and b.agents holds
// the rows as written.
func (b *batch) write(tx store.Tx) error {
	for _, m := range b.merges {
		if err := tx.MergeAgent(m.from, m.into); err != nil {
			return err
		}
	}
	for i := range b.events {
		e := &b.events[i]
		seq, err := tx.Append(*e)
		if err != nil {
			return err
		}
		e.Seq = seq
		if news(e.Source) {
			rec := b.agents[e.AgentID]
			rec.AttentionSeq = seq
			b.agents[e.AgentID] = rec
		}
	}
	for _, id := range sortedKeys(b.agents) {
		if err := tx.PutAgent(b.agents[id]); err != nil {
			return err
		}
	}
	for _, f := range b.cardFields {
		if err := tx.PutCardField(f.agentID, f.field); err != nil {
			return err
		}
	}
	for _, v := range b.cardVersions {
		if err := tx.PutCardVersion(v); err != nil {
			return err
		}
	}
	for _, r := range b.runs {
		if err := tx.PutRun(r); err != nil {
			return err
		}
	}
	for _, r := range b.args {
		if err := tx.PutRunArgs(r.key, r.args); err != nil {
			return err
		}
	}
	for _, r := range b.ended {
		if err := tx.EndRun(r.key, r.at); err != nil {
			return err
		}
	}
	for _, c := range b.convs {
		if err := tx.PutConversation(c.sessionID, c.agentID, c.at); err != nil {
			return err
		}
	}
	for _, o := range b.ops {
		if err := tx.PutOperation(o); err != nil {
			return err
		}
	}
	for _, h := range b.hosted {
		if err := tx.PutHosted(h); err != nil {
			return err
		}
	}
	for _, sm := range b.samples {
		if err := tx.PutUsageSample(sm); err != nil {
			return err
		}
	}
	for _, l := range b.hostLogs {
		if err := tx.PutHostLog(l); err != nil {
			return err
		}
	}
	for _, n := range b.notes {
		if err := tx.PutNote(n); err != nil {
			return err
		}
	}
	for _, v := range b.instructions {
		if err := tx.PutInstructions(v); err != nil {
			return err
		}
	}
	for _, host := range b.forget {
		if err := tx.DropHostLog(host); err != nil {
			return err
		}
	}
	for _, d := range b.desks {
		if err := tx.PutChiefDesk(d); err != nil {
			return err
		}
	}
	for _, p := range b.proposals {
		if err := tx.PutProposal(p); err != nil {
			return err
		}
	}
	for _, r := range b.taskRequests {
		if err := tx.PutTaskRequest(r); err != nil {
			return err
		}
	}
	for _, t := range b.tasks {
		if err := tx.PutTask(t); err != nil {
			return err
		}
	}
	if err := b.writeHeard(tx); err != nil {
		return err
	}
	if b.respond == nil {
		return nil
	}
	resp, err := b.respond(b)
	if err != nil {
		return err
	}
	b.request.Response = resp
	return tx.PutRequest(*b.request)
}

// affectsArchived reports whether b can change the set of off-board agents
// returned by s.store.Archived(). Routine updates to live on-board agents
// (e.g. running <-> needs_you, card edits on live agents) do not alter
// off-board store rows and keep s.archivedRead valid. Callers hold mu.
func (s *State) affectsArchived(b *batch) bool {
	if len(b.merges) > 0 || len(b.ended) > 0 {
		return true
	}
	isLiveOnBoard := func(id string) bool {
		a, ok := s.agents[id]
		if !ok || a.run == "" {
			return false
		}
		return a.rec.Intent.Kind != model.IntentDone && a.rec.Intent.Kind != model.IntentDropped && a.rec.Exit == ""
	}
	for id, rec := range b.agents {
		if !isLiveOnBoard(id) || rec.Intent.Kind == model.IntentDone || rec.Intent.Kind == model.IntentDropped || rec.Exit != "" {
			return true
		}
	}
	for _, r := range b.runs {
		if !isLiveOnBoard(r.AgentID) {
			return true
		}
	}
	for _, cf := range b.cardFields {
		if !isLiveOnBoard(cf.agentID) {
			return true
		}
	}
	return false
}

// news reports whether an event of source is news to you: what an agent did,
// never what you, the chief of staff or attn on its own did, nor a line an
// agent wrote on its own card. The chief's card writes, and an agent's, show as
// changed but leave the agent read and in place.
func news(source store.Source) bool {
	return source != store.SourceYou && source != store.SourceChief && source != store.SourceAttn && source != store.SourceAgent
}

// commit writes b, with what it does to the chief's tasks and proposals, unless
// it is empty, and records how the write went; hosted runs follow what it
// wrote. An empty batch can't show that writes work again. Callers hold mu.
func (s *State) commit(b *batch, now time.Time) error {
	if err := s.tasksMoved(b, now); err != nil {
		return err
	}
	if err := s.proposalsMoved(b, now); err != nil {
		return err
	}
	for _, t := range b.tasks {
		if t.Phase == model.TaskEnded {
			s.closeSays(b, now, ofTask(t.ID))
		}
	}
	if b.empty() {
		return nil
	}
	ctx, cancel := storeCtx()
	defer cancel()
	err := s.store.Write(ctx, b.write)
	if s.affectsArchived(b) {
		s.archivedRead = false
		s.archivedGen++
	}
	s.stored(err, now)
	if err != nil {
		return err
	}
	s.keepProposals(b)
	s.keepTasks(b)
	s.keepHeard(b)
	for _, h := range b.hosted {
		if h.State == store.HostedLive {
			s.hosted[h.RunID] = h
		} else {
			delete(s.hosted, h.RunID)
			s.stopped(h.RunID, now)
		}
		s.noteChief(h)
	}
	for _, r := range b.args {
		s.argsKept[r.key] = r.args
	}
	for _, r := range b.ended {
		delete(s.argsKept, r.key)
	}
	for _, l := range b.hostLogs {
		s.positions[l.Host] = node.Position{Node: l.Node, Epoch: l.Epoch, Seq: l.Seq, At: l.At}
	}
	for _, host := range b.forget {
		delete(s.positions, host)
	}
	return nil
}

type (
	adoptedPayload struct {
		Run        string         `json:"run"`
		Activity   model.Activity `json:"activity"`
		Because    model.Because  `json:"because,omitempty"`
		Background bool           `json:"background,omitempty"`
	}
	runPayload struct {
		Run string `json:"run"`
		// Exit is how its process ended, when its hooks told.
		Exit model.Exit `json:"exit,omitempty"`
		// Pane: the run was the session that showed the agent's job and no
		// longer does; the agent goes on in its job, or ended with it.
		Pane bool `json:"pane,omitempty"`
		// Afresh: a resume by attn started the run afresh because its
		// conversation had never begun, so nothing was resumed.
		Afresh bool `json:"afresh,omitempty"`
		// Again: the run, which had ended, is live again under its key with no
		// new process: a session keyed by itself (OpenCode's) that a TUI shows
		// again.
		Again bool `json:"again,omitempty"`
		// Restart: the run's process ended because attn restarted it, its
		// conversation resumed in a new process.
		Restart bool `json:"restart,omitempty"`
		// Move: the run's process, a Claude you started, ended because attn
		// moved it, its conversation resumed in attn's runtime.
		Move bool `json:"move,omitempty"`
		// Activity and Because are what a run attn found again (its
		// run.started) was doing when found, which no activity event says until
		// it changes; the stats replay its status from them.
		Activity model.Activity `json:"activity,omitempty"`
		Because  model.Because  `json:"because,omitempty"`
	}
	// parkPayload is a session that parked its conversation in a background job
	// (run.parked), or whose pane carries the agent again while the job goes on
	// as another agent (run.unparked).
	parkPayload struct {
		Run string `json:"run"`
		Job string `json:"job"`
	}
	mergedPayload struct {
		// Agent is the agent made of Run, now merged into this one.
		Agent string `json:"agent"`
		Run   string `json:"run"`
	}
	conversationPayload struct {
		SessionID string `json:"session_id"`
		First     bool   `json:"first,omitempty"` // it had none before
	}
	activityPayload struct {
		Activity   model.Activity `json:"activity"`
		Because    model.Because  `json:"because,omitempty"`
		Background bool           `json:"background,omitempty"`
	}
	intentPayload struct {
		From store.Intent `json:"from"`
		To   store.Intent `json:"to"`
		// Why says what changed it when you didn't; Claude says what became of
		// a hosted agent's process when you archived it, Harness names that
		// process's harness where it isn't Claude, Turn why its turn goes on,
		// and Process that process, by its key, for a later daemon to know the
		// one attn ended again by (endedProcess); Proposal names the proposal
		// of the chief's you accepted to set it.
		Why      string `json:"why,omitempty"`
		Claude   string `json:"claude,omitempty"`
		Harness  string `json:"harness,omitempty"`
		Turn     string `json:"turn,omitempty"`
		Process  string `json:"process,omitempty"`
		Proposal string `json:"proposal,omitempty"`
	}
	seenPayload struct {
		Through int64 `json:"through"`
	}
	// cardPayload is a card write: the version and fields; the event's source
	// is the author. Desk marks a write of the chief's desk, Scrubbed how many
	// secrets were taken from its words (never what they were), and Proposal
	// names the proposal of the chief's whose words you accepted.
	cardPayload struct {
		Version  int64    `json:"version"`
		Fields   []string `json:"fields"`
		Scrubbed int      `json:"scrubbed,omitempty"`
		Desk     bool     `json:"desk,omitempty"`
		Proposal string   `json:"proposal,omitempty"`
	}
	// editedPayload is a card edit from before cards had versions, which kept
	// the title, goal and done-when, from and to.
	editedPayload struct {
		From editedCard `json:"from"`
		To   editedCard `json:"to"`
	}
	editedCard struct {
		Title    string `json:"title"`
		Goal     string `json:"goal"`
		DoneWhen string `json:"done_when"`
	}
)
