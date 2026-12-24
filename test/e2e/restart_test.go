//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
	"github.com/samsar/attn/internal/state"
)

// TestRestart restarts a hosted agent onto the installed Claude, with the
// fake Claude standing for each version by its file name (claude a link
// to versions/<version>, as Claude's native installer does), attn's hooks
// installed and real tmux:
//   - a new version lands: the board says one agent runs an older Claude,
//     and which;
//   - shown in a terminal, restarted at its prompt without saving: attn
//     hangs up the old Claude, the new one resumes in the same run, and the
//     terminal stays on it; same agent, active, never archived, its events
//     saying why its process ended;
//   - saving first: it waits while a terminal shows it, then types the save
//     prompt (only that, never /exit) and restarts after the turn; tmux
//     before 3.7 can't type it, so the restart fails and one without
//     saving follows;
//   - restart all;
//   - an old Claude lingering past attn's 25 s wait (its SessionEnd budget
//     a second, as your login shell may set it): the card says it hasn't
//     exited, then that the restart failed and why, and resume brings it
//     back;
//   - while it works: the restart waits for the turn, and is called off;
//   - each old Claude ran attn's SessionEnd hook as it was hung up.
func TestRestart(t *testing.T) {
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
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	claudeDir, hostedDir, configDir, work := t.TempDir(), t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "e2e project")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	// install installs version; landed waits for the daemon's poll to see it,
	// as a board's next poll does.
	install := func(version string) {
		t.Helper()
		installVersion(t, self, claudeDir, version)
	}
	install("2.1.300")
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "PATH=") || strings.HasPrefix(kv, "SHELL=")
	}),
		"SHELL="+budgetShell(t, time.Second),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		// The fake's hooks find this attn first, as a session's find yours.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		sessionEndEnv+"=1",
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	out, code := attn(t, bin, env, "new", work)
	id, run := startedAgent(t, out, code)
	a := awaitRestart(t, bin, env, id, "its Claude on 2.1.300", func(a model.Agent) bool { return a.Version == "2.1.300" })
	writeTranscript(t, configDir, session{cwd: work, sessionID: a.SessionID}, "e2e restart")

	landed := func(version string) {
		t.Helper()
		install(version)
		waitUntil(t, "the board to say one agent runs an older Claude than "+version, func() bool {
			b := boardOf(t, bin, env)
			return b.Installed == version && b.Behind == 1
		})
	}

	landed("2.1.301")

	// Shown in a terminal and restarted without saving: the terminal stays on
	// the run, showing the new Claude.
	tm := attachIn(t, bin, env, id)
	tm.waitFor(t, "its screen", func(s string) bool { return strings.Contains(s, hostedMark) })
	out, code = attn(t, bin, env, "agent", "restart", id, "--no-save")
	if code != 0 || !strings.Contains(out, id+"  restart on Claude 2.1.301, without saving") {
		t.Fatalf("attn agent restart --no-save: exit %d\n%s", code, out)
	}
	a = awaitRestart(t, bin, env, id, "it on 2.1.301", func(a model.Agent) bool { return a.Version == "2.1.301" && a.Restart == nil })
	if a.RunID != run || a.Intent != model.IntentActive || a.Detail != "restarted on Claude 2.1.301" {
		t.Errorf("restarted: run %q (want %s), intent %s, detail %q", a.RunID, run, a.Intent, a.Detail)
	}
	tm.waitFor(t, "the new Claude on the terminal", func(s string) bool { return strings.Contains(s, `"--resume" "`+a.SessionID+`"`) })
	if tm.wrote("[exited]") || tm.wrote("[detached") {
		t.Error("the terminal showing it let go of it as it restarted")
	}
	if starts := startsOf(t, work); len(starts) != 2 || !slices.Equal(starts[1][:2], []string{"--resume", a.SessionID}) {
		t.Errorf("the fake was started %q; want attn new's, then a resume of its conversation", starts)
	}
	events := eventsOf(t, bin, env, id)
	for _, want := range []string{"its process ended: attn ended it to restart it", "attn restarted it on Claude 2.1.301: its conversation resumed in the same run"} {
		if !slices.Contains(events, want) {
			t.Errorf("its events lack %q: %q", want, events)
		}
	}
	if archived := archivedOf(t, bin, env); slices.Contains(archived, id) {
		t.Error("restarting it archived it")
	}

	// Saving first, it waits while a terminal shows it, then, detached, saves
	// and restarts. A tmux before 3.7 can't type the save prompt
	// (TestReplies), so there the restart fails, its Claude untouched, and it
	// restarts without saving.
	landed("2.1.302")
	out, code = attn(t, bin, env, "agent", "restart", id)
	if code != 0 || !strings.Contains(out, "restart on Claude 2.1.302, saving first: waits for no terminal to show it") {
		t.Fatalf("attn agent restart while attached: exit %d\n%s", code, out)
	}
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Errorf("detaching: %v", err)
	}
	saving := installed.SaysPaste()
	if !saving {
		a = awaitRestart(t, bin, env, id, "the restart saving first to end", func(a model.Agent) bool { return a.Restart == nil })
		failed := slices.ContainsFunc(eventsOf(t, bin, env, id), func(e string) bool {
			return strings.HasPrefix(e, "attn didn't restart it: attn couldn't type the save prompt (") && strings.Contains(e, "replies need tmux 3.7 or later")
		})
		if !failed || a.Version != "2.1.301" || a.RunID != run || len(promptsOf(t, work)) != 0 {
			t.Errorf("saving first on tmux %s: failed as it typed %v, version %q, run %q, typed %q; want it failed, typing nothing, Claude as it was",
				installed.Version, failed, a.Version, a.RunID, promptsOf(t, work))
		}
		if out, code = attn(t, bin, env, "agent", "restart", id, "--no-save"); code != 0 {
			t.Fatalf("attn agent restart --no-save: exit %d\n%s", code, out)
		}
	}
	awaitRestart(t, bin, env, id, "it on 2.1.302", func(a model.Agent) bool { return a.Version == "2.1.302" && a.Restart == nil })
	if saving {
		if got := promptsOf(t, work); !slices.Equal(got, []string{state.SavePrompt("Claude Code", "Claude")}) {
			t.Errorf("the fake took %q; want the save prompt alone", got)
		}
		for _, want := range []string{"attn asked it to save what it would keep before the restart, and waits for Claude to take that", "Claude took the save prompt"} {
			if !slices.Contains(eventsOf(t, bin, env, id), want) {
				t.Errorf("its events lack %q", want)
			}
		}
	}

	// Restart all.
	landed("2.1.303")
	out, code = attn(t, bin, env, "agent", "restart", "all", "--no-save")
	if code != 0 || !strings.Contains(out, id+"  ") {
		t.Fatalf("attn agent restart all: exit %d\n%s", code, out)
	}
	awaitRestart(t, bin, env, id, "it on 2.1.303", func(a model.Agent) bool { return a.Version == "2.1.303" && a.Restart == nil })

	// Its old Claude lingers past attn's wait: the restart fails once it has
	// ended, and resume brings it back.
	landed("2.1.304")
	linger := filepath.Join(work, lingerName)
	if err := os.WriteFile(linger, []byte("32s"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(linger) }) // where the test fails before that, killTmux needn't wait 32 s
	if out, code = attn(t, bin, env, "agent", "restart", id, "--no-save"); code != 0 {
		t.Fatalf("attn agent restart, lingering: exit %d\n%s", code, out)
	}
	awaitRestart(t, bin, env, id, "its card to say its old Claude hasn't exited", func(a model.Agent) bool {
		return strings.HasPrefix(a.Detail, "the Claude attn hung up to restart it hasn't exited (pid ")
	})
	a = awaitRestart(t, bin, env, id, "the restart to fail", func(a model.Agent) bool { return a.Restart == nil && a.Activity == model.ActivityEnded })
	if want := "couldn't resume: the Claude attn hung up took longer to exit than attn waits for it"; a.State != model.StateNeedsYou ||
		a.Intent != model.IntentActive || !strings.HasPrefix(a.Detail, want) {
		t.Errorf("after: %s (%s), %q; want it needing you: %q", a.State, a.Intent, a.Detail, want)
	}
	if err := os.Remove(linger); err != nil {
		t.Fatal(err)
	}
	if out, code = attn(t, bin, env, "agent", "resume", id); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	awaitRestart(t, bin, env, id, "it back on 2.1.304", func(a model.Agent) bool { return a.Version == "2.1.304" && a.Activity == model.ActivityNeedsYou })
	if ends := endsOf(t, work); !slices.Equal(ends, []string{"other", "other", "other", "other"}) {
		t.Errorf("the old Claudes ended with %q; want each hung up, its SessionEnd hook run", ends)
	}

	// While it works, the restart waits and is called off.
	landed("2.1.305")
	if err := os.WriteFile(filepath.Join(work, busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitRestart(t, bin, env, id, "it at work", func(a model.Agent) bool { return a.Activity == model.ActivityRunning })
	out, code = attn(t, bin, env, "agent", "restart", id)
	if code != 0 || !strings.Contains(out, "restart on Claude 2.1.305, saving first: waits for its turn to end") {
		t.Fatalf("attn agent restart as it works: exit %d\n%s", code, out)
	}
	if out, code = attn(t, bin, env, "agent", "restart", id, "--cancel"); code != 0 || !strings.Contains(out, id+"  restart called off") {
		t.Errorf("--cancel: exit %d\n%s", code, out)
	}
	if err := os.Remove(filepath.Join(work, busyName)); err != nil {
		t.Fatal(err)
	}
	if a := awaitRestart(t, bin, env, id, "it back at its prompt", func(a model.Agent) bool { return a.Activity == model.ActivityNeedsYou }); a.Version != "2.1.304" || a.Restart != nil {
		t.Errorf("called off: version %q, restart %+v; want it as it was", a.Version, a.Restart)
	}
	if got := promptsOf(t, work); slices.Contains(got, "/exit") {
		t.Errorf("attn typed /exit: %q", got)
	}

	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	checkLog(t, h, []string{"save to your memory", work, a.SessionID})
	if logs, err := os.ReadFile(h.DaemonLog()); err != nil || !strings.Contains(string(logs), `"cause":"not_exited"`) {
		t.Errorf("the log says no restart failed as its old Claude outlived its run: %v", err)
	}
}

// budgetShell writes a stand-in login shell, like TestMain's, that gives
// Claude's SessionEnd hooks budget, as your profile may, and returns its
// path.
func budgetShell(t *testing.T, budget time.Duration) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loginsh")
	script := fmt.Sprintf("#!/bin/sh\nexport CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS=%d\nexec /bin/sh -c \"$4\"\n", budget.Milliseconds())
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// endsOf is each fake session's SessionEnd reason in dir, in order.
func endsOf(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, endsName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		var reason string
		if err := json.Unmarshal([]byte(line), &reason); err != nil {
			t.Fatal(err)
		}
		out = append(out, reason)
	}
	return out
}

