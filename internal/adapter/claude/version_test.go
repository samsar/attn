package claude

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The installed version is read from where claude resolves to, per install
// layout, never by running it: npm's package.json beside the script or a
// folder above; the native installer's version file, or its link into an
// app bundle; a folder named for the version, or the one above. Anywhere else, attn can't tell.
func TestInstalledVersion(t *testing.T) {
	root := t.TempDir()
	file := func(rel, content string) string {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := func(rel, target string) string {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	native := link("native/bin/claude", file("native/share/claude/versions/2.1.301", "binary"))
	cask := link("brew/bin/claude", file("brew/Caskroom/claude-code/2.1.292/claude", "binary"))
	manager := link("mise/shims/claude", file("mise/installs/claude/2.1.300/bin/claude", "binary"))
	npm := filepath.Join(root, "npm/lib/node_modules/@anthropic-ai/claude-code")
	file("npm/lib/node_modules/@anthropic-ai/claude-code/package.json", `{"name":"@anthropic-ai/claude-code","version":"2.1.299"}`)
	npmLink := link("npm/bin/claude", filepath.Join(npm, "cli.js"))
	file("npm/lib/node_modules/@anthropic-ai/claude-code/cli.js", "#!/usr/bin/env node")
	nested := link("npm2/bin/claude", file("npm2/node_modules/@anthropic-ai/claude-code/bin/claude.exe", "binary"))
	file("npm2/node_modules/@anthropic-ai/claude-code/package.json", `{"name":"@anthropic-ai/claude-code","version":"2.1.298"}`)
	other := link("other/bin/claude", file("other/lib/node_modules/claudette/cli.js", "#!/usr/bin/env node"))
	file("other/lib/node_modules/claudette/package.json", `{"name":"claudette","version":"9.9.9"}`)
	wrapper := file("wrapper/claude", "#!/bin/sh\nexec ~/.local/bin/claude \"$@\"\n")
	dangling := link("dangling/claude", filepath.Join(root, "nowhere"))
	bundle := "bundles/2.1.357@72a7498efce8.8d09546a/claude.app/Contents/MacOS/claude"
	file(filepath.Join("mac/share/claude/versions", bundle), "binary")
	bundled := link("mac/bin/claude", link("mac/share/claude/versions/2.1.357", bundle))
	node := link("node/22.1.0/bin/claude", file("node/22.1.0/lib/node_modules/claudette/cli.js", "#!/usr/bin/env node"))
	for _, tt := range []struct {
		name, path, want string
	}{
		{"native installer", native, "2.1.301"},
		{"native installer, an app bundle", bundled, "2.1.357"},
		{"another package, under Node's version", node, ""},
		{"homebrew cask", cask, "2.1.292"},
		{"a version manager", manager, "2.1.300"},
		{"npm", npmLink, "2.1.299"},
		{"npm, a binary in a folder of the package", nested, "2.1.298"},
		{"another package", other, ""},
		{"a wrapper script", wrapper, ""},
		{"a dangling link", dangling, ""},
		{"the version's own file, run as it is", filepath.Join(root, "native/share/claude/versions/2.1.301"), "2.1.301"},
	} {
		if got := InstalledVersion(tt.path); got != tt.want {
			t.Errorf("%s: InstalledVersion = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A run's version comes from its registry record, read once per process,
// and the observation names the installed version; a record left by an
// earlier process with the run's pid says nothing.
func TestObserveReadsVersions(t *testing.T) {
	h := newHarness(t, nil)
	h.now = time.UnixMilli(1790805437515).Add(2 * time.Hour)
	h.starts[1001] = kernelStart1001
	dir := sessionsDir(t, h.configDir)
	h.fixture("waiting-for.json")
	key1001 := "pid:1001:" + strconv.FormatInt(kernelStart1001.UnixMicro(), 10)
	obs := h.observe()
	if r := findRun(t, obs, key1001); r.Version != "2.1.288" {
		t.Errorf("version %q, want the registry's 2.1.288", r.Version)
	}
	if v := h.adapter.InstalledVersion(obs.Path); v != "" {
		t.Errorf("installed %q, want none: the fake claude's path names no version", v)
	}

	// A rewritten record isn't reread for its version: a process runs one
	// version.
	if err := os.WriteFile(filepath.Join(dir, "1001.json"), []byte(`{"pid":1001,"procStart":"Thu Oct  1 20:56:48 2026","version":"9.9.9"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := findRun(t, h.observe(), key1001); r.Version != "2.1.288" {
		t.Errorf("version %q after a rewrite, want 2.1.288 still", r.Version)
	}

	// Another process with the pid: the record is the earlier one's.
	h.starts[1001] = kernelStart1001.Add(time.Hour)
	if r := findRun(t, h.observe(), "pid:1001:"+strconv.FormatInt(kernelStart1001.Add(time.Hour).UnixMicro(), 10)); r.Version != "" {
		t.Errorf("a new process with an earlier one's record: version %q, want none", r.Version)
	}
}
