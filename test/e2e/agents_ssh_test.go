//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

const (
	// claudeAt is where the agents image's ~/.local/bin/claude points, as
	// Claude's native installer keeps a version; the test mounts its fake
	// there.
	claudeAt = "/home/dev/.local/share/claude/versions/2.1.322"
	// loginMark is set by dev's ~/.bashrc past its early return: a login
	// shell's environment alone holds it. macOnly is set in the daemon's
	// environment on this Mac, which no host's agent may get.
	loginMark = "ATTN_E2E_LOGIN"
	macOnly   = "ATTN_E2E_MAC_ONLY"
	// workDir is the folder the host's agents run in, its fake session's
	// files beside it.
	workDir = "/home/dev/projects/work"
)

// linuxClaudes are this test binary built for each Linux architecture,
// once a run, to stand for claude on a host.
var linuxClaudes sync.Map

// linuxClaude is this test binary built for linux/arch, which stands for
// claude where the agents image links it.
func linuxClaude(t *testing.T, arch string) string {
	t.Helper()
	if path, ok := linuxClaudes.Load(arch); ok {
		return path.(string)
	}
	dir, err := os.MkdirTemp("", "attn-e2e-claude")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "claude")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-c", "-tags", "e2e", "-o", path, "github.com/samsar/attn/test/e2e")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the fake claude for linux/%s: %v\n%s", arch, err, out)
	}
	linuxClaudes.Store(arch, path)
	return path
}

// removeLinuxClaudes removes the fake claudes built for Linux, as the
// tests end.
func removeLinuxClaudes() {
	linuxClaudes.Range(func(_, path any) bool {
		os.RemoveAll(filepath.Dir(path.(string)))
		return true
	})
}

// newAgentsBox is the agents image's container for arch, the fake claude
// mounted, with a folder for agents and this Mac's daemon holding macOnly.
func newAgentsBox(t *testing.T, target, arch string) *sshBox {
	t.Helper()
	s := newSSHBoxWith(t, target, arch, linuxClaude(t, arch))
	s.env = append(s.env, macOnly+"=1")
	s.home(t, "mkdir -p "+workDir)
	return s
}

