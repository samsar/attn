package config

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/samsar/attn/internal/keys"
	"github.com/samsar/attn/internal/model"
	"github.com/samsar/attn/internal/platform"
	"github.com/samsar/attn/internal/safefile"
)

const (
	// fileMode is a new config.yaml's mode, like every file in the home.
	fileMode = 0o600
	// maxFileBytes caps the config.yaml attn reads; a few dozen keys take a
	// few hundred bytes.
	maxFileBytes = 1 << 20
	// maxServedProblems caps the problems kept and served with every status.
	// The first ones are what to fix, and attn keys check lists them all; a
	// file under maxFileBytes can hold tens of thousands.
	maxServedProblems = 20
)

// ErrRefused means a key change would leave a problem: an unknown name, a
// key attn doesn't accept, or a key bound twice in one view. Nothing is
// written; the error says why.
var ErrRefused = errors.New("refused")

// ProblemsError means config.yaml as saved has problems, or can't be read
// or replaced, so attn won't change it until they're fixed.
type ProblemsError struct{ Problems []model.ConfigProblem }

func (e *ProblemsError) Error() string {
	p := e.Problems[0]
	more := ""
	if n := len(e.Problems) - 1; n > 0 {
		more = fmt.Sprintf(" (and %d more: attn keys check lists them)", n)
	}
	return fmt.Sprintf("config.yaml has a problem to fix first: %s%s", p, more)
}

// Settings is what config.yaml gives: keys over the defaults, mouse,
// theme, status line, view, harnesses, the chief of staff, whether to ask
// for a star, which transcripts to keep and whether to index what was said. The daemon reads harnesses at
// startup (a change needs attn daemon restart) and everything else live.
type Settings struct {
	Bindings   []model.Binding
	Mouse      model.Mouse
	Theme      model.Theme
	StatusLine model.StatusLine
	View       model.View
	Harnesses  Harnesses
	Chief      model.ChiefSetting
	AskStar    bool
	// Transcripts is the transcripts: setting. TranscriptsRead says the file
	// gave it, or gave none: it does whenever that section has no problem of its
	// own, even if another setting has.
	Transcripts     model.TranscriptsSetting
	TranscriptsRead bool
	// Search is the search: setting, and SearchRead what TranscriptsRead is of
	// transcripts:.
	Search     model.SearchSetting
	SearchRead bool
	// Unused names the settings the file gives that do nothing.
	Unused []string
}

// Keys holds the daemon's keys and settings, the defaults with
// config.yaml's over them, kept in step with the file as it is saved. A
// file with problems leaves the last good settings (or the defaults) in
// use, but for a transcripts: or search: that reads well, and reports the
// problems. Safe for concurrent use.
type Keys struct {
	path     string
	defaults []model.Binding
	log      *slog.Logger
	now      func() time.Time

	// writing serializes changes to the file. mu guards the fields below
	// and is never held across file I/O, since a slow disk would stall the
	// API, which reads the keys at every status.
	writing sync.Mutex
	mu      sync.Mutex
	inUse   Settings
	file    model.ConfigFile
	read    stamp // the file as last read whole
	// gen counts what was taken, so a read overtaken by a change is
	// dropped and redone at the next look.
	gen int
}

// Load reads the keys of config.yaml at path over defaults.
func Load(path string, defaults []model.Binding, log *slog.Logger, now func() time.Time) *Keys {
	k := &Keys{path: path, defaults: defaults, log: log, now: now, file: model.ConfigFile{Path: path}}
	k.inUse = Settings{Bindings: keys.With(defaults, nil, nil), Mouse: model.MouseWheel, Theme: model.ThemeAuto, StatusLine: model.StatusLineOn,
		View: model.ViewZen, AskStar: true, Search: model.SearchOn}
	k.read = stamp{err: "never read"}
	k.Reload()
	return k
}

// Map returns the keys and settings in use, and their file.
func (k *Keys) Map() model.KeyMap {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.keyMap()
}

// StatusLine returns the status_line setting in use, without copying every
// binding as Map does, for callers asking at every change.
func (k *Keys) StatusLine() model.StatusLine {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.StatusLine
}

// View returns the view: setting in use.
func (k *Keys) View() model.View {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.View
}

// Chief returns the chief: setting, which the daemon reads when starting
// the chief of staff's desk or an agent of its, and when reporting whether it
// can.
func (k *Keys) Chief() model.ChiefSetting {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.Chief
}

// AskStar returns the ask_star: setting, which the daemon reads wherever it
// says whether to ask for a star.
func (k *Keys) AskStar() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.AskStar
}

