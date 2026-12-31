// Package state is attn's control-plane state: the agents it follows, your
// intents, their runs' activity, the board, trust, and the change sequence.
// What you set persists in attn.db; activity is observed and held in memory.
package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/textutil"
)

// HarnessClaude is Claude Code's id: attn's default harness, and the one the
// API's single-harness fields describe (kept for one release). Every agent and
// hosted run names its own harness.
const HarnessClaude = model.HarnessClaude

// maxErrorRunes caps the store error the trust verdict quotes.
const maxErrorRunes = 200

// storeTimeout bounds one store read or write. Writes don't take the caller's
// context: a change commits whole or not at all, whoever asked and whether they
// are still waiting.
const storeTimeout = 5 * time.Second

// Options describe what State serves beyond the node's snapshots.
type Options struct {
	// Start is when the daemon started. The change sequence begins at its Unix
	// milliseconds, so a restarted daemon's sequence never overlaps the last
	// one's and every client resets.
	Start time.Time
	// NodeID is the node the runs come from ("local").
	NodeID string
	// HomeDir is the user's home directory, shown as "~".
	HomeDir         string
	Daemon          model.DaemonInfo
	ClaudeConfigDir string
	// Hosts says the node starts runs in a runtime, so an agent whose process
	// has ended can be resumed there.
	Hosts bool
	// Harnesses lists the harnesses the node runs, in its handshake's order;
	// DefaultHarness is the one a run starts on when none is asked for
	// (config.yaml's; empty for the first installed, Claude's before others).
	Harnesses      []node.HarnessInfo
	DefaultHarness string
	// Carried returns the arguments of harness's arguments that a resume
	// carries: never a positional prompt. nil keeps them all, for a state
	// with no harness to ask.
	Carried func(harness string, argv []string) ([]string, bool)
	// ChiefHome is the chief of staff's home: the agent attn hosts there is the
	// chief's desk, on no column (chief.go). Empty for none.
	ChiefHome string
	// ChiefSetting is config.yaml's chief: setting now, whose limits the
	// chief's tasks keep to; nil for its defaults.
	ChiefSetting func() model.ChiefSetting
	// Scrub removes the secrets it knows from the chief's words before they
	// are kept, returning how many it took (chief.Scrub); nil keeps them as
	// given.
	Scrub func(string) (string, int)
	Store store.Store
	Log   *slog.Logger
}

