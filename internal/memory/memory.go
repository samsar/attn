// Package memory is the chief of staff's memory in pure Go: whose log a note
// is in, a note's line, and recall's quoting. attn.db keeps the notes;
// nothing here reads or writes it.
package memory

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxText is the most bytes a note holds.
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

// Source is who wrote a note. A log may hold notes of a source attn no
// longer writes, handoff.
type Source string

const (
	SourceYou   Source = "you"
	SourceChief Source = "chief"
)

// Cut returns s cut to most bytes at a rune's edge, its last rune "…"
// where it was cut, so a note always fits its column.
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

// Note is a note as its scope's log keeps it: its place there, when, who
// wrote it, and its line, "" once forgotten.
type Note struct {
	Pos       int
	At        time.Time
	Source    Source
	Text      string
	Forgotten bool
}

// Render is n, of scope, as the desk reads it, its place first: "you #12 ·
// 2026-10-21 · chief · …".
func (n Note) Render(scope Scope) string {
	return fmt.Sprintf("%s #%d · %s · %s · %s", scope, n.Pos, n.At.Format(time.DateOnly), n.Source, n.Text)
}

// Split is how a view of budget lines divides between two scopes of na and
// nb notes: half each, a scope that needs fewer leaving the rest to the
// other.
func Split(budget, na, nb int) (a, b int) {
	a = min(na, budget-budget/2)
	b = min(nb, budget-a)
	a = min(na, budget-b)
	return a, b
}
