//go:build e2e

package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"charm.land/cvt"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/creack/pty"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

const hostedMark = "FAKE CLAUDE"

// fakeSession is the Claude attn new starts or resumes. It records its
// arguments, chosen environment variables, MCP server file and, resuming, the
// transcript it finds, registers
// its session for the fake claude agents --json, and draws what is typed
// (with a fast spinner under spinEnv, each frame a synchronized update).
// Like Claude it uses bracketed paste and submits on Enter outside a
// paste, running attn's UserPromptSubmit hook except for ! and /
// commands, and what follows -- in its arguments as its first prompt. Run from a file named by a version, it writes a session
// registry record with it. With sessionEndEnv it runs attn's SessionEnd
// hook on hangup, terminate or /exit. lingerName and exitingName delay its
// end after a hangup or /exit, as a slow Claude shutdown does. It ends on
// q, hangup or SIGTERM, turning bracketed paste off as Claude does.
func fakeSession(args []string) int {
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	pid := os.Getpid()
	session := fmt.Sprintf("00000000-0000-4000-8000-%012d", pid)
	for _, named := range []string{"--resume", "--session-id"} {
		if i := slices.Index(args, named); i >= 0 && i+1 < len(args) {
			session = args[i+1]
		}
	}
	if appendLine(filepath.Join(cwd, startsName), args) != nil || appendLine(filepath.Join(cwd, envsName), notedEnv()) != nil {
		return 1
	}
	if i := slices.Index(args, "--mcp-config"); i >= 0 && i+1 < len(args) && appendLine(filepath.Join(cwd, mcpsName), mcpFile(args[i+1])) != nil {
		return 1
	}
	if slices.Contains(args, "--resume") {
		if err := noteResumed(cwd, session); err != nil {
			return 1
		}
	}
	for listedLate(cwd) {
		time.Sleep(50 * time.Millisecond)
	}
	entry, err := json.Marshal(map[string]any{
		"pid": pid, "cwd": cwd, "kind": "interactive", "startedAt": time.Now().UnixMilli(),
		"sessionId": session, "name": "e2e hosted session", "status": "idle",
	})
	if err != nil {
		return 1
	}
	path := filepath.Join(os.Getenv(hostedEnv), strconv.Itoa(pid)+".json")
	if err := os.WriteFile(path, entry, 0o600); err != nil {
		return 1
	}
	record, err := writeOwnRecord(session)
	if err != nil {
		return 1
	}
	if record != "" {
		defer os.Remove(record)
	}
	if i := slices.Index(args, "--"); i >= 0 && i+1 < len(args) {
		submit(session, cwd, []byte(args[i+1]))
	}
	ended := func(reason string) {
		if os.Getenv(sessionEndEnv) == "" {
			return
		}
		runHook(claude.HookSessionEnd, map[string]string{"session_id": session, "hook_event_name": claude.HookSessionEnd, "reason": reason})
		_ = appendLine(filepath.Join(cwd, endsName), reason) // the test reads what it found
	}
	hungUp := func() int {
		time.Sleep(durationIn(cwd, lingerName))
		ended("other")
		os.Remove(path)
		return 0
	}
	if st, err := term.MakeRaw(os.Stdin.Fd()); err == nil {
		defer term.Restore(os.Stdin.Fd(), st)
	}
	defer os.Stdout.WriteString("\x1b[?2004l\x1b[>4m")
	var typed, pending []byte
	draw := func() {
		fmt.Fprintf(os.Stdout, "\x1b[H\x1b[2J%s %q\r\nTYPED[%s]", hostedMark, args, typed)
	}
	// Bracketed paste, and modified keys told apart, as Claude asks under tmux.
	os.Stdout.WriteString("\x1b[?2004h\x1b[>4;2m")
	draw()
	var spins <-chan time.Time
	if os.Getenv(spinEnv) != "" {
		spinner := time.NewTicker(time.Second / 30)
		defer spinner.Stop()
		spins = spinner.C
	}
	spun := 0
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGWINCH, syscall.SIGHUP, syscall.SIGTERM)
	input := make(chan byte)
	go func() {
		buf := make([]byte, 1)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				close(input)
				return
			}
			input <- buf[0]
		}
	}()
	for {
		select {
		case <-spins:
			spun++
			fmt.Fprintf(os.Stdout, "\x1b[?2026h\x1b[H%s %q\r\nTYPED[%s]\r\n%c working\x1b[J\x1b[?2026l", hostedMark, args, typed, `|/-\`[spun%4])
		case s := <-signals:
			if s != syscall.SIGWINCH {
				return hungUp()
			}
			draw()
		case c, ok := <-input:
			if !ok {
				return hungUp()
			}
			if pasting := bytes.Count(pending, []byte(pasteStart)) > bytes.Count(pending, []byte(pasteEnd)); c == 'q' && !pasting {
				os.Remove(path)
				return 0
			}
			if c >= 0x20 && c < 0x7f {
				typed = append(typed, c)
			}
			pending = append(pending, c)
			if c == '\r' && bytes.Count(pending, []byte(pasteStart)) == bytes.Count(pending, []byte(pasteEnd)) {
				if submit(session, cwd, pending[:len(pending)-1]) == "/exit" {
					ended("prompt_input_exit")
					os.Remove(path)
					time.Sleep(durationIn(cwd, exitingName))
					return 0
				}
				pending = nil
			}
			draw()
		}
	}
}

// Bracketed paste's markers, and the files in a fake session's folder:
// prompts, starts, envs and mcps it appends to (a JSON line each); ends,
// the reason of each SessionEnd; unlisted, which holds its session back
// from claude agents --json as a Claude that lists late does; resumed, each
// transcript a resume found; busy and
// waiting, which make it list busy or waiting on you (Claude's
// waitingFor); and linger and exiting, which delay its end.
const (
	pasteStart   = "\x1b[200~"
	pasteEnd     = "\x1b[201~"
	promptsName  = "prompts"
	startsName   = "starts"
	unlistedName = "unlisted"
	busyName     = "busy"
	waitingName  = "waiting"
	endsName     = "ends"
	lingerName   = "linger"
	exitingName  = "exiting"
	envsName     = "envs"
	mcpsName     = "mcps"
	resumedName  = "resumed"
)

// notedVars are the variables a fake session records: those the chief's
// desk must or must not be started with.
var notedVars = []string{"ATTN_HOME", "ATTN_INTERNAL", "CLAUDE_CODE_DISABLE_AUTO_MEMORY", "PATH", loginMark, macOnly}

func notedEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains(notedVars, name) {
			out = append(out, kv)
		}
	}
	return out
}

// mcpFile is the file the attn server's command in the MCP config at path
// resolves to now; zero when the config names none or it can't be read.
func mcpFile(path string) model.Executable {
	var cfg struct {
		Servers map[string]struct {
			Command string `json:"command"`
		} `json:"mcpServers"`
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &cfg) != nil {
		return model.Executable{}
	}
	exe, err := executable.At(cfg.Servers["attn"].Command)
	if err != nil {
		return model.Executable{}
	}
	return exe
}

// mcpsOf is the attn server file each fake session in dir started with, in
// order.
func mcpsOf(t *testing.T, dir string) []model.Executable {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, mcpsName))
	if err != nil {
		t.Fatal(err)
	}
	var out []model.Executable
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		var exe model.Executable
		if err := json.Unmarshal([]byte(line), &exe); err != nil {
			t.Fatal(err)
		}
		out = append(out, exe)
	}
	return out
}

// resumed is the transcript a fake session found as it resumed.
type resumed struct {
	Text string        `json:"text"`
	Age  time.Duration `json:"age"`
}

// noteResumed records the transcript of session, where one is found, in cwd,
// and dates it now, as Claude does as it takes it up.
func noteResumed(cwd, session string) error {
	found, err := filepath.Glob(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "*", session+".jsonl"))
	if err != nil || len(found) != 1 {
		return err
	}
	info, err := os.Stat(found[0])
	if err != nil {
		return err
	}
	text, err := os.ReadFile(found[0])
	if err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(found[0], now, now); err != nil {
		return err
	}
	return appendLine(filepath.Join(cwd, resumedName), resumed{Text: string(text), Age: now.Sub(info.ModTime())})
}

// durationIn is how long a fake session in dir takes to end, from the
// duration in file name while it exists; else no time.
func durationIn(dir, name string) time.Duration {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return 0
	}
	d, err := time.ParseDuration(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return d
}

// listedLate reports whether a fake session in dir still holds its
// session back from claude agents --json; a hangup ends it meanwhile, as
// Go's default for the signal does.
func listedLate(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, unlistedName))
	return err == nil
}

func appendLine(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	return errors.Join(werr, f.Close())
}

// startsOf is each fake session's arguments in dir, in order.
func startsOf(t *testing.T, dir string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, startsName))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		out = append(out, args)
	}
	return out
}

// submit takes what was typed as Claude takes a paste (markers dropped,
// CRs as line breaks), records the prompt, runs attn's UserPromptSubmit
// hook unless it is a command, and returns it.
func submit(session, cwd string, raw []byte) string {
	prompt := strings.ReplaceAll(strings.NewReplacer(pasteStart, "", pasteEnd, "").Replace(string(raw)), "\r", "\n")
	if appendLine(filepath.Join(cwd, promptsName), prompt) != nil || model.IsCommand(prompt) {
		return prompt
	}
	runHook(claude.HookUserPromptSubmit, map[string]string{"session_id": session, "hook_event_name": claude.HookUserPromptSubmit, "prompt": prompt})
	if onAHost {
		// A host's turn ends at once, so its Stop shows what a hook there does.
		noteTranscript(session, cwd, prompt)
		runHook(claude.HookStop, map[string]string{"session_id": session, "hook_event_name": claude.HookStop, "last_assistant_message": "done"})
	}
	return prompt
}

// runHook runs the hooks for event as Claude runs a command hook (attn's
// on PATH on this Mac; on a host, those its settings hold): through sh,
// the input on stdin. attn's hook prints nothing and always exits 0, so
// the test reads what reached the daemon.
func runHook(event string, input map[string]string) {
	b, err := json.Marshal(input)
	if err != nil {
		return
	}
	runEach(hookCommands(event), b)
}

// fakeVersion is the Claude Code version a fake session stands for: its
// file's name, links resolved, as Claude's native installer names
// versions; "" for any other name.
func fakeVersion() string {
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(self)
	if err != nil || !model.IsVersion(filepath.Base(resolved)) {
		return ""
	}
	return filepath.Base(resolved)
}

// writeOwnRecord writes a fake session's record in Claude's session
// registry with its version, and returns its path; none without a version
// or without CLAUDE_CONFIG_DIR, which every test sets.
func writeOwnRecord(session string) (string, error) {
	version, dir := fakeVersion(), os.Getenv("CLAUDE_CONFIG_DIR")
	if version == "" || dir == "" {
		return "", nil
	}
	pid := os.Getpid()
	began, err := platform.ProcStart(pid)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]any{
		"pid": pid, "sessionId": session, "procStart": began.UTC().Format("Mon Jan _2 15:04:05 2006"),
		"kind": "interactive", "entrypoint": "cli", "version": version,
	})
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, b, 0o600)
}

func promptsOf(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, promptsName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		var p string
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// hostedSessions is the live sessions registered in dir, each busy or
// waiting as its folder says (statusIn).
func hostedSessions(dir string) ([]json.RawMessage, error) {
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []json.RawMessage
	for _, f := range files {
		pid, err := strconv.Atoi(strings.TrimSuffix(f.Name(), ".json"))
		if err != nil || syscall.Kill(pid, 0) != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue // it ended as we looked
		}
		if err != nil {
			return nil, err
		}
		if b, err = statusIn(b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// statusIn marks a registered session busy while its folder holds busyName,
// and waiting on you for what waitingName says while it holds that.
func statusIn(entry []byte) ([]byte, error) {
	var e map[string]any
	if err := json.Unmarshal(entry, &e); err != nil {
		return nil, err
	}
	cwd, _ := e["cwd"].(string)
	switch _, err := os.Stat(filepath.Join(cwd, busyName)); {
	case err == nil:
		e["status"] = "busy"
		return json.Marshal(e)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	switch waitingFor, err := os.ReadFile(filepath.Join(cwd, waitingName)); {
	case errors.Is(err, fs.ErrNotExist):
		return entry, nil
	case err != nil:
		return nil, err
	default:
		e["status"], e["waitingFor"] = "waiting", string(waitingFor)
	}
	return json.Marshal(e)
}

// TestHosted runs attn new with a fake claude in attn's own tmux (the real
// tmux on the throwaway home's socket). The agent shows on the board,
// hosted; attn attach shows it, takes keys and gives the terminal back on
// ctrl+\; it outlives the daemon; it ends when its Claude exits, and attn
// ends the idle server afterwards. When the server dies, a conversation
// that never began starts again afresh, and one that began with no
// transcript is reported as lost.
func TestHosted(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shortHome(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	bin := buildAttn(t)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	hostedDir, work := t.TempDir(), filepath.Join(t.TempDir(), "e2e project")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)

	// attn new: the agent shows, hosted, its claude given the arguments after
	// --.
	out, code := attn(t, bin, env, "new", work, "--", "--model", "opus;")
	id, run := startedAgent(t, out, code)
	a := hostedAgent(t, bin, env, id)
	if a.Runtime != model.RuntimeTmux || a.RunID != run || a.Terminal != model.TerminalTmux || a.Cwd != work || a.PID == 0 {
		t.Fatalf("the agent attn new started: runtime %q, run %q (want %s), terminal %q, in its folder %v, pid %d",
			a.Runtime, a.RunID, run, a.Terminal, a.Cwd == work, a.PID)
	}
	if n := countAgents(t, bin, env); n != 1 {
		t.Errorf("%d agents on the board, want the one", n)
	}

	// attn attach shows it as it is and takes keys; the detach key gives the
	// terminal back with the agent still running.
	tm := attachIn(t, bin, env, id)
	tm.waitFor(t, "its screen", func(s string) bool {
		return strings.Contains(s, hostedMark) && strings.Contains(s, `"--model" "opus;"`)
	})
	tm.send(t, "hello")
	tm.waitFor(t, "what was typed", func(s string) bool { return strings.Contains(s, "TYPED[hello]") })
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil || !tm.wrote("[detached") || !alive(a.PID) {
		t.Errorf("after ctrl+\\: attach exited %v, said detached %v, agent alive %v", err, tm.wrote("[detached"), alive(a.PID))
	}

	// It outlives the daemon, and the next daemon finds the same agent,
	// hosted, which attach shows as it was.
	out, code = attn(t, bin, env, "daemon", "stop")
	if code != 0 || !alive(a.PID) {
		t.Fatalf("attn daemon stop: exit %d, agent alive %v\n%s", code, alive(a.PID), out)
	}
	if again := hostedAgent(t, bin, env, id); again.RunID != run || again.PID != a.PID {
		t.Errorf("after a restart: run %q, pid %d; want %s, %d", again.RunID, again.PID, run, a.PID)
	}
	tm = attachIn(t, bin, env, run)
	tm.waitFor(t, "its screen again", func(s string) bool { return strings.Contains(s, "TYPED[hello]") })
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Errorf("attach by run id exited %v", err)
	}

	out, _ = attn(t, bin, env, "doctor")
	if !strings.Contains(out, "✓ tmux         tmux "+installed.Version.Name) || !strings.Contains(out, "tmux "+installed.Version.Name+": 1 agent") {
		t.Errorf("attn doctor on tmux:\n%s", out)
	}

	// Its Claude exits: its run ends, and attn's idle server runs on until
	// attn judges its runs at the next poll, while attn new starts the next
	// agent on it. The listing polls now, so the next poll is at least 13s
	// away.
	agentsOf(t, bin, env)
	if err := syscall.Kill(a.PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var idle tmux.Host
	waitUntil(t, "its run to end", func() bool {
		on, has, err := srv.Has(context.Background(), run)
		idle = on
		return err == nil && !has
	})
	out, code = attn(t, bin, env, "new", work)
	next, nextRun := startedAgent(t, out, code)
	if l, err := srv.List(t.Context()); err != nil || l.Host != idle || len(l.Sessions) != 1 || l.Sessions[0].ID != nextRun {
		t.Errorf("attn new as the server hosted nothing: %d runs (%v), on that server %v; want its run alone, there", len(l.Sessions), err, l.Host == idle)
	}

	// That Claude exits too: the agents leave the board and attn ends the idle
	// server.
	if err := syscall.Kill(hostedAgent(t, bin, env, next).PID, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the agents to leave the board", func() bool { return countAgents(t, bin, env) == 0 })
	waitUntil(t, "attn's tmux server to end", func() bool {
		_, err := srv.List(context.Background())
		return errors.Is(err, tmux.ErrNoServer)
	})

	// A second agent that never got a message, though it showed dialogs
	// Claude reports as permission prompt and input needed (as some appear
	// before any message: managed settings, an MCP server's input), and the
	// server dies. Claude kept no transcript of a conversation that never
	// began, so attn starts it afresh under the same id, without --resume.
	out, code = attn(t, bin, env, "new", work)
	second, secondRun := startedAgent(t, out, code)
	waiting := filepath.Join(work, waitingName)
	for _, d := range []struct {
		waitingFor string
		because    model.Because
	}{{"permission prompt", model.BecauseApproval}, {"input needed", model.BecauseQuestion}} {
		if err := os.WriteFile(waiting, []byte(d.waitingFor), 0o600); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "its "+d.waitingFor+" to show", func() bool { return hostedAgent(t, bin, env, second).Because == d.because })
	}
	if err := os.Remove(waiting); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "its dialog to close", func() bool { return hostedAgent(t, bin, env, second).Because == model.BecauseTurnDone })
	b := hostedAgent(t, bin, env, second)
	killTmux(t, h, srv, installed)
	waitUntil(t, "its Claude to end with the server", func() bool { return !alive(b.PID) })
	waitUntil(t, "the agent to start again", func() bool {
		agents := agentsOf(t, bin, env)
		return len(agents) == 1 && agents[0].ID == second && agents[0].Hosted() && agents[0].RunID != secondRun &&
			agents[0].Activity == model.ActivityNeedsYou
	})
	again := hostedAgent(t, bin, env, second)
	if again.SessionID != b.SessionID || again.Detail != "started again after a restart" || again.Intent != model.IntentActive {
		t.Errorf("started again: its conversation the same %v, %q, %s", again.SessionID == b.SessionID, again.Detail, again.Intent)
	}
	if starts := startsOf(t, work); !slices.Equal(starts[len(starts)-1], []string{"--session-id", b.SessionID}) {
		t.Errorf("last started with %q, want --session-id its conversation", starts[len(starts)-1])
	}
	waitUntil(t, "its events to say attn started it again", func() bool {
		out, _ := attn(t, bin, env, "agent", "events", second)
		return strings.Contains(out, "attn's tmux had stopped: attn started it again there; it had no conversation yet")
	})

	// A turn begins its conversation and the server dies again: with no
	// transcript to resume, attn can't bring it back and says so.
	busy := filepath.Join(work, busyName)
	if err := os.WriteFile(busy, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "its turn to show", func() bool { return hostedAgent(t, bin, env, second).Activity == model.ActivityRunning })
	if err := os.Remove(busy); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "its turn to end", func() bool { return hostedAgent(t, bin, env, second).Activity == model.ActivityNeedsYou })
	killTmux(t, h, srv, installed)
	waitUntil(t, "its Claude to end with the server", func() bool { return !alive(again.PID) })
	waitUntil(t, "the agent to say it couldn't be resumed", func() bool {
		agents := agentsOf(t, bin, env)
		return len(agents) == 1 && agents[0].ID == second && agents[0].State == model.StateNeedsYou &&
			agents[0].Detail == "couldn't resume: its conversation's transcript is gone"
	})

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"e2e hosted session", work, "opus;"})
}

// TestNewWithoutTmux runs attn new with no tmux the daemon can find. On a
// Mac it says how to install one, and is skipped where a Homebrew prefix
// has one, which the daemon always finds; on Linux the agent starts in the
// tmux attn carries, and attn attach shows it.
func TestNewWithoutTmux(t *testing.T) {
	path := "/usr/bin:/bin"
	if runtime.GOOS == "darwin" {
		for _, p := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux", "/usr/bin/tmux", "/bin/tmux"} {
			if _, err := os.Stat(p); err == nil {
				t.Skipf("%s is installed, and the daemon finds it", p)
			}
		}
	} else {
		// A PATH holding only sh hides the system's.
		path = t.TempDir()
		if err := os.Symlink("/bin/sh", filepath.Join(path, "sh")); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	env := []string{"HOME=" + os.Getenv("HOME"), "PATH=" + path, "ATTN_HOME=" + h.Path, "CLAUDE_CONFIG_DIR=" + t.TempDir(), "TERM=xterm-256color",
		"ATTN_CLAUDE_BIN=" + self, modeEnv + "=claude", agentsEnv + "=" + writeAgents(t, nil), hostedEnv + "=" + t.TempDir(), "GORACE=atexit_sleep_ms=0"}
	if runtime.GOOS != "darwin" {
		srv := tmux.New(h.Tmux(), tmux.Options{Env: env, LookPaths: func(string) []string { return nil }})
		t.Cleanup(func() {
			if own, err := srv.Find(context.Background()); err != nil {
				t.Error(err)
			} else {
				killTmux(t, h, srv, own)
			}
		})
	}
	stopDaemonAtEnd(t, h)
	out, code := attn(t, bin, env, "new", t.TempDir())
	if runtime.GOOS == "darwin" {
		if code != 1 || !strings.Contains(out, "tmux isn't installed") || !strings.Contains(out, "brew install tmux") {
			t.Errorf("exit %d:\n%s", code, out)
		}
		stopDaemon(t, bin, env, h, daemonPID(t, h))
		return
	}
	id, _ := startedAgent(t, out, code)
	tm := attachIn(t, bin, env, id)
	tm.waitFor(t, "its screen", func(s string) bool { return strings.Contains(s, hostedMark) })
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(h.Tmux(), "binary")); err != nil || !strings.Contains(string(b), "/tmux/own/3.8a-") {
		t.Errorf("the server's tmux is %q, %v", b, err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// startedAgent reads the agent's and run's ids from attn new's output.
func startedAgent(t *testing.T, out string, code int) (id, run string) {
	t.Helper()
	first, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(first)
	if code != 0 || len(f) == 0 || !strings.HasPrefix(f[0], "a-") || !strings.Contains(first, "(in attn's tmux, run r-") {
		t.Fatalf("attn new: exit %d, printed %d lines", code, strings.Count(out, "\n"))
	}
	return f[0], strings.TrimSuffix(f[len(f)-1], ")")
}

// hostedAgent is agent id as attn agents --json lists it.
func hostedAgent(t *testing.T, bin string, env []string, id string) model.Agent {
	t.Helper()
	for _, a := range agentsOf(t, bin, env) {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("%s isn't on the board", id)
	return model.Agent{}
}

func countAgents(t *testing.T, bin string, env []string) int {
	t.Helper()
	return len(agentsOf(t, bin, env))
}

func agentsOf(t *testing.T, bin string, env []string) []model.Agent {
	t.Helper()
	out, code := attn(t, bin, env, "agents", "--json")
	var board model.Board
	if err := json.Unmarshal([]byte(out), &board); code != 0 || err != nil {
		t.Fatalf("attn agents --json: exit %d, %v", code, err)
	}
	var agents []model.Agent
	for _, c := range board.Columns {
		agents = append(agents, c.Rows...)
	}
	return agents
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

// waitUntil waits up to 15 s for cond, naming what it waited for, never
// what a screen showed.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited 15s for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// killTmux kills attn's tmux server in h, if running, and waits until it has
// gone, and every agent it hung up: one still runs its SessionEnd hook then, and
// writes in its folder, which the test's end removes. One that hasn't exited 15 s
// later fails the test, by name, and is killed. At a test's end the daemon goes
// first, or it could start the agents again meanwhile.
func killTmux(t *testing.T, h home.Home, srv *tmux.Server, installed tmux.Binary) {
	t.Helper()
	l, err := srv.List(context.Background())
	if errors.Is(err, tmux.ErrNoServer) {
		return
	}
	agents := map[string]platform.Proc{} // by run
	for _, s := range l.Sessions {
		if p, err := platform.ProcInfo(s.PID); err == nil {
			agents[s.ID] = p
		} else if !errors.Is(err, platform.ErrNoProcess) {
			t.Errorf("look at %s, which attn's tmux runs: %v", s.ID, err)
		}
	}
	cmd := exec.Command(installed.Path, "-S", srv.Socket(), "kill-server")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("kill attn's tmux server in %s: %v: %s", h.Path, err, out)
	}
	waitUntil(t, "attn's tmux server to go", func() bool {
		_, err := srv.List(context.Background())
		return errors.Is(err, tmux.ErrNoServer)
	})
	for deadline := time.Now().Add(15 * time.Second); len(agents) > 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		maps.DeleteFunc(agents, func(_ string, was platform.Proc) bool {
			p, err := platform.ProcInfo(was.PID)
			return errors.Is(err, platform.ErrNoProcess) || err == nil && (p.Dead || p.Start.Sub(was.Start).Abs() > platform.StartSlack)
		})
	}
	for run, p := range agents {
		t.Errorf("15s after attn's tmux was killed, %s's %s (pid %d) hasn't exited", run, p.Comm, p.PID)
		_ = syscall.Kill(p.PID, syscall.SIGKILL)
	}
}

// killTmux waits for an agent that takes its time to end once it is hung up.
func TestKillTmuxWaitsForItsAgents(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	h := shortHome(t)
	srv := tmux.New(h.Tmux(), tmux.Options{Env: os.Environ()})
	installed, err := srv.Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	bin := buildAttn(t)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	work := t.TempDir()
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin", // its hook runs the attn it finds there
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+t.TempDir(),
		sessionEndEnv+"=1",
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	if err := os.WriteFile(filepath.Join(work, lingerName), []byte("1s"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := attn(t, bin, env, "new", work)
	id, _ := startedAgent(t, out, code)
	tm := attachIn(t, bin, env, id)
	tm.waitFor(t, "its screen", func(s string) bool { return strings.Contains(s, hostedMark) })
	tm.send(t, "x") // which it reads once it heeds a hangup
	tm.waitFor(t, "what was typed", func(s string) bool { return strings.Contains(s, "TYPED[x]") })
	tm.send(t, "\x1c")
	if err := tm.exited(t); err != nil {
		t.Errorf("detached: %v", err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	killTmux(t, h, srv, installed)
	if ends := endsOf(t, work); !slices.Equal(ends, []string{"other"}) {
		t.Errorf("as killTmux returns, the agent's ends are %q, want its own", ends)
	}
}

// attached is a command in a pseudo-terminal, drawn by an emulator that
// answers tmux's queries as a terminal does.
type attached struct {
	cmd  *exec.Cmd
	ptm  *os.File
	emu  *cvt.SafeEmulator
	done chan error
	// drawn is closed once everything written to the terminal has been read
	// and nothing holds it open.
	drawn chan struct{}

	mu  sync.Mutex
	out bytes.Buffer
	// reads records when each read of out ended, by how much of out it covered.
	reads []read
}

type read struct {
	end int
	at  time.Time
}

// attachIn runs attn attach ref at 100×30 until it exits or the test ends.
func attachIn(t *testing.T, bin string, env []string, ref string) *attached {
	t.Helper()
	return runIn(t, exec.Command(bin, "attach", ref), env)
}

// runIn runs cmd at 100×30, drawn by an emulator that answers tmux's
// queries, until it exits or the test ends.
func runIn(t *testing.T, cmd *exec.Cmd, env []string) *attached {
	t.Helper()
	return runOn(t, cmd, env, cvt.NewSafeEmulator(100, 30))
}

// runOn is runIn, drawn by emu at its size.
func runOn(t *testing.T, cmd *exec.Cmd, env []string, emu *cvt.SafeEmulator) *attached {
	t.Helper()
	cmd.Env = env
	ptm, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(emu.Width()), Rows: uint16(emu.Height())})
	if err != nil {
		t.Fatal(err)
	}
	a := &attached{cmd: cmd, ptm: ptm, emu: emu, done: make(chan error, 1), drawn: make(chan struct{})}
	stop, answering := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(answering)
		buf := make([]byte, 1024)
		for {
			n, err := a.emu.Read(buf)
			if err != nil {
				return
			}
			select {
			case <-stop:
				return
			default:
			}
			if _, err := ptm.Write(buf[:n]); err != nil {
				return
			}
		}
	}()
	go func() {
		defer close(a.drawn)
		buf := make([]byte, 32<<10)
		for {
			n, err := ptm.Read(buf)
			if n > 0 {
				a.mu.Lock()
				a.out.Write(buf[:n])
				a.reads = append(a.reads, read{end: a.out.Len(), at: time.Now()})
				a.mu.Unlock()
				a.emu.Write(buf[:n])
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { a.done <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		ptm.Close()
		<-a.drawn
		// A status query makes the emulator answer, which wakes the answering
		// reader so it can stop.
		close(stop)
		a.emu.Write([]byte("\x1b[5n"))
		<-answering
	})
	return a
}

func (a *attached) waitFor(t *testing.T, what string, cond func(screen string) bool) {
	t.Helper()
	met := false
	defer func() {
		if !met {
			t.Logf("the screen:\n%s", ansi.Strip(a.emu.Render()))
		}
	}()
	waitUntil(t, what, func() bool { met = cond(ansi.Strip(a.emu.Render())); return met })
}

func (a *attached) send(t *testing.T, keys string) {
	t.Helper()
	if _, err := a.ptm.Write([]byte(keys)); err != nil {
		t.Fatal(err)
	}
}

func (a *attached) written() []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	return bytes.Clone(a.out.Bytes())
}

// arrived is when the byte before offset at arrived.
func (a *attached) arrived(at int) time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	i, _ := slices.BinarySearchFunc(a.reads, at, func(r read, at int) int { return cmp.Compare(r.end, at) })
	return a.reads[min(i, len(a.reads)-1)].at
}

func (a *attached) wrote(text string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Contains(a.out.String(), text)
}

// exited waits up to 15 s for attn attach (tmux by then) to exit and for
// everything it wrote to be read. On Linux the last output can still be in
// flight after exit; it has all arrived once nothing, tmux's server
// included, holds the terminal open.
func (a *attached) exited(t *testing.T) error {
	t.Helper()
	deadline := time.After(15 * time.Second)
	var err error
	select {
	case err = <-a.done:
	case <-deadline:
		t.Fatal("attn attach didn't exit within 15s")
	}
	select {
	case <-a.drawn:
	case <-deadline:
		t.Fatal("its terminal was still open 15s after attn attach began to exit")
	}
	return err
}
