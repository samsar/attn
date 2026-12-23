package platform

import (
	"path/filepath"
	"testing"
)

// The volume holding a folder has space free; no volume holds a missing one.
func TestFreeBytes(t *testing.T) {
	dir := t.TempDir()
	if free, err := FreeBytes(dir); err != nil || free <= 0 {
		t.Errorf("%d bytes free, %v", free, err)
	}
	if free, err := FreeBytes(filepath.Join(dir, "missing")); err == nil {
		t.Errorf("a missing folder's volume has %d bytes free", free)
	}
}
