package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"

	"github.com/samsar/attn/internal/harness"
)

// Claude deletes a transcript whose file has gone unwritten for
// cleanupPeriodDays days, whichever Claude runs the cleanup and whatever
// folder the transcript is of. So the period that counts is the shortest any
// Claude here could take from its settings.

const (
	// defaultRetention is Claude's own cleanupPeriodDays.
	defaultRetention = 30
	// maxRetention caps the days read: a setting meaning "never" can be past
	// what a time.Duration holds.
	maxRetention = 36500
	// maxSettingsBytes caps a settings file read; they are a few kilobytes.
	maxSettingsBytes = 1 << 20
)

// ManagedDir is where Claude reads the settings an administrator manages on
// this system.
func ManagedDir() string {
	if runtime.GOOS == "darwin" {
		return "/Library/Application Support/ClaudeCode"
	}
	return "/etc/claude-code"
}

func (a *Adapter) Retention(folders []string) harness.Retention {
	return ReadRetention(a.cfg.ConfigDir, a.cfg.ManagedDir, folders)
}

// ReadRetention reads how long Claude keeps an unused transcript: as managed
// settings say, which win over any other. Else a Claude in a folder that says
// nothing takes what configDir's settings say, or its own 30 days, so one of
// folders can only make that shorter.
func ReadRetention(configDir, managedDir string, folders []string) harness.Retention {
	var out shortest
	managed := []string{filepath.Join(managedDir, "managed-settings.json"), filepath.Join(configDir, "remote-settings.json")}
	dropIns := filepath.Join(managedDir, "managed-settings.d")
	entries, err := os.ReadDir(dropIns)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		out.Unreadable = append(out.Unreadable, dropIns)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			managed = append(managed, filepath.Join(dropIns, e.Name()))
		}
	}
	if out.shorten(managed); out.Set {
		return out.Retention
	}
	user := filepath.Join(configDir, "settings.json")
	if out.shorten([]string{user}); !out.Set {
		out.Days = defaultRetention
	}
	projects := make([]string, 0, 2*len(folders))
	for _, f := range folders {
		projects = append(projects, filepath.Join(f, ".claude", "settings.json"), filepath.Join(f, ".claude", "settings.local.json"))
	}
	// An agent in your home has configDir's settings as its project's.
	out.shorten(slices.DeleteFunc(projects, func(path string) bool { return path == user }))
	return out.Retention
}

// shortest is the shortest period the settings files read so far give.
type shortest struct{ harness.Retention }

// shorten takes the periods the settings files at paths set, where shorter,
// and notes those it can't read.
func (s *shortest) shorten(paths []string) {
	slices.Sort(paths)
	for _, path := range slices.Compact(paths) {
		days, err := cleanupPeriodDays(path)
		switch {
		case err != nil:
			s.Unreadable = append(s.Unreadable, path)
		case days > 0 && (s.Days == 0 || days < s.Days):
			s.Days, s.Set = days, true
		}
	}
}

// cleanupPeriodDays reads the setting from the settings file at path: 0 when
// there is no file, it doesn't set it, or it gives what Claude refuses,
// anything but a whole number from 1.
func cleanupPeriodDays(path string) (int, error) {
	f, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSettingsBytes+1))
	if err != nil {
		return 0, err
	}
	if len(b) > maxSettingsBytes {
		return 0, fmt.Errorf("over %d bytes", maxSettingsBytes)
	}
	var file struct {
		Days any `json:"cleanupPeriodDays"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		return 0, err
	}
	days, ok := file.Days.(float64)
	if !ok || days < 1 || days != math.Trunc(days) {
		return 0, nil
	}
	return int(min(days, maxRetention)), nil
}

// restoring ends the name of a transcript being put back, until it is whole.
// Claude's cleanup takes no notice of such a file.
const restoring = ".attn-restore"

// TranscriptFile finds session's transcript. One that isn't a regular file, a
// link among them, is an error: attn neither copies nor replaces it.
func (a *Adapter) TranscriptFile(cwd, session string) (harness.TranscriptFile, error) {
	if !sessionIDShape.MatchString(session) {
		return harness.TranscriptFile{}, nil
	}
	path, err := a.reader.find(cwd, session)
	if err != nil || path == "" {
		return harness.TranscriptFile{}, pathless(err)
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return harness.TranscriptFile{}, nil
	case err != nil:
		return harness.TranscriptFile{}, pathless(err)
	case !info.Mode().IsRegular():
		return harness.TranscriptFile{}, errNotRegular
	}
	return harness.TranscriptFile{Path: path, Dir: filepath.Base(filepath.Dir(path)), Size: info.Size(), ModTime: info.ModTime()}, nil
}

// PutBack writes the transcript beside its place and links it there, since a
// link never replaces a file: if Claude has the transcript by then, Claude's
// stays.
func (a *Adapter) PutBack(dir, session string, write func(io.Writer) error) (put bool, err error) {
	defer func() { err = pathless(err) }()
	folder, err := a.projectFolder(dir, session, true)
	if err != nil {
		return false, err
	}
	defer folder.Close()
	name := session + ".jsonl"
	if err := dropFile(folder, name+restoring); err != nil {
		return false, err
	}
	f, err := folder.OpenFile(name+restoring, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, dropFile(folder, name+restoring)) }()
	werr := write(f)
	if werr == nil {
		werr = errors.Join(f.Chmod(0o600), f.Sync())
	}
	if err := errors.Join(werr, f.Close()); err != nil {
		return false, err
	}
	switch err := folder.Link(name+restoring, name); {
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case err != nil:
		return false, err
	}
	a.reader.forgetMiss(session)
	return true, syncFolder(folder)
}

func (a *Adapter) DropLeftover(dir, session string) error {
	folder, err := a.projectFolder(dir, session, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return pathless(err)
	}
	defer folder.Close()
	return pathless(dropFile(folder, session+".jsonl"+restoring))
}

// projectFolder opens dir, one of the folders Claude keeps transcripts in,
// making it if asked, since Claude's cleanup removes one it empties. It
// refuses a dir that isn't one name, or a link: nothing is written elsewhere.
func (a *Adapter) projectFolder(dir, session string, create bool) (*os.Root, error) {
	if !filepath.IsLocal(dir) || filepath.Base(dir) != dir || dir == "." || !sessionIDShape.MatchString(session) {
		return nil, errors.New("not a transcript's folder")
	}
	projects := a.reader.projectsDir
	if create {
		if err := os.MkdirAll(projects, 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(projects)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("a transcript's folder isn't a folder")
	}
	return root.OpenRoot(dir)
}

// dropFile removes name from folder, if it is there.
func dropFile(folder *os.Root, name string) error {
	if err := folder.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// syncFolder makes a link in folder durable.
func syncFolder(folder *os.Root) error {
	d, err := folder.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// ReadCopies has reads of a transcript Claude no longer has read attn's copy.
func (a *Adapter) ReadCopies(copyOf func(session string) (harness.TranscriptCopy, error)) {
	a.reader.mu.Lock()
	defer a.reader.mu.Unlock()
	a.reader.copyOf = copyOf
}
