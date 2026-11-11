package model

import (
	"regexp"
	"strings"
)

// uuid matches iTerm2's session id and Ghostty's terminal id, in either
// case.
const uuid = `[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}`

// rexUUID is the UUID in Rex's ids, which Rex writes in lowercase.
const rexUUID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var (
	terminalID = regexp.MustCompile(`^` + uuid + `$`)
	// rexPane is a Rex pane's id as attn keeps it (RexPane).
	rexPane = regexp.MustCompile(`^(session:` + rexUUID + `)/(block:` + rexUUID + `)$`)
	// Rex ids for a session, a block (pane) and a window (tab) are never
	// reused.
	rexSession = regexp.MustCompile(`^session:` + rexUUID + `$`)
	rexBlock   = regexp.MustCompile(`^block:` + rexUUID + `$`)
	rexWindow  = regexp.MustCompile(`^window:` + rexUUID + `$`)
)

// tty matches a terminal device: /dev/ttys012 on macOS, /dev/pts/3 on
// Linux.
var tty = regexp.MustCompile(`^/dev/(pts/[0-9]+|[a-z0-9]+)$`)

// ValidTTY reports whether s is a terminal device path, safe to pass as is
// on a command line and in a tmux note.
func ValidTTY(s string) bool { return tty.MatchString(s) }

// ValidTerminalID reports whether id looks like an iTerm2, Ghostty or Rex
// tab or split id. attn trusts it only as a name: it reaches the app as
// an argument, which addresses that tab or misses.
func ValidTerminalID(id string) bool { return terminalID.MatchString(id) || rexPane.MatchString(id) }

// ValidUUID reports whether id is an iTerm2 or Ghostty id, the only kind
// their scripts accept.
func ValidUUID(id string) bool { return terminalID.MatchString(id) }

// NamesTab reports whether id is how t names a tab in the tab's
// environment (TerminalIDIn). Terminals that set no such id, Ghostty
// among them, report false: an id a run there carries was inherited from
// another terminal.
func (t Terminal) NamesTab(id string) bool {
	switch t {
	case TerminalITerm2:
		return terminalID.MatchString(id)
	case TerminalRex:
		return rexPane.MatchString(id)
	case TerminalGhostty, TerminalApple, TerminalVSCode, TerminalTmux:
	}
	return false
}

// TerminalIDIn is the tab id a process's environment names: Rex's pane
// (REX_SESSION, REX_BLOCK), else iTerm2's session (ITERM_SESSION_ID), else
// "". Rex comes first because a Rex pane can inherit ITERM_SESSION_ID from
// wherever Rex's server started, while iTerm2 sessions never carry
// REX_BLOCK. The daemon decides which app it really is from the process's
// ancestry (NamesTab).
func TerminalIDIn(getenv func(string) string) string {
	if pane := RexPane(getenv("REX_SESSION"), getenv("REX_BLOCK")); pane != "" {
		return pane
	}
	return ITermSession(getenv("ITERM_SESSION_ID"))
}

// RexPane is attn's id for a Rex pane: session:<uuid>/block:<uuid>, as
// Rex addresses a block within its session; "" unless both are valid.
func RexPane(session, block string) string {
	if !rexSession.MatchString(session) || !rexBlock.MatchString(block) {
		return ""
	}
	return session + "/" + block
}

// ParseRexPane splits a RexPane id; ok is false for anything else.
func ParseRexPane(pane string) (session, block string, ok bool) {
	m := rexPane.FindStringSubmatch(pane)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// ValidRexWindow reports whether s is a Rex window (tab) id.
func ValidRexWindow(s string) bool { return rexWindow.MatchString(s) }

// iTermWhere is the w0t2p1 prefix of ITERM_SESSION_ID: the window the
// session started in, its tab and its pane. iTerm2 gives a tab its number
// when its first session starts, unique in that window then, and the tab
// keeps it wherever it moves (PTYTab's tabNumberForItermSessionId).
var iTermWhere = regexp.MustCompile(`^(w[0-9]+t[0-9]+)p[0-9]+$`)

// iTermTab is the window and tab of iTermWhere (w0t2).
var iTermTab = regexp.MustCompile(`^w[0-9]+t[0-9]+$`)

// ITermSession is the UUID of an ITERM_SESSION_ID (w0t2p1:<UUID>), the
// session's lifelong id in iTerm2's scripting; "" when env isn't one.
func ITermSession(env string) string {
	_, id := parseITermSession(env)
	return id
}

// ITermTab is the w0t2 part of an ITERM_SESSION_ID. Every session started
// in one tab shares it, which tells a split from another tab, unless the
// tab moved windows in between. "" when env isn't one.
func ITermTab(env string) string {
	tab, _ := parseITermSession(env)
	return tab
}

// ValidTab reports whether s is a tab as attn attach notes it: iTerm2's
// (ITermTab) or a Rex window id.
func ValidTab(s string) bool { return iTermTab.MatchString(s) || rexWindow.MatchString(s) }

func parseITermSession(env string) (tab, id string) {
	where, id, ok := strings.Cut(env, ":")
	m := iTermWhere.FindStringSubmatch(where)
	if !ok || m == nil || !terminalID.MatchString(id) {
		return "", ""
	}
	return m[1], id
}
