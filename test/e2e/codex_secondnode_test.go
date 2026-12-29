//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"log/slog"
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

	"github.com/samsar/attn/internal/adapter/codex"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/hostinstall"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// codexBox is a host on this machine: a home of its own, attn installed in it as
// attn host add leaves it, which a daemon reaches by an exec connection, and whose
// login shell finds a fake Claude and a fake Codex.
type codexBox struct {
	codexTest
	user string    // its home folder
	box  home.Home // attn's in it
}

func codexBoxSetup(t *testing.T) codexBox {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h, user := shortHome(t), filepath.Dir(shortHome(t).Path)
	b := codexBox{codexTest{bin: buildAttn(t), home: filepath.Join(user, ".codex"), attnHome: h}, user, home.Home{Path: filepath.Join(user, ".attn")}}
	stopDaemonAtEnd(t, h)
	stopNodeAtEnd(t, b.box)
	srv := tmux.New(b.box.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	t.Cleanup(func() { killTmux(t, b.box, srv, installed) })

	bin := agentBin(t, filepath.Join(user, ".local", "bin"))
	record, err := json.Marshal(hostinstall.Record{})
	// attn's hooks are in its Codex: no attn puts them in on a Mac, where this
	// runs too.
	hooks, hookErr := hookfile.AddHooks(nil, codex.Hooks(b.box.Bin()))
	if err := errors.Join(err, hookErr, b.box.Ensure(slog.New(slog.DiscardHandler)),
		os.MkdirAll(bin, 0o700), os.MkdirAll(filepath.Dir(b.box.Bin()), 0o700), os.MkdirAll(b.box.NodeDir(), 0o700), os.MkdirAll(filepath.Join(b.home, "sessions"), 0o700),
		os.WriteFile(b.box.NodeInstallFile(), record, 0o600), os.WriteFile(filepath.Join(b.home, "hooks.json"), hooks, 0o600), os.Symlink(installed.Path, filepath.Join(bin, "tmux"))); err != nil {
		t.Fatal(err)
	}
	copyAs(t, b.bin, filepath.Dir(b.box.Bin()), "attn")
	b.codex = copyAs(t, self, bin, "codex")
	copyAs(t, self, bin, "claude")
	writeConfig(t, h, map[string][]string{"box": {
		"/bin/sh", "-c", `test ! -e "$0" && exec "$@"`, b.away(),
		"/usr/bin/env", "-i", "HOME=" + user, "SHELL=" + os.Getenv("SHELL"), "PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + os.TempDir(), "GORACE=atexit_sleep_ms=0",
		b.box.Bin(), "node", "dial-stdio",
	}})
	config, err := os.OpenFile(h.Config(), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = config.WriteString("harnesses:\n  codex:\n    enabled: true\n")
	if err := errors.Join(err, config.Close()); err != nil {
		t.Fatal(err)
	}
	b.env = append(os.Environ(),
		"ATTN_HOME="+h.Path, "CLAUDE_CONFIG_DIR="+t.TempDir(), "ATTN_CLAUDE_BIN="+self, modeEnv+"=claude", agentsEnv+"="+writeAgents(t, nil),
		// This machine's own Codex is none the daemon finds.
		"CODEX_HOME="+t.TempDir(), "ATTN_CODEX_BIN="+filepath.Join(t.TempDir(), "codex"),
		"GORACE=atexit_sleep_ms=0",
	)
	return b
}

// cut cuts the box's connection, as a network does: its node runs on.
func (b codexBox) cut(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("pkill", "-KILL", "-P", strconv.Itoa(daemonPID(t, b.attnHome)), "-f", "node dial-stdio").CombinedOutput(); err != nil {
		t.Fatalf("cut the box's connection: %v\n%s", err, out)
	}
}

// unreachable cuts the box's connection, which nothing makes again until back.
func (b codexBox) unreachable(t *testing.T) (back func()) {
	t.Helper()
	if err := os.WriteFile(b.away(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.cut(t)
	hostNamed(t, b.bin, b.env, "box", model.HostOffline)
	return func() {
		t.Helper()
		if err := os.Remove(b.away()); err != nil {
			t.Fatal(err)
		}
		hostNamed(t, b.bin, b.env, "box", model.HostConnected)
	}
}

// away is the file whose presence keeps any connection to the box from being made.
func (b codexBox) away() string { return filepath.Join(b.user, "away") }

// signedIn signs the box's Codex in.
func (b codexBox) signedIn(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(b.home, codexAuth), []byte(accountEmail), 0o600); err != nil {
		t.Fatal(err)
	}
}

// begin has attn start a Codex on the box in dir, and returns its agent.
func (b codexBox) begin(t *testing.T, dir string) model.Agent {
	t.Helper()
	out, code := attn(t, b.bin, b.env, "new", "--host", "box", "--harness", "codex", "--dir", dir, "--json")
	var res model.RunResult
	if code != 0 || json.Unmarshal([]byte(out), &res) != nil || !strings.HasPrefix(res.Run.ID, "box/r-") {
		t.Fatalf("attn new --host box: exit %d\n%s", code, out)
	}
	is := func(a model.Agent) bool { return a.RunID == res.Run.ID && a.PID != 0 }
	rows := awaitRows(t, b.bin, b.env, "the box's Codex", func(rows []model.Agent) bool { return slices.ContainsFunc(rows, is) })
	return rows[slices.IndexFunc(rows, is)]
}

// TestCodexRepliesOnASecondNode replies to a Codex that a host's node hosts, over
// the wire and through the queue Codex keeps there (the real tmux, a fake codex).
// The host's node waits for each and takes it back: it ends as it does on this
// Mac when nothing goes wrong, when the connection is cut, when the node is killed
// and the host out of reach while Codex takes it, or doesn't, and when the daemon
// is gone meanwhile. Each is put there once and none is left; no file of either
// attn's holds its words. A Codex signed in on the host since attn last looked
// starts at once.
func TestCodexRepliesOnASecondNode(t *testing.T) {
	b := codexBoxSetup(t)
	work := filepath.Join(b.user, "e2e-work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	codexThere := func() model.HostHarness {
		t.Helper()
		hh, _ := hostNamed(t, b.bin, b.env, "box", model.HostConnected).Harness(model.HarnessCodex)
		return hh
	}
	refused := func(says string, args ...string) {
		t.Helper()
		if out, code := attn(t, b.bin, b.env, args...); code == 0 || !strings.Contains(out, says) {
			t.Errorf("attn %q: exit %d\n%s\nwant it refused, saying %q", args, code, out, says)
		}
	}

	b.restart(t)

	// Signed out, it starts nothing; signed in since, it does at once.
	waitUntil(t, "the box's Codex to say it isn't signed in", func() bool { hh := codexThere(); return hh.SignedIn != nil && !*hh.SignedIn })
	start := []string{"new", "--host", "box", "--harness", "codex", "--dir", work, "--json"}
	refused("Codex on box isn't signed in", start...)
	b.signedIn(t)
	id := b.begin(t, work).ID
	agent := func() model.Agent { t.Helper(); return hostedAgent(t, b.bin, b.env, id) }
	pid := b.starts(t)[0].PID
	const title = "e2e first task"
	turn := func(text string) {
		t.Helper()
		b.write(t, 1, codexTurn, codexPrompt(text), codexDone)
		waitUntil(t, "its turn to end", func() bool { a := agent(); return a.Activity == model.ActivityNeedsYou && a.Title == title })
	}
	b.write(t, 1, codexBegin(1, 0, work))
	turn(title)

	// Attn's hooks wait there for you to trust them: the next node sees that you did.
	waitUntil(t, "the box to say that its hooks wait", func() bool { return codexThere().HooksWaiting != "" })
	refused("on box, attn's hooks in it wait for you: ", "reply", id, "hello")
	if err := os.WriteFile(filepath.Join(b.home, "config.toml"), []byte("# trusted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	killNode(t, b.box)
	waitUntil(t, "the next node there to see them trusted", func() bool {
		hosts, code := attn(t, b.bin, b.env, "host", "list", "--json")
		var held model.Hosts
		if code != 0 || json.Unmarshal([]byte(hosts), &held) != nil {
			return false
		}
		return slices.ContainsFunc(held.Hosts, func(h model.Host) bool {
			hh, _ := h.Harness(model.HarnessCodex)
			return h.Name == "box" && h.State == model.HostConnected && hh.Hooks && hh.HooksWaiting == ""
		})
	})
	waitUntil(t, "its agent back", func() bool { return agent().Activity == model.ActivityNeedsYou })

	// reply replies with text and returns, once it is on the queue there, how that
	// ends.
	const sent = "attn put it on Codex's queue"
	reply := func(text string) <-chan ran {
		t.Helper()
		end := make(chan ran, 1)
		go func() {
			out, code := attn(t, b.bin, b.env, "reply", id, text)
			end <- ran{out, code}
		}()
		waitUntil(t, "a reply on the queue there", func() bool {
			on, err := queuedIn(b.home, codexThread(1))
			return err == nil && slices.ContainsFunc(on, func(q codexQueued) bool { return q.Text == text })
		})
		waitUntil(t, "the daemon to know it's there", func() bool { return strings.Contains(lastReply(t, b.codexTest, id), sent) })
		return end
	}
	taken := func(what string, end <-chan ran) {
		t.Helper()
		if r := <-end; r.code != 0 || !strings.Contains(r.out, "✓ delivered  Codex took the reply") {
			t.Errorf("%s: exit %d\n%s", what, r.code, r.out)
		}
	}
	take := "take " + codexThread(1)
	// lost kills the box's node, which none replaces until back.
	lost := func() (back func()) {
		t.Helper()
		back = holdLock(t, b.box.NodeStartLockFile())
		killNode(t, b.box)
		hostNamed(t, b.bin, b.env, "box", model.HostOffline)
		return back
	}

	end := reply("e2e first reply")
	b.tell(t, pid, take)
	taken("the first reply", end)
	turn("e2e first reply")

	// The connection is cut as one waits, and the node goes on.
	end = reply("e2e cut reply")
	b.cut(t)
	b.tell(t, pid, take)
	taken("a reply whose connection was cut", end)
	turn("e2e cut reply")

	// Codex takes one while no node runs there.
	end = reply("e2e second reply")
	back := lost()
	b.tell(t, pid, take)
	waitUntil(t, "Codex to take it", func() bool { on, err := queuedIn(b.home, codexThread(1)); return err == nil && len(on) == 0 })
	b.write(t, 1, codexTurn, codexPrompt("e2e second reply"), codexDone)
	refused("box isn't answering, so attn can't reach its Codex", "reply", id, "hello")
	back()
	taken("the second reply, taken while the box was out of reach", end)

	// It doesn't: the next node takes it back.
	waitUntil(t, "its agent back", func() bool { return agent().Activity == model.ActivityNeedsYou })
	end = reply("e2e third reply")
	lost()()
	if r := <-end; r.code != 1 || !strings.Contains(r.out, "✖ not delivered  Codex didn't take it within 30s, so attn took it back") {
		t.Errorf("the third reply, never taken: exit %d\n%s", r.code, r.out)
	}
	if on, err := queuedIn(b.home, codexThread(1)); err != nil || len(on) != 0 {
		t.Errorf("%d left on its queue, %v", len(on), err)
	}

	// And one while no daemon runs here.
	end = reply("e2e fourth reply")
	stopDaemon(t, b.bin, b.env, b.attnHome, daemonPID(t, b.attnHome))
	<-end
	b.tell(t, pid, take)
	b.restart(t)
	waitUntil(t, "the fourth reply to be known as delivered", func() bool { return lastReply(t, b.codexTest, id) == "Codex took your reply" })

	adds := ocLines[codexQueued](t, b.home, codexAdds)
	added := make([]string, len(adds))
	for i, q := range adds {
		added[i] = q.Text
	}
	if want := []string{"e2e first reply", "e2e cut reply", "e2e second reply", "e2e third reply", "e2e fourth reply"}; !slices.Equal(added, want) {
		t.Errorf("put on its queue: %q, want each once", added)
	}
	stopDaemon(t, b.bin, b.env, b.attnHome, daemonPID(t, b.attnHome))
	checkLog(t, b.attnHome, slices.Concat(added, []string{codexThread(1), title, accountEmail}))
	for _, path := range []string{b.box.NodeLog(), b.box.QueuedReplies(), b.attnHome.QueuedReplies()} {
		kept, err := os.ReadFile(path)
		if err != nil && (path != b.attnHome.QueuedReplies() || !errors.Is(err, os.ErrNotExist)) {
			t.Error(err)
		}
		if path == b.attnHome.QueuedReplies() && strings.Contains(string(kept), "id") {
			t.Errorf("this machine's own replies hold the box's: %s", kept)
		}
		for _, secret := range append(slices.Clone(added), accountEmail) {
			if strings.Contains(string(kept), secret) {
				t.Errorf("%s holds %q", path, secret)
			}
		}
	}
}

// TestCodexEndsOnASecondNode ends Codexes that a host's node hosts (the real tmux,
// a fake codex), as attn ends one on this Mac: at work, it quits, with the command
// its turn runs. One that no ctrl+c ends is hung up, and what it began ended,
// whatever happens meanwhile, by the node alone: the connection lost, which has
// this Mac say nothing of a failure and nothing begin again once it is back; the
// node killed as it presses, which the next one is asked to begin again, and right
// after it hung up, which the next one goes on with. One archived with the host out
// of reach ends once it is back. What an ending would cut short there is said here
// first. A restart and a move are refused.
func TestCodexEndsOnASecondNode(t *testing.T) {
	b := codexBoxSetup(t)
	b.signedIn(t)
	if err := os.WriteFile(filepath.Join(b.home, "config.toml"), []byte("# trusted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.restart(t)
	waitUntil(t, "the box's Codex to be signed in", func() bool {
		hh, _ := hostNamed(t, b.bin, b.env, "box", model.HostConnected).Harness(model.HarnessCodex)
		return hh.SignedIn != nil && *hh.SignedIn
	})
	start := func(name string, marks ...string) (dir string, a model.Agent) {
		t.Helper()
		dir = b.folder(t, name)
		for _, mark := range marks {
			if err := os.WriteFile(filepath.Join(dir, mark), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir, b.begin(t, dir)
	}
	busy := func(a model.Agent, says string) {
		t.Helper()
		waitUntil(t, "it "+says, func() bool { return hostedAgent(t, b.bin, b.env, a.ID).Busy == says })
	}
	refused := func(says string, args ...string) {
		t.Helper()
		if out, code := attn(t, b.bin, b.env, args...); code == 0 || !strings.Contains(out, says) {
			t.Errorf("attn %q: exit %d\n%s\nwant it refused, saying %q", args, code, out, says)
		}
	}
	// ends has attn end a, and returns once it was pressed ctrl+c at.
	ends := func(a model.Agent, action string) {
		t.Helper()
		before := len(ocLines[int](t, b.home, codexPresses))
		if out, code := attn(t, b.bin, b.env, "agent", action, a.ID, "--end"); code != 0 || !strings.Contains(out, "attn is ending its Codex") {
			t.Fatalf("attn agent %s --end: exit %d\n%s", action, code, out)
		}
		waitUntil(t, "its first ctrl+c", func() bool { return len(ocLines[int](t, b.home, codexPresses)) > before })
	}
	gone := func(what string, pid int) {
		t.Helper()
		waitUntil(t, what+" to end", func() bool { return !alive(pid) })
	}
	left := func(a model.Agent) string {
		t.Helper()
		// It fails with the box out of reach, whose part of it is missing.
		out, code := attn(t, b.bin, b.env, "agent", "show", a.ID, "--json")
		var d model.AgentDetail
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatalf("attn agent show --json: exit %d, %v\n%s", code, err, out)
		}
		return d.Agent.LeftWords()
	}
	nodeLog := func() string {
		t.Helper()
		log, err := os.ReadFile(b.box.NodeLog())
		if err != nil {
			t.Fatal(err)
		}
		return string(log)
	}
	const hungUp, endedLeft = `"msg":"a run attn ends didn't quit on ctrl+c; hanging up","run":"`, `"msg":"ended what a run attn hung up left running","run":"`
	// there is a's run, as its host names it.
	there := func(a model.Agent) string { return strings.TrimPrefix(a.RunID, "box/") }

	// At work. What only this Mac does with an agent, it refuses.
	dir, one := start("e2e-one")
	command := b.atWork(t, 1, one.PID, dir)
	busy(one, "is working")
	refused("is working", "agent", "done", one.ID)
	refused("it runs on box: restarting an agent onto a new version on another host comes later", "agent", "restart", one.ID, "--no-save")
	refused("it runs on box: moving an agent into attn's tmux on another host comes later", "agent", "move", one.ID)
	ends(one, "done")
	gone("the one at work", one.PID)
	gone("its command", command)
	waitUntil(t, "its end to be known here", func() bool { return left(one) == "you marked it done" })

	// Another session of its at work, so that no ctrl+c ends it, and the connection
	// lost as attn presses.
	dir, asks := start("e2e-new")
	command = b.atWork(t, 2, asks.PID, dir)
	b.tell(t, asks.PID, "open "+codexThread(3))
	b.write(t, 3, codexBegin(3, 0, dir), codexTurn, codexPrompt("e2e second task"), codexDone)
	busy(asks, "has 1 other session running")
	refused("has 1 other session running", "agent", "drop", asks.ID)
	before := len(ocLines[int](t, b.home, codexPresses))
	board := runOn(t, exec.Command(b.bin), withTerm(b.env, "xterm-256color"), cvt.NewSafeEmulator(200, 40))
	board.waitFor(t, "it on the board", showsAll("e2e second task"))
	board.send(t, "X")
	board.waitFor(t, "the question", showsAll("Drop “e2e second task”?", "It has 1 other session running."))
	board.send(t, "e")
	board.waitFor(t, "it ending", showsAll("“e2e second task” → dropped; attn is ending its")) // the toast's first line
	waitUntil(t, "its first ctrl+c", func() bool { return len(ocLines[int](t, b.home, codexPresses)) > before })
	back := b.unreachable(t)
	board.send(t, "\x03")
	if err := board.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}
	gone("the one that asks", asks.PID)
	gone("what its other thread ran", command)
	if says := left(asks); says != "you dropped it · its Codex may still run: box isn't answering" {
		t.Errorf("with the box out of reach: %q", says)
	}
	pressed := len(ocLines[int](t, b.home, codexPresses))
	back()
	waitUntil(t, "its end to be known here", func() bool { return left(asks) == "you dropped it" })
	if n := len(ocLines[int](t, b.home, codexPresses)); n != pressed {
		t.Errorf("%d ctrl+c more once the box was back", n-pressed)
	}

	// Archived with the box out of reach: ended once it is back.
	_, far := start("e2e-far")
	back = b.unreachable(t)
	if out, code := attn(t, b.bin, b.env, "agent", "done", far.ID, "--end"); code != 0 || !alive(far.PID) {
		t.Errorf("attn agent done, the box out of reach: exit %d, its Codex alive %v\n%s", code, alive(far.PID), out)
	}
	back()
	gone("the one archived meanwhile", far.PID)

	// The node killed as it presses.
	_, deaf := start("e2e-deaf", codexDeaf)
	command = b.runs(t, deaf.PID, b.folder(t, "e2e-deaf"), "")
	ends(deaf, "drop")
	killNode(t, b.box)
	gone("the one that takes no ctrl+c", deaf.PID)
	gone("the command that its hangup left", command)

	// And right after it hung up one slow to exit.
	_, slow := start("e2e-slow", codexDeaf, codexSlow)
	command = b.runs(t, slow.PID, b.folder(t, "e2e-slow"), "trap '' TERM; ")
	ends(slow, "done")
	waitUntil(t, "the note of its hangup", func() bool {
		noted, err := os.ReadFile(b.box.Hangups())
		return err == nil && strings.Contains(string(noted), there(slow))
	})
	time.Sleep(150 * time.Millisecond) // the hangup itself, a tmux command
	killNode(t, b.box)
	if !alive(slow.PID) || !alive(command) {
		t.Errorf("as the node died: the Codex alive %v, its command %v; want both", alive(slow.PID), alive(command))
	}
	gone("the one slow to exit", slow.PID)
	gone("its command", command)
	waitUntil(t, "their ends to be known here", func() bool { return left(deaf) == "you dropped it" && left(slow) == "you marked it done" })

	by := syscall.SIGHUP.String()
	if got, want := b.ends(t), []codexEnd{{one.PID, codexQuit}, {asks.PID, by}, {far.PID, codexQuit}, {deaf.PID, by}, {slow.PID, by}}; !slices.Equal(got, want) {
		t.Errorf("they ended as %+v\nwant %+v", got, want)
	}
	waitUntil(t, "nothing being hung up", func() bool {
		noted, err := os.ReadFile(b.box.Hangups())
		return err == nil && strings.TrimSpace(string(noted)) == "[]"
	})
	log := nodeLog()
	for _, a := range []model.Agent{asks, deaf, slow} {
		if n, m := strings.Count(log, hungUp+there(a)+`"`), strings.Count(log, endedLeft+there(a)+`"`); n != 1 || m != 1 {
			t.Errorf("the node's log says %d times that it hung %s up and %d that it ended what that left, want once each", n, there(a), m)
		}
	}

	// Each can come back, on its thread.
	waitUntil(t, "resume to go", func() bool {
		out, code := attn(t, b.bin, b.env, "agent", "resume", one.ID)
		if code != 0 && !strings.Contains(out, "try again ") {
			t.Fatalf("attn agent resume: exit %d\n%s", code, out)
		}
		return code == 0
	})
	awaitRows(t, b.bin, b.env, "it back", func(rows []model.Agent) bool {
		return slices.ContainsFunc(rows, func(a model.Agent) bool {
			return a.ID == one.ID && a.Hosted() && a.RunID != one.RunID && a.PID != 0 && a.SessionID == codexThread(1)
		})
	})
	starts := b.starts(t)
	if last := starts[len(starts)-1]; len(starts) != 6 || !slices.Equal(last.Args[:2], []string{"resume", codexThread(1)}) {
		t.Errorf("%d Codexes started, the last with %q; want the five and one resumed", len(starts), last.Args)
	}

	stopDaemon(t, b.bin, b.env, b.attnHome, daemonPID(t, b.attnHome))
	secrets := []string{codexThread(1), codexThread(2), codexThread(3), "e2e task", "e2e second task", "e2e-one", "e2e-new", "e2e-far", "e2e-deaf", "e2e-slow"}
	checkLog(t, b.attnHome, secrets)
	for _, secret := range secrets {
		if strings.Contains(nodeLog(), secret) {
			t.Errorf("the node's log holds %q", secret)
		}
	}
}
