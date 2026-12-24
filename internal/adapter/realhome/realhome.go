// Package realhome keeps attn's tests out of the folders of the person who runs
// them: it tells when an environment has attn find a harness's things where
// theirs are. Only tests, and the attn that the end-to-end tests build, use it.
//
// It is there for a mistake in a test, not for one that means to get past it. It
// doesn't know a folder by macOS's other name for it (/System/Volumes/Data/…),
// nor that a host's node passes over a CODEX_HOME that isn't an absolute path;
// and where the system has no account for the user, it refuses every folder.
package realhome

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"

	"github.com/samsar/attn/internal/adapter"
	"github.com/samsar/attn/internal/adapter/opencode"
	"github.com/samsar/attn/internal/config"
	"github.com/samsar/attn/internal/harness"
	"github.com/samsar/attn/internal/model"
)

// YoursEnv lists folders that are yours beside those in your home: where your
// environment had each harness's things before the tests moved them
// (adaptertest.Elsewhere). The attn that the tests run goes by it too. The tests
// of what is refused give it a stand-in's (Yours), and never come near yours.
const YoursEnv = "ATTN_TEST_YOURS"

// ErrYours: a folder of a harness's is that of whoever runs the tests.
var ErrYours = errors.New("is your own")

// Check returns ErrYours, wrapped, for each harness whose things attn finds, by
// getenv, where yours are: in the home the system has for the user this process
// runs as, whatever HOME says, or in a folder that YoursEnv lists.
func Check(getenv func(string) string) error {
	all, err := yours()
	if err != nil {
		return err
	}
	var found []error
	for _, k := range adapter.Kinds {
		for _, path := range places(k, getenv) {
			if err := within(all, k.ID, path); err != nil {
				found = append(found, err)
			}
		}
	}
	return errors.Join(found...)
}

// CheckPath is Check for one path of harness id's.
func CheckPath(id, path string) error {
	all, err := yours()
	if err != nil {
		return err
	}
	return within(all, id, path)
}

// yours are the folders that are yours.
func yours() ([]folder, error) {
	me, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("find whose home not to touch: %w", err)
	}
	return folders(append(filepath.SplitList(Yours(InHome(me.HomeDir))), filepath.SplitList(os.Getenv(YoursEnv))...)), nil
}

// Yours is YoursEnv's value for an environment whose folders are yours: those it
// lists already, those its variables name, and those in its HOME all the same.
func Yours(getenv func(string) string) string {
	all := filepath.SplitList(getenv(YoursEnv))
	for _, k := range adapter.Kinds {
		all = slices.Concat(all, places(k, getenv), places(k, InHome(getenv("HOME"))))
	}
	return strings.Join(all, string(filepath.ListSeparator))
}

// InHome is an environment that has home as its HOME, and no more.
func InHome(home string) func(string) string {
	return func(name string) string {
		if name == "HOME" {
			return home
		}
		return ""
	}
}

// places is each folder and file of k's that attn reads or writes, by getenv.
func places(k harness.Kind, getenv func(string) string) []string {
	home := getenv("HOME")
	var out []string
	if in := (config.Harnesses{}).Install(k.ID, getenv, home); in.Home != "" {
		out = append(out, in.Home)
	}
	if db := opencode.DatabasePath(getenv, home); k.ID == opencode.ID && db != "" {
		if !filepath.IsAbs(getenv(opencode.DatabaseEnv)) { // its folder is OpenCode's own
			out = append(out, filepath.Dir(db))
		}
		out = append(out, db)
	}
	return append(out, k.Hooks.In(harness.Place{Getenv: getenv, UserHome: home}))
}

// folder is one that is yours, or a file; at is where its links lead.
type folder struct{ path, at string }

// folders are those at paths, each once, but for what names no place by itself.
func folders(paths []string) []folder {
	var out []folder
	for _, path := range paths {
		if filepath.IsAbs(path) && !slices.ContainsFunc(out, func(f folder) bool { return f.path == path }) {
			out = append(out, folder{path, resolve(path, maxLinks)})
		}
	}
	return out
}

// within returns ErrYours where path is one of yours or below it, whichever
// harness's: one harness's setting can name another's folder.
func within(yours []folder, id, path string) error {
	at := resolve(path, maxLinks)
	for _, own := range yours {
		if inside(own.at, at) {
			return fmt.Errorf("%s: %s %w (%s)", model.HarnessWord(id), path, ErrYours, own.path)
		}
	}
	return nil
}

// inside reports whether path is folder or in it, both resolved, whatever case
// either is written in: a Mac's disk doesn't tell the two apart.
func inside(folder, path string) bool {
	folder, path = strings.ToLower(folder), strings.ToLower(path)
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// maxLinks is more links than any path goes through.
const maxLinks = 40

// resolve is path with every link followed, links at most, those to what isn't
// there yet too: what is written through one lands where it points.
func resolve(path string, links int) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if to, err := filepath.EvalSymlinks(path); err == nil {
		return to
	}
	dir := filepath.Dir(path)
	if dir == path || links == 0 {
		return path
	}
	dir = resolve(dir, links)
	path = filepath.Join(dir, filepath.Base(path))
	to, err := os.Readlink(path)
	if err != nil {
		return path
	}
	if !filepath.IsAbs(to) {
		to = filepath.Join(dir, to)
	}
	return resolve(to, links-1)
}
