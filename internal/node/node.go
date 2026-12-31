// Package node is the contract between the control plane and a node: what
// runs on a host, what each run is doing, and how healthy the node's view
// is. The local node (internal/node/local) implements it, and so does a
// remote one that reaches a node on another host (internal/node/wire).
package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
)

var (
	// ErrNoProcess means the run has no live process on the node.
	ErrNoProcess = errors.New("no live process")
	// ErrBadCursor means the node didn't make the transcript cursor.
	ErrBadCursor = errors.New("not a transcript cursor")
	// ErrBusy means too many transcript reads are already waiting, too many
	// searches are under way, or the files don't answer in time, which the
	// error says then; a retry a little later may work.
	ErrBusy = errors.New("too many transcript reads are waiting")
	// ErrLocked means the harness's session store (OpenCode's database)
	// stayed locked past the node's wait; a retry may work.
	ErrLocked = errors.New("its harness holds its sessions locked")
	// ErrCantStart means the node's runtime or harness is missing or too
	// old to start runs. The error says how to fix it.
	ErrCantStart = errors.New("can't start agents here")
	// ErrNotInstalled means a host lacks the harness: it isn't on the login
	// shell's PATH there. ErrNoHooks means it lacks attn's hooks in it, which
	// a run must report by. Each is ErrCantStart too.
	ErrNotInstalled = fmt.Errorf("%w: its harness isn't on the login PATH", ErrCantStart)
	ErrNoHooks      = fmt.Errorf("%w: its harness doesn't run attn's hooks", ErrCantStart)
	// ErrCantBegin means the harness can't begin a conversation under an id
	// the node chooses (RunSpec.Begin).
	ErrCantBegin = errors.New("its harness can't begin a conversation under a chosen id")
	// ErrInUse means the conversation a run would resume is open in another process,
	// and its harness has it in one at a time. The error says where, if the node
	// knows. It is no ErrCantStart: attn follows that one with how to resume by hand,
	// which here would open the conversation a second time.
	ErrInUse = errors.New("its conversation is open in another process")
	// ErrMayBeInUse means that the node can't tell whether it is, or that it is for a
	// moment more: a retry a little later may work. The error says which.
	ErrMayBeInUse = errors.New("its conversation may be open in another process")
	// ErrNoConversation means that the conversation a run would resume is gone, and
	// that its harness, asked for it, would begin another.
	ErrNoConversation = errors.New("its conversation is gone")
	// ErrNoHarness means a spec or query names a harness the node doesn't
	// run. The error names it.
	ErrNoHarness = errors.New("the node doesn't run that harness")
	// ErrExited means a started run ended before the node saw its process.
	ErrExited = errors.New("it exited as it started")
	// ErrNotExited means a process the node ended is still running: on a
	// restart, the old process outlived the new run's wait for it; or a
	// process End signalled outlived its wait.
	ErrNotExited = errors.New("it hasn't exited")
	// ErrMaybeHungUp means the runtime gave no answer in time as a restart hung up
	// the old process: that runs on, and may be hung up yet, the new one starting
	// then, or having given up.
	ErrMaybeHungUp = errors.New("it may be hung up yet")
	// ErrNoRun means the runtime holds no such run.
	ErrNoRun = errors.New("no such run")
	// ErrNoFolder means a run's folder isn't a folder there. The error
	// names it.
	ErrNoFolder = errors.New("its folder isn't there")
	// ErrNotAnswering means the call names a run on a held host
	// (Snapshot.Hosts) whose node isn't answering. Either nothing was sent,
	// or the stream dropped mid-call and the call may have arrived.
	ErrNotAnswering = errors.New("its host isn't answering")
	// ErrOlder means the host runs another version of attn, whose node doesn't
	// have the call.
	ErrOlder = errors.New("its host's attn doesn't have that yet")
	// ErrNotSearched means attn can't search the transcripts of a query's harness.
	// The error names it.
	ErrNotSearched = errors.New("attn can't search its harness's transcripts yet")
	// ErrTooLong means a transcript is too long to search in the time there is, as it
	// would be if it were searched again.
	ErrTooLong = errors.New("it is too long to search")
	// ErrAttached means a terminal shows the run, and someone may be typing
	// into it.
	ErrAttached = errors.New("a terminal shows it")
	// ErrNotReady means the harness isn't at its prompt taking a paste.
	ErrNotReady = errors.New("it isn't taking a paste")
	// ErrMaybeTyped means typing failed partway: the text may be in the
	// prompt, submitted or not.
	ErrMaybeTyped = errors.New("it may have been typed")
	// ErrNoEnter means the text may be in the prompt, and wasn't submitted: the
	// node saw something change as it typed, or couldn't tell.
	ErrNoEnter = errors.New("it may be at the prompt, with no Enter pressed")
	// ErrTyped means something may be typed at the prompt that wasn't sent, which
	// what attn types would go with; nothing was typed.
	ErrTyped = errors.New("something may be typed at its prompt")
	// ErrLeft means an earlier text may be at the prompt so, which this one would
	// have been submitted with; nothing was typed.
	ErrLeft = errors.New("an earlier text may be at its prompt")
	// ErrNotBegun means the run's conversation hasn't begun, and its harness's
	// queue takes no reply before it has.
	ErrNotBegun = errors.New("its conversation hasn't begun")
	// ErrHeld means the harness takes nothing from the conversation's queue until
	// you prompt it there, as after a turn you interrupted.
	ErrHeld = errors.New("its queue waits for a prompt of yours")
	// ErrSignedOut means the run's harness says that it isn't signed in there,
	// asked just now.
	ErrSignedOut = errors.New("its harness isn't signed in")
	// ErrNoEnv means the node can't read a process's starting environment,
	// so what moving it would leave behind is unknown.
	ErrNoEnv = errors.New("its environment can't be read")
	// ErrFollowed means the node's log follows another attn, which alone may
	// acknowledge it (Logged.Ack). The error names that attn.
	ErrFollowed = errors.New("the node follows another attn")
	// ErrBadPosition means a log read or ack names a place the log doesn't
	// hold: another epoch, a seq past the last, or no attn at all.
	ErrBadPosition = errors.New("no such place in the node's log")
	// ErrBadRecord means the control plane refused a host's record as
	// invalid, not because a write failed, so retrying it would fail again
	// (HostLogs.Refused).
	ErrBadRecord = errors.New("a record attn can't take")
)

