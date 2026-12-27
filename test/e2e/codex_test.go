//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// codexHooks is hooks.json as the fake Codex reads it.
type codexHooks struct {
	Hooks map[string][]struct {
		Hooks []struct {
			Command string `json:"command"`
		} `json:"hooks"`
	} `json:"hooks"`
}

// readCodexHooks reads hooks.json in Codex's home, and whether you trust its
// hooks, which this Codex keeps as a word in config.toml.
func readCodexHooks(dir string) (hooks codexHooks, trusted bool, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "hooks.json"))
	if errors.Is(err, os.ErrNotExist) {
		return hooks, false, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &hooks)
	}
	config, _ := os.ReadFile(filepath.Join(dir, "config.toml"))
	return hooks, strings.Contains(string(config), "trusted"), err
}

// fakeCodex is Codex: its app-server on stdin, which says how its hooks stand,
// what is used of its account's limits (codexLimits), and keeps each thread's
// queue (answerQueue), or answers an errand of the chief's (answerCodexErrand);
// otherwise a TUI or its shared server, which does what the lines on hooksEnv's
// FIFO say, or on its own where attn runs it (openHosted): open <thread> and close <thread>, whose lock
// file it holds between, hook <event> <json>, which runs what hooks.json has for
// the event, where you trust it, as Codex does, begin <thread> <command> and end
// <thread> <command>, the process of a command it runs, take <thread>, the first
// message on its queue as a prompt of yours, work <command>, which its turn goes
// on with (codexTUI), and quit. As it begins the first command, it begins its
// helper that runs scripts, which stays.
func fakeCodex(args []string) int {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		return codexOnAHost(args)
	}
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "fake codex:", err)
		return 1
	}
	if slices.Equal(args, []string{"app-server"}) {
		if err := answerAppServer(dir); err != nil {
			return fail(err)
		}
		return 0
	}
	if len(args) > 1 && args[0] == "app-server" && args[1] == "-c" {
		if err := answerCodexErrand(dir, args); err != nil {
			return fail(err)
		}
		return 0
	}
	held := codexHeld{dir: dir, threads: map[string]*os.File{}, commands: map[string]io.Closer{}}
	acks := os.Getenv(acksEnv)
	var lines *bufio.Scanner
	var err error
	if path := os.Getenv(hooksEnv); path != "" {
		lines, err = linesOf(path)
	} else if held.tui, err = newCodexTUI(dir, nil); err == nil {
		lines, acks, err = openHosted(dir, args, held)
	}
	if err != nil {
		return fail(err)
	}
	time.AfterFunc(10*time.Minute, func() { panic("fake codex: no test ended it") })
	for lines.Scan() {
		out, err := held.do(lines.Text())
		if err := ackTo(acks, lines.Text(), out, err); err != nil {
			return fail(err)
		}
		if lines.Text() == "quit" {
			return 0
		}
	}
	return fail(lines.Err())
}

