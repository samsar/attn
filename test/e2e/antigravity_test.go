//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// agyTest is an attn that runs a fake Claude, with no session, and fake agys.
type agyTest struct {
	bin, agy string
	home     string // the user's, with agy's .gemini in it
	env      []string
	attnHome home.Home
}

func agySetup(t *testing.T) agyTest {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := filepath.Abs("../../internal/adapter/antigravity/testdata")
	if err != nil {
		t.Fatal(err)
	}
	// By its real path, as agy records folders.
	userHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := agyTest{bin: buildAttn(t), home: userHome, attnHome: shortHome(t)}
	a.agy = copyAs(t, self, agentBin(t, t.TempDir()), "agy")
	srv := tmux.New(a.attnHome.Tmux(), tmux.Options{Env: os.Environ()})
	if installed, err := srv.Find(t.Context()); err == nil {
		t.Cleanup(func() { killTmux(t, a.attnHome, srv, installed) })
	}
	stopDaemonAtEnd(t, a.attnHome)
	a.env = append(os.Environ(),
		"HOME="+a.home,
		"ATTN_HOME="+a.attnHome.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		"ATTN_AGY_BIN="+a.agy,
		agySchemasEnv+"="+schemas,
		"PATH="+filepath.Dir(a.bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	return a
}

// gemini is agy's home.
func (a agyTest) gemini() string { return filepath.Join(a.home, ".gemini") }

// turnOn has the daemon run Antigravity, looking every 2 s, with more in its
// config.yaml.
func (a agyTest) turnOn(t *testing.T, more ...string) {
	t.Helper()
	if out, code := attn(t, a.bin, a.env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(a.attnHome.Config(), []byte("harnesses:\n  antigravity:\n    enabled: true\n"+fullView+strings.Join(more, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, a.bin, a.env)
	watching(t, client.New(a.attnHome.Socket()))
}

// start starts a fake agy with args in a folder of its own called name, on a
// terminal of its own but for a server, returning what hands it a line.
func (a agyTest) start(t *testing.T, name string, more []string, args ...string) (*exec.Cmd, func(line string)) {
	t.Helper()
	cmd := exec.Command(a.agy, args...)
	cmd.Dir = filepath.Join(a.home, "projects", name)
	if err := os.MkdirAll(cmd.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var tty *os.File
	if !slices.Contains(args, "server") {
		tty = openTTY(t)
	}
	return startFIFOHelper(t, cmd, append(slices.Clone(a.env), more...), tty, "agy")
}

// agents are the board's Antigravity agents, by pid, but for those that have
// ended.
func (a agyTest) agents(t *testing.T) map[int]model.Agent {
	t.Helper()
	out := map[int]model.Agent{}
	for _, r := range a.board(t) {
		if r.Activity != model.ActivityEnded {
			out[r.PID] = r
		}
	}
	return out
}

func (a agyTest) board(t *testing.T) (all []model.Agent) {
	t.Helper()
	var board model.Board
	if err := json.Unmarshal(get(t, a.attnHome, "/v1/views/board"), &board); err != nil {
		t.Fatal(err)
	}
	for _, col := range board.Columns {
		for _, r := range col.Rows {
			if r.Harness == model.HarnessAntigravity {
				all = append(all, r)
			}
		}
	}
	return all
}

// await waits until the agent of the agy cmd is as done says, and returns it.
func (a agyTest) await(t *testing.T, what string, cmd *exec.Cmd, done func(model.Agent) bool) model.Agent {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := a.agents(t)
		if r, ok := got[cmd.Process.Pid]; ok && done(r) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 20s for %s; the board's Antigravity agents: %+v", what, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (a agyTest) status(t *testing.T) model.HarnessStatus {
	t.Helper()
	var st model.Status
	if err := json.Unmarshal(get(t, a.attnHome, "/v1/status"), &st); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessAntigravity })
	if i < 0 {
		t.Fatalf("the daemon runs no Antigravity: %+v", st.Harnesses)
	}
	return st.Harnesses[i]
}

func isRunning(a model.Agent) bool  { return a.Activity == model.ActivityRunning }
func isTurnDone(a model.Agent) bool { return a.Because == model.BecauseTurnDone }

func asksFor(tool string) func(model.Agent) bool {
	return func(a model.Agent) bool {
		return a.State == model.StateNeedsYou && a.Pending != nil && a.Pending.Tool == tool
	}
}

// Two agys in two terminals, seen by what agy keeps alone: before a prompt, at
// work, waiting for an approval, for an answer and for a subagent's, done, and
// ended in order or killed. With no plugin of attn's in agy, attn puts nothing in its
// home, and refuses in words what it doesn't do for Antigravity yet; its log names no
// prompt and no account.
func TestAntigravityOnTheBoard(t *testing.T) {
	a := agySetup(t)
	a.turnOn(t)
	if got := a.agents(t); len(got) != 0 {
		t.Fatalf("with no agy: %+v", got)
	}

	one, send := a.start(t, "one", nil)
	r := a.await(t, "an agy with no prompt yet", one, isTurnDone)
	if r.TTY != ttyOf(t, one.Process.Pid) || r.Cwd != one.Dir || r.SessionID != "" || r.State != model.StateNeedsYou || r.Version != agyVersion {
		t.Errorf("with no prompt yet: %+v", r)
	}
	send("prompt e2e planted words, five of them")
	first := a.await(t, "its first turn", one, isRunning)
	if first.ID != r.ID || first.Title != "e2e planted words, five" || first.SessionID == "" || first.State != model.StateRunning {
		t.Errorf("at work: %+v", first)
	}

	two, sendTwo := a.start(t, "two", nil, "--no-server", "-i", "e2e second")
	a.await(t, "the second at work", two, isRunning)
	sendTwo("waits ask_question")
	if r := a.await(t, "a question", two, asksFor("ask_question")); r.Because != model.BecauseQuestion {
		t.Errorf("a question: %+v", r)
	}

	send("waits run_command")
	r = a.await(t, "an approval", one, asksFor("run_command"))
	if r.ID != first.ID || r.Because != model.BecauseApproval || r.Detail != "approve run_command" {
		t.Errorf("an approval: %+v", r)
	}
	send("answer yes")
	a.await(t, "it to go on", one, isRunning)
	send("agent prompt look around")
	send("agent waits write_file")
	r = a.await(t, "a subagent's approval", one, asksFor("write_file"))
	if r.ID != first.ID || r.SessionID != first.SessionID {
		t.Errorf("a subagent's approval: %+v", r)
	}
	send("agent answer no")
	a.await(t, "it to go on again", one, isRunning)
	// Its turn over, it is at work for as long as its subagent is.
	send("agent prompt look further")
	send("stop")
	r = a.await(t, "its subagent alone at work", one, func(r model.Agent) bool { return r.Detail == "1 subagent" })
	if r.ID != first.ID || r.State != model.StateRunning || !isRunning(r) {
		t.Errorf("its turn over, a subagent at work: %+v", r)
	}
	send("agent stop")
	a.await(t, "its turn's end", one, isTurnDone)
	// With a command alone left, its turn is done, and says so.
	send("prompt run the tests")
	a.await(t, "its next turn", one, isRunning)
	send("stop left")
	r = a.await(t, "its turn's end, a command left", one, func(r model.Agent) bool { return r.Detail == "turn done · a shell running" })
	if r.ID != first.ID || r.State != model.StateNeedsYou || !isTurnDone(r) {
		t.Errorf("its turn over, a command left: %+v", r)
	}
	send("wakes")
	a.await(t, "it to go on by itself", one, isRunning)
	send("stop")
	r = a.await(t, "its end, nothing left", one, func(r model.Agent) bool { return isTurnDone(r) && r.Detail == "turn done" })
	// A turn over before attn looks again is news all the same.
	send("prompt and once more")
	send("stop")
	if again := a.await(t, "the end of a short turn", one, func(now model.Agent) bool { return isTurnDone(now) && now.Since.After(r.Since) }); again.ID != first.ID || !again.Unread {
		t.Errorf("after a short turn: %+v", again)
	}
	if r := a.agents(t)[two.Process.Pid]; !asksFor("ask_question")(r) {
		t.Errorf("the second, meanwhile: %+v", r)
	}

	// A new conversation in the same agy is the same agent.
	send("clear")
	r = a.await(t, "its next conversation", one, func(r model.Agent) bool { return r.SessionID != "" && r.SessionID != first.SessionID })
	if r.ID != first.ID {
		t.Errorf("after /clear: %+v, was %s", r, first.ID)
	}

	second := a.agents(t)[two.Process.Pid].ID
	a.refusals(t, second)
	if r := a.agents(t)[two.Process.Pid]; r.ID != second || !asksFor("ask_question")(r) {
		t.Errorf("the second, after what attn refused: %+v", r)
	}

	if out, _ := attn(t, a.bin, a.env, "doctor"); !strings.Contains(out, "; antigravity (Antigravity "+agyVersion+"); not found: OpenCode, Codex\n") ||
		!strings.Contains(out, a.agy+" (ATTN_AGY_BIN); attn reads its conversations in "+a.gemini()) ||
		!strings.Contains(out, "not installed in "+filepath.Join(a.gemini(), "config", "plugins", "attn")+": attn install hooks puts it there") {
		t.Errorf("attn doctor:\n%s", out)
	}

	// One ends in order, the other is killed.
	if err := one.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	one.Wait()
	two.Process.Kill()
	two.Wait()
	waitUntil(t, "both to have ended", func() bool { return len(a.agents(t)) == 0 })
	ended := map[string]string{first.ID: "ended · its terminal closed, or it was stopped", second: "ended · it crashed or was killed"}
	board := a.board(t)
	if len(board) != len(ended) {
		t.Errorf("both ended: %+v", board)
	}
	for _, r := range board {
		if want, ok := ended[r.ID]; !ok || r.Because != model.BecauseExited || r.Detail != want {
			t.Errorf("ended: %+v, want it %q", r, want)
		}
	}
	// One that quits before it has a conversation is gone.
	quit, _ := a.start(t, "three", nil)
	a.await(t, "a third", quit, isTurnDone)
	if err := quit.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	quit.Wait()
	waitUntil(t, "the one that quit to be gone", func() bool { return len(a.board(t)) == 2 })

	checkLog(t, a.attnHome, []string{"planted", "e2e second", "look around", "look further", "run the tests", "once more", agyAccount, "projects/one"})
}

func says(word string) func(model.Agent) bool {
	return func(a model.Agent) bool {
		return a.Activity == model.ActivityUnknown && strings.Contains(a.Detail, word)
	}
}

// Two agys on one conversation, and a third that came and went while attn was down.
// Neither is shown as what the steps say, which the other can have changed, and the
// one that stayed is known again with its own next reply, not with a restart of attn.
func TestAntigravityTwoOnOneConversation(t *testing.T) {
	const (
		both = "another agy has this conversation, or a subagent's, open too"
		left = "another agy used this conversation, or a subagent's"
	)
	a := agySetup(t)
	a.turnOn(t)
	one, send := a.start(t, "one", nil)
	send("prompt e2e planted words")
	send("waits run_command")
	first := a.await(t, "an approval", one, asksFor("run_command"))
	alone, _ := a.start(t, "alone", nil, "-i", "e2e elsewhere")
	a.await(t, "one on a conversation of its own", alone, isRunning)

	two, sendTwo := a.start(t, "two", nil, "--conversation", first.SessionID)
	a.await(t, "the first, with a second there", one, says(both))
	if r := a.await(t, "the second there", two, says(both)); r.ID == first.ID || r.SessionID != first.SessionID {
		t.Errorf("the second: %+v, the first is %s", r, first.ID)
	}
	sendTwo("clear")
	if r := a.await(t, "the first, once the second has gone on", one, says(left)); r.ID != first.ID || r.Pending != nil {
		t.Errorf("once the second has gone on: %+v, was %s", r, first.ID)
	}
	a.await(t, "the second on a conversation of its own", two, isTurnDone)

	restart(t, a.bin, a.env)
	watching(t, client.New(a.attnHome.Socket()))
	a.await(t, "the first, after a restart of attn", one, says(left))
	send("answer yes")
	a.await(t, "it to go on", one, isRunning)
	send("waits write_file")
	a.await(t, "its next approval", one, asksFor("write_file"))

	// attn never sees the third: it reads of its visit.
	_, pid, err := daemon.ProbeLock(a.attnHome.PIDFile())
	if err != nil {
		t.Fatal(err)
	}
	stopDaemon(t, a.bin, a.env, a.attnHome, pid)
	three, sendThree := a.start(t, "three", nil, "--conversation", first.SessionID)
	sendThree("clear") // answered once it has been there
	if err := three.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	three.Wait()
	restart(t, a.bin, a.env)
	watching(t, client.New(a.attnHome.Socket()))
	a.await(t, "the first, after a visit attn didn't see", one, says(left))
	send("answer yes")
	send("stop")
	if r := a.await(t, "its turn's end", one, isTurnDone); r.ID != first.ID {
		t.Errorf("at its end: %+v, was %s", r, first.ID)
	}
	a.await(t, "the one nobody visited", alone, isRunning)

	checkLog(t, a.attnHome, []string{"planted", "e2e elsewhere", first.SessionID})
}

// refusals checks what attn says to doing with id, a live Antigravity agent you
// started, what it doesn't.
func (a agyTest) refusals(t *testing.T, id string) {
	t.Helper()
	for _, tt := range []struct {
		args []string
		says string
	}{
		{[]string{"reply", id, "yes"}, "attn replies only to the agents it started"},
		{[]string{"agent", "restart", id}, "attn restarts only the agents it started (attn new)"},
		{[]string{"agent", "done", id, "--end"}, "attn never ends an Antigravity it didn't start"},
	} {
		if out, code := attn(t, a.bin, a.env, tt.args...); code == 0 || !strings.Contains(out, tt.says) {
			t.Errorf("attn %s: exit %d, want %q\n%s", strings.Join(tt.args, " "), code, tt.says, out)
		}
	}
}

// files is each file and folder of agy's config, with a file's text.
func (a agyTest) files(t *testing.T) []string {
	t.Helper()
	return filesIn(t, filepath.Join(a.gemini(), "config"))
}

func filesIn(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil || e.IsDir() {
			out = append(out, path)
			return err
		}
		b, err := os.ReadFile(path)
		out = append(out, path+" "+string(b))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// enabled: false turns Antigravity off: nothing attn says speaks of
// agy, though one waits for you and ATTN_AGY_BIN names it: not the board, status,
// doctor, usage or the log. attn runs no agy, also not for your limits, and changes
// nothing in its home; nor does attn install hooks.
func TestAntigravityOff(t *testing.T) {
	a := agySetup(t)
	dir := t.TempDir()
	asked := filepath.Join(dir, "asked")
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte("#!/bin/sh\necho \"$*\" >> '"+asked+"'\necho "+agyVersion+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.env = append(a.env, "ATTN_AGY_BIN="+filepath.Join(dir, "agy"), "PATH="+filepath.Dir(a.bin)+":"+dir+":/usr/bin:/bin")
	_, send := a.start(t, "one", nil)
	send("prompt e2e task")
	send("waits run_command")
	before := filesIn(t, a.gemini())

	ofAgy := regexp.MustCompile(`(?i)antigravity|\bagy\b|gemini`)
	silent := func(what, said string) {
		t.Helper()
		if found := ofAgy.FindString(strings.ReplaceAll(said, t.Name(), "")); found != "" { // the name is in each temp folder's
			t.Errorf("%s speaks of %q:\n%s", what, found, said)
		}
	}
	for _, file := range []string{
		"harnesses:\n  antigravity:\n    enabled: false\n",
		"harnesses:\n  antigravity:\n    enabled: false\n    path: " + filepath.Join(dir, "agy") + "\n",
	} {
		if err := errors.Join(a.attnHome.Ensure(slog.New(slog.DiscardHandler)), os.WriteFile(a.attnHome.Config(), []byte(file+fullView), 0o600)); err != nil {
			t.Fatal(err)
		}
		restart(t, a.bin, a.env)
		watching(t, client.New(a.attnHome.Socket()))
		time.Sleep(5 * time.Second) // two looks with a board open
		for _, args := range [][]string{{"install", "hooks"}, {"agents", "--plain"}, {"status"}, {"status", "--json"}, {"doctor"}, {"usage", "--refresh"}, {"usage", "--json"}} {
			out, _ := attn(t, a.bin, a.env, args...)
			silent(fmt.Sprintf("with %q, attn %s", file, strings.Join(args, " ")), out)
		}
		silent("the board", string(get(t, a.attnHome, "/v1/views/board")))
	}
	log, err := os.ReadFile(a.attnHome.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	silent("the daemon's log", string(log))
	if after := filesIn(t, a.gemini()); !slices.Equal(after, before) {
		t.Errorf("agy's home holds %q, was %q", after, before)
	}
	if runs, err := os.ReadFile(asked); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("attn ran agy: %q (%v)", runs, err)
	}
	if _, err := os.Stat(a.attnHome.Agy()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("attn made a home of its own for agy: %v", err)
	}
}

// asked is each time an agy was asked for the usage.
func (a agyTest) asked(t *testing.T) (all []agyQuestion) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(a.home, agyAsked))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(b)) {
		if !strings.HasSuffix(line, "\n") {
			break // it is being written
		}
		var q agyQuestion
		if err := json.Unmarshal([]byte(line), &q); err != nil {
			t.Fatal(err)
		}
		all = append(all, q)
	}
	return all
}

// While attn's own agy is asked, there is one agy more on this Mac, which is nobody's
// agent: the board, attn status, attn doctor and the log know of yours alone, and
// count none that they left out or couldn't see.
func TestAntigravityUsageWhileItIsAsked(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("attn asks on a Mac alone")
	}
	a := agySetup(t)
	one, send := a.start(t, "one", nil)
	send("prompt e2e task")
	holds := filepath.Join(a.home, agyHolds)
	if err := os.WriteFile(holds, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.turnOn(t)
	waitUntil(t, "agy to be asked", func() bool { return len(a.asked(t)) == 1 })
	q, began := a.asked(t)[0], time.Now()
	waitUntil(t, "two looks meanwhile", func() bool { return a.status(t).Poll.LastSuccessAt.After(began.Add(2 * time.Second)) })

	var board model.Board
	out, code := attn(t, a.bin, a.env, "agents", "--json")
	if err := json.Unmarshal([]byte(out), &board); err != nil || code != 0 {
		t.Fatalf("attn agents --json: exit %d, %v\n%s", code, err, out)
	}
	var pids []int
	for _, col := range board.Columns {
		for _, r := range col.Rows {
			pids = append(pids, r.PID)
		}
	}
	if !slices.Equal(pids, []int{one.Process.Pid}) {
		t.Errorf("attn agents --json has the agents of %d, want %d alone; attn's own is %d", pids, one.Process.Pid, q.PID)
	}
	var st model.Status
	out, code = attn(t, a.bin, a.env, "status", "--json")
	if err := json.Unmarshal([]byte(out), &st); err != nil || code != 0 {
		t.Fatalf("attn status --json: exit %d, %v\n%s", code, err, out)
	}
	i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessAntigravity })
	if i < 0 {
		t.Fatalf("attn status --json knows no Antigravity:\n%s", out)
	}
	if p := st.Harnesses[i].Poll; p.IgnoredEntries != 0 || p.SkippedEntries != 0 || p.LastError != "" {
		t.Errorf("attn status --json: %d ignored, %d skipped, %q", p.IgnoredEntries, p.SkippedEntries, p.LastError)
	}
	out, _ = attn(t, a.bin, a.env, "doctor")
	if !regexp.MustCompile(`(?m)^✓ antigravity +` + regexp.QuoteMeta(a.agy) + ` \(ATTN_AGY_BIN\); attn reads its conversations in ` + regexp.QuoteMeta(a.gemini())).MatchString(out) {
		t.Errorf("attn doctor:\n%s", out)
	}
	if err := syscall.Kill(q.PID, 0); err != nil {
		t.Fatalf("attn's own agy was gone before all that was looked at: %v", err)
	}
	if err := os.Remove(holds); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "its answer", func() bool { return a.status(t).Usage != nil && a.status(t).Usage.Cache == model.UsageCached })

	stopDaemon(t, a.bin, a.env, a.attnHome, daemonPID(t, a.attnHome))
	log, err := os.ReadFile(a.attnHome.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if named := regexp.MustCompile(fmt.Sprintf(`.*("pid":%d\b|can't look at).*`, q.PID)).FindString(string(log)); named != "" {
		t.Errorf("the log names attn's own agy, %d: %s", q.PID, named)
	}
	checkLog(t, a.attnHome, []string{"planted"})
}

// An agy that takes its time to say its version the first time it runs, as after an
// update on a busy Mac, is known for what it is a moment later all the same: attn
// shows its version, and asks it for your limits, by itself or at your word.
func TestAntigravityVersionThatIsSlow(t *testing.T) {
	const numbers = `(?s)Gemini Models\n5h\s+50% used .+Claude and GPT models\n`
	for _, yours := range []bool{false, true} {
		t.Run(fmt.Sprintf("at your word %t", yours), func(t *testing.T) {
			a := agySetup(t)
			a.env = append(a.env, refreshesEnv+"="+filepath.Join(t.TempDir(), "refreshes"))
			slow := filepath.Join(filepath.Dir(a.agy), agySlow)
			if err := os.WriteFile(slow, []byte("3s"), 0o600); err != nil {
				t.Fatal(err)
			}
			one, send := a.start(t, "one", nil)
			send("prompt e2e task")
			a.turnOn(t)
			if yours && runtime.GOOS == "darwin" {
				if out, code := attn(t, a.bin, a.env, "usage", "--refresh"); code != 0 || !regexp.MustCompile(numbers).MatchString(out) {
					t.Errorf("attn usage --refresh: exit %d\n%s", code, out)
				}
			}
			waitUntil(t, "its version", func() bool { return a.status(t).Version == agyVersion })
			if _, err := os.Stat(slow); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("it wasn't slow: %v", err)
			}
			a.await(t, "its first turn", one, isRunning)
			if runtime.GOOS == "darwin" {
				waitUntil(t, "its limits", func() bool {
					out, _ := attn(t, a.bin, a.env, "usage")
					return regexp.MustCompile(numbers).MatchString(out)
				})
				if n := len(a.asked(t)); n != 1 {
					t.Errorf("asked for them %d times, want once", n)
				}
			}
		})
	}
}