// RunSpec is a run for a node to start: Harness in Dir with Args (the
// harness's arguments after its executable) and Env. ID names the run in the
// runtime. Resume resumes that conversation, keeping only the Args that suit
// a resume (no prompt, nothing naming another conversation). Begin instead
// starts a new conversation under that id, where the harness can
// (ErrCantBegin).
type RunSpec struct {
	ID      string
	Harness string
	Dir     string
	Args    []string
	Env     []string
	Resume  string
	Begin   string
	// Note is a line the run prints before it starts (the chief's desk says
	// why attn began or reloaded it); for a restart, once the old process has
	// exited.
	Note string `json:",omitempty"`
	// Hooks has a host's node first put attn's hooks in the harness, where
	// they aren't in it, as you said it may. This Mac's node puts none.
	Hooks bool `json:",omitempty"`
	// Create has a host's node make Dir, and its parents, where nothing is
	// there (ErrNoFolder where it can't). On this Mac Dir is made before the
	// node is asked.
	Create bool `json:",omitempty"`
	// Prompt is the first message of a run that begins a conversation, for its
	// harness to take as typed. It is no part of Args, which a resume carries:
	// a resume gives none. A harness attn gives no first message refuses the
	// run (NoPrompt).
	Prompt string `json:",omitempty"`
	// Typing has the runtime note whether something is typed at its prompt that
	// wasn't sent (Terminals.AtRest), as the chief's desk's is.
	Typing bool `json:",omitempty"`
}

// NoPrompt refuses a run with a Prompt, wrapping ErrCantStart, for a harness,
// called name, that attn gives no first message; nil for any other run.
func (r RunSpec) NoPrompt(name string) error {
	if r.Prompt == "" {
		return nil
	}
	return fmt.Errorf("%w: attn doesn't give %s a first message yet", ErrCantStart, name)
}

// RestartSpec starts a run again in its own place, usually resuming its
// conversation, replacing the process whose run key is Replace; the node ends
// that process first.
type RestartSpec struct {
	RunSpec
	Replace string
}

// Terminals is an extra interface of the node that hosts the chief's desk
// (only this Mac's node): when a terminal showing the run last had a key
// pressed (zero while none shows it), and a note on the run's status line
// wherever it shows ("" for none).
//
// The rest is for typing there with nobody asking, which must never go with
// words of yours. AtRest says why it could now (ErrAttached for a terminal in
// use, ErrTyped, ErrNotReady, ErrNoRun), nil where nothing does; SendAtRest
// types text between two such looks, its errors else those of Node.Send. Empty
// reports whether surely nothing is typed at the prompt of a run that last took
// one at prompted, with no key since; Answered takes in that what such a run
// asked was answered by since, so that the answer's keys count as no words.
type Terminals interface {
	LastKey(ctx context.Context, run string) (time.Time, error)
	Note(ctx context.Context, run, note string) error
	AtRest(ctx context.Context, run string, rest Rest) error
	SendAtRest(ctx context.Context, run, text string, rest Rest) error
	Empty(ctx context.Context, run string, prompted, since time.Time) (bool, error)
	Answered(ctx context.Context, run string, since time.Time) error
}

// Rest is what a run is at rest by: when its harness last took a prompt, as its
// hooks said (zero for never), and how long a terminal showing it has had no key.
type Rest struct {
	Prompted time.Time
	Quiet    time.Duration
}

// Carrier is an extra interface of a node that knows which of a harness's
// arguments a resume carries, so a caller can record only what a resume
// needs: never a positional prompt. Refuses says why the harness can't
// start with argv, in words naming the fix ("" when it can), and whether
// the node knows the harness.
type Carrier interface {
	Carried(harness string, argv []string) ([]string, bool)
	Refuses(harness string, argv []string) (string, bool)
}

// Looker is an extra interface of a node that observes anew when asked, for a
// caller about to end a run by what it does: Refresh is content with a look a
// moment old, in which a turn begun since doesn't show. Look returns once an
// observation that began after the call has ended, or with why harness couldn't
// be observed in it.
type Looker interface {
	Look(ctx context.Context, harness string) error
}

// Readier is an extra interface of a node that does ahead what can take a while of
// ending a run whose conversation goes on in a new process, so that nothing stands
// between the caller's last look at the run (Looker) and its end. Neither ends anything,
// and an error is why the run mustn't be ended: ErrInUse, ErrMayBeInUse, ErrNoConversation
// and ErrCantStart among them.
type Readier interface {
	// ReadyEnd is for End.
	ReadyEnd(ctx context.Context, run string) error
	// ReadyRestart returns what is left of Restart to do.
	ReadyRestart(ctx context.Context, spec RestartSpec) (restart func(context.Context) (Started, error), err error)
}

// Recaller is an extra interface of a node that can say, of a run whose runtime's
// server went before attn knew of a conversation there, whether it had one
// (model.HarnessFacts.IDAtPrompt).
type Recaller interface {
	Recall(ctx context.Context, run LostRun) (Recalled, error)
}

// LostRun is such a run of Harness: the key of its process (ProcessKey), "" where
// attn saw none, and what was kept of its arguments.
type LostRun struct {
	Harness string
	Key     string
	Args    []string
}

// Recalled is what a run that is gone left: the conversation it was on, "" for none;
// and whether it was started with a first prompt, which is known where the
// conversation isn't too.
type Recalled struct {
	Session  string
	Prompted bool
}

