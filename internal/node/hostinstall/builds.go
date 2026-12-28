package hostinstall

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/samsar/attn/internal/node/wire"
	"github.com/samsar/attn/internal/platform"
)

// Arches are the architectures attn has Linux builds for, as Go names
// them.
var Arches = []string{"amd64", "arm64"}

var (
	// ErrNoBuild means there is no Linux build beside this attn for a
	// host's architecture.
	ErrNoBuild = errors.New("no Linux build of attn for it beside this attn")
	// ErrBuildChanged means the Linux build was replaced since it was
	// found: attn pushes only the file it found as it started. This
	// package returns it as a *BuildChangedError, which names the build.
	ErrBuildChanged = errors.New("the Linux build changed since attn found it")
)

// BuildChangedError is ErrBuildChanged for the build at Path, saying how
// it changed.
type BuildChangedError struct{ Path, How string }

func (e *BuildChangedError) Error() string {
	return ErrBuildChanged.Error() + ": " + e.Path + " " + e.How
}

func (*BuildChangedError) Is(target error) bool { return target == ErrBuildChanged }

// Build is a Linux build of attn beside this one, as it was found: its
// file, identity and SHA-256 then.
type Build struct {
	Arch string
	Path string
	Hash string
	Size int64
	// dev, ino and mod identify the file found: an inode freed is soon
	// reused on Linux, so its modification time goes with it.
	dev, ino uint64
	mod      time.Time
}

// Name is the build's directory on a host: its hash's first 16 hex.
func (b Build) Name() string { return b.Hash[:16] }

// Short is how the build is shown: its hash's first 16 hex and an
// ellipsis.
func (b Build) Short() string { return b.Name() + "…" }

// Builds are the Linux builds found, by architecture, and where they were
// looked for.
type Builds struct {
	Dir string
	By  map[string]Build
}

// FindBuilds finds attn-linux-<arch> beside exe, its symlinks resolved,
// hashing each now. On Linux exe itself is its architecture's, where none is
// beside it. A missing one is left out.
func FindBuilds(exe string) (Builds, error) {
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return Builds{}, fmt.Errorf("find this attn's file: %w", err)
	}
	bs := Builds{Dir: filepath.Dir(resolved), By: map[string]Build{}}
	for _, arch := range Arches {
		b, err := findBuild(filepath.Join(bs.Dir, "attn-linux-"+arch), arch)
		if errors.Is(err, fs.ErrNotExist) && runtime.GOOS == "linux" && arch == runtime.GOARCH {
			b, err = findBuild(resolved, arch)
		}
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return Builds{}, err
		default:
			bs.By[arch] = b
		}
	}
	return bs, nil
}

// For returns the build for arch, or why there is none.
func (bs Builds) For(arch string) (Build, error) {
	if b, ok := bs.By[arch]; ok {
		return b, nil
	}
	return Build{}, fmt.Errorf("%w (%s): make build writes %s", ErrNoBuild, arch, filepath.Join(bs.Dir, "attn-linux-"+arch))
}

func findBuild(path, arch string) (Build, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Build{}, err
	}
	dev, ino, ok := platform.FileID(info)
	if !ok {
		return Build{}, fmt.Errorf("identify %s: no device and inode", path)
	}
	hash, err := wire.HashFile(path)
	if err != nil {
		return Build{}, err
	}
	return Build{Arch: arch, Path: path, Hash: hash, Size: info.Size(), dev: dev, ino: ino, mod: info.ModTime()}, nil
}

// open opens b's file for a push, refusing one that is no longer the file
// found, or of another commit than this attn where both record one.
func (b Build) open(self string) (*os.File, error) {
	f, err := os.Open(b.Path)
	if err != nil {
		return nil, fmt.Errorf("open the Linux build: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open the Linux build: %w", err), f.Close())
	}
	if dev, ino, ok := platform.FileID(info); !ok || dev != b.dev || ino != b.ino || info.Size() != b.Size || !info.ModTime().Equal(b.mod) {
		return nil, errors.Join(&BuildChangedError{Path: b.Path, How: "is another file now"}, f.Close())
	}
	if theirs := revisionOf(b.Path); self != "" && theirs != "" && theirs != self {
		return nil, errors.Join(fmt.Errorf("%s is of commit %s, and this attn of %s: make build writes both", b.Path, short(theirs), short(self)), f.Close())
	}
	return f, nil
}

// SelfRevision is the commit this attn was built from, "" where its build
// recorded none.
func SelfRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return revision(info)
}

// revisionOf is the commit the build at path records, "" for none.
func revisionOf(path string) string {
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	return revision(info)
}

func revision(info *debug.BuildInfo) string {
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return s.Value
		}
	}
	return ""
}

func short(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}
