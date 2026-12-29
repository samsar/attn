package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hook"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/node/wire"
)

// stopInput is a Stop hook's input as Claude Code 2.1.289 writes it, with
// made-up values attn must not pass on.
const stopInput = `{"session_id":"s-1","transcript_path":"/Users/someone/.claude/projects/x/s-1.jsonl","cwd":"/Users/someone/x",` +
	`"permission_mode":"default","hook_event_name":"Stop","stop_hook_active":false,"last_assistant_message":"the secret"}`

// inSession runs the test as a hook of an interactive Claude session,
// whose environment Claude marks as such.
func inSession(t *testing.T) { t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli") }

func markHome(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".attn-home"), []byte(`{"format":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHookHandsTheEventToTheDaemon(t *testing.T) {
	inSession(t)
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	c := &testCLI{t: t, stdin: stopInput, ancestry: []string{"pid:2:2", "pid:1:1"}}
	if code := c.run("hook", "Stop"); code != 0 || c.stdout.Len() != 0 || c.stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
	}
	got := s.Node.Ingested()
	if len(got) != 1 {
		t.Fatalf("ingested %+v", got)
	}
	e := got[0]
	if e.V != 1 || e.Event != "Stop" || e.SessionID != "s-1" || len(e.Ancestry) != 2 || e.ID == "" || !e.At.Equal(cliNow) {
		t.Errorf("event %+v", e)
	}
	if _, err := os.Stat(home.Home{Path: s.Home}.HookSpool()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the event was spooled too: %v", err)
	}
}

// Every event carries its Claude's tab: the id part of an inherited
// ITERM_SESSION_ID, or the Rex pane REX_SESSION and REX_BLOCK name, which
// wins over ITERM_SESSION_ID; nothing for an invalid value. The ids are
// made up.
func TestHookSaysItsTab(t *testing.T) {
	inSession(t)
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	const id = "0D5F2A6E-1111-4222-8333-944455556666"
	const session, block = "session:01a19caf-0000-7000-8000-00000000000a", "block:01a19caf-0000-7000-8000-00000000000b"
	for _, tt := range []struct {
		iTerm, rexSession, rexBlock, want string
	}{
		{"w0t3p1:" + id, "", "", id},
		{"", "", "", ""},
		{"w0t3p1", "", "", ""},
		{"w0t3p1:" + id + `" & (do shell s`, "", "", ""},
		{id, "", "", ""},
		{"", session, block, session + "/" + block},
		{"w0t3p1:" + id, session, block, session + "/" + block},
		{"w0t3p1:" + id, session, "", id},
		{"", session, block + "; rm -rf ~", ""},
	} {
		t.Setenv("ITERM_SESSION_ID", tt.iTerm)
		t.Setenv("REX_SESSION", tt.rexSession)
		t.Setenv("REX_BLOCK", tt.rexBlock)
		for _, event := range []string{"SessionStart", "Stop"} {
			c := &testCLI{t: t, stdin: stopInput}
			if code := c.run("hook", event); code != 0 {
				t.Fatalf("exit %d", code)
			}
		}
		got := s.Node.Ingested()
		if len(got) < 2 {
			t.Fatalf("ingested %d events", len(got))
		}
		for _, e := range got[len(got)-2:] {
			if e.TerminalID != tt.want {
				t.Errorf("%s with ITERM_SESSION_ID %q, REX_SESSION %q, REX_BLOCK %q: terminal_id %q, want %q", e.Event, tt.iTerm, tt.rexSession, tt.rexBlock, e.TerminalID, tt.want)
			}
		}
	}
}

// A hook that finds no Claude above it (its shell's parent exited first)
// still hands on its event, which the daemon links by session.
func TestHookWithoutItsClaudeHandsTheEventOn(t *testing.T) {
	inSession(t)
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	input := `{"session_id":"s-1","transcript_path":"/Users/someone/.claude/projects/x/s-1.jsonl","cwd":"/Users/someone/x",` +
		`"hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`
	c := &testCLI{t: t, stdin: input}
	if code := c.run("hook", "SessionEnd"); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
	}
	got := s.Node.Ingested()
	if len(got) != 1 || got[0].SessionID != "s-1" || got[0].Kind != "prompt_input_exit" || len(got[0].Ancestry) != 0 {
		t.Errorf("ingested %+v", got)
	}
}