// ackTo writes to acks what a fake Codex's doing line gave.
func ackTo(acks, line string, out []byte, did error) error {
	ack, err := os.OpenFile(acks, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	verb, _, _ := strings.Cut(line, " ")
	_, err = fmt.Fprintf(ack, "%s exit=%v output=%q\n", verb, did, out)
	return errors.Join(err, ack.Close())
}

// codexHeld is what a fake Codex holds: the lock file of each thread it has
// open, each command it runs, and its TUI, where it is one that ends as Codex's
// does.
type codexHeld struct {
	dir      string
	threads  map[string]*os.File
	commands map[string]io.Closer
	tui      *codexTUI
}

// do does what line says (fakeCodex), returning what the hooks it ran said.
func (h codexHeld) do(line string) (out []byte, err error) {
	verb, rest, _ := strings.Cut(line, " ")
	switch verb {
	case "open":
		h.threads[rest], err = openLock(h.dir, rest)
		if h.tui != nil {
			h.tui.shows(rest)
		}
	case "close":
		err = h.threads[rest].Close()
		delete(h.threads, rest)
	case "hook":
		out, err = runCodexHook(h.dir, rest)
	case "begin":
		thread, text, _ := strings.Cut(rest, " ")
		h.commands[rest], err = beginProcess("CODEX_THREAD_ID="+thread, "/bin/sh", "-c", text)
		if err == nil && h.commands[scriptHost] == nil {
			h.commands[scriptHost], err = beginProcess("", scriptHost)
		}
	case "end":
		err = h.commands[rest].Close()
		delete(h.commands, rest)
	case "take":
		out, err = takeQueued(h.dir, rest)
	case "work":
		err = h.tui.work(rest)
	}
	return out, err
}

// scriptHost is the helper of Codex's that runs its scripts.
const scriptHost = "codex-code-mode-host"

// beginProcess begins a process run with argv, with set in its environment, that
// ends with what is returned, or with this one. Codex's helper is a cat.
func beginProcess(set string, argv ...string) (io.Closer, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	if argv[0] == scriptHost {
		cmd = exec.Command("/bin/cat")
		cmd.Args = argv
	}
	if set != "" {
		cmd.Env = append(os.Environ(), set)
	}
	in, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	go cmd.Wait()
	return in, err
}

func openLock(dir, thread string) (*os.File, error) {
	path := filepath.Join(dir, "thread-writer-locks", thread+".lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return f, os.Chtimes(path, time.Now(), time.Now())
}

// runCodexHook runs what hooks.json has for the event of line, "<event>
// <json>", its input the JSON.
func runCodexHook(dir, line string) ([]byte, error) {
	event, input, _ := strings.Cut(line, " ")
	hooks, trusted, err := readCodexHooks(dir)
	if err != nil || !trusted {
		return nil, err
	}
	var out []byte
	for _, group := range hooks.Hooks[event] {
		for _, h := range group.Hooks {
			cmd := exec.Command("/bin/sh", "-c", h.Command)
			cmd.Stdin = strings.NewReader(input)
			said, runErr := cmd.CombinedOutput()
			out, err = append(out, said...), errors.Join(err, runErr)
		}
	}
	return out, err
}

func answerAppServer(dir string) error {
	requests := bufio.NewScanner(os.Stdin)
	for requests.Scan() {
		var asked struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(requests.Bytes(), &asked); err != nil {
			return err
		}
		var result any
		switch asked.Method {
		case "initialize":
			result = map[string]any{"userAgent": "fake"}
		case "hooks/list":
			hooks, trusted, err := readCodexHooks(dir)
			if err != nil {
				return err
			}
			trust := "untrusted"
			if trusted {
				trust = "trusted"
			}
			list := []map[string]any{}
			for _, groups := range hooks.Hooks {
				for _, group := range groups {
					for _, h := range group.Hooks {
						list = append(list, map[string]any{"command": h.Command, "enabled": true, "trustStatus": trust})
					}
				}
			}
			result = map[string]any{"data": []any{map[string]any{"cwd": dir, "hooks": list}}}
		case "account/read":
			result = map[string]any{"account": map[string]any{"type": "chatgpt", "email": accountEmail}, "requiresOpenaiAuth": true}
		case "account/rateLimits/read":
			var err error
			if result, err = codexLimits(dir); err != nil {
				return err
			}
		case "thread/queue/add", "thread/queue/list", "thread/queue/delete":
			var err error
			if result, err = answerQueue(dir, asked.Method, asked.Params); err != nil {
				return err
			}
		default: // initialized, which has no answer
			continue
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"id": asked.ID, "result": result}); err != nil {
			return err
		}
	}
	return requests.Err()
}

// codexTest is an attn that runs a fake Claude and a fake Codex.
type codexTest struct {
	bin, home, codex string
	env              []string
	attnHome         home.Home
}

// yourCodexHooks is hooks.json before attn's hooks are in it.
const yourCodexHooks = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}` + "\n"

func codexSetup(t *testing.T) codexTest {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := codexTest{bin: buildAttn(t), home: t.TempDir(), attnHome: shortHome(t)}
	c.codex = copyAs(t, self, agentBin(t, t.TempDir()), "codex")
	stopDaemonAtEnd(t, c.attnHome)
	for name, text := range map[string]string{"hooks.json": yourCodexHooks, "sessions/keep": ""} {
		path := filepath.Join(c.home, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	claude := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/claude", name: "claude-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "idle"}
	c.env = append(os.Environ(),
		"ATTN_HOME="+c.attnHome.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		"CODEX_HOME="+c.home,
		"ATTN_CODEX_BIN="+c.codex,
		// attn install hooks finds this attn.
		"PATH="+filepath.Dir(c.bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{claude}),
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, c.bin, c.env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(c.attnHome.Config(), []byte("harnesses:\n  codex:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return c
}

// restart restarts the daemon, and has it look at Codex every 2 s.
func (c codexTest) restart(t *testing.T) {
	t.Helper()
	restart(t, c.bin, c.env)
	watching(t, client.New(c.attnHome.Socket()))
}

// start starts a fake Codex run with args in dir, on a terminal of its own
// when tty is set, returning what hands it a line.
func (c codexTest) start(t *testing.T, dir string, tty bool, args ...string) (*exec.Cmd, func(line string)) {
	t.Helper()
	cmd := exec.Command(c.codex, args...)
	cmd.Dir = dir
	var on *os.File
	if tty {
		on = openTTY(t)
	}
	return startFIFOHelper(t, cmd, c.env, on, "codex")
}

func (c codexTest) startServer(t *testing.T) (*exec.Cmd, func(line string)) {
	t.Helper()
	return c.start(t, "/", false, "app-server", "--listen", "unix://"+filepath.Join(c.home, "app-server.sock"), "--managed-daemon")
}

// folder is a project's, by its real path, as Codex records it.
func (c codexTest) folder(t *testing.T, name string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(c.home)
	if err == nil {
		dir = filepath.Join(dir, "projects", name)
		err = os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func codexThread(n int) string { return fmt.Sprintf("01b00000-0000-7000-9000-%012d", n) }

func (c codexTest) rollout(n int) string {
	return filepath.Join(c.home, "sessions", "2026", "01", "02", "rollout-2026-01-02T13-00-00-"+codexThread(n)+".jsonl")
}

// write appends to thread n's rollout a line of each payload, "<type>
// <json>".
func (c codexTest) write(t *testing.T, n int, lines ...string) {
	t.Helper()
	if err := writeRollout(c.rollout(n), lines...); err != nil {
		t.Fatal(err)
	}
}

// writeRollout adds lines to the rollout at path as Codex does, never emptying it:
// attn can look at any moment.
func writeRollout(path string, lines ...string) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	had, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	ordinal := strings.Count(string(had), "\n")
	var b []byte
	for i, line := range lines {
		kind, payload, _ := strings.Cut(line, " ")
		b = fmt.Appendf(b, `{"timestamp":%q,"ordinal":%d,"type":%q,"payload":%s}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), ordinal+i, kind, payload)
	}
	_, err = f.Write(b)
	return err
}