// State is safe for concurrent use. Reads return copies.
type State struct {
	opts  Options
	store store.Store
	log   *slog.Logger

	mu     sync.RWMutex
	seq    uint64
	agents map[string]agent // by id: the agents attn follows
	// fresh is the agents as of the last snapshot that observed anything and
	// was saved. Change events and run rules are judged against it, so a change
	// seen while attn.db can't be written is recorded once it can.
	fresh map[string]agent
	// observed is the agents as of the last snapshot that observed anything,
	// saved or not. since is judged against it, so a change is dated when it
	// was seen, even while attn.db can't be written.
	observed map[string]agent
	// found is the harnesses seen installed since the daemon started, by id.
	found map[string]bool
	// health is how often the node observes and how each harness's observations
	// are going, per its last snapshot; read it through healthOf.
	health node.Health
	// hosts is how each host the node holds beside its own is answering, per
	// its last snapshot (node.Snapshot's Hosts); a host's agents are judged by
	// it (observes, reachOf). answeredAt is when the last view that stands
	// each answered with was read, by host: how soon its machine slept after
	// it says whether its agents' kept views still stand (hosts.go, asleep).
	hosts      []node.Host
	answeredAt map[string]time.Time
	trust      model.Trust
	observedAt time.Time
	// heard is when each live run's hooks last reported, by run key. It isn't
	// part of what a change compares, or every hook would be a change.
	heard map[string]time.Time
	// strays holds the last snapshot's runs naming no harness the node runs, by
	// run key: skipped and each logged once (placed).
	strays map[string]bool
	// usage is the usage limits of each account the agents draw on; samples are
	// the windows read anew, held until a write keeps them, and sampled the
	// last one of each window (usage.go).
	usage   []model.AccountUsage
	samples []store.UsageSample
	sampled map[usageWindow]store.UsageSample
	// homeless holds the harnesses logged as metering an account of no config
	// directory.
	homeless map[string]bool
	// storeErr is why the last write failed and storeFailingSince when writes
	// began failing; empty and zero while they work.
	storeErr          string
	storeFailingSince time.Time
	// timers is signalled when an intent with an Until is set, and when attn
	// loses sight of an agent.
	timers chan struct{}
	// sights is what each agent's live run was last seen doing, by agent id
	// (lost.go).
	sights map[string]sight
	// archived is the store's off-board agents as last read; archivedRead says
	// no write has come since, and archivedGen versions invalidations so a
	// lock-free load never caches a stale snapshot.
	archived     []store.Archived
	archivedRead bool
	archivedGen  uint64
	// mergeBackedUp says attn.db was copied before the daemon's first merge;
	// mergeBackupMu serializes that backup outside mu.
	mergeBackupMu sync.Mutex
	mergeBackedUp bool
	// replies are the replies being typed or waiting for Claude to take them,
	// by operation id; opsChanged is closed and replaced whenever an operation
	// changes (WaitOperation).
	replies    map[string]store.Operation
	opsChanged chan struct{}
	// hosted is the live hosted runs by run id; resuming the starting resumes
	// and notes each resumed agent's card note, by agent id; judge is signalled
	// when the hosted runs need judging (hosted.go).
	hosted   map[string]store.Hosted
	resuming map[string]store.Operation
	notes    map[string]resumedNote
	judge    chan struct{}
	// polled says the state has taken an observation since start; until then
	// nothing is judged lost. left holds a previous daemon's resumes for
	// OpenResumes, and unread those whose agent the log said attn can't read;
	// awaiting, started resumes Claude hasn't listed.
	polled   bool
	left     map[string]bool
	unread   map[string]bool
	awaiting map[string]bool
	// stopping maps run id to agent for runs attn must stop (skipped resumes,
	// and Claudes ended by archiving). skippedRuns says when each agent's last
	// skipped resume's run began, to recognize it when Claude lists it late.
	stopping    map[string]string
	skippedRuns map[string]span
	// quit maps run id to agent for runs in attn's tmux whose client said it
	// was closing (a served harness's TUI, which says so whether you quit it
	// or attn's tmux ended): judging the run tells which, unless its pane
	// shows another session first (you left that one).
	quit map[string]string
	// tuiEnds maps agent id to how judging found the run of its last TUI in
	// attn's tmux went, for a served harness's agent whose session went on in
	// its server: that run's end carries the TUI's closing report, which says
	// it closed however it went. In memory, as the report is: a later daemon's
	// harness no longer lists that run, so it ends with no report.
	tuiEnds map[string]tuiEnd
	// exits records, by run id, when judging first found a stopped run whose
	// Claude attn ends still exiting with its session gone, and whether the log
	// has said it outlived exitWait.
	exits map[string]exitWatch
	// endedAs is, by run id, the process attn ended as a run it ends, once
	// attn.db was asked (endedProcess).
	endedAs map[string]string
	// Each of these is by host, judged apart. unconfirmed says the host's last
	// judging left a run unjudged because its server didn't answer;
	// unanswered holds those servers (serverOn), and cantTell says the host's
	// node couldn't tell whether a server runs. Each change is logged once.
	unconfirmed map[string]bool
	unanswered  map[string]bool
	cantTell    map[string]bool
	// unshown says the host's last judging found a hosted run with no
	// visible agent process (its Claude exiting with its pane open, or not
	// listed yet, or its harness not read yet since the daemon started). Every
	// poll judges the runs again while that holds.
	unshown map[string]bool
	// slept is each host's machine as last seen stopped or asleep while the
	// host didn't answer, until nothing of attn's there is left to judge
	// lost: the words of a run lost meanwhile name it (hosted.go).
	slept map[string]sleep
	// restarts are the open restarts by agent id, one each; restartDue is
	// signalled when one has a step for the caller (restart.go).
	restarts   map[string]restart
	restartDue chan struct{}
	// moves are the waiting or ending moves by agent id, one each (a starting
	// one is among resuming); moveDue is signalled when one has a step for the
	// caller (move.go).
	moves   map[string]move
	moveDue chan struct{}
	// argsKept is the arguments, as the node read them, that attn.db keeps of the
	// live runs, by key: each is written once per daemon, and again for a session
	// that another client of its harness, begun with others, shows since.
	argsKept map[string][]string
	// chiefs maps each agent attn hosted in the chief's home to when its newest
	// run there began (chief.go); desk is what the state keeps of the desk's
	// reloads and of a requested new desk (desk.go).
	chiefs map[string]time.Time
	desk   deskLife
	// positions is the state's position in each host's log, by host, as attn.db
	// keeps it; taking is the host whose record ApplyHost is taking, judged as
	// one answering with a view that stands (hostlog.go).
	positions map[string]node.Position
	taking    *node.Host
	// proposals are the chief's open proposals by id (proposals.go); capped
	// is the last refusal past a cap, and capLogged when each cap was last
	// logged, so a refusal is logged once a day.
	proposals map[string]store.Proposal
	capped    model.ProposalsCapped
	capLogged map[string]time.Time
	// tasks are the chief's open tasks by id, and taskOf the task of each agent
	// that has or had one, by the agent's id; taskDue is signalled when one
	// changes, and taskChanged closed and replaced (tasks.go).
	tasks       map[string]store.Task
	taskOf      map[string]string
	taskDue     chan struct{}
	taskChanged chan struct{}
	// hears is what the chief is to be told of its agents, and has for you
	// (hearing.go).
	hears hearing
	// transcriptNotes is what cards say of their conversations' transcripts,
	// by session id (kept.go).
	transcriptNotes map[string]TranscriptNote
}

