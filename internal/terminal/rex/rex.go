// Package rex focuses agents' tabs in Rex, opens tabs and splits there,
// and types into them, through Rex's CLI (rex), which talks to Rex's
// server over its socket: no AppleScript, and no macOS permission to ask
// for. Rex names every pane (a block) and its session in the pane's
// environment (REX_SESSION, REX_BLOCK), so an agent's hooks and attn
// attach report the pane they run in (model.RexPane), which focuses it at
// once (session.focus_block). An agent adopted before its hooks named one
// is found by tty, in one request listing every pane's process (a Lua
// script, blocksScript): the one pane whose process is on the agent's
// tty. A pane in a session Rex's app isn't showing is shown via the app's
// session.select, which Rex accepts only with Remote Control on; when the
// board runs in another app, Rex is also brought to the front, even with
// Remote Control off. Ids reach the CLI only as arguments, each checked
// for shape, and nothing from an agent's title or folder reaches it.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/terminal"
)

// app is Rex's name in errors.
const app = "Rex"

// errNoServer means Rex's server isn't running (or its CLI isn't
// installed), so no Rex pane exists: ErrNotFound for Focus, ErrCantOpen
// for OpenTab and Split.
var errNoServer = errors.New("no Rex server runs")

// CLIError is a call to Rex's CLI that ran and failed in a way attn
// doesn't recognize: its exit status and output (Exit). A toast shows the
// status, as it shows AppleScript's error number, to tell such failures
// apart.
type CLIError struct {
	Exit *procutil.ExitError
}

func (e *CLIError) Error() string { return "rex: " + e.Exit.Error() }

func (e *CLIError) Unwrap() error { return e.Exit }

// remoteControlOff is Rex's reply to an action asked of its app while
// Remote Control is off: "Rex.app is not accepting actions. Turn on
// Remote Control in its Settings under Rex Server." Its exit status is
// the same as any other failure's.
const remoteControlOff = "not accepting actions"

// blocksScript lists every terminal pane of every session in one request
// to Rex's server: each pane's session, window, block and child pid (on
// macOS, the login its shell runs under, on the pane's tty). It attaches
// to each session first, since without that Rex answers its blocks with
// 409, and calls a block's process method by its short name, the only
// form block.method accepts. A session ending between the list and its
// blocks, a pane in no window (detached), or one whose process Rex can't
// report (closing) is skipped rather than failing the search: rex.call
// returns nil (and why) for a failed call, which the script checks before
// reading the answer, and each call after the list is also wrapped in
// pcall in case it raises. With no panes the list is omitted too, since
// Rex writes an empty Lua table as {}, not a list.
const blocksScript = `local out = {}
for _, s in ipairs(rex.call("session.list").sessions or {}) do
  local ok, listed = pcall(rex.call, "session.attach", {session_id = s.session_id})
  if ok then ok, listed = pcall(rex.call, "session.list_blocks", {session_id = s.session_id}) end
  for _, b in ipairs(ok and listed and listed.blocks or {}) do
    if b.creator_name == "com.superlogical.terminal" and b.window_id then
      local found, p = pcall(rex.call, "block.method", {session_id = s.session_id, block_id = b.block_id, method = "process", args = {}})
      if found and p and p.child and p.child.pid then
        out[#out + 1] = {session_id = s.session_id, window_id = b.window_id, block_id = b.block_id, pid = p.child.pid}
      end
    end
  end
end
if #out == 0 then return {} end
return {blocks = out}`

