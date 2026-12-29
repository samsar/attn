// Package harness defines what a node needs of an agent CLI (a harness) to
// show its sessions, start, resume and end them, and count their usage: a
// core every harness implements, plus optional parts found by type
// assertion and listed as capabilities. Adapters such as
// internal/adapter/claude implement it.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/procutil"
)

// Harness is the core every harness implements.
type Harness interface {
	// ID names the harness in the node contract (RunSpec.Harness, Run.Harness).
	ID() string
	// Name is the display name, such as "Claude Code".
	Name() string
	// Observe looks at the harness's sessions once. An error means nothing in
	// the observation is usable.
	Observe(ctx context.Context) (Observation, error)
	// Launch returns the command that starts a run as spec says. An error wraps
	// node.ErrCantStart when the harness isn't installed, or node.ErrCantBegin
	// when it can't begin a conversation under spec's id.
	Launch(spec node.RunSpec) (Command, error)
	// Matches reports whether argv, a process's command line, runs the harness.
	Matches(argv []string) bool
}

// NotYet is returned by an observation the harness can't make yet, such as
// OpenCode before its plugins have reported. It is neither success nor
// failure: the node keeps no view of the harness's runs, and judges none of
// them, until an observation succeeds. Until is when one is expected to, for
// a wait that begins as attn starts; zero where nothing says.
type NotYet struct {
	Why   string
	Until time.Time
}

func (e *NotYet) Error() string { return e.Why }

// Observation is one look at a harness's sessions. Skipped counts entries
// it couldn't key or decode, Ignored sessions it doesn't show, and Path is
// the executable used, which the node also starts runs with. Exits says how
// runs that an earlier look showed ended, by run key, when the harness
// knows.
type Observation struct {
	Runs    []node.Run
	Skipped int
	Ignored int
	Path    string
	Exits   map[string]model.Exit
	// Stopped is when a subagent's last turn ended, by its id, for a harness
	// whose hooks don't say so of one cut short. It ends the requests the
	// subagent Held until then.
	Stopped map[string]time.Time
	// Unseen says that what a process of the harness runs couldn't be told, and
	// hasn't been since the harness was first observed. A run from before then
	// that Runs doesn't have may be one of its, and so can't be said to have
	// ended.
	Unseen bool
	// Due is when the harness should be observed again, later than this look,
	// if no observation comes sooner; zero for no such time.
	Due time.Time
	// ServerVersion is the version of the harness's running server, for a
	// harness whose sessions live in one (OpenCode's); "" while none reports.
	ServerVersion string
}

// Command is a run's command line, executable first, and its environment.
type Command struct {
	Argv []string
	Env  []string
	// Says is what the agent's card says beside that it is back, a clause, where the
	// command can't give a resume all that its session had; "" for nothing.
	Says string
}

// Hooked is a harness whose hooks report events to the node.
type Hooked interface {
	// Interpret says what e, one of the harness's hook events, means for its
	// run. It must be a pure function of e.
	Interpret(e model.HookEvent) Signal
	// HooksInstalled reports whether the harness's settings run attn's hooks.
	HooksInstalled() bool
	// Recheck makes the next observation look at run key afresh. It is safe to
	// call during an observation.
	Recheck(key string)
	// Rules says how the node merges hook events with observations.
	Rules() Rules
}

// Approved is a Hooked harness that runs no hook until you approve it.
type Approved interface {
	// HooksWaiting is what you do before the harness runs attn's hooks, which
	// are in it; "" where it runs them or has none. HooksInstalled is false
	// while they wait.
	HooksWaiting() string
	// HooksUnsure is why nothing tells that the harness runs attn's hooks, which
	// are in it, and what to do; "" where it does, where they wait for you, and
	// where it has none.
	HooksUnsure() string
}

