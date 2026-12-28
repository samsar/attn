package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/harness"
)

func TestTranscriptReaderNegativeCacheAndDirectHit(t *testing.T) {
	cfg := t.TempDir()
	projects := filepath.Join(cfg, "projects")
	for i := range 10 {
		if err := os.MkdirAll(filepath.Join(projects, fmt.Sprintf("-proj-%d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r := NewTranscriptReader(cfg, nil)
	const sid = "00000000-0000-4000-8000-0000000000f1"
	const cwd = "/proj/0"
	p, err := r.find(cwd, sid)
	if err != nil || p != "" {
		t.Fatalf("first find = %q, %v; want empty", p, err)
	}
	r.mu.Lock()
	_, cachedMiss := r.misses[sid]
	r.mu.Unlock()
	if !cachedMiss {
		t.Fatalf("expected negative cache entry for %s", sid)
	}
	// Creating the file in the direct project directory is seen immediately.
	direct := filepath.Join(projects, encodeProjectDir(cwd), sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(direct), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(direct, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err = r.find(cwd, sid)
	if err != nil || p != direct {
		t.Fatalf("find after create = %q, %v; want %q", p, err, direct)
	}
}

func BenchmarkClaudePollingIO(b *testing.B) {
	b.Run("FollowUnchanged", func(b *testing.B) {
		dir := b.TempDir()
		p := filepath.Join(dir, "00000000-0000-4000-8000-0000000000a1.jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"ai-title","aiTitle":"hello"}`+"\n"), 0o600); err != nil {
			b.Fatal(err)
		}
		tr := &transcript{sessionID: "00000000-0000-4000-8000-0000000000a1", path: p}
		if err := tr.follow(); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			if err := tr.follow(); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("FindMissing50Projects", func(b *testing.B) {
		cfg := b.TempDir()
		projects := filepath.Join(cfg, "projects")
		for i := range 50 {
			if err := os.MkdirAll(filepath.Join(projects, fmt.Sprintf("-Users-test-project-%02d", i)), 0o700); err != nil {
				b.Fatal(err)
			}
		}
		r := NewTranscriptReader(cfg, nil)
		const sid = "00000000-0000-4000-8000-0000000000b1"
		b.ResetTimer()
		for b.Loop() {
			if p, err := r.find("/Users/test/project-99", sid); err != nil || p != "" {
				b.Fatalf("find = %q, %v", p, err)
			}
		}
	})

	b.Run("ReadTokensHugeUserLineWithUsageWord", func(b *testing.B) {
		dir := b.TempDir()
		p := filepath.Join(dir, tokenSession+".jsonl")
		big := strings.Repeat(`some tool output mentioning "usage" and stats `, 20000) // ~920 KiB
		userLine := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%q}}`, big) + "\n"
		asstLine := responseLine("msg_1", "claude-opus-5-5", time.Date(2026, 10, 5, 22, 30, 0, 0, time.UTC), 100, 10, 20, 30, "")
		if err := os.WriteFile(p, []byte(userLine+asstLine), 0o600); err != nil {
			b.Fatal(err)
		}
		tf, ok, err := tokenFile(p, false)
		if err != nil || !ok {
			b.Fatalf("tokenFile: %v %v", ok, err)
		}
		var a Adapter
		b.ResetTimer()
		for b.Loop() {
			got, err := a.ReadTokens(tokenSession, tf, harness.TokenPlace{}, time.UTC, 4<<20)
			if err != nil || len(got.Days) != 1 || got.Days[0].Input != 100 {
				b.Fatalf("ReadTokens: %+v, %v", got, err)
			}
		}
	})
}
