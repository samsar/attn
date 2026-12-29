package opencode

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The OpenCode events attn's server plugin passes on, as of OpenCode 2.1.0
// (packages/schema/src: session-event.ts, session-status-event.ts,
// permission.ts, form.ts). Each is {id, type, created, data}; of data
// attn reads:
//
//	session.created               sessionID, parentID (a subagent's session)
//	session.execution.started     sessionID: a turn begins, claiming the session
//	session.execution.succeeded   sessionID
//	session.execution.failed      sessionID, error.type (its message never read)
//	session.execution.interrupted sessionID, reason: user, shutdown, superseded, inactivity
//	session.status                sessionID, status.type: retry (busy and idle say no more than the turn's events)
//	session.compaction.started    sessionID
//	permission.asked              id, sessionID, action, resources (its metadata never read)
//	permission.replied            sessionID (the reply never read)
//	form.created                  form: id, sessionID (or "global", an MCP elicitation no session owns), title
//	form.replied, form.cancelled  sessionID (the answer never read)
//	session.inbox.delivered       sessionID, inboxID: a turn takes the prompt queued under that id (the event holds no words)
const (
	EventCreated              = "session.created"
	EventExecutionStarted     = "session.execution.started"
	EventExecutionSucceeded   = "session.execution.succeeded"
	EventExecutionFailed      = "session.execution.failed"
	EventExecutionInterrupted = "session.execution.interrupted"
	EventStatus               = "session.status"
	EventCompactionStarted    = "session.compaction.started"
	EventPermissionAsked      = "permission.asked"
	EventPermissionReplied    = "permission.replied"
	EventFormCreated          = "form.created"
	EventFormReplied          = "form.replied"
	EventFormCancelled        = "form.cancelled"
	EventInboxDelivered       = "session.inbox.delivered"
)

// Events is every event attn's server plugin passes on, in the plugin's
// order.
var Events = []string{
	EventCreated, EventExecutionStarted, EventExecutionSucceeded, EventExecutionFailed, EventExecutionInterrupted,
	EventStatus, EventCompactionStarted, EventPermissionAsked, EventPermissionReplied,
	EventFormCreated, EventFormReplied, EventFormCancelled, EventInboxDelivered,
}

// The reports attn's plugins make besides events: a server says it is
// running (at start and on every heartbeat), and a TUI says which sessions
// it shows, and what came of a reply it was left (queue.go).
const (
	ReportServer = "server"
	ReportTabs   = "tabs"
	ReportReply  = "reply"
)

// The kinds attn hook opencode takes.
const (
	KindServer = "server"
	KindTabs   = "tabs"
	KindEvent  = "event"
	KindReply  = "reply"
)

// kindClosing is the Kind of a closing TUI's report.
const kindClosing = "closing"

// globalSession owns a form no session owns (an MCP elicitation).
const globalSession = "global"

// Caps on what an event carries, in runes, and on a TUI's tabs.
const (
	maxIDRunes    = 128
	maxKindRunes  = 40
	maxToolRunes  = 80
	maxWantsRunes = 200
	maxCwdRunes   = 4096
	maxModelRunes = 200
	maxVerRunes   = 100
	maxTabs       = 64
	// maxWindow is the largest context window a tab may report, in tokens;
	// anything larger is a bad report.
	maxWindow = 100_000_000
)

// eventID is the shape of OpenCode's event ids, which dedupe a delivery
// taken twice.
var eventID = regexp.MustCompile(`^evt_[A-Za-z0-9]{1,64}$`)

type eventInput struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Data    struct {
		ID        string   `json:"id"`
		SessionID string   `json:"sessionID"`
		InboxID   string   `json:"inboxID"`
		ParentID  string   `json:"parentID"`
		Reason    string   `json:"reason"`
		Action    string   `json:"action"`
		Resources []string `json:"resources"`
		Error     struct {
			Type string `json:"type"`
		} `json:"error"`
		Status struct {
			Type string `json:"type"`
		} `json:"status"`
		Form struct {
			SessionID string `json:"sessionID"`
			Title     string `json:"title"`
		} `json:"form"`
	} `json:"data"`
}