// installVersion installs the fake Claude as version the way Claude's
// native installer does: its own file in dir's versions, with dir's claude
// link swapped atomically.
func installVersion(t *testing.T, self, dir, version string) {
	t.Helper()
	file := filepath.Join(dir, "versions", version)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(self, file); err != nil {
		copyFile(t, self, file)
	} else if err := runsOurs(file); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(dir, ".claude-next")
	if err := os.Symlink(file, next); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, filepath.Join(dir, "claude")); err != nil {
		t.Fatal(err)
	}
}

// copyFile copies from to to, as an executable of the tests' (runsOurs).
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, cerr := io.Copy(dst, src)
	if err := errors.Join(cerr, dst.Close(), runsOurs(to)); err != nil {
		t.Fatal(err)
	}
}

// awaitRestart waits up to 45 s for agent id to satisfy done, time for a
// restart's save, the old Claude's shutdown and the new one's start.
func awaitRestart(t *testing.T, bin string, env []string, id, what string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	var a model.Agent
	deadline := time.Now().Add(45 * time.Second)
	for {
		out, code := attn(t, bin, env, "agent", "show", id, "--json")
		var d model.AgentDetail
		if code == 0 && json.Unmarshal([]byte(out), &d) == nil {
			if a = d.Agent; done(a) {
				return a
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 45s for %s: %+v", what, a)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func boardOf(t *testing.T, bin string, env []string) model.Board {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--json")
	var b model.Board
	if err := json.Unmarshal([]byte(out), &b); code != 0 || err != nil {
		t.Fatalf("attn agents --json: exit %d, %v", code, err)
	}
	return b
}

// eventsOf is agent id's event words, newest first.
func eventsOf(t *testing.T, bin string, env []string, id string) []string {
	t.Helper()
	out, code := attn(t, bin, env, "agent", "events", id, "--json")
	var events model.AgentEvents
	if err := json.Unmarshal([]byte(out), &events); code != 0 || err != nil {
		t.Fatalf("attn agent events: exit %d, %v", code, err)
	}
	words := make([]string, 0, len(events.Events))
	for _, e := range events.Events {
		words = append(words, e.Summary)
	}
	return words
}

// archivedOf is the ids of the archived agents.
func archivedOf(t *testing.T, bin string, env []string) []string {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--archived", "--json")
	var list model.Archived
	if err := json.Unmarshal([]byte(out), &list); code != 0 || err != nil {
		t.Fatalf("attn agents --archived --json: exit %d, %v", code, err)
	}
	ids := make([]string, 0, len(list.Agents))
	for _, a := range list.Agents {
		ids = append(ids, a.ID)
	}
	return ids
}
