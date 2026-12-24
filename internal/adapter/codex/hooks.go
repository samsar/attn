package codex

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// Codex's hook events, all 14, with the fields of their JSON input that
// attn reads. Each has session_id, the root thread's even in a subagent,
// whose own events alone carry agent_id; the rest:
//
//	SessionStart       (with the first prompt, not as the TUI opens)
//	SessionEnd         (the thread was unloaded: its TUI may live on)
//	UserPromptSubmit   prompt, hashed (model.PromptHash) and never kept
//	PreToolUse         tool_name, tool_input
//	PermissionRequest  tool_name, tool_input, and transcript_path
//	PostToolUse        tool_name, tool_input (tool_response never read)
//	PreCompact         trigger: manual, auto
//	PostCompact        trigger
//	SubagentStart, SubagentStop, Stop, Interrupt
//	PreModelRequest    (nothing more)
//	PostModelRequest   status: completed, failed, cancelled (error never read)
//
// A turn that fails sends no Stop, and neither does a /compact. A request to
// the model that fails may be tried again, so it says nothing of the turn;
// its rollout says when the turn has failed, and why.
const (
	HookSessionStart      = "SessionStart"
	HookSessionEnd        = "SessionEnd"
	HookUserPromptSubmit  = "UserPromptSubmit"
	HookPreToolUse        = "PreToolUse"
	HookPermissionRequest = "PermissionRequest"
	HookPostToolUse       = "PostToolUse"
	HookPreCompact        = "PreCompact"
	HookPostCompact       = "PostCompact"
	HookSubagentStart     = "SubagentStart"
	HookSubagentStop      = "SubagentStop"
	HookStop              = "Stop"
	HookInterrupt         = "Interrupt"
	HookPreModelRequest   = "PreModelRequest"
	HookPostModelRequest  = "PostModelRequest"
)

// HookEvents is every event Codex runs hooks for.
var HookEvents = []string{
	HookSessionStart, HookSessionEnd, HookUserPromptSubmit, HookPreToolUse, HookPermissionRequest, HookPostToolUse,
	HookPreCompact, HookPostCompact, HookSubagentStart, HookSubagentStop, HookStop, HookInterrupt,
	HookPreModelRequest, HookPostModelRequest,
}

// toolAsyncQuestion asks you something and goes on without the answer. With
// nothing else to do, Codex then waits for that in toolSleep, which your answer
// ends early.
const (
	toolAsyncQuestion = "request_user_input_async"
	toolSleep         = "sleep"
)

// The Kind of an event that its thread's rollout has to say the meaning of:
// kindAwake a PreModelRequest from one last seen sleeping on a question, whose
// sleep may only have run out, and kindLeaves a Stop from one last seen with a
// question open, which its turn may have left you.
const (
	kindAwake  = "awake"
	kindLeaves = "leaves"
)

// Caps on what a hook event carries, in runes.
const (
	maxIDRunes    = 128
	maxKindRunes  = 40
	maxWantsRunes = 200
)

// hookInput is the part of a hook's input attn reads. The prompt is read
// only to be hashed, and the transcript's path only to be opened.
type hookInput struct {
	Event      string `json:"hook_event_name"`
	Session    string `json:"session_id"`
	Agent      string `json:"agent_id"`
	Transcript string `json:"transcript_path"`
	Prompt     string `json:"prompt"`
	Tool       string `json:"tool_name"`
	Input      struct {
		// Command is a shell's command, or apply_patch's patch.
		Command   string `json:"command"`
		Questions []struct {
			Question string `json:"question"`
		} `json:"questions"`
	} `json:"tool_input"`
	Trigger string `json:"trigger"`
	Status  string `json:"status"`
}

// ReadHook is the HookEvent of a Codex hook's JSON input, keeping only what
// attn uses, cleaned and capped; false for input that isn't one of Codex's
// events in a thread. A PermissionRequest's input doesn't say who answers
// it, so reviewer is asked, with the path of the rollout that does; its
// answer is the event's Kind. The caller gives the event its id and time.
func ReadHook(input []byte, reviewer func(rollout string) string) (model.HookEvent, bool) {
	var in hookInput
	if !decode(input, &in) || !slices.Contains(HookEvents, in.Event) || !threadID.MatchString(in.Session) {
		return model.HookEvent{}, false
	}
	e := model.HookEvent{V: model.HookEventVersion, Harness: ID, Event: in.Event, SessionID: in.Session, Subagent: in.Agent != ""}
	if threadID.MatchString(in.Agent) {
		e.Agent = in.Agent
	}
	switch in.Event {
	case HookUserPromptSubmit:
		if !e.Subagent {
			e.PromptHash = model.PromptHash(in.Prompt)
		}
	case HookPreToolUse, HookPostToolUse, HookPermissionRequest:
		e.Tool = textutil.Clean(in.Tool, nameRunes)
		e.Wants = textutil.Clean(in.wants(), maxWantsRunes)
	case HookPreCompact, HookPostCompact:
		e.Kind = in.Trigger
	case HookPostModelRequest:
		e.Kind = in.Status
	}
	if in.Event == HookPermissionRequest {
		e.Kind = reviewer(in.Transcript)
	}
	e.Kind = textutil.Clean(e.Kind, maxKindRunes)
	return e, true
}

