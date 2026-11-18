package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
)

var (
	// ErrNotInstalled means no tmux on PATH or in Homebrew's locations.
	ErrNotInstalled = errors.New("tmux isn't installed")
	// ErrTooOld means every tmux found is older than minVersion or has an
	// unreadable version.
	ErrTooOld = errors.New("tmux is too old")
)

// minVersion is 3.5, the first tmux with extended keys as CSI u, which
// carry keys such as shift+enter to the agent.
var minVersion = Version{Major: 3, Minor: 5, Name: "3.5"}

// Version is a tmux release, as tmux -V names it: 3.8, 3.5a, next-3.9.
type Version struct {
	Major, Minor int
	Name         string
}

func (v Version) String() string { return v.Name }

func (v Version) atLeast(oldest Version) bool {
	return v.Major > oldest.Major || (v.Major == oldest.Major && v.Minor >= oldest.Minor)
}

// versionLine matches tmux -V: "tmux 3.8", "tmux 3.5a", or "tmux next-3.9"
// for a build from its main branch.
var versionLine = regexp.MustCompile(`^tmux ((?:next-)?(\d+)\.(\d+)[a-z]?)$`)

func parseVersion(out string) (Version, bool) {
	m := versionLine.FindStringSubmatch(strings.TrimSpace(out))
	if m == nil {
		return Version{}, false
	}
	major, errMajor := strconv.Atoi(m[2])
	minor, errMinor := strconv.Atoi(m[3])
	if errMajor != nil || errMinor != nil {
		return Version{}, false
	}
	return Version{Major: major, Minor: minor, Name: m[1]}, true
}

// Binary is a usable tmux. Path is resolved through symlinks, so for
// Homebrew it is the versioned one (/opt/homebrew/Cellar/tmux/3.8/bin/tmux).
type Binary struct {
	Path    string
	Version Version
}

// Find returns the tmux a new server would run: the first that is
// minVersion or later of those on PATH, in its order, then Homebrew's.
// Its ErrNotInstalled and ErrTooOld errors say how to fix the problem on
// this system.
func (s *Server) Find(ctx context.Context) (Binary, error) {
	b, _, err := s.find(ctx)
	return b, err
}

// Survey says what the server makes of the tmux it would run, as a node's
// handshake carries it: its version, or the first found too old when
// every one is, and why attn can't start agents with it.
func (s *Server) Survey(ctx context.Context) model.HostTmux {
	b, old, err := s.find(ctx)
	switch {
	case err == nil:
		return model.HostTmux{Version: b.Version.Name, Starts: true}
	case errors.Is(err, ErrTooOld) && old.Version.Name != "":
		return model.HostTmux{Version: old.Version.Name, Why: fmt.Sprintf("too old for attn to start agents (%s or later)", minVersion)}
	case errors.Is(err, ErrNotInstalled):
		return model.HostTmux{Why: fmt.Sprintf("not installed: attn starts agents in tmux %s or later", minVersion)}
	}
	return model.HostTmux{Why: err.Error()}
}

// Candidate is a tmux the server may run: its path, its version (zero
// where it couldn't tell), and why attn starts no agents with it, if so.
type Candidate struct {
	Path    string
	Version Version
	Why     string
}

// Candidates lists each tmux Find tries, in its order, links resolved and
// each once, with its version or why attn starts no agents with it.
func (s *Server) Candidates(ctx context.Context) []Candidate {
	var out []Candidate
	for _, path := range s.locate() {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			out = append(out, Candidate{Path: path, Why: err.Error()})
			continue
		}
		if slices.ContainsFunc(out, func(c Candidate) bool { return c.Path == resolved }) {
			continue
		}
		b, tooOld, err := s.inspect(ctx, resolved)
		c := Candidate{Path: resolved, Version: b.Version, Why: tooOld}
		if err != nil {
			c.Why = err.Error()
		}
		out = append(out, c)
	}
	return out
}

// OnPath lists each file named file in the directories of list, a PATH,
// that may be run, in its order, as Options.LookPaths takes them.
func OnPath(list, file string) []string { return onPath(list, file) }

