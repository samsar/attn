package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
)

// agent_text reads a conversation's records from its end, a page at a time,
// and keeps the newest that fit a character budget, as internal/agenttext
// cuts them: the user's prompts, the agent's replies, and a line per tool
// call, marked where it failed.
const (
	// defaultBudget and maxBudget bound an answer's characters of text.
	defaultBudget = 24_000
	maxBudget     = 100_000
	// textTimeout bounds one answer's reads within OpenCode's default 5s per
	// tool call: a slow daemon ends the answer early, with what it read and
	// where to go on, rather than the client giving up.
	textTimeout = 4 * time.Second
)

type textIn struct {
	ID     string `json:"id" jsonschema:"the agent's id (a-…)"`
	Budget int    `json:"budget,omitempty" jsonschema:"the most characters of text the answer's records hold: 24000 unless given, 100000 at most"`
	Before string `json:"before,omitempty" jsonschema:"the before an earlier answer gave, to read further back from where it stopped"`
}

// constrain bounds the budget in the tool's input schema.
func (textIn) constrain(s *jsonschema.Schema) {
	s.Properties["budget"].Minimum = new(1.0)
	s.Properties["budget"].Maximum = new(float64(maxBudget))
}

type textOut struct {
	Agent   string       `json:"agent"`
	Session string       `json:"session_id,omitempty" jsonschema:"the conversation read"`
	Records []textRecord `json:"records" jsonschema:"the newest last"`
	Before  string       `json:"before,omitempty" jsonschema:"more of the conversation is left before the first record: pass this as before to read it"`
	Missing bool         `json:"missing,omitempty" jsonschema:"the conversation has no transcript attn can find"`
}

type textRecord struct {
	Kind string    `json:"kind" jsonschema:"prompt (the user's), reply (the agent's) or tool (a tool call: its name, then its input's first line, then · failed where it failed)"`
	At   time.Time `json:"at,omitzero"`
	Text string    `json:"text"`
	Cut  bool      `json:"cut,omitempty" jsonschema:"the text was cut short: at its end in the transcript, or at its start to fit the budget"`
}

func (t tools) agentText(ctx context.Context, in textIn) (string, textOut, error) {
	budget := in.Budget
	if budget <= 0 {
		budget = defaultBudget
	}
	var from agenttext.Cursor
	if in.Before != "" {
		var err error
		if from, err = agenttext.ParseCursor(in.Before); err != nil {
			return "", textOut{}, err
		}
	}
	fetch := func(ctx context.Context, session, before string) (model.Transcript, error) {
		tr, err := t.r.Transcript(ctx, in.ID, model.TranscriptQuery{Session: session, Before: before, Limit: agenttext.PageRecords})
		if t.scrub != nil {
			scrubRecords(tr.Records, t.scrub)
		}
		return tr, err
	}
	ctx, cancel := context.WithTimeout(ctx, textTimeout)
	defer cancel()
	read, err := agenttext.Read(ctx, fetch, from, min(budget, maxBudget))
	if err != nil {
		return "", textOut{}, err
	}
	out := textOutOf(read)
	out.Agent = in.ID
	if out.Missing {
		return t.noTranscript(ctx, in.ID, out.Session, model.NoCopyNow), out, nil
	}
	return textText(out), out, nil
}

// noTranscript says of agent id's conversation session that it has no transcript, or
// that attn doesn't read its harness's, or that it can't tell which: a slow daemon can
// use up the tool's time before it is asked. Where Claude deleted it, it says that
// alone; copied says what attn's copy has (model.AgentTranscript.AbsentWords).
func (t tools) noTranscript(ctx context.Context, id, session, copied string) string {
	none := id + "'s conversation has no transcript attn can find"
	d, err := t.r.Agent(ctx, id)
	if err != nil {
		return none + "; attn can't tell whether it reads its harness's sessions: " + toolError(err).Error() + ".\n"
	}
	if d.Transcript != nil && session == d.Agent.SessionID {
		if why := d.Transcript.AbsentWords(copied); why != "" {
			return id + ": " + why + ".\n"
		}
	}
	st, err := t.r.Status(ctx)
	if err != nil {
		return none + "; " + model.UntoldWords(d.Agent.Harness, toolError(err)) + ".\n"
	}
	if unread := st.UnreadWords(d.Agent.Harness); unread != "" {
		return unread + ", so it can't tell what " + id + "'s conversation says.\n"
	}
	return none + ".\n"
}

// textOutOf is read as agent_text returns it.
func textOutOf(read agenttext.Text) textOut {
	out := textOut{Session: read.Session, Records: make([]textRecord, 0, len(read.Records)), Before: read.Before, Missing: read.Missing}
	for _, r := range read.Records {
		out.Records = append(out.Records, textRecord{Kind: r.Kind, At: r.At, Text: r.Text, Cut: r.Cut})
	}
	return out
}

// textText is the records, each starting its line with its kind and with
// further lines indented, so no text in a record can pass for another.
func textText(t textOut) string {
	var s strings.Builder
	if t.Before != "" {
		fmt.Fprintf(&s, "%s, conversation %s: %d records, the newest last; more before them: before=%s\n", t.Agent, t.Session, len(t.Records), t.Before)
	} else {
		fmt.Fprintf(&s, "%s, conversation %s: %d records from its start, the newest last\n", t.Agent, t.Session, len(t.Records))
	}
	for _, r := range t.Records {
		var label string
		switch r.Kind {
		case "prompt":
			label = "[user]"
		case "reply":
			label = "[agent]"
		case "tool":
			label = "[tool]"
		}
		s.WriteString(label)
		s.WriteByte(' ')
		s.WriteString(strings.ReplaceAll(r.Text, "\n", "\n  "))
		s.WriteByte('\n')
	}
	return s.String()
}
