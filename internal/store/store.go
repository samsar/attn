// Package store is the control plane's persistence seam: the records the
// state keeps in attn.db, and the interface it keeps them through. The
// state tables are the truth; every change also appends an event in the
// same transaction. The SQLite implementation, internal/store/sqlite, is
// off limits (by depguard) to every package but the daemon and tests, so
// the state never depends on SQL.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/samsar/attn/internal/model"
)

// ErrNotFound means no such record exists.
var ErrNotFound = errors.New("not found")

// EventRetention is how long the event log keeps an event: long enough
// for the stats to roll a day up whole.
const EventRetention = 30 * 24 * time.Hour

// Agent is an agent's row: its identity, what its card shows, the user's
// intent, and how far the user has seen its events.
type Agent struct {
	ID   string
	Host string
	// Harness is the agent's harness id, as reported by the run that
	// found it. Like Host and CreatedAt, it is set with the first write
	// and never changed.
	Harness     string
	CreatedAt   time.Time
	Kind        string
	Cwd         string
	Title       string
	TitleSource model.TitleSource
	SessionID   string
	Intent      Intent
	// SeenThrough is the last event the user marked seen; AttentionSeq
	// the last event the user didn't cause. CardSeen is the card's version
	// when marked seen, and SeenAt when, zero if never.
	SeenThrough  int64
	AttentionSeq int64
	CardSeen     int64
	SeenAt       time.Time
	// Due is set when a self-ending intent (a pause or wait until a time)
	// ended while no live run of the agent was seen. The next intent
	// change, or seeing a live run, clears it.
	Due bool
	// Exit is how its active run's process ended when the user didn't end
	// it (model.ExitClosed or model.ExitVanished), as its hooks reported;
	// empty otherwise. It is cleared like Due.
	Exit model.Exit
	// ResumeFailed is why attn last failed to resume its conversation,
	// while not archived; empty otherwise. It is cleared like Due.
	ResumeFailed string
	// Begun reports that its conversation (SessionID) has begun, as attn
	// saw it: a turn ran, or transcript-only content was read; or that attn
	// found it by what a lost run left, with a prompt in it or not. Claude
	// writes a transcript from the first message, so resuming one that
	// never began starts it fresh. One that its harness named itself
	// (model.HarnessFacts.IDAtPrompt) is resumed by its id also where
	// this is false, as with no prompt yet.
	Begun bool
	// Card is what the board shows of its card.
	Card Card
}

// Card is what the board shows of an agent's card, with its version: a
// title replacing Claude's and who wrote it, what it is for, and how the
// user will know it's done, each empty until written. CardFields has every
// field, with its writer.
type Card struct {
	Title    string
	TitleBy  model.Author
	Goal     string
	DoneWhen string
	// Version is its newest field's version, 0 if nothing was ever
	// written.
	Version int64
}

// CardField is one card field as last written: its value as text (a
// list's as a JSON array), its writer, when, and at which card version.
type CardField struct {
	Name    string
	Value   string
	By      model.Author
	At      time.Time
	Version int64
}

// CardVersion is one write of an agent's card: the version it made, its
// writer, when, and the fields it wrote.
type CardVersion struct {
	AgentID string
	Version int64
	By      model.Author
	At      time.Time
	Fields  []string
}

// Intent is an agent's intent with its qualifiers, when it was set, and
// by whom. By is empty for an agent's initial intent, which no one set,
// and when attn can't tell. An intent event's payload omits By, since
// the event's source says it.
type Intent struct {
	Kind      model.Intent    `json:"intent"`
	WaitingOn model.WaitingOn `json:"waiting_on,omitempty"`
	Note      string          `json:"note,omitempty"`
	Until     time.Time       `json:"until,omitzero"`
	At        time.Time       `json:"at"`
	By        Source          `json:"-"`
}

// Same reports whether i and j say the same thing, regardless of when or
// by whom each was set.
func (i Intent) Same(j Intent) bool {
	return i.Kind == j.Kind && i.WaitingOn == j.WaitingOn && i.Note == j.Note && i.Until.Equal(j.Until)
}

// Run is one process hosting an agent. EndedAt is zero while it is live.
type Run struct {
	Key       string
	AgentID   string
	PID       int
	StartedAt time.Time
	EndedAt   time.Time
}

