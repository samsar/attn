package cmd

import (
	"cmp"
	"context"
	"encoding/json"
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

// The agent view's tabs in the CLI. Each reads from the daemon as the
// board does, and --json prints what the daemon serves.

const (
	logAgent           = "log"
	conversationsAgent = "conversations"
	eventsAgent        = "events"
	workAgent          = "work"
)

const (
	// followWait is how long each read past the end waits for something new:
	// the daemon's maximum.
	followWait = 5 * time.Second
	// retryAfter is how soon following asks again when the daemon is busy or
	// the conversation has no transcript yet, as the board does.
	retryAfter = 2 * time.Second
)

type logOptions struct {
	session string
	item    string
	limit   int
	follow  bool
	asJSON  bool
}

// logAgentCmd prints the end of one of agent id's conversations (the
// current one by default), or of a piece of background work (o.item), as
// Claude Code shows it. With follow it keeps printing until ctx ends.
func logAgentCmd(ctx context.Context, d deps, id string, o logOptions) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	end := model.TranscriptQuery{Session: o.session, Item: o.item, Limit: o.limit}
	t, err := c.Transcript(ctx, id, end)
	if err != nil {
		return err
	}
	if err := printEnd(ctx, d, c, id, t, o); err != nil {
		return err
	}
	// ctrl-c ends following, like an interrupted command.
	for o.follow {
		q := model.TranscriptQuery{Session: o.session, Item: o.item, After: t.End, Wait: followWait}
		if t.Missing {
			q = end
		}
		next, err := c.Transcript(ctx, id, q)
		switch {
		case busy(err), err == nil && next.Missing && t.Missing:
			if err := d.pause(ctx, retryAfter); err != nil {
				return err
			}
			continue
		case err != nil:
			return err
		case next.Reset && !o.asJSON:
			fmt.Fprintln(d.stdout, "※ "+model.HarnessWordsOf(harnessOf(ctx, c, id)).Cuts+": its end")
		}
		if next.Reset || next.Missing || t.Missing {
			err = printEnd(ctx, d, c, id, next, o)
		} else {
			err = printTranscript(d.stdout, next, o.asJSON)
		}
		if err != nil {
			return err
		}
		t = next
	}
	return nil
}

// printEnd prints t, the end of agent id's conversation, after the line
// saying it is attn's copy, if it is; or why there is none.
func printEnd(ctx context.Context, d deps, c *client.Client, id string, t model.Transcript, o logOptions) error {
	if o.asJSON || t.Item != "" {
		return printTranscript(d.stdout, t, o.asJSON)
	}
	line := t.CopyWords(d.now().Local(), "")
	if t.Missing {
		var err error
		if line, err = whyMissing(ctx, c, id, o.session, model.NoCopyNow); err != nil {
			return err
		}
	}
	if line != "" {
		if _, err := fmt.Fprintln(d.stdout, "※ "+line); err != nil {
			return err
		}
	}
	if t.Missing {
		return nil
	}
	return printTranscript(d.stdout, t, false)
}

// whyMissing says why agent id's conversation session, its current one when
// empty, has no transcript, as the board does; copied says what attn's copy
// has (model.AgentTranscript.AbsentWords). Where neither tells, it says so if the
// daemon can't be asked whether it reads that harness's sessions.
func whyMissing(ctx context.Context, c *client.Client, id, session, copied string) (string, error) {
	d, err := c.Agent(ctx, id)
	if err != nil {
		return "", err
	}
	st, unasked := c.Status(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	h := model.HarnessWordsOf(d.Agent.Harness)
	why := h.NoTranscript()
	switch unread := st.UnreadWords(d.Agent.Harness); {
	case unread != "":
		return unread, nil
	case session != "" && session != d.Agent.SessionID:
		why = h.NoEarlierTranscript()
	case d.Transcript != nil && d.Transcript.AbsentWords(copied) != "":
		return d.Transcript.AbsentWords(copied), nil
	}
	if unasked != nil {
		why += "; " + model.UntoldWords(d.Agent.Harness, unasked)
	}
	return why, nil
}

// busy reports whether the daemon answered 503: too many reads are
// already waiting, so ask again later.
func busy(err error) bool {
	apiErr, ok := errors.AsType[*client.APIError](err)
	return ok && apiErr.Status == http.StatusServiceUnavailable
}

// printTranscript prints a window of a transcript, as JSON lines or as
// Claude Code shows it, each tool call with its result.
func printTranscript(w io.Writer, t model.Transcript, asJSON bool) error {
	if asJSON {
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(b))
		return err
	}
	if t.Missing {
		_, err := fmt.Fprintln(w, "※ nothing of it to show: no transcript or output attn can find (attn agent work lists what can be read)")
		return err
	}
	for _, r := range append(t.Updates, t.Records...) {
		if _, err := fmt.Fprintln(w, recordText(r)); err != nil {
			return err
		}
	}
	return nil
}

