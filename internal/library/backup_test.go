package library

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// unpacked is a backup's files, by name.
func unpacked(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zipped, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for files := tar.NewReader(zipped); ; {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(files)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = string(b)
	}
}

func TestDailyBackup(t *testing.T) {
	l, dir := opened(t)
	now := testNow
	l.now = func() time.Time { return now }
	to := filepath.Join(filepath.Dir(dir), "backups")
	daily := func() Backup {
		t.Helper()
		b, err := l.DailyBackup(to)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if b := daily(); b.Path != "" {
		t.Errorf("an empty library's: %+v", b)
	}
	put(t, dir, "rules/scope.md", "# Scope\n")
	put(t, dir, "notes/proof.md", "a note")
	put(t, dir, "notes/long.md", strings.Repeat("a", MaxBytes+1))
	put(t, dir, ".removed/rules/old.md", "x")
	put(t, to, "attn-20261201T000000Z-daily.db", "not the library's")

	first := daily()
	if filepath.Base(first.Path) != "library-20261229T093000Z-daily.tar.gz" || first.Without != 1 {
		t.Errorf("the first: %+v", first)
	}
	if got := unpacked(t, first.Path); len(got) != 2 || got["library/rules/scope.md"] != "# Scope\n" || got["library/notes/proof.md"] != "a note" {
		t.Errorf("it holds %q", got)
	}
	if info, err := os.Stat(first.Path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("its mode: %v, %v", info.Mode(), err)
	}
	now = now.Add(23 * time.Hour)
	if b := daily(); b.Path != "" {
		t.Errorf("under a day later: %+v", b)
	}
	for range 9 {
		now = now.Add(24 * time.Hour)
		if b := daily(); b.Path == "" {
			t.Error("none a day later")
		}
	}
	kept, err := backups(to)
	if err != nil || len(kept) != 7 || kept[6] != "library-20270108T083000Z-daily.tar.gz" {
		t.Errorf("kept %q, %v", kept, err)
	}

	// An emptied library's old backups stay.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if b := daily(); b.Path != "" {
		t.Errorf("once emptied: %+v", b)
	}
	files, err := os.ReadDir(to)
	if err != nil || len(files) != 8 || !slices.ContainsFunc(files, func(f os.DirEntry) bool { return strings.HasPrefix(f.Name(), "attn-") }) {
		t.Errorf("the folder holds %v, %v", files, err)
	}
}
