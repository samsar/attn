// Package gitcommit reads, from a shell command line alone, whether it
// makes a git commit whose success its status reports, and the first line
// of the message. Each adapter passes its harness's shell call (Claude
// Code's Bash, OpenCode's shell); the output is never read.
package gitcommit

import (
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/textutil"
)

// maxRunes caps a commit message's first line.
const maxRunes = 120

// A commit is a command starting with git, maybe with -C or -c, then
// commit. Its message comes from -m (or -am and the like) or --message,
// quoted, bare or a here-document ("$(cat <<'EOF' … EOF)"), or from stdin
// (-F -) via a here-document: the two ways Claude Code writes most commits.
var (
	gitCommit   = regexp.MustCompile(`^(?:\s|\\\n)*git(?:\s+-[Cc]\s+\S+)*\s+(commit)(?:\s|$)`)
	dryRun      = regexp.MustCompile(`(?:^|\s)--dry-run(?:[\s=]|$)`)
	messageFlag = regexp.MustCompile(`\s-(?:[a-zA-Z]*m|-message)(?:\s+|=)`)
	stdinFlag   = regexp.MustCompile(`\s(?:-[a-zA-Z]*F|--file)(?:\s+|=)-(?:\s|$)`)
	hereDoc     = regexp.MustCompile(`<<-?\s*['"]?(\w+)['"]?[^\n]*\n`)
	// hereDocOp opens a here-document, its delimiter quoted or bare.
	hereDocOp = regexp.MustCompile(`^<<-?[ \t]*(?:'([^'\n]*)'|"([^"\n]*)"|\\?([A-Za-z0-9_]+))`)
)

// Message returns the first line of the message the shell command line
// commits with, or "" when attn can't read one (an editor, a file,
// --no-edit). commits is false when the line runs no git commit of its own
// (echo git commit), only a dry run, or a commit whose success the line's
// status doesn't report: piped on (git commit … | tail), or followed by
// ||, ;, & or a newline (git commit … || true). The call's failure is all
// attn sees of its result.
func Message(command string) (msg string, commits bool) {
	cmds := shellCommands(command)
	for k, c := range cmds {
		at := gitCommit.FindStringSubmatchIndex(command[c.start:c.stop])
		if at == nil {
			continue
		}
		if dryRun.MatchString(c.bare) || !statusSays(cmds[k:]) {
			return "", false
		}
		return messageOf(command, c.start+at[3], c.stop), true
	}
	return "", false
}

// messageOf returns the first line of the message of the commit in
// command[from:stop], or "". A here-document on its stdin follows stop.
func messageOf(command string, from, stop int) string {
	rest := command[from:stop]
	flag, stdin := messageFlag.FindStringIndex(rest), stdinFlag.FindStringIndex(rest)
	switch {
	case stdin != nil && (flag == nil || stdin[0] < flag[0]):
		return hereDocLine(command[from+stdin[1]:])
	case flag == nil:
		return ""
	}
	arg := rest[flag[1]:]
	if strings.HasPrefix(strings.TrimPrefix(arg, `"`), "$(cat") {
		return hereDocLine(arg)
	}
	return textutil.Clean(firstLine(shellWord(arg)), maxRunes)
}

// statusSays reports whether the line's final status tells how cmds[0]
// went: only && may follow it, so its failure fails the line. A pipe (the
// status is the last command's), or ||, ;, & or a newline after it, leaves
// that unknown.
func statusSays(cmds []shellCommand) bool {
	for i, c := range cmds {
		last := i == len(cmds)-1
		switch c.op {
		case "&&":
		case "|":
			if i == 0 {
				return false
			}
		case "", "\n", ";":
			if !last {
				return false
			}
		default: // "||", "&"
			return false
		}
	}
	return true
}

// shellCommand is one command of a line: its span [start, stop), followed
// by any here-documents it takes; bare, the text a shell reads outside
// quotes, substitutions, subshells and here-documents; and the operator
// after it (&&, ||, |, ;, & or newline; "" for the last).
type shellCommand struct {
	start, stop int
	bare        string
	op          string
}