// Started is a run a node started: its run id, its key once the node has
// seen its process (empty until then), and the runtime server it started
// on, named as Hosting names it. With neither, the node's answer was lost,
// which says nothing of whether the run started. Says is a clause for the
// agent's card, of what a resume couldn't give it (harness.Command), or empty.
type Started struct {
	ID     string
	Key    string
	Server string
	Says   string `json:",omitempty"`
}

// Hosting is what a node's runtime hosts now: its server, by a name that
// lasts as long as that server runs and that no later server reuses (""
// while none answers), and the run ids it hosts. A run attn started that is
// missing ended on its own if its server still runs, or was lost with the
// server if that is gone (ServerGone).
type Hosting struct {
	Server string
	Runs   []string
}

// TranscriptQuery asks for a window of one conversation's transcript, or,
// with Item, of one piece of its background work. Before and After are node
// cursors and At a record's id, to read around (at most one is set), Limit
// caps the records, and Wait is how long an After read waits for something
// new.
type TranscriptQuery struct {
	Harness   string
	SessionID string
	Cwd       string
	Item      string
	Before    string
	After     string
	At        string
	Limit     int
	Wait      time.Duration
}

// SearchQuery searches the transcript of one conversation, or with Item of one
// piece of its background work, for Search's words, from its beginning or from
// After, the End of an earlier answer.
type SearchQuery struct {
	Harness   string
	SessionID string
	Cwd       string
	Item      string
	Search    string
	After     string
}

// WorkQuery asks for one conversation's background work. Since is when its
// current process began (zero for none): unfinished work started before then
// belonged to an earlier process (a resume, or a fork into a background job)
// and can't be running now.
type WorkQuery struct {
	Harness   string
	SessionID string
	Cwd       string
	Since     time.Time
}

// FactsQuery asks what one conversation says since Since, when you last
// looked at its agent (zero for its beginning).
type FactsQuery struct {
	Harness   string
	SessionID string
	Cwd       string
	Since     time.Time
}

// Node is one host's view of its runs.
type Node interface {
	// Info is the node's capability handshake.
	Info() Info
	// Snapshot is the node's current view. It returns copies.
	Snapshot() Snapshot
	// Changed is signalled after every observation attempt and when the
	// cadence changes. It coalesces: a slow reader sees one signal, never a
	// backlog.
	Changed() <-chan struct{}
	// SetWatched says whether a client is watching, which sets how often
	// the node observes.
	SetWatched(watched bool)
	// Ingest takes one hook event from this host. It never blocks on an
	// observation.
	Ingest(e model.HookEvent)
	// Refresh returns once the node has observed recently: at once if it
	// just did, otherwise after an attempt completes, or with ctx's error.
	Refresh(ctx context.Context) error
	// Process is the resource use of the run's process and its children,
	// read on demand; ErrNoProcess when none is live. Only an agent's detail
	// view asks, so nothing reads it while no one looks.
	Process(ctx context.Context, run string) (model.Process, error)
	// Transcript is a window of a conversation's records: its end, the
	// records before a cursor, or those after one, waiting up to q.Wait or
	// until ctx ends. No transcript found is Missing, not an error. Errors:
	// ErrBadCursor, ErrBusy and ErrLocked (as for Work and Facts).
	Transcript(ctx context.Context, q TranscriptQuery) (model.Transcript, error)
	// Search is the records of a conversation that hold every word of
	// q.Search, found in its transcript itself, tools' output included. It
	// answers with what it has, and More, once it has taken long enough. No
	// transcript found is Missing. Errors: ErrBadCursor, ErrBusy (as many
	// searches under way as the node runs at once), ErrLocked, ErrNotSearched,
	// ErrTooLong, and ErrOlder from a host whose attn doesn't have the call. None
	// holds the words.
	Search(ctx context.Context, q SearchQuery) (model.Matches, error)
	// Work is a conversation's background work, from its transcript and
	// what its harness keeps beside it. Unfinished work started since
	// q.Since reads as running whether the session lives or not; the caller
	// knows which. No transcript found is Missing.
	Work(ctx context.Context, q WorkQuery) (model.Work, error)
	// Facts is what a conversation says since q.Since, read without a
	// model: your last prompt and the harness's last words, whenever they
	// came, plus since q.Since its tool calls, edited files, commits and
	// linked pull requests. Never what a tool returned. No transcript found
	// is Missing, not an error.
	Facts(ctx context.Context, q FactsQuery) (model.Facts, error)
	// Start starts a run in the node's runtime and waits for its process to
	// show in an observation. It returns the run with its key; ErrExited if
	// the server says the run ended first; or the run without its key if
	// ctx ends first, including while the server doesn't answer or another
	// server answers instead. It is idempotent per run id. ErrCantStart when
	// the node can't start runs.
	Start(ctx context.Context, spec RunSpec) (Started, error)
	// Restart ends the harness in run spec.ID, whose process must be the
	// one spec.Replace names, and starts it again in the same run once that
	// process has exited, having quit where Stop would have it quit. A
	// terminal showing the run keeps showing it, and
	// the conversation is never in two processes at once. It then waits as
	// Start does. ErrNoRun when there is no such run or its process differs
	// (nothing is ended); ErrExited when the new harness exited before it
	// showed; ErrNotExited when the old process still runs then; ErrMaybeHungUp
	// when it may be hung up yet. ErrCantStart when the node can't start runs.
	Restart(ctx context.Context, spec RestartSpec) (Started, error)
	// End ends a harness process the node doesn't host (one you started in
	// your own terminal), by its run key. The pid and start time are checked
	// first so no other process is ever signalled. It sends the harness's
	// own end signal, as its terminal would (Claude's SIGTERM restores the
	// terminal's modes and saves the conversation), then waits as long as
	// the harness's shutdown may take. It returns nil once the process is
	// gone, including when it already was, so it can be retried;
	// ErrNotExited when it still runs, or the node can't tell; ErrNoRun for a
	// key that names no process.
	End(ctx context.Context, run string) error
	// LeftBehind names the variables in the run's starting environment that
	// env (what a run the node starts gets) lacks or sets differently: what
	// moving the run into the node's runtime leaves behind. It skips
	// per-terminal and per-shell variables, which no run started elsewhere
	// keeps, and those that tie it to the harness run that started it.
	// Values are compared, then dropped: never returned, kept or logged.
	// ErrNoProcess once the process has ended; ErrNoEnv when there is no
	// environment to read, which is never taken as an empty one.
	LeftBehind(ctx context.Context, run string, env []string) ([]string, error)
	// Send gives r to a run the runtime hosts (by run id), as a prompt of
	// yours. It pastes it at the run's prompt and presses Enter, only while no
	// terminal shows it and its harness takes a paste, or, for a harness that
	// keeps a queue of messages (harness.Queues), puts it there and waits, on
	// its own, for the harness to take it, taking it back when it doesn't in
	// QueueWait: Snapshot.Replies says how that ended. For one that takes a paste
	// while it asks something too (harness.Guards), it looks again before Enter,
	// and presses it only if nothing changed (else ErrNoEnter). ErrNoRun,
	// ErrAttached, ErrNotReady, ErrLeft, ErrNotBegun, ErrHeld and ErrSignedOut
	// send nothing; an error wrapping ErrMaybeTyped came after typing began, or left it unknown whether
	// the queue has it, which Snapshot.Replies then says too; any other error
	// sent nothing.
	Send(ctx context.Context, run string, r Reply) error
	// Stop sends a hangup to a run the runtime hosts (by run id), as a
	// closing terminal would. One whose harness quits on ctrl+c, ending what it
	// began (harness.Quits), is had to quit instead, and hung up only if it
	// doesn't: that takes a few seconds, which Stop doesn't wait out, and to be
	// asked again meanwhile changes nothing. A node that ends first leaves it
	// unfinished, so the caller asks until the run is gone. A run the runtime
	// doesn't host is nothing to stop; a server that doesn't answer is an
	// error, and the run may go on.
	Stop(ctx context.Context, run string) error
	// Hint sets hints[run] on each hosted run (by run id), shown where a
	// board would be, since the board's toasts are out of sight there: what
	// else needs you. An error means not all were taken (a run ended, say);
	// the caller sends them again.
	Hint(ctx context.Context, hints map[string]string) error
	// StatusLines applies the status_line setting and view from config.yaml
	// to every terminal showing a hosted run, as config.yaml changes; each
	// attach also sets its own. An error means not all were taken; the
	// caller sends them again.
	StatusLines(ctx context.Context, setting model.StatusLine, view model.View) error
	// Hosting is what the node's runtime hosts now; ErrCantStart when the
	// node has no runtime.
	Hosting(ctx context.Context) (Hosting, error)
	// ServerGone reports whether the runtime server named server (as
	// Hosting named it) no longer runs. Hosting alone can't say so: a server
	// too busy to answer in time is listed as none while its runs go on. It
	// checks the server's process directly; an error means it couldn't tell.
	// It tells the same of any other process, by its ServerName.
	ServerGone(server string) (bool, error)
	// EndIdle ends the runtime's server if it hosts nothing, and reports
	// whether it did. The server outlives its last run so that a missing
	// server means it was stopped and its runs lost; the control plane ends
	// it once it has recorded how its runs ended.
	EndIdle(ctx context.Context) (bool, error)
	// Interrupt stops the turn running in spec's conversation apart from
	// any client showing it, for a harness whose turns outlive their client
	// (OpenCode's server), and reports whether one was running.
	// ErrNoHarness for a harness that can't; ErrNoProcess when none of its
	// servers runs, so nothing was asked.
	Interrupt(ctx context.Context, spec InterruptSpec) (bool, error)
	// Run observes until ctx ends.
	Run(ctx context.Context) error
}