// running is the pid that a fake wrote to file as it began, 0 where there is none or it
// has ended.
func running(t *testing.T, file string) int {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil {
		return 0 // not written yet
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		return pid
	}
	if err := os.Remove(file); err != nil { // the pid may be another's from now on
		t.Fatal(err)
	}
	return 0
}

// end kills what running finds.
func end(t *testing.T, file string) {
	t.Helper()
	if pid := running(t, file); pid != 0 {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Error(err)
		}
	}
}

// slowly has the agy that is asked its version next take as long as takes says, or until
// the test ends, and returns what says of that one whether it runs yet, or still, and
// whether the folder it was asked in is there.
func (a agyTest) slowly(t *testing.T, temp, takes string) func() (runs, folder bool) {
	t.Helper()
	dir := filepath.Dir(a.agy)
	pid := filepath.Join(dir, agySlowPID)
	end(t, pid) // the one before
	t.Cleanup(func() { end(t, pid) })
	if err := errors.Join(os.RemoveAll(pid), os.WriteFile(filepath.Join(dir, agySlow), []byte(takes), 0o600)); err != nil {
		t.Fatal(err)
	}
	return func() (runs, folder bool) {
		homes, err := filepath.Glob(filepath.Join(temp, "attn-agy-*"))
		if err != nil {
			t.Fatal(err)
		}
		return running(t, pid) != 0, len(homes) > 0
	}
}

