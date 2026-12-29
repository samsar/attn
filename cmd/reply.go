package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

const (
	// replyFollow is how long attn reply goes on following a reply past when
	// the daemon stops waiting for it to be taken.
	replyFollow = 30 * time.Second
	// operationWait is the longest the daemon waits in one read.
	operationWait = 20 * time.Second
	// lastLook is how long the daemon has to say how a reply stands as attn reply
	// stops following it.
	lastLook = time.Second
)

type replyOptions struct {
	json, command bool
	turn          string
}

func newReplyCmd(d deps) *cobra.Command {
	var opts replyOptions
	cmd := &cobra.Command{
		Use:   "reply <id> <text|->",
		Short: "Send a reply to an agent attn hosts, and wait for it to be taken",
		Long: `Type text at the prompt of agent <id>, one attn started (attn new), as you
would there, then wait for Claude to say it took it, which attn's hooks
report. - reads the text from stdin, 8 KiB at most; line breaks and tabs
are kept. Only while the agent waits at its prompt with no dialog open, no
terminal shows it (attn attach), and attn's hooks are installed. It is
bound to the turn the agent is on as you run this, or --turn's (from attn
agent show --json), and refused once the agent has moved on. Text that
begins with ! or /, which Claude runs as a shell command or a slash
command, needs --command; Claude doesn't say when it takes a command.

To a Codex or an OpenCode agent, attn puts the text on the queue the harness
keeps for the session rather than type it, whether or not a terminal shows
the agent. OpenCode takes it at once, and Codex looks there every 10 s; what
isn't taken in 30 s, attn takes back. A queue takes words, not commands, and
Codex takes nothing from it after a turn you interrupted, until you prompt it
in its session. For an agent on a host, the attn there does this, also while
the host is out of reach, and says how it ended once the host answers.

attn never sends a reply twice. It exits 0 once the reply was taken, and 1
otherwise, saying why, or that it still waits, which attn agent events <id>
follows.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.ExactArgs(2)(cmd, args); err != nil {
				return err
			}
			if !agentIDPattern.MatchString(args[0]) {
				return fmt.Errorf("attn reply takes an agent's id (a-…), as attn agents prints it, not %q", args[0])
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return reply(cmd.Context(), d, args[0], args[1], opts)
		},
	}
	cmd.Flags().BoolVar(&opts.json, "json", false, "print the reply's operation, once it has ended, as the API serves it")
	cmd.Flags().BoolVar(&opts.command, "command", false, "send text that begins with ! or / as the command Claude takes it for")
	cmd.Flags().StringVar(&opts.turn, "turn", "", "the turn the reply answers, the agent's turn from attn agent show --json; the one it is on by default")
	return cmd
}

// reply sends text (stdin's for "-") to agent id, then follows it until its
// harness takes it or it ends otherwise.
func reply(ctx context.Context, d deps, id, text string, opts replyOptions) error {
	if text == "-" {
		var err error
		if text, err = readReply(d.stdin); err != nil {
			return err
		}
	}
	text = model.NormalizeReply(text)
	if err := d.checkReply(ctx, id, text, opts.command); err != nil {
		return fmt.Errorf("reply to %s: %w", id, err)
	}
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	harness, known := "", false
	if opts.turn == "" {
		detail, err := c.Agent(ctx, id)
		if err != nil {
			return replyError(id, err)
		}
		opts.turn, harness, known = detail.Agent.Turn, detail.Agent.Harness, true
	}
	op, err := c.Reply(ctx, id, model.ReplyRequest{Text: text, Turn: opts.turn, Command: opts.command}, client.NewIdempotencyKey())
	if err != nil {
		return replyError(id, err)
	}
	if !known && !opts.json {
		harness = harnessOf(ctx, c, id)
	}
	h := model.HarnessWordsOf(harness)
	if op.State == model.OperationSent && !opts.json {
		sent := "typed it at the prompt of " + id
		if h.Facts.Queues {
			sent = "put it on " + h.Word + "'s queue for " + id
		}
		fmt.Fprintf(d.stderr, "attn: %s; waiting for %s to take it\n", sent, h.Word)
	}
	if op, err = followReply(ctx, c, op, max(0, time.Until(op.Deadline))+replyFollow); err != nil {
		return fmt.Errorf("reply to %s, sent (%s): %w", id, op.ID, err)
	}
	if opts.json {
		if err := printJSON(d.stdout, op); err != nil {
			return err
		}
	} else {
		printReply(d.stdout, op, h)
	}
	if op.State != model.OperationDelivered {
		return exitCode(exitFailure)
	}
	return nil
}

// checkReply refuses text no reply holds, and a command without --command,
// before a daemon is started for it. A refusal that names agent id's harness
// asks for it where a daemon runs, and is in Claude's words where none does or
// it doesn't answer in time.
func (d deps) checkReply(ctx context.Context, id, text string, command bool) error {
	if err := model.CheckReplyText(text); err != nil {
		return err
	}
	if model.CheckReply(text, "") == nil && (command || !model.IsCommand(text)) {
		return nil
	}
	harness := ""
	if h, err := home.Resolve(); err == nil {
		if c, up := d.daemonUp(ctx, h); up {
			harness = harnessOf(ctx, c, id)
		}
	}
	if err := model.CheckReply(text, harness); err != nil {
		return err
	}
	return model.CheckCommand(text, harness, "; --command sends it as one")
}

// readReply reads at most MaxReplyBytes from r.
func readReply(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, model.MaxReplyBytes+1))
	switch {
	case err != nil:
		return "", fmt.Errorf("read the reply from stdin: %w", err)
	case len(b) > model.MaxReplyBytes:
		return "", fmt.Errorf("the reply on stdin is past the %d bytes a reply takes", model.MaxReplyBytes)
	}
	return string(b), nil
}

// followReply polls op until it ends or within runs out, returning how it
// stands then: what it waits for may be another than at the last read, which
// waited for its end alone.
func followReply(ctx context.Context, c *client.Client, op model.Operation, within time.Duration) (model.Operation, error) {
	follow, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	for !op.State.Final() {
		next, err := c.Operation(follow, op.ID, operationWait)
		switch {
		case err != nil && follow.Err() != nil && ctx.Err() == nil:
			return standsAs(ctx, c, op), nil
		case err != nil:
			return op, err
		}
		op = next
	}
	return op, nil
}

// standsAs is op as the daemon has it now, or as it was where it doesn't say in
// time.
func standsAs(ctx context.Context, c *client.Client, op model.Operation) model.Operation {
	ctx, cancel := context.WithTimeout(ctx, lastLook)
	defer cancel()
	if now, err := c.Operation(ctx, op.ID, 0); err == nil {
		return now
	}
	return op
}

// replyError explains a refused reply. A 404 with no route comes only from
// a daemon of another build, which attn leaves running.
func replyError(id string, err error) error {
	if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.Status == http.StatusNotFound {
		if strings.HasPrefix(apiErr.Problem.Detail, "no route") {
			return errors.New("this daemon is an attn from before attn reply; attn daemon restart runs this one")
		}
		return fmt.Errorf("no agent %s: attn agents lists them", id)
	}
	return fmt.Errorf("reply to %s: %w", id, err)
}

// printReply says how op, a reply to an agent of harness h, went.
func printReply(w io.Writer, op model.Operation, h model.HarnessWords) {
	word, failed := h.Word, "not typed"
	if h.Facts.Queues {
		failed = "not delivered"
	}
	switch op.State {
	case model.OperationDelivered:
		fmt.Fprintf(w, "%s  ✓ delivered  %s took the reply (%s)\n", op.Agent, word, op.ID)
	case model.OperationFailed:
		fmt.Fprintf(w, "%s  ✖ %s  %s (%s)\n", op.Agent, failed, notTyped(op), op.ID)
	case model.OperationUnconfirmed:
		fmt.Fprintf(w, "%s  ✖ not confirmed  %s (%s)\n", op.Agent, op.Detail, op.ID)
	case model.OperationTyping, model.OperationSent:
		waits := " for " + word
		if op.Detail != "" { // what it waits for, where that isn't the harness
			waits = "  " + op.Detail
		}
		fmt.Fprintf(w, "%s  … still waiting%s (%s): attn agent events %s says how it ends\n", op.Agent, waits, op.ID, op.Agent)
	case model.OperationStarting, model.OperationStarted, model.OperationSkipped, model.OperationWaiting, model.OperationSaving,
		model.OperationEnding:
		// Resume, restart and move states: a reply never has them.
	}
}

// notTyped says why a reply wasn't typed. For an agent open in a terminal,
// it says what to do instead, since you may be typing there.
func notTyped(op model.Operation) string {
	if op.OpenInTerminal() {
		return op.Detail + ": reply there, or detach it (" + tmux.DetachKey + ") and try again"
	}
	return op.Detail
}
