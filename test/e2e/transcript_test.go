//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
)

// The agent view's tabs with the real binary: t opens the Transcript tab,
// read from a made-up transcript shaped as Claude Code 2.1.292 writes it.
// Lines appended while the board watches show at the bottom, a tool
// result with its call, a half-written line once whole; scrolling up
// pauses following and F resumes; 3 and 4 show Conversations and Events.
// By default the board sets alternate scroll mode and reports no mouse,
// so the wheel's ↑ pauses following; mouse: on, saved while running,
// reports the mouse so a click works; saving the wheel back sets the mode
// again, and quitting resets it. attn agent log and conversations read
// the same, and the daemon's log holds none of it.
func TestTranscriptTab(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/delta", name: "delta-name", sessionID: "00000000-0000-4000-8000-0000000000d4", status: "idle"}
	agentsFile := writeAgents(t, []session{s})
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, s.sessionID+".jsonl")
	line := lineWriter{t: t, session: s.sessionID, cwd: s.cwd}
	appendLines(t, path,
		line.typed("permission-mode", `"permissionMode":"default"`),
		line.user(`"tidy the e2e widget"`),
		line.assistant(`[{"type":"thinking","thinking":"e2e private thoughts","signature":"c2ln"}]`),
		line.assistant(`[{"type":"text","text":"e2e first answer"}]`),
		line.assistant(`[{"type":"tool_use","id":"toolu_e2e1","name":"Bash","input":{"command":"go test ./widget/..."}}]`),
	)
	stopDaemonAtEnd(t, h)
	env := append(os.Environ(),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+agentsFile,
		"GORACE=atexit_sleep_ms=0",
		"TERM=xterm-256color",
	)
	rows := boardRows(t, bin, env)
	if len(rows) != 1 {
		t.Fatalf("%d agents on the board", len(rows))
	}
	id := rows[0].ID

	out, code := attn(t, bin, env, "agent", "log", id, "--json")
	var tr model.Transcript
	if err := json.Unmarshal([]byte(out), &tr); code != 0 || err != nil || len(tr.Records) != 3 || tr.Records[2].Tool == nil || tr.Records[2].Tool.Result != nil {
		t.Fatalf("attn agent log --json: exit %d, %v\n%s", code, err, out)
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 1)
	b.waitForWritten(t, "the alternate scroll mode set", 0, altScrollSet)
	if out := b.written(); mouseReported(out) {
		t.Errorf("the wheel's mouse reports the mouse: %q", out)
	}
	b.send(t, "t")
	b.waitFor(t, "● following")
	b.waitFor(t, "running…")
	if sc := b.screen(); !strings.Contains(sc, "› tidy the e2e widget") || !strings.Contains(sc, "⏺ e2e first answer") || !strings.Contains(sc, "⏺ Bash(go test ./widget/...)") || strings.Contains(sc, "private thoughts") {
		t.Fatalf("the Transcript tab:\n%s", sc)
	}

	// The call's result and Claude's words after it arrive as the board
	// watches; then a line written in two halves.
	appendLines(t, path,
		line.user(`[{"tool_use_id":"toolu_e2e1","type":"tool_result","content":"ok  e2e/widget\nok  e2e/widget/parse"}]`),
		line.assistant(`[{"type":"text","text":"e2e words written as it runs"}]`),
	)
	b.waitFor(t, "e2e words written as it runs")
	b.waitFor(t, "ok  e2e/widget")
	half := line.assistant(`[{"type":"text","text":"e2e written in two halves"}]`)
	appendLines(t, path, half[:len(half)/2])
	// The daemon never reads half a line: the end is unchanged.
	out, code = attn(t, bin, env, "agent", "log", id, "--json")
	tr = model.Transcript{}
	if err := json.Unmarshal([]byte(out), &tr); code != 0 || err != nil || len(tr.Records) != 4 || tr.Records[3].Text != "e2e words written as it runs" {
		t.Fatalf("attn agent log --json with half a line written: exit %d, %v\n%s", code, err, out)
	}
	if sc := b.screen(); strings.Contains(sc, "two halves") {
		t.Fatalf("half a line shown:\n%s", sc)
	}
	appendLines(t, path, half[len(half)/2:])
	b.waitFor(t, "e2e written in two halves")

	// Scrolling up (the wheel's ↑) pauses following; what arrives meanwhile is
	// counted.
	b.send(t, "\x1b[A")
	b.waitFor(t, "paused · F follows")
	appendLines(t, path, line.assistant(`[{"type":"text","text":"e2e while paused"}]`))
	b.waitFor(t, "paused · 1 new · F follows")
	b.send(t, "F")
	b.waitFor(t, "e2e while paused")
	b.waitFor(t, "● following")

	// The other tabs; then the mouse on, and a click back on the Transcript.
	b.send(t, "3")
	b.waitFor(t, "current · its process runs")
	b.send(t, "4")
	b.waitFor(t, "attn found it")
	since := len(b.written())
	if err := os.WriteFile(h.Config(), []byte("mouse: on\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the mouse reported", since, altScrollReset, "\x1b[?1002h", "\x1b[?1006h")
	x, y := b.cellOf(t, "Transcript")
	b.send(t, fmt.Sprintf("\x1b[<0;%d;%dM\x1b[<0;%d;%dm", x+1, y+1, x+1, y+1))
	b.waitFor(t, "● following")

	// The wheel again, and the mode reset as the board quits.
	since = len(b.written())
	if err := os.WriteFile(h.Config(), []byte("mouse: wheel\n"+fullView), 0o600); err != nil {
		t.Fatal(err)
	}
	b.waitForWritten(t, "the mouse no longer reported", since, "\x1b[?1002l", "\x1b[?1006l", altScrollSet)
	b.send(t, "\x1b")
	b.waitForAgents(t, 1)
	b.send(t, "\x03")
	b.wait(t)
	waitForOutput(t, "the alternate scroll mode put back, then the titles", func() (string, bool) {
		out := b.written()
		return fmt.Sprintf("%q", out[max(len(out)-200, 0):]), strings.HasSuffix(out, altScrollReset+titlesBack)
	})

	out, code = attn(t, bin, env, "agent", "log", id)
	if code != 0 || !strings.Contains(out, "> tidy the e2e widget\n") || !strings.Contains(out, "⏺ Bash(go test ./widget/...)\n  ⎿  ok  e2e/widget\n     … +1 lines\n") || !strings.HasSuffix(out, "⏺ e2e while paused\n") {
		t.Errorf("attn agent log: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "agent", "conversations", id)
	if code != 0 || !strings.Contains(out, "current · its process runs") || !strings.Contains(out, s.sessionID) {
		t.Errorf("attn agent conversations: exit %d\n%s", code, out)
	}
	out, code = attn(t, bin, env, "--snapshot", "120x30", "--snapshot-agent", id, "--snapshot-tab", "transcript")
	if code != 0 || !strings.Contains(out, "⏺ e2e while paused") {
		t.Errorf("the Transcript tab's snapshot: exit %d\n%s", code, out)
	}

	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.name, s.cwd, "e2e widget", "e2e first answer", "e2e words", "two halves", "while paused", "go test", "private thoughts"})
}