// codexBegin is the first line of thread n's rollout, in dir; parent is a
// subagent's, 0 for yours.
func codexBegin(n, parent int, dir string) string {
	source, root, by := `"cli"`, n, ""
	if parent != 0 {
		source = fmt.Sprintf(`{"subagent":{"thread_spawn":{"parent_thread_id":%q,"depth":1}}}`, codexThread(parent))
		root, by = parent, fmt.Sprintf(`"parent_thread_id":%q,`, codexThread(parent))
	}
	return fmt.Sprintf(`session_meta {"id":%q,"session_id":%q,%s"timestamp":%q,"cwd":%q,"cli_version":"0.180.0","source":%s,"history_mode":"paginated"}`,
		codexThread(n), codexThread(root), by, time.Now().UTC().Format(time.RFC3339Nano), dir, source)
}

const (
	codexTurn = `event_msg {"type":"task_started","turn_id":"t"}`
	codexDone = `event_msg {"type":"task_complete","turn_id":"t"}`
)

func codexPrompt(text string) string {
	return fmt.Sprintf(`event_msg {"type":"item_completed","turn_id":"t","item":{"type":"UserMessage","id":"u","content":[{"type":"text","text":%q}]}}`, text)
}

// codexQuestion is one Codex asks without waiting for the answer.
func codexQuestion(id, title string) string {
	return fmt.Sprintf(`event_msg {"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":%q,"content":[],"questions":[{"title":%q}]}}`, id, title)
}

func codexSleep(call string) string {
	return fmt.Sprintf(`response_item {"type":"function_call","call_id":%q,"name":"sleep","arguments":"{\"duration_ms\":60000}"}`, call)
}

func codexAwake(call string) string {
	return fmt.Sprintf(`response_item {"type":"function_call_output","call_id":%q,"output":"awake"}`, call)
}

// hook is the line that has a fake Codex run event's hooks for thread root,
// or its subagent agent where that isn't 0.
func (c codexTest) hook(event string, root, agent int, more string) string {
	who, own := "", root
	if agent != 0 {
		who, own = fmt.Sprintf(`"agent_id":%q,`, codexThread(agent)), agent
	}
	return fmt.Sprintf(`hook %s {"hook_event_name":%q,"session_id":%q,%s"transcript_path":%q%s}`, event, event, codexThread(root), who, c.rollout(own), more)
}

// board is every agent on the board, asked of the daemon itself: attn agents
// exits with an error while a harness can't be seen.
func (c codexTest) board(t *testing.T) []model.Agent {
	t.Helper()
	var board model.Board
	if err := json.Unmarshal(get(t, c.attnHome, "/v1/views/board"), &board); err != nil {
		t.Fatal(err)
	}
	var agents []model.Agent
	for _, col := range board.Columns {
		agents = append(agents, col.Rows...)
	}
	return agents
}

// agents are the board's Codex agents, by thread.
func (c codexTest) agents(t *testing.T) map[string]model.Agent {
	t.Helper()
	out := map[string]model.Agent{}
	for _, a := range c.board(t) {
		if a.Harness == model.HarnessCodex {
			out[a.SessionID] = a
		}
	}
	return out
}

func (c codexTest) await(t *testing.T, what string, done func(map[string]model.Agent) bool) map[string]model.Agent {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := c.agents(t)
		if done(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 30s for %s; the board's Codex agents: %+v", what, got)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (c codexTest) status(t *testing.T) (model.Status, model.HarnessStatus) {
	t.Helper()
	var st model.Status
	if err := json.Unmarshal(get(t, c.attnHome, "/v1/status"), &st); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessCodex })
	if i < 0 {
		t.Fatalf("the daemon runs no Codex: %+v", st.Harnesses)
	}
	return st, st.Harnesses[i]
}

