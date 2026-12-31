package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/samsar/attn/internal/chief"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// What the chief does about its tasks once their agents run, each its own alone
// (403 for anyone else): it writes to one, ends one, leaves one alone, and has a
// line for you. And the card its agents write, each its own.

// messageWait bounds how long a message to an agent, once typed, waits for the
// agent to take it: most do within a second.
const messageWait = 7 * time.Second

// chiefOnly answers 403 for a request that isn't the chief's, and reports
// whether it is.
func chiefOnly(w http.ResponseWriter, r *http.Request, instead string) bool {
	if actorOf(r) == chiefActor {
		return true
	}
	writeProblem(w, r, http.StatusForbidden, problemChiefOnly, instead)
	return false
}

// readTaskPost reads r's body into req and its Idempotency-Key, or answers 400.
func readTaskPost(w http.ResponseWriter, r *http.Request, req any) (key string, ok bool) {
	key = r.Header.Get("Idempotency-Key")
	if !idempotencyKey.MatchString(key) {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest,
			"an Idempotency-Key header of 1 to 128 letters, digits and ._:- is required")
		return "", false
	}
	return key, readTaskBody(w, r, req)
}

// readTaskBody reads r's body into req, or answers 400.
func readTaskBody(w http.ResponseWriter, r *http.Request, req any) bool {
	body, err := readBody(w, r, maxReplyBody)
	if err == nil {
		err = decodeBody(r, body, req)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return false
	}
	return true
}

// messageAgent is POST /v1/tasks/{id}/messages: 201 with the operation that
// types it at the agent's prompt, as a reply's, once the agent took it or after
// messageWait; 200 with that operation for a key already taken. 409 cant-reply
// says why the agent can't be written to now.
func (s *Server) messageAgent(w http.ResponseWriter, r *http.Request) {
	if !chiefOnly(w, r, "only the chief of staff writes to its agents so: reply to one yourself") {
		return
	}
	var req model.MessageAgent
	key, ok := readTaskPost(w, r, &req)
	if !ok {
		return
	}
	text, err := chief.Message(req.Text)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	// As for a reply: what the agent does now, whose terminal may show it.
	s.refresh(r)
	begun, err := s.opts.State.MessageTask(r.PathValue("id"), text, key, s.opts.Now())
	if err != nil {
		s.replyRefused(w, r, err)
		return
	}
	if !begun.New {
		s.writeJSON(w, r, begun.Op)
		return
	}
	op, err := s.typeReply(context.WithoutCancel(r.Context()), begun, s.opts.Node.Send)
	if err != nil {
		s.serverError(w, r, fmt.Errorf("record typing the chief's message %s: %w", begun.Op.ID, err))
		return
	}
	waiting, cancel := context.WithTimeout(r.Context(), messageWait)
	defer cancel()
	stopWatching := context.AfterFunc(s.stopping, cancel)
	defer stopWatching()
	if now, err := s.opts.State.WaitOperation(waiting, op.ID); err == nil {
		op = now
	}
	s.writeJSONStatus(w, r, http.StatusCreated, op)
}

// typeReply types begun with send, and returns its operation as it then is.
func (s *Server) typeReply(ctx context.Context, begun state.Begun, send func(ctx context.Context, run string, r node.Reply) error) (model.Operation, error) {
	typing, cancel := context.WithTimeout(ctx, typeTimeout)
	defer cancel()
	op, err := s.opts.State.ReplyTyped(begun.Op.ID, send(typing, begun.Op.Run, node.Reply{ID: begun.Op.ID, Text: begun.Text}), s.opts.Now())
	if err != nil {
		return model.Operation{}, err
	}
	// Its harness may have taken it as it was typed: what the node heard since
	// says so, and is news to the watch streams either way.
	s.Sync()
	if now, err := s.opts.State.Operation(op.ID); err == nil {
		op = now
	}
	s.hub.publish(s.opts.State.Seq())
	return op, nil
}

