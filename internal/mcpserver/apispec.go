package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"

	"github.com/samsar/attn/api"
)

// The api tool: the API's operations as this build's api/openapi.yaml
// describes them, parsed once, at its first call. It calls nothing.

// maxAPIAnswer bounds the api tool's structured content.
const maxAPIAnswer = 16_000

const apiDescription = "attn's API, as this build's spec (OpenAPI 3.1) describes it: HTTP and JSON on the socket $ATTN_HOME/attn.sock (curl --unix-socket ~/.attn/attn.sock http://attn/v1/status; any host name works). With no arguments, every operation (its id, method, path and summary) and the API's conventions; operation, one operation whole (its parameters, request body and responses, the $refs as the spec writes them) with the schemas it names; schema, one schema whole by its name. Actions need an Idempotency-Key header, and a card's write names the version it read. It describes the API and calls nothing."

// apiNote ends the api tool's description.
const apiNote = " The spec is attn's own, of this build; a request it describes is the person's to send."

type apiIn struct {
	Operation string `json:"operation,omitempty" jsonschema:"an operation's id, as the list gives them: that operation whole, with the schemas it names"`
	Schema    string `json:"schema,omitempty" jsonschema:"a schema's name, as a $ref names it (#/components/schemas/KeyMap is KeyMap): that schema whole"`
}

func (apiIn) constrain(s *jsonschema.Schema) {
	s.Properties["operation"].MinLength, s.Properties["operation"].MaxLength = new(1), new(64)
	s.Properties["schema"].MinLength, s.Properties["schema"].MaxLength = new(1), new(64)
}

type apiOut struct {
	Conventions string          `json:"conventions,omitempty" jsonschema:"the API's conventions: names, times, errors, request ids"`
	Operations  []operationLine `json:"operations,omitempty" jsonschema:"with no arguments: every operation, in the spec's order"`
	Operation   *operationOut   `json:"operation,omitempty"`
	Schema      *schemaOut      `json:"schema,omitempty"`
	Note        string          `json:"note"`
}

type operationLine struct {
	ID      string `json:"id"`
	Method  string `json:"method"`
	Path    string `json:"path"`
	Summary string `json:"summary"`
}

type operationOut struct {
	operationLine
	Spec    map[string]any `json:"spec" jsonschema:"the operation as the spec writes it: its description, parameters, request body and responses, $refs left as written"`
	Schemas map[string]any `json:"schemas,omitempty" jsonschema:"each schema the operation names, whole, by name; those they name in turn are read with schema"`
	Dropped []string       `json:"dropped,omitempty" jsonschema:"schemas it names left out to fit, the largest first: schema reads each"`
}

type schemaOut struct {
	Name   string         `json:"name"`
	Schema map[string]any `json:"schema"`
}

// spec is the spec as the api tool reads it.
type spec struct {
	conventions string
	ops         []specOp
	schemas     map[string]map[string]any
}

// specOp is one operation, and the schemas it names.
type specOp struct {
	operationLine
	body  map[string]any
	names []string
}

// schemaRef is how the spec names a schema.
const schemaRef = "#/components/schemas/"

// loadSpec is this build's spec, parsed at its first use.
var loadSpec = sync.OnceValues(func() (*spec, error) { return parseSpec(api.Spec) })

func (t tools) api(_ context.Context, in apiIn) (string, apiOut, error) {
	sp, err := loadSpec()
	if err != nil {
		return "", apiOut{}, fmt.Errorf("attn's API spec in this build can't be read: %w", err)
	}
	out := apiOut{Note: "attn's own API spec, of this build (attn " + t.version + "): it describes, and calls nothing."}
	shrink := func() bool { return false }
	switch {
	case in.Operation != "" && in.Schema != "":
		return "", apiOut{}, errors.New("operation and schema can't go together: ask for one, then the other")
	case in.Operation != "":
		op, err := sp.operation(in.Operation)
		if err != nil {
			return "", apiOut{}, err
		}
		out.Operation = op
		if err := fitOperation(&out, maxAPIAnswer); err != nil {
			return "", apiOut{}, err
		}
		text, err := apiText(out)
		if err != nil {
			return "", apiOut{}, err
		}
		return text, out, nil
	case in.Schema != "":
		s, ok := sp.schemas[in.Schema]
		if !ok {
			return "", apiOut{}, unknown("schema", in.Schema, slices.Sorted(maps.Keys(sp.schemas)))
		}
		out.Schema = &schemaOut{Name: in.Schema, Schema: s}
	default:
		out.Conventions = sp.conventions
		for _, op := range sp.ops {
			out.Operations = append(out.Operations, op.operationLine)
		}
	}
	if err := fit(&out, maxAPIAnswer, shrink); err != nil {
		return "", apiOut{}, err
	}
	text, err := apiText(out)
	if err != nil {
		return "", apiOut{}, err
	}
	return text, out, nil
}

