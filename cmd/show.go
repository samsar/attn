package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
)

// shown is what attn agent show --json prints: the agent's view, its card
// with who wrote each field, what its conversation says since you last
// looked, and its processes, each with an error field when it couldn't be
// read.
type shown struct {
	model.AgentDetail
	Card         model.Card     `json:"card"`
	Facts        *model.Facts   `json:"facts,omitempty"`
	FactsError   string         `json:"facts_error,omitempty"`
	Process      *model.Process `json:"process,omitempty"`
	ProcessError string         `json:"process_error,omitempty"`

	// unread says that attn doesn't read its harness's sessions, where Facts are
	// missing for that; untold, that the daemon couldn't be asked (askUnread).
	unread, untold string
}

// showAgentCmd prints agent id as the board's agent view shows it, in
// words.
func showAgentCmd(ctx context.Context, d deps, id string, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	s, err := readShown(ctx, c, id)
	if err != nil {
		return err
	}
	if asJSON {
		err = printJSON(d.stdout, s)
	} else if err = s.askUnread(ctx, c); err == nil {
		err = printShown(d.stdout, s, d.now())
	}
	if err != nil || (s.ProcessError == "" && s.FactsError == "") {
		return err
	}
	// The rest is printed; the exit code says something is missing.
	return exitCode(exitDegraded)
}

func readShown(ctx context.Context, c *client.Client, id string) (shown, error) {
	detail, err := c.Agent(ctx, id)
	if err != nil {
		return shown{}, err
	}
	card, err := c.Card(ctx, id, nil)
	if err != nil {
		return shown{}, err
	}
	s := shown{AgentDetail: detail, Card: card}
	if detail.Agent.SessionID != "" {
		f, err := c.Facts(ctx, id, time.Time{})
		switch {
		case err == nil:
			s.Facts = &f
		case ctx.Err() != nil:
			return shown{}, err
		default:
			s.FactsError = err.Error()
		}
	}
	if detail.Agent.Activity == model.ActivityEnded {
		return s, nil
	}
	p, err := c.Process(ctx, id)
	switch apiErr, ok := errors.AsType[*client.APIError](err); {
	case err == nil:
		s.Process = &p
	case ok && apiErr.Status == http.StatusNotFound:
		// The agent ended since, so it has no processes.
	case ctx.Err() != nil:
		return shown{}, err
	default:
		// The rest stands without them, as in the board's view.
		s.ProcessError = err.Error()
	}
	return s, nil
}

// askUnread asks the daemon, where Facts are missing, whether attn reads those
// sessions, which printShown says. The rest stands without an answer.
func (s *shown) askUnread(ctx context.Context, c *client.Client) error {
	if s.Facts == nil || !s.Facts.Missing {
		return nil
	}
	st, err := c.Status(ctx)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		s.untold = model.UntoldWords(s.Agent.Harness, err)
	default:
		s.unread = st.UnreadWords(s.Agent.Harness)
	}
	return nil
}

