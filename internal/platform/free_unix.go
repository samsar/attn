//go:build darwin || linux

package platform

import "golang.org/x/sys/unix"

// FreeBytes returns the space free to this user on the volume holding path.
func FreeBytes(path string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return int64(float64(st.Bavail) * float64(st.Bsize)), nil
}
