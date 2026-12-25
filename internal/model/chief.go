package model

import (
	"slices"
	"strings"
	"time"
)

// ChiefSetting is config.yaml's chief: key. Off stops attn starting the
// chief of staff's desk (one already running runs on until you end it).
// Errands turns on the errands that send a packet to the provider on their
// own: the card errands after an agent's turn, and memory's (its compactor
// and the desk's handoff); each kind is off by default. Rotate is when the
// desk changes shift, meaning nothing while memory's errands are off. An
// empty Harness means the default.
type ChiefSetting struct {
	Off     bool
	Harness string
	Errands ErrandKinds
	Rotate  Rotate
}

// ErrandKinds is which of the chief's errands config.yaml turns on.
type ErrandKinds struct {
	Cards  bool
	Memory bool
}

// AllErrands is errands: on.
var AllErrands = ErrandKinds{Cards: true, Memory: true}

// Rotate is when attn begins a new desk on its own: daily (the default)
// once you have been away 6 hours, context once its context passes 60%
// while it is quiet, or never.
type Rotate string

const (
	RotateDaily   Rotate = "daily"
	RotateContext Rotate = "context"
	RotateNever   Rotate = "never"
)

// Rotation is s's rule, daily where config.yaml gives none.
func (s ChiefSetting) Rotation() Rotate {
	if s.Rotate == "" {
		return RotateDaily
	}
	return s.Rotate
}

// Chief is GET /v1/chief and the answer to POST /v1/chief: the chief of
// staff's desk, a session attn hosts in its own home and keeps off the
// board's columns.
type Chief struct {
	Seq uint64 `json:"seq"`
	Off bool   `json:"off,omitempty"`
	// Config is the desk's configuration folder, outside Home, which only
	// attn writes.
	Harness string `json:"harness"`
	Home    string `json:"home"`
	Config  string `json:"config"`
	// CantStart says why attn can't start it now (chief: off, a harness
	// that can't enforce its rules, a Claude too old).
	CantStart string `json:"cant_start,omitempty"`
	// Running means a run in its home is running or starting. One whose
	// Claude the poll saw exit doesn't count, though tmux may still host
	// it for a moment.
	Running bool       `json:"running"`
	Run     *HostedRun `json:"run,omitempty"`
	// Desk is the desk's agent: the running one, else the last that ran
	// (whose conversation attn chief resumes). Absent before any ran and
	// while a starting one isn't listed by its harness yet.
	Desk *Agent `json:"desk,omitempty"`
	// Paused says why the chief's errands are on hold: the account past
	// 80% of its 5h window ("5h at 83%") or 90% of another, or at a limit an
	// errand ran into ("Codex's usage limit is reached, until 15:04"), or
	// refused for how its harness is set up or signed in ("codex is signed out:
	// codex login signs in; attn tries again at 15:04"), or the day's errand
	// budget spent ("150 errands today").
	Paused string `json:"paused,omitempty"`
	// Lifecycle is absent while no desk runs.
	Lifecycle *ChiefLifecycle `json:"lifecycle,omitempty"`
	// Memory is what memory holds, and why its compactor waits, whether or
	// not a desk runs; absent where this daemon keeps no memory or can't
	// read it.
	Memory *ChiefMemory `json:"memory,omitempty"`
	// Desks are the earlier desks' conversations, the newest first, 10 at
	// most, each resumable unless its transcript is gone.
	Desks []ChiefDeskPast `json:"desks"`
	// Proposals counts the chief's proposals that wait on you.
	Proposals *ChiefProposals `json:"proposals,omitempty"`
}

// ProposalsOpen is how many of the chief's proposals wait on you: none
// where the daemon keeps none.
func (c Chief) ProposalsOpen() int {
	if c.Proposals == nil {
		return 0
	}
	return c.Proposals.Open
}

// ChiefLifecycle is the running desk's life: when it last started (a
// reload counts), the attn build that started it, whether that is the
// daemon's, and whether its tools are the daemon's (that build's, or its
// attn mcp relaying the daemon's), the Claude it runs and the one
// installed, its context, its reloads, and any new desk you asked for
// meanwhile.
type ChiefLifecycle struct {
	StartedAt    time.Time     `json:"started_at,omitzero"`
	Build        string        `json:"build,omitempty"`
	BuildCurrent bool          `json:"build_current"`
	ToolsCurrent bool          `json:"tools_current"`
	Claude       string        `json:"claude,omitempty"`
	Installed    string        `json:"installed,omitempty"`
	Context      *Context      `json:"context,omitempty"`
	Reload       ChiefReload   `json:"reload"`
	NewDesk      *ChiefNewDesk `json:"new_desk,omitempty"`
	// Shift is when the desk next changes shift, and how the last went.
	Shift ChiefShift `json:"shift"`
}

