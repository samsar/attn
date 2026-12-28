package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/store"
)

// Backups are named attn-<UTC time>-<kind>.db, so names sort by time.
const (
	backupTimeLayout = "20060102T150405Z"
	// KindDaily is the daily backup's kind.
	KindDaily = "daily"
	// kindBeforeMigration prefixes the kind of the copy taken before
	// migrating to a version: before-v2.
	kindBeforeMigration = "before-v"
	keepDaily           = 7
	// keepBeforeChange is how many copies taken before an irreversible
	// change are kept: a migration, or a merge of agents
	// (store.BackupBeforeMerge).
	keepBeforeChange = 3
	dailyEvery       = 24 * time.Hour
)

// Backup copies the database into the backup directory as a backup of
// kind, keeping only the newest of that kind. VACUUM INTO writes a
// consistent, compacted copy without holding writers off for long; it
// goes to a temporary name first, so a backup on disk is always whole.
func (d *DB) Backup(ctx context.Context, kind string, now time.Time) (string, error) {
	if err := os.MkdirAll(d.backups, 0o700); err != nil {
		return "", fmt.Errorf("create the backup directory: %w", err)
	}
	if err := d.removeUnfinished(); err != nil {
		return "", err
	}
	name := filepath.Join(d.backups, "attn-"+now.UTC().Format(backupTimeLayout)+"-"+kind+".db")
	tmp := filepath.Join(d.backups, "."+filepath.Base(name)+".tmp")
	// VACUUM INTO accepts an empty file and keeps its mode; SQLite would
	// create one 0644.
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		return "", fmt.Errorf("start a backup: %w", err)
	}
	// Run VACUUM INTO on its own short-lived connection so it takes a WAL read
	// snapshot without occupying the single writer connection.
	bconn, err := sql.Open("sqlite", d.path+"?"+backupOptions)
	if err != nil {
		return "", errors.Join(fmt.Errorf("back up attn.db: %w", err), removeIfThere(tmp))
	}
	bconn.SetMaxOpenConns(1)
	_, execErr := bconn.ExecContext(ctx, "VACUUM INTO ?", tmp)
	closeErr := bconn.Close()
	if err := errors.Join(execErr, closeErr); err != nil {
		return "", errors.Join(fmt.Errorf("back up attn.db: %w", err), removeIfThere(tmp))
	}
	if err := os.Rename(tmp, name); err != nil {
		return "", errors.Join(fmt.Errorf("place a backup: %w", err), removeIfThere(tmp))
	}
	return name, d.prune(kind)
}

// removeUnfinished removes temporary copies from backups a daemon stopped
// midway: each is as big as the database, and no backup would ever
// replace them. Only one daemon backs up a home, so none is in progress.
func (d *DB) removeUnfinished() error {
	tmps, err := filepath.Glob(filepath.Join(d.backups, ".attn-*.db.tmp"))
	if err != nil {
		return fmt.Errorf("list unfinished backups: %w", err)
	}
	var errs []error
	for _, tmp := range tmps {
		if err := os.Remove(tmp); err != nil {
			errs = append(errs, fmt.Errorf("remove an unfinished backup: %w", err))
		}
	}
	return errors.Join(errs...)
}

// DailyBackup makes a daily backup unless the newest is under a day old,
// returning its path, or "" when none was due. Info reports why the last
// one failed, until one works.
func (d *DB) DailyBackup(ctx context.Context, now time.Time) (name string, err error) {
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.backupErr = ""
		if err != nil {
			d.backupErr = err.Error()
		}
	}()
	names, err := d.backupsOf(KindDaily)
	if err != nil {
		return "", err
	}
	if len(names) > 0 {
		last, err := backupTime(names[len(names)-1])
		if err == nil && now.Sub(last) < dailyEvery {
			return "", nil
		}
	}
	return d.Backup(ctx, KindDaily, now)
}

// prune removes all but the newest backups of kind.
func (d *DB) prune(kind string) error {
	names, err := d.backupsOf(kind)
	if err != nil {
		return err
	}
	keep := keepDaily
	if strings.HasPrefix(kind, kindBeforeMigration) || kind == store.BackupBeforeMerge {
		keep = keepBeforeChange
	}
	var errs []error
	for _, name := range names[:max(0, len(names)-keep)] {
		if err := os.Remove(name); err != nil {
			errs = append(errs, fmt.Errorf("remove an old backup: %w", err))
		}
	}
	return errors.Join(errs...)
}

// backupsOf lists the backups of kind, oldest first, or every backup for
// "". Pre-migration copies count as one kind, whatever their version.
func (d *DB) backupsOf(kind string) ([]string, error) {
	suffix := "-" + kind + ".db"
	switch {
	case kind == "":
		suffix = "-"
	case strings.HasPrefix(kind, kindBeforeMigration):
		suffix = "-" + kindBeforeMigration
	}
	entries, err := os.ReadDir(d.backups)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list backups: %w", err)
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, "attn-") && strings.Contains(n, suffix) && filepath.Ext(n) == ".db" {
			names = append(names, filepath.Join(d.backups, n))
		}
	}
	slices.Sort(names)
	return names, nil
}

// backupTime parses the time in a backup's name.
func backupTime(name string) (time.Time, error) {
	stamp, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(name), "attn-"), "-")
	return time.Parse(backupTimeLayout, stamp)
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}
