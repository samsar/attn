// Package sqlitetest opens a migrated, throwaway attn.db for the tests of
// packages that store records in it. It is test support only: depguard
// keeps production code from importing it.
package sqlitetest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/samsar/attn/internal/store/sqlite"
)

// migrated is an empty attn.db at this attn's schema, made once for a package's
// tests: every migration again for each of hundreds of them takes minutes.
var migrated = sync.OnceValues(func() (_ []byte, err error) {
	dir, err := os.MkdirTemp("", "attn-sqlitetest")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	path := filepath.Join(dir, "attn.db")
	db, err := sqlite.Open(context.Background(), path, filepath.Join(dir, "backups"), time.Now())
	if err != nil {
		return nil, err
	}
	// The last connection to close takes the -wal file into attn.db.
	if err := db.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// Open returns a fresh database in a temporary directory, closed when the
// test ends.
func Open(t testing.TB) *sqlite.DB {
	t.Helper()
	empty, err := migrated()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "attn.db")
	if err := os.WriteFile(path, empty, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(t.Context(), path, filepath.Join(dir, "backups"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close attn.db: %v", err)
		}
	})
	return db
}
