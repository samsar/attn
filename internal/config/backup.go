package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// BeforeProvider is where config.yaml is kept as it was before attn first
// moved a host onto a provider: the last config.yaml a build without
// provider hosts reads, so the one to restore to go back to such a build.
func BeforeProvider(config string) string { return config + ".before-provider" }

// KeepBeforeProvider writes data, config.yaml as it is, byte for byte, to
// BeforeProvider(config), 0600, unless a file is there already: the first
// is kept. It reports whether it wrote. The file appears whole or not at
// all.
func KeepBeforeProvider(config string, data []byte) (bool, error) {
	path := BeforeProvider(config)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".before-provider-*")
	if err != nil {
		return false, fmt.Errorf("keep config.yaml as it was: %w", err)
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // the link below keeps what is kept; the temporary name goes either way
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err != nil {
		return false, fmt.Errorf("keep config.yaml as it was: %w", err)
	}
	switch err := os.Link(tmp.Name(), path); {
	case errors.Is(err, fs.ErrExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("keep config.yaml as it was: %w", err)
	}
	return true, nil
}
