package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const (
	// restartAgent has an endpoint of its own rather than an action's.
	restartAgent = "restart"
	// restartEvery restarts every agent attn hosts on an older Claude.
	restartEvery = "all"
)

type restartOptions struct {
	noSave, cancel, json bool
}

// restartAgentCmd restarts agent id's Claude, or with "all" every hosted
// agent on an older Claude, onto the installed one, saving first unless
// --no-save. --cancel calls a restart off.
func restartAgentCmd(ctx context.Context, d deps, id string, opts restartOptions) error {
	switch {
	case opts.cancel && (opts.noSave || id == restartEvery):
		return usageError{errors.New("--cancel calls off one agent's restart: give its id alone")}
	case id != restartEvery && !agentIDPattern.MatchString(id):
		return usageError{fmt.Errorf("attn agent restart takes an agent's id (a-…), as attn agents prints it, or all, not %q", id)}
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	req := model.RestartRequest{NoSave: opts.noSave}
	var ops []model.Operation
	switch {
	case opts.cancel:
		op, err := c.CancelRestart(ctx, id)
		if err != nil {
			return restartError(id, err)
		}
		if opts.json {
			return printJSON(d.stdout, op)
		}
		fmt.Fprintf(d.stdout, "%s  restart called off  (%s)\n", id, op.ID)
		return nil
	case id == restartEvery:
		rs, err := c.RestartAll(ctx, req, client.NewIdempotencyKey())
		if err != nil {
			return restartError(id, err)
		}
		ops = rs.Operations
	default:
		op, err := c.Restart(ctx, id, req, client.NewIdempotencyKey())
		if err != nil {
			return restartError(id, err)
		}
		ops = []model.Operation{op}
	}
	if opts.json {
		if id == restartEvery {
			return printJSON(d.stdout, model.Restarts{Operations: ops})
		}
		return printJSON(d.stdout, ops[0])
	}
	list, err := c.Agents(ctx)
	if err != nil {
		return err
	}
	printRestarts(d.stdout, ops, list.Agents)
	return nil
}

func printRestarts(w io.Writer, ops []model.Operation, agents []model.Agent) {
	for _, op := range ops {
		title, harness, words := "", "", ""
		for _, a := range agents {
			if a.ID != op.Agent {
				continue
			}
			title, harness = a.Title, a.Harness
			if a.Restart != nil && a.Restart.Operation == op.ID {
				words = "restart " + a.Restart.Words(a.Harness)
			}
		}
		if words == "" {
			words = "restarting on " + model.HarnessWord(harness) + " " + op.Version
		}
		fmt.Fprintf(w, "%s  %s  %s  (%s)\n", op.Agent, words, title, op.ID)
	}
}

// restartError explains a refused restart; an older daemon has no route
// for it.
func restartError(id string, err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		if strings.HasPrefix(apiErr.Problem.Detail, "no route") {
			return errors.New("this daemon is an attn from before attn agent restart; attn daemon restart runs this one")
		}
		return fmt.Errorf("no agent %s: attn agents lists them", id)
	}
	if id == restartEvery {
		return fmt.Errorf("restart: %w", err)
	}
	return fmt.Errorf("restart %s: %w", id, err)
}
