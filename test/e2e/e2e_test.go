//go:build e2e

// Package e2e drives the real attn binary end to end: the CLI auto-starts
// the daemon, which polls a fake claude (this test binary, re-executed)
// over a temporary Claude config directory, and everything comes back
// through the API. Nothing reads the real ~/.claude or ~/.attn, and every
// process a test starts is stopped when it ends.
package e2e

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/samsar/attn/internal/adapter/adaptertest"
	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/daemon"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/setup"
)

// The test binary doubles as the fake claude and as the helper processes
// that stand in for Claude sessions.
const (
	modeEnv   = "ATTN_E2E_MODE"   // "claude", "helper", "hooks", "opencode" or "signin"
	agentsEnv = "ATTN_E2E_AGENTS" // the fake claude prints this file
	// A "hooks" helper runs the hooks it reads from hooksEnv's FIFO, one
	// "<event> <input JSON>" line each, as Claude runs a command hook, and
	// appends a line to acksEnv's file after each.
	hooksEnv     = "ATTN_E2E_HOOKS"
	acksEnv      = "ATTN_E2E_ACKS"
	refreshesEnv = "ATTN_E2E_REFRESHES"
	// A fake claude started by attn new registers its session in this
	// directory, and the fake claude agents --json lists it while it lives.
	hostedEnv = "ATTN_E2E_HOSTED"
	// With spinEnv, a hosted fake claude redraws its screen about 30 times a
	// second, as Claude does with its spinner running.
	spinEnv = "ATTN_E2E_SPIN"
	// With sessionEndEnv, a hosted fake claude runs attn's SessionEnd hook as
	// it ends, as Claude does.
	sessionEndEnv = "ATTN_E2E_SESSION_END"
	// With errandsEnv, the fake claude answers the chief's errands
	// (errands_test.go), recording each run's argv, stdin and environment in
	// that directory; without it, it refuses them.
	errandsEnv = "ATTN_E2E_ERRANDS"
	// With authHangsEnv, the fake claude's auth status writes its pid to
	// that file and never answers.
	authHangsEnv = "ATTN_E2E_AUTH_HANGS"
	// With authEnv, its auth status and login are a host's (hostclaude_test.go),
	// its sign-in that file.
	authEnv = "ATTN_E2E_AUTH"
)

func TestMain(m *testing.M) {
	// Copies of this binary named as a terminal app, a shell, opencode, codex or
	// agy stand in for them (enter_test.go, rex_test.go, opencode_hosted_test.go,
	// codex_test.go, fakeagy_test.go, hostagy_test.go).
	switch base := filepath.Base(os.Args[0]); {
	case base == "opencode":
		os.Exit(fakeOpenCodeCLI(os.Args[1:]))
	case base == "codex":
		os.Exit(fakeCodex(os.Args[1:]))
	case base == "agy":
		os.Exit(fakeAgy(os.Args[1:]))
	case base == fakeTerminalName, base == fakeGhosttyName, base == fakeRexName:
		os.Exit(fakeTerminal(os.Args[1:]))
	case base == fakeShellName, base == "-"+fakeShellName:
		os.Exit(fakeShell())
	case base == "claude" && os.Getenv(modeEnv) == "":
		os.Exit(claudeOnAHost())
	}
	switch os.Getenv(modeEnv) {
	case "claude":
		os.Exit(fakeClaude())
	case "helper":
		time.Sleep(10 * time.Minute) // until the test kills it
		os.Exit(0)
	case "hooks":
		os.Exit(runHooks())
	case "opencode":
		os.Exit(runOpenCode())
	case "signin":
		os.Exit(fakeHostSignIn())
	}
	// Clear the test terminal's own variables: attn's hooks and attn attach
	// would read your session's id or Rex pane and pass it on. Each test sets
	// what it needs.
	for _, name := range []string{"ITERM_SESSION_ID", "TERM_PROGRAM", "REX_SESSION", "REX_BLOCK", "REX_BIN_DIR", "REX_CLIENT", "REX_SERVER"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	// Every harness's things are in a home of the tests' own, those that no
	// variable moves too. An attn that finds one in yours refuses to run (goBuild).
	homeDir, err := os.MkdirTemp("", "attn-e2e-home")
	if err != nil {
		panic(err)
	}
	if err := moveHome(homeDir); err != nil {
		panic(err)
	}
	// Nor is a node that a test starts kept by your systemd, which would start it again
	// for good once the test has killed it, or taken for one that is, where a unit of
	// systemd's runs the tests.
	run := filepath.Join(homeDir, "run")
	if err := errors.Join(os.Mkdir(run, 0o700), os.Setenv("XDG_RUNTIME_DIR", run), os.Unsetenv("INVOCATION_ID")); err != nil {
		panic(err)
	}
	if refusals, err = os.MkdirTemp("", "attn-e2e-refused"); err != nil {
		panic(err)
	}
	if err := errors.Join(beginOurs(), hideYourAttn(filepath.Join(homeDir, "path"))); err != nil {
		panic(err)
	}
	// Likewise OpenCode's config and database, and Codex's home, which install,
	// uninstall, doctor and a daemon that runs them touch.
	ocDir, err := os.MkdirTemp("", "attn-e2e-opencode")
	if err != nil {
		panic(err)
	}
	for name, path := range map[string]string{
		"OPENCODE_CONFIG_DIR": filepath.Join(ocDir, "config"),
		"OPENCODE_DB":         filepath.Join(ocDir, "data", "opencode.db"),
		"CODEX_HOME":          filepath.Join(ocDir, "codex-home"),
	} {
		if err := os.Setenv(name, path); err != nil {
			panic(err)
		}
	}
	// A daemon resumes agents in its login shell's environment, so every test
	// daemon gets a stand-in shell that reads no profile, never yours.
	shell, err := writeLoginShell()
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("SHELL", shell); err != nil {
		panic(err)
	}
	code := m.Run()
	if left := refusedSince(); left != "" {
		fmt.Fprintf(os.Stderr, "once the test that built it was over:\n%s", left)
		code = 1
	}
	os.RemoveAll(refusals)
	os.Remove(ours)
	os.RemoveAll(filepath.Dir(shell))
	os.RemoveAll(ocDir)
	os.RemoveAll(homeDir)
	removeLinuxClaudes()
	os.Exit(code)
}

// moveHome makes dir the tests' HOME, with no variable left that names a folder
// of a harness's. go and docker, which the tests run too, still find their own
// things in yours.
func moveHome(dir string) error {
	names := []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"}
	out, err := exec.Command("go", append([]string{"env"}, names...)...).Output()
	if err != nil {
		return fmt.Errorf("find where go keeps its things: %w", err)
	}
	values := strings.Split(string(out), "\n")
	for i, name := range names {
		if err := os.Setenv(name, values[i]); err != nil {
			return err
		}
	}
	if yours, err := os.UserHomeDir(); err == nil && os.Getenv("DOCKER_CONFIG") == "" {
		if err := os.Setenv("DOCKER_CONFIG", filepath.Join(yours, ".docker")); err != nil {
			return err
		}
	}
	return adaptertest.Elsewhere(dir)
}

// writeLoginShell writes a stand-in login shell: started as attn starts
// your login shell (-l -i -c command), it runs the command through sh,
// which reads no profile.
func writeLoginShell() (string, error) {
	dir, err := os.MkdirTemp("", "attn-e2e-shell")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "loginsh")
	return path, os.WriteFile(path, []byte("#!/bin/sh\nexec /bin/sh -c \"$4\"\n"), 0o700)
}

