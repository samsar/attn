//go:build e2e

package e2e

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestRecovery puts hosted agents through what a reboot does: the daemon
// stops and attn's tmux dies with every agent. The next daemon, once its
// polls work, resumes each active agent (claude --resume in its folder
// with its arguments minus the prompt, a new run, the same agent), but
// not the archived one, which u resumes. Then tmux is killed under a
// running daemon, including while a late-listing Claude's resume waits and
// tmux briefly doesn't answer: nothing fails or resumes twice, and done
// stops a waiting run. Finally the Claudes exit on a server set to end
// with its last run, as older attns set it, and attn ends the server. The
// log names no folder, conversation or prompt.
func TestRecovery(t *testing.T) {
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
	bin := buildAttn(t)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	configDir, hostedDir, projects := t.TempDir(), t.TempDir(), t.TempDir()
	agentsFile := writeAgents(t, nil)
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		hostedEnv+"="+hostedDir,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)

	// Three agents: one started with arguments including a prompt, one
	// without, and one you mark done, leaving its Claude running. Claude
	// keeps each transcript, which a resume needs.
	const prompt = "fix the flaky parser test"
	names := []string{"alpha", "beta", "gamma"}
	dirs, ids, sessions := map[string]string{}, map[string]string{}, map[string]string{}
	for _, name := range names {
		dirs[name] = filepath.Join(projects, name)
		if err := os.Mkdir(dirs[name], 0o700); err != nil {
			t.Fatal(err)
		}
		args := []string{"new", dirs[name]}
		if name == "alpha" {
			args = append(args, "--", "--model", "opus", prompt)
		}
		out, code := attn(t, bin, env, args...)
		ids[name], _ = startedAgent(t, out, code)
		a := hostedAgent(t, bin, env, ids[name])
		sessions[name] = a.SessionID
		writeTranscript(t, configDir, session{cwd: dirs[name], sessionID: a.SessionID}, "e2e "+name)
	}
	if out, code := attn(t, bin, env, "agent", "done", ids["gamma"], "--keep-running"); code != 0 {
		t.Fatalf("attn agent done --keep-running: exit %d\n%s", code, out)
	}
	pids := livePIDs(t, bin, env, ids)

	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	killTmux(t, h, srv, installed)
	waitUntil(t, "the agents to end with the server", func() bool { return !slices.ContainsFunc(pids, alive) })

	// The next daemon can't list the agents at first (claude agents --json
	// fails, as it may while the Mac starts), so it judges none lost. Once it
	// can, it resumes the two active agents in new runs with their
	// conversations.
	if err := os.WriteFile(agentsFile, []byte("not yet\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		// 3: the view can't be trusted.
		if _, code := attn(t, bin, env, "agents", "--json"); code != 3 {
			t.Fatalf("attn agents --json while claude agents fails: exit %d, want 3", code)
		}
	}
	writeAgentsTo(t, agentsFile, nil)
	waitUntil(t, "the poll to work again", func() bool {
		_, code := attn(t, bin, env, "agents", "--json")
		return code == 0
	})
	runs := map[string]string{}
	for _, name := range names {
		runs[name] = ""
	}
	waitBack(t, bin, env, ids, runs, "alpha", "beta")
	alpha := hostedAgent(t, bin, env, ids["alpha"])
	if alpha.Cwd != dirs["alpha"] || alpha.SessionID != sessions["alpha"] || alpha.Detail != "resumed after a restart" || alpha.Intent != model.IntentActive {
		t.Errorf("alpha, resumed: in its folder %v, its conversation %v, detail %q, intent %s",
			alpha.Cwd == dirs["alpha"], alpha.SessionID == sessions["alpha"], alpha.Detail, alpha.Intent)
	}
	wantStarts := map[string][][]string{
		"alpha": {{"--model", "opus", prompt}, {"--resume", sessions["alpha"], "--model", "opus"}},
		"beta":  {nil, {"--resume", sessions["beta"]}},
		"gamma": {nil},
	}
	for _, name := range names {
		if got := startsOf(t, dirs[name]); !slices.EqualFunc(got, wantStarts[name], slices.Equal) {
			t.Errorf("%s was started with %q, want %q", name, got, wantStarts[name])
		}
	}
	if slices.ContainsFunc(agentsOf(t, bin, env), func(a model.Agent) bool { return a.ID == ids["gamma"] }) {
		t.Error("gamma, which you archived, is back on the board")
	}
	// The resume is recorded as the call returns, which may be just after the
	// poll shows the agent back.
	waitUntil(t, "alpha's events to say it was resumed", func() bool {
		out, _ := attn(t, bin, env, "agent", "events", ids["alpha"])
		return strings.Contains(out, "attn's tmux had stopped: attn resumed its conversation there")
	})

	if out, code := attn(t, bin, env, "agent", "resume", ids["gamma"]); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	waitBack(t, bin, env, ids, runs, "gamma")
	wantStarts["gamma"] = append(wantStarts["gamma"], []string{"--resume", sessions["gamma"]})
	if got := startsOf(t, dirs["gamma"]); !slices.EqualFunc(got, wantStarts["gamma"], slices.Equal) {
		t.Errorf("gamma was started with %q, want %q", got, wantStarts["gamma"])
	}

	// With attn's tmux killed under a running daemon, each comes back again,
	// including alpha, whose late-listing Claude keeps its resume waiting.
	late := filepath.Join(dirs["alpha"], unlistedName)
	if err := os.WriteFile(late, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pids = livePIDs(t, bin, env, ids)
	alphaStarts := len(startsOf(t, dirs["alpha"]))
	killTmux(t, h, srv, installed)
	waitUntil(t, "the agents to end with the server", func() bool { return !slices.ContainsFunc(pids, alive) })

	// While alpha's start waits, no server answers on attn's socket for a
	// moment though it runs on. That says nothing of alpha's run: its start
	// keeps waiting, never mistaking its Claude for one that exited, which u
	// would then start a second time.
	waitUntil(t, "alpha, beta and gamma to start again", func() bool {
		agents := agentsOf(t, bin, env) // a view's poll sees the agents end
		return len(startsOf(t, dirs["alpha"])) > alphaStarts && areBack(agents, ids, runs, "beta", "gamma")
	})
	if wave, ok := resumesWent(t, h); ok {
		t.Fatalf("alpha's start stopped waiting too soon to test: %s", wave)
	}
	unanswered(t, h, srv, installed, func() { time.Sleep(1500 * time.Millisecond) })
	waitUntil(t, "alpha's resume to wait for its Claude to list it", func() bool {
		_, ok := resumesWent(t, h)
		return ok
	})
	if wave, _ := resumesWent(t, h); !strings.Contains(wave, `"started":2,"starting":1,"failed":0`) {
		t.Errorf("the resumes went %s; want beta and gamma started, alpha waiting, none failed", wave)
	}
	if a := hostedAgent(t, bin, env, ids["alpha"]); a.State != model.StateNeedsYou || a.Activity != model.ActivityEnded || a.Detail != "resuming it in attn's tmux" {
		t.Errorf("alpha, waiting for its Claude: %s, %s, %q; want it on the board, needing you, resuming", a.State, a.Activity, a.Detail)
	}
	if out, code := attn(t, bin, env, "agent", "resume", ids["alpha"]); code != 1 || !strings.Contains(out, "attn is resuming it already") {
		t.Errorf("attn agent resume as alpha waits: exit %d, %q; want it refused, attn resuming it already", code, out)
	}
	alphaStarts++
	if got := len(startsOf(t, dirs["alpha"])); got != alphaStarts {
		t.Errorf("alpha started %d times in this wave, want once", got-alphaStarts+1)
	}

	// While alpha's resume waits, the server runs on but doesn't answer, as
	// one too busy to accept: listing finds no server, and attn neither
	// resumes anything twice nor starts its own server until it answers.
	unanswered(t, h, srv, installed, func() {
		for range 2 {
			// Wait past the 2 s a poll stays fresh, so each command polls anew and
			// has the runs judged.
			time.Sleep(2100 * time.Millisecond)
			agentsOf(t, bin, env)
		}
		if got := len(startsOf(t, dirs["alpha"])); got != alphaStarts {
			t.Errorf("alpha started %d more times while its server didn't answer, want none", got-alphaStarts)
		}
		if _, err := os.Lstat(srv.Socket()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a server answers on attn's socket while its own runs: %v", err)
		}
	})

	// The daemon restarts while alpha's resume waits and no server answers.
	// The new daemon must not start alpha's run again (which would put a
	// second Claude on a server of its own); it waits for its Claude, as the
	// last did.
	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	unanswered(t, h, srv, installed, func() {
		waitUntil(t, "the next daemon to take up alpha's resume", func() bool {
			agentsOf(t, bin, env)
			return logged(t, h, `"msg":"waiting for Claude to list the run of a resume a daemon left"`)
		})
		// Wait past the 2 s a poll stays fresh, so the runs are judged again.
		time.Sleep(2100 * time.Millisecond)
		agentsOf(t, bin, env)
		if got := len(startsOf(t, dirs["alpha"])); got != alphaStarts {
			t.Errorf("alpha started %d more times as the daemon restarted, want none", got-alphaStarts)
		}
		if _, err := os.Lstat(srv.Socket()); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a server answers on attn's socket while its own runs: %v", err)
		}
		if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
			t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
		}
	})

	// Done on alpha while its resume waits ends the resume: attn stops its
	// run, and alpha stays done, its Claude never listing. u brings it back.
	hosting, err := srv.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "agent", "done", ids["alpha"]); code != 0 {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "alpha's run to be stopped", func() bool {
		l, err := srv.List(t.Context())
		return err == nil && len(l.Sessions) == len(hosting.Sessions)-1
	})
	if err := os.Remove(late); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the agents to show without alpha", func() bool {
		agents := agentsOf(t, bin, env)
		return len(agents) == 2 && !slices.ContainsFunc(agents, func(a model.Agent) bool { return a.ID == ids["alpha"] })
	})
	if got := len(startsOf(t, dirs["alpha"])); got != alphaStarts {
		t.Errorf("alpha started %d more times once you marked it done, want none", got-alphaStarts)
	}
	if out, code := attn(t, bin, env, "agent", "resume", ids["alpha"]); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	wantStarts["alpha"] = append(wantStarts["alpha"], []string{"--resume", sessions["alpha"], "--model", "opus"})
	waitBack(t, bin, env, ids, runs, names...)

	// An older attn's server ends with its last run (exit-empty on), and tmux
	// reads attn's configuration only at server start. attn turns that off
	// when a view's poll lists the server, so the Claudes exiting below end
	// their agents instead of the server.
	serverOption(t, installed, srv, "set-option", "-s", "exit-empty", "on")
	waitUntil(t, "attn to have its server outlive its last run", func() bool {
		agentsOf(t, bin, env)
		return serverOption(t, installed, srv, "show-options", "-sv", "exit-empty") == "off"
	})

	// Their Claudes exit: they end, none resumed, and attn ends its idle
	// server.
	for _, pid := range livePIDs(t, bin, env, ids) {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the agents to leave the board", func() bool { return countAgents(t, bin, env) == 0 })
	waitUntil(t, "attn to end its tmux server", func() bool {
		_, err := srv.List(t.Context())
		return err != nil
	})
	for _, name := range names {
		if got := startsOf(t, dirs[name]); len(got) != len(wantStarts[name])+1 {
			t.Errorf("%s started %d times, want %d: it was resumed after its Claude exited", name, len(got), len(wantStarts[name])+1)
		}
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	secrets := make([]string, 0, 2+2*len(names))
	secrets = append(secrets, prompt, projects)
	for _, name := range names {
		secrets = append(secrets, sessions[name], "e2e "+name)
	}
	checkLog(t, h, secrets)
}

// unanswered runs check while the server runs but its socket is moved
// aside, then puts it back (or at test end, so the server gets killed). A
// server attn started on the socket meanwhile, which fails check, is
// killed first, since restoring the socket would leave it running.
func unanswered(t *testing.T, h home.Home, srv *tmux.Server, installed tmux.Binary, check func()) {
	t.Helper()
	aside := srv.Socket() + ".aside"
	if err := os.Rename(srv.Socket(), aside); err != nil {
		t.Fatal(err)
	}
	back := func() {
		killTmux(t, h, srv, installed)
		if err := os.Rename(aside, srv.Socket()); err != nil {
			t.Fatalf("put attn's tmux socket back: %v", err)
		}
	}
	t.Cleanup(func() {
		// A check that failed fatally left the socket aside.
		if _, err := os.Lstat(aside); err == nil {
			back()
		}
	})
	check()
	back()
}

// serverOption runs a tmux option command on attn's server in the test's
// home and returns its output.
func serverOption(t *testing.T, installed tmux.Binary, srv *tmux.Server, command ...string) string {
	t.Helper()
	out, err := exec.Command(installed.Path, append([]string{"-S", srv.Socket()}, command...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("tmux %q: %v", command, err)
	}
	return strings.TrimSpace(string(out))
}

// livePIDs is the pid of each live, hosted agent among ids.
func livePIDs(t *testing.T, bin string, env []string, ids map[string]string) []int {
	t.Helper()
	var pids []int
	for _, a := range agentsOf(t, bin, env) {
		if slices.Contains(slices.Collect(maps.Values(ids)), a.ID) && a.PID != 0 {
			pids = append(pids, a.PID)
		}
	}
	return pids
}

// waitBack waits for each named agent to be back (areBack) and records its
// run.
func waitBack(t *testing.T, bin string, env []string, ids, runs map[string]string, names ...string) {
	t.Helper()
	waitUntil(t, "the agents to be resumed: "+strings.Join(names, ", "), func() bool {
		return areBack(agentsOf(t, bin, env), ids, runs, names...)
	})
	for _, name := range names {
		runs[name] = hostedAgent(t, bin, env, ids[name]).RunID
	}
}

// areBack reports whether each named agent is live, hosted, and in a run
// other than the one last recorded.
func areBack(agents []model.Agent, ids, runs map[string]string, names ...string) bool {
	for _, name := range names {
		i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.ID == ids[name] })
		if i < 0 || agents[i].Activity == model.ActivityEnded || !agents[i].Hosted() || agents[i].RunID == runs[name] {
			return false
		}
	}
	return true
}