// Rules says how a node merges what a harness's hooks say with what its
// observations show. Each flag is false for a harness that doesn't behave
// as it says.
type Rules struct {
	// ByProcess means hooks run in a descendant of the run's process (Claude),
	// so an event is matched to its run by process ancestry before session,
	// and its environment says where the run is. Otherwise (OpenCode, whose
	// hooks run in its server) events match by session alone.
	ByProcess bool
	// NeverBySession, beside ByProcess, means an event whose walk names no run
	// is nobody's, however short the walk. Otherwise one whose walk stopped
	// short, as when the harness exited while its hook ran, goes by its
	// session. It is for a harness that can also run hooks in a shared server,
	// which is no run's process: that walk is as short, its session may be on
	// show in another process too, and its environment, terminal id included,
	// can be another terminal's. attn hook must then name the process that ran
	// it and none above (ranBy, in cmd's hookIntakes), since the run may itself
	// have started that server.
	NeverBySession bool
	// RecordsWaits means the harness's record shows every wait on the user
	// (Claude's registry), so a request the record stops showing was settled
	// without the user. Otherwise a request stands until its reply, the turn's
	// end, or a newer record. With RecordsTurns too, a wait it shows stands over
	// any hook, unless the look that shows it began before the hook's event.
	RecordsWaits bool
	// ExitsAfter means the harness drops a session from its listing before
	// its hooks report the exit (Claude runs SessionEnd afterwards), so the
	// node holds the run for a few seconds to learn its exit. Otherwise the
	// harness reports exits itself (Observation.Exits).
	ExitsAfter bool
	// RecordsTurns means the harness's record says when each turn begins and
	// ends (Codex's rollouts), so a run whose hooks go quiet goes by it.
	// Otherwise nothing is known of what such a run does. For what it adds to
	// RecordsWaits, see there.
	RecordsTurns bool
	// RecordsWork means a run that the harness's record shows running for its
	// background work alone (node.Run.Background) is at work, as when a subagent
	// goes on after its turn. Otherwise (Claude) only a shell command is left of
	// the turn, which is done.
	RecordsWork bool
	// NamesQueued means its hooks name each prompt it takes off its queue
	// (Queues) by the id it was put there under (model.HookEvent.Queued), and no
	// other event says that it took one. Otherwise a prompt event says so, by the
	// hash of the prompt's words.
	NamesQueued bool
}

// Listens is a harness that hears each of its hook events before the node
// links it to a run, and knows the sessions that are no run by design.
type Listens interface {
	// Take receives e before the node links it to a run. It keeps the
	// harness's own reports and returns false for them; any other event it
	// returns as the node should link it (a subagent's as its root's, with
	// Subagent set). Taking a returned event again changes nothing.
	Take(e model.HookEvent) (model.HookEvent, bool)
	// Shows reports whether one of its processes shows session, or did at the
	// last observation. An event of a session none shows (opencode run) has no
	// run by design.
	Shows(session string) bool
}

// Reported is a harness whose hooks also report which of its processes
// show and run which sessions (OpenCode's TUI and server plugins).
type Reported interface {
	Listens
	// Reporting counts its reporting processes alive at the last look.
	Reporting() model.Reporting
}

// Served is a harness whose sessions run in one shared server process rather
// than in the process that shows each: all of them (OpenCode), or those that
// have no process of their own (Codex).
type Served interface {
	// Server returns the pid and start of the server that runs session, as
	// last seen; ok is false when it knows of none.
	Server(session string) (pid int, start time.Time, ok bool)
}

// HostsAlone is a Served harness that runs each session attn hosts in that
// session's own process (Codex): its turn ends with it, and none goes on in a
// server. One without it goes on there.
type HostsAlone interface {
	HostsAlone()
}

// Transcripts reads a harness's transcripts and the background work each
// conversation started.
type Transcripts interface {
	Read(ctx context.Context, q node.TranscriptQuery) (model.Transcript, error)
	// Running counts the conversation's background work in the process that
	// began at q.Since, by kind (jobs excepted), and returns the ids of the
	// jobs it started.
	Running(q node.WorkQuery) (model.WorkCounts, []string)
	// KeepWork keeps the read state of at least n conversations, so the next
	// poll reads on from where this one stopped.
	KeepWork(n int)
	Work(ctx context.Context, q node.WorkQuery) (model.Work, error)
	// Facts is what a conversation says since q.Since, as node.Node's Facts.
	Facts(ctx context.Context, q node.FactsQuery) (model.Facts, error)
}

// Finds is a harness whose transcripts attn can search (Transcripts). A search
// of another's is refused (node.ErrNotSearched).
type Finds interface {
	// Search is the records that hold every word of q.Search, as node.Node's.
	Search(ctx context.Context, q node.SearchQuery) (model.Matches, error)
}

// Ending is a harness whose processes the node can end when it doesn't
// host them (node.Node's End).
type Ending interface {
	// End returns the signal that asks a harness process to end as if its
	// terminal closed (so it restores the terminal's modes), and how long its
	// shutdown may take.
	End() (syscall.Signal, time.Duration)
}

// Quits is a harness whose runs in the node's runtime end on ctrl+c, as you
// would end them there, rather than on a hangup alone: quitting, it ends the
// commands it began, which a hangup leaves running.
type Quits interface{ Quits() }

