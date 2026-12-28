// Package sqlite implements the store on SQLite: attn.db in the home, in
// WAL mode, through the pure-Go modernc.org/sqlite driver, so the single
// binary needs no cgo and cross-compiles for Linux nodes. Open migrates
// the schema with goose after copying the database; the daemon makes
// daily backups with Backup and prunes old events with Prune.
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/samsar/attn/internal/store"
	"github.com/samsar/attn/migrations"
)

// ErrNewerSchema means a newer attn migrated attn.db; this one leaves it
// untouched.
var ErrNewerSchema = errors.New("attn.db is from a newer attn")

// options are the connection's settings. Every transaction begins
// IMMEDIATE, taking the write lock up front, so it can never fail
// upgrading a read lock. NORMAL synchronous is durable under WAL: a
// commit survives a process crash, and only a power loss can undo the
// last ones.
// secure_delete overwrites pruned rows: attn.db holds prompts, arguments
// and card text, and deleting one shouldn't leave it in free pages.
const (
	options = "_txlock=immediate&_busy_timeout=" + busyTimeout +
		"&_journal_mode=WAL&_synchronous=NORMAL&_foreign_keys=1&_pragma=secure_delete(1)" +
		"&_pragma=cache_size(-16000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(67108864)"
	readOptions = "_busy_timeout=" + busyTimeout +
		"&_journal_mode=WAL&_foreign_keys=1&_query_only=1" +
		"&_pragma=cache_size(-8000)&_pragma=temp_store(MEMORY)&_pragma=mmap_size(67108864)"
	backupOptions = "_busy_timeout=" + busyTimeout +
		"&_journal_mode=WAL&_pragma=cache_size(-8000)&_pragma=temp_store(MEMORY)"
	readPoolConns = 4
)

// busyTimeout is how many milliseconds a statement waits out another
// process's lock on attn.db.
const busyTimeout = "5000"

// DB is attn.db. It separates a single writer connection from a read-only pool
// so WAL readers run concurrently with writes, prunes, and backups.
type DB struct {
	db      *sql.DB
	reader  *sql.DB
	path    string
	backups string

	mu sync.Mutex
	// backupErr is why the last daily backup failed, until one works.
	backupErr string
	// writeGen increments after every committed write transaction so StatsSQL
	// can skip rebuilding stats.db when attn.db has not changed.
	writeGen atomic.Uint64
}

// Open opens (creating if needed) the database at path and migrates it to
// this attn's schema, first copying it into backupDir if it holds data
// and a migration is due. A database from a newer attn is refused,
// untouched.
func Open(ctx context.Context, path, backupDir string, now time.Time) (*DB, error) {
	return open(ctx, path, backupDir, migrations.FS, now)
}

// open is Open with the migrations in fsys.
func open(ctx context.Context, path, backupDir string, fsys fs.FS, now time.Time) (*DB, error) {
	if strings.ContainsRune(path, '?') {
		return nil, fmt.Errorf("the attn.db path %s holds a ?, which the SQLite driver reads as the start of its options", path)
	}
	// SQLite creates the file 0644, and its -wal and -shm files with the
	// file's mode, so create the file first, 0600.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create attn.db: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("create attn.db: %w", err)
	}
	db, err := sql.Open("sqlite", path+"?"+options)
	if err != nil {
		return nil, fmt.Errorf("open attn.db: %w", err)
	}
	db.SetMaxOpenConns(1)
	d := &DB{db: db, path: path, backups: backupDir}
	if err := d.migrate(ctx, fsys, now); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	reader, err := sql.Open("sqlite", path+"?"+readOptions)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open attn.db for reading: %w", err), db.Close())
	}
	reader.SetMaxOpenConns(readPoolConns)
	d.reader = reader
	return d, nil
}

// Schema returns the schema version this attn migrates attn.db to, its
// newest migration's. A newer database is refused, so a client compares
// the two before replacing the daemon with itself.
func Schema() (int64, error) {
	return schemaOf(migrations.FS)
}

func schemaOf(fsys fs.FS) (int64, error) {
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return 0, fmt.Errorf("list the migrations: %w", err)
	}
	var newest int64
	for _, name := range names {
		v, err := goose.NumericComponent(name)
		if err != nil {
			return 0, fmt.Errorf("read migration %s's version: %w", name, err)
		}
		newest = max(newest, v)
	}
	return newest, nil
}

// Info returns the database's size with its write-ahead log, its newest
// backup, and why the last daily backup failed, if it did.
func (d *DB) Info() (store.Info, error) {
	d.mu.Lock()
	info := store.Info{BackupError: d.backupErr}
	d.mu.Unlock()
	var errs []error
	for _, path := range []string{d.path, d.path + "-wal"} {
		fi, err := os.Stat(path)
		switch {
		case err == nil:
			info.SizeBytes += fi.Size()
		case !errors.Is(err, fs.ErrNotExist):
			errs = append(errs, fmt.Errorf("size attn.db: %w", err))
		}
	}
	names, err := d.backupsOf("")
	if err != nil {
		errs = append(errs, err)
	}
	if len(names) > 0 {
		last, err := backupTime(names[len(names)-1])
		if err != nil {
			errs = append(errs, fmt.Errorf("read the newest backup's time: %w", err))
		}
		info.LastBackup = last
	}
	return info, errors.Join(errs...)
}

// Close closes the database.
func (d *DB) Close() error {
	var errs []error
	if d.reader != nil {
		if err := d.reader.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close attn.db reader: %w", err))
		}
	}
	if err := d.db.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close attn.db: %w", err))
	}
	return errors.Join(errs...)
}

// migrate applies the migrations the database lacks. goose runs each in
// its own transaction; the copy taken beforehand is how a failed or
// regretted migration is undone.
func (d *DB) migrate(ctx context.Context, fsys fs.FS, now time.Time) error {
	p, err := goose.NewProvider(goose.DialectSQLite3, d.db, fsys)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	current, target, err := p.GetVersions(ctx)
	if err != nil {
		return fmt.Errorf("read attn.db's schema version: %w", err)
	}
	switch {
	case current > target:
		return fmt.Errorf("%w: it is at schema version %d, and this attn knows %d; run that attn, or restore a backup from %s",
			ErrNewerSchema, current, target, d.backups)
	case current == target:
		return nil
	case current > 0:
		if _, err := d.Backup(ctx, fmt.Sprintf("%s%d", kindBeforeMigration, target), now); err != nil {
			return fmt.Errorf("back up attn.db before migrating it: %w", err)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		return fmt.Errorf("migrate attn.db from version %d to %d: %w", current, target, err)
	}
	return nil
}
