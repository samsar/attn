package cmd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
)

const (
	// hookBudget bounds all of `attn hook`. It is a ceiling for a daemon that
	// accepts and never answers; the work takes a few milliseconds.
	hookBudget = 500 * time.Millisecond
	// hookSendTimeout bounds the wait for the daemon, then for the node on a
	// host, before the event goes to the spool. Each answers from memory.
	hookSendTimeout = 100 * time.Millisecond
	// maxHookInput caps what is read of a hook's input: PostToolUse carries
	// the tool's whole output, and attn needs only a few fields.
	maxHookInput = 8 << 20
	// hookAncestors is how many ancestors the hook names: Claude runs a hook
	// directly or through a shell.
	hookAncestors = 2
)

func newHookCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "hook <event> | hook opencode <server|tabs|event>",
		Short: "Hand one hook event to the daemon; Claude's hooks and attn's plugin in OpenCode run it",
		Long: `Read a Claude Code hook event's input on stdin and hand what attn uses of it to
the daemon, or to the spool when the daemon doesn't take it at once. attn
install hooks has Claude run it. It always exits 0 and prints nothing, so
it never changes what Claude does.

attn hook opencode does the same for attn's plugin in OpenCode: a server
saying it runs, a TUI's report of its tabs, or one of the server's events,
its JSON on stdin.`,
		Hidden: true,
		// Claude decides what follows the event's name; nothing in it may make
		// the hook print usage and fail.
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// A hook fails open: it exits 0 and prints nothing, since Claude treats a
			// failing hook as something to show or act on. The error is only for
			// tests.
			_ = handHook(cmd.Context(), d, args)
			return nil
		},
	}
}

// errNotForAttn: there is nothing to hand on. The hook had no event name,
// ran in a session attn runs for itself or in a print or SDK session
// (which attn doesn't show), or OpenCode's plugin sent nothing attn takes.
var errNotForAttn = errors.New("no event for attn")

// handHook hands the event to the daemon, else to the node (on a host,
// where a node serves the home), or to the spool when neither takes it
// within hookSendTimeout, all within hookBudget. OpenCode process reports
// aren't spooled. A non-nil error is why the event was lost.
func handHook(ctx context.Context, d deps, args []string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("attn hook panicked: %v", r)
		}
	}()
	at := d.now()
	if d.getenv("ATTN_INTERNAL") == "1" {
		return errNotForAttn
	}
	// Read the ancestry before the input: a process may exit as soon as it
	// has written it (an OpenCode TUI closing).
	ancestry := d.ancestry()
	ctx, cancel := context.WithTimeout(ctx, hookBudget)
	defer cancel()
	var e model.HookEvent
	switch {
	case len(args) > 0 && args[0] == opencode.ID:
		var ok bool
		if len(args) == 2 {
			e, ok = readOpenCodeHook(ctx, d, args[1], at)
		}
		if !ok {
			return errNotForAttn
		}
	case len(args) != 1 || !claude.ValidHookEvent(args[0]) || claude.NonInteractive(d.getenv("CLAUDE_CODE_ENTRYPOINT")):
		return errNotForAttn
	default:
		e = claude.ReadHook(args[0], readInput(ctx, d.stdin, maxHookInput))
		e.ID, e.At = rand.Text(), at
		// Every event carries the tab its Claude runs in, as iTerm2 or Rex put it
		// in the environment: it's free to read, and a daemon started since the
		// run's last event learns it from the next one. The daemon works out
		// which app it is from the ancestry.
		e.TerminalID = model.TerminalIDIn(d.getenv)
	}
	e.Ancestry = ancestry
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	if err := h.Check(); err != nil {
		return err // no attn home: attn isn't set up here
	}
	err = handTo(ctx, func(ctx context.Context) error { return d.newClient(h.Socket()).Hook(ctx, e) })
	if err != nil {
		err = handTo(ctx, func(ctx context.Context) error { return wire.Hook(ctx, h.NodeSocket(), e) })
	}
	switch {
	case err == nil:
		return nil
	case opencode.IsReport(e):
		// A report describes the present and the plugin repeats it within a beat.
		// A spooled one would be stale when read and would fill the spool Claude's
		// events share while the daemon is down.
		return fmt.Errorf("OpenCode's %s report not taken: %w", e.Event, err)
	}
	return hook.Spool{Path: h.HookSpool()}.Append(e)
}

// handTo runs hand within hookSendTimeout.
func handTo(ctx context.Context, hand func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, hookSendTimeout)
	defer cancel()
	return hand(ctx)
}

// readOpenCodeHook reads the event attn's OpenCode plugin hands on as
// `attn hook opencode <kind>`: a server's word that it runs, a TUI's
// report of its tabs (JSON on stdin, plus the tab the TUI runs in), or
// one of the server's events (JSON on stdin). ok is false for an unknown
// kind or an event attn doesn't take. Server events carry no tab, since
// the server's environment belongs to no run.
func readOpenCodeHook(ctx context.Context, d deps, kind string, at time.Time) (model.HookEvent, bool) {
	var (
		e  model.HookEvent
		ok bool
	)
	switch kind {
	case opencode.KindServer:
		e, ok = opencode.ServerReport(at), true
	case opencode.KindTabs:
		e, ok = opencode.ReadTabs(readInput(ctx, d.stdin, maxHookInput), at)
		e.TerminalID = model.TerminalIDIn(d.getenv)
	case opencode.KindEvent:
		e, ok = opencode.ReadEvent(readInput(ctx, d.stdin, maxHookInput), at)
	}
	if ok && e.ID == "" {
		e.ID = rand.Text()
	}
	return e, ok
}

// readInput reads up to limit bytes of Claude's JSON input and drains the
// rest so Claude's write never fails. Input still arriving when ctx ends
// is given up on.
func readInput(ctx context.Context, r io.Reader, limit int64) []byte {
	read := make(chan []byte, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r, limit))
		if err == nil {
			_, err = io.Copy(io.Discard, r)
		}
		if err != nil {
			b = nil
		}
		read <- b
	}()
	select {
	case b := <-read:
		return b
	case <-ctx.Done():
		return nil
	}
}

// hookAncestry is the run keys of this process's parent and grandparent;
// one of them is the Claude that ran the hook, unless it has exited or the
// walk fails. The daemon then links the event by its session instead.
func hookAncestry() []string {
	var keys []string
	pid := os.Getppid()
	for range hookAncestors {
		if pid <= 1 {
			break
		}
		p, err := platform.ProcInfo(pid)
		if err != nil {
			break
		}
		keys = append(keys, node.ProcessKey(pid, p.Start))
		pid = p.PPID
	}
	return keys
}