// RunArgs is what a resume of run Key's conversation keeps of the
// arguments its process started with, as the node read them, and when
// attn first saw that run.
type RunArgs struct {
	Key       string
	Args      []string
	StartedAt time.Time
}

// Followed is an agent the control plane follows from startup: one the
// user holds (waiting or paused), one that is Due, exited without the
// user ending it, or failed to resume, or one with an unended run.
// RunKey is that run, or empty.
type Followed struct {
	Agent  Agent
	RunKey string
}

// Archived is an agent the control plane doesn't follow: off the board,
// done, dropped or ended. RunEnded is when its last run ended, zero if it
// never had one.
type Archived struct {
	Agent    Agent
	RunEnded time.Time
}

// Hosted is a run attn started in its runtime. AgentID is "" until the poll
// identifies it and Server "" until a listing shows it; Turn is whether
// its own turn was running when last observed; Ending means attn is ending
// it (the user archived its agent, or done or drop ends its Claude), which
// it stops while the run lives. Harness is set by the first write and
// never changed.
type Hosted struct {
	RunID     string
	AgentID   string
	Harness   string
	Dir       string
	Args      []string
	Server    string
	State     HostedState
	Turn      bool
	Ending    bool
	CreatedAt time.Time
	EndedAt   time.Time
}

// HostedState is a hosted run's state.
type HostedState string

const (
	// HostedLive: its runtime hosts it, as far as attn knows.
	HostedLive HostedState = "live"
	// HostedEnded: its process exited while its server ran, so its harness
	// ended, by the user or itself. Never resumed.
	HostedEnded HostedState = "ended"
	// HostedLost: its server went with it (the Mac restarted, the server
	// was killed), and attn then decided whether to resume it.
	HostedLost HostedState = "lost"
)

// Source is who caused an event.
type Source string

const (
	SourceYou   Source = "you"   // an action the user took
	SourcePoll  Source = "poll"  // what the node observed
	SourceHook  Source = "hook"  // what one of the agent's hooks reported
	SourceTimer Source = "timer" // an intent's Until arrived
	SourceChief Source = "chief" // the chief of staff wrote its card
	SourceAttn  Source = "attn"  // attn acted on its own: a proposal it ended, say
	SourceAgent Source = "agent" // an agent wrote a line on its own card
)

// Event types.
const (
	EventAdopted             = "agent.adopted"        // a run attn didn't know: a new agent
	EventRunStarted          = "run.started"          // an agent got a run it didn't have
	EventRunEnded            = "run.ended"            // its run is gone
	EventRunParked           = "run.parked"           // its session moved its conversation into a background job, shown in its pane
	EventRunUnparked         = "run.unparked"         // its pane carries it again, and its job continues as another agent
	EventMerged              = "agent.merged"         // another agent, made from its job before attn knew, is this one
	EventConversationStarted = "conversation.started" // /clear, in the same run
	EventActivity            = "activity"             // what the run is doing changed
	EventIntent              = "intent"               // the intent changed
	EventSeen                = "seen"                 // the user marked it seen
	EventUnread              = "unread"               // the user marked it unread
	EventCard                = "card"                 // its card was written, by the user or the chief
	// A reply typed at its prompt: typed, taken by Claude, unconfirmed, or
	// not typed at all.
	EventReplySent        = "reply.sent"
	EventReplyDelivered   = "reply.delivered"
	EventReplyUnconfirmed = "reply.unconfirmed"
	EventReplyFailed      = "reply.failed"
	// Its conversation resumed in attn's runtime, or failed to, with why.
	EventResumed      = "resume.started"
	EventResumeFailed = "resume.failed"
	// A restart of its Claude onto the installed one: asked for, resumed in
	// the same run, or failed or called off, with why.
	EventRestartAsked   = "restart.asked"
	EventRestarted      = "restart.started"
	EventRestartFailed  = "restart.failed"
	EventRestartSkipped = "restart.skipped"
	// A move of a user-started session into attn's runtime: asked for; its
	// Claude ended in the user's tab and its conversation resumed in attn's
	// runtime; or failed or called off, with why.
	EventMoveAsked   = "move.asked"
	EventMoved       = "move.started"
	EventMoveFailed  = "move.failed"
	EventMoveSkipped = "move.skipped"
)

// LifecycleEvents are the event types that begin and end an agent's runs
// and conversations.
var LifecycleEvents = []string{
	EventAdopted, EventRunStarted, EventRunEnded, EventRunParked, EventRunUnparked, EventMerged, EventConversationStarted,
}

