package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
)

// An agent's card in the agent tool's answer, each field with who wrote it,
// and changes_since: what changed on agents since an event or a time, for a
// reader that comes back.

type cardOut struct {
	Version      int64               `json:"version" jsonschema:"the card's version: every write raises it; 0 while nothing was ever written on it"`
	Title        fieldOut[string]    `json:"title" jsonschema:"what the board calls it: the user's title, or Claude's own (by claude)"`
	SessionTitle string              `json:"session_title,omitempty" jsonschema:"the session's own title, where the user's replaces it"`
	Goal         fieldOut[string]    `json:"goal" jsonschema:"what it is for"`
	DoneWhen     fieldOut[string]    `json:"done_when" jsonschema:"how the user will know it is done"`
	Stands       fieldOut[string]    `json:"stands" jsonschema:"where it stands, in a line"`
	NextStep     fieldOut[string]    `json:"next_step"`
	Needs        fieldOut[string]    `json:"needs" jsonschema:"what it needs from the user"`
	Decisions    fieldOut[[]string]  `json:"decisions"`
	Links        fieldOut[[]linkOut] `json:"links"`
	Health       fieldOut[healthOut] `json:"health" jsonschema:"how it is going: the chief of staff's own verdict and why, which the chief alone writes; empty while there is none"`
}

// healthOut is a card's health line: the chief's verdict (fine, watch or
// stuck) and why.
type healthOut struct {
	Verdict string `json:"verdict,omitempty" jsonschema:"fine, watch or stuck"`
	Why     string `json:"why,omitempty"`
}

// fieldOut is a card field: its value, and who wrote it, when and at which
// version; absent for a field nothing wrote.
type fieldOut[T any] struct {
	Value   T         `json:"value"`
	By      string    `json:"by,omitempty" jsonschema:"who wrote it: you (the user), chief (the chief of staff) or claude (Claude's own title)"`
	At      time.Time `json:"at,omitzero"`
	Version int64     `json:"version,omitempty" jsonschema:"the version of the card that wrote it"`
	Changed bool      `json:"changed,omitempty" jsonschema:"written since the user last looked at the agent, by someone other than the user"`
}