// An agy that is asked its version as the daemon stops ends with it, though it would
// have hung for good.
func TestAntigravityVersionAsTheDaemonStops(t *testing.T) {
	a := agySetup(t)
	temp := t.TempDir()
	a.env = append(a.env, "TMPDIR="+temp)
	a.turnOn(t)
	for i := range 3 {
		if out, code := attn(t, a.bin, a.env, "daemon", "stop"); code != 0 {
			t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
		}
		asked := a.slowly(t, temp, "1h")
		if out, code := attn(t, a.bin, a.env, "agents", "--plain"); code != 0 {
			t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
		}
		waitUntil(t, "agy to be asked its version", func() bool {
			runs, _ := asked()
			return runs
		})
		if out, code := attn(t, a.bin, a.env, "daemon", "stop"); code != 0 {
			t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
		}
		// The daemon doesn't wait for the agy it kills, so that one may take a moment.
		waitUntil(t, fmt.Sprintf("agy to be gone after stop %d", i+1), func() bool {
			runs, _ := asked()
			return !runs
		})
	}
}

// An agy that hangs as attn doctor asks its version costs that alone: every finding is
// there within the 9 s that --json has, and no agy nor folder is left. Without --json
// it is the same, and where Claude's sign-in hangs too, that costs its own finding alone.
func TestDoctorAntigravityHangs(t *testing.T) {
	a := agySetup(t)
	temp := t.TempDir()
	a.env = append(a.env, "TMPDIR="+temp)
	a.turnOn(t)
	waitUntil(t, "the daemon to know its version", func() bool { return a.status(t).Version == agyVersion })
	const signIn = "pass signin"
	topics := func(out string) (all []string, harnesses string) {
		t.Helper()
		var d struct{ Findings []model.Finding }
		if err := json.Unmarshal([]byte(out), &d); err != nil {
			t.Fatalf("attn doctor --json: %v\n%s", err, out)
		}
		for _, f := range d.Findings {
			all = append(all, f.Verdict+" "+f.Topic)
			if f.Topic == "harnesses" {
				harnesses = f.Text
			}
		}
		return all, harnesses
	}
	out, _ := attn(t, a.bin, a.env, "doctor", "--json")
	want, says := topics(out)
	if len(want) < 10 || !slices.Contains(want, signIn) || !strings.Contains(says, "antigravity (Antigravity "+agyVersion+")") {
		t.Fatalf("with an agy that answers: %q, %q", want, says)
	}
	claude := filepath.Join(t.TempDir(), "claude.pid")
	t.Cleanup(func() { end(t, claude) })
	for _, tt := range []struct {
		name        string
		args        []string
		claudeToo   bool
		least, most time.Duration
	}{
		// The daemon gives --json 12 s.
		{"--json", []string{"doctor", "--json"}, false, 3 * time.Second, 12 * time.Second},
		{"--json, and claude hangs", []string{"doctor", "--json"}, true, 8 * time.Second, 12 * time.Second},
		{"in a terminal", []string{"doctor"}, false, 3 * time.Second, 15 * time.Second},
	} {
		env, want := a.env, slices.Clone(want)
		const unknown = "antigravity (Antigravity, its version unknown: agy --version took too long or failed)"
		if tt.claudeToo {
			env = append(slices.Clone(env), authHangsEnv+"="+claude)
			want[slices.Index(want, signIn)] = "warn signin"
		}
		asked := a.slowly(t, temp, "1h")
		began := time.Now()
		out, _ := attn(t, a.bin, env, tt.args...)
		took := time.Since(began)
		t.Logf("%s: %s", tt.name, took)
		if took < tt.least || took > tt.most {
			t.Errorf("%s: it took %s", tt.name, took)
		}
		if runs, folder := asked(); runs || folder {
			t.Errorf("%s: agy still runs: %t; its folder is still there: %t", tt.name, runs, folder)
		}
		if running(t, claude) != 0 {
			t.Errorf("%s: claude still runs", tt.name)
		}
		if !strings.Contains(out, unknown) {
			t.Errorf("%s: it doesn't say that agy was slow:\n%s", tt.name, out)
		}
		if len(tt.args) == 1 {
			continue
		}
		got, _ := topics(out)
		if tt.claudeToo && took > 8500*time.Millisecond {
			// On a slow machine nothing may be left of the 9 s for the hosts, the last.
			hosts := func(f string) bool { return strings.HasSuffix(f, " hosts") }
			got, want = slices.DeleteFunc(got, hosts), slices.DeleteFunc(want, hosts)
			t.Logf("%s: hosts isn't compared", tt.name)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: it finds %q, want %q", tt.name, got, want)
		}
	}
}