// Conversation is one of an agent's conversations: a Claude session id,
// and when attn first saw it.
type Conversation struct {
	SessionID string
	StartedAt time.Time
}

// Event is one entry of the event log. Seq is assigned on append.
type Event struct {
	Seq       int64
	At        time.Time
	Source    Source
	Type      string
	AgentID   string
	SessionID string
	Payload   json.RawMessage
}

// Request is an action taken under an idempotency key: whom it was for,
// what it asked (Hash), and its answer.
type Request struct {
	Key      string
	AgentID  string
	Action   string
	Hash     string
	Response []byte
	At       time.Time
}

// Operation is a multi-step action as the store keeps it
// (model.Operation): its idempotency key and request hash, the run it
// acts on by node key and attn runtime id, and, for a reply, the
// model.PromptHash Claude's prompt must carry to confirm it, never the
// reply's text.
type Operation struct {
	ID         string
	Key        string
	Kind       string
	AgentID    string
	RunKey     string
	RunID      string
	Hash       string
	PromptHash string
	Command    bool
	// Fresh reports a resume that started its agent fresh under its
	// conversation's id, since the conversation never began.
	Fresh bool
	// Save makes a restart have its agent save what it would keep first.
	// Version is the Claude it restarts onto: as installed when asked,
	// then the one it actually got once started.
	Save    bool
	Version string
	// FromHost and FromRuntime are where a move's agent runs, RunKey its
	// run there; ToHost and ToRuntime where it goes, RunID the run it
	// starts there. RunKey of a resume is the process of the lost run it goes
	// on from, where what that was on was still to be asked.
	FromHost    string
	FromRuntime model.Runtime
	ToHost      string
	ToRuntime   model.Runtime
	State       model.OperationState
	Detail      string
	CreatedAt   time.Time
	Deadline    time.Time
	EndedAt     time.Time
}

// HostLog is the control plane's position in a host's log: the last
// record of its node's log it committed, by node id, log epoch and record
// seq, and when that record was taken, by the control plane's clock.
type HostLog struct {
	Host  string
	Node  string
	Epoch string
	Seq   uint64
	At    time.Time
}

