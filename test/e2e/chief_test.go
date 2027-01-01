//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestChief hosts the chief of staff's desk end to end, with the fake
// Claude installed as 2.1.304 the way Claude's native installer does, the
// real tmux and a fake osascript:
//   - attn chief, from an environment marked ATTN_INTERNAL, starts the desk
//     in attn's tmux with exactly the recipe's argv, without ATTN_INTERNAL,
//     with auto memory off and this ATTN_HOME; its files are yours alone
//     and run attn mcp by this attn's absolute path; ctrl+\ detaches;
//   - it is on no column, count or Archived, and the API's chief says
//     where it is;
//   - ~ shows it in the board's place; a prompt there runs its hook, so
//     back on the board the app bar says chief replied;
//   - attn mcp --as chief's requests are logged as the chief's, all reads;
//   - after attn daemon restart the daemon finds the desk running;
//   - after a reboot the next daemon resumes it with exactly the recipe,
//     writing its configuration again.
func TestChief(t *testing.T) {
	boardOnMacOS(t)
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
	fakes := shortDir(t)
	osascript := filepath.Join(fakes, "osascript")
	if err := os.WriteFile(osascript, []byte(fakeOsascript), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/terminal.osascriptPath="+osascript)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	claudeDir, hostedDir, configDir := t.TempDir(), t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		for _, name := range []string{"TMUX=", "TMUX_PANE=", "PATH=", "TMPDIR=", "ATTN_INTERNAL="} {
			if strings.HasPrefix(kv, name) {
				return true
			}
		}
		return false
	}),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		// The desk's hooks find this attn first, as a session's find yours.
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		"TMPDIR="+fakes,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)

	// attn chief starts the desk with its recipe and opens it here.
	desk := runIn(t, exec.Command(bin, "chief"), append(slices.Clone(env), "ATTN_INTERNAL=1"))
	desk.waitFor(t, "the desk in attn chief's terminal", func(s string) bool { return strings.Contains(s, hostedMark) })
	deskHome, config := h.Chief(), filepath.Join(h.ChiefConfig(), "claude")
	recipe := []string{
		"--restricted",
		"--tools", "Read,Edit,Write,Glob,Grep,NotebookEdit,Skill,AskUserQuestion,WebSearch",
		"--strict-mcp-config", "--mcp-config", filepath.Join(config, "mcp.json"),
		"--settings", filepath.Join(config, "settings.json"),
		"--system-prompt-file", filepath.Join(config, "system-prompt.md"),
		"--system-prompt-snapshot", "off",
		"--name", "chief",
	}
	if starts := startsOf(t, deskHome); len(starts) != 1 || !slices.Equal(starts[0], recipe) {
		t.Errorf("the desk was started %q, want the recipe %q", starts, recipe)
	}
	if envs := envsOf(t, deskHome); len(envs) != 1 || !sameSet(envs[0], []string{"ATTN_HOME=" + h.Path, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}) {
		t.Errorf("the desk's environment noted %q, want this home and auto memory off, no ATTN_INTERNAL", envs)
	}
	checkDeskFiles(t, h, bin)
	desk.send(t, "\x1c")
	if err := desk.exited(t); err != nil {
		t.Errorf("attn chief, detached: %v", err)
	}

	// It runs on, on no column, count or Archived.
	c := client.New(h.Socket())
	ch, err := c.Chief(t.Context())
	if err != nil || !ch.Running || ch.Desk == nil || ch.Home != deskHome {
		t.Fatalf("the chief: %+v, %v", ch, err)
	}
	id := ch.Desk.ID
	checkOffTheBoard(t, bin, env, id)

	// ~ shows it in the board's place; a prompt there runs its hook; back on
	// the board, the app bar says it replied.
	terminalApp := copyAs(t, self, fakes, fakeTerminalName)
	b := runIn(t, exec.Command(terminalApp, bin), env)
	shows := func(text string) func(string) bool { return func(s string) bool { return strings.Contains(s, text) } }
	b.waitFor(t, "the board", shows("N  new agent"))
	if s := ansi.Strip(b.emu.Render()); !strings.Contains(s, "~  chief ") || strings.Contains(s, "chief replied") {
		t.Error("the board says the desk replied, though you just looked")
	}
	b.send(t, "~")
	b.waitFor(t, "the desk in the board's place", func(s string) bool {
		return strings.Contains(s, hostedMark) && strings.Contains(s, tmux.DetachKey+" back to the board")
	})
	b.send(t, "hello chief\r")
	waitUntil(t, "the prompt typed in the desk", func() bool { return slices.Contains(promptsOf(t, deskHome), "hello chief") })
	b.send(t, "\x1c")
	b.waitFor(t, "the app bar saying the desk replied, at its top right", func(s string) bool {
		top, _, _ := strings.Cut(s, "\n")
		return strings.HasPrefix(top, " ┌┐┼┼┌┐") && strings.HasSuffix(strings.TrimRight(top, " "), "  chief replied")
	})
	b.send(t, "\x03")
	if err := b.exited(t); err != nil {
		t.Errorf("the board ended: %v", err)
	}

	// attn mcp --as chief: the chief's requests, its tools' list and a call,
	// beneath which all reads.
	cmd := exec.CommandContext(t.Context(), bin, "mcp", "--as", "chief")
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v\n%s", err, stderr.String())
	}
	if res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "board", Arguments: map[string]any{}}); err != nil || res.IsError {
		t.Fatalf("board: %+v, %v", res, err)
	}
	if err := cs.Close(); err != nil {
		t.Fatal(err)
	}
	checkChiefsReads(t, h)

	// After a restart, the daemon finds the desk running, on no column.
	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	waitUntil(t, "the restarted daemon finding the desk", func() bool {
		ch, err := c.Chief(t.Context())
		return err == nil && ch.Running && ch.Desk != nil && ch.Desk.ID == id
	})
	checkOffTheBoard(t, bin, env, id)
	if starts := startsOf(t, deskHome); len(starts) != 1 {
		t.Errorf("the restart started the desk again: %q", starts)
	}

	// A reboot: the daemon stops and attn's tmux dies with the desk; the next
	// daemon resumes its conversation with the recipe and writes its
	// configuration again.
	conversation := ch.Desk.SessionID
	writeTranscript(t, configDir, session{cwd: deskHome, sessionID: conversation}, "chief")
	if out, code := attn(t, bin, env, "daemon", "stop"); code != 0 {
		t.Fatalf("attn daemon stop: exit %d\n%s", code, out)
	}
	killTmux(t, h, srv, installed)
	if err := os.Remove(filepath.Join(config, "mcp.json")); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "agents", "--json"); code != 0 {
		t.Fatalf("attn agents, which starts the next daemon: exit %d\n%s", code, out)
	}
	waitUntil(t, "the desk resumed after the reboot", func() bool {
		ch, err := c.Chief(t.Context())
		return err == nil && ch.Running && ch.Desk != nil && ch.Desk.ID == id && len(startsOf(t, deskHome)) == 2
	})
	if starts := startsOf(t, deskHome); !slices.Equal(starts[1], append([]string{"--resume", conversation}, recipe...)) {
		t.Errorf("after the reboot the desk was started %q, want its conversation resumed with the recipe", starts[1])
	}
	if envs := envsOf(t, deskHome); len(envs) != 2 || !sameSet(envs[1], []string{"ATTN_HOME=" + h.Path, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}) {
		t.Errorf("the resumed desk's environment noted %q", envs)
	}
	checkDeskFiles(t, h, bin)
	checkOffTheBoard(t, bin, env, id)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// TestChiefEndsResumed ends the desk on purpose (/exit), then ends the