// Codex observed beside Claude, a TUI that runs its own thread and the shared
// server's, by the locks they hold and their rollouts; then with attn's hooks,
// which wait until you trust them. A question it sleeps on needs you. A subagent's approval outlasts what the
// root asks the model next, and attn itself. A thread's terminal is named while one TUI alone
// can show it. The server's threads are the same agents once it restarted.
// uninstall leaves hooks.json as it was, and the log names no thread, prompt,
// request or folder.
func TestCodexObserved(t *testing.T) {
	c := codexSetup(t)
	out, code := attn(t, c.bin, c.env, "install", "hooks")
	if code != 0 || !strings.Contains(out, "Codex runs them once you trust them") {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	c.restart(t)
	waitUntil(t, "Codex to say that attn's hooks wait for you", func() bool {
		_, hs := c.status(t)
		return !hs.Hooks.Installed && hs.Hooks.Waiting != ""
	})
	if out, _ := attn(t, c.bin, c.env, "doctor"); !strings.Contains(out, "! codex-hooks  attn's hooks in it wait for you: run codex, then /hooks, and trust attn's") {
		t.Errorf("attn doctor while they wait:\n%s", out)
	}

	// A TUI that runs its own thread, before its first prompt and at it.
	ownDir := c.folder(t, "own")
	own, ownSend := c.start(t, ownDir, true, "--no-daemon")
	ownSend("open " + codexThread(1))
	got := c.await(t, "a TUI's own thread", func(a map[string]model.Agent) bool { return a[codexThread(1)].TTY != "" })
	one := got[codexThread(1)]
	if one.PID != own.Process.Pid || one.TTY != ttyOf(t, own.Process.Pid) || one.Cwd != ownDir || one.Because != model.BecauseTurnDone || len(got) != 1 {
		t.Errorf("before its first prompt: %+v", got)
	}
	c.write(t, 1, codexBegin(1, 0, ownDir), codexTurn, codexPrompt("e2e own task"))
	ownSend(c.hook("PermissionRequest", 1, 0, `,"tool_name":"Bash","tool_input":{"command":"never heard"}`)) // not trusted, so it doesn't run
	got = c.await(t, "its first turn", func(a map[string]model.Agent) bool { return a[codexThread(1)].Activity == model.ActivityRunning })
	if a := got[codexThread(1)]; a.ID != one.ID || a.Title != "e2e own task" || a.Version != "0.180.0" {
		t.Errorf("at its first prompt: %+v", a)
	}

	// Trusted, Codex runs attn's hooks.
	if err := os.WriteFile(filepath.Join(c.home, "config.toml"), []byte("# trusted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.restart(t)
	waitUntil(t, "Codex to say that it runs attn's hooks", func() bool { _, hs := c.status(t); return hs.Hooks.Installed })

	// It asks you something without waiting, then sleeps until you answer: that
	// needs you, whatever its hooks said of the turn, and once, however often it
	// wakes and sleeps again.
	ownSend(c.hook("UserPromptSubmit", 1, 0, `,"prompt":"e2e own task"`))
	c.write(t, 1, codexQuestion("q", "e2e tea or coffee"), codexSleep("s1"))
	got = c.await(t, "a question it sleeps on", func(a map[string]model.Agent) bool { return a[codexThread(1)].Because == model.BecauseQuestion })
	asked := got[codexThread(1)]
	if asked.ID != one.ID || asked.Pending == nil || asked.Pending.Wants != "e2e tea or coffee" {
		t.Errorf("a question it sleeps on: %+v", asked)
	}
	if _, err := client.New(c.attnHome.Socket()).Act(t.Context(), asked.ID, model.ActionSeen, model.ActionRequest{}, "e2e-seen"); err != nil {
		t.Fatal(err)
	}
	stillAsks := func(when string) {
		t.Helper()
		for range 10 {
			if a := c.agents(t)[codexThread(1)]; a.Because != model.BecauseQuestion || !a.Since.Equal(asked.Since) || a.Unread {
				t.Fatalf("%s: %+v, asked since %v", when, a, asked.Since)
			}
			time.Sleep(300 * time.Millisecond)
		}
	}
	time.Sleep(1500 * time.Millisecond) // past what a hook of the same moment is taken for
	c.write(t, 1, codexAwake("s1"))
	ownSend(c.hook("PreModelRequest", 1, 0, ""))
	stillAsks("awake with no answer")
	c.write(t, 1, codexSleep("s2"))
	stillAsks("asleep again")
	c.write(t, 1, codexAwake("s2"), codexPrompt("<send_user_message_question_reply>\n"+`[{"answer":"tea","question":"e2e tea or coffee","questionItemId":"[\"request_user_input_async\",\"q\"]"}]`+"\n</send_user_message_question_reply>"))
	ownSend(c.hook("UserPromptSubmit", 1, 0, `,"prompt":"tea"`))
	got = c.await(t, "it to go on, answered", func(a map[string]model.Agent) bool { return a[codexThread(1)].Activity == model.ActivityRunning })
	if a := got[codexThread(1)]; a.Pending != nil || a.Title != "e2e own task" {
		t.Errorf("answered: %+v", a)
	}

	// It asks again, and its turn ends with no answer: the same question still
	// needs you, and you have seen it.
	c.write(t, 1, codexQuestion("q2", "e2e milk or sugar"), codexSleep("s3"))
	got = c.await(t, "another question", func(a map[string]model.Agent) bool { return a[codexThread(1)].Because == model.BecauseQuestion })
	asked = got[codexThread(1)]
	if _, err := client.New(c.attnHome.Socket()).Act(t.Context(), asked.ID, model.ActionSeen, model.ActionRequest{}, "e2e-seen-2"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	c.write(t, 1, codexAwake("s3"))
	ownSend(c.hook("Stop", 1, 0, ""))
	stillAsks("its turn over, not yet recorded")
	c.write(t, 1, codexDone)
	stillAsks("its turn over")

	// One you answer by typing, its turn over before the next look: done, and
	// never that question again, which Codex no longer shows.
	c.write(t, 1, codexTurn, codexPrompt("more"), codexQuestion("q3", "e2e cup or pot"), codexSleep("s4"))
	c.await(t, "a third question", func(a map[string]model.Agent) bool {
		p := a[codexThread(1)].Pending
		return p != nil && p.Wants == "e2e cup or pot"
	})
	time.Sleep(1500 * time.Millisecond)
	ownSend(c.hook("UserPromptSubmit", 1, 0, `,"prompt":"cup please"`))
	c.await(t, "it to go on", func(a map[string]model.Agent) bool { return a[codexThread(1)].Because != model.BecauseQuestion })
	c.write(t, 1, codexAwake("s4"), codexPrompt("cup please"))
	ownSend(c.hook("Stop", 1, 0, ""))
	c.write(t, 1, codexDone)
	for range 15 {
		if a := c.agents(t)[codexThread(1)]; a.Because == model.BecauseQuestion {
			t.Fatalf("answered by typing: %+v", a)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if a := c.agents(t)[codexThread(1)]; a.Because != model.BecauseTurnDone {
		t.Errorf("answered by typing, its turn over: %+v", a)
	}

	c.write(t, 1, codexTurn, codexPrompt("go on"))
	ownSend(c.hook("UserPromptSubmit", 1, 0, `,"prompt":"go on"`))
	c.await(t, "its next turn", func(a map[string]model.Agent) bool { return a[codexThread(1)].Activity == model.ActivityRunning })

	// Two threads of the shared server's, one shown by the TUI in its folder.
	aDir, bDir := c.folder(t, "a"), c.folder(t, "b")
	server, serverSend := c.startServer(t)
	tui, _ := c.start(t, aDir, true)
	serverSend("open " + codexThread(2))
	c.write(t, 2, codexBegin(2, 0, aDir), codexTurn, codexPrompt("e2e a task"))
	serverSend("open " + codexThread(3))
	c.write(t, 3, codexBegin(3, 0, bDir), codexTurn, codexPrompt("e2e b task"), codexDone)
	got = c.await(t, "both kinds of run", func(a map[string]model.Agent) bool {
		return a[codexThread(1)].Activity == model.ActivityRunning && a[codexThread(2)].TTY != "" && a[codexThread(3)].Because == model.BecauseTurnDone
	})
	two, three := got[codexThread(2)], got[codexThread(3)]
	if two.TTY != ttyOf(t, tui.Process.Pid) || two.PID != 0 || three.TTY != "" || three.Terminal != "" || len(got) != 3 || got[codexThread(1)].ID != one.ID {
		t.Errorf("on the shared server: %+v", got)
	}

	// Its subagent asks you for something, and the root goes on meanwhile.
	serverSend("open " + codexThread(4))
	c.write(t, 4, codexBegin(4, 2, aDir), codexTurn)
	serverSend(c.hook("PermissionRequest", 2, 4, `,"tool_name":"Bash","tool_input":{"command":"git push origin e2e"}`))
	c.await(t, "a subagent's approval", func(a map[string]model.Agent) bool { return a[codexThread(2)].Because == model.BecauseApproval })
	time.Sleep(1500 * time.Millisecond) // past what a request of the same moment is taken for
	serverSend(c.hook("PreModelRequest", 2, 0, ""))
	for range 10 {
		if a := c.agents(t)[codexThread(2)]; a.Because != model.BecauseApproval || a.Pending == nil || a.Pending.Wants != "git push origin e2e" {
			t.Fatalf("after the root's next request: %+v", a)
		}
		time.Sleep(300 * time.Millisecond)
	}
	// It outlasts attn too, by its tool alone, and so does the root's own.
	outlastsAttn := func(whose string, agent int) {
		t.Helper()
		c.restart(t)
		for range 10 {
			if a := c.agents(t)[codexThread(2)]; a.ID != two.ID || a.Because != model.BecauseApproval || a.Pending == nil || a.Pending.Tool != "Bash" {
				t.Fatalf("%s approval, once attn restarted: %+v", whose, a)
			}
			time.Sleep(300 * time.Millisecond)
		}
		serverSend(c.hook("PreModelRequest", 2, agent, ""))
		got = c.await(t, "it to go on", func(a map[string]model.Agent) bool { return a[codexThread(2)].Activity == model.ActivityRunning })
		if len(got) != 3 {
			t.Errorf("%s approval over: %+v", whose, got)
		}
	}
	outlastsAttn("a subagent's", 4)
	serverSend(c.hook("PermissionRequest", 2, 0, `,"tool_name":"Bash","tool_input":{"command":"git push origin e2e"}`))
	c.await(t, "the root's approval", func(a map[string]model.Agent) bool { return a[codexThread(2)].Because == model.BecauseApproval })
	time.Sleep(1500 * time.Millisecond)
	outlastsAttn("the root's", 0)

	// Another TUI in the same folder could be the one that shows it.
	other, _ := c.start(t, aDir, true)
	c.await(t, "neither terminal to be named", func(a map[string]model.Agent) bool {
		return a[codexThread(2)].Activity == model.ActivityRunning && a[codexThread(2)].TTY == "" && a[codexThread(2)].Terminal == ""
	})
	stopProcess(t, other)

	// The server restarts under both: each is the same agent throughout.
	stopProcess(t, server)
	throughout := func(when string) {
		t.Helper()
		a := c.agents(t)
		if a[codexThread(2)].ID != two.ID || a[codexThread(3)].ID != three.ID || a[codexThread(2)].Activity == model.ActivityEnded || len(a) != 3 {
			t.Errorf("%s: %+v", when, a)
		}
	}
	for range 10 {
		throughout("with no server")
		time.Sleep(300 * time.Millisecond)
	}
	_, serverSend = c.startServer(t)
	serverSend("open " + codexThread(2))
	serverSend("open " + codexThread(3))
	c.write(t, 2, codexTurn, codexPrompt("go on"))
	for range 10 {
		throughout("with another")
		time.Sleep(300 * time.Millisecond)
	}

	// A thread the server let go, and a TUI you quit, are done.
	serverSend("close " + codexThread(3))
	ownSend(c.hook("SessionEnd", 1, 0, `,"reason":"other"`))
	stopProcess(t, own)
	c.await(t, "both to end", func(a map[string]model.Agent) bool {
		return len(a) == 1 && a[codexThread(2)].Activity == model.ActivityRunning
	})
	for _, id := range []string{one.ID, three.ID} {
		if a := awaitShown(t, c.bin, c.env, id, func(a model.Agent) bool { return a.Activity == model.ActivityEnded }); a.State != model.StateDone {
			t.Errorf("%s ended as %s: %+v", id, a.State, a)
		}
	}

	if _, hs := c.status(t); hs.Hooks.Events == 0 || hs.Poll.ConsecutiveFailures != 0 {
		t.Errorf("Codex's health: %+v", hs)
	}
	if out, code := attn(t, c.bin, c.env, "uninstall", "hooks"); code != 0 || !strings.Contains(out, "removed attn's hooks from") {
		t.Errorf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if b, err := os.ReadFile(filepath.Join(c.home, "hooks.json")); err != nil || string(b) != yourCodexHooks {
		t.Errorf("uninstall left %q, %v", b, err)
	}
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
	checkLog(t, c.attnHome, []string{"01b00000-0000-7000-9000", "e2e own task", "e2e a task", "e2e tea", "git push", "never heard", c.home, "projects/"})
}

// A look at Codex that fails, or never comes back, leaves its agents unknown
// and Claude's as they were, and Codex's are back once it works. So does an attn
// that restarts and can't see what one runs: nothing says that it has ended.
func TestCodexThatCantBeSeen(t *testing.T) {
	c := codexSetup(t)
	c.restart(t)
	dir := c.folder(t, "own")
	own, send := c.start(t, dir, true, "--no-daemon")
	send("open " + codexThread(1))
	c.write(t, 1, codexBegin(1, 0, dir), codexTurn, codexPrompt("e2e own task"))
	running := func(a map[string]model.Agent) bool { return a[codexThread(1)].Activity == model.ActivityRunning }
	id := c.await(t, "its turn", running)[codexThread(1)].ID

	unknown := func(how string) {
		t.Helper()
		var st model.Status
		var hs model.HarnessStatus
		c.await(t, "it to be unknown, as "+how, func(a map[string]model.Agent) bool {
			st, hs = c.status(t)
			return a[codexThread(1)].Activity == model.ActivityUnknown && hs.Poll.ConsecutiveFailures > 0
		})
		if hs.Poll.LastError == "" || strings.Contains(hs.Poll.LastError, c.home) || st.Poll.ConsecutiveFailures != 0 {
			t.Errorf("%s: Codex's poll %+v, Claude's %+v", how, hs.Poll, st.Poll)
		}
		if a := c.board(t); !slices.ContainsFunc(a, func(a model.Agent) bool {
			return a.Harness == model.HarnessClaude && a.Because == model.BecauseTurnDone
		}) {
			t.Errorf("%s: Claude's agent went too: %+v", how, a)
		}
	}
	back := func() {
		t.Helper()
		if got := c.await(t, "it to be back", running)[codexThread(1)]; got.ID != id || got.PID != own.Process.Pid {
			t.Errorf("back as %+v, want %s", got, id)
		}
	}

	sessions := filepath.Join(c.home, "sessions")
	if err := os.Chmod(sessions, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(sessions, 0o700) })
	unknown("its folder can't be read")
	if err := os.Chmod(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	back()

	// A read that never comes back, as on a stalled volume.
	names := filepath.Join(c.home, "session_index.jsonl")
	if err := syscall.Mkfifo(names, 0o600); err != nil {
		t.Fatal(err)
	}
	unknown("a read hangs")
	if err := os.Remove(names); err != nil {
		t.Fatal(err)
	}
	c.restart(t)
	back()

	if err := os.Chmod(c.rollout(1), 0); err != nil {
		t.Fatal(err)
	}
	c.restart(t)
	for range 10 {
		if a := c.agents(t)[codexThread(1)]; a.ID != id || a.Activity != model.ActivityUnknown {
			t.Fatalf("not seen since attn restarted: %+v, want %s, unknown", a, id)
		}
		time.Sleep(300 * time.Millisecond)
	}
	if out, _ := attn(t, c.bin, c.env, "status"); !strings.Contains(out, "attn can't see 1 of its processes or sessions") {
		t.Errorf("attn status:\n%s", out)
	}
	if err := os.Chmod(c.rollout(1), 0o600); err != nil {
		t.Fatal(err)
	}
	back()
}

// codexCommand runs until its input ends.
const codexCommand = "cat && echo e2e made"

// codexRuns is a call whose script runs commands, and codexRan the end of one.
func codexRuns(call string, commands ...string) string {
	var script strings.Builder
	for _, command := range commands {
		fmt.Fprintf(&script, "await tools.exec_command({cmd:%q});", command)
	}
	return fmt.Sprintf(`response_item {"type":"custom_tool_call","call_id":%q,"name":"exec","input":%q}`, call, script.String())
}

func codexReturned(call string) string {
	return fmt.Sprintf(`response_item {"type":"custom_tool_call_output","call_id":%q,"output":"x"}`, call)
}

func codexRan(command, output string) string {
	return fmt.Sprintf(`event_msg {"type":"item_completed","turn_id":"t","item":{"type":"CommandExecution","id":"exec-e2e","status":"completed","command":["/bin/zsh","-lc",%q],"exit_code":0,"aggregated_output":%q}}`, command, output)
}

func codexSays(text string) string {
	return fmt.Sprintf(`event_msg {"type":"item_completed","turn_id":"t","item":{"type":"AgentMessage","id":"w","content":[{"type":"Text","text":%q}]}}`, text)
}

// codexUsed is what one response of thread n used: 100 tokens in, 60 of them
// from the cache, and 7 out; before is how many it had before.
func codexUsed(n int, id string, before int) string {
	count := func(times int) string {
		return fmt.Sprintf(`{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":0,"total_tokens":%d}`, 100*times, 60*times, 7*times, 107*times)
	}
	return fmt.Sprintf(`token_usage_record {"thread_id":%q,"response_id":%q,"model":"gpt-fake","usage":%s,"thread_token_usage":%s}`, codexThread(n), id, count(1), count(before+1))
}

// A Codex agent's view, from its rollouts: its transcript, with a question and
// your answer to it, followed as it grows and read once Codex compressed it; a
// command and subagents it left running, counted on its card while Codex runs
// them, each opened from its list; its context, what it spent, and its tokens in
// the stats, its subagents' and its fork's each counted once. The daemon's log
// holds none of it.
func TestCodexView(t *testing.T) {
	c := codexSetup(t)
	c.restart(t)
	dir := c.folder(t, "own")
	_, send := c.start(t, dir, true, "--no-daemon")
	send("open " + codexThread(1))
	c.write(t, 1, codexBegin(1, 0, dir), `turn_context {"model":"gpt-fake"}`, codexTurn, codexPrompt("e2e own task"), codexRuns("a", codexCommand, "make e2e-never"))
	send("begin " + codexThread(1) + " " + codexCommand)
	c.write(t, 1, codexReturned("a"), codexUsed(1, "r1", 0),
		`event_msg {"type":"token_count","info":{"last_token_usage":{"total_tokens":64600},"model_context_window":258400}}`,
		codexQuestion("q", "e2e tea or coffee"), codexSleep("s1"), codexAwake("s1"),
		codexPrompt("<send_user_message_question_reply>\n"+`[{"questionItemId":"[\"request_user_input_async\",\"q\"]","question":"e2e tea or coffee","answer":"e2e tea"}]`+"\n</send_user_message_question_reply>"),
		fmt.Sprintf(`event_msg {"type":"item_completed","turn_id":"t","item":{"type":"CollabAgentToolCall","id":"s","tool":"spawn_agent","status":"completed","prompt":"e2e look","receiver_agents":[{"thread_id":%q,"agent_nickname":"Fakename"}]}}`, codexThread(4)),
	)
	send("open " + codexThread(4))
	c.write(t, 4, codexBegin(4, 1, dir), codexTurn, codexPrompt("e2e look"), codexUsed(4, "r2", 0))
	a := c.await(t, "its work, context and tokens", func(a map[string]model.Agent) bool {
		one := a[codexThread(1)]
		return one.Context != nil && one.Spent != nil && one.Spent.CacheRead == 120
	})[codexThread(1)]
	if a.Model != "gpt-fake" || a.Context.UsedPercent != 25 || *a.Spent != (model.Spent{Input: 80, Output: 14, CacheRead: 120}) {
		t.Errorf("its card: model %q, context %+v, spent %+v", a.Model, a.Context, a.Spent)
	}

	read := func(q model.TranscriptQuery) (model.Transcript, string) {
		t.Helper()
		tr, err := client.New(c.attnHome.Socket()).Transcript(t.Context(), a.ID, q)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, r := range tr.Records {
			switch {
			case r.Tool != nil && r.Tool.Result != nil:
				lines = append(lines, fmt.Sprintf("%s(%s) = %s", r.Tool.Name, r.Tool.Input, strings.Join(r.Tool.Result.Head, "|")))
			case r.Tool != nil:
				lines = append(lines, r.Tool.Name+"("+r.Tool.Input+")")
			default:
				lines = append(lines, string(r.Kind)+": "+r.Text)
			}
		}
		return tr, strings.Join(lines, "\n")
	}
	const said = "prompt: e2e own task\ntext: e2e tea or coffee\nrequest_user_input_async(e2e tea or coffee) = e2e tea\nspawn_agent(e2e look)"
	tr, got := read(model.TranscriptQuery{})
	if !strings.HasPrefix(got, said) || tr.Missing || tr.Start != "" {
		t.Errorf("its transcript:\n%s\nwant\n%s", got, said)
	}
	if out, code := attn(t, c.bin, c.env, "agent", "log", a.ID); code != 0 || !strings.Contains(out, "e2e own task") || !strings.Contains(out, "request_user_input_async(e2e tea or coffee)") {
		t.Errorf("attn agent log: exit %d\n%s", code, out)
	}
	grew := make(chan string, 1)
	go func() {
		next, err := client.New(c.attnHome.Socket()).Transcript(t.Context(), a.ID, model.TranscriptQuery{After: tr.End, Wait: 5 * time.Second})
		if err != nil || len(next.Records) != 1 {
			grew <- fmt.Sprintf("%d records, %v", len(next.Records), err)
			return
		}
		grew <- next.Records[0].Text
	}()
	time.Sleep(300 * time.Millisecond) // most often asked by then; it answers either way
	c.write(t, 1, codexSays("e2e all is well"))
	if got := <-grew; got != "e2e all is well" {
		t.Errorf("followed, it read %q", got)
	}

	work := func() string {
		t.Helper()
		w, err := client.New(c.attnHome.Socket()).Work(t.Context(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := fmt.Appendf(nil, "%d and %d", w.Running.Subagents, w.Running.Shells)
		for _, it := range w.Items {
			out = fmt.Appendf(out, ", %s %s %s", it.Kind, it.Label, it.Status)
		}
		return string(out)
	}
	if got, want := work(), "1 and 1, subagent e2e look running, shell cat && echo e2e made running"; got != want {
		t.Errorf("what it left running: %s; want %s", got, want)
	}
	if _, got := read(model.TranscriptQuery{Item: codexThread(4)}); got != "prompt: e2e look" {
		t.Errorf("its subagent's transcript: %s", got)
	}
	c.write(t, 4, codexDone)
	c.write(t, 1, codexDone)
	c.await(t, "its turn's end, a command going on", func(a map[string]model.Agent) bool {
		one := a[codexThread(1)]
		return one.Because == model.BecauseTurnDone && strings.Contains(one.Detail, "1 shell")
	})
	send("end " + codexThread(1) + " " + codexCommand)
	c.write(t, 1, codexRan(codexCommand, "e2e one\ne2e two\n"))
	c.await(t, "the command's end", func(a map[string]model.Agent) bool {
		one := a[codexThread(1)]
		return one.Because == model.BecauseTurnDone && !strings.Contains(one.Detail, "shell")
	})
	if got, want := work(), "0 and 0, shell cat && echo e2e made finished, subagent e2e look finished"; got != want {
		t.Errorf("once both ended: %s; want %s", got, want)
	}
	if _, got := read(model.TranscriptQuery{Item: "exec-e2e"}); got != "output: e2e one\noutput: e2e two" {
		t.Errorf("the command's output: %s", got)
	}

	// A fork goes on from its parent's history, and counts its own responses.
	b, err := os.ReadFile(c.rollout(1))
	if err != nil {
		t.Fatal(err)
	}
	fork := strings.Replace(codexBegin(5, 0, dir), `"history_mode"`, fmt.Sprintf(`"history_base":{"thread_id":%q,"end_ordinal_exclusive":%d,"end_byte_offset":%d},"history_mode"`,
		codexThread(1), strings.Count(string(b), "\n"), len(b)), 1)
	_, forkSend := c.start(t, dir, true, "--no-daemon")
	forkSend("open " + codexThread(5))
	c.write(t, 5, fork, codexTurn, codexPrompt("e2e go another way"), codexUsed(5, "r3", 1), codexDone)
	forked := c.await(t, "the fork", func(a map[string]model.Agent) bool { return a[codexThread(5)].Spent != nil })[codexThread(5)]
	if *forked.Spent != (model.Spent{Input: 40, Output: 7, CacheRead: 60}) {
		t.Errorf("the fork spent %+v, want its own response's alone", forked.Spent)
	}
	parent := a
	a = forked
	if _, got := read(model.TranscriptQuery{}); !strings.HasPrefix(got, said) || !strings.HasSuffix(got, "prompt: e2e go another way") {
		t.Errorf("the fork's transcript:\n%s", got)
	}
	for _, tt := range []struct{ agent, item, search, want string }{
		{parent.ID, "", "own task", "prompt: e2e own task"},
		{parent.ID, "", "coffee tea", "text: e2e tea or coffee\nrequest_user_input_async(e2e tea or coffee) = e2e tea"},
		{parent.ID, "", "another way", ""}, // its fork's
		{parent.ID, codexThread(4), "look", "prompt: e2e look"},
		{parent.ID, "exec-e2e", "two", "output: e2e two"},
		{forked.ID, "", "own task", "prompt: e2e own task"},
		{forked.ID, "", "another way", "prompt: e2e go another way"},
	} {
		m, err := client.New(c.attnHome.Socket()).Matches(t.Context(), tt.agent, model.MatchQuery{Search: tt.search, Item: tt.item})
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, match := range m.Matches {
			a.ID = tt.agent
			tr, got := read(model.TranscriptQuery{Item: tt.item, At: match.Record})
			i := slices.IndexFunc(tr.Records, func(r model.Record) bool { return r.ID == match.Record })
			if i < 0 {
				t.Fatalf("%q: the transcript opened at %s doesn't have it", tt.search, match.Record)
			}
			found = append(found, strings.Split(got, "\n")[i])
		}
		if strings.Join(found, "\n") != tt.want || m.End == "" || m.Missing {
			t.Errorf("a search for %q in %q finds %q, want %q", tt.search, tt.item, found, tt.want)
		}
	}
	a = parent

	// Codex compresses a rollout nothing holds; attn reads it all the same.
	if b, err = os.ReadFile(c.rollout(4)); err != nil {
		t.Fatal(err)
	}
	packed, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(c.rollout(4)+".zst", packed.EncodeAll(b, nil), 0o600), os.Remove(c.rollout(4))); err != nil {
		t.Fatal(err)
	}
	if _, got := read(model.TranscriptQuery{Item: codexThread(4)}); got != "prompt: e2e look" {
		t.Errorf("its subagent's transcript, compressed: %s", got)
	}

	// The stats count each response once, and again once attn restarted.
	for _, when := range []string{"at first", "once attn restarted"} {
		c.restart(t)
		waitForOutputWithin(t, "the tokens, "+when, 30*time.Second, func() (string, bool) {
			var stats model.TokenStats
			if err := json.Unmarshal(get(t, c.attnHome, "/v1/stats/tokens?by=model"), &stats); err != nil {
				t.Fatal(err)
			}
			out := fmt.Sprintf("%+v", stats.Rows)
			return out, len(stats.Rows) == 1 && stats.Rows[0].Model == "gpt-fake" && stats.Rows[0].Responses == 3 && stats.Rows[0].SubResponses == 1 &&
				stats.Rows[0].Input == 120 && stats.Rows[0].CacheRead == 180 && stats.Rows[0].Output == 21
		})
	}
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
	checkLog(t, c.attnHome, []string{"01b00000-0000-7000-9000", "e2e own task", "e2e tea", "e2e look", "e2e one", "e2e all", "e2e made", "e2e-never", c.home, "projects/"})
}
