package antigravity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/samsar/attn/internal/hookfile"
	"github.com/samsar/attn/internal/safefile"
)

// agy loads hooks from plugin folders, each a plugin.json and a hooks.json
// that maps a hook set's name to its commands by event. attn's own folder is
// written and removed only by its installer (install.go).

// pluginName is attn's folder among agy's plugins, and its hook set's name.
const pluginName = "attn"

// maxPluginFile is more than any file of attn's plugin holds.
const maxPluginFile = 64 << 10

// The plugin's files, and madeFile, attn's note there of the folders above that
// it made to hold them, which it takes away again if they are left empty.
const (
	manifestFile = "plugin.json"
	hooksFile    = "hooks.json"
	madeFile     = ".attn-made"
)

// configFile, in the folder that holds agy's plugins, says which you turned on
// or off.
const configFile = "config.json"

// attnsWords is plugin.json's description, which tells attn's from anyone else's.
const attnsWords = "Tells attn what each session does. Written by attn install hooks, removed by attn uninstall hooks."

// hookTimeout is how long agy waits for one of attn's hooks, in seconds, though
// attn's gives up by itself well within one.
const hookTimeout = 2

type manifest struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	// Disabled has agy leave the plugin off until you turn it on.
	Disabled bool `json:"disabled,omitempty"`
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

// PluginFiles are the files of attn's plugin that runs the attn at path, by
// their names.
func PluginFiles(path string) (map[string][]byte, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("attn's plugin runs attn by its absolute path, not %q", path)
	}
	set := make(map[string][]hookCommand, len(HookEvents))
	for _, event := range HookEvents {
		set[event] = []hookCommand{{Type: "command", Command: commandFor(path, event), Timeout: hookTimeout}}
	}
	files := make(map[string][]byte, 2)
	for name, holds := range map[string]any{
		manifestFile: manifest{Name: pluginName, Version: "1.0.0", Description: attnsWords},
		hooksFile:    map[string]any{pluginName: set},
	} {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(holds); err != nil {
			return nil, fmt.Errorf("write attn's plugin: %w", err)
		}
		files[name] = b.Bytes()
	}
	return files, nil
}

// commandFor is the command by which agy has the attn at path take event.
func commandFor(path, event string) string { return hookfile.Command(path, ID+" "+event) }

// hookSet is attn's hook set in a hooks.json: its commands by event, and whether
// the set is turned off there.
type hookSet struct {
	commands map[string][]hookCommand
	off      bool
}

// readSet reads doc, a hooks.json, for attn's hook set; alone says it holds no
// other. ok is false for one that agy can't read either, or that has none.
func readSet(doc []byte) (set hookSet, alone, ok bool) {
	var sets map[string]map[string]json.RawMessage
	if json.Unmarshal(doc, &sets) != nil || sets[pluginName] == nil {
		return hookSet{}, false, false
	}
	set.commands = map[string][]hookCommand{}
	for key, holds := range sets[pluginName] {
		if key == "enabled" {
			set.off = string(holds) == "false"
			continue
		}
		var commands []hookCommand
		if json.Unmarshal(holds, &commands) != nil {
			return hookSet{}, false, false
		}
		set.commands[key] = commands
	}
	return set, len(sets) == 1, true
}

// takesAll reports whether the set has a command that is attn's, by is, for each
// event attn takes.
func (s hookSet) takesAll(is func(event string, c hookCommand) bool) bool {
	for _, event := range HookEvents {
		if !slices.ContainsFunc(s.commands[event], func(c hookCommand) bool { return c.Type == "command" && is(event, c) }) {
			return false
		}
	}
	return true
}

// isAttns reports whether c is a hook by which any attn takes event.
func isAttns(event string, c hookCommand) bool {
	what, ok := hookfile.EventOf(c.Command)
	return ok && what == ID+" "+event
}

