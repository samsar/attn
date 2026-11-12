package settings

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

// ErrChanged: something else kept rewriting the settings file while attn
// edited it (Claude Code writes it too), so attn wrote nothing.
var ErrChanged = errors.New("settings.json changed while attn was editing it")

const (
	// keepBackups is how many backups of the settings file are kept.
	keepBackups = 10
	// newFileMode is 0600 because the file can hold secrets (its env block),
	// and Claude's own settings file is 0600.
	newFileMode  = 0o600
	backupPrefix = "settings-"
)

type Edited struct {
	// Changed: the file was rewritten. When false nothing was written, not
	// even a backup.
	Changed bool
	// Backup is the path of the copy of the original file, if there was one.
	Backup string
}

// Edit applies change to the settings file at path. change gets the file's
// bytes (nil if missing) and returns the new ones. The original is copied
// into backupDir first. The file is replaced as safefile.Edit does:
// atomically, keeping its mode and a symlink's target, and only if Claude
// Code didn't write it meanwhile (ErrChanged after a few tries).
func Edit(path, backupDir string, now time.Time, change func([]byte) ([]byte, error)) (Edited, error) {
	var edited Edited
	wrote, err := safefile.Edit(path, newFileMode,
		func(f safefile.File) ([]byte, error) { return change(f.Data) },
		func(f safefile.File) error {
			if !f.Exists {
				return nil
			}
			var err error
			edited.Backup, err = backup(backupDir, f.Data, now)
			return err
		})
	switch {
	case errors.Is(err, safefile.ErrNotRegular):
		return Edited{}, fmt.Errorf("%w: %w", ErrNotSettings, err)
	case errors.Is(err, safefile.ErrChanged):
		return Edited{}, fmt.Errorf("%w; nothing was written: try again", ErrChanged)
	case err != nil:
		return Edited{}, err
	case !wrote:
		return Edited{}, nil
	}
	edited.Changed = true
	return edited, nil
}

// backup writes b into dir as settings-<UTC time>.json, mode 0600, and
// keeps the newest keepBackups.
func backup(dir string, b []byte, now time.Time) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("back up settings.json: %w", err)
	}
	name := filepath.Join(dir, backupPrefix+now.UTC().Format("20060102T150405.000000000Z")+".json")
	if err := os.WriteFile(name, b, 0o600); err != nil {
		return "", fmt.Errorf("back up settings.json: %w", err)
	}
	return name, prune(dir)
}

// RemoveBackups removes the settings copies attn kept in dir, which can
// hold secrets from the file's env block.
func RemoveBackups(dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read the settings backups: %w", err)
	}
	var errs []error
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(e.Name(), backupPrefix) && filepath.Ext(e.Name()) == ".json" {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// prune removes all but the newest keepBackups in dir; their names sort by
// time.
func prune(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("prune settings backups: %w", err)
	}
	var names []string
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, backupPrefix) && filepath.Ext(n) == ".json" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	for _, n := range names[:max(0, len(names)-keepBackups)] {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			return fmt.Errorf("prune settings backups: %w", err)
		}
	}
	return nil
}