// ReadEvent is the HookEvent for an OpenCode event's JSON payload, keeping
// only the fields attn uses, cleaned and capped; ok is false for an event
// attn doesn't take. It keeps the event's own id, so a duplicate delivery
// is taken once, and OpenCode's timestamp, the clock its database uses.
func ReadEvent(payload []byte, now time.Time) (model.HookEvent, bool) {
	var in eventInput
	if json.Unmarshal(payload, &in) != nil || !takes(in.Type) {
		return model.HookEvent{}, false
	}
	e := model.HookEvent{V: model.HookEventVersion, Harness: ID, Event: in.Type, At: now}
	if eventID.MatchString(in.ID) {
		e.ID = in.ID
	}
	if in.Created > 0 {
		e.At = time.UnixMilli(in.Created)
	}
	e.SessionID = in.Data.SessionID
	switch in.Type {
	case EventCreated:
		e.Parent = textutil.Clean(in.Data.ParentID, maxIDRunes)
	case EventExecutionFailed:
		e.Kind = in.Data.Error.Type
	case EventExecutionInterrupted:
		e.Kind = in.Data.Reason
	case EventStatus:
		e.Kind = in.Data.Status.Type
	case EventPermissionAsked:
		e.Tool = textutil.Clean(in.Data.Action, maxToolRunes)
		e.Wants = textutil.Clean(strings.Join(in.Data.Resources, ", "), maxWantsRunes)
	case EventFormCreated:
		e.SessionID = in.Data.Form.SessionID
		e.Wants = textutil.Clean(in.Data.Form.Title, maxWantsRunes)
	case EventInboxDelivered:
		if e.Queued = queuedID(in.Data.InboxID); e.Queued == "" {
			return model.HookEvent{}, false
		}
	}
	e.SessionID = textutil.Clean(e.SessionID, maxIDRunes)
	e.Kind = textutil.Clean(e.Kind, maxKindRunes)
	if e.SessionID == "" || e.SessionID == globalSession {
		return model.HookEvent{}, false
	}
	return e, true
}

func takes(typ string) bool { return slices.Contains(Events, typ) }

// queuedID is attn's id for the message OpenCode names id (Enqueue).
func queuedID(id string) string {
	return textutil.Clean(strings.TrimPrefix(id, messagePrefix), maxIDRunes)
}

// ReadReply is the HookEvent for the plugin's word on a reply it was left: its
// id, and the outcome (replyError), as the Kind. ok is false for one that
// doesn't decode, or names none.
func ReadReply(payload []byte, now time.Time) (model.HookEvent, bool) {
	var in struct {
		ID    string `json:"id"`
		Error string `json:"error"`
	}
	if json.Unmarshal(payload, &in) != nil || in.ID == "" {
		return model.HookEvent{}, false
	}
	return model.HookEvent{
		V: model.HookEventVersion, Harness: ID, Event: ReportReply, At: now,
		Queued: queuedID(in.ID), Kind: textutil.Clean(in.Error, maxKindRunes),
	}, true
}

// tabsInput is a TUI's report of its tabs, from attn's TUI plugin.
type tabsInput struct {
	Tabs []struct {
		SessionID string `json:"sessionID"`
		Active    bool   `json:"active"`
		Busy      bool   `json:"busy"`
		Attention bool   `json:"attention"`
		Model     string `json:"model"`
		Window    int64  `json:"window"`
	} `json:"tabs"`
	Screen  string `json:"screen"`
	Version string `json:"version"`
	Closing bool   `json:"closing"`
	Replies bool   `json:"replies"`
	PID     int    `json:"pid"`
	Waiting *struct {
		Session string `json:"session"`
		Folder  string `json:"folder"`
	} `json:"waiting"`
}

// ReadTabs is the HookEvent for a TUI's report of its tabs, cleaned and
// capped; ok is false for a report that doesn't decode.
func ReadTabs(payload []byte, now time.Time) (model.HookEvent, bool) {
	var in tabsInput
	if json.Unmarshal(payload, &in) != nil {
		return model.HookEvent{}, false
	}
	e := model.HookEvent{V: model.HookEventVersion, Harness: ID, Event: ReportTabs, At: now}
	for _, t := range in.Tabs[:min(len(in.Tabs), maxTabs)] {
		if id := textutil.Clean(t.SessionID, maxIDRunes); id != "" {
			tab := model.HookTab{SessionID: id, Active: t.Active, Busy: t.Busy, Attention: t.Attention, Model: textutil.Clean(t.Model, maxIDRunes)}
			if t.Window > 0 && t.Window <= maxWindow {
				tab.Window = t.Window
			}
			e.Tabs = append(e.Tabs, tab)
		}
	}
	e.Screen = textutil.Clean(in.Screen, maxIDRunes)
	if model.IsVersion(in.Version) {
		e.Version = in.Version
	}
	if in.Closing {
		e.Kind = kindClosing
	}
	e.Replies = in.Replies
	if in.PID > 1 {
		e.PID = in.PID
	}
	if w := in.Waiting; w != nil && !in.Closing && sessionShape.MatchString(w.Session) && isFolder(w.Folder) {
		e.Waiting = &model.HookWaiting{SessionID: w.Session, Folder: w.Folder}
	}
	return e, true
}

// isFolder reports whether folder is a clean absolute path a card can show.
func isFolder(folder string) bool {
	return filepath.IsAbs(folder) && filepath.Clean(folder) == folder && textutil.Clean(folder, maxCwdRunes) == folder
}