// An agent attn starts on an sshd container set up as an Ubuntu VM for
// agents often is (tmux 3.8 first on the login PATH with 3.4 after, claude
// on the login PATH alone): attn host add --hooks puts attn's hooks in Claude's
// settings and says what the host has; attn new is refused while Claude
// there is signed out, naming attn host signin, which signs it in over
// ssh -t, leaving no email on this Mac; the agent then starts on box in
// its login environment, nothing of the Mac's; its hooks reach the board
// through the node's socket at once, and through the spool with the node
// down; Enter opens it over ssh -t, where ~. never drops it and an unknown
// TERM falls back; replies are typed and refused while attached; u
// resumes it there; an upgrade leaves it running; paused, the host is
// offline and Enter and N refused at once; and attn host remove, refused
// while it runs, leaves Claude's settings and the rest of the home as they
// were, no tmux running.
func TestAgentsOnAnSSHHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newAgentsBox(t, "agents", arch)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")

	// 1. add --hooks.
	out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks")
	said := oneSpace(out)
	for _, want := range []string{
		"box: attn's hooks put in /home/dev/.claude/settings.json, which attn backed up first",
		"on box:",
		"✓ tmux /usr/local/bin/tmux, tmux 3.8: attn starts agents with it, replies included",
		"✓ tmux /usr/bin/tmux, not used: /usr/bin/tmux is tmux 3.4",
		"✗ claude claude 2.1.322 at /home/dev/.local/bin/claude (on the login PATH alone), not signed in: attn host signin box signs it in",
		"✓ hooks installed in /home/dev/.claude/settings.json (11 events)",
		"✓ shell bash (/bin/bash)",
	} {
		if code != 0 || !strings.Contains(said, want) {
			t.Fatalf("attn host add --hooks: exit %d, no %q in\n%s", code, want, out)
		}
	}
	if got := s.home(t, "cat ~/.claude/settings.json"); !strings.Contains(got, `"theme": "dark"`) || !strings.Contains(got, `"/home/dev/.attn/bin/attn hook Stop 2>/dev/null || true"`) {
		t.Errorf("the settings after add:\n%s", got)
	}

	// 2. N signed out.
	if out, code := s.attn(t, "new", "--host", "box", "--dir", workDir); code == 0 || !strings.Contains(out, "attn host signin box") {
		t.Errorf("attn new signed out: exit %d\n%s", code, out)
	}

	// 3. Sign-in, in a terminal: as the board has it first, which reads what it
	// says through a pipe, with a code that fails.
	asked := func(a *attached) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); !a.wrote("Paste code here"); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("Claude's login there didn't ask for the code; the terminal shows:\n%s", a.written())
			}
		}
	}
	signin := runIn(t, exec.Command("/bin/sh", "-c", `"$0" host signin --board -- box 2>&1 | cat`, s.bin), withTerm(s.env, "xterm-256color"))
	asked(signin)
	signin.send(t, "wrong\r")
	if err := signin.exited(t); err != nil || !signin.wrote("OAuth error: invalid code") {
		t.Errorf("attn host signin --board, the code wrong: %v\n%s", err, signin.written())
	}
	signin = runIn(t, exec.Command(s.bin, "host", "signin", "box"), withTerm(s.env, "xterm-256color"))
	asked(signin)
	signin.send(t, loginCode+"\r")
	if err := signin.exited(t); err != nil {
		t.Fatalf("attn host signin: %v\n%s", err, signin.written())
	}
	waitUntil(t, "attn host list to say Claude is signed in", func() bool {
		out, _ := s.attn(t, "host", "list")
		return strings.Contains(out, "box: Claude Code 2.1.322 · signed in (claude.ai)")
	})
	if h := hostNamed(t, s.bin, s.env, "box", model.HostConnected); len(h.Harnesses) != 1 || h.Harnesses[0].SignedIn == nil || !*h.Harnesses[0].SignedIn ||
		h.Harnesses[0].Method != "claude.ai" || !h.Harnesses[0].Hooks || h.Home != "/home/dev" {
		t.Errorf("/v1/hosts' box: %+v", h)
	}

	// 4. N again: on box, in its login environment.
	out, code = s.attn(t, "new", "--host", "box", "--dir", workDir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "box/r-") {
		t.Fatalf("attn new --host box: exit %d\n%s", code, out)
	}
	agent := awaitRows(t, s.bin, s.env, "the agent on box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })
	})[0]
	if agent.Host != "box" || agent.Cwd != workDir || !agent.Hosted() {
		t.Errorf("the agent on box: %+v", agent)
	}
	env := s.lastEnv(t)
	if path := lookup(env, "PATH"); !strings.Contains(path, "/home/dev/.local/bin") || lookup(env, loginMark) != "1" || lookup(env, macOnly) != "" {
		t.Errorf("the agent's environment there: %q", env)
	}

	// 5. A hook through the node's socket: at once, though the node looks at
	// its sessions every 15 s with no board open.
	if out, code := s.attn(t, "reply", agent.ID, "hello"); code != 0 {
		t.Fatalf("attn reply: exit %d\n%s", code, out)
	}
	replied := time.Now()
	heard := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Because == model.BecauseTurnDone && !a.HeardAt.IsZero() })
	if took := time.Since(replied); took > time.Second || heard.HeardAt.IsZero() {
		t.Errorf("the turn's end took %s to reach the board: %+v", took, heard)
	}

	// 6. A hook with the node killed spools, and the next node takes it in.
	spool := home.Home{Path: "/home/dev/.attn"}.HookSpool()
	notified := `{"session_id":"` + agent.SessionID + `","hook_event_name":"Notification","message":"e2e spooled","notification_type":"idle_prompt"}`
	if got := s.home(t, `pkill -KILL -f "attn node [s]erve"; printf '%s' '`+notified+`' | CLAUDE_CODE_ENTRYPOINT=cli ~/.attn/bin/attn hook Notification; test -s `+spool+` && echo spooled`); got != "spooled\n" {
		t.Fatalf("a hook with the node killed: %q", got)
	}
	waitUntil(t, "the next node to take the spooled hook in", func() bool { return s.home(t, "test -s "+spool+" || echo taken") == "taken\n" })
	s.connectedOn(t, s.linux)

	// 7. Enter, over ssh -t.
	a := attachIn(t, s.bin, withTerm(s.env, "xterm-256color"), agent.ID)
	a.waitFor(t, "the agent's screen over ssh", func(screen string) bool { return strings.Contains(screen, hostedMark) })
	a.send(t, "\r~.")
	a.waitFor(t, "~. typed into the agent", func(screen string) bool { return strings.Contains(screen, "~.]") })
	if out, code := s.attn(t, "reply", agent.ID, "while attached"); code == 0 {
		t.Errorf("a reply while attached: exit 0\n%s", out)
	}
	// ~. goes in as a prompt, so nothing is left typed for the next reply.
	a.send(t, "\r")
	a.send(t, "\x1c")
	if err := a.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	if live := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return !a.Attached }); live.Activity == model.ActivityEnded {
		t.Errorf("after detaching: %+v", live)
	}
	odd := attachIn(t, s.bin, withTerm(s.env, "xterm-attn-e2e"), agent.ID)
	odd.waitFor(t, "the agent's screen as xterm-256color", func(screen string) bool { return strings.Contains(screen, hostedMark) })
	if !odd.wrote("no terminfo for TERM=xterm-attn-e2e; attaching as xterm-256color") {
		t.Error("an unknown TERM: attn attach there didn't say it fell back")
	}
	odd.send(t, "\x1c")
	if err := odd.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	// The board's own Enter: attn attach --board there, with no daemon on box
	// to say its line, which shows the detach key alone. As from the board,
	// the terminal is stdin alone: stdout is the board's to read; and, as
	// from a board in a terminal with synchronized updates, the frame is held.
	enter := exec.Command(s.bin, "attach", "--board", "--synced", agent.ID)
	var boardReads bytes.Buffer
	enter.Stdout = &boardReads
	board := runIn(t, enter, withTerm(s.env, "xterm-256color"))
	board.waitFor(t, "the agent's screen in the board's terminal", func(screen string) bool {
		return strings.Contains(screen, hostedMark) && strings.Contains(screen, tmux.DetachKey)
	})
	board.send(t, "\x1c")
	if err := board.exited(t); err != nil {
		t.Errorf("detached from the board's terminal: %v", err)
	}
	if live := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return !a.Attached }); live.Activity == model.ActivityEnded {
		t.Errorf("after the board's terminal detached: %+v", live)
	}

	// 8. A reply, confirmed by its hash.
	if out, code := s.attn(t, "reply", agent.ID, "and again"); code != 0 {
		t.Errorf("a reply: exit %d\n%s", code, out)
	}

	// 9. u resumes it on box, once the reply's turn ended.
	awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	if out, code := s.attn(t, "reply", agent.ID, "/exit", "--command"); code != 0 && !strings.Contains(out, "doesn't say when it takes a command") {
		t.Fatalf("/exit: exit %d\n%s", code, out)
	}
	s.awaitAgent(t, agent.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	if out, code := s.attn(t, "agent", "resume", agent.ID); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	resumed := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool {
		return a.Activity != model.ActivityEnded && strings.HasPrefix(a.RunID, "box/r-")
	})
	if starts := s.home(t, "tail -n 1 "+workDir+"/starts"); !strings.Contains(starts, `"--resume","`+agent.SessionID+`"`) {
		t.Errorf("the resume there started %s", starts)
	}

	// 10. A rebuild: the node upgraded, the agent as it was.
	s.build(t, "e2e-ssh-2", "2026-11-17T11:00:00Z")
	s.attn(t, "host", "list")
	s.connectedOn(t, s.linux)
	if got := s.home(t, "kill -0 "+strconv.Itoa(resumed.PID)+" && echo alive"); got != "alive\n" {
		t.Errorf("the agent after the upgrade: %q", got)
	}
	if s.logged(t, "host upgraded") == 0 {
		t.Error("the daemon's log says no host upgraded")
	}

	// 11. Paused, the host is offline: Enter and N refused at once.
	s.box.pause(t)
	hostWithin(t, s.bin, s.env, "box", model.HostOffline, 2*time.Minute)
	down := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Activity == model.ActivityUnknown })
	if !strings.Contains(down.Detail, "box offline since") {
		t.Errorf("the agent while box is paused: %+v", down)
	}
	began := time.Now()
	if out, code := s.attn(t, "new", "--host", "box", "--dir", workDir); code == 0 || !strings.Contains(out, "box offline since") || time.Since(began) > 5*time.Second {
		t.Errorf("attn new while box is paused: exit %d after %s\n%s", code, time.Since(began), out)
	}
	began = time.Now()
	refused := attachIn(t, s.bin, withTerm(s.env, "xterm-256color"), agent.ID)
	if err := refused.exited(t); err == nil || !refused.wrote("box offline since") || time.Since(began) > 5*time.Second {
		t.Errorf("attn attach while box is paused: %v after %s\n%s", err, time.Since(began), refused.written())
	}
	s.box.unpause(t)
	s.connectedOn(t, s.linux)
	awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Activity != model.ActivityUnknown })

	// 12. remove: refused while it runs, then leaving the home as it was.
	if out, code := s.attn(t, "host", "remove", "box", "--yes"); code == 0 || !strings.Contains(out, "holds 1 session") {
		t.Errorf("remove while the agent runs: exit %d\n%s", code, out)
	}
	s.attn(t, "reply", agent.ID, "/exit", "--command")
	s.awaitAgent(t, agent.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
	s.logsHoldNoSecrets(t)
	s.holdsNoEmail(t)
	s.removeAgents(t, before, settings)
}

