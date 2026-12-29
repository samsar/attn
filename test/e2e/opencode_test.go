//go:build e2e

package e2e

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	// The fake OpenCode server writes OpenCode's database in WAL mode, as
	// OpenCode does.
	_ "modernc.org/sqlite"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// runOpenCode is a fake OpenCode TUI or server. For each "<kind> <json>"
// line on hooksEnv's FIFO it runs attn hook opencode <kind> as attn's
// plugin does (attn by path, no shell, JSON on stdin) and acks to
// acksEnv's file. "close <json>" starts the tabs hook, acks and exits
// without waiting, as a closing TUI does.
func runOpenCode() int {
	attn, err := exec.LookPath("attn")
	if err != nil {
		fmt.Fprintln(os.Stderr, "opencode helper:", err)
		return 1
	}
	fifo, err := os.Open(os.Getenv(hooksEnv))
	if err != nil {
		fmt.Fprintln(os.Stderr, "opencode helper:", err)
		return 1
	}
	defer fifo.Close()
	lines := bufio.NewScanner(fifo)
	lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for lines.Scan() {
		kind, input, _ := strings.Cut(lines.Text(), " ")
		var ack string
		switch kind {
		case "close":
			ack = fmt.Sprintf("close exit=%v output=\"\"\n", startHook(attn, "tabs", input))
		default:
			cmd := exec.Command(attn, "hook", "opencode", kind)
			cmd.Stdin = strings.NewReader(input)
			out, err := cmd.CombinedOutput()
			ack = fmt.Sprintf("%s exit=%v output=%q\n", kind, err, out)
		}
		f, err := os.OpenFile(os.Getenv(acksEnv), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "opencode helper:", err)
			return 1
		}
		f.WriteString(ack)
		f.Close()
		if kind == "close" {
			return 0
		}
	}
	time.Sleep(10 * time.Minute) // until the test kills it
	return 0
}

// startHook starts attn hook opencode kind detached, in its own session,
// with input on stdin, as attn's plugin spawns it.
func startHook(attn, kind, input string) error {
	cmd := exec.Command(attn, "hook", "opencode", kind)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if _, err := io.WriteString(stdin, input); err != nil {
		return err
	}
	return stdin.Close()
}

// openCode is one fake OpenCode process; hand has it run attn hook
// opencode kind with input and waits until it has.
type openCode struct {
	cmd  *exec.Cmd
	hand func(kind, input string)
}

// startOpenCode starts a fake OpenCode process in env, on tty when not
// nil, as a TUI is.
func startOpenCode(t *testing.T, self string, env []string, tty *os.File) openCode {
	t.Helper()
	cmd, send := startFIFOHelper(t, exec.Command(self), env, tty, "opencode")
	return openCode{cmd: cmd, hand: func(kind, input string) {
		t.Helper()
		send(kind + " " + input)
	}}
}

// close has the fake TUI hand on its closing report and exit at once, its
// hook still starting, then reaps it as the TUI's shell would: an unreaped
// process is still in the process table and alive to attn.
func (o openCode) close(t *testing.T, input string) {
	t.Helper()
	o.hand("close", input)
	if err := o.cmd.Wait(); err != nil {
		t.Fatalf("the fake OpenCode exited: %v", err)
	}
}

// ocEvent is an OpenCode event as attn's server plugin passes it on: id,
// type, OpenCode's time, data.
func ocEvent(id, typ string, at time.Time, data string) string {
	return fmt.Sprintf(`{"id":%q,"type":%q,"created":%d,"data":%s}`, id, typ, at.UnixMilli(), data)
}

// openCodeDB opens OpenCode's database at path as its server keeps it: the
// session tables from the recorded schema, in WAL mode, held open.
func openCodeDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	schema, err := os.ReadFile(filepath.Join("..", "..", "internal", "adapter", "opencode", "testdata", "schema-2.1.0.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		t.Fatal(err)
	}
	return db
}