// operation is operation id with the schemas it names.
func (sp *spec) operation(id string) (*operationOut, error) {
	i := slices.IndexFunc(sp.ops, func(op specOp) bool { return op.ID == id })
	if i < 0 {
		ids := make([]string, 0, len(sp.ops))
		for _, op := range sp.ops {
			ids = append(ids, op.ID)
		}
		return nil, unknown("operation", id, ids)
	}
	op := sp.ops[i]
	out := &operationOut{operationLine: op.operationLine, Spec: op.body}
	for _, name := range op.names {
		if s, ok := sp.schemas[name]; ok {
			if out.Schemas == nil {
				out.Schemas = map[string]any{}
			}
			out.Schemas[name] = s
		}
	}
	return out, nil
}

// fitOperation drops the largest schemas from out.Operation until out fits
// within limit bytes, measuring each schema once and binary-searching how many
// to drop.
func fitOperation(out *apiOut, limit int) error {
	op := out.Operation
	if len(op.Schemas) == 0 {
		return fit(out, limit, func() bool { return false })
	}
	if size, err := jsonSize(out); err != nil {
		return err
	} else if size <= limit {
		return nil
	}
	type sizedSchema struct {
		name string
		size int
	}
	ranked := make([]sizedSchema, 0, len(op.Schemas))
	for name, s := range op.Schemas {
		sz, err := jsonSize(s)
		if err != nil {
			continue
		}
		ranked = append(ranked, sizedSchema{name: name, size: sz})
	}
	slices.SortFunc(ranked, func(a, b sizedSchema) int {
		return cmp.Or(cmp.Compare(b.size, a.size), cmp.Compare(a.name, b.name))
	})
	origSchemas := maps.Clone(op.Schemas)
	origDropped := slices.Clone(op.Dropped)
	return fitIndex(out, limit, len(ranked), func(keep int) {
		dropCount := len(ranked) - keep
		op.Schemas = maps.Clone(origSchemas)
		op.Dropped = slices.Clone(origDropped)
		for _, s := range ranked[:dropCount] {
			delete(op.Schemas, s.name)
			op.Dropped = append(op.Dropped, s.name)
		}
	})
}

// drop leaves out the largest schema, naming it; false once none is left.
func (o *operationOut) drop() bool {
	largest, size := "", -1
	for name, s := range o.Schemas {
		n, err := jsonSize(s)
		if err != nil {
			continue
		}
		if n > size || (n == size && name < largest) {
			largest, size = name, n
		}
	}
	if largest == "" {
		return false
	}
	delete(o.Schemas, largest)
	o.Dropped = append(o.Dropped, largest)
	return true
}

// unknown is the error for a name of kind the spec doesn't have, naming up
// to five of names sharing a word with it.
func unknown(kind, name string, names []string) error {
	want := nameWords(name)
	type near struct {
		name   string
		shared int
	}
	var found []near
	for _, n := range names {
		shared := 0
		for _, w := range nameWords(n) {
			if slices.Contains(want, w) {
				shared++
			}
		}
		if shared > 0 {
			found = append(found, near{n, shared})
		}
	}
	slices.SortStableFunc(found, func(a, b near) int { return cmp.Compare(b.shared, a.shared) })
	if len(found) == 0 {
		return fmt.Errorf("attn's API has no %s %s; api with no arguments lists the operations", kind, clean(name))
	}
	nearest := make([]string, 0, maxNearNames)
	for _, n := range found[:min(len(found), maxNearNames)] {
		nearest = append(nearest, n.name)
	}
	return fmt.Errorf("attn's API has no %s %s; near it: %s", kind, clean(name), strings.Join(nearest, ", "))
}

// maxNearNames bounds the names an unknown name's error offers.
const maxNearNames = 5