// awaitAgent returns agent id, on the board or off it, once done holds,
// within 15 s.
func (s *sshBox) awaitAgent(t *testing.T, id string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	return awaitAgentShown(t, s.bin, s.env, id, done)
}

// awaitAgentShown returns agent id, on the board or off it, as attn agent
// show says, once done holds, within 15 s.
func awaitAgentShown(t *testing.T, bin string, env []string, id string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	var d model.AgentDetail
	waitUntil(t, id+" as the test waits for it", func() bool {
		out, code := attn(t, bin, env, "agent", "show", id, "--json")
		return code == 0 && json.Unmarshal([]byte(out), &d) == nil && done(d.Agent)
	})
	return d.Agent
}

// agentsHomeListing is homeListing less what the fake claude keeps of its
// own (~/.e2e), the folder its sessions write in, and their transcripts,
// which are Claude's and stay.
func (s *sshBox) agentsHomeListing(t *testing.T) string {
	t.Helper()
	const pruned = `-path ./.attn -prune -o -path ./.e2e -prune -o -path ./projects/work -prune -o -path ./.claude/projects -prune -o`
	return s.home(t, `find . `+pruned+` -printf "%p %y %m %s\n" | sort; find . `+pruned+` -type f -exec sha256sum {} + | sort`)
}

