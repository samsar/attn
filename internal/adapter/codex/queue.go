package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/samsar/attn/internal/node"
)

// Codex keeps a queue of messages for each thread, on disk. The process that
// runs the thread looks at it every 10 s, and as a turn ends, and takes the
// first as a prompt of yours while no turn runs. It takes none after a turn you
// interrupted, until you prompt the thread yourself. Any app-server may add to a
// queue or take from it, whichever process runs the thread.

// maxQueue is the most messages Codex keeps for a thread, and lists at once.
const maxQueue = 100

// queued is a message on a thread's queue, less what it says.
type queued struct {
	ID     string `json:"id"`
	Client string `json:"clientUserMessageId"` // the id its sender gave it
}

// Enqueue puts text on thread's queue under id, as harness.Queues has it. The
// thread's rollout is read first: Codex would accept a message for a thread whose
// queue it holds, and for one not begun its refusal doesn't say why.
func (a *Adapter) Enqueue(ctx context.Context, thread, id, text string) error {
	s, err := a.read.Status(ctx, thread)
	switch {
	case err != nil:
		return fmt.Errorf("look at what the session does: %w", err)
	case s.Missing:
		return node.ErrNotBegun
	case s.Turn.Outcome == OutcomeInterrupted:
		return node.ErrHeld
	}
	type input struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	var added struct {
		Message *queued `json:"queuedSubmission"`
	}
	err = a.askQueue(ctx, "add", struct {
		Thread string  `json:"threadId"`
		Input  []input `json:"input"`
		Client string  `json:"clientUserMessageId"`
	}{thread, []input{{"text", text}}, id}, &added)
	if err == nil && added.Message == nil {
		err = errForm
	}
	if errors.Is(err, errNoAnswer) || errors.Is(err, errForm) {
		return fmt.Errorf("%w: %w", node.ErrMaybeTyped, err)
	}
	return err
}

// Dequeue takes the message Enqueue put on thread's queue under id off it, and
// reports whether it was still there.
func (a *Adapter) Dequeue(ctx context.Context, thread, id string) (bool, error) {
	var on struct {
		Queue *[]queued `json:"data"`
	}
	if err := a.askQueue(ctx, "list", struct {
		Thread string `json:"threadId"`
		Limit  int    `json:"limit"`
	}{thread, maxQueue}, &on); err != nil {
		return false, err
	}
	if on.Queue == nil {
		return false, errForm
	}
	i := slices.IndexFunc(*on.Queue, func(q queued) bool { return q.Client == id })
	if i < 0 {
		return false, nil
	}
	var gone struct {
		Deleted *bool `json:"deleted"`
	}
	if err := a.askQueue(ctx, "delete", struct {
		Thread string `json:"threadId"`
		ID     string `json:"queuedSubmissionId"`
	}{thread, (*on.Queue)[i].ID}, &gone); err != nil {
		return false, err
	}
	if gone.Deleted == nil {
		return false, errForm
	}
	return *gone.Deleted, nil
}

// askQueue has the installed Codex do what to a thread's queue, params saying
// which, and decodes from the answer what v names.
func (a *Adapter) askQueue(ctx context.Context, what string, params, v any) error {
	path := a.Path()
	switch {
	case path == "" && a.cfg.OnHost:
		return errors.New("there is no codex on the login PATH")
	case path == "":
		return errors.New("attn can't find codex: " + howToFind)
	}
	b, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("write what to ask Codex: %w", err)
	}
	return a.read.ask(ctx, path, a.env(), request{method: "thread/queue/" + what, params: string(b), hello: experimental}, v)
}
