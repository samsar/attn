package model

import "time"

// HookEventVersion is the version of HookEvent this attn writes and reads.
const HookEventVersion = 1

// HookEvent is what `attn hook` hands the daemon about one harness hook
// event (POST /v1/hooks and each line of the hook spool), from Claude Code,
// Codex or attn's OpenCode plugin. The hook trims it to what attn reads: prompts
// (except a hash), transcripts, tool output and answers never leave it.
type HookEvent struct {
	V int `json:"v"`
	// ID is minted by the hook, so an event delivered both directly and
	// via the spool is taken once.
	ID string `json:"id"`
	// At is when the hook ran, by its own clock.
	At time.Time `json:"at"`
	// Event is the harness's name for it: a Claude or Codex hook event (Stop,
	// PermissionRequest…), an OpenCode event type (permission.asked…), or
	// an OpenCode plugin report (tabs, server).
	Event     string `json:"event"`
	SessionID string `json:"session_id,omitempty"`
	// Ancestry is the run keys (pid plus kernel start time) of the hook's
	// parent and grandparent, one of which is the Claude that ran it,
	// directly or through a shell. Without it, the session id links the
	// event to its run. For a harness whose events go by process alone, it is
	// the run key of the process that ran the hook, if that is the harness's,
	// and without it the event has no run.
	Ancestry []string `json:"ancestry,omitempty"`
	// Kind is the event's own subtype where it has one: SessionStart's
	// source, SessionEnd's reason, Notification's notification_type,
	// StopFailure's error, PreCompact's trigger, and OpenCode's equivalents.
	Kind string `json:"kind,omitempty"`
	// Tool is the tool a tool event is about (for OpenCode, the
	// permission's action).
	Tool string `json:"tool,omitempty"`
	// Wants is what a permission request asks for: the command, path or
	// URL the tool would use, or the question it asks.
	Wants string `json:"wants,omitempty"`
	// Subagent: the event fired inside a subagent (its input names an
	// agent_id), not the session's own thread.
	Subagent bool `json:"subagent,omitempty"`
	// Agent is that subagent's id, for a harness whose requests stay open until
	// their own thread settles them (Codex).
	Agent string `json:"agent,omitempty"`
	// Background is how many background agents and workflows a Stop lists
	// as still running; nil when the event doesn't say.
	Background *int `json:"background,omitempty"`
	// PromptHash is a UserPromptSubmit's PromptHash, which confirms a reply
	// attn typed; the prompt itself never leaves the hook.
	PromptHash string `json:"prompt_hash,omitempty"`
	// Queued is the message on the harness's queue the event is about, by the
	// id it was put there under: the prompt a turn takes from it (OpenCode's
	// session.inbox.delivered), or a reply of attn's a process put there.
	Queued string `json:"queued,omitempty"`
	// TerminalID is the tab the hook's Claude runs in, from its inherited
	// environment (TerminalIDIn). Empty outside iTerm2 and Rex.
	TerminalID string `json:"terminal_id,omitempty"`
	// Hosted: the process that reports runs in a pane of attn's tmux.
	Hosted bool `json:"hosted,omitempty"`
	// Harness is the sending harness's id; empty for Claude Code, whose
	// hooks may predate this field.
	Harness string `json:"harness,omitempty"`
	// Parent is the conversation that created the event's session, where
	// the event says so (OpenCode's session.created for a subagent).
	Parent string `json:"parent,omitempty"`
	// Tabs, Screen and Version are reported by a process that shows several
	// sessions (OpenCode's TUI plugin): its tabs, the session on screen,
	// and the harness version it runs.
	Tabs    []HookTab `json:"tabs,omitempty"`
	Screen  string    `json:"screen,omitempty"`
	Version string    `json:"version,omitempty"`
	// Waiting is the conversation such a process waits to begin on its home
	// screen, under an id it was started with; nil when it waits on none.
	Waiting *HookWaiting `json:"waiting,omitempty"`
	// Replies: such a process puts attn's replies on its harness's queue.
	Replies bool `json:"replies,omitempty"`
	// PID is the reporting process as it names itself (OpenCode's TUI
	// plugin). It still identifies a TUI that exited before its closing
	// report's hook could read its ancestry.
	PID int `json:"pid,omitempty"`
}

// HarnessOf is e's harness, Claude Code when it names none.
func (e HookEvent) HarnessOf() string {
	if e.Harness == "" {
		return HarnessClaude
	}
	return e.Harness
}

