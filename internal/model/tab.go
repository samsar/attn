package model

import (
	"path/filepath"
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
	// numbered is a window of kitty's or a pane of WezTerm's as attn keeps it
	// (KittyWindow, WezTermPane): each app numbers its own from 0 or 1 in every
	// process, so the process's pid goes before the number.
	numbered = regexp.MustCompile(`^(kitty|wezterm):([1-9][0-9]{0,9})/([0-9]{1,10})$`)
)

// tty matches a terminal device: /dev/ttys012 on macOS, /dev/pts/3 on
// Linux.
var tty = regexp.MustCompile(`^/dev/(pts/[0-9]+|[a-z0-9]+)$`)

// ValidTTY reports whether s is a terminal device path, safe to pass as is
// on a command line and in a tmux note.
func ValidTTY(s string) bool { return tty.MatchString(s) }

// ValidTerminalID reports whether id looks like a tab or split id of a
// terminal attn drives. attn trusts it only as a name: it reaches the app as
// an argument, which addresses that tab or misses.
func ValidTerminalID(id string) bool {
	return terminalID.MatchString(id) || rexPane.MatchString(id) || numbered.MatchString(id)
}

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
	case TerminalKitty:
		_, _, ok := ParseKittyWindow(id)
		return ok
	case TerminalWezTerm:
		_, _, ok := ParseWezTermPane(id)
		return ok
	case TerminalGhostty, TerminalApple, TerminalVSCode, TerminalTmux:
	}
	return false
}

// TerminalIDIn is the tab id a process's environment names: Rex's pane
// (REX_SESSION, REX_BLOCK), else kitty's window or WezTerm's pane, else
// iTerm2's session (ITERM_SESSION_ID), else "". An app started from another's
// shell passes that one's variables on, so kitty and WezTerm are told by what
// each sets anew in every window, TERM and TERM_PROGRAM. Rex comes first because a Rex pane can inherit ITERM_SESSION_ID from
// wherever Rex's server started, while iTerm2 sessions never carry
// REX_BLOCK. The daemon decides which app it really is from the process's
// ancestry (NamesTab).
func TerminalIDIn(getenv func(string) string) string {
	if pane := RexPane(getenv("REX_SESSION"), getenv("REX_BLOCK")); pane != "" {
		return pane
	}
	kitty := KittyWindow(getenv("KITTY_PID"), getenv("KITTY_WINDOW_ID"))
	if kitty != "" && getenv("TERM") == "xterm-kitty" {
		return kitty
	}
	if getenv("TERM_PROGRAM") == "WezTerm" {
		return WezTermPaneIn(getenv)
	}
	if session := ITermSession(getenv("ITERM_SESSION_ID")); session != "" {
		return session
	}
	return kitty
}

// KittyWindow is attn's id for window number of the kitty that is process pid
// (KITTY_PID, KITTY_WINDOW_ID): kitty:<pid>/<number>, "" unless both are
// numbers.
func KittyWindow(pid, number string) string { return numberedID("kitty", pid, number) }

// ParseKittyWindow splits a KittyWindow id; ok is false for anything else.
func ParseKittyWindow(id string) (pid, number string, ok bool) { return parseNumbered("kitty", id) }

// WezTermSocket begins the name of the socket a WezTerm listens on, its pid
// the rest.
const WezTermSocket = "gui-sock-"

// WezTermPane is attn's id for pane number of the WezTerm that is process pid:
// wezterm:<pid>/<number>, "" unless both are numbers.
func WezTermPane(pid, number string) string { return numberedID("wezterm", pid, number) }

// WezTermPaneIn is the pane a process's environment names (WEZTERM_PANE), its
// WezTerm's pid read from its socket's name (WEZTERM_UNIX_SOCKET).
func WezTermPaneIn(getenv func(string) string) string {
	pid, ok := strings.CutPrefix(filepath.Base(getenv("WEZTERM_UNIX_SOCKET")), WezTermSocket)
	if !ok {
		return ""
	}
	return WezTermPane(pid, getenv("WEZTERM_PANE"))
}

// ParseWezTermPane splits a WezTermPane id; ok is false for anything else.
func ParseWezTermPane(id string) (pid, number string, ok bool) { return parseNumbered("wezterm", id) }

func numberedID(app, pid, number string) string {
	id := app + ":" + pid + "/" + number
	if !numbered.MatchString(id) {
		return ""
	}
	return id
}

func parseNumbered(app, id string) (pid, number string, ok bool) {
	m := numbered.FindStringSubmatch(id)
	if m == nil || m[1] != app {
		return "", "", false
	}
	return m[2], m[3], true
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