// endTask is POST /v1/tasks/{id}/end: 200 with the task, ended as the chief
// judges it, its agent as done and drop end one; 409 where it can't be now.
func (s *Server) endTask(w http.ResponseWriter, r *http.Request) {
	if !chiefOnly(w, r, "only the chief of staff ends a task so: mark its agent done or drop it") {
		return
	}
	var req model.EndTask
	key, ok := readTaskPost(w, r, &req)
	if !ok {
		return
	}
	req, err := chief.End(req)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	s.refresh(r)
	goesOn := ""
	if agent, action, ending := s.opts.State.TaskAction(id, req.How); action != "" {
		goesOn = s.stopTurn(r, agent, action, ending, key)
	}
	s.taskChanged(w, r, id, s.opts.State.EndTask(id, req, goesOn, key, s.opts.Now()))
}

// leaveTaskAlone is PATCH /v1/tasks/{id}: 200 with the task, which the chief leaves
// alone from now on, or doesn't.
func (s *Server) leaveTaskAlone(w http.ResponseWriter, r *http.Request) {
	if !chiefOnly(w, r, "only the chief of staff says what attn tells it of") {
		return
	}
	var req model.TaskChange
	if !readTaskBody(w, r, &req) {
		return
	}
	if req.Quiet == nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, "quiet is required: true to leave the task alone")
		return
	}
	id := r.PathValue("id")
	s.taskChanged(w, r, id, s.opts.State.LeaveTask(id, *req.Quiet, s.opts.Now()))
}

// taskChanged answers with task id after a change to it, or why it wasn't (err).
func (s *Server) taskChanged(w http.ResponseWriter, r *http.Request, id string, err error) {
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.taskRefused(w, r, err)
		return
	}
	out, err := s.opts.State.Task(id)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	s.writeJSON(w, r, out.Task)
}

// tellPerson is POST /v1/chief/say: 200 with the line the chief has for you
// (model.Chief's Says says until when); 429 past the day's.
func (s *Server) tellPerson(w http.ResponseWriter, r *http.Request) {
	if !chiefOnly(w, r, "only the chief of staff has a line for you") {
		return
	}
	var req model.TellPerson
	if !readTaskBody(w, r, &req) {
		return
	}
	line, err := chief.Say(req)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	said, err := s.opts.State.Say(line, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	switch {
	case errors.Is(err, state.ErrSaysToday):
		writeProblem(w, r, http.StatusTooManyRequests, problemProposalCap, err.Error())
	case err != nil:
		s.taskRefused(w, r, err)
	default:
		s.writeJSON(w, r, said)
	}
}

// answerLine is POST /v1/chief/lines/{id}/answer, yours alone: 200 with the
// chief, whose desk is told it as soon as it can be; 409 for a line that is over.
func (s *Server) answerLine(w http.ResponseWriter, r *http.Request) {
	if actor := actorOf(r); actor == chiefActor || strings.HasPrefix(actor, model.TaskActor) {
		writeProblem(w, r, http.StatusForbidden, problemAnswerIsYours, "what the chief asks is the person's to answer")
		return
	}
	var req model.AnswerChief
	if !readTaskBody(w, r, &req) {
		return
	}
	text, err := chief.Answer(req.Text)
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeProblem(w, r, http.StatusNotFound, problemNotFound, "no line "+r.PathValue("id")+" of the chief's")
		return
	}
	err = s.opts.State.AnswerSay(id, text, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.taskRefused(w, r, err)
		return
	}
	signal(s.newsSoon)
	s.answerChief(w, r, http.StatusOK)
}

// writeOwnCard is PATCH /v1/card, for the agent of one of the chief's tasks,
// which its actor names, and writes no card but its own: 200 with the card and
// the lines you wrote, which stay.
func (s *Server) writeOwnCard(w http.ResponseWriter, r *http.Request) {
	id, ok := state.TaskOf(actorOf(r))
	if !ok {
		writeProblem(w, r, http.StatusForbidden, problemChiefOnly, "only an agent the chief of staff started writes its card here; yours are written by agent id")
		return
	}
	var p model.OwnCardPatch
	body, err := readBody(w, r, maxCardBody)
	if err == nil {
		err = decodeBody(r, body, &p)
	}
	if err != nil {
		writeProblem(w, r, http.StatusBadRequest, problemBadRequest, err.Error())
		return
	}
	c, yours, err := s.opts.State.WriteOwnCard(id, p, s.opts.Now())
	s.hub.publish(s.opts.State.Seq())
	if err != nil {
		s.cardRefused(w, r, err)
		return
	}
	s.writeJSON(w, r, model.OwnCard{Card: c, Yours: yours})
}
