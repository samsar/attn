//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/adapter/claude/settings"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/provider/fakeprov"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// A fake provider's machine, sb1, under a real daemon built with the
// attnfake tag: a throwaway home reached by a dial that notes each time it
// runs. Paused, its memory kept (every process there frozen, its stream
// cut), its busy agent is frozen mid-turn and the one whose turn is done
// still needs you, both marked asleep, nothing recorded, and attn never
// dials it; resumed, both are as they were on the same node, nothing
// lost. Stopped (every process there killed, as a reboot does), its agents
// say so; at its start the run attn hosts there is recorded lost with the
// stop's date, and u resumes it there. A pause that loses memory records
// it lost while asleep, and the log warns once. An exec host beside it
// stays connected and unchanged throughout.
func TestASleepingHost(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s := newSleeper(t, self)
	busy := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/sb1-busy", name: "sb1-busy-name",
		sessionID: "00000000-0000-4000-8000-0000000000a1", status: "busy"}
	hooks, send := startHookSession(t, self, s.sessionEnv)
	done := session{pid: hooks.Process.Pid, cwd: "/tmp/e2e/sb1-done", name: "sb1-done-name",
		sessionID: "00000000-0000-4000-8000-0000000000a2", status: "busy"}
	writeAgentsTo(t, s.agents, []session{busy, done})
	boxed := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/box", name: "box-name",
		sessionID: "00000000-0000-4000-8000-0000000000a3", status: "busy"}
	writeAgentsTo(t, s.boxAgents, []session{boxed})

	onHost := func(host string, pid int) func([]model.Agent) bool {
		return func(rows []model.Agent) bool {
			return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.Host == host && a.PID == pid })
		}
	}
	awaitRows(t, s.bin, s.env, "sb1's agents and box's", func(rows []model.Agent) bool {
		return onHost("sb1", busy.pid)(rows) && onHost("sb1", done.pid)(rows) && onHost("box", boxed.pid)(rows)
	})
	ids := map[int]string{}
	for _, a := range degradedRows(t, s.bin, s.env) {
		ids[a.PID] = a.ID
	}
	busyID, doneID, boxID := ids[busy.pid], ids[done.pid], ids[boxed.pid]
	send(`Stop {"session_id":"` + done.sessionID + `","hook_event_name":"Stop","last_assistant_message":"done"}`)
	turnDone := awaitRow(t, s.bin, s.env, doneID, func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	done.status = "idle"
	writeAgentsTo(t, s.agents, []session{busy, done})
	working := awaitRow(t, s.bin, s.env, busyID, func(a model.Agent) bool { return a.State == model.StateRunning })
	box := awaitRow(t, s.bin, s.env, boxID, func(a model.Agent) bool { return a.State == model.StateRunning })
	hosted, dir := s.startHosted(t)
	node := hostNamed(t, s.bin, s.env, "sb1", model.HostConnected).Node
	if node == nil {
		t.Fatal("sb1 connected without a node")
	}
	events := map[string][]string{busyID: agentEvents(t, s.bin, s.env, busyID), doneID: agentEvents(t, s.bin, s.env, doneID)}

	// Paused, its memory kept. The state goes first, so no dial the cut
	// stream brings races the list that says it.
	s.set(t, model.MachineAsleep)
	s.heard(t, model.MachineAsleep, model.HostConnected)
	s.freeze(t, s.processes(t, busy.pid, done.pid))
	s.cut(t)
	s.host(t, "held asleep", func(h model.Host) bool {
		return h.State == model.HostOffline && h.MachineState == model.MachineAsleep && strings.HasPrefix(h.Why, "sb1 is asleep since ")
	})
	frozen := awaitRow(t, s.bin, s.env, busyID, func(a model.Agent) bool { return a.Machine == model.MachineAsleep })
	if want := "frozen mid-turn on sb1 since " + frozen.MachineSince.Local().Format(time.TimeOnly); frozen.State != model.StateUnknown ||
		frozen.Detail != want || !frozen.Since.Equal(working.Since) {
		t.Errorf("the busy agent asleep: %s, %q, since %v; want unknown, %q, since %v", frozen.State, frozen.Detail, frozen.Since, want, working.Since)
	}
	waiting := awaitRow(t, s.bin, s.env, doneID, func(a model.Agent) bool { return a.Machine == model.MachineAsleep })
	if waiting.State != model.StateNeedsYou || waiting.Because != model.BecauseTurnDone || !waiting.Since.Equal(turnDone.Since) {
		t.Errorf("the turn-done agent asleep: %+v; want needs you, turn done, since %v", waiting, turnDone.Since)
	}
	if a := awaitRow(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool { return a.Machine != "" }); a.Machine != model.MachineAsleep {
		t.Errorf("the agent attn started there, asleep: %+v", a)
	}
	dials := len(s.bridges(t))
	time.Sleep(10 * time.Second) // ten lists, ATTN_PROVIDER_EVERY=1s
	if got := len(s.bridges(t)); got != dials {
		t.Errorf("sb1 dialed %d times while asleep", got-dials)
	}
	for id, was := range events {
		if got := agentEvents(t, s.bin, s.env, id); !slices.Equal(got, was) {
			t.Errorf("%s's events while asleep: %q, were %q", id, got, was)
		}
	}
	if a := awaitRow(t, s.bin, s.env, boxID, func(model.Agent) bool { return true }); a.State != box.State || !a.Since.Equal(box.Since) || a.Machine != "" {
		t.Errorf("box's agent while sb1 sleeps: %+v, was %+v", a, box)
	}
	hostNamed(t, s.bin, s.env, "box", model.HostConnected)

	// Resumed: the same node, its agents as they were.
	s.thaw(t)
	s.set(t, model.MachineRunning)
	if back := hostNamed(t, s.bin, s.env, "sb1", model.HostConnected); back.Node == nil || back.Node.ID != node.ID {
		t.Errorf("sb1 came back as %+v, was node %s", back.Node, node.ID)
	}
	if a := awaitRow(t, s.bin, s.env, busyID, func(a model.Agent) bool { return a.Machine == "" && a.State != model.StateUnknown }); a.State != model.StateRunning ||
		!a.Since.Equal(working.Since) {
		t.Errorf("the busy agent resumed: %+v, since %v", a, working.Since)
	}
	if a := awaitRow(t, s.bin, s.env, doneID, func(a model.Agent) bool { return a.Machine == "" }); a.Because != model.BecauseTurnDone || !a.Since.Equal(turnDone.Since) {
		t.Errorf("the turn-done agent resumed: %+v, since %v", a, turnDone.Since)
	}
	if a := awaitRow(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool { return a.Machine == "" }); a.RunID != hosted.RunID || strings.HasPrefix(a.Detail, "lost") {
		t.Errorf("the agent attn started there, resumed: %+v", a)
	}
	for id, was := range events {
		if got := agentEvents(t, s.bin, s.env, id); !slices.Equal(got, was) {
			t.Errorf("%s's events once resumed: %q, were %q", id, got, was)
		}
	}

	// Stopped: everything there ends, as at a reboot; Claude lists nothing.
	s.set(t, model.MachineStopped)
	s.heard(t, model.MachineStopped, model.HostConnected)
	s.kill(t, s.processes(t, busy.pid, done.pid))
	writeAgentsTo(t, s.agents, nil)
	s.cut(t)
	stopped := s.host(t, "held stopped", func(h model.Host) bool {
		return h.State == model.HostOffline && h.MachineState == model.MachineStopped && strings.HasPrefix(h.Why, "sb1 is stopped since ")
	})
	dials = len(s.bridges(t))
	for _, id := range []string{busyID, doneID} {
		want := "with sb1, stopped since " + stopped.MachineSince.Local().Format(time.TimeOnly)
		if a := awaitRow(t, s.bin, s.env, id, func(a model.Agent) bool { return a.Machine == model.MachineStopped }); a.State != model.StateUnknown || a.Detail != want {
			t.Errorf("%s stopped: %s, %q; want unknown, %q", id, a.State, a.Detail, want)
		}
	}
	time.Sleep(3 * time.Second) // three lists
	if got := len(s.bridges(t)); got != dials {
		t.Errorf("sb1 dialed %d times while stopped", got-dials)
	}

	// Started: a new node process, attn's tmux gone with the run.
	s.set(t, model.MachineRunning)
	hostNamed(t, s.bin, s.env, "sb1", model.HostConnected)
	lost := fmt.Sprintf("lost with attn's tmux on sb1 when its machine stopped on %s: u resumes it there", stopped.MachineSince.Local().Format("Jan 2 15:04"))
	if a := awaitAgentShown(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded || a.Detail == lost }); a.Detail != lost ||
		a.State != model.StateNeedsYou {
		t.Errorf("the run attn hosted there after the stop: %s, %q; want needs you, %q", a.State, a.Detail, lost)
	}
	writeTranscript(t, s.config, session{cwd: dir, sessionID: hosted.SessionID}, "e2e started on sb1")
	if out, code := attn(t, s.bin, s.env, "agent", "resume", hosted.ID); code != 0 {
		t.Fatalf("u on the run lost at the stop: exit %d\n%s", code, out)
	}
	// Live once sb1's node lists its new Claude, not while attn resumes it.
	resumed := awaitAgentShown(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool {
		return a.PID != 0 && a.PID != hosted.PID && strings.HasPrefix(a.RunID, "sb1/r-") && a.RunID != hosted.RunID && a.Machine == ""
	})
	if starts := startsOf(t, dir); len(starts) != 2 || !slices.Contains(starts[1], "--resume") {
		t.Errorf("sb1's starts: %q", starts)
	}

	// A pause that loses memory: asleep, but everything there ends.
	s.set(t, model.MachineAsleep)
	s.heard(t, model.MachineAsleep, model.HostConnected)
	s.kill(t, s.processes(t))
	s.cut(t)
	// On the board: attn agent show exits 3 while its host can't give its
	// processes.
	awaitRow(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool { return a.Machine == model.MachineAsleep })
	s.set(t, model.MachineRunning)
	hostNamed(t, s.bin, s.env, "sb1", model.HostConnected)
	lost = "lost with attn's tmux on sb1 while its machine was asleep: u resumes it there"
	if a := awaitAgentShown(t, s.bin, s.env, hosted.ID, func(a model.Agent) bool { return a.RunID != resumed.RunID || a.Detail == lost }); a.Detail != lost {
		t.Errorf("the run lost while asleep: %s, %q; want %q", a.State, a.Detail, lost)
	}
	stopDaemon(t, s.bin, s.env, s.daemon, daemonPID(t, s.daemon))
	for _, said := range []string{
		`"level":"WARN","msg":"a host came back from asleep without attn's tmux: its provider's pause didn't keep its memory","host":"sb1"`,
		`"level":"INFO","msg":"a host came back from a stop without attn's tmux: a stop ends it","host":"sb1"`,
	} {
		if n := s.logged(t, said); n != 1 {
			t.Errorf("the daemon's log says %d times, want once: %s", n, said)
		}
	}
	checkLog(t, s.daemon, []string{busy.name, done.name, boxed.name, busy.cwd, done.cwd, boxed.cwd, dir, s.wrapper, s.home.Path})
}

