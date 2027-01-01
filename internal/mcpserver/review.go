package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
)

// sessions_review: what the person typed in all their sessions, for the chief to learn
// from (the daemon's internal/api/review.go).

// reviewDays is how many days it has unless asked for others.
const reviewDays = 7

type reviewIn struct {
	Days   int    `json:"days,omitempty" jsonschema:"how many days back: 7 unless given, 30 at most"`
	Folder string `json:"folder,omitempty" jsonschema:"one folder's sessions alone, where the person asks about one"`
}

func (reviewIn) constrain(s *jsonschema.Schema) {
	s.Properties["days"].Minimum, s.Properties["days"].Maximum = new(1.0), new(30.0)
}

type reviewOut struct {
	Since         time.Time     `json:"since"`
	Prompts       int           `json:"prompts"`
	Older         int           `json:"older,omitempty" jsonschema:"how many of them are left out, the oldest"`
	Conversations []reviewedOut `json:"conversations"`
	Repeats       []repeatedOut `json:"repeats" jsonschema:"what they typed in 3 conversations or more over the last 90 days, near enough the same each time"`
	Note          string        `json:"note,omitempty" jsonschema:"what may be missing, and why"`
}

type reviewedOut struct {
	Folder  string   `json:"folder,omitempty"`
	Title   string   `json:"title,omitempty"`
	Harness string   `json:"harness"`
	Host    string   `json:"host,omitempty"`
	Said    []string `json:"said" jsonschema:"when, and what, the oldest first"`
}

type repeatedOut struct {
	Text          string    `json:"text"`
	Times         int       `json:"times"`
	Conversations int       `json:"conversations"`
	Folders       []string  `json:"folders"`
	First         time.Time `json:"first"`
	Last          time.Time `json:"last"`
}

func (t proposalTools) review(ctx context.Context, in reviewIn) (string, reviewOut, error) {
	got, err := t.p.SessionsReview(ctx, cmp.Or(in.Days, reviewDays), in.Folder)
	if err != nil {
		return "", reviewOut{}, err
	}
	out := reviewOut{Since: got.Since, Prompts: got.Prompts, Older: got.Older, Conversations: []reviewedOut{}, Repeats: []repeatedOut{}, Note: clean(got.Note)}
	var b strings.Builder
	fmt.Fprintf(&b, "%d prompts since %s", got.Prompts, got.Since.Format(time.DateOnly))
	if got.Older > 0 {
		fmt.Fprintf(&b, " (the %d oldest left out)", got.Older)
	}
	b.WriteString(".\n")
	if out.Note != "" {
		b.WriteString(out.Note + "\n")
	}
	b.WriteString("\nTyped in 3 conversations or more, over 90 days:\n")
	if len(got.Repeats) == 0 {
		b.WriteString("  nothing\n")
	}
	for _, r := range got.Repeats {
		o := repeatedOut{Text: clean(r.Text), Times: r.Times, Conversations: r.Conversations, Folders: []string{}, First: r.First, Last: r.Last}
		for _, f := range r.Folders {
			o.Folders = append(o.Folders, clean(f))
		}
		out.Repeats = append(out.Repeats, o)
		fmt.Fprintf(&b, "  in %d conversations, %d times, last on %s: “%s”\n", o.Conversations, o.Times, o.Last.Format(time.DateOnly), o.Text)
	}
	for _, c := range got.Conversations {
		o := reviewed(c)
		out.Conversations = append(out.Conversations, o)
		where := o.Harness
		if o.Host != "" {
			where += " on " + o.Host
		}
		fmt.Fprintf(&b, "\n%s · %s · %s\n", cmp.Or(o.Folder, "no folder"), cmp.Or(o.Title, "untitled"), where)
		for _, l := range o.Said {
			b.WriteString("  " + l + "\n")
		}
	}
	b.WriteString("\nWhat would save them saying it again? 3 cards in all at most; most weeks fewer, or none.\n")
	return b.String(), out, nil
}

func reviewed(c model.ReviewedConversation) reviewedOut {
	o := reviewedOut{Folder: clean(c.Folder), Title: clean(c.Title), Harness: clean(c.Harness), Host: clean(c.Host), Said: make([]string, 0, len(c.Said))}
	for _, l := range c.Said {
		o.Said = append(o.Said, l.At.Format("01-02 15:04")+": "+clean(l.Text))
	}
	return o
}