// agent is what the state holds about one agent: its row and what its live run
// is doing. It is comparable, so any change to what a client shows is a change
// of the map's values.
type agent struct {
	rec store.Agent
	// run is the key of its live run, empty once that has ended.
	run string
	// pane is the run key of the session that parked its conversation in this
	// run (a background job) and shows it; that session is also a live run of
	// the agent's while it shows the job.
	pane string
	// startedBy is the run whose conversation started this run, a background
	// job (claude --bg); it sits under that run's agent.
	startedBy string
	// started is when its live run's process began, as the node says;
	// background work begun before then went with an earlier process.
	started time.Time
	pid     int
	// process is the key of the harness's own process: its live run's, or, for
	// a run with none, that of the client showing it on its screen (node.Run's Process).
	process string
	// tty, terminal and terminalID say where its live run is; runID is its id
	// in attn's runtime when hosted; attached and attachedIn say whether and
	// where a terminal shows it.
	tty        string
	terminal   model.Terminal
	terminalID string
	runID      string
	attached   bool
	attachedIn model.Place
	// shownBy is the run of attn's runtime whose pane shows its live run, a
	// background job, when attn hosts the session that parked it there; zero
	// otherwise.
	shownBy model.ShownBy
	// tab is its live run's place among the tabs of the TUI showing it, when
	// that TUI has more than one; zero otherwise. A value, so agents still
	// compare with ==.
	tab      model.Tab
	activity model.Activity
	because  model.Because
	// background says only background work keeps it running, its turn over;
	// work is how much runs; shellLeft says a shell command it left still runs;
	// unsure that the last look couldn't see all it does (node.Run's).
	background bool
	work       model.WorkCounts
	shellLeft  bool
	unsure     bool
	detail     string
	// pending is what its live run asks you for, as its hooks said.
	pending model.Pending
	// context, model, spent and version describe its live conversation; spent
	// is a value so the same spend reported again is no change.
	context node.Context
	model   string
	spent   model.Spent
	spends  bool
	version string
	// cantMove is why the node can't move its live run into attn's runtime, as
	// it was started (node.Run's).
	cantMove string
	// since is when it entered its activity; changed is when the node last said
	// it did, which a turn begun and ended between observations moves but since
	// doesn't. sighted says since is only when this daemon first saw it, its node
	// not saying when it began.
	since   time.Time
	changed time.Time
	sighted bool
	// known is what its run was last seen doing other than unknown, which moves
	// are judged from, so a poll that couldn't tell is never mistaken for a
	// move. turn is when the newest turn it had begun by then did, zero where the
	// node doesn't say (node.Run's TurnAt).
	known doing
	turn  time.Time
	// unshown says that its run is as the last daemon left it: no look of this
	// one's has shown it, not even as unknown.
	unshown bool
	// While its host doesn't answer: lastLive is how it was last shown while
	// the host did, and machine and machineSince the host's machine while it
	// isn't running (hosts.go, away). All three are zero otherwise.
	lastLive     liveView
	machine      model.MachineState
	machineSince time.Time
}

