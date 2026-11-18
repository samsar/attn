// Package memory is the chief of staff's memory in pure Go: a log of
// one-line notes per scope, a binary counter of summaries over it, the
// fixed-size view a desk begins from, and recall's quoting. attn.db keeps
// the notes and the summaries; nothing here reads or writes it.
//
// Node (k, i) covers the log's positions [i·2^k, (i+1)·2^k); level 0 is the
// notes themselves. Appending the note at n completes, like a binary
// counter's carries, every node (k, (n+1)/2^k − 1) with (n+1) mod 2^k = 0,
// each merged from its two children's lines alone, so a merge reads two
// lines however long the log.
package memory

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxText is the most bytes a note or a summary holds.
const MaxText = 280

// Lines is a wake view's size unless asked for fewer: about 8k tokens.
const Lines = 96

// Scope is whose log a note is in: yours, a project's (a folder), or an
// agent's.
type Scope string

// You is your scope; a project's and an agent's are their prefix and its
// folder or id.
const You Scope = "you"

const (
	projectPrefix = "project:"
	agentPrefix   = "agent:"
)

// Project is the scope of the project in folder.
func Project(folder string) Scope { return Scope(projectPrefix + folder) }

// Folder is a project scope's folder, "" for any other.
func (s Scope) Folder() string {
	folder, ok := strings.CutPrefix(string(s), projectPrefix)
	if !ok {
		return ""
	}
	return folder
}

// Kind is the scope's kind as logs name it, never its folder or id: you,
// project or agent.
func (s Scope) Kind() string {
	switch {
	case s == You:
		return "you"
	case strings.HasPrefix(string(s), projectPrefix):
		return "project"
	}
	return "agent"
}

// ErrScope means a string names no scope.
var ErrScope = errors.New("a scope is you, project:<folder> or agent:<id>")

// ParseScope reads s as a scope: you, project: and an absolute folder, or
// agent: and an id.
func ParseScope(s string) (Scope, error) {
	switch {
	case s == string(You):
		return You, nil
	case strings.HasPrefix(s, projectPrefix) && strings.HasPrefix(s[len(projectPrefix):], "/"):
		return Scope(s), nil
	case strings.HasPrefix(s, agentPrefix) && len(s) > len(agentPrefix):
		return Scope(s), nil
	}
	return "", fmt.Errorf("%w, not %q", ErrScope, s)
}

// Source is who wrote a note.
type Source string

const (
	SourceYou        Source = "you"
	SourceChief      Source = "chief"
	SourceHandoff    Source = "handoff"
	SourceCard       Source = "card"
	SourceExtraction Source = "extraction"
)

// Node is a place in a scope's tree: level 0 is the note at Idx, level k a
// summary of 2^k notes.
type Node struct {
	Level int `json:"level"`
	Idx   int `json:"idx"`
}

// Span is the positions n covers, [lo, hi).
func (n Node) Span() (lo, hi int) { return n.Idx << n.Level, (n.Idx + 1) << n.Level }

// Children are the two nodes a summary is merged from; a level-1 node's
// are notes.
func (n Node) Children() (Node, Node) {
	return Node{Level: n.Level - 1, Idx: 2 * n.Idx}, Node{Level: n.Level - 1, Idx: 2*n.Idx + 1}
}

// Parent is the node n is half of.
func (n Node) Parent() Node { return Node{Level: n.Level + 1, Idx: n.Idx / 2} }

func (n Node) String() string {
	if n.Level == 0 {
		return fmt.Sprintf("#%d", n.Idx)
	}
	return fmt.Sprintf("%d:%d", n.Level, n.Idx)
}

// Due is the summaries the note at pos completes, bottom-up: each comes
// due as the note is appended.
func Due(pos int) []Node {
	var out []Node
	n := pos + 1
	for k := 1; n%(1<<k) == 0; k++ {
		out = append(out, Node{Level: k, Idx: n>>k - 1})
	}
	return out
}

// Above is the complete summaries over the note at pos in a log of n
// notes, bottom-up: those a forget of it makes due again.
func Above(pos, n int) []Node {
	var out []Node
	for k := 1; ; k++ {
		node := Node{Level: k, Idx: pos >> k}
		if _, hi := node.Span(); hi > n {
			return out
		}
		out = append(out, node)
	}
}

// Cover is the canonical cover of a log of n notes: a node for each binary
// digit of n, oldest and broadest first.
func Cover(n int) []Node {
	var out []Node
	lo := 0
	for k := 62; k >= 0; k-- {
		if n&(1<<k) != 0 {
			out = append(out, Node{Level: k, Idx: lo >> k})
			lo += 1 << k
		}
	}
	return out
}

// Cut returns s cut to most bytes at a rune's edge, its last rune "…"
// where it was cut, so a note or a summary always fits its column.
func Cut(s string, most int) string {
	if len(s) <= most {
		return s
	}
	const ellipsis = "…"
	end := most - len(ellipsis)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.TrimRight(s[:end], " ") + ellipsis
}

// Forgotten is what a summary over two forgotten halves says, written by
// attn with no model.
const Forgotten = "(forgotten)"

// Note is a note as the view reads it.
type Note struct {
	Pos       int       `json:"pos"`
	At        time.Time `json:"at"`
	Source    Source    `json:"source"`
	Text      string    `json:"text"`
	Forgotten bool      `json:"forgotten,omitempty"`
}

// Summary is a node's line, Merged once the compactor (or attn, for a
// forgotten pair) wrote it since it last came due.
type Summary struct {
	Text   string
	Merged bool
}

// Log is a scope's notes, dense by position, and its summaries.
type Log struct {
	Scope Scope
	Notes []Note
	Nodes map[Node]Summary
}

// Upto is l's first n notes, as a desk's view kept them at its start; the
// summaries over them stay, merged since or not.
func (l Log) Upto(n int) Log {
	if n < len(l.Notes) {
		l.Notes = l.Notes[:max(n, 0)]
	}
	return l
}

// merged reports whether n's line can stand for its notes.
func (l Log) merged(n Node) bool {
	if n.Level == 0 {
		return true
	}
	return l.Nodes[n].Merged
}
