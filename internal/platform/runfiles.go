package platform

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RunFiles is the process table: the files each process runs, by pid, as
// far as /proc lets this user read them (empty on a system without one):
// its executable (a deleted one by its old path), and its argv[0] where
// that is absolute, which names the program where Rosetta runs it and the
// executable is Rosetta's own. Under QEMU both are QEMU's, so the program
// isn't listed. It lists every process in the tests' attn too, unlike
// Processes: what a process still runs isn't to be deleted.
func RunFiles() map[int][]string {
	out := map[int][]string{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
			out[pid] = append(out[pid], strings.TrimSuffix(exe, " (deleted)"))
		}
		if cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
			if argv0, _, _ := strings.Cut(string(cmdline), "\x00"); filepath.IsAbs(argv0) {
				out[pid] = append(out[pid], argv0)
			}
		}
	}
	return out
}
