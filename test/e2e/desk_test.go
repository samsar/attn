//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/vt"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/executable"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// TestDeskKeepsItselfCurrent has the chief's desk keep itself current end
// to end, with the fake Claude installed as 2.1.304 alone in attn's tmux,
// and attn built as make build does (TestUpgrade's builds):
//   - a desk an attn before the relay started (its started.json naming no
//     relay), attn rebuilt and the daemon replaced by the next command: the
//     desk reloads at its prompt in the same run and tmux session,
//     resuming with exactly the recipe (--system-prompt-snapshot off
//     included), its recorded start the new build's file, the pane and the
//     chief's view saying why; attn's tmux server never ends under it;
//   - an old-build attn mcp still talking, a relay: attn status names none;
//   - attn rebuilt with another tool: the desk, on a relay, reloads
//     nothing, the chief's view saying its tools are current;
//   - a newer Claude installed while a terminal shows the desk: the reload
//     waits, the status line saying so, and happens once the terminal
//     leaves;
//   - prompt.local.md changed: a reload with the new prompt;
//   - attn chief --new while the desk works: a new desk once its turn
//     ends, the old one hung up;
//   - the log names no prompt, conversation or title.
//
// Each reload after the first is requested (attn chief, which a reload
// treats as you asking), so the test waits out no 5 minutes between them.
func TestDeskKeepsItselfCurrent(t *testing.T) {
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
	launchctl, _ := fakeLaunchctl(t)
	bin := filepath.Join(t.TempDir(), "bin", "attn")
	buildVersion(t, bin, "e2e-old", launchctl)
	oldFile, err := executable.At(bin)
	if err != nil {
		t.Fatal(err)
	}
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	claudeDir, hostedDir, configDir := t.TempDir(), t.TempDir(), t.TempDir()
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
		sessionEndEnv+"=1",
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	deskHome, config := h.Chief(), filepath.Join(h.ChiefConfig(), "claude")
	recipe := []string{
		"--restricted",
		"--tools", "Read,Edit,Write,Glob,Grep,NotebookEdit,Skill,AskUserQuestion",
		"--strict-mcp-config", "--mcp-config", filepath.Join(config, "mcp.json"),
		"--settings", filepath.Join(config, "settings.json"),
		"--system-prompt-file", filepath.Join(config, "system-prompt.md"),
		"--system-prompt-snapshot", "off",
		"--name", "chief",
	}

	// The desk begins, and its conversation with a prompt.
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	ch := awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID })
	run, conversation := ch.Run.ID, ch.Desk.SessionID
	desk := attachIn(t, bin, env, "chief")
	desk.waitFor(t, "the desk", func(s string) bool { return strings.Contains(s, hostedMark) })
	desk.send(t, "hello chief\r")
	waitUntil(t, "the prompt typed in the desk", func() bool { return slices.Contains(promptsOf(t, deskHome), "hello chief") })
	desk.send(t, "\x1c")
	if err := desk.exited(t); err != nil {
		t.Errorf("attn attach chief, detached: %v", err)
	}
	writeTranscript(t, configDir, session{cwd: deskHome, sessionID: conversation}, "chief")
	pane := pipePane(t, srv, installed, run)
	server := serverPID(t, srv)

	// An attn mcp of this build, as one of your sessions runs it.
	old := oldMCP(t, bin, env)

	// attn is rebuilt; the next command replaces the daemon, which reloads the
	// desk an attn before the relay started.
	startedBeforeRelay(t, config)
	buildVersion(t, bin, "e2e-new", launchctl)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 || !strings.Contains(out, "replaced the daemon") {
		t.Fatalf("after the build: exit %d\n%s", code, out)
	}
	c = client.New(h.Socket())
	watching(t, c)
	ch = awaitChief(t, c, "the desk reloaded onto the new build", func(ch model.Chief) bool {
		return ch.Lifecycle != nil && ch.Lifecycle.Reload.Last != nil && ch.Lifecycle.BuildCurrent && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID
	})
	if starts := startsOf(t, deskHome); len(starts) != 2 || !slices.Equal(starts[1], append([]string{"--resume", conversation}, recipe...)) {
		t.Errorf("the desk was started %q, want its conversation resumed with the recipe exactly", starts)
	}
	if l := ch.Lifecycle; ch.Run.ID != run || l.Build != "e2e-new" || l.Reload.Last.State != model.OperationStarted ||
		!slices.Equal(l.Reload.Last.Causes, []model.ReloadCause{model.ReloadBuild}) {
		t.Errorf("after the reload: run %s (was %s), lifecycle %+v", ch.Run.ID, run, l)
	}
	checkStartedBy(t, config, bin)
	checkMCPsRan(t, deskHome, oldFile, bin)
	if pid := serverPID(t, srv); pid != server {
		t.Errorf("attn's tmux server is pid %d after the reload, was %d: it ended under the desk", pid, server)
	}
	waitUntil(t, "the pane's line", func() bool {
		b, err := os.ReadFile(pane)
		return err == nil && strings.Contains(string(b), "attn restarted the desk onto build e2e-new (attn's build changed); your conversation continues")
	})

	// The old build's attn mcp is still talking, a relay of the new daemon's
	// tools: attn status names none.
	old.board(t)
	if out, code := attn(t, bin, env, "status"); code != 0 || strings.Contains(out, "attn mcp") {
		t.Errorf("attn status, a relay of the old build talking: exit %d\n%s", code, out)
	}
	old.close(t)

	// attn is rebuilt with another tool: the desk, its attn mcp a relay, takes
	// it with no reload.
	last := ch.Lifecycle.Reload.Last
	buildProbed(t, bin, "e2e-probe", launchctl, probe)
	replaceDaemon(t, bin, env)
	c = client.New(h.Socket())
	watching(t, c)
	ch = awaitChief(t, c, "the desk's tools current on the probe's build", func(ch model.Chief) bool {
		return ch.Lifecycle != nil && ch.Lifecycle.ToolsCurrent && !ch.Lifecycle.BuildCurrent
	})
	holds(t, "the desk as it was, over three polls and its looks", 6*time.Second, func() bool {
		ch, err := c.Chief(t.Context())
		l := ch.Lifecycle
		return err == nil && ch.Run != nil && ch.Run.ID == run && l != nil && l.Reload.Waiting == nil && l.Reload.Last != nil &&
			l.Reload.Last.At.Equal(last.At) && l.Build == "e2e-new" && len(startsOf(t, deskHome)) == 2
	})

	// A newer Claude lands while a terminal shows the desk: the reload waits,
	// saying so on the terminal's status line, then goes once it leaves.
	shown := runOn(t, exec.Command(bin, "attach", "chief"), env, vt.NewSafeEmulator(160, 30))
	shown.waitFor(t, "the desk", func(s string) bool { return strings.Contains(s, hostedMark) })
	installVersion(t, self, claudeDir, "2.1.305")
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("ask for the desk: %v", err)
	}
	awaitChief(t, c, "the reload waiting for the terminal", func(ch model.Chief) bool {
		return ch.Lifecycle != nil && ch.Lifecycle.Reload.Waiting != nil && strings.HasPrefix(ch.Lifecycle.Reload.Waiting.Waits, "you to leave it")
	})
	shown.waitFor(t, "the status line saying the reload waits", func(s string) bool {
		return strings.Contains(s, "attn restarts the desk onto Claude 2.1.305 once you leave it, or after 2 minutes without a key")
	})
	if n := len(startsOf(t, deskHome)); n != 2 {
		t.Errorf("the desk was started %d times while a terminal showed it, want 2", n)
	}
	shown.send(t, "\x1c")
	if err := shown.exited(t); err != nil {
		t.Errorf("attn attach chief, detached: %v", err)
	}
	ch = awaitChief(t, c, "the desk reloaded onto the newer Claude", func(ch model.Chief) bool {
		return ch.Desk != nil && ch.Desk.Version == "2.1.305" && ch.Lifecycle != nil && ch.Lifecycle.Reload.Waiting == nil
	})
	if l := ch.Lifecycle; !slices.Equal(l.Reload.Last.Causes, []model.ReloadCause{model.ReloadClaude}) || ch.Run.ID != run {
		t.Errorf("after the reload onto Claude: run %s, lifecycle %+v", ch.Run.ID, l)
	}

	// prompt.local.md changed: a reload with the new prompt.
	if err := os.WriteFile(filepath.Join(deskHome, "prompt.local.md"), []byte("Call me by the e2e name.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("ask for the desk: %v", err)
	}
	ch = awaitChief(t, c, "the desk reloaded for its prompt", func(ch model.Chief) bool {
		return ch.Lifecycle != nil && ch.Lifecycle.Reload.Last != nil && slices.Equal(ch.Lifecycle.Reload.Last.Causes, []model.ReloadCause{model.ReloadPrompt}) &&
			ch.Lifecycle.Reload.Last.State == model.OperationStarted
	})
	if starts := startsOf(t, deskHome); len(starts) != 4 || !slices.Equal(starts[3][:2], []string{"--resume", conversation}) {
		t.Errorf("the desk was started %d times, the last %q", len(starts), starts[len(starts)-1])
	}
	if b, err := os.ReadFile(filepath.Join(config, "system-prompt.md")); err != nil || !strings.Contains(string(b), "Call me by the e2e name.") {
		t.Errorf("the system prompt after the reload: %v, holds yours %v", err, strings.Contains(string(b), "Call me by the e2e name."))
	}

	// attn chief --new while the desk works: a new desk once its turn ends.
	if err := os.WriteFile(filepath.Join(deskHome, busyName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitChief(t, c, "the desk working", func(ch model.Chief) bool { return ch.Desk != nil && ch.Desk.Activity == model.ActivityRunning })
	waits, err := c.StartChief(t.Context(), model.ChiefRequest{New: true, Env: env}, client.NewIdempotencyKey())
	if err != nil || !waits.NewDeskWaits() || waits.Run == nil || waits.Run.ID != run {
		t.Fatalf("a new desk while it works: %+v, %v", waits.Lifecycle, err)
	}
	if err := os.Remove(filepath.Join(deskHome, busyName)); err != nil {
		t.Fatal(err)
	}
	ch = awaitChief(t, c, "the new desk", func(ch model.Chief) bool {
		return ch.Running && ch.Run.ID != run && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID
	})
	if starts := startsOf(t, deskHome); len(starts) != 5 || slices.Contains(starts[4], "--resume") {
		t.Errorf("the desk was started %d times, the last %q; want a new conversation", len(starts), starts[len(starts)-1])
	}
	if ch.Desk.SessionID == conversation {
		t.Error("the new desk resumed the conversation before")
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"hello chief", "Call me by the e2e name.", conversation})
}

// holds fails the test if cond is false at any look within d.
func holds(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		if !cond() {
			t.Fatalf("%s: no longer so", what)
		}
	}
}

