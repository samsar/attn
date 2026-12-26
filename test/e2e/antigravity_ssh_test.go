//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

const agyLinkAt = "~/.local/bin/agy"

// Antigravity on the agents container, taken there from this Mac alone. Installed after
// attn host add, the node finds it, and says that it isn't signed in, having begun no
// sign-in. attn host signin signs it in, in agy's file there, where every agy that attn
// starts then looks; signed in, it asks first, saying that a new sign-in may end the one
// it has, or, told --if-needed, begins none. An agent there asks whether you trust its
// folder, which Enter answers over ssh; it goes on as the node is killed; ended, u has it
// back on its conversation, but not while another agy there has that, which u names; and
// lost with attn's tmux there, its card says so, and u has it back. No two agys come to
// one conversation in all that. attn puts nothing of its own in agy's home, and neither
// the account nor the conversation is in a log.
func TestAntigravityOnAnSSHHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newAgentsBox(t, "agents", arch)
	s.takesAntigravity(t)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	s.home(t, "rm "+agyLinkAt)

	// 1. add --hooks, no agy there. A start says how it gets there.
	out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks")
	if code != 0 || !strings.Contains(oneSpace(out), "✓ antigravity Antigravity · not installed") || strings.Contains(out, "didn't all go in") {
		t.Fatalf("attn host add --hooks: exit %d\n%s", code, out)
	}
	s.home(t, "echo "+loginCode+" | ~/.attn/bin/attn node sign-in claude >/dev/null")
	start := []string{"new", "--host", "box", "--harness", "antigravity", "--dir", workDir}
	if out, code := s.attn(t, start...); code == 0 || !strings.Contains(out, "Antigravity isn't on box's login PATH: install it there (https://") {
		t.Errorf("attn new where it isn't installed: exit %d\n%s", code, out)
	}

	// 2. Installed since, signed out, which its doctor only warns of beside a Claude that
	// can run. It was asked both ways, and no sign-in was begun.
	s.home(t, "ln -s ~/"+hostAgyAt+" "+agyLinkAt)
	says := func(what, words string) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
			out, _ := s.attn(t, "host", "list")
			if strings.Contains(out, "box: Antigravity "+agyVersion+" · "+words) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no %q in\n%s", what, words, out)
			}
		}
	}
	const signIn = "attn host signin box --harness antigravity"
	says("the node to find agy", "not signed in: "+signIn)
	doctor := func(want string) {
		t.Helper()
		if out, code := s.attn(t, "doctor", "--host", "box"); code != 0 || !strings.Contains(oneSpace(out), want) {
			t.Errorf("attn doctor --host box: exit %d, no %q in\n%s", code, want, out)
		}
	}
	const goesIn = " · attn's plugin goes in as an agent starts"
	doctor("! antigravity at /home/dev/.local/bin/agy · not signed in: " + signIn + goesIn)
	signsIn := func() (n int) {
		t.Helper()
		ways := map[bool]bool{}
		for _, l := range jsonLines[agyLogin](t, agyLogins, s.home(t, "cat ~/"+agyState+"/"+agyLogins)) {
			if !slices.Contains(l.Args, "--status") {
				n++
			}
			ways[l.InFile] = true
		}
		if len(ways) != 2 {
			t.Errorf("agy was asked in its file alone, or never: %v", ways)
		}
		return n
	}
	if n := signsIn(); n != 0 {
		t.Errorf("attn began %d sign-ins by itself", n)
	}
	if out, code := s.attn(t, start...); code == 0 || !strings.Contains(out, signIn) {
		t.Errorf("attn new signed out: exit %d\n%s", code, out)
	}

	// 3. The sign-in, by a code you paste; then one more, which asks first.
	signin := func(more ...string) *attached {
		t.Helper()
		return runIn(t, exec.Command(s.bin, append([]string{"host", "signin", "box", "--harness", "antigravity"}, more...)...), withTerm(s.env, "xterm-256color"))
	}
	a := signin()
	a.waitFor(t, "agy's own sign-in", showsAll(agyLink, "Paste the code here:"))
	a.send(t, agyCode+"\r")
	if err := a.exited(t); err != nil || a.wrote("[y/N]") {
		t.Fatalf("attn host signin: %v\n%s", err, a.written())
	}
	says("the node to ask again", "signed in\n")
	doctor("✓ antigravity at /home/dev/.local/bin/agy · signed in" + goesIn)
	a = signin()
	a.waitFor(t, "the question", showsAll("Antigravity is signed in here, and a new sign-in may end that one as it begins", "Go on? [y/N]"))
	a.send(t, "n\r")
	if err := a.exited(t); err == nil || !a.wrote("Nothing changed.") || signsIn() != 1 {
		t.Errorf("attn host signin, answered no: %v, %d sign-ins\n%s", err, signsIn(), a.written())
	}
	a = signin("--if-needed")
	if err := a.exited(t); err == nil || !a.wrote("Antigravity is signed in here.") || a.wrote("[y/N]") || signsIn() != 1 {
		t.Errorf("attn host signin --if-needed, signed in: %v, %d sign-ins\n%s", err, signsIn(), a.written())
	}

	// 4. An agent, with attn's plugin put in first, which asks whether you trust the
	// folder, and Enter on it.
	const task = "e2e host task"
	out, code = s.attn(t, append(start, "--hooks", "--json", "--", "-i", task)...)
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "box/r-") {
		t.Fatalf("attn new --host box --harness antigravity: exit %d\n%s", code, out)
	}
	var id string
	awaitRows(t, s.bin, s.env, "the agent on box", func(rows []model.Agent) bool {
		i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID && a.PID != 0 })
		if i >= 0 {
			id = rows[i].ID
		}
		return i >= 0
	})
	agent := func(done func(model.Agent) bool) model.Agent { t.Helper(); return awaitRow(t, s.bin, s.env, id, done) }
	begun := agent(isTurnDone)
	if begun.Harness != model.HarnessAntigravity || begun.Host != "box" || begun.Cwd != workDir || begun.SessionID != "" || begun.State != model.StateNeedsYou {
		t.Errorf("as it asks: %+v", begun)
	}
	first := s.agyStarts(t)
	if len(first) != 1 || first[0].PID != begun.PID || first[0].Dir != workDir || !slices.Equal(first[0].Args, []string{"--no-server", "-i", task}) ||
		!first[0].InFile || !first[0].Login || first[0].Mac || len(first[0].Session) != 0 {
		t.Fatalf("agy there started as %+v", first)
	}
	a = attachIn(t, s.bin, withTerm(s.env, "xterm-256color"), id)
	a.waitFor(t, "its question over ssh", showsAll("Do you trust the contents of this folder?"))
	a.send(t, "\x1c")
	if err := a.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	s.tellAgy(t, begun.PID, "trust")
	on := agent(func(a model.Agent) bool { return isRunning(a) && a.SessionID != "" }).SessionID
	s.tellAgy(t, begun.PID, "stop")
	if done := agent(isTurnDone); done.HeardAt.IsZero() {
		t.Errorf("no hook of its was heard: %+v", done)
	}
	if out, code := s.attn(t, "agent", "log", id); code != 0 || !strings.Contains(out, task) {
		t.Errorf("attn agent log: exit %d\n%s", code, out)
	}
	const reply = "e2e reply over ssh"
	if out, code := s.attn(t, "reply", id, reply); code != 0 || !strings.Contains(out, "✓ delivered  Antigravity took the reply") {
		t.Errorf("attn reply: exit %d\n%s", code, out)
	}
	s.tellAgy(t, begun.PID, "stop")
	agent(isTurnDone)
	if out, code := s.attn(t, "agent", "log", id); code != 0 || strings.Count(out, reply) != 1 {
		t.Errorf("attn agent log after the reply: exit %d\n%s", code, out)
	}

	// 5. The node killed: the next one finds it as it was.
	const node = `pgrep -f "attn node [s]erve" || true`
	was := s.home(t, node)
	s.home(t, `pkill -KILL -f "attn node [s]erve"`)
	waitUntil(t, "another node there", func() bool { now := s.home(t, node); return now != "" && now != was })
	s.connectedOn(t, s.linux)
	if now := agent(isTurnDone); now.RunID != begun.RunID || now.PID != begun.PID || now.SessionID != on {
		t.Errorf("with the node there begun again: %+v; was %+v", now, begun)
	}

	// 6. Ended, and back with u; but not while agy's shared server has the conversation.
	end := func(pid int) {
		t.Helper()
		if out, code := s.attn(t, "agent", "done", id, "--end"); code != 0 || !strings.Contains(out, "attn is ending its Antigravity") {
			t.Errorf("attn agent done: exit %d\n%s", code, out)
		}
		s.gone(t, "its agy to exit", pid)
	}
	resume := func() (out string, code int) {
		t.Helper()
		waitUntil(t, "an answer to resume", func() bool {
			out, code = s.attn(t, "agent", "resume", id)
			return code == 0 || !strings.Contains(out, "try again ")
		})
		return out, code
	}
	// back waits for a run of it other than run, on its conversation.
	back := func(run string) model.Agent {
		t.Helper()
		now := agent(func(a model.Agent) bool { return a.RunID != "" && a.RunID != run && a.PID != 0 })
		starts := s.agyStarts(t)
		last := starts[len(starts)-1]
		if last.PID != now.PID || len(last.Args) < 3 || !slices.Equal(last.Args[:3], []string{"--conversation", on, "--no-server"}) || !last.InFile || last.Dir != workDir {
			t.Fatalf("back: %+v\nwith %+v", now, last)
		}
		return now
	}
	end(begun.PID)
	const server, serves = "~/" + agyState + "/server", `pgrep -f "agy [s]erver start" || true`
	s.home(t, "mkfifo "+server+" && cd "+workDir+" && ("+hooksEnv+"="+server+" "+acksEnv+"="+server+".acks setsid "+agyLinkAt+" server start </dev/null >/dev/null 2>&1 &)")
	s.home(t, "echo 'open "+on+"' > "+server)
	waitUntil(t, "the server to have the conversation", func() bool {
		return strings.Contains(s.home(t, "cat "+server+".acks 2>/dev/null || true"), "open exit=<nil>")
	})
	if out, code := resume(); code == 0 || !strings.Contains(out, "its conversation is open in another process: in Antigravity's shared server") || strings.Contains(out, on) || len(s.agyStarts(t)) != 1 {
		t.Errorf("attn agent resume, its conversation open elsewhere: exit %d\n%s", code, out)
	}
	s.home(t, `pkill -TERM -f "agy [s]erver start"`)
	waitUntil(t, "the server to exit", func() bool { return s.home(t, serves) == "" })
	if out, code := resume(); code != 0 {
		t.Fatalf("attn agent resume, once it is free: exit %d\n%s", code, out)
	}
	again := back(begun.RunID)

	// 7. Lost with attn's tmux there: its card says so, and u has it back.
	s.home(t, `"$(head -n 1 ~/.attn/tmux/binary)" -S ~/.attn/tmux/sock kill-server`)
	if lost := agent(func(a model.Agent) bool { return strings.HasPrefix(a.Detail, "lost with") }); lost.Detail != "lost with attn's tmux on box: u resumes it there" || lost.State != model.StateNeedsYou {
		t.Errorf("lost there: %+v", lost)
	}
	if out, code := resume(); code != 0 {
		t.Fatalf("attn agent resume of one lost there: exit %d\n%s", code, out)
	}
	last := back(again.RunID)

	// 8. What attn keeps and leaves.
	if got := s.home(t, "ls ~/"+agyState+"/"+agyTwice+" 2>/dev/null || true"); got != "" {
		t.Errorf("two agys came to one conversation: %q", got)
	}
	daemonLog, err := os.ReadFile(s.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	db, err := os.ReadFile(s.h.DB())
	if err != nil {
		t.Fatal(err)
	}
	for _, log := range []string{string(daemonLog), s.home(t, "cat ~/.attn/logs/node.log")} {
		for _, secret := range []string{agyAccount, agyCode, on, task} {
			if strings.Contains(log, secret) {
				t.Errorf("a log holds %q", secret)
			}
		}
	}
	if strings.Contains(string(db), agyAccount) {
		t.Error("attn.db holds the account")
	}
	s.logsHoldNoSecrets(t)
	end(last.PID)
	s.removeAgents(t, before, settings)
	if got := s.home(t, "ls ~/.gemini/"+agyTokenFile); got != "/home/dev/.gemini/"+agyTokenFile+"\n" {
		t.Errorf("agy's sign-in after remove: %q", got)
	}
	if got := s.home(t, "ls -d ~/.gemini/config 2>/dev/null || true"); got != "" {
		t.Errorf("attn's plugin after remove: %q", got)
	}
}

