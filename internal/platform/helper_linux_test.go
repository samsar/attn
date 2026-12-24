package platform

import "golang.org/x/sys/unix"

// A private helper keeps its /proc from its own user, as a setuid program's is
// kept. The kernel then refuses it as it refuses another user's, wherever the
// test runs but as root.
func init() {
	helperSetup["private"] = func() error { return unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) }
}
