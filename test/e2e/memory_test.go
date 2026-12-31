//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// plantedNote is a note's word that a forget must take from every byte.
const plantedNote = "zebracornword"

// memoryEnv is the environment memory's e2e tests run attn in: the fake
// Claude installed as 2.1.304 in attn's tmux, its runs noted, and config.yaml
// with the settings that had the chief run models.
func memoryEnv(t *testing.T, self string, h home.Home) (env []string, bin, configDir string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), "bin", "attn")
	build(t, bin, "")
	if err := os.WriteFile(h.Config(), []byte(fullView+unusedChief), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDir, hostedDir := t.TempDir(), t.TempDir()
	configDir = t.TempDir()
	installVersion(t, self, claudeDir, "2.1.304")
	env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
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
		"ATTN_LOG_LEVEL=debug",
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+hostedDir,
		runsEnv+"="+filepath.Join(t.TempDir(), "runs"),
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	return env, bin, configDir
}

// TestMemory runs the chief's memory end to end: notes of yours in the
// desk's prompt as it begins; through attn mcp --as chief a note kept,
// recalled, and a note forgotten, gone from attn.db's and its WAL's bytes and
// from the desk's prompt file; no model run for any of it; the log names no
// note's words.
func TestMemory(t *testing.T) {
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
	env, bin, _ := memoryEnv(t, self, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	for _, text := range []string{"the codename is " + plantedNote, "ship on tuesday"} {
		if _, err := c.AddNote(t.Context(), model.NoteRequest{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID })
	prompt := filepath.Join(h.ChiefConfig(), "claude", "system-prompt.md")
	if b, err := os.ReadFile(prompt); err != nil || !bytes.Contains(b, []byte(plantedNote)) || !bytes.Contains(b, []byte("# Your memory")) {
		t.Fatalf("the desk's prompt as it began: %v\n%s", err, b)
	}

	cmd := exec.CommandContext(t.Context(), bin, "mcp", "--as", "chief")
	cmd.Env = env
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "v0"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	tool := func(name string, args map[string]any) string {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError || len(res.Content) != 1 {
			t.Fatalf("%s: %+v, %v", name, res, err)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	if got := tool("memory_note", map[string]any{"text": "remember the canary lives in us-east"}); got != "Kept, as you #2.\n" {
		t.Errorf("memory_note: %q", got)
	}
	if got := tool("memory_recall", map[string]any{"words": "zebra"}); !strings.Contains(got, "you #0") {
		t.Errorf("memory_recall: %q", got)
	}
	if got := tool("memory_forget", map[string]any{"scope": "you", "pos": 0}); !strings.HasPrefix(got, "Forgotten.") {
		t.Errorf("memory_forget: %q", got)
	}
	if got := tool("memory_recall", map[string]any{"words": "zebra"}); strings.Contains(got, plantedNote) {
		t.Errorf("recalled after the forget: %q", got)
	}
	waitUntil(t, "the desk's prompt without the forgotten note", func() bool {
		b, err := os.ReadFile(prompt)
		return err == nil && !bytes.Contains(b, []byte(plantedNote)) && bytes.Contains(b, []byte("ship on tuesday"))
	})
	for _, f := range []string{h.DB(), h.DB() + "-wal"} {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte(plantedNote)) {
			t.Errorf("%s holds the forgotten word", filepath.Base(f))
		}
	}

	noModelRun(t, env)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{plantedNote, "ship on tuesday", "the canary lives"})
}

// TestNewDesk begins a new desk while one runs: its prompt has memory's newest
// notes, what the last one was told not among them; the old desk ends, listed as
// an earlier desk, and resumes from the chief's list, reading the notes it began
// with. No model runs for any of it.
func TestNewDesk(t *testing.T) {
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
	env, bin, configDir := memoryEnv(t, self, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	stopDaemonAtEnd(t, h)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	first := awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID })
	writeTranscript(t, configDir, session{cwd: h.Chief(), sessionID: first.Desk.SessionID}, "chief")
	for i := range 100 {
		if _, err := c.AddNote(t.Context(), model.NoteRequest{Text: fmt.Sprintf("filler note %d.", i)}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env, New: true}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("a new desk: %v", err)
	}
	second := awaitChief(t, c, "the new desk, and the old one ended", func(ch model.Chief) bool {
		i := slices.IndexFunc(ch.Desks, func(d model.ChiefDeskPast) bool { return d.Agent == first.Desk.ID })
		return ch.Running && ch.Desk != nil && ch.Desk.ID != first.Desk.ID && ch.Desk.RunID == ch.Run.ID &&
			i >= 0 && !ch.Desks[i].EndedAt.IsZero() && ch.Desks[i].Resumable
	})
	prompt := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(h.ChiefConfig(), "claude", "system-prompt.md"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if p := prompt(); !strings.Contains(p, "filler note 99.") || strings.Contains(p, "filler note 0.") {
		t.Errorf("the new desk's prompt, of 100 notes, hasn't the newest or has the oldest:\n%s", p)
	}
	waitUntil(t, "the old desk's Claude ended", func() bool {
		a, err := c.Agent(t.Context(), first.Desk.ID)
		return err == nil && a.Agent.Activity == model.ActivityEnded
	})

	// Its Claude ending as done ends it takes a moment, which a resume waits
	// out by being asked again.
	waitUntil(t, "the earlier desk resumable", func() bool {
		_, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env, Desk: first.Desk.ID}, client.NewIdempotencyKey())
		return err == nil
	})
	awaitChief(t, c, "the earlier desk resumed", func(ch model.Chief) bool {
		return ch.Running && ch.Desk != nil && ch.Desk.ID == first.Desk.ID && ch.Desk.RunID == ch.Run.ID
	})
	if p := prompt(); strings.Contains(p, "filler note") {
		t.Errorf("the earlier desk's prompt has notes from after it began:\n%s", p)
	}
	noModelRun(t, env)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"filler note", first.Desk.SessionID, second.Desk.SessionID, h.Chief()})
}
