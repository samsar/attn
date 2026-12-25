package model

import "time"

// GET /v1/stats/{name} answers, which attn mcp's stats tools return as
// is, and GET /v1/sql, one read-only statement over views of a copy of
// attn.db. The jsonschema tags are the tools' field descriptions.

// Stats names for GET /v1/stats/{name}; each tool is stats_<name>.
const (
	StatsTime   = "time"
	StatsWaits  = "waits"
	StatsAgents = "agents"
	StatsTokens = "tokens"
	StatsUsage  = "usage"
	StatsChief  = "chief"
)

// What a stats answer can group by, up to two at once.
const (
	ByDay     = "day"
	ByProject = "project"
	ByAgent   = "agent"
	ByHarness = "harness"
	// ByModel is stats_tokens' alone.
	ByModel = "model"
)

// ProblemBadStats is a stats query with an invalid range or key.
const ProblemBadStats = "urn:attn:problem:bad-stats"

// ProblemSQLRefused is a statement other than a single SELECT or WITH,
// which attn won't run; ProblemSQLError is SQLite refusing one or it
// timing out.
const (
	ProblemSQLRefused = "urn:attn:problem:sql-refused"
	ProblemSQLError   = "urn:attn:problem:sql-error"
)

// StatsQuery asks for a stats answer over local dates From to To,
// inclusive (the 7 days ending today by default).
type StatsQuery struct {
	From    string   `json:"from,omitempty" jsonschema:"the first day counted, a local date (YYYY-MM-DD); six days before to unless given"`
	To      string   `json:"to,omitempty" jsonschema:"the last day counted, a local date (YYYY-MM-DD); today unless given, and never after it"`
	By      []string `json:"by,omitempty" jsonschema:"what to give a row each of"`
	Project string   `json:"project,omitempty" jsonschema:"a project's folder: count its agents alone"`
	Agent   string   `json:"agent,omitempty" jsonschema:"an agent's id (a-…): count it alone"`
}

// StatsHead is the header every stats answer shares.
type StatsHead struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Zone        string   `json:"zone" jsonschema:"the time zone days are counted in"`
	By          []string `json:"by" jsonschema:"what each row is by"`
	More        int      `json:"more" jsonschema:"rows left out past the first 500, ordered by the first number"`
	MissingDays []string `json:"missing_days" jsonschema:"days in the range attn holds nothing whole for, their numbers left out: before it kept them, with nothing recorded (its daemon off all day), or cut partway by the 30 days it keeps events"`
	Notes       []string `json:"notes" jsonschema:"what the numbers leave out: say it beside them"`
}

// StatsKeys are what a row is for, per the answer's by. A Claude Code
// worktree counts as its repository's project.
type StatsKeys struct {
	Day     string `json:"day,omitempty"`
	Project string `json:"project,omitempty"`
	Agent   string `json:"agent,omitempty" jsonschema:"the agent's id (a-…)"`
	Title   string `json:"title,omitempty" jsonschema:"the agent's title: the user's, else the session's own"`
	Harness string `json:"harness,omitempty"`
}

// TimeStats is GET /v1/stats/time: seconds agents spent in each board
// status.
type TimeStats struct {
	StatsHead
	Rows []TimeRow `json:"rows"`
}

// TimeRow is one row of TimeStats.
type TimeRow struct {
	StatsKeys
	RunningS       int64 `json:"running_s" jsonschema:"seconds running"`
	NeedsYouS      int64 `json:"needs_you_s" jsonschema:"seconds needing the user, for any reason"`
	NeedsApprovalS int64 `json:"needs_approval_s" jsonschema:"seconds waiting for the user's approval of a tool"`
	NeedsQuestionS int64 `json:"needs_question_s" jsonschema:"seconds waiting for an answer to a question"`
	NeedsDialogS   int64 `json:"needs_dialog_s" jsonschema:"seconds waiting at another of Claude's dialogs"`
	NeedsTurnDoneS int64 `json:"needs_turn_done_s" jsonschema:"seconds with its turn done, waiting for the user's next prompt"`
	NeedsErrorS    int64 `json:"needs_error_s" jsonschema:"seconds stopped by an error"`
	NeedsExitedS   int64 `json:"needs_exited_s" jsonschema:"seconds with its process ended without the user ending it"`
	WaitingS       int64 `json:"waiting_s" jsonschema:"seconds the user set it waiting (on CI, a review…)"`
	PausedS        int64 `json:"paused_s" jsonschema:"seconds the user paused it"`
	UnknownS       int64 `json:"unknown_s" jsonschema:"seconds attn couldn't tell what it was doing"`
	Turns          int64 `json:"turns" jsonschema:"turns begun: times it started running"`
}