func write(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// insertSession is a session_v2 row; columns the adapter doesn't read get
// plain values.
func insertSession(id, parent, dir, title string, created time.Time) string {
	p := "NULL"
	if parent != "" {
		p = "'" + parent + "'"
	}
	return fmt.Sprintf(`INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, model, time_created, time_updated)
		VALUES ('%s', 'prj_e2e', %s, 'slug', '%s', '%s', '2.1.0', '{"id":"fake-model","providerID":"opencode"}', %d, %d)`,
		id, p, dir, title, created.UnixMilli(), created.UnixMilli())
}

// openCodeAgents is the board's OpenCode agents by session.
func openCodeAgents(t *testing.T, bin string, env []string) map[string]model.Agent {
	t.Helper()
	out := map[string]model.Agent{}
	for _, a := range agentsOf(t, bin, env) {
		if a.Harness == model.HarnessOpenCode {
			out[a.SessionID] = a
		}
	}
	return out
}

// awaitObserved waits for h's daemon to have observed OpenCode; its
// adapter waits a beat at startup, and the trust verdict says so
// meanwhile.
func awaitObserved(t *testing.T, h home.Home) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for {
		var st model.Status
		if err := json.Unmarshal(get(t, h, "/v1/status"), &st); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessOpenCode })
		if i >= 0 && !st.Harnesses[i].Poll.LastSuccessAt.IsZero() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 40s for OpenCode to be observed: %+v, trust %+v", st.Harnesses, st.Trust)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func awaitBoard(t *testing.T, bin string, env []string, what string, cond func(map[string]model.Agent) bool) map[string]model.Agent {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := openCodeAgents(t, bin, env)
		if cond(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 20s for %s; the board's OpenCode agents: %+v", what, got)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// tree maps every file and folder under root to its bytes.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || d.IsDir() {
			out[rel+"/"] = ""
			return err
		}
		b, err := os.ReadFile(path)
		out[rel] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// OpenCode observed beside a fake Claude: with opencode: enabled: true and
