// Package model holds the wire types the daemon serves and its clients
// read. Their JSON tags are the contract api/openapi.yaml documents: field
// names are snake_case, optional fields are omitted rather than sent as
// null, and times are RFC 3339 with an offset.
package model

import (
	"slices"
	"strconv"
	"time"
)

// Activity is what an agent's current run is observed doing
// (docs/architecture.md).
type Activity string

const (
	ActivityRunning  Activity = "running"
	ActivityNeedsYou Activity = "needs_you"
	ActivityEnded    Activity = "ended"
	ActivityUnknown  Activity = "unknown"
)

// Because says why an agent needs you, or exited for an ended agent whose
// hold came due. It is empty otherwise.
type Because string

const (
	BecauseApproval Because = "approval"
	BecauseQuestion Because = "question"
	// BecauseDialog is any other dialog Claude reports waiting on, with
	// Claude's own words as the detail.
	BecauseDialog   Because = "dialog"
	BecauseTurnDone Because = "turn_done"
	BecauseError    Because = "error"
	// BecauseExited is an agent whose process ended without you ending it
	// (its terminal closed, it crashed or was killed), or whose process had
	// ended by the time you held it until.
	BecauseExited Because = "exited"
)

// Token names a status color in the shared palette (docs/ui.md). Clients
// map tokens to their own colors.
type Token string

const (
	TokenNeedsBlocking Token = "needs_blocking"
	TokenNeedsTurn     Token = "needs_turn"
	TokenNeedsError    Token = "needs_error"
	TokenRunning       Token = "running"
	TokenWaiting       Token = "waiting"
	TokenPaused        Token = "paused"
	TokenUnknown       Token = "unknown"
	TokenDone          Token = "done"
	TokenDropped       Token = "dropped"
	TokenEnded         Token = "ended"
)

// TitleSource says where an agent's title came from.
type TitleSource string

const (
	TitleFromYou     TitleSource = "you"      // the title you gave it, in place of Claude's
	TitleFromChief   TitleSource = "chief"    // the one the chief of staff gave its task, in place of Claude's too
	TitleFromAITitle TitleSource = "ai_title" // the latest ai-title record in the transcript
	TitleFromName    TitleSource = "name"     // the session name Claude derived
	TitleFromFolder  TitleSource = "folder"   // the last element of the cwd
)

// Given reports whether the title is one given to the agent, by you or the
// chief of staff, in place of its session's own.
func (s TitleSource) Given() bool { return s == TitleFromYou || s == TitleFromChief }

// Kinds of Claude session attn shows.
const (
	KindInteractive = "interactive"
	KindBackground  = "background"
)

// Terminal names the terminal an agent's run is in: the nearest known app
// or multiplexer in its process ancestry.
type Terminal string

const (
	TerminalITerm2  Terminal = "iterm2"
	TerminalGhostty Terminal = "ghostty"
	// TerminalRex is Rex, whose server outlives its app and runs every
	// pane.
	TerminalRex     Terminal = "rex"
	TerminalKitty   Terminal = "kitty"
	TerminalWezTerm Terminal = "wezterm"
	// TerminalApple is macOS's Terminal.app.
	TerminalApple  Terminal = "apple_terminal"
	TerminalVSCode Terminal = "vscode"
	TerminalTmux   Terminal = "tmux"
)

// Name is t's display name, "" for an unknown terminal.
func (t Terminal) Name() string {
	switch t {
	case TerminalITerm2:
		return "iTerm2"
	case TerminalGhostty:
		return "Ghostty"
	case TerminalRex:
		return "Rex"
	case TerminalKitty:
		return "kitty"
	case TerminalWezTerm:
		return "WezTerm"
	case TerminalApple:
		return "Terminal"
	case TerminalVSCode:
		return "VS Code"
	case TerminalTmux:
		return "tmux"
	}
	return ""
}

// Runtime is what hosts an agent's live run: attn's own tmux server for
// an agent attn started (attn new). An adopted agent has none, which a
// move names as adopted.
type Runtime string

const (
	// RuntimeTmux is attn's own tmux server (internal/runtime/tmux).
	RuntimeTmux Runtime = "tmux"
	// RuntimeAdopted is a terminal of yours where you started a session
	// attn adopted.
	RuntimeAdopted Runtime = "adopted"
)

