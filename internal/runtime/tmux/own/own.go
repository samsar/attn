// Package own is attn's own tmux, for a Linux host whose system has none
// attn can start agents with: one static executable per architecture,
// built by Dockerfile (make tmux-linux) and carried by attn's Linux builds
// alone. LICENSES-tmux.txt holds the licences of what is in it.
package own

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// version is what the tmux this build carries says it is (tmux -V).
const version = "3.8a"

// fileName is the executable's name, by which the system's tools, and
// attn, know a process as tmux.
const fileName = "tmux"

// partPrefix begins the name of a file being unpacked; one older than
// stalePart was cut off.
const (
	partPrefix = ".unpacking-"
	stalePart  = time.Hour
)

// Tmux is a tmux attn carries: its version, its executable's SHA-256, and
// the executable, gzipped.
type Tmux struct {
	Version, SHA256 string
	Gzip            []byte
}

// Embedded is the tmux this build carries; false where it carries none, as
// the Mac's doesn't.
func Embedded() (Tmux, bool) {
	if len(gzipped) == 0 {
		return Tmux{}, false
	}
	return Tmux{Version: version, SHA256: strings.TrimSpace(sum), Gzip: gzipped}, true
}

// Unpack puts t under dir, in a folder named by its version and hash, and
// returns the executable's path. One already there is used as it is only
// where its hash is right; any other is replaced whole, which leaves a
// process that runs it as it was. dir's parent must be there.
func (t Tmux) Unpack(dir string) (string, error) {
	folder := filepath.Join(dir, t.name())
	for _, d := range []string{dir, folder} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	path := filepath.Join(folder, fileName)
	if t.is(path) {
		return path, nil
	}
	part, err := t.write(dir)
	if err != nil {
		// Where it was being unpacked, not the part's name, another each time.
		if e, ok := errors.AsType[*fs.PathError](err); ok {
			e.Path = dir
		}
		return "", err
	}
	if err := os.Rename(part, path); err != nil {
		return "", errors.Join(err, os.Remove(part))
	}
	return path, nil
}

func (t Tmux) name() string { return t.Version + "-" + t.SHA256[:12] }

// is reports whether the file at path is t's executable, and may be run.
// Anything but a file of its own isn't, a link to one included, and is left
// unopened: opening a FIFO waits for a writer.
func (t Tmux) is(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o100 == 0 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == t.SHA256
}

// write unpacks t into a new file in dir, checked by its hash. It isn't
// synced: the hash is checked again each time attn chooses a tmux, so one a
// crash cut short is replaced.
func (t Tmux) write(dir string) (path string, err error) {
	z, err := gzip.NewReader(bytes.NewReader(t.Gzip))
	if err != nil {
		return "", err
	}
	// No process may start while the file is open for writing: it would hold
	// it open until it execs, and to run the file then fails (text file busy).
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	f, err := os.CreateTemp(dir, partPrefix+"*")
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, cerr := io.Copy(io.MultiWriter(f, h), z) //nolint:gosec // G110: what is unpacked is this build's own, of a size known as it was built
	err = errors.Join(cerr, f.Chmod(0o700), f.Close())
	if got := hex.EncodeToString(h.Sum(nil)); err == nil && got != t.SHA256 {
		err = fmt.Errorf("it hashes to %.12s…, not %.12s…", got, t.SHA256)
	}
	if err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}

// Prune removes the tmuxes unpacked under dir, and what an unpacking cut
// off left, but the one at keep and any that a process runs, as running
// lists them (platform.RunFiles). One it can't remove stays for the next
// call.
func Prune(dir, keep string, running func() map[int][]string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var old []string
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), partPrefix) {
			if info, err := e.Info(); err != nil || time.Since(info.ModTime()) < stalePart {
				continue
			}
		}
		if path != filepath.Dir(keep) {
			old = append(old, path)
		}
	}
	if len(old) == 0 {
		return
	}
	runs := map[string]bool{}
	for _, files := range running() {
		for _, f := range files {
			runs[filepath.Dir(f)] = true
		}
	}
	for _, path := range old {
		if !runs[path] {
			_ = os.RemoveAll(path) // what stays is tried again
		}
	}
}
