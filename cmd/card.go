package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/model"
)

// editAgent is `attn agent edit`. It writes the card through PATCH
// /v1/agents/{id}/card at the version it read, not through the edit
// action.
const editAgent = "edit"

// cardFlags are attn agent edit's flags; each is set only when given.
type cardFlags struct {
	title, goal, doneWhen, stands, nextStep, needs string
	decisions, links                               []string
}

func (f *cardFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.title, "title", "", "edit: your title for it, in place of Claude's; empty follows Claude's again")
	cmd.Flags().StringVar(&f.goal, "goal", "", "edit: what it is for; empty clears it")
	cmd.Flags().StringVar(&f.doneWhen, "done-when", "", "edit: how you'll know it's done; empty clears it")
	cmd.Flags().StringVar(&f.stands, "stands", "", "edit: where it stands, in a line; empty clears it")
	cmd.Flags().StringVar(&f.nextStep, "next-step", "", "edit: its next step; empty clears it")
	cmd.Flags().StringVar(&f.needs, "needs", "", "edit: what it needs from you; empty clears it")
	cmd.Flags().StringArrayVar(&f.decisions, "decision", nil, `edit: a decision, again for each; the list replaces its decisions, and --decision "" clears them`)
	cmd.Flags().StringArrayVar(&f.links, "link", nil, `edit: a link, "URL" or "URL its label", again for each; the list replaces its links, and --link "" clears them`)
}

var cardFlagNames = []string{"title", "goal", "done-when", "stands", "next-step", "needs", "decision", "link"}

// patch writes only the fields whose flags were given.
func (f *cardFlags) patch(cmd *cobra.Command) (model.CardPatch, error) {
	var p model.CardPatch
	for _, text := range []struct {
		flag, value string
		field       **string
	}{
		{"title", f.title, &p.Title}, {"goal", f.goal, &p.Goal}, {"done-when", f.doneWhen, &p.DoneWhen},
		{"stands", f.stands, &p.Stands}, {"next-step", f.nextStep, &p.NextStep}, {"needs", f.needs, &p.Needs},
	} {
		if cmd.Flags().Changed(text.flag) {
			*text.field = &text.value
		}
	}
	if cmd.Flags().Changed("decision") {
		decisions := nonEmpty(f.decisions)
		p.Decisions = &decisions
	}
	if cmd.Flags().Changed("link") {
		given := nonEmpty(f.links)
		links := make([]model.Link, 0, len(given))
		for _, l := range given {
			url, label, _ := strings.Cut(strings.TrimSpace(l), " ")
			links = append(links, model.Link{URL: url, Label: strings.TrimSpace(label)})
		}
		p.Links = &links
	}
	if !p.Writes() {
		return p, errors.New("edit names a field to write: --title, --goal, --done-when, --stands, --next-step, --needs, --decision or --link")
	}
	return p, nil
}

// nonEmpty drops blank items, so --decision "" alone clears the list.
func nonEmpty(items []string) []string {
	out := []string{}
	for _, it := range items {
		if strings.TrimSpace(it) != "" {
			out = append(out, it)
		}
	}
	return out
}

// cardFlagsGiven is the first card flag cmd was given, "" for none.
func cardFlagsGiven(cmd *cobra.Command) string {
	for _, name := range cardFlagNames {
		if cmd.Flags().Changed(name) {
			return name
		}
	}
	return ""
}

// editAgentCmd writes p on agent id's card at the version it read. If the
// card changed in between, the write is refused and nothing is written.
func editAgentCmd(ctx context.Context, d deps, id string, p model.CardPatch, asJSON bool) error {
	_, c, err := d.connect(ctx)
	if err != nil {
		return err
	}
	read, err := c.Card(ctx, id, nil)
	if err != nil {
		return err
	}
	p.Version = &read.Version
	card, err := c.WriteCard(ctx, id, p)
	if err != nil {
		return err
	}
	if asJSON {
		return printJSON(d.stdout, card)
	}
	tw := tabwriter.NewWriter(d.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "%s\tits card, version %d\n", card.Agent, card.Version)
	title := card.Title.Value
	if card.Title.By == model.AuthorClaude {
		title += " (" + model.HarnessWordsOf(harnessOf(ctx, c, id)).Word + "'s)"
	}
	fmt.Fprintf(tw, "title\t%s%s\n", title, writtenWords(card.Title.Written, d.now()))
	printCard(tw, card, d.now())
	return tw.Flush()
}