// desk attn chief resumed, with a hosted agent running beside it as the
// board polls. Each desk's Claude takes 4s to exit after its SessionEnd
// hook, already off Claude's list with its pane open (as Claude flushes),
// so the poll sees its run end before its pane closes. Each end leaves the
// desk not running, as GET /v1/chief says once the pane closes: the
// board's ~ (POST /v1/chief) resumes it, and attn chief --new begins
// another.
func TestChiefEndsResumed(t *testing.T) {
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
	claudeDir, hostedDir, configDir, work := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		for _, name := range []string{"TMUX=", "TMUX_PANE=", "PATH=", "ATTN_INTERNAL="} {
			if strings.HasPrefix(kv, name) {
				return true
			}
		}
		return false
	}),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+filepath.Join(claudeDir, "claude"),
		"PATH="+filepath.Dir(bin)+":/usr/bin:/bin",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		// /exit runs the desk's SessionEnd hook, which says it ended on purpose.
		sessionEndEnv+"=1",
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	// A hosted agent runs throughout, so attn's tmux server never idles, as
	// yours doesn't.
	out, code := attn(t, bin, env, "new", work)
	startedAgent(t, out, code)
	c := client.New(h.Socket())
	deskHome := h.Chief()
	chiefNow := func(what string, cond func(model.Chief) bool) model.Chief {
		t.Helper()
		var ch model.Chief
		waitUntil(t, what, func() bool {
			ch, err = c.Chief(t.Context())
			return err == nil && cond(ch)
		})
		return ch
	}
	// exit types /exit in the desk while attn attach chief shows it.
	exit := func(what string) model.Chief {
		t.Helper()
		desk := attachIn(t, bin, env, "chief")
		desk.waitFor(t, "the desk "+what, func(s string) bool { return strings.Contains(s, hostedMark) })
		desk.send(t, "/exit\r")
		chiefNow("the desk "+what+" seen ended, its pane open", func(ch model.Chief) bool {
			agentsOf(t, bin, env)
			return ch.Desk != nil && ch.Desk.Activity == model.ActivityEnded
		})
		if err := desk.exited(t); err != nil {
			t.Errorf("attn attach chief, the desk %s exiting: %v", what, err)
		}
		return chiefNow("the desk "+what+" not running", func(ch model.Chief) bool { return !ch.Running })
	}

	// A desk begins, as the board's ~ begins one; a prompt begins its
	// conversation; /exit ends it.
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	ch := chiefNow("the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil })
	id, conversation := ch.Desk.ID, ch.Desk.SessionID
	desk := attachIn(t, bin, env, "chief")
	desk.waitFor(t, "the desk", func(s string) bool { return strings.Contains(s, hostedMark) })
	desk.send(t, "hello chief\r")
	waitUntil(t, "the prompt typed in the desk", func() bool { return slices.Contains(promptsOf(t, deskHome), "hello chief") })
	desk.send(t, "\x1c")
	if err := desk.exited(t); err != nil {
		t.Errorf("attn attach chief, detached: %v", err)
	}
	writeTranscript(t, configDir, session{cwd: deskHome, sessionID: conversation}, "chief")
	if err := os.WriteFile(filepath.Join(deskHome, exitingName), []byte("4s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ch := exit("begun"); ch.Desk == nil || ch.Desk.ID != id || ch.Desk.Intent != model.IntentDone {
		t.Errorf("the desk ended on purpose: %+v", ch.Desk)
	}

	// The board's ~ resumes its conversation as the same agent; /exit ends
	// that too.
	ch, err = c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey())
	if err != nil || !ch.Running || ch.Desk == nil || ch.Desk.ID != id || ch.Desk.Activity == model.ActivityEnded {
		t.Fatalf("the desk resumed: %+v, %v", ch.Desk, err)
	}
	if starts := startsOf(t, deskHome); len(starts) != 2 || !slices.Equal(starts[1][:2], []string{"--resume", conversation}) {
		t.Fatalf("the desk was started %d times, the last with %q; want its conversation resumed", len(starts), starts[len(starts)-1])
	}
	if ch := exit("resumed"); ch.Desk == nil || ch.Desk.ID != id || ch.Desk.Intent != model.IntentDone {
		t.Errorf("the resumed desk ended on purpose: %+v", ch.Desk)
	}

	// attn chief --new begins another desk.
	fresh := runIn(t, exec.Command(bin, "chief", "--new"), env)
	fresh.waitFor(t, "the new desk in attn chief --new's terminal", func(s string) bool { return strings.Contains(s, hostedMark) })
	fresh.send(t, "\x1c")
	if err := fresh.exited(t); err != nil {
		t.Errorf("attn chief --new, detached: %v", err)
	}
	chiefNow("the new desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.ID != id })
	if starts := startsOf(t, deskHome); len(starts) != 3 || slices.Contains(starts[2], "--resume") {
		t.Errorf("the desk was started %d times, the last with %q; want a new conversation", len(starts), starts[len(starts)-1])
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
}

// envsOf is the environment each fake session in dir recorded, in order.
func envsOf(t *testing.T, dir string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, envsName))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(b), "\n"), "\n") {
		var env []string
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			t.Fatal(err)
		}
		// PATH is the test's own; the desk's variables are what's checked.
		out = append(out, slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }))
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// checkDeskFiles checks the desk's home and its configuration: yours
// alone, attn's prompt and yours, attn mcp by bin's absolute path with h's
// home, and attn's hooks.
func checkDeskFiles(t *testing.T, h home.Home, bin string) {
	t.Helper()
	config := filepath.Join(h.ChiefConfig(), "claude")
	for path, want := range map[string]os.FileMode{
		h.Chief(): 0o700, filepath.Join(h.Chief(), ".claude", "skills"): 0o700, filepath.Join(h.Chief(), ".claude", "workflows"): 0o700,
		filepath.Join(h.Chief(), "prompt.md"): 0o600, filepath.Join(h.Chief(), "prompt.local.md"): 0o600,
		h.ChiefConfig(): 0o700, config: 0o700,
		filepath.Join(config, "system-prompt.md"): 0o600, filepath.Join(config, "mcp.json"): 0o600, filepath.Join(config, "settings.json"): 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %v", path, info, err, want)
		}
	}
	var mcpConfig struct {
		MCPServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
		} `json:"mcpServers"`
	}
	b, err := os.ReadFile(filepath.Join(config, "mcp.json"))
	if err != nil || json.Unmarshal(b, &mcpConfig) != nil {
		t.Fatalf("mcp.json: %v\n%s", err, b)
	}
	attnMCP, ok := mcpConfig.MCPServers["attn"]
	if len(mcpConfig.MCPServers) != 1 || !ok || attnMCP.Command != bin || !slices.Equal(attnMCP.Args, []string{"mcp", "--as", "chief"}) ||
		attnMCP.Env["ATTN_HOME"] != h.Path {
		t.Errorf("mcp.json: %s", b)
	}
	if settings, err := os.ReadFile(filepath.Join(config, "settings.json")); err != nil || !strings.Contains(string(settings), `"instructionFiles": "managed-only"`) ||
		!strings.Contains(string(settings), "attn hook UserPromptSubmit") {
		t.Errorf("settings.json: %v\n%s", err, settings)
	}
}

