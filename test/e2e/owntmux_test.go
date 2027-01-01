//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// ownTmux is where a host's tmux of attn's own is, under its attn home.
var ownTmux = regexp.MustCompile(`^/tmux/own/3\.8a-[0-9a-f]{12}/tmux$`)

// shiftEnter is shift+enter as a terminal that tells modified keys apart
// sends it, which the fake claude shows less its escape.
const shiftEnter = "\x1b[13;2u"

// On a host with Ubuntu's tmux 3.4 alone, attn starts agents in a tmux of
// its own: attn host add, attn host list and /v1/hosts name it and why; an
// agent starts in it, its PATH without it and the system's left as it was;
// Enter shows the agent where the host knows nothing of the terminal, its
// keys reaching it, shift+enter too; replies are typed. The system's
// upgraded past 3.5 meanwhile, and attn itself, the running server keeps
// to the tmux that started it. attn host remove leaves nothing of it.
func TestAgentsInAttnsOwnTmux(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newSSHBoxWith(t, "plain", arch, linuxClaude(t, arch))
	s.box.run(t, "sh", "-c", `install -d -o dev -g dev /home/dev/.local/bin /home/dev/.e2e/hosted /home/dev/.claude && `+
		`chown dev:dev /home/dev/.local /home/dev/.local/share /home/dev/.local/share/claude /home/dev/.local/share/claude/versions && `+
		`ln -s `+claudeAt+` /home/dev/.local/bin/claude && echo "[]" > /home/dev/.e2e/agents.json && `+
		`printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}' > /home/dev/.e2e/auth.json && `+
		`printf '%s\n' '{"theme": "dark"}' > /home/dev/.claude/settings.json && chown -R dev:dev /home/dev/.e2e /home/dev/.claude && `+
		`printf '%s\n' 'export PATH="$HOME/.local/bin:$PATH"' >> /home/dev/.bashrc`)
	s.home(t, "mkdir -p "+workDir)
	before, settings, system := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json"), s.home(t, "sha256sum /usr/bin/tmux")

	out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks")
	for _, want := range []string{
		"✓ tmux /usr/bin/tmux, not used: /usr/bin/tmux is tmux 3.4\n",
		"✓ tmux tmux 3.8a, attn's own: the system's 3.4 is too old; attn starts agents with it, replies included\n",
	} {
		if code != 0 || !strings.Contains(oneSpace(out), want) {
			t.Fatalf("attn host add: exit %d, no %q in\n%s", code, want, out)
		}
	}
	waitUntil(t, "the node to see Claude signed in", func() bool {
		out, _ := s.attn(t, "host", "list")
		return strings.Contains(out, "signed in (claude.ai)")
	})
	if out, _ := s.attn(t, "host", "list"); !strings.Contains(out, " · tmux 3.8a, attn's own: the system's 3.4 is too old\n") {
		t.Errorf("attn host list:\n%s", out)
	}
	mine := model.HostTmux{Version: "3.8a", Starts: true, Own: "the system's 3.4 is too old"}
	if h := hostNamed(t, s.bin, s.env, "box", model.HostConnected); h.Tmux == nil || *h.Tmux != mine {
		t.Errorf("/v1/hosts' tmux: %+v", h.Tmux)
	}

	agent := s.newAgent(t)
	recorded := strings.TrimSpace(s.home(t, "cat ~/.attn/tmux/binary"))
	if !ownTmux.MatchString(strings.TrimPrefix(recorded, "/home/dev/.attn")) {
		t.Errorf("the server's tmux is %q", recorded)
	}
	server := func() string {
		t.Helper()
		return strings.TrimSpace(s.home(t, `for p in $(pgrep -u dev tmux); do readlink /proc/$p/exe; done`))
	}
	if got := server(); got != recorded {
		t.Errorf("the server runs %q, recorded as %s", got, recorded)
	}
	if path := lookup(s.lastEnv(t), "PATH"); strings.Contains(path, ".attn") {
		t.Errorf("the agent's PATH there: %q", path)
	}

	// Enter, in a terminal the host knows nothing of.
	a := attachIn(t, s.bin, withTerm(s.env, "xterm-attn-e2e"), agent.ID)
	a.waitFor(t, "the agent's screen", func(screen string) bool { return strings.Contains(screen, hostedMark) })
	if !a.wrote("no terminfo for TERM=xterm-attn-e2e; attaching as xterm-256color") {
		t.Error("an unknown TERM: attn attach there didn't say it fell back")
	}
	a.send(t, "one"+shiftEnter+"two")
	a.waitFor(t, "shift+enter told from enter", func(screen string) bool { return strings.Contains(screen, "TYPED[one[13;2utwo]") })
	// The turn before is done too: what ends each turn is an end later than the last.
	last := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	turnOver := func() {
		t.Helper()
		last = awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool {
			return !a.Attached && a.Because == model.BecauseTurnDone && a.Since.After(last.Since)
		})
	}
	a.send(t, "\r")
	a.send(t, "\x1c")
	if err := a.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	turnOver()
	if out, code := s.attn(t, "reply", agent.ID, "hello"); code != 0 {
		t.Errorf("attn reply: exit %d\n%s", code, out)
	}
	turnOver()

	// The system's tmux upgraded, then attn: the server as it was.
	s.box.run(t, "sh", "-c", `printf '%s\n' '#!/bin/sh' 'echo "tmux 3.9"' > /usr/local/bin/tmux && chmod 755 /usr/local/bin/tmux`)
	s.build(t, "e2e-ssh-2", "2026-12-14T11:00:00Z")
	s.attn(t, "host", "list")
	s.connectedOn(t, s.linux)
	if h := hostNamed(t, s.bin, s.env, "box", model.HostConnected); h.Tmux == nil || *h.Tmux != (model.HostTmux{Version: "3.9", Starts: true}) {
		t.Errorf("/v1/hosts' tmux, the system's upgraded: %+v", h.Tmux)
	}
	a = attachIn(t, s.bin, withTerm(s.env, "xterm-256color"), agent.ID)
	a.waitFor(t, "the agent's screen after the upgrades", func(screen string) bool { return strings.Contains(screen, hostedMark) })
	a.send(t, "\x1c")
	if err := a.exited(t); err != nil {
		t.Errorf("detached after the upgrades: %v", err)
	}
	if got, again := server(), strings.TrimSpace(s.home(t, "cat ~/.attn/tmux/binary")); got != recorded || again != recorded {
		t.Errorf("after the upgrades the server runs %q, recorded as %q; was %s", got, again, recorded)
	}
	s.box.run(t, "rm", "/usr/local/bin/tmux")

	if out, code := s.attn(t, "host", "remove", "box", "--yes"); code == 0 || !strings.Contains(out, "holds 1 session") {
		t.Errorf("remove while the agent runs: exit %d\n%s", code, out)
	}
	awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return !a.Attached })
	s.attn(t, "reply", agent.ID, "/exit", "--command")
	s.awaitAgent(t, agent.ID, func(a model.Agent) bool { return a.Activity == model.ActivityEnded })
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return server() == "" })
	s.logsHoldNoSecrets(t)
	s.removeAgents(t, before, settings)
	if got := s.home(t, "sha256sum /usr/bin/tmux"); got != system {
		t.Errorf("the system's tmux is %q, was %q", got, system)
	}
}