// sleeper is sb1, the fake provider's machine: a throwaway home whose dial,
// a wrapper noting each bridge it starts, runs attn node dial-stdio there,
// its state the provider's file, and the daemon holding it beside box, an
// exec host.
type sleeper struct {
	bin    string
	env    []string // the CLI's, which the daemon it starts inherits
	daemon home.Home
	home   home.Home
	// sessionEnv is a session's there, its hooks reaching its node by the
	// node's socket; config its Claude's config folder; agents and
	// boxAgents what the fake claude lists on sb1 and on box.
	sessionEnv        []string
	config            string
	agents, boxAgents string
	machines          string // the fake provider's file
	wrapper, dials    string // the dial, and a line per bridge it started: its pid
	tmux              *tmux.Server
	tmuxBin           tmux.Binary
	frozen            []int // what freeze stopped, until thaw
}

// newSleeper builds attn with the fake provider, writes sb1 running and
// box beside it, and readies their homes; the daemon starts with the
// first command. Everything it starts ends with the test.
func newSleeper(t *testing.T, self string) *sleeper {
	t.Helper()
	s := &sleeper{bin: buildAttnTagged(t, "attnfake"), daemon: shortHome(t), home: shortHome(t), config: t.TempDir()}
	s.tmux = tmux.New(s.home.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := s.tmux.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	s.tmuxBin = installed
	stopDaemonAtEnd(t, s.daemon)
	stopNodeAtEnd(t, s.home)
	t.Cleanup(func() { killTmux(t, s.home, s.tmux, installed) })
	// Registered after the tmux's end, so it runs before it: a frozen
	// server would never answer kill-server.
	t.Cleanup(func() { s.thaw(t) })

	box := shortHome(t)
	stopNodeAtEnd(t, box)
	dir := t.TempDir()
	path := "PATH=" + filepath.Dir(s.bin) + ":/usr/bin:/bin"
	s.agents, s.boxAgents = writeAgents(t, nil), writeAgents(t, nil)
	s.machines, s.wrapper, s.dials = filepath.Join(dir, "machines.json"), filepath.Join(dir, "dial"), filepath.Join(dir, "dials")
	s.sessionEnv = append(os.Environ(), "ATTN_HOME="+s.home.Path, path, "CLAUDE_CODE_ENTRYPOINT=cli", "GORACE=atexit_sleep_ms=0")
	argv := []string{"/usr/bin/env", "ATTN_HOME=" + s.home.Path, "ATTN_CLAUDE_BIN=" + self, "CLAUDE_CONFIG_DIR=" + s.config,
		agentsEnv + "=" + s.agents, hostedEnv + "=" + t.TempDir(), path, s.bin, "node", "dial-stdio"}
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = "'" + a + "'"
	}
	wrapper := fmt.Sprintf("#!/bin/sh\necho $$ >> '%s'\nexec %s\n", s.dials, strings.Join(quoted, " "))
	if err := os.WriteFile(s.wrapper, []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	// Agents attn starts there run attn's hooks, as Claude's settings say.
	hooked, err := settings.AddHooks(nil, claude.SettingsHooks(s.bin))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.config, "settings.json"), hooked, 0o600); err != nil {
		t.Fatal(err)
	}
	s.set(t, model.MachineRunning)

	writeConfig(t, s.daemon, map[string][]string{
		"box": {"/usr/bin/env", "ATTN_HOME=" + box.Path, "ATTN_CLAUDE_BIN=" + self, "CLAUDE_CONFIG_DIR=" + t.TempDir(),
			agentsEnv + "=" + s.boxAgents, path, s.bin, "node", "dial-stdio"},
	})
	appendTo(t, s.daemon.Config(), "  sb1: {provider: fake, machine: sb1}\n")
	s.env = append(os.Environ(), "ATTN_HOME="+s.daemon.Path, "CLAUDE_CONFIG_DIR="+t.TempDir(), "ATTN_CLAUDE_BIN="+self, modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil), "GORACE=atexit_sleep_ms=0", "ATTN_PROVIDER_EVERY=1s", fakeprov.Env+"="+s.machines)
	return s
}

