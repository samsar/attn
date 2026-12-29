//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/client"
	"github.com/samsar/attn/internal/home"
	"github.com/samsar/attn/internal/model"
)

// searching is attn search of a daemon in h.
type searching struct {
	bin string
	env []string
	h   home.Home
}

func (s searching) found(t *testing.T, words string) model.Found {
	t.Helper()
	var f model.Found
	if out, code := attn(t, s.bin, s.env, "search", words, "--json"); code == 0 {
		if err := json.Unmarshal([]byte(out), &f); err != nil {
			t.Fatalf("attn search --json: %v\n%s", err, out)
		}
	}
	return f
}

// await waits until words are found in n conversations, and returns them.
func (s searching) await(t *testing.T, what, words string, n int) []model.FoundConversation {
	t.Helper()
	var f model.Found
	waitUntil(t, what, func() bool {
		f = s.found(t, words)
		return f.State == model.SearchReady && len(f.Conversations) == n
	})
	return f.Conversations
}

// opens has c open at the message it was found by, which says text.
func (s searching) opens(t *testing.T, c model.FoundConversation, text string) model.Transcript {
	t.Helper()
	at := c.Said[0]
	q := model.TranscriptQuery{Host: c.Host, Item: at.Item, At: at.Record}
	tr, err := client.New(s.h.Socket()).ConversationTranscript(t.Context(), c.SessionID, q)
	if err != nil || !slices.ContainsFunc(tr.Records, func(r model.Record) bool { return r.ID == at.Record && r.Text == text }) {
		t.Errorf("opened at what was found, it reads %q, %v", shownLines(tr.Records), err)
	}
	return tr
}