// InterruptSpec names a turn to stop: Session, a conversation of Harness.
// Run is its run's key, which a fleet routes by ("" for this Mac's).
type InterruptSpec struct {
	Harness string
	Session string
	Run     string `json:",omitempty"`
}

// Info is a node's capability handshake: its capabilities, and the
// harnesses it runs, each with its own.
type Info struct {
	ID           string
	Host         string
	Harnesses    []HarnessInfo
	Capabilities []string
}

// HarnessIDs is the ids of the node's harnesses, in order.
func (i Info) HarnessIDs() []string {
	ids := make([]string, 0, len(i.Harnesses))
	for _, h := range i.Harnesses {
		ids = append(ids, h.ID)
	}
	return ids
}

// Queues is the ids of those of the node's harnesses whose replies it puts on a
// queue.
func (i Info) Queues() []string { return i.having(model.CapQueue) }

// Replying is the ids of those of the node's harnesses whose agents it gives
// replies to.
func (i Info) Replying() []string { return i.having(model.CapReply) }

// having is the ids of those of the node's harnesses that have capability.
func (i Info) having(capability string) []string {
	var ids []string
	for _, h := range i.Harnesses {
		if slices.Contains(h.Capabilities, capability) {
			ids = append(ids, h.ID)
		}
	}
	return ids
}

// HarnessInfo is a harness a node runs: its id, its display name ("Claude
// Code"), and the parts of the harness interface its adapter implements
// ("hooks", "transcripts", "end", "quit", "arguments", "usage", "versions",
// "desk", "tokens", "served", "hosts_alone", "begin", "interrupt", "restart",
// "move", "reply", "queue"; see internal/harness).
type HarnessInfo struct {
	ID           string
	Name         string
	Capabilities []string
}