// clientID matches the id Rex's server gives a client.
var clientID = regexp.MustCompile(`^client:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Config configures the Rex adapter.
type Config struct {
	// Run runs Rex's CLI (CLI.Run).
	Run Run
	// TTYOf returns a process's controlling terminal from the process
	// table; panes are found by their process's tty.
	TTYOf func(pid int) (string, error)
	// Board is the board's own pane (model.RexPane) when the board runs in
	// Rex: Rex's app shows the board's session and opens tabs and splits
	// in it. It is "" when the board runs elsewhere.
	Board string
	// Activate brings Rex's app to the front (Activate), for a board in
	// another app.
	Activate func(ctx context.Context) error
}

// Terminal is the Rex adapter: a Terminal, an Opener and a Typer.
type Terminal struct {
	c Config
}

// New returns the Rex adapter over c.
func New(c Config) Terminal { return Terminal{c: c} }

// block is a Rex pane: its session, its block, and its window once read.
type block struct {
	Session string `json:"session_id"`
	Window  string `json:"window_id"`
	ID      string `json:"block_id"`
	PID     int    `json:"pid"`
}

// pane returns b's id as attn stores it (model.RexPane).
func (b block) pane() string { return model.RexPane(b.Session, b.ID) }

// paneOf parses the block id names, if it names one.
func paneOf(id string) (block, bool) {
	session, id, ok := model.ParseRexPane(id)
	return block{Session: session, ID: id}, ok
}

// CanFocus reports whether ref has what finds its pane: a Rex pane id or
// a tty.
func (Terminal) CanFocus(ref terminal.Ref) bool {
	_, byID := paneOf(ref.ID)
	return byID || model.ValidTTY(ref.TTY)
}

// Focus focuses the pane with ref's id while Rex has it, else the one
// pane on ref's tty, making its window its session's active one; then it
// shows that session in Rex's app, which may be showing another, and
// brings Rex to the front when the board runs in another app. It returns
// the pane's id. It returns ErrNotFound for no such pane or no Rex
// running; ErrAmbiguous for several on the tty; ErrRemoteControlOff when
// the app won't show the pane's session; and ErrAppClosed with no app open
// to show it. In the last two cases the pane is still focused.
func (t Terminal) Focus(ctx context.Context, ref terminal.Ref) (string, error) {
	if !t.CanFocus(ref) {
		return "", fmt.Errorf("%s, with no pane's id or tty to find its pane by: %w", app, terminal.ErrNotFound)
	}
	b, err := t.focus(ctx, ref)
	switch {
	case errors.Is(err, errNoServer):
		return "", fmt.Errorf("%w: %w", terminal.ErrNotFound, err)
	case err != nil:
		return "", err
	}
	return b.pane(), t.show(ctx, b)
}

// focus focuses the pane with ref's id, else the one on ref's tty, and
// returns it.
func (t Terminal) focus(ctx context.Context, ref terminal.Ref) (block, error) {
	if b, ok := paneOf(ref.ID); ok {
		if err := t.focusBlock(ctx, b); !errors.Is(err, terminal.ErrNotFound) {
			return b, err
		}
	}
	if !model.ValidTTY(ref.TTY) {
		return block{}, fmt.Errorf("%s has no pane %s, and attn knows no tty to find it by: %w", app, ref.ID, terminal.ErrNotFound)
	}
	b, err := t.onTTY(ctx, ref.TTY)
	if err != nil {
		return block{}, err
	}
	return b, t.focusBlock(ctx, b)
}

// focusBlock focuses b, making its window its session's active one, as
// Rex's session.focus_block does, ending any zoom there.
func (t Terminal) focusBlock(ctx context.Context, b block) error {
	args, err := json.Marshal(map[string]string{"session_id": b.Session, "block_id": b.ID})
	if err != nil {
		return fmt.Errorf("ask %s to focus a pane: %w", app, err)
	}
	_, err = t.c.Run(ctx, "api", "call", "session.focus_block", string(args))
	return failed(err)
}

// onTTY returns the one pane whose process is on tty: ErrNotFound for
// none, ErrAmbiguous for several. A pane whose process is gone, as when it
// closes, is on none.
func (t Terminal) onTTY(ctx context.Context, tty string) (block, error) {
	blocks, err := t.blocks(ctx)
	if err != nil {
		return block{}, err
	}
	var found []block
	for _, b := range blocks {
		if on, err := t.c.TTYOf(b.PID); err == nil && on == tty {
			found = append(found, b)
		}
	}
	switch len(found) {
	case 0:
		return block{}, fmt.Errorf("%s has no pane on %s: %w", app, tty, terminal.ErrNotFound)
	case 1:
		return found[0], nil
	}
	return block{}, fmt.Errorf("%s has %d panes on %s: %w", app, len(found), tty, terminal.ErrAmbiguous)
}

// blocks returns every terminal pane Rex's server runs (blocksScript),
// each with its window and process. Any other answer shape, or a pane
// whose ids aren't Rex-shaped, is ErrFailed: nothing in it is trusted.
func (t Terminal) blocks(ctx context.Context) ([]block, error) {
	out, err := t.c.Run(ctx, "do", "-e", blocksScript, "--json")
	if err := failed(err); err != nil {
		return nil, err
	}
	var listed struct {
		Blocks []block `json:"blocks"`
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&listed); err != nil {
		return nil, fmt.Errorf("read %s's panes: %w: %w", app, terminal.ErrFailed, err)
	}
	for _, b := range listed.Blocks {
		if b.pane() == "" || !model.ValidRexWindow(b.Window) || b.PID <= 1 {
			return nil, fmt.Errorf("%s listed a pane %+v: %w", app, b, terminal.ErrFailed)
		}
	}
	return listed.Blocks, nil
}

// show shows b, a just-focused pane, in Rex's app on this Mac, bringing
// the app forward. A pane in the board's own tab is already shown, since
// the app shows the tab a key was pressed in. Any other, even in the
// board's session, needs the app's session.select, because the app shows
// the tab it last selected, not the session's active window, which
// focusing a pane changes; it does so only with Remote Control on
// (ErrRemoteControlOff). When the board runs in another app, Rex then
// comes to the front, even with Remote Control off: the pane is in front
// within its session, which the app may already show, and a board outside
// Rex can't tell. With no app open (ErrAppClosed), or another failure,
// nothing comes to the front, so the board stays in front to report it.
func (t Terminal) show(ctx context.Context, b block) error {
	board, inRex := paneOf(t.c.Board)
	if inRex && b.Session == board.Session {
		if b.ID == board.ID {
			return nil
		}
		if b.Window == "" {
			b.Window, _ = t.windowOf(ctx, b) // else selectSession reads it again
		}
		if tab, err := t.windowOf(ctx, board); err == nil && tab == b.Window {
			return nil
		}
	}
	shown := t.selectSession(ctx, b)
	if inRex || (shown != nil && !errors.Is(shown, terminal.ErrRemoteControlOff)) {
		return shown
	}
	if err := t.c.Activate(ctx); err != nil {
		return fmt.Errorf("%w: %w", terminal.ErrFailed, err)
	}
	return shown
}

// selectSession has Rex's app show b's session at b's window: read from
// the block when the listing didn't give it, and otherwise left to the
// session's active window, which focusing b made its own.
func (t Terminal) selectSession(ctx context.Context, b block) error {
	client, err := t.appClient(ctx)
	if err != nil {
		return err
	}
	if b.Window == "" {
		b.Window, _ = t.windowOf(ctx, b) // the session's active window is b's anyway
	}
	selected := map[string]string{"session_id": b.Session}
	if b.Window != "" {
		selected["window_id"] = b.Window
	}
	args, err := json.Marshal(selected)
	if err != nil {
		return fmt.Errorf("ask %s's app to show a session: %w", app, err)
	}
	_, err = t.c.Run(ctx, "-C", client, "do", "session.select", "--args", string(args))
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok && strings.Contains(exit.Stderr, remoteControlOff) {
		return fmt.Errorf("%s: %w", app, terminal.ErrRemoteControlOff)
	}
	return failed(err)
}

// appClient returns the client id Rex's server gives its macOS app, the
// first client connected over the server's own socket. It returns
// ErrAppClosed if there is none, since the server keeps running after the
// app quits.
func (t Terminal) appClient(ctx context.Context) (string, error) {
	out, err := t.c.Run(ctx, "client", "ls", "--json")
	if err := failed(err); err != nil {
		return "", err
	}
	var listed struct {
		Clients []struct {
			ID   string `json:"client_id"`
			Info struct {
				Kind     string `json:"kind"`
				Platform string `json:"platform"`
			} `json:"info"`
			Principal struct {
				Transport string `json:"transport"`
			} `json:"principal"`
			State string `json:"connection_state"`
		} `json:"clients"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return "", fmt.Errorf("read %s's clients: %w: %w", app, terminal.ErrFailed, err)
	}
	for _, c := range listed.Clients {
		if c.Info.Kind == "app" && c.Info.Platform == "macos" && c.Principal.Transport == "unix" && c.State == "connected" && clientID.MatchString(c.ID) {
			return c.ID, nil
		}
	}
	return "", fmt.Errorf("%s has no app of its open on this machine: %w", app, terminal.ErrAppClosed)
}

