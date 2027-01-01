package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/samsar/attn/internal/model"
)

// messageTimeout bounds a message to a task's agent: typing it, then waiting a
// few seconds for the agent to take it.
const messageTimeout = 20 * time.Second

// Tasks is what you asked the chief of staff for, and the tasks it became.
func (c *Client) Tasks(ctx context.Context) (model.Tasks, error) {
	var t model.Tasks
	err := c.get(ctx, requestTimeout, "/v1/tasks", &t)
	return t, err
}

// Task is one task, with what its agent was told.
func (c *Client) Task(ctx context.Context, id string) (model.TaskDetail, error) {
	var t model.TaskDetail
	err := c.get(ctx, requestTimeout, taskPath(id), &t)
	return t, err
}

// TaskRecord is what you said about task id, and how often the chief wrote to its
// agent.
func (c *Client) TaskRecord(ctx context.Context, id string) (model.TaskRecord, error) {
	var r model.TaskRecord
	err := c.get(ctx, requestTimeout, taskPath(id)+"/record", &r)
	return r, err
}

// SessionsReview is what you typed in all your sessions in the last days, in folder
// alone where there is one, and what you repeat.
func (c *Client) SessionsReview(ctx context.Context, days int, folder string) (model.SessionsReview, error) {
	q := url.Values{"days": {strconv.Itoa(days)}}
	if folder != "" {
		q.Set("folder", folder)
	}
	var r model.SessionsReview
	err := c.get(ctx, requestTimeout, "/v1/chief/sessions?"+q.Encode(), &r)
	return r, err
}

// UndoInstructions puts the version of the chief's instructions before version, the
// one in force, back in its place.
func (c *Client) UndoInstructions(ctx context.Context, version int64) (model.Chief, error) {
	var ch model.Chief
	err := c.postJSON(ctx, "/v1/chief/instructions/undo", model.UndoInstructions{Version: version}, &ch)
	return ch, err
}

// StartTask records a task and starts its agent, or queues it. Only a client
// acting for the chief may. A start under a key already taken is the task that
// key started.
func (c *Client) StartTask(ctx context.Context, req model.StartTask, key string) (model.Task, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return model.Task{}, fmt.Errorf("encode the task: %w", err)
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Idempotency-Key", key)
	var t model.Task
	err = c.call(ctx, c.http, requestTimeout, http.MethodPost, "/v1/tasks", body, h, &t)
	return t, err
}

// CancelTask calls off a task that has no agent yet.
func (c *Client) CancelTask(ctx context.Context, id string) (model.Task, error) {
	var t model.Task
	err := c.call(ctx, c.http, requestTimeout, http.MethodPost, taskPath(id)+"/cancel", nil, http.Header{}, &t)
	return t, err
}

// MessageTask has the daemon type text at the prompt of task id's agent, as the
// chief's, under an idempotency key made once per message, and returns its
// operation once the agent took it, or after a few seconds. Only a client acting
// for the chief may, as for EndTask, LeaveTask and TellPerson.
func (c *Client) MessageTask(ctx context.Context, id string, req model.MessageAgent, key string) (model.Operation, error) {
	var op model.Operation
	err := c.postTask(ctx, c.held, messageTimeout, taskPath(id)+"/messages", req, key, &op)
	return op, err
}

// EndTask ends task id, and its agent, as done or dropped, with what came of it.
func (c *Client) EndTask(ctx context.Context, id string, req model.EndTask, key string) (model.Task, error) {
	var t model.Task
	err := c.postTask(ctx, c.http, requestTimeout, taskPath(id)+"/end", req, key, &t)
	return t, err
}

// LeaveTask has attn tell the chief nothing of task id, or tell it again.
func (c *Client) LeaveTask(ctx context.Context, id string, quiet bool) (model.Task, error) {
	var t model.Task
	err := c.patchJSON(ctx, taskPath(id), model.TaskChange{Quiet: &quiet}, &t)
	return t, err
}

// AnswerChief answers line id of the chief's with text, which its desk is told as
// soon as it can be.
func (c *Client) AnswerChief(ctx context.Context, id int64, text string) (model.Chief, error) {
	var out model.Chief
	err := c.postJSON(ctx, "/v1/chief/lines/"+strconv.FormatInt(id, 10)+"/answer", model.AnswerChief{Text: text}, &out)
	return out, err
}

// TellPerson shows you req, the chief's line for you.
func (c *Client) TellPerson(ctx context.Context, req model.TellPerson) (model.ChiefSays, error) {
	var s model.ChiefSays
	err := c.postJSON(ctx, "/v1/chief/say", req, &s)
	return s, err
}

// WriteOwnCard writes p to the card of the agent the client acts for, one of the
// chief's, with its task's steps, and returns it with the lines you wrote, which stay.
func (c *Client) WriteOwnCard(ctx context.Context, p model.OwnCardPatch) (model.OwnCard, error) {
	var out model.OwnCard
	err := c.patchJSON(ctx, "/v1/card", p, &out)
	return out, err
}

// postTask posts req to path under key through hc.
func (c *Client) postTask(ctx context.Context, hc *http.Client, timeout time.Duration, path string, req any, key string, out any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode the request: %w", err)
	}
	h := http.Header{"Idempotency-Key": {key}, "Content-Type": {"application/json"}}
	return c.call(ctx, hc, timeout, http.MethodPost, path, body, h, out)
}

func (c *Client) patchJSON(ctx context.Context, path string, req, out any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode the request: %w", err)
	}
	return c.call(ctx, c.http, requestTimeout, http.MethodPatch, path, body, http.Header{"Content-Type": {"application/json"}}, out)
}

func taskPath(id string) string { return "/v1/tasks/" + url.PathEscape(id) }