// Deletes is a harness that deletes a conversation's transcript once it has
// gone unused for a while (Claude Code), so attn keeps copies of them
// (internal/transcripts). It isn't a capability: only this machine's daemon uses it.
type Deletes interface {
	// Retention returns how long the harness keeps an unused transcript.
	// folders are those its agents work in, whose settings may say.
	Retention(folders []string) Retention
	// TranscriptFile finds the transcript of session, an agent's in cwd; one
	// with no Path when the harness has none.
	TranscriptFile(cwd, session string) (TranscriptFile, error)
	// PutBack makes session's transcript in dir, a folder TranscriptFile
	// named, of what write writes. It appears whole or not at all, and is
	// false, changing nothing, when one is there already.
	PutBack(dir, session string, write func(io.Writer) error) (bool, error)
	// DropLeftover removes what a PutBack that was cut short left in dir.
	DropLeftover(dir, session string) error
	// ReadCopies has a read of a transcript the harness no longer has read
	// the copy that copyOf returns, one with no Path when there is none.
	ReadCopies(copyOf func(session string) (TranscriptCopy, error))
}

// Retention is how long a harness keeps an unused transcript: Days, whether
// a setting says so (Set), and the settings files it couldn't be read from.
type Retention struct {
	Days       int
	Set        bool
	Unreadable []string
}

// TranscriptFile is a transcript as it stands on disk; Dir is its folder's
// name among those the harness keeps transcripts in.
type TranscriptFile struct {
	Path    string
	Dir     string
	Size    int64
	ModTime time.Time
}

// TranscriptCopy is attn's copy of a transcript the harness deleted, ready
// to read at Path: made at KeptAt, the deletion found at DeletedAt.
type TranscriptCopy struct {
	Path      string
	KeptAt    time.Time
	DeletedAt time.Time
}

// Searched is a harness whose conversations' words attn indexes, to find one
// by what was said in it (internal/search). It isn't a capability of the
// harness's: a node that gives them says so of itself (model.CapSaid).
type Searched interface {
	// Conversations lists the transcripts the harness has now, one per
	// conversation, without those attn doesn't index where that is known. With an
	// error, those it lists may not be all: ErrNoTranscripts where nothing says
	// which there are. One that can't be read is listed, for ReadSaid to fail on:
	// it holds up no other.
	Conversations() ([]Spoken, error)
	// Subagents lists the transcripts of the subagents that c, one of
	// Conversations', ran.
	Subagents(c Spoken) ([]Spoken, error)
	// ReadSaid reads what was said in s from offset from, where a line starts,
	// giving it to take in parts as it goes. From past the start it takes the
	// conversation's folder, and whether it is left out, as read before: until
	// a part gave the folder or is Placed, read from 0. It stops at the last whole line, at
	// a part that leaves the conversation out, or with take's error, and fails
	// with ErrPlaceNotOfFile when the file is no longer the one s describes, or
	// with ErrTakenBack, before any part, when some of what was said before from
	// has been taken back since. Of a subagent it reads the report alone, whatever
	// from is, in one part. Errors name no path.
	ReadSaid(ctx context.Context, s Spoken, from int64, take func(SaidPart) error) error
	// ReadSaidCopy is ReadSaid of a conversation's transcript that r gives, a
	// copy of one the harness deleted, already read as far as from.
	ReadSaidCopy(ctx context.Context, r io.Reader, from int64, take func(SaidPart) error) error
}

// What Searched lists and reads, as a node gives them too (node.Speaks).
type (
	Spoken   = node.Spoken
	SaidPart = node.SaidPart
	Said     = node.Said
)

// ErrNoTranscripts means that nothing says which conversations a harness has: it
// keeps none here, or where it keeps them is gone. None is taken to be deleted.
var ErrNoTranscripts = errors.New("it keeps no conversations here")

// DeletedByYou is a Searched harness that deletes a conversation only when you do,
// so one it no longer lists leaves attn's index. What was said in another's stays
// there, as in those Claude Code deletes by their age.
type DeletedByYou interface{ DeletedByYou() bool }

// Begins is a harness that begins a conversation under an id the node
// mints (node.RunSpec.Begin), so a run is on the board before its first
// prompt.
type Begins interface {
	// NewSession mints a conversation id in the harness's own shape.
	NewSession() string
}

// Interrupts is a harness whose turns run apart from the client that shows
// them, and that can stop one there.
type Interrupts interface {
	// Interrupt stops conversation session's turn, reporting whether one was
	// running. node.ErrNoProcess means no process that could hold the turn
	// runs, and nothing was asked.
	Interrupt(ctx context.Context, session string) (bool, error)
}

// Readies is a harness the node readies before each start in its runtime, such
// as a shared server its runs connect to, and before it ends a run there to start
// it again, unless the harness has a look of its own for that (Replaces).
type Readies interface {
	// Ready readies the harness for spec. An error means the run can't start.
	Ready(ctx context.Context, spec node.RunSpec) error
}