// WaitStats is GET /v1/stats/waits: how long agents waited on you. A wait
// runs from an agent needing you to the first of your look, its next
// turn, or a status change, and counts on the day it ended.
type WaitStats struct {
	StatsHead
	Rows []WaitRow  `json:"rows"`
	Open []OpenWait `json:"open" jsonschema:"the waits open now, from the board, the longest first"`
}

// WaitRow is one row of WaitStats.
type WaitRow struct {
	StatsKeys
	Waits         int64        `json:"waits" jsonschema:"waits that ended"`
	WaitS         int64        `json:"wait_s" jsonschema:"their total, in seconds"`
	Longest       *LongestWait `json:"longest,omitempty" jsonschema:"the longest of them: absent with none"`
	Under1m       int64        `json:"under_1m" jsonschema:"waits under a minute"`
	From1To5m     int64        `json:"from_1_to_5m" jsonschema:"waits of 1 to 5 minutes"`
	From5To15m    int64        `json:"from_5_to_15m" jsonschema:"waits of 5 to 15 minutes"`
	From15To60m   int64        `json:"from_15_to_60m" jsonschema:"waits of 15 to 60 minutes"`
	From1To4h     int64        `json:"from_1_to_4h" jsonschema:"waits of 1 to 4 hours"`
	Over4h        int64        `json:"over_4h" jsonschema:"waits over 4 hours"`
	NeedsApproval int64        `json:"needs_approval" jsonschema:"times an agent came to need the user for an approval"`
	NeedsQuestion int64        `json:"needs_question" jsonschema:"for an answer to a question"`
	NeedsDialog   int64        `json:"needs_dialog" jsonschema:"at another of Claude's dialogs"`
	NeedsTurnDone int64        `json:"needs_turn_done" jsonschema:"with its turn done"`
	NeedsError    int64        `json:"needs_error" jsonschema:"stopped by an error"`
	NeedsExited   int64        `json:"needs_exited" jsonschema:"with its process ended without the user ending it"`
}

// LongestWait is a row's longest wait.
type LongestWait struct {
	Seconds int64     `json:"seconds"`
	Agent   string    `json:"agent" jsonschema:"the agent's id (a-…)"`
	Title   string    `json:"title"`
	EndedAt time.Time `json:"ended_at"`
}

// OpenWait is an agent needing you now.
type OpenWait struct {
	Agent   string    `json:"agent" jsonschema:"the agent's id (a-…)"`
	Title   string    `json:"title"`
	Project string    `json:"project"`
	Because string    `json:"because" jsonschema:"why it needs the user: approval, question, dialog, turn_done, error or exited"`
	Since   time.Time `json:"since"`
	WaitedS int64     `json:"waited_s" jsonschema:"seconds it has waited so far"`
}

// AgentStats is GET /v1/stats/agents: agents begun, how they left, and
// what you did.
type AgentStats struct {
	StatsHead
	Rows []AgentRow `json:"rows"`
}

// AgentRow is one row of AgentStats.
type AgentRow struct {
	StatsKeys
	Begun           int64 `json:"begun" jsonschema:"agents attn first saw"`
	LeftDone        int64 `json:"left_done" jsonschema:"agents the user marked done"`
	LeftDropped     int64 `json:"left_dropped" jsonschema:"agents the user dropped"`
	LeftEnded       int64 `json:"left_ended" jsonschema:"processes that ended without the user marking their agents done or dropped"`
	ResumeFailed    int64 `json:"resume_failed" jsonschema:"resumes of attn's that failed"`
	Seen            int64 `json:"seen" jsonschema:"the user's looks at agents with news"`
	Intents         int64 `json:"intents" jsonschema:"statuses the user set: waiting, paused, done, dropped, active"`
	CardWritesYou   int64 `json:"card_writes_you" jsonschema:"writes of cards by the user"`
	CardWritesChief int64 `json:"card_writes_chief" jsonschema:"writes of cards by the chief of staff"`
	Replies         int64 `json:"replies" jsonschema:"replies the user sent through attn"`
	Resumes         int64 `json:"resumes" jsonschema:"conversations attn resumed"`
	Restarts        int64 `json:"restarts" jsonschema:"restarts onto a new Claude"`
	Moves           int64 `json:"moves" jsonschema:"sessions moved into attn's tmux"`
}

// TokenStats is GET /v1/stats/tokens: per-day tokens from response
// records, Claude's own whole-conversation totals, and which
// conversations attn could read.
type TokenStats struct {
	StatsHead
	Rows   []TokenRow       `json:"rows"`
	Claude []ClaudeTotalRow `json:"claude" jsonschema:"Claude's own totals of the conversations active in the range, whole conversations rather than days, by agent where rows are by agent, else by project; ordered by cost"`
	Covers TokenCovers      `json:"covers"`
}

