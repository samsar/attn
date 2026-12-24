//go:build e2e

package e2e

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// ocDirEnv names the folder the fake opencode records in: the commands it
// ran (service, api), each TUI's start (tuis) and end (ends), and the
// FIFOs the test drives its TUIs over (<session>.ctl). Its name has no
// ATTN_ prefix, which attn keeps from OpenCode's server.
const ocDirEnv = "E2E_OPENCODE_DIR"

// ocVersion is the version the fake OpenCode reports.
const ocVersion = "2.5.1"

// ocStart is what a fake OpenCode TUI records as it starts: its arguments,
// its folder, and what of its environment attn chose: its tabs, its tmux, and,
// on a host, whether it is the login shell's there, or has this Mac's.
type ocStart struct {
	Args    []string `json:"args"`
	Cwd     string   `json:"cwd"`
	TabsOff bool     `json:"tabs_off"`
	TMUX    bool     `json:"tmux"`
	Login   bool     `json:"login"`
	Mac     bool     `json:"mac"`
	PID     int      `json:"pid"`
}

// ocService is what the fake's opencode service start records: whether
// attn's tmux or attn's own variables reached it.
type ocService struct {
	TMUX bool `json:"tmux"`
	Attn bool `json:"attn"`
}

// fakeOpenCodeCLI is the fake opencode attn runs, by its name: service
// start and api, recorded and answered as OpenCode does, and otherwise a
// TUI. Where the test's environment doesn't reach it, it is a host's.
func fakeOpenCodeCLI(args []string) int {
	dir := os.Getenv(ocDirEnv)
	switch {
	case dir == "":
		return openCodeOnAHost(args)
	case slices.Equal(args, []string{"--version"}):
		fmt.Println(ocVersion)
		return 0
	case len(args) >= 2 && args[0] == "service" && args[1] == "start":
		if recordService(dir, "service") != nil {
			return 1
		}
		fmt.Println("http://127.0.0.1:4096")
		return 0
	case len(args) >= 1 && args[0] == "api":
		if appendLine(filepath.Join(dir, "api"), args[1:]) != nil {
			return 1
		}
		fmt.Println(`{"interrupted":true}`)
		return 0
	}
	return fakeOpenCodeTUI(dir, args)
}

// recordService records in dir's name what of attn's reached the server a
// command starts: service start, or, on a host, auth login.
func recordService(dir, name string) error {
	attnVar := slices.ContainsFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "ATTN_") })
	return appendLine(filepath.Join(dir, name), ocService{TMUX: os.Getenv("TMUX") != "", Attn: attnVar})
}

// commandsAt makes a FIFO at path and reads the lines written to it, whoever
// comes and goes at its other end. It opens it to write too, so that the open
// doesn't wait for a writer: under Rosetta, a signal to a thread waiting in
// one is held until the open returns, and a hangup would never arrive.
func commandsAt(path string) (*bufio.Scanner, error) {
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	return bufio.NewScanner(f), nil
}

