package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Claude Code's hook events attn subscribes to, with the input fields it
// reads, as of Claude Code 2.1.289. Every event's input carries
// session_id, and agent_id when it fired inside a subagent; the rest:
//
//	SessionStart       source: startup, resume, clear, compact, fork
//	UserPromptSubmit   prompt, hashed as it was typed (asTyped, model.PromptHash)
//	                   and never kept; Claude gives itself some, a background
//	                   task's end among them
//	PermissionRequest  tool_name, tool_input
//	Notification       notification_type
//	PostToolUse        tool_name (tool_input and tool_response never read)
//	PostToolUseFailure tool_name (error, a message, never read)
//	PreCompact         trigger: manual, auto
//	Stop               background_tasks (last_assistant_message, never read)
//	SubagentStop       (background_tasks and the subagent's last message, never read)
//	StopFailure        error: rate_limit, overloaded, … (error_details never read)
//	SessionEnd         reason: clear, resume, logout, prompt_input_exit, other
//
// background_tasks lists every task the session still has running or
// pending in the background, each with its type (subagent, workflow,
// shell, monitor, …) and status; its id, description and command are never
// read.
const (
	HookSessionStart       = "SessionStart"
	HookUserPromptSubmit   = "UserPromptSubmit"
	HookPermissionRequest  = "PermissionRequest"
	HookNotification       = "Notification"
	HookPostToolUse        = "PostToolUse"
	HookPostToolUseFailure = "PostToolUseFailure"
	HookPreCompact         = "PreCompact"
	HookStop               = "Stop"
	HookSubagentStop       = "SubagentStop"
	HookStopFailure        = "StopFailure"
	HookSessionEnd         = "SessionEnd"
)

// Hook is one hook attn installs: the event, whether Claude runs it in the
// background, and how long Claude waits for it.
type Hook struct {
	Event string
	// Async hooks never hold Claude up. Events that fire after every tool call
	// are async; the rest fire a few times a turn and run synchronously, so
	// each reaches attn before Claude moves on.
	Async bool
	// Timeout is in seconds; zero leaves it to Claude.
	Timeout int
}

// hookTimeout, in seconds, bounds a hung attn hook; Claude's default is ten
// minutes, and attn's hook gives up by itself within half a second.
// SessionEnd's hook sets none: Claude gives all SessionEnd hooks together
// the longest timeout any sets (1.5 s to 60 s), so one from attn would let
// the user's own SessionEnd hooks delay every session's exit.
const hookTimeout = 5

// Hooks is every hook attn installs: the fewest events that tell when a
// turn starts and ends, when a session needs the user and why, whether
// background work outlives a turn, and how a session ends.
var Hooks = []Hook{
	{Event: HookSessionStart, Timeout: hookTimeout},
	{Event: HookUserPromptSubmit, Timeout: hookTimeout},
	{Event: HookPermissionRequest, Timeout: hookTimeout},
	{Event: HookNotification, Timeout: hookTimeout},
	{Event: HookPostToolUse, Async: true, Timeout: hookTimeout},
	{Event: HookPostToolUseFailure, Async: true, Timeout: hookTimeout},
	{Event: HookPreCompact, Timeout: hookTimeout},
	{Event: HookStop, Timeout: hookTimeout},
	{Event: HookSubagentStop, Timeout: hookTimeout},
	{Event: HookStopFailure, Timeout: hookTimeout},
	{Event: HookSessionEnd},
}

// HookCommand is the command attn's hook for event runs through Claude's
// shell, with attn found on PATH. attn install hooks writes HookCommandAt
// instead, with the absolute path it found; this form stays for hooks older
// attns wrote and for callers that run attn from PATH themselves. attn hook
// always exits 0 and prints nothing.
func HookCommand(event string) string { return hookfile.Command("attn", event) }

// HookCommandAt is HookCommand with attn at path, which must be absolute:
// the hooks run that file directly, so no session's PATH can choose another
// attn.
func HookCommandAt(event, attn string) string { return hookfile.Command(attn, event) }

// SettingsHooks is attn's hooks with attn at path, as they go in Claude's
// settings, each running that file directly (HookCommandAt).
func SettingsHooks(attn string) []hookfile.Hook {
	hooks := make([]hookfile.Hook, 0, len(Hooks))
	for _, h := range Hooks {
		hooks = append(hooks, hookfile.Hook{Event: h.Event, Command: HookCommandAt(h.Event, attn), Async: h.Async, Timeout: h.Timeout})
	}
	return hooks
}

