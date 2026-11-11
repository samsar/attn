//go:build unix

package platform

import "golang.org/x/sys/unix"

// MaxSocketPath is the longest unix socket path the kernel binds (sun_path
// less its NUL): 103 bytes on macOS, 107 on Linux. Longer fails with a
// bare "invalid argument".
const MaxSocketPath = len(unix.RawSockaddrUnix{}.Path) - 1
