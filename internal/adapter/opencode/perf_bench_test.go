package opencode

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/node"
	"github.com/samsar/attn/internal/terminal/locate"
)

func benchFixtureDB(b *testing.B, path string, fixtures ...string) *sql.DB {
	b.Helper()
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(wal)")
	if err != nil {
		b.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, f := range fixtures {
		data, err := os.ReadFile(filepath.Join("testdata", f))
		if err != nil {
			b.Fatal(err)
		}
		if _, err := db.Exec(string(data)); err != nil {
			b.Fatalf("%s: %v", f, err)
		}
	}
	return db
}

func benchAdapter(b *testing.B, path string) *Adapter {
	b.Helper()
	config := b.TempDir()
	files, err := PluginFiles("/opt/test/attn")
	if err != nil {
		b.Fatal(err)
	}
	if _, err := InstallPlugin(config, files); err != nil {
		b.Fatal(err)
	}
	p := &procs{
		start: map[int]time.Time{901: tuiStart, 950: tuiStart},
		argv:  map[int][]string{950: {"/opt/homebrew/Cellar/opencode/2.1.0/bin/opencode", "serve", "--service"}},
	}
	a := New(Config{
		Database:  path,
		ConfigDir: config,
		LookPath:  func(string) (string, error) { return "/opt/homebrew/bin/opencode", nil },
		ProcInfo:  p.info,
		ProcArgs:  p.args,
		Locate: func(int) (locate.Place, error) {
			return locate.Place{TTY: "/dev/ttys001", App: model.TerminalITerm2}, nil
		},
	})
	a.Take(withReporter(ServerReport(time.Now()), serverKey))
	return a
}

func BenchmarkOpenCode(b *testing.B) {
	b.Run("ObserveIdleZeroWanted", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "opencode.db")
		db := benchFixtureDB(b, path, "schema-2.1.0.sql", "sessions-2.1.0.sql")
		defer db.Close()
		a := benchAdapter(b, path)
		if _, err := a.Observe(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			if _, err := a.Observe(b.Context()); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("ObserveUnchangedSessions", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "opencode.db")
		db := benchFixtureDB(b, path, "schema-2.1.0.sql", "sessions-2.1.0.sql")
		defer db.Close()
		a := benchAdapter(b, path)
		tuiShows(a, tuiKey, "ses_fakeroot0001", "ses_fakedone0002", "ses_fakefail0004")
		if _, err := a.Observe(b.Context()); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			obs, err := a.Observe(b.Context())
			if err != nil || len(obs.Runs) != 3 {
				b.Fatalf("Observe: %d runs, %v", len(obs.Runs), err)
			}
		}
	})

	b.Run("FollowOnceUnchanged", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "opencode.db")
		db := benchFixtureDB(b, path, "schema-2.1.0.sql", "sessions-2.1.0.sql", "messages-2.1.2.sql")
		defer db.Close()
		a := benchAdapter(b, path)
		tr, err := a.Read(b.Context(), node.TranscriptQuery{SessionID: msgsSession})
		if err != nil || tr.End == "" {
			b.Fatalf("Read: %+v, %v", tr, err)
		}
		cur, err := parseCursor(tr.End)
		if err != nil {
			b.Fatal(err)
		}
		// Warm once
		if _, _, err := a.followOnce(b.Context(), msgsSession, "", cur, defaultPage); err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		for b.Loop() {
			_, news, err := a.followOnce(b.Context(), msgsSession, "", cur, defaultPage)
			if err != nil || news {
				b.Fatalf("followOnce: news=%v err=%v", news, err)
			}
		}
	})

	b.Run("ReadUsageLargeBlob", func(b *testing.B) {
		path := filepath.Join(b.TempDir(), "opencode.db")
		db := benchFixtureDB(b, path, "schema-2.1.0.sql", "sessions-2.1.0.sql")
		defer db.Close()
		bigContent := strings.Repeat("tool output text line ", 4000)
		data := fmt.Sprintf(`{"content":[{"type":"text","text":%q}],"tokens":{"input":1200,"output":340,"reasoning":50,"cache":{"read":400,"write":100}},"model":{"providerID":"opencode","id":"fake-model-1"}}`, bigContent)
		if _, err := db.Exec(`INSERT INTO session_message(id, session_id, type, seq, time_created, time_updated, data) VALUES ('msg_big', 'ses_fakeroot0001', 'assistant', 999, 1792500999000, 1792500999000, ?)`, data); err != nil {
			b.Fatal(err)
		}
		r := reader{path: path}
		b.ResetTimer()
		for b.Loop() {
			got, err := r.read(b.Context(), []string{"ses_fakeroot0001"})
			if err != nil || got.usage["ses_fakeroot0001"].tokens != 2090 {
				b.Fatalf("read: %+v, %v", got.usage, err)
			}
		}
	})
}
