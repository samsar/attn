package config

import (
	"os"
	"path/filepath"
	"testing"
)

// config.yaml before a provider is kept byte for byte, 0600, once: a
// second keep writes nothing, so the first, the one an older build reads,
// stays.
func TestKeepBeforeProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	first := []byte("theme: dark\r\nhosts:\n  box:\n    ssh: dev@box   # mine\n")
	if wrote, err := KeepBeforeProvider(path, first); err != nil || !wrote {
		t.Fatalf("first: %t, %v", wrote, err)
	}
	if wrote, err := KeepBeforeProvider(path, []byte("hosts: {}\n")); err != nil || wrote {
		t.Errorf("second: %t, %v", wrote, err)
	}
	kept, err := os.ReadFile(BeforeProvider(path))
	info, statErr := os.Stat(BeforeProvider(path))
	if err != nil || statErr != nil || string(kept) != string(first) || info.Mode().Perm() != 0o600 {
		t.Errorf("kept %q (%v), mode %v", kept, err, info.Mode())
	}
	if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
		t.Errorf("beside it: %v, %v", entries, err)
	}
}
