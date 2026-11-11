//go:build e2e

package e2e

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestReplies types replies into a hosted agent with attn's hooks
// installed. The fake takes a bracketed paste and Enter as Claude does,
// and its UserPromptSubmit hook tells the daemon what it took, except for
// commands, as Claude runs none for one. attn reply's text and stdin's
// (several lines, unicode, a tab) are delivered. A command not meant as
// one, a turn the agent moved on from, and a reply while a terminal shows
// it are refused, nothing typed. attn reply --command types a command,
// unconfirmed once Claude's 15 s are up. The board has no reply box: c
// opens nothing, and nothing offers it. The log names no reply. attn is
// built with no runnable osascript, so no terminal app is ever asked
// anything.
func TestReplies(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shortHome(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath=/usr/bin/false")
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	hostedDir, configDir, work := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "e2e project")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "PATH=")
	}),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		// The fake's hooks find this attn first, as a session's find yours.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	out, code := attn(t, bin, env, "new", work)
	id, _ := startedAgent(t, out, code)
	atPrompt := func(turn string) func(model.Agent) bool {
		return func(a model.Agent) bool {
			return a.Activity == model.ActivityNeedsYou && a.Because == model.BecauseTurnDone && a.Turn != "" && a.Turn != turn
		}
	}
	a := awaitShown(t, bin, env, id, atPrompt(""))

	// A tmux before 3.7 can't say whether Claude is taking a paste: attn types
	// nothing and says replies need a newer one.
	if !installed.SaysPaste() {
		out, code = attn(t, bin, env, "reply", id, "yes, go ahead")
		if code == 0 || !strings.Contains(out, "replies need tmux 3.7 or later") || len(promptsOf(t, work)) != 0 {
			t.Errorf("attn reply on tmux %s: exit %d, typed %q\n%s", installed.Version, code, promptsOf(t, work), out)
		}
		t.Skipf("tmux %s types no replies: the rest needs 3.7", installed.Version)
	}

	// attn reply: typed at the prompt, and Claude took it, as its hook says.
	out, code = attn(t, bin, env, "reply", id, "yes, go ahead")
	if code != 0 || !strings.Contains(out, id+"  ✓ delivered  Claude took the reply") {
		t.Fatalf("attn reply: exit %d\n%s", code, out)
	}
	a = awaitShown(t, bin, env, id, atPrompt(a.Turn))

	// From stdin: several lines, unicode and a tab, as typed.
	text := "first line\nsecond 日本語 🙂\tend"
	out, code = attnWithStdin(t, bin, env, text, "reply", id, "-", "--json")
	if code != 0 || !strings.Contains(out, `"state": "delivered"`) {
		t.Fatalf("attn reply -: exit %d\n%s", code, out)
	}
	if got, want := promptsOf(t, work), []string{"yes, go ahead", text}; !slices.Equal(got, want) {
		t.Errorf("the fake took %q, want %q", got, want)
	}
	a = awaitShown(t, bin, env, id, atPrompt(a.Turn))

	// Refused with nothing typed: a command not meant as one, a turn it moved
	// on from, and while a terminal shows it.
	for _, tt := range []struct {
		args []string
		says string
	}{
		{[]string{"reply", id, "/compact"}, "--command sends it as one"},
		{[]string{"reply", id, "yes", "--turn", "t-000000000000"}, "it moved on since you began the reply"},
	} {
		if out, code := attn(t, bin, env, tt.args...); code != 1 || !strings.Contains(out, tt.says) {
			t.Errorf("attn %q: exit %d\n%s", tt.args, code, out)
		}
	}
	tm := attachIn(t, bin, env, id)
	tm.waitFor(t, "its screen", func(s string) bool { return strings.Contains(s, hostedMark) })
	const notTyped = "✖ not typed  it's open in a terminal: reply there, or detach it (ctrl+\\) and try again"
	if out, code := attn(t, bin, env, "reply", id, "while attached"); code != 1 || !strings.Contains(out, notTyped) {
		t.Errorf("attached: exit %d\n%s", code, out)
	}
	// attn attach by hand, not in a board's split: a terminal of its own,
	// which attn calls a tab.
	if a := awaitShown(t, bin, env, id, func(a model.Agent) bool { return a.Attached }); !a.Attached || a.AttachedIn != model.PlaceTab {
		t.Errorf("the agent said a terminal shows it %v, in %q; want in a tab", a.Attached, a.AttachedIn)
	}
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Errorf("detaching: %v", err)
	}
	if a := awaitShown(t, bin, env, id, func(a model.Agent) bool { return !a.Attached }); a.Attached || a.AttachedIn != "" {
		t.Errorf("detached, the agent still says a terminal shows it: %v, in %q", a.Attached, a.AttachedIn)
	}
	if got := promptsOf(t, work); len(got) != 2 {
		t.Errorf("the fake took %d prompts after the refusals, want 2", len(got))
	}

	// The board: c on the agent at its prompt, open nowhere, opens no box and
	// types nothing; the keys (?), shown once the board has taken the c, list
	// no reply, and no hint offers one.
	b := startBoard(t, bin, env)
	b.waitFor(t, "⏎  open here   d  details →")
	b.send(t, "c")
	b.send(t, "?")
	b.waitFor(t, "ON THE AGENT, IN ALL THREE VIEWS")
	if screen := b.screen(); strings.Contains(screen, "Reply  ") || strings.Contains(screen, "reply") || strings.Contains(screen, "where it's open") {
		t.Errorf("c on the board, then ?: a box, a toast or a row of a reply:\n%s", screen)
	}
	if got := promptsOf(t, work); len(got) != 2 {
		t.Errorf("the fake took %d prompts after the board's c, want 2", len(got))
	}

	// A command meant as one: typed, and, Claude saying nothing of it,
	// unconfirmed after 15 s.
	const notConfirmed = "Claude doesn't say when it takes a command"
	out, code = attn(t, bin, env, "reply", id, "/compact", "--command")
	if code != 1 || !strings.Contains(out, id+"  ✖ not confirmed  "+notConfirmed) {
		t.Errorf("attn reply --command: exit %d\n%s", code, out)
	}
	if got := promptsOf(t, work); len(got) != 3 || got[2] != "/compact" {
		t.Errorf("the fake took %q", got)
	}

	out, code = attn(t, bin, env, "agent", "events", id)
	if code != 0 || strings.Count(out, "Claude took your reply") != 2 || strings.Count(out, "your reply wasn't typed: it's open in a terminal") != 1 ||
		strings.Count(out, notConfirmed) != 1 {
		t.Errorf("attn agent events: exit %d\n%s", code, out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"go ahead", "second line", "日本語", "while attached", "/compact"})
}

// attnWithStdin runs the binary with stdin and returns its combined output
// and exit code.
func attnWithStdin(t *testing.T, bin string, env []string, stdin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env, cmd.Stdin = env, strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.String(), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("run attn %q: %v", args, err)
	}
	return out.String(), 0
}