// startedBeforeRelay rewrites the desk's started.json in config as an attn
// before the relay wrote it, naming neither relay nor ask.
func startedBeforeRelay(t *testing.T, config string) {
	t.Helper()
	path := filepath.Join(config, "started.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var start map[string]any
	if err := json.Unmarshal(b, &start); err != nil {
		t.Fatal(err)
	}
	delete(start, "relay")
	delete(start, "ask")
	if b, err = json.Marshal(start); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// watching holds a watch stream on c's daemon open until the test ends, as
// a board does, so its node polls every 2 s.
func watching(t *testing.T, c *client.Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := c.Watch(ctx, 0)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := stream.Next(); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		stream.Close()
		<-done
	})
}

// awaitChief waits up to 60 s for GET /v1/chief to satisfy cond: a reload
// waits for its safe point and the old Claude's exit, then for the new one
// to be listed.
func awaitChief(t *testing.T, c *client.Client, what string, cond func(model.Chief) bool) model.Chief {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		ch, err := c.Chief(t.Context())
		if err == nil && cond(ch) {
			return ch
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited 60s for %s: %+v, %v", what, ch.Lifecycle, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// pipePane has attn's tmux copy run's pane output to a test file, across
// process restarts, and returns the file.
func pipePane(t *testing.T, srv *tmux.Server, installed tmux.Binary, run string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "pane")
	cmd := exec.CommandContext(t.Context(), installed.Path, "-S", srv.Socket(), "pipe-pane", "-o", "-t", "="+run+":", "cat >> "+file)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pipe the desk's pane: %v\n%s", err, out)
	}
	return file
}