// nameWords is name's words, lower case: changeKeys and change_keys are
// change and keys.
func nameWords(name string) []string {
	var words []string
	var w []rune
	end := func() {
		if len(w) > 0 {
			words = append(words, strings.ToLower(string(w)))
			w = w[:0]
		}
	}
	for _, r := range name {
		switch {
		case unicode.IsUpper(r):
			end()
			w = append(w, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			w = append(w, r)
		default:
			end()
		}
	}
	end()
	return words
}

// methods are the keys of a path's item that are operations.
var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// parseSpec reads b, an OpenAPI document: its conventions, each operation
// in the order written, and its schemas.
func parseSpec(b []byte) (*spec, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("parse the spec: %w", err)
	}
	if len(doc.Content) != 1 {
		return nil, errors.New("the spec isn't one document")
	}
	root := doc.Content[0]
	sp := &spec{schemas: map[string]map[string]any{}}
	if d, ok := lookup(root, "info", "description").(string); ok {
		sp.conventions = strings.TrimSpace(d)
	}
	paths := child(root, "paths")
	for i := 0; paths != nil && i+1 < len(paths.Content); i += 2 {
		path, item := paths.Content[i].Value, paths.Content[i+1]
		for j := 0; j+1 < len(item.Content); j += 2 {
			method := item.Content[j].Value
			if !slices.Contains(methods, method) {
				continue
			}
			op, err := operationOf(strings.ToUpper(method), path, item.Content[j+1])
			if err != nil {
				return nil, err
			}
			sp.ops = append(sp.ops, op)
		}
	}
	schemas := child(child(root, "components"), "schemas")
	for i := 0; schemas != nil && i+1 < len(schemas.Content); i += 2 {
		s, ok := valueOf(schemas.Content[i+1]).(map[string]any)
		if !ok {
			return nil, fmt.Errorf("the schema %s isn't an object", schemas.Content[i].Value)
		}
		sp.schemas[schemas.Content[i].Value] = s
	}
	if len(sp.ops) == 0 {
		return nil, errors.New("the spec has no operations")
	}
	return sp, nil
}

// operationOf reads the operation at method and path from n.
func operationOf(method, path string, n *yaml.Node) (specOp, error) {
	body, ok := valueOf(n).(map[string]any)
	if !ok {
		return specOp{}, fmt.Errorf("%s %s isn't an object", method, path)
	}
	id, _ := body["operationId"].(string)
	if id == "" {
		return specOp{}, fmt.Errorf("%s %s has no operationId", method, path)
	}
	summary, _ := body["summary"].(string)
	op := specOp{ID: id, Method: method, Path: path, Summary: summary, body: body}
	refs(n, func(ref string) {
		if name, ok := strings.CutPrefix(ref, schemaRef); ok && !slices.Contains(op.names, name) {
			op.names = append(op.names, name)
		}
	})
	return op, nil
}

// refs calls fn with each $ref under n.
func refs(n *yaml.Node, fn func(string)) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "$ref" && n.Content[i+1].Kind == yaml.ScalarNode {
				fn(n.Content[i+1].Value)
			}
		}
	}
	for _, c := range n.Content {
		refs(c, fn)
	}
}

// child is the value of mapping n's key, nil for none.
func child(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// lookup is the value at keys under n, as JSON has it; nil for none.
func lookup(n *yaml.Node, keys ...string) any {
	for _, k := range keys {
		n = child(n, k)
	}
	if n == nil {
		return nil
	}
	return valueOf(n)
}

// valueOf is n as JSON has it: a mapping's keys as written, whatever YAML
// makes of them, so every mapping is an object.
func valueOf(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[n.Content[i].Value] = valueOf(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		s := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			s = append(s, valueOf(c))
		}
		return s
	case yaml.AliasNode:
		return valueOf(n.Alias)
	case yaml.DocumentNode:
		if len(n.Content) == 1 {
			return valueOf(n.Content[0])
		}
		return nil
	case yaml.ScalarNode:
		var v any
		if err := n.Decode(&v); err != nil {
			return n.Value
		}
		return v
	}
	return nil
}

func apiText(out apiOut) (string, error) {
	var b strings.Builder
	switch {
	case out.Operation != nil:
		op := out.Operation
		whole, err := json.MarshalIndent(op.Spec, "", "  ")
		if err != nil {
			return "", fmt.Errorf("write %s: %w", op.ID, err)
		}
		fmt.Fprintf(&b, "%s: %s %s, %s\n%s\n", op.ID, op.Method, op.Path, op.Summary, whole)
		for _, name := range slices.Sorted(maps.Keys(op.Schemas)) {
			schema, err := json.MarshalIndent(op.Schemas[name], "", "  ")
			if err != nil {
				return "", fmt.Errorf("write %s: %w", name, err)
			}
			fmt.Fprintf(&b, "\nschema %s:\n%s\n", name, schema)
		}
		if len(op.Dropped) > 0 {
			fmt.Fprintf(&b, "left out to fit, for schema to read: %s\n", strings.Join(op.Dropped, ", "))
		}
	case out.Schema != nil:
		whole, err := json.MarshalIndent(out.Schema.Schema, "", "  ")
		if err != nil {
			return "", fmt.Errorf("write %s: %w", out.Schema.Name, err)
		}
		fmt.Fprintf(&b, "%s:\n%s\n", out.Schema.Name, whole)
	default:
		b.WriteString(out.Conventions + "\n\n")
		for _, op := range out.Operations {
			fmt.Fprintf(&b, "%s: %s %s, %s\n", op.ID, op.Method, op.Path, op.Summary)
		}
	}
	return b.String() + "\n" + out.Note + "\n", nil
}
