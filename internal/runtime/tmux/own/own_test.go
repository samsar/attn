package own

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Each tmux in the repo, which only a Linux build embeds, is what its
// recorded SHA-256 says, a static executable for its architecture, and of
// the version attn says it is.
func TestEachTmuxIsWhatItSays(t *testing.T) {
	for arch, machine := range map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64} {
		t.Run(arch, func(t *testing.T) {
			b := inRepo(t, arch)
			z, err := gzip.NewReader(bytes.NewReader(b.Gzip))
			if err != nil {
				t.Fatal(err)
			}
			exe, err := io.ReadAll(z)
			if err != nil {
				t.Fatal(err)
			}
			if h := sha256.Sum256(exe); hex.EncodeToString(h[:]) != b.SHA256 {
				t.Errorf("it hashes to %x, not the %s recorded", h, b.SHA256)
			}
			f, err := elf.NewFile(bytes.NewReader(exe))
			if err != nil {
				t.Fatal(err)
			}
			if f.Machine != machine || f.Class != elf.ELFCLASS64 {
				t.Errorf("built for %v (%v), want %v", f.Machine, f.Class, machine)
			}
			if slices.ContainsFunc(f.Progs, func(p *elf.Prog) bool { return p.Type == elf.PT_INTERP }) {
				t.Error("it asks for a dynamic loader")
			}
			if libs, err := f.ImportedLibraries(); err != nil || len(libs) > 0 {
				t.Errorf("it needs %q (%v)", libs, err)
			}
			if !bytes.Contains(exe, []byte("\x00"+version+"\x00")) {
				t.Errorf("it doesn't say it is %s", version)
			}
		})
	}
}

// The licences that go with each release are those of the tmux it carries.
func TestLicensesNameTheVersion(t *testing.T) {
	b, err := os.ReadFile("LICENSES-tmux.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\ntmux "+version+": https://github.com/tmux/tmux\n") {
		t.Errorf("LICENSES-tmux.txt isn't tmux %s's", version)
	}
}

// inRepo is arch's tmux as the repo holds it.
func inRepo(t *testing.T, arch string) Tmux {
	t.Helper()
	gz, err := os.ReadFile("linux-" + arch + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile("linux-" + arch + ".sha256")
	if err != nil {
		t.Fatal(err)
	}
	return Tmux{Version: version, SHA256: strings.TrimSpace(string(sum)), Gzip: gz}
}

// The Linux builds carry theirs, which runs; the Mac's carries none.
func TestEmbedded(t *testing.T) {
	b, ok := Embedded()
	if carries := runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64"); ok != carries {
		t.Fatalf("Embedded = %v on %s/%s", ok, runtime.GOOS, runtime.GOARCH)
	}
	if !ok {
		return
	}
	if want := inRepo(t, runtime.GOARCH); b.SHA256 != want.SHA256 || !bytes.Equal(b.Gzip, want.Gzip) {
		t.Errorf("it carries %s, not the repo's %s", b.SHA256, want.SHA256)
	}
	path, err := b.Unpack(filepath.Join(t.TempDir(), "own"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), path, "-V").Output(); err != nil || string(out) != "tmux "+version+"\n" {
		t.Errorf("tmux -V: %q, %v", out, err)
	}
}

// fake is a tmux of version, a script that holds says.
func fake(t *testing.T, version, says string) Tmux {
	t.Helper()
	exe := []byte("#!/bin/sh\necho " + says + "\n")
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if _, err := z.Write(exe); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(exe)
	return Tmux{Version: version, SHA256: hex.EncodeToString(h[:]), Gzip: b.Bytes()}
}

