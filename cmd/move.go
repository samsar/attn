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

// moveAgent has an endpoint of its own rather than an action's.
const moveAgent = "move"

// moveAgentCmd moves agent id, a session you started, into attn's tmux, or
// with cancel calls the move off. It first says what the move leaves
// behind (environment variables your login shell lacks or sets otherwise),
// then waits for the agent's safe point.
func moveAgentCmd(ctx context.Context, d deps, id string, cancel, asJSON bool) error {
	if !agentIDPattern.MatchString(id) {
		return usageError{fmt.Errorf("attn agent move takes an agent's id (a-…), as attn agents prints it, not %q", id)}
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	if cancel {
		op, err := c.CancelMove(ctx, id)
		if err != nil {
			return moveError(id, err)
		}
		if asJSON {
			return printJSON(d.stdout, op)
		}
		fmt.Fprintf(d.stdout, "%s  move called off  (%s)\n", id, op.ID)
		return nil
	}
	preview, err := c.MovePreview(ctx, id)
	if err != nil {
		return moveError(id, err)
	}
	op, err := c.Move(ctx, id, client.NewIdempotencyKey())
	if err != nil {
		return moveError(id, err)
	}
	if asJSON {
		return printJSON(d.stdout, op)
	}
	detail, err := c.Agent(ctx, id)
	if err != nil {
		return err
	}
	printMove(d.stdout, op, detail.Agent, preview)
	return nil
}

// printMove says where the move is, what becomes of the agent's tab and
// what the move leaves behind. The tab gets its shell back, below the
// command that resumes the conversation where the harness prints one as it
// ends (Claude's claude --resume); running that would start a second process
// on the conversation attn now hosts. A harness that leaves its terminal's modes
// on, ended so, has you reset it. A move that ends nothing leaves the tab as it is.
func printMove(w io.Writer, op model.Operation, a model.Agent, preview model.MovePreview) {
	words := "move into attn"
	if m := a.Move; m != nil && m.Operation == op.ID {
		words = "move " + m.Words(a.Harness)
	}
	fmt.Fprintf(w, "%s  %s  %s  (%s)\n", op.Agent, words, a.Title, op.ID)
	h, hint := model.HarnessWordsOf(a.Harness), ""
	if h.PrintsResume {
		hint = ", not the resume command " + h.Word + " prints there"
	}
	if h.Facts.MovesBeside {
		fmt.Fprintf(w, "nothing ends: its tab goes on showing it; to open the one in attn's tmux: attn attach %s\n", op.Agent)
	} else {
		fmt.Fprintf(w, "its tab gets its shell back as its %s ends; to open it there then: attn attach %s%s\n", h.Word, op.Agent, hint)
	}
	if h.LeavesModes {
		fmt.Fprintf(w, "%s leaves that terminal's modes on as it ends so: run reset there first\n", h.Word)
	}
	if preview.Replaces != nil {
		fmt.Fprintf(w, "it %s\n", model.RestartsServer(a.Harness))
	}
	switch {
	case preview.Unknown:
		fmt.Fprintf(w, "left behind: unknown (attn can't read the environment its %s began with; it resumes in your login shell's)\n", h.Word)
	case len(preview.Variables) > 0:
		fmt.Fprintf(w, "left behind: %s (your login shell's environment lacks or sets them otherwise)\n", strings.Join(preview.Variables, ", "))
	}
}

// moveError explains a refused move; an older daemon has no route for
// it.
func moveError(id string, err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		if strings.HasPrefix(apiErr.Problem.Detail, "no route") {
			return errors.New("this daemon is an attn from before attn agent move; attn daemon restart runs this one")
		}
		return fmt.Errorf("no agent %s: attn agents lists them", id)
	}
	return fmt.Errorf("move %s: %w", id, err)
}