// recordText renders a record as Claude Code does: your prompt after >,
// Claude's words and tool calls after ⏺, a call's result under ⎿.
func recordText(r model.Record) string {
	indent := func(lead, text string) string {
		return lead + strings.ReplaceAll(text, "\n", "\n"+strings.Repeat(" ", len([]rune(lead))))
	}
	switch r.Kind {
	case model.RecordPrompt:
		return indent("> ", r.Text)
	case model.RecordText:
		return indent("⏺ ", r.Text)
	case model.RecordTool:
		call := "⏺ " + r.Tool.Name
		if r.Tool.Input != "" {
			call += "(" + r.Tool.Input + ")"
		}
		return call + "\n" + indent("  ⎿  ", resultText(r.Tool.Result))
	case model.RecordOutput:
		return r.Text
	case model.RecordNotice:
	}
	switch r.Notice {
	case model.NoticeOutput, model.NoticeInterrupted:
		return indent("  ⎿  ", r.Text)
	case model.NoticeError:
		return indent("⏺ ", r.Text)
	case model.NoticeCompacted, model.NoticeTask:
		return indent("✻ ", r.Text)
	case model.NoticeInfo:
	}
	return indent("※ ", r.Text)
}

// resultText folds a tool's result to its first line and a count of the
// rest; "running" while it has none.
func resultText(r *model.ToolResult) string {
	switch {
	case r == nil:
		return "running…"
	case r.Lines > 1 && len(r.Head) > 0:
		return fmt.Sprintf("%s\n… +%d lines", r.Head[0], r.Lines-1)
	}
	return r.Summary()
}

func conversationsAgentCmd(ctx context.Context, d deps, id string, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	cs, err := c.Conversations(ctx, id)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, cs)
	}
	tw := tabwriter.NewWriter(d.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tSTARTED\tENDED\tHOW IT ENDED\tSESSION")
	for _, cv := range cs.Conversations {
		ended := "–"
		if !cv.EndedAt.IsZero() {
			ended = cv.EndedAt.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", cv.Number, cv.StartedAt.Local().Format(time.DateTime), ended, cv.End.Words(), cv.SessionID)
	}
	return tw.Flush()
}

// workAgentCmd prints the background work of agent id's current
// conversation, newest first, each workflow's agents under it.
func workAgentCmd(ctx context.Context, d deps, id string, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	w, err := c.Work(ctx, id)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, w)
	}
	if w.Missing {
		why, err := whyMissing(ctx, c, id, "", "attn agent log reads attn's copy, without its background work")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(d.stdout, "※ "+why)
		return err
	}
	if len(w.Items) == 0 {
		_, err := fmt.Fprintln(d.stdout, "no background work in its current conversation")
		return err
	}
	now := d.now()
	tw := tabwriter.NewWriter(d.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tKIND\tTYPE\tSTARTED\tRAN\tWHAT\tID")
	for _, it := range w.Items {
		kind := it.Kind.Words()
		if it.Parent != "" {
			kind = "  " + kind
		}
		started := "–"
		if !it.StartedAt.IsZero() {
			started = it.StartedAt.Local().Format(time.DateTime)
		}
		what := it.Label
		if it.Detail != "" {
			what += " · " + it.Detail
		}
		status := it.Status.Display()
		fmt.Fprintf(tw, "%s %s\t%s\t%s\t%s\t%s\t%s\t%s\n", status.Glyph, status.Label, kind, cmp.Or(it.Type, "–"), started, it.RanWords(now), what, it.ID)
	}
	if w.Partial {
		fmt.Fprintln(tw, "…\twork started before the last 4 MiB of its transcript isn't listed")
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if running := w.Running.Words(); running != "" {
		_, err = fmt.Fprintln(d.stdout, "running: "+running)
	}
	return err
}

func eventsAgentCmd(ctx context.Context, d deps, id string, limit int, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	page, err := c.Events(ctx, id, 0, limit)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, page)
	}
	tw := tabwriter.NewWriter(d.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SEQ\tAT\tSOURCE\tTYPE\tWHAT")
	for _, e := range page.Events {
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\n", e.Seq, e.At.Local().Format(time.DateTime), e.Source, e.Type, e.Summary)
	}
	if page.More {
		fmt.Fprintf(tw, "…\tolder events are left: --limit shows more\n")
	}
	return tw.Flush()
}