// Place is where a terminal shows a hosted agent: in the board's own tab
// in place of the board (Enter, attn attach --board), in the split beside
// a board (b, attn attach --beside), or in any other terminal, which attn
// calls a tab.
type Place string

const (
	PlaceTab   Place = "tab"
	PlaceSplit Place = "split"
	PlaceBoard Place = "board"
)

// Display is how every client draws a status: one glyph, one label, one
// color token.
type Display struct {
	Glyph string `json:"glyph"`
	Label string `json:"label"`
	Token Token  `json:"token"`
}

// Agent is one row: a harness instance on a host.
type Agent struct {
	ID string `json:"id"`
	// Title is yours, else the chief of staff's, for a task of its, else the
	// harness's session title. SessionTitle keeps the harness's while another
	// replaces it.
	Title              string      `json:"title"`
	TitleSource        TitleSource `json:"title_source"`
	SessionTitle       string      `json:"session_title,omitempty"`
	SessionTitleSource TitleSource `json:"session_title_source,omitempty"`
	// Goal and DoneWhen are yours, or the chief of staff's until you write
	// them: what it is for, and how you'll know it's done.
	Goal     string `json:"goal,omitempty"`
	DoneWhen string `json:"done_when,omitempty"`
	// CreatedAt is when the process attn first saw it in started, as far
	// as the node can tell.
	CreatedAt time.Time `json:"created_at"`
	// Task is the task the chief of staff started it for.
	Task   string `json:"task,omitempty"`
	Folder string `json:"folder"`
	Cwd    string `json:"cwd"`
	Host   string `json:"host"`
	// Machine is its host's machine, as that host's provider last said,
	// while the host doesn't answer and the machine isn't running (asleep,
	// stopped, starting, missing or in error), and MachineSince since when.
	// Both are absent otherwise: on this Mac, on a host of no provider or
	// whose machine runs, and once its run has ended.
	Machine      MachineState `json:"machine,omitempty"`
	MachineSince time.Time    `json:"machine_since,omitzero"`
	Harness      string       `json:"harness"`
	Kind         string       `json:"kind"`
	PID          int          `json:"pid,omitempty"`
	// TTY is its live run's controlling terminal (/dev/ttys003) and
	// Terminal the terminal it is in; absent when unknown or ended. A
	// Claude background session is placed at the pane of the session that
	// handed it over; with none, it has a pty of its own and no terminal.
	TTY      string   `json:"tty,omitempty"`
	Terminal Terminal `json:"terminal,omitempty"`
	// TerminalID is the terminal app's id for the run's tab, from its hooks
	// (iTerm2's session id or a RexPane). Clients find the tab by it
	// first, then by the tty. Absent when the hooks haven't said (outside
	// iTerm2 and Rex, an older hook, a daemon restarted since the last
	// hook).
	TerminalID string `json:"terminal_id,omitempty"`
	// Runtime and RunID are set for a live run attn started (attn new),
	// which `attn attach <id>` opens; absent for adopted or ended runs.
	Runtime Runtime `json:"runtime,omitempty"`
	RunID   string  `json:"run_id,omitempty"`
	// Attached means a terminal shows its hosted run, per attn's tmux at
	// the last poll. attn types no reply where you may be typing; a client
	// sends you there instead. AttachedIn is where, when tmux said.
	Attached   bool  `json:"attached,omitempty"`
	AttachedIn Place `json:"attached_in,omitempty"`
	// Job is Claude's id for a background session (claude --bg, or one
	// handed to Claude's background host), as `claude attach` takes it.
	// ShownBy is the hosted run whose pane shows that session, which Enter
	// goes to. Both absent for other runs and once the run has ended.
	Job     string   `json:"job,omitempty"`
	ShownBy *ShownBy `json:"shown_by,omitempty"`
	// Tab is its live session's place among the TUI's tabs when that TUI
	// has more than one (OpenCode: tab 2 of 3); absent otherwise.
	Tab *Tab `json:"tab,omitempty"`
	// Busy says what ending a hosted agent's Claude would cut short, in
	// words that follow its title ("is working", "has 2 subagents
	// running"). Done and drop end it unasked only while Busy is empty.
	// Absent for agents attn doesn't end (adopted, or process ended).
	Busy      string   `json:"busy,omitempty"`
	SessionID string   `json:"session_id,omitempty"`
	State     State    `json:"state"`
	Intent    Intent   `json:"intent"`
	Activity  Activity `json:"activity"`
	Because   Because  `json:"because,omitempty"`
	// Lost is set while State is unknown: what attn last knew of it.
	Lost *Lost `json:"lost,omitempty"`
	// WaitingOn, Note and Until qualify the intent. Until is when a pause
	// or a timed wait ends by itself.
	WaitingOn WaitingOn `json:"waiting_on,omitempty"`
	Note      string    `json:"note,omitempty"`
	Until     time.Time `json:"until,omitzero"`
	Detail    string    `json:"detail"`
	Display   Display   `json:"display"`
	// Since is when the agent entered its state.
	Since time.Time `json:"since"`
	// Left is set while it is off the board.
	Left *Left `json:"left,omitempty"`
	// Unread: something you didn't do happened since you last marked it
	// seen.
	Unread  bool     `json:"unread"`
	Pending *Pending `json:"pending,omitempty"`
	// Turn is an opaque name for a hosted run's current turn. A reply is
	// bound to it (ReplyRequest) and refused once the agent moves on.
	Turn string `json:"turn,omitempty"`
	// HeardAt is when its live run's hooks last reported.
	HeardAt time.Time `json:"heard_at,omitzero"`
	// Model is the model of the live conversation's last response.
	Context *Context `json:"context,omitempty"`
	Model   string   `json:"model,omitempty"`
	// Spent is what the live conversation has spent, as its harness
	// records it; absent for a harness that records none (Claude Code,
	// whose tokens attn's stats count) and once the run has ended.
	Spent *Spent `json:"spent,omitempty"`
	// Version is the live run's Claude Code version, per Claude's session
	// registry. Restart is an open restart onto the installed Claude.
	Version string   `json:"version,omitempty"`
	Restart *Restart `json:"restart,omitempty"`
	// Move is an open move into attn's tmux.
	Move *Move `json:"move,omitempty"`
	// Parent is the agent whose conversation started this background job
	// (claude --bg). The board shows the job under its parent, not as an
	// agent of its own, except while it waits on you.
	Parent string `json:"parent,omitempty"`
	// Actions name the registry actions that apply to the agent now.
	Actions []string `json:"actions,omitempty"`
}

