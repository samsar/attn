package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"
)

// keptBoot returns the boot time to count starts from: the one kept at
// path if within StartSlack of measured (no reboot or big clock change
// since), otherwise measured, written to path (0600, atomically). Only
// Linux uses it (KeepBootTime); it lives here so every platform tests it.
func keptBoot(path string, measured time.Time) (time.Time, error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		us, perr := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if kept := time.UnixMicro(us); perr == nil && kept.Sub(measured).Abs() <= StartSlack {
			return kept, nil
		}
	case !errors.Is(err, fs.ErrNotExist):
		return measured, fmt.Errorf("read the boot time kept: %w", err)
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, []byte(strconv.FormatInt(measured.UnixMicro(), 10)+"\n"), 0o600); err != nil {
		return measured, fmt.Errorf("keep the boot time: %w", err)
	}
	if err := os.Rename(temp, path); err != nil {
		return measured, fmt.Errorf("keep the boot time: %w", err)
	}
	return measured, nil
}