// Replaces is a harness that looks before attn ends a process whose conversation it goes
// on with in a new one: a run started again in its pane, where no look (Readies) fits
// between the two, or a session of yours that is moved. The node's last look at what that
// process does comes after it.
type Replaces interface {
	// Replace says why the conversation spec resumes can't go on in a new process once
	// process pid, which runs yet, has ended, no program to run it with among them.
	Replace(ctx context.Context, spec node.RunSpec, pid int) error
}

// HearsEnds is a harness told of each process that attn ends: a run's own in the node's
// runtime, one that a run it ends began, or a session of yours it moves there, whichever
// harness's it is, so that it can tell one on its way out from any other.
type HearsEnds interface {
	// Ends says that attn ends pids, just before it does. They end all the same where
	// this hangs or panics.
	Ends(pids ...int)
}

// Recalls is a harness that names a conversation itself, at your first prompt there if
// it hasn't before (model.HarnessFacts.IDAtPrompt), and says of a run that is gone what
// node.Recaller does.
type Recalls interface {
	Recall(ctx context.Context, run node.LostRun) (node.Recalled, error)
}

// Relists is a harness whose looks keep a list that takes long to make, as of its
// sessions' files, so that they can miss one just written. It is told before each look
// that attn may end a session by, which then makes the list anew.
type Relists interface{ Relist() }

// Restarts is a harness whose hosted runs the node restarts in their own
// pane onto the version installed, ending the process first (node.Node's
// Restart).
type Restarts interface{ Restarts() }

// Moves is a harness whose sessions you started the node moves into its
// runtime: it ends your process (Ending), then resumes the conversation
// with the options it carries (Arguments). Where a server runs a session for
// several clients (model.HarnessFacts' MovesBeside) it ends nothing, and argv is
// that of the client that shows the session.
type Moves interface {
	// Moves says why the session that argv, its process's command line, began
	// can't be moved, as with an option that no resume could give back; ""
	// when it can. argv is nil for one that couldn't be read.
	Moves(argv []string) string
}

// Replies is a harness whose hosted runs take a reply typed at their
// prompt (node.Node's Send): its TUI takes a bracketed paste only while
// the prompt is up, so a reply never lands in a dialog.
type Replies interface{ Replies() }

// Guards is Replies for a harness whose TUI takes a paste while it asks you
// something too, where a reply's Enter could give your answer. The node looks
// before the paste and again before Enter, and presses it only while the harness
// waits at its prompt in the same Spot. The harness's own record then says which
// prompt it took, so that its replies need no hooks.
type Guards interface {
	Replies
	// AtPrompt says where run's conversation is, as long as run waits at its
	// prompt with nothing asked of you and nothing at work, by looks of its own. An
	// error is why it doesn't, or why that can't be told, which counts the same.
	AtPrompt(ctx context.Context, run node.Run) (Spot, error)
	// PromptsSince returns the hash (model.PromptHash) of each prompt that run's
	// conversation took since it was at from, oldest first.
	PromptsSince(ctx context.Context, run node.Run, from Spot) ([]string, error)
}

// Spot is where a conversation is in its harness's record: its newest step, -1 for
// none, and how much of the record there is.
type Spot struct{ Step, Size int64 }

// Queues is a harness that keeps a queue of messages for each conversation, from
// which the process that runs it takes the next as a prompt of yours, once no
// turn runs. The node puts a reply there (node.Node's Send) rather than type it,
// so it lands in no dialog and touches nothing you have typed.
type Queues interface {
	// Enqueue puts text on session's queue under id, the node's own for it. An
	// error that wraps node.ErrMaybeTyped may have put it there; any other hasn't,
	// node.ErrNotBegun and node.ErrHeld among them. No error quotes text.
	Enqueue(ctx context.Context, session, id, text string) error
	// Dequeue takes what Enqueue put there under id off session's queue, and
	// reports whether it was still on it.
	Dequeue(ctx context.Context, session, id string) (bool, error)
}

// Arguments is a harness whose processes' command lines and environments
// the node reads to move a run into its own runtime.
type Arguments interface {
	// Carried returns the options of argv, the process's command line, that a
	// resume carries over: the harness's own options, minus those that conflict
	// with resuming, and no prompts.
	Carried(argv []string) []string
	// CarriedArgs returns the options of argv, the harness's own arguments
	// (after its executable), that a resume carries over, by the same rule as
	// Carried. A caller that has only the arguments it started the harness
	// with, not the process's command line, uses this.
	CarriedArgs(argv []string) []string
	// Inherited returns the names of the variables in env that tie the process
	// to another run that started it. A run the node starts never gets them.
	Inherited(env []string) []string
	// Refuses says, in words naming the fix, why the node can't start a run
	// with argv, the harness's own arguments; "" when it can.
	Refuses(argv []string) string
}

