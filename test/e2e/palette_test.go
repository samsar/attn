//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The command palette with the real binary: : opens it, words find an
// agent that Enter selects, the words staying on their row through no
// match and back; 2 to 5 and 1 switch views, Hosts' d going one level in;
// ctrl+k opens it too, and ↓ alone reaches the themes. A
// selected theme previews (setting the terminal's background) and Enter
// saves it in config.yaml, keeping other lines; a theme saved by hand
// applies to the open board; the background is restored on quit. In the
// search, : and ctrl+k are text. The board turns light/dark notices on at
// start, re-asks the background on a notice, and turns them off on quit
// before Bubble Tea restores the background.
func TestPalette(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	alpha := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "idle"}
	beta := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/beta", name: "beta-name", sessionID: "00000000-0000-4000-8000-0000000000b1", status: "busy"}
	agentsFile := writeAgents(t, []session{alpha, beta})
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+t.TempDir(),
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents: exit %d\n%s", code, out)
	}
	const file = "# mine\nkeys:\n  archived: A   # capital\n" + fullView
	if err := os.WriteFile(h.Config(), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 2)
	b.waitFor(t, "A  archived →")

	// A dark notice, as the terminal sends once its scheme changes.
	b.waitForWritten(t, "the notices on, and the background asked for", 0, noticesOn, askBackground)
	since := len(b.written())
	b.send(t, "\x1b[?997;1n")
	b.waitForWritten(t, "the background asked for again", since, askBackground)

	// : then words: the agent they find is selected on the board, and d opens
	// it.
	b.send(t, ":")
	b.waitFor(t, "views, actions, agents, themes, settings")
	row := b.paletteWords()
	b.typeInPalette(t, row, "betazz")
	b.waitFor(t, "Nothing matches “betazz”.")
	b.send(t, "\x7f\x7f")
	b.waitFor(t, "› ● "+beta.name)
	if got := b.paletteWords(); got != row {
		t.Errorf("the palette's words on row %d with the words cut back, not %d", got, row)
	}
	b.send(t, "\r")
	b.waitForAgents(t, 2)
	b.send(t, "d")
	b.waitFor(t, "── board › agent  "+beta.name)
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)

	// 2, 3, 4, 5 and 1 switch to Agents, Hosts, the chief's view, its memory
	// and the board, the rule naming them after their keys; in Hosts, d
	// shows a host's details and Esc goes back to the hosts; Esc from the
	// chief's view goes to the board.
	b.waitFor(t, "── 1 board  2 agents  3 hosts  4 chief  5 memory  6 search ─")
	b.send(t, "2")
	b.waitFor(t, "╭─ agents (2) ─")
	b.waitFor(t, beta.name)
	b.send(t, "3")
	b.waitFor(t, "╭─ hosts (1) ─")
	b.waitFor(t, "this machine")
	b.send(t, "d")
	b.waitFor(t, "── hosts › local › details ─")
	b.waitFor(t, "location  this machine")
	b.send(t, "\x1b")
	b.waitFor(t, "╭─ hosts (1) ─")
	b.send(t, "4")
	b.waitFor(t, "the chief of staff's desk, beside the board")
	b.send(t, "5")
	b.waitFor(t, "╭─ memory (")
	b.send(t, "1")
	b.waitForAgents(t, 2)
	b.send(t, "4")
	b.waitFor(t, "the chief of staff's desk, beside the board")
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)

	// In the board's search, : types, and ctrl+k cuts to the end.
	b.send(t, "/al:\x1b[D\x0b")
	b.waitFor(t, "/al")
	if s := b.screen(); strings.Contains(s, "views, actions") || strings.Contains(s, "al:") {
		t.Errorf("the search took : or ctrl+k as the palette's:\n%s", s)
	}
	b.send(t, "\x1b")
	b.waitForAgents(t, 2)

	// ctrl+k, then ↓ alone to a theme: previewed, then saved.
	since = len(b.written())
	b.send(t, "\x0b")
	b.waitFor(t, "views, actions, agents, themes, settings")
	b.waitFor(t, "› ● "+beta.name) // what was run lately, first
	if n := b.downTo(t, "Dark  attn's own dark background"); n < 10 {
		t.Errorf("Dark after %d presses of ↓, not past the actions, the views and the agents", n)
	}
	b.waitForWritten(t, "the dark background, previewed", since, "\x1b]11;#0d1014")
	b.send(t, "\r")
	b.waitFor(t, "The theme is dark now, saved in config.yaml")
	if got, err := os.ReadFile(h.Config()); err != nil || string(got) != file+"theme: dark\n" {
		t.Errorf("config.yaml: %v\n%s", err, got)
	}
	if out, code := attn(t, bin, env, "keys"); code != 0 || !strings.Contains(out, "\ntheme: dark\n") || !strings.Contains(out, ": ctrl+k  palette") {
		t.Errorf("attn keys: exit %d\n%s", code, out)
	}

	since = len(b.written())
	if err := os.WriteFile(h.Config(), []byte(file+"theme: light\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the light background, saved by hand", since, "\x1b]11;#f7f8fa")

	since = len(b.written())
	b.send(t, "\x03")
	b.wait(t)
	b.waitForWritten(t, "the terminal's background put back, the notices off", since, "\x1b]111\x07", "\x1b]110\x07", noticesOff)
	// Notices off and the terminal's attributes asked for, before the
	// background is restored: iTerm2 sends a notice as its background goes
	// from light to dark, which would land in the shell.
	if out := b.written()[since:]; !strings.Contains(out, noticesOff+askAttributes) || strings.Index(out, noticesOff+askAttributes) > strings.Index(out, "\x1b]111\x07") || strings.Count(out, noticesOff) != 1 {
		t.Errorf("quitting, the notices off and the attributes asked for not once, before the background put back: %q", out[max(len(out)-400, 0):])
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{alpha.name, beta.name, alpha.cwd, beta.cwd})
}