// Store keeps the control plane's records. Reads see every committed
// write. Write runs fn in one transaction; fn must not call the Store
// itself.
type Store interface {
	// Followed returns every agent the control plane follows from
	// startup, and Archived every other one.
	Followed(ctx context.Context) ([]Followed, error)
	Archived(ctx context.Context) ([]Archived, error)
	Agent(ctx context.Context, id string) (Agent, error)
	// RunEnded is when agent id's last run ended; zero if none has.
	RunEnded(ctx context.Context, id string) (time.Time, error)
	// AgentForRun and AgentForSession return the id of the agent a run or
	// conversation belongs to.
	AgentForRun(ctx context.Context, key string) (string, error)
	AgentForSession(ctx context.Context, sessionID string) (string, error)
	// OpenRuns returns the keys of an agent's unended runs, oldest first.
	OpenRuns(ctx context.Context, agentID string) ([]string, error)
	// RunArgs returns run key's starting arguments as PutRunArgs kept
	// them, and LastRunArgs those of agent id's latest run with kept
	// arguments; ErrNotFound for none.
	RunArgs(ctx context.Context, key string) (RunArgs, error)
	LastRunArgs(ctx context.Context, agentID string) (RunArgs, error)
	// LastRun returns agent id's latest run, live or ended; ErrNotFound for none.
	LastRun(ctx context.Context, agentID string) (Run, error)
	// Conversations returns an agent's conversations, in the order attn
	// first saw them.
	Conversations(ctx context.Context, agentID string) ([]Conversation, error)
	// Events returns a page of an agent's events, newest first: up to
	// limit of those before seq before, or the newest when before is 0.
	Events(ctx context.Context, agentID string, before int64, limit int) ([]Event, error)
	// Lifecycle returns the last maxLifecycle of an agent's events that
	// begin and end its runs and conversations (LifecycleEvents), oldest
	// first.
	Lifecycle(ctx context.Context, agentID string) ([]Event, error)
	// EventsAfter returns up to limit events of every agent after seq
	// after and at or after since (zero for no bound), oldest first.
	// LastSeq is the newest event's seq, 0 for none.
	EventsAfter(ctx context.Context, after int64, since time.Time, limit int) ([]Event, error)
	LastSeq(ctx context.Context) (int64, error)
	// CardFields returns agent id's card as last written, field by field,
	// unordered; none for a card never written.
	CardFields(ctx context.Context, agentID string) ([]CardField, error)
	// CardVersions returns up to limit of agent id's card writes, newest
	// first.
	CardVersions(ctx context.Context, agentID string, limit int) ([]CardVersion, error)
	Request(ctx context.Context, key string) (Request, error)
	// Operation returns operation id, and OperationByKey the one asked
	// under an idempotency key.
	Operation(ctx context.Context, id string) (Operation, error)
	OperationByKey(ctx context.Context, key string) (Operation, error)
	// OpenOperations returns every unended operation, oldest first: what a
	// starting daemon finds unfinished.
	OpenOperations(ctx context.Context) ([]Operation, error)
	// LiveHosted returns every live hosted run, oldest first, and
	// LastHosted agent id's latest hosted run in any state. HostedIn
	// returns every hosted run attn started in dir, in any state, oldest
	// first: in the chief of staff's home, its desk's runs.
	LiveHosted(ctx context.Context) ([]Hosted, error)
	LastHosted(ctx context.Context, agentID string) (Hosted, error)
	HostedIn(ctx context.Context, dir string) ([]Hosted, error)
	// SkippedHosted returns the run ids of live hosted runs whose resume
	// was skipped, oldest first.
	SkippedHosted(ctx context.Context) ([]string, error)
	// LastActivities returns each agent's newest event that says what its
	// run was doing (EventAdopted, EventRunStarted, EventActivity), by agent
	// id, of the agents with a live run.
	LastActivities(ctx context.Context) (map[string]Event, error)

	// For the stats tools: StatsAgents returns the minimal agent metadata
	// stats queries need without loading full cards or run histories;
	// EventsSince returns every agent's events at or after since, oldest
	// first, for the stats to replay; EventsForWindow returns every event at
	// or after from together with only the earlier state-affecting events
	// needed to reconstruct agents carried into from (plus whether any event
	// exists in the table).
	StatsAgents(ctx context.Context) ([]StatsAgent, error)
	EventsSince(ctx context.Context, since time.Time) ([]Event, error)
	EventsForWindow(ctx context.Context, from time.Time) ([]Event, bool, error)
	// AgentDays returns the rolled-up numbers for the local days from
	// through to, and RolledDays which of those days are rolled up.
	AgentDays(ctx context.Context, from, to string) ([]AgentDay, error)
	RolledDays(ctx context.Context, from, to string) ([]string, error)
	// RollUp stores rows as day's numbers and marks day rolled up at at, in
	// one write; rolling a day up again replaces what it kept.
	RollUp(ctx context.Context, day string, rows []AgentDay, at time.Time) error
	// Tokens returns every conversation's tokens for the local days from
	// through to; ClaudeTotals returns Claude's own totals for the
	// conversations in sessions, every process of each.
	Tokens(ctx context.Context, from, to string) ([]Tokens, error)
	ClaudeTotals(ctx context.Context, sessions []string) ([]ClaudeTotal, error)
	// UsageSamples returns the usage window samples read in [from, to),
	// oldest first.
	UsageSamples(ctx context.Context, from, to time.Time) ([]UsageSample, error)
	// ConversationAgents maps every conversation's session id to its agent.
	ConversationAgents(ctx context.Context) (map[string]string, error)
	// TokenConversations returns the conversations of agents on host, with
	// their agents' harnesses and folders, for the token reader and the
	// transcripts attn keeps.
	// TranscriptReads returns its position in each file it read, and
	// TokenSessions the conversations whose tokens attn keeps, whether or
	// not their files still exist.
	TokenConversations(ctx context.Context, host string) ([]TokenConversation, error)
	TranscriptReads(ctx context.Context) ([]TranscriptRead, error)
	TokenSessions(ctx context.Context) ([]string, error)

	// HostLogs returns the control plane's position in each host's log, by
	// host name.
	HostLogs(ctx context.Context) ([]HostLog, error)
	Asks
	Proposals
	Tasks
	Hearing
	KeptTranscripts
	Instructions
	Write(ctx context.Context, fn func(Tx) error) error
	// Backup copies the records as a backup of kind, before an
	// irreversible change, and returns the copy's path.
	Backup(ctx context.Context, kind string, now time.Time) (string, error)
	// Info reports how the store is doing on disk. Unreadable values are
	// left zero, and the error says why.
	Info() (Info, error)
}

