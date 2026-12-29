package cmd

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/samsar/attn/internal/adapter/antigravity"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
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
	// hookAncestors is how many ancestors the hook looks at: a harness runs a
	// hook directly or through a shell.
	hookAncestors = 2
	// reviewerWithin bounds the look through a Codex session's record for who
	// answers a request.
	reviewerWithin = 250 * time.Millisecond
	// antigravityBudget is hookBudget for agy, which waits for its hooks before
	// each call of its model and as a turn ends.
	antigravityBudget = 250 * time.Millisecond
)

// hookShells are the names of a shell a harness runs hooks through: sh, and
// those macOS's sh goes by, since it runs one of the others.
var hookShells = []string{"sh", "bash", "dash", "zsh"}

func newHookCmd(d deps) *cobra.Command {
	return &cobra.Command{
		Use:   "hook <event> | hook opencode <server|tabs|event|reply> | hook codex <event> | hook antigravity <event>",
		Short: "Hand one hook event to the daemon; Claude's and Codex's hooks and attn's plugins in OpenCode and Antigravity run it",
		Long: `Read a Claude Code hook event's input on stdin and hand what attn uses of it to
the daemon, or to the spool when the daemon doesn't take it at once. attn
install hooks has Claude run it. It always exits 0 and prints nothing, so
it never changes what Claude does.

attn hook opencode does the same for attn's plugin in OpenCode: a server
saying it runs, a TUI's report of its tabs or of a reply it put on OpenCode's
queue, or one of the server's events, its JSON on stdin. attn hook codex does
it for a hook of Codex's, and attn hook antigravity for one of Antigravity's,
which reads what its hooks print: that prints {}, which asks for nothing and
decides nothing.`,
		Hidden: true,
		// The harness decides what follows the event's name; nothing in it may make
		// the hook print usage and fail.
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			// A hook fails open: it exits 0 and prints nothing but its harness's
			// reply, since a harness treats a failing hook as something to show or act
			// on. The error is only for tests.
			_ = handHook(cmd.Context(), d, args)
			return nil
		},
	}
}

// hookIntake is how attn hook takes one harness's hooks.
type hookIntake struct {
	// accept validates args and environment before walking process ancestry;
	// nil accepts all args.
	accept func(d deps, args []string) bool
	// read reads the event a hook hands on, given what follows the harness's id
	// on its command line; false for one attn doesn't take.
	read func(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool)
	// report tells an event that describes the present, which the harness
	// repeats within a beat, from the rest; nil for a harness without any. A
	// spooled report would be stale when read, and would fill the spool the
	// other events share while the daemon is down.
	report func(e model.HookEvent) bool
	// reply is what the hook prints, for a harness that reads its hooks' output
	// as an answer: one JSON value that asks for nothing and decides nothing,
	// whatever the event. Empty for a harness its hooks print nothing for.
	reply string
	// budget is hookBudget for a harness that waits on its hooks and wants them
	// sooner; 0 for hookBudget itself.
	budget time.Duration
	// ranBy reports whether a process is the harness's by its name, cut short as
	// the kernel keeps it (platform.Proc.Comm). It is for a harness whose agents
	// can start another process of its own that runs hooks, such as a server or
	// a headless one: the event then names the process that ran the hook alone,
	// never the agent above it, and none that isn't the harness's (hookRunner).
	// It goes with harness.Rules.NeverBySession, without which an event so short
	// of names would go by its session. Nil names the hook's parent and
	// grandparent, whatever they are.
	//
	// Before setting it, check on Linux that the harness's agents don't adopt
	// orphans (PR_SET_CHILD_SUBREAPER). If one does, and a headless one it
	// started dies while its hook runs, the kernel makes the agent the parent of
	// the hook, or of its shell, and the event names the agent: nothing tells
	// that from a hook the agent ran.
	ranBy func(name string) bool
}

// hookIntakes are the harnesses whose hooks run attn hook, by id.
var hookIntakes = map[string]hookIntake{
	claude.ID:   {accept: acceptClaudeHook, read: readClaudeHook},
	opencode.ID: {accept: acceptOpenCodeHook, read: readOpenCodeHook, report: opencode.IsReport},
	codex.ID:    {accept: acceptOneArg, read: readCodexHook},
	antigravity.ID: {
		accept: acceptOneArg,
		read:   readAntigravityHook, reply: "{}", budget: antigravityBudget,
		// Its headless copies (agy -p) and its shared server run the same hooks.
		// Whether agy adopts orphans on Linux isn't known: a dead copy's hook would
		// then count as that of the agent that ran it.
		ranBy: antigravity.RanBy,
	},
}

// intakeOf finds whose hook ran attn hook args, and what follows the
// harness's id there. An event alone is Claude's.
func intakeOf(args []string) (hookIntake, []string) {
	if len(args) > 0 {
		if in, ok := hookIntakes[args[0]]; ok {
			return in, args[1:]
		}
	}
	return hookIntakes[claude.ID], args
}