// Metered is a harness that meters its account's use against limits. What it
// reads here it already has, in a record of its own or since its last fetch:
// reading is cheap and never uses the network.
type Metered interface {
	// UsageFile is the file that holds its usage, "" when no one file does:
	// a harness that Refreshes is then fetched to learn of a new sign-in, and
	// of all its limits, however new what it reads is.
	UsageFile() string
	// ReadUsage reads its usage when that changed since the last good read;
	// fresh says it did, otherwise u is zero. The first good read after a
	// failed one is fresh whether or not it changed, since that is what clears
	// the error. An error wraps fs.ErrNotExist when the record is gone, and
	// names no path. With one, u may still name the limits, without numbers.
	ReadUsage() (u Usage, fresh bool, err error)
}

// Refreshes is a Metered harness that can fetch its usage anew.
type Refreshes interface {
	// RefreshUsage makes the harness fetch its usage and waits for it, within
	// a time bound of its own. The next ReadUsage returns what it brought. It
	// is ErrNotFetched when the harness wasn't asked to fetch.
	RefreshUsage(ctx context.Context) error
	// RefetchesAfter is the age past which a refresh fetches anew; before it,
	// the harness answers from its record.
	RefetchesAfter() time.Duration
}

// RefreshesNow is a Refreshes harness that spaces its fetches by itself.
type RefreshesNow interface {
	// RefreshUsageNow is RefreshUsage at the user's own word: it fetches whatever
	// came of the last time. One asked for right after that is a TooSoonError.
	RefreshUsageNow(ctx context.Context) error
}

// TooSoonError means that a harness wasn't asked to fetch its usage at the user's
// word, having been asked a moment ago: Err is what came of that, nil for an
// answer.
type TooSoonError struct{ Err error }

func (e TooSoonError) Error() string {
	if e.Err == nil {
		return "it was asked a moment ago"
	}
	return e.Err.Error()
}

func (e TooSoonError) Unwrap() error { return e.Err }

// UnaskedError is why a harness wasn't asked to fetch its usage, where that is
// for the user to know: attn shows it as it does a fetch that failed. One that is
// ErrNotFetched as well is shown only to a user who asked for the fetch.
type UnaskedError struct{ Why error }

func (e UnaskedError) Error() string { return e.Why.Error() }
func (e UnaskedError) Unwrap() error { return e.Why }

// ErrNotFetched means that no fetch of a harness's usage was tried: it is too
// soon after the last, or there is nothing to ask before a sign-in. That is
// neither a refresh nor a failure of one.
var ErrNotFetched = errors.New("no fetch was tried")

// Homed is a harness with a config directory, which names the account it is
// signed in to. A Metered harness without one shows its usage, but attn
// keeps no samples of it: it couldn't tell whose they are.
type Homed interface {
	// ConfigDir is the folder the adapter was built with.
	ConfigDir() string
}

// Usage is what a harness holds of the signed-in account's usage: whether it
// has that account's numbers (State), when it fetched them, and the account's
// limits, its main one first.
type Usage struct {
	State     model.UsageCacheState
	FetchedAt time.Time
	Limits    []model.UsageLimit
}

// Authed is a harness that says whether it is signed in.
type Authed interface {
	// Auth asks the harness whether it is signed in, and how, in env, the
	// environment its agents start in: why says what for. It bounds itself, and
	// ends sooner where ctx does, whose deadline is the time it has. An answer
	// it can't read is an error, which stands for unknown: a NoAnswer where its
	// words are to be shown (WhyUnknown); node.ErrNotInstalled, for one that
	// isn't there, has it looked for again sooner.
	Auth(ctx context.Context, env []string, why Reason) (Auth, error)
}

// Reason is why a harness is asked whether it is signed in.
type Reason int

const (
	// AskedFor is a question something waits on: a sign-in there just ended, or
	// nothing has answered yet.
	AskedFor Reason = iota
	// Routine is the look every few minutes, for which a harness that is slow or
	// costly to ask may ask less.
	Routine
)

// Auth is a harness's sign-in: whether it is signed in, and how, in its
// own word (Claude's claude.ai or console). Nothing naming the account: what
// is shown, logged or sent of Method is How.
type Auth struct {
	SignedIn bool
	Method   string
}

