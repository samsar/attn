// Package searchtest keeps a search index over made-up conversations, for the
// tests of what searches them. It is test support only: depguard keeps
// production code from importing it.
package searchtest

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/adapter/claude"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/search"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

// Index is an index of the conversations in Config, a Claude config directory
// of the test's, brought up to date as Update is called.
type Index struct {
	*search.Index
	Config string
	// Setting is config.yaml's search:, "" for one attn can't read.
	Setting model.SearchSetting

	t testing.TB
}

// New returns an index of no conversations, closed when the test ends.
func New(t testing.TB) *Index {
	t.Helper()
	ix := &Index{Config: t.TempDir(), Setting: model.SearchOn, t: t}
	log := slog.New(slog.DiscardHandler)
	ix.Index = search.New(search.Options{
		Path:          filepath.Join(t.TempDir(), "search.db"),
		Open:          func(ctx context.Context, path string) (store.SearchIndex, error) { return sqlite.OpenSearch(ctx, path) },
		Remove:        sqlite.RemoveSearch,
		Sources:       []search.Source{{Harness: model.HarnessClaude, Files: claude.New(claude.Config{ConfigDir: ix.Config, Log: log})}},
		HarnessesRead: true,
		Setting:       func() (model.SearchSetting, bool) { return ix.Setting, ix.Setting.Known() },
		Log:           log,
	})
	stopped, stop := context.WithCancel(context.Background())
	stop()
	t.Cleanup(func() { ix.Run(stopped) }) // which only closes it
	return ix
}

// Session returns the n-th session id.
func Session(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// Transcripts reads the conversations' transcripts.
func (ix *Index) Transcripts() *claude.TranscriptReader {
	return claude.NewTranscriptReader(ix.Config, slog.New(slog.DiscardHandler))
}

// Update has the index take in what was written.
func (ix *Index) Update() { ix.Pass(context.Background()) }

// Transcript is where session's transcript is.
func (ix *Index) Transcript(session string) string {
	return filepath.Join(ix.Config, "projects", "-w", session+".jsonl")
}

// Say adds texts to session's transcript, spoken at at in folder: a prompt,
// then Claude's reply to it, and so on.
func (ix *Index) Say(session, folder string, at time.Time, texts ...string) {
	ix.t.Helper()
	for i, text := range texts {
		role, content := "user", any(text)
		if i%2 == 1 {
			role, content = "assistant", []map[string]string{{"type": "text", "text": text}}
		}
		ix.write(ix.Transcript(session), map[string]any{
			"type": role, "message": map[string]any{"role": role, "content": content}, "cwd": folder, "entrypoint": "cli", "timestamp": at,
		})
	}
}

// Title has Claude name session's conversation.
func (ix *Index) Title(session, title string) {
	ix.t.Helper()
	ix.write(ix.Transcript(session), struct {
		Type    string `json:"type"` // first, where the index looks for it
		Title   string `json:"aiTitle"`
		Session string `json:"sessionId"`
	}{"ai-title", title, session})
}

// Report writes the transcript of item, a subagent of session's, which is its
// report.
func (ix *Index) Report(session, item, text string) {
	ix.t.Helper()
	ix.write(filepath.Join(strings.TrimSuffix(ix.Transcript(session), ".jsonl"), "subagents", "agent-"+item+".jsonl"), map[string]any{
		"type": "assistant", "isSidechain": true,
		"message": map[string]any{"role": "assistant", "content": []map[string]string{{"type": "text", "text": text}}},
	})
}

// Delete deletes session's transcript, as Claude does an old one.
func (ix *Index) Delete(session string) {
	ix.t.Helper()
	if err := os.Remove(ix.Transcript(session)); err != nil {
		ix.t.Fatal(err)
	}
}

func (ix *Index) write(path string, line any) {
	ix.t.Helper()
	b, err := json.Marshal(line)
	if err != nil {
		ix.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		ix.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		ix.t.Fatal(err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		ix.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		ix.t.Fatal(err)
	}
}