// attn install hooks, a fake OpenCode's sessions show on the board as its
// plugins and database say. It covers a permission wait, a finished turn,
// tab positions, a question, a failed turn, a subagent's ask, a closed tab
// and a TUI closed mid-turn whose turn runs on in the background. Status
// lists OpenCode with its plugin reporting; uninstall leaves OpenCode's
// config byte for byte; the log names no session, title, ask or folder.
func TestOpenCodeObserved(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	ocConfig := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(ocConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ocConfig, "opencode.jsonc"), []byte(`{"$schema":"https://example.invalid"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ocBefore := tree(t, ocConfig)
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	db := openCodeDB(t, dbPath)

	claude := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/claude", name: "claude-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "idle"}
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		"ATTN_LOG_LEVEL=debug",
		// attn install hooks and the plugin's processes find this attn.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"OPENCODE_CONFIG_DIR="+ocConfig,
		"OPENCODE_DB="+dbPath,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{claude}),
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  opencode:\n    enabled: true\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 || !strings.Contains(out, "installed its plugin in "+filepath.Join(ocConfig, "plugins", "attn")) {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	restart(t, bin, env)
	var st model.Status
	if err := json.Unmarshal(get(t, h, "/v1/status"), &st); err != nil {
		t.Fatal(err)
	}
	if st.Trust.Level != model.TrustOK || !strings.HasSuffix(st.Trust.Summary, "opencode agents not seen yet: waiting for attn's plugins in OpenCode to report, as attn has just started") {
		t.Errorf("trust as the daemon starts: %+v", st.Trust)
	}
	awaitObserved(t, h)

	now := time.Now()
	write(t, db,
		insertSession("ses_e2e_one", "", "/tmp/e2e/one", "e2e one task", now.Add(-10*time.Minute)),
		insertSession("ses_e2e_two", "", "/tmp/e2e/two", "e2e two task", now.Add(-9*time.Minute)),
		fmt.Sprintf("UPDATE session_v2 SET time_suspended = %d WHERE id = 'ses_e2e_one'", now.Add(-time.Minute).UnixMilli()),
		fmt.Sprintf("UPDATE session_v2 SET time_idle = %d, idle_outcome = 'succeeded' WHERE id = 'ses_e2e_two'", now.Add(-2*time.Minute).UnixMilli()),
	)
	server := startOpenCode(t, self, env, nil)
	tui := startOpenCode(t, self, env, openTTY(t))
	server.hand("server", "")
	tui.hand("tabs", fmt.Sprintf(`{"tabs":[{"sessionID":"ses_e2e_one","active":true},{"sessionID":"ses_e2e_two"}],"screen":"ses_e2e_one","version":"2.1.0","pid":%d}`,
		tui.cmd.Process.Pid))
	server.hand("event", ocEvent("evt_e2e01", "permission.asked", time.Now(), `{"id":"per_e2e1","sessionID":"ses_e2e_one","action":"bash","resources":["git push origin e2e"]}`))

	got := awaitBoard(t, bin, env, "a permission and a turn done", func(a map[string]model.Agent) bool {
		return a["ses_e2e_one"].Because == model.BecauseApproval && a["ses_e2e_two"].Because == model.BecauseTurnDone
	})
	one, two := got["ses_e2e_one"], got["ses_e2e_two"]
	if one.Title != "e2e one task" || one.Pending == nil || one.Pending.Wants != "git push origin e2e" || one.Detail != "approve bash: git push origin e2e" ||
		one.Kind != model.KindInteractive || one.TTY == "" || one.Version != "2.1.0" || one.PID != 0 {
		t.Errorf("the session waiting on a permission: %+v", one)
	}
	if two.Title != "e2e two task" || two.Activity != model.ActivityNeedsYou {
		t.Errorf("the session turn done: %+v", two)
	}
	if one.Tab == nil || *one.Tab != (model.Tab{N: 1, Of: 2}) || two.Tab == nil || *two.Tab != (model.Tab{N: 2, Of: 2}) {
		t.Errorf("their tabs: %+v and %+v, want 1 of 2 and 2 of 2", one.Tab, two.Tab)
	}
	if !slices.ContainsFunc(agentsOf(t, bin, env), func(a model.Agent) bool { return a.Harness == model.HarnessClaude && a.Cwd == claude.cwd }) {
		t.Error("Claude's agent isn't on the board beside OpenCode's")
	}
	if err := json.Unmarshal(get(t, h, "/v1/status"), &st); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(st.Harnesses, func(hs model.HarnessStatus) bool { return hs.ID == model.HarnessOpenCode })
	if i < 0 || st.Harnesses[i].Name != "OpenCode" || !st.Harnesses[i].Hooks.Installed || st.Harnesses[i].Hooks.Reporting == nil ||
		*st.Harnesses[i].Hooks.Reporting != (model.Reporting{Servers: 1, TUIs: 1}) || st.Harnesses[i].Poll.LastSuccessAt.IsZero() ||
		strings.Join(st.Harnesses[i].Capabilities, ",") != "hooks,transcripts,end,arguments,versions,served,begin,interrupt,restart,move,reply,queue" {
		t.Errorf("the status's harnesses: %+v", st.Harnesses)
	}
	if out, _ := attn(t, bin, env, "status"); !strings.Contains(out, "plugin installed, 1 server and 1 TUI reporting") {
		t.Errorf("attn status:\n%s", out)
	}

	// A question, after the permission's reply.
	server.hand("event", ocEvent("evt_e2e02", "permission.replied", time.Now(), `{"sessionID":"ses_e2e_one","requestID":"per_e2e1","reply":"once"}`))
	server.hand("event", ocEvent("evt_e2e03", "form.created", time.Now(), `{"form":{"id":"frm_e2e1","sessionID":"ses_e2e_one","title":"Which e2e branch?","fields":[{"key":"b","type":"string"}]}}`))
	awaitBoard(t, bin, env, "a question", func(a map[string]model.Agent) bool {
		return a["ses_e2e_one"].Because == model.BecauseQuestion && a["ses_e2e_one"].Detail == "question: Which e2e branch?"
	})

	// A failed turn: claimed as it begins, released as it fails.
	write(t, db, fmt.Sprintf("UPDATE session_v2 SET time_suspended = %d WHERE id = 'ses_e2e_two'", time.Now().UnixMilli()))
	server.hand("event", ocEvent("evt_e2e04", "session.execution.started", time.Now(), `{"sessionID":"ses_e2e_two"}`))
	failed := time.Now()
	write(t, db, fmt.Sprintf("UPDATE session_v2 SET time_suspended = NULL, time_idle = %d, idle_outcome = 'failed' WHERE id = 'ses_e2e_two'", failed.UnixMilli()))
	server.hand("event", ocEvent("evt_e2e05", "session.execution.failed", failed, `{"sessionID":"ses_e2e_two","error":{"type":"provider.rate-limit","message":"e2e secret message"}}`))
	awaitBoard(t, bin, env, "a failed turn", func(a map[string]model.Agent) bool {
		return a["ses_e2e_two"].Because == model.BecauseError && a["ses_e2e_two"].Detail == "error: rate limited"
	})

	// A subagent's ask, which lands on its root, once the question is
	// answered.
	server.hand("event", ocEvent("evt_e2e06", "form.replied", time.Now(), `{"id":"frm_e2e1","sessionID":"ses_e2e_one","answer":{"b":"e2e secret answer"}}`))
	write(t, db, insertSession("ses_e2e_kid", "ses_e2e_one", "/tmp/e2e/one", "e2e kid task", time.Now()))
	server.hand("event", ocEvent("evt_e2e07", "session.created", time.Now(), `{"sessionID":"ses_e2e_kid","parentID":"ses_e2e_one","projectID":"prj_e2e","slug":"kid","version":"2.1.0"}`))
	server.hand("event", ocEvent("evt_e2e08", "permission.asked", time.Now(), `{"id":"per_e2e2","sessionID":"ses_e2e_kid","action":"edit","resources":["/tmp/e2e/one/kid.go"]}`))
	got = awaitBoard(t, bin, env, "a subagent's ask on its root", func(a map[string]model.Agent) bool {
		return a["ses_e2e_one"].Because == model.BecauseApproval && a["ses_e2e_one"].Pending != nil && a["ses_e2e_one"].Pending.Tool == "edit"
	})
	if _, ok := got["ses_e2e_kid"]; ok {
		t.Error("the subagent's session is an agent of its own")
	}

	// The TUI closes mid-turn, exiting as its closing hook starts: its turn
	// runs on in the background, and the session goes when the turn ends. The
	// session whose turn had ended leaves with the TUI, as a deliberate close,
	// not a crash.
	server.hand("event", ocEvent("evt_e2e09", "permission.replied", time.Now(), `{"sessionID":"ses_e2e_kid","requestID":"per_e2e2","reply":"once"}`))
	tui.hand("tabs", fmt.Sprintf(`{"tabs":[{"sessionID":"ses_e2e_one","active":true}],"screen":"ses_e2e_one","version":"2.1.0","pid":%d}`,
		tui.cmd.Process.Pid))
	awaitBoard(t, bin, env, "the second tab closed", func(a map[string]model.Agent) bool {
		one, shown := a["ses_e2e_one"]
		_, two := a["ses_e2e_two"]
		return shown && one.Tab == nil && !two
	})
	tui.close(t, fmt.Sprintf(`{"tabs":[],"screen":"","version":"2.1.0","closing":true,"pid":%d}`, tui.cmd.Process.Pid))
	got = awaitBoard(t, bin, env, "the turn running on in the background", func(a map[string]model.Agent) bool {
		_, two := a["ses_e2e_two"]
		return a["ses_e2e_one"].Kind == model.KindBackground && !two
	})
	if bg := got["ses_e2e_one"]; bg.Activity != model.ActivityRunning || bg.TTY != "" {
		t.Errorf("in the background: %+v", bg)
	}
	write(t, db, fmt.Sprintf("UPDATE session_v2 SET time_suspended = NULL, time_idle = %d, idle_outcome = 'succeeded' WHERE id = 'ses_e2e_one'", time.Now().UnixMilli()))
	server.hand("event", ocEvent("evt_e2e10", "session.execution.succeeded", time.Now(), `{"sessionID":"ses_e2e_one"}`))
	awaitBoard(t, bin, env, "the session gone as its turn ended", func(a map[string]model.Agent) bool { return len(a) == 0 })

	if out, code := attn(t, bin, env, "uninstall", "hooks"); code != 0 || !strings.Contains(out, "removed its plugin from") {
		t.Fatalf("attn uninstall hooks: exit %d\n%s", code, out)
	}
	if after := tree(t, ocConfig); !mapsEqual(ocBefore, after) {
		t.Errorf("OpenCode's config after attn uninstall hooks:\n%v\nwant\n%v", after, ocBefore)
	}
	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	checkLog(t, h, []string{"ses_e2e_", "e2e one task", "e2e two task", "/tmp/e2e/one", "/tmp/e2e/two", "git push origin e2e", "Which e2e branch", "e2e secret"})
	b, err := os.ReadFile(home.Home{Path: h.Path}.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"msg":"hook event","harness":"opencode","event":"permission.asked"`) {
		t.Errorf("the log says nothing of the kinds of OpenCode's events at debug")
	}
}