// IsHookCommand reports whether command is one of attn's hooks for any
// event: current ones, those an older or newer attn installed, or ones the
// user wrote (hookfile.EventOf).
func IsHookCommand(command string) bool {
	event, ok := hookfile.EventOf(command)
	return ok && ValidHookEvent(event)
}

var hookEventName = regexp.MustCompile(`^[A-Za-z]{1,40}$`)

func ValidHookEvent(name string) bool { return hookEventName.MatchString(name) }

// Caps on what a hook event carries, in runes.
const (
	maxHookKindRunes  = 40
	maxHookToolRunes  = 80
	maxHookWantsRunes = 200
)

// hookInput is the part of a hook's input attn reads. Everything else,
// transcripts and tool output included, is skipped; the prompt is read
// only to be hashed.
type hookInput struct {
	SessionID        string    `json:"session_id"`
	Prompt           string    `json:"prompt"`
	AgentID          string    `json:"agent_id"`
	Source           string    `json:"source"`
	Reason           string    `json:"reason"`
	NotificationType string    `json:"notification_type"`
	Trigger          string    `json:"trigger"`
	Error            string    `json:"error"`      // StopFailure's error type; PostToolUseFailure's message, never read
	ErrorType        string    `json:"error_type"` // StopFailure's, as documented
	ToolName         string    `json:"tool_name"`
	ToolInput        toolInput `json:"tool_input"`
	// BackgroundTasks is nil when the input has none: an event that doesn't
	// list them, or an older Claude Code.
	BackgroundTasks []backgroundTask `json:"background_tasks"`
}

type backgroundTask struct {
	Type   string `json:"type"`
	Status string `json:"status"`
}

// toolInput is what attn shows of a permission request's tool input: the
// one field that says what the tool would do.
type toolInput struct {
	Command      string `json:"command"`
	FilePath     string `json:"file_path"`
	NotebookPath string `json:"notebook_path"`
	URL          string `json:"url"`
	Query        string `json:"query"`
	Pattern      string `json:"pattern"`
	Questions    []struct {
		Question string `json:"question"`
	} `json:"questions"`
}

// Tools whose permission requests attn words its own way.
const (
	toolAskUserQuestion = "AskUserQuestion"
	toolExitPlanMode    = "ExitPlanMode"
)

// ReadHook returns the HookEvent for Claude's hook event with JSON input
// payload, keeping only the fields attn uses, cleaned and capped. Input
// that doesn't decode still yields the event, since its firing is news; a
// mistyped field is dropped alone. An unreadable prompt is reported as
// model.PromptUnreadable.
func ReadHook(event string, payload []byte) model.HookEvent {
	return ReadHookReader(event, bytes.NewReader(payload))
}

// ReadHookReader streams a Claude hook's JSON input from r, skipping ignored
// fields (such as multi-megabyte tool_response or tool_input blobs on
// PostToolUse) without buffering them in memory.
func ReadHookReader(event string, r io.Reader) model.HookEvent {
	e := model.HookEvent{V: model.HookEventVersion, Event: event}
	in, promptMistyped, err := parseHookStream(event, r)
	if err != nil {
		if event == HookUserPromptSubmit {
			e.PromptHash = model.PromptUnreadable
		}
		return e
	}
	e.SessionID = textutil.Clean(in.SessionID, maxIDRunes)
	e.Subagent = in.AgentID != ""
	switch event {
	case HookSessionStart:
		e.Kind = in.Source
	case HookSessionEnd:
		e.Kind = in.Reason
	case HookNotification:
		e.Kind = in.NotificationType
	case HookPreCompact:
		e.Kind = in.Trigger
	case HookStopFailure:
		e.Kind = in.Error
		if e.Kind == "" {
			e.Kind = in.ErrorType
		}
	case HookPermissionRequest, HookPostToolUse, HookPostToolUseFailure:
		e.Tool = textutil.Clean(in.ToolName, maxHookToolRunes)
	}
	e.Kind = textutil.Clean(e.Kind, maxHookKindRunes)
	if event == HookPermissionRequest {
		e.Wants = textutil.Clean(wants(e.Tool, in.ToolInput), maxHookWantsRunes)
	}
	if event == HookStop && in.BackgroundTasks != nil {
		e.Background = new(backgroundWork(in.BackgroundTasks))
	}
	if event == HookUserPromptSubmit && !e.Subagent {
		e.PromptHash = model.PromptHash(asTyped(in.Prompt))
		switch {
		case promptMistyped:
			e.PromptHash = model.PromptUnreadable
		case strings.HasPrefix(strings.TrimSpace(in.Prompt), taskNotification):
			e.PromptHash = model.PromptNotTyped
		}
	}
	return e
}