// BeganWhy is why a desk's conversation began: the first desk, a shift
// change by attn (daily or context), or you asking (n, attn chief --new,
// an earlier desk resumed).
type BeganWhy string

const (
	BeganFirst   BeganWhy = "first"
	BeganDaily   BeganWhy = "daily"
	BeganContext BeganWhy = "context"
	BeganAsked   BeganWhy = "asked"
)

// Handoff is how a desk's conversation was handed into memory as the next
// began: done, failed or skipped (Why says why), off (memory's errands
// off), or "" while it hasn't been.
type Handoff string

const (
	HandoffNone    Handoff = ""
	HandoffDone    Handoff = "done"
	HandoffFailed  Handoff = "failed"
	HandoffSkipped Handoff = "skipped"
	HandoffOff     Handoff = "off"
)

// ChiefShift is the shift change: its rule, why none comes on its own
// (Off), whether one is due and what it waits for, a handoff under way for
// it (HandingOff, since when), and the last one.
type ChiefShift struct {
	Rule       Rotate          `json:"rule"`
	Off        string          `json:"off,omitempty"`
	Due        BeganWhy        `json:"due,omitempty"`
	Waits      string          `json:"waits,omitempty"`
	HandingOff time.Time       `json:"handing_off,omitzero"`
	Last       *ChiefShiftLast `json:"last,omitempty"`
}

// ChiefShiftLast is when the running desk began, why, and how the one
// before it handed off: its lines, or why none.
type ChiefShiftLast struct {
	At      time.Time `json:"at"`
	Why     BeganWhy  `json:"why"`
	Handoff Handoff   `json:"handoff"`
	Lines   int       `json:"lines"`
	Detail  string    `json:"detail,omitempty"`
}

// ChiefMemory is memory at a glance: its notes, the summaries due and when
// the compactor last merged, and why it waits or memory's errands are off.
type ChiefMemory struct {
	Notes    int       `json:"notes"`
	Due      int       `json:"due"`
	MergedAt time.Time `json:"merged_at,omitzero"`
	Waits    string    `json:"waits,omitempty"`
}