// runHooks is a fake Claude session that runs the hooks the test sends it,
// as Claude Code runs a command hook: attn's command through sh, the input
// on stdin, attn found on PATH.
func runHooks() int {
	fifo, err := os.Open(os.Getenv(hooksEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "hooks helper:", err)
		return 1
	}
	defer fifo.Close()
	lines := bufio.NewScanner(fifo)
	for lines.Scan() {
		event, input, _ := strings.Cut(lines.Text(), " ")
		cmd := exec.Command("/bin/sh", "-c", claude.HookCommand(event))
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		ack := fmt.Sprintf("%s exit=%v output=%q\n", event, err, out)
		f, err := os.OpenFile(os.Getenv(acksEnv), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "hooks helper:", err)
			return 1
		}
		f.WriteString(ack)
		f.Close()
	}
	time.Sleep(10 * time.Minute) // until the test kills it
	return 0
}

// fakeClaude is `claude agents --json`, `claude -p /usage` (attn's usage
// refresh), the chief's errands with errandsEnv, and the session attn new
// starts with hostedEnv (hosted_test.go); it refuses anything else.
func fakeClaude() int {
	switch args := os.Args[1:]; {
	case slices.Equal(args, []string{"-p", "/usage", "--safe-mode", "--strict-mcp-config", "--settings", `{"disableAllHooks":true}`, "--no-session-persistence"}):
		return fakeUsage()
	case slices.Equal(args, []string{"agents", "--json"}):
		return fakeAgents()
	case slices.Equal(args, []string{"auth", "status", "--json"}):
		if path := os.Getenv(authEnv); path != "" {
			return fakeAuthStatus(path)
		}
		return fakeMacAuth()
	case len(args) > 0 && args[0] == "-p" && slices.Contains(args, "--json-schema") && os.Getenv(errandsEnv) != "":
		return fakeErrand(args)
	case os.Getenv(hostedEnv) != "":
		return fakeSession(args)
	}
	fmt.Fprintf(os.Stderr, "fake claude: unexpected argv %q\n", os.Args[1:])
	return 2
}

// fakeMacAuth is claude auth status --json on this Mac: signed in, with
// the account's email, which attn never reads; or, with authHangsEnv, no
// answer.
func fakeMacAuth() int {
	if path := os.Getenv(authHangsEnv); path != "" {
		if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fake claude:", err)
			return 2
		}
		time.Sleep(time.Minute) // until attn stops it
		return 2
	}
	out, err := json.Marshal(map[string]any{"loggedIn": true, "authMethod": "claude.ai", "apiProvider": "firstParty", "email": accountEmail})
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 2
	}
	os.Stdout.Write(out)
	return 0
}