// Run is one process hosting an agent, as the node last saw it.
type Run struct {
	// Key names the run for good: pid plus kernel start time (ProcessKey),
	// or, for a run with no process of its own and PID zero, a harness id
	// prefixed bg: (a background job), opencode: (an OpenCode session) or
	// codex: (a thread Codex's server runs).
	Key string
	// Harness is the id of the run's harness.
	Harness   string
	PID       int
	StartedAt time.Time
	Kind      string
	Cwd       string
	Name      string
	// TTY is the run's controlling terminal, and Terminal the terminal app
	// it runs in, from its process ancestry; empty when unknown. For a run
	// shown by another process (Pane), they are that process's.
	TTY      string
	Terminal model.Terminal
	// TerminalID is the terminal app's own id for the run's tab, as its
	// hooks last said (iTerm2's session id). Empty until a hook says.
	TerminalID string
	// RunID is the runtime run id when the node hosts the run (attn new):
	// its process is the pane of that run's session in attn's tmux. Empty
	// for an adopted run.
	RunID string
	// Attached says a tmux client is attached to this hosted run's session
	// (attn attach), as of this observation. AttachedIn is where (a board's
	// tab, a board's split, or another terminal); empty when none is, or
	// when tmux didn't list its clients.
	Attached   bool
	AttachedIn model.Place
	// Pane is the process that shows this run when it isn't the run's own:
	// the interactive session a background job carries on from (Parked), or
	// a TUI showing this session among its tabs (OpenCode's, which may be
	// the pane of several runs). Zero for any other run.
	Pane Pane
	// Tab is the run's place among its Pane's tabs, for a TUI with several
	// (OpenCode's). Nil otherwise, including for a session shown alone.
	Tab          *model.Tab
	Conversation Conversation
	// Opening says the run has no conversation yet, and waits for you before it
	// opens one: a Codex that asks whether to trust its folder. The node shows
	// one it hosts alone, as nothing else says what such a process is.
	Opening  bool
	Activity model.Activity
	Because  model.Because
	Detail   string
	// ChangedAt is when the harness says the run entered its activity;
	// zero when it can't say.
	ChangedAt time.Time
	// TurnAt is when its newest turn began, for a harness none of whose hooks
	// tells of a beginning: a later one than at the look before is a turn that
	// may have begun and ended between the two. Zero for any other harness, and
	// for a turn from before the run came to its conversation.
	TurnAt time.Time `json:",omitzero"`
	// By is the source of the run's activity: its hooks, or the harness's
	// session listing.
	By By
	// Background says the run counts as running only because background
	// work it started goes on after its turn ended: agents or workflows (per
	// its hooks) or a shell command (per the harness's record).
	Background bool
	// Work counts the background work its conversation has running, by
	// kind. Zero when none runs or the node didn't read it; the node reads
	// it for running runs, and for every run while an unshown background job
	// is listed.
	Work model.WorkCounts
	// ShellLeft says the turn is done but a background shell command it
	// started still runs (Detail names it), so the run needs you while the
	// command goes on. It is set when the hooks end the turn while the
	// harness's record shows the command, when a compaction begun between
	// turns ends that way, or from the record alone if the hooks have said
	// nothing since the node started. A harness that reads its runs' work
	// itself (OpenCode's background subagents) sets it in its observation,
	// and that stands while the hooks leave the turn done.
	ShellLeft bool
	// Unsure says the last look couldn't see all that the run does, so that some
	// of it is as an earlier one had it: reason enough not to end it unasked.
	Unsure bool `json:",omitempty"`
	// Version is the harness version the process runs, as the harness
	// records it; empty when unknown.
	Version string
	// Args is the subset of the process's start arguments a resume of its
	// conversation carries, read when the node first saw an interactive run
	// it doesn't host, or later where they read as empty then. ArgsRead says
	// they were read (Args may be empty). A prompt among them is dropped,
	// never kept.
	Args     []string
	ArgsRead bool
	// CantMove is why the node can't move the run into its runtime, by those
	// arguments (harness.Moves); "" for a run it can, or doesn't know of.
	CantMove string
	// StartedBy is the run whose conversation started this background job
	// (claude --bg); empty for any other run.
	StartedBy string
	// Pending is what the run asks you for, as its hooks said.
	Pending model.Pending
	// HeardAt is when the run's hooks last reported; zero if never.
	HeardAt time.Time
	// Host is the run's host by its config.yaml name, set by a node that
	// holds other hosts; empty for the node's own runs. A node never sets it
	// on its own runs: a remote node's word on where it is isn't trusted.
	Host string
}

// By is a source of a run's activity.
type By string

const (
	// ByPoll is the harness's session listing, which the node polls.
	ByPoll By = "poll"
	// ByHook is the run's hooks.
	ByHook By = "hook"
)

// Prompt is a prompt a run's hooks said it submitted, or its harness's record of
// one that attn typed (harness.Guards): its model.PromptHash (empty when an older
// attn's hook didn't say) and when the hook ran, or the node read it.
type Prompt struct {
	Hash string
	At   time.Time
}

// QueueWait is how long the node leaves a reply on a harness's queue before it
// takes it back.
const QueueWait = 30 * time.Second

// Reply is a reply for a run: its text, and ID, the sender's own for it, by which
// Snapshot.Replies says how it ended.
type Reply struct{ ID, Text string }

// ReplyEnd is how the reply that Send was given under ID ended, where the run's
// harness keeps a queue.
type ReplyEnd struct {
	ID  string
	How ReplyOutcome
	// TakenAt is when the harness took it, as its hook says, for ReplyTaken: by
	// the node's own clock, which on another host may be minutes from this Mac's.
	TakenAt time.Time
}

// ReplyOutcome is how a reply for a harness's queue ended.
type ReplyOutcome string

const (
	// ReplyUnsent: it was never put there, which its Send says too, with why,
	// unless the answer was lost.
	ReplyUnsent ReplyOutcome = "unsent"
	// ReplyTaken: the harness's hooks said it took it.
	ReplyTaken ReplyOutcome = "taken"
	// ReplyNotTaken: it was still on the queue after QueueWait, and is off it.
	ReplyNotTaken ReplyOutcome = "not_taken"
	// ReplyPassed: the harness took another prompt first, and it is off the queue.
	ReplyPassed ReplyOutcome = "passed"
	// ReplyUntold: it left the queue, and no hook said that the harness took it.
	ReplyUntold ReplyOutcome = "untold"
	// ReplyStuck: the node couldn't take it back, so the harness may still take
	// it. The node goes on trying.
	ReplyStuck ReplyOutcome = "stuck"
)