// shellCommands splits s at shell operators outside quotes, $( … ),
// ( … ), ` … `, comments and here-document bodies. Empty commands are
// dropped, so a command after "git add &&" and a newline still follows &&.
func shellCommands(s string) []shellCommand {
	var (
		out    []shellCommand
		stack  []byte   // open quotes ('"') and parentheses ('('), innermost last
		bodies []string // delimiters of here-documents whose bodies start at the next newline
		start  int
		bare   strings.Builder
	)
	cut := func(stop, next int, op string) {
		if strings.TrimSpace(bare.String()) != "" {
			out = append(out, shellCommand{start: start, stop: stop, bare: bare.String(), op: op})
		}
		start = next
		bare.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if n := len(stack); n > 0 && stack[n-1] == '"' {
			switch {
			case c == '\\':
				i++
			case c == '"':
				stack = stack[:n-1]
			case c == '`':
				i = closing(s, i, '`')
			case strings.HasPrefix(s[i:], "$("):
				stack = append(stack, '(')
				i++
			}
			continue
		}
		top := len(stack) == 0
		switch {
		case c == '\\':
			i++
		case c == '\'', c == '`':
			i = closing(s, i, c)
		case c == '"', c == '(':
			stack = append(stack, c)
		case c == ')' && !top:
			stack = stack[:len(stack)-1]
		case c == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", s[i-1]) >= 0):
			i = lineEnd(s, i) - 1 // a comment runs to the line's end
		case c == '<' && !strings.HasPrefix(s[i:], "<<<") && hereDocOp.MatchString(s[i:]):
			m := hereDocOp.FindStringSubmatch(s[i:])
			bodies = append(bodies, m[1]+m[2]+m[3])
			i += len(m[0]) - 1
		case c == '\n':
			stop := i
			if len(bodies) > 0 {
				i, bodies = pastBodies(s, i, bodies), nil
			}
			if top {
				cut(stop, i+1, "\n")
			}
		case !top:
		case strings.HasPrefix(s[i:], "&&"), strings.HasPrefix(s[i:], "||"):
			cut(i, i+2, s[i:i+2])
			i++
		case c == '|' && (i == 0 || s[i-1] != '>'):
			n := 1
			if strings.HasPrefix(s[i:], "|&") {
				n = 2
			}
			cut(i, i+n, "|")
			i += n - 1
		case c == ';':
			cut(i, i+1, ";")
		case c == '&' && (i == 0 || (s[i-1] != '>' && s[i-1] != '<')) && !strings.HasPrefix(s[i:], "&>"):
			cut(i, i+1, "&")
		default:
			bare.WriteByte(c)
		}
	}
	cut(len(s), len(s), "")
	return out
}

// closing returns the index of the quote q closing the one at i, or the
// last index of s when unclosed.
func closing(s string, i int, q byte) int {
	if j := strings.IndexByte(s[i+1:], q); j >= 0 {
		return i + 1 + j
	}
	return len(s) - 1
}

// lineEnd returns the index of the newline ending i's line, or len(s).
func lineEnd(s string, i int) int {
	if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
		return i + j
	}
	return len(s)
}

// pastBodies skips the here-document bodies for delimiters, which follow
// the newline at i in turn. It returns the newline after the last
// delimiter, or len(s).
func pastBodies(s string, i int, delimiters []string) int {
	for _, d := range delimiters {
		for i < len(s) {
			end := lineEnd(s, i+1)
			line := s[i+1 : end]
			i = end
			if strings.TrimSpace(line) == d {
				break
			}
		}
	}
	return i
}

// hereDocLine returns the first non-blank line of the here-document s
// opens, or "".
func hereDocLine(s string) string {
	m := hereDoc.FindStringSubmatchIndex(s)
	if m == nil {
		return ""
	}
	delimiter := s[m[2]:m[3]]
	for line := range strings.SplitSeq(s[m[1]:], "\n") {
		switch line = strings.TrimSpace(line); {
		case line == delimiter:
			return ""
		case line != "":
			return textutil.Clean(line, maxRunes)
		}
	}
	return ""
}

// shellWord returns the word s starts with: a quoted string (a backslash
// in double quotes escaping the next character), or up to the next space.
func shellWord(s string) string {
	switch {
	case strings.HasPrefix(s, "'"):
		word, _, _ := strings.Cut(s[1:], "'")
		return word
	case strings.HasPrefix(s, `"`):
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch c := s[i]; {
			case c == '"':
				return b.String()
			case c == '\\' && i+1 < len(s):
				i++
				b.WriteByte(s[i])
			default:
				b.WriteByte(c)
			}
		}
		return b.String()
	}
	word, _, _ := strings.Cut(s, " ")
	return word
}

// firstLine returns s's first non-blank line.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