// ShownBy is the hosted run whose pane shows another agent's live run,
// with Attached and AttachedIn as on Agent.
type ShownBy struct {
	RunID      string `json:"run_id"`
	Attached   bool   `json:"attached,omitempty"`
	AttachedIn Place  `json:"attached_in,omitempty"`
}

// Tab is a session's place among its TUI's tabs: the Nth of Of, from 1 in
// the TUI's order.
type Tab struct {
	N  int `json:"n"`
	Of int `json:"of"`
}

// Words is t as "tab 2 of 3".
func (t Tab) Words() string { return "tab " + strconv.Itoa(t.N) + " of " + strconv.Itoa(t.Of) }

// Hosted reports whether attn hosts a's live run in its own tmux.
func (a Agent) Hosted() bool { return a.Runtime == RuntimeTmux }

// TerminalName names the terminal a's run is in, "" when unknown.
func (a Agent) TerminalName() string {
	if a.Hosted() {
		return "attn's tmux"
	}
	return a.Terminal.Name()
}

// AttachCommand is the command that opens a hosted agent in a terminal.
func (a Agent) AttachCommand() string { return "attn attach " + a.ID }

// ColumnID names a board column.
type ColumnID string

const (
	ColumnNeedsYou ColumnID = "needs_you"
	ColumnRunning  ColumnID = "running"
	ColumnWaiting  ColumnID = "waiting"
	ColumnPaused   ColumnID = "paused"
)

