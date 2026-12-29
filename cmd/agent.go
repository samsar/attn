package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

const (
	showAgent = "show"
	// parkUntil is not an action: a wait on a time does its job. It is refused
	// before --until is parsed (which may fail, e.g. 18:00) so the refusal can
	// name the command to run instead.
	parkUntil = "park_until"
)

func newAgentCmd(d deps) *cobra.Command {
	var (
		until, on, note  string
		card             cardFlags
		end, keepRunning bool
		asJSON           bool
		log              logOptions
		restart          restartOptions
	)
	cmd := &cobra.Command{
		Use:   "agent <action> <id>",
		Short: "Show an agent, set its status, or edit its card",
		Long: `Show the agent with the id attn agents prints, or take an action on it:

  show <id>                          what its view on the board shows
  log <id> [--follow] [--session S]  its conversation, as Claude Code
                                     shows it: the current one, or S
  log <id> --item I [--follow]       a piece of its background work: a
                                     subagent's or workflow agent's
                                     transcript, a command's output, a
                                     job's conversation
  work <id>                          its current conversation's background
                                     work: subagents, workflows, shell
                                     commands, monitors and jobs
  conversations <id>                 every conversation it has had
  events <id> [--limit N]            its newest events in attn's log
  park <id>                          park it ("not now")
  wait <id> --on ci|review|agent|quota
  wait <id> --on time --until T      waiting on a time, back at it
  wait <id> --on other --note TEXT   waiting on something else
  resume <id>                        back to active, while its process
                                     lives; once it has ended, resumes
                                     its conversation in attn's tmux
                                     (claude --resume, opencode
                                     --session, codex resume, agy
                                     --conversation), starts it again
                                     there if its conversation never began,
                                     or, where attn can't, says how to pick
                                     it up
  done <id>, drop <id>               it leaves the board; for one attn
                                     started (attn new), attn ends its
                                     Claude, OpenCode, Codex or agy,
                                     which resume picks up later: at once
                                     while it waits at its prompt; while it
                                     works, only with --end (which stops
                                     an OpenCode turn first), or
                                     --keep-running to leave it running;
                                     the same again on one archived with
                                     it left running (--keep-running
                                     changes nothing then)
  restart <id> [--no-save]           for one attn started, end its Claude
                                     and resume its conversation in the
                                     same run on the Claude installed, once
                                     its turn is done and nothing runs
                                     behind it or asks you anything; it
                                     first asks it to save what it would
                                     keep, unless --no-save
  restart all [--no-save]            the same for every agent attn started
                                     that runs an older Claude
  restart <id> --cancel              call its restart off, until attn ends
                                     its Claude
  move <id>                          for one you started in a terminal of
                                     yours, end its Claude there and resume
                                     its conversation in attn's tmux, with
                                     its arguments, as the same agent, once
                                     its turn is done and nothing runs
                                     behind it or asks you anything; its
                                     tab gets its shell back. An OpenCode
                                     session opens in attn's tmux at once,
                                     and nothing of yours ends
  move <id> --cancel                 call its move off, until attn ends its
                                     Claude
  seen <id>, unread <id>             mark it read or unread
  edit <id> [--title T] [--goal G] [--done-when D] [--stands S]
       [--next-step N] [--needs W] [--decision D]... [--link L]...
                                     write its card, as you, at the
                                     version it reads it at: only what
                                     you name changes, an empty value
                                     clears it, and a list given
                                     replaces the card's

T is a duration from now (90m, 2h) or an RFC 3339 time. --note adds your
words to any wait. A title you give replaces Claude's on the board, until
you clear it. A link is "URL" or "URL its label". show reads its
processes' use, which takes a second, its card with who wrote each
field, and what its conversation says since you last looked. The daemon
lists every action, with its params, at GET /v1/actions.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			switch args[0] {
			case showAgent:
				return showAgentCmd(cmd.Context(), d, args[1], asJSON)
			case logAgent:
				log.asJSON = asJSON
				return logAgentCmd(cmd.Context(), d, args[1], log)
			case conversationsAgent:
				return conversationsAgentCmd(cmd.Context(), d, args[1], asJSON)
			case eventsAgent:
				return eventsAgentCmd(cmd.Context(), d, args[1], log.limit, asJSON)
			case workAgent:
				return workAgentCmd(cmd.Context(), d, args[1], asJSON)
			case parkUntil:
				return usageError{parkUntilGone(args[1])}
			case restartAgent:
				restart.json = asJSON
				return restartAgentCmd(cmd.Context(), d, args[1], restart)
			case moveAgent:
				if restart.noSave {
					return usageError{errors.New("--no-save is restart's: a move saves nothing first")}
				}
				return moveAgentCmd(cmd.Context(), d, args[1], restart.cancel, asJSON)
			case editAgent:
				p, err := card.patch(cmd)
				if err != nil {
					return usageError{err}
				}
				return editAgentCmd(cmd.Context(), d, args[1], p, asJSON)
			}
			if flag := cardFlagsGiven(cmd); flag != "" {
				return usageError{fmt.Errorf("--%s goes with edit, not %s", flag, args[0])}
			}
			process, err := processFlag(args[0], end, keepRunning)
			if err != nil {
				return usageError{err}
			}
			req := model.ActionRequest{On: model.WaitingOn(on), Note: note, Process: process}
			if until != "" {
				t, err := parseUntil(until, d.now())
				if err != nil {
					return usageError{err}
				}
				req.Until = t
			}
			ctx := cmd.Context()
			_, c, err := d.connect(ctx)
			if err != nil {
				return err
			}
			res, err := c.Act(ctx, args[1], args[0], req, client.NewIdempotencyKey())
			if err != nil {
				return actError(ctx, c, args[1], err)
			}
			if asJSON {
				return printJSON(d.stdout, res)
			}
			printResult(d.stdout, res)
			return nil
		},
	}
	cmd.Flags().StringVar(&until, "until", "", "when it ends by itself: a duration (2h) or an RFC 3339 time")
	cmd.Flags().StringVar(&on, "on", "", "what it waits on: ci, review, agent, quota, time or other")
	cmd.Flags().StringVar(&note, "note", "", "your words for what it waits on")
	card.add(cmd)
	cmd.Flags().BoolVar(&end, "end", false, "done, drop: end the Claude of an agent attn started, also while it works")
	cmd.Flags().BoolVar(&keepRunning, "keep-running", false, "done, drop: leave the Claude of an agent attn started running")
	cmd.Flags().BoolVar(&restart.noSave, "no-save", false, "restart: without asking it to save what it would keep first")
	cmd.Flags().BoolVar(&restart.cancel, "cancel", false, "restart, move: call its restart, or its move, off")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().StringVar(&log.session, "session", "", "log: the conversation (a session id from attn agent conversations); its current one by default")
	cmd.Flags().IntVar(&log.limit, "limit", 0, "log, events: how many records or events to print (1 to 500; 100 by default)")
	cmd.Flags().BoolVar(&log.follow, "follow", false, "log: go on printing what is written, until ctrl-c")
	cmd.Flags().StringVar(&log.item, "item", "", "log: a piece of its background work, by the id attn agent work prints")
	return cmd
}

// parkUntilGone refuses park_until and names the command that does its
// job; <id> stands in when id isn't an agent's id.
func parkUntilGone(id string) error {
	if !agentIDPattern.MatchString(id) {
		id = "<id>"
	}
	return fmt.Errorf("park_until is gone: attn agent wait %s --on time --until T waits on a time, the agent back at it", id)
}

// processFlag maps --end and --keep-running (at most one) to what done or
// drop does with the Claude of an agent attn started.
func processFlag(action string, end, keepRunning bool) (model.ProcessChoice, error) {
	switch {
	case !end && !keepRunning:
		return "", nil
	case end && keepRunning:
		return "", errors.New("--end and --keep-running ask opposite things: give one")
	case action != model.ActionDone && action != model.ActionDrop:
		return "", fmt.Errorf("--end and --keep-running go with done and drop, not %s", action)
	case end:
		return model.ProcessEnd, nil
	}
	return model.ProcessKeep, nil
}

// actError adds the --end and --keep-running hint when daemon c refuses done
// or drop on hosted agent id, whose harness is working.
func actError(ctx context.Context, c *client.Client, id string, err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Problem.Type == model.ProblemWorking {
		return fmt.Errorf("%s: --end ends its %s anyway, and --keep-running leaves it running", apiErr.Problem.Detail,
			model.HarnessWordsOf(harnessOf(ctx, c, id)).Word)
	}
	return err
}

// wordsWait bounds an ask of an agent's harness made only to say something in
// its words: less than other reads get, but well past the 2 s the daemon may
// wait for a fresh poll before it answers.
const wordsWait = 5 * time.Second

// harnessOf is agent id's harness, as daemon c says; "", which attn's words
// take for Claude's, when it can't within wordsWait.
func harnessOf(ctx context.Context, c *client.Client, id string) string {
	ctx, cancel := context.WithTimeout(ctx, wordsWait)
	defer cancel()
	detail, err := c.Agent(ctx, id)
	if err != nil {
		return ""
	}
	return detail.Agent.Harness
}

// parseUntil reads --until: a duration from now, or an RFC 3339 time.
func parseUntil(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--until takes a duration from now, like 2h, or an RFC 3339 time, not %q", s)
}

// printResult prints one line: the agent, its state, title and the event
// that records the change. For a resume or a done/drop it also names the
// run involved.
func printResult(w io.Writer, res model.ActionResult) {
	a := res.Agent
	what := fmt.Sprintf("change %d", res.Change)
	switch op := res.Operation; {
	case op != nil && op.Fresh && op.State == model.OperationStarting:
		what = "starting again in attn's tmux as " + op.Run + ": it had no conversation yet"
	case op != nil && op.Fresh:
		what = "started again in attn's tmux as " + op.Run + ": it had no conversation yet"
	case op != nil && op.State == model.OperationStarting:
		what = "resuming in attn's tmux as " + op.Run
	case op != nil:
		what = "resumed in attn's tmux as " + op.Run
	case res.Change == 0:
		what = "unchanged"
	}
	if res.Ending != "" {
		what += "; attn is ending its " + model.HarnessWord(a.Harness) + ", " + res.Ending
	}
	fmt.Fprintf(w, "%s  %s %s  %s  %s  (%s)\n", a.ID, a.Display.Glyph, a.State, a.Detail, a.Title, what)
}
