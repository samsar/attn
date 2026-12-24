package hookfile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/safefile"
)

// ErrChanged: something else kept rewriting the file while attn edited it
// (Claude Code writes its settings too), so attn wrote nothing.
var ErrChanged = errors.New("changed while attn was editing it")

const (
	// keepBackups is how many backups of a file are kept.
	keepBackups = 10
	// newFileMode is 0600 because the file can hold secrets (Claude's env
	// block), and Claude's own settings file is 0600.
	newFileMode = 0o600
)

// Edited is what an Edit did.
type Edited struct {
	// Changed: the file was rewritten. When false nothing was written, not
	// even a backup.
	Changed bool
	// Backup is the path of the copy of the original file, if there was one.
	Backup string
}

// Edit applies change to the file at path. change gets the file's bytes
// (nil if missing) and returns the new ones. The original is copied into
// backupDir first. The file is replaced as safefile.Edit does: atomically,
// keeping its mode and a symlink's target, and only if nothing else wrote it
// meanwhile (ErrChanged after a few tries).
func Edit(path, backupDir string, now time.Time, change func([]byte) ([]byte, error)) (Edited, error) {
	var edited Edited
	wrote, err := safefile.Edit(path, newFileMode,
		func(f safefile.File) ([]byte, error) { return change(f.Data) },
		func(f safefile.File) error {
			if !f.Exists {
				return nil
			}
			var err error
			edited.Backup, err = backup(backupDir, path, f.Data, now)
			return err
		})
	switch {
	case errors.Is(err, safefile.ErrNotRegular):
		return Edited{}, fmt.Errorf("%w: %w", ErrNotEditable, err)
	case errors.Is(err, safefile.ErrChanged):
		return Edited{}, fmt.Errorf("%s %w; nothing was written: try again", filepath.Base(path), ErrChanged)
	case err != nil:
		return Edited{}, err
	case !wrote:
		return Edited{}, nil
	}
	edited.Changed = true
	return edited, nil
}

// backup writes b, the file at path as it is, into dir as its name, the UTC
// time and .json (settings-20261224T101500.000000000Z.json), mode 0600, and
// keeps the newest keepBackups.
func backup(dir, path string, b []byte, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("back up %s: %w", filepath.Base(path), err)
	}
	name := filepath.Join(dir, stem(path)+"-"+now.UTC().Format("20060102T150405.000000000Z")+".json")
	if err := os.WriteFile(name, b, 0o600); err != nil {
		return "", fmt.Errorf("back up %s: %w", filepath.Base(path), err)
	}
	return name, prune(dir, path)
}

// stem is path's file name without its extension, which begins the names of
// its backups.
func stem(path string) string { return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)) }

// RemoveBackups removes the copies attn kept in dir of the file at path,
// which can hold its secrets.
func RemoveBackups(dir, path string) error {
	names, err := backups(dir, path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the %s backups: %w", stem(path), err)
	}
	var errs []error
	for _, name := range names {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// prune removes all but the newest keepBackups in dir of the file at path;
// their names sort by time.
func prune(dir, path string) error {
	names, err := backups(dir, path)
	if err != nil {
		return fmt.Errorf("prune %s backups: %w", stem(path), err)
	}
	slices.Sort(names)
	for _, n := range names[:max(0, len(names)-keepBackups)] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			return fmt.Errorf("prune %s backups: %w", stem(path), err)
		}
	}
	return nil
}

// backups are the names of the copies in dir of the file at path.
func backups(dir, path string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); e.Type().IsRegular() && strings.HasPrefix(n, stem(path)+"-") && filepath.Ext(n) == ".json" {
			names = append(names, n)
		}
	}
	return names, nil
}
