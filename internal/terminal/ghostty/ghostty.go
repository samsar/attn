// Package ghostty focuses agents' tabs in Ghostty, and opens tabs and
// splits there. Ghostty's AppleScript gives each terminal its working
// directory, title and id, and, in builds after 1.3, its tty and pid
// (Ghostty.sdef). An adopted agent's terminal is found by tty when
// Ghostty reports ttys: the one terminal on the agent's tty. Otherwise
// (1.3.x) it is found by directory and title: the one terminal in the
// agent's directory whose title ends with the agent's, since Claude Code
// titles its terminal "<glyph> <title>". With none or several, nothing is
// focused. Once found, and for a terminal attn opened or one attn attach
// reported, the terminal is found again by the id Ghostty gave it, which
// addresses it at once (`terminal id …`).
//
// Each script asks Ghostty for what it needs of every terminal in one
// request per property (`working directory of every terminal`) and
// matches the answers itself; asking each terminal in turn took two
// requests per terminal.
package ghostty

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal"
)

// app is Ghostty's name in errors.
const app = "Ghostty"

// focusScript focuses the terminal whose id is item 3 of argv if Ghostty
// has it, else the one terminal on the tty in item 4, else, only when
// Ghostty can't report ttys, the one terminal whose working directory is
// item 1 and whose title ends with a space and item 2, and brings Ghostty
// to the front; with no tty or title to match, only the id is tried. It
// returns the focused terminal's id and never launches Ghostty.
//
// A Ghostty without a tty property (1.3.x) answers `tty of every terminal`
// with error -1700 (it can't make it a specifier), and only that error
// falls back to directory and title; any other is the script's error.
// With ttys, no terminal on the agent's tty means its tab is gone, so the
// title isn't tried, since it could match a shell in that folder. The
// title is matched at its end, not whole, because Claude's glyph before
// it changes as it works. A terminal whose tty, directory or title Ghostty
// can't report (opening or closing) matches nothing, and answers that
// disagree on the number of terminals (one opened or closed between
// requests) match none.
const focusScript = `on run argv
	set wantedDir to item 1 of argv
	set wantedTitle to item 2 of argv
	set wantedID to item 3 of argv
	set wantedTTY to item 4 of argv
	if application id "com.mitchellh.ghostty" is not running then return "none"
	tell application id "com.mitchellh.ghostty"
		if wantedID is not "" then
			if exists terminal id wantedID then
				focus terminal id wantedID
				activate
				return wantedID
			end if
		end if
		set termTTYs to missing value
		if wantedTTY is not "" then
			try
				set termTTYs to tty of every terminal
			on error errText number errNumber
				if errNumber is not -1700 then error errText number errNumber
			end try
		end if
		if termTTYs is missing value and wantedTitle is "" then return "none"
		set termIDs to id of every terminal
		if termTTYs is missing value then
			set termDirs to working directory of every terminal
			set termNames to name of every terminal
		end if
	end tell
	set n to count of termIDs
	set found to {}
	if termTTYs is not missing value then
		if (count of termTTYs) is not n then return "none"
		repeat with i from 1 to n
			set termTTY to item i of termTTYs
			if class of termTTY is text then
				if termTTY is wantedTTY then set end of found to item i of termIDs
			end if
		end repeat
	else
		if (count of termDirs) is not n or (count of termNames) is not n then return "none"
		repeat with i from 1 to n
			set termDir to item i of termDirs
			set termName to item i of termNames
			if class of termDir is text and class of termName is text then
				if (termDir is wantedDir or termDir is (wantedDir & "/")) and termName ends with (" " & wantedTitle) then set end of found to item i of termIDs
			end if
		end repeat
	end if
	if (count of found) is 0 then return "none"
	if (count of found) > 1 then return "several"
	set foundID to item 1 of found
	tell application id "com.mitchellh.ghostty"
		focus terminal id foundID
		activate
	end tell
	return foundID
end run
`

// currentScript returns the id of the focused terminal in Ghostty's front
// window: the one the user is typing in.
const currentScript = `on run argv
	if application id "com.mitchellh.ghostty" is not running then return "none"
	tell application id "com.mitchellh.ghostty" to return id of focused terminal of selected tab of front window
end run
`

// tabScript opens a tab running item 1 of argv in the front window, the
// board's (a key was just pressed in it), and brings Ghostty to the front.
// It returns the new terminal's id, or "opened" if that can't be read.
const tabScript = `on run argv
	set commandLine to item 1 of argv
	if application id "com.mitchellh.ghostty" is not running then return "none"
	tell application id "com.mitchellh.ghostty"
		if (count of windows) is 0 then return "none"
		set newTab to new tab in front window with configuration {command:commandLine}
		activate
		try
			return id of terminal 1 of newTab
		end try
	end tell
	return "opened"
end run
`