// fakeAgents prints the agents file's sessions, plus the live sessions
// attn new started.
func fakeAgents() int {
	b, err := os.ReadFile(os.Getenv(agentsEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(b, &entries); err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	if dir := os.Getenv(hostedEnv); dir != "" {
		hosted, err := hostedSessions(dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake claude:", err)
			return 1
		}
		entries = append(entries, hosted...)
	}
	out, err := json.Marshal(entries)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	os.Stdout.Write(out)
	return 0
}

// session is one fake Claude session: a helper process and what the fake
// claude says about it.
type session struct {
	pid                  int
	cwd, name, sessionID string
	status, waitingFor   string
}

func TestEndToEnd(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()

	waiting := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "waiting", waitingFor: "permission prompt"}
	idleHelper := startHelper(t, self)
	idle := session{pid: idleHelper.Process.Pid, cwd: "/tmp/e2e/beta", name: "beta-name", sessionID: "00000000-0000-4000-8000-0000000000b2", status: "idle"}
	// The busy one runs in a terminal of its own, as a session in a tab does,
	// which the board reads back as its tty.
	tty := openTTY(t)
	busy := session{pid: startHelperOn(t, self, tty).Process.Pid, cwd: "/tmp/e2e/gamma", name: "gamma-name", sessionID: "00000000-0000-4000-8000-0000000000c3", status: "busy"}
	agentsFile := writeAgents(t, []session{waiting, idle, busy})
	const idleTitle = "e2e idle title"
	writeTranscript(t, configDir, idle, idleTitle)
	writeRegistry(t, configDir, waiting, time.Now().Add(-2*time.Hour))
	stopDaemonAtEnd(t, h)

	// The CLI passes its environment to the daemon it starts, and the daemon
	// passes it to claude, which is how the fake-claude mode reaches the fake.
	// Debug logging proves even debug lines name no agent.
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
	)

	out, code := attn(t, bin, env, "agents", "--plain")
	if code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("%d lines, want 3:\n%s", len(lines), out)
	}
	wantRows := []struct{ column, because, since, title, detail string }{
		{"needs_you", "approval", "2h", waiting.name, "permission prompt"},
		{"needs_you", "turn_done", "", idleTitle, "turn done"},
		{"running", "-", "", busy.name, "busy"},
	}
	for i, w := range wantRows {
		f := strings.Split(lines[i], "\t")
		if len(f) != 9 || f[0] != w.column || f[4] != w.because || f[7] != w.title || f[8] != w.detail || (w.since != "" && f[5] != w.since) {
			t.Errorf("line %d = %q, want column %s, reason %s, since %q, title %q, detail %q", i+1, lines[i], w.column, w.because, w.since, w.title, w.detail)
		}
	}

	// The busy agent runs on its terminal; the others, started without one,
	// on none.
	out, code = attn(t, bin, env, "agents", "--json")
	if code != 0 {
		t.Fatalf("attn agents --json: exit %d\n%s", code, out)
	}
	var board model.Board
	if err := json.Unmarshal([]byte(out), &board); err != nil {
		t.Fatal(err)
	}
	for _, c := range board.Columns {
		for _, a := range c.Rows {
			if want := map[int]string{busy.pid: tty.Name()}[a.PID]; a.TTY != want {
				t.Errorf("%s is on %q, want %q", a.Title, a.TTY, want)
			}
		}
	}

	out, code = attn(t, bin, env, "--snapshot", "120x30")
	if code != 0 {
		t.Fatalf("attn --snapshot: exit %d\n%s", code, out)
	}
	frame := strings.TrimSuffix(out, "\n")
	if n := len(strings.Split(frame, "\n")); n != 30 {
		t.Errorf("snapshot has %d lines, want 30", n)
	}
	if strings.ContainsRune(frame, '\x1b') {
		t.Error("snapshot has escape sequences")
	}
	for _, want := range []string{"NEEDS YOU", "RUNNING", waiting.name, idleTitle, busy.name} {
		if !strings.Contains(frame, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, frame)
		}
	}

	// The busy agent's view: its card written with the CLI, a title of yours,
	// and its process's usage, read from the kernel.
	gamma := strings.Split(lines[2], "\t")[2]
	const yours = "e2e title of yours"
	if out, code := attn(t, bin, env, "agent", "edit", gamma, "--title", yours, "--goal", "e2e goal"); code != 0 || !strings.Contains(out, yours) {
		t.Fatalf("attn agent edit: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "agent", "show", gamma, "--json")
	if code != 0 {
		t.Fatalf("attn agent show: exit %d\n%s", code, out)
	}
	var shown struct {
		model.AgentDetail
		Process *model.Process `json:"process"`
	}
	if err := json.Unmarshal([]byte(out), &shown); err != nil {
		t.Fatal(err)
	}
	if a := shown.Agent; a.Title != yours || a.TitleSource != model.TitleFromYou || a.SessionTitle != busy.name || a.Goal != "e2e goal" ||
		shown.Conversations != 1 || shown.Conversation != 1 || shown.HostName == "" {
		t.Errorf("attn agent show: %+v", shown.AgentDetail)
	}
	if p := shown.Process; p == nil || p.PID != busy.pid || p.Processes != 1 || p.MemoryBytes == 0 || !p.CPUSince.Before(p.ReadAt) {
		t.Errorf("its process: %+v", p)
	}
	out, code = attn(t, bin, env, "--snapshot", "120x30", "--snapshot-agent", gamma)
	if code != 0 || !strings.Contains(out, " ── board › agent  "+yours+" ─") || !strings.Contains(out, "e2e goal") || !strings.Contains(out, "pid          "+strconv.Itoa(busy.pid)) {
		t.Errorf("the agent's view: exit %d\n%s", code, out)
	}

	alpha, beta := strings.Split(lines[0], "\t")[2], strings.Split(lines[1], "\t")[2]
	if out, code := attn(t, bin, env, "agent", "park", alpha); code != 0 || !strings.Contains(out, "paused") {
		t.Fatalf("attn agent park: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "wait", beta, "--on", "ci"); code != 0 || !strings.Contains(out, "waiting: CI") {
		t.Fatalf("attn agent wait: exit %d\n%s", code, out)
	}

	out, code = attn(t, bin, env, "status")
	pid := daemonPID(t, h)
	if code != 0 || !strings.Contains(out, "pid "+strconv.Itoa(pid)) {
		t.Fatalf("attn status: exit %d\n%s", code, out)
	}
	stopDaemon(t, bin, env, h, pid)

	// While the daemon is down, beta's process ends. The next command starts a
	// new daemon, which still has alpha paused and beta waiting, now ended.
	idleHelper.Process.Kill()
	idleHelper.Wait()
	writeAgentsTo(t, agentsFile, []session{waiting, busy})
	out, code = attn(t, bin, env, "agents", "--plain")
	if code != 0 {
		t.Fatalf("attn agents --plain after the restart: exit %d\n%s", code, out)
	}
	if again := daemonPID(t, h); again == pid {
		t.Fatalf("the daemon wasn't restarted (pid %d)", pid)
	}
	rows := map[string][]string{}
	for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		f := strings.Split(line, "\t")
		rows[f[2]] = f
	}
	if f := rows[alpha]; len(f) != 9 || f[0] != "paused" || f[8] != "paused" {
		t.Errorf("after the restart alpha is %q, want in paused", f)
	}
	if f := rows[beta]; len(f) != 9 || f[0] != "waiting" || f[3] != "ended" || f[8] != "waiting: CI · ended" {
		t.Errorf("after the restart beta is %q, want in waiting, ended", f)
	}
	if f := rows[gamma]; len(f) != 9 || f[7] != yours {
		t.Errorf("after the restart gamma is %q, want titled %q", f, yours)
	}
	if _, err := os.Stat(h.DB()); err != nil {
		t.Errorf("no attn.db: %v", err)
	}

	// Archived: alpha (live, marked done), then beta (ended, with a goal and a
	// done-when), newest first. A search finds alpha by its title and beta by
	// its goal or done-when, each shown in its own column; resuming alpha puts
	// it back on the board, active.
	const betaGoal, betaDone = "the zephyr rollout", "no quokka alerts for a day"
	if out, code := attn(t, bin, env, "agent", "edit", beta, "--goal", betaGoal, "--done-when", betaDone); code != 0 {
		t.Fatalf("attn agent edit: exit %d\n%s", code, out)
	}
	for _, id := range []string{alpha, beta} {
		if out, code := attn(t, bin, env, "agent", "done", id); code != 0 {
			t.Fatalf("attn agent done %s: exit %d\n%s", id, code, out)
		}
	}
	archived := func(args ...string) [][]string {
		t.Helper()
		out, code := attn(t, bin, env, append([]string{"agents", "--archived", "--plain"}, args...)...)
		if code != 0 {
			t.Fatalf("attn agents --archived %v: exit %d\n%s", args, code, out)
		}
		var rows [][]string
		for line := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
			if line != "" {
				rows = append(rows, strings.Split(line, "\t"))
			}
		}
		return rows
	}
	rowsArchived := archived()
	if len(rowsArchived) != 2 || rowsArchived[0][2] != beta || rowsArchived[0][5] != "ended" || rowsArchived[1][2] != alpha || rowsArchived[1][3] != "marked_done" ||
		rowsArchived[1][5] != "live" || rowsArchived[1][7] != waiting.cwd || rowsArchived[1][8] != waiting.name {
		t.Errorf("archived: %q", rowsArchived)
	}
	if found := archived("--search", "ALPHA"); len(found) != 1 || found[0][2] != alpha {
		t.Errorf("searching for alpha: %q", found)
	}
	for _, search := range []string{"ZEPHYR", "quokka day"} {
		if found := archived("--search", search); len(found) != 1 || found[0][2] != beta {
			t.Errorf("searching for %q: %q", search, found)
		}
	}
	out, code = attn(t, bin, env, "--snapshot", "120x30", "--snapshot-archived")
	if code != 0 || !strings.Contains(out, " ── board › archived ─") || !strings.Contains(out, "╭─ archived (2) ─") || !strings.Contains(out, idleTitle) || !strings.Contains(out, "you marked it done · session still open") {
		t.Errorf("the Archived view: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "--snapshot", "200x30", "--snapshot-archived")
	if code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), "HOW IT LEFT FOLDER GOAL DONE WHEN LEFT") || !strings.Contains(out, betaGoal) || !strings.Contains(out, betaDone) {
		t.Errorf("the Archived view at 200 columns: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "resume", alpha); code != 0 || !strings.Contains(out, "needs_you") {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	if rowsArchived = archived(); len(rowsArchived) != 1 || rowsArchived[0][2] != beta {
		t.Errorf("after resuming alpha: %q", rowsArchived)
	}
	// Beta's process has ended and its folder is gone, so resuming it is
	// refused, and it stays archived.
	if out, code := attn(t, bin, env, "agent", "resume", beta); code != 1 || !strings.Contains(out, "its folder, "+idle.cwd+", is gone") {
		t.Errorf("attn agent resume on one whose process ended: exit %d\n%s", code, out)
	}
	if after := archived(); len(after) != 1 || after[0][0] != "done" || after[0][2] != beta || after[0][3] != "marked_done" || after[0][5] != "ended" {
		t.Errorf("after a refused resume: %q, was %q", after, rowsArchived)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{waiting.name, idle.name, busy.name, idleTitle, waiting.cwd, idle.cwd, busy.cwd, yours, "e2e goal", betaGoal, betaDone})
}

// The upgrade, with two real builds: a new build at the daemon's path
// replaces the daemon at the next command, which says so in one line; a
// build from elsewhere leaves it running and says so; restart and stop do
// it by hand. On macOS the builds ask a fake launchctl, which has no agent
// loaded.
func TestUpgrade(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	launchctl, calls := fakeLaunchctl(t)
	bin := filepath.Join(dir, "bin", "attn")
	buildVersion(t, bin, "e2e-old", launchctl)
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || out != "" {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	old := daemonPID(t, h)

	buildVersion(t, bin, "e2e-new", launchctl) // make build
	out, code := attn(t, bin, env, "agents", "--plain")
	pid := daemonPID(t, h)
	if want := fmt.Sprintf("attn: replaced the daemon (pid %d, attn e2e-old) with this attn (pid %d)\n", old, pid); code != 0 || out != want {
		t.Fatalf("after the build: exit %d, %q; want %q", code, out, want)
	}
	if out, code := attn(t, bin, env, "status"); code != 0 || !strings.Contains(out, "version e2e-new") || !strings.Contains(out, "binary     "+bin+"\n") {
		t.Errorf("attn status: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || out != "" || daemonPID(t, h) != pid {
		t.Errorf("the next command: exit %d, %q, pid %d (was %d)", code, out, daemonPID(t, h), pid)
	}

	other := filepath.Join(dir, "elsewhere", "attn")
	buildVersion(t, other, "e2e-other", launchctl)
	out, code = attn(t, other, env, "agents", "--plain")
	if want := fmt.Sprintf("attn: the daemon (pid %d) is another attn (e2e-new, %s), which this one leaves running; attn daemon restart starts this one\n", pid, bin); code != 0 || out != want || daemonPID(t, h) != pid {
		t.Errorf("a build from elsewhere: exit %d, %q, pid %d; want %q, pid %d", code, out, daemonPID(t, h), want, pid)
	}

	out, code = attn(t, bin, env, "daemon", "restart")
	restarted := daemonPID(t, h)
	if want := fmt.Sprintf("attn daemon: restarted (pid %d; it was pid %d)\n", restarted, pid); code != 0 || out != want {
		t.Errorf("attn daemon restart: exit %d, %q; want %q", code, out, want)
	}
	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 || out != fmt.Sprintf("attn daemon: stopped (pid %d)\n", restarted) {
		t.Errorf("attn daemon stop: exit %d, %q", code, out)
	}
	if out, code := attn(t, bin, env, "status"); code != 1 || !strings.Contains(out, "not running") {
		t.Errorf("attn status after the stop: exit %d\n%s", code, out)
	}
	if runtime.GOOS != "darwin" {
		return
	}
	b, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(got) != 2 || slices.ContainsFunc(got, func(c string) bool { return !strings.HasPrefix(c, "print gui/") }) {
		t.Errorf("launchctl calls %q, want one print for the replacement and one for the restart", got)
	}
}

// buildVersion builds attn at path with version and the given launchctl,
// as make build does: a new file at the path beside a running daemon.
func buildVersion(t *testing.T, path, version, launchctl string) {
	t.Helper()
	ldflags := "-X github.com/samsar/attn/internal/version.Version=" + version + " -X github.com/samsar/attn/cmd.launchctl=" + launchctl
	goBuild(t, path, "", ldflags)
}

// goBuild builds the attn that a test runs on this machine, at path, with the
// build tags tags, none where empty. It refuses to run where a harness's folder
// is your own (main_e2e.go), and a test in which it did fails, however it was
// started, as does one that would have run the attn you have installed (hideYourAttn).
// It finds no process but the tests' own (internal/platform's
// proc_e2e.go). An attn built for Linux, to run in a container, has a home of its
// own there and doesn't refuse, and all it finds there is the test's.
func goBuild(t *testing.T, path, tags, ldflags string) {
	t.Helper()
	ldflags = fmt.Sprintf("%s -X 'main.refusedNote=%s' -X 'github.com/samsar/attn/internal/platform.testRun=%s'", ldflags, refusedNote(path), ours)
	cmd := exec.CommandContext(t.Context(), "go", "build", "-tags", strings.TrimSuffix("e2e,"+tags, ","), "-o", path, "-ldflags", ldflags, "github.com/samsar/attn")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build attn: %v\n%s", err, out)
	}
	if err := runsOurs(path); err != nil {
		t.Fatal(err)
	}
	t.Setenv(noteEnv, noteOf(t.Name()))
	t.Cleanup(func() {
		for _, note := range []string{refusedNote(path), noteOf(t.Name())} {
			if why := refusal(t, note); why != "" {
				t.Error(why)
			}
		}
	})
}

// ours is a file that tells the attn under test which processes are the tests':
// the test process's pid and start, then the programs made for them to run (runsOurs)
// and the processes that are theirs whoever began them (staysOurs).
var ours string

func beginOurs() error {
	f, err := os.CreateTemp("", "attn-e2e-ours")
	if err != nil {
		return err
	}
	ours = f.Name()
	self, err := os.Executable()
	start, serr := platform.ProcStart(os.Getpid())
	_, werr := fmt.Fprintln(f, os.Getpid(), start.UnixMicro())
	return errors.Join(err, serr, werr, f.Close(), runsOurs(self))
}

// runsOurs says that what runs program is the tests', even where nothing of theirs
// began it, as an agent in attn's tmux. Name only a program that the tests built or
// copied themselves, never one that others run too, such as the installed tmux or
// /bin/sh: what you begin with it meanwhile would count as the tests'.
func runsOurs(program string) error {
	program, err := filepath.EvalSymlinks(program) // as the system names it
	if err != nil {
		return err
	}
	return addOurs(program)
}

// staysOurs says that process pid is the tests', also once the one of theirs that
// began it has gone, where its program is one that others run too, as a shell that a
// fake agent leaves running.
func staysOurs(pid int) error {
	start, err := platform.ProcStart(pid)
	if err != nil {
		return err
	}
	return addOurs(pid, start.UnixMicro())
}

func addOurs(line ...any) error {
	f, err := os.OpenFile(ours, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(f, line...)
	return errors.Join(err, f.Close())
}

// findsOursAlone fails the test unless the attn at bin is one that finds no process
// but the tests' (goBuild): any other would find the agents you run.
func findsOursAlone(t *testing.T, bin string) {
	t.Helper()
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool {
		return s.Key == "-ldflags" && strings.Contains(s.Value, "platform.testRun="+ours+"'")
	}) || !slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool {
		return s.Key == "-tags" && slices.Contains(strings.Split(s.Value, ","), "e2e")
	}) {
		t.Fatalf("%s would find the agents you run: build it with goBuild, and with no -trimpath in GOFLAGS, which hides how it was built", bin)
	}
}

// refusals is the folder where each attn that goBuild built says why it refused
// to run, in a file of its own (refusedNote).
var refusals string

func refusedNote(path string) string {
	return filepath.Join(refusals, fmt.Sprintf("%x", sha256.Sum256([]byte(path))))
}

// refusal is what note says, and drops it: why the attn that goBuild built last refused
// to run (refusedNote), or what a test asked of one that isn't its own (noteOf). "" where
// there is none since this was asked; one left empty is a refusal too.
func refusal(t *testing.T, note string) string {
	t.Helper()
	why, err := os.ReadFile(note)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err := errors.Join(err, os.Remove(note)); err != nil {
		t.Fatal(err)
	}
	return cmp.Or(string(why), emptyNote)
}

const emptyNote = "it didn't get to say why\n"

// refusedSince is what no test has asked for: why an attn that outlived its test
// refused to run.
func refusedSince() string {
	notes, err := os.ReadDir(refusals)
	if err != nil {
		return err.Error() + "\n"
	}
	var out strings.Builder
	for _, n := range notes {
		why, err := os.ReadFile(filepath.Join(refusals, n.Name()))
		if err != nil {
			why = []byte(err.Error() + "\n")
		}
		out.WriteString(cmp.Or(string(why), emptyNote))
	}
	return out.String()
}

// noteEnv has the stand-in for an attn that no test built (hideYourAttn) note what it was
// asked under the test that asked, though that is over by then, as with a late hook: the
// next test isn't failed for it, but the whole run is (TestMain). So it is for what is
// asked without the variable.
const noteEnv = "ATTN_E2E_NOTE"

func noteOf(test string) string {
	return filepath.Join(refusals, strings.ReplaceAll(test, "/", "_"))
}

// ownRefusals gives a test that reads the notes, or makes some, a folder of its own for
// them, so that it reads and drops no other test's.
func ownRefusals(t *testing.T) {
	t.Helper()
	all := refusals
	refusals = t.TempDir()
	t.Cleanup(func() { refusals = all })
}

// yourAgents are the commands of the harnesses attn finds by itself: a test's daemon
// would find yours.
var yourAgents = []string{"claude", "opencode", "codex", "agy"}

// hideYourAttn has PATH find no attn but one that a test puts there first. A folder that
// holds one, as Homebrew's may, gives way to one in dir of links to all else in it, with
// a stand-in for that attn, which runs nothing and notes what it was asked: by that the
// test fails that asked (goBuild), or the whole run (TestMain). Where none is installed,
// a stand-in comes last, so that a test that would run yours fails there too.
func hideYourAttn(dir string) error {
	folders, hidden := filepath.SplitList(os.Getenv("PATH")), false
	for i, from := range folders {
		yours, to := filepath.Join(from, "attn"), filepath.Join(dir, strconv.Itoa(i))
		_, err := os.Stat(yours)
		attns := err == nil
		if !attns && !slices.ContainsFunc(yourAgents, func(name string) bool {
			_, err := os.Stat(filepath.Join(from, name))
			return err == nil
		}) {
			continue
		}
		entries, err := os.ReadDir(from)
		err = errors.Join(err, os.MkdirAll(to, 0o700))
		if attns {
			err = errors.Join(err, standIn(to, yours))
		}
		for _, e := range entries {
			if !strings.EqualFold(e.Name(), "attn") && !slices.ContainsFunc(yourAgents, func(name string) bool { return strings.EqualFold(name, e.Name()) }) {
				err = errors.Join(err, os.Symlink(filepath.Join(from, e.Name()), filepath.Join(to, e.Name())))
			}
		}
		if err != nil {
			return err
		}
		folders[i], hidden = to, hidden || attns
	}
	if !hidden {
		last := filepath.Join(dir, "last")
		if err := standIn(last, "the attn on your PATH, had you one"); err != nil {
			return err
		}
		folders = append(folders, last)
	}
	return os.Setenv("PATH", strings.Join(folders, string(filepath.ListSeparator)))
}

// standIn puts a stand-in for yours, an attn that no test built, in dir, a new folder.
func standIn(dir, yours string) error {
	why := "a test would have run " + yours + ", not its own: put its attn's folder first on its PATH"
	script := fmt.Sprintf("#!/bin/sh\nnote=${%s:-%s}\necho \"${note##*/}: attn $*:\" %s >> \"$note\"\nexit 97\n", noteEnv, shellQuote(noteOf("some test")), shellQuote(why))
	return errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "attn"), []byte(script), 0o700))
}

