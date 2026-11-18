package claude

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Claude Code's hook events attn subscribes to, with the input fields it
// reads, as of Claude Code 2.1.289. Every event's input carries
// session_id, and agent_id when it fired inside a subagent; the rest:
//
//	SessionStart       source: startup, resume, clear, compact, fork
//	UserPromptSubmit   prompt, hashed (model.PromptHash) and never kept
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
// attns wrote and for callers that run attn from PATH themselves. If attn
// is missing the hook still succeeds: Claude would show a failure in every
// session at every turn, while the board already reports quiet hooks and
// attn doctor says why. attn hook always exits 0 and prints nothing.
func HookCommand(event string) string { return "attn hook " + event + " 2>/dev/null || true" }

// HookCommandAt is HookCommand with attn at path, which must be absolute:
// the hooks run that file directly, so no session's PATH can choose another
// attn. A path a shell would read specially is single-quoted.
func HookCommandAt(event, attn string) string {
	return shellQuote(attn) + " hook " + event + " 2>/dev/null || true"
}

// SettingsHooks is attn's hooks with attn at path, as they go in Claude's
// settings, each running that file directly (HookCommandAt).
func SettingsHooks(attn string) []settings.Hook {
	hooks := make([]settings.Hook, 0, len(Hooks))
	for _, h := range Hooks {
		hooks = append(hooks, settings.Hook{Event: h.Event, Command: HookCommandAt(h.Event, attn), Async: h.Async, Timeout: h.Timeout})
	}
	return hooks
}

// IsHookCommand reports whether command is one of attn's hooks for any
// event: current ones, those an older or newer attn installed, or ones the
// user wrote, with or without the guard. The executable is attn on PATH, or
// an absolute path whose file is named attn (or the same in shell quotes).
func IsHookCommand(command string) bool {
	s := strings.TrimSpace(command)
	s = strings.TrimSuffix(s, " 2>/dev/null || true")
	const at = " hook "
	i := strings.LastIndex(s, at)
	if i < 0 || !ValidHookEvent(s[i+len(at):]) {
		return false
	}
	exe := strings.TrimSpace(s[:i])
	switch {
	case exe == "attn":
		return true
	case strings.HasPrefix(exe, "'") && strings.HasSuffix(exe, "'") && len(exe) >= 2:
		exe = strings.ReplaceAll(exe[1:len(exe)-1], `'\''`, "'")
	}
	return filepath.IsAbs(exe) && filepath.Base(exe) == "attn"
}

// shellSafe is what the shell reads as one plain word, unchanged.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9._+@/:-]+$`)

// shellQuote returns s as one word for /bin/sh: unchanged when it holds
// only characters a shell reads as themselves, else single-quoted.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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
	e := model.HookEvent{V: model.HookEventVersion, Event: event}
	var in hookInput
	err := json.Unmarshal(payload, &in)
	typeErr, mistyped := errors.AsType[*json.UnmarshalTypeError](err)
	if err != nil && !mistyped {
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
		e.PromptHash = model.PromptHash(in.Prompt)
		if mistyped && typeErr.Field == "prompt" {
			e.PromptHash = model.PromptUnreadable
		}
	}
	return e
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