// Board is the board view: its columns, each in attention order, narrowed
// by any search.
type Board struct {
	View       string    `json:"view"`
	Seq        uint64    `json:"seq"`
	ObservedAt time.Time `json:"observed_at,omitzero"`
	// Search is the search as the daemon read it; empty from a daemon that
	// doesn't search the board.
	Search string `json:"search,omitempty"`
	// Counts cover the whole board, whatever the search.
	Counts Counts `json:"counts"`
	// Attention is what the tab's title and tmux's status line sum up of
	// the whole board, a short loss of sight left out (Agent.Counted); nil
	// from a daemon that predates it.
	Attention *Attention `json:"attention,omitempty"`
	Columns   []Column   `json:"columns"`
	// Installed is the installed Claude Code version and Behind the board's
	// agents on an older one. Both are kept for compatibility; Harnesses
	// says the same of every harness.
	Installed string `json:"installed,omitempty"`
	Behind    int    `json:"behind,omitempty"`
	// Harnesses lists each harness whose install names its version, in the
	// node's order.
	Harnesses []HarnessVersions `json:"harnesses"`
	// AskStar says the board should ask for a star now, the one time attn
	// asks; absent otherwise, as from a daemon that predates the ask.
	AskStar bool `json:"ask_star,omitempty"`
}

// HarnessVersions is a harness's installed version and how many board
// agents run an older one, whatever the search.
type HarnessVersions struct {
	ID        string `json:"id"`
	Installed string `json:"installed"`
	Behind    int    `json:"behind"`
}

// Counts are the board's agents per state.
type Counts struct {
	NeedsYou int `json:"needs_you"`
	Running  int `json:"running"`
	Unknown  int `json:"unknown"`
	Waiting  int `json:"waiting"`
	Paused   int `json:"paused"`
	Total    int `json:"total"`
}

// Column is one board column. Matching counts the agents the search
// matches (all, without one), which Rows holds.
type Column struct {
	ID       ColumnID `json:"id"`
	Label    string   `json:"label"`
	Glyph    string   `json:"glyph"`
	Token    Token    `json:"token"`
	Count    int      `json:"count"`
	Matching int      `json:"matching"`
	Rows     []Agent  `json:"rows"`
}

// AgentList is every agent attn follows, in attention order: the board's,
// then live ones you marked done or dropped, then ended runs Claude still
// lists. The Archived view has every agent off the board.
type AgentList struct {
	Seq    uint64  `json:"seq"`
	Agents []Agent `json:"agents"`
}

// TrustLevel says whether attn can trust what it shows.
type TrustLevel string

const (
	TrustOK       TrustLevel = "ok"
	TrustDegraded TrustLevel = "degraded"
)

// Status is whether attn can trust what it shows, and why.
type Status struct {
	Trust    Trust       `json:"trust"`
	Agents   AgentCounts `json:"agents"`
	Poll     Poll        `json:"poll"`
	Store    StoreInfo   `json:"store"`
	Hooks    Hooks       `json:"hooks"`
	Usage    UsageSource `json:"usage"`
	Watchers int         `json:"watchers"`
	Daemon   DaemonInfo  `json:"daemon"`
	Claude   ClaudeInfo  `json:"claude"`
	Config   ConfigFile  `json:"config"`
	// Harnesses is the daemon's harnesses, in its node's order. Poll,
	// Hooks, Usage and Claude are Claude's, kept for compatibility.
	Harnesses []HarnessStatus `json:"harnesses"`
	// Tokens is absent from a daemon that runs no token reader.
	Tokens *TokensStatus `json:"tokens,omitempty"`
	// Transcripts is absent from a daemon that keeps no transcripts.
	Transcripts *TranscriptsStatus `json:"transcripts,omitempty"`
	// Search is absent from a daemon that indexes no conversations.
	Search *SearchStatus `json:"search,omitempty"`
	// Clients is the clients heard from in the last hour on another build,
	// most recent first, such as an attn mcp left on an older build.
	Clients []ClientBuild `json:"clients,omitempty"`
}

// HarnessClaude is Claude Code's id, the same in attn.db, config.yaml, the
// API and the node contract, and the default harness when config.yaml
// names none.
const HarnessClaude = "claude"

// HarnessOpenCode is OpenCode's id (V2, from 2.0.30). attn observes its
// sessions but starts none of them yet.
const HarnessOpenCode = "opencode"

// HarnessCodex is OpenAI Codex's id (from 0.180).
const HarnessCodex = "codex"

// HarnessAntigravity is the id of Antigravity's CLI, agy (from 1.6.3).
const HarnessAntigravity = "antigravity"