// The attn that you have installed is run by no test, and one that would have run it is
// noted under its own name, on a machine with none too. A test's own, first on its PATH,
// is run as ever.
func TestNoTestRunsYourAttn(t *testing.T) {
	ownRefusals(t)
	with := t.TempDir()
	if err := os.WriteFile(filepath.Join(with, "attn"), []byte("#!/bin/sh\necho yours ran\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const system = "/usr/bin:/bin"
	for _, tt := range []struct{ name, path, first, asker, out, noted string }{
		{name: "yours", path: with + ":" + system, asker: "TestOne", noted: "TestOne: attn status: a test would have run " + with + "/attn, not its own"},
		{name: "none", path: system, asker: "TestOne", noted: "TestOne: attn status: a test would have run the attn on your PATH, had you one, not its own"},
		{name: "none, by a test unknown", path: system, noted: "some test: attn status: a test would have run"},
		{name: "yours, after the test's own", path: with + ":" + system, first: with + ":", asker: "TestOne", out: "yours ran\n"},
		{name: "none, after the test's own", path: system, first: with + ":", asker: "TestOne", out: "yours ran\n"},
	} {
		t.Setenv("PATH", tt.path)
		err := hideYourAttn(t.TempDir())
		cmd := exec.Command("/bin/sh", "-c", "attn status 2>/dev/null")
		cmd.Env = []string{"PATH=" + tt.first + os.Getenv("PATH")}
		note := noteOf("some test")
		if tt.asker != "" {
			note = noteOf(tt.asker)
			cmd.Env = append(cmd.Env, noteEnv+"="+note)
		}
		out, _ := cmd.Output()
		why := refusal(t, note)
		if err != nil || string(out) != tt.out || !strings.HasPrefix(why, tt.noted) || (why == "") != (tt.noted == "") {
			t.Errorf("%s: %v, printed %q, noted %q; want %q and %q", tt.name, err, out, why, tt.out, tt.noted)
		}
		if left := refusedSince(); left != "" {
			t.Errorf("%s: noted elsewhere too: %q", tt.name, left)
		}
	}
}

// fakeLaunchctl writes a launchctl that records each call and answers as
// launchd does for an agent that isn't loaded (exit 113).
func fakeLaunchctl(t *testing.T) (path, calls string) {
	t.Helper()
	dir := t.TempDir()
	path, calls = filepath.Join(dir, "launchctl"), filepath.Join(dir, "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$*\" >> %q\nexit 113\n", calls)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, calls
}

func daemonPID(t *testing.T, h home.Home) int {
	t.Helper()
	held, pid, err := daemon.ProbeLock(h.PIDFile())
	if err != nil || !held || pid == 0 {
		t.Fatalf("daemon lock: held %v, pid %d, %v", held, pid, err)
	}
	return pid
}

// stopDaemon sends the daemon SIGTERM and waits until attn status says it
// and its socket are gone.
func stopDaemon(t *testing.T, bin string, env []string, h home.Home, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		out, code := attn(t, bin, env, "status")
		if code == 1 && strings.Contains(out, "not running") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("attn status still exits %d 10s after SIGTERM:\n%s", code, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Lstat(h.Socket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket still there after the daemon stopped: %v", err)
	}
}

func buildAttn(t *testing.T) string {
	t.Helper()
	return buildAttnTagged(t, "")
}

// buildAttnTagged is buildAttn with the build tags tags, none where empty.
func buildAttnTagged(t *testing.T, tags string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "attn")
	goBuild(t, bin, tags, "")
	return bin
}

// shortHome is an ATTN_HOME short enough for its socket path, which darwin
// caps at 103 bytes. Its config.yaml sets fullView.
func shortHome(t *testing.T) home.Home {
	t.Helper()
	dir, err := os.MkdirTemp("", "attn")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	// Mark the home before config.yaml goes in, or attn would take a
	// directory with files and no marker for someone else's.
	h := home.Home{Path: filepath.Join(dir, "h")}
	if err := h.Ensure(slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Config(), []byte(fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	// Setup, which a new home's first board opens over whatever a test types.
	if err := setup.Change(h, func(a *setup.Answers) { a.At, a.Later = time.Now(), true }); err != nil {
		t.Fatal(err)
	}
	return h
}

// fullView is in every test's config.yaml: tests that drive the board read
// its hints and cards whole, while a fresh attn opens in zen; and no board
// asks for a star, which would take the status bar in place of its hints.
const fullView = "view: full\nask_star: false\n"

// headerCount matches a column header's label and count, with "of N" while
// a search narrows the board.
var headerCount = regexp.MustCompile(`(NEEDS YOU|RUNNING|WAITING|PARKED) +(\d+)( of \d+)? `)

// boardTotal adds up the four column headers' counts; false when s isn't
// the whole board, as while a search narrows it.
func boardTotal(s string) (int, bool) {
	found := headerCount.FindAllStringSubmatch(s, -1)
	if len(found) != 4 {
		return 0, false
	}
	total := 0
	for _, f := range found {
		if f[3] != "" {
			return 0, false
		}
		n, _ := strconv.Atoi(f[2])
		total += n
	}
	return total, true
}

// searchCount is the location bar's count while a search narrows the
// board: 1 of 3 match.
var searchCount = regexp.MustCompile(`\d+ of \d+ match\b`)

// startHelper starts a stand-in Claude session in a session of its own,
// with no terminal, and kills it when the test ends.
func startHelper(t *testing.T, self string) *exec.Cmd {
	t.Helper()
	return startHelperOn(t, self, nil)
}

// startHelperOn is startHelper with tty as the helper's terminal, when not
// nil.
func startHelperOn(t *testing.T, self string, tty *os.File) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), modeEnv+"=helper", "GORACE=atexit_sleep_ms=0")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if tty != nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr.Setctty = true
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	return cmd
}

func openTTY(t *testing.T) *os.File {
	t.Helper()
	ptm, tty, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tty.Close()
		ptm.Close()
	})
	return tty
}

