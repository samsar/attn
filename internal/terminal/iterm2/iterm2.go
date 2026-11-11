// Package iterm2 focuses agents' tabs in iTerm2, and opens tabs and splits
// there, through AppleScript (iTerm2.sdef: a session's id and tty, a
// window's id, select on a window, tab and session, the current window
// and its current session, a window's create tab and a session's split,
// each with a command).
//
// Every script asks iTerm2 for what it needs of every session in one
// request (`id of every session of every tab of every window`, a list per
// window of lists per tab) and searches the answer itself: iTerm2 answers
// one request in about the same time whatever it holds, whereas asking
// each session in turn took about 37 ms per session (0.68 s with 18). A
// session is found by its id, which iTerm2 keeps for the session's life
// wherever its tab moves, or by its tty when attn knows no id or iTerm2
// has no session with it.
package iterm2

import (
	"context"
	"fmt"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// app is iTerm2's name in errors.
const app = "iTerm2"

// handlers are script handlers that work on iTerm2's answers without
// further requests. sessionAt finds wanted in nested, an answer about
// every session of every tab of every window, as {window, tab, session},
// or missing value. A session whose value iTerm2 couldn't read (opening
// or closing) is missing value there and matches nothing. ttyNames gives
// both names iTerm2 may use for a tty, with and without /dev/.
const handlers = `
on sessionAt(nested, wanted)
	repeat with w from 1 to count of nested
		set windowTabs to item w of nested
		repeat with t from 1 to count of windowTabs
			set tabSessions to item t of windowTabs
			repeat with s from 1 to count of tabSessions
				if wanted contains {item s of tabSessions} then return {w, t, s}
			end repeat
		end repeat
	end repeat
	return missing value
end sessionAt

on ttyNames(ttyPath)
	if ttyPath starts with "/dev/" and (length of ttyPath) > 5 then return {ttyPath, text 6 thru -1 of ttyPath}
	return {ttyPath}
end ttyNames
`

// focusScript selects the session whose id is item 2 of argv, else the
// one whose tty is item 1, with its tab and window, and brings iTerm2 to
// the front: one request for every session's id, and a second for every
// tty only when no session has the id. It returns the selected session's
// id, which finds it again at once, and never launches iTerm2. The window
// is addressed by id, so selecting it, which reorders windows, leaves the
// tab and session addresses valid.
//
// Found by id, the session's id is the one asked for, in the answer it
// was found in. Found by tty, the id is read from the selected session in
// one more request, since a session opening or closing between the two
// answers shifts positions in the first, where the tty's position could
// hold another session's id. A session whose id can't be read then
// (closing) is still focused.
const focusScript = `on run argv
	set wantedTTY to item 1 of argv
	set wantedID to item 2 of argv
	if application id "com.googlecode.iterm2" is not running then return "none"
	tell application id "com.googlecode.iterm2"
		set sessionIDs to id of every session of every tab of every window
		set found to missing value
		if wantedID is not "" then set found to my sessionAt(sessionIDs, {wantedID})
		set byID to found is not missing value
		if not byID then set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(wantedTTY))
		if found is missing value then return "none"
		set {w, t, s} to found
		set windowID to id of window w
		select window id windowID
		select tab t of window id windowID
		select session s of tab t of window id windowID
		activate
		set foundID to missing value
		if byID then
			set foundID to item s of item t of item w of sessionIDs
		else
			try
				set foundID to id of session s of tab t of window id windowID
			end try
		end if
	end tell
	if class of foundID is text then return foundID
	return "focused"
end run
` + handlers

// tabScript opens a tab running item 2 of argv in the window of the
// board's session, whose tty is item 1, and brings iTerm2 to the front; a
// window's new tab is its selected one. The board's session is usually
// iTerm2's current one (a key was just pressed in it), which one request
// checks; otherwise it is found among every session's tty in one more. It
// reads nothing of the new tab, which attn finds again by the tty of the
// terminal attached to the agent.
const tabScript = `on run argv
	set boardTTY to item 1 of argv
	set commandLine to item 2 of argv
	if application id "com.googlecode.iterm2" is not running then return "none"
	tell application id "com.googlecode.iterm2"
		if my isBoard(boardTTY) then
			tell current window to create tab with default profile command commandLine
		else
			set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(boardTTY))
			if found is missing value then return "none"
			set windowID to id of window (item 1 of found)
			select window id windowID
			tell window id windowID to create tab with default profile command commandLine
		end if
		activate
	end tell
	return "opened"
end run
` + boardHandler + handlers

// splitScript splits the board's session, whose tty is item 1 of argv,
// found as tabScript finds it, running item 2 in a new session to its
// right (a vertical split, iTerm2's ⌘D), which it selects, and brings
// iTerm2 to the front. A new session it can't select is left as iTerm2
// made it.
const splitScript = `on run argv
	set boardTTY to item 1 of argv
	set commandLine to item 2 of argv
	if application id "com.googlecode.iterm2" is not running then return "none"
	tell application id "com.googlecode.iterm2"
		if my isBoard(boardTTY) then
			tell current session of current window to set newSession to (split vertically with default profile command commandLine)
		else
			set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(boardTTY))
			if found is missing value then return "none"
			set {w, t, s} to found
			set windowID to id of window w
			select window id windowID
			select tab t of window id windowID
			tell session s of tab t of window id windowID to set newSession to (split vertically with default profile command commandLine)
		end if
		try
			select newSession
		end try
		activate
	end tell
	return "opened"
end run
` + boardHandler + handlers

// typeScript types item 3 of argv, then Enter, into the session whose id
// is item 2, else the one whose tty is item 1, as if typed there (iTerm2's
// write text), without bringing it or iTerm2 to the front: one request for
// every session's id, a second for every tty only when no session has the
// id. Its window is addressed by id, as in focusScript.
const typeScript = `on run argv
	set wantedTTY to item 1 of argv
	set wantedID to item 2 of argv
	set commandLine to item 3 of argv
	if application id "com.googlecode.iterm2" is not running then return "none"
	tell application id "com.googlecode.iterm2"
		set found to missing value
		if wantedID is not "" then set found to my sessionAt(id of every session of every tab of every window, {wantedID})
		if found is missing value then set found to my sessionAt(tty of every session of every tab of every window, my ttyNames(wantedTTY))
		if found is missing value then return "none"
		set {w, t, s} to found
		set windowID to id of window w
		tell session s of tab t of window id windowID to write text commandLine
	end tell
	return "typed"
end run
` + handlers

// boardHandler defines isBoard, which reports whether the current session
// of iTerm2's current window is the board's, on boardTTY; false when
// iTerm2 has no current window or can't report its session's tty.
const boardHandler = `
on isBoard(boardTTY)
	try
		tell application id "com.googlecode.iterm2" to set currentTTY to tty of current session of current window
		return my ttyNames(boardTTY) contains {currentTTY}
	end try
	return false
end isBoard
`

// Terminal is the iTerm2 adapter.
type Terminal struct {
	run terminal.Script
}

// New returns the iTerm2 adapter, running its scripts with run.
func New(run terminal.Script) Terminal { return Terminal{run: run} }

// CanFocus reports whether ref has a tty to find its session by.
func (Terminal) CanFocus(ref terminal.Ref) bool {
	return strings.HasPrefix(ref.TTY, "/dev/")
}

// Focus selects the session with ref's id, else the one on ref's tty, and
// returns the session's id. A malformed id is ignored.
func (t Terminal) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	if !t.CanFocus(ref) {
		return "", fmt.Errorf("%s, with no tty to find its session by: %w", app, terminal.ErrNotFound)
	}
	id := ref.ID
	if !model.ValidUUID(id) {
		id = ""
	}
	out, err := t.run(ctx, focusScript, ref.TTY, id)
	return terminal.Focused(app, out, err)
}

