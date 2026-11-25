package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// The chief's ways to change anything, for its desk alone (attn mcp --as
// chief): write_card writes its own lines on a card, propose proposes what
// it may not change itself, and proposals reads them with the person's
// answers. They reach the daemon through Proposals, given only to the
// chief's attn mcp, which always acts as the chief: the daemon writes the
// chief's lines as the chief and takes no answer to a proposal from it, and
// no tool answers one.

// Proposals is how the chief's change tools reach attn: the API client's
// proposal calls, and its card write as the chief.
type Proposals interface {
	Proposals(ctx context.Context, q model.ProposalsQuery) (model.Proposals, error)
	Propose(ctx context.Context, req model.ProposeRequest) (model.Proposed, error)
	WriteCard(ctx context.Context, id string, p model.CardPatch) (model.Card, error)
}

// proposalInstructions is what the chief's client tells its model about
// its change tools.
const proposalInstructions = `
write_card writes your own lines on an agent's card (where it stands, next step, what it needs from the person while it does, decisions, a goal where the person wrote none); a line the person wrote becomes a proposal instead. propose proposes what you may not change yourself: a line the person wrote, a title, a done-when, or a status (done, drop, or waiting on something). The person accepts or declines each; one declined isn't proposed again for 7 days, and one waits a day at most. proposals lists yours and the person's answers. Never say a proposal is done before the person accepts it.`

type writeCardIn struct {
	Agent     string    `json:"agent" jsonschema:"the agent's id (a-…)"`
	Version   int64     `json:"version" jsonschema:"the card's version as you read it, from agent"`
	Stands    *string   `json:"stands,omitempty" jsonschema:"where it stands, in a line"`
	NextStep  *string   `json:"next_step,omitempty" jsonschema:"its next step"`
	Needs     *string   `json:"needs,omitempty" jsonschema:"what it needs from the person; written only while it needs them"`
	Decisions *[]string `json:"decisions,omitempty" jsonschema:"the decisions made, each a sentence or two, 20 at most"`
	Goal      *string   `json:"goal,omitempty" jsonschema:"what it is for, where the person wrote none"`
	Why       string    `json:"why,omitempty" jsonschema:"one line: why you would change the lines the person wrote, which become proposals"`
}

func (writeCardIn) constrain(s *jsonschema.Schema) {
	s.Properties["version"].Minimum = new(0.0)
	s.Properties["why"].MaxLength = new(1000)
}

type proposalMade struct {
	ID         string    `json:"id"`
	Field      string    `json:"field,omitempty"`
	State      string    `json:"state"`
	ExpiresAt  time.Time `json:"expires_at"`
	Repeat     bool      `json:"repeat,omitempty" jsonschema:"the same one was open already"`
	Superseded string    `json:"superseded,omitempty" jsonschema:"the proposal it took the place of"`
}

type writeCardOut struct {
	Version   int64          `json:"version" jsonschema:"the card's version now"`
	Wrote     []string       `json:"wrote" jsonschema:"the fields written as yours, the chief's"`
	Proposals []proposalMade `json:"proposals" jsonschema:"the person's lines you would change, proposed"`
}

type statusIn struct {
	Action string    `json:"action" jsonschema:"done, drop, or wait"`
	On     string    `json:"on,omitempty" jsonschema:"for wait: ci, review, agent, quota, time (with until) or other (with note)"`
	Until  time.Time `json:"until,omitzero" jsonschema:"for wait on time: when it ends, within a year"`
	Note   string    `json:"note,omitempty" jsonschema:"for wait on other: what it waits on"`
}

type proposeIn struct {
	Agent  string    `json:"agent" jsonschema:"the agent's id (a-…), one on the board"`
	Kind   string    `json:"kind" jsonschema:"field, or status"`
	Field  string    `json:"field,omitempty" jsonschema:"for a field: title, done_when, or a line the person wrote (goal, stands, next_step, needs, decisions)"`
	Value  *string   `json:"value,omitempty" jsonschema:"for a field but decisions: what it would say"`
	Items  []string  `json:"items,omitzero" jsonschema:"for decisions: every decision it would hold; an empty list clears them"`
	Status *statusIn `json:"status,omitempty" jsonschema:"for a status"`
	Why    string    `json:"why" jsonschema:"one line: why, which the person reads"`
	Events []int64   `json:"events,omitempty" jsonschema:"up to 5 of the agent's events (seqs, from agent_events) that show it"`
}