// Transcripts returns the transcripts: setting, which the daemon reads at
// every pass over the transcripts it keeps, and whether config.yaml gave it
// since the daemon started. Until then it is the default, by which nothing
// may be deleted.
func (k *Keys) Transcripts() (s model.TranscriptsSetting, read bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.Transcripts, k.inUse.TranscriptsRead
}

// Search returns the search: setting, which the daemon reads at every pass
// over the transcripts it indexes, and whether config.yaml gave it since the
// daemon started. Until then nothing is indexed, or deleted.
func (k *Keys) Search() (s model.SearchSetting, read bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.inUse.Search, k.inUse.SearchRead
}

// keyMap is Map. Callers hold mu.
func (k *Keys) keyMap() model.KeyMap {
	file := k.file
	file.Problems = slices.Clone(file.Problems)
	return model.KeyMap{
		Bindings: keys.With(k.inUse.Bindings, nil, nil), Reserved: keys.ReservedKeys(),
		Mouse: k.inUse.Mouse, Theme: k.inUse.Theme, StatusLine: k.inUse.StatusLine, View: k.inUse.View, Config: file,
	}
}

// Reload rereads the file if it changed since the last whole read, and
// reports whether that changed the keys, a setting in use, or the file's
// problems. A file that changes during the read (an editor still writing)
// is left for the next look, and so is a read overtaken by a change.
func (k *Keys) Reload() bool {
	r, ok := k.readFile()
	return ok && k.takeRead(r)
}

// fileRead is one whole read of the file and what it gives.
type fileRead struct {
	gen      int
	stamp    stamp
	exists   bool
	settings Settings
	problems []model.ConfigProblem
}

// readFile reads the file, unless it is unchanged since the last whole
// read, or changed while being read.
func (k *Keys) readFile() (fileRead, bool) {
	k.mu.Lock()
	r := fileRead{gen: k.gen}
	read := k.read
	k.mu.Unlock()
	if r.stamp = stampOf(k.path); r.stamp == read {
		return fileRead{}, false
	}
	r.exists, r.settings, r.problems = checkSafely(k.log, func() (bool, Settings, []model.ConfigProblem) {
		return Check(k.path, k.defaults)
	})
	return r, stampOf(k.path) == r.stamp
}

// checkSafely runs read, turning a panic into the file's problem, logged
// with its stack. A file that triggers a bug in attn or its YAML parser
// then leaves the settings as they were, rather than crashing the daemon
// at every start.
func checkSafely(log *slog.Logger, read func() (bool, Settings, []model.ConfigProblem)) (exists bool, s Settings, problems []model.ConfigProblem) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("reading config.yaml panicked", "panic", r, "stack", string(debug.Stack()))
			exists, s = true, Settings{}
			problems = []model.ConfigProblem{{Message: fmt.Sprintf("attn can't read it: reading it failed (%v), a bug of attn's", r)}}
		}
	}()
	return read()
}

// takeRead takes what r read, unless something else was taken since it
// began, and reports whether it changed anything.
func (k *Keys) takeRead(r fileRead) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.gen != r.gen {
		return false
	}
	k.read = r.stamp
	return k.take(r.exists, r.settings, r.problems)
}

// Check reads config.yaml at path without loading it: whether it exists,
// its keys over defaults and its settings, and every problem with it (with
// any, those must not be used, and s has transcripts: and search: alone, each
// if it was read). An unreadable file is a problem itself.
func Check(path string, defaults []model.Binding) (exists bool, s Settings, problems []model.ConfigProblem) {
	f, problem := readConfig(path)
	if problem != nil {
		return true, Settings{}, []model.ConfigProblem{*problem}
	}
	p := parse(f.Data)
	file, kept := p.file, Settings{}
	if p.transcriptsBad == nil {
		kept.Transcripts, kept.TranscriptsRead = file.Transcripts, true
	}
	if p.searchBad == nil {
		kept.Search, kept.SearchRead = file.Search, true
	}
	if len(p.problems) > 0 {
		return f.Exists, kept, p.problems
	}
	bindings, problems := keys.Resolve(defaults, file.Keys)
	if len(problems) > 0 {
		return f.Exists, kept, problems
	}
	return f.Exists, Settings{Bindings: bindings, Mouse: file.Mouse, Theme: file.Theme, StatusLine: file.StatusLine, View: file.View,
		Harnesses: file.Harnesses, Chief: file.Chief, AskStar: file.AskStar, Transcripts: file.Transcripts, TranscriptsRead: true,
		Search: file.Search, SearchRead: true, Unused: file.Unused}, nil
}