func TestHookSpoolsWhenTheDaemonIsDown(t *testing.T) {
	inSession(t)
	h := home.Home{Path: t.TempDir()}
	markHome(t, h.Path)
	t.Setenv("ATTN_HOME", h.Path)
	c := &testCLI{t: t, stdin: stopInput}
	if code := c.run("hook", "Stop"); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
		t.Fatalf("exit %d, %q %q", code, c.stdout.String(), c.stderr.String())
	}
	events, bad, err := hook.Spool{Path: h.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Event != "Stop" || events[0].SessionID != "s-1" {
		t.Errorf("spooled %+v, %d, %v", events, bad, err)
	}
}

// A daemon that accepts the connection and never answers costs the hook
// hookSendTimeout, after which the event is spooled.
func TestHookSpoolsWhenTheDaemonDoesntAnswer(t *testing.T) {
	inSession(t)
	dir, err := os.MkdirTemp("", "attn") // short: a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := home.Home{Path: dir}
	markHome(t, h.Path)
	t.Setenv("ATTN_HOME", h.Path)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", h.Socket())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close() // held open, never answered
		}
	}()
	c := &testCLI{t: t, stdin: stopInput}
	began := time.Now()
	if err := handHook(t.Context(), c.deps(), []string{"Stop"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > hookBudget {
		t.Errorf("the hook took %s, past its budget", took)
	}
	if events, _, err := (hook.Spool{Path: h.HookSpool()}).Drain(); err != nil || len(events) != 1 {
		t.Errorf("spooled %+v, %v", events, err)
	}
}

// On a host a node serves the home and no daemon does: the hook hands the
// event to the node's socket, spooling nothing; a node that doesn't
// answer costs another hookSendTimeout, and the event is spooled, the
// whole within hookBudget.
func TestHookTriesTheNodeSocket(t *testing.T) {
	inSession(t)
	dir, err := os.MkdirTemp("", "attn") // short: a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	h := home.Home{Path: dir}
	markHome(t, h.Path)
	t.Setenv("ATTN_HOME", h.Path)
	n := &ingesting{Remote: wire.NewRemote(wire.RemoteOptions{Name: "box"})}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", h.NodeSocket())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- wire.NewServer(n, wire.Hello{}, slog.New(slog.DiscardHandler)).Serve(ctx, ln) }()
	c := &testCLI{t: t, stdin: stopInput, ancestry: []string{"pid:2:2"}}
	if err := handHook(t.Context(), c.deps(), []string{"Stop"}); err != nil {
		t.Fatal(err)
	}
	if got := n.took(); len(got) != 1 || got[0].Event != "Stop" || got[0].SessionID != "s-1" || got[0].ID == "" {
		t.Errorf("the node took %+v", got)
	}
	if _, err := os.Stat(h.HookSpool()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the event was spooled too: %v", err)
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}

	// A node that holds the connection and never answers.
	silent, err := lc.Listen(t.Context(), "unix", h.NodeSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	began := time.Now()
	if err := handHook(t.Context(), c.deps(), []string{"Stop"}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > hookBudget {
		t.Errorf("the hook took %s, past its budget", took)
	}
	if events, _, err := (hook.Spool{Path: h.HookSpool()}).Drain(); err != nil || len(events) != 1 {
		t.Errorf("spooled %+v, %v", events, err)
	}
}

// ingesting is a node that only takes hook events in: a Remote never run,
// which answers nothing else.
type ingesting struct {
	*wire.Remote
	mu     sync.Mutex
	events []model.HookEvent
}

func (n *ingesting) Ingest(e model.HookEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, e)
}

func (n *ingesting) took() []model.HookEvent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.events)
}

