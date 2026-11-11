package terminal

import (
	"context"
	"errors"
	"fmt"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/terminal/locate"
)

// When attn moves a user-started session into its tmux, the session's tab
// gets its shell back. In iTerm2 and Rex the board then types attn attach
// into that tab once the shell is back at its prompt, so the user stays
// where they were, looking at the same conversation, now hosted. Ghostty's
// scripting can't type into a terminal, so it is left alone.

// ErrNotAtPrompt means the shell of the tab a move left isn't back at its
// prompt (a user command runs there, it is gone, or Claude ran without
// one), so attn types nothing.
var ErrNotAtPrompt = errors.New("its tab's shell isn't at its prompt")

// Tab is the tab a user-started session runs in, as a move into attn's
// tmux finds it again once its Claude has ended: the terminal app, the
// Ref that finds the tab there, and the shell its Claude runs under, read
// when the move is asked while Claude still runs; plus whether attn can
// type into that app's tabs (its adapter is a Typer), as Reattach does.
type Tab struct {
	App   model.Terminal
	Ref   Ref
	Shell locate.Shell
	Types bool
}

// Typer types into tabs in one terminal app.
type Typer interface {
	// Type runs cmd in the tab at ref, as if typed at its prompt (the
	// line, then Enter): the tab with ref's id, else the one on ref's
	// tty. It returns ErrNotFound if there is none.
	Type(ctx context.Context, ref Ref, cmd Command) error
}

// TabOf returns the tab a, a user-started session, runs in, as a move
// finds it again once its Claude has ended: its app and Ref, whether attn
// types there, and the shell its Claude runs under (none when Claude
// isn't a shell's job, or Here can't read the process table).
func (h *Here) TabOf(a model.Agent) Tab {
	_, types := h.Focus[a.Terminal].(Typer)
	tab := Tab{App: a.Terminal, Ref: refOf(a), Types: types}
	if h.Shells.Proc != nil && a.PID > 0 {
		if sh, err := h.Shells.Of(a.PID); err == nil {
			tab.Shell = sh
		}
	}
	return tab
}

// Reattach runs attn attach id in tab, the tab a moved session left, once
// its shell is back at its prompt. Only iTerm2 and Rex can type into a tab
// (Typer); other apps give ErrCantOpen. It returns ErrNotAtPrompt when the
// shell isn't at its prompt, since a user command would then take the
// line, or when Claude ran without one. id is the agent's.
func (h *Here) Reattach(ctx context.Context, tab Tab, id string) error {
	typer, ok := h.Focus[tab.App].(Typer)
	switch {
	case !ok || h.Attn == "":
		return ErrCantOpen
	case !madeID.MatchString(id):
		return fmt.Errorf("%q isn't an id attn made", id)
	case h.Shells.Proc == nil:
		return ErrNotAtPrompt
	}
	switch at, err := h.Shells.AtPrompt(tab.Shell); {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrNotAtPrompt, err)
	case !at:
		return ErrNotAtPrompt
	}
	return typer.Type(ctx, tab.Ref, Command{Attn: h.Attn, Home: h.Home, Verb: Attach, ID: id})
}
