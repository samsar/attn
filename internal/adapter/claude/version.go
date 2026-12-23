package claude

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/samsar/attn/internal/model"
)

// The installed Claude Code version is read from where attn's claude
// resolves to, never by running it:
//   - npm: claude links to the package's script, beside or a folder below
//     the package.json that names @anthropic-ai/claude-code and its version;
//   - Claude's native installer: claude links to the version's own file,
//     ~/.local/share/claude/versions/2.1.301, which is how Claude itself
//     reads its installed version. On a Mac that file can be a link in turn,
//     into an app bundle whose path has no plain version
//     (bundles/2.1.357@72a7498efce8.8d09546a/claude.app/Contents/MacOS/claude),
//     so the links on the way are read too;
//   - Homebrew's cask and version managers: the version names the file's
//     folder or the one above (Caskroom/claude-code/2.1.301/claude,
//     installs/claude/2.1.301/bin/claude).
// Anywhere else (a wrapper script, a copy, a custom build) attn can't tell,
// and reports no version.

const (
	npmPackage = "@anthropic-ai/claude-code"
	// maxPackageJSON caps the package.json read: npm's are a few KiB.
	maxPackageJSON = 64 << 10
	// versionDepth is how many of the resolved path's last elements may name
	// the version: the file, its folder, and the one above.
	versionDepth = 3
	// maxLinks caps the links followed from claude to its file.
	maxLinks = 16
)

// InstalledVersion returns the version of the Claude Code at path, as its
// install names it, or "" when attn can't tell.
func InstalledVersion(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	if v := npmVersion(resolved); v != "" {
		return v
	}
	for range versionDepth {
		if name := filepath.Base(resolved); model.IsVersion(name) {
			return name
		}
		resolved = filepath.Dir(resolved)
	}
	return linkVersion(path)
}

// linkVersion returns the version that names one of the links from path to
// its file, or "". Only a link's own name counts, not its folders': a claude
// in node/22.1.0/bin is in Node's version, not Claude's.
func linkVersion(path string) string {
	for range maxLinks {
		target, err := os.Readlink(path)
		if err != nil {
			return ""
		}
		if name := filepath.Base(path); model.IsVersion(name) {
			return name
		}
		if !filepath.IsAbs(target) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(path))
			if err != nil {
				return ""
			}
			target = filepath.Join(dir, target)
		}
		path = target
	}
	return ""
}

// npmVersion returns the version named by the package.json beside resolved,
// or in the folder above, if it is Claude Code's.
func npmVersion(resolved string) string {
	dir := filepath.Dir(resolved)
	for range 2 {
		if v, err := packageVersion(filepath.Join(dir, "package.json")); err == nil {
			return v
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

// errNotClaude: a package.json of another package, or one without a
// version.
var errNotClaude = errors.New("not Claude Code's package")

// packageVersion returns the version in Claude Code's package.json at path.
func packageVersion(path string) (string, error) {
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxPackageJSON+1))
	switch {
	case err != nil:
		return "", err
	case len(b) > maxPackageJSON:
		return "", fs.ErrInvalid
	}
	var pkg struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &pkg); err != nil {
		return "", err
	}
	if pkg.Name != npmPackage || !model.IsVersion(pkg.Version) {
		return "", errNotClaude
	}
	return pkg.Version, nil
}