// pastedOpen begins what Claude Code puts around a long paste in a prompt, as of
// 2.1.358, each on a line of its own: <pasted_content id="4713"> before it and
// </pasted_content id="4713"> after.
var pastedOpen = regexp.MustCompile(`^<(pasted_content id="\w+")>\n`)

// quotedPasted takes out the backslash Claude Code puts in such a tag that the
// prompt's own words quote.
var quotedPasted = strings.NewReplacer(`<\pasted_content`, `<pasted_content`, `<\/pasted_content`, `</pasted_content`)

// asTyped returns prompt as it was typed, or as attn pasted it: without the tags
// Claude puts around a paste, where one paste is all of it. Words beside the
// paste, or a second one, leave the tags, so that such a prompt is never taken
// for the paste alone.
func asTyped(prompt string) string {
	text := strings.TrimSpace(prompt)
	if m := pastedOpen.FindStringSubmatch(text); m != nil {
		end := "</" + m[1] + ">"
		if body, ok := strings.CutSuffix(text[len(m[0]):], "\n"+end); ok && !strings.Contains(body, end) {
			prompt = body
		}
	}
	return quotedPasted.Replace(prompt)
}

const (
	hookBufSize        = 8 << 10
	maxHookFieldBytes  = 256 << 10
	maxHookPromptBytes = 8 << 20
)

var errBadHookJSON = errors.New("invalid hook JSON")

// wantHookField reports whether key at the top level of a Claude hook payload
// is read for event.
func wantHookField(event, key string) bool {
	switch key {
	case "session_id", "agent_id":
		return true
	case "source":
		return event == HookSessionStart
	case "reason":
		return event == HookSessionEnd
	case "notification_type":
		return event == HookNotification
	case "trigger":
		return event == HookPreCompact
	case "error", "error_type":
		return event == HookStopFailure
	case "tool_name":
		return event == HookPermissionRequest || event == HookPostToolUse || event == HookPostToolUseFailure
	case "tool_input":
		return event == HookPermissionRequest
	case "background_tasks":
		return event == HookStop
	case "prompt":
		return event == HookUserPromptSubmit
	}
	return false
}

// parseHookStream scans a top-level JSON object from r, decoding only the
// fields needed for event and skipping all other values in O(1) memory.
func parseHookStream(event string, r io.Reader) (hookInput, bool, error) {
	var (
		in             hookInput
		promptMistyped bool
	)
	br := bufio.NewReaderSize(r, hookBufSize)
	b, err := skipWS(br)
	if err != nil || b != '{' {
		return hookInput{}, false, errBadHookJSON
	}
	b, err = skipWS(br)
	if err != nil {
		return hookInput{}, false, errBadHookJSON
	}
	if b == '}' {
		if _, err := skipWS(br); !errors.Is(err, io.EOF) {
			return hookInput{}, false, errBadHookJSON
		}
		return in, false, nil
	}
	for {
		if b != '"' {
			return hookInput{}, false, errBadHookJSON
		}
		keyRaw, err := readJSONString(br, 256)
		if err != nil {
			return hookInput{}, false, err
		}
		var key string
		if len(keyRaw) > 0 && bytes.IndexByte(keyRaw, '\\') < 0 {
			key = string(keyRaw[1 : len(keyRaw)-1])
		} else if err := json.Unmarshal(keyRaw, &key); err != nil {
			return hookInput{}, false, err
		}
		if colon, err := skipWS(br); err != nil || colon != ':' {
			return hookInput{}, false, errBadHookJSON
		}
		if wantHookField(event, key) {
			capBytes := maxHookFieldBytes
			if key == "prompt" {
				capBytes = maxHookPromptBytes
			}
			val, err := readJSONValue(br, capBytes)
			if err != nil {
				return hookInput{}, false, err
			}
			decodeHookField(&in, key, val, &promptMistyped)
		} else {
			if err := skipJSONValue(br); err != nil {
				return hookInput{}, false, err
			}
		}
		next, err := skipWS(br)
		if err != nil {
			return hookInput{}, false, errBadHookJSON
		}
		if next == '}' {
			if _, err := skipWS(br); !errors.Is(err, io.EOF) {
				return hookInput{}, false, errBadHookJSON
			}
			return in, promptMistyped, nil
		}
		if next != ',' {
			return hookInput{}, false, errBadHookJSON
		}
		b, err = skipWS(br)
		if err != nil {
			return hookInput{}, false, errBadHookJSON
		}
	}
}

