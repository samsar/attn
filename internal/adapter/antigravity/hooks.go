package antigravity

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// The hook events of agy's that attn takes, with the fields it reads, as of
// 1.6.3 and 1.6.4. Both carry conversationId and rootConversationId, which
// differ in a subagent's.
//
//	PreInvocation  lastUserInput, hashed (model.PromptHash) and never kept
//	Stop           fullyIdle, error (whether there is one; its words never kept)
//
// None fires for an approval or a question, a No, Esc, or an exit: the
// conversation's steps say those.
const (
	HookPreInvocation = "PreInvocation" // before each call of the model
	HookStop          = "Stop"          // a turn has ended
)

// HookEvents is every hook event attn takes.
var HookEvents = []string{HookPreInvocation, HookStop}

// kindError is the Kind of a Stop whose turn ended in an error.
const kindError = "error"

const maxIDRunes = 128

type hookInput struct {
	ConversationID     string `json:"conversationId"`
	RootConversationID string `json:"rootConversationId"`
	LastUserInput      string `json:"lastUserInput"`
	FullyIdle          *bool  `json:"fullyIdle"`
	Error              string `json:"error"`
}

// ReadHook is the HookEvent for agy's hook event with JSON input payload,
// keeping only what attn uses; ok is false for an event attn doesn't take.
// Input that doesn't decode still yields the event, as its firing is news. A
// subagent's event comes back as its root's, marked Subagent.
func ReadHook(event string, payload []byte) (e model.HookEvent, ok bool) {
	if !slices.Contains(HookEvents, event) {
		return model.HookEvent{}, false
	}
	e = model.HookEvent{V: model.HookEventVersion, Harness: ID, Event: event}
	var in hookInput
	err := json.Unmarshal(payload, &in)
	typeErr, mistyped := errors.AsType[*json.UnmarshalTypeError](err)
	if err != nil && !mistyped {
		// Whose it is isn't known, so it says nothing of the turn.
		e.Subagent = true
		return e, true
	}
	e.SessionID = textutil.Clean(in.RootConversationID, maxIDRunes)
	// One that names no root can be a subagent's.
	e.Subagent = e.SessionID == "" || e.SessionID != textutil.Clean(in.ConversationID, maxIDRunes)
	switch {
	case e.Subagent:
	case event == HookPreInvocation:
		e.PromptHash = model.PromptHash(in.LastUserInput)
		if mistyped && typeErr.Field == "lastUserInput" {
			e.PromptHash = model.PromptUnreadable
		}
	case event == HookStop && !mistyped:
		if in.Error != "" {
			e.Kind = kindError
		}
		if in.FullyIdle != nil {
			left := 0
			if !*in.FullyIdle {
				left = 1 // agy doesn't say how many
			}
			e.Background = &left
		}
	}
	return e, true
}

// Interpret says what e means for its run: only what is certain, as it stands
// over the steps until a look has read them again. A model call says nothing
// new of the agent, as a subagent of its can wait on you all the while. It
// comes several times a turn, so it is no prompt of its own either. A Stop ends
// the turn, and says you are needed only where agy says that nothing the turn
// began still runs. A subagent's event, or one that may be, says only which
// conversation the run is on.
func (*Adapter) Interpret(e model.HookEvent) harness.Signal {
	s := harness.Signal{Conversation: e.SessionID != ""}
	if e.Subagent {
		return s
	}
	if e.Event != HookStop {
		return s
	}
	s.Event = harness.EventTurnEnd
	if e.Background == nil || *e.Background > 0 {
		return s
	}
	s.Activity, s.Because, s.Detail = model.ActivityNeedsYou, model.BecauseTurnDone, detailTurnDone
	if e.Kind == kindError {
		s.Because, s.Detail = model.BecauseError, detailError
	}
	return s
}

// RanBy reports whether a process is an agy by its name, cut short as the kernel
// keeps it: the ones an update renamed are still agys.
func RanBy(name string) bool { return isAgy(name) }

// Rules says agy runs its hooks itself, a shell between them at most, or in a
// server that several terminals share, which names none of them, and that its
// steps show every turn, every wait on you and every subagent at work.
func (*Adapter) Rules() harness.Rules {
	return harness.Rules{ByProcess: true, NeverBySession: true, RecordsWaits: true, RecordsTurns: true, RecordsWork: true}
}

// Take leaves e as it is: which agy ran it is for the node to say.
func (*Adapter) Take(e model.HookEvent) (model.HookEvent, bool) { return e, true }

// Shows reports whether an agy on the board was on conversation at the last look. One of
// agy -p's, or of the shared server's, has no run by design.
func (a *Adapter) Shows(conversation string) bool {
	shown := a.onBoard.Load()
	return shown != nil && slices.Contains(*shown, conversation)
}