// pluginDir is what is in attn's folder among agy's plugins.
type pluginDir struct {
	// there says it is a folder. attns are the files in it that attn wrote, but
	// for madeFile, in the order they come out: plugin.json first, without which
	// agy finds no plugin. others says that it holds anything else, and foreign
	// that agy could take some of that for the plugin's.
	there, others, foreign bool
	attns                  []string
	// files are plugin.json and hooks.json, where they are attn's.
	files map[string][]byte
	// made are the folders attn made to hold it, by name.
	made []string
}

// lookIn reads dir, attn's folder. agy loads no hidden file: those are attn's
// own, or the Finder's.
func lookIn(dir string) (pluginDir, error) {
	fail := func(err error) (pluginDir, error) {
		return pluginDir{}, fmt.Errorf("read attn's plugin in Antigravity: %w", err)
	}
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return pluginDir{}, nil
	case err != nil:
		return fail(err)
	case !info.IsDir():
		return pluginDir{others: true, foreign: true}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fail(err)
	}
	p := pluginDir{there: true, files: map[string][]byte{}}
	for _, entry := range entries {
		name, hidden := entry.Name(), strings.HasPrefix(entry.Name(), ".")
		var b []byte
		if known := name == madeFile || name == manifestFile || name == hooksFile; known && entry.Type().IsRegular() {
			if b, err = readSome(filepath.Join(dir, name)); err != nil {
				return fail(err)
			}
		}
		switch {
		case b != nil && name == madeFile:
			p.made = strings.Fields(string(b))
		case b != nil && wroteFile(name, b):
			p.files[name] = b
			p.attns = append(p.attns, name)
		case entry.Type().IsRegular() && hidden && strings.Contains(name, ".attn-"):
			p.attns = append(p.attns, name) // of a write cut short
		default:
			p.others, p.foreign = true, p.foreign || !hidden
		}
	}
	slices.Reverse(p.attns) // plugin.json sorts after hooks.json
	return p, nil
}

// wroteFile reports whether attn wrote b, the file name of a plugin's.
func wroteFile(name string, b []byte) bool {
	if name == manifestFile {
		var m manifest
		return json.Unmarshal(b, &m) == nil && m.Description == attnsWords
	}
	set, alone, ok := readSet(b)
	if !ok || !alone {
		return false
	}
	for event, commands := range set.commands {
		if slices.ContainsFunc(commands, func(c hookCommand) bool { return !isAttns(event, c) }) {
			return false
		}
	}
	return true
}

// same reports whether the folder holds files, as they are.
func (p pluginDir) same(files map[string][]byte) bool {
	for name, b := range files {
		if !bytes.Equal(p.files[name], b) {
			return false
		}
	}
	return true
}

// runs reports whether both files are there and have the attn at path take each
// event, as any build of it wrote them.
func (p pluginDir) runs(path string) bool {
	set, _, ok := readSet(p.files[hooksFile])
	return ok && p.files[manifestFile] != nil && set.takesAll(func(event string, c hookCommand) bool { return c.Command == commandFor(path, event) })
}

// turnedOff reports whether you had agy leave attn's plugin, among those in in
// and with these files, off: in agy's config.json, which wins over plugin.json,
// or in hooks.json.
func turnedOff(in string, manifestDoc, hooksDoc []byte) bool {
	if set, _, _ := readSet(hooksDoc); set.off {
		return true
	}
	var config struct {
		Plugins map[string]struct {
			Enabled *bool `json:"enabled"`
		} `json:"plugins"`
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(in), configFile))
	if err == nil && json.Unmarshal(b, &config) == nil {
		if on := config.Plugins[pluginName].Enabled; on != nil {
			return !*on
		}
	}
	var m manifest
	return json.Unmarshal(manifestDoc, &m) == nil && m.Disabled
}

