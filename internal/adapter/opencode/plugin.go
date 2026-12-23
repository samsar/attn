package opencode

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"
)

// attn's plugin lives in plugins/attn in OpenCode's config folder:
// server.js, which OpenCode's server loads once per folder it opens, and
// tui.js, which each TUI loads at start. Both run `attn hook opencode` by
// attn's absolute path, baked in, because a folder plugin gets no options
// and runs with the server's environment, whose PATH may not be yours.
// attn refuses a folder of that name it didn't write, and removes exactly
// what it wrote.

// PluginBeat is how often attn's plugins repeat their reports unchanged, so
// a daemon started meanwhile learns them within a beat.
const PluginBeat = 10 * time.Second

// Warmup is how long the adapter waits at start for the plugins to report
// before saying what OpenCode's sessions are doing: a beat plus delivery
// time.
const Warmup = PluginBeat + 2*time.Second

// pluginMarker begins every file of attn's plugin; it tells attn's files
// from anyone else's.
const pluginMarker = "// attn's plugin for OpenCode: written by attn install hooks, removed by attn uninstall hooks.\n"

// pluginNames are the files of attn's plugin: the server's entry and the
// TUI's.
var pluginNames = []string{"server.js", "tui.js"}

// madePlugins marks that attn's install made the plugins folder above, so
// uninstall removes it once empty, and, where it says madeConfig, the config
// folder too; a folder that was already there stays. Every other file attn
// keeps there begins .attn-, including temp files an interrupted install can
// leave.
const (
	madePlugins = ".attn-made-plugins"
	madeConfig  = "config\n"
	attnsOwn    = ".attn-"
)

//go:embed plugin/server.js plugin/tui.js
var pluginTemplates embed.FS

// ErrNotAttns means attn's plugin folder holds something attn didn't
// write; attn leaves it alone.
var ErrNotAttns = errors.New("holds files attn didn't write")

// PluginFile is one file of attn's plugin.
type PluginFile struct {
	Name string
	Data []byte
}

// PluginDir is attn's plugin's folder in OpenCode's config folder.
func PluginDir(configDir string) string { return filepath.Join(configDir, "plugins", "attn") }

// PluginFiles renders attn's plugin, whose files run attn by the absolute
// path attn.
func PluginFiles(attn string) ([]PluginFile, error) {
	if !filepath.IsAbs(attn) {
		return nil, fmt.Errorf("attn's plugin runs attn by its absolute path, not %q", attn)
	}
	quoted, err := json.Marshal(attn)
	if err != nil {
		return nil, fmt.Errorf("write attn's plugin: %w", err)
	}
	events, err := json.Marshal(Events)
	if err != nil {
		return nil, fmt.Errorf("write attn's plugin: %w", err)
	}
	values := struct{ Attn, Events, Beat string }{string(quoted), string(events), strconv.FormatInt(PluginBeat.Milliseconds(), 10)}
	files := make([]PluginFile, 0, len(pluginNames))
	for _, name := range pluginNames {
		t, err := template.ParseFS(pluginTemplates, "plugin/"+name)
		if err != nil {
			return nil, fmt.Errorf("write attn's plugin: %w", err)
		}
		var b bytes.Buffer
		if err := t.Execute(&b, values); err != nil {
			return nil, fmt.Errorf("write attn's plugin: %w", err)
		}
		files = append(files, PluginFile{Name: name, Data: b.Bytes()})
	}
	return files, nil
}

// PluginState is the state of attn's plugin in a config folder.
type PluginState int

const (
	// PluginAbsent: no plugin folder, or none of attn's files in it.
	PluginAbsent PluginState = iota
	// PluginCurrent: attn's plugin, as this attn writes it.
	PluginCurrent
	// PluginOther: attn's plugin, as another attn (path or version) wrote it.
	PluginOther
	// PluginForeign: the folder holds something attn didn't write.
	PluginForeign
)

// InspectPlugin compares attn's plugin in configDir with files. Hidden
// files are ignored: OpenCode loads none, and they are attn's own or
// Finder's.
func InspectPlugin(configDir string, files []PluginFile) (PluginState, error) {
	entries, err := os.ReadDir(PluginDir(configDir))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return PluginAbsent, nil
	case err != nil:
		return 0, fmt.Errorf("read attn's plugin in OpenCode: %w", err)
	}
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return strings.HasPrefix(e.Name(), ".") })
	if len(entries) == 0 {
		return PluginAbsent, nil
	}
	state := PluginCurrent
	for _, entry := range entries {
		want := slices.IndexFunc(files, func(f PluginFile) bool { return f.Name == entry.Name() })
		if want < 0 || !entry.Type().IsRegular() {
			return PluginForeign, nil
		}
		b, err := os.ReadFile(filepath.Join(PluginDir(configDir), entry.Name()))
		switch {
		case err != nil:
			return 0, fmt.Errorf("read attn's plugin in OpenCode: %w", err)
		case !bytes.HasPrefix(b, []byte(pluginMarker)):
			return PluginForeign, nil
		case !bytes.Equal(b, files[want].Data):
			state = PluginOther
		}
	}
	if len(entries) < len(files) {
		state = PluginOther
	}
	return state, nil
}

// PluginWritten is when attn's TUI plugin was last written in configDir. A
// TUI loads plugins only at start, so one started earlier runs an older
// plugin or none.
func PluginWritten(configDir string) (time.Time, error) {
	info, err := os.Stat(filepath.Join(PluginDir(configDir), "tui.js"))
	if err != nil {
		return time.Time{}, fmt.Errorf("read attn's plugin in OpenCode: %w", err)
	}
	return info.ModTime(), nil
}