// errNotForAttn: there is nothing to hand on. The hook had no event name,
// ran in a session attn runs for itself or in a print or SDK session
// (which attn doesn't show), or its input holds nothing attn takes.
var errNotForAttn = errors.New("no event for attn")

// handHook answers the harness and hands the event on. The reply goes first,
// so nothing that goes wrong with the event can lose it, repeat it or print
// beside it. A non-nil error is why the event, or the reply, was lost.
func handHook(ctx context.Context, d deps, args []string) error {
	at := d.now()
	in, args := intakeOf(args)
	var unsaid error
	if in.reply != "" {
		// A harness gone before it reads the reply would otherwise end the hook
		// by SIGPIPE, its event with it.
		signal.Ignore(syscall.SIGPIPE)
		if _, err := fmt.Fprintln(d.stdout, in.reply); err != nil {
			unsaid = fmt.Errorf("answer the hook: %w", err)
		}
	}
	return errors.Join(unsaid, in.hand(ctx, d, args, at))
}

// hand hands the event to the daemon, else to the node (on a host, where a
// node serves the home), or to the spool when neither takes it within
// hookSendTimeout, all within the harness's budget. A report isn't spooled.
func (in hookIntake) hand(ctx context.Context, d deps, args []string, at time.Time) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("attn hook panicked: %v", r)
		}
	}()
	if d.getenv("ATTN_INTERNAL") == "1" {
		return errNotForAttn
	}
	if in.accept != nil && !in.accept(d, args) {
		return errNotForAttn
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(in.budget, hookBudget))
	defer cancel()
	// Read the ancestry before the input: a process may exit as soon as it
	// has written it (an OpenCode TUI closing).
	ancestry := in.ancestry(d)
	e, ok := in.read(ctx, d, args, at)
	if !ok {
		return errNotForAttn
	}
	if e.ID == "" {
		e.ID = rand.Text()
	}
	e.Ancestry = ancestry
	h, err := home.Resolve()
	if err != nil {
		return err
	}
	if err := h.Check(); err != nil {
		return err // no attn home: attn isn't set up here
	}
	err = handTo(ctx, func(ctx context.Context) error {
		if d.sendHook != nil {
			return d.sendHook(ctx, h.Socket(), e)
		}
		return d.newClient(h.Socket()).Hook(ctx, e)
	})
	if err != nil {
		err = handTo(ctx, func(ctx context.Context) error { return wire.Hook(ctx, h.NodeSocket(), e) })
	}
	switch {
	case err == nil:
		return nil
	case in.report != nil && in.report(e):
		return fmt.Errorf("%s's %s report not taken: %w", model.HarnessWord(e.HarnessOf()), e.Event, err)
	}
	return hook.Spool{Path: h.HookSpool()}.Append(e)
}

// handTo runs hand within hookSendTimeout.
func handTo(ctx context.Context, hand func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, hookSendTimeout)
	defer cancel()
	return hand(ctx)
}

func acceptClaudeHook(d deps, args []string) bool {
	return len(args) == 1 && claude.ValidHookEvent(args[0]) && !claude.NonInteractive(d.getenv("CLAUDE_CODE_ENTRYPOINT"))
}

func acceptOpenCodeHook(_ deps, args []string) bool {
	return len(args) == 1 && slices.Contains([]string{opencode.KindServer, opencode.KindTabs, opencode.KindEvent, opencode.KindReply}, args[0])
}

func acceptOneArg(_ deps, args []string) bool {
	return len(args) == 1
}

// readClaudeHook reads the event Claude's hooks hand on as attn hook <event>,
// its JSON on stdin. ok is false for an event Claude has none of, and in a
// print or SDK session. Every event carries the tab its Claude runs in, as
// iTerm2 or Rex put it in the environment: it's free to read, and a daemon
// started since the run's last event learns it from the next one. The daemon
// works out which app it is from the ancestry.
func readClaudeHook(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool) {
	if !acceptClaudeHook(d, args) {
		return model.HookEvent{}, false
	}
	e := readClaudeInput(ctx, args[0], d.stdin, maxHookInput)
	e.At, e.TerminalID = at, model.TerminalIDIn(d.getenv)
	return e, true
}

// readClaudeInput streams a Claude hook payload directly from r without
// buffering multi-megabyte tool outputs, draining any remainder so the
// harness's write never fails.
func readClaudeInput(ctx context.Context, event string, r io.Reader, limit int64) model.HookEvent {
	done := make(chan model.HookEvent, 1)
	go func() {
		e := claude.ReadHookReader(event, io.LimitReader(r, limit))
		_, _ = io.Copy(io.Discard, r)
		done <- e
	}()
	select {
	case e := <-done:
		return e
	case <-ctx.Done():
		return model.HookEvent{V: model.HookEventVersion, Event: event}
	}
}