// fakeOpenCodeTUI plays an OpenCode TUI with tabs off on the session its
// --session names, reporting as attn's plugin does: waiting on its home
// screen for a session the database doesn't hold yet, else on that
// session's screen. "prompt" on its FIFO puts it on the session's screen,
// as the first prompt does; on a host, a line typed there does, its server
// told of it, and it reports every hostBeat too, as the plugin does, so that
// a node started since hears of it. On a hangup or SIGTERM it sends its
// closing report and exits, recording its end.
func fakeOpenCodeTUI(dir string, args []string) int {
	i := slices.Index(args, "--session")
	if i < 0 || i+1 >= len(args) {
		fmt.Fprintln(os.Stderr, "fake opencode: no --session")
		return 2
	}
	session := args[i+1]
	cwd, err := os.Getwd()
	if err != nil {
		return 1
	}
	overlay := os.Getenv("OPENCODE_CLI_CONFIG_CONTENT")
	start := ocStart{Args: args, Cwd: cwd, TabsOff: strings.Contains(overlay, `"mode":"off"`), TMUX: os.Getenv("TMUX") != "",
		Login: os.Getenv(loginMark) == "1", Mac: os.Getenv(macOnly) != "", PID: os.Getpid()}
	if appendLine(filepath.Join(dir, "tuis"), start) != nil {
		return 1
	}
	attn, database, onHost := filepath.Join(filepath.Dir(os.Args[0]), "attn"), os.Getenv("OPENCODE_DB"), os.Getenv(ocDirEnv) == ""
	if onHost {
		database = filepath.Join(dir, "..", "..", ".local/share/opencode/opencode.db")
		if attn, err = pluginsAttn(); attn == "" || err != nil {
			return fakeFailed(fmt.Errorf("no plugin to report with: %w", err))
		}
	}
	report := func(onScreen, closing bool) error {
		in := map[string]any{"tabs": []any{}, "screen": "", "version": ocVersion, "pid": os.Getpid()}
		switch {
		case closing:
			in["closing"] = true
			b, err := json.Marshal(in)
			if err != nil {
				return err
			}
			return startHook(attn, "tabs", string(b))
		case onScreen:
			in["tabs"], in["screen"] = []any{map[string]any{"sessionID": session, "active": true}}, session
		default:
			in["waiting"] = map[string]string{"session": session, "folder": cwd}
		}
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		cmd := exec.Command(attn, "hook", "opencode", "tabs")
		cmd.Stdin = strings.NewReader(string(b))
		return cmd.Run()
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGHUP, syscall.SIGTERM)
	onScreen := sessionHeld(database, session)
	if err := report(onScreen, false); err != nil {
		fmt.Fprintln(os.Stderr, "fake opencode:", err)
		return 1
	}
	fmt.Printf("fake OpenCode on %s\r\n", session)
	ctl := filepath.Join(dir, session+".ctl")
	os.Remove(ctl)
	commands, err := commandsAt(ctl)
	if err != nil {
		return 1
	}
	prompts := make(chan struct{})
	go func() {
		for commands.Scan() {
			if commands.Text() == "prompt" {
				prompts <- struct{}{}
			}
		}
	}()
	if onHost {
		go func() {
			typed := bufio.NewScanner(os.Stdin)
			for typed.Scan() {
				if err := tellServer(dir, "prompt "+session+" "+cwd); err != nil {
					fmt.Print("the server is gone\r\n")
				}
				prompts <- struct{}{}
			}
		}()
	}
	var beat <-chan time.Time
	if onHost {
		beat = time.Tick(hostBeat)
	}
	for {
		select {
		case <-beat:
			_ = report(onScreen, false) // the next beat, where attn is away
		case <-prompts:
			onScreen = true
			if err := report(onScreen, false); err != nil {
				return 1
			}
			if appendLine(filepath.Join(dir, session+".acks"), "prompt") != nil {
				return 1
			}
		case <-signals:
			err := report(false, true)
			_ = appendLine(filepath.Join(dir, "ends"), session) // the test reads what it found
			if err != nil {
				return 1
			}
			return 0
		}
	}
}

// sessionHeld reports whether OpenCode's database holds session.
func sessionHeld(database, session string) bool {
	db, err := sql.Open("sqlite", database)
	if err != nil {
		return false
	}
	defer db.Close()
	var n int
	return db.QueryRow("SELECT count(*) FROM session_v2 WHERE id = ?", session).Scan(&n) == nil && n > 0
}