// insertMessage is a session_message row as OpenCode's server writes one:
// data is the message minus its type and id.
func insertMessage(id, session, typ string, seq int, at time.Time, data string) string {
	return fmt.Sprintf(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data) VALUES ('%s', '%s', '%s', %d, %d, %d, '%s')`,
		id, session, typ, seq, at.UnixMilli(), at.UnixMilli(), data)
}

// ocTool is a settled tool part of an OpenCode response: name, input,
// output and metadata (a shell's exit code, a subagent call's session).
func ocTool(id, name, input, output, metadata string, at time.Time) string {
	return fmt.Sprintf(`{"type":"tool","id":%q,"name":%q,"executed":true,"state":{"status":"completed","input":%s,"content":[{"type":"text","text":%q}],"metadata":%s},"time":{"created":%d}}`,
		id, name, input, output, metadata, at.UnixMilli())
}

// OpenCode's agent view, beside the chief on the fake Claude: a fake
// session whose server writes messages and totals as its turn runs (a
// failing shell test, an edit, a commit, subagents, a compaction) reads as
// Claude's do: transcript, followed; subagents as work; facts since you
// looked; spend and context; its TUI and server as processes; attn mcp's
// agent_text and agent; and an errand writing its card from a packet with
// no tool output and the planted token removed. The log names none of it.
func TestOpenCodeAgentView(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/chief.errandTimeoutAt="+errandTimeout.String())
	h := shortHome(t)
	stopDaemonAtEnd(t, h)
	claudeDir, configDir, notes := t.TempDir(), t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	ocConfig := filepath.Join(t.TempDir(), "opencode")
	if err := os.MkdirAll(ocConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	db := openCodeDB(t, dbPath)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		"ATTN_LOG_LEVEL=debug",
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"OPENCODE_CONFIG_DIR="+ocConfig,
		"OPENCODE_DB="+dbPath,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		errandsEnv+"="+notes,
		refreshesEnv+"="+filepath.Join(t.TempDir(), "refreshes"),
		"GORACE=atexit_sleep_ms=0",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents --plain: exit %d\n%s", code, out)
	}
	if err := os.WriteFile(h.Config(), []byte("harnesses:\n  opencode:\n    enabled: true\n"+fullView+"chief:\n  errands: on\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "install", "hooks"); code != 0 {
		t.Fatalf("attn install hooks: exit %d\n%s", code, out)
	}
	restart(t, bin, env)
	awaitObserved(t, h)

	// A turn: your prompt with a planted token; a failing shell test, an edit,
	// a commit and a foreground subagent; the session's totals.
	const (
		root, kid1, kid2 = "ses_e2e_view", "ses_e2e_kid1", "ses_e2e_kid2"
		folder           = "/tmp/e2e/view"
		model1           = `{"id":"fake-model","providerID":"opencode"}`
	)
	now := time.Now()
	at := func(s int) time.Time { return now.Add(time.Duration(s-600) * time.Second) }
	write(t, db,
		insertSession(root, "", folder, "errand-write", at(0)),
		insertSession(kid1, root, folder, "e2e foreground task", at(30)),
		fmt.Sprintf("UPDATE session_v2 SET agent = 'general', time_idle = %d, idle_outcome = 'succeeded', tokens_input = 2000, cost = 0.02 WHERE id = '%s'", at(60).UnixMilli(), kid1),
		fmt.Sprintf("UPDATE session_v2 SET time_suspended = %d, tokens_input = 10000, tokens_output = 800, tokens_cache_read = 40000, cost = 0.40 WHERE id = '%s'", at(10).UnixMilli(), root),
		insertMessage("msg_e2e01", root, "user", 4, at(10), `{"text":"`+promptWords+`, the token is `+plantedToken+`","files":[],"agents":[],"skills":[],"time":{"created":1}}`),
		insertMessage("msg_e2e02", root, "assistant", 6, at(11), `{"agent":"build","model":`+model1+`,"content":[`+
			`{"type":"text","text":"e2e: testing the lexer first"},`+
			ocTool("call_e1", "shell", `{"command":"go test ./lexer"}`, toolOutputMark+" --- FAIL: TestLex", `{"exit":1}`, at(12))+`,`+
			ocTool("call_e2", "edit", `{"path":"/tmp/e2e/view/lexer.go","oldString":"x","newString":"y"}`, "Edited lexer.go", `{}`, at(13))+`,`+
			ocTool("call_e3", "shell", `{"command":"git commit -m \"e2e: the lexer fix\""}`, "[main 0000000] e2e: the lexer fix", `{"exit":0}`, at(14))+`,`+
			ocTool("call_e4", "subagent", `{"agent":"general","description":"e2e foreground task","prompt":"E2E-SUBAGENT-PROMPT"}`, "done", `{"sessionID":"`+kid1+`","status":"completed"}`, at(30))+
			`],"finish":"tool-calls","tokens":{"input":9000,"output":700,"reasoning":0,"cache":{"read":40000,"write":0}},"cost":0.4,"time":{"created":1,"completed":2}}`),
	)
	server := startOpenCode(t, self, env, nil)
	tui := startOpenCode(t, self, env, openTTY(t))
	server.hand("server", "")
	tui.hand("tabs", fmt.Sprintf(`{"tabs":[{"sessionID":%q,"active":true,"model":"opencode/fake-model","window":200000}],"screen":%q,"version":"2.1.0","pid":%d}`,
		root, root, tui.cmd.Process.Pid))
	server.hand("event", ocEvent("evt_e2ev01", "session.execution.started", at(10), `{"sessionID":"`+root+`"}`))
	got := awaitBoard(t, bin, env, "the turn running", func(a map[string]model.Agent) bool { return a[root].Activity == model.ActivityRunning })
	id := got[root].ID
	if a := got[root]; a.Spent == nil || a.Spent.Tokens() != 52800 || a.Spent.CostUSD < 0.419 || a.Context == nil || a.Context.UsedTokens != 49700 ||
		a.Context.WindowTokens != 200000 || a.Model != "opencode/fake-model" {
		t.Errorf("its spend and context: %+v, %+v, %q", a.Spent, a.Context, a.Model)
	}

	c := client.New(h.Socket())
	tr, err := c.Transcript(t.Context(), id, model.TranscriptQuery{})
	if err != nil {
		t.Fatal(err)
	}
	brief := func(rs []model.Record) []string {
		out := make([]string, 0, len(rs))
		for _, r := range rs {
			line := string(r.Kind) + ": " + r.Text
			if r.Tool != nil {
				line = "tool: " + r.Tool.Name + " " + r.Tool.Input
				if r.Tool.Result != nil && r.Tool.Result.Error {
					line += " · failed"
				}
			}
			out = append(out, line)
		}
		return out
	}
	want := []string{"prompt: " + promptWords + ", the token is " + plantedToken, "text: e2e: testing the lexer first", "tool: shell go test ./lexer · failed",
		"tool: edit lexer.go", `tool: shell git commit -m "e2e: the lexer fix"`, "tool: subagent e2e foreground task"}
	if got := brief(tr.Records); !slices.Equal(got, want) || tr.End == "" {
		t.Errorf("the transcript %q, end %q; want %q", got, tr.End, want)
	}

	// Followed: the turn ends with a background subagent still running; the
	// response that made it comes after the cursor; then a compaction.
	write(t, db,
		insertSession(kid2, root, folder, "Child session - 2026-10-21T10:00:00.000Z", at(40)),
		fmt.Sprintf("UPDATE session_v2 SET agent = 'explore', time_suspended = %d, tokens_input = 3000 WHERE id = '%s'", at(40).UnixMilli(), kid2),
		insertMessage("msg_e2e03", root, "assistant", 8, at(40), `{"agent":"build","model":`+model1+`,"content":[`+
			ocTool("call_e5", "subagent", `{"agent":"explore","description":"e2e background task","prompt":"E2E-SUBAGENT-PROMPT","background":true}`, "in the background", `{"sessionID":"`+kid2+`","status":"running"}`, at(40))+
			`],"finish":"stop","time":{"created":1,"completed":2}}`),
		insertMessage("msg_e2e04", root, "idle", 9, at(41), `{"outcome":"succeeded","time":{"created":1}}`),
		fmt.Sprintf("UPDATE session_v2 SET time_suspended = NULL, time_idle = %d, idle_outcome = 'succeeded' WHERE id = '%s'", at(41).UnixMilli(), root),
	)
	server.hand("event", ocEvent("evt_e2ev02", "session.execution.succeeded", at(41), `{"sessionID":"`+root+`"}`))
	next, err := c.Transcript(t.Context(), id, model.TranscriptQuery{After: tr.End, Wait: 3 * time.Second})
	if err != nil || !slices.Equal(brief(next.Records), []string{"tool: subagent e2e background task"}) {
		t.Errorf("followed: %q, %v", brief(next.Records), err)
	}
	awaitBoard(t, bin, env, "its turn done, a subagent running", func(a map[string]model.Agent) bool {
		return a[root].Because == model.BecauseTurnDone && a[root].Detail == "turn done · 1 subagent running"
	})
	work, err := c.Work(t.Context(), id)
	if err != nil || len(work.Items) != 2 || work.Running.Subagents != 1 || work.Items[0].ID != kid2 || work.Items[0].Status != model.WorkRunning ||
		work.Items[0].Label != "e2e background task" || work.Items[1].ID != kid1 || work.Items[1].Status != model.WorkFinished {
		t.Errorf("its work: %+v, %v", work, err)
	}
	if kid, err := c.Transcript(t.Context(), id, model.TranscriptQuery{Item: kid2}); err != nil || kid.Missing || kid.Item != kid2 {
		t.Errorf("a subagent's session, read in its place: %+v, %v", kid, err)
	}
	facts, err := c.Facts(t.Context(), id, time.Time{})
	if err != nil || facts.PRs != nil || facts.Commits.Count != 1 || facts.Commits.Items[0] != "e2e: the lexer fix" || facts.Files.Count != 1 ||
		facts.Files.Items[0] != "lexer.go" || facts.ToolCalls.Count != 5 || facts.Prompt == nil {
		t.Errorf("what it says: %+v, %v", facts, err)
	}
	p, err := c.Process(t.Context(), id)
	if err != nil || p.PID != tui.cmd.Process.Pid || p.Shows != 1 || p.Server == nil || p.Server.PID != server.cmd.Process.Pid {
		t.Errorf("its processes: %+v, %v", p, err)
	}
	write(t, db, insertMessage("msg_e2e05", root, "compaction", 10, at(50), `{"status":"completed","reason":"auto","summary":"E2E-SUMMARY","time":{"created":1}}`))
	got = awaitBoard(t, bin, env, "its context gone with the compaction", func(a map[string]model.Agent) bool { return a[root].Context == nil })
	if a := got[root]; a.Spent == nil || a.Spent.Tokens() != 55800 {
		t.Errorf("its spend, its subagents' with it: %+v", a.Spent)
	}

	// attn mcp: agent_text gives prompts, replies and tool lines without
	// output; agent names the harness and version.
	cmd := exec.CommandContext(t.Context(), bin, "mcp")
	cmd.Env = env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(name string) string {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"id": id}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if text := call("agent_text"); !strings.Contains(text, "[user] "+promptWords) || !strings.Contains(text, "[agent] e2e: testing the lexer first") ||
		!strings.Contains(text, "[tool] shell: go test ./lexer · failed") || strings.Contains(text, toolOutputMark) || strings.Contains(text, "E2E-SUMMARY") {
		t.Errorf("agent_text:\n%s", text)
	}
	if agent := call("agent"); !strings.Contains(agent, `"harness":"opencode"`) || !strings.Contains(agent, `"version":"2.1.0"`) {
		t.Errorf("agent:\n%s", agent)
	}
	cs.Close()

	// An errand on the fake Claude writes the card; its packet names the
	// harness and holds no tool output and no planted token.
	if _, err := c.Act(t.Context(), id, model.ActionSeen, model.ActionRequest{}, client.NewIdempotencyKey()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		card, err := c.Card(t.Context(), id, nil)
		if err == nil && card.Stands.By == model.AuthorChief {
			if card.Stands.Value != "tests pass; waiting on review" || card.Health.Value.Verdict != model.VerdictFine {
				t.Errorf("the card the chief wrote: %+v", card)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no card written a minute after it was opened: %+v, %v", card, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	runs, err := filepath.Glob(filepath.Join(notes, "*.json"))
	if err != nil || len(runs) == 0 {
		t.Fatalf("no errand run noted: %v", err)
	}
	for _, f := range runs {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var run errandNote
		if err := json.Unmarshal(b, &run); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(run.Stdin, "- harness: OpenCode 2.1.0") || !strings.Contains(run.Stdin, promptWords) || !strings.Contains(run.Stdin, "[removed]") ||
			strings.Contains(run.Stdin, plantedToken) || strings.Contains(run.Stdin, toolOutputMark) || strings.Contains(run.Stdin, "pull requests") {
			t.Errorf("the packet:\n%s", run.Stdin)
		}
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{root, kid1, kid2, `"errand-write"`, folder, promptWords, plantedToken, toolOutputMark, "go test ./lexer",
		"e2e: the lexer fix", "e2e foreground task", "e2e background task", "E2E-SUMMARY", "E2E-SUBAGENT-PROMPT"})
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}
