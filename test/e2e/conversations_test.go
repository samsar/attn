//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// TestSearchConversations finds what was said with the real binary: attn search
// answers for an agent's conversation and for one attn never knew, and for a
// line written since within seconds. Search (6) finds it as you type and opens
// each kind of transcript at the message, a deleted one from what the index
// kept, saying it can't be resumed; Archived finds an agent by what was said
// and t opens it there. search: off deletes the index. Claude's folder is left
// as it was, and the log holds nothing said, and nothing searched for.
func TestSearchConversations(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	known := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/orchard", name: "orchard-name", sessionID: "00000000-0000-4000-8000-0000000000c1", status: "idle"}
	stray := session{cwd: "/tmp/e2e/pantry", sessionID: "00000000-0000-4000-8000-0000000000c2"}
	transcript := func(s session) (string, *lineWriter) {
		path := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd), s.sessionID+".jsonl")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		return path, &lineWriter{t: t, session: s.sessionID, cwd: s.cwd}
	}
	knownPath, known1 := transcript(known)
	appendLines(t, knownPath, known1.user(`"prune the e2e orchard"`), known1.assistant(`[{"type":"text","text":"e2e: the quince went first"}]`), known1.user(`"and the pears?"`))
	strayPath, stray1 := transcript(stray)
	appendLines(t, strayPath, stray1.user(`"where did the quince jam go"`), stray1.assistant(`[{"type":"text","text":"e2e: on the lowest shelf"}]`))
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{known}),
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	rows := boardRows(t, bin, env)
	if len(rows) != 1 {
		t.Fatalf("%d agents on the board", len(rows))
	}

	found := func(words string) model.Found {
		var f model.Found
		if out, code := attn(t, bin, env, "search", words, "--json"); code == 0 {
			if err := json.Unmarshal([]byte(out), &f); err != nil {
				t.Fatalf("attn search --json: %v\n%s", err, out)
			}
		}
		return f
	}
	waitUntil(t, "the index to be built", func() bool { return found("quince").State == model.SearchReady })
	f := found("quince")
	if len(f.Conversations) != 2 {
		t.Fatalf("%d conversations found, want 2", len(f.Conversations))
	}
	for _, c := range f.Conversations {
		if c.SessionID == known.sessionID && (c.Agent == "" || !c.OnBoard) || c.SessionID == stray.sessionID && (c.Agent != "" || len(c.Resume) != 2) {
			t.Errorf("found %+v", c)
		}
	}
	appendLines(t, strayPath, stray1.user(`"and the e2e marmalade"`))
	waitUntil(t, "a line written since to be found", func() bool { return len(found("marmalade").Conversations) == 1 })

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 1)
	b.send(t, "6")
	b.waitFor(t, "/ finds what was said")
	b.send(t, "/marmalade")
	b.waitFor(t, "search (1 of 2 conversations)")
	b.send(t, "\r")
	b.waitFor(t, "its transcript →")
	b.send(t, "\r")
	b.waitFor(t, "claude --resume "+stray.sessionID)
	b.waitFor(t, "and the e2e marmalade")
	b.send(t, "\x1b")
	b.waitFor(t, "search (1 of 2 conversations)")

	// Claude deletes it, and attn kept no copy: what the index has still opens.
	if err := errors.Join(os.Remove(strayPath), os.Remove(filepath.Dir(strayPath))); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the deleted transcript to be known gone", func() bool {
		f := found("marmalade")
		return len(f.Conversations) == 1 && f.Conversations[0].Source == model.SaidInIndex
	})
	b.send(t, "\r")
	b.waitFor(t, "attn kept no copy")
	b.waitFor(t, "and the e2e marmalade")
	if s := b.screen(); strings.Contains(s, "claude --resume") {
		t.Errorf("a deleted conversation offers to go on:\n%s", s)
	}
	b.send(t, "\x1b")
	b.waitFor(t, "search (1 of 2 conversations)")
	b.send(t, "\x1b")
	b.waitFor(t, "/ finds what was said")
	b.send(t, "\x1b")
	b.waitForAgents(t, 1)

	// Archived finds the agent by what was said, and t opens it there.
	if out, code := attn(t, bin, env, "agent", "done", rows[0].ID); code != 0 {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	b.send(t, "a")
	b.waitFor(t, "archived (1)")
	b.send(t, "/quince")
	b.waitFor(t, "archived (1 of 1)")
	b.waitFor(t, "SAID")
	b.waitFor(t, "the quince went first")
	b.send(t, "\r")
	b.waitFor(t, "/quince")
	b.send(t, "t")
	b.waitFor(t, "paused · F follows")
	b.waitFor(t, "and the pears?")
	b.send(t, "\x03")
	b.wait(t)

	if err := os.WriteFile(h.Config(), []byte("search: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the index to go", func() bool {
		_, err := os.Stat(h.SearchDB())
		return errors.Is(err, fs.ErrNotExist)
	})
	if out, code := attn(t, bin, env, "search", "quince"); code == 0 || !strings.Contains(out, "search: off") {
		t.Errorf("attn search while off: exit %d\n%s", code, out)
	}
	if left, err := os.ReadDir(filepath.Dir(knownPath)); err != nil || len(left) != 1 {
		t.Errorf("Claude's folder holds %v, %v; want the transcript alone", left, err)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{known.name, known.cwd, stray.cwd, "quince", "marmalade", "orchard"})
}
