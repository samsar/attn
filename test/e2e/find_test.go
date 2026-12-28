//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/samsar/attn/internal/model"
)

// TestFindInTranscript searches a transcript with the real binary: / goes to
// the nearest match above and n and N through them all, around the ends; one in
// the middle of a long output is shown with the lines around it; what is
// written meanwhile is counted; Esc goes back to the end. Opened from Search and
// from Archived, a transcript has the words marked, at the message picked, and
// Esc goes straight back. The log holds nothing searched for.
func TestFindInTranscript(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/orchard", name: "orchard-name", sessionID: "00000000-0000-4000-8000-0000000000d1", status: "idle"}
	path := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd), s.sessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	w := &lineWriter{t: t, session: s.sessionID, cwd: s.cwd}
	output := make([]string, 200)
	for i := range output {
		output[i] = fmt.Sprintf("tree %03d", i+1)
	}
	output[119] = "tree 120 bears a quince"
	const rowsAbove = 150 // more than a page
	lines := make([]string, 0, rowsAbove+5)
	lines = append(lines, w.user(`"where is the quince"`))
	for i := range rowsAbove {
		lines = append(lines, w.assistant(fmt.Sprintf(`[{"type":"text","text":"row %d"}]`, i+1)))
	}
	lines = append(lines,
		w.assistant(`[{"type":"tool_use","id":"call-1","name":"Bash","input":{"command":"ls orchard"}}]`),
		w.user(`[{"tool_use_id":"call-1","type":"tool_result","content":"`+strings.Join(output, `\n`)+`"}]`),
		w.assistant(`[{"type":"text","text":"The quince is the last tree but eighty."}]`),
		w.user(`"and the pears?"`))
	appendLines(t, path, lines...)
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, []session{s}),
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	rows := boardRows(t, bin, env)
	if len(rows) != 1 {
		t.Fatalf("%d agents on the board", len(rows))
	}
	waitUntil(t, "the index to be built", func() bool {
		out, code := attn(t, bin, env, "search", "quince", "--json")
		return code == 0 && strings.Contains(out, `"state": "`+string(model.SearchReady)+`"`)
	})

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 1)
	b.send(t, "t")
	b.waitFor(t, "● following")
	b.send(t, "/quince")
	b.waitFor(t, "3 of 3 · 1 in tool calls")
	b.waitFor(t, "paused · F follows")
	b.send(t, "\r")
	b.waitFor(t, "/quince · 3 of 3")
	b.checkMarked(t, "The quince is the last", "quince", true)
	b.send(t, "N")
	b.waitFor(t, "2 of 3")
	b.waitFor(t, "… 77 lines")
	b.waitFor(t, "… 78 more lines, not shown here")
	b.checkMarked(t, "tree 120 bears a quince", "quince", true)
	b.send(t, "N") // a page away
	b.waitFor(t, "1 of 3")
	b.checkMarked(t, "where is the quince", "quince", true)
	b.send(t, "N")
	b.waitFor(t, "3 of 3 · 1 in tool calls · from the end again")
	b.checkMarked(t, "  … +199 lines", "…", false)
	b.send(t, "n")
	b.waitFor(t, "1 of 3 · 1 in tool calls · from the top again")
	appendLines(t, path, w.assistant(`[{"type":"text","text":"Another quince, by the gate."}]`))
	b.waitFor(t, "1 of 4 · 1 in tool calls")
	b.send(t, "\x1b")
	b.waitFor(t, "● following")
	b.waitFor(t, "by the gate")
	if s := b.screen(); strings.Contains(s, "/quince") {
		t.Errorf("Esc keeps the search:\n%s", s)
	}

	// From Search, at the second message found.
	b.send(t, "\x1b")
	b.waitForAgents(t, 1)
	b.send(t, "6/quince last\r")
	b.waitFor(t, "its transcript →")
	b.send(t, "\r")
	b.waitFor(t, "/quince last · 1 of 1")
	b.checkMarked(t, "The quince is the last", "quince", true)
	b.send(t, "\x1b")
	b.waitFor(t, "search (1 of 1 conversation)")
	b.send(t, "\x1b")
	b.waitFor(t, "/ finds what was said")
	b.send(t, "\x1b")
	b.waitForAgents(t, 1)

	// From Archived, found by what was said.
	if out, code := attn(t, bin, env, "agent", "done", rows[0].ID); code != 0 {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	b.send(t, "a")
	b.waitFor(t, "archived (1)")
	b.send(t, "/gate\r")
	b.waitFor(t, "by the gate")
	b.send(t, "t")
	b.waitFor(t, "/gate · 1 of 1")
	b.checkMarked(t, "by the gate", "gate", true)
	b.send(t, "\x1b")
	b.waitFor(t, "archived (1 of 1)")
	b.send(t, "\x03")
	b.wait(t)
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.name, s.cwd, "quince", "orchard", "gate"})
}

// checkMarked fails the test unless word, in line on the board's screen, is
// marked: on a background of its own as the match gone to is, else bold.
func (b *board) checkMarked(t *testing.T, line, word string, here bool) {
	t.Helper()
	x, y := b.cellOf(t, line)
	before, _, _ := strings.Cut(line, word)
	plain, mark := b.emu.CellAt(x, y).Style, b.emu.CellAt(x+len([]rune(before)), y).Style
	if here && (mark.Bg == nil || mark.Bg == plain.Bg) || !here && (mark.Bg != nil || mark.Attrs == plain.Attrs) {
		t.Errorf("%q in %q is drawn %+v beside %+v:\n%s", word, line, mark, plain, b.screen())
	}
}