// wants says in a few words what a call asks for: its question or its
// command. A patch says nothing, being all content.
func (in hookInput) wants() string {
	switch {
	case len(in.Input.Questions) > 0:
		return in.Input.Questions[0].Question
	case in.Tool == toolPatch:
		return ""
	}
	return in.Input.Command
}

// ReviewerOf is who answers the permission requests of the turn the rollout
// at path is in, ReviewerYou or ReviewerCodex; "" when it doesn't say.
func ReviewerOf(ctx context.Context, path string) (_ string, err error) {
	f, ok := rolloutAt(path)
	if !ok {
		return "", errNoMeta
	}
	p, err := openPart(f)
	if err != nil {
		return "", pathless(err)
	}
	h := &history{parts: []*part{p}}
	defer func() { err = errors.Join(err, h.close()) }()
	reviewer := ""
	_, _, err = h.back(ctx, h.newest(), func(l line) bool {
		if l.kind == typeTurnContext {
			reviewer = l.payload.Reviewer
		}
		return l.kind != typeTurnContext
	})
	return reviewer, pathless(err)
}

// sharedEvents maps the events the node's merge reads further to the
// harnesses' shared vocabulary.
var sharedEvents = map[string]harness.Event{
	HookSessionStart:     harness.EventBegin,
	HookUserPromptSubmit: harness.EventPrompt,
	HookPreCompact:       harness.EventCompact,
	HookSubagentStop:     harness.EventAgentEnd,
	HookStop:             harness.EventTurnEnd,
	HookInterrupt:        harness.EventTurnEnd,
}

// Interpret is what e, a Codex hook event, says of its thread's run. It is a
// pure function of e, so a table test pins every rule. A subagent's event
// says nothing of the root's turn, but for a request, which you answer in the
// root's terminal, which of its own requests are over, and that it ended.
func Interpret(e model.HookEvent) harness.Signal {
	s := signalOf(e)
	if e.Subagent && e.Event != HookPermissionRequest && e.Event != HookSubagentStop {
		return harness.Signal{Settles: s.Settles}
	}
	if s.Event == "" {
		s.Event = sharedEvents[e.Event]
	}
	return s
}

func signalOf(e model.HookEvent) harness.Signal {
	switch e.Event {
	case HookSessionStart:
		return harness.Signal{Conversation: true}
	case HookUserPromptSubmit:
		return busy
	case HookPreToolUse:
		if e.Tool == toolQuestion {
			return requested(e, asks(e.Wants), model.PendingQuestion)
		}
	case HookPermissionRequest:
		// The turn goes on, whatever Codex's reviewer says. One that nobody is
		// known to answer counts as yours, or it could wait unseen.
		if e.Kind == ReviewerCodex {
			return harness.Signal{}
		}
		return requested(e, approval(e.Tool, e.Wants), model.PendingApproval)
	case HookPostToolUse:
		return harness.Signal{Settles: harness.SettlesCall}
	case HookPreModelRequest:
		// The turn goes on, as where another's Stop hook wouldn't let it end.
		// Codex makes none while a request of the same thread waits for you.
		s := harness.Signal{Settles: harness.SettlesAsked}
		if e.Kind != kindAwake {
			s.Activity, s.Detail = busy.Activity, busy.Detail
		}
		return s
	case HookPreCompact:
		return harness.Signal{Activity: model.ActivityRunning, Detail: detailCompacting}
	case HookPostCompact:
		if e.Kind != "manual" {
			return busy
		}
		s := over(turnDone)
		s.Event = harness.EventTurnEnd
		return s
	case HookSubagentStop:
		return harness.Signal{Settles: harness.SettlesThread}
	case HookStop:
		if e.Kind == kindLeaves {
			return over(harness.Signal{})
		}
		return over(turnDone)
	case HookInterrupt:
		return over(interrupted)
	}
	return harness.Signal{}
}

// over is s of a turn's end, which leaves none of its requests open.
func over(s harness.Signal) harness.Signal {
	s.Settles = harness.SettlesThread
	return s
}

func approval(tool, wants string) harness.Signal {
	detail := "approve " + cmp.Or(tool, "a call")
	if wants != "" {
		detail += ": " + wants
	}
	return harness.Signal{Activity: model.ActivityNeedsYou, Because: model.BecauseApproval, Detail: textutil.Clean(detail, maxDetailRunes)}
}

// requested is s with the request e raised, which waits until its own thread
// goes on, whatever the others do.
func requested(e model.HookEvent, s harness.Signal, kind model.PendingKind) harness.Signal {
	s.Pending = model.Pending{ID: pendingID(e.ID), Kind: kind, Tool: e.Tool, Wants: e.Wants, Since: e.At}
	s.Held = true
	return s
}

// pendingID names a request, from the end of the id of what raised it.
func pendingID(id string) string { return "r-" + id[max(len(id)-12, 0):] }
