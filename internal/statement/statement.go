// Package statement checks the SQL that attn mcp's sql tool runs. The
// driver has no authorizer and runs every statement in a string, so attn
// accepts only one statement (a ; only at its end), starting with SELECT
// or WITH, with no parameters, ignoring comments and quoted text.
//
// This is one of three fences: the attn.db copy holds only its views, and
// the connection is read-only with ATTACH off, so a statement that slips
// through and writes, or reads another file, still fails
// (internal/store/sqlite).
package statement

import (
	"errors"
	"strings"
)

// MaxBytes is the longest statement sql takes.
const MaxBytes = 16 << 10

// ErrRefused is returned for anything other than one SELECT or WITH.
var ErrRefused = errors.New("attn runs one SELECT or WITH statement, nothing else")

// QueryError is SQLite refusing a statement, or a statement timing out,
// in words for the caller.
type QueryError struct{ Words string }

func (e *QueryError) Error() string { return e.Words }

// Check returns s, a single SELECT or WITH statement, without its closing
// ; and any trailing comments or space, so it can be wrapped. It returns
// ErrRefused for anything else: two statements, another kind (PRAGMA,
// ATTACH, DETACH, VACUUM, EXPLAIN...), nothing, an unclosed quote, a
// parameter, a NUL (where SQLite stops reading but the driver might not),
// or more than MaxBytes.
func Check(s string) (string, error) {
	if len(s) > MaxBytes || strings.ContainsRune(s, 0) {
		return "", ErrRefused
	}
	code, ok := codeOf(s)
	if !ok || strings.ContainsAny(code, parameterMarks) {
		return "", ErrRefused
	}
	end := len(strings.TrimRight(code, " ;"))
	start := len(code) - len(strings.TrimLeft(code, " "))
	if end == 0 || strings.ContainsRune(code[:end], ';') {
		return "", ErrRefused
	}
	word := code[start:end]
	if n := strings.IndexFunc(word, func(r rune) bool { return !isWordRune(r) }); n >= 0 {
		word = word[:n]
	}
	if first := strings.ToUpper(word); first != "SELECT" && first != "WITH" {
		return "", ErrRefused
	}
	return s[:end], nil
}

// parameterMarks start SQLite parameters, which sql accepts none of: ?,
// and :, @, $ and # before a name. SQLite reads a TCL-style $a(…) up to a
// space or its ), quotes included, where codeOf would see a quoted text,
// so any of these is refused before the two readings can disagree. This
// also refuses a $ inside a name, which SQLite allows unless quoted.
const parameterMarks = "?:@$#"

// codeOf returns s with comments blanked to spaces and quoted text ('…',
// "…", `…`, […]) to dots, byte offsets kept, as SQLite's tokenizer reads
// them (apart from parameters). A doubled quote inside its own quotes is
// a literal quote; a block comment runs to */ or the end, a line comment
// to the line end. Whitespace becomes a space. ok is false for an
// unclosed quote, which SQLite refuses too.
func codeOf(s string) (string, bool) {
	b := []byte(s)
	for i := 0; i < len(b); {
		c := b[i]
		n := 1
		switch {
		case c == '-' && i+1 < len(b) && b[i+1] == '-':
			n = len(b) - i
			if end := strings.IndexByte(s[i:], '\n'); end >= 0 {
				n = end + 1
			}
			fill(b[i:i+n], ' ')
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			n = len(b) - i
			if end := strings.Index(s[i+2:], "*/"); end >= 0 {
				n = 2 + end + 2
			}
			fill(b[i:i+n], ' ')
		case c == '\'' || c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			var ok bool
			if n, ok = quoted(s[i:], end, c != '['); !ok {
				return "", false
			}
			fill(b[i:i+n], '.')
		case c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			b[i] = ' '
		}
		i += n
	}
	return string(b), true
}

func fill(b []byte, c byte) {
	for i := range b {
		b[i] = c
	}
}

// quoted returns the length of the quoted text at the start of s, quotes
// included, closed by end; when doubles is set, a doubled end is a
// literal. ok is false when it isn't closed.
func quoted(s string, end byte, doubles bool) (int, bool) {
	for i := 1; i < len(s); i++ {
		if s[i] != end {
			continue
		}
		if doubles && i+1 < len(s) && s[i+1] == end {
			i++
			continue
		}
		return i + 1, true
	}
	return 0, false
}

func isWordRune(r rune) bool {
	return r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}