// removeAgents removes box, as remove does, and checks Claude's settings
// there are byte for byte as before add, and the rest of the home as it
// was, no attn and no tmux left running.
func (s *sshBox) removeAgents(t *testing.T, before, settings string) {
	t.Helper()
	if out, code := s.attn(t, "host", "remove", "box", "--yes"); code != 0 || !strings.Contains(out, "box: attn's hooks taken out of /home/dev/.claude/settings.json") {
		t.Fatalf("attn host remove: exit %d\n%s", code, out)
	}
	if got := s.home(t, "cat ~/.claude/settings.json"); got != settings {
		t.Errorf("the settings after remove:\n%s\nwere\n%s", got, settings)
	}
	if got := s.agentsHomeListing(t); got != before {
		t.Errorf("the home outside ~/.attn changed:\n%s\nwas\n%s", got, before)
	}
	if got := s.home(t, "test -e ~/.attn && echo there; pgrep -u dev -x attn; pgrep -u dev -x tmux; true"); got != "" {
		t.Errorf("left on the host: %q", got)
	}
}

// holdsNoEmail checks the account's email never left the host: not in the
// daemon's log, attn.db or the host's node log.
func (s *sshBox) holdsNoEmail(t *testing.T) {
	t.Helper()
	for _, path := range []string{s.h.DaemonLog(), s.h.DB()} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), accountEmail) {
			t.Errorf("%s holds the account's email", filepath.Base(path))
		}
	}
	if strings.Contains(s.home(t, "cat ~/.attn/logs/node.log"), accountEmail) {
		t.Error("the node's log holds the account's email")
	}
}