func TestHookFailsOpen(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	tests := []struct {
		name       string
		home       string
		env        string
		entrypoint string
		input      string
		args       []string
		want       error
	}{
		{"no event", marked, "", "cli", stopInput, nil, errNotForAttn},
		{"two events", marked, "", "cli", stopInput, []string{"Stop", "Stop"}, errNotForAttn},
		{"a flag for an event", marked, "", "cli", stopInput, []string{"--help"}, errNotForAttn},
		{"attn's own session", marked, "1", "cli", stopInput, []string{"Stop"}, errNotForAttn},
		// Print and SDK sessions, which attn doesn't show.
		{"a print session", marked, "", "sdk-cli", stopInput, []string{"Stop"}, errNotForAttn},
		{"an SDK session", marked, "", "sdk-ts", stopInput, []string{"Stop"}, errNotForAttn},
		{"no attn home", filepath.Join(t.TempDir(), "none"), "", "cli", stopInput, []string{"Stop"}, home.ErrForeignHome},
		{"garbled input", marked, "", "cli", "{not json", []string{"Stop"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("ATTN_HOME", tt.home)
			t.Setenv("ATTN_INTERNAL", tt.env)
			t.Setenv("CLAUDE_CODE_ENTRYPOINT", tt.entrypoint)
			c := &testCLI{t: t, stdin: tt.input}
			if code := c.run(append([]string{"hook"}, tt.args...)...); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
			}
			if err := handHook(t.Context(), c.deps(), tt.args); !errors.Is(err, tt.want) {
				t.Errorf("handHook = %v, want %v", err, tt.want)
			}
		})
	}
}

// failingHooks are the ways a hook ends before its event is handed on, and
// one that hands it on; "done" stands for an event of its harness's.
var failingHooks = []struct {
	name string
	args []string
	want error
	says string // what the error says, for one that isn't a sentinel
	set  func(t *testing.T, d *deps)
}{
	{name: "handed on", args: []string{"done"}},
	{name: "attn's own session", args: []string{"done"}, want: errNotForAttn, set: func(t *testing.T, _ *deps) { t.Setenv("ATTN_INTERNAL", "1") }},
	{name: "no attn home", args: []string{"done"}, want: home.ErrForeignHome, set: func(t *testing.T, _ *deps) { t.Setenv("ATTN_HOME", filepath.Join(t.TempDir(), "none")) }},
	{name: "no event", want: errNotForAttn},
	{name: "an unknown event", args: []string{"other"}, want: errNotForAttn},
	{name: "a flag for an event", args: []string{"--help"}, want: errNotForAttn},
	{name: "input that never ends", args: []string{"done"}, set: func(t *testing.T, d *deps) {
		r, w := io.Pipe()
		t.Cleanup(func() { w.Close() })
		d.stdin = r
	}},
	{name: "a panic", args: []string{"done"}, says: "attn hook panicked", set: func(_ *testing.T, d *deps) { d.ancestry = func() []string { panic("no process table") } }},
}

