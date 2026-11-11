//go:build e2e

package e2e

import (
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The board's tab says what needs you. In a terminal that answers its OSC
// 7501 program status probe (iTerm2 3.7.5+), the board reports blocked
// with how many agents need you as the poll changes it, and idle once none
// does; nothing while the daemon is gone, and on its return the current
// count first, never the stale one. Quitting, it clears the status after
// the alternate scroll mode, then restores the terminal's titles. In a
// terminal that doesn't answer (the Ghostty app, tmux), it sends only the
// probe, restoring the titles last.
func TestTheBoardsTabStatus(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	alpha := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/alpha", name: "alpha-name", sessionID: "00000000-0000-4000-8000-0000000000a1", status: "waiting", waitingFor: "permission prompt"}
	beta := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/beta", name: "beta-name", sessionID: "00000000-0000-4000-8000-0000000000b2", status: "busy"}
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

	b := startBoardIn(t, exec.Command(bin), env, true)
	b.waitForWritten(t, "the tab blocked, one needing you", 0, reported("1 agent needs you"))
	beta.status, beta.waitingFor = "waiting", "permission prompt"
	writeAgentsTo(t, agentsFile, []session{alpha, beta})
	b.waitForWritten(t, "the tab blocked, two needing you", 0, reported("2 agents need you"))

	// The daemon goes away and the tab says nothing; on its return, with beta
	// busy meanwhile, the tab first says the current count, never the old one.
	// A board sending the old count would mostly pass here, since the
	// daemon's answer comes within the frame that would draw it:
	// TestTabStatus in the board's package pins that.
	since := len(b.written())
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	b.waitForWritten(t, "the tab cleared, the daemon gone", since, tabCleared)
	beta.status, beta.waitingFor = "busy", ""
	writeAgentsTo(t, agentsFile, []session{alpha, beta})
	if out, code := attn(t, bin, env, "agents", "--plain"); code != 0 {
		t.Fatalf("attn agents, starting the daemon again: exit %d\n%s", code, out)
	}
	b.waitForWritten(t, "the tab blocked again, one needing you", since, reported("1 agent needs you"))
	back := b.written()[since:]
	if said := reports(back[strings.Index(back, tabCleared)+len(tabCleared):]); len(said) == 0 || said[0] != reported("1 agent needs you") {
		t.Errorf("the daemon back, the tab said %q, want the count it has now first", said)
	}

	alpha.status, alpha.waitingFor = "busy", ""
	beta.status, beta.waitingFor = "busy", ""
	writeAgentsTo(t, agentsFile, []session{alpha, beta})
	b.waitForWritten(t, "the tab idle", 0, "\x1b]7501;state=idle:app=attn\x07")
	b.send(t, "q")
	b.wait(t)
	b.waitForEnd(t, "quitting, the scroll mode put back, then the tab's status cleared, then the titles", altScrollReset+tabCleared+titlesBack)

	quiet := startBoardIn(t, exec.Command(bin), env, false)
	quiet.waitForAgents(t, 2)
	quiet.send(t, "q")
	quiet.wait(t)
	quiet.waitForEnd(t, "quitting, the scroll mode put back, then the titles", altScrollReset+titlesBack)
	if out := quiet.written(); strings.Count(out, "\x1b]7501;") != 1 || !strings.Contains(out, "\x1b]7501;?\x07") {
		t.Errorf("a terminal that didn't answer the probe got more of OSC 7501 than the probe:\n%q", out)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{alpha.name, alpha.cwd, beta.name, beta.cwd})
}

// waitForEnd waits up to 10 s until the board's output ends with end: once
// it has exited, its last bytes may not have been read yet.
func (b *board) waitForEnd(t *testing.T, what, end string) {
	t.Helper()
	waitForOutput(t, what, func() (string, bool) {
		out := b.written()
		return fmt.Sprintf("%q", out[max(len(out)-200, 0):]), strings.HasSuffix(out, end)
	})
}

// tabCleared is the board's tab status cleared, as the terminal reads it.
const tabCleared = "\x1b]7501;state=clear\x07"

func reports(out string) []string {
	var seqs []string
	for {
		start := strings.Index(out, "\x1b]7501;")
		if start < 0 {
			return seqs
		}
		end := strings.IndexByte(out[start:], '\x07')
		if end < 0 {
			return append(seqs, out[start:])
		}
		seqs = append(seqs, out[start:start+end+1])
		out = out[start+end+1:]
	}
}

// reported is the report of a tab blocked on msg, as the terminal reads it.
func reported(msg string) string {
	return "\x1b]7501;state=blocked:app=attn:msg=" + base64.StdEncoding.EncodeToString([]byte(msg)) + "\x07"
}
