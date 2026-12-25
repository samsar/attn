package chief

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/agenttext"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/textutil"
)

// An errand may write where the agent stands, its next step, its
// decisions, what it needs from the user (only while it does; the chief's
// own is cleared once it doesn't), the goal (only when the card has none:
// the first run writes one, the chief's until the user writes theirs), and
// the health line, never the title, done-when or links. attn's policy on
// the answer: checked against the schema again, every string cleaned as a
// card's are, and fields the user wrote dropped and counted before the
// write.

// Bounds on an answer's strings, matching a card's (internal/state).
const (
	standsRunes   = 200
	textRunes     = 1000
	decisionRunes = 300
	maxDecisions  = 20
	whyRunes      = 200
)

// cardSchema is the JSON schema an errand's answer follows, which its
// harness gets (Claude's --json-schema) and attn checks the answer against
// again.
const cardSchema = `{"type":"object","properties":{` +
	`"stands":{"type":"string","maxLength":200},` +
	`"next_step":{"type":"string","maxLength":1000},` +
	`"needs":{"type":"string","maxLength":1000},` +
	`"decisions":{"type":"array","items":{"type":"string","maxLength":300},"maxItems":20},` +
	`"goal":{"type":"string","maxLength":1000},` +
	`"health":{"type":"object","properties":{"verdict":{"enum":["fine","watch","stuck"]},"why":{"type":"string","maxLength":200}},` +
	`"required":["verdict","why"],"additionalProperties":false}},` +
	`"required":["stands","next_step","needs","decisions","goal","health"],"additionalProperties":false}`

// resolvedSchema is cardSchema ready to validate answers, and fieldSchemas
// each field with its own part of it, in the schema's required order, to
// tell which field an answer broke.
var resolvedSchema, fieldSchemas = resolveCardSchema()

// fieldSchema is a field of the card's schema and its part of it.
type fieldSchema struct {
	name   string
	schema *jsonschema.Resolved
}

func resolveCardSchema() (*jsonschema.Resolved, []fieldSchema) {
	root := parseCardSchema()
	fields := make([]fieldSchema, 0, len(root.Required))
	for _, name := range root.Required {
		// Each part comes from its own copy of the schema, since resolving marks
		// what it resolves.
		fields = append(fields, fieldSchema{name: name, schema: mustResolve(parseCardSchema().Properties[name])})
	}
	return mustResolve(root), fields
}

func parseCardSchema() *jsonschema.Schema {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(cardSchema), &s); err != nil {
		panic(fmt.Sprintf("the card's schema: %v", err))
	}
	return &s
}

func mustResolve(s *jsonschema.Schema) *jsonschema.Resolved {
	r, err := s.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("the card's schema: %v", err))
	}
	return r
}

// errBrokeSchema means an answer doesn't follow the card's schema.
var errBrokeSchema = errors.New("its answer broke the card's schema")

// answer is an errand's answer, per the card's schema.
type answer struct {
	Stands    string   `json:"stands"`
	NextStep  string   `json:"next_step"`
	Needs     string   `json:"needs"`
	Decisions []string `json:"decisions"`
	Goal      string   `json:"goal"`
	Health    struct {
		Verdict model.Verdict `json:"verdict"`
		Why     string        `json:"why"`
	} `json:"health"`
}

// taken is what attn takes of an answer: the write, the fields left as the
// user's in client display order, and the verdict.
type taken struct {
	patch   model.CardPatch
	yours   []string
	verdict model.Verdict
}

