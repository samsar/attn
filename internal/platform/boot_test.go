package platform

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The kept boot time is used when within StartSlack of the measured one;
// otherwise the measured one is kept instead.
func TestKeptBoot(t *testing.T) {
	measured := time.UnixMicro(1791850000_120000)
	us := func(t time.Time) string { return strconv.FormatInt(t.UnixMicro(), 10) + "\n" }
	tests := []struct {
		name string
		kept bool
		file string
		want time.Time
	}{
		{"none kept", false, "", measured},
		{"a hundredth apart", true, us(measured.Add(-10 * time.Millisecond)), measured.Add(-10 * time.Millisecond)},
		{"at the slack", true, us(measured.Add(StartSlack)), measured.Add(StartSlack)},
		{"booted since", true, us(measured.Add(-time.Hour)), measured},
		{"the clock set far", true, us(measured.Add(StartSlack + time.Microsecond)), measured},
		{"not a time", true, "yesterday\n", measured},
		{"empty", true, "", measured},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "boot")
			if tt.kept {
				if err := os.WriteFile(path, []byte(tt.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := keptBoot(path, measured)
			if err != nil || !got.Equal(tt.want) {
				t.Fatalf("keptBoot = %v, %v; want %v", got, err, tt.want)
			}
			b, err := os.ReadFile(path)
			if err != nil || string(b) != us(tt.want) {
				t.Errorf("kept %q, %v; want %q", b, err, us(tt.want))
			}
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("its mode: %v, %v", info, err)
			}
		})
	}
}

// When the boot time can't be kept, the measured one is used and the
// error says why.
func TestKeptBootUnwritable(t *testing.T) {
	measured := time.UnixMicro(1791850000_120000)
	dir := t.TempDir()
	if got, err := keptBoot(dir, measured); err == nil || !got.Equal(measured) {
		t.Errorf("a directory in its place: %v, %v; want the one measured and an error", got, err)
	}
	if got, err := keptBoot(filepath.Join(dir, "missing", "boot"), measured); err == nil || !got.Equal(measured) {
		t.Errorf("no directory to keep it in: %v, %v; want the one measured and an error", got, err)
	}
}