// doing is what a run is doing: its activity, why it needs you, and whether it
// runs only in the background, its own turn over.
type doing struct {
	activity   model.Activity
	because    model.Because
	background bool
}

// liveView is how an agent's run was shown while its host answered: what it
// was doing, its detail, and since when.
type liveView struct {
	doing
	detail string
	since  time.Time
}

func (a agent) doing() doing { return doing{a.activity, a.because, a.background} }

func doingOf(r node.Run) doing { return doing{r.Activity, r.Because, r.Background} }

// New returns the state over opts.Store, following the agents the daemon held
// when it last stopped, and takes up its unfinished operations. Activity is
// unknown until the first poll.
func New(opts Options) (*State, error) {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.DefaultHarness != "" && !slices.ContainsFunc(opts.Harnesses, func(h node.HarnessInfo) bool { return h.ID == opts.DefaultHarness }) {
		opts.Log.Error("the default harness isn't one the node runs", "harness", opts.DefaultHarness, "runs", harnessIDs(opts.Harnesses))
	}
	s := &State{
		opts:        opts,
		store:       opts.Store,
		log:         opts.Log,
		seq:         uint64(opts.Start.UnixMilli()),
		agents:      map[string]agent{},
		found:       map[string]bool{},
		fresh:       map[string]agent{},
		sights:      map[string]sight{},
		observed:    map[string]agent{},
		heard:       map[string]time.Time{},
		timers:      make(chan struct{}, 1),
		replies:     map[string]store.Operation{},
		opsChanged:  make(chan struct{}),
		hosted:      map[string]store.Hosted{},
		resuming:    map[string]store.Operation{},
		notes:       map[string]resumedNote{},
		judge:       make(chan struct{}, 1),
		left:        map[string]bool{},
		unread:      map[string]bool{},
		awaiting:    map[string]bool{},
		stopping:    map[string]string{},
		skippedRuns: map[string]span{},
		quit:        map[string]string{},
		tuiEnds:     map[string]tuiEnd{},
		exits:       map[string]exitWatch{},
		endedAs:     map[string]string{},
		unconfirmed: map[string]bool{},
		unanswered:  map[string]bool{},
		cantTell:    map[string]bool{},
		unshown:     map[string]bool{},
		slept:       map[string]sleep{},
		answeredAt:  map[string]time.Time{},
		restarts:    map[string]restart{},
		restartDue:  make(chan struct{}, 1),
		moves:       map[string]move{},
		moveDue:     make(chan struct{}, 1),
		argsKept:    map[string][]string{},
		chiefs:      map[string]time.Time{},
		positions:   map[string]node.Position{},
		proposals:   map[string]store.Proposal{},
		capLogged:   map[string]time.Time{},
		tasks:       map[string]store.Task{},
		taskOf:      map[string]string{},
		taskDue:     make(chan struct{}, 1),
		taskChanged: make(chan struct{}),
		hears:       hearing{ended: map[string]store.Task{}, wakes: map[string]store.Wake{}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	followed, err := s.store.Followed(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the agents attn follows: %w", err)
	}
	start := stamp(opts.Start)
	for _, f := range followed {
		a := agent{rec: f.Agent, run: f.RunKey, unshown: true, activity: model.ActivityUnknown, detail: "unknown: not polled yet", since: start}
		if f.RunKey == "" {
			a.activity, a.detail = model.ActivityEnded, detailEnded
		}
		s.agents[f.Agent.ID] = a
	}
	if err := s.loadSights(ctx, start); err != nil {
		return nil, err
	}
	live, err := s.store.LiveHosted(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the runs attn hosts: %w", err)
	}
	for _, h := range live {
		s.hosted[h.RunID] = h
		if h.Ending {
			s.stopping[h.RunID] = h.AgentID
		}
	}
	if err := s.loadChiefs(ctx); err != nil {
		return nil, err
	}
	if err := s.loadLastReload(ctx); err != nil {
		return nil, err
	}
	if err := s.loadProposals(ctx); err != nil {
		return nil, err
	}
	if err := s.loadTasks(ctx); err != nil {
		return nil, err
	}
	if err := s.loadHeard(ctx); err != nil {
		return nil, err
	}
	logs, err := s.store.HostLogs(ctx)
	if err != nil {
		return nil, fmt.Errorf("load where attn stands in its hosts' logs: %w", err)
	}
	for _, l := range logs {
		s.positions[l.Host] = node.Position{Node: l.Node, Epoch: l.Epoch, Seq: l.Seq, At: l.At}
	}
	open, err := s.store.OpenOperations(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the operations a daemon left unfinished: %w", err)
	}
	if err := s.recoverRestarts(open); err != nil {
		return nil, err
	}
	if err := s.recoverMoves(open); err != nil {
		return nil, err
	}
	if err := s.recoverReplies(open, start); err != nil {
		return nil, err
	}
	skipped, err := s.store.SkippedHosted(ctx)
	if err != nil {
		return nil, fmt.Errorf("load the runs of the resumes attn skipped: %w", err)
	}
	for _, run := range skipped {
		s.skipped(s.hosted[run])
	}
	for _, op := range open {
		// A starting move is a resume of its agent's conversation.
		if op.Kind == model.OperationResume || op.Kind == model.OperationMove && op.State == model.OperationStarting {
			s.takeResumed(op)
			s.followResumed(op.AgentID, start)
			s.left[op.ID] = true
		}
	}
	s.trust = s.judgeTrust()
	s.trust.Since = start
	return s, nil
}

// harnessIDs returns the harnesses' ids, in order.
func harnessIDs(harnesses []node.HarnessInfo) []string {
	ids := make([]string, 0, len(harnesses))
	for _, h := range harnesses {
		ids = append(ids, h.ID)
	}
	return ids
}

// AgentID returns the id a new agent gets, derived from the run it was first
// seen in so ids stay stable. Once given, an id is kept in the store, and a run
// or conversation known there brings its agent back.
func AgentID(nodeID, key string) string {
	sum := sha256.Sum256([]byte("attn/agent/v1\x00" + nodeID + "\x00" + key))
	return "a-" + hex.EncodeToString(sum[:6])
}

// Seq returns the current change sequence.
func (s *State) Seq() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.seq
}

// Touch advances the change sequence for a change outside the agents (your
// keys), so watch streams make clients refetch, and returns it.
func (s *State) Touch() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return s.seq
}