// NoNeed is the Method of a harness set to a provider that takes no sign-in of
// the harness's own: it counts as signed in, since it can run, and has none.
const NoNeed = "another-provider"

// authMethod is the shape of the one word attn keeps of how a harness is
// signed in, which no address and no name of two words has.
var authMethod = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)

// How is how the harness is signed in, "" for signed out and for a word
// attn doesn't show.
func (a Auth) How() string {
	if !a.SignedIn || !authMethod.MatchString(a.Method) {
		return ""
	}
	return a.Method
}

// NoAnswer is why a harness didn't say whether it is signed in, or what it has
// connected, in words of attn's own: Err quotes nothing the harness printed,
// which may name the account.
type NoAnswer struct{ Err error }

func (e *NoAnswer) Error() string { return e.Err.Error() }
func (e *NoAnswer) Unwrap() error { return e.Err }

// WhyUnknown is err, of a harness asked for its sign-in, as attn shows, logs
// and sends it: a NoAnswer's words, how a command ended, and otherwise that
// alone, as any other error may quote what the harness printed. A timeout is
// said once.
func WhyUnknown(err error) string {
	if _, ok := errors.AsType[*procutil.ExitError](err); ok {
		return procutil.ExitCause(err)
	}
	if e, ok := errors.AsType[*NoAnswer](err); ok {
		if errors.Is(e, procutil.ErrTimeout) {
			return strings.TrimSuffix(e.Error(), ": "+context.DeadlineExceeded.Error())
		}
		return e.Error()
	}
	for _, known := range []error{procutil.ErrOutputTooLarge, procutil.ErrOutputLeftOpen, node.ErrNotInstalled} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, procutil.ErrTimeout):
		return "it didn't answer in time"
	case errors.Is(err, context.Canceled):
		return "it was interrupted"
	}
	return "it gave no answer attn can read"
}

// Remembers is a harness that works something out from a sign-in, such as
// what its commands need set, and keeps it, in memory only, between checks.
type Remembers interface {
	// Forget drops it, as a sign-in there ends, however it ended. None of the
	// harness's checks runs meanwhile, though a start may.
	Forget()
}

// Completes is a harness with the last word on the environment of its
// commands, as one whose check shows that a variable must not be set.
type Completes interface {
	// Complete returns env, the environment a command of the harness's (a run, a
	// check, what gets one ready) would have, as it should be, in place of what
	// its Kind adds. It answers at once, from what is at hand: a start waits on
	// no check.
	Complete(env []string) []string
}

// Connected is a harness that works through whatever accounts you connect to
// it, several or none, rather than one sign-in (OpenCode).
type Connected interface {
	// Accounts asks the harness which accounts are connected, in env, the
	// environment its agents start in. An answer it can't read is an error, as
	// Auth's, and node.ErrNotInstalled a harness that isn't there.
	Accounts(ctx context.Context, env []string) (Accounts, error)
}

// InLogin is a harness that, on a host, is where the login shell puts it: its
// executable on that shell's PATH, its files where its variables say.
type InLogin interface {
	// Login takes env, that shell's environment, each time the node reads it.
	Login(env []string)
}

// Accounts is what a harness has connected: how many accounts, and to what
// (anthropic, openai), nothing naming one. Models says it has a model to run,
// which it may with none connected.
type Accounts struct {
	Count  int
	To     []string
	Models bool
}

// Versioned is a harness whose installs report their version.
type Versioned interface {
	// InstalledVersion is the version of the harness executable at path, or ""
	// when it can't tell.
	InstalledVersion(path string) string
}

// NoDesk says why a harness, as installed, can't host the chief of staff's
// desk (a version too old, or unknown). Reason is shown to the user.
type NoDesk struct{ Reason string }

func (e *NoDesk) Error() string { return e.Reason }

// Desk is a harness that can host the chief of staff's desk under its
// rules: no running code or reaching the network, file tools in its home
// only, none of the user's configuration, attn mcp as its only server,
// attn's system prompt, and attn's hooks reporting its status.
type Desk interface {
	// Desk returns the recipe that starts the desk as spec says. An error is a
	// *NoDesk when the installed harness can't keep the rules, or wraps
	// node.ErrCantStart when it isn't installed.
	Desk(spec DeskSpec) (DeskRecipe, error)
}

// DeskSpec is what a desk starts from: its home, its configuration folder
// outside it, its system prompt (attn's, then the user's), attn mcp's
// command, the tools of attn mcp the harness asks the person about before
// each call (by attn mcp's names), and the base environment (the client's,
// or the login shell's).
type DeskSpec struct {
	Home   string
	Config string
	Prompt string
	MCP    Command
	Ask    []string
	Env    []string
}