// Your limits as agy says them, once one has run here: with a board open attn has
// it ask, once, in a home of attn's own, which leaves yours as it was. After a
// question that failed attn asks nothing by itself, also once it starts anew, until
// attn usage --refresh has a good answer. Where agy keeps its sign-in in a file, the
// numbers go. On Linux attn asks nothing, and says so. Nothing it says repeats
// agy's words.
func TestAntigravityUsage(t *testing.T) {
	a := agySetup(t)
	a.env = append(a.env, refreshesEnv+"="+filepath.Join(t.TempDir(), "refreshes"), "ANTIGRAVITY_CSRF_TOKEN=planted-token")
	own := a.attnHome.Agy()
	usage := func(what, want string) {
		t.Helper()
		waitForOutputWithin(t, what, 30*time.Second, func() (string, bool) {
			out, _ := attn(t, a.bin, a.env, "usage")
			_, ofAgy, _ := strings.Cut(out, "\nantigravity ")
			return out, regexp.MustCompile(`^\s*` + regexp.QuoteMeta(a.gemini()) + `\n` + want + `$`).MatchString(ofAgy)
		})
	}
	refresh := func(code int, want string) {
		t.Helper()
		out, got := attn(t, a.bin, a.env, "usage", "--refresh")
		if got != code || !strings.Contains(out, want) || strings.Contains(out, "planted") {
			t.Fatalf("attn usage --refresh: exit %d, want %d and %q, and no words of agy's:\n%s", got, code, want, out)
		}
	}
	asked := func(times int) []agyQuestion {
		t.Helper()
		all := a.asked(t)
		if len(all) != times {
			t.Fatalf("agy was asked %d times, want %d: %+v", len(all), times, all)
		}
		return all
	}
	// But for what tells SQLite's readers of each other, attn's among them.
	yours := func() []string {
		t.Helper()
		return slices.DeleteFunc(filesIn(t, a.gemini()), func(file string) bool { return strings.Contains(file, ".db-shm ") })
	}
	const (
		none    = `limit\s+–\nAntigravity has reported no usage yet`
		failed  = none + `; attn's last refresh, \d+s ago, failed: `
		numbers = `Gemini Models\n5h\s+50% used · resets .+\n7d\s+25% used · resets .+\nas of\s+\d+s ago\n` +
			`Claude and GPT models\n5h\s+0% used\n7d\s+0% used\nas of\s+\d+s ago\n`
		stopped = "agy usage --json exited with status 3, so attn stopped asking until "
	)

	a.turnOn(t)
	refresh(0, "attn: Antigravity wasn't asked for its limits: ")
	usage("no agy has run", none+`\n`)
	asked(0)

	one, send := a.start(t, "one", nil)
	send("prompt e2e task")
	a.await(t, "its first turn", one, isRunning)
	if runtime.GOOS != "darwin" {
		const onlyMac = "attn asks Antigravity for it on a Mac alone so far"
		usage("why it isn't asked", failed+onlyMac+`\n`)
		refresh(1, "attn: Antigravity's limits weren't fetched: "+onlyMac+"\n")
		asked(0)
		if _, err := os.Stat(own); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("attn made a home of its own for agy: %v", err)
		}
		return
	}
	usage("agy's numbers", numbers)
	q := asked(1)[0]
	if want := []string{"--gemini_dir=" + own, "--log-file=/dev/null", "usage", "--json"}; !slices.Equal(q.Args, want) {
		t.Errorf("asked with %q, want %q", q.Args, want)
	}
	if want := []string{"AGY_CLI_DISABLE_AUTO_UPDATE=1", "ATTN_INTERNAL=1"}; !slices.Equal(q.Env, want) {
		t.Errorf("asked with %q of agy's and attn's variables, want %q", q.Env, want)
	}
	if dir, err := filepath.EvalSymlinks(own); err != nil || q.Dir != dir {
		t.Errorf("asked in %q, want %q (%v)", q.Dir, dir, err)
	}
	if info, err := os.Stat(own); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("attn's own home for agy: %v (%v)", info, err)
	}
	before := yours()
	if _, err := os.Stat(filepath.Join(a.gemini(), "antigravity-cli", "cache")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the question wrote in agy's home: %v", err)
	}
	if out, code := attn(t, a.bin, a.env, "status"); code != 0 || !regexp.MustCompile(`antigravity .* · usage from \d+s ago · refreshed \d+s ago\n`).MatchString(out) {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}
	refresh(0, "attn: Antigravity was asked for its limits a moment ago, and isn't again within 30 s")
	asked(1)

	fails, note := filepath.Join(a.home, agyFails), filepath.Join(own, "attn-asked")
	if err := os.WriteFile(fails, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, a.bin, a.env) // which hasn't asked, so --refresh does at once
	refresh(1, "attn: Antigravity's limits weren't fetched: "+stopped)
	asked(2)
	if err := os.Remove(fails); err != nil {
		t.Fatal(err)
	}
	restart(t, a.bin, a.env)
	watching(t, client.New(a.attnHome.Socket()))
	usage("why it isn't asked again", failed+stopped+`\w+ \d+ \d\d:\d\d: attn usage --refresh asks now\n`)
	asked(2)
	if _, err := os.Stat(note); err != nil {
		t.Errorf("the note of a question in doubt: %v", err)
	}

	refresh(0, "50% used")
	usage("agy's numbers again", numbers)
	asked(3)
	if _, err := os.Stat(note); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a good answer leaves the note of a question in doubt: %v", err)
	}
	restart(t, a.bin, a.env)
	watching(t, client.New(a.attnHome.Socket()))
	usage("the numbers of a question of attn's own", numbers)
	asked(4)
	if after := yours(); !slices.Equal(after, before) {
		t.Errorf("agy's home holds %q, was %q", after, before)
	}

	if err := os.WriteFile(filepath.Join(a.gemini(), "antigravity-cli", "antigravity-oauth-token-unified"), []byte("planted-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	const inFile = "agy here keeps its sign-in in a file, and attn asks for the Keychain's account alone, which can be another"
	refresh(1, "attn: Antigravity's limits weren't fetched: "+inFile+"\n")
	usage("no numbers of what can be another account", failed+inFile+`\n`)
	asked(4)
	stopDaemon(t, a.bin, a.env, a.attnHome, daemonPID(t, a.attnHome))
	checkLog(t, a.attnHome, []string{"planted"})
}

// With attn's plugin in agy, which attn install hooks puts there, a turn's end is
// known as it comes, and an approval no hook tells of stays on the board. An event
// goes to the agent whose own agy ran the hook: one of a shared server's, or of a
// headless agy that the agent runs, for the conversation the agent is on, changes
// nothing of it. attn uninstall hooks takes the plugin out, and leaves the rest as it
// was.
func TestAntigravityHooks(t *testing.T) {
	a := agySetup(t)
	yours := filepath.Join(a.gemini(), "config", "plugins", "yours", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(yours), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(yours, []byte(`{"yours":{"Stop":[{"type":"command","command":"echo '{}'"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := a.files(t)
	a.turnOn(t)
	plugin := filepath.Join(a.gemini(), "config", "plugins", "attn")
	if out, code := attn(t, a.bin, a.env, "install", "hooks"); code != 0 || !strings.Contains(out, "installed its plugin in "+plugin) {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	waitUntil(t, "attn to see its plugin", func() bool { return a.status(t).Hooks.Installed })
	const itsTab, anotherTab = "0D5F2A6E-1111-4222-8333-944455556666", "0D5F2A6E-1111-4222-8333-000000000000"
	one, send := a.start(t, "one", []string{"ITERM_SESSION_ID=w0t1p0:" + itsTab})
	send("prompt e2e task")
	a.await(t, "its first turn, heard of", one, func(r model.Agent) bool { return isRunning(r) && !r.HeardAt.IsZero() })
	events := func() model.Hooks { return a.status(t).Hooks }
	if h := events(); !h.Installed || h.Events != 1 || h.Unmatched.Total() != 0 {
		t.Errorf("after one event: %+v", h)
	}
	send("stop")
	done := a.await(t, "its turn's end", one, isTurnDone)
	if h := events(); h.Events != 2 || h.Unmatched.Total() != 0 {
		t.Errorf("after its turn: %+v", h)
	}

	// Events for its conversation that its own agy didn't run.
	send("prompt go on")
	at := a.await(t, "its next turn", one, isRunning)
	_, sendServer := a.start(t, "server", []string{"ITERM_SESSION_ID=w0t2p0:" + anotherTab}, "server", "start")
	heard := a.agents(t)[one.Process.Pid].HeardAt
	sendServer("hook Stop " + at.SessionID)
	send("run -p --conversation " + at.SessionID + " e2e aside")
	waitUntil(t, "the daemon to take all of them in", func() bool { return events().Events == 6 })
	for range 15 {
		r := a.agents(t)[one.Process.Pid]
		if !isRunning(r) || !r.HeardAt.Equal(heard) || r.ID != done.ID || r.SessionID != at.SessionID {
			t.Fatalf("after another's events: %+v, heard at %v before", r, heard)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if got := a.agents(t); len(got) != 1 {
		t.Errorf("the server and the headless one are no agents: %+v", got)
	}
	send("waits run_command")
	a.await(t, "an approval", one, asksFor("run_command"))
	time.Sleep(3 * time.Second) // a look with a board open, and more
	if r := a.agents(t)[one.Process.Pid]; !asksFor("run_command")(r) {
		t.Errorf("the approval, a look later: %+v", r)
	}
	send("answer yes")
	a.await(t, "it to go on", one, isRunning)
	send("stop")
	a.await(t, "the end of its next turn", one, isTurnDone)

	// Turned off in agy, the plugin waits for you, and runs nothing.
	config := filepath.Join(a.gemini(), "config", "config.json")
	beside := config + ".new" // attn runs, and mustn't find half of it
	if err := errors.Join(os.WriteFile(beside, []byte(`{"plugins":{"attn":{"enabled":false}}}`), 0o600), os.Rename(beside, config)); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "attn to see its plugin turned off", func() bool { h := events(); return !h.Installed && h.Waiting == "run agy plugin enable attn" })
	send("prompt unheard")
	a.await(t, "a turn no hook tells of", one, isRunning)
	if h := events(); h.Events != 8 {
		t.Errorf("events of a plugin turned off: %+v", h)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}

	out, code := attn(t, a.bin, a.env, "uninstall", "hooks")
	if code != 0 || !strings.Contains(out, "removed its plugin from "+plugin) {
		t.Errorf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if after := a.files(t); !slices.Equal(after, before) {
		t.Errorf("attn uninstall hooks left %q, want %q", after, before)
	}
	checkLog(t, a.attnHome, []string{"e2e task", "e2e aside", "go on", "unheard", "planted", itsTab, anotherTab})
}

// What an agy's agent says and does shows as it goes: a call before its result, one
// you said no to, a subagent with its own transcript, a command it left running with
// its output, and after a rewind what came in place of what you took back. attn's
// commands and attn mcp read it, the card has the model and the tokens, and the
// stats count each reply once, over a restart too. attn changes nothing of agy's,
// and logs none of it.
func TestAntigravityView(t *testing.T) {
	a := agySetup(t)
	a.turnOn(t)
	cmd, send := a.start(t, "one", nil)
	id := a.await(t, "an agy with no prompt yet", cmd, isTurnDone).ID
	for _, command := range []string{"log", "work"} {
		if out, code := attn(t, a.bin, a.env, "agent", command, id); code == 0 || !strings.Contains(out, id+" has no conversation yet") {
			t.Errorf("before a prompt, attn agent %s: exit %d\n%s", command, code, out)
		}
	}
	c := client.New(a.attnHome.Socket())
	reads := func(when string, q model.TranscriptQuery, want ...string) model.Transcript {
		t.Helper()
		tr, err := c.Transcript(t.Context(), id, q)
		if err != nil {
			t.Fatal(err)
		}
		if got := shownLines(tr.Records); !slices.Equal(got, want) {
			t.Errorf("%s, it reads\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		return tr
	}
	works := func(when, want string) []model.WorkItem {
		t.Helper()
		w, err := c.Work(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Appendf(nil, "%d and %d", w.Running.Subagents, w.Running.Shells)
		for _, it := range w.Items {
			got = fmt.Appendf(got, ", %s %s %s", it.Kind, it.Label, it.Status)
		}
		if string(got) != want {
			t.Fatalf("%s, its work is %s; want %s", when, got, want)
		}
		return w.Items
	}

	send("prompt e2e own task")
	send("waits run_command make e2e-never")
	a.await(t, "an approval", cmd, asksFor("run_command"))
	reads("with a call you have yet to approve", model.TranscriptQuery{}, "prompt: e2e own task", "run_command(make e2e-never)")
	send("answer yes")
	send("agent prompt e2e look")
	a.await(t, "it to go on", cmd, isRunning)
	child := works("with a subagent", "1 and 0, subagent e2e look running")[0].ID
	send("agent waits run_command e2e-under")
	reads("its subagent", model.TranscriptQuery{Item: child}, "prompt: e2e look", "run_command(e2e-under)")
	send("agent answer yes")
	send("agent stop")
	send("stop left")
	a.await(t, "its turn's end, a command left", cmd, func(r model.Agent) bool { return isTurnDone(r) && strings.Contains(r.Detail, "shell") })
	shell := works("with a command left", "0 and 1, shell planted command running, subagent e2e look finished")[0].ID
	reads("its command", model.TranscriptQuery{Item: shell}, "output: planted output")
	send("wakes")
	send("stop")
	a.await(t, "its end, nothing left", cmd, func(r model.Agent) bool { return isTurnDone(r) && r.Detail == "turn done" })
	works("once all ended", "0 and 0, shell planted command finished, subagent e2e look finished")
	first := []string{
		"prompt: e2e own task", "run_command(make e2e-never) = planted output", "invoke_subagent(e2e look) = started, and will say when it is done",
		"run_command(planted command) = running in the background as task-6", "text: planted reply",
		"notice: task-6 finished with result:\nDuration: 1s\nCommand exited with code 0.\n\nplanted output", "text: planted reply",
	}
	at := reads("its first turn", model.TranscriptQuery{}, first...)

	// agy writes nothing of a rewind until the next prompt.
	send("prompt e2e wrong way")
	send("waits run_command e2e-refused")
	send("answer no")
	send("rewind")
	at = reads("after a rewind", model.TranscriptQuery{After: at.End}, "prompt: e2e wrong way", "run_command(e2e-refused) = refused by you")
	send("prompt e2e other way")
	send("stop")
	all := append(slices.Clone(first), "prompt: e2e other way", "text: planted reply")
	if tr := reads("after the next prompt", model.TranscriptQuery{After: at.End}, all...); !tr.Reset {
		t.Error("whoever had read what you took back isn't told to begin again")
	}
	for _, tt := range []struct{ item, search, want string }{
		{"", "own task", "prompt: e2e own task"},
		{"", "e2e nev", "run_command(make e2e-never) = planted output"},
		{"", "wrong", ""}, // taken back
		{"", "refused", ""},
		{child, "under", "run_command(e2e-under) = planted output"},
		{shell, "planted", "output: planted output"},
	} {
		m, err := c.Matches(t.Context(), id, model.MatchQuery{Search: tt.search, Item: tt.item})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, match := range m.Matches {
			page, err := c.Transcript(t.Context(), id, model.TranscriptQuery{Item: tt.item, At: match.Record})
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(page.Records, func(r model.Record) bool { return r.ID == match.Record })
			if i < 0 {
				t.Fatalf("%q: the transcript opened at %s doesn't have it", tt.search, match.Record)
			}
			got = append(got, shownLines(page.Records[i:i+1])...)
		}
		if strings.Join(got, "\n") != tt.want || m.End == "" {
			t.Errorf("a search for %q in %q finds %q, want %q", tt.search, tt.item, got, tt.want)
		}
	}

	brain := filepath.Join(a.gemini(), "antigravity-cli", "brain")
	kept := filesIn(t, brain)
	// Seven replies of its own, that of the prompt taken back among them, and two of
	// its subagent.
	r := a.await(t, "its tokens", cmd, func(r model.Agent) bool { return isTurnDone(r) && r.Spent != nil && r.Spent.Output == 27 })
	if r.Model != "gemini-4-hydrogen-low" || *r.Spent != (model.Spent{Input: 90, Output: 27, CacheRead: 180}) || r.Context != nil {
		t.Errorf("its card: model %q, spent %+v, context %+v", r.Model, r.Spent, r.Context)
	}
	for command, says := range map[string][]string{
		"log":  {"> e2e own task\n", "run_command(make e2e-never)", "> e2e other way\n"},
		"work": {"e2e look", "planted command"},
		"show": {"your prompt      e2e other way", "its last words   planted reply", "tool calls       3", "gemini-4-hydrogen-low · ctx –", "spent            297 tokens"},
	} {
		out, code := attn(t, a.bin, a.env, "agent", command, id)
		for _, want := range says {
			if code != 0 || !strings.Contains(out, want) {
				t.Errorf("attn agent %s: exit %d, want %q\n%s", command, code, want, out)
			}
		}
	}
	a.asksMCP(t, id, map[string]string{
		"agent_text": "[user] e2e own task\n[tool] run_command: make e2e-never\n",
		"agent_work": "subagent " + child + " “e2e look” · finished",
	})
	for _, when := range []string{"at first", "once attn restarted"} {
		restart(t, a.bin, a.env)
		waitForOutputWithin(t, "the tokens, "+when, 30*time.Second, func() (string, bool) {
			var stats model.TokenStats
			if err := json.Unmarshal(get(t, a.attnHome, "/v1/stats/tokens?by=model"), &stats); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("%+v", stats.Rows), len(stats.Rows) == 1 && stats.Rows[0].Model == "gemini-4-hydrogen-low" &&
				stats.Rows[0].Responses == 9 && stats.Rows[0].SubResponses == 2 && stats.Rows[0].Input == 90 && stats.Rows[0].CacheRead == 180 && stats.Rows[0].Output == 27
		})
	}
	if after := filesIn(t, brain); !slices.Equal(after, kept) {
		t.Errorf("attn left agy's transcripts as %q, they were %q", after, kept)
	}
	stopDaemon(t, a.bin, a.env, a.attnHome, daemonPID(t, a.attnHome))
	checkLog(t, a.attnHome, []string{"planted", "Planted", "e2e own", "e2e look", "e2e-never", "e2e-under", "e2e-refused", "e2e wrong", "e2e other", "projects/one"})
}

// What was said in agy's conversations is found by attn search, a rewound part left
// out, and opened at the message; once Antigravity is off it is gone from the index,
// and agy's files are as they were.
func TestAntigravitySearch(t *testing.T) {
	a := agySetup(t)
	a.turnOn(t)
	cmd, send := a.start(t, "one", nil)
	send("prompt e2e quince jam")
	send("stop")
	id := a.await(t, "its turn's end", cmd, func(r model.Agent) bool { return isTurnDone(r) && r.SessionID != "" }).ID
	found := func(words string) model.Found {
		t.Helper()
		var f model.Found
		if out, code := attn(t, a.bin, a.env, "search", words, "--json"); code == 0 {
			if err := json.Unmarshal([]byte(out), &f); err != nil {
				t.Fatalf("attn search --json: %v\n%s", err, out)
			}
		}
		return f
	}
	is := func(words string, n int) func() bool {
		return func() bool { f := found(words); return f.State == model.SearchReady && len(f.Conversations) == n }
	}
	waitUntil(t, "a prompt to be found", is("quince", 1))
	f := found("planted reply").Conversations
	if len(f) != 1 || f[0].Harness != model.HarnessAntigravity || f[0].Agent != id || !f[0].OnBoard || f[0].Folder != "one" || f[0].Title != "e2e quince jam" {
		t.Fatalf("found by agy's reply: %+v", f)
	}
	at := f[0].Said[0]
	tr, err := client.New(a.attnHome.Socket()).Transcript(t.Context(), id, model.TranscriptQuery{At: at.Record})
	if err != nil || !slices.ContainsFunc(tr.Records, func(r model.Record) bool { return r.ID == at.Record && r.Text == "planted reply" }) {
		t.Errorf("opened at what was found, it reads %q, %v", shownLines(tr.Records), err)
	}
	if out, _ := attn(t, a.bin, a.env, "search", "planted reply"); !strings.Contains(out, "agy: ") || strings.Contains(out, "claude") {
		t.Errorf("attn search:\n%s", out)
	}

	send("prompt e2e marmalade")
	send("stop")
	waitUntil(t, "what was said since to be found", is("marmalade", 1))
	send("rewind")
	send("prompt e2e chutney")
	send("stop")
	waitUntil(t, "what was said after a rewind to be found", is("chutney", 1))
	if !is("marmalade", 0)() || !is("quince", 1)() {
		t.Error("after a rewind, what it took back is found, or what came before isn't")
	}

	brain := filepath.Join(a.gemini(), "antigravity-cli")
	kept := filesIn(t, brain)
	if err := os.WriteFile(a.attnHome.Config(), []byte("harnesses:\n  antigravity:\n    enabled: false\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, a.bin, a.env)
	waitUntil(t, "an index without agy's", is("quince", 0))
	if after := filesIn(t, brain); !slices.Equal(after, kept) {
		t.Errorf("attn left agy's files as %q, they were %q", after, kept)
	}
	stopDaemon(t, a.bin, a.env, a.attnHome, daemonPID(t, a.attnHome))
	checkLog(t, a.attnHome, []string{"planted", "quince", "marmalade", "chutney", "projects/one"})
}

// shownLines are records, each in a line: its kind and text, or a call and what came
// of it.
func shownLines(records []model.Record) []string {
	lines := make([]string, 0, len(records))
	for _, r := range records {
		switch {
		case r.Tool != nil && r.Tool.Result != nil:
			lines = append(lines, fmt.Sprintf("%s(%s) = %s", r.Tool.Name, r.Tool.Input, strings.Join(r.Tool.Result.Head, "|")))
		case r.Tool != nil:
			lines = append(lines, r.Tool.Name+"("+r.Tool.Input+")")
		default:
			lines = append(lines, string(r.Kind)+": "+r.Text)
		}
	}
	return lines
}

// asksMCP asks attn mcp of agent id by each tool named, and checks what it answers.
func (a agyTest) asksMCP(t *testing.T, id string, says map[string]string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), a.bin, "mcp")
	cmd.Env = a.env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for tool, want := range says {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"id": id}})
		if err != nil {
			t.Fatal(err)
		}
		text, ok := res.Content[0].(*mcp.TextContent)
		if !ok || !strings.Contains(text.Text, want) {
			t.Errorf("attn mcp's %s: %+v, want %q", tool, res.Content[0], want)
		}
	}
}

// A chief's errand reads an agy's agent as it does any other's: its prompts, its
// words and its calls, and no output of a tool.
func TestAntigravityErrand(t *testing.T) {
	a := agySetup(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	notes, claudeDir := t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	a.env = append(a.env, errandsEnv+"="+notes, "ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"))
	a.turnOn(t, "chief:\n  errands: on\n")
	cmd, send := a.start(t, "one", nil)
	send("prompt errand-write")
	send("waits run_command make e2e-never")
	send("answer yes")
	send("stop")
	r := a.await(t, "its turn's end", cmd, isTurnDone)
	c := client.New(a.attnHome.Socket())
	if _, err := c.Act(t.Context(), r.ID, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	waitForOutputWithin(t, "the errand to have written its card", 30*time.Second, func() (string, bool) {
		all, err := c.ChiefErrands(t.Context(), "", 0)
		return fmt.Sprintf("%+v, %v", all, err), err == nil && len(all.Errands) == 1 && all.Errands[0].State == model.ErrandDone
	})
	files, err := filepath.Glob(filepath.Join(notes, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("%d errand runs noted, %v; want 1", len(files), err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var run errandNote
	if err := json.Unmarshal(b, &run); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"errand-write", "make e2e-never", "planted reply"} {
		if !strings.Contains(run.Stdin, want) {
			t.Errorf("the packet has no %q:\n%s", want, run.Stdin)
		}
	}
	if strings.Contains(run.Stdin, "planted output") {
		t.Errorf("the packet has a tool's output:\n%s", run.Stdin)
	}
}