// Window returns the window (a tab of its session) that pane is in now,
// as Rex reports it, so a pane moved to another tab is found there. It
// returns ErrNotFound for an unknown pane, or no Rex running.
func (t Terminal) Window(ctx context.Context, pane string) (string, error) {
	b, ok := paneOf(pane)
	if !ok {
		return "", fmt.Errorf("%q isn't a %s pane: %w", pane, app, terminal.ErrNotFound)
	}
	window, err := t.windowOf(ctx, b)
	if errors.Is(err, errNoServer) {
		return "", fmt.Errorf("%w: %w", terminal.ErrNotFound, err)
	}
	return window, err
}

// windowOf returns the window b is in (rex block inspect).
func (t Terminal) windowOf(ctx context.Context, b block) (string, error) {
	out, err := t.c.Run(ctx, "block", "inspect", "-s", b.Session, b.ID, "--json")
	if err := failed(err); err != nil {
		return "", err
	}
	var inspected struct {
		Block struct {
			Window string `json:"window_id"`
		} `json:"block"`
	}
	if err := json.Unmarshal(out, &inspected); err != nil {
		return "", fmt.Errorf("read the window of %s's pane: %w: %w", app, terminal.ErrFailed, err)
	}
	if !model.ValidRexWindow(inspected.Block.Window) {
		return "", fmt.Errorf("%s named the window of a pane %q: %w", app, inspected.Block.Window, terminal.ErrFailed)
	}
	return inspected.Block.Window, nil
}