// writePlugin writes files in attn's folder among the plugins in in,
// plugin.json last, by which agy finds a plugin, and notes the folders it makes.
func writePlugin(in string, files map[string][]byte) error {
	var made []string
	for _, folder := range []string{in, filepath.Dir(in)} {
		if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			made = append(made, filepath.Base(folder))
		}
	}
	dir := filepath.Join(in, pluginName)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: as readable as agy makes its folders
		return fmt.Errorf("make attn's plugin folder in Antigravity: %w", err)
	}
	if len(made) > 0 {
		if err := writeFile(filepath.Join(dir, madeFile), []byte(strings.Join(made, "\n")+"\n")); err != nil {
			return err
		}
	}
	for _, name := range []string{hooksFile, manifestFile} {
		if err := writeFile(filepath.Join(dir, name), files[name]); err != nil {
			return err
		}
	}
	return nil
}

func writeFile(path string, data []byte) error {
	if _, err := safefile.Edit(path, 0o644, func(safefile.File) ([]byte, error) { return data, nil }, nil); err != nil {
		return fmt.Errorf("write attn's plugin in Antigravity: %w", err)
	}
	return nil
}

// removePlugin removes attn's files, p's, from its folder among the plugins in
// in, then the folder if nothing else is in it, and those attn made above it that
// are left empty.
func removePlugin(in string, p pluginDir) error {
	dir := filepath.Join(in, pluginName)
	out := make([]string, 0, len(p.attns)+2)
	for _, name := range p.attns {
		out = append(out, filepath.Join(dir, name))
	}
	alone := p.there && !p.others
	if alone && len(p.made) > 0 {
		out = append(out, filepath.Join(dir, madeFile))
	}
	if alone {
		out = append(out, dir)
	}
	for _, path := range out {
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove attn's plugin from Antigravity: %w", err)
		}
	}
	if !alone {
		return nil
	}
	for _, folder := range []string{in, filepath.Dir(in)} {
		entries, err := os.ReadDir(folder)
		if err != nil || len(entries) > 0 || !slices.Contains(p.made, filepath.Base(folder)) {
			return nil //nolint:nilerr // not attn's to take, or in use by now
		}
		if err := os.Remove(folder); err != nil {
			return fmt.Errorf("remove the folder attn made in Antigravity's home: %w", err)
		}
	}
	return nil
}

// plugin is attn's folder in agy's home as the adapter watches it, and what the
// last read of it found: whether agy runs it, and off, whether you turned it off
// in agy. One read at a time is made of it.
type plugin struct {
	dir  string
	seen []fs.FileInfo
	runs bool
	off  atomic.Bool
}

// installed reports whether the folder is there and agy runs attn's hook for
// each event attn takes. It rereads the files only when one changes.
func (p *plugin) installed() (bool, error) {
	in := filepath.Dir(p.dir)
	files := []string{filepath.Join(p.dir, manifestFile), filepath.Join(p.dir, hooksFile), filepath.Join(filepath.Dir(in), configFile)}
	seen := make([]fs.FileInfo, 0, len(files))
	for i, file := range files {
		info, err := os.Stat(file)
		if err == nil {
			seen = append(seen, info)
			continue
		}
		if i == 2 {
			break // agy has no word of yours on its plugins
		}
		p.seen = nil
		p.off.Store(false)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if slices.EqualFunc(seen, p.seen, sameFile) {
		return p.runs, nil
	}
	p.seen = nil
	manifestDoc, err := readSome(files[0])
	if err != nil {
		return false, err
	}
	hooksDoc, err := readSome(files[1])
	if err != nil {
		return false, err
	}
	set, _, ok := readSet(hooksDoc)
	runs := ok && set.takesAll(isAttns)
	off := runs && turnedOff(in, manifestDoc, hooksDoc)
	p.off.Store(off)
	p.seen, p.runs = seen, runs && !off
	return p.runs, nil
}

// readSome reads the file at path, up to maxPluginFile.
func readSome(path string) (_ []byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	return io.ReadAll(io.LimitReader(f, maxPluginFile))
}
