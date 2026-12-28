// Package executable identifies the file an attn binary runs: the path it
// started as, and that path's device and inode. Clients tell builds apart
// by it. Each attn inspects only its own file and files on disk, never
// another process.
package executable

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
)

// Path is the path this process was started by, a link to attn kept as one: an
// upgrade changes what the link leads to, so what is told this path runs the
// new build. Linux names only the file a process runs, links resolved.
func Path() (string, error) { return started() }

// started is worked out as attn starts, before an upgrade can change what its
// path leads to.
var started = func() func() (string, error) {
	path, err := os.Executable()
	if err == nil && runtime.GOOS == "linux" {
		path = asStarted(path, os.Args[0], exec.LookPath)
	}
	return func() (string, error) { return path, err }
}()

// asStarted is the path of file as arg0, its command's first word, or attn on
// PATH leads to it, else file.
func asStarted(file, arg0 string, lookPath func(string) (string, error)) string {
	is, err := os.Stat(file)
	if err != nil {
		return file
	}
	for _, name := range []string{arg0, "attn"} {
		found, err := lookPath(name)
		if err != nil {
			continue
		}
		if found, err = filepath.Abs(found); err != nil {
			continue
		}
		if at, err := os.Stat(found); err == nil && os.SameFile(is, at) {
			return found
		}
	}
	return file
}

// Self is the file this process runs, as its path leads now.
func Self() (model.Executable, error) {
	path, err := Path()
	if err != nil {
		return model.Executable{}, fmt.Errorf("find the attn binary: %w", err)
	}
	return At(path)
}

// At is the file path leads to now. A path that leads nowhere is returned
// unknown, with the error.
func At(path string) (model.Executable, error) {
	exe := model.Executable{Path: path}
	info, err := os.Stat(path)
	if err != nil {
		return exe, fmt.Errorf("identify the attn binary: %w", err)
	}
	dev, ino, ok := platform.FileID(info)
	if !ok {
		return exe, fmt.Errorf("identify the attn binary %s: no device and inode", path)
	}
	if dev > 1<<63-1 {
		return exe, fmt.Errorf("identify the attn binary %s: device %d is out of range", path, dev)
	}
	exe.Device, exe.Inode = int64(dev), ino
	return exe, nil
}

// TemporaryDir is the temporary directory ($TMPDIR, or /tmp, which macOS
// empties at boot) or Go build cache that path lives under, or "" when it
// lives in none. go run builds in one, and deletes the build as it exits.
func TemporaryDir(path string) string {
	dirs := []string{os.TempDir(), "/tmp"}
	switch cache := os.Getenv("GOCACHE"); {
	case cache != "" && cache != "off":
		dirs = append(dirs, cache)
	case cache == "":
		if user, err := os.UserCacheDir(); err == nil {
			dirs = append(dirs, filepath.Join(user, "go-build"))
		}
	}
	for _, dir := range dirs {
		if within(path, dir) {
			return dir
		}
	}
	return ""
}

// within reports whether path lies under dir, however either is spelled
// through symlinks (/var is /private/var on macOS).
func within(path, dir string) bool {
	rel, err := filepath.Rel(resolve(dir), resolve(filepath.Dir(path)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolve returns path with the symlinks of its longest existing prefix
// resolved.
func resolve(path string) string {
	path, rest := filepath.Clean(path), ""
	for {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest)
		}
		rest, path = filepath.Join(filepath.Base(path), rest), parent
	}
}