// newAgent starts an agent on box, in workDir, and is it on the board.
func (s *sshBox) newAgent(t *testing.T) model.Agent {
	t.Helper()
	return newAgentOn(t, s.bin, s.env, workDir)
}

// newAgentOn starts an agent on the host box, in dir, and is it on the
// board.
func newAgentOn(t *testing.T, bin string, env []string, dir string) model.Agent {
	t.Helper()
	out, code := attn(t, bin, env, "new", "--host", "box", "--dir", dir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "box/r-") {
		t.Fatalf("attn new --host box: exit %d\n%s", code, out)
	}
	rows := awaitRows(t, bin, env, "the agent on box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })
	})
	return rows[slices.IndexFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })]
}

// A host with no tmux, no terminfo database and no locale, reached by its
// command as an account /etc/passwd lacks (docker exec --user): attn
// starts an agent in its own tmux, the board shows it, and its terminal
// there draws it and takes keys.
func TestABareHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("no Docker on PATH")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, builds := buildAttn(t), t.TempDir()
	buildForLinux(t, arch, filepath.Join(builds, "attn"), "build", "-o")
	box := &container{docker: docker, name: "attn-test-bare-" + strings.ToLower(filepath.Base(shortHome(t).Path))}
	const (
		userHome = "/srv/me"
		dir      = userHome + "/work"
	)
	if out, err := exec.CommandContext(t.Context(), docker, "run", "-d", "--rm", "--init", "--platform", "linux/"+arch, "--name", box.name,
		"--mount", "type=bind,src="+builds+",dst="+inBuilds+",readonly",
		"--mount", "type=bind,src="+linuxClaude(t, arch)+",dst=/usr/local/bin/claude,readonly",
		sshImage+":plain-"+arch, "sleep", "infinity").CombinedOutput(); err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() { box.stop(t) })
	box.run(t, "sh", "-c", `rm -rf /usr/bin/tmux /etc/terminfo /lib/terminfo /usr/share/terminfo /usr/lib/locale && `+
		`mkdir -p `+dir+` `+userHome+`/.e2e/hosted && echo "[]" > `+userHome+`/.e2e/agents.json && `+
		`printf '%s' '{"loggedIn":true,"authMethod":"claude.ai"}' > `+userHome+`/.e2e/auth.json && chown -R 12345:12345 `+userHome)
	as := []string{"--user", "12345:12345", "-e", "HOME=" + userHome, "-e", "SHELL=/bin/sh", "-e", "ATTN_HOME=" + userHome + "/.attn"}

	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	writeConfig(t, h, map[string][]string{"box": slices.Concat([]string{docker, "exec", "-i"}, as, []string{box.name, inBuilds + "/attn", "node", "dial-stdio"})})
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	waitUntil(t, "the node to see Claude signed in", func() bool {
		h := hostNamed(t, bin, env, "box", model.HostConnected)
		return len(h.Harnesses) == 1 && h.Harnesses[0].SignedIn != nil && *h.Harnesses[0].SignedIn
	})
	if h := hostNamed(t, bin, env, "box", model.HostConnected); h.Tmux == nil || *h.Tmux != (model.HostTmux{Version: "3.8a", Starts: true, Own: "the system has none"}) {
		t.Errorf("/v1/hosts' tmux: %+v", h.Tmux)
	}
	if n := strings.TrimSpace(box.run(t, "sh", "-c", "getent passwd 12345 || echo none")); n != "none" {
		t.Fatalf("the account has an entry: %q", n)
	}
	agent := newAgentOn(t, bin, env, dir)
	run := strings.TrimPrefix(agent.RunID, "box/")

	// Its terminal, there.
	there := slices.Concat([]string{"exec", "-it"}, as, []string{"-e", "TERM=xterm-ghostty", box.name, inBuilds + "/attn", "attach", run})
	a := runIn(t, exec.Command(docker, there...), withTerm(env, "xterm-256color"))
	a.waitFor(t, "the agent's screen", func(screen string) bool { return strings.Contains(screen, hostedMark) })
	a.send(t, "one"+shiftEnter+"two")
	a.waitFor(t, "shift+enter told from enter", func(screen string) bool { return strings.Contains(screen, "TYPED[one[13;2utwo]") })
	a.send(t, "\x1c")
	if err := a.exited(t); err != nil {
		t.Errorf("detached: %v\n%s", err, a.written())
	}
	if got := strings.TrimSpace(box.run(t, "sh", "-c", "cat "+userHome+"/.attn/tmux/binary")); !ownTmux.MatchString(strings.TrimPrefix(got, userHome+"/.attn")) {
		t.Errorf("the server's tmux is %q", got)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}