// Timers is signalled when an intent that ends by itself is set, or attn loses
// sight of an agent, so whoever waits for the next timer can wait for it instead.
func (s *State) Timers() <-chan struct{} { return s.timers }

// Board returns the board, narrowed by search when it has words: columns hold
// only matching agents (by title and folder) with their count, while the
// board's counts stay whole.
func (s *State) Board(search string) model.Board {
	search = CleanSearch(search)
	words := searchWords(search)
	s.mu.RLock()
	defer s.mu.RUnlock()
	shown := slices.DeleteFunc(s.sorted(), s.underParent)
	counts, attention, columns := board(shown)
	for i, c := range columns {
		columns[i].Rows = slices.DeleteFunc(c.Rows, func(a model.Agent) bool { return !matches(a, words) })
		columns[i].Matching = len(columns[i].Rows)
	}
	installed := s.healthOf(HarnessClaude).Version
	return model.Board{
		View: "board", Seq: s.seq, ObservedAt: s.observedAt, Search: search, Counts: counts, Attention: &attention, Columns: columns,
		Installed: installed, Behind: countBehind(shown, HarnessClaude, installed), Harnesses: s.versions(shown),
	}
}

// versions counts, per harness whose install names its version and in the
// node's order, how many shown agents run an older version than the installed
// one. Callers hold mu.
func (s *State) versions(shown []model.Agent) []model.HarnessVersions {
	out := []model.HarnessVersions{}
	for h := range s.harnessHealths() {
		if h.Version != "" {
			out = append(out, model.HarnessVersions{ID: h.Harness, Installed: h.Version, Behind: countBehind(shown, h.Harness, h.Version)})
		}
	}
	return out
}

// countBehind counts the agents of harness in shown, on the board, that run an
// older version than installed.
func countBehind(shown []model.Agent, harness, installed string) int {
	n := 0
	for _, a := range shown {
		if a.State.OnBoard() && a.Harness == harness && model.Behind(a.Version, installed) {
			n++
		}
	}
	return n
}