// appendTo appends text to the file at path.
func appendTo(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// set writes sb1's state into the fake provider's file, whole at once, as
// the provider reads it at every list: a torn read would be a failed list,
// which waits a minute.
func (s *sleeper) set(t *testing.T, state model.MachineState) {
	t.Helper()
	b, err := json.Marshal(map[string]any{"machines": []map[string]any{{"id": "sb1", "state": state, "dial": []string{s.wrapper}}}})
	if err != nil {
		t.Fatal(err)
	}
	next := s.machines + ".next"
	if err := os.WriteFile(next, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, s.machines); err != nil {
		t.Fatal(err)
	}
}

// heard is sb1 as attn host list --json says it once its machine is state
// and its node conn, within 30 s.
func (s *sleeper) heard(t *testing.T, state model.MachineState, conn model.HostState) model.Host {
	t.Helper()
	return s.host(t, fmt.Sprintf("%s and %s", state, conn), func(h model.Host) bool { return h.MachineState == state && h.State == conn })
}

// host is sb1 as attn host list --json says it once ok holds, within 30 s.
func (s *sleeper) host(t *testing.T, what string, ok func(model.Host) bool) model.Host {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		out, code := attn(t, s.bin, s.env, "host", "list", "--json")
		var hosts model.Hosts
		if code != 0 || json.Unmarshal([]byte(out), &hosts) != nil {
			t.Fatalf("attn host list --json: exit %d\n%s", code, out)
		}
		if i := slices.IndexFunc(hosts.Hosts, func(h model.Host) bool { return h.Name == "sb1" }); i >= 0 && ok(hosts.Hosts[i]) {
			return hosts.Hosts[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("sb1 not %s after 30s:\n%s", what, out)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// startHosted starts an agent in sb1's tmux with attn new, and returns it
// and its folder.
func (s *sleeper) startHosted(t *testing.T) (model.Agent, string) {
	t.Helper()
	dir := t.TempDir()
	out, code := attn(t, s.bin, s.env, "new", "--host", "sb1", "--dir", dir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "sb1/r-") {
		t.Fatalf("attn new --host sb1: exit %d\n%s", code, out)
	}
	rows := awaitRows(t, s.bin, s.env, "the agent started on sb1", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID && a.SessionID != "" && a.PID != 0 })
	})
	return rows[slices.IndexFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })], dir
}

