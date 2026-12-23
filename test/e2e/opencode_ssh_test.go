//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"

	"github.com/samsar/attn/internal/model"
)

// OpenCode on the agents container, taken there from this Mac alone, as
// Claude is: attn host add puts Claude's hooks in where OpenCode isn't
// installed yet; attn new says how it gets there; installed since, the node
// finds it, asking which accounts it has connected without starting its
// server or making it a database. N in Hosts then picks it with shift+tab,
// saying before Enter that attn's plugin goes in; the agent starts in the
// login shell's environment there, works and is done on the board as its
// plugin says; done stops the turn in OpenCode's server there and ends it, and
// u resumes it on its session. With no model to run, a start names the
// command that connects an account, whose name never leaves the host; and
// attn host remove leaves OpenCode's config as it was.
func TestOpenCodeOnAnSSHHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newAgentsBox(t, "agents", arch)
	s.takesOpenCode(t)
	// The home as it is with OpenCode installed, which it isn't yet.
	const installed, aside = hostOCAt, "~/" + hostState + "/opencode-aside"
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	s.home(t, "mv "+installed+" "+aside)

	// 1. add --hooks, no OpenCode there: Claude's alone. A start says how it
	// gets there.
	out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks")
	if code != 0 || !strings.Contains(oneSpace(out), "✓ opencode not on the login PATH") {
		t.Fatalf("attn host add --hooks: exit %d\n%s", code, out)
	}
	start := []string{"new", "--host", "box", "--harness", "opencode", "--dir", workDir}
	if out, code := s.attn(t, start...); code == 0 || !strings.Contains(out, "OpenCode isn't on box's login PATH: install it there (https://opencode.ai)") {
		t.Errorf("attn new where it isn't installed: exit %d\n%s", code, out)
	}

	// 2. Installed since, as its installer does: the node finds it, and asks
	// which accounts it has.
	s.home(t, "mv "+aside+" "+installed)
	says := func(what, words string) {
		t.Helper()
		waitUntil(t, what, func() bool {
			out, _ := s.attn(t, "host", "list")
			return strings.Contains(out, "box: OpenCode "+hostOCVersion+" · "+words)
		})
	}
	says("the node to find OpenCode", "no account connected")
	if asked := jsonLines[ocAsked](t, "asked", s.home(t, "cat "+ocState+"/asked")); slices.ContainsFunc(asked, func(a ocAsked) bool { return !a.Hushed || !a.InMemory }) {
		t.Errorf("asked %+v; want its plugin hushed and no database made", asked)
	}
	if got := s.home(t, "ls ~/.local/share/opencode "+ocState+"/service 2>/dev/null; pgrep -u dev -x opencode; true"); got != "" {
		t.Errorf("asking left %q", got)
	}

	// 3. N on box: the picker, shift+tab, and Enter puts attn's plugin in and
	// opens the agent.
	b := runOn(t, exec.Command(s.bin), withTerm(s.env, "xterm-256color"), vt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	b.send(t, "3")
	b.waitRow(t, "box", "connected")
	b.send(t, "j")
	b.waitFor(t, "box selected", showsAll("▌ box connected"))
	b.send(t, "N")
	b.waitFor(t, "the picker on box", showsAll("New agent on box Claude in attn's tmux"))
	b.send(t, "\x1b[Z")
	b.waitFor(t, "OpenCode picked", showsAll("New agent on box OpenCode in attn's tmux, opened here", "puts attn's plugin in OpenCode on box, which attn host remove takes out"))
	b.send(t, "~/projects/work\r")
	b.waitFor(t, "the agent's screen over ssh", showsAll("fake OpenCode on ses_"))
	if got := s.home(t, "cat ~/.config/opencode/plugins/attn/server.js"); !strings.Contains(got, `const attn = "/home/dev/.attn/bin/attn"`) {
		t.Errorf("the plugin there:\n%s", got)
	}
	tuis := func() []ocStart { return jsonLines[ocStart](t, "tuis", s.home(t, "cat "+ocState+"/tuis")) }
	first := tuis()
	if len(first) != 1 || len(first[0].Args) != 2 || first[0].Args[0] != "--session" || !ocSession.MatchString(first[0].Args[1]) ||
		first[0].Cwd != workDir || !first[0].TabsOff || !first[0].TMUX || !first[0].Login || first[0].Mac {
		t.Fatalf("the TUI there started as %+v", first)
	}
	session := first[0].Args[1]
	if got := jsonLines[ocService](t, "service", s.home(t, "cat "+ocState+"/service")); len(got) != 1 || got[0].TMUX || got[0].Attn {
		t.Errorf("opencode service start there: %+v, want once, with neither attn's tmux nor its variables", got)
	}

	// 4. It works, and is done, on the board.
	agent := func(what string, done func(model.Agent) bool) model.Agent {
		t.Helper()
		return awaitBoard(t, s.bin, s.env, what, func(on map[string]model.Agent) bool { a, ok := on[session]; return ok && done(a) })[session]
	}
	begun := agent("the agent on box", func(model.Agent) bool { return true })
	if begun.Host != "box" || !strings.HasPrefix(begun.RunID, "box/r-") || begun.Cwd != workDir || !begun.Hosted() {
		t.Errorf("the agent on box: %+v", begun)
	}
	b.send(t, "do it\r")
	agent("its turn to run", func(a model.Agent) bool { return a.Activity == model.ActivityRunning && a.Title == "e2e oc task" })
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", showsAll("▌ box connected"))
	finish := func() { s.home(t, "echo finish "+session+" > "+ocState+"/"+ocServerCtl) }
	finished := time.Now()
	finish()
	done := agent("its turn done", func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	if took := time.Since(finished); took > 5*time.Second {
		t.Errorf("its turn's end took %s to reach the board, by its plugin: %+v", took, done)
	}
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}

	// 5. done --end mid-turn stops the turn there, then its TUI; u resumes it.
	s.home(t, "echo prompt "+session+" "+workDir+" > "+ocState+"/"+ocServerCtl)
	agent("another turn to run", func(a model.Agent) bool { return a.Activity == model.ActivityRunning })
	if out, code := s.attn(t, "agent", "done", begun.ID, "--end"); code != 0 {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	ended := func(times int) {
		t.Helper()
		waitUntil(t, "its TUI there to end", func() bool {
			return strings.Count(s.home(t, "cat "+ocState+"/ends 2>/dev/null; true"), session) == times
		})
	}
	ended(1)
	if got := s.home(t, "cat "+ocState+"/api"); got != `["POST","/api/session/`+session+`/interrupt"]`+"\n" {
		t.Errorf("opencode api there: %q, want its turn interrupted once", got)
	}
	waitUntil(t, "resume to go", func() bool {
		out, code := s.attn(t, "agent", "resume", begun.ID)
		if code != 0 && !strings.Contains(out, "try again ") { // its TUI's end, or its turn's, not yet read here
			t.Fatalf("attn agent resume: exit %d\n%s", code, out)
		}
		return code == 0
	})
	agent("it back in attn's tmux", func(a model.Agent) bool {
		return a.ID == begun.ID && a.RunID != "" && a.RunID != begun.RunID && a.Activity != model.ActivityEnded
	})
	if all := tuis(); len(all) != 2 || !slices.Equal(all[1].Args, []string{"--session", session}) {
		t.Errorf("resumed there with %+v", all[1:])
	}

	// 6. With no model to run it is signed in first: the account it connects
	// is counted here, never named. A sign-in that fails has the node ask
	// again too.
	s.home(t, "touch "+ocState+"/"+ocNoModels)
	signIn := func(line string) error {
		t.Helper()
		a := runIn(t, exec.Command(s.bin, "host", "signin", "box", "--harness", "opencode"), withTerm(s.env, "xterm-256color"))
		a.waitFor(t, "OpenCode's own sign-in", showsAll("Which account?", "Paste your key >"))
		a.send(t, line+"\r")
		return a.exited(t)
	}
	if err := signIn("wrong"); err == nil {
		t.Error("attn host signin with a key that fails: exit 0")
	}
	says("no model to run there", "no account connected, and no model to run: attn host signin box --harness opencode")
	if out, code := s.attn(t, start...); code == 0 || !strings.Contains(out, "attn host signin box --harness opencode connects one") {
		t.Errorf("attn new with no model to run: exit %d\n%s", code, out)
	}
	if err := signIn(loginCode); err != nil {
		t.Errorf("attn host signin: %v", err)
	}
	if got := jsonLines[ocService](t, "login", s.home(t, "cat "+ocState+"/login")); len(got) != 2 || slices.ContainsFunc(got, func(l ocService) bool { return l.TMUX || l.Attn }) {
		t.Errorf("OpenCode's own sign-in there: %+v, want twice, with none of attn's variables", got)
	}
	says("the account connected", "1 account connected (anthropic)")
	out, code = s.attn(t, "doctor", "--host", "box")
	if !strings.Contains(oneSpace(out), "✓ opencode opencode "+hostOCVersion+" at /home/dev/.local/bin/opencode; 1 account connected (anthropic); attn's plugin in it") {
		t.Errorf("attn doctor --host box: exit %d\n%s", code, out)
	}
	s.holdsNoEmail(t)
	if out, _ := s.attn(t, "host", "list", "--json"); strings.Contains(out, accountEmail) {
		t.Error("GET /v1/hosts names the account")
	}

	// 7. remove, once it has ended: OpenCode's config as it was, its data and
	// its server its own.
	s.attn(t, "agent", "done", begun.ID)
	ended(2)
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
	s.logsHoldNoSecrets(t)
	s.removeAgents(t, before, settings)
	if got := s.home(t, "ls ~/.local/share/opencode/opencode.db; pgrep -u dev -x opencode >/dev/null && echo its server runs"); !strings.HasSuffix(got, "its server runs\n") {
		t.Errorf("OpenCode's own after remove: %q", got)
	}
}

// hostOCAt is where OpenCode is on a host, on its login PATH.
const hostOCAt = "~/.local/bin/opencode"

// takesOpenCode has this Mac take OpenCode's agents, with none of its own
// opencode in the daemon's reach, and puts the fake one on the host, with a
// config of yours.
func (s *sshBox) takesOpenCode(t *testing.T) {
	t.Helper()
	none := t.TempDir()
	s.env = append(s.env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "ATTN_OPENCODE_BIN="+filepath.Join(none, "opencode"))
	guardOpenCode(t, s.env[len(s.env)-2:], none)
	if err := os.WriteFile(s.h.Config(), []byte("harnesses:\n  opencode:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join("..", "..", "internal", "adapter", "opencode", "testdata", "schema-2.4.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	s.box.write(t, "/home/dev/"+ocState+"/schema.sql", string(schema))
	s.box.run(t, "chown", "-R", "dev:dev", "/home/dev/"+ocState)
	s.home(t, `mkdir -p ~/.config/opencode && echo '{"theme": "nord"}' > ~/.config/opencode/opencode.jsonc; cp `+claudeAt+" "+hostOCAt)
}

// Under systemd, OpenCode's shared server, which its first agent starts, is
// in a scope of its own with nothing of attn's in its environment: the
// node's unit stopped, restarted and upgraded, and attn removed from the
// host, each leave it running, your own sessions there with it.
func TestOpenCodeOnAnSSHHostUnderSystemd(t *testing.T) {
	arch := os.Getenv(sshSystemdEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux-systemd runs it, in a privileged container")
	}
	s := newAgentsBox(t, "systemd", arch)
	s.takesOpenCode(t)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks"); code != 0 || !strings.Contains(out, "kept by systemd (attn-node.service)") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	waitUntil(t, "the node to find OpenCode", func() bool {
		out, _ := s.attn(t, "host", "list")
		return strings.Contains(out, "box: OpenCode "+hostOCVersion+" · no account connected")
	})
	out, code := s.attn(t, "new", "--host", "box", "--harness", "opencode", "--dir", workDir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host box --harness opencode: exit %d\n%s", code, out)
	}
	agent := awaitRows(t, s.bin, s.env, "the agent on box", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID })
	})[0]

	server := strings.TrimSpace(s.home(t, "pgrep -u dev -f '[o]pencode serve'"))
	if server == "" || strings.Contains(server, "\n") {
		t.Fatalf("OpenCode's servers there: %q, want one", server)
	}
	if procs := s.unitProcs(t); len(procs) != 1 || procs[0] != s.unitPID(t) {
		t.Errorf("the node's unit holds %q, want the node alone (%s)", procs, s.unitPID(t))
	}
	if got := s.home(t, "cat /proc/"+server+"/cgroup"); !strings.Contains(got, "/attn-opencode-") || !strings.HasSuffix(strings.TrimSpace(got), ".scope") {
		t.Errorf("its server's cgroup: %q, want a scope of its own", got)
	}
	if got := s.home(t, "tr '\\0' '\\n' < /proc/"+server+"/environ | grep -E '^(TMUX|ATTN_)'; true"); got != "" {
		t.Errorf("its server's environment holds attn's: %q", got)
	}
	alive := func(when string) {
		t.Helper()
		if got := s.home(t, "pgrep -u dev -f '[o]pencode serve'; true"); strings.TrimSpace(got) != server {
			t.Errorf("OpenCode's server %s: %q, was %s", when, got, server)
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
	if a := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Activity != model.ActivityUnknown }); a.RunID != agent.RunID || a.Activity == model.ActivityEnded {
		t.Errorf("the agent after an upgrade: %+v", a)
	}

	if out, code := s.attn(t, "agent", "done", agent.ID, "--end"); code != 0 {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
	s.removeAgents(t, before, settings)
	alive("after attn host remove")
	if got := strings.Fields(s.home(t, "systemctl --user list-units --all --no-legend --plain 'attn-*'")); len(got) == 0 || !strings.HasPrefix(got[0], "attn-opencode-") || strings.Count(strings.Join(got, " "), ".scope ") > 1 {
		t.Errorf("units left: %q, want OpenCode's server's scope alone", got)
	}
}