// healthOf returns how the node's observations of harness are going; zero for a
// harness the node doesn't run. Callers hold mu.
func (s *State) healthOf(harness string) node.HarnessHealth { return s.health.Harness(harness) }

// harnessHealths yields how the node's observations of each harness it runs are
// going, in order. Callers hold mu.
func (s *State) harnessHealths() iter.Seq[node.HarnessHealth] {
	return slices.Values(s.health.Harnesses)
}

// observing reports whether the node's view of harness stands: it has observed
// it and that isn't stale. Only what it observes counts as a change; a quiet
// harness's runs show as unknown with nothing changed. Callers hold mu.
func (s *State) observing(harness string) bool {
	h := s.healthOf(harness)
	return !h.Stale && !h.LastSuccess.IsZero()
}

// observingAny reports whether the node's view of any harness stands. Callers
// hold mu.
func (s *State) observingAny() bool {
	for h := range s.harnessHealths() {
		if s.observing(h.Harness) {
			return true
		}
	}
	return false
}

// Agents returns every agent attn follows, in attention order, except the chief
// of staff's desk.
func (s *State) Agents() model.AgentList {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return model.AgentList{Seq: s.seq, Agents: s.sorted()}
}

// sorted returns every agent's view in attention order, except the chief of
// staff's desk, which is on no column or count. Callers hold mu.
func (s *State) sorted() []model.Agent {
	views := make([]model.Agent, 0, len(s.agents))
	for id, a := range s.agents {
		if !s.isChief(id) {
			views = append(views, s.view(a))
		}
	}
	sortByAttention(views)
	return views
}

// replace makes next the agents and reports whether that, the resulting trust
// verdict, or changed (something else) changed anything a client shows; only
// then does the sequence advance. Callers hold mu.
func (s *State) replace(next map[string]agent, changed bool, now time.Time) bool {
	changed = changed || !maps.Equal(s.agents, next)
	s.agents = next
	return s.settle(changed, now)
}

// settle judges trust again and advances the sequence when it or anything else
// changed. Callers hold mu.
func (s *State) settle(changed bool, now time.Time) bool {
	trust := s.judgeTrust()
	trust.Since = s.trust.Since
	if trust.Level != s.trust.Level {
		trust.Since = now
	}
	if trust.Level != s.trust.Level || trust.Summary != s.trust.Summary {
		changed = true
	}
	s.trust = trust
	if s.watch(now) || changed {
		changed = true
		s.seq++
		s.observedAt = now
	}
	return changed
}

// stored records how the last write went: a failure is logged once at the start
// of a streak and shows in the trust verdict until a write succeeds. Callers
// hold mu.
func (s *State) stored(err error, now time.Time) {
	switch {
	case err == nil && s.storeErr != "":
		s.log.Info("attn.db writable again")
		s.storeErr, s.storeFailingSince = "", time.Time{}
	case err != nil && s.storeErr == "":
		s.log.Error("attn.db write failed; what you set isn't kept until it works", "err", err)
		s.storeFailingSince = now
		s.storeErr = firstLine(err.Error())
	case err != nil:
		s.storeErr = firstLine(err.Error())
	}
}

// FolderName is what a card calls the folder at cwd.
func (s *State) FolderName(cwd string) string { return folderOf(cwd, s.opts.HomeDir) }

// folderOf returns how a card names where an agent works: the cwd's last
// element, ~ for the home directory, ? when Claude didn't say.
func folderOf(cwd, home string) string {
	switch {
	case cwd == "":
		return "?"
	case home != "" && filepath.Clean(cwd) == filepath.Clean(home):
		return "~"
	}
	return filepath.Base(cwd)
}

// stamp returns t as the state keeps times: truncated to the millisecond as the
// store keeps them and without a monotonic reading, so a time compares equal to
// itself after a trip through the store and agents compare with ==.
func stamp(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return time.UnixMilli(t.UnixMilli())
}

// firstLine returns the first line of s, cleaned, as the trust verdict quotes
// an error.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return textutil.Clean(line, maxErrorRunes)
}

func storeCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), storeTimeout)
}

func isNotFound(err error) bool { return errors.Is(err, store.ErrNotFound) }

// sortedKeys returns m's keys in order, for deterministic writes.
func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