// HookTab is one tab a multi-session process reported. Attention means it
// or one of its subagents asks you something. Model (providerID/id) and
// Window (in tokens) are empty when the process doesn't know them.
type HookTab struct {
	SessionID string `json:"session_id"`
	Active    bool   `json:"active,omitempty"`
	Busy      bool   `json:"busy,omitempty"`
	Attention bool   `json:"attention,omitempty"`
	Model     string `json:"model,omitempty"`
	Window    int64  `json:"window,omitempty"`
}

// HookWaiting is a conversation a process waits to begin as its first
// prompt arrives: the id it was started with and the folder it is in.
type HookWaiting struct {
	SessionID string `json:"session_id"`
	Folder    string `json:"folder"`
}

// PendingKind is what a pending request asks of you.
type PendingKind string

const (
	PendingApproval PendingKind = "approval"
	PendingQuestion PendingKind = "question"
)

// Pending is a permission or question an agent's hooks reported. attn only
// shows it; you answer in the session. It must stay comparable, like the
// state's agents.
type Pending struct {
	// ID names this request while it pends, so a client's action can't land
	// on another prompt.
	ID    string      `json:"id"`
	Kind  PendingKind `json:"kind"`
	Tool  string      `json:"tool"`
	Wants string      `json:"wants,omitempty"`
	Since time.Time   `json:"since"`
	// AfterTurn: the turn that asks has ended, so a prompt begins the next one
	// and leaves this unanswered.
	AfterTurn bool `json:"after_turn,omitempty"`
}

// Exit is how an agent's process ended, as far as attn can tell.
type Exit string

const (
	// ExitOnPurpose: SessionEnd said you ended it (/exit, ctrl-c or ctrl-d
	// twice, /logout).
	ExitOnPurpose Exit = "on_purpose"
	// ExitClosed: its terminal closed or it was told to stop (SessionEnd
	// with reason other).
	ExitClosed Exit = "closed"
	// ExitVanished: it ended without a SessionEnd while its hooks were
	// reporting, so it crashed or was killed.
	ExitVanished Exit = "vanished"
)

// Hooks is how well a harness's hooks are reaching attn.
type Hooks struct {
	// Installed: Claude's user settings run attn's hooks, or OpenCode's
	// config holds attn's plugin.
	Installed bool `json:"installed"`
	// Waiting is what you do before the harness runs attn's hooks, which are in
	// it (Installed is false until then); "" for any other.
	Waiting string `json:"waiting,omitempty"`
	// Unsure is why attn can't tell that the harness runs its hooks, which are
	// in it, and what to do (Installed is false meanwhile); "" for any other.
	Unsure      string    `json:"unsure,omitempty"`
	LastEventAt time.Time `json:"last_event_at,omitzero"`
	// Events counts hook events since the daemon started; FromSpool, those
	// read from the spool.
	Events     int `json:"events"`
	FromSpool  int `json:"from_spool"`
	Unreadable int `json:"unreadable"`
	// Quiet counts agents whose hooks went quiet: a turn began that no hook
	// reported.
	Quiet int `json:"quiet"`
	// Unmatched counts lost events attn couldn't link to a session.
	Unmatched UnmatchedHooks `json:"unmatched"`
	// Reporting is set for a harness whose hooks are an in-process plugin
	// (OpenCode); nil for any other.
	Reporting *Reporting `json:"reporting,omitempty"`
}

// Reporting counts a harness's live processes reporting through attn's
// plugin, as the node last looked.
type Reporting struct {
	Servers int `json:"servers"`
	TUIs    int `json:"tuis"`
}

// UnmatchedHooks counts lost hook events by why they couldn't be linked to
// a session.
type UnmatchedHooks struct {
	// AfterEnd: it arrived after its session's process ended and the exit
	// grace period passed.
	AfterEnd int `json:"after_end"`
	// UnknownSession: no polled session matched its id or process within
	// 30 s (a print session, or one in another config directory).
	UnknownSession int `json:"unknown_session"`
	// NoSession: it named no session and no readable process.
	NoSession int `json:"no_session"`
	// NoProcess: it named no process of the harness's, in a harness whose events
	// go by that alone, whatever session it named: one of a headless copy, or of
	// a server its sessions share.
	NoProcess int `json:"no_process,omitempty"`
}

// Total counts all lost hook events.
func (u UnmatchedHooks) Total() int { return u.AfterEnd + u.UnknownSession + u.NoSession + u.NoProcess }