// lastEnv is the environment the last fake session in workDir started in,
// as it noted it.
func (s *sshBox) lastEnv(t *testing.T) []string {
	t.Helper()
	var env []string
	if err := json.Unmarshal([]byte(s.home(t, "tail -n 1 "+workDir+"/envs")), &env); err != nil {
		t.Fatal(err)
	}
	return env
}

// withTerm is env with TERM term, its own TERM dropped.
func withTerm(env []string, term string) []string {
	return append(slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return strings.HasPrefix(kv, "TERM=") }), "TERM="+term)
}

// lookup is name's value in env.
func lookup(env []string, name string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}
	return ""
}

// oneSpace is s with each run of spaces one space, as columns of any width
// read.
func oneSpace(s string) string {
	for strings.Contains(s, "  ") {
		s = strings.ReplaceAll(s, "  ", " ")
	}
	return s
}

// The same under systemd: the unit names no SHELL, so the agent's login
// environment comes from dev's passwd entry; attn's tmux runs in a scope
// of its own, the node's cgroup holding the node alone; stopping the
// node's unit, its restart and an upgrade each leave the agent as it was;
// a process the agent left keeps that scope after its server ends, and
// the next server starts in another; and remove leaves no unit or scope of
// attn's, nor what the agent left.
func TestAgentsOnAnSSHHostUnderSystemd(t *testing.T) {
	arch := os.Getenv(sshSystemdEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux-systemd runs it, in a privileged container")
	}
	s := newAgentsBox(t, "systemd", arch)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks"); code != 0 || !strings.Contains(out, "kept by systemd (attn-node.service)") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	s.home(t, `echo `+loginCode+` | ~/.attn/bin/attn node sign-in claude >/dev/null`)
	waitUntil(t, "the node to see Claude signed in", func() bool {
		out, _ := s.attn(t, "host", "list")
		return strings.Contains(out, "signed in (claude.ai)")
	})
	out, code := s.attn(t, "new", "--host", "box", "--dir", workDir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host box: exit %d\n%s", code, out)
	}
	agent := awaitRows(t, s.bin, s.env, "the agent on box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID && a.PID > 0 })
	})[0]
	if env := s.lastEnv(t); !strings.Contains(lookup(env, "PATH"), "/home/dev/.local/bin") || lookup(env, loginMark) != "1" || lookup(env, macOnly) != "" {
		t.Errorf("the agent's environment there, its shell from passwd: %q", env)
	}
	first := s.tmuxScopes(t)
	if len(first) != 1 {
		t.Fatalf("attn's tmux in scopes %q, want one", first)
	}
	if procs := s.unitProcs(t); len(procs) != 1 || procs[0] != s.unitPID(t) {
		t.Errorf("the node's unit holds %q, want the node alone (%s)", procs, s.unitPID(t))
	}
	alive := func(when string) {
		t.Helper()
		if got := s.home(t, "kill -0 "+strconv.Itoa(agent.PID)+" && echo alive"); got != "alive\n" {
			t.Errorf("the agent %s: %q", when, got)
		}
	}
	s.home(t, "systemctl --user stop attn-node.service")
	alive("with the node's unit stopped")
	s.connectedOn(t, s.linux)
	s.home(t, "systemctl --user restart attn-node.service")
	alive("after the node's unit restarted")
	s.connectedOn(t, s.linux)
	s.build(t, "e2e-ssh-2", "2026-11-17T11:00:00Z")
	s.attn(t, "host", "list")
	s.connectedOn(t, s.linux)
	alive("after an upgrade")
	if a := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Activity != model.ActivityUnknown }); a.PID != agent.PID {
		t.Errorf("the agent after an upgrade: %+v", a)
	}

	// A process an agent left running keeps its server's scope once the
	// server ends; the next server starts in a scope of its own.
	s.home(t, `"$(head -n 1 ~/.attn/tmux/binary)" -S ~/.attn/tmux/sock run-shell -b "setsid nohup sleep 600 >/dev/null 2>&1 &"`)
	waitUntil(t, "the agent's leftover to start", func() bool { return s.home(t, "pgrep -u dev -x sleep || true") != "" })
	s.endAgent(t, agent.ID)
	if got := s.tmuxScopes(t); !slices.Equal(got, first) {
		t.Errorf("with the server ended, scopes %q; want %q, its leftover in it", got, first)
	}
	out, code = s.attn(t, "new", "--host", "box", "--dir", workDir, "--json")
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host box with the last server's scope kept: exit %d\n%s", code, out)
	}
	next := awaitRows(t, s.bin, s.env, "the next agent on box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID && a.PID > 0 })
	})[0]
	if got := s.tmuxScopes(t); len(got) != 2 || !slices.Contains(got, first[0]) {
		t.Errorf("the next server's scopes %q; want %s and one of its own", got, first[0])
	}
	s.endAgent(t, next.ID)
	s.removeAgents(t, before, settings)
	if got := s.home(t, "systemctl --user list-units --all --no-legend 'attn-*'; pgrep -u dev -x sleep; true"); got != "" {
		t.Errorf("units of attn's, or what its agents left, left: %q", got)
	}
}

