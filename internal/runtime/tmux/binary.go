package tmux

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/procutil"
	"github.com/samsar/attn/internal/runtime/tmux/own"
)

var (
	// ErrNotInstalled means no tmux on PATH or in Homebrew's locations, and
	// none of attn's own that runs.
	ErrNotInstalled = errors.New("tmux isn't installed")
	// ErrTooOld means every tmux found is older than minVersion or has an
	// unreadable version, and none of attn's own that runs.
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
// minVersion or later of those on PATH, in its order, then Homebrew's;
// where none will do, attn's own, if this build carries one. Its
// ErrNotInstalled and ErrTooOld errors say how to fix the problem on this
// system, and why attn's own won't do either.
func (s *Server) Find(ctx context.Context) (Binary, error) {
	b, old, err := s.find(ctx)
	if err == nil {
		return b, nil
	}
	mine := s.ownTmux(ctx, old, err)
	switch {
	case mine == nil:
		return Binary{}, err
	case mine.Why != "":
		return Binary{}, fmt.Errorf("%w; attn's own, %s, %s", err, mine.Version, mine.Why)
	}
	return Binary{Path: mine.Path, Version: mine.Version}, nil
}

// Survey says what the server makes of the tmux it would run, as a node's
// handshake carries it: its version, and, for attn's own, what is wrong
// with the system's; else the first found too old, when every one is, and
// why attn can't start agents with it, or with its own.
func (s *Server) Survey(ctx context.Context) model.HostTmux {
	b, old, err := s.find(ctx)
	if err == nil {
		return model.HostTmux{Version: b.Version.Name, Starts: true}
	}
	mine := s.ownTmux(ctx, old, err)
	if mine != nil && mine.Why == "" {
		return model.HostTmux{Version: mine.Version.Name, Starts: true, Own: mine.Own}
	}
	t := model.HostTmux{Version: old.Version.Name}
	switch {
	case errors.Is(err, ErrTooOld) && t.Version != "":
		t.Why = fmt.Sprintf("too old for attn to start agents (%s or later)", minVersion)
	case errors.Is(err, ErrNotInstalled):
		t.Why = fmt.Sprintf("not installed: attn starts agents in tmux %s or later", minVersion)
	case mine != nil:
		// In short, which leaves room for why attn's own won't do; the doctor
		// says each in full.
		t.Why = mine.Own
	default:
		t.Why = err.Error()
	}
	if mine != nil {
		t.Why += "; attn's own, " + mine.Version.Name + ", " + mine.Why
	}
	return t
}

// Candidate is a tmux the server may run: its path, its version (zero
// where it couldn't tell), and why attn starts no agents with it, if so.
// Own, set for attn's own alone, is what is wrong with the system's: the
// system's 3.4 is too old.
type Candidate struct {
	Path    string
	Version Version
	Why     string
	Own     string
}

// ownTmux is attn's own tmux, unpacked, checked and asked its version as
// any other, or why it can't run; nil where this build carries none. old
// and err are find's, which found no other that will do.
func (s *Server) ownTmux(ctx context.Context, old Binary, err error) *Candidate {
	t, ok := s.opts.Own()
	if !ok {
		return nil
	}
	c := &Candidate{Version: Version{Name: t.Version}}
	switch {
	case old.Version.Name != "":
		c.Own = "the system's " + old.Version.Name + " is too old"
	case errors.Is(err, ErrNotInstalled):
		c.Own = "the system has none"
	case errors.Is(err, ErrTooOld):
		c.Own = "attn doesn't know the system's version"
	default:
		c.Own = "the system's can't run"
	}
	if c.Path, err = s.unpackOwn(t); err != nil {
		c.Why = "can't be unpacked: " + causeFirst(err)
		return c
	}
	b, tooOld, err := s.inspect(ctx, c.Path)
	switch {
	case errors.Is(err, fs.ErrPermission):
		c.Why = "can't run: the system runs no program from " + s.dir + " (is it mounted noexec?)"
	case err != nil:
		c.Why = "can't run: " + err.Error()
	case tooOld != "":
		c.Why = "can't run: it " + strings.TrimPrefix(tooOld, c.Path+" ")
	default:
		c.Version = b.Version
	}
	return c
}

// causeFirst is err as its cause, then the one file it names: no space left
// on device (write /home/dev/.attn/…). So the cause outlives the cut a
// host's words may get on their way to the Mac, however long the path.
func causeFirst(err error) string {
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		return fmt.Sprintf("%v (%s %s)", e.Err, e.Op, e.Path)
	}
	if e, ok := errors.AsType[*os.LinkError](err); ok {
		return fmt.Sprintf("%v (%s %s)", e.Err, e.Op, e.New)
	}
	return err.Error()
}

// unpackOwn puts t in the server's directory, which it makes where the
// home is there, and returns its path, links resolved as any other's.
func (s *Server) unpackOwn(t own.Tmux) (string, error) {
	if err := os.Mkdir(s.dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	path, err := t.Unpack(s.ownDir())
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// Candidates lists each tmux Find tries, in its order, links resolved and
// each once, with its version or why attn starts no agents with it:
// attn's own last, and only where none before it will do.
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
			c.Why = cantAsk(resolved, err).Error()
		}
		out = append(out, c)
	}
	if _, old, err := s.find(ctx); err != nil {
		if c := s.ownTmux(ctx, old, err); c != nil {
			out = append(out, *c)
		}
	}
	return out
}

// OnPath lists each file named file in the directories of list, a PATH,
// that may be run, in its order, as Options.LookPaths takes them.
func OnPath(list, file string) []string { return onPath(list, file) }

// find is Find without attn's own, also returning the first tmux found too
// old.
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
			err = cantAsk(resolved, err)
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

// cantAsk is err, which inspect failed with, naming the tmux at path.
func cantAsk(path string, err error) error { return fmt.Errorf("ask %s its version: %w", path, err) }

// inspect runs tmux -V at path. tooOld is set when the version is below
// minVersion or unreadable; b then holds what it read. An error leaves path
// to the caller, which a start that failed would name twice more.
func (s *Server) inspect(ctx context.Context, path string) (b Binary, tooOld string, err error) {
	out, err := s.opts.Run(ctx, procutil.Cmd{Path: path, Args: []string{"-V"}, Env: s.env, Timeout: commandTimeout, MaxStdout: 4 << 10, MaxStderr: 4 << 10})
	if err != nil {
		if e, ok := errors.AsType[*fs.PathError](err); ok {
			err = e.Err
		}
		return Binary{}, "", err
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
