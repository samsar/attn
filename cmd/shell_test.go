package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// shellRuns is the fixture board with the first agent, adopted, in dir and
// titled with control sequences, and a hosted agent in dir too.
func shellRuns(dir string) []node.Run {
	runs := boardRuns()
	runs[0].Cwd = dir
	runs[0].Conversation.Title = "fix \x1b]52;c;aGk=\x07token\x1b[2J race"
	hosted := hostedFixtureRun()
	hosted.Cwd = dir
	return append(runs, hosted)
}

// attn shell execs a login shell in the agent's folder, with this
// terminal's environment and PWD set, for adopted and hosted agents alike.
// It titles the terminal after the agent with control characters removed,
// and marks nothing read.
func TestShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	dir := t.TempDir()
	s := startAPI(t, shellRuns(dir), healthy)
	env := []string{"HOME=/Users/test", "PWD=/Users/test/elsewhere", "OLDPWD=/tmp", "TERM=xterm-ghostty", "PATH=/usr/bin:/bin"}
	for _, key := range []string{"pid:1:1", "pid:5:5"} {
		c := &testCLI{t: t, term: true, env: env}
		id := state.AgentID("local", key)
		unread := agentUnread(t, s, key)
		if code := c.run("shell", id); code != 0 {
			t.Fatalf("%s: exit %d: %s", key, code, c.stderr.String())
		}
		want := execCall{path: "/bin/zsh", argv: []string{"-zsh"}, env: []string{"HOME=/Users/test", "TERM=xterm-ghostty", "PATH=/usr/bin:/bin", "PWD=" + dir}}
		if !slices.Equal(c.chdirs, []string{dir}) || len(c.execs) != 1 || c.execs[0].path != want.path || !slices.Equal(c.execs[0].argv, want.argv) || !slices.Equal(c.execs[0].env, want.env) {
			t.Errorf("%s: moved to %q, ran %+v; want %s, then %+v", key, c.chdirs, c.execs, dir, want)
		}
		if agentUnread(t, s, key) != unread {
			t.Errorf("%s: its read state changed", key)
		}
		if key == "pid:1:1" {
			if got := c.stdout.String(); got != "\x1b]2;shell · fix ]52;c;aGk=token[2J race\x07" {
				t.Errorf("titled %q", got)
			}
		}
	}
}

func agentUnread(t *testing.T, s *apitest.Server, key string) bool {
	t.Helper()
	a, ok := s.State.AgentOfRun(key)
	if !ok {
		t.Fatalf("no agent of %s", key)
	}
	return a.Unread
}

// markUnread marks the agent of run key unread, as by hand.
func markUnread(t *testing.T, s *apitest.Server, key string) {
	t.Helper()
	a, ok := s.State.AgentOfRun(key)
	if !ok {
		t.Fatalf("no agent of %s", key)
	}
	if a.Unread {
		return
	}
	if _, err := s.State.Act(a.ID, model.ActionUnread, model.ActionRequest{}, client.NewIdempotencyKey(), cliNow); err != nil {
		t.Fatal(err)
	}
}

// An ended agent still has a folder, and a shell opens in it.
func TestShellInAnEndedAgentsFolder(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	dir := t.TempDir()
	c := &testCLI{t: t, term: true, env: []string{"HOME=/Users/test"}}
	s := startAPI(t, shellRuns(dir), healthy)
	id := state.AgentID("local", "pid:5:5")
	if code := c.run("agent", "park", id); code != 0 {
		t.Fatalf("park: exit %d: %s", code, c.stderr.String())
	}
	s.Node.Set(node.Snapshot{Health: healthy})
	s.API.Sync()
	if code := c.run("shell", id); code != 0 || !slices.Equal(c.chdirs, []string{dir}) || len(c.execs) != 1 {
		t.Errorf("exit %d, moved to %q, ran %d: %s", code, c.chdirs, len(c.execs), c.stderr.String())
	}
}