// find is Find, also returning the first tmux found too old.
func (s *Server) find(ctx context.Context) (b, old Binary, err error) {
	paths := s.locate()
	if len(paths) == 0 {
		return Binary{}, Binary{}, fmt.Errorf("%w: attn runs agents in tmux %s or later; %s", ErrNotInstalled, minVersion, s.fix(nil))
	}
	// refused gives a reason per candidate, in order; failed holds the
	// candidates that couldn't be run at all.
	var refused []string
	var failed []error
	tried := map[string]bool{}
	for _, path := range paths {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			err = fmt.Errorf("resolve %s: %w", path, err)
			refused, failed = append(refused, err.Error()), append(failed, err)
			continue
		}
		if tried[resolved] {
			continue
		}
		tried[resolved] = true
		b, reason, err := s.inspect(ctx, resolved)
		switch {
		case err != nil:
			refused, failed = append(refused, err.Error()), append(failed, err)
		case reason != "":
			refused = append(refused, reason)
			if old.Path == "" && b.Version.Name != "" {
				old = b
			}
		default:
			return b, Binary{}, nil
		}
	}
	if len(failed) == len(refused) {
		return Binary{}, Binary{}, errors.Join(failed...)
	}
	return Binary{}, old, fmt.Errorf("%w: %s; attn needs %s or later: %s", ErrTooOld, strings.Join(refused, "; "), minVersion, s.fix(paths))
}

// fix says how to get a usable tmux, given the paths found too old:
// Homebrew where attn looks for it (macOS), else the system's packages.
func (s *Server) fix(tooOld []string) string {
	switch {
	case len(s.opts.Homebrew) == 0 && len(tooOld) == 0:
		return "install it from your system's packages"
	case len(s.opts.Homebrew) == 0:
		return "install a newer one from your system's packages, or put one on the login PATH, which attn tries in order"
	case slices.ContainsFunc(tooOld, func(p string) bool { return slices.Contains(s.opts.Homebrew, p) }):
		return "upgrade it with brew upgrade tmux"
	case len(tooOld) == 0:
		return "install it with brew install tmux"
	}
	return "install Homebrew's with brew install tmux"
}

// inspect runs tmux -V at path. tooOld is set when the version is below
// minVersion or unreadable; b then holds what it read.
func (s *Server) inspect(ctx context.Context, path string) (b Binary, tooOld string, err error) {
	out, err := s.opts.Run(ctx, procutil.Cmd{Path: path, Args: []string{"-V"}, Env: s.env, Timeout: commandTimeout, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
	if err != nil {
		return Binary{}, "", fmt.Errorf("ask %s its version: %w", path, err)
	}
	v, ok := parseVersion(string(out))
	switch {
	case !ok:
		return Binary{}, fmt.Sprintf("%s says it is %q, which isn't a version attn knows", path, strings.TrimSpace(string(out))), nil
	case !v.atLeast(minVersion):
		return Binary{Path: path, Version: v}, fmt.Sprintf("%s is tmux %s", path, v), nil
	}
	return Binary{Path: path, Version: v}, "", nil
}

// locate lists candidate tmux paths: each on PATH, in its order, then
// Homebrew's.
func (s *Server) locate() []string {
	var paths []string
	for _, path := range s.opts.LookPaths("tmux") {
		if abs, err := filepath.Abs(path); err == nil && !slices.Contains(paths, abs) {
			paths = append(paths, abs)
		}
	}
	for _, path := range s.opts.Homebrew {
		if info, err := os.Stat(path); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

// lookPaths lists each file named file on this process's PATH that may
// be run, in PATH's order: every one exec.LookPath would take, not only
// the first.
func lookPaths(file string) []string { return onPath(os.Getenv("PATH"), file) }

// onPath lists each file named file in the directories of list, a PATH,
// that may be run. A relative directory is skipped, as exec.LookPath
// refuses what one finds.
func onPath(list, file string) []string {
	var paths []string
	for _, dir := range filepath.SplitList(list) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if path, err := exec.LookPath(filepath.Join(dir, file)); err == nil {
			paths = append(paths, path)
		}
	}
	return paths
}