// The harness capabilities attn gates on, as a node's handshake and the
// daemon's status name them (internal/harness, Capabilities).
const (
	// CapTranscripts reads a harness's sessions: transcripts, background
	// work and facts.
	CapTranscripts = "transcripts"
	// CapUsage meters its account's use against limits.
	CapUsage = "usage"
	// CapServed is a harness whose turns outlive the client showing them:
	// its sessions live in a server of its own (OpenCode's).
	CapServed = "served"
	// CapHostsAlone is a served harness that runs each session attn hosts in
	// that session's own process, so its turn ends with it (Codex).
	CapHostsAlone = "hosts_alone"
	// CapQuit is a harness whose runs quit on ctrl+c, as attn ends them.
	CapQuit = "quit"
	// CapInterrupt stops a turn apart from its client.
	CapInterrupt = "interrupt"
	// CapRestart, CapMove and CapReply: attn restarts the harness's runs
	// onto a new version, moves those you started into its tmux, and
	// sends them replies: typed at their prompts, or, with CapQueue, put on
	// the queue the harness keeps for each conversation.
	CapRestart = "restart"
	CapMove    = "move"
	CapReply   = "reply"
	CapQueue   = "queue"
	// CapSaid is a node's: it gives what was said in its harnesses' conversations,
	// for the index a search goes through.
	CapSaid = "said"
)

// HarnessStatus is a harness the daemon runs. Default means runs start on
// it when none is asked for. Path and Version are absent until the node
// resolves them. Capabilities are the harness interface parts its adapter
// has ("hooks", "transcripts", "end", "quit", "arguments", "usage",
// "versions", "desk", "tokens", "served", "hosts_alone", "begin",
// "interrupt", "restart", "move", "reply", "queue").
type HarnessStatus struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Default bool   `json:"default"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	// Missing: its CLI isn't installed, or isn't where the daemon looks.
	Missing bool `json:"missing,omitempty"`
	// ServerVersion is the version of the harness's running server, for one
	// whose sessions live in a server (OpenCode's); absent while none
	// reports. A start whose Version differs replaces that server.
	ServerVersion string   `json:"server_version,omitempty"`
	Capabilities  []string `json:"capabilities"`
	// Poll and Hooks are this harness's own; status.poll and status.hooks
	// are Claude's.
	Poll  Poll  `json:"poll"`
	Hooks Hooks `json:"hooks"`
	// Usage is where this harness's usage numbers come from, for one that
	// meters its use; absent for Claude, whose status.usage is.
	Usage *UsageSource `json:"usage,omitempty"`
}

// NoneInstalled reports whether the daemon found none of the harnesses it runs.
func (s Status) NoneInstalled() bool {
	return len(s.Harnesses) > 0 && !slices.ContainsFunc(s.Harnesses, func(h HarnessStatus) bool { return !h.Missing })
}

// UnreadWords says that attn doesn't read the sessions of harness id, as the board
// does; "" where it does, or where s doesn't list that harness.
func (s Status) UnreadWords(id string) string {
	i := slices.IndexFunc(s.Harnesses, func(h HarnessStatus) bool { return h.ID == id })
	if i < 0 || slices.Contains(s.Harnesses[i].Capabilities, CapTranscripts) {
		return ""
	}
	return "attn doesn't read " + s.Harnesses[i].Name + "'s sessions"
}

// UntoldWords says that attn can't tell whether it reads the sessions of harness id,
// where err kept the daemon's status from it.
func UntoldWords(id string, err error) string {
	return "attn can't tell whether it reads " + HarnessWordsOf(id).Word + "'s sessions: " + err.Error()
}

// StoreInfo is how attn.db is doing.
type StoreInfo struct {
	// SizeBytes includes the write-ahead log.
	SizeBytes    int64     `json:"size_bytes"`
	LastBackupAt time.Time `json:"last_backup_at,omitzero"`
	// BackupError is why the last daily backup failed.
	BackupError string `json:"backup_error,omitempty"`
	// WriteError is why writes have failed since FailingSince.
	WriteError   string    `json:"write_error,omitempty"`
	FailingSince time.Time `json:"failing_since,omitzero"`
}

// Trust is the one-line verdict a status bar shows.
type Trust struct {
	Level   TrustLevel `json:"level"`
	Summary string     `json:"summary"`
	Since   time.Time  `json:"since"`
}

// AgentCounts counts agents; Reporting is Total minus Unknown.
type AgentCounts struct {
	Total     int `json:"total"`
	Reporting int `json:"reporting"`
	Unknown   int `json:"unknown"`
}

// Poll is the health of a harness's observations: Claude's `claude
// agents --json`, OpenCode's database reads.
type Poll struct {
	IntervalMS          int64     `json:"interval_ms"`
	LastAttemptAt       time.Time `json:"last_attempt_at,omitzero"`
	LastSuccessAt       time.Time `json:"last_success_at,omitzero"`
	AgeMS               *int64    `json:"age_ms,omitempty"`
	DurationMS          int64     `json:"duration_ms"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
	LastError           string    `json:"last_error,omitempty"`
	SkippedEntries      int       `json:"skipped_entries"`
	IgnoredEntries      int       `json:"ignored_entries"`
}

// DaemonInfo identifies the daemon that answered.
type DaemonInfo struct {
	PID       int       `json:"pid"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	Home      string    `json:"home"`
	Socket    string    `json:"socket"`
	// Executable is the file the daemon runs; older daemons report none.
	Executable *Executable `json:"executable,omitempty"`
	// UpgradeRefused is why the build now at the daemon's path doesn't take its
	// place; absent while none is there, or it can.
	UpgradeRefused string `json:"upgrade_refused,omitempty"`
}

