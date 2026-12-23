//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/runtime/tmux"
)

// aged dates the transcript at path 28 days back, two days before Claude
// deletes it.
func aged(t *testing.T, path string) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -28)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// waitForCopy waits for attn's copy of session's transcript to be there, or
// gone, and returns its path.
func waitForCopy(t *testing.T, h home.Home, session string, there bool) string {
	t.Helper()
	path := filepath.Join(h.Transcripts(), session+".jsonl.gz")
	what := "attn's copy of the transcript"
	if !there {
		what += " to go"
	}
	waitUntil(t, what, func() bool {
		_, err := os.Stat(path)
		return there == (err == nil)
	})
	return path
}

// TestKeptTranscript takes an agent's transcript through Claude's cleanup:
// unused for 28 days, it is copied, private, as the daemon starts; the test
// deletes it and its folder as Claude does; attn agent log reads the copy;
// and a resume puts it back, whole and fresh, before its Claude starts. The
// next daemon finds it in use and drops the copy. Claude's settings are never
// written, and the log names no folder, conversation or text.
func TestKeptTranscript(t *testing.T) {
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
	bin := buildAttn(t)
	stopDaemonAtEnd(t, h)
	t.Cleanup(func() { killTmux(t, h, srv, installed) })
	configDir, project := t.TempDir(), filepath.Join(t.TempDir(), "kept-project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "TMUX=") }),
		"ATTN_HOME="+h.Path,
		"CLAUDE_CONFIG_DIR="+configDir,
		"ATTN_CLAUDE_BIN="+self,
		modeEnv+"=claude",
		agentsEnv+"="+writeAgents(t, nil),
		hostedEnv+"="+t.TempDir(),
		"TERM=xterm-256color",
		"GORACE=atexit_sleep_ms=0",
	)
	out, code := attn(t, bin, env, "new", project)
	id, _ := startedAgent(t, out, code)
	a := hostedAgent(t, bin, env, id)
	const title = "e2e words to keep"
	writeTranscript(t, configDir, session{cwd: a.Cwd, sessionID: a.SessionID}, title)
	source := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(a.Cwd), a.SessionID+".jsonl")
	line := lineWriter{t: t, session: a.SessionID, cwd: a.Cwd}
	appendLines(t, source, line.user(`"tidy the e2e widget"`), line.assistant(`[{"type":"text","text":"e2e words attn kept"}]`))
	text, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the agent's title", func() bool { return hostedAgent(t, bin, env, id).Title == title })
	if out, code := attn(t, bin, env, "agent", "done", id); code != 0 {
		t.Fatalf("attn agent done: exit %d\n%s", code, out)
	}
	waitUntil(t, "its Claude to end", func() bool { return !alive(a.PID) })

	aged(t, source)
	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	kept := waitForCopy(t, h, a.SessionID, true)
	if info, err := os.Stat(kept); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the copy: %v, %v", info, err)
	}
	if out, _ := attn(t, bin, env, "agent", "show", id); !strings.Contains(out, "kept by attn since") {
		t.Errorf("attn agent show:\n%s", out)
	}

	if err := errors.Join(os.Remove(source), os.Remove(filepath.Dir(source))); err != nil {
		t.Fatal(err)
	}
	if out, code := attn(t, bin, env, "agent", "log", id); code != 0 || !strings.Contains(out, "attn's copy, kept") || !strings.Contains(out, "> tidy the e2e widget\n⏺ e2e words attn kept\n") {
		t.Errorf("attn agent log of the copy: exit %d\n%s", code, out)
	}
	if out, code := attn(t, bin, env, "agent", "resume", id); code != 0 {
		t.Fatalf("attn agent resume: exit %d\n%s", code, out)
	}
	b, err := os.ReadFile(filepath.Join(project, resumedName))
	if err != nil {
		t.Fatalf("the resumed Claude found no transcript: %v", err)
	}
	var got resumed
	if err := json.Unmarshal(b, &got); err != nil || got.Text != string(text) || got.Age > time.Minute {
		t.Errorf("the resumed Claude found %d bytes dated %s ago, %v; want the %d there were, dated now", len(got.Text), got.Age, err, len(text))
	}
	if info, err := os.Stat(source); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the transcript put back: %v, %v", info, err)
	}
	if left, err := os.ReadDir(filepath.Dir(source)); err != nil || len(left) != 1 {
		t.Errorf("Claude's folder holds %v, %v; want the transcript alone", left, err)
	}

	if out, code := attn(t, bin, env, "daemon", "restart"); code != 0 {
		t.Fatalf("attn daemon restart: exit %d\n%s", code, out)
	}
	waitForCopy(t, h, a.SessionID, false)
	if _, err := os.Stat(filepath.Join(configDir, "settings.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Claude's settings: %v", err)
	}
	if resumed := hostedAgent(t, bin, env, id); resumed.SessionID != a.SessionID || resumed.Activity == model.ActivityEnded {
		t.Errorf("the agent, resumed: %s, %s", resumed.SessionID, resumed.Activity)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{a.SessionID, filepath.Base(project), title, "e2e words"})
}

// TestKeptTranscriptTab opens the Transcript tab of an agent whose transcript
// Claude deleted: it reads attn's copy, saying so, until Claude has the
// transcript again, which it then shows.
func TestKeptTranscriptTab(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := buildAttn(t)
	h := shortHome(t)
	configDir := t.TempDir()
	s := session{pid: startHelper(t, self).Process.Pid, cwd: "/tmp/e2e/kept", name: "kept-name", sessionID: "00000000-0000-4000-8000-0000000000f6", status: "idle"}
	dir := filepath.Join(configDir, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(s.cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, s.sessionID+".jsonl")
	line := lineWriter{t: t, session: s.sessionID, cwd: s.cwd}
	appendLines(t, path, line.user(`"tidy the e2e widget"`), line.assistant(`[{"type":"text","text":"e2e words attn kept"}]`))
	aged(t, path)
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
	if rows := boardRows(t, bin, env); len(rows) != 1 {
		t.Fatalf("%d agents on the board", len(rows))
	}
	waitForCopy(t, h, s.sessionID, true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	b := startBoard(t, bin, env)
	b.waitForAgents(t, 1)
	b.send(t, "t")
	b.waitFor(t, "attn's copy, kept")
	b.waitFor(t, "e2e words attn kept")
	open := filepath.Join(h.OpenTranscripts(), s.sessionID+".jsonl")
	if info, err := os.Stat(open); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the copy expanded to be read: %v, %v", info, err)
	}
	appendLines(t, path, line.user(`"tidy the e2e widget"`), line.assistant(`[{"type":"text","text":"e2e words written since"}]`))
	b.waitFor(t, "e2e words written since")
	if sc := b.screen(); strings.Contains(sc, "attn's copy") {
		t.Errorf("Claude's own transcript shown as a copy:\n%s", sc)
	}
	stopDaemon(t, bin, env, h, daemonPID(t, h))
	checkLog(t, h, []string{s.sessionID, "e2e words"})
}