// TokenRow is one row of TokenStats. The Sub fields are the share from
// subagents and workflow agents.
type TokenRow struct {
	StatsKeys
	Model         string `json:"model,omitempty"`
	Responses     int64  `json:"responses"`
	Input         int64  `json:"input" jsonschema:"input tokens read uncached"`
	CacheWrite    int64  `json:"cache_write" jsonschema:"input tokens written to the cache"`
	CacheRead     int64  `json:"cache_read" jsonschema:"input tokens read from the cache"`
	Output        int64  `json:"output"`
	SubResponses  int64  `json:"sub_responses" jsonschema:"of responses, those of subagents and workflow agents"`
	SubInput      int64  `json:"sub_input"`
	SubCacheWrite int64  `json:"sub_cache_write"`
	SubCacheRead  int64  `json:"sub_cache_read"`
	SubOutput     int64  `json:"sub_output"`
}

// ClaudeTotalRow is Claude's own totals for an agent's or project's
// conversations active in the range.
type ClaudeTotalRow struct {
	Project       string  `json:"project,omitempty"`
	Agent         string  `json:"agent,omitempty" jsonschema:"the agent's id (a-…)"`
	Title         string  `json:"title,omitempty"`
	Conversations int     `json:"conversations"`
	CostUSD       float64 `json:"cost_usd" jsonschema:"Claude's own estimate, in US dollars, at API prices: not what a plan charges"`
	Input         int64   `json:"input"`
	CacheWrite    int64   `json:"cache_write"`
	CacheRead     int64   `json:"cache_read"`
	Output        int64   `json:"output"`
	LinesAdded    int64   `json:"lines_added"`
	LinesRemoved  int64   `json:"lines_removed"`
}

// TokenCovers counts the conversations the numbers cover and those attn
// couldn't read.
type TokenCovers struct {
	Read         int `json:"read"`
	NoTranscript int `json:"no_transcript" jsonschema:"conversations on this machine with no transcript attn found"`
	OtherHost    int `json:"other_host" jsonschema:"conversations on another host, whose transcripts attn doesn't read"`
}

// UsageStats is GET /v1/stats/usage: usage windows over time, from the
// samples attn kept each time it read new numbers.
type UsageStats struct {
	StatsHead
	Rows    []UsageDay    `json:"rows" jsonschema:"each window on each day, the oldest first; one whose length changed has a row for each length in turn"`
	Resets  []UsageReset  `json:"resets" jsonschema:"each window that reset in the range, at each of its resets, with its peak (2000 at most, each window's newest)"`
	Samples []UsageSample `json:"samples" jsonschema:"the samples, for a range of 2 days or less (2000 at most, each window's newest); none for a longer one"`
}

// UsageKeys say which window a number is: whose account, which of its limits,
// and which window of that.
type UsageKeys struct {
	Host      string `json:"host,omitempty" jsonschema:"the host the account is on; absent for this machine"`
	Harness   string `json:"harness"`
	ConfigDir string `json:"config_dir" jsonschema:"the harness's config directory, which is the account"`
	Limit     string `json:"limit" jsonschema:"the harness's id for the limit"`
	Window    string `json:"window" jsonschema:"the harness's own name for the window within its limit (Claude's are five_hour and seven_day): an id, not its length"`
	Minutes   int    `json:"minutes,omitempty" jsonschema:"how long the window is, in minutes; absent where the harness doesn't say"`
}

// UsageDay is one window on one day.
type UsageDay struct {
	Day string `json:"day"`
	UsageKeys
	Peak    float64 `json:"peak" jsonschema:"the highest used percent sampled"`
	Last    float64 `json:"last" jsonschema:"the last used percent sampled"`
	Samples int     `json:"samples"`
}

// UsageReset is one window's reset and its peak before it.
type UsageReset struct {
	UsageKeys
	ResetsAt time.Time `json:"resets_at"`
	Peak     float64   `json:"peak"`
	Samples  int       `json:"samples"`
}

// UsageSample is one window as its harness reported it.
type UsageSample struct {
	At time.Time `json:"at" jsonschema:"when the harness fetched it"`
	UsageKeys
	UsedPercent float64   `json:"used_percent"`
	ResetsAt    time.Time `json:"resets_at,omitzero" jsonschema:"absent where the harness doesn't say"`
}

// ChiefStats is GET /v1/stats/chief: the chief of staff's card errands and
// its desk's own tokens.
type ChiefStats struct {
	StatsHead
	Rows      []ErrandRow   `json:"rows" jsonschema:"the card errands, by day unless asked"`
	Memory    []MemoryDay   `json:"memory" jsonschema:"memory's errands, booked to the desk, by day"`
	Desk      []DeskDay     `json:"desk" jsonschema:"the desk's own tokens, its conversations', by day"`
	Proposals []ProposalRow `json:"proposals" jsonschema:"the chief's proposals made in the range, by kind, and how each was answered"`
}

