package codex

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// The recorded threads, by what they show; testdata/README.md says more.
const (
	turnsThread    = "01b00000-0000-7000-8000-000000000001"
	guardianThread = "01b00000-0000-7000-8000-000000000002"
	rootThread     = "01b00000-0000-7000-8000-000000000003"
	childThread    = "01b00000-0000-7000-8000-000000000004"
	forkThread     = "01b00000-0000-7000-8000-000000000005"
	killedThread   = "01b00000-0000-7000-8000-000000000006"
)

var recorded = map[string]string{
	turnsThread: "turns", guardianThread: "guardian", rootThread: "root",
	childThread: "child", forkThread: "fork", killedThread: "killed",
}

// testHome is a Codex home a test builds.
type testHome struct {
	t    *testing.T
	dir  string
	log  bytes.Buffer
	read *Reader
}

func newHome(t *testing.T) *testHome {
	t.Helper()
	h := &testHome{t: t, dir: t.TempDir()}
	h.read = NewReader(h.dir, slog.New(slog.NewTextHandler(&h.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return h
}

// recordedHome holds every recorded thread.
func recordedHome(t *testing.T) *testHome {
	t.Helper()
	h := newHome(t)
	for id, name := range recorded {
		h.rollout(id, fixture(t, "rollouts-0.180.0/"+name+".jsonl"))
	}
	return h
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// lines is the first n lines of the recorded rollout name.
func lines(t *testing.T, name string, n int) string {
	t.Helper()
	all := strings.SplitAfter(fixture(t, "rollouts-0.180.0/"+name+".jsonl"), "\n")
	return strings.Join(all[:n], "")
}

func (h *testHome) path(id string) string {
	return filepath.Join(h.dir, "sessions", "2026", "01", "02", "rollout-2026-01-02T13-00-00-"+id+".jsonl")
}

// rollout writes the rollout of thread id.
func (h *testHome) rollout(id, content string) { h.write(h.path(id), content) }

// packed writes it compressed, as Codex compresses an old one.
func (h *testHome) packed(id, content string) {
	h.t.Helper()
	z, err := zstd.NewWriter(nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(h.path(id)+packedExt, string(z.EncodeAll([]byte(content), nil)))
}

func (h *testHome) write(path, content string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *testHome) append(path, content string) {
	h.t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		h.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		h.t.Fatal(err)
	}
}

func (h *testHome) remove(path string) {
	h.t.Helper()
	if err := os.Remove(path); err != nil {
		h.t.Fatal(err)
	}
}

// threadN is a made-up thread's id.
func threadN(n int) string { return fmt.Sprintf("01b00000-0000-7000-9000-%012d", n) }

// script is a rollout a test writes, line by line.
type script struct {
	strings.Builder
	ordinal int
}

var scriptBegan = time.Date(2026, 1, 2, 13, 0, 0, 0, time.UTC)

// begin writes the first line of thread id, extra being more fields of its
// session_meta.
func begin(id, extra string) *script {
	s := &script{}
	s.line("session_meta", fmt.Sprintf(`{"id":%q,"session_id":%q,"timestamp":"2026-01-02T13:00:00Z","cwd":"/Users/test/projects/proj-1","cli_version":"0.180.0","source":"cli","thread_source":"user","history_mode":"paginated"%s}`, id, id, extra))
	return s
}

// at is when the line of an ordinal was written: a second apart.
func at(ordinal int) time.Time { return scriptBegan.Add(time.Duration(ordinal) * time.Second) }

func (s *script) line(kind, payload string) *script {
	fmt.Fprintf(s, `{"timestamp":%q,"ordinal":%d,"type":%q,"payload":%s}`+"\n", at(s.ordinal).Format("2006-01-02T15:04:05.000Z"), s.ordinal, kind, payload)
	s.ordinal++
	return s
}

func (s *script) event(kind, fields string) *script {
	return s.line("event_msg", fmt.Sprintf(`{"type":%q%s}`, kind, fields))
}

// item writes a completed item of turn "t".
func (s *script) item(kind, fields string) *script {
	return s.event("item_completed", fmt.Sprintf(`,"turn_id":"t","item":{"type":%q,"id":"item-%d"%s}`, kind, s.ordinal, fields))
}

func (s *script) prompt(text string) *script {
	return s.item(itemPrompt, fmt.Sprintf(`,"content":[{"type":"text","text":%q}]`, text))
}

func (s *script) words(text string) *script {
	return s.item(itemWords, fmt.Sprintf(`,"content":[{"type":"Text","text":%q}]`, text))
}

func (s *script) turn() *script { return s.event(typeTurnStarted, `,"turn_id":"t"`) }
func (s *script) done() *script { return s.event(typeTurnComplete, `,"turn_id":"t"`) }