// What was said in Codex's threads and OpenCode's sessions is found, a line written
// since too, and opens at the message; what you delete there leaves the index.
func TestSearchCodexAndOpenCode(t *testing.T) {
	c := codexSetup(t)
	dbPath := filepath.Join(t.TempDir(), "opencode.db")
	db := openCodeDB(t, dbPath)
	c.env = append(c.env, "OPENCODE_DB="+dbPath)
	if err := os.WriteFile(c.attnHome.Config(), []byte("harnesses:\n  codex:\n    enabled: true\n  opencode:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir, now := c.folder(t, "one"), time.Now()
	c.write(t, 1, codexBegin(1, 0, dir), codexTurn, codexPrompt("e2e quince jam"), codexSays("e2e planted words"), codexDone)
	c.write(t, 2, codexBegin(2, 1, dir), codexTurn, codexSays("e2e the quince report"), codexDone)
	write(t, db,
		insertSession("ses_e2e_said", "", "/tmp/e2e/said", "e2e session", now),
		insertMessage("msg_1", "ses_e2e_said", "user", 1, now, fmt.Sprintf(`{"text":"e2e quince pie","time":{"created":%d}}`, now.UnixMilli())),
	)
	c.restart(t)
	s := searching{bin: c.bin, env: c.env, h: c.attnHome}

	of := map[string]model.FoundConversation{}
	for _, f := range s.await(t, "both to be found", "quince", 2) {
		of[f.Harness] = f
	}
	codexs, opencodes := of[model.HarnessCodex], of[model.HarnessOpenCode]
	if codexs.SessionID != codexThread(1) || codexs.Matches != 2 || codexs.Cwd != dir || opencodes.SessionID != "ses_e2e_said" || len(opencodes.Resume) != 2 {
		t.Fatalf("found %+v", of)
	}
	for _, said := range codexs.Said {
		one := codexs
		one.Said = []model.SaidLine{said}
		s.opens(t, one, said.Line)
	}
	s.opens(t, opencodes, "e2e quince pie")

	c.write(t, 1, codexTurn, codexPrompt("e2e marmalade"), codexDone)
	write(t, db, insertMessage("msg_2", "ses_e2e_said", "user", 2, now, fmt.Sprintf(`{"text":"e2e marmalade too","time":{"created":%d}}`, now.UnixMilli())))
	s.await(t, "lines written since to be found", "marmalade", 2)

	if err := errors.Join(os.Remove(c.rollout(1)), os.Remove(c.rollout(2))); err != nil {
		t.Fatal(err)
	}
	c.write(t, 3, codexBegin(3, 0, dir), codexTurn, codexPrompt("e2e something else"), codexDone)
	if left := s.await(t, "a deleted thread to leave", "quince", 1); left[0].Harness != model.HarnessOpenCode {
		t.Errorf("left %+v", left)
	}
	stopDaemon(t, c.bin, c.env, c.attnHome, daemonPID(t, c.attnHome))
	checkLog(t, c.attnHome, []string{"quince", "marmalade", "planted", "projects/one", "e2e session"})
}

// What was said on a host is found naming it, and opens there; with the host out of
// reach it is found all the same and opens as the index has it, saying so, on the
// board too. A host removed takes its conversations with it.
func TestSearchOnAHost(t *testing.T) {
	b := codexBoxSetup(t)
	s := searching{bin: b.bin, env: b.env, h: b.attnHome}
	transcript := filepath.Join(b.user, ".claude", "projects", "-w-far", "00000000-0000-4000-8000-0000000000d1.jsonl")
	lines := &lineWriter{t: t, session: "00000000-0000-4000-8000-0000000000d1", cwd: "/w/far"}
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	appendLines(t, transcript, lines.user(`"e2e quince crumble"`), lines.assistant(`[{"type":"text","text":"e2e: planted"}]`))
	b.write(t, 1, codexBegin(1, 0, "/w/far"), codexTurn, codexPrompt("e2e quince jam"), codexDone)

	config, err := os.ReadFile(b.attnHome.Config())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b.attnHome.Config(), append(config, fullView...), 0o600); err != nil {
		t.Fatal(err)
	}

	hostNamed(t, b.bin, b.env, "box", model.HostConnected)
	of := map[string]model.FoundConversation{}
	for _, f := range s.await(t, "what was said on the box to be found", "quince", 2) {
		of[f.Harness] = f
	}
	claudes := of[model.HarnessClaude]
	if claudes.Host != "box" || of[model.HarnessCodex].Host != "box" || claudes.Cwd != "/w/far" || claudes.Resume != nil {
		t.Fatalf("found %+v", of)
	}
	if tr := s.opens(t, claudes, "e2e quince crumble"); tr.Indexed || tr.Apart != "" {
		t.Errorf("connected, it opens as %+v", tr)
	}
	s.opens(t, of[model.HarnessCodex], "e2e quince jam")
	appendLines(t, transcript, lines.user(`"and e2e marmalade"`))
	s.await(t, "a line written there since to be found", "marmalade", 1)

	back := b.unreachable(t)
	if f := s.found(t, "quince"); len(f.Conversations) != 2 || f.Note != "" {
		t.Errorf("out of reach: %+v", f)
	}
	if tr := s.opens(t, claudes, "e2e quince crumble"); !tr.Indexed || tr.Apart != "box" {
		t.Errorf("out of reach, it opens as %+v", tr)
	}
	board := startBoard(t, b.bin, append(slices.Clone(b.env), "TERM=xterm-256color"))
	board.waitFor(t, "board")
	board.send(t, "6")
	board.waitFor(t, "/ finds what was said")
	board.send(t, "/marmalade")
	board.waitFor(t, "HOST")
	board.send(t, "\r")
	board.waitFor(t, "its transcript →")
	board.send(t, "\r")
	board.waitFor(t, "box isn't answering")
	board.waitFor(t, "and e2e marmalade")
	board.send(t, "\x03")
	board.wait(t)

	back()
	if err := os.Remove(b.rollout(1)); err != nil {
		t.Fatal(err)
	}
	b.write(t, 2, codexBegin(2, 0, "/w/far"), codexTurn, codexPrompt("e2e something else"), codexDone)
	s.await(t, "a thread deleted there to leave", "jam", 0)

	_, rest, _ := strings.Cut(string(config), "harnesses:")
	if err := os.WriteFile(b.attnHome.Config(), []byte("harnesses:"+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	restart(t, b.bin, b.env)
	s.await(t, "a removed host's to leave", "quince", 0)
	stopDaemon(t, b.bin, b.env, b.attnHome, daemonPID(t, b.attnHome))
	checkLog(t, b.attnHome, []string{"quince", "marmalade", "/w/far", "crumble"})
}
