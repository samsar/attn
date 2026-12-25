package cmd

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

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
prompt.local.md beside it, comes after it, and attn never writes it; then
the view of its memory, the notes it keeps across conversations (attn
chief forget forgets them). With memory's errands on (chief: {errands:
[memory]}), attn changes the desk's shift by itself once you have been
away 6 hours (chief: rotate:), handing the conversation into memory and
beginning a new desk on it. The first time, Claude asks whether to trust the
desk's folder: answer in the desk. It needs Claude Code 2.1.304 or
later, and config.yaml's chief: off stops it starting (one running runs
on until you end it, /exit in the desk). attn attach chief opens the one
running.

The desk runs on Claude alone yet. With chief: {harness: codex} the
chief's errands run on Codex, and the desk doesn't start until you take
that out.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return openChief(cmd.Context(), d, fresh)
		},
	}
	cmd.Flags().BoolVar(&fresh, "new", false, "begin a new conversation, once the desk running ends its turn, where the desk resumes its last one otherwise")
	cmd.AddCommand(newForgetCmd(d))
	return cmd
}

func newForgetCmd(d deps) *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "forget you|<folder>|--all",
		Short: "Forget the chief's notes: yours, a project's, or all of them",
		Long: `Forget the chief of staff's notes whole: yours (you), a project's (its
folder), or every note (--all). Their words leave attn.db, its index and
every summary over them, and the scope's log begins again; the desk's
prompt is written again without them, and the desk reloads at its next
safe point. One note at a time is the Memory view's x, or the chief's
own memory_forget, which Claude asks you about each time.

A forget doesn't reach attn's backups of attn.db until they roll off (7
daily copies, 3 before a change), nor Claude's own transcripts of the
desk's conversations, which are yours as any session's are.`,
		Args: func(_ *cobra.Command, args []string) error {
			switch {
			case all && len(args) > 0:
				return errors.New("attn chief forget --all takes no scope: it forgets every note")
			case !all && len(args) != 1:
				return errors.New("attn chief forget takes you, a project's folder, or --all")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			req := model.ForgetRequest{All: all}
			if !all {
				scope, err := forgetScope(args[0])
				if err != nil {
					return err
				}
				req.Scope = scope
			}
			_, c, err := d.connect(cmd.Context())
			if err != nil {
				return err
			}
			f, err := c.Forget(cmd.Context(), req)
			if err != nil {
				return err
			}
			fmt.Fprintf(d.stdout, "attn: forgot %s.\n%s.\n", notesWord(f.Notes), upperFirst(f.Unreached))
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "forget every note, yours and every project's")
	return cmd
}

// forgetScope is the scope attn chief forget names: you, or a project's
// folder, made absolute.
func forgetScope(arg string) (string, error) {
	if arg == "you" {
		return arg, nil
	}
	folder, err := filepath.Abs(arg)
	if err != nil {
		return "", fmt.Errorf("attn chief forget: %w", err)
	}
	return "project:" + folder, nil
}

// notesWord is n notes in words: "1 note", "12 notes", "no notes".
func notesWord(n int) string {
	switch n {
	case 0:
		return "no notes"
	case 1:
		return "1 note"
	}
	return fmt.Sprintf("%d notes", n)
}

// upperFirst is s with its first letter upper case.
func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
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
	if since, ok := ch.ShiftHandingOff(); ok {
		fmt.Fprintln(d.stdout, "attn: changing the chief's shift…")
		if ch, err = awaitShift(ctx, d, c, since); err != nil {
			return err
		}
	}
	ref, err := deskRef(ch)
	if err != nil {
		return err
	}
	return attach(ctx, d, ref, "")
}

// shiftWait is how long a client asking for the desk waits for a shift
// change's handoff to begin the new one: the handoff's own time.
const shiftWait = 120 * time.Second

// shiftPoll is how often a client waiting on a shift change asks again.
const shiftPoll = time.Second

// awaitShift waits, up to shiftWait from since, for the shift change under
// way to begin the new desk, and answers the desk then: the new one, or
// the old one where the handoff ran past it, the shift change going at its
// next safe point.
func awaitShift(ctx context.Context, d deps, c *client.Client, since time.Time) (model.Chief, error) {
	for {
		ch, err := c.Chief(ctx)
		if err != nil {
			return model.Chief{}, err
		}
		if _, still := ch.ShiftHandingOff(); !still || d.now().Sub(since) >= shiftWait {
			return ch, nil
		}
		select {
		case <-ctx.Done():
			return model.Chief{}, ctx.Err()
		case <-time.After(shiftPoll):
		}
	}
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