// Type runs cmd in the session with ref's id, else the one on ref's tty,
// as if typed at its prompt. A malformed id is ignored.
func (t Terminal) Type(ctx context.Context, ref terminal.Ref, cmd terminal.Command) error {
	line, err := cmd.Line()
	if err != nil {
		return err
	}
	if !t.CanFocus(ref) {
		return fmt.Errorf("%s, with no tty to find its session by: %w", app, terminal.ErrNotFound)
	}
	id := ref.ID
	if !model.ValidUUID(id) {
		id = ""
	}
	out, err := t.run(ctx, typeScript, ref.TTY, id, line)
	return terminal.Typed(app, out, err)
}

// OpenTab opens a tab running cmd in the window of the board's session,
// on board's tty.
func (t Terminal) OpenTab(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, tabScript, board, cmd)
}

// Split splits the board's session, on board's tty, running cmd beside
// it.
func (t Terminal) Split(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, splitScript, board, cmd)
}

// open runs an opening script with only the board's tty and cmd's line.
// iTerm2 can't find the board's session without the tty, so a board
// without one isn't asked for.
func (t Terminal) open(ctx context.Context, source string, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	line, err := cmd.Line()
	if err != nil {
		return terminal.Ref{}, err
	}
	if !t.CanFocus(board) {
		return terminal.Ref{}, fmt.Errorf("%s, with no tty to find the board's session by: %w", app, terminal.ErrNotFound)
	}
	out, err := t.run(ctx, source, board.TTY, line)
	_, err = terminal.Opened(app, out, err)
	return terminal.Ref{}, err
}