// InstallPlugin writes files into configDir's plugin folder, making
// folders as needed and noting when it made the plugins folder
// (madePlugins). A folder holding anything attn didn't write is refused
// with ErrNotAttns. It reports whether anything changed.
func InstallPlugin(configDir string, files []PluginFile) (bool, error) {
	state, err := InspectPlugin(configDir, files)
	switch {
	case err != nil:
		return false, err
	case state == PluginForeign:
		return false, fmt.Errorf("%s %w: attn leaves it as it is", PluginDir(configDir), ErrNotAttns)
	case state == PluginCurrent:
		return false, nil
	}
	dir := PluginDir(configDir)
	making, note := absent(filepath.Dir(dir)), ""
	if absent(configDir) {
		note = madeConfig
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: OpenCode's config folders are as readable as OpenCode makes them
		return false, fmt.Errorf("make attn's plugin folder in OpenCode: %w", err)
	}
	if making {
		if err := writeWhole(filepath.Join(dir, madePlugins), []byte(note)); err != nil {
			return false, err
		}
	}
	for _, f := range files {
		if err := writeWhole(filepath.Join(dir, f.Name), f.Data); err != nil {
			return false, err
		}
	}
	return true, nil
}

func absent(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// PutPlugin installs in configDir attn's plugin that runs attn, over one of
// that attn's as another build of it wrote it, and says how the folder then
// stands: PluginCurrent, or left alone as another attn's (PluginOther) or
// nobody's attn's (PluginForeign). It reports whether anything changed.
func PutPlugin(configDir, attn string) (PluginState, bool, error) {
	files, err := PluginFiles(attn)
	if err != nil {
		return 0, false, err
	}
	state, err := InspectPlugin(configDir, files)
	switch {
	case err != nil:
		return 0, false, err
	case state == PluginForeign, state == PluginOther && !PluginRuns(configDir, attn):
		return state, false, nil
	}
	changed, err := InstallPlugin(configDir, files)
	return PluginCurrent, changed, err
}

// PluginRuns reports whether attn's plugin in configDir runs attn.
func PluginRuns(configDir, attn string) bool {
	runs, err := pluginAttn(configDir)
	return err == nil && runs == attn
}

// writeWhole writes data at path through a temp file renamed over it, so
// that OpenCode, which watches its plugins, never loads a half-written
// file.
func writeWhole(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".attn-*")
	if err != nil {
		return fmt.Errorf("write attn's plugin in OpenCode: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone once renamed; a leftover is attn's own to remove
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write attn's plugin in OpenCode: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return fmt.Errorf("write attn's plugin in OpenCode: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write attn's plugin in OpenCode: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write attn's plugin in OpenCode: %w", err)
	}
	return nil
}

// UninstallPlugin removes attn's files from configDir's plugin folder,
// then the folder once empty, then the plugins folder and configDir, each if
// attn made it and it is empty. Anything else stays. The madePlugins note
// goes only with the folder, so an uninstall blocked by someone else's file
// still removes the plugins folder next time. It reports whether it removed
// anything.
func UninstallPlugin(configDir string) (bool, error) {
	dir := PluginDir(configDir)
	paths, err := attnsFiles(dir)
	if err != nil {
		return false, err
	}
	removed := false
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("remove attn's plugin from OpenCode: %w", err)
		}
		removed = true
	}
	made, alone := notedAlone(dir)
	if !alone {
		return removed, nil
	}
	note, _ := os.ReadFile(filepath.Join(dir, madePlugins)) // unread, OpenCode's folder stays
	paths = []string{dir}
	if made {
		paths = []string{filepath.Join(dir, madePlugins), dir}
	}
	for _, path := range paths {
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("remove attn's plugin from OpenCode: %w", err)
		}
		removed = true
	}
	folders := []string{filepath.Dir(dir)}
	if string(note) == madeConfig {
		folders = append(folders, configDir)
	}
	for _, folder := range folders {
		if !made || !emptyDir(folder) {
			return removed, nil
		}
		if err := os.Remove(folder); err != nil {
			return removed, fmt.Errorf("remove attn's plugin from OpenCode: %w", err)
		}
	}
	return removed, nil
}

// notedAlone reports whether dir holds nothing but perhaps the madePlugins
// note (alone), and whether it holds that note (made).
func notedAlone(dir string) (made, alone bool) {
	entries, err := os.ReadDir(dir)
	switch {
	case err != nil:
		return false, false
	case len(entries) == 0:
		return false, true
	}
	made = len(entries) == 1 && entries[0].Name() == madePlugins && entries[0].Type().IsRegular()
	return made, made
}

// attnsFiles lists attn's regular files in dir: plugin files that begin
// with pluginMarker and .attn- files, except madePlugins, which goes only
// with the folder. Links and folders are never included.
func attnsFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("remove attn's plugin from OpenCode: %w", err)
	}
	var out []string
	for _, entry := range entries {
		name, path := entry.Name(), filepath.Join(dir, entry.Name())
		ours := (strings.HasPrefix(name, attnsOwn) && name != madePlugins) || (slices.Contains(pluginNames, name) && beginsAsAttns(path))
		if entry.Type().IsRegular() && ours {
			out = append(out, path)
		}
	}
	return out, nil
}

// beginsAsAttns reports whether the file at path begins with pluginMarker.
func beginsAsAttns(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, len(pluginMarker))
	if _, err := io.ReadFull(f, head); err != nil {
		return false // shorter than the marker: not attn's
	}
	return string(head) == pluginMarker
}

func emptyDir(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}
