package cmd

import (
	"os"
	"path/filepath"
	"strings"
)

// originKind is how attn came to this machine.
type originKind int

const (
	// byHand: built from source, or copied.
	byHand originKind = iota
	// byBrew: Homebrew's formula.
	byBrew
	// byScript: attn's install script, which keeps its versions in
	// scriptVersions.
	byScript
	// byPackage: the system's package manager, such as pacman.
	byPackage
)

// origin is how attn came here, and the commands that upgrade and remove it.
type origin struct {
	kind            originKind
	upgrade, remove string
	file            string // attn's file, no link
}

// scriptVersions is where attn's install script keeps the versions of attn,
// each in a folder of its name, below the home directory.
const scriptVersions = ".local/share/attn/versions"

// installedBy is how this attn came here, by where its file really is.
func (d deps) installedBy() origin {
	self, err := d.self()
	if err != nil {
		return origin{remove: "deleting its file"}
	}
	file := self.Path
	if resolved, err := filepath.EvalSymlinks(file); err == nil {
		file = resolved
	}
	userHome, _ := os.UserHomeDir()
	from := cameAt(file, self.Path, userHome)
	from.file = file
	return from
}

// cameAt is how an attn whose file is file came here, run as path.
func cameAt(file, path, userHome string) origin {
	if userHome != "" {
		versions := filepath.Join(userHome, scriptVersions)
		if resolved, err := filepath.EvalSymlinks(versions); err == nil {
			versions = resolved
		}
		if strings.HasPrefix(file, versions+"/") {
			return origin{kind: byScript, upgrade: "attn upgrade", remove: "rm -r ~/.local/share/attn ~/.local/bin/attn"}
		}
	}
	switch {
	case strings.Contains(file, "/Cellar/attn/"):
		return origin{kind: byBrew, upgrade: "brew upgrade attn", remove: "brew uninstall attn"}
	case strings.HasPrefix(file, "/usr/bin/"), strings.HasPrefix(file, "/usr/lib/attn/"):
		if _, err := os.Stat("/usr/bin/pacman"); err == nil {
			return origin{kind: byPackage, upgrade: "your AUR helper (yay -Syu attn-bin, say)", remove: "sudo pacman -R attn-bin"}
		}
		return origin{kind: byPackage, upgrade: "your package manager", remove: "your package manager"}
	}
	return origin{kind: byHand, remove: "rm " + path}
}