// readOpenCodeHook reads the event attn's OpenCode plugin hands on as
// `attn hook opencode <kind>`: a server's word that it runs, a TUI's
// report of its tabs (JSON on stdin, plus the tab the TUI runs in) or of a
// reply attn left it, or one of the server's events (JSON on stdin). ok is false for an unknown
// kind or an event attn doesn't take. Server events carry no tab, since
// the server's environment belongs to no run.
func readOpenCodeHook(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool) {
	if len(args) != 1 {
		return model.HookEvent{}, false
	}
	switch args[0] {
	case opencode.KindServer:
		return opencode.ServerReport(at), true
	case opencode.KindTabs:
		e, ok := opencode.ReadTabs(readInput(ctx, d.stdin, maxHookInput), at)
		e.TerminalID, e.Hosted = model.TerminalIDIn(d.getenv), inOwnTmux(d)
		return e, ok
	case opencode.KindEvent:
		return opencode.ReadEvent(readInput(ctx, d.stdin, maxHookInput), at)
	case opencode.KindReply:
		return opencode.ReadReply(readInput(ctx, d.stdin, maxHookInput), at)
	}
	return model.HookEvent{}, false
}

// inOwnTmux reports whether the hook runs in a pane of attn's tmux.
func inOwnTmux(d deps) bool {
	h, err := home.Resolve()
	return err == nil && tmux.New(h.Tmux(), tmux.Options{}).Owns(d.getenv("TMUX"))
}

// readCodexHook reads the event Codex's hooks hand on as attn hook codex
// <event>, its JSON on stdin. ok is false for an event attn doesn't know. It
// carries no tab: a session of Codex's own server runs its hooks with that
// server's environment, which is of whichever terminal started it.
func readCodexHook(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool) {
	if len(args) != 1 {
		return model.HookEvent{}, false
	}
	e, ok := codex.ReadHook(readInput(ctx, d.stdin, maxHookInput), func(rollout string) string {
		ctx, cancel := context.WithTimeout(ctx, reviewerWithin)
		defer cancel()
		reviewer, err := codex.ReviewerOf(ctx, rollout)
		if err != nil {
			return "" // nobody known to answer it, so it counts as yours
		}
		return reviewer
	})
	e.At = at
	return e, ok && e.Event == args[0]
}

// readAntigravityHook reads the event Antigravity's hooks hand on as attn hook
// antigravity <event>, its JSON on stdin. ok is false for an event attn doesn't
// take. It carries the tab of the environment agy runs in, which only an event
// of a session's own process gives a run: the shared server's is of whichever
// terminal started it, and its events go to no run.
func readAntigravityHook(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool) {
	if len(args) != 1 {
		return model.HookEvent{}, false
	}
	e, ok := antigravity.ReadHook(args[0], readInput(ctx, d.stdin, maxHookInput))
	e.At, e.TerminalID = at, model.TerminalIDIn(d.getenv)
	return e, ok
}

// readInput reads up to limit bytes of a hook's JSON input and drains the
// rest so the harness's write never fails. Input still arriving when ctx ends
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

// ancestry is the run keys the event names of the processes above the hook.
func (in hookIntake) ancestry(d deps) []string {
	if in.ranBy == nil {
		return d.ancestry()
	}
	return hookRunner(hookWalk(os.Getppid(), platform.ProcBasic), in.ranBy)
}

// hookAncestry is the run keys of this process's parent and grandparent;
// one of them is the agent that ran the hook, unless it has exited or the
// walk fails. The daemon then links the event by its session instead.
func hookAncestry() []string {
	walk := hookWalk(os.Getppid(), platform.ProcBasic)
	keys := make([]string, 0, len(walk))
	for _, p := range walk {
		keys = append(keys, node.ProcessKey(p.PID, p.Start))
	}
	return keys
}

// hookWalk is the process pid and those above it, nearest first: hookAncestors
// at most, and none past one that look can't tell of.
func hookWalk(pid int, look func(pid int) (platform.Proc, error)) []platform.Proc {
	var walk []platform.Proc
	for range hookAncestors {
		if pid <= 1 {
			break
		}
		p, err := look(pid)
		if err != nil {
			break
		}
		walk = append(walk, p)
		pid = p.PPID
	}
	return walk
}

// hookRunner is the run key of the process that ran the hook, alone: the
// hook's parent, or the one above where the parent is a shell. There is none
// if that isn't the harness's, by ranBy, or walk doesn't reach it. What is
// above it is never named: that may be the agent, but it didn't run the hook.
//
// The name is enough, since one ranBy doesn't know only loses the event. An
// update that renames a running program's file leaves it as it was, and asking
// the kernel for it can't block, as asking for the file can.
func hookRunner(walk []platform.Proc, ranBy func(name string) bool) []string {
	for _, p := range walk {
		if ranBy(p.Comm) {
			return []string{node.ProcessKey(p.PID, p.Start)}
		}
		if !slices.Contains(hookShells, p.Comm) {
			break
		}
	}
	return nil
}
