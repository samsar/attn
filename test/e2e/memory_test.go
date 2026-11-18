//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// What memory's e2e tests plant: a note's word that a forget must take from
// every byte, and the line the fake's handoff answers.
const (
	plantedNote  = "zebracornword"
	handoffLine  = "open: the e2e sync PR waits on review"
	compactedAs  = "merged by the e2e fake"
	memoryConfig = "chief:\n  errands: [memory]\n"
)

// summaryID is a summary's id in a compaction's packet.
var summaryID = regexp.MustCompile(`(?m)^(n[0-9]+) \(`)

// memoryAnswer is the fake Claude's answer to one of memory's errands, by
// its packet: a line for each summary a compaction lists, or a handoff's
// one note; false for any other packet.
func memoryAnswer(packet string) (string, bool) {
	switch {
	case strings.Contains(packet, "Write each summary below"):
		ids := summaryID.FindAllStringSubmatch(packet, -1)
		lines := make([]string, 0, len(ids))
		for _, m := range ids {
			lines = append(lines, fmt.Sprintf(`{"id":%q,"text":%q}`, m[1], compactedAs))
		}
		return `{"lines":[` + strings.Join(lines, ",") + `]}`, true
	case strings.Contains(packet, "# The conversation since the last handoff"):
		return `{"notes":[{"scope":"you","text":"` + handoffLine + `"}]}`, true
	}
	return "", false
}

