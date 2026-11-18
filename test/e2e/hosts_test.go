//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// A second node on this Mac, in its own home, reached by an exec
// connection: its agent shows on the board beside the local one, named
// for its host and read over the wire; a hook there, by its node's socket,
// turns it turn done. With its node killed it stays, unknown and not
// answering, nothing ended, and once the next dial starts a node it is
// back as it was, with the same node id. A node of another build is
// refused, naming both builds. attn new --host box starts an agent in the
// box's home's tmux, its run named after the box, which takes a reply and,
// once it has ended, resumes there; an exec host has no terminal to enter.
func TestASecondNode(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h, box, old := shortHome(t), shortHome(t), shortHome(t)
	configDir, boxConfig := t.TempDir(), t.TempDir()
	stopDaemonAtEnd(t, h)
	stopNodeAtEnd(t, box)
	stopNodeAtEnd(t, old)
	// The box's tmux, where its node starts agents, ends with the test, as it
	// would not by itself should the test fail with an agent running there.
	boxTmux := tmux.New(box.Tmux(), tmux.Options{Env: os.Environ()})
	if installed, err := boxTmux.Find(t.Context()); err == nil {
		t.Cleanup(func() { killTmux(t, box, boxTmux, installed) })
	}

	here := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/here", name: "here-name", sessionID: "00000000-0000-4000-8000-0000000000e1", status: "busy"}
	// The box's session runs its hooks as Claude would, attn on its PATH and
	// the box's home, which no daemon serves, so they reach its node by the
	// node's socket.
	boxEnv := append(os.Environ(), "ATTN_HOME="+box.Path, "PATH="+filepath.Dir(bin)+":/usr/bin:/bin", "CLAUDE_CODE_ENTRYPOINT=cli", "GORACE=atexit_sleep_ms=0")
	sess, send := startHookSession(t, self, boxEnv)
	there := session{pid: sess.Process.Pid, cwd: "/tmp/e2e/there", name: "there-name", sessionID: "00000000-0000-4000-8000-0000000000e2", status: "busy"}
	writeTranscript(t, boxConfig, there, "e2e title on the box")
	boxAgents := writeAgents(t, []session{there})

	otherBin := filepath.Join(t.TempDir(), "attn")
	buildVersion(t, otherBin, "e2e-other", "/usr/bin/false")
	boxHosted := t.TempDir()
	writeConfig(t, h, map[string][]string{
		"box": {"/usr/bin/env", "ATTN_HOME=" + box.Path, "ATTN_CLAUDE_BIN=" + self, "CLAUDE_CONFIG_DIR=" + boxConfig,
			agentsEnv + "=" + boxAgents, hostedEnv + "=" + boxHosted, "PATH=" + filepath.Dir(bin) + ":/usr/bin:/bin", bin, "node", "dial-stdio"},
		"old": {"/usr/bin/env", "ATTN_HOME=" + old.Path, "ATTN_CLAUDE_BIN=" + self, agentsEnv + "=" + writeAgents(t, nil),
			otherBin, "node", "dial-stdio"},
	})
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{here}),
		"GORACE=atexit_sleep_ms=0",
	)

	rows := awaitRows(t, bin, env, "the box's agent", func(rows []model.Agent) bool { return len(rows) == 2 })
	mine, theirs := byTitle(t, rows, here.name), byTitle(t, rows, "e2e title on the box")
	if mine.Host != model.HostLocal || theirs.Host != "box" || theirs.State != model.StateRunning || theirs.PID != there.pid || theirs.Cwd != there.cwd {
		t.Errorf("the local agent %+v; the box's %+v", mine, theirs)
	}
	machine, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	var shown model.AgentDetail
	if out, code := attn(t, bin, env, "agent", "show", theirs.ID, "--json"); code != 0 || json.Unmarshal([]byte(out), &shown) != nil ||
		shown.Agent.Host != "box" || shown.HostName != machine {
		t.Errorf("attn agent show: exit %d\n%s", code, out)
	}
	var tr model.Transcript
	if out, code := attn(t, bin, env, "agent", "log", theirs.ID, "--json"); code != 0 || json.Unmarshal([]byte(out), &tr) != nil || tr.Missing || tr.SessionID != there.sessionID {
		t.Errorf("the box's agent's transcript, over the wire: exit %d\n%s", code, out)
	}
	boxHost := hostNamed(t, bin, env, "box", model.HostConnected)
	if n := boxHost.Node; n == nil || !strings.HasPrefix(n.ID, "n-") || n.Machine != machine || n.OS != runtime.GOOS || n.Arch != runtime.GOARCH || n.Hash == "" {
		t.Errorf("the box in attn host list: %+v", boxHost)
	}
	refused := hostNamed(t, bin, env, "old", model.HostRefused)
	if want := "refused: old runs attn e2e-other (none), this Mac dev (none): /node/v0 needs the same build"; refused.Why != want {
		t.Errorf("a node of another build: %q, want %q", refused.Why, want)
	}

	send(`Stop {"session_id":"` + there.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	done := awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	if done.Because != model.BecauseTurnDone || done.HeardAt.IsZero() {
		t.Errorf("after a hook by the box's node's socket: %+v", done)
	}
	// Claude's own listing says so too, which a fresh node reads.
	there.status = "idle"
	writeAgentsTo(t, boxAgents, []session{there})
	events := agentEvents(t, bin, env, theirs.ID)

	// With the node killed and the test holding the box's start lock, the
	// next dial can't start one: the agent stays, unknown and not answering.
	release := holdLock(t, box.NodeStartLockFile())
	killNode(t, box)
	down := awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateUnknown })
	if !strings.HasPrefix(down.Detail, "unknown: box offline since ") || !down.Since.Equal(done.Since) {
		t.Errorf("with the box's node killed: %+v", down)
	}
	if got := agentEvents(t, bin, env, theirs.ID); !slices.Equal(got, events) {
		t.Errorf("events while the box didn't answer: %q, were %q", got, events)
	}
	hostNamed(t, bin, env, "box", model.HostOffline)

	release()
	back := awaitRow(t, bin, env, theirs.ID, func(a model.Agent) bool { return a.State == model.StateNeedsYou })
	if back.Because != model.BecauseTurnDone || !back.Since.Equal(done.Since) {
		t.Errorf("once the box answers again: %+v, want as it was, since %v", back, done.Since)
	}
	if again := hostNamed(t, bin, env, "box", model.HostConnected); again.Node == nil || again.Node.ID != boxHost.Node.ID {
		t.Errorf("the box's node came back as %+v, was %s", again.Node, boxHost.Node.ID)
	}
	if got := agentEvents(t, bin, env, theirs.ID); !slices.Equal(got, events) {
		t.Errorf("events as the box came back: %q, were %q", got, events)
	}

	// An agent attn starts on the box, in its home's tmux, attn's hooks in
	// the box's Claude's settings.
	hooked, err := settings.AddHooks(nil, claude.SettingsHooks(bin))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boxConfig, "settings.json"), hooked, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	out, code := attn(t, bin, env, "new", "--host", "box", "--dir", dir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "box/r-") {
		t.Fatalf("attn new --host box: exit %d\n%s", code, out)
	}
	started := awaitRows(t, bin, env, "the agent started on the box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })
	})
	onBox := started[slices.IndexFunc(started, func(a model.Agent) bool { return a.RunID == res.Run.ID })]
	if onBox.Host != "box" || !onBox.Hosted() {
		t.Errorf("the agent started on the box: %+v", onBox)
	}
	out, code = attn(t, bin, env, "reply", onBox.ID, "hello box")
	if code != 0 && strings.Contains(out, "replies need tmux 3.7 or later") && len(promptsOf(t, dir)) == 0 {
		// The rest ends the agent by a reply, as replies_test does.
		t.Skipf("this tmux types no replies: the rest needs 3.7")
	}
	if code != 0 || !slices.Equal(promptsOf(t, dir), []string{"hello box"}) {
		t.Errorf("a reply on the box: exit %d, prompts %q\n%s", code, promptsOf(t, dir), out)
	}
	enter := attachIn(t, bin, env, onBox.ID)
	if err := enter.exited(t); err == nil || !enter.wrote("an exec host") {
		t.Errorf("attn attach on an exec host's agent: %v\n%s", err, enter.written())
	}
	// Its turn ends, by a hook in the box's home, which reaches its node by
	// the node's socket.
	stop := exec.CommandContext(t.Context(), bin, "hook", "Stop")
	stop.Env = append(slices.Clone(boxEnv), "CLAUDE_CODE_ENTRYPOINT=cli")
	stop.Stdin = strings.NewReader(`{"session_id":"` + onBox.SessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("a Stop hook on the box: %v\n%s", err, out)
	}
	awaitRow(t, bin, env, onBox.ID, func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	if out, code := attn(t, bin, env, "reply", onBox.ID, "/exit", "--command"); code != 0 && !strings.Contains(out, "doesn't say when it takes a command") {
		t.Fatalf("/exit on the box: exit %d\n%s", code, out)
	}
	awaitRow(t, bin, env, onBox.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	writeTranscript(t, boxConfig, session{cwd: dir, sessionID: onBox.SessionID}, "e2e started on the box")
	if out, code := attn(t, bin, env, "agent", "resume", onBox.ID); code != 0 {
		t.Fatalf("attn agent resume on the box: exit %d\n%s", code, out)
	}
	if starts := startsOf(t, dir); len(starts) != 2 || !slices.Contains(starts[1], "--resume") {
		t.Errorf("the box's starts: %q", starts)
	}
	awaitRow(t, bin, env, onBox.ID, func(a model.Agent) bool {
		return a.Activity != model.ActivityEnded && strings.HasPrefix(a.RunID, "box/r-")
	})
	attn(t, bin, env, "reply", onBox.ID, "/exit", "--command")
	awaitAgentShown(t, bin, env, onBox.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{there.name, there.cwd, "e2e title on the box"})
}

// writeConfig writes h's config.yaml, naming hosts by their exec argv.
func writeConfig(t *testing.T, h home.Home, hosts map[string][]string) {
	t.Helper()
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("hosts:\n")
	for _, name := range slices.Sorted(maps.Keys(hosts)) {
		argv, err := json.Marshal(hosts[name])
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "  %s:\n    exec: %s\n", name, argv)
	}
	if err := os.WriteFile(h.Config(), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// awaitRows returns the board's agents once done holds, within 30 s; an
// untrusted board (an agent unknown) is read like any other.
func awaitRows(t *testing.T, bin string, env []string, what string, done func([]model.Agent) bool) []model.Agent {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		rows := degradedRows(t, bin, env)
		if done(rows) {
			return rows
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not after 30s: %+v", what, rows)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// awaitRow returns agent id from the board once done holds, within 30 s.
func awaitRow(t *testing.T, bin string, env []string, id string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	var found model.Agent
	awaitRows(t, bin, env, id, func(rows []model.Agent) bool {
		i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.ID == id })
		if i < 0 {
			return false
		}
		found = rows[i]
		return done(found)
	})
	return found
}

// degradedRows is the board's agents from attn agents --json, trusted or
// not (exit 3).
func degradedRows(t *testing.T, bin string, env []string) []model.Agent {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--json")
	var board model.Board
	// The JSON comes first, then, on exit 3, why attn can't trust it.
	if (code != 0 && code != 3) || json.NewDecoder(strings.NewReader(out)).Decode(&board) != nil {
		t.Fatalf("attn agents --json: exit %d\n%s", code, out)
	}
	var rows []model.Agent
	for _, c := range board.Columns {
		rows = append(rows, c.Rows...)
	}
	return rows
}

func byTitle(t *testing.T, rows []model.Agent, title string) model.Agent {
	t.Helper()
	i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.Title == title })
	if i < 0 {
		t.Fatalf("no agent titled %q: %+v", title, rows)
	}
	return rows[i]
}

