package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxReplyBytes caps a reply well under the 10,000 characters past which
// Claude truncates a paste in its prompt to its ends.
const MaxReplyBytes = 8 << 10

// ReplyRequest is POST /v1/agents/{id}/replies: Text to send the agent, as a
// prompt of yours, for the agent's Turn as it was when you began.
type ReplyRequest struct {
	Text string `json:"text"`
	Turn string `json:"turn"`
	// Command confirms that a reply beginning with ! or / is meant as a
	// shell or slash command.
	Command bool `json:"command,omitempty"`
}

// ErrNotReply is matched by every CheckReply error, each of which reads as
// its reason alone.
var ErrNotReply = errors.New("not a reply")

type notReply struct{ why string }

func (e notReply) Error() string { return e.why }
func (notReply) Unwrap() error   { return ErrNotReply }

// NormalizeReply turns a paste's \r\n and \r line breaks into \n.
func NormalizeReply(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// CheckReplyText says why normalized text can't be a reply to any agent.
func CheckReplyText(text string) error {
	switch {
	case strings.TrimSpace(text) == "":
		return notReply{"there is nothing to send"}
	case len(text) > MaxReplyBytes:
		return notReply{fmt.Sprintf("%d bytes, past the %d a reply takes", len(text), MaxReplyBytes)}
	case !utf8.ValidString(text):
		return notReply{"it isn't UTF-8"}
	}
	return nil
}

// CheckReply says why normalized text can't be a reply to an agent of
// harness. Control characters other than tabs and line breaks are refused
// because they would reach it as keys. One that takes replies from its queue
// reads no commands there.
func CheckReply(text, harness string) error {
	w := HarnessWordsOf(harness)
	guarded := w.Facts.Guarded && w.NoReply == ""
	switch err := CheckReplyText(text); {
	case err != nil:
		return err
	case guarded && IsCommand(text):
		return notReply{"it begins with ! or /, which " + w.Word + " may take as a command without saying so: give it the command in its session"}
	case guarded && utf8.RuneCountInString(strings.TrimSpace(text)) == 1:
		return notReply{"one character alone could answer something " + w.Word + " asks: say it in a word or more"}
	case holdsKeys(text) && w.NoReply != "":
		return notReply{w.WhyNoReply(w.Word)}
	case w.Facts.Queues && IsCommand(text):
		return notReply{"it begins with ! or /, and " + w.Word + "'s queue takes words, not commands: give it the command in its session"}
	case holdsKeys(text) && w.Facts.Queues:
		return notReply{"it holds a control character, which attn puts on no queue"}
	case holdsKeys(text):
		return notReply{"it holds a control character, which would reach " + w.Word + " as a key"}
	}
	return nil
}

// holdsKeys reports whether text has a control character other than a tab or a
// line break.
func holdsKeys(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return r != '\t' && r != '\n' && unicode.IsControl(r) })
}

// CheckCommand says why a reply that IsCommand isn't sent to an agent of
// harness as any other is, and how to send it: unless attn doesn't reply to
// that harness, which nothing you send would change.
func CheckCommand(text, harness, how string) error {
	w := HarnessWordsOf(harness)
	switch {
	case !IsCommand(text):
		return nil
	case w.NoReply != "":
		return notReply{w.WhyNoReply(w.Word)}
	}
	return notReply{"it begins with ! or /, which " + w.Word + " " + w.Commands + how}
}

// IsCommand reports whether text begins, past any spaces, with ! or /,
// which a harness may run as a shell or slash command (CheckCommand).
func IsCommand(text string) bool {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	return strings.HasPrefix(text, "!") || strings.HasPrefix(text, "/")
}