// processes is every process on sb1: its node, attn's tmux and what runs
// in it, and the sessions there, by their pids.
func (s *sleeper) processes(t *testing.T, sessions ...int) []int {
	t.Helper()
	pids := slices.Clone(sessions)
	if held, pid, err := daemon.ProbeLock(s.home.NodePIDFile()); err == nil && held && pid > 0 {
		pids = append(pids, pid)
	}
	out, err := exec.CommandContext(t.Context(), s.tmuxBin.Path, "-S", s.tmux.Socket(), "list-panes", "-a", "-F", "#{pane_pid}").Output()
	if err != nil {
		return pids // no server: nothing runs in attn's tmux
	}
	server, err := exec.CommandContext(t.Context(), s.tmuxBin.Path, "-S", s.tmux.Socket(), "display-message", "-p", "#{pid}").Output()
	if err != nil {
		t.Fatalf("attn's tmux on sb1 listed its panes but not its pid: %v", err)
	}
	for field := range strings.FieldsSeq(string(out) + " " + string(server)) {
		pid, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("attn's tmux on sb1 gave a pid %q", field)
		}
		pids = append(pids, pid)
	}
	return pids
}

// freeze stops pids, as a pause that keeps memory does, until thaw.
func (s *sleeper) freeze(t *testing.T, pids []int) {
	t.Helper()
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
			t.Fatalf("stop %d: %v", pid, err)
		}
		s.frozen = append(s.frozen, pid)
	}
}

