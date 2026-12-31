package mcpserver

import (
	"context"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/model"
)

// An agent the chief started has an attn mcp of its own (attn mcp --as
// task:<id>): the reads, and card, which writes its own card. The daemon knows
// whose from the task it acts as, never from the call.

// OwnCard is how card reaches attn: the API client's write as the agent it acts
// for.
type OwnCard interface {
	WriteOwnCard(ctx context.Context, p model.OwnCardPatch) (model.OwnCard, error)
}

// cardInstructions is what the agent's client tells its model about card, beside
// the reads.
const cardInstructions = `
card writes your own card on the person's board, which they and their chief of staff read to know how the work stands without reading along.`

type ownCardIn struct {
	Stands    *string   `json:"stands,omitempty" jsonschema:"where the work stands, in a line"`
	NextStep  *string   `json:"next_step,omitempty" jsonschema:"your next step"`
	Needs     *string   `json:"needs,omitempty" jsonschema:"what you need from them to go on; empty once you have it"`
	Decisions *[]string `json:"decisions,omitempty" jsonschema:"the decisions made so far, all of them, each a sentence or two, 20 at most"`
	Steps     *[]stepIn `json:"steps,omitempty" jsonschema:"the parts of the work, in order, all of them each time, 3 to 7 for most work and 10 at most"`
}

type stepIn struct {
	Text  string `json:"text" jsonschema:"the part, in a few words, 80 characters at most: Find why it fails"`
	State string `json:"state" jsonschema:"todo, doing or done, once you have seen that it is"`
}

func (ownCardIn) constrain(s *jsonschema.Schema) {
	s.MinProperties = new(1)
	steps := s.Properties["steps"]
	steps.MaxItems = new(10)
	step := steps.Items.Properties
	step["text"].MinLength, step["text"].MaxLength = new(1), new(80)
	step["state"].Enum = []any{string(model.StepTodo), string(model.StepDoing), string(model.StepDone)}
}

type ownCardOut struct {
	Version int64    `json:"version" jsonschema:"the card's version now"`
	Stayed  []string `json:"stayed,omitempty" jsonschema:"the lines the person wrote, which stay as they are"`
}

// addOwnCard adds card, reaching attn through c.
func addOwnCard(s *mcp.Server, d *daemonLog, c OwnCard) {
	h := ownCard{c: c}
	addChange(s, d, "card", "Your card", "Write your own card on the person's board: the steps of the work and how far each is, where it stands, your next step, what you need, and the decisions made. Only the lines you give change; a line the person wrote stays theirs, and the answer names it. Write it as you go: when you begin, when the plan changes, when you decide something others would ask about, and before you end your turn.", true, h.write)
}

type ownCard struct{ c OwnCard }

func (h ownCard) write(ctx context.Context, in ownCardIn) (string, ownCardOut, error) {
	p := model.OwnCardPatch{Stands: in.Stands, NextStep: in.NextStep, Needs: in.Needs, Decisions: in.Decisions}
	if in.Steps != nil {
		steps := make([]model.TaskStep, len(*in.Steps))
		for i, s := range *in.Steps {
			steps[i] = model.TaskStep{Text: s.Text, State: model.StepState(s.State)}
		}
		p.Steps = &steps
	}
	got, err := h.c.WriteOwnCard(ctx, p)
	if err != nil {
		return "", ownCardOut{}, err
	}
	o := ownCardOut{Version: got.Card.Version, Stayed: got.Yours}
	if len(o.Stayed) > 0 {
		return "Written, but for the lines the person wrote, which stay: " + strings.Join(o.Stayed, ", ") + ".\n", o, nil
	}
	return "Written.\n", o, nil
}