// hostNamed is host name from attn host list --json once it is in state,
// within 30 s.
func hostNamed(t *testing.T, bin string, env []string, name string, state model.HostState) model.Host {
	t.Helper()
	return hostWithin(t, bin, env, name, state, 30*time.Second)
}

// hostWithin is hostNamed, waiting up to wait.
func hostWithin(t *testing.T, bin string, env []string, name string, state model.HostState, wait time.Duration) model.Host {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		out, code := attn(t, bin, env, "host", "list", "--json")
		var hosts model.Hosts
		if code != 0 || json.Unmarshal([]byte(out), &hosts) != nil {
			t.Fatalf("attn host list --json: exit %d\n%s", code, out)
		}
		i := slices.IndexFunc(hosts.Hosts, func(h model.Host) bool { return h.Name == name })
		if i >= 0 && hosts.Hosts[i].State == state {
			return hosts.Hosts[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("host %s not %s after %s:\n%s", name, state, wait, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// agentEvents is the types of agent id's events, newest first.
func agentEvents(t *testing.T, bin string, env []string, id string) []string {
	t.Helper()
	out, code := attn(t, bin, env, "agent", "events", id, "--json")
	var page model.AgentEvents
	if code != 0 || json.Unmarshal([]byte(out), &page) != nil {
		t.Fatalf("attn agent events: exit %d\n%s", code, out)
	}
	types := make([]string, 0, len(page.Events))
	for _, e := range page.Events {
		types = append(types, e.Type)
	}
	return types
}

// holdLock takes the lock at path, as another starter would, until
// release.
func holdLock(t *testing.T, path string) (release func()) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			f.Close()
		}
	}
	t.Cleanup(release)
	return release
}

// killNode kills the node serving h, as a crash would.
func killNode(t *testing.T, h home.Home) {
	t.Helper()
	held, pid, err := daemon.ProbeLock(h.NodePIDFile())
	if err != nil || !held || pid <= 0 {
		t.Fatalf("the node's lock: held %v, pid %d, %v", held, pid, err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
}

func stopNodeAtEnd(t *testing.T, h home.Home) {
	t.Cleanup(func() {
		if held, pid, err := daemon.ProbeLock(h.NodePIDFile()); err == nil && held && pid > 0 {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}