// thaw goes on with every process freeze stopped.
func (s *sleeper) thaw(t *testing.T) {
	t.Helper()
	for _, pid := range s.frozen {
		if err := syscall.Kill(pid, syscall.SIGCONT); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("continue %d: %v", pid, err)
		}
	}
	s.frozen = nil
}

// kill kills pids, as a stop does.
func (*sleeper) kill(t *testing.T, pids []int) {
	t.Helper()
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("kill %d: %v", pid, err)
		}
	}
}

// cut kills the bridges the daemon's dials started that still run, as a
// machine's stream dies when it sleeps: only a process the daemon started,
// so a pid reused since is never touched.
func (s *sleeper) cut(t *testing.T) {
	t.Helper()
	parent := daemonPID(t, s.daemon)
	for _, pid := range s.bridges(t) {
		if p, err := platform.ProcInfo(pid); err == nil && p.PPID == parent {
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("kill the bridge %d: %v", pid, err)
			}
		}
	}
}

// bridges is the pid of every bridge the dial started, in order: one a
// dial.
func (s *sleeper) bridges(t *testing.T) []int {
	t.Helper()
	b, err := os.ReadFile(s.dials)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for line := range strings.FieldsSeq(string(b)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatalf("the dials file holds %q", line)
		}
		pids = append(pids, pid)
	}
	return pids
}

// logged counts the daemon's log lines holding text.
func (s *sleeper) logged(t *testing.T, text string) int {
	t.Helper()
	b, err := os.ReadFile(s.daemon.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), text)
}
