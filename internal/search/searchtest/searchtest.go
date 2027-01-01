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
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node/local"
	"github.com/samsar/attn/internal/search"
	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/internal/store/sqlite"
)

// Index is an index of this machine's conversations, and of those of its Hosts,
// brought up to date as Update is called.
type Index struct {
	*search.Index
	Home
	// Setting is config.yaml's search:, "" for one attn can't read.
	Setting model.SearchSetting
	Hosts   []*Host
}

// Host is a host's conversations, which Update takes in unless it is Away.
type Host struct {
	Home
	Name string
	Away bool
}

// Home is the conversations of a machine, in Config, a Claude config directory of
// the test's.
type Home struct {
	Config string
	t      testing.TB
}

// New returns an index of no conversations, closed when the test ends.
func New(t testing.TB) *Index {
	t.Helper()
	ix := &Index{Config: t.TempDir(), t: t, Setting: model.SearchOn}
	log := slog.New(slog.DiscardHandler)
	ix.Index = search.New(search.Options{
		Path:          filepath.Join(t.TempDir(), "search.db"),
		Open:          func(ctx context.Context, path string) (store.SearchIndex, error) { return sqlite.OpenSearch(ctx, path) },
		Remove:        sqlite.RemoveSearch,
		Sources:       []search.Source{{Harness: model.HarnessClaude, Files: claude.New(claude.Config{ConfigDir: ix.Config, Log: log})}},
		HarnessesRead: true,
		Hosts:         ix.hosts,
		Setting:       func() (model.SearchSetting, bool) { return ix.Setting, ix.Setting.Known() },
		Log:           log,
	})
	stopped, stop := context.WithCancel(context.Background())
	stop()
	t.Cleanup(func() { ix.Run(stopped) }) // which only closes it
	return ix
}

// AddHost gives the index a host.
func (ix *Index) AddHost(name string) *Host {
	h := &Host{Config: ix.t.TempDir(), t: ix.t, Name: name}
	ix.Hosts = append(ix.Hosts, h)
	return h
}

func (ix *Index) hosts() ([]search.Host, bool) {
	out := make([]search.Host, len(ix.Hosts))
	for i, h := range ix.Hosts {
		out[i] = search.Host{Name: h.Name, Harnesses: []string{model.HarnessClaude}}
		if !h.Away {
			log := slog.New(slog.DiscardHandler)
			out[i].Node = local.New(harness.NewRegistry(claude.New(claude.Config{ConfigDir: h.Config, Log: log})), local.Options{Log: log})
		}
	}
	return out, true
}

// Session returns the n-th session id.
func Session(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// Transcripts reads the conversations' transcripts.
func (h *Home) Transcripts() *claude.TranscriptReader {
	return claude.NewTranscriptReader(h.Config, slog.New(slog.DiscardHandler))
}

// Update has the index take in what was written, on a host the first time alone.
func (ix *Index) Update() {
	ix.Pass(context.Background())
	if len(ix.Hosts) == 0 || ix.Setting != model.SearchOn {
		return
	}
	ix.PassHosts(context.Background())
	for i, h := range ix.Hosts {
		for deadline := time.Now().Add(10 * time.Second); !h.Away && ix.Status().Hosts[i].State != model.SearchReady; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				ix.t.Fatalf("%s isn't searched: %+v", h.Name, ix.Status().Hosts[i])
			}
		}
	}
}

// Transcript is where session's transcript is.
func (h *Home) Transcript(session string) string {
	return filepath.Join(h.Config, "projects", "-w", session+".jsonl")
}

// Say adds texts to session's transcript, spoken at at in folder: a prompt,
// then Claude's reply to it, and so on.
func (h *Home) Say(session, folder string, at time.Time, texts ...string) {
	h.t.Helper()
	for i, text := range texts {
		role, content := "user", any(text)
		if i%2 == 1 {
			role, content = "assistant", []map[string]string{{"type": "text", "text": text}}
		}
		h.write(h.Transcript(session), map[string]any{
			"type": role, "message": map[string]any{"role": role, "content": content}, "cwd": folder, "entrypoint": "cli", "timestamp": at,
		})
	}
}

// Suggested adds text to session's transcript, a prompt Claude suggested and you took.
func (h *Home) Suggested(session, folder string, at time.Time, text string) {
	h.t.Helper()
	h.write(h.Transcript(session), map[string]any{
		"type": "user", "message": map[string]any{"role": "user", "content": text}, "cwd": folder, "entrypoint": "cli", "timestamp": at, "promptSource": "suggestion_accepted",
	})
}

// Title has Claude name session's conversation.
func (h *Home) Title(session, title string) {
	h.t.Helper()
	h.write(h.Transcript(session), struct {
		Type    string `json:"type"` // first, where the index looks for it
		Title   string `json:"aiTitle"`
		Session string `json:"sessionId"`
	}{"ai-title", title, session})
}

// Report writes the transcript of item, a subagent of session's, which is its
// report.
func (h *Home) Report(session, item, text string) {
	h.t.Helper()
	h.write(filepath.Join(strings.TrimSuffix(h.Transcript(session), ".jsonl"), "subagents", "agent-"+item+".jsonl"), map[string]any{
		"type": "assistant", "isSidechain": true,
		"message": map[string]any{"role": "assistant", "content": []map[string]string{{"type": "text", "text": text}}},
	})
}

// Delete deletes session's transcript, as Claude does an old one.
func (h *Home) Delete(session string) {
	h.t.Helper()
	if err := os.Remove(h.Transcript(session)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *Home) write(path string, line any) {
	h.t.Helper()
	b, err := json.Marshal(line)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		h.t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		h.t.Fatal(err)
	}
}