// The terminal's light/dark notices (mode 2031) on and off, and the
// queries for its background (OSC 11) and attributes (DA1).
const (
	noticesOn     = "\x1b[?2031h"
	noticesOff    = "\x1b[?2031l"
	askBackground = "\x1b]11;?\x07"
	askAttributes = "\x1b[c"
)

// downTo presses ↓ until the palette's selected row says want, waiting
// for the selection to move each time, and returns the count; it fails
// after 100. Failures report the count, never the screen, so no agent's
// title or folder is printed.
func (b *board) downTo(t *testing.T, want string) int {
	t.Helper()
	for n := 1; n <= 100; n++ {
		was := b.paletteSelection()
		b.send(t, "\x1b[B")
		waitForOutput(t, fmt.Sprintf("the selection moving at press %d of ↓", n), func() (string, bool) {
			return "", b.paletteSelection() != was
		})
		if strings.Contains(b.paletteSelection().row, want) {
			return n
		}
	}
	t.Fatalf("%q never selected in 100 presses of ↓", want)
	return 0
}

// selection is the palette's selected row as shown, its screen line, and
// the counts above and below. Any move changes one of them, even between
// rows that read alike.
type selection struct {
	row, above, below string
	line              int
}

func (b *board) paletteSelection() selection {
	s := selection{line: -1}
	for i, line := range strings.Split(b.screen(), "\n") {
		if _, row, ok := strings.Cut(line, "│  › "); ok {
			row, _, _ = strings.Cut(row, "│")
			s.row, s.line = strings.TrimSpace(row), i
		}
		if _, count, ok := strings.Cut(line, "│    ▲ "); ok {
			count, _, _ = strings.Cut(count, "│")
			s.above = strings.TrimSpace(count)
		}
		if _, count, ok := strings.Cut(line, "│    ▼ "); ok {
			count, _, _ = strings.Cut(count, "│")
			s.below = strings.TrimSpace(count)
		}
	}
	return s
}

// paletteWords is the screen row of the palette's words, -1 without the
// palette.
func (b *board) paletteWords() int {
	for i, line := range strings.Split(b.screen(), "\n") {
		if strings.Contains(line, "│   : ") {
			return i
		}
	}
	return -1
}

// typeInPalette types words a key at a time, waiting for each to show,
// and fails if they leave row: the box keeps its size whatever it lists.
func (b *board) typeInPalette(t *testing.T, row int, words string) {
	t.Helper()
	for i := range words {
		b.send(t, words[i:i+1])
		b.waitFor(t, "│   : "+words[:i+1])
		if got := b.paletteWords(); got != row {
			t.Errorf("the palette's words on row %d after %q, not %d", got, words[:i+1], row)
		}
	}
}
