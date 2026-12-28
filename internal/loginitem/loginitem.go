// Package loginitem is what a system's own keeper of a user's programs, launchd on
// macOS and systemd on Linux, is told of the attn daemon, and says of it.
package loginitem

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/executable"
)

// Spec is what starts at login: `attn daemon` for a home.
type Spec struct {
	// Program is the attn binary's absolute path as installed, not
	// resolved through symlinks, so an upgrade behind one needs nothing
	// written again.
	Program string
	Home    string
	// Log receives the daemon's output, its JSON log.
	Log string
	// Dirs are the absolute folders the daemon's PATH starts with, each once:
	// the keeper's own PATH wouldn't find ~/.local/bin, where Claude's installer
	// puts it, nor where else your harnesses are.
	Dirs []string
	// Env is what else the daemon's environment holds, in order.
	Env []Var
}

// Var is an environment variable.
type Var struct{ Name, Value string }

// Path is the daemon's PATH: spec's Dirs then system's, a folder in both where
// it first is.
func (s Spec) Path(system string) string {
	var out []string
	for _, dir := range slices.Concat(s.Dirs, strings.Split(system, ":")) {
		if !slices.Contains(out, dir) {
			out = append(out, dir)
		}
	}
	return strings.Join(out, ":")
}

// Check refuses what keeper (the launchd agent, the systemd service) couldn't
// run for long: relative paths, which it has no useful directory to resolve
// from, and a program in a temporary place (go run builds in one), gone by the
// next login.
func (s Spec) Check(keeper string) error {
	if !filepath.IsAbs(s.Program) {
		return fmt.Errorf("%s needs the daemon's absolute path, not %q", keeper, s.Program)
	}
	for _, dir := range s.Dirs {
		if !filepath.IsAbs(dir) || strings.Contains(dir, ":") {
			return fmt.Errorf("%s's PATH can't hold %q: it takes absolute folders without a colon", keeper, dir)
		}
	}
	if dir := executable.TemporaryDir(s.Program); dir != "" {
		return fmt.Errorf("%s is a temporary build under %s, gone by the next login; "+
			"install attn where it stays (make build puts it in ./bin) and run its daemon install", s.Program, dir)
	}
	return nil
}

// Job is the keeper's view of the daemon.
type Job struct {
	// Loaded says it starts the daemon at login.
	Loaded bool
	// PID is the daemon it runs, or 0 when none runs (as after it exited 0).
	PID int
}

// ErrNoSession means there is nothing to keep the daemon: no desktop login
// session for launchd, or no systemd that answers this user.
var ErrNoSession = errors.New("nothing here starts programs at login for this user")

// Ours fails, with ErrNoSession, where the login item the keeper has under a
// home's name was made from another file than own, "" where it doesn't say:
// with another home folder (HOME) the same user has an attn of the same name,
// which isn't this one's to stop or replace.
func Ours(from, own string) error {
	if from == "" || filepath.Clean(from) == filepath.Clean(own) || same(from, own) || same(filepath.Dir(from), filepath.Dir(own)) {
		return nil
	}
	return fmt.Errorf("%w: the attn that starts at login is another home folder's (%s)", ErrNoSession, from)
}

func same(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}