type linkOut struct {
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

// cardOf is a's card c as the agent tool returns it, every string cleaned.
func cardOf(a model.Agent, c model.Card) cardOut {
	out := cardOut{
		Version: c.Version, Title: fieldOf(c.Title), SessionTitle: clean(a.SessionTitle),
		Goal: fieldOf(c.Goal), DoneWhen: fieldOf(c.DoneWhen), Stands: fieldOf(c.Stands), NextStep: fieldOf(c.NextStep), Needs: fieldOf(c.Needs),
		Decisions: fieldOut[[]string]{Value: []string{}, By: string(c.Decisions.By), At: c.Decisions.At, Version: c.Decisions.Version, Changed: c.Decisions.Changed},
		Links:     fieldOut[[]linkOut]{Value: []linkOut{}, By: string(c.Links.By), At: c.Links.At, Version: c.Links.Version, Changed: c.Links.Changed},
		Health: fieldOut[healthOut]{
			Value: healthOut{Verdict: string(c.Health.Value.Verdict), Why: clean(c.Health.Value.Why)},
			By:    string(c.Health.By), At: c.Health.At, Version: c.Health.Version, Changed: c.Health.Changed,
		},
	}
	for _, d := range c.Decisions.Value {
		out.Decisions.Value = append(out.Decisions.Value, clean(d))
	}
	for _, l := range c.Links.Value {
		out.Links.Value = append(out.Links.Value, linkOut{URL: clean(l.URL), Label: clean(l.Label)})
	}
	return out
}

func fieldOf(f model.Field[string]) fieldOut[string] {
	return fieldOut[string]{Value: clean(f.Value), By: string(f.By), At: f.At, Version: f.Version, Changed: f.Changed}
}

// cardText is c as lines, each field with who wrote it; unwritten fields are
// left out.
func cardText(c cardOut, now time.Time) string {
	var s strings.Builder
	fmt.Fprintf(&s, "card, version %d:\n", c.Version)
	if c.SessionTitle != "" {
		fmt.Fprintf(&s, "the session's own title: “%s”\n", c.SessionTitle)
	}
	for _, f := range []struct {
		name string
		f    fieldOut[string]
	}{{"goal", c.Goal}, {"done when", c.DoneWhen}, {"where it stands", c.Stands}, {"next step", c.NextStep}, {"needs from the user", c.Needs}} {
		if f.f.Value != "" {
			fmt.Fprintf(&s, "%s: “%s” (%s)\n", f.name, f.f.Value, written(f.f.By, f.f.At, f.f.Version, f.f.Changed, now))
		}
	}
	if h := c.Health; h.Value != (healthOut{}) {
		fmt.Fprintf(&s, "how it's going: %s: “%s” (%s)\n", h.Value.Verdict, h.Value.Why, written(h.By, h.At, h.Version, h.Changed, now))
	}
	if d := c.Decisions; len(d.Value) > 0 {
		fmt.Fprintf(&s, "decisions (%s):\n", written(d.By, d.At, d.Version, d.Changed, now))
		for _, v := range d.Value {
			fmt.Fprintf(&s, "- “%s”\n", v)
		}
	}
	if l := c.Links; len(l.Value) > 0 {
		fmt.Fprintf(&s, "links (%s):\n", written(l.By, l.At, l.Version, l.Changed, now))
		for _, v := range l.Value {
			fmt.Fprintf(&s, "- %s %s\n", v.URL, v.Label)
		}
	}
	return s.String()
}

// written says who wrote a field, how long ago, at which version, and
// whether it changed since the user last looked.
func written(by string, at time.Time, version int64, changed bool, now time.Time) string {
	words := by
	if !at.IsZero() {
		words += fmt.Sprintf(", %s ago, version %d", model.FormatSince(now.Sub(at)), version)
	}
	if changed {
		words += ", changed since the user looked"
	}
	return words
}

// changesIn is what changes_since takes. after is a pointer so that 0 (the
// log's start, the through of an answer while the log was empty) can be
// told from absent.
type changesIn struct {
	After *int64 `json:"after,omitempty" jsonschema:"an event's seq: the through of an earlier answer, or a seq from agent_events (0 for the log's start); what changed after it"`
	Since string `json:"since,omitempty" jsonschema:"an RFC 3339 time: what changed from it, where after isn't given"`
}

// constrain sets the tool's input schema: after an integer of 0 or more,
// absent rather than null when not given, and since a time.
func (changesIn) constrain(s *jsonschema.Schema) {
	after := s.Properties["after"]
	after.Type, after.Types, after.Minimum = "integer", nil, new(0.0)
	s.Properties["since"].Format = "date-time"
}

type changesOut struct {
	Through int64            `json:"through" jsonschema:"the newest event read: pass it as after next time"`
	More    bool             `json:"more,omitempty" jsonschema:"more changed than one answer holds: ask again after through"`
	Agents  []agentChangeOut `json:"agents" jsonschema:"each agent with events since, the one whose newest event came last first"`
}

type agentChangeOut struct {
	ID     string         `json:"id"`
	Title  string         `json:"title" jsonschema:"as it is now"`
	Status string         `json:"status" jsonschema:"as it is now: needs_you, running, unknown, waiting or paused on the board; done, dropped or ended off it"`
	Detail string         `json:"detail" jsonschema:"the board's words for its status, now"`
	Events int            `json:"events" jsonschema:"how many of its events came"`
	Card   []cardWriteOut `json:"card,omitempty" jsonschema:"its card's writes among them, oldest first"`
	Latest []eventOut     `json:"latest" jsonschema:"its newest events, newest first, 5 at most"`
}

type cardWriteOut struct {
	Version int64     `json:"version" jsonschema:"the version of the card it made"`
	By      string    `json:"by" jsonschema:"who wrote it: you (the user) or chief (the chief of staff)"`
	At      time.Time `json:"at"`
	Fields  []string  `json:"fields" jsonschema:"the fields it wrote"`
}

// errNoBound is changes_since called with neither after nor since.
var errNoBound = errors.New("changes_since needs after, an event's seq, or since, a time")

func (t tools) changesSince(ctx context.Context, in changesIn) (string, changesOut, error) {
	var since time.Time
	if in.Since != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, in.Since); err != nil {
			return "", changesOut{}, fmt.Errorf("since must be an RFC 3339 time, as 2026-10-19T09:00:00Z: %w", err)
		}
	}
	if in.After == nil && since.IsZero() {
		return "", changesOut{}, errNoBound
	}
	var after int64
	if in.After != nil {
		after = *in.After
	}
	ch, err := t.r.Changes(ctx, after, since, 0)
	if err != nil {
		return "", changesOut{}, err
	}
	out := changesOut{Through: ch.Through, More: ch.More, Agents: []agentChangeOut{}}
	for _, a := range ch.Agents {
		c := agentChangeOut{ID: a.Agent, Title: clean(a.Title), Status: string(a.State), Detail: clean(a.Detail), Events: a.Events, Latest: []eventOut{}}
		for _, v := range a.Card {
			fields := make([]string, len(v.Fields))
			for i, f := range v.Fields {
				fields[i] = clean(f)
			}
			c.Card = append(c.Card, cardWriteOut{Version: v.Version, By: string(v.By), At: v.At, Fields: fields})
		}
		for _, e := range a.Latest {
			c.Latest = append(c.Latest, eventOut{Seq: e.Seq, At: e.At, Source: clean(e.Source), Type: clean(e.Type), Summary: clean(e.Summary)})
		}
		out.Agents = append(out.Agents, c)
	}
	return changesText(out, t.now()), out, nil
}

func changesText(c changesOut, now time.Time) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%s changed, through event %d", counted(len(c.Agents), "agent", "agents"), c.Through)
	if c.More {
		fmt.Fprintf(&s, "; more after it: ask again with after=%d", c.Through)
	}
	s.WriteString("\n")
	for _, a := range c.Agents {
		fmt.Fprintf(&s, "%s “%s” · %s · %s\n", a.ID, a.Title, a.Detail, counted(a.Events, "event", "events"))
		for _, w := range a.Card {
			fmt.Fprintf(&s, "  card version %d by %s, %s ago: %s\n", w.Version, w.By, model.FormatSince(now.Sub(w.At)), strings.Join(w.Fields, ", "))
		}
		for _, e := range a.Latest {
			fmt.Fprintf(&s, "  - %d, %s ago, %s: %s\n", e.Seq, model.FormatSince(now.Sub(e.At)), e.Source, e.Summary)
		}
	}
	return s.String()
}

// counted is n with its noun, singular or plural.
func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