// endAgent has agent id's Claude exit, and waits for attn's tmux there to
// end, hosting nothing.
func (s *sshBox) endAgent(t *testing.T, id string) {
	t.Helper()
	s.attn(t, "reply", id, "/exit", "--command")
	s.awaitAgent(t, id, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
}

// tmuxScopes is the name of each active scope of attn's tmux servers.
func (s *sshBox) tmuxScopes(t *testing.T) []string {
	t.Helper()
	var names []string
	for line := range strings.Lines(s.home(t, `systemctl --user list-units --no-legend --plain --state=active "attn-tmux-*.scope"`)) {
		if f := strings.Fields(line); len(f) > 0 {
			names = append(names, f[0])
		}
	}
	return names
}

// unitProcs is each process in the node's unit's cgroup.
func (s *sshBox) unitProcs(t *testing.T) []string {
	t.Helper()
	return strings.Fields(s.home(t, `cat "/sys/fs/cgroup$(systemctl --user show attn-node.service -p ControlGroup --value)/cgroup.procs"`))
}

// On a host with Ubuntu's tmux 3.4 alone, the doctor names it and the fix,
// and attn new is refused saying why, nothing left running or recorded
// live.
func TestAHostWithOldTmux(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newSSHBoxWith(t, "plain", arch, linuxClaude(t, arch))
	s.box.run(t, "sh", "-c", `install -d -o dev -g dev /home/dev/.local/bin /home/dev/.e2e/hosted && `+
		`chown dev:dev /home/dev/.local /home/dev/.local/share /home/dev/.local/share/claude /home/dev/.local/share/claude/versions && `+
		`ln -s `+claudeAt+` /home/dev/.local/bin/claude && echo "[]" > /home/dev/.e2e/agents.json && `+
		`printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}' > /home/dev/.e2e/auth.json && chown -R dev:dev /home/dev/.e2e && `+
		`printf '%s\n' 'export PATH="$HOME/.local/bin:$PATH"' >> /home/dev/.bashrc`)
	s.home(t, "mkdir -p "+workDir)
	out, code := s.attn(t, "host", "add", "box", "ssh", "box")
	if want := "✗ tmux /usr/bin/tmux is tmux 3.4: attn starts agents in tmux 3.5 or later: put one on the login PATH, which attn tries in order"; code != 0 ||
		!strings.Contains(oneSpace(out), want) {
		t.Fatalf("attn host add: exit %d, no %q in\n%s", code, want, out)
	}
	waitUntil(t, "the node to see Claude signed in", func() bool {
		out, _ := s.attn(t, "host", "list")
		return strings.Contains(out, "signed in (claude.ai)")
	})
	if out, code := s.attn(t, "new", "--host", "box", "--dir", workDir); code == 0 || !strings.Contains(out, "tmux is too old: /usr/bin/tmux is tmux 3.4") {
		t.Errorf("attn new on 3.4 alone: exit %d\n%s", code, out)
	}
	if got := s.home(t, "pgrep -u dev -x tmux; ls ~/.e2e/hosted; true"); got != "" {
		t.Errorf("left running: %q", got)
	}
	if rows := degradedRows(t, s.bin, s.env); len(rows) != 0 {
		t.Errorf("on the board: %+v", rows)
	}
	s.remove(t, s.homeListing(t))
}