// BackupBeforeMerge is the kind of the backup taken before the first
// merge of agents in a daemon's life.
const BackupBeforeMerge = "before-merge"

// Info is how attn.db is doing on disk.
type Info struct {
	// SizeBytes is the database with its write-ahead log.
	SizeBytes int64
	// LastBackup is when the newest backup was taken; zero before any.
	LastBackup time.Time
	// BackupError is why the last daily backup failed; empty once one
	// works.
	BackupError string
}

// Tx is one write transaction.
type Tx interface {
	// PutAgent records the agent, except its card, whose fields
	// PutCardField keeps, since an agent changes far more often than its
	// card. Its host, harness and creation come from its first write.
	PutAgent(Agent) error
	// PutCardField stores f as agentID's card field f.Name, and
	// PutCardVersion the write that made a card version.
	PutCardField(agentID string, f CardField) error
	PutCardVersion(v CardVersion) error
	// PutRun records a live run, or one that came back after ending, as a
	// run of r.AgentID.
	PutRun(r Run) error
	EndRun(key string, at time.Time) error
	// PutRunArgs stores what a resume of run key's conversation keeps of
	// its process's starting arguments.
	PutRunArgs(key string, args []string) error
	// MergeAgent merges agent from, a part of agent into, into into: its
	// runs, conversations, events, requests, operations, hosted runs and tasks
	// become into's, and so does its card if into's was never written; from
	// is then deleted. An agent never merges into itself.
	MergeAgent(from, into string) error
	// PutKeptTranscript stores k in place of what was kept of its
	// conversation, and DropKeptTranscript forgets sessionID's.
	PutKeptTranscript(k KeptTranscript) error
	DropKeptTranscript(sessionID string) error
	// PutConversation records that sessionID belongs to agentID, unless it
	// already belongs to an agent.
	PutConversation(sessionID, agentID string, at time.Time) error
	// Append appends e and returns its seq.
	Append(e Event) (int64, error)
	PutRequest(Request) error
	// PutOperation stores o's current state, by id.
	PutOperation(o Operation) error
	// PutHosted stores h's current state, by run id; its harness, folder,
	// arguments and creation come from its first write.
	PutHosted(h Hosted) error
	// PutUsageSample stores a usage window sample; an existing one (same
	// window, read at the same time) is left as it was.
	PutUsageSample(s UsageSample) error
	// AddTokens adds t to its conversation's totals for its day, model and
	// file kind.
	AddTokens(t Tokens) error
	// PutClaudeTotal stores c as the newest total of its conversation's
	// process.
	PutClaudeTotal(c ClaudeTotal) error
	// PutTranscriptRead stores the token reader's position in r's file,
	// and DropTranscriptRead forgets it once the file is gone.
	PutTranscriptRead(r TranscriptRead) error
	DropTranscriptRead(path string) error
	// DropTokens forgets everything the token reader kept for conversation
	// sessionID (tokens, Claude's totals, positions) so it is reread from
	// the start, after one of its files was replaced.
	DropTokens(sessionID string) error
	// PutHostLog stores the control plane's position in l.Host's log, and
	// DropHostLog forgets it for a host attn no longer holds.
	PutHostLog(l HostLog) error
	DropHostLog(host string) error
	// PutChiefDesk records a desk conversation as it begins (one recorded
	// already is left as it is). A hosted run's agent, once PutHosted names
	// it, becomes its desk row's.
	PutChiefDesk(d ChiefDesk) error
	// PutProposal stores p's current state, by id; its agent, kind, target,
	// payload, hash, why, evidence, maker and what it was made against
	// come from its first write, but that an empty payload ({}) or why takes
	// those words out.
	PutProposal(p Proposal) error
	// PutNote appends n to its scope's log, as Memory.AddNote does.
	PutNote(n NewNote) error
	// PutInstructions records v, a version of the chief's instructions.
	PutInstructions(v InstructionsVersion) error
	// PutTaskRequest records what you asked for as its first task is given
	// (one recorded already is left as it is).
	PutTaskRequest(r TaskRequest) error
	// PutTask stores t's current state, by id: its agent, how far it came, how
	// it ended, why, what came of it and what was checked, its steps, and what the
	// desk was told of it;
	// the rest comes from its first write.
	PutTask(t Task) error
	// PutWake stores w's current state, by id: when the desk took it and when
	// it was over; the rest comes from its first write.
	PutWake(w Wake) error
	// PutDeskPrompt records p as the last prompt the desk took.
	PutDeskPrompt(p DeskPrompt) error
	// PutReviewed records when the chief went through what you typed in all your
	// sessions, or was told to.
	PutReviewed(at time.Time) error
	// PutTaskMessage records m as it is sent, and FailTaskMessage why message
	// id didn't arrive.
	PutTaskMessage(m TaskMessage) error
	FailTaskMessage(id, why string) error
	// PutChiefSay stores c's current state, by id: when it was over, what you
	// answered and when the desk heard; the rest comes from its first write.
	PutChiefSay(c ChiefSay) error
}

