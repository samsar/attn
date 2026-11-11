package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// chiefRef is what attn attach takes for the chief of staff's desk.
const chiefRef = "chief"

func newChiefCmd(d deps) *cobra.Command {
	var fresh bool
	cmd := &cobra.Command{
		Use:   "chief",
		Short: "Open the chief of staff's desk in this terminal, starting it first",
		Long: `Open the chief of staff's desk in this terminal, as attn attach opens an
agent attn started, starting it first if none runs: a Claude session attn
hosts in its tmux, in its own home ($ATTN_HOME/chief), that reads attn
through attn mcp and can't act. It can't run a command, fetch a page or
search the web, reads and writes files in its home alone, and loads none
of your instruction files, hooks, plugins, skills, MCP servers, claude.ai
connectors or auto memory. It is on no column of the board: the board's
top right says when it waits on you, and its key (~ by default, and ` + "`" + `
too) shows it in the board's place. ` + tmux.DetachKey + ` gives the terminal back,
the desk running on.

The desk resumes its last conversation; --new begins another, ending the
one running once its turn ends (never cutting one, nor leaving a question
or an approval open), its conversation kept. attn keeps the desk current
by itself: when attn's build, its prompt or the Claude installed changes,
it restarts the desk at its next safe point, resuming the same
conversation in the same tmux session, the chief's view saying so. attn
writes its prompt, prompt.md, in its home at each start; yours,
prompt.local.md beside it, comes after it, and attn never writes it. The first time, Claude asks whether to trust the
desk's folder: answer in the desk. It needs Claude Code 2.1.304 or
later, and config.yaml's chief: off stops it starting (one running runs
on until you end it, /exit in the desk). attn attach chief opens the one
running.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return openChief(cmd.Context(), d, fresh)
		},
	}
	cmd.Flags().BoolVar(&fresh, "new", false, "begin a new conversation, once the desk running ends its turn, where the desk resumes its last one otherwise")
	return cmd
}

// openChief has the daemon start the chief's desk (or return the running
// one), then opens it here as attn attach does.
func openChief(ctx context.Context, d deps, fresh bool) error {
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	if !d.tmux(h).Owns(d.getenv("TMUX")) && !d.isTerminal() {
		return errors.New("attn chief opens the chief in this terminal, and this isn't one: run it in a terminal")
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	ch, err := c.StartChief(ctx, model.ChiefRequest{New: fresh, Env: d.environ()}, client.NewIdempotencyKey())
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		// Only a daemon from another build lacks the route; attn leaves it running.
		return errors.New("this daemon is an attn from before attn chief; attn daemon restart runs this one")
	}
	if err != nil {
		return err
	}
	if ch.NewDeskWaits() {
		fmt.Fprintln(d.stdout, "attn: the chief's desk ends once its turn does; a new one begins then, which attn chief opens")
		return nil
	}
	ref, err := deskRef(ch)
	if err != nil {
		return err
	}
	return attach(ctx, d, ref, "")
}

// deskRef is the ref attn attach opens the desk by: its agent's id once the
// harness lists the run, else the run's id.
func deskRef(ch model.Chief) (string, error) {
	switch {
	case !ch.Running || ch.Run == nil:
		return "", errors.New("the chief isn't running: attn chief starts it")
	case ch.Desk != nil && ch.Desk.RunID == ch.Run.ID && agentIDPattern.MatchString(ch.Desk.ID):
		return ch.Desk.ID, nil
	case runIDPattern.MatchString(ch.Run.ID):
		return ch.Run.ID, nil
	}
	return "", fmt.Errorf("the daemon named the chief's run %q, which isn't a run id", ch.Run.ID)
}

func chiefRunning(ctx context.Context, d deps) (string, error) {
	_, c, err := d.connect(ctx)
	if err != nil {
		return "", err
	}
	ch, err := c.Chief(ctx)
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		return "", errors.New("this daemon is an attn from before attn chief; attn daemon restart runs this one")
	}
	if err != nil {
		return "", err
	}
	return deskRef(ch)
}