// The terminal's alternate scroll mode, set and reset.
const (
	altScrollSet   = "\x1b[?1007h"
	altScrollReset = "\x1b[?1007l"
)

// mouseReported reports whether out turns any mouse reporting on.
func mouseReported(out string) bool {
	for _, mode := range []string{"\x1b[?9h", "\x1b[?1000h", "\x1b[?1002h", "\x1b[?1003h", "\x1b[?1006h"} {
		if strings.Contains(out, mode) {
			return true
		}
	}
	return false
}

// lineWriter makes made-up transcript lines with fields in the order
// Claude Code 2.1.292 writes them; times are a second apart from from, or
// on a fixed morning without it.
type lineWriter struct {
	t            *testing.T
	session, cwd string
	from         time.Time
	n            int
}

func (l *lineWriter) next() (string, string) {
	l.n++
	uuid := fmt.Sprintf("11111111-2222-4333-8444-%012d", l.n)
	if !l.from.IsZero() {
		return uuid, l.from.Add(time.Duration(l.n) * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return uuid, fmt.Sprintf("2026-10-07T10:%02d:00.000Z", l.n%60)
}

func (l *lineWriter) user(content string) string {
	uuid, at := l.next()
	return `{"parentUuid":null,"isSidechain":false,"promptId":"p-1","type":"user","message":{"role":"user","content":` + content + `},"uuid":"` + uuid +
		`","timestamp":"` + at + `","cwd":"` + l.cwd + `","sessionId":"` + l.session + `","version":"2.1.292"}` + "\n"
}

func (l *lineWriter) assistant(content string) string {
	uuid, at := l.next()
	return `{"parentUuid":null,"isSidechain":false,"message":{"model":"claude-opus-5-5","id":"msg_` + uuid + `","type":"message","role":"assistant","content":` + content +
		`},"type":"assistant","uuid":"` + uuid + `","timestamp":"` + at + `","cwd":"` + l.cwd + `","sessionId":"` + l.session + `","version":"2.1.292"}` + "\n"
}

func (l *lineWriter) typed(typ, fields string) string {
	return `{"type":"` + typ + `",` + fields + `,"sessionId":"` + l.session + `"}` + "\n"
}

// appendLines appends lines to a transcript, as Claude does.
func appendLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(lines, "")); err != nil {
		t.Fatal(err)
	}
}

// cellOf is the cell where text first shows on the board's screen.
func (b *board) cellOf(t *testing.T, text string) (x, y int) {
	t.Helper()
	for y, l := range strings.Split(b.screen(), "\n") {
		if before, _, ok := strings.Cut(l, text); ok {
			return len([]rune(before)), y
		}
	}
	t.Fatalf("%q isn't on the screen:\n%s", text, b.screen())
	return 0, 0
}