// Pane is the process that shows a run whose own process no terminal shows.
// For Claude Code, it is an interactive session parked on a background job:
// pressing ← at the prompt forks the conversation into a background job that
// carries it on, while the session's process stays in its terminal showing
// that job. Claude stops listing the session then, though its process lives.
// For OpenCode, it is the TUI showing a session among its tabs, whose
// sessions run in OpenCode's server; only its pid and start are set.
type Pane struct {
	// Key is the session's run key (pid plus kernel start time), PID its
	// pid and StartedAt that start time.
	Key       string
	PID       int
	StartedAt time.Time
	// SessionID is the conversation it parked, which the job forked.
	SessionID string
	// RunID, Attached and AttachedIn are as for a hosted Run, for the
	// session's runtime run, which shows the job. Each is empty when the
	// node doesn't host the session.
	RunID      string
	Attached   bool
	AttachedIn model.Place
	// Screen says the pane shows this run on its screen, not only among its
	// tabs, so a hosted pane is this run's (OpenCode's TUI).
	Screen bool `json:",omitempty"`
}

// Conversation is the run's current conversation. Title is empty until the
// harness titles it, and Model (the model of its last response) until it has
// one. Spent is what it has spent, its subagents included, as the harness
// records it; nil for a harness that records none.
type Conversation struct {
	SessionID string
	Title     string
	Model     string
	Context   Context
	Spent     *model.Spent
}

// Context is how much of its context window the last response read: Tokens
// of a Window-token window. Each is zero when unknown: Tokens before the
// first response and after a compaction until the next; Window for a model
// the node can't size.
type Context struct {
	Tokens int64
	Window int64
}

// Health is how the node's observations are going: how often it observes,
// and how each harness's observations are going.
type Health struct {
	Interval  time.Duration
	Harnesses []HarnessHealth
}

// Harness is the health of harness id, zero when the node doesn't run it.
func (h Health) Harness(id string) HarnessHealth {
	for _, hh := range h.Harnesses {
		if hh.Harness == id {
			return hh
		}
	}
	return HarnessHealth{}
}

// HarnessHealth is how the node's observations of one harness are going.
type HarnessHealth struct {
	// Harness is the harness's id.
	Harness             string
	LastDuration        time.Duration
	LastAttempt         time.Time
	LastSuccess         time.Time
	FailingSince        time.Time
	ConsecutiveFailures int
	Skipped             int
	Ignored             int
	LastError           string
	// Unseen says that the harness may have runs from before the node began that
	// it hasn't been able to see since, so one missing hasn't ended by that.
	Unseen bool `json:",omitempty"`
	// WarmingUntil is when the harness, which can't be observed yet as it
	// last said (LastError), expects to be; zero for one that has been, that
	// failed, or that doesn't say. Warming says it still may: that time, and
	// the next observation after it, isn't long past. Only then is a harness
	// never observed a wait and not a problem.
	WarmingUntil time.Time
	Warming      bool
	// Path is the harness executable the node observes and starts runs
	// with, and Version its installed version; each empty when unknown.
	// ServerVersion is the version of its running server, for a harness
	// whose sessions live in one; "" while none reports.
	Path          string
	Version       string
	ServerVersion string `json:",omitempty"`
	// Stale says the last success is too old to stand for the present, or
	// every attempt so far has failed. The node then reports the harness's
	// runs as unknown and the control plane stops trusting them. Only the
	// node judges this, so the two never disagree.
	Stale bool
	// Hooks is how the harness's hooks are reaching the node.
	Hooks model.Hooks
	// Usage is how the harness account's usage numbers are reaching the
	// node.
	Usage model.UsageSource
	// SignedIn is whether the harness says it is signed in, and Method how
	// (Claude's claude.ai or console); nil where the node doesn't ask (a
	// host's node alone does) or couldn't read the answer.
	SignedIn *bool
	Method   string
	// Accounts is which accounts a harness that works through any it is
	// given has connected, asked as SignedIn is, which then says whether it
	// has a model to run; nil for any other harness, or unknown.
	Accounts *model.HostAccounts `json:",omitempty"`
}

// Missing reports whether the node looked for the harness and found none
// installed, which is no failure of its own.
func (hh HarnessHealth) Missing() bool { return !hh.LastSuccess.IsZero() && hh.Path == "" }

// Snapshot is a node's runs and health at one moment.
type Snapshot struct {
	Runs   []Run
	Health Health
	// Exits is how the processes the hooks reported ending ended, by run
	// key, live or gone.
	Exits map[string]model.Exit
	// Usage is the usage limits of each account the node's sessions draw on,
	// one per harness that meters its use, as last read: a window whose
	// number is over has none.
	Usage []model.AccountUsage
	// Prompts are each run's recently submitted prompts, by run key, oldest
	// first; they confirm a reply typed into it.
	Prompts map[string][]Prompt
	// Replies are how the replies for a harness's queue ended, by the key of the
	// run each was for, oldest first, each kept for a day, the newest of them.
	Replies map[string][]ReplyEnd
	// Unseen is the runs, by key, that a node with a log had before it began and
	// hasn't seen since, while their harness has some it can't see
	// (HarnessHealth.Unseen): none is in Runs, and none has ended by that.
	Unseen []string `json:",omitempty"`
	// Hosts is what a node holding other hosts says of each; empty for any
	// other node.
	Hosts []Host
	// Log is the log record this view matches (Logged). A node logs before
	// it answers, so the view is never ahead of its log. Zero for a node
	// without a log.
	Log Position
}