// ProposalRow is the chief's proposals of one kind made in a range: made,
// and how many of those were accepted, declined, expired, superseded, or
// are open still.
type ProposalRow struct {
	Kind       ProposalKind `json:"kind" jsonschema:"field (a card's field) or status"`
	Made       int64        `json:"made"`
	Accepted   int64        `json:"accepted"`
	Declined   int64        `json:"declined"`
	Expired    int64        `json:"expired"`
	Superseded int64        `json:"superseded" jsonschema:"replaced by a later proposal for the same agent and field"`
	Open       int64        `json:"open" jsonschema:"waiting on the user still"`
}

// ErrandRow is one row of ChiefStats.
type ErrandRow struct {
	StatsKeys
	Errands       int64   `json:"errands"`
	Done          int64   `json:"done"`
	Failed        int64   `json:"failed"`
	Stale         int64   `json:"stale" jsonschema:"errands whose write the user's own write since made stale"`
	Skipped       int64   `json:"skipped"`
	ForTurn       int64   `json:"for_turn" jsonschema:"errands an agent's turn ending started"`
	ForOpened     int64   `json:"for_opened" jsonschema:"errands the user opening an agent started"`
	ForTripwire   int64   `json:"for_tripwire" jsonschema:"errands a tripwire started"`
	TokensIn      int64   `json:"tokens_in"`
	TokensOut     int64   `json:"tokens_out"`
	TokensCached  int64   `json:"tokens_cached"`
	CostUSD       float64 `json:"cost_usd" jsonschema:"Claude's own estimate, at API prices"`
	FieldsWritten int64   `json:"fields_written"`
	FieldsYours   int64   `json:"fields_yours" jsonschema:"fields left as the user wrote them"`
}

// MemoryDay is memory's errands on a day: compactions and handoffs, their
// tokens, and the summaries and notes they made.
type MemoryDay struct {
	Day          string  `json:"day"`
	Compactions  int64   `json:"compactions"`
	Handoffs     int64   `json:"handoffs"`
	CompactIn    int64   `json:"compact_tokens_in"`
	CompactOut   int64   `json:"compact_tokens_out"`
	HandoffIn    int64   `json:"handoff_tokens_in"`
	HandoffOut   int64   `json:"handoff_tokens_out"`
	TokensCached int64   `json:"tokens_cached"`
	CostUSD      float64 `json:"cost_usd" jsonschema:"Claude's own estimate, at API prices"`
	Made         int64   `json:"made" jsonschema:"the summaries and notes they wrote"`
}

// DeskDay is the desk's tokens on a day.
type DeskDay struct {
	Day        string `json:"day"`
	Responses  int64  `json:"responses"`
	Input      int64  `json:"input"`
	CacheWrite int64  `json:"cache_write"`
	CacheRead  int64  `json:"cache_read"`
	Output     int64  `json:"output"`
}

// SQLResult is GET /v1/sql.
type SQLResult struct {
	Columns []SQLColumn `json:"columns"`
	Rows    [][]any     `json:"rows" jsonschema:"each row its values, in the columns' order: integers, reals, text, a blob as {bytes}, or null"`
	// Cut is SQLCutRows or SQLCutBytes when rows were cut. A statement that
	// times out is an error with no rows.
	Cut    string    `json:"cut,omitempty" jsonschema:"where the rows stopped short: rows (past 1000) or bytes (past 256 KB); absent with every row"`
	AsOf   time.Time `json:"as_of" jsonschema:"when the copy of attn.db the statement read was taken"`
	TookMS int64     `json:"took_ms"`
}

// Where a statement's rows stopped short.
const (
	SQLCutRows  = "rows"
	SQLCutBytes = "bytes"
)

// SQLColumn is one result column. Type is SQLite's, from the view's
// column or the first value.
type SQLColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// SQLBlob stands for a blob in a result: its length alone.
type SQLBlob struct {
	Bytes int `json:"bytes"`
}

// TokensStatus is the token reader's progress: files known, files and
// bytes not yet read, its last pass, lines skipped as too long or not understood,
// and the last pass's error with the conversation it was in.
type TokensStatus struct {
	Files        int       `json:"files"`
	FilesBehind  int       `json:"files_behind"`
	BytesBehind  int64     `json:"bytes_behind"`
	LastPassAt   time.Time `json:"last_pass_at,omitzero"`
	LastPassMS   int64     `json:"last_pass_ms"`
	SkippedLines int64     `json:"skipped_lines"`
	LastError    string    `json:"last_error,omitempty"`
	ErrorSession string    `json:"error_session,omitempty"`
}
