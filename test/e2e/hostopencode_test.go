//go:build e2e

package e2e

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The fake opencode on a host: this binary, copied onto the login PATH there
// as its installer puts it. Nothing of the test's environment reaches it, so
// it keeps what it records under ~/.e2e/opencode, with the database's schema,
// which the test puts there. What a session does goes through its background
// server, as OpenCode's does: opencode service start leaves one running,
// which alone makes and writes the database, at OpenCode's own place, and
// runs attn's hooks as the plugin in OpenCode's config says, or none where
// there is no plugin.
const (
	// hostOCVersion is the version it says it is, as OpenCode's own binary
	// words it.
	hostOCVersion = "2.6.7"
	// ocState is where it records, under the home.
	ocState = hostState + "/opencode"
	// ocNoModels and ocAccount, files there, have it list no model, and an
	// account connected.
	ocNoModels, ocAccount = "no-models", "account"
	// ocServerCtl is the FIFO its server takes commands on: prompt <session>
	// <folder> and finish <session>.
	ocServerCtl = "server.ctl"
	// hostBeat is how often its server and TUIs report, whatever they do.
	hostBeat = 3 * time.Second
)

// ocAsked is a question attn asked it: its arguments, with whether the
// plugin was hushed and the database one in memory.
type ocAsked struct {
	Args     []string `json:"args"`
	Hushed   bool     `json:"hushed"`
	InMemory bool     `json:"in_memory"`
}

// openCodeOnAHost is the fake opencode run as a host's.
func openCodeOnAHost(args []string) int {
	if slices.Equal(args, []string{"--version"}) {
		fmt.Println("opencode v" + hostOCVersion)
		return 0
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return fakeFailed(err)
	}
	dir := filepath.Join(userHome, ocState)
	there := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	asked := func() error {
		return appendLine(filepath.Join(dir, "asked"), ocAsked{Args: args, Hushed: os.Getenv("ATTN_INTERNAL") == "1", InMemory: os.Getenv("OPENCODE_DB") == ":memory:"})
	}
	switch {
	case slices.Equal(args, []string{"auth", "list", "--standalone", "--format", "json"}):
		if err := asked(); err != nil {
			return fakeFailed(err)
		}
		if there(ocAccount) {
			fmt.Printf(`[{"id":"anthropic","name":"Anthropic","connections":[{"type":"key","name":%q}]}]`+"\n", accountEmail)
		} else {
			fmt.Println("[]")
		}
		return 0
	case slices.Equal(args, []string{"models", "--standalone"}):
		if err := asked(); err != nil {
			return fakeFailed(err)
		}
		if !there(ocNoModels) {
			fmt.Println("opencode/fake-model")
		}
		return 0
	case slices.Equal(args, []string{"auth", "login"}):
		if err := recordService(dir, "login"); err != nil {
			return fakeFailed(err)
		}
		fmt.Print("Which account? Anthropic\r\nPaste your key > ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || strings.TrimSpace(line) != loginCode {
			fmt.Print("\r\nThat key doesn't work\r\n")
			return 1
		}
		if err := os.WriteFile(filepath.Join(dir, ocAccount), nil, 0o600); err != nil {
			return fakeFailed(err)
		}
		return 0
	case slices.Equal(args, []string{"service", "start"}):
		return startHostServer(dir)
	case slices.Equal(args, []string{"serve"}):
		return hostOpenCodeServer(dir, filepath.Join(userHome, ".local/share/opencode/opencode.db"))
	case len(args) == 3 && args[0] == "api" && strings.HasSuffix(args[2], "/interrupt"):
		if err := appendLine(filepath.Join(dir, "api"), args[1:]); err != nil {
			return fakeFailed(err)
		}
		if err := tellServer(dir, "finish "+strings.Split(args[2], "/")[3]); err != nil {
			return fakeFailed(err)
		}
		fmt.Println(`{"interrupted":true}`)
		return 0
	}
	return fakeOpenCodeTUI(dir, args)
}

func fakeFailed(err error) int {
	fmt.Fprintln(os.Stderr, "fake opencode:", err)
	return 1
}

