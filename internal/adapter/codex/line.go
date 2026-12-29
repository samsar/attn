package codex

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// A rollout's line is {timestamp, ordinal, type, payload}. Of its types
// attn reads:
//   - session_meta, the first: the thread's id, folder, parent and base;
//   - turn_context: a turn's model, and who answers its permission requests;
//   - event_msg, by its payload's type: task_started, task_complete and
//     turn_aborted; token_count, the tokens so far and the account's limits;
//     and item_completed, what the transcript shows, written once done;
//   - token_usage_record: the tokens of one response, the thread's own;
//   - response_item: the model's own tool calls and their outputs, which
//     alone say that a call hasn't returned;
//   - retained_context: the answers to a question that blocked.
//
// Everything else repeats these or is the model's alone.

// sessionMeta is what attn reads of session_meta.
type sessionMeta struct {
	ID string `json:"id"`
	// Session is the root thread's id.
	Session  string          `json:"session_id"`
	Parent   string          `json:"parent_thread_id"`
	Began    string          `json:"timestamp"`
	Cwd      string          `json:"cwd"`
	Version  string          `json:"cli_version"`
	Source   json.RawMessage `json:"source"`
	Thread   string          `json:"thread_source"`
	Nickname string          `json:"agent_nickname"`
	Role     string          `json:"agent_role"`
	// History is "paginated"; Codex before 0.180 wrote other events for what
	// a transcript shows ("legacy", or none).
	History string `json:"history_mode"`
	// Base is where the history this rollout goes on from ends, for a fork or
	// a thread reverted.
	Base *struct {
		Rollout string `json:"thread_id"` // a rollout's id, for all its name
		Ordinal int64  `json:"end_ordinal_exclusive"`
		Offset  int64  `json:"end_byte_offset"`
	} `json:"history_base"`
	// OwnFrom is the first ordinal that is a subagent's own; what comes
	// before is context its parent gave it.
	OwnFrom int64 `json:"subagent_history_start_ordinal"`
}

const historyPaginated = "paginated"

// The payload types attn reads.
const (
	typeTurnStarted  = "task_started"
	typeTurnComplete = "task_complete"
	typeTurnAborted  = "turn_aborted"
	typeTokens       = "token_count"
	typeItem         = "item_completed"
	typeTurnContext  = "turn_context"
	typeUsage        = "token_usage_record"
	typeAnswer       = "verified_answer"
	// The model's calls and their outputs.
	typeCall         = "function_call"
	typeCallOutput   = "function_call_output"
	typeScript       = "custom_tool_call"
	typeScriptOutput = "custom_tool_call_output"
)

var readTypes = []string{
	typeTurnStarted, typeTurnComplete, typeTurnAborted, typeTokens, typeItem, typeTurnContext, typeUsage, typeAnswer,
	typeCall, typeCallOutput, typeScript, typeScriptOutput,
}

// line is a decoded line: its place, its time, and of its payload what
// attn reads. kind is its payload's type, or its own where the payload has
// none.
type line struct {
	place   place
	at      time.Time
	ordinal int64
	kind    string
	payload payload
	// inherited: it is another thread's, which this one was forked from.
	inherited bool
	// long is the length of a line too long to decode, whose payload is
	// empty.
	long int64
}

// usage is what l says of the tokens of thread's; nil for any other line.
func (l line) usage(thread string) *usage {
	if l.kind != typeUsage || l.payload.Thread != thread {
		return nil
	}
	return &l.payload.usage
}

// payload is what attn reads of a line's payload, whatever its type.
type payload struct {
	Type   string `json:"type"`
	TurnID string `json:"turn_id"`

	// A turn's end.
	Error  *turnError `json:"error"`
	Reason string     `json:"reason"`

	// turn_context.
	Model    string `json:"model"`
	Reviewer string `json:"approvals_reviewer"`

	// token_count.
	Info   *tokenInfo    `json:"info"`
	Limits *rolloutLimit `json:"rate_limits"`

	usage

	// item_completed.
	Item        item  `json:"item"`
	StartedAt   int64 `json:"started_at_ms"`
	CompletedAt int64 `json:"completed_at_ms"`

	// A call, and its output, by CallID.
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Input     string `json:"input"`
	Arguments string `json:"arguments"`

	// verified_answer.
	Questions []struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	} `json:"questions"`
}

