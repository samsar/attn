package model

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Build identifies an attn binary. Version is git describe, which two
// dirty builds of one commit share; the executable tells those apart.
type Build struct {
	Version    string     `json:"version"`
	Commit     string     `json:"commit,omitempty"`
	Executable Executable `json:"executable"`
}

// Same reports whether b and o are one build: the same file when both know
// theirs, else the same version and commit.
func (b Build) Same(o Build) bool {
	if b.Executable.Known() && o.Executable.Known() {
		return b.Executable.SameFile(o.Executable)
	}
	return b.Version == o.Version && b.Commit == o.Commit
}

// BuildHeader carries every attn client's build. The daemon remembers
// builds other than its own, so attn status can name a client (such as an
// attn mcp) left running an older build.
const BuildHeader = "X-Attn-Build"

// MaxBuildHeader bounds the header; anything longer is not from attn.
const MaxBuildHeader = 512

// buildWord matches a version or commit as the Makefile's ldflags set them.
var buildWord = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

// ErrBuildHeader is a malformed build header, which the daemon ignores.
var ErrBuildHeader = errors.New("not a build header")

// Header is b as BuildHeader carries it: version, commit, device, inode
// and the path-escaped path, so no field holds a space.
func (b Build) Header() string {
	return strings.Join([]string{
		b.Version, b.Commit,
		strconv.FormatInt(b.Executable.Device, 10), strconv.FormatUint(b.Executable.Inode, 10),
		url.PathEscape(b.Executable.Path),
	}, " ")
}

// ParseBuild reads a BuildHeader strictly; anything malformed is
// ErrBuildHeader.
func ParseBuild(h string) (Build, error) {
	if len(h) > MaxBuildHeader {
		return Build{}, ErrBuildHeader
	}
	f := strings.Split(h, " ")
	if len(f) != 5 || !buildWord.MatchString(f[0]) || !buildWord.MatchString(f[1]) {
		return Build{}, ErrBuildHeader
	}
	dev, derr := strconv.ParseInt(f[2], 10, 64)
	ino, ierr := strconv.ParseUint(f[3], 10, 64)
	path, perr := url.PathUnescape(f[4])
	if derr != nil || ierr != nil || perr != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return Build{}, fmt.Errorf("%w: %q", ErrBuildHeader, h)
	}
	return Build{Version: f[0], Commit: f[1], Executable: Executable{Path: path, Device: dev, Inode: ino}}, nil
}

// ClientBuild is a client heard from in the last hour on a build other
// than the daemon's (GET /v1/status). Older means a newer build has since
// replaced the file at its path with the daemon's.
type ClientBuild struct {
	Client      string    `json:"client"`
	Actor       string    `json:"actor,omitempty"`
	Version     string    `json:"version"`
	LastRequest time.Time `json:"last_request"`
	Older       bool      `json:"older"`
}
