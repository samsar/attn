// Package hookfile edits the file a harness reads its hooks from, such as
// Claude Code's settings.json, the way a person would: it inserts and
// deletes attn's own entries as text, leaving every other byte in place.
// Edit replaces the file atomically, with a backup, and only if nothing
// else changed it meanwhile. The file is a JSON object whose hooks: maps
// each event to a list of groups, each with a list of commands.
package hookfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrNotEditable: the file isn't a JSON object attn can edit, so attn
// leaves it alone.
var ErrNotEditable = errors.New("not a settings file attn can edit")

// node is one JSON value of a document, located by its text.
type node struct {
	start, end int    // its text is doc[start:end]
	kind       byte   // '{', '[', '"', or 0 for a number, true, false or null
	items      []item // an object's members, or an array's elements, in order
	str        string // a string's value
}

// item is a member of an object, or an element of an array.
type item struct {
	start int    // where its text begins: the key's quote, or the value
	key   string // a member's key
	val   *node
}

func (i item) end() int { return i.val.end }

// parse parses doc, which must be one JSON object.
func parse(doc []byte) (*node, error) {
	if !json.Valid(doc) {
		return nil, fmt.Errorf("%w: it isn't valid JSON", ErrNotEditable)
	}
	p := parser{doc: doc}
	root := p.value()
	if p.err != nil {
		return nil, p.err
	}
	if root.kind != '{' {
		return nil, fmt.Errorf("%w: it isn't a JSON object", ErrNotEditable)
	}
	return root, nil
}

// parser walks a document json.Valid has accepted, so it needn't check
// what it reads.
type parser struct {
	doc []byte
	pos int
	err error // the first string that didn't decode, which json.Valid rules out
}

func (p *parser) space() {
	for p.pos < len(p.doc) && strings.IndexByte(" \t\r\n", p.doc[p.pos]) >= 0 {
		p.pos++
	}
}

func (p *parser) value() *node {
	p.space()
	n := &node{start: p.pos}
	switch c := p.doc[p.pos]; c {
	case '{', '[':
		n.kind = c
		p.pos++
		p.items(n, c == '{')
	case '"':
		n.kind = '"'
		n.str = p.string()
	default:
		for p.pos < len(p.doc) && strings.IndexByte(",]} \t\r\n", p.doc[p.pos]) < 0 {
			p.pos++
		}
	}
	n.end = p.pos
	return n
}

// items reads a container's items through its closing bracket.
func (p *parser) items(n *node, object bool) {
	for {
		p.space()
		if c := p.doc[p.pos]; c == '}' || c == ']' {
			p.pos++
			return
		}
		it := item{start: p.pos}
		if object {
			it.key = p.string()
			p.space()
			p.pos++ // the colon
		}
		it.val = p.value()
		n.items = append(n.items, it)
		p.space()
		if p.doc[p.pos] == ',' {
			p.pos++
		}
	}
}

func (p *parser) string() string {
	start := p.pos
	p.pos++
	for p.doc[p.pos] != '"' {
		if p.doc[p.pos] == '\\' {
			p.pos++
		}
		p.pos++
	}
	p.pos++
	var s string
	if err := json.Unmarshal(p.doc[start:p.pos], &s); err != nil && p.err == nil {
		p.err = fmt.Errorf("%w: %w", ErrNotEditable, err)
	}
	return s
}

// member returns the object's member named key: the last one, as
// JavaScript reads a repeated key.
func (n *node) member(key string) (int, *node) {
	for i, it := range slices.Backward(n.items) {
		if it.key == key {
			return i, it.val
		}
	}
	return -1, nil
}

// stringMember returns the object's member key if it is a string, or "".
func (n *node) stringMember(key string) string {
	if _, v := n.member(key); v != nil && v.kind == '"' {
		return v.str
	}
	return ""
}

// layout is how a document is written: on one line, or one item per line
// indented by unit per level.
type layout struct {
	pretty bool
	unit   string
}

// layoutOf detects how doc lays out its top level. An empty object is
// taken as pretty with two spaces, as Claude Code writes it.
func layoutOf(doc []byte, root *node) layout {
	if len(root.items) == 0 {
		return layout{pretty: true, unit: "  "}
	}
	gap := string(doc[root.start+1 : root.items[0].start])
	_, unit, pretty := strings.CutLast(gap, "\n")
	return layout{pretty: pretty, unit: unit}
}

func indentAt(doc []byte, pos int) string {
	lineStart := strings.LastIndexByte(string(doc[:pos]), '\n') + 1
	end := lineStart
	for end < pos && (doc[end] == ' ' || doc[end] == '\t') {
		end++
	}
	return string(doc[lineStart:end])
}

// edit is text to insert at a position, or a span to delete.
type edit struct {
	at, end int // delete doc[at:end], then insert text at at
	text    string
}

// apply makes edits, which must not overlap, to doc. Insertions at one
// position go in the order given.
func apply(doc []byte, edits []edit) []byte {
	sorted := slices.Clone(edits)
	slices.SortStableFunc(sorted, func(a, b edit) int { return a.at - b.at })
	var out []byte
	last := 0
	for _, e := range sorted {
		out = append(out, doc[last:e.at]...)
		out = append(out, e.text...)
		last = e.end
	}
	return append(out, doc[last:]...)
}

// appendItem returns the edit that adds text, an item rendered for l, as
// the last item of c, an object or array in doc.
func appendItem(doc []byte, c *node, text string, l layout) edit {
	if len(c.items) == 0 {
		if !l.pretty {
			return edit{at: c.start + 1, end: c.start + 1, text: text}
		}
		outer := indentAt(doc, c.start)
		return edit{at: c.start + 1, end: c.start + 1, text: "\n" + outer + l.unit + text + "\n" + outer}
	}
	last := c.items[len(c.items)-1]
	sep := ","
	if l.pretty {
		sep += "\n" + indentAt(doc, last.start)
	}
	return edit{at: last.end(), end: last.end(), text: sep + text}
}

// removeItem returns the edit that deletes item i of c with its separator
// (before it, or after it for the first of several). It is the inverse of
// appendItem, so removing an added item restores the original bytes; a
// sole item goes with the line break appendItem added.
func removeItem(doc []byte, c *node, i int) edit {
	switch {
	case len(c.items) == 1:
		end := c.items[0].end()
		if brk := "\n" + indentAt(doc, c.start); strings.HasPrefix(string(doc[end:c.end]), brk) {
			end += len(brk)
		}
		return edit{at: c.start + 1, end: end}
	case i > 0:
		return edit{at: c.items[i-1].end(), end: c.items[i].end()}
	}
	return edit{at: c.items[0].start, end: c.items[1].start}
}

// render renders v as an item at indentation indent. HTML characters are
// not escaped, so a hook's command reads as typed (2>/dev/null, &&).
func render(v any, indent string, l layout) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if l.pretty {
		enc.SetIndent(indent, l.unit)
	}
	if err := enc.Encode(v); err != nil {
		return "", fmt.Errorf("render a hook: %w", err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