// What attn shell refuses, before it runs anything.
func TestShellRefused(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gone, notDir := shellRuns(filepath.Join(dir, "gone")), shellRuns(file)
	for _, tt := range []struct {
		name    string
		runs    []node.Run
		ref     string
		shell   string
		notTerm bool
		execErr error
		code    int
		says    string
	}{
		{"not in a terminal", shellRuns(dir), state.AgentID("local", "pid:1:1"), "/bin/zsh", true, nil, exitFailure,
			"attn shell opens a shell in this terminal, and this isn't one: run it in a terminal"},
		{"no $SHELL", shellRuns(dir), state.AgentID("local", "pid:1:1"), "", false, nil, exitFailure,
			`attn shell runs your shell, $SHELL, which isn't an absolute path ("")`},
		{"a $SHELL on PATH", shellRuns(dir), state.AgentID("local", "pid:1:1"), "zsh", false, nil, exitFailure,
			`attn shell runs your shell, $SHELL, which isn't an absolute path ("zsh")`},
		{"no such agent", shellRuns(dir), "a-ffffffffffff", "/bin/zsh", false, nil, exitFailure, "no agent a-ffffffffffff: attn agents lists them"},
		{"a title", shellRuns(dir), "fix token refresh race", "/bin/zsh", false, nil, exitUsage,
			`attn shell takes an agent's id (a-…), as attn agents prints it, not "fix token refresh race"`},
		{"a run id", shellRuns(dir), "r-0123456789ab", "/bin/zsh", false, nil, exitUsage, `attn shell takes an agent's id (a-…)`},
		{"its folder gone", gone, state.AgentID("local", "pid:1:1"), "/bin/zsh", false, nil, exitFailure, "'s folder, " + filepath.Join(dir, "gone") + ", is gone"},
		{"its folder a file", notDir, state.AgentID("local", "pid:1:1"), "/bin/zsh", false, nil, exitFailure, ", isn't a directory"},
		{"the shell won't run", shellRuns(dir), state.AgentID("local", "pid:1:1"), "/bin/zsh", false, errors.New("exec format error"), exitFailure,
			"attn: run /bin/zsh: exec format error"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SHELL", tt.shell)
			c := &testCLI{t: t, term: !tt.notTerm, execErr: tt.execErr}
			startAPI(t, tt.runs, healthy)
			code := c.run("shell", tt.ref)
			if code != tt.code || !strings.Contains(c.stderr.String(), tt.says) {
				t.Errorf("exit %d, %q; want %d saying %q", code, c.stderr.String(), tt.code, tt.says)
			}
			if tt.execErr == nil && (len(c.execs) != 0 || len(c.chdirs) != 0) {
				t.Errorf("moved to %q, ran %+v", c.chdirs, c.execs)
			}
		})
	}
}

// With --hold (as the board's s runs it) a failing attn shell says why
// once and waits for Enter, so its split, which closes as it exits, shows
// why. Without a terminal or --hold it exits at once.
func TestShellHoldsAFailure(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	dir := t.TempDir()
	gone := filepath.Join(dir, "gone")
	runs := shellRuns(gone)
	runs[len(runs)-1].Cwd = dir
	startAPI(t, runs, healthy)
	id, hosted := state.AgentID("local", "pid:1:1"), state.AgentID("local", "pid:5:5")
	for _, tt := range []struct {
		name    string
		args    []string
		term    bool
		execErr error
		says    string
	}{
		{"its folder gone", []string{"shell", "--hold", id}, true, nil, "attn: " + id + "'s folder, " + gone + ", is gone\n\nPress Enter to close.\n"},
		{"its shell not starting", []string{"shell", "--hold", hosted}, true, errors.New("exec format error"), "attn: run /bin/zsh: exec format error\n\nPress Enter to close.\n"},
		{"without --hold", []string{"shell", id}, true, nil, "attn: " + id + "'s folder, " + gone + ", is gone\n"},
		{"not in a terminal", []string{"shell", "--hold", id}, false, nil, "attn: attn shell opens a shell in this terminal, and this isn't one: run it in a terminal\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &testCLI{t: t, term: tt.term, execErr: tt.execErr, stdin: "\n"}
			if code := c.run(tt.args...); code != exitFailure || c.stderr.String() != tt.says {
				t.Errorf("exit %d, %q; want %d, %q", code, c.stderr.String(), exitFailure, tt.says)
			}
		})
	}
}

// Holding, attn shell exits on Enter, end of input, or a signal (as the
// split closing sends). Its message is cleaned of control characters,
// folder names included. The time is synctest's: nothing sleeps.
func TestHoldWaitsForEnter(t *testing.T) {
	for _, end := range []string{"enter", "end of input", "signal"} {
		synctest.Test(t, func(t *testing.T) {
			in, typed := io.Pipe()
			var out bytes.Buffer
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- holdOn(ctx, deps{stdin: in, stderr: &out}, errors.New("a-0123456789ab's folder, /tmp/x\x1b]2;owned\x07, is gone"))
			}()
			synctest.Wait()
			select {
			case err := <-done:
				t.Fatalf("%s: exited before it: %v", end, err)
			default:
			}
			switch end {
			case "enter":
				if _, err := typed.Write([]byte("\n")); err != nil {
					t.Fatal(err)
				}
			case "end of input":
				typed.Close()
			case "signal":
				cancel()
			}
			if err := <-done; !errors.Is(err, exitCode(exitFailure)) {
				t.Errorf("%s: %v, want exit status 1", end, err)
			}
			typed.Close() // the read a signal left waiting
			if want := "attn: a-0123456789ab's folder, /tmp/x]2;owned, is gone\n\nPress Enter to close.\n"; out.String() != want {
				t.Errorf("%s: said %q, want %q", end, out.String(), want)
			}
		})
	}
}