// memoryEnv is the environment memory's e2e tests run attn in: memory's
// errands on, the fake Claude installed as 2.1.304 in attn's tmux.
func memoryEnv(t *testing.T, self string, h home.Home) (env []string, bin, configDir string) {
	t.Helper()
	bin = filepath.Join(t.TempDir(), "bin", "attn")
	build(t, bin, "-X github.com/samsar/attn/internal/chief.errandTimeoutAt="+errandTimeout.String())
	if err := os.WriteFile(h.Config(), []byte(fullView+memoryConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeDir, hostedDir, notes := t.TempDir(), t.TempDir(), t.TempDir()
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
		errandsEnv+"="+notes,
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	return env, bin, configDir
}

// TestMemory runs the chief's memory end to end: notes of yours in the
// desk's prompt as it begins; through attn mcp --as chief a note kept,
// recalled, a summary zoomed, and a note forgotten, gone from attn.db's and
// its WAL's bytes and from the desk's prompt file; past 32 summaries due,
// a compaction the fake answers at once; the log names no note's words.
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
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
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
	if got := tool("memory_zoom", map[string]any{"scope": "you", "level": 1, "idx": 0}); !strings.Contains(got, "you #1") {
		t.Errorf("memory_zoom: %q", got)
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

	// Past 32 summaries due, the compactor merges them at once.
	for i := range 40 {
		if _, err := c.AddNote(t.Context(), model.NoteRequest{Text: fmt.Sprintf("a filler note %d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "a compaction", func() bool {
		e, err := c.ChiefErrands(t.Context(), "", 0)
		return err == nil && slices.ContainsFunc(e.Errands, func(x model.Errand) bool { return x.Kind == model.ErrandCompact && x.State == model.ErrandDone })
	})
	m, err := c.Memory(t.Context())
	if err != nil || m.MergedAt.IsZero() {
		t.Errorf("memory after the compaction: %+v, %v", m, err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{plantedNote, "ship on tuesday", "the canary lives", compactedAs})
}

// TestShiftChange begins a new desk on memory end to end: a new desk asked
// for while one runs hands the last one's conversation into memory first
// (the fake answering a note), its prompt holding that line; the old desk
// ends, listed as an earlier desk with its handoff, and resumes from the
// chief's list; with memory's errands off a new desk hands nothing off.
func TestShiftChange(t *testing.T) {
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
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, which starts the daemon: exit %d\n%s", code, out)
	}
	c := client.New(h.Socket())
	watching(t, c)
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("start the chief: %v", err)
	}
	first := awaitChief(t, c, "the desk listed", func(ch model.Chief) bool { return ch.Running && ch.Desk != nil && ch.Desk.RunID == ch.Run.ID })
	writeErrandTranscript(t, configDir, session{cwd: h.Chief(), sessionID: first.Desk.SessionID}, "chief", time.Now().Add(-time.Minute), false)
	t.Cleanup(func() {
		if t.Failed() {
			b, _ := os.ReadFile(h.DaemonLog())
			for line := range strings.SplitSeq(string(b), "\n") {
				if strings.Contains(line, "desk") || strings.Contains(line, "resume") || strings.Contains(line, "memory") {
					t.Log(line)
				}
			}
		}
	})

	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env, New: true}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("a new desk: %v", err)
	}
	second := awaitChief(t, c, "the new desk", func(ch model.Chief) bool {
		return ch.Running && ch.Desk != nil && ch.Desk.ID != first.Desk.ID && ch.Desk.RunID == ch.Run.ID
	})
	prompt := filepath.Join(h.ChiefConfig(), "claude", "system-prompt.md")
	if b, err := os.ReadFile(prompt); err != nil || !bytes.Contains(b, []byte(handoffLine)) {
		t.Errorf("the new desk's prompt lacks the handoff's line: %v\n%s", err, b)
	}
	second = awaitChief(t, c, "the old desk ended, its handoff recorded", func(ch model.Chief) bool {
		i := slices.IndexFunc(ch.Desks, func(d model.ChiefDeskPast) bool { return d.Agent == first.Desk.ID })
		return i >= 0 && ch.Desks[i].Handoff == model.HandoffDone && !ch.Desks[i].EndedAt.IsZero()
	})
	if i := slices.IndexFunc(second.Desks, func(d model.ChiefDeskPast) bool { return d.Agent == first.Desk.ID }); second.Desks[i].Lines != 1 ||
		!second.Desks[i].Resumable {
		t.Errorf("the earlier desks: %+v", second.Desks)
	}
	waitUntil(t, "the old desk's Claude ended", func() bool {
		a, err := c.Agent(t.Context(), first.Desk.ID)
		return err == nil && a.Agent.Activity == model.ActivityEnded
	})
	if l := second.Lifecycle; l == nil || l.Shift.Last == nil || l.Shift.Last.Why != model.BeganAsked || l.Shift.Last.Lines != 1 {
		t.Errorf("the last shift: %+v", second.Lifecycle)
	}

	// The earlier desk resumes from the list, the one running handing off
	// first, with nothing left to hand.
	// Its Claude ending as done ends it takes a moment, which a resume waits
	// out by being asked again.
	waitUntil(t, "the earlier desk resumable", func() bool {
		_, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env, Desk: first.Desk.ID}, client.NewIdempotencyKey())
		return err == nil
	})
	awaitChief(t, c, "the earlier desk resumed", func(ch model.Chief) bool {
		return ch.Running && ch.Desk != nil && ch.Desk.ID == first.Desk.ID && ch.Desk.RunID == ch.Run.ID
	})

	// With memory's errands off, a new desk hands nothing off.
	if err := os.WriteFile(h.Config(), []byte(fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "memory's errands off", func() bool {
		m, err := c.Memory(t.Context())
		return err == nil && m.Off != ""
	})
	before, err := c.ChiefErrands(t.Context(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.StartChief(t.Context(), model.ChiefRequest{Env: env, New: true}, client.NewIdempotencyKey()); err != nil {
		t.Fatalf("a new desk with memory's errands off: %v", err)
	}
	third := awaitChief(t, c, "a third desk", func(ch model.Chief) bool {
		return ch.Running && ch.Desk != nil && ch.Desk.ID != first.Desk.ID && ch.Desk.ID != second.Desk.ID && ch.Desk.RunID == ch.Run.ID
	})
	if l := third.Lifecycle; l == nil || l.Shift.Last == nil || l.Shift.Last.Handoff != model.HandoffOff || l.Shift.Off == "" {
		t.Errorf("a shift with memory's errands off: %+v", third.Lifecycle)
	}
	if after, err := c.ChiefErrands(t.Context(), "", 0); err != nil || after.Today.Memory != before.Today.Memory {
		t.Errorf("memory's errands ran while off: %d, then %d, %v", before.Today.Memory, after.Today.Memory, err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{handoffLine, first.Desk.SessionID, second.Desk.SessionID, h.Chief()})
}
