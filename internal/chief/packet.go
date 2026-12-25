package chief

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
)

// The packet is what an errand reads on stdin, about 8k tokens: the card,
// each field with its writer and version; the agent's state and harness;
// its events since its last errand, a line each, the newest that fit; its
// own words (the user's last prompt, its last words, its recap, its linked
// pull requests, where its harness records them); for a tripwire, the
// rule and the lines that tripped it; then its transcript since its last
// errand, as agenttext cuts it, within what's left of the budget, cut
// from its start. The scrubber goes over all of it.

const (
	// packetBudget is the most characters a packet holds, about 8k tokens.
	packetBudget = 32_000
	// headBudget is the most the packet's head takes, with as many of the
	// newest events as fit, which leaves the transcript some 6,000 characters
	// however full the card is (fields at their bounds, link URLs cut, words
	// and a trip take some 23,000).
	headBudget = 26_000
	// packetEvents is the most events a packet lists, the newest.
	packetEvents = 40
	// packetWords caps the user's prompt, the agent's last words and its
	// recap.
	packetWords = 1500
	// linkURLRunes caps a link's URL: errands don't write links, and a URL's
	// start says what it is.
	linkURLRunes = 100
)

// parts is what a packet is made from, as the errand read it. harness is
// attn's name for the agent's harness; Since is when the agent's last
// errand began, zero for none.
type parts struct {
	agent   model.Agent
	harness string
	card    model.Card
	events  []model.AgentEvent
	facts   *model.Facts
	trip    *Trip
	since   time.Time
	now     time.Time
}

// head returns the packet minus its transcript, within headBudget, with
// as many of the newest events as fit.
func (p parts) head() string {
	var top, bottom strings.Builder
	p.writeCard(&top)
	p.writeAgent(&top)
	p.writeWords(&bottom)
	if p.trip != nil {
		fmt.Fprintf(&bottom, "\n# A tripwire fired during its turn: %s\n", p.trip.Says)
		for _, l := range p.trip.Lines {
			bottom.WriteString("- " + l + "\n")
		}
	}
	var b strings.Builder
	b.WriteString(top.String())
	p.writeEvents(&b, headBudget-utf8.RuneCountInString(top.String())-utf8.RuneCountInString(bottom.String()))
	b.WriteString(bottom.String())
	return b.String()
}

// transcriptBudget returns what head leaves of the budget for the
// transcript.
func transcriptBudget(head string) int {
	return max(packetBudget-utf8.RuneCountInString(head)-200, 0)
}

// packet joins head and text, the agent's transcript, dropping its oldest
// lines where their labels exceed the budget, scrubs the result, and
// returns how many secrets the scrubber removed.
func packet(head string, text agenttext.Text, since time.Time) (string, int) {
	var b strings.Builder
	b.WriteString(head)
	switch {
	case text.Missing:
		b.WriteString("\n# Its transcript\nattn can't find it.\n")
	case since.IsZero():
		b.WriteString("\n# Its transcript, the newest last, cut from its start to fit\n")
	default:
		fmt.Fprintf(&b, "\n# Its transcript since %s, the newest last, cut from its start to fit\n", clock(since))
	}
	lines := make([]string, len(text.Records))
	left := packetBudget - utf8.RuneCountInString(b.String())
	for i, r := range text.Records {
		label := map[string]string{agenttext.KindPrompt: "[user]", agenttext.KindReply: "[agent]", agenttext.KindTool: "[tool]"}[r.Kind]
		lines[i] = label + " " + strings.ReplaceAll(r.Text, "\n", "\n  ") + "\n"
		left -= utf8.RuneCountInString(lines[i])
	}
	for len(lines) > 1 && left < 0 {
		left += utf8.RuneCountInString(lines[0])
		lines = lines[1:]
	}
	for _, l := range lines {
		b.WriteString(l)
	}
	return Scrub(b.String())
}

func (p parts) writeCard(b *strings.Builder) {
	c := p.card
	fmt.Fprintf(b, "# Its card, version %d\n", c.Version)
	for _, name := range append(slices.Clone(model.CardFields), model.FieldHealth) {
		w := c.WrittenOf(name)
		var by []string
		if w.By != "" {
			by = append(by, string(w.By))
		}
		if w.Version > 0 {
			by = append(by, "version "+strconv.FormatInt(w.Version, 10))
		}
		if w.By == model.AuthorYou && filled(c, name) {
			by = append(by, "the person's: stays as they wrote it")
		}
		head := "- " + model.FieldLabel(name)
		if len(by) > 0 {
			head += " (" + strings.Join(by, ", ") + ")"
		}
		switch values := fieldValues(c, name); len(values) {
		case 0:
			b.WriteString(head + ": none\n")
		case 1:
			b.WriteString(head + ": " + values[0] + "\n")
		default:
			b.WriteString(head + ":\n")
			for _, v := range values {
				b.WriteString("  - " + v + "\n")
			}
		}
	}
}

