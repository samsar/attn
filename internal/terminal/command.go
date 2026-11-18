package terminal

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/model"
)

// Verb is the attn command a tab or split runs.
type Verb string

const (
	// Attach is attn attach <id>: the agent, in attn's tmux.
	Attach Verb = "attach"
	// Shell is attn shell --hold <id>: a shell in the agent's folder.
	Shell Verb = "shell"
)

// holdFlag makes attn shell in a tab or split, which closes when attn
// shell exits, keep a failure on screen until Enter rather than flash
// past. besideFlag gives attn attach in the board's split the board's
// terminal; attn attach records it with the run, and the board finds its
// split by it. boardFlag is for the board's own terminal (Handover), with
// syncedFlag where that terminal draws in synchronized updates.
const (
	holdFlag   = "--hold"
	besideFlag = "--beside"
	boardFlag  = "--board"
	syncedFlag = "--synced"
)

// Command is what a tab or split attn opens runs: attn itself, by absolute
// path, with one of its commands and an attn-made id (docs/architecture.md).
// That process looks up the agent's folder, environment and title itself,
// so nothing from an agent's title or folder reaches AppleScript or a
// shell.
type Command struct {
	Attn string
	// Home is the board's attn home when ATTN_HOME names it: a new tab
	// inherits the terminal app's environment, without the board's
	// ATTN_HOME, so the line names it.
	Home string
	Verb Verb
	ID   string
	// Beside is the board's own terminal (/dev/ttys001), for attn attach
	// in the split the board opens beside itself.
	Beside string
}

// envPath runs attn with the board's ATTN_HOME.
const envPath = "/usr/bin/env"

var (
	// plainPath matches a path a terminal's command line takes as one word,
	// unchanged: iTerm2 splits a command into words itself, and Ghostty runs
	// one with arguments through /bin/sh -c, so the path may hold no shell
	// metacharacters, quotes or spaces.
	plainPath = regexp.MustCompile(`^/[A-Za-z0-9._+@/-]+$`)
	// madeID matches an id attn made: an agent's, or a run's, on this Mac or
	// named after a host's name (box/r-…).
	madeID = regexp.MustCompile(`^(a-[0-9a-f]{12}|([a-z0-9-]{1,32}/)?r-[0-9a-f]{12})$`)
)

// Line returns c as the terminal runs it: attn's path, the verb (attn
// shell with --hold, attn attach with --beside and the board's terminal
// when set) and the id, space-separated, preceded by env and ATTN_HOME
// when there is a home. It returns ErrPath when attn's or the home's path
// can't go on a command line as is, and an error for an unknown verb, an
// id attn didn't make, an invalid board terminal, or Beside on a shell.
func (c Command) Line() (string, error) {
	switch {
	case !plainPath.MatchString(c.Attn):
		return "", fmt.Errorf("%w: %q", ErrPath, c.Attn)
	case c.Home != "" && !plainPath.MatchString(c.Home):
		return "", fmt.Errorf("%w: ATTN_HOME %q", ErrPath, c.Home)
	}
	argv, err := c.argv()
	if err != nil {
		return "", err
	}
	return strings.Join(argv, " "), nil
}

// Argv returns c's arguments for a terminal that runs a program directly,
// with no shell or command line in between (Rex, with --shell=none): what
// Line joins, each its own argument, so paths need only be absolute. A
// path containing = is ErrPath when env runs it with ATTN_HOME, since env
// would read it as another variable. Otherwise the errors match Line's.
func (c Command) Argv() ([]string, error) {
	switch {
	case !filepath.IsAbs(c.Attn), c.Home != "" && strings.Contains(c.Attn, "="):
		return nil, fmt.Errorf("%w: %q", ErrPath, c.Attn)
	case c.Home != "" && !filepath.IsAbs(c.Home):
		return nil, fmt.Errorf("%w: ATTN_HOME %q", ErrPath, c.Home)
	}
	return c.argv()
}

// argv returns c's arguments, attn's path first, preceded by env and
// ATTN_HOME when there is a home. It fails for an unknown verb, an id attn
// didn't make, an invalid board terminal, or Beside on a shell. Callers
// check the paths.
func (c Command) argv() ([]string, error) {
	switch {
	case c.Verb != Attach && c.Verb != Shell:
		return nil, fmt.Errorf("attn has no command %q for a terminal to run", c.Verb)
	case !madeID.MatchString(c.ID):
		return nil, fmt.Errorf("%q isn't an id attn made", c.ID)
	case c.Beside != "" && (c.Verb != Attach || !model.ValidTTY(c.Beside)):
		return nil, fmt.Errorf("attn %s takes no board's terminal %q", c.Verb, c.Beside)
	}
	var argv []string
	if c.Home != "" {
		argv = append(argv, envPath, "ATTN_HOME="+c.Home)
	}
	argv = append(argv, c.Attn, string(c.Verb))
	switch {
	case c.Verb == Shell:
		argv = append(argv, holdFlag)
	case c.Beside != "":
		argv = append(argv, besideFlag, c.Beside)
	}
	return append(argv, c.ID), nil
}