// OpenTab opens a tab running cmd in the session of board's pane and has
// Rex's app show it (session.select), which it does only with Remote
// Control on (ErrRemoteControlOff, the tab still opened): a new tab
// becomes its session's active window, which the app doesn't follow. It
// returns the new pane's id.
func (t Terminal) OpenTab(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	b, err := t.open(ctx, board, cmd, func(b block) []string {
		return []string{"window", "new", "-s", b.Session, "--json", "--shell=none"}
	})
	if err != nil || b.ID == "" {
		return terminal.Ref{ID: b.pane()}, err
	}
	return terminal.Ref{ID: b.pane()}, t.selectSession(ctx, b)
}

// Split splits the board's own pane, at board, running cmd in a new pane
// to its right, which takes focus, in the tab the app shows. It returns
// the new pane's id.
func (t Terminal) Split(ctx context.Context, board terminal.Ref, cmd terminal.Command) (terminal.Ref, error) {
	b, err := t.open(ctx, board, cmd, func(b block) []string {
		return []string{"split", "-s", b.Session, "-b", b.ID, "--split=right", "--json", "--shell=none"}
	})
	return terminal.Ref{ID: b.pane()}, err
}

// open runs cmd by its arguments, with no shell, in a pane how creates
// beside the board's, and returns the new pane, without an id if Rex gave
// none readable (the pane opens regardless, and its attn attach records
// itself). It returns ErrNotFound with no board pane to open beside, or
// one Rex no longer has, and ErrCantOpen with no Rex running.
func (t Terminal) open(ctx context.Context, board terminal.Ref, cmd terminal.Command, how func(block) []string) (block, error) {
	argv, err := cmd.Argv()
	if err != nil {
		return block{}, err
	}
	b, ok := paneOf(board.ID)
	if !ok {
		return block{}, fmt.Errorf("%s, with no pane of the board's to open beside: %w", app, terminal.ErrNotFound)
	}
	out, err := t.c.Run(ctx, append(append(how(b), "--"), argv...)...)
	switch err := failed(err); {
	case errors.Is(err, errNoServer):
		return block{}, fmt.Errorf("%w: %w", terminal.ErrCantOpen, err)
	case err != nil:
		return block{}, err
	}
	return opened(b.Session, out), nil
}

