//go:build e2e

package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeEditor says which file it has open, and adds to it each line typed until
// one is "done", as an editor in the terminal would have the keys.
const fakeEditor = `#!/bin/sh
[ "$1" = --wait ] || exit 9
printf 'EDITING %s\r\n' "${2##*/}"
while read -r line; do
  [ "$line" = done ] && exit 0
  [ "$line" = fail ] && exit 3
  printf '%s\n' "$line" >> "$2"
done
`

// The library with the real binary: n makes an item and hands the terminal to
// your editor, whose keys never reach the board, and the board comes back with
// what it wrote; e opens it again, an editor's failure said; a file put there
// by hand shows by itself; / finds by a word in the text; Enter reads one; X
// moves it aside; attn library does the same from a shell; and the daemon backs
// it up.
func TestLibrary(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	agentsFile := writeAgents(t, nil)
	stopDaemonAtEnd(t, h)
	editor := filepath.Join(t.TempDir(), "my editor")
	if err := os.WriteFile(editor, []byte(fakeEditor), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
		"VISUAL='"+editor+"' --wait",
	)
	dir := filepath.Join(h.Path, "library")
	library := func(code int, args ...string) string {
		t.Helper()
		out, got := attn(t, bin, env, append([]string{"library"}, args...)...)
		if got != code {
			t.Fatalf("attn library %s: exit %d, want %d\n%s", strings.Join(args, " "), got, code, out)
		}
		return out
	}
	if out := library(0, "list"); !strings.HasPrefix(out, "no rules, workflows or notes yet") {
		t.Errorf("an empty library: %q", out)
	}

	b := startBoard(t, bin, env)
	b.waitFor(t, "7 library")
	b.send(t, "7")
	b.waitFor(t, "no rules, workflows or notes yet")
	b.send(t, "n")
	b.waitFor(t, "New in the library")
	b.send(t, "stay in scope\r")
	b.waitFor(t, "EDITING stay-in-scope.md")
	b.send(t, "q1 Do what was asked.\rdone\r")
	b.waitFor(t, "library (1)")
	b.waitFor(t, "q1 Do what was asked.")
	scope := filepath.Join(dir, "rules", "stay-in-scope.md")
	if text, err := os.ReadFile(scope); err != nil || string(text) != "# Stay in scope\n\nq1 Do what was asked.\n" {
		t.Errorf("the item: %q, %v", text, err)
	}
	since := len(b.written())
	b.send(t, "e")
	b.waitForWritten(t, "the editor again", since, "EDITING stay-in-scope.md")
	b.send(t, "fail\r")
	b.waitFor(t, "failed: exit status 3")

	// By hand, as with any editor of yours.
	if err := os.MkdirAll(filepath.Join(dir, "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	note := filepath.Join(dir, "notes", "success.md")
	if err := os.WriteFile(note, []byte("# Success\n\nWhat is measured converges.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitFor(t, "library (2)")
	b.send(t, "/converges\r")
	b.waitFor(t, "library (1 of 2)")
	b.send(t, "\r")
	b.waitFor(t, "library › note  Success")
	if err := os.WriteFile(note, []byte("# Success\n\nSay how you will know.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitFor(t, "Say how you will know.")
	b.send(t, "X")
	b.waitFor(t, "Remove “Success”?")
	b.send(t, "\r")
	waitForOutput(t, "the note's file to go", func() (string, bool) {
		_, err := os.Stat(note)
		return b.screen(), errors.Is(err, os.ErrNotExist)
	})
	if kept, _ := filepath.Glob(filepath.Join(dir, ".removed", "notes", "success-*.md")); len(kept) != 1 {
		t.Errorf("kept %q", kept)
	}
	b.send(t, "\x03")
	b.wait(t)

	if out := library(0, "show", "rule", "stay-in-scope"); !strings.Contains(out, "q1 Do what was asked.") {
		t.Errorf("show: %q", out)
	}
	library(0, "add", "workflow", "large-feature", "--file", scope)
	if out := library(1, "add", "workflow", "large-feature", "--file", scope); !strings.Contains(out, "already") {
		t.Errorf("add over one: %q", out)
	}
	library(0, "remove", "--yes", "workflow", "large-feature")
	if out := library(0, "list"); strings.Contains(out, "large-feature") || !strings.Contains(out, "stay-in-scope") {
		t.Errorf("list: %q", out)
	}

	// A daemon that starts with a library copies it beside attn.db's backups.
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	library(0, "list")
	waitForOutput(t, "the library's backup", func() (string, bool) {
		made, _ := filepath.Glob(filepath.Join(h.BackupsDir(), "library-*-daily.tar.gz"))
		return strings.Join(made, "\n"), len(made) == 1
	})
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{"q1 Do what was asked", "converges", "Say how you will know", "stay-in-scope"})
}
