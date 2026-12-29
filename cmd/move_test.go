package cmd

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/api"
	"github.com/samsar/attn/internal/api/apitest"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/state"
)

// moveAPI serves the fixture board on a node that starts runs. Your agent
// in pid:2:2 sits at its prompt in an iTerm2 tab; leftBehind decides what
// moving it would leave behind.
func moveAPI(t *testing.T, leftBehind func(string, []string) ([]string, error)) {
	t.Helper()
	runs := append(boardRuns(), hostedFixtureRun())
	runs[1].TTY, runs[1].Terminal, runs[1].Args, runs[1].ArgsRead = "/dev/ttys002", model.TerminalITerm2, []string{"--model", "opus"}, true
	runs[1].Conversation.SessionID = "00000000-0000-4000-8000-000000000002"
	n := apitest.NewNode(node.Snapshot{Runs: runs, Health: healthy})
	n.SetLeftBehind(leftBehind)
	s := apitest.Start(t, n, apitest.Options{Start: cliNow.Add(-time.Hour), Now: func() time.Time { return cliNow }, Hosts: true,
		API: func(o *api.Options) {
			o.LoginEnv = func(context.Context) ([]string, error) { return []string{"HOME=/Users/test"}, nil }
		}})
	t.Setenv("ATTN_HOME", s.Home)
}

// attn agent move says first what the move leaves behind, then where it is
// and what becomes of the tab; --cancel calls it off; --json prints the
// operation. Daemon refusals and conflicting flags are errors.
func TestAgentMove(t *testing.T) {
	moveAPI(t, func(string, []string) ([]string, error) { return []string{"AWS_PROFILE", "VIRTUAL_ENV"}, nil })
	id, hosted := state.AgentID("local", "pid:2:2"), state.AgentID("local", "pid:5:5")
	c := &testCLI{t: t}

	if code := c.run("agent", "move", id); code != 0 {
		t.Fatalf("move: exit %d: %s", code, c.stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], id+"  move into attn: about to begin  design attn  (o-") ||
		lines[1] != "its tab gets its shell back as its Claude ends; to open it there then: attn attach "+id+
			", not the resume command Claude prints there" ||
		lines[2] != "left behind: AWS_PROFILE, VIRTUAL_ENV (your login shell's environment lacks or sets them otherwise)" {
		t.Errorf("printed\n%s", c.stdout.String())
	}
	if code := c.run("agent", "show", id); code != 0 || labeled(c.stdout.String(), "move") != "into attn: about to begin" {
		t.Errorf("show: exit %d:\n%s", code, c.stdout.String())
	}
	if code := c.run("agent", "move", id); code != exitFailure || c.stderr.String() != "attn: move "+id+": attn is moving it already\n" {
		t.Errorf("a second move: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "move", id, "--cancel"); code != 0 || !strings.HasPrefix(c.stdout.String(), id+"  move called off  (o-") {
		t.Errorf("--cancel: exit %d, %q, %q", code, c.stdout.String(), c.stderr.String())
	}
	if code := c.run("agent", "move", id, "--cancel"); code != exitFailure || !strings.Contains(c.stderr.String(), "attn has no move of it open") {
		t.Errorf("--cancel again: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "move", hosted); code != exitFailure || !strings.Contains(c.stderr.String(), "attn hosts it already") {
		t.Errorf("one attn hosts: exit %d, %q", code, c.stderr.String())
	}
	if code := c.run("agent", "move", id, "--json"); code != 0 {
		t.Fatalf("move --json: exit %d: %s", code, c.stderr.String())
	}
	var op model.Operation
	if err := json.Unmarshal(c.stdout.Bytes(), &op); err != nil || op.Kind != model.OperationMove || op.Agent != id || op.To == nil {
		t.Errorf("move --json: %v %+v", err, op)
	}
	for _, args := range [][]string{
		{"agent", "move", id, "--no-save"},
		{"agent", "move", "r-0123456789ab"},
	} {
		if code := c.run(args...); code != exitUsage {
			t.Errorf("%q: exit %d, %q", args, code, c.stderr.String())
		}
	}
}

// When the daemon can't read the environment your Claude began with, attn
// agent move says what it leaves behind is unknown, not nothing.
func TestAgentMoveLeavesUnknown(t *testing.T) {
	moveAPI(t, func(string, []string) ([]string, error) { return nil, node.ErrNoEnv })
	id := state.AgentID("local", "pid:2:2")
	c := &testCLI{t: t}
	if code := c.run("agent", "move", id); code != 0 {
		t.Fatalf("move: exit %d: %s", code, c.stderr.String())
	}
	lines := strings.Split(strings.TrimSuffix(c.stdout.String(), "\n"), "\n")
	if len(lines) != 3 || lines[2] != "left behind: unknown (attn can't read the environment its Claude began with; it resumes in your login shell's)" {
		t.Errorf("printed\n%s", c.stdout.String())
	}
}

// Where the harness leaves its terminal's modes on as a move ends it, attn agent
// move has you reset that terminal, whose attach it doesn't open itself.
func TestAgentMoveHasYouReset(t *testing.T) {
	var out strings.Builder
	op := model.Operation{ID: "o-1", Agent: "a-000000000001"}
	printMove(&out, op, model.Agent{ID: op.Agent, Title: "fix the build", Harness: model.HarnessCodex}, model.MovePreview{})
	want := "a-000000000001  move into attn  fix the build  (o-1)\n" +
		"its tab gets its shell back as its Codex ends; to open it there then: attn attach a-000000000001\n" +
		"Codex leaves that terminal's modes on as it ends so: run reset there first\n"
	if out.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", out.String(), want)
	}
}

// A move that ends nothing says so, and what starting OpenCode does to its server.
func TestAgentMoveBeside(t *testing.T) {
	var out strings.Builder
	op := model.Operation{ID: "o-1", Agent: "a-000000000001"}
	printMove(&out, op, model.Agent{ID: op.Agent, Title: "fix the build", Harness: model.HarnessOpenCode},
		model.MovePreview{Variables: []string{"AWS_PROFILE"}, Replaces: &model.ServerReplaced{From: "2.5.1", To: "2.6.7"}})
	want := "a-000000000001  move into attn  fix the build  (o-1)\n" +
		"nothing ends: its tab goes on showing it; to open the one in attn's tmux: attn attach a-000000000001\n" +
		"it restarts OpenCode's server for every session too: turns there pick up again\n" +
		"left behind: AWS_PROFILE (your login shell's environment lacks or sets them otherwise)\n"
	if out.String() != want {
		t.Errorf("printed\n%s\nwant\n%s", out.String(), want)
	}
}
