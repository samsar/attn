package model

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// ChiefSetting is config.yaml's chief: key. Off stops attn starting the
// chief of staff's desk and its agents (those already running run on until you
// end them). An empty Harness means the default, as does an Agents or
// StartsADay of 0 (MostAgents, MostADay).
type ChiefSetting struct {
	Off        bool
	Harness    string
	Agents     int
	StartsADay int
	// NoReview: attn never tells the desk that a week of what you typed in all your
	// sessions is there to learn from.
	NoReview bool
}

// How many of the chief's agents are at work at once, and how many tasks it
// gives in a day, unless config.yaml says otherwise.
const (
	ChiefAgents     = 5
	ChiefStartsADay = 30
)

// MostAgents is how many of the chief's agents may be at work at once.
func (c ChiefSetting) MostAgents() int { return cmp.Or(c.Agents, ChiefAgents) }

// MostADay is how many tasks the chief may give in a day.
func (c ChiefSetting) MostADay() int { return cmp.Or(c.StartsADay, ChiefStartsADay) }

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
	// Lifecycle is absent while no desk runs.
	Lifecycle *ChiefLifecycle `json:"lifecycle,omitempty"`
	// Memory is what memory holds, whether or not a desk runs; absent where
	// this daemon keeps no memory or can't read it.
	Memory *ChiefMemory `json:"memory,omitempty"`
	// Desks are the earlier desks' conversations, the newest first, 10 at
	// most, each resumable unless its transcript is gone.
	Desks []ChiefDeskPast `json:"desks"`
	// Instructions is the chief's own instructions, as you last accepted a change
	// to them or wrote them; absent where nothing was ever in them.
	Instructions *ChiefInstructions `json:"instructions,omitempty"`
	// Proposals counts the chief's proposals that wait on you.
	Proposals *ChiefProposals `json:"proposals,omitempty"`
	// Says are the lines the chief has for you, the oldest first: one for a task
	// at most, and one of no task. One that offers answers stays until you answer
	// it, there or at the desk, or its task moves on; any other until you go to the
	// desk.
	Says []ChiefSays `json:"lines,omitempty"`
	// News is what attn has to tell the desk of its agents and hasn't yet;
	// absent for nothing.
	News *ChiefNews `json:"news,omitempty"`
}

// ChiefSays is a line the chief has for you: when it said it, the task it is
// about, "" for none, why it asks, and the answers it offers, with the one it
// suggests, counted from 1, 0 for none.
type ChiefSays struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Text    string    `json:"text"`
	Task    string    `json:"task,omitempty"`
	Why     string    `json:"why,omitempty"`
	Choices []string  `json:"choices,omitempty"`
	Suggest int       `json:"suggest,omitempty"`
}

// AnswerChief is POST /v1/chief/lines/{id}/answer: your answer to a line of the
// chief's, one it offered or your own words, which attn tells its desk.
type AnswerChief struct {
	Text string `json:"text"`
}

// ChiefNews is news of the chief's agents that its desk wasn't told: of how many
// tasks and answers of yours, and what it waits for, in words that follow "waits for", or why the desk
// can't be started; "" for its moment. TypedSince is since when it waits for you to
// send what may be typed at the desk's prompt, nil where it doesn't.
type ChiefNews struct {
	Tasks      int        `json:"tasks"`
	Answers    int        `json:"answers,omitempty"`
	Waits      string     `json:"waits,omitempty"`
	TypedSince *time.Time `json:"typed_since,omitempty"`
}

// TellPerson is POST /v1/chief/say, which only the chief may send: the line it
// has for you, as ChiefSays has it.
type TellPerson struct {
	Text    string   `json:"text"`
	Task    string   `json:"task,omitempty"`
	Why     string   `json:"why,omitempty"`
	Choices []string `json:"choices,omitempty"`
	Suggest int      `json:"suggest,omitempty"`
}

// ChiefInstructions is the chief's own instructions (prompt.local.md): the
// version in force, and the one before it, which UndoInstructions brings back.
type ChiefInstructions struct {
	Now    InstructionsVersion  `json:"now"`
	Before *InstructionsVersion `json:"before,omitempty"`
}

// InstructionsVersion is a version of the chief's instructions: its number, from
// 1, since when (zero for the start), who wrote it and why, and how the tasks begun under it went: how
// many ended, in how many of those you wrote to the agent or answered the chief,
// and how many were dropped.
type InstructionsVersion struct {
	Version int64     `json:"version"`
	At      time.Time `json:"at,omitzero"`
	By      Author    `json:"by"`
	Why     string    `json:"why,omitempty"`
	Tasks   int       `json:"tasks"`
	Needed  int       `json:"needed"`
	Dropped int       `json:"dropped"`
}

// UndoInstructions is POST /v1/chief/instructions/undo, yours alone: the version
// you saw in force (Version), whose place the one before it takes.
type UndoInstructions struct {
	Version int64 `json:"version"`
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
}

// ChiefMemory is memory at a glance: how many notes it keeps.
type ChiefMemory struct {
	Notes int `json:"notes"`
}

// ChiefDeskPast is an earlier desk's conversation: its agent, when it
// began, when another took its place, whether attn can resume it, and the last
// thing you asked there, cut to fit; "" for nothing, or none attn found.
type ChiefDeskPast struct {
	Agent     string    `json:"agent"`
	BeganAt   time.Time `json:"began_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	Resumable bool      `json:"resumable"`
	Asked     string    `json:"asked,omitempty"`
}

// WakePrefix begins every line attn types at the desk's prompt to tell the chief of
// its agents, and tells the desk, and what reads its conversation, whose words
// they are.
const WakePrefix = "attn: "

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

// ProblemChiefHome refuses to start an agent in the chief of staff's home;
// only attn chief starts one there.
const ProblemChiefHome = "urn:attn:problem:chief-home"

// ProblemCantStartChief refuses to start the chief's desk; the detail says
// why (chief: off, an unfit harness, a Claude too old, a new desk already
// pending).
const ProblemCantStartChief = "urn:attn:problem:cant-start-chief"