// openCodeBin is a throwaway folder holding this binary copied as
// opencode, and attn, which the fake runs its hooks with.
func openCodeBin(t *testing.T, self, attn string) string {
	t.Helper()
	dir := t.TempDir()
	src, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(filepath.Join(dir, "opencode"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(attn, filepath.Join(dir, "attn")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// guardOpenCode fails the test unless every opencode env can reach is the
// fake in bin: none on PATH outside it, and ATTN_OPENCODE_BIN unset or in
// it.
func guardOpenCode(t *testing.T, env []string, bin string) {
	t.Helper()
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		switch name {
		case "ATTN_OPENCODE_BIN":
			if filepath.Dir(value) != bin {
				t.Fatalf("ATTN_OPENCODE_BIN reaches outside the test's folder: %s", value)
			}
		case "PATH":
			for _, d := range filepath.SplitList(value) {
				if _, err := os.Stat(filepath.Join(d, "opencode")); d != bin && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("PATH reaches an opencode outside the test's folder, in %s", d)
				}
			}
		}
	}
}

// ocLines is the JSON lines of the fake's record name in dir.
func ocLines[T any](t *testing.T, dir, name string) []T {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return jsonLines[T](t, name, string(b))
}

// jsonLines is each JSON line of the record name's text.
func jsonLines[T any](t *testing.T, name, text string) []T {
	t.Helper()
	var out []T
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		var v T
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		out = append(out, v)
	}
	return out
}

// prompt has the fake TUI on session take its first prompt, as OpenCode
// does once the database holds the session, and waits until it has.
func prompt(t *testing.T, dir, session string) {
	t.Helper()
	acks := filepath.Join(dir, session+".acks")
	before := len(ocLines[string](t, dir, session+".acks"))
	f, err := os.OpenFile(filepath.Join(dir, session+".ctl"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(f, "prompt"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the TUI to take the prompt", func() bool {
		b, _ := os.ReadFile(acks)
		return strings.Count(string(b), "\n") > before
	})
}

// ocSession is OpenCode's session id shape: ses_, 12 hex digits, 14
// base62 characters.
var ocSession = regexp.MustCompile(`^ses_[0-9a-f]{12}[0-9A-Za-z]{14}$`)

// TestOpenCodeHosted starts OpenCode in attn's tmux (the real tmux, a fake
// opencode found by its name on a PATH of the test's own) and takes it
// through what attn does with an agent it hosts: on the board before its
// first prompt, titled by it after; D ending its TUI; u resuming it on the
// same session; X with e stopping its turn, then its TUI; done with l
// leaving both; attn's tmux killed and the agent resumed; an agent never
// prompted resumed on its id; the refusals; and default: opencode. Its
// server starts once per start, never with attn's tmux in its environment,
// and the log names no session, title or folder.
func TestOpenCodeHosted(t *testing.T) {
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
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	ocBin, ocDir := openCodeBin(t, self, bin), t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	db := openCodeDB(t, dbPath)
	work := filepath.Join(t.TempDir(), "e2e-oc-project")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "TMUX" || name == "TMUX_PANE" || name == "PATH" || name == "ATTN_OPENCODE_BIN" || name == "OPENCODE_DB" || name == "OPENCODE_CONFIG_DIR"
	}),
		"PATH="+ocBin+":/usr/bin:/bin",
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		"OPENCODE_DB="+dbPath,
		"OPENCODE_CONFIG_DIR="+filepath.Join(t.TempDir(), "opencode"),
		ocDirEnv+"="+ocDir,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	guardOpenCode(t, env, ocBin)
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  opencode:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	restart(t, bin, env)
	server := startOpenCode(t, self, env, nil)
	server.hand("server", "")
	awaitObserved(t, h)
	var st model.Status
	if err := json.Unmarshal(get(t, h, "/v1/status"), &st); err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessOpenCode }); i < 0 ||
		strings.Join(st.Harnesses[i].Capabilities, ",") != "hooks,transcripts,end,arguments,versions,served,begin,interrupt" {
		t.Errorf("the status's harnesses: %+v", st.Harnesses)
	}

	// attn new --harness opencode: on the board before any prompt, titled by
	// its folder, hosted; OpenCode's server started first, without attn's
	// tmux or variables; the TUI on a session in OpenCode's shape, tabs off.
	out, code := attn(t, bin, env, "new", "--harness", "opencode", work)
	id, run := startedAgent(t, out, code)
	a := hostedAgent(t, bin, env, id)
	if a.Harness != model.HarnessOpenCode || a.RunID != run || a.Runtime != model.RuntimeTmux || a.Title != filepath.Base(work) ||
		!ocSession.MatchString(a.SessionID) || a.PID != 0 {
		t.Fatalf("the agent attn new started: %+v", a)
	}
	session := a.SessionID
	if s := ocLines[ocService](t, ocDir, "service"); len(s) != 1 || s[0].TMUX || s[0].Attn {
		t.Errorf("opencode service start: %+v, want once, with neither attn's tmux nor its variables", s)
	}
	tuis := ocLines[ocStart](t, ocDir, "tuis")
	if len(tuis) != 1 || !slices.Equal(tuis[0].Args, []string{"--session", session}) || !tuis[0].TabsOff || !tuis[0].TMUX {
		t.Fatalf("the TUI started: %+v", tuis)
	}

	// Its first prompt: the same agent, titled by its session.
	write(t, db, insertSession(session, "", tuis[0].Cwd, "e2e oc task", time.Now()))
	prompt(t, ocDir, session)
	waitUntil(t, "its title", func() bool { a := hostedAgent(t, bin, env, id); return a.Title == "e2e oc task" && a.RunID == run })

	// D at its prompt ends its TUI and stops no turn.
	out, code = attn(t, bin, env, "agent", "done", id)
	if code != 0 || !strings.Contains(out, "attn is ending its OpenCode, "+run) {
		t.Errorf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "its TUI to end", func() bool { return len(ocLines[string](t, ocDir, "ends")) == 1 })
	if api := ocLines[[]string](t, ocDir, "api"); len(api) != 0 {
		t.Errorf("done at its prompt ran opencode api %q", api)
	}

	// u resumes it on the same session, on its screen, once attn has seen
	// its TUI end.
	resumeAgent := func(id, what string) {
		t.Helper()
		waitUntil(t, "resume to go ("+what+")", func() bool {
			out, code := attn(t, bin, env, "agent", "resume", id)
			if code != 0 && !strings.Contains(out, "try again in a moment") {
				t.Fatalf("attn agent resume (%s): exit %d\n%s", what, code, out)
			}
			return code == 0
		})
	}
	resume := func(what string) {
		t.Helper()
		before := len(ocLines[ocStart](t, ocDir, "tuis"))
		resumeAgent(id, what)
		waitUntil(t, "it back in attn's tmux ("+what+")", func() bool {
			a := hostedAgent(t, bin, env, id)
			return a.RunID != "" && a.Intent == model.IntentActive && len(ocLines[ocStart](t, ocDir, "tuis")) > before
		})
		if tuis := ocLines[ocStart](t, ocDir, "tuis"); !slices.Equal(tuis[len(tuis)-1].Args, []string{"--session", session}) {
			t.Errorf("resumed (%s) with %q", what, tuis[len(tuis)-1].Args)
		}
	}
	resume("after done")
	working := func() {
		t.Helper()
		write(t, db, fmt.Sprintf("UPDATE session_v2 SET time_suspended = %d, time_idle = NULL WHERE id = '%s'", time.Now().UnixMilli(), session))
		server.hand("event", ocEvent(fmt.Sprintf("evt_%d", time.Now().UnixNano()), "session.execution.started", time.Now(), `{"sessionID":"`+session+`"}`))
		waitUntil(t, "its turn to run", func() bool { return hostedAgent(t, bin, env, id).Activity == model.ActivityRunning })
	}
	idle := func() {
		t.Helper()
		write(t, db, fmt.Sprintf("UPDATE session_v2 SET time_suspended = NULL, time_idle = %d, idle_outcome = 'succeeded' WHERE id = '%s'", time.Now().UnixMilli(), session))
		server.hand("event", ocEvent(fmt.Sprintf("evt_%d", time.Now().UnixNano()), "session.execution.succeeded", time.Now(), `{"sessionID":"`+session+`"}`))
		// Read by its id, since a dropped agent is off the board. Until attn
		// has seen the turn end, resume is refused as one that goes on.
		waitUntil(t, "its turn to end", func() bool {
			var d model.AgentDetail
			if err := json.Unmarshal(get(t, h, "/v1/agents/"+id), &d); err != nil {
				t.Fatal(err)
			}
			return d.Agent.Activity != model.ActivityRunning
		})
	}

	// X with e while it works stops its turn in OpenCode's server, then ends
	// its TUI.
	working()
	out, code = attn(t, bin, env, "agent", "drop", id, "--end")
	if code != 0 || !strings.Contains(out, "attn is ending its OpenCode") {
		t.Errorf("attn agent drop --end: exit %d\n%s", code, out)
	}
	waitUntil(t, "its TUI to end again", func() bool { return len(ocLines[string](t, ocDir, "ends")) == 2 })
	if api := ocLines[[]string](t, ocDir, "api"); len(api) != 1 || !slices.Equal(api[0], []string{"POST", "/api/session/" + session + "/interrupt"}) {
		t.Errorf("opencode api: %q, want its turn interrupted once", api)
	}
	idle()

	// Done with l while it works leaves its turn and its TUI.
	resume("after drop")
	working()
	tuis = ocLines[ocStart](t, ocDir, "tuis")
	out, code = attn(t, bin, env, "agent", "done", id, "--keep-running")
	if code != 0 || strings.Contains(out, "ending") {
		t.Errorf("attn agent done --keep-running: exit %d\n%s", code, out)
	}
	if !alive(tuis[len(tuis)-1].PID) || len(ocLines[[]string](t, ocDir, "api")) != 1 {
		t.Errorf("left running: TUI alive %v, opencode api run %d times", alive(tuis[len(tuis)-1].PID), len(ocLines[[]string](t, ocDir, "api")))
	}
	waitUntil(t, "its events to say so", func() bool {
		out, _ := attn(t, bin, env, "agent", "events", id)
		return strings.Contains(out, "you left its OpenCode running") && strings.Contains(out, "attn ended its OpenCode")
	})
	idle()
	if out, code := attn(t, bin, env, "agent", "resume", id); code != 0 {
		t.Fatalf("attn agent resume, its TUI running: exit %d\n%s", code, out)
	}

	// What attn refuses of it, in words.
	for _, r := range []struct {
		args []string
		says string
	}{
		{[]string{"agent", "restart", id}, "attn doesn't restart OpenCode agents onto a new version yet"},
		{[]string{"reply", id, "hello"}, "attn doesn't reply to OpenCode agents yet"},
		{[]string{"agent", "move", id}, "attn doesn't move OpenCode agents into its tmux yet"},
		{[]string{"new", "--harness", "opencode", work, "--", "--session", "ses_x"}, "attn chooses the session: leave out --session"},
		{[]string{"new", "--harness", "opencode", work, "--", "--model", "x/y"}, "attn starts OpenCode with --auto and --prompt alone: leave out --model"},
		{[]string{"new", "--harness", "opencode", work, "--", "--auto=false"}, "attn takes --auto without a value: write --auto, or leave it out"},
	} {
		if out, code := attn(t, bin, env, r.args...); code == 0 || !strings.Contains(out, r.says) {
			t.Errorf("attn %q: exit %d\n%s\nwant it refused saying %q", r.args, code, out, r.says)
		}
	}

	// attn's tmux killed: the agent resumed there on the same session.
	run = hostedAgent(t, bin, env, id).RunID
	ends := len(ocLines[string](t, ocDir, "ends"))
	killTmux(t, h, srv, installed)
	waitUntil(t, "its TUI to end with attn's tmux", func() bool { return len(ocLines[string](t, ocDir, "ends")) > ends })
	waitUntil(t, "it resumed in attn's tmux", func() bool {
		a := hostedAgent(t, bin, env, id)
		return a.RunID != "" && a.RunID != run
	})
	if tuis := ocLines[ocStart](t, ocDir, "tuis"); !slices.Equal(tuis[len(tuis)-1].Args, []string{"--session", session}) {
		t.Errorf("resumed after attn's tmux ended with %q", tuis[len(tuis)-1].Args)
	}

	// An agent never prompted, ended and resumed: the same session again.
	out, code = attn(t, bin, env, "new", "--harness", "opencode", work)
	second, _ := startedAgent(t, out, code)
	unbegun := hostedAgent(t, bin, env, second).SessionID
	if out, code := attn(t, bin, env, "agent", "done", second); code != 0 {
		t.Fatalf("attn agent done, never prompted: exit %d\n%s", code, out)
	}
	waitUntil(t, "its TUI to end", func() bool { return slices.Contains(ocLines[string](t, ocDir, "ends"), unbegun) })
	resumeAgent(second, "never prompted")
	waitUntil(t, "it resumed", func() bool {
		tuis := ocLines[ocStart](t, ocDir, "tuis")
		return slices.Equal(tuis[len(tuis)-1].Args, []string{"--session", unbegun})
	})

	// Without attn's plugin in OpenCode, attn starts no OpenCode it wouldn't
	// see.
	if out, code := attn(t, bin, env, "uninstall", "hooks"); code != 0 {
		t.Fatalf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "new", "--harness", "opencode", work); code == 0 || !strings.Contains(out, "attn install hooks") {
		t.Errorf("attn new without the plugin: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}

	// default: opencode starts OpenCode where no harness is asked for.
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  default: opencode\n  opencode:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, bin, env)
	server.hand("server", "")
	awaitObserved(t, h)
	out, code = attn(t, bin, env, "new", work)
	third, _ := startedAgent(t, out, code)
	if a := hostedAgent(t, bin, env, third); a.Harness != model.HarnessOpenCode {
		t.Errorf("attn new with default: opencode started %+v", a)
	}
	if s := ocLines[ocService](t, ocDir, "service"); slices.ContainsFunc(s, func(s ocService) bool { return s.TMUX || s.Attn }) {
		t.Errorf("opencode service start: %+v, never with attn's tmux or variables", s)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{session, unbegun, "e2e oc task", work, "e2e-oc-project"})
	if b, err := os.ReadFile(home.Home{Path: h.Path}.DaemonLog()); err != nil || !strings.Contains(string(b), `"msg":"stopped the turn of an agent you archived"`) {
		t.Errorf("the log doesn't say attn stopped a turn (%v)", err)
	}
}