func decodeHookField(in *hookInput, key string, raw []byte, promptMistyped *bool) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return
	}
	var dst *string
	switch key {
	case "session_id":
		dst = &in.SessionID
	case "agent_id":
		dst = &in.AgentID
	case "source":
		dst = &in.Source
	case "reason":
		dst = &in.Reason
	case "notification_type":
		dst = &in.NotificationType
	case "trigger":
		dst = &in.Trigger
	case "error":
		dst = &in.Error
	case "error_type":
		dst = &in.ErrorType
	case "tool_name":
		dst = &in.ToolName
	case "prompt":
		if err := json.Unmarshal(raw, &in.Prompt); err != nil {
			if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
				*promptMistyped = true
			}
		}
		return
	case "tool_input":
		_ = json.Unmarshal(raw, &in.ToolInput)
		return
	case "background_tasks":
		// Match json.Unmarshal's lenient behavior when an element has a mistyped field.
		var tasks []backgroundTask
		if err := json.Unmarshal(raw, &tasks); err == nil {
			in.BackgroundTasks = tasks
		} else if _, ok := errors.AsType[*json.UnmarshalTypeError](err); ok && len(raw) > 0 && raw[0] == '[' {
			in.BackgroundTasks = tasks
		}
		return
	}
	if dst != nil {
		_ = json.Unmarshal(raw, dst)
	}
}

func skipWS(br *bufio.Reader) (byte, error) {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return 0, err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			return b, nil
		}
	}
}

// readJSONString reads the rest of a JSON string (the opening '"' was already
// consumed) and returns the complete quoted JSON string bytes.
func readJSONString(br *bufio.Reader, maxLen int) ([]byte, error) {
	out := make([]byte, 1, 32)
	out[0] = '"'
	escaped := false
	for {
		chunk, err := br.ReadSlice('"')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return nil, errBadHookJSON
		}
		if len(out)+len(chunk) > maxLen {
			// Still validate string end, return nil raw to drop oversized field.
			if err == nil && !endsWithEscapedQuote(chunk, escaped) {
				return nil, nil
			}
			escaped = endsEscaped(chunk, escaped)
			if err := skipJSONStringBody(br, escaped); err != nil {
				return nil, err
			}
			return nil, nil
		}
		out = append(out, chunk...)
		if err == nil {
			if !endsWithEscapedQuote(chunk, escaped) {
				return out, nil
			}
			escaped = false
			continue
		}
		escaped = endsEscaped(chunk, escaped)
	}
}

// skipJSONStringBody skips the rest of a JSON string after its opening '"'
// without allocating.
func skipJSONStringBody(br *bufio.Reader, escaped bool) error {
	for {
		chunk, err := br.ReadSlice('"')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return errBadHookJSON
		}
		if err == nil {
			if !endsWithEscapedQuote(chunk, escaped) {
				return nil
			}
			escaped = false
			continue
		}
		escaped = endsEscaped(chunk, escaped)
	}
}

// endsWithEscapedQuote reports whether chunk (which ends in '"') has that
// trailing quote escaped by an odd number of preceding backslashes.
func endsWithEscapedQuote(chunk []byte, prevEscaped bool) bool {
	if len(chunk) == 1 {
		return prevEscaped
	}
	n := 0
	for i := len(chunk) - 2; i >= 0 && chunk[i] == '\\'; i-- {
		n++
	}
	if n == len(chunk)-1 && prevEscaped {
		n++
	}
	return n%2 == 1
}

// endsEscaped reports whether chunk ends in an unescaped trailing backslash.
func endsEscaped(chunk []byte, prevEscaped bool) bool {
	n := 0
	for i := len(chunk) - 1; i >= 0 && chunk[i] == '\\'; i-- {
		n++
	}
	if n == len(chunk) && prevEscaped {
		n++
	}
	return n%2 == 1
}

