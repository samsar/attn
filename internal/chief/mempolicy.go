package chief

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/memory"
	"github.com/samsar/attn/internal/store"
)

// attn's policy on memory's errands' answers. A compaction's lines: each
// summary once, one line of 280 bytes at most, cleaned, a parent only over
// halves accepted in the same answer; the rest refused, their summaries
// left due. A handoff's notes: 8 at most, each cleaned and scrubbed, its
// scope you or a folder the packet listed. Neither answer's words reach a
// detail or a log line.

// compactSchema is a compaction's answer: a line per summary, by id.
const compactSchema = `{"type":"object","properties":{"lines":{"type":"array","items":{"type":"object","properties":{` +
	`"id":{"type":"string"},"text":{"type":"string","maxLength":280}},"required":["id","text"],"additionalProperties":false}}},` +
	`"required":["lines"],"additionalProperties":false}`

// handoffSchema is a handoff's answer: 0 to 8 notes, each a scope and a
// line.
const handoffSchema = `{"type":"object","properties":{"notes":{"type":"array","maxItems":8,"items":{"type":"object","properties":{` +
	`"scope":{"type":"string"},"text":{"type":"string","maxLength":280}},"required":["scope","text"],"additionalProperties":false}}},` +
	`"required":["notes"],"additionalProperties":false}`

// errNoAnswer refuses an answer that isn't the schema's shape, in attn's
// words alone.
var errNoAnswer = errors.New("its answer didn't keep to the schema")

// compactID is the id of batch's i-th summary in a compaction's packet.
func compactID(i int) string { return fmt.Sprintf("n%d", i+1) }

// compactPacket lists batch's summaries for the compactor, each with its
// two halves, a half due in the same answer by its id; scrubbed again. It
// returns how many secrets the scrubber took.
func compactPacket(batch []store.DueNode) (string, int) {
	ids := map[string]string{}
	for i, n := range batch {
		ids[string(n.Scope)+" "+n.Node.String()] = compactID(i)
	}
	var b strings.Builder
	b.WriteString("Write each summary below from its two halves, in one line each. A half that names an id is that summary, written in this same answer.\n\n")
	for i, n := range batch {
		lo, hi := n.Node.Span()
		fmt.Fprintf(&b, "%s (%s %s, notes %d to %d):\n", compactID(i), n.Scope.Label(), n.Node, lo, hi-1)
		for j, c := range n.Children {
			half := []string{"older", "newer"}[j]
			switch id, due := ids[string(n.Scope)+" "+c.Node.String()]; {
			case due:
				fmt.Fprintf(&b, "  %s: %s\n", half, id)
			case c.Forgotten:
				fmt.Fprintf(&b, "  %s: %s\n", half, memory.Forgotten)
			default:
				fmt.Fprintf(&b, "  %s: %s\n", half, clean(c.Text, 0))
			}
		}
	}
	return Scrub(b.String())
}

// compactPolicy takes a compaction's answer for batch: each accepted line
// by its summary's place in batch. A line refused leaves its summary, and
// any parent over it in this answer, out.
func compactPolicy(out json.RawMessage, batch []store.DueNode) (map[int]string, error) {
	var answer struct {
		Lines []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"lines"`
	}
	if err := strict(out, &answer); err != nil {
		return nil, err
	}
	byID := map[string][]string{}
	for _, l := range answer.Lines {
		byID[l.ID] = append(byID[l.ID], l.Text)
	}
	index := map[string]int{}
	for i, n := range batch {
		index[string(n.Scope)+" "+n.Node.String()] = i
	}
	took := map[int]string{}
	for i, n := range batch {
		texts := byID[compactID(i)]
		if len(texts) != 1 {
			continue
		}
		text := clean(texts[0], 0)
		if text == "" || len(text) > memory.MaxText {
			continue
		}
		if !slices.ContainsFunc(n.Children[:], func(c store.Child) bool {
			j, due := index[string(n.Scope)+" "+c.Node.String()]
			_, accepted := took[j]
			return due && !accepted
		}) {
			took[i] = text
		}
	}
	return took, nil
}

// handoffNote is a note a handoff answered, as attn keeps it.
type handoffNote struct {
	scope memory.Scope
	text  string
}

// handoffPolicy takes a handoff's notes: HandoffNotes at most, each one
// line, scrubbed, its scope you or one of folders; others dropped.
func handoffPolicy(out json.RawMessage, folders []string) ([]handoffNote, error) {
	var answer struct {
		Notes []struct {
			Scope string `json:"scope"`
			Text  string `json:"text"`
		} `json:"notes"`
	}
	if err := strict(out, &answer); err != nil {
		return nil, err
	}
	var notes []handoffNote
	for _, n := range answer.Notes {
		if len(notes) == HandoffNotes {
			break
		}
		text, _ := Line(n.Text)
		scope := memory.You
		switch {
		case text == "":
			continue
		case n.Scope == string(memory.You):
		case slices.Contains(folders, n.Scope):
			scope = memory.Project(n.Scope)
		default:
			continue
		}
		notes = append(notes, handoffNote{scope: scope, text: text})
	}
	return notes, nil
}

// strict decodes out into v, refusing unknown fields, in attn's words.
func strict(out json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return errNoAnswer
	}
	return nil
}