// PromptHash matches a prompt without keeping it: attn's hook sends it for
// each prompt a harness takes, confirming a reply with the same hash.
// It hashes the words alone so Claude's own normalization changes nothing:
// whitespace runs collapse, ends are trimmed, and the invisible characters
// Claude strips (format characters, variation selectors) are dropped.
func PromptHash(text string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.TrimSpace(text) {
		switch {
		case unicode.Is(unicode.Cf, r), unicode.Is(unicode.Variation_Selector, r):
		case unicode.IsSpace(r):
			space = true
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	sum := sha256.Sum256([]byte("attn/prompt/v1\x00" + b.String()))
	return hex.EncodeToString(sum[:16])
}

// PromptUnreadable is the PromptHash a hook sends when it couldn't read a
// UserPromptSubmit's prompt: Claude took a prompt, but which is unknown.
const PromptUnreadable = "unreadable"

// PromptNotTyped is the PromptHash of a prompt a harness gave itself, with nobody
// typing it: a background task's end, say.
const PromptNotTyped = "not-typed"

// Operation kinds: a reply sent to a hosted agent, a conversation resumed in
// attn's runtime, a hosted Claude restarted onto the installed version, and a
// session you started moved into attn's runtime.
const (
	OperationReply   = "reply"
	OperationResume  = "resume"
	OperationRestart = "restart"
	OperationMove    = "move"
)

// OperationState is where an operation is.
type OperationState string

const (
	// OperationTyping: attn is typing the reply, or putting it on its
	// harness's queue.
	OperationTyping OperationState = "typing"
	// OperationSent: typed and Enter pressed, or on the queue; waiting for the
	// harness to take it.
	OperationSent OperationState = "sent"
	// OperationDelivered: a prompt the harness says it took matched.
	OperationDelivered OperationState = "delivered"
	// OperationUnconfirmed: it may have been taken, but nothing confirmed it.
	// attn never sends it again.
	OperationUnconfirmed OperationState = "unconfirmed"
	// OperationFailed: the reply wasn't typed, or was left at the prompt with no
	// Enter, or attn took it back off the queue, or a resume didn't start; Detail
	// says which and why.
	OperationFailed OperationState = "failed"
	// OperationStarting: a resume is starting; a restart is ending its
	// Claude and resuming; a move is resuming in attn's runtime after its
	// Claude in your tab ended.
	OperationStarting OperationState = "starting"
	// OperationStarted: the resume started as a hosted run.
	OperationStarted OperationState = "started"
	// OperationSkipped: the resume or restart didn't start (the
	// conversation already runs, or you called it off); Detail says why.
	OperationSkipped OperationState = "skipped"
	// OperationWaiting: a restart waits for a safe point: turn done,
	// nothing running in the background, nothing asked of you.
	OperationWaiting OperationState = "waiting"
	// OperationSaving: a restart asked the agent to save what it would
	// keep and waits for that turn to end.
	OperationSaving OperationState = "saving"
	// OperationEnding: a move asked the Claude in your tab to end and
	// waits for it to exit before resuming in attn's runtime.
	OperationEnding OperationState = "ending"
)

// Final reports whether s is a final state.
func (s OperationState) Final() bool {
	switch s {
	case OperationDelivered, OperationUnconfirmed, OperationFailed, OperationStarted, OperationSkipped:
		return true
	case OperationTyping, OperationSent, OperationStarting, OperationWaiting, OperationSaving, OperationEnding:
	}
	return false
}

// ReplyOpenInTerminal is the Detail of a reply attn didn't type because a
// terminal showed the agent, where someone may be typing.
const ReplyOpenInTerminal = "it's open in a terminal"

// Operation is a multi-step action attn records under its idempotency key
// (GET /v1/operations/{id}). Nothing attn keeps holds a reply's text.
type Operation struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Agent string `json:"agent"`
	// Run is the run it acts on in attn's runtime; for a resume, the run
	// it starts.
	Run   string         `json:"run"`
	State OperationState `json:"state"`
	// Detail says why it was unconfirmed, failed or skipped.
	Detail string `json:"detail,omitempty"`
	// Command: a reply beginning with ! or /, which you confirmed.
	Command bool `json:"command,omitempty"`
	// Fresh: a resume that started the agent afresh under the same id,
	// because no message was ever sent in its conversation.
	Fresh bool `json:"fresh,omitempty"`
	// Save: a restart that saves first. Version is the Claude installed
	// when asked, then, once started, the one it actually got.
	Save    bool   `json:"save,omitempty"`
	Version string `json:"version,omitempty"`
	// From and To are where a move's agent runs and where it goes.
	From      *RunPlace `json:"from,omitempty"`
	To        *RunPlace `json:"to,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Deadline is when attn stops waiting to hear what became of a sent
	// reply, or for a restart's save to end.
	Deadline time.Time `json:"deadline,omitzero"`
	EndedAt  time.Time `json:"ended_at,omitzero"`
}

// OpenInTerminal reports whether op is a reply attn didn't type because
// a terminal showed its agent.
func (op Operation) OpenInTerminal() bool {
	return op.State == OperationFailed && op.Detail == ReplyOpenInTerminal
}

// Problem types for a refused reply, which clients branch on.
const (
	// ProblemCantReply: the agent can't take a reply now (not hosted, not
	// at its prompt, no hooks to confirm it, one in flight, or a terminal
	// shows it); the detail says which.
	ProblemCantReply = "urn:attn:problem:cant-reply"
	// ProblemMovedOn: the agent moved on from the turn the reply answers.
	ProblemMovedOn = "urn:attn:problem:moved-on"
)