// A harness that reads its hooks' output gets its reply, one JSON value alone
// on stdout, however the hook ends, and Claude and OpenCode get nothing at
// all; the hook exits 0, and gives up within the harness's budget.
func TestHookReplies(t *testing.T) {
	const reply = `{"continue":true}`
	intakes := hookIntakes
	t.Cleanup(func() { hookIntakes = intakes })
	hookIntakes = maps.Clone(intakes)
	hookIntakes["third"] = hookIntake{reply: reply, budget: 20 * time.Millisecond,
		read: func(ctx context.Context, d deps, args []string, at time.Time) (model.HookEvent, bool) {
			if !slices.Equal(args, []string{"done"}) {
				return model.HookEvent{}, false
			}
			if at, ok := ctx.Deadline(); !ok || time.Until(at) > 20*time.Millisecond {
				t.Errorf("the hook has until %v (%v), past its harness's budget", at, ok)
			}
			readInput(ctx, d.stdin, maxHookInput)
			return model.HookEvent{V: model.HookEventVersion, Harness: "third", Event: args[0], At: at}, true
		}}
	marked := t.TempDir()
	markHome(t, marked)
	for _, h := range []struct {
		name   string
		prefix []string // what its hooks give before the event
		done   string   // an event of its own
		prints string
	}{
		{"third", []string{"third"}, "done", reply + "\n"},
		{"claude, alone", nil, "Stop", ""},
		{"claude, named", []string{"claude"}, "Stop", ""},
		{"opencode", []string{"opencode"}, "event", ""},
		{"antigravity", []string{"antigravity"}, "Stop", "{}\n"},
	} {
		for _, tt := range failingHooks {
			t.Run(h.name+"/"+tt.name, func(t *testing.T) {
				t.Setenv("ATTN_HOME", marked)
				t.Setenv("ATTN_INTERNAL", "")
				inSession(t)
				c := &testCLI{t: t, stdin: `{"type":"permission.replied"}`}
				d := c.deps()
				if tt.set != nil {
					tt.set(t, &d)
				}
				args := slices.Clone(h.prefix)
				for _, arg := range tt.args {
					if arg == "done" {
						arg = h.done
					}
					args = append(args, arg)
				}
				hookCmd := newHookCmd(d)
				hookCmd.SetArgs(args)
				if err := hookCmd.ExecuteContext(t.Context()); err != nil {
					t.Errorf("the hook failed: %v", err)
				}
				if c.stdout.String() != h.prints || c.stderr.Len() != 0 {
					t.Errorf("stdout %q, stderr %q; want %q alone", c.stdout.String(), c.stderr.String(), h.prints)
				}
				if h.name != "third" {
					return
				}
				err := handHook(t.Context(), d, args)
				if tt.says != "" && (err == nil || !strings.Contains(err.Error(), tt.says)) {
					t.Errorf("handHook = %v, want %q", err, tt.says)
				} else if tt.says == "" && !errors.Is(err, tt.want) {
					t.Errorf("handHook = %v, want %v", err, tt.want)
				}
			})
		}
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || !slices.ContainsFunc(events, func(e model.HookEvent) bool { return e.Harness == "third" && e.Event == "done" && e.ID != "" }) {
		t.Errorf("spooled %+v, %d, %v; want the third harness's events among them", events, bad, err)
	}
}

// Every harness attn installs hooks in has its hooks read: one without would
// have them taken for Claude's, and dropped, saying nothing.
func TestEveryHarnessesHooksAreRead(t *testing.T) {
	for _, id := range adapter.Kinds.IDs() {
		if hookIntakes[id].read == nil {
			t.Errorf("attn hook reads none of %s's hooks: hookIntakes lacks it", id)
		}
	}
}

// unreadHome names the attn home of the hook this test binary runs as below.
const unreadHome = "ATTN_TEST_UNREAD_HOME"

// A harness gone before it reads the reply costs the hook its reply alone: the
// event is handed on, and the hook exits 0. The hook is a process of its own,
// as only a closed standard output of a process's raises SIGPIPE.
func TestHookOutlivesItsReader(t *testing.T) {
	if dir := os.Getenv(unreadHome); dir != "" {
		t.Setenv("ATTN_HOME", dir)
		hookIntakes["third"] = hookIntake{reply: "{}", read: func(_ context.Context, _ deps, _ []string, at time.Time) (model.HookEvent, bool) {
			return model.HookEvent{V: model.HookEventVersion, Harness: "third", Event: "done", At: at}, true
		}}
		if code := Execute(t.Context(), []string{"hook", "third", "done"}); code != 0 {
			t.Errorf("exit %d", code)
		}
		return
	}
	marked := t.TempDir()
	markHome(t, marked)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	hooking := exec.CommandContext(t.Context(), self, "-test.run=^TestHookOutlivesItsReader$")
	hooking.Env = append(os.Environ(), unreadHome+"="+marked, "ATTN_INTERNAL=")
	hooking.Stdout = w
	if err := hooking.Run(); err != nil {
		t.Errorf("the hook: %v", err)
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Event != "done" {
		t.Errorf("spooled %+v, %d, %v; want its event", events, bad, err)
	}
}

// Input that never ends is given up on at the deadline; input past the
// cap is drained, so Claude's write doesn't fail.
func TestReadInput(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if b := readInput(ctx, r, maxHookInput); b != nil {
		t.Errorf("read %q from a pipe that never ended", b)
	}

	big := strings.Repeat("x", maxHookInput+10)
	if b := readInput(t.Context(), strings.NewReader(big), maxHookInput); len(b) != maxHookInput {
		t.Errorf("read %d bytes, want %d", len(b), maxHookInput)
	}
}

// The hook names its parent and grandparent as the node keys runs.
func TestHookAncestry(t *testing.T) {
	keys := hookAncestry()
	if len(keys) == 0 {
		t.Skip("the platform can't read the process table")
	}
	if !strings.HasPrefix(keys[0], "pid:") || len(keys) > hookAncestors {
		t.Errorf("ancestry %v", keys)
	}
}

func TestHooksShowInTheAgents(t *testing.T) {
	r := boardRuns()[0]
	r.Pending = model.Pending{ID: "r-1", Kind: model.PendingApproval, Tool: "Bash", Wants: "git push", Since: cliNow}
	r.HeardAt = cliNow
	startAPI(t, []node.Run{r}, healthy)
	c := &testCLI{t: t}
	if code := c.run("agents", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, c.stderr.String())
	}
	var board model.Board
	if err := json.Unmarshal(c.stdout.Bytes(), &board); err != nil {
		t.Fatal(err)
	}
	a := board.Columns[0].Rows[0]
	if a.Pending == nil || *a.Pending != r.Pending || !a.HeardAt.Equal(cliNow) {
		t.Errorf("agent %+v", a)
	}
}

// openCodeFixture is one of the adapter's OpenCode event fixtures, as
// attn's plugin passes it on.
func openCodeFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "adapter", "opencode", "testdata", "events-2.1.0", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// attn hook opencode trims what attn's plugin passes on as attn hook trims
// Claude's: an event keeps its id, time, and its ask's action and
// resources; a TUI's tabs keep each model and its window, plus the TUI's
// iTerm2 session; a server's word passes as is. Server events carry no
// iTerm2 session. The values are made up.
func TestHookOpenCode(t *testing.T) {
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	t.Setenv("ITERM_SESSION_ID", "w0t1p0:0D5F2A6E-1111-4222-8333-944455556666")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli") // Claude's check stays Claude's
	ancestry := []string{"pid:950:950", "pid:1:1"}
	for _, run := range []struct{ kind, input string }{
		{"event", openCodeFixture(t, "permission.asked")},
		{"tabs", `{"tabs":[{"sessionID":"ses_fakeroot0001","title":"a secret title","active":true,"model":"opencode/fake-model-1","window":200000}],` +
			`"screen":"ses_fakeroot0001","version":"2.1.0"}`},
		{"server", ""},
	} {
		c := &testCLI{t: t, stdin: run.input, ancestry: ancestry}
		if code := c.run("hook", "opencode", run.kind); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", run.kind, code, c.stdout.String(), c.stderr.String())
		}
	}
	got := s.Node.Ingested()
	if len(got) != 3 {
		t.Fatalf("ingested %+v", got)
	}
	ask, tabs, server := got[0], got[1], got[2]
	if ask.Harness != "opencode" || ask.ID != "evt_fake0000000011" || ask.Event != "permission.asked" || ask.SessionID != "ses_fakeroot0001" ||
		ask.Tool != "bash" || ask.Wants != "git push origin fake-branch" || ask.TerminalID != "" || len(ask.Ancestry) != 2 ||
		!ask.At.Equal(time.UnixMilli(1792500065000)) {
		t.Errorf("the ask: %+v", ask)
	}
	b, err := json.Marshal(got)
	if err != nil || strings.Contains(string(b), "PLANTED") || strings.Contains(string(b), "secret title") {
		t.Errorf("a planted string went to the daemon: %s, %v", b, err)
	}
	if tabs.Event != "tabs" || len(tabs.Tabs) != 1 || tabs.Tabs[0].Model != "opencode/fake-model-1" || tabs.Tabs[0].Window != 200000 ||
		tabs.Screen != "ses_fakeroot0001" || tabs.Version != "2.1.0" ||
		tabs.TerminalID != "0D5F2A6E-1111-4222-8333-944455556666" || tabs.ID == "" || !tabs.At.Equal(cliNow) {
		t.Errorf("the tabs: %+v", tabs)
	}
	if server.Event != "server" || server.Harness != "opencode" || server.ID == "" || server.ID == tabs.ID {
		t.Errorf("the server's word: %+v", server)
	}
}