// DeskRecipe is how a desk starts: arguments after the executable, the
// whole environment, and configuration files by name in DeskSpec.Config.
type DeskRecipe struct {
	Args  []string
	Env   []string
	Files []DeskFile
}

type DeskFile struct {
	Name string
	Data []byte
}

// Errands is a harness that runs the chief of staff's errands: one headless
// run that reads a packet and answers in JSON by a schema. The packet is text
// of your agents, which nobody has looked over and which may try to give the
// model orders, so an adapter provides all of this or runs no errands:
//   - No tools. The model is offered none, by an allowlist and not by a list of
//     things turned off: no commands, files, network, MCP servers or subagents,
//     and nothing of the user's (instructions, skills, plugins, hooks, settings).
//     Where a harness might ignore being asked for that, it says so itself
//     before it gets the packet. A run that asks to do something is ended.
//   - Caps. MaxTurns requests to the model, MaxBudgetUSD where the harness can
//     hold to a budget (elsewhere attn's count of errands a day is the only
//     one), and Timeout for the whole run, whose process group is killed then,
//     and as ctx ends, with nothing left behind. What it prints is read up to a
//     bound.
//   - Privacy. The packet reaches the provider the user's own sign-in is of, and
//     nobody else: where the harness says that it is set to send what it asks to
//     another, a gateway say, the adapter refuses. It goes on stdin, never on a
//     command line, which ps shows to anyone on the machine, and never into a log,
//     an error or a file. No session is saved. No API key or token of the
//     environment is used, which would be billed instead of the user's plan, and
//     no sign-in is begun. The run is marked as attn's own (ATTN_INTERNAL=1), and
//     is on no board.
//   - A failure that says why, in attn's words and none of the run's: see Errand.
type Errands interface {
	// CanRunErrands returns nil when the installed harness can run errands,
	// otherwise a *NoDesk (version too old or unknown) or an error wrapping
	// node.ErrCantStart when it isn't installed. It is asked every few seconds,
	// so it runs nothing.
	CanRunErrands() error
	// ErrandModel is the model an errand of size is asked to run on, as the
	// harness names it; "" where that is chosen as it runs, from what the account
	// has. The result names it then, beside an error too once it is chosen.
	ErrandModel(size ErrandSize) string
	// Errand runs spec. An error means no result came (failed to start, exited
	// without a readable result, timed out or exceeded its output cap). Its words
	// are shown and logged as they are, so it names no path and nothing the run
	// wrote, and says what to do where the user can do something. The result
	// beside it still says what the run used, where that is known. A result with
	// Failed set is the harness's own failure, such as running out of turns or
	// budget. An answer that isn't JSON is a failure too, never an Output:
	// whether one keeps to the schema, the chief checks. Where the harness says
	// that the account's usage limit is reached, so does the result (Limited), and
	// where the next errand would be refused too, that it is (Refused).
	Errand(ctx context.Context, spec ErrandSpec) (ErrandResult, error)
}

// SignIns is a harness whose account can change while attn runs, and that can
// tell without running anything: a usage limit that errands ran into is the
// account's.
type SignIns interface {
	// SignedInSince is when the account signed in may last have changed, zero
	// where nothing says.
	SignedInSince() time.Time
}

// Setups is a harness that can tell, without running anything, that it may be set
// up otherwise than when an errand was refused for that (ErrandResult.Refused).
type Setups interface {
	// SetUp stands for the harness as it is set up now: its version, its settings
	// and its sign-in. It is another once one of them changed, and says nothing of
	// what is in the last two.
	SetUp() string
}

// ErrandSize is how capable a model an errand needs. Each harness has names of
// its own for those.
type ErrandSize string

const (
	// ErrandSmall is for the smallest work, as merging a few lines.
	ErrandSmall ErrandSize = "small"
	// ErrandUsual is for reading an agent's work, or a conversation, and saying
	// what matters in it.
	ErrandUsual ErrandSize = "usual"
)

// ErrandSpec is one errand, run in Dir, an empty folder, with the system prompt
// in the file Prompt.
type ErrandSpec struct {
	Dir          string
	Prompt       string
	Schema       []byte
	Packet       []byte
	Size         ErrandSize
	MaxTurns     int
	MaxBudgetUSD float64
	Timeout      time.Duration
}