// UsageSample is a window of a usage limit as read once: its account (the
// host it is on, its harness and config directory), the limit, the window's
// own name within it (its slot) and length in minutes, when it was read, the
// percent used, and when it resets. Minutes is 0 and ResetsAt zero where the
// harness didn't say.
type UsageSample struct {
	Host        string
	Harness     string
	ConfigDir   string
	Limit       string
	Window      string
	Minutes     int
	ReportedAt  time.Time
	UsedPercent float64
	ResetsAt    time.Time
}

// Tokens is a conversation's tokens on a local day for one model, from
// its own transcript or, with Subagents, its subagents' and workflow
// agents': the response count, and tokens read uncached, written to the
// cache, read from it, and output.
type Tokens struct {
	SessionID  string
	Day        string
	Model      string
	Subagents  bool
	Responses  int64
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
}

// ClaudeTotal is Claude's own running total for one process of a
// conversation (Process, its start in Unix milliseconds), as last
// written, and when attn read it.
type ClaudeTotal struct {
	SessionID    string
	Process      int64
	CostUSD      float64
	Input        int64
	CacheWrite   int64
	CacheRead    int64
	Output       int64
	LinesAdded   int64
	LinesRemoved int64
	APIMS        int64
	DurationMS   int64
	ReadAt       time.Time
}

// TranscriptRead is the token reader's position in one conversation
// file: the file by path, device and inode, the offset read, the last
// response counted and its counted output, and how many lines it skipped
// as too long.
type TranscriptRead struct {
	Path         string
	SessionID    string
	Subagents    bool
	Device       uint64
	Inode        uint64
	Offset       int64
	LastResponse string
	LastOutput   int64
	SkippedLines int64
}

// KeptTranscripts are the copies attn keeps of transcripts that Claude Code
// deletes; their files are in the home's transcripts folder.
type KeptTranscripts interface {
	// Kept returns every copy's record, by session id.
	Kept(ctx context.Context) ([]KeptTranscript, error)
	// KeptOf returns the copy of sessionID's transcript, or ErrNotFound.
	KeptOf(ctx context.Context, sessionID string) (KeptTranscript, error)
}

// KeptTranscript is attn's copy of a conversation's transcript.
type KeptTranscript struct {
	SessionID string
	AgentID   string
	// Dir is the folder under Claude's projects/ that held the transcript,
	// where a restore puts it back: Claude shortens a long folder's name with
	// a hash attn can't work out again.
	Dir string
	// Bytes and SHA256 are the transcript's size and hash, StoredBytes the
	// compressed copy's size.
	Bytes       int64
	StoredBytes int64
	SHA256      string
	// SourceTime is the transcript's mtime as it was copied, to the
	// nanosecond: with Bytes, it tells whether Claude has written to it since.
	SourceTime time.Time
	KeptAt     time.Time
	// GoneAt is when attn found that Claude had deleted the transcript, and
	// RestoredAt when a resume last put it back; zero for neither.
	GoneAt     time.Time
	RestoredAt time.Time
}

// TokenConversation is a conversation whose files attn reads: its session
// id, and its agent's id, harness and folder, where the harness keeps its
// transcript.
type TokenConversation struct {
	SessionID string
	AgentID   string
	Harness   string
	Cwd       string
}

// StatsAgent is the minimal agent metadata stats queries need.
type StatsAgent struct {
	ID      string
	Title   string
	Cwd     string
	Harness string
	Host    string
	Intent  model.Intent
}

// AgentDay is one named number for an agent on a local day.
type AgentDay struct {
	Day     string
	AgentID string
	Metric  string
	Value   int64
}
