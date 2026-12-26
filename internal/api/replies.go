package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

const (
	// maxReplyBody caps a reply's request: its text (at most
	// model.MaxReplyBytes) escaped as JSON, and its turn.
	maxReplyBody = 64 << 10
	// typeTimeout bounds typing a reply, a few tmux commands and a tenth of a
	// second, some more where the node first waits up to 3 s for the prompt and up
	// to 2 s for the text to show there (harness.Guards), or putting it on its harness's queue, one question to the harness:
	// within the client's own request timeout.
	typeTimeout = 8 * time.Second
	// maxOperationWait caps how long a read of an operation waits for it to end;
	// a reply waits state.ReplyWait for Claude, longer on a queue.
	maxOperationWait = 20
)

// reply sends a reply to a hosted agent (the node types it at the agent's
// prompt, or puts it on its harness's queue), as an operation. A
// reply the agent can't take now, or a malformed one, is refused before
// anything is recorded: 409 cant-reply or moved-on, or 400. Otherwise it is
// recorded, sent, and answered 201 with its operation: sent (waiting for the
// harness to take it), or failed or unconfirmed when that went wrong. The
// Idempotency-Key header is required: a request under an already taken key
// gets 200 with that operation as it is now, sending nothing.
func (s *Server) reply(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return
	}
	var req model.ReplyRequest
	body, err := readBody(w, r, maxReplyBody)
	if err == nil {
		err = decodeBody(r, body, &req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	// A reply is judged on what the agent does now, like any action that needs
	// its process.
	s.refresh(r)
	begun, err := s.opts.State.BeginReply(r.PathValue("id"), req, key, s.opts.Now())
	if err != nil {
		s.replyRefused(w, r, err)
		return
	}
	if !begun.New {
		s.writeJSON(w, r, begun.Op)
		return
	}
	// Typing outlives the request: its end is recorded, and a client that left
	// finds it under its key.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), typeTimeout)
	defer cancel()
	op, err := s.opts.State.ReplyTyped(begun.Op.ID, s.opts.Node.Send(ctx, begun.Op.Run, node.Reply{ID: begun.Op.ID, Text: begun.Text}), s.opts.Now())
	if err != nil {
		s.serverError(w, r, fmt.Errorf("record typing reply %s: %w", begun.Op.ID, err))
		return
	}
	// Claude may have taken it as it was typed: what the node heard since says
	// so, and is news to the watch streams either way.
	s.Sync()
	if now, err := s.opts.State.Operation(op.ID); err == nil {
		op = now
	}
	s.hub.publish(s.opts.State.Seq())
	s.writeJSONStatus(w, r, http.StatusCreated, op)
}

// replyRefused answers a reply the state refused.
func (s *Server) replyRefused(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case errors.Is(err, state.ErrInvalid):
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
	case errors.Is(err, state.ErrKeyReused):
		writeProblem(w, r, http.StatusUnprocessableEntity, problemKeyReused, err.Error())
	case errors.Is(err, state.ErrCantReply):
		writeProblem(w, r, http.StatusConflict, problemCantReply, err.Error())
	case errors.Is(err, state.ErrMovedOn):
		writeProblem(w, r, http.StatusConflict, problemMovedOn, err.Error())
	default:
		s.serverError(w, r, err)
	}
}

// operation serves an operation as it is now or, with wait, once it has
// ended, waiting up to wait seconds, until the client leaves or the daemon
// begins to stop.
func (s *Server) operation(w http.ResponseWriter, r *http.Request) {
	wait, err := intParam(r.URL.Query(), "wait", 0, 0, maxOperationWait)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(wait)*time.Second)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	op, err := s.opts.State.WaitOperation(ctx, r.PathValue("id"))
	switch {
	case errors.Is(err, state.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, problemNotFound, err.Error())
	case err != nil:
		s.serverError(w, r, err)
	default:
		s.writeJSON(w, r, op)
	}
}