// ClaudeInfo is the Claude Code the daemon polls. Path is absent until a
// poll has resolved it.
type ClaudeInfo struct {
	Path string `json:"path,omitempty"`
	// Version is the Claude Code at Path, as its path names it.
	Version   string `json:"version,omitempty"`
	ConfigDir string `json:"config_dir"`
}

// Health is GET /v1/healthz: the daemon's identity, which clients check
// before trusting the socket, and its build.
type Health struct {
	Status    string    `json:"status"`
	PID       int       `json:"pid"`
	Home      string    `json:"home"`
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
	// Executable is the file the daemon runs; older daemons report none.
	Executable *Executable `json:"executable,omitempty"`
	// Schema is attn.db's schema version, which an attn that knows only
	// older ones can't open. Older daemons report none.
	Schema int64 `json:"schema,omitempty"`
}

// Executable is the file a daemon runs: the path it was started as and the
// device and inode it led to then. Two builds can share a version but
// never an inode while the daemon runs one of them.
type Executable struct {
	Path   string `json:"path,omitempty"`
	Device int64  `json:"device,omitempty"`
	Inode  uint64 `json:"inode,omitempty"`
}

// Known reports whether e names a file: no file has inode 0.
func (e Executable) Known() bool { return e.Inode != 0 }

// SameFile reports whether e and o are known to be one file.
func (e Executable) SameFile(o Executable) bool {
	return e.Known() && e.Device == o.Device && e.Inode == o.Inode
}

// ProblemProcessEnded refuses an action that needs the agent's ended
// process when attn can't restart it; the detail says how to pick the
// agent up yourself.
const ProblemProcessEnded = "urn:attn:problem:process-ended"

// ProblemCantResume says attn didn't resume an ended agent: a resume is
// already under way, or it failed. The detail says which, and why.
const ProblemCantResume = "urn:attn:problem:cant-resume"

// ProblemWorking refuses done or drop of a hosted agent whose Claude is
// working, asked without a ProcessChoice, since ending it would cut the
// work short. The detail says what it is doing, as Agent.Busy does.
const ProblemWorking = "urn:attn:problem:working"

// ProblemCantEnd refuses ProcessEnd for an agent attn didn't start: attn
// never ends a process it didn't start.
const ProblemCantEnd = "urn:attn:problem:cant-end"

// ProblemEnding refuses ProcessKeep for a Claude an earlier done or drop
// is already ending.
const ProblemEnding = "urn:attn:problem:ending"

// Problem is an RFC 7807 problem detail. RequestID is the response's
// X-Request-Id, also on the daemon's log line for a server error.
type Problem struct {
	Type      string `json:"type"`
	Title     string `json:"title"`
	Status    int    `json:"status"`
	Detail    string `json:"detail,omitempty"`
	Instance  string `json:"instance"`
	RequestID string `json:"request_id"`
}

// Notice is the data of a watch stream's reset and change events.
type Notice struct {
	Seq uint64 `json:"seq"`
}