func logged(t *testing.T, h home.Home, msg string) bool {
	t.Helper()
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), msg)
}

// resumesWent is the daemon log's line on a wave of resumes in which one
// still waits for Claude, if there is one.
func resumesWent(t *testing.T, h home.Home) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.Contains(line, `"msg":"how the resumes went"`) && strings.Contains(line, `"starting":1`) {
			return line, true
		}
	}
	return "", false
}

// TestResumeBesideTheBoard runs the board in a fake iTerm2, with a fake
// osascript, against a hosted agent whose Claude exits, moving it to
// Archived. u there resumes it in attn's tmux and opens it in the split
// beside the board (attn attach --beside with the board's terminal and
// the agent's id), and the board returns to the board. Then tmux is
// killed under the running daemon: attn resumes the agent itself and the
// board opens nothing. No script holds the agent's title or folder.
func TestResumeBesideTheBoard(t *testing.T) {
	e := enterSetup(t)
	terminalApp := e.app(t, fakeTerminalName)
	installed, err := e.srv.Find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The daemon resumes agents in its login shell's environment: use the
	// stand-in TestMain wrote, since attn shell's fake would print none.
	env := slices.DeleteFunc(slices.Clone(e.env), func(kv string) bool { return strings.HasPrefix(kv, "SHELL=") })
	env = append(env, "SHELL="+os.Getenv("SHELL"))
	var configDir string
	for _, kv := range env {
		if dir, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			configDir = dir
		}
	}

	// A hosted agent whose conversation Claude keeps; its Claude exits and it
	// leaves the board.
	out, code := attn(t, e.bin, env, "new", e.work)
	id, firstRun := startedAgent(t, out, code)
	ids, runs := map[string]string{"agent": id}, map[string]string{"agent": firstRun}
	conversation := hostedAgent(t, e.bin, env, id).SessionID
	writeTranscript(t, configDir, session{cwd: e.work, sessionID: conversation}, "e2e resumed")
	for _, pid := range livePIDs(t, e.bin, env, ids) {
		if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the agent to leave the board", func() bool { return countAgents(t, e.bin, env) == 0 })

	// u in Archived resumes it, opens the split beside the board by the
	// agent's id, and returns to the board.
	b := startBoardWith(t, exec.Command(terminalApp, e.bin), env)
	boardTTY := ttyOf(t, b.cmd.Process.Pid)
	b.waitFor(t, "a  archived →")
	b.send(t, "a")
	b.waitFor(t, "u  back beside the board ↗")
	b.send(t, "u")
	var calls []osaCall
	waitUntil(t, "u to open the split", func() bool {
		calls = readCalls(t, e.fakes)
		return len(calls) > 0
	})
	splitLine := "/usr/bin/env ATTN_HOME=" + e.home.Path + " " + e.bin + " attach --beside " + boardTTY + " " + id
	if c := calls[0]; len(calls) != 1 || !strings.Contains(c.Source, "split vertically with default profile command commandLine") || !slices.Equal(c.Args, []string{boardTTY, splitLine}) {
		t.Fatalf("u ran %d scripts, the first with %q; want the split's alone, with %q", len(calls), c.Args, []string{boardTTY, splitLine})
	}
	b.waitFor(t, "is back, beside the board")
	b.waitForBoard(t)
	waitBack(t, e.bin, env, ids, runs, "agent")
	if got := startsOf(t, e.work); len(got) != 2 || !slices.Equal(got[1], []string{"--resume", conversation}) {
		t.Errorf("the agent was started with %q, want once by attn new, then --resume its conversation", got)
	}
	split := runIn(t, exec.Command(terminalApp, strings.Fields(splitLine)...), append(slices.Clone(env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the agent's screen in the split", func(s string) bool { return strings.Contains(s, hostedMark) })
	if v := shownIn(t, e.srv, runs["agent"], 1)[0]; v.Beside != boardTTY {
		t.Errorf("the split, as attn attach noted it: %+v, want the board's %s", v, boardTTY)
	}
	b.waitFor(t, "in a split")

	// tmux killed under the running daemon: attn resumes the agent on its own,
	// which nobody asked for, so nothing opens.
	killTmux(t, e.home, e.srv, installed)
	if err := split.exited(t); !split.wrote("server exited") {
		t.Errorf("the split, its server killed: exited %v, without tmux saying its server exited", err)
	}
	waitBack(t, e.bin, env, ids, runs, "agent")
	b.waitFor(t, "resumed after a") // cut at 120 columns
	if calls := readCalls(t, e.fakes); len(calls) != 1 {
		t.Errorf("osascript ran %d times once attn resumed the agent itself, want once, for u", len(calls))
	}
	for _, c := range readCalls(t, e.fakes) {
		if text := c.Source + strings.Join(c.Args, " "); strings.Contains(text, "e2e resumed") || strings.Contains(text, e.work) {
			t.Errorf("a script holds the agent's title or folder: %q", c.Args)
		}
	}
	b.send(t, "\x03")
	b.wait(t)
	stopDaemon(t, e.bin, env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e resumed", "e2e hosted session", e.work, conversation})
}

// TestResumeAfreshBesideTheBoard is TestResumeBesideTheBoard for an agent
// that never got a message: attn agent done ends its Claude at its prompt.
// Claude kept no transcript of a conversation that never began, so u
// starts it afresh under the same id, without --resume, opens it in the
// split, and the board says it started again.
func TestResumeAfreshBesideTheBoard(t *testing.T) {
	e := enterSetup(t)
	terminalApp := e.app(t, fakeTerminalName)
	env := slices.DeleteFunc(slices.Clone(e.env), func(kv string) bool { return strings.HasPrefix(kv, "SHELL=") })
	env = append(env, "SHELL="+os.Getenv("SHELL"))

	out, code := attn(t, e.bin, env, "new", e.work)
	id, firstRun := startedAgent(t, out, code)
	ids, runs := map[string]string{"agent": id}, map[string]string{"agent": firstRun}
	conversation := hostedAgent(t, e.bin, env, id).SessionID
	pids := livePIDs(t, e.bin, env, ids)
	if out, code := attn(t, e.bin, env, "agent", "done", id); code != 0 || !strings.Contains(out, "attn is ending its Claude") {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "its Claude to end", func() bool { return !slices.ContainsFunc(pids, alive) })

	// u in Archived waits until attn has judged the ended Claude gone (a poll,
	// then a moment); until then it says to try again, so press it again.
	b := startBoardWith(t, exec.Command(terminalApp, e.bin), env)
	boardTTY := ttyOf(t, b.cmd.Process.Pid)
	b.waitFor(t, "a  archived →")
	b.send(t, "a")
	b.waitFor(t, "u  back beside the board ↗")
	var calls []osaCall
	pressed := len(b.written())
	b.send(t, "u")
	waitUntil(t, "u to open the split", func() bool {
		if calls = readCalls(t, e.fakes); len(calls) > 0 {
			return true
		}
		if strings.Contains(b.written()[pressed:], "try again in a moment") {
			pressed = len(b.written())
			b.send(t, "u")
		}
		return false
	})
	splitLine := "/usr/bin/env ATTN_HOME=" + e.home.Path + " " + e.bin + " attach --beside " + boardTTY + " " + id
	if c := calls[0]; len(calls) != 1 || !slices.Equal(c.Args, []string{boardTTY, splitLine}) {
		t.Fatalf("u ran %d scripts, the first with %q; want the split's alone, with %q", len(calls), c.Args, []string{boardTTY, splitLine})
	}
	b.waitFor(t, "started again beside the board")
	b.waitForBoard(t)
	waitBack(t, e.bin, env, ids, runs, "agent")
	if got := startsOf(t, e.work); len(got) != 2 || !slices.Equal(got[1], []string{"--session-id", conversation}) {
		t.Errorf("the agent was started with %q, want once by attn new, then --session-id its conversation", got)
	}
	if a := hostedAgent(t, e.bin, env, id); a.SessionID != conversation || a.Intent != model.IntentActive || countAgents(t, e.bin, env) != 1 {
		t.Errorf("started again: its conversation the same %v, %s, %d agents; want it back, the one agent", a.SessionID == conversation, a.Intent, countAgents(t, e.bin, env))
	}
	split := runIn(t, exec.Command(terminalApp, strings.Fields(splitLine)...), append(slices.Clone(env), "ITERM_SESSION_ID=w0t2p1:"+fakeSplitTab))
	split.waitFor(t, "the agent's screen in the split", func(s string) bool { return strings.Contains(s, hostedMark) })
	b.waitFor(t, "in a split")
	out, _ = attn(t, e.bin, env, "agent", "events", id)
	if !strings.Contains(out, "you brought it back: attn started it again in attn's tmux; it had no conversation yet") {
		t.Errorf("its events don't say attn started it again:\n%s", out)
	}

	split.send(t, "\x1c")
	if err := split.exited(t); err != nil {
		t.Errorf("the split, detached: %v", err)
	}
	b.send(t, "\x03")
	b.wait(t)
	stopDaemon(t, e.bin, env, e.home, daemonPID(t, e.home))
	checkLog(t, e.home, []string{"e2e hosted session", e.work, conversation})
}

// TestLostAsAnotherDaemonStarts has attn's tmux go while the Claude it ran takes a while
// to exit, and another daemon start in that while. That daemon sees the Claude in no
// pane of attn's, so it takes the agent to run on and brings nothing back by itself.
// Once a Claude has gone whose hook says how, its card says that it ended; one that says
// nothing leaves the board, and is in Archived. Either way u brings it back on its
// conversation, once.
func TestLostAsAnotherDaemonStarts(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		says bool
	}{{"its hook says how it ended", true}, {"nothing says how it ended", false}} {
		t.Run(tt.name, func(t *testing.T) {
			h := shortHome(t)
			srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
			installed, err := srv.Find(t.Context())
			if err != nil {
				t.Skipf("no tmux to test with: %v", err)
			}
			bin := buildAttn(t)
			t.Cleanup(func() { killTmux(t, h, srv, installed) })
			stopDaemonAtEnd(t, h)
			configDir, work := t.TempDir(), t.TempDir()
			env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
				"ATTN_HOME="+h.Path,
				"CLAUDE_CONFIG_DIR="+configDir,
				"ATTN_CLAUDE_BIN="+self,
				"PATH="+filepath.Dir(bin)+":/usr/bin:/bin", // its hook runs the attn it finds there
				modeEnv+"=claude",
				agentsEnv+"="+writeAgents(t, nil),
				hostedEnv+"="+t.TempDir(),
				"TERM=xterm-256color",
				"GORACE=atexit_sleep_ms=0",
			)
			if tt.says {
				env = append(env, sessionEndEnv+"=1")
			}
			// now is agent id as the board has it, if it does.
			var id string
			now := func() model.Agent {
				agents := agentsOf(t, bin, env)
				if i := slices.IndexFunc(agents, func(a model.Agent) bool { return a.ID == id }); i >= 0 {
					return agents[i]
				}
				return model.Agent{}
			}
			out, code := attn(t, bin, env, "new", work)
			started, run := startedAgent(t, out, code)
			id = started
			was := hostedAgent(t, bin, env, id)
			writeTranscript(t, configDir, session{cwd: work, sessionID: was.SessionID}, "e2e late")
			if err := os.WriteFile(filepath.Join(work, lingerName), []byte("8s"), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(installed.Path, "-S", srv.Socket(), "kill-server").CombinedOutput(); err != nil {
				t.Fatalf("kill attn's tmux server: %v: %s", err, out)
			}
			restart(t, bin, env)
			waitUntil(t, "it on the board again", func() bool { return now().PID == was.PID })
			if !alive(was.PID) {
				t.Fatal("its Claude has gone already: nothing to test")
			}
			if err := os.Remove(filepath.Join(work, lingerName)); err != nil {
				t.Fatal(err)
			}

			waitUntil(t, "its Claude to go", func() bool { return !alive(was.PID) })
			var archived []string
			if tt.says {
				waitUntil(t, "its card to say so", func() bool { return now().Detail == "ended · its terminal closed, or it was stopped" })
			} else {
				waitUntil(t, "it off the board", func() bool { return now().ID == "" })
				archived = []string{id}
			}
			time.Sleep(3 * time.Second) // for one to come by itself
			if starts, ids := startsOf(t, work), archivedOf(t, bin, env); len(starts) != 1 || !slices.Equal(ids, archived) || now().PID != 0 {
				t.Errorf("Claude started with %q, want none by itself; archived %q, want %q", starts, ids, archived)
			}
			if out, code := attn(t, bin, env, "agent", "resume", id); code != 0 {
				t.Errorf("attn agent resume: exit %d\n%s", code, out)
			}
			waitUntil(t, "it back", func() bool { a := now(); return a.PID != 0 && a.RunID != run && a.SessionID == was.SessionID })
			time.Sleep(3 * time.Second) // for a second one to come
			if starts := startsOf(t, work); len(starts) != 2 || !slices.Equal(starts[1], []string{"--resume", was.SessionID}) {
				t.Errorf("Claude started with %q, want its conversation resumed, once", starts)
			}
			stopDaemon(t, bin, env, h, daemonPID(t, h))
		})
	}
}