// With what attn hook itself runs on, which is less than the other commands have, a
// TUI's report reaches the daemon, and says whether the TUI is in attn's tmux: never for
// one in a tmux of yours.
func TestHookSaysWhichTUIsAttnHosts(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	t.Setenv("ATTN_HOME", marked)
	for env, want := range map[string]bool{
		filepath.Join(marked, "tmux", "sock") + ",4242,0": true,
		"/private/tmp/tmux-501/default,4242,0":            false,
		"":                                                false,
	} {
		t.Setenv("TMUX", env)
		var got []model.HookEvent
		d := defaultHookDeps()
		d.stdin = strings.NewReader(`{"tabs":[{"sessionID":"ses_fakeroot0001","active":true}],"screen":"ses_fakeroot0001","version":"2.1.0","pid":950}`)
		d.sendHook = func(_ context.Context, _ string, e model.HookEvent) error {
			got = append(got, e)
			return nil
		}
		if err := handHook(t.Context(), d, []string{"opencode", "tabs"}); err != nil || len(got) != 1 || got[0].Hosted != want || got[0].Screen != "ses_fakeroot0001" {
			t.Errorf("TMUX=%q: %v, handed on %+v; want it hosted %t", env, err, got, want)
		}
	}
}

// Plugin input attn doesn't take is nothing to hand on, and the hook fails
// open on any error; a spooled event names its harness and keeps none of
// its ask's words.
func TestHookOpenCodeFailsOpen(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	t.Setenv("ATTN_HOME", marked)
	for _, tt := range []struct {
		name  string
		args  []string
		input string
		want  error
	}{
		{"a kind there is none of", []string{"opencode", "session"}, "{}", errNotForAttn},
		{"no kind", []string{"opencode"}, "{}", errNotForAttn},
		{"an event attn doesn't take", []string{"opencode", "event"}, `{"id":"evt_x","type":"session.text.delta","data":{"sessionID":"ses_x"}}`, errNotForAttn},
		{"a form no session owns", []string{"opencode", "event"}, openCodeFixture(t, "form.created-global"), errNotForAttn},
		{"garbled tabs", []string{"opencode", "tabs"}, "{not json", errNotForAttn},
		{"garbled event", []string{"opencode", "event"}, "{not json", errNotForAttn},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &testCLI{t: t, stdin: tt.input}
			if code := c.run(append([]string{"hook"}, tt.args...)...); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q", code, c.stdout.String(), c.stderr.String())
			}
			if err := handHook(t.Context(), c.deps(), tt.args); !errors.Is(err, tt.want) {
				t.Errorf("handHook = %v, want %v", err, tt.want)
			}
		})
	}
	c := &testCLI{t: t, stdin: openCodeFixture(t, "permission.asked")}
	if code := c.run("hook", "opencode", "event"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Harness != "opencode" || events[0].Tool != "bash" || events[0].Wants != "" {
		t.Errorf("spooled %+v, %d, %v", events, bad, err)
	}
}

