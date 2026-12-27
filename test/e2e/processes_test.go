//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/runtime/tmux"
)

func agentBin(t *testing.T, root string) string {
	t.Helper()
	dir := filepath.Join(root, platform.TestAgentDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// An agent that the tests didn't begin is on no test's board, though it runs in the
// harness's home that the test's attn reads. This one stands in for one of yours: a
// fake Codex in a tmux of its own, whose program isn't said to be the tests'. Once
// it is, attn finds it, so nothing else had kept it out.
func TestAnotherAgentIsOnNoTestsBoard(t *testing.T) {
	c := codexSetup(t)
	dir := shortDir(t)
	installed, err := tmux.New(c.attnHome.Tmux(), tmux.Options{Env: os.Environ()}).Find(t.Context())
	if err != nil {
		t.Skipf("no tmux to test with: %v", err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, fifo, socket := filepath.Join(agentBin(t, dir), "codex"), filepath.Join(dir, "hooks"), filepath.Join(dir, "tmux")
	if out, err := exec.Command("cp", self, program).CombinedOutput(); err != nil {
		t.Fatalf("copy the fake Codex: %v: %s", err, out)
	}
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	begin := exec.Command(installed.Path, "-S", socket, "-f", "/dev/null", "new-session", "-d", "-P", "-F", "#{pane_pid}", program, "--no-daemon")
	begin.Env = append(slices.Clone(c.env), modeEnv+"=codex", hooksEnv+"="+fifo, acksEnv+"="+filepath.Join(dir, "acks"))
	out, err := begin.CombinedOutput()
	if err != nil {
		t.Fatalf("begin the fake Codex in a tmux of its own: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(installed.Path, "-S", socket, "kill-server").Run() })
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	send, err := os.OpenFile(fifo, os.O_WRONLY, 0) // once it reads
	if err != nil {
		t.Fatal(err)
	}
	defer send.Close()
	if _, err := send.WriteString("open " + codexThread(2) + "\n"); err != nil {
		t.Fatal(err)
	}

	c.restart(t)
	_, sendOwn := c.start(t, c.folder(t, "own"), true, "--no-daemon")
	sendOwn("open " + codexThread(1))
	theirs := func(a map[string]model.Agent) bool { _, there := a[codexThread(1)]; return there }
	c.await(t, "the test's own", theirs)
	for range 25 { // two looks more
		if got := c.agents(t); len(got) != 1 || !theirs(got) {
			t.Fatalf("with another's agent, pid %d: %+v", pid, got)
		}
		time.Sleep(200 * time.Millisecond)
	}

	if err := runsOurs(program); err != nil {
		t.Fatal(err)
	}
	c.await(t, "the other, now said to be the tests'", func(a map[string]model.Agent) bool { return a[codexThread(2)].PID == pid && theirs(a) })
}

// Only the attn that the tests build finds no process but theirs: none of that is
// in the one you run.
func TestTheAttnYouRunFindsAllProcesses(t *testing.T) {
	const file = "proc_e2e.go"
	for tags, want := range map[string]bool{"": false, "e2e": true} {
		out, err := exec.CommandContext(t.Context(), "go", "list", "-tags", tags, "-f", "{{join .GoFiles \"\\n\"}}", "github.com/samsar/attn/internal/platform").Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(strings.Fields(string(out)), file); got != want {
			t.Errorf("built with the tags %q, internal/platform has %s: %v, want %v", tags, file, got, want)
		}
	}
}