func printShown(w io.Writer, s shown, now time.Time) error {
	a := s.Agent
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\t%s %s\n", a.ID, a.Display.Glyph, stateWords(a))
	fmt.Fprintf(tw, "title\t%s%s\n", titleWords(a), writtenWords(s.Card.Title.Written, now))
	fmt.Fprintf(tw, "detail\t%s\n", a.Detail)
	fmt.Fprintf(tw, "in state\t%s · age %s\n", model.FormatSince(now.Sub(a.Since)), model.FormatSince(now.Sub(a.CreatedAt)))
	if left := a.LeftWords(); left != "" {
		fmt.Fprintf(tw, "left\t%s\n", left)
	}
	printCard(tw, s.Card, now)
	if s.FactsError != "" {
		fmt.Fprintf(tw, "since\tcan't read what its conversation says since you looked: %s\n", s.FactsError)
	}
	if s.Facts != nil {
		printFacts(tw, s, now)
	}
	fmt.Fprintf(tw, "folder\t%s\n", a.Cwd)
	fmt.Fprintf(tw, "terminal\t%s%s\n", terminalWords(a), tabWords(a))
	if a.Hosted() {
		fmt.Fprintf(tw, "attach\t%s (run %s)\n", a.AttachCommand(), a.RunID)
	}
	fmt.Fprintf(tw, "host\t%s\n", s.HostName)
	fmt.Fprintf(tw, "model\t%s · %s\n", orDash(a.Model), contextText(a.Context))
	if sp := a.Spent; sp != nil {
		spent := fmt.Sprintf("%d tokens", sp.Tokens())
		if sp.CostUSD > 0 {
			spent += fmt.Sprintf(" · $%.2f", sp.CostUSD)
		}
		fmt.Fprintf(tw, "spent\t%s\n", spent)
	}
	if a.Version != "" {
		fmt.Fprintf(tw, "%s\t%s\n", cmp.Or(a.Harness, model.HarnessClaude), a.Version)
	}
	if r := a.Restart; r != nil {
		fmt.Fprintf(tw, "restart\t%s\n", r.Words(a.Harness))
	}
	if m := a.Move; m != nil {
		fmt.Fprintf(tw, "move\t%s\n", m.Words(a.Harness))
	}
	fmt.Fprintf(tw, "session\t%s\n", orDash(a.SessionID))
	fmt.Fprintf(tw, "conversation\t%s\n", conversationWords(s.AgentDetail))
	if t := s.Transcript; t != nil {
		fmt.Fprintf(tw, "transcript\t%s\n", t.Words(now.Local()))
	}
	if s.ProcessError != "" {
		fmt.Fprintf(tw, "process\tcan't read its processes: %s\n", s.ProcessError)
	}
	switch p := s.Process; {
	case p == nil:
	case p.Shows == 0 && p.Server == nil:
		printTree(tw, "process", "", "the agent", *p, now)
	default:
		// A run with no process of its own (an OpenCode session): show the TUI
		// that displays it and the server that runs every session.
		if p.PID > 0 {
			printTree(tw, "its TUI", fmt.Sprintf(" · shows %d", p.Shows), "its TUI", *p, now)
		}
		if p.Server != nil {
			printTree(tw, "server", " · shared by every session", "the server", *p.Server, now)
		}
	}
	return tw.Flush()
}

// printTree prints process p and its descendants under label.
func printTree(tw io.Writer, label, more, what string, p model.Process, now time.Time) {
	fmt.Fprintf(tw, "%s\tpid %d · up %s%s\n", label, p.PID, model.FormatSince(now.Sub(p.StartedAt)), more)
	fmt.Fprintf(tw, "processes\t%s\n", p.Breakdown(what))
	if p.Unreadable > 0 {
		fmt.Fprintf(tw, "can't read\t%d, another user's: left out below\n", p.Unreadable)
	}
	fmt.Fprintf(tw, "cpu\t%.0f%% of one core, %s, over the last %s\n", p.CPUPercent, p.Counted(), model.FormatSince(p.ReadAt.Sub(p.CPUSince)))
	fmt.Fprintf(tw, "memory\t%s, %s\n", model.FormatBytes(p.MemoryBytes), p.Counted())
}

func stateWords(a model.Agent) string {
	if a.Because == "" {
		return a.Display.Label
	}
	return a.Display.Label + " · " + strings.ReplaceAll(string(a.Because), "_", " ")
}

// titleWords is a's title, plus its harness's when yours or the chief's
// replaces it.
func titleWords(a model.Agent) string {
	whose := "yours"
	switch {
	case !a.TitleSource.Given():
		return a.Title
	case a.TitleSource == model.TitleFromChief:
		whose = "the chief's"
	}
	return fmt.Sprintf("%s (%s; %s's is “%s”)", a.Title, whose, model.HarnessWordsOf(a.Harness).Word, a.SessionTitle)
}

func terminalWords(a model.Agent) string {
	parts := make([]string, 0, 2)
	if name := a.TerminalName(); name != "" {
		parts = append(parts, name)
	}
	if a.TTY != "" {
		parts = append(parts, a.TTY)
	}
	if len(parts) == 0 {
		return "–"
	}
	return strings.Join(parts, ", ")
}

// tabWords is where a's session sits among its TUI's tabs (· OpenCode tab
// 2 of 3); "" when the TUI has one tab or none shows it.
func tabWords(a model.Agent) string {
	if a.Tab == nil || a.Tab.Of < 2 {
		return ""
	}
	return " · " + model.HarnessWord(a.Harness) + " " + a.Tab.Words()
}

func conversationWords(d model.AgentDetail) string {
	if d.Conversation == 0 {
		return fmt.Sprintf("– (%d seen)", d.Conversations)
	}
	return fmt.Sprintf("%d of %d", d.Conversation, d.Conversations)
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}
