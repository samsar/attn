//go:build !linux || !(amd64 || arm64)

package own

// No build but Linux's carries a tmux.
var (
	gzipped []byte
	sum     string
)