// printCard prints c's fields with who wrote each and when, flagging
// those someone else changed since you last looked, then the chief's
// assessment if any. The title is printed separately, as the agent's.
func printCard(w io.Writer, c model.Card, now time.Time) {
	for _, name := range model.CardFields[1:] {
		label := model.FieldLabel(name)
		written := writtenWords(c.WrittenOf(name), now)
		switch name {
		case model.FieldDecisions:
			printList(w, label, c.Decisions.Value, written)
		case model.FieldLinks:
			links := make([]string, len(c.Links.Value))
			for i, l := range c.Links.Value {
				links[i] = strings.TrimSpace(l.URL + "  " + l.Label)
			}
			printList(w, label, links, written)
		default:
			fmt.Fprintf(w, "%s\t%s%s\n", label, orDash(c.TextField(name).Value), written)
		}
	}
	if h := c.Health.Value; !h.Empty() {
		fmt.Fprintf(w, "%s\t%s: %s%s\n", model.FieldLabel(model.FieldHealth), h.Verdict, h.Why, writtenWords(c.Health.Written, now))
	}
}

func printList(w io.Writer, label string, items []string, written string) {
	if len(items) == 0 {
		fmt.Fprintf(w, "%s\t–%s\n", label, written)
		return
	}
	for i, it := range items {
		if i == 0 {
			fmt.Fprintf(w, "%s\t%s%s\n", label, it, written)
			continue
		}
		fmt.Fprintf(w, "\t%s\n", it)
	}
}

// writtenWords is who wrote a field and how long ago, and whether it
// changed since you looked; "" for an unwritten field or Claude's title.
func writtenWords(wr model.Written, now time.Time) string {
	if wr.At.IsZero() {
		return ""
	}
	words := "  · " + string(wr.By) + ", " + model.FormatSince(now.Sub(wr.At)) + " ago"
	if wr.Changed {
		words += " · changed"
	}
	return words
}

// printFacts prints what s.Facts says since you last looked, one fact a line, each
// with its source, or why it can't: s.unread, where given, else by how the
// transcript stands, nil when attn can't tell, else with s.untold.
func printFacts(w io.Writer, s shown, now time.Time) {
	f, t := s.Facts, s.Transcript
	since := "you never looked: from its beginning"
	if !f.Since.IsZero() {
		since = "you last looked, " + model.FormatSince(now.Sub(f.Since)) + " ago"
	}
	if f.Partial {
		since += "; its transcript was read from after then"
	}
	if f.Missing {
		absent := ""
		if t != nil {
			absent = t.AbsentWords("attn agent log reads attn's copy")
		}
		why := cmp.Or(s.unread, absent, "its transcript can't be found")
		if s.untold != "" && absent == "" {
			why += "; " + s.untold
		}
		fmt.Fprintf(w, "since\t%s; %s\n", since, why)
		return
	}
	fmt.Fprintf(w, "since\t%s\n", since)
	for _, s := range []struct {
		label string
		fact  *model.Fact
	}{{"your prompt", f.Prompt}, {"its last words", f.Words}, {"its recap", f.Recap}} {
		if s.fact != nil {
			text, _, _ := strings.Cut(s.fact.Text, "\n")
			fmt.Fprintf(w, "%s\t%s  · %s, %s ago\n", s.label, text, s.fact.From, model.FormatSince(now.Sub(s.fact.At)))
		}
	}
	for _, c := range []struct {
		label string
		fact  *model.Fact
	}{{"tool calls", &f.ToolCalls}, {"files edited", &f.Files}, {"commits", &f.Commits}, {"PRs linked", f.PRs}} {
		if c.fact == nil {
			continue // a fact its harness doesn't record, as OpenCode and Codex their pull requests
		}
		words := strconv.Itoa(c.fact.Count)
		if len(c.fact.Items) > 0 {
			words += ": " + strings.Join(c.fact.Items, ", ")
		}
		fmt.Fprintf(w, "%s\t%s  · %s\n", c.label, words, c.fact.From)
	}
}
