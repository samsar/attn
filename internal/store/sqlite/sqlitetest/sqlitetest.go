// Package sqlitetest opens a migrated, throwaway attn.db for the tests of
// packages that store records in it. It is test support only: depguard
// keeps production code from importing it.
package sqlitetest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/samsar/attn/internal/store/sqlite"
)

// Open returns a fresh database in a temporary directory, closed when the
// test ends.
func Open(t testing.TB) *sqlite.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := sqlite.Open(t.Context(), filepath.Join(dir, "attn.db"), filepath.Join(dir, "backups"), time.Now())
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
