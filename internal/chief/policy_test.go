package chief

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/samsar/attn/internal/model"
)

// answerJSON returns an answer with every field, health fine, modified by
// set.
func answerJSON(t *testing.T, set func(map[string]any)) json.RawMessage {
	t.Helper()
	a := map[string]any{
		"stands": "tests pass; waiting on review", "next_step": "merge once approved", "needs": "a review of #482",
		"decisions": []string{"a mutex, not a queue"}, "goal": "fix the token refresh race",
		"health": map[string]any{"verdict": "fine", "why": "steady progress"},
	}
	if set != nil {
		set(a)
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// field is a field written by by, holding value.
func field(value string, by model.Author) model.Field[string] {
	return model.Field[string]{Value: value, By: by, Version: 1}
}

func TestPolicy(t *testing.T) {
	fine := &model.HealthLine{Verdict: model.VerdictFine, Why: "steady progress"}
	for _, tt := range []struct {
		name   string
		answer func(map[string]any)
		card   model.Card
		does   model.Activity
		want   model.CardPatch
		yours  []string
	}{
		{
			name: "a card written, the agent needing you", does: model.ActivityNeedsYou,
			want: model.CardPatch{
				Stands: new("tests pass; waiting on review"), NextStep: new("merge once approved"), Needs: new("a review of #482"),
				Decisions: &[]string{"a mutex, not a queue"}, Goal: new("fix the token refresh race"), Health: fine,
			},
		},
		{
			name: "a field you wrote left as it was, and counted", does: model.ActivityNeedsYou,
			card:  model.Card{Stands: field("my own words", model.AuthorYou), Goal: field("mine", model.AuthorYou)},
			want:  model.CardPatch{NextStep: new("merge once approved"), Needs: new("a review of #482"), Decisions: &[]string{"a mutex, not a queue"}, Health: fine},
			yours: []string{"stands"},
		},
		{
			name: "needs from you only while the agent needs you: the chief's cleared",
			card: model.Card{Needs: field("an answer on the API shape", model.AuthorChief), Goal: field("the chief's goal", model.AuthorChief)},
			want: model.CardPatch{
				Stands: new("tests pass; waiting on review"), NextStep: new("merge once approved"), Needs: new(""),
				Decisions: &[]string{"a mutex, not a queue"}, Health: fine,
			},
		},
		{
			name: "the chief's needs left alone while attn can't tell what the agent does", does: model.ActivityUnknown,
			card: model.Card{Needs: field("an answer on the API shape", model.AuthorChief), Goal: field("the chief's goal", model.AuthorChief)},
			want: model.CardPatch{Stands: new("tests pass; waiting on review"), NextStep: new("merge once approved"), Decisions: &[]string{"a mutex, not a queue"}, Health: fine},
		},
		{
			name: "yours kept once it doesn't need you",
			card: model.Card{Needs: field("my note to myself", model.AuthorYou), Goal: field("mine", model.AuthorYou)},
			want: model.CardPatch{Stands: new("tests pass; waiting on review"), NextStep: new("merge once approved"), Decisions: &[]string{"a mutex, not a queue"}, Health: fine},
		},
		{
			name: "blanks leave a field as it is; the same health writes nothing",
			answer: func(a map[string]any) {
				a["stands"], a["next_step"], a["needs"], a["decisions"], a["goal"] = "", "", "", []string{}, ""
			},
			card: model.Card{Health: model.Field[model.HealthLine]{Value: *fine, Written: model.Written{By: model.AuthorChief}}},
			does: model.ActivityNeedsYou,
		},
		{
			name: "strings with escape sequences and invisible characters, cleaned",
			answer: func(a map[string]any) {
				a["stands"] = "tests\x1b[31m pass\u200b\u2060; \x07waiting"
				a["decisions"] = []string{" a mutex\U000E0041 ", "", "   "}
				a["health"] = map[string]any{"verdict": "stuck", "why": "looping\x1b]0;title\x07 on TestSync"}
				a["next_step"], a["needs"], a["goal"] = "", "", ""
			},
			card: model.Card{Goal: field("mine", model.AuthorYou)},
			does: model.ActivityNeedsYou,
			want: model.CardPatch{
				Stands: new("tests pass; waiting"), Decisions: &[]string{"a mutex"},
				Health: &model.HealthLine{Verdict: model.VerdictStuck, Why: "looping on TestSync"},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := policy(answerJSON(t, tt.answer), tt.card, tt.does)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.patch, tt.want) {
				t.Errorf("patch %s\nwant  %s", patchText(got.patch), patchText(tt.want))
			}
			if !slices.Equal(got.yours, tt.yours) {
				t.Errorf("yours %v, want %v", got.yours, tt.yours)
			}
		})
	}
}

// patchText renders p as JSON, for readable comparisons.
func patchText(p model.CardPatch) string {
	b, err := json.Marshal(p)
	if err != nil {
		return err.Error()
	}
	return string(b)
}

// An answer that breaks the schema, or isn't JSON, is refused and nothing
// taken, the error locating it by card fields only: never a word of the
// answer, which the validator quotes, including unknown keys.
func TestPolicyRefuses(t *testing.T) {
	const planted = "ZQXPLANTEDZQX"
	for _, tt := range []struct {
		name  string
		out   json.RawMessage
		where string
	}{
		{"garbage", json.RawMessage(`not json at all ` + planted), "it isn't JSON"},
		{"a list", json.RawMessage(`["` + planted + `"]`), "it isn't an object"},
		{"a field missing", answerJSON(t, func(a map[string]any) { delete(a, "health") }), "it leaves out how it's going"},
		{"a field of its own", answerJSON(t, func(a map[string]any) { a[planted] = planted }), "a field the card hasn't"},
		{"a field of its own in its health", answerJSON(t, func(a map[string]any) {
			a["health"] = map[string]any{"verdict": "fine", "why": "x", planted: planted}
		}), "how it's going doesn't keep to it"},
		{"a verdict of no kind", answerJSON(t, func(a map[string]any) { a["health"] = map[string]any{"verdict": planted, "why": "x"} }),
			"how it's going doesn't keep to it"},
		{"too long", answerJSON(t, func(a map[string]any) { a["stands"] = planted + strings.Repeat("x", 201) }), "where it stands doesn't keep to it"},
		{"too many decisions", answerJSON(t, func(a map[string]any) { a["decisions"] = slices.Repeat([]string{planted}, 21) }),
			"decisions doesn't keep to it"},
		{"the wrong type", answerJSON(t, func(a map[string]any) { a["decisions"] = planted }), "decisions doesn't keep to it"},
		{"a number for a string", answerJSON(t, func(a map[string]any) { a["next_step"] = 42 }), "next step doesn't keep to it"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := policy(tt.out, model.Card{}, model.ActivityNeedsYou)
			if !errors.Is(err, errBrokeSchema) || err.Error() != errBrokeSchema.Error()+": "+tt.where {
				t.Errorf("err %v, want errBrokeSchema: %s", err, tt.where)
			}
			if err != nil && strings.Contains(err.Error(), planted) {
				t.Errorf("the refusal quotes the answer: %v", err)
			}
		})
	}
}

// An errand's schema is one every harness takes: OpenAI wants each object to
// need all of its properties and to allow no other.
func TestErrandSchemasAreStrict(t *testing.T) {
	var strict func(at string, s *jsonschema.Schema)
	strict = func(at string, s *jsonschema.Schema) {
		if s == nil {
			return
		}
		strict(at+"[]", s.Items)
		if s.Type != "object" {
			return
		}
		if s.AdditionalProperties == nil || s.AdditionalProperties.Not == nil {
			t.Errorf("%s allows other properties", at)
		}
		for name, p := range s.Properties {
			if !slices.Contains(s.Required, name) {
				t.Errorf("%s doesn't need %s", at, name)
			}
			strict(at+"."+name, p)
		}
	}
	for name, schema := range map[string]string{"card": cardSchema, "compact": compactSchema, "handoff": handoffSchema} {
		var s jsonschema.Schema
		if err := json.Unmarshal([]byte(schema), &s); err != nil {
			t.Fatal(err)
		}
		strict(name, &s)
	}
}