// Unpack puts the executable in a folder named by its version and hash,
// for its user alone, and uses one already there; one of other bytes, that
// can't be run or that is no file of its own is replaced, and a process
// running it keeps its own.
func TestUnpack(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "own")
	b := fake(t, "3.8a", "mine")
	path, err := b.Unpack(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "3.8a-"+b.SHA256[:12], "tmux"); path != want {
		t.Errorf("unpacked at %s, want %s", path, want)
	}
	for p, mode := range map[string]fs.FileMode{path: 0o700, filepath.Dir(path): 0o700 | fs.ModeDir, dir: 0o700 | fs.ModeDir} {
		if info, err := os.Stat(p); err != nil || info.Mode() != mode {
			t.Errorf("%s is %v (%v), want %v", p, info.Mode(), err, mode)
		}
	}
	first, aside := stat(t, path), filepath.Join(t.TempDir(), "tmux")
	if again, err := b.Unpack(dir); err != nil || again != path || !os.SameFile(first, stat(t, path)) {
		t.Errorf("unpacked again, at %s: %v", again, err)
	}
	for name, spoil := range map[string]func() error{
		"other bytes": func() error { return os.WriteFile(path, []byte("#!/bin/sh\necho not mine\n"), 0o700) },
		"cut short":   func() error { return os.Truncate(path, 4) },
		"not to run":  func() error { return os.Chmod(path, 0o600) },
		// The file before goes aside, not away: the next one could get its inode,
		// by which it would seem to be the same file.
		"a FIFO": func() error { return errors.Join(os.Rename(path, aside), unix.Mkfifo(path, 0o700)) },
		"a link to the same bytes": func() error {
			return errors.Join(os.Rename(path, aside), os.Symlink(aside, path))
		},
	} {
		before := stat(t, path)
		if err := spoil(); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Unpack(dir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if info := stat(t, path); !b.is(path) || !info.Mode().IsRegular() || os.SameFile(before, info) {
			t.Errorf("%s: it was left, or written over in place", name)
		}
	}
	if left := parts(t, dir); len(left) > 0 {
		t.Errorf("it left %q", left)
	}
}

// What doesn't hash to what attn carries is never put in place, and
// neither is anything where the home isn't there.
func TestUnpackRefuses(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "own")
	b := fake(t, "3.8a", "mine")
	b.SHA256 = strings.Repeat("0", 64)
	if path, err := b.Unpack(dir); err == nil || !strings.Contains(err.Error(), "not "+b.SHA256[:12]) {
		t.Errorf("unpacked at %q: %v", path, err)
	}
	if _, err := os.Stat(filepath.Join(dir, b.name(), "tmux")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("it is in place: %v", err)
	}
	if left := parts(t, dir); len(left) > 0 {
		t.Errorf("it left %q", left)
	}
	full := filepath.Join(t.TempDir(), "own")
	b = fake(t, "3.8a", "mine")
	if err := os.MkdirAll(filepath.Join(full, b.name()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Unpack(full); !errors.Is(err, fs.ErrPermission) || err.Error() != "open "+full+": permission denied" {
		t.Errorf("where it can't write: %v", err)
	}
	if err := os.Chmod(full, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, b.name(), "tmux"), 0o700); err != nil {
		t.Fatal(err)
	}
	if path, err := b.Unpack(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("a folder in its place: unpacked at %q: %v", path, err)
	}
	if left := parts(t, dir); len(left) > 0 {
		t.Errorf("a folder in its place: it left %q", left)
	}
	gone := filepath.Join(t.TempDir(), "home", "own")
	if _, err := fake(t, "3.8a", "mine").Unpack(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without a home: %v", err)
	}
}

// Prune removes the tmuxes nothing needs, and an old unpacking's leavings,
// never the one kept, one a process runs, or one being unpacked.
func TestPrune(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "own")
	unpacked := map[string]string{}
	for _, v := range []string{"3.8a", "3.9", "3.9a", "4.0"} {
		path, err := fake(t, v, v).Unpack(dir)
		if err != nil {
			t.Fatal(err)
		}
		unpacked[v] = path
	}
	old, recent := filepath.Join(dir, partPrefix+"1"), filepath.Join(dir, partPrefix+"2")
	for _, p := range []string{old, recent} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, time.Time{}, time.Now().Add(-2*stalePart)); err != nil {
		t.Fatal(err)
	}
	Prune(dir, unpacked["4.0"], func() map[int][]string {
		return map[int][]string{7: {"/run/rosetta/rosetta", unpacked["3.8a"]}, 8: {"/usr/bin/tmux"}}
	})
	for path, kept := range map[string]bool{unpacked["3.8a"]: true, unpacked["3.9"]: false, unpacked["3.9a"]: false, unpacked["4.0"]: true, old: false, recent: true} {
		if _, err := os.Stat(path); (err == nil) != kept {
			t.Errorf("%s: %v, kept should be %v", path, err, kept)
		}
	}
	// With the system's in use, none of attn's own is kept.
	Prune(dir, "/usr/bin/tmux", func() map[int][]string { return nil })
	if left, err := os.ReadDir(dir); err != nil || len(left) != 1 || left[0].Name() != filepath.Base(recent) {
		t.Errorf("left %v, %v", left, err)
	}
}

func stat(t *testing.T, path string) fs.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

// parts lists the files in dir of an unpacking under way or cut off.
func parts(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, partPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}