// HarnessesIn returns config.yaml's harnesses: as the daemon takes them at
// startup: the file's whenever that section has no problem of its own
// (read true), even if another setting does (a typo in keys: still uses
// harnesses:'s claude), and Claude alone (read false) when it has one or the
// file can't be read: it may turn others off, which a slip must not turn on.
// No file gives attn's defaults, read true.
func HarnessesIn(path string) (h Harnesses, read bool) {
	f, problem := readConfig(path)
	if problem != nil {
		return claudeAlone(), false
	}
	p := parse(f.Data)
	if p.harnessesBad != nil {
		return claudeAlone(), false
	}
	return p.file.Harnesses, true
}

// claudeAlone is harnesses with every one off but those attn always runs.
func claudeAlone() Harnesses {
	set := map[string]HarnessSetting{}
	for _, k := range Known {
		if !k.Always {
			set[k.ID] = HarnessSetting{Off: true}
		}
	}
	return Harnesses{Set: set}
}

// readConfig reads config.yaml at path, or returns the problem stopping
// it: a file over maxFileBytes, or an unreadable one.
func readConfig(path string) (safefile.File, *model.ConfigProblem) {
	if info, err := os.Stat(path); err == nil && info.Size() > maxFileBytes {
		return safefile.File{}, &model.ConfigProblem{Message: fmt.Sprintf("it is %d bytes, past the %d attn reads", info.Size(), maxFileBytes)}
	}
	f, err := safefile.Read(path, fileMode)
	if err != nil {
		return safefile.File{}, &model.ConfigProblem{Message: "attn can't read it: " + err.Error()}
	}
	return f, nil
}

// take makes s the settings in use, or, when there are problems, its
// transcripts: and search: alone, each if it was read, recording the problems.
// It reports whether anything changed. Callers hold mu.
func (k *Keys) take(exists bool, s Settings, problems []model.ConfigProblem) bool {
	k.gen++
	was, before := k.keyMap(), k.inUse
	k.file.Exists, k.file.ReadAt = exists, k.now()
	if len(problems) > 0 {
		if s.TranscriptsRead {
			k.inUse.Transcripts, k.inUse.TranscriptsRead = s.Transcripts, true
		}
		if s.SearchRead {
			k.inUse.Search, k.inUse.SearchRead = s.Search, true
		}
		kept := min(len(problems), maxServedProblems)
		k.file.Problems, k.file.MoreProblems = slices.Clone(problems[:kept]), len(problems)-kept
		k.log.Warn("config.yaml has problems; keeping the settings in use", "problems", len(problems), "first", problems[0].String())
	} else {
		k.inUse, k.file.Problems, k.file.MoreProblems = s, nil, 0
	}
	k.file.Yours = 0
	for _, b := range k.inUse.Bindings {
		if b.Yours {
			k.file.Yours++
		}
	}
	changed := !sameKeys(was.Bindings, k.inUse.Bindings) || was.Mouse != k.inUse.Mouse || was.Theme != k.inUse.Theme ||
		was.StatusLine != k.inUse.StatusLine || was.View != k.inUse.View || before.Chief != k.inUse.Chief || before.AskStar != k.inUse.AskStar ||
		before.Transcripts != k.inUse.Transcripts || before.TranscriptsRead != k.inUse.TranscriptsRead ||
		before.Search != k.inUse.Search || before.SearchRead != k.inUse.SearchRead ||
		!slices.Equal(was.Config.Problems, k.file.Problems) || was.Config.MoreProblems != k.file.MoreProblems
	if changed && len(problems) == 0 {
		k.log.Info("config.yaml read", "yours", k.file.Yours, "mouse", k.inUse.Mouse, "theme", k.inUse.Theme,
			"status_line", k.inUse.StatusLine, "view", k.inUse.View, "chief_off", k.inUse.Chief.Off, "chief_harness", k.inUse.Chief.Harness,
			"chief_agents", k.inUse.Chief.MostAgents(), "chief_starts_a_day", k.inUse.Chief.MostADay(), "chief_review", !k.inUse.Chief.NoReview,
			"ask_star", k.inUse.AskStar,
			"transcripts_keep", k.inUse.Transcripts.Keeps(), "transcripts_max", k.inUse.Transcripts.MaxBytes(), "search", k.inUse.Search, "file", exists)
	}
	return changed
}

func sameKeys(a, b []model.Binding) bool {
	return slices.EqualFunc(a, b, func(x, y model.Binding) bool { return x.Name == y.Name && slices.Equal(x.Keys, y.Keys) })
}