// With the daemon down, an OpenCode process report is dropped, not
// spooled: the next beat repeats it, and stale reports would fill the
// spool Claude's events share. OpenCode's events are spooled like Claude's.
func TestHookSpoolsNoOpenCodeReport(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	t.Setenv("ATTN_HOME", marked)
	ancestry := []string{"pid:950:950", "pid:1:1"}
	for _, run := range []struct{ kind, input string }{
		{"server", ""},
		{"tabs", `{"tabs":[{"sessionID":"ses_fakeroot0001","active":true}],"screen":"ses_fakeroot0001","version":"2.1.0","pid":950}`},
		{"event", openCodeFixture(t, "permission.asked")},
	} {
		c := &testCLI{t: t, stdin: run.input, ancestry: ancestry}
		err := handHook(t.Context(), c.deps(), []string{"opencode", run.kind})
		if lost := run.kind != "event"; lost != (err != nil) {
			t.Errorf("%s with the daemon down: %v", run.kind, err)
		}
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Event != "permission.asked" {
		t.Errorf("spooled %+v, %d, %v; want the event alone", events, bad, err)
	}
}

func codexFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "internal", "adapter", "codex", "testdata", "hooks-0.180.0", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// attn hook codex hands on what attn uses of Codex's event, with who answers a
// request, from its session's record, and never a tab: Codex's shared server
// runs hooks with the environment of whichever terminal started it.
func TestHookCodex(t *testing.T) {
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	t.Setenv("ITERM_SESSION_ID", "w0t1p0:0D5F2A6E-1111-4222-8333-944455556666")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli") // Claude's check stays Claude's
	const thread = "01b00000-0000-7000-8000-000000000054"
	record := filepath.Join(t.TempDir(), "rollout-2026-01-02T13-18-57-"+thread+".jsonl")
	asks := strings.Replace(codexFixture(t, "PermissionRequest-bash"), "/Users/test/.codex/sessions/2026/01/02/rollout-2026-01-02T13-18-57-"+thread+".jsonl", record, 1)
	run := func(event, input string) model.HookEvent {
		t.Helper()
		before := len(s.Node.Ingested())
		c := &testCLI{t: t, stdin: input, ancestry: []string{"pid:950:950", "pid:1:1"}}
		if code := c.run("hook", "codex", event); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", event, code, c.stdout.String(), c.stderr.String())
		}
		got := s.Node.Ingested()
		if len(got) != before+1 {
			t.Fatalf("%s: ingested %d events", event, len(got)-before)
		}
		return got[before]
	}
	for _, reviewer := range []string{"", "user", "auto_review"} {
		if reviewer != "" {
			lines := fmt.Sprintf(`{"timestamp":"2026-01-02T13:00:00Z","ordinal":0,"type":"session_meta","payload":{"id":%q}}`+"\n"+
				`{"timestamp":"2026-01-02T13:00:01Z","ordinal":1,"type":"turn_context","payload":{"approvals_reviewer":%q}}`+"\n", thread, reviewer)
			if err := os.WriteFile(record, []byte(lines), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		e := run("PermissionRequest", asks)
		if e.Harness != "codex" || e.ID == "" || e.Event != "PermissionRequest" || e.SessionID != thread || e.Kind != reviewer ||
			e.Tool != "Bash" || e.Wants != "curl -sI https://fake.example" || e.TerminalID != "" || !e.At.Equal(cliNow) {
			t.Errorf("answered by %q: %+v", reviewer, e)
		}
	}
	if e := run("PreModelRequest", codexFixture(t, "PreModelRequest-sampling-child")); !e.Subagent || e.Agent == "" || e.Agent == e.SessionID {
		t.Errorf("a subagent's: %+v", e)
	}
}

// What Codex hands a hook that attn can't use goes nowhere, and never fails
// the hook.
func TestHookCodexFailsOpen(t *testing.T) {
	marked := t.TempDir()
	markHome(t, marked)
	t.Setenv("ATTN_HOME", marked)
	for _, tt := range []struct {
		name  string
		args  []string
		input string
	}{
		{"no event", []string{"codex"}, codexFixture(t, "Stop")},
		{"another event than it says", []string{"codex", "Stop"}, codexFixture(t, "SessionEnd")},
		{"one attn doesn't know", []string{"codex", "Later"}, `{"hook_event_name":"Later","session_id":"01b00000-0000-7000-8000-000000000054"}`},
		{"no thread", []string{"codex", "Stop"}, `{"hook_event_name":"Stop","session_id":"x"}`},
		{"garbled", []string{"codex", "Stop"}, "{not json"},
	} {
		c := &testCLI{t: t, stdin: tt.input}
		if code := c.run(append([]string{"hook"}, tt.args...)...); code != 0 || c.stdout.Len()+c.stderr.Len() != 0 {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", tt.name, code, c.stdout.String(), c.stderr.String())
		}
		if err := handHook(t.Context(), c.deps(), tt.args); !errors.Is(err, errNotForAttn) {
			t.Errorf("%s: handHook = %v", tt.name, err)
		}
	}
	c := &testCLI{t: t, stdin: codexFixture(t, "PermissionRequest-bash")}
	if code := c.run("hook", "codex", "PermissionRequest"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	events, bad, err := hook.Spool{Path: home.Home{Path: marked}.HookSpool()}.Drain()
	if err != nil || bad != 0 || len(events) != 1 || events[0].Harness != "codex" || events[0].Tool != "Bash" || events[0].Wants != "" {
		t.Errorf("spooled %+v, %d, %v", events, bad, err)
	}
}

// The hook reads its ancestry before its input: a TUI may exit as soon as
// it has written its closing report.
func TestHookReadsItsAncestryFirst(t *testing.T) {
	s := startAPI(t, nil, healthy)
	markHome(t, s.Home)
	r, w := io.Pipe()
	c := &testCLI{t: t}
	d := c.deps()
	d.stdin = r
	d.ancestry = func() []string {
		go func() {
			io.WriteString(w, `{"tabs":[],"closing":true,"pid":901}`)
			w.Close()
		}()
		return []string{"pid:901:901"}
	}
	if err := handHook(t.Context(), d, []string{"opencode", "tabs"}); err != nil {
		t.Fatal(err)
	}
	if got := s.Node.Ingested(); len(got) != 1 || got[0].Kind != "closing" || got[0].PID != 901 || len(got[0].Ancestry) != 1 {
		t.Errorf("ingested %+v", got)
	}
}

// attn node sign-in tells its node that a sign-in there ended, however it
// did; where that node doesn't answer it tells you so of one that ended
// well alone: a failed one changed nothing, and its own line says why.
func TestTellSignedIn(t *testing.T) {
	dir, err := os.MkdirTemp("", "attn") // short: a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := home.Home{Path: dir}
	tells := func(code int) string {
		var said bytes.Buffer
		tellSignedIn(t.Context(), deps{stderr: &said}, h, code)
		return said.String()
	}
	for code, want := range map[int]string{0: "attn: the node here sees the sign-in within 10 minutes: ", 1: "", 130: ""} {
		if got := tells(code); want == "" && got != "" || !strings.HasPrefix(got, want) {
			t.Errorf("exit %d, no node: says %q, want %q", code, got, want)
		}
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", h.NodeSocket())
	if err != nil {
		t.Fatal(err)
	}
	var told atomic.Int32
	srv := wire.NewServer(wire.NewRemote(wire.RemoteOptions{Name: "box"}), wire.Hello{}, slog.New(slog.DiscardHandler))
	srv.SetSignedIn(func() { told.Add(1) })
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx, ln) }()
	for i, code := range []int{0, 1, 130} {
		if got := tells(code); got != "" || told.Load() != int32(i)+1 {
			t.Errorf("exit %d: says %q, the node told %d times, want %d", code, got, told.Load(), i+1)
		}
	}
	cancel()
	if err := <-served; err != nil {
		t.Error(err)
	}
}