// Host is another host a node holds, by name, and how its node is answering.
// While answering, Since is when it began and its runs are in the snapshot;
// otherwise Since is when it stopped (or when attn began trying), Why says
// why, and none of its runs are shown. Stale says it answers without a view
// fit to judge any of its runs: too old (HarnessHealth.Stale, which reports
// them as unknown) or none yet, before its first observation; StaleIn lists
// the harnesses that holds for, one failing beside others that don't.
// Harnesses lists its node's harness ids from the handshake while it answers;
// its runs may name only these. Queues lists those whose replies the node puts
// on a queue (harness.Queues), and Replying all those it gives replies to, from
// the handshake too. Hooked lists those that run attn's hooks, as its node last
// said, while it answers, and Unhooked how the hooks stand in those that they are
// in and that don't run them (Health.Unhooked). Log is the host's log position its runs are at while it
// answers, with every earlier record already handed to the control plane
// (HostLogs); zero for a node without a log. Unseen is Snapshot.Unseen of its
// node. ReadAt is when the Mac read the view its runs come from, by its
// wall clock, while it answers: a view held with nothing newer read (its
// machine paused, or the Mac asleep, until the stream drops) keeps it; zero
// for a view read as the snapshot is taken. Provider is a provider host's
// provider, by config.yaml's name for it, Machine its machine as that
// provider last said, and MachineSince since when, by the Mac's clock; all
// three are empty for any other host.
type Host struct {
	Name         string
	Answering    bool
	Since        time.Time
	Why          string
	Stale        bool
	StaleIn      []string
	Harnesses    []string
	Queues       []string
	Replying     []string
	Hooked       []string
	Unhooked     map[string]model.Hooks
	Unseen       []string
	Log          Position
	ReadAt       time.Time
	Provider     string
	Machine      model.MachineState
	MachineSince time.Time
}

// HookedIn lists the ids of h's harnesses that run attn's hooks.
func (h Health) HookedIn() []string {
	var ids []string
	for _, hh := range h.Harnesses {
		if hh.Hooks.Installed {
			ids = append(ids, hh.Harness)
		}
	}
	return ids
}

// Unhooked is how attn's hooks stand in each of h's harnesses, by id, that they
// are in and that doesn't run them: waiting for you, or unsure.
func (h Health) Unhooked() map[string]model.Hooks {
	stand := map[string]model.Hooks{}
	for _, hh := range h.Harnesses {
		if !hh.Hooks.Installed && (hh.Hooks.Waiting != "" || hh.Hooks.Unsure != "") {
			stand[hh.Harness] = model.Hooks{Waiting: hh.Hooks.Waiting, Unsure: hh.Hooks.Unsure}
		}
	}
	return stand
}

// Stale reports whether h gives no view fit to judge any run by: every
// harness's is StaleIn. A node logs no view while it holds.
func Stale(h Health) bool { return len(StaleIn(h)) == len(h.Harnesses) }

// StaleIn lists the ids of h's harnesses whose runs its view isn't fit to
// judge: too old, or none yet before the first observation (a just-started
// node answers at once with no runs, and OpenCode's come later still). The
// other harnesses' runs are judged meanwhile.
func StaleIn(h Health) []string {
	var ids []string
	for _, hh := range h.Harnesses {
		if hh.Stale || hh.LastSuccess.IsZero() {
			ids = append(ids, hh.Harness)
		}
	}
	return ids
}

// StaleFor reports whether what h shows of harness's runs stands for no
// change.
func (h Host) StaleFor(harness string) bool { return h.Stale || slices.Contains(h.StaleIn, harness) }

// Logged is a node that keeps an on-disk log of each change it observes,
// numbered (node, epoch, seq): a served node (internal/node/nodelog), and a
// remote node, which forwards to it. The control plane reads after the last
// record it committed and acknowledges what it committed, so what a host's
// runs did while its stream was down arrives exactly once. Reading
// acknowledges nothing.
type Logged interface {
	// LogInfo is where the log stands.
	LogInfo() LogInfo
	// ReadLog is a page of the log: the records after q.After, oldest first,
	// at most q.Limit, plus, with q.View, the view they apply to. A place the
	// log no longer holds (another epoch, or a seq behind its base) gets the
	// view the log can give and the gap. ErrBadPosition for a seq past the
	// last record.
	ReadLog(ctx context.Context, q LogQuery) (Page, error)
	// Ack acknowledges the log through a.Seq for the attn a.By names. The
	// node drops what was acknowledged and follows the first attn to
	// acknowledge, refusing any other (ErrFollowed). ErrBadPosition for
	// another epoch or a seq past the last record.
	Ack(ctx context.Context, a Ack) error
}

// LogInfo is where a node's log stands: its epoch, the first and last
// records it keeps (0 for none), the last acknowledged, and the attn it
// follows (empty until one acknowledges).
type LogInfo struct {
	Epoch   string
	First   uint64
	Last    uint64
	Acked   uint64
	Follows string
}

// LogQuery asks for Epoch's records (the log's own epoch when empty) after
// After, at most Limit (0 for none), and with View the view at After.
type LogQuery struct {
	Epoch string
	After uint64
	Limit int
	View  bool
}

// Page is a page of a node's log. Records are Epoch's, oldest first, each a
// Record as raw JSON so one unreadable record can be skipped alone; More says
// others follow. View is set when asked for, or when the log no longer holds
// the place asked (its base passed it, or another epoch); it is nil at an
// epoch's start, before anything was logged. Gap says what the reader
// missed.
type Page struct {
	Epoch   string
	View    *View
	Records []json.RawMessage
	More    bool
	Gap     *Gap
}

// Record is one change a node observed: its seq, the node's clock when
// taken, each run that appeared or changed (whole, minus what a permission
// request asks for, since the log is on disk), each run that went (by key),
// and the exits its hooks reported for either. A log's first record is the
// node's whole view. Unseen is the harnesses, by id, whose runs the node
// hasn't read since the log began, so that their absence says nothing. Gap
// says the node couldn't log for a while before it.
type Record struct {
	Seq    uint64
	At     time.Time
	Runs   []Run
	Gone   []string
	Exits  map[string]model.Exit
	Unseen []string `json:",omitempty"`
	Gap    *Gap
}

