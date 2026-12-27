//go:build e2e

package e2e

import (
	"encoding/json"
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

	"charm.land/cvt"

	"github.com/samsar/attn/internal/model"
)

// Codex on the agents container, taken there from this Mac alone, as Claude is:
// installed after attn host add, the node finds it, and says that it isn't
// signed in, which is nothing wrong with a host whose Claude can run. N in Hosts
// picks it with shift+tab, saying before Enter that attn's hooks go in; Enter
// signs it in first, by a code typed in a browser, then opens the agent, which
// needs you while Codex asks about the hooks, and is answered there. Trusted,
// they have each turn on the board at once, and its command left running, its
// transcript and its tokens are read there. A reply goes on Codex's queue there,
// is taken, and, never taken, is taken back by the host's node, though that was
// killed meanwhile. done, which asks first while it works, has it quit, with the
// command its turn runs, and u resumes it on its thread. Signed in, a
// sign-in asks first, or, told --if-needed, begins none; the account never leaves
// the host. A codex of yours there is on the board too, whether it runs its
// thread itself or Codex's shared server does. The node killed while Codex asks
// ends nothing: the next one takes a moment to see it. attn host remove right after
// done waits for one that no ctrl+c ends to be hung up, and for what it began to
// end, but for Codex's shared server; it leaves Codex with no hooks of attn's.
func TestCodexOnAnSSHHost(t *testing.T) {
	arch := os.Getenv(sshLinuxEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux runs it, in a container of each architecture")
	}
	s := newAgentsBox(t, "agents", arch)
	s.takesCodex(t)
	const link = "~/.local/bin/codex"
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	s.home(t, "rm "+link)

	// 1. add --hooks, no Codex there: Claude's alone. A start says how it gets
	// there.
	out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks")
	if code != 0 || !strings.Contains(oneSpace(out), "✓ codex not on the login PATH") {
		t.Fatalf("attn host add --hooks: exit %d\n%s", code, out)
	}
	s.home(t, "echo "+loginCode+" | ~/.attn/bin/attn node sign-in claude >/dev/null")
	start := []string{"new", "--host", "box", "--harness", "codex", "--dir", workDir}
	if out, code := s.attn(t, start...); code == 0 || !strings.Contains(out, "Codex isn't on box's login PATH: install it there (https://") {
		t.Errorf("attn new where it isn't installed: exit %d\n%s", code, out)
	}

	// 2. Installed since: the node finds it, signed out, which its doctor only
	// warns of. No sign-in was begun.
	s.home(t, "ln -s ~/"+hostCodexAt+" "+link)
	says := func(what, words string) {
		t.Helper()
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(500 * time.Millisecond) {
			out, _ := s.attn(t, "host", "list")
			if strings.Contains(out, "box: Codex "+hostCodexVersion+" · "+words) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no %q in\n%s", what, words, out)
			}
		}
	}
	const signIn = "attn host signin box --harness codex"
	says("the node to find Codex", "not signed in: "+signIn)
	doctor := func(want string) {
		t.Helper()
		if out, code := s.attn(t, "doctor", "--host", "box"); code != 0 || !strings.Contains(oneSpace(out), want) {
			t.Errorf("attn doctor --host box: exit %d, no %q in\n%s", code, want, out)
		}
	}
	const at = "codex codex " + hostCodexVersion + " at /home/dev/.local/bin/codex; "
	doctor("! " + at + "not signed in: " + signIn + " signs it in; attn's hooks go in as an agent starts")
	asked := func() []string { return jsonLines[string](t, codexAsked, s.home(t, "cat "+codexState+"/"+codexAsked)) }
	if got := asked(); slices.Contains(got, "login --device-auth") {
		t.Errorf("attn asked it %q, a sign-in among them", got)
	}
	if out, code := s.attn(t, append(start, "--hooks")...); code == 0 || !strings.Contains(out, signIn) {
		t.Errorf("attn new signed out: exit %d\n%s", code, out)
	}

	// 3. N on box: the picker, shift+tab, and Enter signs it in, then puts attn's
	// hooks in and opens the agent, which asks about them first.
	b := runOn(t, exec.Command(s.bin), withTerm(s.env, "xterm-256color"), cvt.NewSafeEmulator(200, 40))
	b.waitFor(t, "the board", showsAll("? keys"))
	b.send(t, "3")
	b.waitRow(t, "box", "connected", "codex not signed in")
	b.send(t, "j")
	b.waitFor(t, "box selected", showsAll("▌ box connected"))
	b.send(t, "N")
	b.waitFor(t, "the picker on box", showsAll("New agent on box Claude in attn's tmux"))
	b.send(t, "\x1b[Z")
	b.waitFor(t, "Codex picked", showsAll("New agent on box Codex in attn's tmux, opened here", "puts attn's hooks in Codex on box, which attn host remove takes out"))
	b.send(t, "~/projects/work\r")
	b.waitFor(t, "Codex's sign-in in the board's place", showsAll("Signing Codex in on box", "good for 15 minutes", codexLink, codexCode))
	s.home(t, "touch "+codexState+"/"+codexApproved)
	b.waitFor(t, "Codex to ask of the hooks, over ssh", showsAll("fake Codex", "Hooks need review"))
	agent := func(what string, done func(model.Agent) bool) model.Agent {
		t.Helper()
		return s.awaitCodex(t, what, func(a model.Agent) bool { return a.RunID != "" && done(a) })
	}
	begun := agent("it to need you", func(a model.Agent) bool { return a.Because == model.BecauseDialog })
	if begun.State != model.StateNeedsYou || begun.Detail != "Codex asks something before it opens: answer it there" || begun.SessionID != "" ||
		begun.Host != "box" || !strings.HasPrefix(begun.RunID, "box/r-") || begun.Cwd != workDir {
		t.Errorf("as it asks: %+v", begun)
	}
	events := eventsOf(t, s.bin, s.env, begun.ID)
	const node = `pgrep -f "attn node [s]erve" || true`
	was := s.home(t, node)
	s.home(t, `pkill -KILL -f "attn node [s]erve"`)
	waitUntil(t, "another node there", func() bool { now := s.home(t, node); return now != "" && now != was })
	s.connectedOn(t, s.linux)
	again := agent("it to need you still", func(a model.Agent) bool { return a.Because == model.BecauseDialog })
	if now := eventsOf(t, s.bin, s.env, begun.ID); again.ID != begun.ID || again.RunID != begun.RunID || !slices.Equal(now, events) {
		t.Errorf("with the node there begun again: %+v, its events %q; was %+v, %q", again, now, begun, events)
	}
	b.send(t, "\r")
	b.waitFor(t, "it answered there", showsAll("Trusted all"))
	opened := agent("its thread", func(a model.Agent) bool { return a.SessionID == codexThread(1) })
	if opened.ID != begun.ID || opened.RunID != begun.RunID {
		t.Errorf("answered, it is %+v; was %+v", opened, begun)
	}
	first := s.codexStarts(t)
	if len(first) != 1 || first[0].Cwd != workDir || !first[0].TMUX || !first[0].Login || first[0].Mac || !slices.Equal(first[0].Args, []string{"--no-daemon", "-c", "check_for_update_on_startup=false"}) {
		t.Fatalf("Codex there started as %+v", first)
	}
	if got := s.home(t, "cat ~/.codex/hooks.json"); !strings.Contains(got, "/home/dev/.attn/bin/attn hook codex") {
		t.Errorf("its hooks there:\n%s", got)
	}

	// 4. It works, leaves a command running, and is done, on the board: its hooks
	// say so at once.
	b.send(t, "e2e host task\r")
	agent("its turn", func(a model.Agent) bool { return a.Activity == model.ActivityRunning && a.Title == "e2e host task" })
	b.send(t, "\x1c")
	b.waitFor(t, "the board back", showsAll("▌ box connected"))
	s.codexDo(t,
		"write "+codexRuns("a", codexCommand),
		"begin "+codexThread(1)+" "+codexCommand,
		"write "+codexReturned("a"),
		"write "+codexUsed(1, "r1", 0),
		"write "+codexSays("e2e all is well"),
		"write "+codexDone,
	)
	finished := time.Now()
	s.codexDo(t, codexTest{home: "/home/dev/.codex"}.hook("Stop", 1, 0, ""))
	agent("its turn done", func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	if took := time.Since(finished); took > 5*time.Second {
		t.Errorf("its turn's end took %s to reach the board, by its hooks", took)
	}
	agent("its command and tokens", func(a model.Agent) bool {
		return strings.Contains(a.Detail, "1 shell") && a.Spent != nil && *a.Spent == model.Spent{Input: 40, Output: 7, CacheRead: 60}
	})
	if out, code := s.attn(t, "agent", "log", begun.ID); code != 0 || !strings.Contains(out, "e2e host task") || !strings.Contains(out, "e2e all is well") {
		t.Errorf("attn agent log: exit %d\n%s", code, out)
	}
	says("its hooks trusted", "signed in (chatgpt)")
	doctor("✓ " + at + "signed in (chatgpt); it runs attn's hooks")

	// Replies, through the queue Codex keeps there.
	reply := func(text string) <-chan ran {
		t.Helper()
		end := make(chan ran, 1)
		go func() {
			out, code := s.attn(t, "reply", begun.ID, text)
			end <- ran{out, code}
		}()
		waitUntil(t, "a reply on the queue there", func() bool {
			return strings.Contains(s.home(t, "cat ~/.codex/"+codexQueues+"/"+codexThread(1)+"/* 2>/dev/null || true"), text)
		})
		return end
	}
	const took, never = "e2e reply taken", "e2e reply never taken"
	end := reply(took)
	s.codexDo(t, "take "+codexThread(1))
	if r := <-end; r.code != 0 || !strings.Contains(r.out, "✓ delivered  Codex took the reply") {
		t.Errorf("a reply: exit %d\n%s", r.code, r.out)
	}
	s.codexDo(t, "write "+codexTurn, "write "+codexPrompt(took), "write "+codexDone, codexTest{home: "/home/dev/.codex"}.hook("Stop", 1, 0, ""))
	agent("its turn done again", func(a model.Agent) bool { return a.Because == model.BecauseTurnDone })
	end = reply(never)
	s.home(t, `pkill -KILL -f "attn node [s]erve"`)
	if r := <-end; r.code != 1 || !strings.Contains(r.out, "Codex didn't take it within 30s, so attn took it back") {
		t.Errorf("a reply never taken, the node killed meanwhile: exit %d\n%s", r.code, r.out)
	}
	if left := s.home(t, "ls ~/.codex/"+codexQueues+"/"+codexThread(1)); left != "" {
		t.Errorf("left on its queue: %q", left)
	}
	if got := s.home(t, "cat ~/.attn/replies.json"); strings.Contains(got, "e2e reply") {
		t.Errorf("the node keeps a reply's words: %s", got)
	}
	s.connectedOn(t, s.linux)
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}

	// 5. done --end has it quit, with its command, though it works, and u resumes it
	// on its thread, asking nothing.
	command := s.codexRuns(t, first[0].PID, "")
	s.codexDo(t, "write "+codexTurn, "write "+codexPrompt("e2e long task"), codexTest{home: "/home/dev/.codex"}.hook("UserPromptSubmit", 1, 0, `,"prompt":"e2e long task"`))
	agent("it at work", func(a model.Agent) bool { return a.Busy == "is working" })
	if out, code := s.attn(t, "agent", "done", begun.ID); code == 0 || !strings.Contains(out, "is working") {
		t.Errorf("attn agent done, at work: exit %d\n%s", code, out)
	}
	if out, code := s.attn(t, "agent", "done", begun.ID, "--end"); code != 0 || !strings.Contains(out, "attn is ending its Codex") {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	s.gone(t, "it to quit", first[0].PID)
	s.gone(t, "its command to end with it", command)
	if ends := s.codexEnds(t); !slices.Equal(ends, []codexEnd{{first[0].PID, codexQuit}}) {
		t.Errorf("it ended as %+v, want it quit", ends)
	}
	waitUntil(t, "resume to go", func() bool {
		out, code := s.attn(t, "agent", "resume", begun.ID)
		if code != 0 && !strings.Contains(out, "try again ") {
			t.Fatalf("attn agent resume: exit %d\n%s", code, out)
		}
		return code == 0
	})
	agent("it back in attn's tmux", func(a model.Agent) bool {
		return a.ID == begun.ID && a.RunID != begun.RunID && a.Activity != model.ActivityEnded && a.SessionID == codexThread(1)
	})
	all := s.codexStarts(t)
	if len(all) != 2 || !slices.Equal(all[1].Args[:2], []string{"resume", codexThread(1)}) {
		t.Fatalf("resumed there with %+v", all[1:])
	}

	// 6. A codex of yours there is on the board as it is.
	s.home(t, "tmux -L yours new-session -d -s y -c "+workDir+" "+link+" --no-daemon")
	yours := s.awaitCodex(t, "a Codex of yours there", func(a model.Agent) bool { return a.SessionID == codexThread(2) })
	if yours.Host != "box" || yours.RunID != "" || yours.PID == 0 {
		t.Errorf("a Codex of yours there: %+v", yours)
	}
	s.home(t, "tmux -L yours kill-server")
	server := "~/.codex/" + codexServerFIFO
	s.home(t, "cd "+workDir+" && (setsid "+link+" app-server --listen unix:///home/dev/.codex/app-server.sock --managed-daemon </dev/null >/dev/null 2>&1 &)")
	waitUntil(t, "Codex's server there", func() bool { return s.home(t, "test -p "+server+" && echo up || true") == "up\n" })
	s.home(t, "echo 'run e2e shared task' > "+server)
	shared := s.awaitCodex(t, "a thread of its server's there", func(a model.Agent) bool { return a.SessionID == codexThread(3) && a.Title == "e2e shared task" })
	if shared.Host != "box" || shared.RunID != "" || shared.PID != 0 || shared.Activity != model.ActivityRunning {
		t.Errorf("a thread of its server's there: %+v", shared)
	}
	s.home(t, "echo 'close "+codexThread(3)+"' > "+server)
	awaitRows(t, s.bin, s.env, "it to go", func(rows []model.Agent) bool {
		return !slices.ContainsFunc(rows, func(a model.Agent) bool { return a.ID == shared.ID })
	})
	s.home(t, "echo quit > "+server+" && rm "+server)

	// 7. Signed in, a sign-in asks first, and begins none unless you say so.
	signsIn := func() int {
		n := 0
		for _, q := range asked() {
			if q == "login --device-auth" {
				n++
			}
		}
		return n
	}
	a := runIn(t, exec.Command(s.bin, "host", "signin", "box", "--harness", "codex"), withTerm(s.env, "xterm-256color"))
	a.waitFor(t, "the question", showsAll("Codex is signed in (chatgpt) here, and a new sign-in ends that one as it begins", "Go on? [y/N]"))
	a.send(t, "n\r")
	if err := a.exited(t); err == nil || !a.wrote("Nothing changed.") || signsIn() != 1 {
		t.Errorf("attn host signin, answered no: %v, %d sign-ins\n%s", err, signsIn(), a.written())
	}
	a = runIn(t, exec.Command(s.bin, "host", "signin", "box", "--harness", "codex", "--if-needed"), withTerm(s.env, "xterm-256color"))
	if err := a.exited(t); err == nil || !a.wrote("Codex is signed in (chatgpt) here.") || a.wrote("[y/N]") || signsIn() != 1 {
		t.Errorf("attn host signin --if-needed, signed in: %v, %d sign-ins\n%s", err, signsIn(), a.written())
	}
	s.holdsNoEmail(t)
	if out, _ := s.attn(t, "host", "list", "--json"); strings.Contains(out, accountEmail) {
		t.Error("GET /v1/hosts names the account")
	}
	daemonLog, err := os.ReadFile(s.h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	for _, log := range []string{string(daemonLog), s.home(t, "cat ~/.attn/logs/node.log")} {
		for _, secret := range []string{codexCode, codexThread(1), codexThread(3), "e2e host task", "e2e shared task", took, never} {
			if strings.Contains(log, secret) {
				t.Errorf("a log holds %q", secret)
			}
		}
	}

	// 8. remove, right after an ending that no ctrl+c does: it waits for that, and
	// nothing of attn's is left in Codex's home. Of what the Codex began, its shared
	// server alone runs on.
	s.logsHoldNoSecrets(t)
	command = s.codexRuns(t, all[1].PID, "setsid "+link+" app-server --listen unix:///home/dev/.codex/app-server.sock --managed-daemon </dev/null >/dev/null 2>&1 & trap '' TERM; ")
	waitUntil(t, "the server that its command began", func() bool { return s.home(t, "test -p "+server+" && echo up || true") == "up\n" })
	managed, err := strconv.Atoi(strings.TrimSpace(s.home(t, "pgrep -f '^[^ ]*codex app-server .*--managed-daemon'")))
	if err != nil {
		t.Fatal(err)
	}
	if parent := strings.TrimSpace(s.home(t, fmt.Sprintf("cut -d ' ' -f 4 /proc/%d/stat", managed))); parent != strconv.Itoa(command) {
		t.Errorf("the server's parent is %s, want the command %d, for its Codex's ending to come by it", parent, command)
	}
	s.home(t, "touch "+workDir+"/"+codexDeaf)
	if out, code := s.attn(t, "agent", "done", begun.ID, "--end"); code != 0 {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	if out := s.removeAgents(t, before, settings); !strings.Contains(out, "box: waiting for 1 agent that attn is ending there\n") {
		t.Errorf("attn host remove right after done says nothing of waiting:\n%s", out)
	}
	s.gone(t, "it to be hung up", all[1].PID)
	s.gone(t, "its command to be ended", command)
	if ends := s.codexEnds(t); len(ends) == 0 || ends[len(ends)-1] != (codexEnd{all[1].PID, syscall.SIGHUP.String()}) {
		t.Errorf("they ended as %+v, want the last one hung up", ends)
	}
	if got := s.home(t, fmt.Sprintf("kill -0 %d && echo alive", managed)); got != "alive\n" {
		t.Errorf("Codex's shared server: %q", got)
	}
	s.home(t, "echo quit > "+server)
	if got := s.home(t, "grep -l attn ~/.codex/hooks.json 2>/dev/null; ls ~/.codex/"+codexAuth); got != "/home/dev/.codex/"+codexAuth+"\n" {
		t.Errorf("Codex's home after remove: %q", got)
	}
}

// takesCodex has this Mac take Codex's agents, with none of its own codex in the
// daemon's reach, and puts the fake one on the host, signed out and never run,
// which asks about its hooks as it first opens in workDir.
func (s *sshBox) takesCodex(t *testing.T) {
	t.Helper()
	s.env = append(s.env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin", "ATTN_CODEX_BIN="+filepath.Join(t.TempDir(), "codex"), "CODEX_HOME="+t.TempDir())
	if err := os.WriteFile(s.h.Config(), []byte("harnesses:\n  codex:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	s.home(t, "mkdir -p ~/"+filepath.Dir(hostCodexAt)+" ~/"+codexState+" && cp "+claudeAt+" ~/"+hostCodexAt+" && ln -s ~/"+hostCodexAt+" ~/.local/bin/codex && touch "+workDir+"/"+codexAsks)
}

// awaitCodex returns the first Codex agent of the board for which done holds.
func (s *sshBox) awaitCodex(t *testing.T, what string, done func(model.Agent) bool) model.Agent {
	t.Helper()
	var found model.Agent
	awaitRows(t, s.bin, s.env, what, func(rows []model.Agent) bool {
		i := slices.IndexFunc(rows, func(a model.Agent) bool { return a.Harness == model.HarnessCodex && done(a) })
		if i >= 0 {
			found = rows[i]
		}
		return i >= 0
	})
	return found
}

// codexStarts are the Codexes run on the host, the last one last.
func (s *sshBox) codexStarts(t *testing.T) []codexStart {
	t.Helper()
	return jsonLines[codexStart](t, codexStarts, s.home(t, "cat ~/.codex/"+codexStarts))
}

// codexDo hands the last Codex run on the host each line.
func (s *sshBox) codexDo(t *testing.T, lines ...string) {
	t.Helper()
	starts := s.codexStarts(t)
	s.codexTell(t, starts[len(starts)-1].PID, lines...)
}

// codexTell hands the Codex in process pid there each line.
func (s *sshBox) codexTell(t *testing.T, pid int, lines ...string) {
	t.Helper()
	s.home(t, fmt.Sprintf("cat > ~/.codex/e2e-%d <<'E'\n%s\nE", pid, strings.Join(lines, "\n")))
}

// codexRuns has the Codex in process pid there begin a command that does first and
// then runs until it is ended, and returns the command's process.
func (s *sshBox) codexRuns(t *testing.T, pid int, first string) int {
	t.Helper()
	const running = codexState + "/running"
	s.home(t, "rm -f ~/"+running)
	s.codexTell(t, pid, "work "+first+"echo $$ > ~/"+running+"; while :; do sleep 0.2; done")
	var command int
	waitUntil(t, "its command to run", func() bool {
		var err error
		command, err = strconv.Atoi(strings.TrimSpace(s.home(t, "cat ~/"+running+" 2>/dev/null || true")))
		return err == nil
	})
	return command
}

// codexEnds are how the Codexes that ended there did, the last one last.
func (s *sshBox) codexEnds(t *testing.T) []codexEnd {
	t.Helper()
	return jsonLines[codexEnd](t, codexEnds, s.home(t, "cat ~/.codex/"+codexEnds))
}

// gone waits until process pid there has ended.
func (s *sshBox) gone(t *testing.T, what string, pid int) {
	t.Helper()
	waitUntil(t, what, func() bool { return s.home(t, fmt.Sprintf("kill -0 %d 2>/dev/null || echo gone", pid)) == "gone\n" })
}

// Under systemd, a Codex attn starts is in the scope of attn's tmux, and none of
// it in the node's unit: the unit stopped, restarted and upgraded each leave the
// agent as it was, and attn removed from the host leaves nothing of attn's. An
// ending goes on through them too: with the unit stopped as attn presses ctrl+c at
// one that takes none, and restarted right after one was hung up, slow to exit,
// each ends, with its command, which takes no SIGTERM.
func TestCodexOnAnSSHHostUnderSystemd(t *testing.T) {
	arch := os.Getenv(sshSystemdEnv)
	if arch == "" {
		t.Skip("make test-ssh-linux-systemd runs it, in a privileged container")
	}
	s := newAgentsBox(t, "systemd", arch)
	s.takesCodex(t)
	before, settings := s.agentsHomeListing(t), s.home(t, "cat ~/.claude/settings.json")
	s.home(t, "mkdir -m 700 ~/.codex && touch ~/.codex/"+codexAuth)
	if out, code := s.attn(t, "host", "add", "box", "ssh", "box", "--hooks"); code != 0 || !strings.Contains(out, "kept by systemd (attn-node.service)") ||
		!strings.Contains(out, "box: attn's hooks put in Codex, at /home/dev/.codex/hooks.json; it runs them once you trust them") {
		t.Fatalf("attn host add: exit %d\n%s", code, out)
	}
	waitUntil(t, "the node to find Codex, its hooks waiting for you", func() bool {
		hh, _ := hostNamed(t, s.bin, s.env, "box", model.HostConnected).Harness(model.HarnessCodex)
		return hh.SignedIn != nil && *hh.SignedIn && hh.Method == "chatgpt" && hh.HooksWaiting != ""
	})
	out, code := s.attn(t, "new", "--host", "box", "--harness", "codex", "--dir", workDir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil {
		t.Fatalf("attn new --host box --harness codex: exit %d\n%s", code, out)
	}
	s.awaitCodex(t, "it to need you", func(a model.Agent) bool { return a.RunID == res.Run.ID && a.Because == model.BecauseDialog })
	started := s.codexStarts(t)[0]
	s.home(t, `"$(head -n 1 ~/.attn/tmux/binary)" -S ~/.attn/tmux/sock send-keys Enter`)
	agent := s.awaitCodex(t, "its thread", func(a model.Agent) bool { return a.SessionID == codexThread(1) && a.PID == started.PID })

	if procs := s.unitProcs(t); len(procs) != 1 || procs[0] != s.unitPID(t) {
		t.Errorf("the node's unit holds %q, want the node alone (%s)", procs, s.unitPID(t))
	}
	alive := func(when string) {
		t.Helper()
		if got := s.home(t, fmt.Sprintf("kill -0 %d && echo alive", agent.PID)); got != "alive\n" {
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
	if a := awaitRow(t, s.bin, s.env, agent.ID, func(a model.Agent) bool { return a.Activity != model.ActivityUnknown }); a.RunID != agent.RunID || a.PID != agent.PID || a.Activity == model.ActivityEnded {
		t.Errorf("the agent after an upgrade: %+v", a)
	}

	out, code = s.attn(t, "new", "--host", "box", "--harness", "codex", "--dir", workDir, "--json")
	var next model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &next) != nil {
		t.Fatalf("attn new --host box --harness codex, once more: exit %d\n%s", code, out)
	}
	slow := s.awaitCodex(t, "the second one", func(a model.Agent) bool { return a.RunID == next.Run.ID && a.PID != 0 })
	presses := func() string { t.Helper(); return s.home(t, "cat ~/.codex/"+codexPresses+" 2>/dev/null | wc -l") }
	for _, tt := range []struct {
		agent model.Agent
		mark  string // the file that has it end so
		unit  string // what becomes of it
		once  func(before string) bool
	}{
		{agent, codexDeaf, "stop", func(before string) bool { return presses() != before }},
		{slow, codexSlow, "restart", func(string) bool {
			return strings.Contains(s.home(t, "cat ~/.attn/hangups.json 2>/dev/null || true"), strings.TrimPrefix(slow.RunID, "box/"))
		}},
	} {
		s.home(t, "touch "+workDir+"/"+tt.mark)
		command, before := s.codexRuns(t, tt.agent.PID, "trap '' TERM; "), presses()
		if out, code := s.attn(t, "agent", "done", tt.agent.ID, "--end"); code != 0 {
			t.Errorf("attn agent done: exit %d\n%s", code, out)
		}
		waitUntil(t, "it so far", func() bool { return tt.once(before) })
		s.home(t, "systemctl --user "+tt.unit+" attn-node.service")
		s.connectedOn(t, s.linux)
		s.gone(t, "it to be hung up, the unit having had "+tt.unit, tt.agent.PID)
		s.gone(t, "its command to be ended", command)
		waitUntil(t, "its end to be known here", func() bool {
			out, code := s.attn(t, "agent", "show", tt.agent.ID, "--json")
			var d model.AgentDetail
			return code == 0 && json.Unmarshal([]byte(out), &d) == nil && d.Agent.LeftWords() == "you marked it done"
		})
	}
	by := syscall.SIGHUP.String()
	if ends := s.codexEnds(t); !slices.Equal(ends, []codexEnd{{agent.PID, by}, {slow.PID, by}}) {
		t.Errorf("they ended as %+v, want both hung up", ends)
	}
	waitUntil(t, "attn's tmux there to end, hosting nothing", func() bool { return s.home(t, "pgrep -u dev -x tmux || echo none") == "none\n" })
	s.removeAgents(t, before, settings)
	if got := s.home(t, "systemctl --user list-units --all --no-legend 'attn-*'; grep -l attn ~/.codex/hooks.json 2>/dev/null; true"); got != "" {
		t.Errorf("left there: %q", got)
	}
}