// Watch reloads the file once a change has held still for every, until
// ctx ends, calling changed for each reload that changed anything. A
// change waits one more look, so a file an editor is still writing or
// replacing isn't read halfway.
func (k *Keys) Watch(ctx context.Context, every time.Duration, changed func()) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	var settling stamp
	waiting := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		st := stampOf(k.path)
		switch {
		case st == k.lastRead():
			waiting = false
		case !waiting || st != settling:
			settling, waiting = st, true
		default:
			waiting = false
			if k.Reload() {
				changed()
			}
		}
	}
}

func (k *Keys) lastRead() stamp {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.read
}

// Change writes c to config.yaml via safefile.Edit and applies the
// resulting keys and settings at once. A binding set to its defaults is
// removed from the file; a setting is written unless the file already
// gives it. Errors: ErrRefused if the keys would have a problem or a
// setting value is invalid; *ProblemsError if the saved file has problems
// or can't be read or replaced (no permission, not a regular file, a
// missing directory); ErrCantEdit if the file is written in a way attn
// can't edit where the change is (keys: in braces blocks a key change, not
// a settings-only one); safefile.ErrChanged if it kept changing meanwhile.
func (k *Keys) Change(c model.KeyChange) (model.KeyMap, error) {
	k.writing.Lock()
	defer k.writing.Unlock()
	set, remove, err := k.plan(c)
	if err != nil {
		return model.KeyMap{}, err
	}
	changes, err := settingsOf(c)
	if err != nil {
		return model.KeyMap{}, err
	}
	var (
		next    Settings
		written []byte
	)
	_, err = safefile.Edit(k.path, fileMode, func(f safefile.File) ([]byte, error) {
		file, problems := Parse(f.Data)
		if len(problems) == 0 {
			_, problems = keys.Resolve(k.defaults, file.Keys)
		}
		if len(problems) > 0 {
			return nil, &ProblemsError{Problems: problems}
		}
		bindings, problems := keys.Resolve(k.defaults, changed(file.Keys, set, remove))
		if len(problems) > 0 {
			return nil, fmt.Errorf("%w: %s", ErrRefused, problems[0].Message)
		}
		out, err := editKeys(f.Data, set, remove)
		if err != nil {
			return nil, err
		}
		for _, s := range changes {
			if out, err = EditSetting(out, s.name, s.value); err != nil {
				return nil, err
			}
		}
		next = Settings{
			Bindings: bindings, Mouse: cmp.Or(c.Mouse, file.Mouse), Theme: cmp.Or(c.Theme, file.Theme),
			StatusLine: cmp.Or(c.StatusLine, file.StatusLine), View: cmp.Or(c.View, file.View), Harnesses: file.Harnesses,
			Chief: file.Chief, AskStar: file.AskStar, Transcripts: file.Transcripts, TranscriptsRead: true,
			Search: file.Search, SearchRead: true, Unused: file.Unused,
		}
		written = out
		return out, nil
	}, nil)
	if fileState(err) {
		return model.KeyMap{}, &ProblemsError{Problems: []model.ConfigProblem{{Message: "attn can't change it as it is: " + err.Error()}}}
	}
	if err != nil {
		return model.KeyMap{}, err
	}
	return k.wrote(written, next), nil
}

// fileState reports whether err is about the file's state, for the user to
// fix: no permission, something other than a regular file, or a missing
// parent directory.
func fileState(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, safefile.ErrNotRegular) || errors.Is(err, fs.ErrNotExist)
}

// wrote takes s, which written gives, as the file's settings, and marks
// the file read only if it still holds written (stat'ed first), so a user
// save landing during attn's write is read at the next look, not missed.
func (k *Keys) wrote(written []byte, s Settings) model.KeyMap {
	st := stampOf(k.path)
	now, err := os.ReadFile(k.path)
	k.mu.Lock()
	defer k.mu.Unlock()
	if err == nil && bytes.Equal(now, written) {
		k.read = st
	}
	k.take(st.exists, s, nil)
	return k.keyMap()
}