// ErrandResult is how an errand ended, as its harness reported it. Subtype
// is the harness's own word (Claude's success, error_max_turns, ...).
// Model is the model that answered, as the harness names it, "" where it
// doesn't say. Output is the JSON the schema asked for. The run's other
// output is never kept.
type ErrandResult struct {
	Subtype string
	Model   string
	Failed  bool
	// Limited: it failed since the account's usage limit is reached, as another
	// would. The harness's errands wait for Resets, which is zero where nothing
	// says when that is, though not longer than a few hours (internal/chief).
	Limited bool
	Resets  time.Time
	// Refused: it failed for how the harness is set up or signed in, signed out
	// say, as another would. The harness's errands wait then as for a limit,
	// until that may have changed (Setups, SignIns), or for an hour at most.
	Refused bool
	// Unsent, beside Refused: its packet was never sent, so it isn't counted
	// among the errands of the day.
	Unsent       bool
	Turns        int
	CostUSD      float64
	TokensIn     int64
	TokensOut    int64
	TokensCached int64
	Output       json.RawMessage
}

// Tokens is a harness whose transcripts (and their subagents') record the
// tokens each response used; the daemon reads them as they grow and keeps
// totals by day.
type Tokens interface {
	// TokenFiles lists the files where conversation sessionID, of an agent in
	// cwd, records its responses: its transcript first, then its subagents' and
	// workflow agents'. Errors name no path.
	TokenFiles(sessionID, cwd string) ([]TokenFile, error)
	// ReadTokens reads f from place, as far as it has grown and at most
	// maxBytes, returning token counts by local day in loc and model, the
	// harness's own totals, and where it stopped. A place from another file, or
	// past f's end, is refused with ErrPlaceNotOfFile. Errors name no path.
	ReadTokens(sessionID string, f TokenFile, from TokenPlace, loc *time.Location, maxBytes int64) (TokenRead, error)
}

// TokensError is a failure of Tokens that isn't, or may not be, of the conversation
// asked about: SessionID is the one whose file failed, "" where it is none's.
type TokensError struct {
	SessionID string
	Err       error
}

func (e *TokensError) Error() string { return e.Err.Error() }
func (e *TokensError) Unwrap() error { return e.Err }

// Where a read can't go on from, as node says it.
var (
	ErrPlaceNotOfFile = node.ErrPlaceNotOfFile
	ErrTakenBack      = node.ErrTakenBack
)

// TokenFile is a file a conversation records responses in, identified as it
// is now by device, inode and size. Subagents marks a subagent's or
// workflow agent's file.
type TokenFile struct {
	Path      string
	Subagents bool
	Device    uint64
	Inode     uint64
	Size      int64
}

// TokenPlace is where a read stopped: the file (device and inode), the start
// of the first unread line, the last response counted and its output so far
// (a response's records can straddle two reads), and lines skipped as too
// long or not understood.
type TokenPlace struct {
	Device       uint64
	Inode        uint64
	Offset       int64
	LastResponse string
	LastOutput   int64
	Skipped      int64
}

// TokenRead is what a read found. Unfinished means nothing more can be read until
// the file grows: what remains is a last line with no newline yet (still being
// written, or cut off), or lines the harness doesn't understand, and the read
// stopped at their start.
type TokenRead struct {
	Days       []TokenDay
	Totals     []TokenTotal
	Place      TokenPlace
	Unfinished bool
}

// TokenDay is the responses of one model on one local day: their count and
// tokens.
type TokenDay struct {
	Day        string
	Model      string
	Responses  int64
	Input      int64
	CacheWrite int64
	CacheRead  int64
	Output     int64
}

// TokenTotal is the harness's own running total for one process of a
// conversation (Process is its start in Unix milliseconds).
type TokenTotal struct {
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
}

// Capabilities lists the optional parts h implements, by name.
func Capabilities(h Harness) []string {
	var caps []string
	for _, part := range []struct {
		name string
		has  bool
	}{
		{"hooks", is[Hooked](h)},
		{"transcripts", is[Transcripts](h)},
		{"end", is[Ending](h)},
		{"quit", is[Quits](h)},
		{"arguments", is[Arguments](h)},
		{"usage", is[Metered](h)},
		{"versions", is[Versioned](h)},
		{"desk", is[Desk](h)},
		{"errands", is[Errands](h)},
		{"tokens", is[Tokens](h)},
		{"served", is[Served](h)},
		{"hosts_alone", is[HostsAlone](h)},
		{"begin", is[Begins](h)},
		{"interrupt", is[Interrupts](h)},
		{"restart", is[Restarts](h)},
		{"move", is[Moves](h)},
		{"reply", (is[Replies](h) || is[Queues](h)) && model.HarnessWordsOf(h.ID()).NoReply == ""},
		{"queue", is[Queues](h)},
	} {
		if part.has {
			caps = append(caps, part.name)
		}
	}
	return caps
}

func is[P any](h Harness) bool {
	_, ok := h.(P)
	return ok
}