// takesAntigravity has this Mac take Antigravity's agents, with none of its own agy in
// the daemon's reach, and puts the fake one on the host, signed out and never run, which
// asks whether you trust workDir as it first opens there.
func (s *sshBox) takesAntigravity(t *testing.T) {
	t.Helper()
	s.env = append(s.env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "ATTN_AGY_BIN="+filepath.Join(t.TempDir(), "agy"))
	if err := os.WriteFile(s.h.Config(), []byte("harnesses:\n  antigravity:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	schemas, err := filepath.Glob("../../internal/adapter/antigravity/testdata/*-" + agyVersion + ".sql")
	if err != nil || len(schemas) == 0 {
		t.Fatalf("no schemas of agy's: %v", err)
	}
	for _, path := range schemas {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s.box.write(t, "/home/dev/"+agyState+"/"+filepath.Base(path), string(text))
	}
	s.box.run(t, "chown", "-R", "dev:dev", "/home/dev/"+agyState)
	s.home(t, "mkdir -p ~/"+filepath.Dir(hostAgyAt)+" && cp "+claudeAt+" ~/"+hostAgyAt+" && ln -s ~/"+hostAgyAt+" "+agyLinkAt+" && touch "+workDir+"/"+agyAsks)
}

// agyStarts are the agys run in a tmux on the host, the last one last.
func (s *sshBox) agyStarts(t *testing.T) []agyStart {
	t.Helper()
	return jsonLines[agyStart](t, agyStarts, s.home(t, "cat ~/"+agyState+"/"+agyStarts))
}

// tellAgy hands line to the agy in process pid there, and waits until it did it.
func (s *sshBox) tellAgy(t *testing.T, pid int, line string) {
	t.Helper()
	path := fmt.Sprintf("~/%s/%s%d", agyState, agyDriven, pid)
	acked := func() []string {
		return slices.Collect(strings.Lines(s.home(t, "cat "+path+".acks 2>/dev/null || true")))
	}
	before := len(acked())
	s.home(t, "echo '"+line+"' > "+path)
	waitUntil(t, "agy there to do as told", func() bool { return len(acked()) > before })
	if last := acked()[before]; !strings.HasSuffix(last, "exit=<nil> output=\"\"\n") {
		t.Errorf("agy there, told to %s: %s", line, last)
	}
}

// Under systemd, an agy attn starts is in the scope of attn's tmux, not in the node's
// unit: the unit stopped and restarted each leave the agent as it was, on its
// conversation, and attn removed from the host leaves nothing of attn's.
func TestAntigravityOnAnSSHHostUnderSystemd(t *testing.T) {
	arch := os.Getenv(sshSystemdEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux-systemd runs it, in a privileged container")
	}
	s := newAgentsBox(t, "systemd", arch)
	s.takesAntigravity(t)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	s.home(t, "rm "+workDir+"/"+agyAsks+" && mkdir -p ~/.gemini/"+filepath.Dir(agyTokenFile)+" && echo planted > ~/.gemini/"+agyTokenFile)
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks"); code != 0 || !strings.Contains(out, "kept by systemd (attn-node.service)") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	waitUntil(t, "the node to find agy signed in", func() bool {
		hh, _ := hostNamed(t, s.bin, s.env, "box", model.HostConnected).Harness(model.HarnessAntigravity)
		return hh.SignedIn != nil && *hh.SignedIn
	})
	out, code := s.attn(t, "new", "--host", "box", "--harness", "antigravity", "--dir", workDir, "--hooks", "--json", "--", "-i", "e2e host task")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host box --harness antigravity: exit %d\n%s", code, out)
	}
	var agent model.Agent
	awaitRows(t, s.bin, s.env, "the agent on its conversation", func(rows []model.Agent) bool {
		i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.RunID == res.Run.ID && a.PID != 0 && a.SessionID != "" })
		if i >= 0 {
			agent = rows[i]
		}
		return i >= 0
	})
	s.tellAgy(t, agent.PID, "stop")
	if procs := s.unitProcs(t); len(procs) != 1 || procs[0] != s.unitPID(t) {
		t.Errorf("the node's unit holds %q, want the node alone (%s)", procs, s.unitPID(t))
	}
	for _, unit := range []string{"stop", "restart"} {
		s.home(t, "systemctl --user "+unit+" attn-node.service")
		s.connectedOn(t, s.linux)
		if now := awaitRow(t, s.bin, s.env, agent.ID, isTurnDone); now.PID != agent.PID || now.RunID != agent.RunID || now.SessionID != agent.SessionID {
			t.Errorf("the agent, the unit having had %s: %+v; was %+v", unit, now, agent)
		}
	}
	if out, code := s.attn(t, "agent", "done", agent.ID, "--end"); code != 0 {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	s.gone(t, "its agy to exit", agent.PID)
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
	s.removeAgents(t, before, settings)
	if got := s.home(t, "systemctl --user list-units --all --no-legend 'attn-*'"); got != "" {
		t.Errorf("left there: %q", got)
	}
}