// plan turns c into config.yaml edits: bindings to set to their normalized
// keys, and bindings to remove, including any set to their defaults.
func (k *Keys) plan(c model.KeyChange) (set map[string][]string, remove []string, err error) {
	set = map[string][]string{}
	for name, ks := range c.Set {
		i := slices.IndexFunc(k.defaults, func(b model.Binding) bool { return b.Name == name })
		if i < 0 {
			return nil, nil, noBinding(name, "give keys to")
		}
		parsed := make([]string, len(ks))
		for j, key := range ks {
			if parsed[j], err = keys.Parse(key); err != nil {
				return nil, nil, fmt.Errorf("%w: %s: %w", ErrRefused, name, err)
			}
		}
		if slices.Equal(parsed, k.defaults[i].Defaults) {
			remove = append(remove, name)
			continue
		}
		set[name] = parsed
	}
	for _, name := range c.Reset {
		if !slices.ContainsFunc(k.defaults, func(b model.Binding) bool { return b.Name == name }) {
			return nil, nil, noBinding(name, "reset")
		}
		if _, both := c.Set[name]; both {
			return nil, nil, fmt.Errorf("%w: %s is both set and reset", ErrRefused, name)
		}
		remove = append(remove, name)
	}
	return set, remove, nil
}

// noBinding refuses to act on name, a binding attn doesn't have; for a
// removed one it says what replaces it, as config.yaml's problem does.
func noBinding(name, what string) error {
	if msg, ok := keys.Gone(name); ok {
		return fmt.Errorf("%w: %s", ErrRefused, msg)
	}
	return fmt.Errorf("%w: there is no %q to %s", ErrRefused, name, what)
}

// editKeys applies plan's keys: edits (Edit), or returns data unchanged for
// a settings-only change, so keys: written in a way attn can't edit (in
// braces, say) blocks key changes but never a setting, which has its own
// line.
func editKeys(data []byte, set map[string][]string, remove []string) ([]byte, error) {
	if len(set) == 0 && len(remove) == 0 {
		return data, nil
	}
	return Edit(data, set, remove)
}

// settingChange is a new value for one of wordSettings.
type settingChange struct{ name, value string }

// settingsOf returns the settings c changes, as config.yaml names them, or
// ErrRefused for an invalid value.
func settingsOf(c model.KeyChange) ([]settingChange, error) {
	var out []settingChange
	if c.Mouse != "" {
		if !c.Mouse.Known() {
			return nil, fmt.Errorf("%w: mouse: there is no %q; it is %s", ErrRefused, c.Mouse, mouseWords)
		}
		out = append(out, settingChange{mouseSetting, string(c.Mouse)})
	}
	if c.Theme != "" {
		if !c.Theme.Known() {
			return nil, fmt.Errorf("%w: theme: there is no %q; it is %s", ErrRefused, c.Theme, themeWords)
		}
		out = append(out, settingChange{themeSetting, string(c.Theme)})
	}
	if c.StatusLine != "" {
		if !c.StatusLine.Known() {
			return nil, fmt.Errorf("%w: status_line: there is no %q; it is %s", ErrRefused, c.StatusLine, statusLineWords)
		}
		out = append(out, settingChange{statusLineSetting, string(c.StatusLine)})
	}
	if c.View != "" {
		if !c.View.Known() {
			return nil, fmt.Errorf("%w: view: there is no %q; it is %s", ErrRefused, c.View, viewWords)
		}
		out = append(out, settingChange{viewSetting, string(c.View)})
	}
	return out, nil
}

// changed returns entries with set's in place of theirs, new ones from set
// after them, and remove's dropped.
func changed(entries []keys.Entry, set map[string][]string, remove []string) []keys.Entry {
	var out []keys.Entry
	given := map[string]bool{}
	for _, e := range entries {
		switch ks, ok := set[e.Name]; {
		case slices.Contains(remove, e.Name):
		case ok:
			given[e.Name] = true
			out = append(out, entry(e.Name, ks))
		default:
			out = append(out, e)
		}
	}
	for name, ks := range set {
		if !given[name] {
			out = append(out, entry(name, ks))
		}
	}
	return out
}

func entry(name string, ks []string) keys.Entry {
	e := keys.Entry{Name: name, Keys: make([]keys.Key, len(ks))}
	for i, key := range ks {
		e.Keys[i] = keys.Key{Name: key}
	}
	return e
}

// stamp is a file as stat sees it, which changes when the file is
// modified or replaced (an editor's save, a symlink retargeted), or why
// stat failed.
type stamp struct {
	exists     bool
	size       int64
	modNanos   int64
	dev, inode uint64
	mode       fs.FileMode
	err        string
}

func stampOf(path string) stamp {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return stamp{}
	case err != nil:
		return stamp{err: err.Error()}
	}
	st := stamp{exists: true, size: info.Size(), modNanos: info.ModTime().UnixNano(), mode: info.Mode()}
	st.dev, st.inode, _ = platform.FileID(info)
	return st
}