// policy returns what attn takes of out, an errand's answer, for card as
// the packet read it. A refusal locates the schema break in attn's words
// only: the validator's and decoder's messages quote the model's text,
// which no errand detail, log line or attn.db may keep.
func policy(out json.RawMessage, card model.Card, does model.Activity) (taken, error) {
	var instance any
	if json.Unmarshal(out, &instance) != nil {
		return taken{}, fmt.Errorf("%w: it isn't JSON", errBrokeSchema)
	}
	if resolvedSchema.Validate(instance) != nil {
		return taken{}, fmt.Errorf("%w: %s", errBrokeSchema, brokenAt(instance))
	}
	var a answer
	if json.Unmarshal(out, &a) != nil {
		return taken{}, fmt.Errorf("%w: attn couldn't read it", errBrokeSchema)
	}
	t := taken{verdict: a.Health.Verdict}
	write := func(name string, set func()) {
		w := card.WrittenOf(name)
		if w.By == model.AuthorYou && filled(card, name) {
			t.yours = append(t.yours, name)
			return
		}
		set()
	}
	if v := clean(a.Stands, standsRunes); v != "" && v != card.Stands.Value {
		write(model.FieldStands, func() { t.patch.Stands = &v })
	}
	if v := clean(a.NextStep, textRunes); v != "" && v != card.NextStep.Value {
		write(model.FieldNextStep, func() { t.patch.NextStep = &v })
	}
	if v := needs(a.Needs, card, does); v != nil && *v != card.Needs.Value {
		write(model.FieldNeeds, func() { t.patch.Needs = v })
	}
	if v := decisions(a.Decisions); len(v) > 0 && !slices.Equal(v, card.Decisions.Value) {
		write(model.FieldDecisions, func() { t.patch.Decisions = &v })
	}
	if v := clean(a.Goal, textRunes); v != "" && card.Goal.Value == "" {
		write(model.FieldGoal, func() { t.patch.Goal = &v })
	}
	if h := (model.HealthLine{Verdict: a.Health.Verdict, Why: clean(a.Health.Why, whyRunes)}); h != card.Health.Value {
		t.patch.Health = &h
	}
	return t, nil
}

// brokenAt says where instance, a refused answer, breaks the schema, by
// card field names only, never the answer's content: a missing field, the
// first field whose part it breaks, or an unknown field, unnamed, since its
// name is the model's words.
func brokenAt(instance any) string {
	obj, ok := instance.(map[string]any)
	if !ok {
		return "it isn't an object"
	}
	for _, f := range fieldSchemas {
		v, ok := obj[f.name]
		switch {
		case !ok:
			return "it leaves out " + model.FieldLabel(f.name)
		case f.schema.Validate(v) != nil:
			return model.FieldLabel(f.name) + " doesn't keep to it"
		}
	}
	return "a field the card hasn't"
}

// needs returns the card's new needs-from-you, by what the agent does: the
// answer's while it needs the user; cleared once it doesn't, if the chief wrote
// them; unchanged (nil) while attn can't tell, and else.
func needs(answered string, card model.Card, does model.Activity) *string {
	switch does {
	case model.ActivityUnknown:
		return nil
	case model.ActivityNeedsYou:
		if v := clean(answered, textRunes); v != "" {
			return &v
		}
		return nil
	case model.ActivityRunning, model.ActivityEnded:
	}
	if card.Needs.By == model.AuthorChief && card.Needs.Value != "" {
		return new("")
	}
	return nil
}

// decisions cleans the answer's decisions, dropping blank ones, up to a
// card's limit.
func decisions(answered []string) []string {
	out := []string{}
	for _, d := range answered {
		if d = clean(d, decisionRunes); d != "" {
			out = append(out, d)
		}
	}
	return out[:min(len(out), maxDecisions)]
}

// filled reports whether card's field name holds anything.
func filled(card model.Card, name string) bool {
	switch name {
	case model.FieldDecisions:
		return len(card.Decisions.Value) > 0
	case model.FieldLinks:
		return len(card.Links.Value) > 0
	case model.FieldHealth:
		return !card.Health.Value.Empty()
	}
	if f := card.TextField(name); f != nil {
		return f.Value != ""
	}
	return false
}

// clean sanitizes s beyond what a card does: escape sequences removed
// whole, no control or invisible characters, one line, cut to limit runes.
func clean(s string, limit int) string {
	text, _ := textutil.Text(agenttext.Visible(s), 0)
	return textutil.Clean(text, limit)
}