func (proposeIn) constrain(s *jsonschema.Schema) {
	s.Properties["kind"].Enum = []any{string(model.ProposalField), string(model.ProposalStatus)}
	s.Properties["why"].MinLength, s.Properties["why"].MaxLength = new(1), new(1000)
	s.Properties["events"].MaxItems = new(5)
}

type proposalsIn struct {
	Agent string `json:"agent,omitempty" jsonschema:"one agent's id, for its proposals alone"`
	State string `json:"state,omitempty" jsonschema:"open, ended (answered, expired or superseded) or all; all unless given"`
}

func (proposalsIn) constrain(s *jsonschema.Schema) {
	s.Properties["state"].Enum = []any{model.ProposalsOpen, model.ProposalsEnded, model.ProposalsAll}
}

type proposalOut struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	Title     string    `json:"title" jsonschema:"the agent's title"`
	Kind      string    `json:"kind"`
	Field     string    `json:"field,omitempty"`
	Does      string    `json:"does" jsonschema:"what it would do, in words"`
	To        string    `json:"to,omitempty" jsonschema:"the value it would write"`
	Now       string    `json:"now,omitempty" jsonschema:"the value now"`
	Why       string    `json:"why"`
	State     string    `json:"state" jsonschema:"open, accepted, declined, expired or superseded"`
	Detail    string    `json:"detail,omitempty" jsonschema:"why it ended, in attn's words"`
	MadeAt    time.Time `json:"made_at"`
	ExpiresAt time.Time `json:"expires_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
}

type proposalsOut struct {
	Proposals []proposalOut `json:"proposals" jsonschema:"newest first: the open ones and those ended in the last 30 days, 200 at most"`
}

// addProposalTools adds the chief's change tools, reaching attn through p.
func addProposalTools(s *mcp.Server, d *daemonLog, p Proposals) {
	t := proposalTools{p: p}
	addTool(s, d, "proposals", "Your proposals", "Your proposals and the person's answers, newest first: the open ones, and those accepted, declined, expired or superseded in the last 30 days, each with its agent, what it would do, why, and why it ended.", t.list)
	addChange(s, d, "propose", "Propose a change", "Propose what you may not change yourself, on an agent on the board: a line the person wrote on its card, its title or its done-when, or its status (done, drop, or waiting on something), with why in a line and up to 5 of its events that show it. The person accepts or declines it; until then nothing changes. One per agent and field (or status): the same again is kept once, a different one replaces it. It expires once what it would change moves on, or after a day. One the person declined isn't proposed again for 7 days. 40 a turn, 100 a day, 50 open at most.", true, t.propose)
	addChange(s, d, "write_card", "Write your lines on a card", "Write your own lines on an agent's card at the version you read (from agent): where it stands, next step, what it needs from the person (while it needs them), decisions, and the goal where the person wrote none. Each line the person wrote that you would change becomes a proposal instead, with why; one the person declined in the last 7 days refuses the whole write, so leave that line out. It writes no title, done-when, links or how it's going: propose a title or done-when. A version the card moved past is refused: read it again. 40 a turn, 300 a day at most.", false, t.writeCard)
}

// addChange adds a change tool of the chief's: closed-world, not read-only,
// never destructive (the person answers every proposal).
func addChange[In, Out any](s *mcp.Server, d *daemonLog, name, title, description string, idempotent bool, h func(context.Context, In) (string, Out, error)) {
	mcp.AddTool(s, &mcp.Tool{
		Name: name, Title: title, Description: description + dataNote, InputSchema: inputSchema[In](),
		Annotations: &mcp.ToolAnnotations{Title: title, DestructiveHint: new(false), IdempotentHint: idempotent, OpenWorldHint: new(false)},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		text, out, err := h(ctx, in)
		d.saw(err)
		if err != nil {
			var zero Out
			return nil, zero, toolError(err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, out, nil
	})
}

type proposalTools struct{ p Proposals }

func (t proposalTools) list(ctx context.Context, in proposalsIn) (string, proposalsOut, error) {
	q := model.ProposalsQuery{State: in.State, Agent: in.Agent, Limit: 200}
	if q.State == "" {
		q.State = model.ProposalsAll
	}
	got, err := t.p.Proposals(ctx, q)
	if err != nil {
		return "", proposalsOut{}, err
	}
	out := proposalsOut{Proposals: make([]proposalOut, 0, len(got.Proposals))}
	var b strings.Builder
	if len(got.Proposals) == 0 {
		b.WriteString("No proposals.\n")
	}
	for _, p := range got.Proposals {
		o := proposalOut{
			ID: clean(p.ID), Agent: clean(p.Agent), Title: clean(p.Title), Kind: clean(string(p.Kind)), Does: clean(p.Does),
			Why: clean(p.Why), State: clean(string(p.State)), Detail: clean(p.Detail), MadeAt: p.MadeAt, ExpiresAt: p.ExpiresAt, EndedAt: p.EndedAt,
		}
		if f := p.Field; f != nil {
			o.Field, o.To, o.Now = clean(f.Name), clean(valueText(f.To)), clean(valueText(f.Now))
		}
		out.Proposals = append(out.Proposals, o)
		fmt.Fprintf(&b, "%s · %s · %s: %s · %s", o.ID, o.State, o.Title, o.Does, o.Why)
		if o.Detail != "" {
			b.WriteString(" · " + o.Detail)
		}
		b.WriteString("\n")
	}
	return b.String(), out, nil
}

// valueText is a field's value as one line: its text, or its items joined.
func valueText(v model.FieldValue) string {
	if len(v.Items) > 0 {
		return strings.Join(v.Items, "; ")
	}
	return v.Text
}

func (t proposalTools) propose(ctx context.Context, in proposeIn) (string, proposalMade, error) {
	req := model.ProposeRequest{Agent: in.Agent, Kind: model.ProposalKind(in.Kind), Field: in.Field, Value: in.Value, Items: in.Items, Why: in.Why, Events: in.Events}
	if st := in.Status; st != nil {
		req.Status = &model.StatusChange{Action: st.Action, On: model.WaitingOn(st.On), Until: st.Until, Note: st.Note}
	}
	got, err := t.p.Propose(ctx, req)
	if err != nil {
		return "", proposalMade{}, err
	}
	out := madeOut(got)
	switch {
	case out.Repeat:
		return fmt.Sprintf("Open already, as %s; it waits on the person until %s.\n", out.ID, out.ExpiresAt.Format(time.DateTime)), out, nil
	case out.Superseded != "":
		return fmt.Sprintf("Proposed, as %s, in place of %s; it waits on the person until %s.\n", out.ID, out.Superseded, out.ExpiresAt.Format(time.DateTime)), out, nil
	}
	return fmt.Sprintf("Proposed, as %s; it waits on the person until %s.\n", out.ID, out.ExpiresAt.Format(time.DateTime)), out, nil
}

// madeOut is a proposal as the change tools answer it.
func madeOut(p model.Proposed) proposalMade {
	return proposalMade{ID: clean(p.Proposal.ID), Field: clean(p.Proposal.Target), State: clean(string(p.Proposal.State)), ExpiresAt: p.Proposal.ExpiresAt,
		Repeat: p.Repeat, Superseded: clean(p.Superseded)}
}

func (t proposalTools) writeCard(ctx context.Context, in writeCardIn) (string, writeCardOut, error) {
	version := in.Version
	c, err := t.p.WriteCard(ctx, in.Agent, model.CardPatch{
		Version: &version, Stands: in.Stands, NextStep: in.NextStep, Needs: in.Needs, Decisions: in.Decisions, Goal: in.Goal, Why: in.Why,
	})
	if err != nil {
		return "", writeCardOut{}, err
	}
	out := writeCardOut{Version: c.Version, Wrote: []string{}, Proposals: make([]proposalMade, 0, len(c.Proposals))}
	if c.Version > in.Version && len(c.Versions) > 0 {
		for _, f := range c.Versions[0].Fields {
			out.Wrote = append(out.Wrote, clean(f))
		}
	}
	for _, p := range c.Proposals {
		out.Proposals = append(out.Proposals, madeOut(p))
	}
	var b strings.Builder
	if len(out.Wrote) == 0 {
		fmt.Fprintf(&b, "Wrote nothing new; the card is at version %d.\n", out.Version)
	} else {
		fmt.Fprintf(&b, "Wrote %s; the card is at version %d.\n", strings.Join(out.Wrote, ", "), out.Version)
	}
	for _, p := range out.Proposals {
		fmt.Fprintf(&b, "The person wrote its %s: proposed, as %s.\n", p.Field, p.ID)
	}
	return b.String(), out, nil
}