// View is a node's runs as its log has them through record Seq, taken at
// At: each run as the last record holding it showed it, sorted by key, and
// their exits, and the harnesses not seen through it (Record.Unseen).
type View struct {
	Seq    uint64
	At     time.Time
	Runs   []Run
	Exits  map[string]model.Exit
	Unseen []string `json:",omitempty"`
}

// Fold returns v with r applied: r's runs replace theirs, gone runs are
// removed, and exits are kept only for runs still in the view. v is not
// modified.
func (v View) Fold(r Record) View {
	runs := make(map[string]Run, len(v.Runs)+len(r.Runs))
	for _, run := range v.Runs {
		runs[run.Key] = run
	}
	for _, run := range r.Runs {
		runs[run.Key] = run
	}
	for _, key := range r.Gone {
		delete(runs, key)
	}
	out := View{Seq: r.Seq, At: r.At, Runs: make([]Run, 0, len(runs)), Exits: map[string]model.Exit{}, Unseen: r.Unseen}
	for _, key := range slices.Sorted(maps.Keys(runs)) {
		out.Runs = append(out.Runs, runs[key])
	}
	for _, exits := range []map[string]model.Exit{v.Exits, r.Exits} {
		for key, exit := range exits {
			if _, live := runs[key]; live {
				out.Exits[key] = exit
			}
		}
	}
	return out
}

// Gap is records a log reader can't have and must take the view after
// instead: their time span, how many (where known), and why (log over its
// cap, log begun anew, a failed write, a skipped record).
type Gap struct {
	From    time.Time
	To      time.Time
	Records int
	Why     string
}

// Ack acknowledges a node's log through record Seq of Epoch, for the attn By
// names ("c-" and 12 hex characters).
type Ack struct {
	By    string
	Epoch string
	Seq   uint64
}

// Position is a record of a node's log: node id, epoch, seq, and when the
// control plane dates it.
type Position struct {
	Node  string
	Epoch string
	Seq   uint64
	At    time.Time
}

// HostRecord is a host's log record as a node holding hosts hands it to the
// control plane: the host's runs after it (keys prefixed as in the
// snapshot), its exits, and its position, dated by the node's clock less the
// measured skew. Base marks the view at the committed position, read when
// the host's stream came back; later records are judged against it, and it
// writes nothing itself. Rewound says the host's log is behind the committed
// position in its epoch (it lost records, e.g. a restored disk), so this
// position replaces the committed one though it lies before it. Harnesses
// lists the host node's harness ids from its handshake, Hooked those that
// run attn's hooks, as its node last said, and StaleIn those the log hadn't
// seen by this record, whose runs it says nothing of.
type HostRecord struct {
	Host      string
	Harnesses []string
	Hooked    []string
	StaleIn   []string
	Position  Position
	Base      bool
	Rewound   bool
	Runs      []Run
	Exits     map[string]model.Exit
}

// HostLogs is a node holding hosts whose logs it reads (internal/node/fleet).
// The control plane takes each host's records before reading the snapshot,
// which shows a host's runs only once every earlier record is taken.
type HostLogs interface {
	// Pending is the records not yet taken, each host's oldest first.
	Pending() []HostRecord
	// Took says the control plane committed host's record seq, or skipped
	// it as one it already had.
	Took(host string, seq uint64)
	// Refused says the control plane couldn't commit host's record seq. A
	// record refused as invalid (ErrBadRecord) is skipped at once, any other
	// after its third failure, as a gap, so no record holds a host back for
	// good.
	Refused(host string, seq uint64, err error)
	// Committed is the control plane's position in each host's log, by
	// host, which the node acknowledges to each host.
	Committed(positions map[string]Position)
}

// ProcessKey names one process for good: its pid plus the kernel's start
// time for it. It is the run key of every run with its own process, and how
// a hook names its ancestor processes.
func ProcessKey(pid int, start time.Time) string {
	return "pid:" + strconv.Itoa(pid) + ":" + strconv.FormatInt(start.UnixMicro(), 10)
}

// ParseProcessKey parses a ProcessKey key; ok is false for any other key
// (a background job's).
func ParseProcessKey(key string) (pid int, start time.Time, ok bool) {
	rest, found := strings.CutPrefix(key, "pid:")
	p, us, sep := strings.Cut(rest, ":")
	pid, perr := strconv.Atoi(p)
	micro, uerr := strconv.ParseInt(us, 10, 64)
	if !found || !sep || perr != nil || uerr != nil || pid <= 0 {
		return 0, time.Time{}, false
	}
	return pid, time.UnixMicro(micro), true
}

// ServerName is the name of process pid, begun at start, for ServerGone: its
// pid and the second after that start, by which it had begun however the
// node's clock rounds it (Linux counts starts from a boot time it measures).
func ServerName(pid int, start time.Time) string {
	return strconv.Itoa(pid) + "@" + strconv.FormatInt(start.Unix()+1, 10)
}

// OnHost is a host node's run key or run id as a node holding that host
// names it: prefixed with the host's name and "/", which no run key
// contains.
func OnHost(host, key string) string { return host + "/" + key }

// Parked reports whether r is a background job that another process's
// session parked and shows as its pane (Claude's parked session). A run shown
// by another process for other reasons (an OpenCode session in its TUI) is
// not parked.
func (r Run) Parked() bool { return r.Kind == model.KindBackground && r.Pane.Key != "" }

// Process is the key of the harness's own process that shows r: r's own, or,
// for a run with none, that of the client showing it on its screen, as
// OpenCode's TUI does; "" for none.
func (r Run) Process() string {
	switch {
	case r.PID != 0:
		return r.Key
	case r.Pane.Screen:
		return r.Pane.Key
	}
	return ""
}