// ChiefDeskPast is an earlier desk's conversation: its agent, when it
// began and why, when another took its place, its handoff and lines, and
// whether attn can resume it.
type ChiefDeskPast struct {
	Agent     string    `json:"agent"`
	BeganAt   time.Time `json:"began_at"`
	BeganWhy  BeganWhy  `json:"began_why"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Handoff   Handoff   `json:"handoff"`
	Lines     int       `json:"lines"`
	Resumable bool      `json:"resumable"`
}

// ReloadCause is why attn reloads the desk in place. The prompt is attn's
// words and yours; the recipe is the rest (its arguments, attn mcp's and
// its settings files).
type ReloadCause string

const (
	ReloadBuild  ReloadCause = "build"
	ReloadPrompt ReloadCause = "prompt"
	ReloadRecipe ReloadCause = "recipe"
	ReloadClaude ReloadCause = "claude"
	// ReloadMemory: a note its prompt's memory held was forgotten.
	ReloadMemory ReloadCause = "memory"
)

// ReloadCauses is every cause, in the order words list them.
var ReloadCauses = []ReloadCause{ReloadBuild, ReloadClaude, ReloadPrompt, ReloadRecipe, ReloadMemory}

// Reason is why c reloads the desk, in words.
func (c ReloadCause) Reason() string {
	switch c {
	case ReloadBuild:
		return "attn's build changed"
	case ReloadClaude:
		return "a newer Claude is installed"
	case ReloadPrompt:
		return "its prompt changed"
	case ReloadRecipe:
		return "its recipe changed"
	case ReloadMemory:
		return "a note in its memory was forgotten"
	}
	return string(c)
}

// ReloadReasons is causes in words, joined: "attn's build changed, its
// prompt changed".
func ReloadReasons(causes []ReloadCause) string {
	words := make([]string, 0, len(causes))
	for _, c := range causes {
		words = append(words, c.Reason())
	}
	return strings.Join(words, ", ")
}

// ReloadOnto is what a reload moves the desk onto, in words that follow
// "onto"; "" when neither the build nor Claude is among the causes.
func ReloadOnto(causes []ReloadCause, build, claude string) string {
	var onto []string
	if slices.Contains(causes, ReloadBuild) && build != "" {
		onto = append(onto, "build "+build)
	}
	if slices.Contains(causes, ReloadClaude) && claude != "" {
		onto = append(onto, "Claude "+claude)
	}
	return strings.Join(onto, " and ")
}

// ChiefReload is the desk's pending reload and its last finished one.
type ChiefReload struct {
	Waiting *ReloadWaiting `json:"waiting,omitempty"`
	Last    *ReloadLast    `json:"last,omitempty"`
}

// ReloadWaiting is a desk reload under way: its restart operation and
// state, its causes, and what it waits for, in words that follow "waits
// for" ("its turn to end", "you to leave it").
type ReloadWaiting struct {
	Operation string         `json:"operation"`
	State     OperationState `json:"state"`
	Causes    []ReloadCause  `json:"causes"`
	Waits     string         `json:"waits,omitempty"`
	Build     string         `json:"build,omitempty"`
	Claude    string         `json:"claude,omitempty"`
}

// ReloadLast is the desk's last reload. State is started, failed or
// skipped, with Why unless it started.
type ReloadLast struct {
	At     time.Time      `json:"at"`
	Causes []ReloadCause  `json:"causes"`
	State  OperationState `json:"state"`
	Why    string         `json:"why,omitempty"`
}

// ChiefNewDesk is a new desk you asked for while one runs; it begins once
// the running desk ends its turn. Failed says why it didn't begin.
type ChiefNewDesk struct {
	AskedAt time.Time `json:"asked_at"`
	Waits   string    `json:"waits,omitempty"`
	Failed  string    `json:"failed,omitempty"`
}

// WaitsOnYou reports whether the desk needs you and you haven't looked
// since; the board's app bar and tab title show it.
func (c Chief) WaitsOnYou() bool {
	if !c.Running || c.Desk == nil {
		return false
	}
	st, _ := c.Desk.Counted()
	unread := c.Desk.Unread
	if st != c.Desk.State {
		unread = c.Desk.Lost.Unread // that attn lost sight of it is no reply
	}
	return st == StateNeedsYou && unread
}

// Unseen reports whether the running desk counts as unknown, so that WaitsOnYou
// can't say either. A daemon that predates Lost doesn't say for how long it has
// been so, and a gap may be of one look.
func (c Chief) Unseen() bool {
	if !c.Running || c.Desk == nil || c.Desk.Lost == nil {
		return false
	}
	st, _ := c.Desk.Counted()
	return st == StateUnknown
}

// NewDeskWaits reports whether a new desk you asked for waits for the
// desk running to end its turn.
func (c Chief) NewDeskWaits() bool {
	return c.Lifecycle != nil && c.Lifecycle.NewDesk != nil && c.Lifecycle.NewDesk.Failed == ""
}

// ChiefRequest is POST /v1/chief: start the desk, resuming its last
// conversation or, with New, beginning another, or with Desk resuming an
// earlier desk's (its agent). Env is the caller's environment (your login
// shell's when empty). A running desk is the answer, except with New or
// Desk, which replace it once its turn ends.
type ChiefRequest struct {
	New  bool     `json:"new,omitempty"`
	Desk string   `json:"desk,omitempty"`
	Env  []string `json:"env,omitempty"`
}

// ShiftHandingOff reports whether a shift change's handoff runs, and since
// when: a client asking for the desk waits for the new one meanwhile.
func (c Chief) ShiftHandingOff() (time.Time, bool) {
	if c.Lifecycle == nil || c.Lifecycle.Shift.HandingOff.IsZero() {
		return time.Time{}, false
	}
	return c.Lifecycle.Shift.HandingOff, true
}

// ProblemChiefHome refuses to start an agent in the chief of staff's home;
// only attn chief starts one there.
const ProblemChiefHome = "urn:attn:problem:chief-home"

// ProblemCantStartChief refuses to start the chief's desk; the detail says
// why (chief: off, an unfit harness, a Claude too old, a new desk already
// pending).
const ProblemCantStartChief = "urn:attn:problem:cant-start-chief"
