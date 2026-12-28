// Package safefile replaces files others may edit too (Claude Code's
// settings.json, the user's config.yaml): atomically, so readers see it
// whole; keeping its mode and any symlink; and only if nothing changed it
// meanwhile, so no one's write is lost.
package safefile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

var (
	// ErrChanged means the file kept changing during the edit, so nothing
	// was written.
	ErrChanged = errors.New("it kept changing while attn edited it")
	// ErrNotRegular means the path is not a regular file; attn leaves it
	// alone.
	ErrNotRegular = errors.New("not a regular file")
)

var errChangedOnce = errors.New("changed meanwhile")

const (
	// attempts is how many times Edit retries after the file changes under it.
	attempts = 3
	// maxLinks is how many symlinks Edit follows to a missing file, as on
	// macOS.
	maxLinks = 32
)

// File is a file as read. Mode is what a new file gets when it doesn't
// exist.
type File struct {
	Exists bool
	Data   []byte
	Mode   fs.FileMode
}

// Edit replaces the file at path with what change returns for its current
// contents; a missing file is made with newMode. Returning the same bytes
// writes nothing. before, if not nil, sees the old file just before it is
// replaced, so it can back it up. The new bytes go to a synced temporary
// file beside it, renamed over the file only if it still holds what change
// saw; otherwise Edit retries a few times, then fails with ErrChanged. A
// symlink is kept and its target replaced or made. Edit reports whether it
// wrote.
func Edit(path string, newMode fs.FileMode, change func(File) ([]byte, error), before func(File) error) (bool, error) {
	target, err := resolve(path)
	if err != nil {
		return false, err
	}
	for range attempts {
		wrote, err := editOnce(target, newMode, change, before)
		if !errors.Is(err, errChangedOnce) {
			return wrote, err
		}
	}
	return false, fmt.Errorf("%s: %w; nothing was written", path, ErrChanged)
}

// WouldChange reports whether Edit with change would write the file at path,
// writing nothing.
func WouldChange(path string, newMode fs.FileMode, change func(File) ([]byte, error)) (bool, error) {
	target, err := resolve(path)
	if err != nil {
		return false, err
	}
	was, err := Read(target, newMode)
	if err != nil {
		return false, err
	}
	after, err := change(was)
	return err == nil && !bytes.Equal(was.Data, after), err
}

// resolve returns the file path leads to through symlinks. With no file
// there yet, it is path itself, or for a dangling symlink (a dotfiles link
// ahead of its file) the file the link names, as a shell's > would make it.
func resolve(path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return linkedFile(path)
	case err != nil:
		return "", fmt.Errorf("find %s: %w", path, err)
	}
	return target, nil
}

// linkedFile follows a chain of symlinks from path to the missing file it
// ends at. Relative links resolve from their directory, symlinks in it
// first, as the system does.
func linkedFile(path string) (string, error) {
	at := path
	for range maxLinks {
		info, err := os.Lstat(at)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return at, nil
		case err != nil:
			return "", fmt.Errorf("find %s: %w", path, err)
		case info.Mode()&fs.ModeSymlink == 0:
			return at, nil
		}
		next, err := os.Readlink(at)
		if err != nil {
			return "", fmt.Errorf("find %s: %w", path, err)
		}
		if !filepath.IsAbs(next) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(at))
			if err != nil {
				return "", fmt.Errorf("find %s: %w", path, err)
			}
			next = filepath.Join(dir, next)
		}
		at = next
	}
	return "", fmt.Errorf("find %s: more than %d symlinks", path, maxLinks)
}

// editOnce is one try at Edit. It returns errChangedOnce, having written
// nothing, if the file changed meanwhile.
func editOnce(path string, newMode fs.FileMode, change func(File) ([]byte, error), before func(File) error) (bool, error) {
	was, err := Read(path, newMode)
	if err != nil {
		return false, err
	}
	after, err := change(was)
	if err != nil {
		return false, err
	}
	// A missing file reads as no bytes, so no bytes back is no change.
	if bytes.Equal(was.Data, after) {
		return false, nil
	}
	if before != nil {
		if err := before(was); err != nil {
			return false, err
		}
	}
	tmp, err := writeTemp(path, after, was.Mode)
	if err != nil {
		return false, err
	}
	if err := replace(tmp, path, was, newMode); err != nil {
		if rmErr := os.Remove(tmp); rmErr != nil {
			return false, errors.Join(err, fmt.Errorf("remove the temporary file: %w", rmErr))
		}
		return false, err
	}
	return true, syncDir(filepath.Dir(path))
}

// replace renames tmp over path unless path no longer holds was.
func replace(tmp, path string, was File, newMode fs.FileMode) error {
	current, err := Read(path, newMode)
	switch {
	case err != nil:
		return err
	case current.Exists != was.Exists || !bytes.Equal(current.Data, was.Data):
		return errChangedOnce
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// Read reads the file at path. A missing file reads as not existing, with
// newMode; anything but a regular file is ErrNotRegular.
func Read(path string, newMode fs.FileMode) (File, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return File{Mode: newMode}, nil
	case err != nil:
		return File{}, fmt.Errorf("read %s: %w", path, err)
	case !info.Mode().IsRegular():
		return File{}, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return File{}, fmt.Errorf("read %s: %w", path, err)
	}
	return File{Exists: true, Data: b, Mode: info.Mode().Perm()}, nil
}

// writeTemp writes b to a new synced temporary file beside path.
func writeTemp(path string, b []byte, mode fs.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".attn-*")
	if err != nil {
		return "", fmt.Errorf("write beside %s: %w", path, err)
	}
	_, werr := f.Write(b)
	if err := errors.Join(werr, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("write beside %s: %w", path, err), os.Remove(f.Name()))
	}
	return f.Name(), nil
}

// syncDir makes a rename in dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}
	return nil
}