// IsReport reports whether e is one of attn's plugin reports rather than
// an OpenCode event.
func IsReport(e model.HookEvent) bool {
	return e.Harness == ID && (e.Event == ReportTabs || e.Event == ReportServer || e.Event == ReportReply)
}

// ServerReport is the HookEvent of a server's report that it is running.
func ServerReport(now time.Time) model.HookEvent {
	return model.HookEvent{V: model.HookEventVersion, Harness: ID, Event: ReportServer, At: now}
}

// The card's words for what an OpenCode session is doing.
const (
	detailBusy        = "busy"
	detailCompacting  = "compacting"
	detailRetrying    = "retrying"
	detailTurnDone    = "turn done"
	detailInterrupted = "turn done · interrupted"
	detailError       = "error"
	maxDetailRunes    = 200
)

// errorWords words OpenCode's error types
// (core/src/session/to-session-error.ts); any other is "error" alone.
var errorWords = map[string]string{
	"provider.rate-limit":            "rate limited",
	"provider.auth":                  "authentication failed",
	"provider.quota":                 "out of quota",
	"provider.content-filter":        "content filtered",
	"provider.transport":             "the provider couldn't be reached",
	"provider.internal":              "the provider failed",
	"provider.invalid-output":        "the provider's output was invalid",
	"provider.invalid-request":       "invalid request",
	"provider.unsupported-operation": "unsupported by the provider",
	"provider.no-route":              "no route to the model",
	"provider.unknown":               "unknown provider",
	"provider.timeout":               "timed out",
	"permission.rejected":            "a permission was rejected",
	"tool.execution":                 "a tool failed",
}

func errorDetail(typ string) string {
	if w, ok := errorWords[typ]; ok {
		return detailError + ": " + w
	}
	return detailError
}

// sharedEvents maps the OpenCode events the node's merge reads further to
// the harness-neutral events.
var sharedEvents = map[string]harness.Event{
	EventExecutionStarted:   harness.EventPrompt,
	EventExecutionSucceeded: harness.EventTurnEnd,
	EventExecutionFailed:    harness.EventTurnEnd,
	// An interrupt ends the turn, except a shutdown's, which says nothing.
	EventExecutionInterrupted: harness.EventTurnEnd,
	EventCompactionStarted:    harness.EventCompact,
}

// Interpret is what e, an OpenCode event, says of its session's run. It is
// pure, so the table test pins every rule. A subagent's event says only
// what you answer in the root's tab (its asks and their replies); its turns
// are reported by the root's turn.
func Interpret(e model.HookEvent) harness.Signal {
	s := signalOf(e)
	if s.Activity != "" {
		s.Event = sharedEvents[e.Event]
	}
	return s
}

// signalOf is Interpret without the shared event.
func signalOf(e model.HookEvent) harness.Signal {
	switch e.Event {
	case EventPermissionAsked:
		return asked(e)
	case EventFormCreated:
		p := model.Pending{ID: pendingID(e.ID), Kind: model.PendingQuestion, Tool: "form", Wants: e.Wants, Since: e.At}
		detail := "question"
		if e.Wants != "" {
			detail += ": " + e.Wants
		}
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseQuestion, Detail: textutil.Clean(detail, maxDetailRunes), Pending: p}
	case EventPermissionReplied, EventFormReplied, EventFormCancelled:
		return harness.Signal{Activity: model.ActivityRunning, Detail: detailBusy}
	}
	if e.Subagent {
		return harness.Signal{}
	}
	switch e.Event {
	case EventExecutionStarted:
		return harness.Signal{Activity: model.ActivityRunning, Detail: detailBusy}
	case EventExecutionSucceeded:
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: detailTurnDone}
	case EventExecutionFailed:
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseError, Detail: errorDetail(e.Kind)}
	case EventExecutionInterrupted:
		// A shutdown keeps the turn's claim: the next server resumes it.
		if e.Kind == "shutdown" {
			return harness.Signal{}
		}
		return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseTurnDone, Detail: detailInterrupted}
	case EventStatus:
		if e.Kind == "retry" {
			return harness.Signal{Activity: model.ActivityRunning, Detail: detailRetrying}
		}
	case EventCompactionStarted:
		return harness.Signal{Activity: model.ActivityRunning, Detail: detailCompacting}
	}
	return harness.Signal{}
}

func asked(e model.HookEvent) harness.Signal {
	p := model.Pending{ID: pendingID(e.ID), Kind: model.PendingApproval, Tool: e.Tool, Wants: e.Wants, Since: e.At}
	detail := strings.TrimSpace("approve " + e.Tool)
	if e.Wants != "" {
		detail += ": " + e.Wants
	}
	return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: textutil.Clean(detail, maxDetailRunes), Pending: p}
}

// pendingID names the request an event raised, from the event's id.
func pendingID(eventID string) string {
	id, _ := strings.CutPrefix(eventID, "evt_")
	if len(id) > 12 {
		id = id[len(id)-12:]
	}
	return "r-" + id
}