func serverPID(t *testing.T, srv *tmux.Server) int {
	t.Helper()
	l, err := srv.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return l.PID
}

// checkStartedBy checks the desk configuration's started.json names bin's
// current file as the build that started the desk.
func checkStartedBy(t *testing.T, config, bin string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(config, "started.json"))
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		Build model.Build `json:"build"`
	}
	if err := json.Unmarshal(b, &started); err != nil {
		t.Fatal(err)
	}
	now, err := executable.At(bin)
	if err != nil {
		t.Fatal(err)
	}
	if started.Build.Version != "e2e-new" || !started.Build.Executable.SameFile(now) {
		t.Errorf("started.json names %+v, want the new build's file %+v", started.Build, now)
	}
}

// checkMCPsRan checks the desk's first Claude would have run attn mcp from
// old, the first build's file, and the reloaded one from bin's current
// file.
func checkMCPsRan(t *testing.T, deskHome string, old model.Executable, bin string) {
	t.Helper()
	now, err := executable.At(bin)
	if err != nil {
		t.Fatal(err)
	}
	mcps := mcpsOf(t, deskHome)
	if len(mcps) != 2 || !mcps[0].SameFile(old) || !mcps[1].SameFile(now) || now.SameFile(old) {
		t.Errorf("the desk's attn mcp ran from %+v, want the old build's file %+v, then the new one's %+v", mcps, old, now)
	}
}

type mcpClient struct{ cs *mcp.ClientSession }

// oldMCP starts bin's attn mcp, as one of your sessions runs it; it keeps
// running its original file after a build replaces bin.
func oldMCP(t *testing.T, bin string, env []string) *mcpClient {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, "mcp")
	cmd.Env = env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	m := &mcpClient{cs: cs}
	m.board(t)
	return m
}

func (m *mcpClient) board(t *testing.T) {
	t.Helper()
	if res, err := m.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "board", Arguments: map[string]any{}}); err != nil || res.IsError {
		t.Fatalf("board: %+v, %v", res, err)
	}
}

func (m *mcpClient) close(t *testing.T) {
	t.Helper()
	if err := m.cs.Close(); err != nil {
		t.Error(err)
	}
}