// startHostServer records what of attn's reached the server, and starts one
// where none runs.
func startHostServer(dir string) int {
	if err := recordService(dir, "service"); err != nil {
		return fakeFailed(err)
	}
	ctl := filepath.Join(dir, ocServerCtl)
	if _, err := os.Stat(ctl); err == nil {
		return 0
	}
	server := exec.Command(os.Args[0], "serve")
	server.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := server.Start(); err != nil {
		return fakeFailed(err)
	}
	for range 100 {
		if _, err := os.Stat(ctl); err == nil {
			return 0
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fakeFailed(errors.New("its server didn't start"))
}

// tellServer hands the server command.
func tellServer(dir, command string) error {
	f, err := os.OpenFile(filepath.Join(dir, ocServerCtl), os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintln(f, command)
	return errors.Join(werr, f.Close())
}

// hostOpenCodeServer runs until it is killed: it opens its database, says
// through attn's plugin that it runs, every hostBeat, and has sessions work and finish as its
// FIFO says.
func hostOpenCodeServer(dir, database string) int {
	if err := os.MkdirAll(filepath.Dir(database), 0o700); err != nil {
		return fakeFailed(err)
	}
	db, err := sql.Open("sqlite", database+"?_pragma=journal_mode(wal)")
	if err != nil {
		return fakeFailed(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	schema, err := os.ReadFile(filepath.Join(dir, "schema.sql"))
	if err != nil {
		return fakeFailed(err)
	}
	if _, err := db.Exec(string(schema)); err != nil {
		return fakeFailed(err)
	}
	if err := hostHook("server", ""); err != nil {
		return fakeFailed(err)
	}
	go func() {
		for range time.Tick(hostBeat) {
			_ = hostHook("server", "") // the next beat, where attn is away
		}
	}()
	ctl := filepath.Join(dir, ocServerCtl)
	if err := syscall.Mkfifo(ctl, 0o600); err != nil {
		return fakeFailed(err)
	}
	for {
		f, err := os.Open(ctl)
		if err != nil {
			return fakeFailed(err)
		}
		lines := bufio.NewScanner(f)
		for lines.Scan() {
			if err := serveHostSession(db, lines.Text()); err != nil {
				return fakeFailed(err)
			}
		}
		f.Close()
	}
}

// serveHostSession has a session begin a turn, made in the database as its
// first does, or finish one.
func serveHostSession(db *sql.DB, command string) error {
	words := strings.Fields(command)
	now := time.Now()
	var statement, event string
	switch {
	case len(words) == 3 && words[0] == "prompt":
		var n int
		if err := db.QueryRow("SELECT count(*) FROM session_v2 WHERE id = ?", words[1]).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := db.Exec(insertSession(words[1], "", words[2], "e2e oc task", now)); err != nil {
				return err
			}
		}
		statement, event = fmt.Sprintf("time_suspended = %d, time_idle = NULL", now.UnixMilli()), "session.execution.started"
	case len(words) == 2 && words[0] == "finish":
		statement, event = fmt.Sprintf("time_suspended = NULL, time_idle = %d, idle_outcome = 'succeeded'", now.UnixMilli()), "session.execution.succeeded"
	default:
		return fmt.Errorf("the server can't %q", command)
	}
	if _, err := db.Exec("UPDATE session_v2 SET "+statement+" WHERE id = ?", words[1]); err != nil {
		return err
	}
	return hostHook("event", ocEvent(fmt.Sprintf("evt_%d", now.UnixNano()), event, now, `{"sessionID":"`+words[1]+`"}`))
}

// hostHook runs attn hook opencode kind as the plugin in OpenCode's config
// does, with the attn it names; nothing where there is no plugin.
func hostHook(kind, input string) error {
	attn, err := pluginsAttn()
	if attn == "" || err != nil {
		return err
	}
	hook := exec.Command(attn, "hook", "opencode", kind)
	hook.Stdin = strings.NewReader(input)
	return hook.Run()
}

// pluginsAttn is the attn that attn's plugin in the host's OpenCode runs, ""
// for no plugin.
func pluginsAttn() (string, error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(userHome, ".config/opencode/plugins/attn/server.js"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(b)) {
		if quoted, ok := strings.CutPrefix(line, "const attn = "); ok {
			var attn string
			return attn, json.Unmarshal([]byte(quoted), &attn)
		}
	}
	return "", errors.New("attn's plugin names no attn")
}