// opened parses the pane Rex reports opening in session, with its window
// if given, from out; it returns none if out names no Rex-shaped pane.
func opened(session string, out []byte) block {
	var answer struct {
		Window string   `json:"window_id"`
		Blocks []string `json:"block_ids"`
	}
	if err := json.Unmarshal(out, &answer); err != nil || len(answer.Blocks) == 0 {
		return block{}
	}
	b := block{Session: session, ID: answer.Blocks[0]}
	if b.pane() == "" {
		return block{}
	}
	if model.ValidRexWindow(answer.Window) {
		b.Window = answer.Window
	}
	return b
}

// Type runs cmd in the pane with ref's id, else the one on ref's tty, as
// if typed at its prompt (the line, then Enter), without focusing it. It
// returns ErrNotFound for no such pane, or no Rex running.
func (t Terminal) Type(ctx context.Context, ref terminal.Ref, cmd terminal.Command) error {
	line, err := cmd.Line()
	if err != nil {
		return err
	}
	b, err := t.typeLine(ctx, ref, line)
	if err == nil {
		_, err = t.c.Run(ctx, "send-key", "-s", b.Session, "-b", b.ID, "enter")
		err = failed(err)
	}
	if errors.Is(err, errNoServer) {
		return fmt.Errorf("%w: %w", terminal.ErrNotFound, err)
	}
	return err
}

// typeLine types line into the pane with ref's id while Rex has it, else
// the one on ref's tty, and returns that pane.
func (t Terminal) typeLine(ctx context.Context, ref terminal.Ref, line string) (block, error) {
	send := func(b block) error {
		_, err := t.c.Run(ctx, "send", "-s", b.Session, "-b", b.ID, "--", line)
		return failed(err)
	}
	if b, ok := paneOf(ref.ID); ok {
		if err := send(b); !errors.Is(err, terminal.ErrNotFound) {
			return b, err
		}
	}
	if !model.ValidTTY(ref.TTY) {
		return block{}, fmt.Errorf("%s has no pane %s, and attn knows no tty to find it by: %w", app, ref.ID, terminal.ErrNotFound)
	}
	b, err := t.onTTY(ctx, ref.TTY)
	if err != nil {
		return block{}, err
	}
	return b, send(b)
}

// failed maps a Rex CLI call's error to terminal's errors: nil for none;
// ErrNotFound when Rex has no such session or block; errNoServer when no
// Rex runs; otherwise ErrFailed, with the CLI's output and, if it ran, its
// exit status (CLIError).
func failed(err error) error {
	switch {
	case err == nil:
		return nil
	case notFound(err):
		return fmt.Errorf("%s: %w: %w", app, terminal.ErrNotFound, err)
	case notRunning(err):
		return fmt.Errorf("%w: %w", errNoServer, err)
	}
	if exit, ok := errors.AsType[*procutil.ExitError](err); ok {
		err = &CLIError{Exit: exit}
	}
	return fmt.Errorf("ask %s: %w: %w", app, terminal.ErrFailed, err)
}