// checkOffTheBoard checks the desk, agent id, is on no column or count
// and not in Archived.
func checkOffTheBoard(t *testing.T, bin string, env []string, id string) {
	t.Helper()
	b := boardOf(t, bin, env)
	for _, col := range b.Columns {
		for _, a := range col.Rows {
			if a.ID == id {
				t.Errorf("the desk is in column %s", col.ID)
			}
		}
	}
	if b.Counts.Total != 0 {
		t.Errorf("the board counts %d agents, want none: the desk is on no count", b.Counts.Total)
	}
	if slices.Contains(archivedOf(t, bin, env), id) {
		t.Error("the desk is in Archived")
	}
}

// checkChiefsReads checks the daemon logged the chief's attn mcp asking for
// its tools and calling them, and beneath them reads alone, each naming the
// chief beside attn-mcp.
func checkChiefsReads(t *testing.T, h home.Home) {
	t.Helper()
	b, err := os.ReadFile(h.DaemonLog())
	if err != nil {
		t.Fatal(err)
	}
	chiefs := 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var rec struct {
			Msg, Method, Route, Client, Actor string
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "request" || rec.Actor == "" {
			continue
		}
		chiefs++
		if rec.Actor != "chief" || rec.Client != "attn-mcp" || rec.Method != http.MethodGet && rec.Route != "/v1/mcp/tools/{name}" {
			t.Errorf("a request acting for someone: %s", line)
		}
	}
	if chiefs == 0 {
		t.Error("the log names no request of the chief's")
	}
}