// splitScript splits the focused terminal of the front window, the
// board's own (a key was just pressed in it; Ghostty's scripting can't
// report a tty to find it by), running item 1 of argv in a new terminal to
// its right, which it focuses. It returns the new terminal's id, or
// "opened" if that can't be read.
const splitScript = `on run argv
	set commandLine to item 1 of argv
	if application id "com.mitchellh.ghostty" is not running then return "none"
	tell application id "com.mitchellh.ghostty"
		if (count of windows) is 0 then return "none"
		set boardTerminal to focused terminal of selected tab of front window
		set newTerminal to split boardTerminal direction right with configuration {command:commandLine}
		try
			focus newTerminal
		end try
		activate
		try
			return id of newTerminal
		end try
	end tell
	return "opened"
end run
`

// Terminal is the Ghostty adapter.
type Terminal struct {
	run terminal.Script
}

// New returns the Ghostty adapter, running its scripts with run.
func New(run terminal.Script) Terminal { return Terminal{run: run} }

// CanFocus reports whether ref has what finds its terminal: Ghostty's id
// for it; a tty; or an absolute directory plus a title Claude Code titles
// its terminal with (the session's AI title or its name), never one attn
// derived from the folder, which Claude's terminal doesn't carry but a
// shell's in that folder can, and would be focused instead. A tty counts
// for any Ghostty: one that can't report ttys (1.3.x) then searches by
// directory and title when ref has them, else finds none.
func (Terminal) CanFocus(ref terminal.Ref) bool {
	return ref.ID != "" || ttyOf(ref) != "" || searchable(ref)
}

// searchable reports whether ref has a directory and a Claude title to
// find its terminal by.
func searchable(ref terminal.Ref) bool {
	titled := ref.TitleSource == model.TitleFromAITitle || ref.TitleSource == model.TitleFromName
	return titled && strings.TrimSpace(ref.Title) != "" && filepath.IsAbs(ref.Cwd)
}

// ttyOf returns ref's tty as Ghostty names it (/dev/ttys024), adding /dev/
// to a bare ttys024; anything that isn't a device path gives "".
func ttyOf(ref terminal.Ref) string {
	tty := strings.TrimSpace(ref.TTY)
	if tty != "" && !strings.HasPrefix(tty, "/") {
		tty = "/dev/" + tty
	}
	if !model.ValidTTY(tty) {
		return ""
	}
	return tty
}

// Focus focuses the terminal with ref's id while Ghostty has it, else the
// one on ref's tty, else, when Ghostty can't report ttys, the one in ref's
// directory whose title ends with ref's, and returns that terminal's id.
func (t Terminal) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	if !t.CanFocus(ref) {
		return "", fmt.Errorf("%s, with no tty, and no directory and title from %s, to match its terminal by: %w",
			app, model.HarnessWordsOf(ref.Harness).Word, terminal.ErrNotFound)
	}
	var dir, title string
	if searchable(ref) {
		dir, title = filepath.Clean(ref.Cwd), ref.Title
	}
	out, err := t.run(ctx, focusScript, dir, title, ref.ID, ttyOf(ref))
	return terminal.Focused(app, out, err)
}

// Current returns the id of the terminal the user is typing in: the
// focused terminal of the selected tab of Ghostty's front window. It
// returns ErrNotFound when Ghostty has no window or gives no id.
func (t Terminal) Current(ctx context.Context) (string, error) {
	out, err := t.run(ctx, currentScript)
	switch id, err := terminal.Focused(app, out, err); {
	case err != nil:
		return "", err
	case !model.ValidUUID(id):
		return "", fmt.Errorf("%s answered %q for the terminal you're in: %w", app, id, terminal.ErrNotFound)
	default:
		return id, nil
	}
}

// OpenTab opens a tab running cmd in the front window, the board's.
// Ghostty identifies the board by the window the key was pressed in, never
// by board.
func (t Terminal) OpenTab(ctx context.Context, _ terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, tabScript, cmd)
}

// Split splits the board's own terminal, the front window's focused one,
// running cmd beside it.
func (t Terminal) Split(ctx context.Context, _ terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	return t.open(ctx, splitScript, cmd)
}

// open runs an opening script with only cmd's line, and returns the new
// terminal's id if Ghostty gave one.
func (t Terminal) open(ctx context.Context, source string, cmd terminal.Command) (terminal.Ref, error) {
	line, err := cmd.Line()
	if err != nil {
		return terminal.Ref{}, err
	}
	out, err := t.run(ctx, source, line)
	id, err := terminal.Opened(app, out, err)
	if err != nil {
		return terminal.Ref{}, err
	}
	return terminal.Ref{ID: id}, nil
}
