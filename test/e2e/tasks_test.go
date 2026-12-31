//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// What TestTasks has you ask and the chief write, which no log line may hold.
const (
	plantedAsk   = "do seven things, plantedaskzebra"
	plantedBrief = "plantedbriefzebra"
)

// TestTasks has the chief give work end to end, through attn mcp --as chief
// over stdio, with the fake Claude in attn's tmux: each start_task gives one
// agent, on the board with the chief's title, goal and done-when, which was
// given its first message, your words in it; past the 5 at work a task waits
// for a place, and one waits for another to be done, and each starts by itself;
// and a daemon killed as a task's agent starts leaves the next one with that
// agent, never two, nor none.
func TestTasks(t *testing.T) {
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
	env, bin, configDir := memoryEnv(t, self, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	desk := awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID }).Desk
	writePrompt(t, configDir, session{cwd: h.Chief(), sessionID: desk.SessionID}, plantedAsk)

	projects := t.TempDir()
	folder := func(name string) string {
		dir := filepath.Join(projects, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	tool := chiefTools(t, bin, env)
	give := func(name, after string) string {
		t.Helper()
		args := map[string]any{"title": "Task " + name, "folder": folder(name), "brief": plantedBrief + " " + name, "done_when": name + " is done", "goal": "to have " + name}
		if after != "" {
			args["after"] = after
		}
		out, isErr := tool("start_task", args)
		if isErr {
			t.Fatalf("start_task %s: %s", name, out)
		}
		return out
	}
	taskOf := func(name string) model.Task {
		t.Helper()
		all, err := c.Tasks(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all.Requests {
			for _, task := range r.Tasks {
				if task.Title == "Task "+name {
					return task
				}
			}
		}
		t.Fatalf("no task %s in %+v", name, all)
		return model.Task{}
	}
	// started checks that name's task has its agent, given one first message by
	// one Claude, and returns the agent's id.
	started := func(name string) string {
		t.Helper()
		task := taskOf(name)
		if task.Phase != model.TaskStarted || task.Agent == nil {
			t.Fatalf("task %s: %+v", name, task)
		}
		a := hostedAgent(t, bin, env, task.Agent.ID)
		if a.Title != "Task "+name || a.TitleSource != model.TitleFromChief || a.Goal != "to have "+name || a.DoneWhen != name+" is done" || a.Task != task.ID {
			t.Errorf("task %s's agent: %+v", name, a)
		}
		starts := startsOf(t, folder(name))
		if len(starts) != 1 || len(starts[0]) != 8 || starts[0][0] != "--session-id" || starts[0][6] != "--" {
			t.Fatalf("task %s's Claude was started %q", name, starts)
		}
		first := promptsOf(t, folder(name))
		if len(first) != 1 || first[0] != starts[0][7] {
			t.Fatalf("task %s's Claude was told %q", name, first)
		}
		for _, want := range []string{"the person's chief of staff", "> " + plantedAsk + "\n", "**Brief:** " + plantedBrief + " " + name, "**Done when:** " + name + " is done"} {
			if !strings.Contains(first[0], want) {
				t.Errorf("task %s's first message has no %q:\n%s", name, want, first[0])
			}
		}
		return a.ID
	}

	// Three asked for, three agents; and two more, which make 5 at work.
	ids := map[string]string{}
	for _, name := range []string{"one", "two", "three", "four", "five"} {
		if out := give(name, ""); !strings.HasPrefix(out, "Started, as t-") {
			t.Fatalf("start_task %s: %s", name, out)
		}
		ids[name] = started(name)
	}
	if n := countAgents(t, bin, env); n != 5 {
		t.Errorf("%d agents on the board, want 5", n)
	}
	all, err := c.Tasks(t.Context())
	if err != nil || len(all.Requests) != 1 || all.Requests[0].Text != plantedAsk || len(all.Requests[0].Tasks) != 5 {
		t.Errorf("the tasks: %+v, %v", all, err)
	}

	// A sixth waits for a place, and a seventh for the first to be done.
	if out := give("six", ""); !strings.Contains(out, "it waits: a place: 5 of 5 agents are at work") {
		t.Errorf("start_task six: %s", out)
	}
	if out := give("seven", taskOf("one").ID); !strings.Contains(out, "it waits: after Task one") {
		t.Errorf("start_task seven: %s", out)
	}
	end := func(name string) {
		t.Helper()
		if out, code := attn(t, bin, env, "agent", "done", ids[name]); code != 0 {
			t.Fatalf("attn agent done %s: exit %d\n%s", name, code, out)
		}
	}
	end("one")
	waitUntil(t, "the sixth to start once the first was done", func() bool { return taskOf("six").Phase == model.TaskStarted })
	ids["six"] = started("six")
	if one, seven := taskOf("one"), taskOf("seven"); one.Ended != model.TaskDone || seven.Phase != model.TaskQueued || !strings.HasPrefix(seven.Waits, "a place") {
		t.Errorf("the first and the seventh, 5 at work: %+v\n%+v", one, seven)
	}
	end("two")
	waitUntil(t, "the seventh to start once there was a place", func() bool { return taskOf("seven").Phase == model.TaskStarted })
	ids["seven"] = started("seven")

	// The daemon is killed once an eighth's Claude runs, before attn saw it.
	end("three")
	eight := model.StartTask{Title: "Task eight", Folder: folder("eight"), Brief: plantedBrief + " eight", DoneWhen: "eight is done", Goal: "to have eight"}
	unlisted := filepath.Join(eight.Folder, unlistedName)
	if err := os.WriteFile(unlisted, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const key = "e2e-eight"
	asked, cancel := context.WithCancel(t.Context())
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		_, _ = c.Acting("chief").StartTask(asked, eight, key) // the daemon is killed under it
	}()
	waitUntil(t, "the eighth's Claude to run", func() bool {
		_, err := os.Stat(filepath.Join(eight.Folder, startsName))
		return err == nil
	})
	if err := syscall.Kill(daemonPID(t, h), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cancel()
	<-answered
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the next daemon: exit %d\n%s", code, out)
	}
	watching(t, c)
	if task := taskOf("eight"); task.Phase != model.TaskStarting {
		t.Errorf("the eighth, its Claude not listed: %+v", task)
	}
	if err := os.Remove(unlisted); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the next daemon to find the eighth's agent", func() bool { return taskOf("eight").Phase == model.TaskStarted })
	id := started("eight")
	again, err := c.Acting("chief").StartTask(t.Context(), eight, key)
	if err != nil || again.ID != taskOf("eight").ID || again.Agent == nil || again.Agent.ID != id {
		t.Errorf("the eighth given again under its key: %+v, %v", again, err)
	}
	time.Sleep(3 * time.Second) // a few polls, any of which could start another
	agents := agentsOf(t, bin, env)
	if n := len(slices.DeleteFunc(slices.Clone(agents), func(a model.Agent) bool { return a.Task != again.ID })); n != 1 {
		t.Errorf("%d agents have the eighth task, want 1", n)
	}
	for _, name := range []string{"four", "five", "six", "seven", "eight"} {
		started(name)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{plantedAsk, plantedBrief, "Task eight", "to have eight"})
}

// writePrompt has s's transcript hold prompt, typed just now, as its first
// record.
func writePrompt(t *testing.T, configDir string, s session, prompt string) {
	t.Helper()
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	line, err := json.Marshal(map[string]any{
		"type": "user", "uuid": "00000000-0000-4000-8000-0000000000e1", "sessionId": s.sessionID, "timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"message": map[string]string{"role": "user", "content": prompt},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, s.sessionID+".jsonl"), append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}
