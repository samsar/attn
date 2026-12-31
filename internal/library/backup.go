package library

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/samsar/attn/internal/model"
)

// Backups are named library-<UTC time>-daily.tar.gz, so names sort by time,
// beside attn.db's in the same folder and kept as long.
const (
	backupPrefix = "library-"
	backupSuffix = "-daily.tar.gz"
	backupLayout = removedLayout
	keepBackups  = 7
	backupEvery  = 24 * time.Hour
)

// Backup is one made: its file, and how many of the library's files it lacks,
// those attn doesn't read.
type Backup struct {
	Path    string
	Without int
}

// DailyBackup copies the library's items to a file in dir, unless the newest one
// there is under a day old, and keeps the last week's. It returns none where none
// was due, and for a library with no items, so an emptied one never crowds out
// the copies of what it held.
func (l *Library) DailyBackup(dir string) (Backup, error) {
	names, err := backups(dir)
	if err != nil {
		return Backup{}, err
	}
	now := l.now().UTC()
	if len(names) > 0 {
		stamp := strings.TrimSuffix(strings.TrimPrefix(names[len(names)-1], backupPrefix), backupSuffix)
		if last, err := time.Parse(backupLayout, stamp); err == nil && now.Sub(last) < backupEvery {
			return Backup{}, nil
		}
	}
	items, without, err := l.everything()
	if err != nil || len(items) == 0 {
		return Backup{Without: without}, err
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return Backup{}, fmt.Errorf("make the backup folder: %w", err)
	}
	name := backupPrefix + now.Format(backupLayout) + backupSuffix
	if err := pack(dir, name, items); err != nil {
		return Backup{}, fmt.Errorf("back up your library: %w", err)
	}
	made := Backup{Path: filepath.Join(dir, name), Without: without}
	var errs []error
	for _, old := range names[:max(0, len(names)+1-keepBackups)] {
		errs = append(errs, os.Remove(filepath.Join(dir, old)))
	}
	if err := errors.Join(errs...); err != nil {
		return made, fmt.Errorf("remove an old backup of your library: %w", err)
	}
	return made, nil
}

// backups are the names of those in dir, the oldest first.
func backups(dir string) ([]string, error) {
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("list your library's backups: %w", err)
	}
	var names []string
	for _, f := range files {
		if n := f.Name(); strings.HasPrefix(n, backupPrefix) && strings.HasSuffix(n, backupSuffix) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names, nil
}

// everything is each item with its text, and how many files attn doesn't read.
func (l *Library) everything() (items []model.LibraryText, without int, err error) {
	listed, err := l.List("")
	if err != nil {
		return nil, 0, err
	}
	for _, it := range listed.Items {
		if it.Problem != "" {
			without++
			continue
		}
		switch whole, err := l.Read(it.Kind, it.Name); {
		case errors.Is(err, ErrNotFound): // removed since it was listed
		case err != nil:
			without++
		default:
			items = append(items, whole)
		}
	}
	return items, without, nil
}

// pack writes items to name in dir, under a temporary name first, so a backup
// there is always whole.
func pack(dir, name string, items []model.LibraryText) error {
	f, err := os.OpenFile(filepath.Join(dir, ".library.tar.gz.tmp"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return err
	}
	err = archive(f, items)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return nil
}

func archive(w io.Writer, items []model.LibraryText) error {
	zipped := gzip.NewWriter(w)
	files := tar.NewWriter(zipped)
	for _, it := range items {
		h := &tar.Header{Name: path.Join("library", fileOf(it.Kind, it.Name)), Mode: fileMode, Size: int64(len(it.Text)), ModTime: it.ChangedAt}
		if err := files.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.WriteString(files, it.Text); err != nil {
			return err
		}
	}
	return errors.Join(files.Close(), zipped.Close())
}