// skipJSONValue skips one JSON value from br without allocating.
func skipJSONValue(br *bufio.Reader) error {
	b, err := skipWS(br)
	if err != nil {
		return errBadHookJSON
	}
	switch b {
	case '"':
		return skipJSONStringBody(br, false)
	case '{', '[':
		depth := 1
		for depth > 0 {
			c, err := br.ReadByte()
			if err != nil {
				return errBadHookJSON
			}
			switch c {
			case '"':
				if err := skipJSONStringBody(br, false); err != nil {
					return err
				}
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
		return nil
	default:
		return skipJSONPrimitive(br, b)
	}
}

func skipJSONPrimitive(br *bufio.Reader, first byte) error {
	if !isJSONPrimStart(first) {
		return errBadHookJSON
	}
	for {
		c, err := br.ReadByte()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errBadHookJSON
		}
		switch c {
		case ' ', '\t', '\r', '\n', ',', '}', ']':
			_ = br.UnreadByte()
			return nil
		}
	}
}

func isJSONPrimStart(b byte) bool {
	return b == '-' || (b >= '0' && b <= '9') || b == 't' || b == 'f' || b == 'n'
}

// readJSONValue reads one JSON value up to maxLen bytes. If it exceeds maxLen,
// the value is skipped without error and nil is returned.
func readJSONValue(br *bufio.Reader, maxLen int) ([]byte, error) {
	b, err := skipWS(br)
	if err != nil {
		return nil, errBadHookJSON
	}
	switch b {
	case '"':
		return readJSONString(br, maxLen)
	case '{', '[':
		out := []byte{b}
		depth := 1
		oversized := false
		for depth > 0 {
			c, err := br.ReadByte()
			if err != nil {
				return nil, errBadHookJSON
			}
			if c == '"' {
				if oversized {
					if err := skipJSONStringBody(br, false); err != nil {
						return nil, err
					}
					continue
				}
				s, err := readJSONString(br, maxLen-len(out))
				if err != nil {
					return nil, err
				}
				if s == nil {
					oversized = true
					out = nil
					continue
				}
				out = append(out, s...)
				continue
			}
			switch c {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
			if !oversized {
				if len(out)+1 > maxLen {
					oversized = true
					out = nil
				} else {
					out = append(out, c)
				}
			}
		}
		if oversized {
			return nil, nil
		}
		return out, nil
	default:
		if !isJSONPrimStart(b) {
			return nil, errBadHookJSON
		}
		out := []byte{b}
		for {
			c, err := br.ReadByte()
			if err == io.EOF {
				return out, nil
			}
			if err != nil {
				return nil, errBadHookJSON
			}
			switch c {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				_ = br.UnreadByte()
				return out, nil
			}
			if len(out) < maxLen {
				out = append(out, c)
			}
		}
	}
}

// backgroundWork counts background agents and workflows still at work,
// which keep Claude's record busy after the turn ends (delegatedActive)
// and report when they stop. Shell commands aren't counted (nothing reports
// their end and they may run forever), nor teammates or cloud sessions,
// since the list doesn't say whether they idle or run long.
func backgroundWork(tasks []backgroundTask) int {
	n := 0
	for _, t := range tasks {
		work := t.Type == "subagent" || t.Type == "workflow"
		live := t.Status == "running" || t.Status == "pending"
		if work && live {
			n++
		}
	}
	return n
}

// wants says in a few words what a permission request for tool asks: its
// command, path, URL, query or pattern, or its question. Plans and MCP
// tools, whose input shape attn doesn't know, say nothing.
func wants(tool string, in toolInput) string {
	switch {
	case tool == toolAskUserQuestion:
		if len(in.Questions) > 0 {
			return in.Questions[0].Question
		}
		return ""
	case tool == toolExitPlanMode, strings.HasPrefix(tool, "mcp__"):
		return ""
	}
	for _, s := range []string{in.Command, in.FilePath, in.NotebookPath, in.URL, in.Query, in.Pattern} {
		if s != "" {
			return s
		}
	}
	return ""
}

// errorWords is how a card words StopFailure's error types.
var errorWords = map[string]string{ //nolint:gosec // G101: error type names, not credentials
	"rate_limit":             "rate limited",
	"overloaded":             "overloaded",
	"authentication_failed":  "authentication failed",
	"oauth_org_not_allowed":  "organization not allowed",
	"account_on_hold":        "account on hold",
	"billing_error":          "billing",
	"invalid_request":        "invalid request",
	"model_not_found":        "model not found",
	"server_error":           "server error",
	"max_output_tokens":      "out of output tokens",
	"cloud_credential_error": "cloud credentials",
}

// sharedEvents maps Claude's hook events that the node's merge reads more
// of to the harnesses' shared vocabulary.
var sharedEvents = map[string]harness.Event{
	HookSessionStart:     harness.EventBegin,
	HookUserPromptSubmit: harness.EventPrompt,
	HookStop:             harness.EventTurnEnd,
	HookSubagentStop:     harness.EventAgentEnd,
	HookPreCompact:       harness.EventCompact,
}

// InterpretHook says what e is and what it says about its run. It is a pure
// function of e, so a table test pins every rule.
func InterpretHook(e model.HookEvent) harness.Signal {
	s := runSignal(e)
	s.Event = sharedEvents[e.Event]
	return s
}

// runSignal says what e means for its run. An event inside a subagent says
// nothing of the session's own thread, except a permission request, which
// the user answers in the session. A Stop listing agents or workflows at
// work doesn't mean the session needs the user: Claude's record stays busy
// until they stop.
func runSignal(e model.HookEvent) harness.Signal {
	if e.Subagent && e.Event != HookPermissionRequest {
		return harness.Signal{}
	}
	switch e.Event {
	case HookUserPromptSubmit:
		return harness.Signal{Activity: model.ActivityRunning, Detail: "busy"}
	case HookPostToolUse, HookPostToolUseFailure:
		return harness.Signal{Activity: model.ActivityRunning, Detail: "busy", AfterTool: true}
	case HookPreCompact:
		return harness.Signal{Activity: model.ActivityRunning, Detail: "compacting"}
	case HookStop:
		if e.Background != nil && *e.Background > 0 {
			// The turn ended while its background work goes on, and Claude's record
			// says busy until that stops.
			return harness.Signal{}
		}
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	case HookStopFailure:
		detail := "error"
		if w, ok := errorWords[e.Kind]; ok {
			detail += ": " + w
		}
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: detail}
	case HookPermissionRequest:
		return permissionRequest(e)
	case HookNotification:
		return notification(e.Kind)
	case HookSessionStart:
		return harness.Signal{Conversation: e.SessionID != ""}
	case HookSessionEnd:
		switch e.Kind {
		case "prompt_input_exit", "logout":
			return harness.Signal{Exit: model.ExitOnPurpose}
		case "other":
			return harness.Signal{Exit: model.ExitClosed}
		}
	}
	return harness.Signal{}
}

// permissionRequest reads a PermissionRequest: a question for
// AskUserQuestion, otherwise an approval with what the tool would do.
func permissionRequest(e model.HookEvent) harness.Signal {
	p := model.Pending{ID: pendingID(e.ID), Kind: model.PendingApproval, Tool: e.Tool, Wants: e.Wants, Since: e.At}
	s := harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Pending: p}
	switch {
	case e.Tool == toolAskUserQuestion:
		s.Because, s.Pending.Kind, s.Detail = model.BecauseQuestion, model.PendingQuestion, "question"
		if e.Wants != "" {
			s.Detail += ": " + e.Wants
		}
	case e.Tool == toolExitPlanMode:
		s.Detail = "approve the plan"
	case e.Wants != "":
		s.Detail = "approve " + e.Tool + ": " + e.Wants
	default:
		s.Detail = strings.TrimSpace("approve " + e.Tool)
	}
	s.Detail = textutil.Clean(s.Detail, maxDetailRunes)
	return s
}

// notification reads a Notification of kind. An idle prompt repeats an
// earlier Stop. A permission prompt or elicitation follows a dialog by 6 s
// unless answered first, and Claude calls every untyped dialog
// (AskUserQuestion, a plan, a goal) a permission prompt, so the reason
// holds only until attn learns which dialog it is.
func notification(kind string) harness.Signal {
	switch kind {
	case "permission_prompt":
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: "permission prompt", FollowUp: true}
	case "idle_prompt":
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: "turn done"}
	case "elicitation_dialog":
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: "input needed", FollowUp: true}
	}
	return harness.Signal{}
}

// pendingID names the request a hook event raised, from the event's id.
func pendingID(eventID string) string {
	if len(eventID) > 12 {
		eventID = eventID[:12]
	}
	return "r-" + eventID
}