// usage is what a token_usage_record says: one response's tokens, and what
// its thread had used with them.
type usage struct {
	Thread   string `json:"thread_id"`
	Response string `json:"response_id"`
	Used     tokens `json:"usage"`
	SoFar    tokens `json:"thread_token_usage"`
}

type turnError struct {
	Message string `json:"message"`
	// Code is a word, or an object whose one key is.
	Code json.RawMessage `json:"codex_error_info"`
}

// code is the error's word, such as usage_limit_exceeded.
func (e turnError) code() string {
	var word string
	if json.Unmarshal(e.Code, &word) == nil {
		return word
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(e.Code, &object) == nil {
		for word := range object {
			return word
		}
	}
	return ""
}

type tokenInfo struct {
	Last   tokens `json:"last_token_usage"`
	Window int64  `json:"model_context_window"`
}

// tokens is a count as Codex keeps it: the cached ones are among the input,
// and reasoning's among the output.
type tokens struct {
	Input      int64 `json:"input_tokens"`
	CacheRead  int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
	Total      int64 `json:"total_tokens"`
}

// fresh is the input that no cache held.
func (c tokens) fresh() int64 { return max(c.Input-c.CacheRead-c.CacheWrite, 0) }

// add adds d to c so many times.
func (c *tokens) add(d tokens, times int64) {
	c.Input += times * d.Input
	c.CacheRead += times * d.CacheRead
	c.CacheWrite += times * d.CacheWrite
	c.Output += times * d.Output
	c.Reasoning += times * d.Reasoning
	c.Total += times * d.Total
}

// rolloutLimit is a limit as a token_count line has it.
type rolloutLimit struct {
	ID        string         `json:"limit_id"`
	Name      string         `json:"limit_name"`
	Primary   *rolloutWindow `json:"primary"`
	Secondary *rolloutWindow `json:"secondary"`
}

type rolloutWindow struct {
	Used     *float64 `json:"used_percent"`
	Minutes  int64    `json:"window_minutes"`
	ResetsAt int64    `json:"resets_at"`
}

// The types of an item attn shows. A type it doesn't know isn't shown.
const (
	itemPrompt     = "UserMessage"
	itemWords      = "AgentMessage"
	itemPlan       = "Plan"
	itemCommand    = "CommandExecution"
	itemEdit       = "FileChange"
	itemMCP        = "McpToolCall"
	itemTool       = "DynamicToolCall"
	itemAgents     = "CollabAgentToolCall"
	itemAgent      = "SubAgentActivity"
	itemSearch     = "WebSearch"
	itemImage      = "ImageView"
	itemMade       = "ImageGeneration"
	itemReview     = "EnteredReviewMode"
	itemCompaction = "ContextCompaction"
	// itemExtension is another item in an envelope, its Kind saying which.
	itemExtension   = "Extension"
	extensionSearch = "web.search"
	extensionMade   = "image_gen.generation"
)

// item is what attn reads of a completed item, whatever its type.
type item struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Status string `json:"status"`

	// Messages. Questions are those the message asks without waiting.
	Content   []content `json:"content"`
	Text      string    `json:"text"`
	Questions []struct {
		Title   string   `json:"title"`
		Options []string `json:"options"`
	} `json:"questions"`

	// Commands and edits.
	Command  []string                   `json:"command"`
	Output   string                     `json:"aggregated_output"`
	ExitCode *int                       `json:"exit_code"`
	Changes  map[string]json.RawMessage `json:"changes"`
	Stderr   string                     `json:"stderr"`

	// Tools.
	Server    string          `json:"server"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
	Returned  []content       `json:"content_items"`
	Query     string          `json:"query"`
	Path      string          `json:"path"`

	// An image made, by either of Codex's tools, and a review begun.
	Revised    string `json:"revised_prompt"`
	RevisedExt string `json:"revisedPrompt"`
	Hint       string `json:"user_facing_hint"`

	// Subagents: those a call reached and what each was doing after it, or
	// what one did (Kind).
	Agents []struct {
		Thread   string `json:"thread_id"`
		Nickname string `json:"agent_nickname"`
	} `json:"receiver_agents"`
	States      map[string]json.RawMessage `json:"agents_states"`
	Prompt      string                     `json:"prompt"`
	Kind        string                     `json:"kind"`
	AgentThread string                     `json:"agent_thread_id"`
	AgentPath   string                     `json:"agent_path"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// imageMark stands for an image in a message's text.
const imageMark = "[image]"

// textOf joins the texts of parts, with imageMark for each image.
func textOf(parts []content) string {
	var texts []string
	for _, c := range parts {
		switch {
		case c.Text != "":
			texts = append(texts, c.Text)
		case strings.Contains(strings.ToLower(c.Type), "image"):
			texts = append(texts, imageMark)
		}
	}
	return strings.Join(texts, "\n")
}

// decode decodes b into v, reporting whether it is JSON. A field of a type
// attn doesn't expect is left zero, rather than losing the rest.
func decode(b []byte, v any) bool {
	err := json.Unmarshal(b, v)
	_, mistyped := errors.AsType[*json.UnmarshalTypeError](err)
	return err == nil || mistyped
}

// lineStart is a line's beginning as Codex writes it: enough to pass over
// one attn doesn't read, as most of a rollout is, without reading the rest.
var lineStart = regexp.MustCompile(`^\{"timestamp":"([^"]*)",(?:"ordinal":(\d+),)?"type":"([a-z_]+)","payload":\{(?:"type":"([a-z_]+)")?`)

// startBytes is how much of a line lineStart needs at most.
const startBytes = 256

// line decodes the line [start, stop); false for one attn doesn't read, or
// that isn't JSON. One too long to decode is kept if it is an item, which a
// transcript has to account for.
func (s *source) line(start, stop int64) (line, bool, error) {
	size := stop - start
	b, err := s.read(start, min(size, startBytes))
	if err != nil {
		return line{}, false, err
	}
	m := lineStart.FindSubmatch(b)
	if m != nil && !slices.Contains(readTypes, string(m[3])) && !slices.Contains(readTypes, string(m[4])) {
		return line{}, false, nil
	}
	if size > maxLine {
		if m == nil || string(m[4]) != typeItem {
			return line{}, false, nil
		}
		ordinal, err := strconv.ParseInt(string(m[2]), 10, 64)
		if err != nil {
			ordinal = 0 // a line without one
		}
		return line{at: parseTime(string(m[1])), ordinal: ordinal, kind: typeItem, long: size}, true, nil
	}
	if b, err = s.read(start, size); err != nil {
		return line{}, false, err
	}
	l, ok := parseLine(b)
	return l, ok, nil
}

// ordinal is that of the line [start, stop), 0 for one without; false for a line
// attn can't read. It decodes the line only where that isn't at its beginning.
func (s *source) ordinal(start, stop int64) (int64, bool, error) {
	b, err := s.read(start, min(stop-start, startBytes))
	if err != nil {
		return 0, false, err
	}
	if m := lineStart.FindSubmatch(b); m != nil {
		n, err := strconv.ParseInt(string(m[2]), 10, 64)
		if err != nil {
			n = 0 // a line without one
		}
		return n, true, nil
	}
	l, ok, err := s.line(start, stop)
	return l.ordinal, ok, err
}

// parseLine decodes one line.
func parseLine(b []byte) (line, bool) {
	var raw struct {
		Timestamp string  `json:"timestamp"`
		Ordinal   int64   `json:"ordinal"`
		Type      string  `json:"type"`
		Payload   payload `json:"payload"`
	}
	if !decode(b, &raw) {
		return line{}, false
	}
	l := line{at: parseTime(raw.Timestamp), ordinal: raw.Ordinal, kind: raw.Payload.Type, payload: raw.Payload}
	if raw.Type == typeTurnContext || raw.Type == typeUsage {
		l.kind = raw.Type // its payload names none
	}
	return l, slices.Contains(readTypes, l.kind)
}

// parseMeta decodes a rollout's first line; false when it isn't a
// session_meta naming a thread.
func parseMeta(b []byte) (sessionMeta, bool) {
	var raw struct {
		Type    string      `json:"type"`
		Payload sessionMeta `json:"payload"`
	}
	ok := decode(b, &raw) && raw.Type == "session_meta" && threadID.MatchString(raw.Payload.ID)
	return raw.Payload, ok
}