// fieldValues returns the items in c's field name.
func fieldValues(c model.Card, name string) []string {
	switch name {
	case model.FieldDecisions:
		return c.Decisions.Value
	case model.FieldLinks:
		var out []string
		for _, l := range c.Links.Value {
			out = append(out, strings.TrimSpace(l.Label+" "+cutRunes(l.URL, linkURLRunes)))
		}
		return out
	case model.FieldHealth:
		if h := c.Health.Value; !h.Empty() {
			return []string{string(h.Verdict) + ": " + h.Why}
		}
		return nil
	}
	if f := c.TextField(name); f != nil && f.Value != "" {
		return []string{f.Value}
	}
	return nil
}

func (p parts) writeAgent(b *strings.Builder) {
	a := p.agent
	b.WriteString("\n# The agent\n")
	status, since := a.Display.Label, a.CountedSince()
	if st, because := a.Counted(); st != a.State {
		status = model.DisplayFor(st, because).Label
	} else if a.Detail != "" && a.Detail != status {
		status += " (" + a.Detail + ")"
	}
	fmt.Fprintf(b, "- %s, %q\n- status: %s, since %s (%s ago)\n", a.ID, a.Title, status, clock(since), model.FormatSince(p.now.Sub(since)))
	switch does(a) {
	case model.ActivityNeedsYou:
		b.WriteString("- it needs the person now\n")
	case model.ActivityUnknown:
		b.WriteString("- attn can't tell whether it needs the person now\n")
	case model.ActivityRunning, model.ActivityEnded:
		b.WriteString("- it doesn't need the person now\n")
	}
	fmt.Fprintf(b, "- folder: %s\n", a.Cwd)
	fmt.Fprintf(b, "- harness: %s\n", strings.TrimSpace(p.harness+" "+a.Version))
	if a.Model != "" {
		fmt.Fprintf(b, "- model: %s\n", a.Model)
	}
	if a.Context != nil {
		fmt.Fprintf(b, "- context: %d%% full\n", a.Context.UsedPercent)
	}
	if a.Busy != "" {
		fmt.Fprintf(b, "- background work: it %s\n", a.Busy)
	}
}

// does is what the packet says a does, and what the policy on its answer goes by:
// what a did where attn lost sight of it just now (model.Agent.Counted).
func does(a model.Agent) model.Activity {
	st, _ := a.Counted()
	if st == a.State {
		return a.Activity
	}
	if st == model.StateNeedsYou {
		return model.ActivityNeedsYou
	}
	return model.ActivityRunning
}

// writeEvents writes the newest events, up to packetEvents, that fit in
// room characters, newest last, noting how many older ones it left out.
func (p parts) writeEvents(b *strings.Builder, room int) {
	head := "\n# Its latest events, the newest last\n"
	if !p.since.IsZero() {
		head = fmt.Sprintf("\n# Its events since %s, the newest last\n", clock(p.since))
	}
	b.WriteString(head)
	if len(p.events) == 0 {
		b.WriteString("none\n")
		return
	}
	room -= utf8.RuneCountInString(head) + len("- 9999 older, left out\n")
	var lines []string // newest first
	for _, e := range p.events[:min(len(p.events), packetEvents)] {
		line := fmt.Sprintf("- %s %s: %s\n", clock(e.At), e.Source, e.Summary)
		if room -= utf8.RuneCountInString(line); room < 0 {
			break
		}
		lines = append(lines, line)
	}
	if left := len(p.events) - len(lines); left > 0 {
		fmt.Fprintf(b, "- %d older, left out\n", left)
	}
	for _, l := range slices.Backward(lines) {
		b.WriteString(l)
	}
}

func (p parts) writeWords(b *strings.Builder) {
	b.WriteString("\n# Its own words\n")
	f := p.facts
	if f == nil || f.Missing {
		b.WriteString("attn couldn't read them.\n")
		return
	}
	for _, said := range []struct {
		label string
		fact  *model.Fact
	}{{"the person's last prompt", f.Prompt}, {"its last words", f.Words}, {"its recap", f.Recap}} {
		if said.fact != nil {
			text := strings.ReplaceAll(cutRunes(said.fact.Text, packetWords), "\n", "\n  ")
			fmt.Fprintf(b, "- %s (%s): %s\n", said.label, clock(said.fact.At), text)
		}
	}
	if f.PRs != nil && f.PRs.Count > 0 {
		fmt.Fprintf(b, "- pull requests it linked since: %s\n", strings.Join(f.PRs.Items, ", "))
	}
}

// clock formats t for the packet: the local time of day, with the date
// if it's another day.
func clock(t time.Time) string {
	if t.IsZero() {
		return "an unknown time"
	}
	return t.Local().Format("Jan 2 15:04")
}

// cutRunes cuts s to n runes, ending in "…" when cut.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