// writeAgents writes what the fake claude prints, shaped as Claude Code
// 2.1.288 prints it, and returns the file.
func writeAgents(t *testing.T, sessions []session) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agents.json")
	writeAgentsTo(t, path, sessions)
	return path
}

func writeAgentsTo(t *testing.T, path string, sessions []session) {
	t.Helper()
	entries := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		e := map[string]any{
			"pid": s.pid, "cwd": s.cwd, "kind": "interactive", "startedAt": time.Now().UnixMilli(),
			"sessionId": s.sessionID, "name": s.name, "status": s.status,
		}
		if s.waitingFor != "" {
			e["waitingFor"] = s.waitingFor
		}
		entries = append(entries, e)
	}
	b, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeTranscript gives s a transcript whose latest ai-title is title.
func writeTranscript(t *testing.T, configDir string, s session, title string) {
	t.Helper()
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lines := `{"type":"user","message":"hello"}` + "\n" +
		`{"type":"ai-title","aiTitle":"an older title","sessionId":"` + s.sessionID + `"}` + "\n" +
		`{"type":"ai-title","aiTitle":"` + title + `","sessionId":"` + s.sessionID + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, s.sessionID+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeRegistry writes s's session registry record as Claude does. Its
// procStart is the kernel's start time for s's process, so attn trusts its
// statusUpdatedAt.
func writeRegistry(t *testing.T, configDir string, s session, statusSince time.Time) {
	t.Helper()
	start, err := platform.ProcStart(s.pid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{
		"pid": s.pid, "sessionId": s.sessionID, "cwd": s.cwd, "procStart": start.UTC().Format("Mon Jan _2 15:04:05 2006"),
		"kind": "interactive", "entrypoint": "cli", "status": s.status, "waitingFor": s.waitingFor,
		"statusUpdatedAt": statusSince.UnixMilli(),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(configDir, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(s.pid)+".json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
}

func stopDaemonAtEnd(t *testing.T, h home.Home) {
	t.Cleanup(func() {
		if held, pid, err := daemon.ProbeLock(h.PIDFile()); err == nil && held && pid > 0 {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})
}

func attn(t *testing.T, bin string, env []string, args ...string) (string, int) {
	t.Helper()
	findsOursAlone(t, bin)
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return out.String(), exitErr.ExitCode()
	}
	if err != nil {
		t.Fatalf("run attn %q: %v", args, err)
	}
	return out.String(), 0
}

// checkLog checks the daemon's log is JSON lines that never name an agent.
func checkLog(t *testing.T, h home.Home, secrets []string) {
	t.Helper()
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	logs := strings.TrimSuffix(string(b), "\n")
	if logs == "" {
		t.Fatal("the daemon log is empty")
	}
	for i, line := range strings.Split(logs, "\n") {
		if !json.Valid([]byte(line)) {
			t.Errorf("log line %d isn't JSON: %q", i+1, line)
		}
	}
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Errorf("the daemon log contains %q", s)
		}
	}
	if !strings.Contains(logs, `"msg":"daemon ready"`) || !strings.Contains(logs, `"msg":"daemon stopped"`) {
		t.Errorf("the log lacks the ready and stopped lines:\n%s", logs)
	}
}

// fakeUsage is `claude -p /usage`: once it has checked it runs as attn's
// own work, reading nothing, it caches usage of 12% and 81% in
// CLAUDE_CONFIG_DIR's global config, as Claude does.
func fakeUsage() int {
	in, err := io.ReadAll(os.Stdin)
	if err != nil || len(in) > 0 || os.Getenv("ATTN_INTERNAL") != "1" {
		fmt.Fprintf(os.Stderr, "fake claude: stdin %q (%v), ATTN_INTERNAL=%q\n", in, err, os.Getenv("ATTN_INTERNAL"))
		return 3
	}
	f, err := os.OpenFile(os.Getenv(refreshesEnv), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	fmt.Fprintln(f, "/usage")
	f.Close()
	if err := writeGlobalConfig(os.Getenv("CLAUDE_CONFIG_DIR"), time.Now(), 12, 81); err != nil {
		fmt.Fprintln(os.Stderr, "fake claude:", err)
		return 1
	}
	fmt.Println("Current session: 12% used")
	return 0
}

// Made-up ids in the global config, which attn must never pass on.
const (
	fakeAccountUUID = "00000000-0000-4000-8000-000000000001"
	fakeEmail       = "someone@example.invalid"
)

// writeGlobalConfig writes Claude's global config as Claude Code 2.1.289
// does after fetching the account's usage at fetched.
func writeGlobalConfig(configDir string, fetched time.Time, five, seven float64) error {
	window := func(used float64, resets time.Duration) map[string]any {
		return map[string]any{"utilization": used, "resets_at": fetched.Add(resets).UTC().Format("2006-01-02T15:04:05.000000+00:00")}
	}
	b, err := json.MarshalIndent(map[string]any{
		"numStartups":  7,
		"oauthAccount": map[string]any{"accountUuid": fakeAccountUUID, "emailAddress": fakeEmail},
		"cachedUsageUtilization": map[string]any{
			"fetchedAtMs": fetched.UnixMilli(),
			"accountUuid": fakeAccountUUID,
			"utilization": map[string]any{"five_hour": window(five, 3*time.Hour), "seven_day": window(seven, 72*time.Hour), "seven_day_opus": nil},
		},
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(configDir, ".claude.json"), b, 0o600)
}
