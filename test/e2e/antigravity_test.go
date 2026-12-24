//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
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
	a.agy = copyAs(t, self, t.TempDir(), "agy")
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

// turnOn has the daemon run Antigravity, looking every 2 s.
func (a agyTest) turnOn(t *testing.T) {
	t.Helper()
	if out, code := attn(t, a.bin, a.env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(a.attnHome.Config(), []byte("harnesses:\n  antigravity:\n    enabled: true\n"+fullView), 0o600); err != nil {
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
// ended in order or killed. attn puts nothing in agy's home, and refuses in words
// what it doesn't do for Antigravity yet; its log names no prompt and no account.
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
	a.await(t, "its end, nothing left", one, func(r model.Agent) bool { return isTurnDone(r) && r.Detail == "turn done" })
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
	a.refusals(t, two.Dir, second)
	if r := a.agents(t)[two.Process.Pid]; r.ID != second || !asksFor("ask_question")(r) {
		t.Errorf("the second, after what attn refused: %+v", r)
	}

	before := a.files(t)
	out, code := attn(t, a.bin, a.env, "install", "hooks")
	if code != 0 || !strings.Contains(out, "attn doesn't put its plugin in Antigravity yet: it goes by Antigravity's own records") {
		t.Errorf("attn install hooks: exit %d\n%s", code, out)
	}
	if after := a.files(t); !slices.Equal(after, before) {
		t.Errorf("attn install hooks left %q, was %q", after, before)
	}
	if out, _ := attn(t, a.bin, a.env, "doctor"); !strings.Contains(out, "; antigravity (Antigravity "+agyVersion+")\n") ||
		!strings.Contains(out, a.agy+" (ATTN_AGY_BIN); attn reads its conversations in "+a.gemini()) ||
		!strings.Contains(out, "none: attn doesn't put its plugin in Antigravity yet") {
		t.Errorf("attn doctor:\n%s", out)
	}

	// One ends in order, the other is killed. Neither is resumed: attn says how you do.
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
		if out, code := attn(t, a.bin, a.env, "agent", "resume", r.ID); code == 0 || !strings.Contains(out, "agy --conversation "+r.SessionID) {
			t.Errorf("attn agent resume: exit %d, want the command that resumes it\n%s", code, out)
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

	checkLog(t, a.attnHome, []string{"planted", "e2e second", "look around", "look further", "run the tests", agyAccount, "projects/one"})
}

// refusals checks what attn says to starting an Antigravity agent, and to doing
// with id, a live one, what it can't yet, by its commands and by attn mcp.
func (a agyTest) refusals(t *testing.T, folder, id string) {
	t.Helper()
	for _, tt := range []struct {
		args []string
		says string
	}{
		{[]string{"new", "--harness", "antigravity", folder}, model.WatchedWords(model.HarnessAntigravity)},
		{[]string{"reply", id, "yes"}, "attn doesn't reply to Antigravity agents yet"},
		{[]string{"agent", "restart", id}, "attn doesn't restart Antigravity agents onto a new version yet"},
		{[]string{"agent", "move", id}, "attn doesn't move Antigravity agents into its tmux yet"},
		{[]string{"agent", "done", id, "--end"}, "attn never ends an Antigravity it didn't start"},
	} {
		if out, code := attn(t, a.bin, a.env, tt.args...); code == 0 || !strings.Contains(out, tt.says) {
			t.Errorf("attn %s: exit %d, want %q\n%s", strings.Join(tt.args, " "), code, tt.says, out)
		}
	}

	const unread = "attn doesn't read Antigravity's sessions"
	for _, command := range []string{"log", "work", "show"} {
		if out, code := attn(t, a.bin, a.env, "agent", command, id); code != 0 || !strings.Contains(out, unread) {
			t.Errorf("attn agent %s: exit %d, want %q\n%s", command, code, unread, out)
		}
	}
	cmd := exec.CommandContext(t.Context(), a.bin, "mcp")
	cmd.Env = a.env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for _, tool := range []string{"agent_text", "agent_work"} {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"id": id}})
		if err != nil {
			t.Fatal(err)
		}
		if b, err := json.Marshal(res.Content); err != nil || !strings.Contains(string(b), unread) {
			t.Errorf("attn mcp's %s: %s (%v)", tool, b, err)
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

// Only enabled: true turns Antigravity on. Without it nothing attn says speaks of
// agy, though one waits for you and ATTN_AGY_BIN names it: not the board, status,
// doctor or the log. attn runs no agy, and changes nothing in its home; nor does
// attn install hooks.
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
		"",
		"harnesses:\n  antigravity:\n    enabled: false\n",
		"harnesses:\n  antigravity:\n    path: " + filepath.Join(dir, "agy") + "\n",
	} {
		if out, code := attn(t, a.bin, a.env, "agents", "--plain"); code != 0 {
			t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
		}
		if err := os.WriteFile(a.attnHome.Config(), []byte(file+fullView), 0o600); err != nil {
			t.Fatal(err)
		}
		restart(t, a.bin, a.env)
		watching(t, client.New(a.attnHome.Socket()))
		time.Sleep(5 * time.Second) // two looks with a board open
		for _, args := range [][]string{{"install", "hooks"}, {"agents", "--plain"}, {"status"}, {"status", "--json"}, {"doctor"}} {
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
}

// With attn's plugin in agy, which attn install hooks doesn't put there yet, a
// turn's end is known as it comes. An event goes to the agent whose own agy ran
// the hook: one of a shared server's, or of a headless agy that the agent runs,
// for the conversation the agent is on, changes nothing of it. attn uninstall
// hooks takes the plugin out, and leaves the rest as it was.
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
	if err := putAgyPlugin(a.gemini(), a.bin); err != nil {
		t.Fatal(err)
	}
	a.turnOn(t)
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
	send("stop")
	a.await(t, "the end of its next turn", one, isTurnDone)

	// Turned off in agy, the plugin waits for you, and runs nothing.
	config := filepath.Join(a.gemini(), "config", "config.json")
	if err := os.WriteFile(config, []byte(`{"plugins":{"attn":{"enabled":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "attn to see its plugin turned off", func() bool { h := events(); return !h.Installed && h.Waiting == "run agy plugin enable attn" })
	send("prompt unheard")
	a.await(t, "a turn no hook tells of", one, isRunning)
	if h := events(); h.Events != 7 {
		t.Errorf("events of a plugin turned off: %+v", h)
	}
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}

	out, code := attn(t, a.bin, a.env, "uninstall", "hooks")
	if code != 0 || !strings.Contains(out, "removed its plugin from "+filepath.Join(a.gemini(), "config", "plugins", "attn")) {
		t.Errorf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if after := a.files(t); !slices.Equal(after, before) {
		t.Errorf("attn uninstall hooks left %q, want %q", after, before)
	}
	checkLog(t, a.attnHome, []string{"e2e task", "e2e aside", "go on", "unheard", "planted", itsTab, anotherTab})
}
